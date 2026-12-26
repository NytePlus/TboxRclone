package sjtu

import (
	"context"
	"errors"

	"github.com/nyte/TboxRclone/internal/sjtu/recovery"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
)

// Remove requires the same object version that the caller originally saw.
func (o *Object) Remove(ctx context.Context) error {
	return o.Backend.deleteOne(ctx, o.RemotePath, o)
}

// Rmdir rechecks emptiness under a subtree lease. The server's directory_only
// flag alone does not supply this guarantee.
func (f *Fs) Rmdir(ctx context.Context, dir string) error {
	return f.deleteOne(ctx, dir, nil)
}

// Each VFS traversal step has its own intent and receipt. A nil object
// selects an empty directory. Neither operation may trigger a mutation retry.
func (f *Fs) deleteOne(ctx context.Context, remote string, obj *Object) (err error) {
	defer func() {
		if err != nil {
			err = noMutationRetry(err)
		}
	}()
	if err := f.WriteAllowed(remote); err != nil {
		return err
	}
	if !f.Opt.LabDelete {
		return errors.New("delete requires explicit lab_delete and the single-controlled-client contract")
	}
	p, err := f.FullPath(remote)
	if err != nil {
		return err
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
		if obj.Item.ETag == "" || item.ETag != obj.Item.ETag || item.Size != obj.Item.Size {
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
