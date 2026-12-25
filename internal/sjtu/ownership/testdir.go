package ownership

import (
	"path/filepath"
	"testing"
)

// TestDir scopes leases to a test's temporary tree. Windows correctly refuses
// to remove a locked file until the last non-delete-sharing handle is closed.
// Production leases have no release API and stay open through process exit.
func TestDir(t *testing.T) string {
	if !testing.Testing() {
		panic("ownership.TestDir requires a test binary")
	}
	t.Helper()
	dir := t.TempDir()
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		owners.Lock()
		defer owners.Unlock()
		for path, f := range owners.files {
			rel, err := filepath.Rel(root, path)
			if err == nil && filepath.IsLocal(rel) {
				f.Close()
				delete(owners.files, path)
			}
		}
	})
	return dir
}
