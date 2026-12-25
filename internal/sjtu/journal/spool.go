package journal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// SpoolReader supports sequential backup consumers and concurrent multipart reads.
type SpoolReader interface {
	io.Reader
	io.ReaderAt
	io.Seeker
	io.Closer
}

// Spool owns payload persistence, validated reopening and release. Prepare must
// leave recoverable content on success, even if subsequent journal saving fails.
// Release must never remove caller-owned source files.
type Spool interface {
	Prepare(context.Context, *Store, *Record, io.Reader, int64, int64) error
	Open(*Store, *Record) (SpoolReader, error)
	Release(*Store, *Record) error
}

func spoolFor(r *Record) (Spool, error) {
	switch r.SpoolKind {
	case "", "durable-file":
		return DurableFileSpool{}, nil
	case "source-file":
		return SourceFileSpool{}, nil
	default:
		return nil, errors.New("unknown spool kind")
	}
}

// DurableFileSpool preserves a complete, fsynced <operation-id>.data copy.
type DurableFileSpool struct{ pipeline *PartPipeline }

// PartPipeline is used only for known-size input. Ready runs synchronously
// after sync. It must publish the Staging record before dispatching a part.
type PartPipeline struct {
	PartSize            int64
	Ready               func(*Record) error
	WholeTime, PartTime time.Duration
	sealed              os.FileInfo
}

func (s *Store) StageParts(ctx context.Context, scope, path string, in io.Reader, size, limit int64, p *PartPipeline) (*Record, error) {
	if size <= 0 || p == nil || p.Ready == nil || p.PartSize <= 0 {
		return nil, errors.New("invalid pipeline size")
	}
	return s.prepareWith(ctx, scope, path, in, size, limit, "upload", "", false, DurableFileSpool{pipeline: p})
}

type measuredHash struct {
	io.Writer
	elapsed *time.Duration
}

func (m measuredHash) Write(b []byte) (int, error) {
	start := time.Now()
	n, err := m.Writer.Write(b)
	*m.elapsed += time.Since(start)
	return n, err
}

func (p *PartPipeline) stage(ctx context.Context, s *Store, r *Record, f *os.File, out, whole io.Writer, in io.Reader, size int64) (int64, error) {
	r.State, r.Size, r.PartSize = "Staging", size, p.PartSize
	if err := s.syncDirectory(s.Dir); err != nil {
		return 0, err
	}
	// Hash the file in order on a separate worker while the producer
	// writes and hashes parts. Pipe.Write releases its input after the copy.
	// Always join before publishing the digest, including on short input.
	var wholeWriter io.Writer = measuredHash{whole, &p.WholeTime}
	if r.VerifyMode == VerifyFast {
		reader, writer := io.Pipe()
		done := make(chan struct{})
		go func(dst io.Writer) {
			defer close(done)
			_, err := io.CopyBuffer(dst, reader, make([]byte, 256<<10))
			reader.CloseWithError(err)
		}(wholeWriter)
		defer func() {
			writer.Close()
			<-done
		}()
		wholeWriter = writer
	}
	var total int64
	buf := make([]byte, 256<<10)
	for total < size {
		length := min(size-total, p.PartSize)
		part := NewDigest(r.VerifyMode)
		n, err := io.CopyBuffer(io.MultiWriter(wholeWriter, out, measuredHash{part, &p.PartTime}), io.LimitReader(in, length), buf)
		total += n
		if err != nil {
			return total, err
		}
		if n != length {
			return total, io.ErrUnexpectedEOF
		}
		if err = f.Sync(); err != nil {
			return total, err
		}
		if err = ctx.Err(); err != nil {
			return total, err
		}
		r.Parts = append(r.Parts, Part{Number: len(r.Parts) + 1, Size: n, SHA256: part.SHA256(), CRC64: part.CRC64()})
		if err = p.Ready(r); err != nil {
			return total, err
		}
	}
	extra, err := io.Copy(io.Discard, io.LimitReader(in, 1))
	return total + extra, err
}

func (d DurableFileSpool) Prepare(ctx context.Context, s *Store, r *Record, in io.Reader, size, max int64) error {
	file := filepath.Join(s.Dir, r.ID+".data")
	f, e := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	keep := false
	defer func() {
		if !keep {
			os.Remove(file)
		}
	}()
	reserved := max
	if size >= 0 {
		reserved = size
	}
	if e = s.reserveSpool(ctx, f, reserved); e != nil {
		f.Close()
		return e
	}
	var output io.Writer = f
	if s.MaxSpoolBytes != 0 {
		output = &boundedSpool{f: f, remaining: reserved, atLimit: reserved == max}
	}
	h := NewDigest(r.VerifyMode)
	var n int64
	input := &contextReader{ctx, in}
	if d.pipeline != nil {
		n, e = d.pipeline.stage(ctx, s, r, f, output, h, input, size)
	} else {
		n, e = io.Copy(io.MultiWriter(output, h), io.LimitReader(input, max+1))
	}
	if e == nil && n > max {
		e = ErrUploadTooLarge
	}
	if e == nil && size >= 0 && n != size {
		e = fmt.Errorf("input length mismatch: expected %d received %d", size, n)
	}
	if e == nil {
		e = f.Truncate(n)
	}
	if e == nil {
		e = f.Sync()
	}
	if e == nil && d.pipeline != nil {
		d.pipeline.sealed, e = f.Stat()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		return e
	}
	r.Size = n
	r.SHA256, r.CRC64 = h.SHA256(), h.CRC64()
	if e = s.syncDirectory(s.Dir); e != nil {
		return e
	}
	// Save may publish the record before a later fsync fails. Its spool must
	// survive any ambiguous publication outcome, even if this leaves an orphan.
	if d.pipeline != nil && r.UploadID != "" {
		r.State = "Uploading"
	}
	keep = true
	return nil
}

// CheckSeal is a cheap replacement/truncation check for the private spool.
// The seal is deliberately never serialized. Reopened records require Data.
func (p *PartPipeline) CheckSeal(s *Store, r *Record) error {
	if p.sealed == nil || !validID(r.ID) || r.SpoolKind != "" || r.SpoolReleased {
		return errors.New("missing durable spool seal")
	}
	info, err := os.Lstat(filepath.Join(s.Dir, r.ID+".data"))
	if err != nil {
		return err
	}
	if !os.SameFile(p.sealed, info) || info.Size() != r.Size || !info.ModTime().Equal(p.sealed.ModTime()) {
		return errors.New("durable spool changed")
	}
	return nil
}

// OpenStaging only exposes the durable file for independently checked part reads.
func (s *Store) OpenStaging(r *Record) (*os.File, error) {
	if r.State != "Staging" || r.SpoolKind != "" {
		return nil, errors.New("not a staging file")
	}
	return s.openFile(r)
}
func (s *Store) openFile(r *Record) (*os.File, error) {
	if r.SpoolReleased {
		return nil, errors.New("committed spool explicitly released")
	}
	if !validID(r.ID) {
		return nil, errors.New("invalid operation ID")
	}
	return os.Open(filepath.Join(s.Dir, r.ID+".data"))
}
func (DurableFileSpool) Open(s *Store, r *Record) (SpoolReader, error) {
	f, e := s.openFile(r)
	if e != nil {
		return nil, e
	}
	if e = verifyFile(f, r); e != nil {
		f.Close()
		return nil, e
	}
	return f, nil
}

func verifyFile(f *os.File, r *Record) error {
	h := NewDigest(r.VerifyMode)
	n, e := io.Copy(h, f)
	if e != nil || n != r.Size || h.SHA256() != r.SHA256 || h.CRC64() != r.CRC64 {
		return errors.New("spool checksum mismatch")
	}
	_, e = f.Seek(0, io.SeekStart)
	return e
}

func (DurableFileSpool) Release(s *Store, r *Record) error {
	err := os.Remove(filepath.Join(s.Dir, r.ID+".data"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return s.syncDirectory(s.Dir)
}
