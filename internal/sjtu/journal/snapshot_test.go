package journal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestRecordsLiteralStateDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "work[1]")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r, err := s.Prepare(context.Background(), "space", "report", strings.NewReader("ok"), 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckPending(dir, "space", "report"); !errors.Is(err, ErrPending) {
		t.Fatalf("lost reservation in literal directory: %v", err)
	}
	got, err := s.Records()
	if err != nil || len(got) != 1 || got[0].ID != r.ID {
		t.Fatalf("expected one record for %s, got %v, %v", r.ID, got, err)
	}
}

func TestRecordsDirectoryFailureIsNotEmpty(t *testing.T) {
	name := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(name, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Store{Dir: name}).Records(); err == nil {
		t.Fatal("directory scan failure reported as empty journal")
	}
}

// Exercise the same separate Store objects used by the upload worker and by
// CheckPending during a simultaneous, unrelated listing or mkdir. On Docker
// Desktop this also exercises host file sharing when TMPDIR is a bind mount.
func TestRecordsConcurrentReplacement(t *testing.T) {
	s := store(t)
	record := Record{ID: strings.Repeat("a", 32), Scope: "space", Path: "busy", State: "Prepared"}
	if err := s.Save(&record); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 3 {
		wg.Go(func() {
			<-start
			for range 64 {
				if err := CheckPending(s.Dir, "space", "other"); err != nil {
					t.Errorf("unrelated operation blocked: %v", err)
					return
				}
				if err := CheckPending(s.Dir, "space", "busy"); !errors.Is(err, ErrPending) {
					t.Errorf("lost pending record: %v", err)
					return
				}
			}
		})
	}
	close(start)
	for n := range 48 {
		record.UploadID = fmt.Sprint(n)
		if err := s.Save(&record); err != nil {
			t.Error(err)
			break
		}
	}
	wg.Wait()
}
