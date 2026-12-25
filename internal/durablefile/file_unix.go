//go:build unix

package durablefile

import "os"

func publish(src, dst string) error { return os.Rename(src, dst) }

// SyncDir persists directory changes and reports sync or close failures.
func SyncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = f.Sync()
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}
