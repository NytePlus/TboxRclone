package sjtu

import (
	"errors"
	"syscall"

	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
)

var (
	ErrPermissionDenied  = errors.New("write or access denied")
	ErrDirNotFound       = errors.New("directory not found")
	ErrObjectNotFound    = errors.New("object not found")
	ErrIsDir             = errors.New("is a directory")
	ErrIsFile            = errors.New("is a file")
	ErrNotAFile          = errors.New("not a regular file")
	ErrDirectoryNotEmpty = errors.New("directory not empty")
	ErrDirExists         = errors.New("destination directory exists")
	ErrCantMove          = errors.New("move disabled")
	ErrPending           = journal.ErrPending
	ErrUploadTooLarge    = journal.ErrUploadTooLarge
)

// Only translate lookup failures. A 404 after a write can be an unknown outcome.
func mapped(err, missing error) error {
	if smh.IsStatus(err, 404) {
		return missing
	}
	if smh.IsStatus(err, 401) || smh.IsStatus(err, 403) {
		return errors.Join(ErrPermissionDenied, err)
	}
	return err
}

func OutOfSpace(err error) bool {
	return errors.Is(err, journal.ErrQuota) || errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}

// StopRetry marks a failure that must not be retried by the caller.
// Mutation also forbids lower-level retries of a possibly dispatched request.
type StopRetry struct {
	Err      error
	Mutation bool
}

func (e *StopRetry) Error() string { return e.Err.Error() }
func (e *StopRetry) Unwrap() error { return e.Err }
func stopRetry(err error) error    { return &StopRetry{Err: err} }
func stopMutation(err error) error { return &StopRetry{Err: err, Mutation: true} }
