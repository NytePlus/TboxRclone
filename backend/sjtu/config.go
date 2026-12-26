package sjtu

import (
	"context"
	"time"

	drive "github.com/nyte/TboxRclone/internal/sjtu"
	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/configstruct"
)

// Resolve identifiers only during setup. Never infer a new binding at runtime.
func configure(ctx context.Context, _ string, m configmap.Mapper, _ fs.ConfigIn) (*fs.ConfigOut, error) {
	opt := Options{Endpoint: defaults.Endpoint, Organization: defaults.OrganizationID}
	if err := configstruct.Set(m, &opt); err != nil {
		return nil, err
	}

	conn := opt.connection()
	dir, err := conn.Discover(ctx, opt.StateDir)
	if err != nil {
		return nil, err
	}
	m.Set("library_id", conn.Library)
	m.Set("space_id", conn.Space)
	m.Set("state_dir", dir)
	return nil, nil
}

func (o *Options) connection() drive.Connection {
	return drive.Connection{
		Endpoint: o.Endpoint, Library: o.Library, Space: o.Space,
		TokenFile: o.TokenFile, UserTokenFile: o.UserTokenFile, Organization: o.Organization,
		RequestTimeout: time.Duration(o.RequestTimeout), ReadRetries: o.ReadRetries,
		ReadRetryDelay: time.Duration(o.ReadRetryDelay), ReadChunkSize: int64(o.ReadChunkSize),
		VerifyConcurrency: o.VerifyConcurrency, TransferRetries: o.TransferRetries,
		TransferRetryDelay: time.Duration(o.TransferRetryDelay), MultipartPartSize: int64(o.MultipartPartSize),
		MultipartConcurrency: o.MultipartConcurrency, MultipartBatchSize: o.MultipartBatchSize,
	}
}
