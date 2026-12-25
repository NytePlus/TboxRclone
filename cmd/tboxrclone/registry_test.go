package main

import (
	"strings"
	"testing"

	"github.com/rclone/rclone/cmd"
	"github.com/rclone/rclone/fs"
)

// Exercise the compiled registries without contacting any remote.
func TestFullRcloneRegistry(t *testing.T) {
	for _, name := range strings.Fields("sjtu local sftp s3 crypt webdav drive onedrive azureblob union") {
		if _, err := fs.Find(name); err != nil {
			t.Error(err)
		}
	}
	for _, name := range []string{"sync", "bisync", "move", "purge", "rcat", "serve webdav", "serve sftp", "serve http"} {
		c, rest, err := cmd.Root.Find(strings.Fields(name))
		if err != nil || len(rest) != 0 || c.CommandPath() != cmd.Root.Name()+" "+name {
			t.Errorf("missing command %q (remaining %v, error %v)", name, rest, err)
		}
	}
}
