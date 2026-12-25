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
		n, err := strconv.ParseUint(r.CRC64, 10, 64)
		return err == nil && strconv.FormatUint(n, 10) == r.CRC64
	}
	return (r.VerifyMode == "" || r.VerifyMode == VerifyStrict) && r.CRC64 == ""
}

// Digest retains the SHA-256 spool contract in both modes. CRC64 values are
// decimal strings because the SMH API uses the entire unsigned 64-bit range.
type Digest struct {
	sha hash.Hash
	crc hash.Hash64
}

var ecma = crc64.MakeTable(crc64.ECMA)

func NewDigest(mode string) *Digest {
	d := &Digest{sha: sha256.New()}
	if mode == VerifyFast {
		d.crc = crc64.New(ecma)
	}
	return d
}
func (d *Digest) Write(p []byte) (int, error) {
	if d.crc != nil {
		d.crc.Write(p)
	}
	return d.sha.Write(p)
}
func (d *Digest) SHA256() string { return hex.EncodeToString(d.sha.Sum(nil)) }
func (d *Digest) CRC64() string {
	if d.crc == nil {
		return ""
	}
	return strconv.FormatUint(d.crc.Sum64(), 10)
}
