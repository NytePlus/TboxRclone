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

func TestDeleteReceiptsAndPendingChecks(t *testing.T) {
	s := store(t)
	s.WriteRoot = "root"
	for _, path := range []string{"root", "else", "root/../escape"} {
		if _, err := s.BeginDelete(t.Context(), "scope", path, true, "", 0); err == nil {
			t.Fatal("unprotected deletion", path)
		}
	}
	for _, state := range []string{"Rejected", "Committed"} {
		r, err := s.BeginDelete(t.Context(), "scope", "root/dir", true, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, pending := range []string{"DeleteSent", "DeleteUnknown"} {
			r.State = pending
			if err := s.Save(r); err != nil {
				t.Fatal(err)
			}
			if !errors.Is(s.Pending("scope", "root/dir/item"), ErrPending) {
				t.Fatal("unprotected child")
			}
			if !errors.Is(s.PendingSubtree("scope", "root"), ErrPending) {
				t.Fatal("unprotected parent")
			}
			if err := s.Pending("scope", "root/other"); err != nil {
				t.Fatal(err)
			}
		}
		r.State = state
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
		if err := s.PendingSubtree("scope", "root"); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(s.Dir, r.ID+".json")); !os.IsNotExist(err) {
			t.Fatal("receipt in pending scan")
		}
	}
	records, err := s.Records()
	if err != nil || len(records) != 2 {
		t.Fatal("missing receipts", err)
	}
}

func TestDeleteInterruptedBeforeArchive(t *testing.T) {
	s := store(t)
	s.WriteRoot = "root"
	r, err := s.BeginDelete(t.Context(), "scope", "root/file", false, "original", 10)
	if err != nil {
		t.Fatal(err)
	}
	s.syncDirectory = func(string) error { return errors.New("interrupted after rename") }
	r.State = "Committed"
	if err := s.Save(r); err == nil {
		t.Fatal("lost sync failure")
	}
	records, err := s.Records()
	if err != nil || len(records) != 1 || records[0].State != "Committed" {
		t.Fatal("lost terminal record", err)
	}
	if err := s.Pending("scope", "root/file"); err != nil {
		t.Fatal(err)
	}
}
