// TboxRclone uses rclone's complete entrypoint plus the SJTU backend.
package main

import (
	_ "github.com/nyte/TboxRclone/backend/sjtu"
	_ "github.com/rclone/rclone/backend/all"
	"github.com/rclone/rclone/cmd"
	_ "github.com/rclone/rclone/cmd/all"
	_ "github.com/rclone/rclone/lib/plugin"
)

func main() {
	cmd.Main()
}
