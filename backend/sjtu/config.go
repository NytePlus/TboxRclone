package sjtu

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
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

	dir, err := opt.discover(ctx)
	if err != nil {
		return nil, err
	}
	m.Set("library_id", opt.Library)
	m.Set("space_id", opt.Space)
	m.Set("state_dir", dir)
	return nil, nil
}

func (opt Options) validate() error {
	if opt.LabPurge && (!opt.LabWrites || !opt.LabDelete) {
		return errors.New("lab_purge requires both lab_writes and lab_delete")
	}
	switch opt.UploadMode {
	case "durable", "simple", "multipart":
	default:
		return errors.New("upload_mode must be durable, simple or multipart")
	}
	if !journal.ValidMode(opt.VerifyMode) {
		return errors.New("verify_mode must be fast or strict")
	}
	if opt.MaxUpload <= 0 || int64(opt.MaxUpload) > defaults.MaxConfiguredUploadBytes {
		return errors.New("max_upload must be between 1 byte and 1 TiB")
	}
	if opt.MaxSpool <= 0 || int64(opt.MaxSpool) > defaults.MaxConfiguredSpoolBytes {
		return errors.New("max_spool must be between 1 byte and 1 PiB")
	}
	if opt.MaxActiveMutations < 1 || opt.MaxActiveMutations > defaults.MaxConfiguredMutations {
		return errors.New("max_active_mutations must be between 1 and 64")
	}

	return nil
}

// discover resolves personal space identifiers only during explicit setup.
func (opt *Options) discover(ctx context.Context) (string, error) {
	if opt.UserTokenFile != "" {
		library, space, err := smh.DiscoverPersonal(ctx, opt.Endpoint, opt.UserTokenFile, opt.Organization)
		if err != nil {
			return "", err
		}
		if (opt.Library != "" && opt.Library != library) || (opt.Space != "" && opt.Space != space) {
			return "", errors.New("credentials belong to a different account or space")
		}
		opt.Library, opt.Space = library, space
	} else if opt.TokenFile == "" {
		return "", errors.New("user_token_file or token_file is required")
	}

	c, err := smh.New(opt.Endpoint, opt.Library, opt.Space, opt.TokenFile)
	if err != nil {
		return "", err
	}
	return statePath(opt.StateDir, c.Scope())
}

func (opt Options) connect() (*smh.Client, error) {
	if opt.RequestTimeout <= 0 ||
		opt.ReadRetries < 0 || opt.ReadRetries > defaults.MaxConfiguredRetries || opt.ReadRetryDelay <= 0 ||
		opt.TransferRetries < 0 || opt.TransferRetries > defaults.MaxConfiguredRetries || opt.TransferRetryDelay <= 0 {
		return nil, errors.New("invalid request timeout or retry configuration")
	}
	if int64(opt.MultipartPartSize) < defaults.MinMultipartPartSize || int64(opt.MultipartPartSize) > defaults.MaxMultipartPartSize ||
		opt.MultipartConcurrency < 1 || opt.MultipartConcurrency > defaults.MaxMultipartWorkers ||
		opt.MultipartBatchSize < 1 || opt.MultipartBatchSize > defaults.MaxMultipartBatchSize {
		return nil, errors.New("invalid multipart configuration")
	}
	if int64(opt.ReadChunkSize) < defaults.MinReadChunkSize || int64(opt.ReadChunkSize) > defaults.MaxReadChunkSize ||
		opt.VerifyConcurrency < 1 || opt.VerifyConcurrency > defaults.MaxVerifyWorkers {
		return nil, errors.New("invalid read_chunk_size or verify_concurrency")
	}
	c, err := smh.New(opt.Endpoint, opt.Library, opt.Space, opt.TokenFile)
	if err != nil {
		return nil, err
	}
	c.HTTP.Timeout = time.Duration(opt.RequestTimeout)
	c.ReadChunkSize, c.VerifyWorkers = int64(opt.ReadChunkSize), opt.VerifyConcurrency
	c.ReadRetries, c.ReadRetryDelay = opt.ReadRetries, time.Duration(opt.ReadRetryDelay)
	c.TransferRetries, c.TransferRetryDelay = opt.TransferRetries, time.Duration(opt.TransferRetryDelay)
	c.MultipartPartSize, c.MultipartWorkers, c.MultipartBatchSize = int64(opt.MultipartPartSize), opt.MultipartConcurrency, opt.MultipartBatchSize
	if opt.UserTokenFile != "" {
		if err = c.UseUserToken(opt.UserTokenFile, opt.Organization); err != nil {
			return nil, err
		}
	} else if opt.TokenFile == "" {
		return nil, errors.New("token_file or user_token_file is required")
	}

	return c, nil
}

// statePath isolates durable state by the exact space identity.
func statePath(dir, scope string) (string, error) {
	if dir != "" {
		if !filepath.IsAbs(dir) {
			return "", errors.New("state_dir must be absolute")
		}
		return dir, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "TboxRclone", "state", fmt.Sprintf("%x", sha256.Sum256([]byte(scope)))), nil
}
