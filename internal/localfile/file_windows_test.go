package localfile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHeldLockDeniesReplacement(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "lock")
	f, err := OpenLock(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err = TryLock(f, Exclusive); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(name, name+".old"); err == nil {
		t.Fatal("renamed active lock")
	}
	if err = os.Remove(name); err == nil {
		t.Fatal("removed active lock")
	}
}
