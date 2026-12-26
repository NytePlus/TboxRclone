package sjtu

import (
	"context"
	"errors"

	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/recovery"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
)

func (f *Drive) Remove(ctx context.Context, p string, item smh.Item) error {
	return f.deleteOne(ctx, p, &item)
}

func (f *Drive) Rmdir(ctx context.Context, p string) error {
	return f.deleteOne(ctx, p, nil)
}

// Each VFS traversal step has its own intent and receipt. A nil object
// selects an empty directory. Neither operation may trigger a mutation retry.
func (f *Drive) deleteOne(ctx context.Context, p string, obj *smh.Item) error {
	if err := f.WriteAllowed(p); err != nil {
		return err
	}
	if !f.LabDelete {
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
			return mapped(err, ErrDirNotFound)
		}
		return mapped(err, ErrObjectNotFound)
	}
	if dir {
		if item.Type != "dir" {
			return ErrIsFile
		}
		children, err := f.Client.List(ctx, p)
		if err != nil {
			return err
		}
		if len(children) != 0 {
			return ErrDirectoryNotEmpty
		}
	} else {
		if !item.IsFile() {
			return ErrNotAFile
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
func (f *Drive) Purge(ctx context.Context, p string) error {
	if !f.LabPurge || !f.LabDelete || !f.LabWrites {
		return errors.Join(ErrPermissionDenied, errors.New("recursive deletion requires lab_writes, lab_delete and lab_purge"))
	}
	// A nested remote may purge its own root. The persisted write boundary
	// and account root must always remain intact.
	if !cloudpath.Descendant(f.WriteBoundary, p) {
		return errors.Join(ErrPermissionDenied, errors.New("cannot purge the write root, account or paths outside it"))
	}
	release, err := f.acquireNative(ctx, AccessRequest{Path: p, Write: true, Tree: true})
	if err != nil {
		return err
	}
	defer release()
	info, err := f.Client.Info(ctx, p)
	if err != nil {
		return mapped(err, ErrDirNotFound)
	}
	if info.Type != "dir" {
		return ErrIsFile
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
