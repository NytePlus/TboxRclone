// Package durablefile provides low-level durable publication primitives.
package durablefile

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
)

// WriteSyncClose closes f even if writing or syncing fails, preserving the first error.
func WriteSyncClose(f *os.File, data []byte) error {
	_, err := f.Write(data)
	return syncClose(f, err)
}

func syncClose(f *os.File, err error) error {
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// SyncCloseCreated finishes an exclusive creation at its final name.
// Windows flushes the actual file. It has no portable parent directory fsync.
func SyncCloseCreated(f *os.File, writeErr error) error {
	writeErr = syncClose(f, writeErr)
	if writeErr != nil || runtime.GOOS == "windows" {
		return writeErr
	}
	return SyncDir(filepath.Dir(f.Name()))
}

// Remove tolerates retries after an uncertain unlink. Windows only confirms
// removal from the namespace. The journal retains the committed receipt.
func Remove(path string) error {
	err := os.Remove(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if runtime.GOOS != "windows" {
		return SyncDir(filepath.Dir(path))
	}
	return nil
}

// Replace publishes a private temporary file by rename. A directory sync error
// can occur after publication; callers must treat that outcome as uncertain.
// afterPublish injects test failures only after the real publication steps.
func Replace(target, pattern string, data []byte, afterPublish func(string) error) error {
	dir := filepath.Dir(target)
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = WriteSyncClose(f, data); err != nil {
		return err
	}
	if err = publish(f.Name(), target); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		if err = SyncDir(dir); err != nil {
			return err
		}
	}
	if afterPublish != nil {
		return afterPublish(dir)
	}
	return nil
}

// Move relocates an already synced file within the same filesystem. Flush
// the destination directory first so its new name survives loss of the old one.
func Move(src, dst string) error {
	if err := publish(src, dst); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	if err := SyncDir(filepath.Dir(dst)); err != nil {
		return err
	}
	return SyncDir(filepath.Dir(src))
}
