// Package transfer implements durable multipart uploads with explicit intent.
package transfer

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/recovery"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
)

// PartSize is retained as the documented default for callers and tests.
// New production records use the configured client policy and persist it.
const PartSize int64 = defaults.MultipartPartSize

func configuredPartSize(c *smh.Client) int64 {
	if c.MultipartPartSize > 0 {
		return c.MultipartPartSize
	}
	return defaults.MultipartPartSize
}
func configuredWorkers(c *smh.Client) int {
	if c.MultipartWorkers > 0 {
		return c.MultipartWorkers
	}
	return defaults.MultipartWorkers
}
func configuredBatchSize(c *smh.Client) int {
	if c.MultipartBatchSize > 0 {
		return c.MultipartBatchSize
	}
	return defaults.MultipartBatchSize
}

var errSessionExpired = errors.New("multipart session expired")

func bound(c *smh.Client, r *journal.Record) error {
	if r.Kind != "" && r.Kind != "upload" {
		return errors.New("operation is not an upload")
	}
	if r.Scope != c.Endpoint+"/"+c.Library+"/"+c.Space {
		return errors.New("account or space does not match journal")
	}
	if !smh.PathWithinRoot(r.WriteRoot, r.Path) {
		return errors.New("multipart path is outside its configured remote root")
	}
	if r.Overwrite && (r.OldETag == "" || r.OldSize < 0) {
		return errors.New("overwrite requires recorded previous content identity")
	}
	return nil
}

func strategy(r *journal.Record) string {
	if r.Overwrite {
		return "overwrite"
	}
	return "ask"
}

// Start initializes exactly once, after persisting the spool and intent.
func Start(ctx context.Context, s *journal.Store, c *smh.Client, r *journal.Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := bound(c, r); err != nil {
		return err
	}
	if r.State != "Prepared" || r.Size < 0 {
		return errors.New("multipart requires a prepared upload")
	}
	if !r.ValidVerification() {
		return errors.New("invalid journal verification mode or CRC64")
	}
	data, err := s.Data(r)
	if err != nil {
		return err
	}
	defer data.Close()
	partSize := configuredPartSize(c)
	count := max(int64(1), (r.Size+partSize-1)/partSize)
	if count > defaults.MaxMultipartParts {
		return errors.New("multipart part count exceeds supported limit")
	}
	if r.VerifyMode == journal.VerifyFast && r.SHA256 == "" && r.PartSize == partSize {
		// Data already verified these staged CRCs. A new session has no receipts.
		for i := range r.Parts {
			r.Parts[i].ETag = ""
			r.Parts[i].RemoteCRC64 = ""
		}
	} else {
		r.PartSize = partSize
		r.Parts = nil
		for n := 1; n <= int(count); n++ {
			size := min(partSize, r.Size-int64(n-1)*partSize)
			h := r.ExistingDigest()
			if _, err = io.Copy(h, io.NewSectionReader(data, int64(n-1)*partSize, size)); err != nil {
				return err
			}
			r.Parts = append(r.Parts, journal.Part{Number: n, Size: size, SHA256: h.SHA256(), CRC64: h.CRC64()})
		}
	}
	if !r.ValidVerification() {
		return errors.New("part checksums do not match prepared spool")
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	r.State = "InitSent"
	if err = s.Save(r); err != nil {
		return err
	}
	u, err := c.MultipartStrategy(ctx, r.Path, r.Size, min(int(count), configuredBatchSize(c)), strategy(r))
	if err != nil {
		// Explicit authentication, permission/quota, duplicate and rate-limit
		// rejections issue no upload identity. Retain the input for retry while
		// releasing the path. Ambiguous transport and server failures stay pending.
		if rejectedInit(err) {
			r.State = "Rejected"
			return errors.Join(err, s.Save(r))
		}
		return err
	}
	if u.Key == "" || u.UploadID == "" || u.Path == "" {
		return smh.ErrProtocol
	}
	r.ConfirmKey = u.Key
	r.UploadID = u.UploadID
	r.UploadPath = u.Path
	r.State = "Uploading"
	if err = s.Save(r); err != nil {
		return err
	}
	return uploadAndCommit(ctx, s, c, r, data, &u)
}

// Resume never reinitializes an upload or replays a submitted confirmation.
// A lost part acknowledgement is repaired by sending the same numbered bytes.
func Resume(ctx context.Context, s *journal.Store, c *smh.Client, r *journal.Record) error {
	if err := bound(c, r); err != nil {
		return err
	}
	if r.State == "CommitSent" || r.State == "Unknown" {
		return recovery.Reconcile(ctx, s, c, r)
	}
	if r.State != "Uploading" || r.UploadID == "" || r.ConfirmKey == "" || r.UploadPath == "" || r.PartSize < defaults.MinMultipartPartSize || r.PartSize > defaults.MaxMultipartPartSize || r.Size < 0 {
		return errors.New("operation is not a resumable multipart upload")
	}
	if !r.ValidVerification() {
		return errors.New("invalid journal verification mode or CRC64")
	}
	data, err := s.Data(r)
	if err != nil {
		return err
	}
	defer data.Close()
	partSize := r.PartSize
	count := max(int64(1), (r.Size+partSize-1)/partSize)
	if count > defaults.MaxMultipartParts || len(r.Parts) != int(count) {
		return smh.ErrProtocol
	}
	for i, p := range r.Parts {
		if p.RemoteCRC64 != "" && p.RemoteCRC64 != p.CRC64 {
			return errors.New("invalid part CRC64 receipt")
		}
		// CRC-only Data already verified each numbered range and its length.
		if r.VerifyMode == journal.VerifyFast && r.SHA256 == "" {
			continue
		}
		size := min(partSize, r.Size-int64(i)*partSize)
		h := r.ExistingDigest()
		if _, err = io.Copy(h, io.NewSectionReader(data, int64(i)*partSize, size)); err != nil {
			return err
		}
		if p.Number != i+1 || p.Size != size || p.SHA256 != h.SHA256() || p.CRC64 != h.CRC64() {
			return errors.New("part journal does not match immutable spool")
		}
	}
	status, err := c.UploadState(ctx, r.ConfirmKey)
	if err != nil {
		if smh.IsStatus(err, 404) {
			return errors.Join(errSessionExpired, err)
		}
		return err
	}
	if status.UploadID != r.UploadID || strings.Join(status.Path, "/") != r.Path || status.Confirmed {
		return errors.New("upload session identity or publication state changed")
	}
	seen := map[int]bool{}
	adopted := false
	for _, p := range status.Parts {
		if p.Number < 1 || p.Number > len(r.Parts) || seen[p.Number] {
			return smh.ErrProtocol
		}
		seen[p.Number] = true
		local := r.Parts[p.Number-1]
		if int64(p.Size) != local.Size || p.ETag == "" || (local.ETag != "" && local.ETag != p.ETag) {
			return errors.New("remote part differs from journal; spool retained")
		}
		// Only strict mode can adopt a lost receipt from the listing:
		// it verifies the full object later. Fast re-sends that numbered
		// part because the listing does not include the native checksum.
		if local.ETag == "" && r.VerifyMode != journal.VerifyFast {
			r.Parts[p.Number-1].ETag = p.ETag
			adopted = true
		}
	}
	for _, p := range r.Parts {
		if p.ETag != "" && !seen[p.Number] {
			return errors.New("acknowledged remote part disappeared")
		}
	}
	if adopted {
		if err = s.Save(r); err != nil {
			return err
		}
	}
	return uploadAndCommit(ctx, s, c, r, data, nil)
}

func uploadAndCommit(ctx context.Context, s *journal.Store, c *smh.Client, r *journal.Record, data io.ReaderAt, initial *smh.Upload) error {
	var err error
	batchSize := configuredBatchSize(c)
	for first := 1; first <= len(r.Parts); first += batchSize {
		last := min(first+batchSize-1, len(r.Parts))
		pending := []int{}
		for n := first; n <= last; n++ {
			if r.Parts[n-1].ETag == "" {
				pending = append(pending, n)
			}
		}
		if len(pending) == 0 {
			continue
		}
		var u smh.Upload
		if first == 1 && initial != nil {
			u = *initial
		} else {
			var e error
			u, e = c.Renew(ctx, r.ConfirmKey, first, last)
			if e != nil {
				if smh.IsStatus(e, 404) {
					return errors.Join(errSessionExpired, e)
				}
				return e
			}
		}
		if u.Key != r.ConfirmKey || u.UploadID != r.UploadID || u.Path != r.UploadPath {
			return errors.New("renewal changed upload identity")
		}
		for _, n := range pending {
			if len(u.Parts[strconv.Itoa(n)].Headers) == 0 {
				return smh.ErrProtocol
			}
		}
		groupCtx, cancel := context.WithCancel(ctx)
		var wg sync.WaitGroup
		var mu sync.Mutex
		var firstErr error
		jobs := make(chan int)
		for w := 0; w < min(configuredWorkers(c), len(pending)); w++ {
			wg.Go(func() {
				for n := range jobs {
					if groupCtx.Err() != nil {
						continue
					}
					part := r.Parts[n-1]
					tag, e := putChecked(groupCtx, c, u, data, r.PartSize, part)
					mu.Lock()
					if e == nil {
						r.Parts[n-1].ETag = tag.ETag
						if part.CRC64 != "" {
							r.Parts[n-1].RemoteCRC64 = tag.CRC64
						}
						e = s.Save(r)
					}
					if e != nil {
						firstErr = preferTransferError(firstErr, e)
					}
					mu.Unlock()
				}
			})
		}
		for _, n := range pending {
			select {
			case jobs <- n:
			case <-groupCtx.Done():
			}
		}
		close(jobs)
		wg.Wait()
		cancel()
		if firstErr != nil {
			return firstErr
		}
		if err = ctx.Err(); err != nil {
			return err
		}
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return commit(ctx, s, c, r, nil)
}
func commit(ctx context.Context, s *journal.Store, c *smh.Client, r *journal.Record, t *Timing) error {
	start := time.Now()
	var err error
	if err = ctx.Err(); err != nil {
		return err
	}
	for _, p := range r.Parts {
		if p.ETag == "" || (r.VerifyMode == journal.VerifyFast && (p.CRC64 == "" || p.RemoteCRC64 != "" && p.RemoteCRC64 != p.CRC64)) {
			return smh.ErrProtocol
		}
	}
	if r.Overwrite {
		// Defensive change detection under the exclusive-writer contract. This
		// read is not a server CAS and cannot protect against external writers.
		previous, e := c.Info(ctx, r.Path)
		if e != nil {
			return e
		}
		if previous.ETag != r.OldETag || int64(previous.Size) != r.OldSize || previous.Type == "dir" {
			return errors.New("overwrite target changed; old and pending data retained")
		}
	}
	// Revalidate the spool after all part reads and before publishing. In
	// particular, a borrowed source may have changed while workers were active.
	if t == nil {
		verified, verifyErr := s.Data(r)
		if verifyErr != nil {
			return verifyErr
		}
		if verifyErr = verified.Close(); verifyErr != nil {
			return verifyErr
		}
	} else {
		if err = t.VerifyLocal(s, r); err != nil {
			return err
		}
		t.Precommit = time.Since(start)
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if !r.ValidVerification() {
		return errors.New("invalid journal verification mode or CRC64")
	}
	return confirm(ctx, s, c, r, t)
}

// confirm is common to spooled and streamed uploads. The durable record,
// including the digest of the entire source, must precede publication.
func confirm(ctx context.Context, s *journal.Store, c *smh.Client, r *journal.Record, t *Timing) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := setState(s, r, "CommitSent"); err != nil {
		return err
	}
	body := map[string]string{}
	if r.VerifyMode == journal.VerifyFast {
		body["crc64"] = r.CRC64
	}
	start := time.Now()
	var confirmed smh.Item
	err := c.JSON(ctx, "POST", "file", r.ConfirmKey, url.Values{"confirm": {"1"}, "conflict_resolution_strategy": {strategy(r)}}, body, &confirmed)
	if t != nil {
		t.Confirm = time.Since(start)
	}
	if err != nil {
		// Conflict and BadCrc64 are explicit refusals. Other outcomes
		// remain reserved for read-only reconciliation.
		var rejection *smh.Error
		if smh.IsStatus(err, 409) || (r.VerifyMode == journal.VerifyFast && errors.As(err, &rejection) && rejection.Status == 400 && rejection.Code == "BadCrc64") {
			r.State = "Rejected"
			return errors.Join(err, s.Save(r))
		}
		r.State = "Unknown"
		return errors.Join(err, s.Save(r))
	}
	if strings.Join(confirmed.Path, "/") != r.Path || int64(confirmed.Size) != r.Size {
		return smh.ErrUnknown
	}
	if r.VerifyMode == journal.VerifyFast {
		r.ConfirmCRC64 = string(confirmed.CRC64)
		r.ConfirmETag = confirmed.ETag
		if err = s.Save(r); err != nil {
			return err
		}
	}
	if t != nil {
		return recovery.CheckFresh(ctx, s, c, r, &t.Fresh)
	}
	return recovery.Reconcile(ctx, s, c, r)
}

// A sibling canceled through groupCtx must not hide the network/status error
// that triggered cancellation and determines whether recovery is safe.
func preferTransferError(current, candidate error) error {
	if current == nil || errors.Is(current, context.Canceled) && !errors.Is(candidate, context.Canceled) {
		return candidate
	}
	return current
}

func rejectedInit(err error) bool {
	var rejected *smh.Error
	return !errors.Is(err, smh.ErrUnknown) && errors.As(err, &rejected) &&
		(rejected.Status == http.StatusUnauthorized || rejected.Status == http.StatusForbidden ||
			rejected.Status == http.StatusConflict || rejected.Status == http.StatusTooManyRequests)
}
