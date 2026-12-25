package sjtu

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/recovery"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/fserrors"
)

// Copy may return ErrorCantCopy only before dispatch, since rclone interprets
// that sentinel as permission to download and re-upload the file.
func (f *Fs) Copy(ctx context.Context, src fs.Object, remote string) (fs.Object, error) {
	old, ok := src.(*Object)
	if !ok || old == nil || old.Backend == nil || !f.canCopyFrom(old.Backend) {
		return nil, fs.ErrorCantCopy
	}
	o, err := f.copyFile(ctx, old, remote)
	if err != nil {
		return nil, noMutationRetry(err)
	}
	return o, nil
}

func noMutationRetry(err error) error {
	return fserrors.NoRetryError(fserrors.NoLowLevelRetryError(err))
}

func (f *Fs) canCopyFrom(src *Fs) bool {
	if !f.Opt.LabWrites || !src.Opt.LabWrites || f.Client == nil || src.Client == nil ||
		f.Client.Endpoint != src.Client.Endpoint || f.Client.Library != src.Client.Library ||
		f.Client.Space != src.Client.Space || f.Opt.StateDir != src.Opt.StateDir ||
		f.Opt.Enc != src.Opt.Enc {
		return false
	}
	root, err := f.writeRoot()
	other, otherErr := src.writeRoot()
	return err == nil && otherErr == nil && root != "" && root == other
}

func (f *Fs) copyFile(ctx context.Context, old *Object, remote string) (fs.Object, error) {
	if err := f.WriteAllowed(remote); err != nil {
		return nil, err
	}
	if err := old.Backend.WriteAllowed(old.RemotePath); err != nil {
		return nil, err
	}
	source, err := old.Backend.FullPath(old.RemotePath)
	if err != nil {
		return nil, err
	}
	target, err := f.FullPath(remote)
	if err != nil {
		return nil, err
	}
	root, err := f.writeRoot()
	if err != nil || !cloudpath.Descendant(root, source) || !cloudpath.Descendant(root, target) || remote == "" || old.RemotePath == "" ||
		cloudpath.Key(source) == cloudpath.Key(target) {
		return nil, errors.New("copy requires two distinct files below the write root")
	}

	release, err := f.AcquirePaths(AccessRequest{Path: source}, AccessRequest{Path: target, Write: true})
	if err != nil {
		return nil, err
	}
	defer release()
	session, err := f.BeginMutation(ctx)
	if err != nil {
		return nil, err
	}
	defer session.Close()
	for _, p := range []string{source, target} {
		if err = session.Store.PendingSubtree(session.Scope, p); err != nil {
			return nil, err
		}
	}

	current, err := f.Client.Info(ctx, source)
	if err != nil {
		return nil, mapped(err, fs.ErrorObjectNotFound)
	}
	if !current.IsFile() || current.ETag == "" || strings.HasPrefix(current.ETag, "W/") ||
		current.ETag != old.Item.ETag || current.Size != old.Item.Size ||
		(old.Item.CRC64 != "" && current.CRC64 != old.Item.CRC64) ||
		(old.Item.CAS != "" && current.CAS != old.Item.CAS) || (old.Item.Inode != "" && current.Inode != old.Item.Inode) {
		return nil, errors.New("copy source changed or lacks a stable validator")
	}
	overwrite := false
	if dest, e := f.Client.Info(ctx, target); e == nil {
		if dest.Type == "dir" {
			return nil, fs.ErrorIsDir
		}
		if !f.Opt.LabOverwrite {
			return nil, errors.Join(os.ErrExist, errors.New("copy target exists; lab_overwrite is disabled"))
		}
		if !dest.IsFile() || dest.ETag == "" {
			return nil, errors.New("copy target lacks a stable file identity")
		}
		exact, e := f.exactLeaf(ctx, target, dest)
		if e != nil {
			return nil, e
		}
		if !exact {
			return nil, os.ErrExist
		}
		overwrite = true
	} else if !smh.IsStatus(e, 404) {
		return nil, e
	}
	if err = f.mkdirCloudPath(ctx, path.Dir(target)); err != nil {
		return nil, err
	}
	s := session.Store
	r, err := s.BeginCopy(ctx, session.Scope, source, target, current.ETag, string(current.CRC64), int64(current.Size), overwrite)
	if err != nil {
		return nil, err
	}
	sub, submitErr := f.Client.CopyFile(ctx, source, target, overwrite)
	item, err := recovery.FinishRemote(ctx, s, f.Client, r, sub, submitErr)
	if err != nil {
		if smh.IsStatus(err, 409) {
			err = errors.Join(os.ErrExist, err)
		}
		return nil, fmt.Errorf("copy operation %s (%s): %w", r.ID, r.State, err)
	}
	return &Object{Backend: f, RemotePath: remote, Item: item}, nil
}

var _ fs.Copier = (*Fs)(nil)
