package sjtu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"time"

	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/nyte/TboxRclone/internal/sjtu/transfer"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/fserrors"
)

// Put creates an object or updates an existing one using the configured policy.
func (f *Fs) Put(ctx context.Context, in io.Reader, src fs.ObjectInfo, options ...fs.OpenOption) (fs.Object, error) {
	o := &Object{Backend: f, RemotePath: src.Remote()}
	if e := o.Update(ctx, in, src, options...); e != nil {
		return nil, e
	}
	return o, nil
}

// PutStream also accepts unknown lengths and WebDAV size hints.
func (f *Fs) PutStream(ctx context.Context, in io.Reader, src fs.ObjectInfo, options ...fs.OpenOption) (fs.Object, error) {
	return f.Put(ctx, in, src, options...)
}

// upload chooses the transfer mode under the destination lease. A size
// of -1 means the caller could not determine the input length.
func (o *Object) upload(ctx context.Context, p string, in io.Reader, size int64) (smh.Item, error) {
	f := o.Backend
	if err := f.checkWrite(p); err != nil {
		return smh.Item{}, err
	}
	// Acquire before waiting for the journal or accepting input. A competing
	// write must fail now, never wait and become an unintended later overwrite.
	release, e := f.AcquireFile(p, true)
	if e != nil {
		return smh.Item{}, fserrors.NoRetryError(e)
	}
	defer release()
	session, e := f.BeginMutation(ctx)
	if e != nil {
		return smh.Item{}, fserrors.NoRetryError(e)
	}
	defer session.Close()
	s := session.Store
	scope := session.Scope
	// Emit one bounded diagnostic per upload, including failures. These phase
	// durations distinguish WebDAV input/staging from cloud work without logging
	// signed URLs, credentials, or per-part request bodies.
	timingStart := time.Now()
	inputTiming := &timedUploadInput{reader: in}
	phaseStart := timingStart
	phase := "staging"
	durations := make(map[string]time.Duration, 4)
	nextPhase := func(next string) {
		now := time.Now()
		durations[phase] += now.Sub(phaseStart)
		phase, phaseStart = next, now
	}
	defer func() {
		nextPhase("done")
		fs.Infof(o, "upload timing: bytes=%d staging=%s input_read=%s input_reads=%d preflight=%s transfer_verify=%s final_info=%s total=%s verify_mode=%s", size,
			durations["staging"], inputTiming.elapsed, inputTiming.calls, durations["preflight"], durations["transfer_verify"], durations["final_info"], time.Since(timingStart), s.VerifyMode)
	}()
	if f.streamCandidate(size) {
		nextPhase("preflight")
		item, handled, err := f.streamNewFile(ctx, session, p, size, inputTiming, nextPhase)
		if handled {
			return item, err
		}
		nextPhase("staging")
	}

	preflight := func(r *journal.Record) error {
		if err := f.bindWriteRoot(s, r); err != nil {
			return fserrors.NoRetryError(err)
		}
		previousPhase := phase
		nextPhase("preflight")
		defer nextPhase(previousPhase)
		return f.prepareTarget(ctx, s, r, p)
	}
	var r *journal.Record
	if transfer.UsePipeline(f.Client, size) && size <= int64(f.Opt.MaxUpload) {
		nextPhase("transfer_verify")
		var t transfer.Timing
		r, e = transfer.Pipeline(ctx, s, f.Client, scope, p, inputTiming, size, int64(f.Opt.MaxUpload), preflight, &t)
		fs.Infof(o, "pipeline bytes=%d staging=%s whole_hash=%s part_hash=%s upload_bytes=%d upload=%s through_parts=%s precommit=%s confirm=%s remote_bytes=%d remote=%s local_metadata=%s", t.Staged, t.Staging, t.WholeHash, t.PartHash, t.Uploaded, t.Upload, t.ThroughParts, t.Precommit, t.Confirm, t.Readback, t.Remote, t.Local)
	} else {
		r, e = s.Prepare(ctx, scope, p, inputTiming, size, int64(f.Opt.MaxUpload))
		if e == nil {
			e = preflight(r)
		}
		if e == nil {
			nextPhase("transfer_verify")
			e = transfer.StartWithRecovery(ctx, s, f.Client, r)
		}
	}

	if r == nil {
		return smh.Item{}, fserrors.NoRetryError(e)
	}
	fail := func(err error) error {
		return fserrors.NoRetryError(fmt.Errorf("operation %s (%s), local data retained: %w", r.ID, r.State, err))
	}
	if e != nil {
		if smh.IsStatus(e, 409) {
			return smh.Item{}, fail(errors.Join(os.ErrExist, e))
		}
		return smh.Item{}, fail(e)
	}
	nextPhase("final_info")
	item, e := f.Client.Info(ctx, p)
	if e != nil {
		return smh.Item{}, fail(e)
	}
	return item, nil
}

func (f *Fs) prepareTarget(ctx context.Context, s *journal.Store, r *journal.Record, p string) error {
	if previous, infoErr := f.Client.Info(ctx, p); infoErr == nil {
		if previous.Type == "dir" {
			return fs.ErrorIsDir
		}
		exact, nameErr := f.exactLeaf(ctx, p, previous)
		if nameErr != nil {
			return nameErr
		}
		if !exact {
			// Keep the record create-only so the SMH API's native "ask"
			// strategy returns its duplicate-name conflict. Do not translate a
			// case-only collision into the overwrite strategy.
			r.Overwrite = false
		} else if !f.Opt.LabOverwrite {
			return errors.New("overwrite requires explicit lab_overwrite and the single-controlled-client contract")
		} else if previous.ETag == "" {
			return errors.New("overwrite target has no content validator")
		} else {
			r.Overwrite, r.OldETag, r.OldSize = true, previous.ETag, int64(previous.Size)
			if e := s.Save(r); e != nil {
				return e
			}
		}
	} else if !smh.IsStatus(infoErr, 404) {
		return infoErr
	}

	return f.mkdir(ctx, path.Dir(p))
}

// Only the staging goroutine reads this wrapper. Time inside Read separates
// upstream input waiting from local spool writes, hashing and sync work.
type timedUploadInput struct {
	reader  io.Reader
	elapsed time.Duration
	calls   int
}

func (r *timedUploadInput) Read(p []byte) (int, error) {
	start := time.Now()
	n, err := r.reader.Read(p)
	r.elapsed += time.Since(start)
	r.calls++
	return n, err
}
