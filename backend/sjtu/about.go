package sjtu

import (
	"context"

	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
)

// About reports only values the configured space actually supplied.
func (f *Fs) About(ctx context.Context) (*fs.Usage, error) {
	usage, err := f.Client.Usage(ctx)
	if err != nil {
		return nil, mapped(err, fs.ErrorDirNotFound)
	}
	value := func(n *smh.Int64) *int64 {
		if n == nil {
			return nil
		}
		return fs.NewUsageValue(int64(*n))
	}
	return &fs.Usage{Total: value(usage.Total), Used: value(usage.Used), Free: value(usage.Free)}, nil
}

var _ fs.Abouter = (*Fs)(nil)
