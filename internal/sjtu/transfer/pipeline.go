package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/recovery"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
)

type Timing struct {
	Staging, WholeHash, PartHash, Upload, ThroughParts, Precommit, Confirm time.Duration
	recovery.Fresh
	Staged, Uploaded int64
}

// Withhold the final bytes on mismatch. Even a lost acknowledgement must
// never leave a complete corrupt part that Resume could adopt by size.
type checkedPart struct {
	src   io.Reader
	h     hash.Hash
	left  int64
	want  string
	valid atomic.Bool
}

func (p *checkedPart) Read(b []byte) (int, error) {
	if p.left == 0 {
		return 0, io.EOF
	}
	n, err := p.src.Read(b)
	p.h.Write(b[:n])
	p.left -= int64(n)
	if p.left == 0 {
		if hex.EncodeToString(p.h.Sum(nil)) != p.want {
			return 0, errors.New("multipart spool checksum mismatch")
		}
		p.valid.Store(true)
	}
	return n, err
}
func putChecked(ctx context.Context, c *smh.Client, u smh.Upload, data io.ReaderAt, step int64, part journal.Part) (smh.PartReceipt, error) {
	reader := &checkedPart{src: io.NewSectionReader(data, int64(part.Number-1)*step, part.Size), h: sha256.New(), left: part.Size, want: part.SHA256}
	tag, err := c.PutPartReceipt(ctx, u, part.Number, reader, part.Size)
	if err == nil && part.Size > 0 && !reader.valid.Load() {
		return smh.PartReceipt{}, errors.New("part was not completely read")
	}
	if err == nil && part.CRC64 != "" && tag.CRC64 != "" && tag.CRC64 != part.CRC64 {
		return smh.PartReceipt{}, errors.New("remote part CRC64 mismatch")
	}
	return tag, err
}

type receipt struct {
	number int
	tag    smh.PartReceipt
	err    error
}

// Pipeline owns the only mutable copy of the record. Workers receive value
// snapshots and return receipts. Remote failures still allow staging to finish.
func Pipeline(ctx context.Context, s *journal.Store, c *smh.Client, scope, path string, in io.Reader, size, limit int64, preflight func(*journal.Record) error, t *Timing) (*journal.Record, error) {
	*t = Timing{}
	start := time.Now()
	step := configuredPartSize(c)
	if size <= 0 || (size-1)/step >= defaults.MaxMultipartParts {
		return nil, errors.New("unsupported pipeline length")
	}
	count := int((size-1)/step + 1)
	batch := configuredBatchSize(c)
	workers := min(configuredWorkers(c), count)
	results := make(chan receipt, workers)
	active := 0
	var current *journal.Record
	var file *os.File
	var u smh.Upload
	var failure error
	var began time.Time
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	collect := func() {
		result := <-results
		active--
		if result.err != nil {
			failure = preferTransferError(failure, result.err)
			return
		}
		part := &current.Parts[result.number-1]
		part.ETag = result.tag.ETag
		if part.CRC64 != "" {
			part.RemoteCRC64 = result.tag.CRC64
		}
		t.Uploaded += part.Size
	}
	stage := &journal.PartPipeline{PartSize: step}
	t.Fresh = recovery.Fresh{Stage: stage}
	stage.Ready = func(r *journal.Record) error {
		current = r
		n := len(r.Parts)
		if active == workers {
			collect()
		}
		for len(results) > 0 {
			collect()
		}
		if n == 1 {
			file, failure = s.OpenStaging(r)
			if failure == nil {
				failure = preflight(r)
			}
			if failure == nil {
				failure = bound(c, r)
			}
		}
		if err := s.Save(r); err != nil {
			return err
		}
		if failure != nil {
			return nil
		}
		if n == 1 {
			// Preserve ambiguous initialization separately from a local-only crash.
			r.State = "StagingInitSent"
			if err := s.Save(r); err != nil {
				return err
			}
			began = time.Now()
			u, failure = c.MultipartStrategy(ctx, path, size, min(batch, count), strategy(r))
			if failure != nil {
				return nil
			}
			if u.Key == "" || u.UploadID == "" || u.Path == "" {
				failure = smh.ErrProtocol
				return nil
			}
			r.State = "Staging"
			r.ConfirmKey, r.UploadID, r.UploadPath = u.Key, u.UploadID, u.Path
			if err := s.Save(r); err != nil {
				return err
			}
		} else if (n-1)%batch == 0 {
			u, failure = c.Renew(ctx, r.ConfirmKey, n, min(n+batch-1, count))
			if failure != nil {
				return nil
			}
		}
		if u.Key != r.ConfirmKey || u.UploadID != r.UploadID || u.Path != r.UploadPath || len(u.Parts[strconv.Itoa(n)].Headers) == 0 {
			failure = smh.ErrProtocol
			return nil
		}
		active++
		go func(upload smh.Upload, part journal.Part) {
			tag, err := putChecked(child, c, upload, file, step, part)
			results <- receipt{part.Number, tag, err}
		}(u, r.Parts[n-1])
		return nil
	}
	r, err := s.StageParts(ctx, scope, path, in, size, limit, stage)
	t.Staging, t.WholeHash, t.PartHash = time.Since(start), stage.WholeTime, stage.PartTime
	if err != nil {
		cancel()
	}
	for active > 0 {
		collect()
	}
	if file != nil {
		defer file.Close()
	}
	if !began.IsZero() {
		t.Upload = time.Since(began)
	}
	t.ThroughParts = time.Since(start)
	if err != nil {
		return nil, err
	}
	t.Staged = size
	if r.UploadID == "" {
		r.State = "InitSent"
		if began.IsZero() {
			r.State = "Prepared"
		} else if rejectedInit(failure) {
			r.State = "Rejected"
		}
		return r, errors.Join(failure, s.Save(r))
	}
	if err = setState(s, r, "Uploading"); err != nil {
		return r, err
	}
	if failure == nil {
		if t.Uploaded != size || len(r.Parts) != count {
			return r, smh.ErrProtocol
		}
		failure = commit(ctx, s, c, r, t)
	}
	return r, retry(ctx, s, c, r, failure, waitRetry)
}

func UsePipeline(c *smh.Client, size int64) bool { return size > configuredPartSize(c) }
