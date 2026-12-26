package sjtu

import (
	"context"
	"errors"
	"sync"

	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/rclone/rclone/fs/fserrors"
)

// MutationSession owns a journal handle and its capacity slot.
type MutationSession struct {
	Store   *journal.Store
	Scope   string
	release func()
	once    sync.Once
	err     error
}

func (f *Fs) BeginMutation(ctx context.Context) (*MutationSession, error) {
	release, err := f.AcquireMutation(ctx)
	if err != nil {
		return nil, err
	}
	store, err := journal.OpenConcurrentContext(ctx, f.Opt.StateDir)
	if err != nil {
		release()
		return nil, err
	}
	if f.Opt.VerifyMode != "" {
		store.VerifyMode = f.Opt.VerifyMode
	}
	store.UploadPartSize = f.Client.MultipartPartSize
	store.MaxSpoolBytes = int64(f.Opt.MaxSpool)
	writeRoot, err := f.writeRoot()
	if err != nil {
		store.Close()
		release()
		return nil, err
	}
	store.WriteRoot = writeRoot
	return &MutationSession{Store: store, Scope: f.Client.Endpoint + "/" + f.Client.Library + "/" + f.Client.Space, release: release}, nil
}

func (s *MutationSession) Close() error {
	s.once.Do(func() { s.err = s.Store.Close(); s.release() })
	return s.err
}

func (f *Fs) sameWriteSpace(src *Fs) bool {
	if !f.Opt.LabWrites || !src.Opt.LabWrites || f.Client == nil || src.Client == nil ||
		f.Client.Endpoint != src.Client.Endpoint || f.Client.Library != src.Client.Library ||
		f.Client.Space != src.Client.Space || f.Opt.StateDir != src.Opt.StateDir ||
		f.Opt.Enc != src.Opt.Enc {
		return false
	}
	root, err := f.writeRoot()
	other, otherErr := src.writeRoot()
	return err == nil && otherErr == nil && root != "" && root == other
}

func (f *Fs) movePaths(src *Fs, from, to string) (string, string, error) {
	if !f.sameWriteSpace(src) {
		return "", "", errors.New("move requires the same space, encoding, state directory and write root")
	}
	source, err := src.FullPath(from)
	if err != nil {
		return "", "", err
	}
	target, err := f.FullPath(to)
	if err != nil {
		return "", "", err
	}
	root, err := f.writeRoot()
	if err != nil || !cloudpath.Descendant(root, source) || !cloudpath.Descendant(root, target) {
		return "", "", errors.New("cannot move or replace the configured write root")
	}
	return source, target, nil
}

// Native operations hold only in-memory claims and capacity. Check the
// journal after taking the leases so no upload can race this preflight.
func (f *Fs) acquireNative(ctx context.Context, requests ...AccessRequest) (func(), error) {
	release, err := f.AcquirePaths(requests...)
	if err != nil {
		return nil, err
	}
	free, err := f.AcquireMutation(ctx)
	if err != nil {
		release()
		return nil, err
	}
	done := func() { free(); release() }
	scope := f.Client.Endpoint + "/" + f.Client.Library + "/" + f.Client.Space
	for _, req := range requests {
		if err = journal.CheckPendingSubtree(f.Opt.StateDir, scope, req.Path); err != nil {
			done()
			return nil, err
		}
	}
	return done, nil
}

func noMutationRetry(err error) error {
	return fserrors.NoRetryError(fserrors.NoLowLevelRetryError(err))
}
