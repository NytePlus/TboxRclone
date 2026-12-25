//go:build !noselfupdate

package main

import (
	"errors"
	"os"

	"github.com/rclone/rclone/cmd"
	"github.com/rclone/rclone/cmd/selfupdate"
	"github.com/spf13/cobra"
)

// Upstream updates install stock rclone, losing SJTU and our WebDAV patches.
// Intercept the registered command (including aliases) after flag parsing.
func init() {
	update, _, err := cmd.Root.Find([]string{"selfupdate"})
	if err != nil || update == cmd.Root {
		return
	}
	update.Short = "Check upstream rclone or download it to a new file."
	update.Long = "Official rclone does not include SJTU. Upgrade TboxRclone from its own releases or rebuild it. Use --check to inspect upstream versions or --output with an unused filename to save a separate official binary."
	update.Flags().Lookup("output").Usage = "Save official rclone as a separate new file"
	update.PreRunE = func(_ *cobra.Command, _ []string) error {
		return checkUpdateTarget(selfupdate.Opt)
	}
}

func checkUpdateTarget(opt selfupdate.Options) error {
	if opt.Check {
		return nil
	}
	// deb/rpm ignore --output and invoke the system package manager.
	if opt.Output == "" || (opt.Package != "" && opt.Package != "zip") {
		return errors.New("TboxRclone cannot self-update from upstream; use a TboxRclone release or specify --output for a separate official binary")
	}
	if _, err := os.Lstat(opt.Output); !errors.Is(err, os.ErrNotExist) {
		return errors.New("selfupdate --output requires a new file")
	}
	return nil
}
