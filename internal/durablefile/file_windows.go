package durablefile

import (
	"os"

	"golang.org/x/sys/windows"
)

// Keep both names on one volume. A sharing violation or failed write-through
// must reach the caller, never fall back to copying over a live record.
func move(src, dst string, flags uint32) error {
	from, err := windows.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	if err = windows.MoveFileEx(from, to, flags|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return &os.LinkError{Op: "MoveFileEx", Old: src, New: dst, Err: err}
	}
	return nil
}
func publish(src, dst string) error { return move(src, dst, windows.MOVEFILE_REPLACE_EXISTING) }

// Win32 has no portable equivalent of fsync on a directory. In addition to
// flushing each data file and publishing records with WRITE_THROUGH, issue
// a same-directory write-through rename for callers that create or unlink
// files directly. This cannot promise a volume-wide metadata flush.
func SyncDir(dir string) error {
	f, err := os.CreateTemp(dir, ".sync-")
	if err != nil {
		return err
	}
	src := f.Name()
	dst := src + ".done"
	if err = WriteSyncClose(f, []byte{1}); err == nil {
		err = move(src, dst, 0)
	}
	if err != nil {
		os.Remove(src)
		return err
	}
	return os.Remove(dst)
}
