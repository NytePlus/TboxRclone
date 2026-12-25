//go:build unix

package localfile

import (
	"errors"
	"os"
	"syscall"
)

func privateDir(_ string, st os.FileInfo) bool { return st.Mode().Perm()&0077 == 0 }
func Private(_ *os.File, st os.FileInfo) bool  { return st.Mode().Perm()&0077 == 0 }
func openLock(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
}
func TryLock(f *os.File, mode int) error {
	flags := syscall.LOCK_EX
	if mode == Shared {
		flags = syscall.LOCK_SH
	}
	err := syscall.Flock(int(f.Fd()), flags|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return ErrBusy
	}
	return err
}

// Nonblocking open prevents a replacement FIFO from hanging recovery.
func OpenRead(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
}
func Identity(_ *os.File, st os.FileInfo) (uint64, uint64, error) {
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, errors.New("no filesystem identity")
	}
	return uint64(sys.Dev), uint64(sys.Ino), nil
}

func SpoolInfo(_ string, e os.DirEntry) (os.FileInfo, error) { return e.Info() }

func PathInfo(path string) (os.FileInfo, error) { return os.Lstat(path) }
