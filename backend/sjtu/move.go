package sjtu

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"

	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
)

// Move and rename use a single server-side request, even for large files.
func (f *Fs) Move(ctx context.Context, src fs.Object, remote string) (fs.Object, error) {
	o, err := f.move(ctx, src, remote)
	if err != nil {
		return nil, noMutationRetry(err)
	}
	return o, nil
}
func (f *Fs) move(ctx context.Context, src fs.Object, remote string) (fs.Object, error) {
	if err := f.WriteAllowed(remote); err != nil {
		return nil, err
	}
	if !f.Opt.LabMove {
		return nil, fs.ErrorCantMove
	}
	old, ok := src.(*Object)
	if !ok || old == nil || old.Backend == nil {
		return nil, fs.ErrorCantMove
	}
	source, target, err := f.movePaths(old.Backend, old.RemotePath, remote)
	if err != nil {
		return nil, err
	}
	release, err := f.acquireNative(ctx, AccessRequest{source, true, false}, AccessRequest{target, true, false})
	if err != nil {
		return nil, err
	}
	defer release()
	current, err := f.Client.Info(ctx, source)
	if err != nil {
		return nil, mapped(err, fs.ErrorObjectNotFound)
	}
	if !current.IsFile() || old.Item.ETag == "" || current.ETag != old.Item.ETag || current.Size != old.Item.Size {
		return nil, errors.New("move source changed")
	}
	if source == target {
		return src, nil
	}
	overwrite := false
	if dest, e := f.Client.Info(ctx, target); e == nil {
		if dest.Type == "dir" {
			return nil, fs.ErrorIsDir
		}
		if !f.Opt.LabOverwrite {
			return nil, errors.New("move target exists; lab_overwrite is disabled")
		}
		overwrite = true
	} else if !smh.IsStatus(e, 404) {
		return nil, e
	}
	if err = f.mkdirCloudPath(ctx, path.Dir(target)); err != nil {
		return nil, err
	}
	if err = f.Client.Move(ctx, source, target, false, overwrite); err != nil {
		return nil, err
	}
	// rclone needs an Object for the destination. Read its metadata only.
	item, err := f.Client.Info(ctx, target)
	if err != nil {
		return nil, errors.Join(smh.ErrUnknown, err)
	}
	if !item.IsFile() || item.Size != current.Size || (item.Path != nil && !slices.Equal(item.Path, strings.Split(target, "/"))) ||
		(current.CRC64 != "" && item.CRC64 != "" && current.CRC64 != item.CRC64) {
		return nil, errors.Join(smh.ErrUnknown, errors.New("move destination metadata differs from source"))
	}
	return &Object{Backend: f, RemotePath: remote, Item: item}, nil
}
