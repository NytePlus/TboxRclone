package integration

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/nyte/TboxRclone/backend/sjtu"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fstest"
	"github.com/rclone/rclone/fstest/fstests"
)

// TestLiveIntegration runs the same contract against an explicitly isolated real remote.
// It is supplemental: the mandatory contract test uses only the local SMH simulator.
func TestLiveIntegration(t *testing.T) {
	remote := os.Getenv("TBOX_LIVE_REMOTE")
	if remote == "" {
		t.Skip("BLOCKED: no authenticated isolated TBOX_LIVE_REMOTE; not a passing backend integration run")
	}
	_, root, ok := strings.Cut(remote, ":")
	if !ok || !strings.HasPrefix(root, "codex-api-lab/") {
		t.Fatal("live remote must be a named sjtu remote rooted at codex-api-lab/<run-id>")
	}
	if *fstest.RemoteName != "" {
		t.Fatal("use TBOX_LIVE_REMOTE, not -remote, to preserve isolation checks")
	}
	name, _, _ := strings.Cut(remote, ":")
	useRcloneTestDir(t)
	fstest.Initialise()
	typ, found := config.FileGetValue(name, "type")
	if !found || typ != "sjtu" {
		t.Fatal("named remote must exist and have type sjtu; missing config is a failure")
	}
	fstests.Run(t, &fstests.Opt{RemoteName: remote, NilObject: (*sjtu.Object)(nil)})
}

// fstests discovers testserver fixtures relative to the rclone source tree.
func useRcloneTestDir(t *testing.T) {
	t.Helper()
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/rclone/rclone").Output()
	if err != nil {
		t.Fatalf("locate rclone module: %v", err)
	}
	t.Chdir(strings.TrimSpace(string(out)))
}
