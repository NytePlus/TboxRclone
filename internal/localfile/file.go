// Package localfile provides handle-based checks for private state and sources.
package localfile

import (
	"errors"
	"io"
	"os"
)

const (
	Shared = iota
	Exclusive
)

var ErrBusy = errors.New("file lock held")

func PrivateDir(path string, st os.FileInfo) bool {
	if !st.IsDir() {
		return false
	}
	return privateDir(path, st)
}

func OpenLock(path string) (*os.File, error) {
	f, err := openLock(path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || !Private(f, st) {
		f.Close()
		return nil, errors.New("lock must be a private regular file")
	}
	return f, nil
}

// ReadFile permits concurrent atomic replacement on Windows.
func ReadFile(path string) ([]byte, error) {
	f, err := OpenRead(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}
