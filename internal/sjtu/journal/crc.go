package journal

import (
	"errors"
	"hash/crc64"
	"io"
	"math/bits"
	"strconv"

	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
)

// A column is the result of advancing one input bit by 2^k zero bytes
// under the reflected ECMA polynomial. Build the 63 powers once.
type crcShift [64]uint64

func (m *crcShift) apply(x uint64) uint64 {
	var sum uint64
	for x != 0 {
		sum ^= m[bits.TrailingZeros64(x)]
		x &= x - 1
	}
	return sum
}

var shifts = func() (ops [63]crcShift) {
	for i := range ops[0] {
		x := uint64(1) << i
		ops[0][i] = x>>8 ^ ecma[byte(x)]
	}
	for k := 1; k < len(ops); k++ {
		for i, x := range ops[k-1] {
			ops[k][i] = ops[k-1].apply(x)
		}
	}
	return
}()

// combineCRC returns CRC-64/XZ(A || B) from finalized checksums and len(B).
// The equal initial and final XOR masks cancel in the concatenation formula.
func combineCRC(a, b uint64, length int64) uint64 {
	for k := 0; length > 0; k++ {
		if length&1 != 0 {
			a = shifts[k].apply(a)
		}
		length >>= 1
	}
	return a ^ b
}

func (r *Record) mergedCRC() (string, error) {
	var sum uint64
	left := r.Size
	if left < 0 || r.PartSize <= 0 || len(r.Parts) == 0 || len(r.Parts) > defaults.MaxMultipartParts {
		return "", errors.New("invalid CRC64 part layout")
	}
	for i, p := range r.Parts {
		v, err := strconv.ParseUint(p.CRC64, 10, 64)
		if err != nil || (len(p.CRC64) > 1 && p.CRC64[0] == '0') || p.SHA256 != "" {
			return "", errors.New("invalid CRC64 part checksum")
		}
		if p.Number != i+1 || p.Size != min(left, r.PartSize) || (left == 0 && (i != 0 || v != 0)) {
			return "", errors.New("invalid CRC64 part")
		}
		sum = combineCRC(sum, v, p.Size)
		left -= p.Size
	}
	if left != 0 {
		return "", errors.New("incomplete CRC64 part list")
	}
	return strconv.FormatUint(sum, 10), nil
}

// For unknown lengths and borrowed files, collect the same part metadata
// as the streaming pipeline, without initializing a remote session.
func (s *Store) prepareCRC(r *Record, in io.Reader, out io.Writer) (int64, error) {
	step := s.UploadPartSize
	if step == 0 {
		step = defaults.MultipartPartSize
	}
	if step < defaults.MinMultipartPartSize || step > defaults.MaxMultipartPartSize {
		return 0, errors.New("invalid multipart size")
	}
	r.PartSize = step
	buf := make([]byte, 256<<10)
	var total int64
	for {
		h := crc64.New(ecma)
		n, err := io.CopyBuffer(io.MultiWriter(out, h), io.LimitReader(in, step), buf)
		if err != nil {
			return total, err
		}
		if n == 0 && total > 0 {
			break
		}
		if len(r.Parts) >= defaults.MaxMultipartParts {
			return total, ErrUploadTooLarge
		}
		r.Parts = append(r.Parts, Part{Number: len(r.Parts) + 1, Size: n, CRC64: strconv.FormatUint(h.Sum64(), 10)})
		total += n
		if n < step {
			break
		}
	}
	return total, nil
}

// Reopened fast spools are checked part by part. The stored parts must
// also combine to the recorded object CRC before any receipts are reused.
func (r *Record) verifyPayload(in io.Reader) error {
	if r.VerifyMode == VerifyFast && r.SHA256 == "" {
		if !r.ValidVerification() {
			return errors.New("invalid fast spool record")
		}
		buf := make([]byte, 256<<10)
		for _, p := range r.Parts {
			h := crc64.New(ecma)
			n, err := io.CopyBuffer(h, io.LimitReader(in, p.Size), buf)
			if err != nil {
				return err
			}
			if n != p.Size || strconv.FormatUint(h.Sum64(), 10) != p.CRC64 {
				return errors.New("spool part checksum mismatch")
			}
		}
		if n, err := io.Copy(io.Discard, io.LimitReader(in, 1)); err != nil || n != 0 {
			return errors.New("unexpected spool tail")
		}
		return nil
	}
	h := r.ExistingDigest()
	n, err := io.Copy(h, in)
	if err != nil {
		return err
	}
	if n != r.Size || h.SHA256() != r.SHA256 || h.CRC64() != r.CRC64 {
		return errors.New("spool checksum mismatch")
	}
	return nil
}
