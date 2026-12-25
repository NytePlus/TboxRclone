//go:build unix

package smh

import "os"

func makePublic(path string) error { return os.Chmod(path, 0644) }
