package durablefile

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// SyncDir cannot guarantee directory-entry persistence through Win32.
func SyncDir(dir string) error {
	return &os.PathError{Op: "sync directory", Path: dir, Err: errors.ErrUnsupported}
}

// Keep both names on one volume. A sharing violation or failed write-through
// must reach the caller, never fall back to copying over a live record.
func publish(src, dst string) error {
	from, err := windows.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	if err = windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return &os.LinkError{Op: "MoveFileEx", Old: src, New: dst, Err: err}
	}
	return nil
}
