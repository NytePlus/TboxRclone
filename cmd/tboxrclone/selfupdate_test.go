//go:build !noselfupdate

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rclone/rclone/cmd"
	"github.com/rclone/rclone/cmd/selfupdate"
)

func TestUpdateGuard(t *testing.T) {
	output := filepath.Join(t.TempDir(), "upstream")
	for _, name := range []string{"selfupdate", "self-update"} {
		c, _, err := cmd.Root.Find([]string{name})
		if err != nil || c.PreRunE == nil || c.PreRunE(c, nil) == nil {
			t.Fatalf("%s lacks default overwrite protection", name)
		}
	}
	for _, opts := range []selfupdate.Options{{Check: true}, {Output: output, Package: "zip"}} {
		if err := checkUpdateTarget(opts); err != nil {
			t.Fatal(err)
		}
	}
	for _, pkg := range []string{"deb", "rpm"} {
		if checkUpdateTarget(selfupdate.Options{Output: output, Package: pkg}) == nil {
			t.Fatal("package install allowed")
		}
	}
	if err := os.WriteFile(output, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if checkUpdateTarget(selfupdate.Options{Output: output}) == nil {
		t.Fatal("existing destination allowed")
	}
}
