package sjtu

import (
	"context"
	"errors"
	"sync"

	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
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
	return &MutationSession{Store: store, Scope: f.Client.Scope(), release: release}, nil
}

func (s *MutationSession) Close() error {
	s.once.Do(func() { s.err = s.Store.Close(); s.release() })
	return s.err
}

func sameSpace(a, b *smh.Client) bool {
	return a.Endpoint == b.Endpoint && a.Library == b.Library && a.Space == b.Space
}

func (f *Fs) sameWriteSpace(src *Fs) bool {
	if src == nil || !f.Opt.LabWrites || !src.Opt.LabWrites || f.Client == nil || src.Client == nil ||
		!sameSpace(f.Client, src.Client) || f.Opt.StateDir != src.Opt.StateDir ||
		f.Opt.Enc != src.Opt.Enc {
		return false
	}
	root, err := f.writeRoot()
	other, otherErr := src.writeRoot()
	return err == nil && otherErr == nil && root != "" && root == other
}

func (f *Fs) checkMove(src *Fs, source, target string) error {
	if !f.sameWriteSpace(src) {
		return errors.New("move requires the same space, encoding, state directory and write root")
	}
	root, err := f.writeRoot()
	if err != nil || !cloudpath.Descendant(root, source) || !cloudpath.Descendant(root, target) {
		return errors.New("cannot move or replace the configured write root")
	}
	return nil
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
	scope := f.Client.Scope()
	for _, req := range requests {
		if err = journal.CheckPendingSubtree(f.Opt.StateDir, scope, req.Path); err != nil {
			done()
			return nil, err
		}
	}
	return done, nil
}

func (f *Fs) bindWriteRoot(s *journal.Store, r *journal.Record) error {
	root, err := f.writeRoot()
	if err != nil {
		return err
	}
	if !smh.PathWithinRoot(root, r.Path) || (r.SourcePath != "" && !smh.PathWithinRoot(root, r.SourcePath)) {
		return errors.New("journal path is outside the configured remote root")
	}
	r.WriteRoot = root
	return s.Save(r)
}
