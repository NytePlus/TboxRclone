package journal

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"hash/crc64"
	"strconv"

	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
)

const (
	VerifyFast   = defaults.VerifyFast
	VerifyStrict = defaults.VerifyStrict
)

func ValidMode(mode string) bool { return mode == VerifyFast || mode == VerifyStrict }

// No mode in pre-upgrade records means strict, irrespective of current config.
func (r *Record) ValidVerification() bool {
	if r.VerifyMode == VerifyFast {
		if r.SHA256 == "" {
			crc, err := r.mergedCRC()
			return err == nil && crc == r.CRC64
		}
		n, err := strconv.ParseUint(r.CRC64, 10, 64)
		return err == nil && strconv.FormatUint(n, 10) == r.CRC64
	}
	return (r.VerifyMode == "" || r.VerifyMode == VerifyStrict) && r.CRC64 == "" && r.SHA256 != ""
}

// Digest calculates one checksum for new records. CRC64 values are
// decimal strings because the SMH API uses the entire unsigned 64-bit range.
type Digest struct {
	sha hash.Hash
	crc hash.Hash64
}

var ecma = crc64.MakeTable(crc64.ECMA)

func NewDigest(mode string) *Digest {
	if mode == VerifyFast {
		return &Digest{crc: crc64.New(ecma)}
	}
	return &Digest{sha: sha256.New()}
}

// ExistingDigest retains both checks on pre-migration fast journals.
func (r *Record) ExistingDigest() *Digest {
	return existingDigest(r.VerifyMode == VerifyFast, r.SHA256 != "")
}

func (p Part) ExistingDigest() *Digest {
	return existingDigest(p.CRC64 != "", p.SHA256 != "")
}

func existingDigest(fast, withSHA bool) *Digest {
	if !fast {
		return NewDigest(VerifyStrict)
	}
	d := NewDigest(VerifyFast)
	if withSHA {
		d.sha = sha256.New()
	}
	return d
}
func (d *Digest) Write(p []byte) (int, error) {
	if d.crc != nil {
		d.crc.Write(p)
	}
	if d.sha != nil {
		return d.sha.Write(p)
	}
	return len(p), nil
}
func (d *Digest) SHA256() string {
	if d.sha == nil {
		return ""
	}
	return hex.EncodeToString(d.sha.Sum(nil))
}
func (d *Digest) CRC64() string {
	if d.crc == nil {
		return ""
	}
	return strconv.FormatUint(d.crc.Sum64(), 10)
}
