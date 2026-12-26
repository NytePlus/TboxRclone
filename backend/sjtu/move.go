package sjtu

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"

	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
)

func (f *Fs) Move(ctx context.Context, src fs.Object, remote string) (fs.Object, error) {
	old, ok := src.(*Object)
	if !ok || old == nil || old.Backend == nil {
		return nil, noMutationRetry(fs.ErrorCantMove)
	}
	source, target, err := f.paths(old.Backend, old.RemotePath, remote)
	if err != nil {
		return nil, noMutationRetry(err)
	}
	item, err := f.moveFile(ctx, old.Backend, source, target, old.Item)
	if err != nil {
		return nil, noMutationRetry(err)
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
		err = f.moveDirectory(ctx, old, source, target)
	}
	if err == fs.ErrorDirExists && src == f && srcRemote == "" && dstRemote == "" {
		return err
	}
	return noMutationRetry(err)
}

// moveFile returns the original metadata for a self-move, after checking the source.
func (f *Fs) moveFile(ctx context.Context, src *Fs, source, target string, previous smh.Item) (smh.Item, error) {
	if err := f.checkWrite(target); err != nil {
		return smh.Item{}, err
	}
	if !f.Opt.LabMove {
		return smh.Item{}, fs.ErrorCantMove
	}
	if err := f.checkMove(src, source, target); err != nil {
		return smh.Item{}, err
	}
	release, err := f.acquireNative(ctx, AccessRequest{source, true, false}, AccessRequest{target, true, false})
	if err != nil {
		return smh.Item{}, err
	}
	defer release()
	current, err := f.Client.Info(ctx, source)
	if err != nil {
		return smh.Item{}, mapped(err, fs.ErrorObjectNotFound)
	}
	if !sameVersion(current, previous) {
		return smh.Item{}, errors.New("move source changed")
	}
	if source == target {
		return previous, nil
	}
	overwrite := false
	if dest, e := f.Client.Info(ctx, target); e == nil {
		if dest.Type == "dir" {
			return smh.Item{}, fs.ErrorIsDir
		}
		if !f.Opt.LabOverwrite {
			return smh.Item{}, errors.New("move target exists; lab_overwrite is disabled")
		}
		overwrite = true
	} else if !smh.IsStatus(e, 404) {
		return smh.Item{}, e
	}
	if err = f.mkdirCloudPath(ctx, path.Dir(target)); err != nil {
		return smh.Item{}, err
	}
	if err = f.Client.Move(ctx, source, target, false, overwrite); err != nil {
		return smh.Item{}, err
	}
	// Verify the destination against the source metadata without a content read.
	item, err := f.Client.Info(ctx, target)
	if err != nil {
		return smh.Item{}, errors.Join(smh.ErrUnknown, err)
	}
	if !item.IsFile() || item.Size != current.Size || (item.Path != nil && !slices.Equal(item.Path, strings.Split(target, "/"))) ||
		(current.CRC64 != "" && item.CRC64 != "" && current.CRC64 != item.CRC64) {
		return smh.Item{}, errors.Join(smh.ErrUnknown, errors.New("move destination metadata differs from source"))
	}
	return item, nil
}

// moveDirectory submits one native move for the entire tree.
func (f *Fs) moveDirectory(ctx context.Context, src *Fs, source, target string) error {
	if err := f.checkWrite(target); err != nil {
		return err
	}
	if !f.Opt.LabMove {
		return errors.New("directory move requires lab_move; whole-tree fallback is disabled")
	}
	if err := f.checkMove(src, source, target); err != nil {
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
	// Ensure only cloud ancestors: the target itself is already reserved.
	if err = f.mkdirCloudPath(ctx, path.Dir(target)); err != nil {
		return err
	}
	return f.Client.Move(ctx, source, target, true, false)
}

var _ fs.Mover = (*Fs)(nil)
var _ fs.DirMover = (*Fs)(nil)
