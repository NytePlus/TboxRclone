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
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
)

// Connection describes the control and data planes without rclone config types.
type Connection struct {
	Endpoint, Library, Space                                    string
	TokenFile, UserTokenFile, Organization                      string
	RequestTimeout, ReadRetryDelay, TransferRetryDelay          time.Duration
	ReadRetries, TransferRetries                                int
	ReadChunkSize, MultipartPartSize                            int64
	VerifyConcurrency, MultipartConcurrency, MultipartBatchSize int
}

// Discover resolves personal space identifiers only during explicit setup.
func (opt *Connection) Discover(ctx context.Context, stateDir string) (string, error) {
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
	return StatePath(stateDir, c.Scope())
}

func (opt Connection) Connect() (*smh.Client, error) {
	if opt.RequestTimeout <= 0 ||
		opt.ReadRetries < 0 || opt.ReadRetries > defaults.MaxConfiguredRetries || opt.ReadRetryDelay <= 0 ||
		opt.TransferRetries < 0 || opt.TransferRetries > defaults.MaxConfiguredRetries || opt.TransferRetryDelay <= 0 {
		return nil, errors.New("invalid request timeout or retry configuration")
	}
	if opt.MultipartPartSize < defaults.MinMultipartPartSize || opt.MultipartPartSize > defaults.MaxMultipartPartSize ||
		opt.MultipartConcurrency < 1 || opt.MultipartConcurrency > defaults.MaxMultipartWorkers ||
		opt.MultipartBatchSize < 1 || opt.MultipartBatchSize > defaults.MaxMultipartBatchSize {
		return nil, errors.New("invalid multipart configuration")
	}
	if opt.ReadChunkSize < defaults.MinReadChunkSize || opt.ReadChunkSize > defaults.MaxReadChunkSize ||
		opt.VerifyConcurrency < 1 || opt.VerifyConcurrency > defaults.MaxVerifyWorkers {
		return nil, errors.New("invalid read_chunk_size or verify_concurrency")
	}
	c, err := smh.New(opt.Endpoint, opt.Library, opt.Space, opt.TokenFile)
	if err != nil {
		return nil, err
	}
	c.HTTP.Timeout = opt.RequestTimeout
	c.ReadChunkSize, c.VerifyWorkers = opt.ReadChunkSize, opt.VerifyConcurrency
	c.ReadRetries, c.ReadRetryDelay = opt.ReadRetries, opt.ReadRetryDelay
	c.TransferRetries, c.TransferRetryDelay = opt.TransferRetries, opt.TransferRetryDelay
	c.MultipartPartSize, c.MultipartWorkers, c.MultipartBatchSize = opt.MultipartPartSize, opt.MultipartConcurrency, opt.MultipartBatchSize
	if opt.UserTokenFile != "" {
		if err = c.UseUserToken(opt.UserTokenFile, opt.Organization); err != nil {
			return nil, err
		}
	} else if opt.TokenFile == "" {
		return nil, errors.New("token_file or user_token_file is required")
	}

	return c, nil
}

// StatePath isolates durable state by the exact space identity.
func StatePath(dir, scope string) (string, error) {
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
