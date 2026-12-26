package sjtu

import (
	"context"

	drive "github.com/nyte/TboxRclone/internal/sjtu"
)

func (o *Options) policy() drive.Policy {
	return drive.Policy{
		StateDir: o.StateDir, UploadMode: o.UploadMode, VerifyMode: o.VerifyMode,
		MaxUpload: int64(o.MaxUpload), MaxSpool: int64(o.MaxSpool), MaxActiveMutations: o.MaxActiveMutations,
		LabWrites: o.LabWrites, LabOverwrite: o.LabOverwrite, LabMove: o.LabMove, LabDelete: o.LabDelete, LabPurge: o.LabPurge,
	}
}

// Take a view of the current remote. A copied Fs may have a different root
// or options, while its cloud space still shares the same path reservations.
func (f *Fs) drive() *drive.Drive {
	return &drive.Drive{
		Client: f.Client, Policy: f.Opt.policy(), Root: f.Opt.Enc.FromStandardPath(f.BackendRoot),
		WriteBoundary: f.WriteBoundary, Encoding: uint(f.Opt.Enc),
	}
}

// Preserve the existing backend API for callers holding explicit leases.
type AccessRequest = drive.AccessRequest
type MutationSession = drive.MutationSession

const MaxActiveMutations = drive.MaxActiveMutations

var ErrPathBusy = drive.ErrPathBusy

func (f *Fs) AcquireFile(p string, write bool) (func(), error) {
	return f.drive().AcquireFile(p, write)
}
func (f *Fs) AcquirePath(p string, write, tree bool) (func(), error) {
	return f.drive().AcquirePath(p, write, tree)
}
func (f *Fs) AcquirePaths(requests ...AccessRequest) (func(), error) {
	return f.drive().AcquirePaths(requests...)
}
func (f *Fs) AcquireMutation(ctx context.Context) (func(), error) {
	return f.drive().AcquireMutation(ctx)
}
func (f *Fs) BeginMutation(ctx context.Context) (*MutationSession, error) {
	return f.drive().BeginMutation(ctx)
}
func (f *Fs) WriteAllowed(remote string) error {
	p, err := f.FullPath(remote)
	if err != nil {
		return err
	}
	return backendError(f.drive().WriteAllowed(p))
}
