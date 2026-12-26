package sjtu

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/fserrors"
)

func TestBackendErrorMapping(t *testing.T) {
	if mapped(&smh.Error{Status: 404}, fs.ErrorObjectNotFound) != fs.ErrorObjectNotFound || mapped(fs.ErrorDirExists, fs.ErrorObjectNotFound) != fs.ErrorDirExists {
		t.Fatal("rclone requires the original sentinel for unwrapped errors")
	}
	cause := fmt.Errorf("operation failed: %w", fs.ErrorIsDir)
	err := uploadError(fserrors.NoRetryError(cause))
	if !errors.Is(err, fs.ErrorIsDir) || !errors.Is(err, cause) || !fserrors.IsNoRetryError(err) {
		t.Fatal(err)
	}
	err = uploadError(noMutationRetry(journal.ErrPending))
	var status interface{ HTTPStatus() int }
	if !errors.As(err, &status) || status.HTTPStatus() != http.StatusLocked || !fserrors.IsNoLowLevelRetryError(err) || !fserrors.IsNoRetryError(err) {
		t.Fatal("locked upload lost status or retry restrictions", err)
	}
}
