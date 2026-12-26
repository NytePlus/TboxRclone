package sjtu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"

	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/nyte/TboxRclone/internal/sjtu/transfer"
	"github.com/rclone/rclone/fs"
)

func (f *Fs) streamCandidate(size int64) bool {
	if size <= 0 || size > int64(f.Opt.MaxUpload) {
		return false
	}
	return f.Opt.UploadMode == "multipart" || f.Opt.UploadMode == "simple" && size <= defaults.SimpleUploadThreshold
}

// Only a pre-existing target can fall back to durable upload. No input
// has been consumed and no remote mutation dispatched at that point.
func (f *Fs) streamNewFile(ctx context.Context, session *MutationSession, p string, size int64, in io.Reader, phase func(string)) (smh.Item, bool, error) {
	s := session.Store
	if !cloudpath.Descendant(s.WriteRoot, p) {
		return smh.Item{}, true, noMutationRetry(fs.ErrorPermissionDenied)
	}
	if err := s.PendingSubtree(session.Scope, p); err != nil {
		return smh.Item{}, true, noMutationRetry(err)
	}
	if _, err := f.Client.Info(ctx, p); err == nil {
		return smh.Item{}, false, nil
	} else if !smh.IsStatus(err, 404) {
		return smh.Item{}, true, noMutationRetry(err)
	}
	if err := f.mkdirCloudPath(ctx, path.Dir(p)); err != nil {
		return smh.Item{}, true, noMutationRetry(err)
	}
	r, err := s.BeginStream(ctx, session.Scope, p, f.Opt.UploadMode, size)
	if err != nil {
		return smh.Item{}, true, noMutationRetry(err)
	}
	phase("transfer_verify")
	if err = transfer.Stream(ctx, s, f.Client, r, in); err != nil {
		if smh.IsStatus(err, 409) {
			err = errors.Join(os.ErrExist, err)
		}
		return smh.Item{}, true, noMutationRetry(fmt.Errorf("stream operation %s (%s), no local payload: %w", r.ID, r.State, err))
	}

	phase("final_info")
	item, err := f.Client.Info(ctx, p)
	if err != nil {
		return smh.Item{}, true, noMutationRetry(err)
	}
	return item, true, nil
}
