package sjtu

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/nyte/TboxRclone/internal/durablefile"
	"github.com/nyte/TboxRclone/internal/localfile"
	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/ownership"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
)

const writeRootFile = "write-root"

// claimWriteRoot binds a state directory to the first explicit remote root
// that enables writes. rclone may later construct descendant or account-root
// Fs values internally; they inherit this boundary instead of widening it.
func claimWriteRoot(stateDir, candidate string) (string, error) {
	if !filepath.IsAbs(stateDir) {
		return "", errors.New("state directory must be absolute")
	}
	if candidate != "" && smh.ValidatePath(candidate) != nil {
		return "", errors.New("invalid configured remote write root")
	}
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return "", err
	}
	st, err := os.Lstat(stateDir)
	if err != nil || !localfile.PrivateDir(stateDir, st) {
		return "", errors.New("state directory must be a private directory (0700)")
	}
	name := filepath.Join(stateDir, writeRootFile)
	for {
		data, readErr := os.ReadFile(name)
		if readErr == nil {
			root := strings.TrimSpace(string(data))
			if !smh.PathWithinRoot(root, root) {
				return "", errors.New("invalid persisted remote write root")
			}
			if candidate != "" && !smh.PathWithinRoot(root, candidate) && !smh.PathWithinRoot(candidate, root) {
				return "", errors.New("configured remote path is outside the state directory write root")
			}
			return root, nil
		}
		if !errors.Is(readErr, os.ErrNotExist) {
			return "", readErr
		}
		if candidate == "" {
			return "", errors.New("writes require an explicit non-root remote path")
		}
		file, createErr := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if errors.Is(createErr, os.ErrExist) {
			continue
		}
		if createErr != nil {
			return "", createErr
		}
		_, writeErr := file.WriteString(candidate + "\n")
		if writeErr = durablefile.SyncCloseCreated(file, writeErr); writeErr != nil {
			return "", writeErr
		}
		return candidate, nil
	}
}

func (f *Fs) cloudRoot() string { return f.Opt.Enc.FromStandardPath(f.BackendRoot) }

// bind keeps the space and state directory bound for the process lifetime.
// A narrower remote must never widen its persisted write boundary.
func (f *Fs) bind() error {
	if err := ownership.ClaimScope(f.Opt.OwnershipDir, f.Opt.StateDir, f.Client.Scope()); err != nil {
		return err
	}
	if f.Opt.LabWrites {
		root, err := claimWriteRoot(f.Opt.StateDir, f.cloudRoot())
		if err != nil {
			return err
		}
		f.WriteBoundary = root
	}
	return nil
}

// checkWrite takes an encoded, absolute cloud path.
func (f *Fs) checkWrite(p string) error {
	if !f.Opt.LabWrites {
		return fs.ErrorPermissionDenied
	}
	root, err := f.writeRoot()
	if err != nil {
		return err
	}
	if !cloudpath.PathWithinRoot(root, p) {
		return errors.New("write path is outside the configured remote root")
	}
	return nil
}

func (f *Fs) writeRoot() (string, error) {
	if f.WriteBoundary != "" {
		return f.WriteBoundary, nil
	}
	root := f.cloudRoot()
	if root == "" {
		return "", errors.New("writes require an explicit non-root remote path")
	}
	if err := cloudpath.ValidatePath(root); err != nil {
		return "", err
	}
	return root, nil
}

func (f *Fs) WriteAllowed(remote string) error {
	p, err := f.FullPath(remote)
	if err != nil {
		return err
	}
	return f.checkWrite(p)
}
