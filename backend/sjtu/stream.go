package sjtu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"

	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/nyte/TboxRclone/internal/sjtu/transfer"
	"github.com/rclone/rclone/fs"
)

func (o *Object) streamCandidate(size int64) bool {
	opt := o.Backend.Opt
	if size <= 0 || size > int64(opt.MaxUpload) {
		return false
	}
	return opt.UploadMode == "multipart" || opt.UploadMode == "simple" && size <= defaults.SimpleUploadThreshold
}

// streamNewFile returns handled=false only for a pre-existing target, before
// any input or mutation. Existing objects retain the durable overwrite path.
func (o *Object) streamNewFile(ctx context.Context, session *MutationSession, p string, size int64, in io.Reader, src fs.ObjectInfo, phase func(string)) (bool, error) {
	f := o.Backend
	s := session.Store
	if !cloudpath.Descendant(s.WriteRoot, p) {
		return true, noMutationRetry(fs.ErrorPermissionDenied)
	}
	if err := s.PendingSubtree(session.Scope, p); err != nil {
		if errors.Is(err, journal.ErrPending) {
			err = httpStatusError{status: http.StatusLocked, err: err}
		}
		return true, noMutationRetry(err)
	}
	if _, err := f.Client.Info(ctx, p); err == nil {
		return false, nil
	} else if !smh.IsStatus(err, 404) {
		return true, noMutationRetry(err)
	}
	if err := f.mkdirCloudPath(ctx, path.Dir(p)); err != nil {
		return true, noMutationRetry(err)
	}
	r, err := s.BeginStream(ctx, session.Scope, p, f.Opt.UploadMode, size)
	if err != nil {
		return true, noMutationRetry(err)
	}
	phase("transfer_verify")
	if err = transfer.Stream(ctx, s, f.Client, r, src, in); err != nil {
		if smh.IsStatus(err, http.StatusConflict) {
			err = errors.Join(os.ErrExist, err)
		}
		return true, noMutationRetry(fmt.Errorf("stream operation %s (%s), no local payload: %w", r.ID, r.State, err))
	}
	phase("final_info")
	o.Item, err = f.Client.Info(ctx, p)
	if err != nil {
		return true, noMutationRetry(err)
	}
	return true, nil
}
