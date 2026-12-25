package transfer

import (
	"bytes"
	"context"
	"hash/crc64"
	"strconv"
	"testing"
	"time"

	"github.com/nyte/TboxRclone/internal/sjtu/journal"
)

func testCRC(b []byte) string {
	return strconv.FormatUint(crc64.Checksum(b, crc64.MakeTable(crc64.ECMA)), 10)
}

func TestNativeVerification(t *testing.T) {
	for _, mode := range []string{"ok", "empty", "probe", "missing", "badPart", "badConfirm", "badInfo", "changed", "noPartHeader", "rejected", "lostConfirm"} {
		t.Run(mode, func(t *testing.T) {
			payload := []byte("123456789")
			if mode == "empty" {
				payload = nil
			}
			m, c, s, old, _ := fixture(t, payload)
			defer s.Close()
			m.native = mode
			m.dropConfirm = mode == "lostConfirm"
			old.State = "Aborted"
			if err := s.Save(old); err != nil {
				t.Fatal(err)
			}
			s.VerifyMode = journal.VerifyFast
			r, err := s.Prepare(t.Context(), old.Scope, old.Path, bytes.NewReader(payload), -1, 100)
			if err != nil {
				t.Fatal(err)
			}
			want := "11051210869376104954"
			if mode == "empty" {
				want = "0"
			}
			if r.SHA256 != "" || r.Parts[0].SHA256 != "" || r.CRC64 != want || r.VerifyMode != "fast" {
				t.Fatal(r)
			}
			err = Start(t.Context(), s, c, r)
			if mode == "lostConfirm" {
				if err == nil || r.State != "Unknown" {
					t.Fatal("expected unknown outcome", err)
				}
				s.VerifyMode = journal.VerifyStrict
				err = Resume(t.Context(), s, c, r)
			}
			records, e := s.Records()
			if e != nil {
				t.Fatal(e)
			}
			for i := range records {
				if records[i].ID == r.ID {
					r = &records[i]
				}
			}
			if mode == "badPart" {
				if err == nil || m.confirm != 0 || r.State != "Uploading" {
					t.Fatal(err, m.confirm, r.State)
				}
				return
			}
			if m.confirm != 1 {
				t.Fatal("incorrect Confirm count", m.confirm)
			}
			if mode == "rejected" {
				if err == nil || r.State != "Rejected" || m.published {
					t.Fatal(err, r.State)
				}
				return
			}
			switch mode {
			case "missing", "badConfirm", "badInfo", "changed":
				if err == nil || r.State != "CommitSent" || Resume(t.Context(), s, c, r) == nil || m.confirm != 1 {
					t.Fatal("verification bypass or confirmation replay", err, r.State, m.confirm)
				}
				return
			}
			if err != nil || r.State != "Committed" || r.RemoteCRC64 != want || r.Parts[0].CRC64 != want {
				t.Fatal(err, r)
			}
			if mode != "noPartHeader" && r.Parts[0].RemoteCRC64 != want {
				t.Fatal("missing persisted CRC64 receipt")
			}
			if mode == "probe" && m.reads != 1 || mode != "probe" && m.reads != 0 {
				t.Fatal("content requests", m.reads)
			}
		})
	}
}

func TestNativePipelineResume(t *testing.T) {
	m, c, s, old, b := fixture(t)
	old.State = "Aborted"
	if err := s.Save(old); err != nil {
		t.Fatal(err)
	}
	s.VerifyMode = journal.VerifyFast
	m.native = "ok"
	m.dropPart = true
	c.TransferRetries = 0
	c.TransferRetryDelay = time.Millisecond
	var timing Timing
	r, err := Pipeline(t.Context(), s, c, old.Scope, old.Path, bytes.NewReader(b), old.Size, old.Size, func(*journal.Record) error { return nil }, &timing)
	if err == nil || r.State != "Uploading" || m.confirm != 0 {
		t.Fatal(err, r)
	}
	dir := s.Dir
	s.Close()
	s, err = journal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.VerifyMode = journal.VerifyStrict
	records, err := s.Records()
	if err != nil {
		t.Fatal(err)
	}
	for i := range records {
		if records[i].ID == r.ID {
			r = &records[i]
		}
	}
	if r.VerifyMode != "fast" || r.SHA256 != "" || r.CRC64 != testCRC(b) || len(r.Parts) != 3 {
		t.Fatal(r)
	}
	for i, p := range r.Parts {
		if p.SHA256 != "" || p.CRC64 != testCRC(b[int64(i)*PartSize:int64(i)*PartSize+p.Size]) || (p.ETag != "" && p.RemoteCRC64 != p.CRC64) {
			t.Fatal(p)
		}
	}
	if err := Resume(t.Context(), s, c, r); err != nil {
		t.Fatal(err)
	}
	if m.puts[2] != 2 || m.puts[1] != 1 || m.confirm != 1 || m.reads != 0 || r.State != "Committed" || r.RemoteCRC64 != r.CRC64 {
		t.Fatal(m.puts, r)
	}
}

func TestLegacyRecordStillUsesReadback(t *testing.T) {
	m, c, s, r, _ := fixture(t, []byte("old"))
	defer s.Close()
	r.VerifyMode = ""
	s.VerifyMode = journal.VerifyFast
	if err := Start(t.Context(), s, c, r); err != nil || m.reads != 1 {
		t.Fatal(err, m.reads)
	}
}

func TestNativePipeline(t *testing.T) {
	for _, mode := range []string{"ok", "short", "badPart", "lostConfirm"} {
		t.Run(mode, func(t *testing.T) {
			m, c, s, old, b := fixture(t)
			defer s.Close()
			old.State = "Aborted"
			if err := s.Save(old); err != nil {
				t.Fatal(err)
			}
			s.VerifyMode = journal.VerifyFast
			m.native = mode
			m.dropConfirm = mode == "lostConfirm"
			c.TransferRetries = 1
			c.TransferRetryDelay = time.Millisecond
			if mode == "short" {
				b = b[:len(b)-1]
			}
			var timing Timing
			r, err := Pipeline(t.Context(), s, c, old.Scope, old.Path, bytes.NewReader(b), old.Size, old.Size, func(*journal.Record) error { return nil }, &timing)
			if mode == "short" || mode == "badPart" {
				if err == nil || m.confirm != 0 || m.published {
					t.Fatal(err, m.confirm)
				}
				return
			}
			if err != nil || r.SHA256 != "" || r.CRC64 != testCRC(b) || r.RemoteCRC64 != r.CRC64 || m.reads != 0 || m.confirm != 1 || r.State != "Committed" {
				t.Fatal(err, r)
			}
		})
	}
}

func TestNativeExpiredSession(t *testing.T) {
	m, c, s, old, b := fixture(t)
	defer s.Close()
	old.State = "Aborted"
	if err := s.Save(old); err != nil {
		t.Fatal(err)
	}
	s.VerifyMode = journal.VerifyFast
	s.UploadPartSize = PartSize
	m.native = "ok"
	m.dropPart, m.expireSession = true, true
	r, err := s.Prepare(t.Context(), old.Scope, old.Path, bytes.NewReader(b), -1, old.Size)
	if err != nil {
		t.Fatal(err)
	}
	err = startWithRecovery(t.Context(), s, c, r, func(context.Context, time.Duration) error { return nil })
	if err != nil || r.State != "Committed" || r.SHA256 != "" || r.RemoteCRC64 != testCRC(b) || m.init != 2 || m.confirm != 1 || m.reads != 0 {
		t.Fatal(err, r)
	}
}

func TestNativeAbortUnknownChecksSpool(t *testing.T) {
	f, c, s, r := setupAbort(t)
	r.State = "AbortUnknown"
	r.VerifyMode = journal.VerifyFast
	r.PartSize = PartSize
	r.SHA256 = ""
	r.CRC64 = testCRC([]byte("evil"))
	r.Parts = []journal.Part{{Number: 1, Size: 4, CRC64: r.CRC64}}
	if err := Abort(t.Context(), s, c, r); err == nil || f.calls != 0 {
		t.Fatal("accepted corrupt spool", err)
	}
	r.CRC64 = testCRC([]byte("safe"))
	r.Parts[0].CRC64 = r.CRC64
	if err := Abort(t.Context(), s, c, r); err != nil || f.calls != 1 || r.State != "Aborted" {
		t.Fatal(err, r)
	}
}
