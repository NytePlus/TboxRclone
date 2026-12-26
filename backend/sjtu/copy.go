package sjtu

import (
	"context"
	"errors"
	"os"
	"path"

	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/recovery"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
)

// Only unsupported sources may fall back to download and re-upload.
func (f *Fs) Copy(ctx context.Context, src fs.Object, remote string) (fs.Object, error) {
	old, ok := src.(*Object)
	if !ok || old == nil || old.Backend == nil {
		return nil, fs.ErrorCantCopy
	}
	source, target, err := f.paths(old.Backend, old.RemotePath, remote)
	if err != nil {
		return nil, noMutationRetry(err)
	}
	if !f.sameWriteSpace(old.Backend) {
		return nil, fs.ErrorCantCopy
	}
	item, err := f.copyFile(ctx, old.Backend, source, target, old.Item)
	if err != nil {
		return nil, noMutationRetry(err)
	}
	return &Object{Backend: f, RemotePath: remote, Item: item}, nil
}

// copyFile rechecks the source version while holding both path leases.
func (f *Fs) copyFile(ctx context.Context, src *Fs, source, target string, previous smh.Item) (smh.Item, error) {
	if err := f.checkWrite(target); err != nil {
		return smh.Item{}, err
	}
	if err := src.checkWrite(source); err != nil {
		return smh.Item{}, err
	}
	root, err := f.writeRoot()
	if err != nil || !cloudpath.Descendant(root, source) || !cloudpath.Descendant(root, target) || target == f.cloudRoot() || source == src.cloudRoot() ||
		cloudpath.Key(source) == cloudpath.Key(target) {
		return smh.Item{}, errors.New("copy requires two distinct files below the write root")
	}

	release, err := f.acquireNative(ctx, AccessRequest{Path: source}, AccessRequest{Path: target, Write: true})
	if err != nil {
		return smh.Item{}, err
	}
	defer release()
	current, err := f.Client.Info(ctx, source)
	if err != nil {
		return smh.Item{}, mapped(err, fs.ErrorObjectNotFound)
	}
	if !sameCopySource(current, previous) {
		return smh.Item{}, errors.New("copy source changed or lacks a stable validator")
	}
	overwrite := false
	if dest, e := f.Client.Info(ctx, target); e == nil {
		if dest.Type == "dir" {
			return smh.Item{}, fs.ErrorIsDir
		}
		if !f.Opt.LabOverwrite {
			return smh.Item{}, errors.Join(os.ErrExist, errors.New("copy target exists; lab_overwrite is disabled"))
		}
		if !dest.IsFile() || dest.ETag == "" {
			return smh.Item{}, errors.New("copy target lacks a stable file identity")
		}
		exact, e := f.exactLeaf(ctx, target, dest)
		if e != nil {
			return smh.Item{}, e
		}
		if !exact {
			return smh.Item{}, os.ErrExist
		}
		overwrite = true
	} else if !smh.IsStatus(e, 404) {
		return smh.Item{}, e
	}
	if err = f.mkdirCloudPath(ctx, path.Dir(target)); err != nil {
		return smh.Item{}, err
	}
	if err := f.Client.CopyFile(ctx, source, target, overwrite); err != nil {
		if smh.IsStatus(err, 409) && !errors.Is(err, smh.ErrUnknown) {
			err = errors.Join(os.ErrExist, err)
		}
		return smh.Item{}, err
	}
	item, err := recovery.CopyInfo(ctx, f.Client, target, current.ETag, string(current.CRC64), int64(current.Size))
	if err != nil {
		return smh.Item{}, errors.Join(smh.ErrUnknown, err)
	}
	return item, nil
}

var _ fs.Copier = (*Fs)(nil)
