package sjtu

import (
	"context"
	"errors"
	"os"
	"path"

	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/recovery"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
)

// ErrIncompatibleCopy is returned only before dispatch.
var ErrIncompatibleCopy = errors.New("incompatible copy source")

// Copy rechecks the source version while holding both path leases.
func (f *Drive) Copy(ctx context.Context, src *Drive, source, target string, previous smh.Item) (smh.Item, error) {
	if !f.sameWriteSpace(src) {
		return smh.Item{}, ErrIncompatibleCopy
	}
	if err := f.WriteAllowed(target); err != nil {
		return smh.Item{}, err
	}
	if err := src.WriteAllowed(source); err != nil {
		return smh.Item{}, err
	}
	root, err := f.writeRoot()
	if err != nil || !cloudpath.Descendant(root, source) || !cloudpath.Descendant(root, target) || target == f.Root || source == src.Root ||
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
		return smh.Item{}, mapped(err, ErrObjectNotFound)
	}
	if !sameCopySource(current, previous) {
		return smh.Item{}, errors.New("copy source changed or lacks a stable validator")
	}
	overwrite := false
	if dest, e := f.Client.Info(ctx, target); e == nil {
		if dest.Type == "dir" {
			return smh.Item{}, ErrIsDir
		}
		if !f.LabOverwrite {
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
