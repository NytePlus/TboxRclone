package sjtu

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	drive "github.com/nyte/TboxRclone/internal/sjtu"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/fserrors"
)

func TestDriveErrorMapping(t *testing.T) {
	if backendError(drive.ErrObjectNotFound) != fs.ErrorObjectNotFound || backendError(drive.ErrDirExists) != fs.ErrorDirExists {
		t.Fatal("rclone requires the original sentinel for unwrapped errors")
	}
	cause := fmt.Errorf("operation failed: %w", drive.ErrIsDir)
	err := uploadError(&drive.StopRetry{Err: cause})
	if !errors.Is(err, fs.ErrorIsDir) || !errors.Is(err, cause) || !fserrors.IsNoRetryError(err) {
		t.Fatal(err)
	}
	err = uploadError(&drive.StopRetry{Err: drive.ErrPending, Mutation: true})
	var status interface{ HTTPStatus() int }
	if !errors.As(err, &status) || status.HTTPStatus() != http.StatusLocked || !fserrors.IsNoLowLevelRetryError(err) || !fserrors.IsNoRetryError(err) {
		t.Fatal("locked upload lost status or retry restrictions", err)
	}
}
