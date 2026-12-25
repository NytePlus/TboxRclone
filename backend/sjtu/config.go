package sjtu

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/configstruct"
)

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

// Resolve identifiers only during setup. Never infer a new binding at runtime.
func configure(ctx context.Context, _ string, m configmap.Mapper, _ fs.ConfigIn) (*fs.ConfigOut, error) {
	opt := Options{Endpoint: defaults.Endpoint, Organization: defaults.OrganizationID}
	if err := configstruct.Set(m, &opt); err != nil {
		return nil, err
	}
	if opt.UserTokenFile != "" {
		library, space, err := smh.DiscoverPersonal(ctx, opt.Endpoint, opt.UserTokenFile, opt.Organization)
		if err != nil {
			return nil, err
		}
		if (opt.Library != "" && opt.Library != library) || (opt.Space != "" && opt.Space != space) {
			return nil, errors.New("credentials belong to a different account or space")
		}
		opt.Library, opt.Space = library, space
	} else if opt.TokenFile == "" {
		return nil, errors.New("user_token_file or token_file is required")
	}
	c, err := smh.New(opt.Endpoint, opt.Library, opt.Space, opt.TokenFile)
	if err != nil {
		return nil, err
	}
	dir, err := statePath(opt.StateDir, c.Endpoint+"/"+c.Library+"/"+c.Space)
	if err != nil {
		return nil, err
	}
	m.Set("library_id", opt.Library)
	m.Set("space_id", opt.Space)
	m.Set("state_dir", dir)
	return nil, nil
}
