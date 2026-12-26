// Package sjtu coordinates cloud operations on validated, encoded SMH paths.
// The caller owns path translation and maps errors to its filesystem protocol.
package sjtu

import (
	"errors"

	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/ownership"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
)

// Policy contains the operational limits and permissions for a remote.
type Policy struct {
	StateDir, UploadMode, VerifyMode                      string
	MaxUpload, MaxSpool                                   int64
	MaxActiveMutations                                    int
	LabWrites, LabOverwrite, LabMove, LabDelete, LabPurge bool
}

func (opt Policy) Validate() error {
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
	if opt.MaxUpload <= 0 || opt.MaxUpload > defaults.MaxConfiguredUploadBytes {
		return errors.New("max_upload must be between 1 byte and 1 TiB")
	}
	if opt.MaxSpool <= 0 || opt.MaxSpool > defaults.MaxConfiguredSpoolBytes {
		return errors.New("max_spool must be between 1 byte and 1 PiB")
	}
	if opt.MaxActiveMutations < 1 || opt.MaxActiveMutations > defaults.MaxConfiguredMutations {
		return errors.New("max_active_mutations must be between 1 and 64")
	}

	return nil
}

// Drive is a view of one space. Multiple views share leases by space identity.
type Drive struct {
	Policy
	Client              *smh.Client
	Root, WriteBoundary string
	Encoding            uint
	Logf                func(string, ...any)
}

// Bind keeps the space and state directory bound for the process lifetime.
// A narrower remote must never widen its persisted write boundary.
func (f *Drive) Bind(registry string) error {
	if err := ownership.ClaimScope(registry, f.StateDir, f.Client.Scope()); err != nil {
		return err
	}
	if f.LabWrites {
		root, err := claimWriteRoot(f.StateDir, f.Root)
		if err != nil {
			return err
		}
		f.WriteBoundary = root
	}
	return nil
}

func (f *Drive) WriteAllowed(p string) error {
	if !f.LabWrites {
		return ErrPermissionDenied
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

func (f *Drive) writeRoot() (string, error) {
	if f.WriteBoundary != "" {
		return f.WriteBoundary, nil
	}
	if f.Root == "" {
		return "", errors.New("writes require an explicit non-root remote path")
	}
	if err := cloudpath.ValidatePath(f.Root); err != nil {
		return "", err
	}
	return f.Root, nil
}
