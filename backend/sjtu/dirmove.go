package sjtu

import (
	"context"
	"errors"
	"path"
	"strings"

	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
)

// DirMove submits one whole-tree move without walking or copying the tree.
// rclone falls back to file moves on bare ErrorDirExists or ErrorCantDirMove.
// Wrap failures for distinct paths while preserving errors.Is and the root
// self-move sentinel required by rclone's DirMover contract.
func (f *Fs) DirMove(ctx context.Context, src fs.Fs, srcRemote, dstRemote string) error {
	if err := f.dirMove(ctx, src, srcRemote, dstRemote); err != nil {
		if err == fs.ErrorDirExists && src == f && srcRemote == "" && dstRemote == "" {
			return err
		}
		return noMutationRetry(err)
	}
	return nil
}
func (f *Fs) dirMove(ctx context.Context, src fs.Fs, srcRemote, dstRemote string) error {
	if err := f.WriteAllowed(dstRemote); err != nil {
		return err
	}
	if !f.Opt.LabMove {
		return errors.New("directory move requires lab_move; whole-tree fallback is disabled")
	}
	old, ok := src.(*Fs)
	if !ok || old == nil {
		return errors.New("directory move requires the same backend")
	}
	source, target, err := f.movePaths(old, srcRemote, dstRemote)
	if err != nil {
		return err
	}
	srcKey, dstKey := cloudpath.Key(source), cloudpath.Key(target)
	if strings.HasPrefix(srcKey, dstKey+"/") || strings.HasPrefix(dstKey, srcKey+"/") {
		return errors.New("directory move source and destination overlap")
	}
	release, err := f.acquireNative(ctx, AccessRequest{source, true, true}, AccessRequest{target, true, true})
	if err != nil {
		return err
	}
	defer release()
	info, err := f.Client.Info(ctx, source)
	if err != nil {
		return mapped(err, fs.ErrorDirNotFound)
	}
	if info.Type != "dir" {
		return fs.ErrorIsFile
	}
	if source == target {
		return fs.ErrorDirExists
	}
	if _, err = f.Client.Info(ctx, target); err == nil {
		return fs.ErrorDirExists
	} else if !smh.IsStatus(err, 404) {
		return err
	}
	// Ensure only cloud ancestors: dstRemote may be empty when moving to the
	// Fs root, which is already exclusively reserved by this operation.
	if err = f.mkdirCloudPath(ctx, path.Dir(target)); err != nil {
		return err
	}
	return f.Client.Move(ctx, source, target, true, false)
}
