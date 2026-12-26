package sjtu

import (
	"context"
	"fmt"
	"io"
	"mime"
	"strings"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/hash"
)

func (o *Object) Fs() fs.Info    { return o.Backend }
func (o *Object) Remote() string { return o.RemotePath }
func (o *Object) String() string {
	if o == nil {
		return "<nil>"
	}
	return o.RemotePath
}
func (o *Object) Size() int64                                     { return int64(o.Item.Size) }
func (o *Object) ModTime(context.Context) time.Time               { return o.Item.Modified }
func (o *Object) Storable() bool                                  { return true }
func (o *Object) Hash(context.Context, hash.Type) (string, error) { return "", hash.ErrUnsupported }
func (o *Object) SetModTime(context.Context, time.Time) error     { return fs.ErrorCantSetModTime }

// MimeType uses only metadata captured by List, NewObject or Update. A generic
// binary value provides no useful hint, so let rclone consult the filename.
func (o *Object) MimeType(context.Context) string {
	if o == nil {
		return ""
	}
	raw := string(o.Item.ContentType)
	if raw != "" && !strings.ContainsAny(raw, "\r\n\x00") {
		media, params, err := mime.ParseMediaType(raw)
		major, minor, ok := strings.Cut(media, "/")
		if err == nil && ok && major != "" && minor != "" && !strings.Contains(media, "*") && media != "application/octet-stream" {
			if formatted := mime.FormatMediaType(media, params); formatted != "" {
				return formatted
			}
		}
	}
	return fs.MimeTypeFromName(o.Remote())
}

// Open rejects unsupported mandatory options and invalid or unbound ranges.
func (o *Object) Open(ctx context.Context, options ...fs.OpenOption) (io.ReadCloser, error) {
	start, length := int64(0), int64(-1)
	for _, opt := range options {
		switch v := opt.(type) {
		case *fs.RangeOption:
			start, length = v.Decode(o.Size())
		case *fs.SeekOption:
			start = v.Offset
		default:
			if opt.Mandatory() {
				return nil, fmt.Errorf("unsupported open option %T", opt)
			}
		}
	}
	p, e := o.Backend.FullPath(o.RemotePath)
	if e != nil {
		return nil, e
	}

	r, err := o.Backend.drive().Open(ctx, p, o.Item, start, length)
	return r, backendError(err)
}

type uploadSizeKey struct {
	owner  *Fs
	remote string
}

// WithUploadSizeHint scopes a declared size to one backend and remote. The
// spool still rejects both short and excess input before confirmation.
func (f *Fs) WithUploadSizeHint(ctx context.Context, remote string, size int64) context.Context {
	if size < 0 {
		return ctx
	}
	return context.WithValue(ctx, uploadSizeKey{f, remote}, size)
}

// Update resolves the rclone size hint before handing the stream to the drive.
func (o *Object) Update(ctx context.Context, in io.Reader, src fs.ObjectInfo, options ...fs.OpenOption) error {
	f := o.Backend
	p, err := f.FullPath(o.RemotePath)
	if err != nil {
		return err
	}
	size := src.Size()
	if size < 0 {
		if hint, ok := ctx.Value(uploadSizeKey{f, o.RemotePath}).(int64); ok {
			size = hint
		}
	}

	d := f.drive()
	d.Logf = func(format string, args ...any) { fs.Infof(o, format, args...) }
	item, err := d.Upload(ctx, p, in, size)
	if err != nil {
		return uploadError(err)
	}
	o.Item = item
	return nil
}

var _ fs.Fs = (*Fs)(nil)
var _ fs.Object = (*Object)(nil)
var _ fs.MimeTyper = (*Object)(nil)
var _ fs.PutStreamer = (*Fs)(nil)
