package sjtu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"
	"syscall"
	"time"

	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/nyte/TboxRclone/internal/sjtu/transfer"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/fserrors"
	"github.com/rclone/rclone/fs/hash"
)

// Info can echo the requested case even when the stored spelling differs.
// Before replacing or removing an existing entry, check the parent listing.
func (f *Fs) exactLeaf(ctx context.Context, p string, previous smh.Item) (bool, error) {
	actual := previous.Name
	if actual == "" && len(previous.Path) != 0 {
		actual = previous.Path[len(previous.Path)-1]
	}
	want := path.Base(p)
	if actual != "" && actual != want {
		return false, nil
	}
	siblings, err := f.Client.List(ctx, path.Dir(p))
	if err != nil {
		return false, fmt.Errorf("cannot verify exact target name: %w", err)
	}
	key := cloudpath.Key(want)
	exact := false
	for _, sibling := range siblings {
		if sibling.Name == want {
			exact = true
		} else if cloudpath.Key(sibling.Name) == key {
			return false, nil
		}
	}
	if !exact {
		return false, errors.New("target missing from parent listing")
	}
	return true, nil
}

func (o *Object) Fs() fs.Info    { return o.Backend }
func (o *Object) Remote() string { return o.RemotePath }
func (o *Object) String() string {
	if o == nil {
		return "<nil>"
	}
	return o.RemotePath
}
func (o *Object) Size() int64                                     { return int64(o.Item.Size) }
func (o *Object) ModTime(context.Context) time.Time               { return o.Item.Modified }
func (o *Object) Storable() bool                                  { return true }
func (o *Object) Hash(context.Context, hash.Type) (string, error) { return "", hash.ErrUnsupported }
func (o *Object) SetModTime(context.Context, time.Time) error     { return fs.ErrorCantSetModTime }

// MimeType uses only metadata captured by List, NewObject or Update. A generic
// binary value provides no useful hint, so let rclone consult the filename.
func (o *Object) MimeType(context.Context) string {
	if o == nil {
		return ""
	}
	raw := string(o.Item.ContentType)
	if raw != "" && !strings.ContainsAny(raw, "\r\n\x00") {
		media, params, err := mime.ParseMediaType(raw)
		major, minor, ok := strings.Cut(media, "/")
		if err == nil && ok && major != "" && minor != "" && !strings.Contains(media, "*") && media != "application/octet-stream" {
			if formatted := mime.FormatMediaType(media, params); formatted != "" {
				return formatted
			}
		}
	}
	return fs.MimeTypeFromName(o.Remote())
}

// Open rejects unsupported mandatory options and invalid or unbound ranges.
func (o *Object) Open(ctx context.Context, options ...fs.OpenOption) (io.ReadCloser, error) {
	start, length := int64(0), int64(-1)
	for _, opt := range options {
		switch v := opt.(type) {
		case *fs.RangeOption:
			start, length = v.Decode(o.Size())
		case *fs.SeekOption:
			start = v.Offset
		default:
			if opt.Mandatory() {
				return nil, fmt.Errorf("unsupported open option %T", opt)
			}
		}
	}
	p, e := o.Backend.FullPath(o.RemotePath)
	if e != nil {
		return nil, e
	}
	release, e := o.Backend.AcquireFile(p, false)
	if e != nil {
		return nil, fserrors.NoRetryError(e)
	}
	if e = journal.CheckPending(o.Backend.Opt.StateDir, o.Backend.Client.Endpoint+"/"+o.Backend.Client.Library+"/"+o.Backend.Client.Space, p); e != nil {
		release()
		return nil, fserrors.NoRetryError(e)
	}
	r, e := o.Backend.Client.Open(ctx, p, o.Item, start, length)
	if e != nil {
		release()
		return nil, e
	}
	return &ownedReader{ReadCloser: r, release: release}, nil
}

type uploadSizeKey struct {
	owner  *Fs
	remote string
}

// UploadSizeLimit lets WebDAV reject an oversized declared length before
// opening a destination or consuming any of the request body.
func (f *Fs) UploadSizeLimit() int64 { return int64(f.Opt.MaxUpload) }

// WithUploadSizeHint scopes a declared size to one backend and remote. The
// spool still rejects both short and excess input before confirmation.
func (f *Fs) WithUploadSizeHint(ctx context.Context, remote string, size int64) context.Context {
	if size < 0 {
		return ctx
	}
	return context.WithValue(ctx, uploadSizeKey{f, remote}, size)
}

// Update implements durable uploads and opt-in sequential overwrite in the lab.
func (o *Object) Update(ctx context.Context, in io.Reader, src fs.ObjectInfo, options ...fs.OpenOption) error {
	f := o.Backend
	if e := f.WriteAllowed(o.RemotePath); e != nil {
		return e
	}
	p, e := f.FullPath(o.RemotePath)
	if e != nil {
		return e
	}
	// Acquire before waiting for the journal or accepting input. A competing
	// write must fail now, never wait and become an unintended later overwrite.
	release, e := f.AcquireFile(p, true)
	if e != nil {
		return fserrors.NoRetryError(e)
	}
	defer release()
	session, e := f.BeginMutation(ctx)
	if e != nil {
		return fserrors.NoRetryError(e)
	}
	defer session.Close()
	s := session.Store
	scope := session.Scope
	size := src.Size()
	if size < 0 {
		if hint, ok := ctx.Value(uploadSizeKey{f, o.RemotePath}).(int64); ok {
			size = hint
		}
	}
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
	if o.streamCandidate(size) {
		nextPhase("preflight")
		handled, err := o.streamNewFile(ctx, session, p, size, inputTiming, src, nextPhase)
		if handled {
			return err
		}
		nextPhase("staging")
	}
	preflight := func(r *journal.Record) error {
		var e error
		if e = f.bindWriteRoot(s, r); e != nil {
			return fserrors.NoRetryError(e)
		}

		phaseBeforePreflight := phase
		nextPhase("preflight")
		defer nextPhase(phaseBeforePreflight)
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
			} else if !exact {
				return errors.New("overwrite target missing from parent listing")
			} else if !f.Opt.LabOverwrite {
				return errors.New("overwrite requires explicit lab_overwrite and the single-controlled-client contract")
			} else if previous.ETag == "" {
				return errors.New("overwrite target has no content validator")
			} else {
				r.Overwrite, r.OldETag, r.OldSize = true, previous.ETag, int64(previous.Size)
				if e = s.Save(r); e != nil {
					return e
				}
			}
		} else if !smh.IsStatus(infoErr, 404) {
			return infoErr
		}
		parent := path.Dir(o.RemotePath)
		if parent == "." {
			parent = ""
		}
		if e = f.Mkdir(ctx, parent); e != nil {
			return e
		}
		return nil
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
		if errors.Is(e, journal.ErrPending) {
			return fserrors.NoRetryError(httpStatusError{status: http.StatusLocked, err: e})
		}
		if errors.Is(e, journal.ErrUploadTooLarge) {
			return fserrors.NoRetryError(httpStatusError{status: http.StatusRequestEntityTooLarge, err: e})
		}
		if errors.Is(e, journal.ErrQuota) || errors.Is(e, syscall.ENOSPC) || errors.Is(e, syscall.EDQUOT) {
			return fserrors.NoRetryError(httpStatusError{status: 507, err: e})
		}
		return fserrors.NoRetryError(e)
	}
	fail := func(err error) error {
		return fserrors.NoRetryError(fmt.Errorf("operation %s (%s), local data retained: %w", r.ID, r.State, err))
	}
	if e != nil {
		if smh.IsStatus(e, 409) {
			return fail(errors.Join(os.ErrExist, e))
		}
		return fail(e)
	}
	nextPhase("final_info")
	o.Item, e = f.Client.Info(ctx, p)
	if e != nil {
		return fail(e)
	}
	return nil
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

var _ fs.Fs = (*Fs)(nil)
var _ fs.Object = (*Object)(nil)
var _ fs.MimeTyper = (*Object)(nil)
var _ fs.PutStreamer = (*Fs)(nil)

type httpStatusError struct {
	status int
	err    error
}

func (e httpStatusError) Error() string   { return e.err.Error() }
func (e httpStatusError) Unwrap() error   { return e.err }
func (e httpStatusError) HTTPStatus() int { return e.status }
