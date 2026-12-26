package integration

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nyte/TboxRclone/backend/sjtu"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/recovery"
)

func oneRemoteRecord(t *testing.T, f *sjtu.Fs) journal.Record {
	t.Helper()
	s, err := journal.Open(f.Opt.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rs, err := s.Records()
	if err != nil || len(rs) != 1 {
		t.Fatalf("records=%d, err=%v", len(rs), err)
	}
	if !rs[0].SpoolReleased || !rs[0].Streaming() {
		t.Fatal("unexpected local payload")
	}
	if _, err = os.Stat(filepath.Join(f.Opt.StateDir, rs[0].ID+".data")); !os.IsNotExist(err) {
		t.Fatal("remote operation created file spool")
	}
	return rs[0]
}

func recoverRecord(t *testing.T, f *sjtu.Fs, r *journal.Record) error {
	t.Helper()
	s, err := journal.Open(f.Opt.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	return recovery.Reconcile(t.Context(), s, f.Client, r)
}
