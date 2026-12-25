package journal

import (
	"os/exec"
	"testing"
)

// Go's Process.Kill uses TerminateProcess with exit code 1.
func killed(e *exec.ExitError) bool         { return e.ExitCode() == 1 }
func makeFIFO(t *testing.T, _ string) error { t.Skip("Windows has no filesystem FIFOs"); return nil }
