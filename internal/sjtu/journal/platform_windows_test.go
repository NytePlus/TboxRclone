package journal

import (
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// Go's Process.Kill uses TerminateProcess with exit code 1.
func killed(e *exec.ExitError) bool { return e.ExitCode() == 1 }

// Windows pipes live in a separate namespace, not at the old file path.
func pipeSource(t *testing.T, path string) string {
	name := `\\.\pipe\tbox-` + filepath.Base(filepath.Dir(path))
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateNamedPipe(p, windows.PIPE_ACCESS_OUTBOUND, windows.PIPE_REJECT_REMOTE_CLIENTS, 1, 4096, 4096, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { windows.CloseHandle(h) })
	return name
}
