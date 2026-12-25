// Package recovery reconciles durable operations using reads only; it never replays a mutation.
package recovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
)

// Reconcile checks upload session/content or deletion absence before recording completion.
// The local spool is retained, including when remote data no longer matches.
func Reconcile(ctx context.Context, s *journal.Store, c *smh.Client, r *journal.Record) error {
	return check(ctx, s, c, r, nil)
}

type Fresh struct {
	Stage         *journal.PartPipeline
	Remote, Local time.Duration
	Readback      int64
}

func (f *Fresh) VerifyLocal(s *journal.Store, r *journal.Record) error {
	started := time.Now()
	err := f.Stage.CheckSeal(s, r)
	f.Local += time.Since(started)
	return err
}

// CheckFresh is only for a live pipeline with checked part receipts.
func CheckFresh(ctx context.Context, s *journal.Store, c *smh.Client, r *journal.Record, fresh *Fresh) error {
	if fresh == nil || fresh.Stage == nil || r.SpoolKind != "" || r.State != "CommitSent" || !r.ValidVerification() {
		return errors.New("expected fresh durable upload")
	}
	return check(ctx, s, c, r, fresh)
}
func check(ctx context.Context, s *journal.Store, c *smh.Client, r *journal.Record, fresh *Fresh) error {
	if r.Scope != c.Endpoint+"/"+c.Library+"/"+c.Space {
		return errors.New("account or space does not match journal")
	}
	if !smh.PathWithinRoot(r.WriteRoot, r.Path) || (r.SourcePath != "" && !smh.PathWithinRoot(r.WriteRoot, r.SourcePath)) {
		return errors.New("journal path is outside its configured remote root")
	}
	if r.Kind == "move" || r.Kind == "dirmove" {
		return reconcileMove(ctx, s, c, r)
	}
	if r.Kind == "copy" || r.Kind == "purge" {
		_, err := reconcileRemote(ctx, s, c, r)
		return err
	}
	if r.Kind == "delete" || r.Kind == "rmdir" {
		return reconcileDelete(ctx, s, c, r)
	}
	if r.Kind != "" && r.Kind != "upload" && !r.Streaming() {
		return errors.New("unsupported recovery operation")
	}
	if r.State == "Committed" {
		return nil
	}
	if r.State != "CommitSent" && r.State != "Unknown" {
		return errors.New("operation has no submitted commit; retained for explicit recovery")
	}
	if !r.ValidVerification() {
		return errors.New("invalid journal verification mode or CRC64")
	}
	if r.ConfirmKey == "" {
		return errors.New("missing upload session identity")
	}
	if fresh == nil {
		if err := checkLocalEvidence(s, r); err != nil {
			return err
		}
	}
	var status smh.UploadStatus
	// SJTU rejects uploadPartInfo generation, but still includes uploaded parts
	// when no_upload_part_info=1. Omitting this flag returns ParamInvalid (400).
	if e := c.JSON(ctx, "GET", "file", r.ConfirmKey, url.Values{"upload": {"1"}, "no_upload_part_info": {"1"}}, nil, &status); e != nil {
		return e
	}
	if !status.Confirmed || strings.Join(status.Path, "/") != r.Path || (r.UploadID != "" && status.UploadID != "" && status.UploadID != r.UploadID) {
		return errors.New("upload is not confirmed at expected path")
	}
	info, e := c.Info(ctx, r.Path)
	if e != nil {
		return e
	}
	if int64(info.Size) != r.Size {
		return errors.New("remote size differs; possible concurrent change")
	}
	start := time.Now()
	if r.VerifyMode == journal.VerifyFast {
		if info.Type == "dir" || (r.ConfirmETag != "" && r.ConfirmETag != info.ETag) || (r.ConfirmCRC64 != "" && r.ConfirmCRC64 != r.CRC64) {
			return errors.New("confirmed object identity or CRC64 mismatch")
		}
		crc, err := c.ObjectCRC64(ctx, r.Path, info)
		if err != nil {
			return err
		}
		if crc != r.CRC64 {
			return errors.New("remote CRC64 mismatch; local copy preserved")
		}
		r.RemoteCRC64 = crc
		if fresh != nil && info.CRC64 == "" && r.Size > 0 {
			fresh.Readback = 1
		}
	} else {
		digest, err := c.ContentSHA256(ctx, r.Path, info)
		if err != nil {
			return err
		}
		if digest != r.SHA256 {
			return errors.New("remote content differs; local copy preserved")
		}
		if fresh != nil {
			fresh.Readback = r.Size
		}
	}
	if fresh != nil {
		fresh.Remote = time.Since(start)
	}
	// Remote verification can take arbitrarily long. The local source may have
	// changed since the initial check, even with its size and mtime preserved.
	// Revalidate through the spool contract before permitting committed cleanup.
	if fresh == nil {
		if e = checkLocalEvidence(s, r); e != nil {
			return e
		}
	} else if e = fresh.VerifyLocal(s, r); e != nil {
		return e
	}
	old := r.State
	r.State = "Committed"
	if e = s.Save(r); e != nil {
		r.State = old
		return e
	}
	return nil
}

func checkLocalEvidence(s *journal.Store, r *journal.Record) error {
	if r.Streaming() {
		hash, err := hex.DecodeString(r.SHA256)
		if err != nil || len(hash) != sha256.Size || r.Size <= 0 || r.Overwrite || !r.SpoolReleased || r.Path == r.WriteRoot ||
			(r.Kind == "multipart" && r.UploadID == "") {
			return errors.New("incomplete stream identity or digest")
		}
		return nil
	}
	data, err := s.Data(r)
	if err != nil {
		return err
	}
	return data.Close()
}
