package journal

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash/crc64"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestCombineCRC(t *testing.T) {
	data := make([]byte, 513)
	for i := range data {
		data[i] = byte(i*i + 31*i)
	}
	sum := func(b []byte) uint64 { return crc64.Checksum(b, ecma) }
	for i := 0; i <= len(data); i++ {
		if combineCRC(sum(data[:i]), sum(data[i:]), int64(len(data)-i)) != sum(data) {
			t.Fatal(i)
		}
	}
	// Check associativity across the 32-bit byte count boundary.
	x, n := sum(data), int64(len(data))
	for n < 1<<32 {
		x = combineCRC(x, x, n)
		n *= 2
	}
	if combineCRC(123, combineCRC(x, x, n), 2*n) != combineCRC(combineCRC(123, x, n), x, n) {
		t.Fatal("large offset")
	}
}

func TestFastSpoolChecks(t *testing.T) {
	const step = 1 << 20
	for _, size := range []int{0, 9, step, 2*step + 7} {
		for _, borrow := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/%t", size, borrow), func(t *testing.T) {
				s, err := Open(filepath.Join(t.TempDir(), "state"))
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				s.VerifyMode = VerifyFast
				s.UploadPartSize = step
				b := make([]byte, size)
				for i := range b {
					b[i] = byte(i % 251)
				}
				var r *Record
				if borrow {
					path := filepath.Join(t.TempDir(), "input")
					if err = os.WriteFile(path, b, 0600); err != nil {
						t.Fatal(err)
					}
					r, err = s.PrepareSource(t.Context(), "s", "p", path, 3*step)
				} else {
					r, err = s.Prepare(t.Context(), "s", "p", bytes.NewReader(b), -1, 3*step)
				}
				if err != nil {
					t.Fatal(err)
				}
				raw, err := json.Marshal(r)
				if err != nil || bytes.Contains(raw, []byte(`"sha256"`)) || len(r.Parts) != max(1, (size+step-1)/step) || r.CRC64 != strconv.FormatUint(crc64.Checksum(b, ecma), 10) || !r.ValidVerification() {
					t.Fatal(string(raw), err)
				}
				f, err := s.Data(r)
				if err != nil {
					t.Fatal(err)
				}
				f.Close()
				if size <= step {
					return
				}
				b[step]++
				if r.verifyPayload(bytes.NewReader(b)) == nil {
					t.Fatal("changed part accepted")
				}
				b[step]--
				if r.verifyPayload(bytes.NewReader(append(b, 1))) == nil {
					t.Fatal("extra byte accepted")
				}
				for _, mutate := range []func(*Record){
					func(q *Record) { q.Parts[0], q.Parts[1] = q.Parts[1], q.Parts[0] },
					func(q *Record) { q.Parts[2].Size++ },
					func(q *Record) { q.Parts[1].CRC64 = "0" },
					func(q *Record) { q.Parts[0].SHA256 = "unexpected" },
					func(q *Record) { q.CRC64 = "1" },
					func(q *Record) { q.Parts = q.Parts[:2] },
				} {
					q := *r
					q.Parts = append([]Part(nil), r.Parts...)
					mutate(&q)
					if q.ValidVerification() {
						t.Fatal("invalid metadata accepted", q)
					}
				}
			})
		}
	}
}

func TestLegacyFastDigest(t *testing.T) {
	if NewDigest(VerifyFast).sha != nil || NewDigest(VerifyStrict).crc != nil {
		t.Fatal("unnecessary hash initialized")
	}
	b := []byte("123456789")
	r := Record{Size: 9, VerifyMode: VerifyFast, SHA256: fmt.Sprintf("%x", sha256.Sum256(b)), CRC64: "11051210869376104954"}
	if err := r.verifyPayload(bytes.NewReader(b)); err != nil {
		t.Fatal(err)
	}
	r.SHA256 = "wrong"
	if r.verifyPayload(bytes.NewReader(b)) == nil {
		t.Fatal("ignored legacy SHA")
	}
}

func BenchmarkMerge100GB(b *testing.B) {
	r := Record{Size: 100_000_000_000, PartSize: 32 << 20}
	for left := r.Size; left > 0; left -= r.PartSize {
		r.Parts = append(r.Parts, Part{Number: len(r.Parts) + 1, Size: min(left, r.PartSize), CRC64: "11051210869376104954"})
	}
	for b.Loop() {
		if _, err := r.mergedCRC(); err != nil {
			b.Fatal(err)
		}
	}
}
