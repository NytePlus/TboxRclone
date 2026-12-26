package sjtu

import (
	"context"
	"fmt"
	"io"
	"path"

	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/fserrors"
)

// List returns all immediate children or an explicit pagination error.
func (f *Fs) List(ctx context.Context, dir string) (fs.DirEntries, error) {
	p, e := f.FullPath(dir)
	if e != nil {
		return nil, e
	}
	release, e := f.AcquireFile(p, false)
	if e != nil {
		return nil, e
	}
	defer release()
	if e = journal.CheckPending(f.Opt.StateDir, f.Client.Scope(), p); e != nil {
		return nil, e
	}
	items, e := f.Client.List(ctx, p)
	if e != nil {
		return nil, mapped(e, fs.ErrorDirNotFound)
	}

	out := make(fs.DirEntries, 0, len(items))
	for _, i := range items {
		remote := path.Join(dir, f.Opt.Enc.ToStandardName(i.Name))
		if i.Type == "dir" {
			out = append(out, fs.NewDir(remote, i.Modified).SetID(i.Inode))
		} else if i.IsFile() {
			out = append(out, &Object{f, remote, i})
		} else {
			return nil, fmt.Errorf("unsupported entry type %q", i.Type)
		}
	}
	return out, nil
}

// NewObject captures the current content validator.
func (f *Fs) NewObject(ctx context.Context, remote string) (fs.Object, error) {
	p, e := f.FullPath(remote)
	if e != nil {
		return nil, e
	}
	i, e := f.Client.Info(ctx, p)
	if e != nil {
		return nil, mapped(e, fs.ErrorObjectNotFound)
	}
	if i.Type == "dir" {
		return nil, fs.ErrorIsDir
	}
	if !i.IsFile() {
		return nil, fs.ErrorNotAFile
	}

	return &Object{f, remote, i}, nil
}

// openRange holds the read lease until the caller closes the returned reader.
func (f *Fs) openRange(ctx context.Context, p string, item smh.Item, start, length int64) (io.ReadCloser, error) {
	release, e := f.AcquireFile(p, false)
	if e != nil {
		return nil, fserrors.NoRetryError(e)
	}
	if e = journal.CheckPending(f.Opt.StateDir, f.Client.Scope(), p); e != nil {
		release()
		return nil, fserrors.NoRetryError(e)
	}
	r, e := f.Client.Open(ctx, p, item, start, length)
	if e != nil {
		release()
		return nil, e
	}
	return &ownedReader{ReadCloser: r, release: release}, nil
}

// rootIsFile allows a missing root to be created by a later write.
func (f *Fs) rootIsFile(ctx context.Context) (bool, error) {
	root := f.cloudRoot()
	if root == "" {
		return false, nil
	}
	item, err := f.Client.Info(ctx, root)
	if smh.IsStatus(err, 404) {
		return false, nil
	}
	return err == nil && item.Type != "dir", err
}
