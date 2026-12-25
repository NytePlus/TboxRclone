//go:build unix

package journal

import (
	"os/exec"
	"syscall"
	"testing"
)

func killed(e *exec.ExitError) bool {
	status, ok := e.Sys().(syscall.WaitStatus)
	return ok && status.Signal() == syscall.SIGKILL
}
func makeFIFO(_ *testing.T, path string) error { return syscall.Mkfifo(path, 0600) }
