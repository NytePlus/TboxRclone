package sjtu

import (
	"context"
	"errors"

	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/recovery"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
)

func (o *Object) Remove(ctx context.Context) error {
	p, err := o.Backend.FullPath(o.RemotePath)
	if err == nil {
		err = o.Backend.deleteOne(ctx, p, &o.Item)
	}
	return noMutationRetry(err)
}

func (f *Fs) Rmdir(ctx context.Context, dir string) error {
	p, err := f.FullPath(dir)
	if err == nil {
		err = f.deleteOne(ctx, p, nil)
	}
	return noMutationRetry(err)
}

// Never return ErrorCantPurge. That would trigger per-file deletion.
func (f *Fs) Purge(ctx context.Context, dir string) error {
	p, err := f.FullPath(dir)
	if err == nil {
		err = f.purgeDirectory(ctx, p)
	}
	return noMutationRetry(err)
}

// Each VFS traversal step has its own intent and receipt. A nil object
// selects an empty directory. Neither operation may trigger a mutation retry.
func (f *Fs) deleteOne(ctx context.Context, p string, obj *smh.Item) error {
	if err := f.checkWrite(p); err != nil {
		return err
	}
	if !f.Opt.LabDelete {
		return errors.New("delete requires explicit lab_delete and the single-controlled-client contract")
	}
	dir := obj == nil
	release, err := f.AcquirePath(p, true, dir)
	if err != nil {
		return err
	}
	defer release()
	session, err := f.BeginMutation(ctx)
	if err != nil {
		return err
	}
	defer session.Close()
	s := session.Store
	if err := s.PendingSubtree(session.Scope, p); err != nil {
		return err
	}
	item, err := f.Client.Info(ctx, p)
	if err != nil {
		if dir {
			return mapped(err, fs.ErrorDirNotFound)
		}
		return mapped(err, fs.ErrorObjectNotFound)
	}
	if dir {
		if item.Type != "dir" {
			return fs.ErrorIsFile
		}
		children, err := f.Client.List(ctx, p)
		if err != nil {
			return err
		}
		if len(children) != 0 {
			return fs.ErrorDirectoryNotEmpty
		}
	} else {
		if !item.IsFile() {
			return fs.ErrorNotAFile
		}
		if !sameVersion(item, *obj) {
			return errors.New("delete target changed; refresh object before deleting")
		}
	}
	r, err := s.BeginDelete(ctx, session.Scope, p, dir, item.ETag, int64(item.Size))
	if err != nil {
		return err
	}
	result, err := f.Client.Trash(ctx, p, dir, func(id smh.Identifier) error {
		r.TaskID = string(id)
		return s.Save(r)
	})
	return recovery.FinishDelete(s, r, result, err)
}

// Purge is a single recursive trash request with a recycle retention check.
func (f *Fs) purgeDirectory(ctx context.Context, p string) error {
	if !f.Opt.LabPurge || !f.Opt.LabDelete || !f.Opt.LabWrites {
		return errors.Join(fs.ErrorPermissionDenied, errors.New("recursive deletion requires lab_writes, lab_delete and lab_purge"))
	}
	// A nested remote may purge its own root. The persisted write boundary
	// and account root must always remain intact.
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
