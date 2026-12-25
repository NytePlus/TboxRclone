package localfile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLockRejectsLink(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "lock")
	target := filepath.Join(dir, "missing")
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
	if f, err := OpenLock(name); err == nil {
		f.Close()
		t.Fatal("followed link")
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created link target", err)
	}
}
