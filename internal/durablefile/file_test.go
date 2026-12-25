package durablefile

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestReplacePublicationAndSyncFailure(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "record.json")
	if err := Replace(target, ".record-", []byte("old"), nil); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("directory sync failed")
	err := Replace(target, ".record-", []byte("new"), func(got string) error {
		if got != dir {
			t.Fatalf("sync dir %q", got)
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "new" {
		t.Fatalf("publication must survive uncertain durability: %q %v", data, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("temporary file leaked: %v %v", entries, err)
	}
}

func TestReplaceRenameFailureCleansTemp(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "directory")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := Replace(target, ".temp-", nil, func(string) error { t.Fatal("synced after failed rename"); return nil }); err == nil {
		t.Fatal("expected rename error")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("temporary file leaked: %v %v", entries, err)
	}
}

func TestConcurrentPublication(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "record")
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, value := range []string{"first", "second"} {
		go func() {
			<-start
			results <- Replace(target, ".record-", []byte(value), nil)
		}()
	}
	close(start)
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	b, err := os.ReadFile(target)
	if err != nil || (string(b) != "first" && string(b) != "second") {
		t.Fatal("partial publication", string(b), err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatal("publication debris", entries, err)
	}
}

func TestSyncDirRejectsMissingDirectory(t *testing.T) {
	if err := SyncDir(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing directory accepted")
	}
}

func TestDirectorySyncContract(t *testing.T) {
	err := SyncDir(t.TempDir())
	if runtime.GOOS == "windows" {
		if !errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("expected explicit unsupported directory sync, got %v", err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
}
