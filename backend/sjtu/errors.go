package sjtu

import (
	"errors"
	"net/http"
	"syscall"

	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/fserrors"
)

// Only translate lookup failures. A 404 after a write can be an unknown outcome.
func mapped(err, missing error) error {
	if smh.IsStatus(err, 404) {
		return missing
	}
	if smh.IsStatus(err, 401) || smh.IsStatus(err, 403) {
		return errors.Join(fs.ErrorPermissionDenied, err)
	}
	return err
}

func outOfSpace(err error) bool {
	return errors.Is(err, journal.ErrQuota) || errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}

func uploadError(err error) error {
	if err == nil {
		return nil
	}
	status := 0
	switch {
	case errors.Is(err, journal.ErrPending):
		status = http.StatusLocked
	case errors.Is(err, journal.ErrUploadTooLarge):
		status = http.StatusRequestEntityTooLarge
	case outOfSpace(err):
		status = http.StatusInsufficientStorage
	}
	if status != 0 {
		return httpStatusError{status: status, err: err}
	}
	return err
}

func noMutationRetry(err error) error {
	if err == nil {
		return nil
	}
	return fserrors.NoRetryError(fserrors.NoLowLevelRetryError(err))
}

type httpStatusError struct {
	status int
	err    error
}

func (e httpStatusError) Error() string   { return e.err.Error() }
func (e httpStatusError) Unwrap() error   { return e.err }
func (e httpStatusError) HTTPStatus() int { return e.status }
