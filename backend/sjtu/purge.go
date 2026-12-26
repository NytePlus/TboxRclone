package sjtu

import (
	"context"
	"errors"

	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/rclone/rclone/fs"
)

// Purge is the explicit recursive operation. Never return ErrorCantPurge:
// operations.Purge would immediately fall back to per-file deletions.
func (f *Fs) Purge(ctx context.Context, dir string) error {
	if err := f.purge(ctx, dir); err != nil {
		return noMutationRetry(err)
	}
	return nil
}

func (f *Fs) purge(ctx context.Context, dir string) error {
	if !f.Opt.LabPurge || !f.Opt.LabDelete || !f.Opt.LabWrites {
		return errors.Join(fs.ErrorPermissionDenied, errors.New("recursive deletion requires lab_writes, lab_delete and lab_purge"))
	}
	p, err := f.FullPath(dir)
	if err != nil {
		return err
	}
	// An empty dir means the root of this Fs. A descendant Fs may be
	// purged, but the account and the persisted write boundary never may.
	if !cloudpath.Descendant(f.WriteBoundary, p) {
		return errors.Join(fs.ErrorPermissionDenied, errors.New("cannot purge the write root, account or paths outside it"))
	}
	release, err := f.acquireNative(ctx, AccessRequest{Path: p, Write: true, Tree: true})
	if err != nil {
		return err
	}
	defer release()
	info, err := f.Client.Info(ctx, p)
	if err != nil {
		return mapped(err, fs.ErrorDirNotFound)
	}
	if info.Type != "dir" {
		return fs.ErrorIsFile
	}
	exact, err := f.exactLeaf(ctx, p, info)
	if err != nil {
		return err
	}
	if !exact {
		return errors.New("refusing to purge a directory with different spelling")
	}
	if err = f.Client.CheckRecycle(ctx); err != nil {
		return err
	}
	_, err = f.Client.TrashDirectory(ctx, p)
	return err
}

var _ fs.Purger = (*Fs)(nil)
