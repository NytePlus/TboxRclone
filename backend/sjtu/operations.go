package sjtu

import (
	"context"
	"errors"

	drive "github.com/nyte/TboxRclone/internal/sjtu"
	"github.com/rclone/rclone/fs"
)

func (f *Fs) Mkdir(ctx context.Context, dir string) error {
	p, err := f.FullPath(dir)
	if err != nil {
		return err
	}
	return backendError(f.drive().Mkdir(ctx, p))
}

func (o *Object) Remove(ctx context.Context) error {
	p, err := o.Backend.FullPath(o.RemotePath)
	if err == nil {
		err = o.Backend.drive().Remove(ctx, p, o.Item)
	}
	return noMutationRetry(backendError(err))
}

func (f *Fs) Rmdir(ctx context.Context, dir string) error {
	p, err := f.FullPath(dir)
	if err == nil {
		err = f.drive().Rmdir(ctx, p)
	}
	return noMutationRetry(backendError(err))
}

// Never return ErrorCantPurge. That would trigger per-file deletion.
func (f *Fs) Purge(ctx context.Context, dir string) error {
	p, err := f.FullPath(dir)
	if err == nil {
		err = f.drive().Purge(ctx, p)
	}
	return noMutationRetry(backendError(err))
}

func (f *Fs) paths(src *Fs, from, to string) (string, string, error) {
	source, err := src.FullPath(from)
	if err != nil {
		return "", "", err
	}
	target, err := f.FullPath(to)
	return source, target, err
}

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
	item, err := f.drive().Copy(ctx, old.Backend.drive(), source, target, old.Item)
	if err == drive.ErrIncompatibleCopy {
		return nil, fs.ErrorCantCopy
	}
	if err != nil {
		return nil, noMutationRetry(backendError(err))
	}
	return &Object{Backend: f, RemotePath: remote, Item: item}, nil
}

func (f *Fs) Move(ctx context.Context, src fs.Object, remote string) (fs.Object, error) {
	old, ok := src.(*Object)
	if !ok || old == nil || old.Backend == nil {
		return nil, noMutationRetry(fs.ErrorCantMove)
	}
	source, target, err := f.paths(old.Backend, old.RemotePath, remote)
	if err != nil {
		return nil, noMutationRetry(err)
	}
	item, err := f.drive().Move(ctx, old.Backend.drive(), source, target, old.Item)
	if err != nil {
		return nil, noMutationRetry(backendError(err))
	}
	if source == target {
		return src, nil
	}
	return &Object{Backend: f, RemotePath: remote, Item: item}, nil
}

// A bare ErrorDirExists allows rclone to fall back to individual moves.
// Only the root self-move uses the unwrapped DirMover sentinel.
func (f *Fs) DirMove(ctx context.Context, src fs.Fs, srcRemote, dstRemote string) error {
	old, ok := src.(*Fs)
	if !ok || old == nil {
		return noMutationRetry(errors.New("directory move requires the same backend"))
	}
	source, target, err := f.paths(old, srcRemote, dstRemote)
	if err == nil {
		err = backendError(f.drive().DirMove(ctx, old.drive(), source, target))
	}
	if err == fs.ErrorDirExists && src == f && srcRemote == "" && dstRemote == "" {
		return err
	}
	return noMutationRetry(err)
}

var _ fs.Copier = (*Fs)(nil)
var _ fs.Mover = (*Fs)(nil)
var _ fs.DirMover = (*Fs)(nil)
var _ fs.Purger = (*Fs)(nil)
