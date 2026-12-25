// Package leasefixture keeps process-owned lock files alive until process exit.
package leasefixture

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"testing"
)

const rootEnv = "TBOX_TEST_LEASE_ROOT"

// Run lets the parent clean up Windows locks only after the test binary exits.
// Subprocess probes inherit the root and run normally, without another wrapper.
func Run(m *testing.M) int {
	if runtime.GOOS != "windows" || os.Getenv(rootEnv) != "" {
		return m.Run()
	}
	root, err := os.MkdirTemp("", "tbox-leases-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	cmd := exec.Command(os.Args[0], os.Args[1:]...)
	cmd.Env = append(os.Environ(), rootEnv+"="+root)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = cmd.Run()
	if cleanup := os.RemoveAll(root); cleanup != nil {
		fmt.Fprintln(os.Stderr, cleanup)
		return 1
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func TempDir(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "windows" {
		return t.TempDir()
	}
	root := os.Getenv(rootEnv)
	if root == "" {
		t.Fatal("leasefixture.Run required in TestMain")
	}
	dir, err := os.MkdirTemp(root, "case-")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
