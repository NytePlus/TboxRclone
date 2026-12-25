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

func pipeSource(t *testing.T, path string) string {
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
