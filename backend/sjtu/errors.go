package sjtu

import (
	"errors"
	"net/http"

	drive "github.com/nyte/TboxRclone/internal/sjtu"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/fserrors"
)

// A bare sentinel can trigger a fallback in rclone. Preserve it only for a
// bare cause. Wrapped errors retain their operation details and retry flags.
var sentinels = []struct{ cloud, rclone error }{
	{drive.ErrObjectNotFound, fs.ErrorObjectNotFound},
	{drive.ErrDirNotFound, fs.ErrorDirNotFound},
	{drive.ErrIsDir, fs.ErrorIsDir},
	{drive.ErrIsFile, fs.ErrorIsFile},
	{drive.ErrNotAFile, fs.ErrorNotAFile},
	{drive.ErrDirectoryNotEmpty, fs.ErrorDirectoryNotEmpty},
	{drive.ErrDirExists, fs.ErrorDirExists},
	{drive.ErrPermissionDenied, fs.ErrorPermissionDenied},
	{drive.ErrCantMove, fs.ErrorCantMove},
}

func backendError(err error) error {
	if err == nil {
		return nil
	}
	for _, pair := range sentinels {
		if err == pair.cloud {
			return pair.rclone
		}
		if errors.Is(err, pair.cloud) {
			err = errors.Join(pair.rclone, err)
			break
		}
	}
	var stop *drive.StopRetry
	if errors.As(err, &stop) {
		if stop.Mutation {
			return noMutationRetry(err)
		}
		return fserrors.NoRetryError(err)
	}
	return err
}

func uploadError(err error) error {
	if err == nil {
		return nil
	}
	status := 0
	switch {
	case errors.Is(err, drive.ErrPending):
		status = http.StatusLocked
	case errors.Is(err, drive.ErrUploadTooLarge):
		status = http.StatusRequestEntityTooLarge
	case drive.OutOfSpace(err):
		status = http.StatusInsufficientStorage
	}
	if status != 0 {
		return httpStatusError{status: status, err: backendError(err)}
	}
	return backendError(err)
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
