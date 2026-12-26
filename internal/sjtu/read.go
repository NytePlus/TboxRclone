package sjtu

import (
	"context"
	"io"

	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
)

func (f *Drive) List(ctx context.Context, p string) ([]smh.Item, error) {
	release, e := f.AcquireFile(p, false)
	if e != nil {
		return nil, e
	}
	defer release()
	if e = journal.CheckPending(f.StateDir, f.Client.Scope(), p); e != nil {
		return nil, e
	}
	items, e := f.Client.List(ctx, p)
	if e != nil {
		return nil, mapped(e, ErrDirNotFound)
	}

	return items, nil
}

func (f *Drive) File(ctx context.Context, p string) (smh.Item, error) {
	i, e := f.Client.Info(ctx, p)
	if e != nil {
		return smh.Item{}, mapped(e, ErrObjectNotFound)
	}
	if i.Type == "dir" {
		return smh.Item{}, ErrIsDir
	}
	if !i.IsFile() {
		return smh.Item{}, ErrNotAFile
	}

	return i, nil
}

// Open holds the read lease until the caller closes the returned reader.
func (f *Drive) Open(ctx context.Context, p string, item smh.Item, start, length int64) (io.ReadCloser, error) {
	release, e := f.AcquireFile(p, false)
	if e != nil {
		return nil, stopRetry(e)
	}
	if e = journal.CheckPending(f.StateDir, f.Client.Scope(), p); e != nil {
		release()
		return nil, stopRetry(e)
	}
	r, e := f.Client.Open(ctx, p, item, start, length)
	if e != nil {
		release()
		return nil, e
	}
	return &ownedReader{ReadCloser: r, release: release}, nil
}

// RootIsFile allows a missing root to be created by a later write.
func (f *Drive) RootIsFile(ctx context.Context) (bool, error) {
	if f.Root == "" {
		return false, nil
	}
	item, err := f.Client.Info(ctx, f.Root)
	if smh.IsStatus(err, 404) {
		return false, nil
	}
	return err == nil && item.Type != "dir", err
}

func (f *Drive) Usage(ctx context.Context) (smh.SpaceUsage, error) {
	usage, err := f.Client.Usage(ctx)
	return usage, mapped(err, ErrDirNotFound)
}
