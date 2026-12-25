package transfer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/nyte/TboxRclone/internal/sjtu/journal"
)

func TestPipeline(t *testing.T) {
	for _, mode := range []string{"normal", "part", "confirm", "short", "long", "cancel", "error", "quota"} {
		t.Run(mode, func(t *testing.T) {
			m, c, s, old, b := fixture(t)
			defer s.Close()
			old.State = "Aborted"
			if err := s.Save(old); err != nil {
				t.Fatal(err)
			}
			m.dropPart = mode == "part"
			m.dropConfirm = mode == "confirm"
			c.MultipartBatchSize = 2
			c.TransferRetries = 2
			c.TransferRetryDelay = time.Millisecond
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			pr, pw := io.Pipe()
			defer pr.Close()
			if mode == "quota" {
				s.MaxSpoolBytes = 1
			}
			go func() {
				defer pw.Close()
				if _, err := pw.Write(b[:PartSize]); err != nil {
					return
				}
				// Hold the rest of the input until the first PUT has actually arrived.
				for ctx.Err() == nil {
					m.mu.Lock()
					sent := len(m.parts[1]) > 0
					m.mu.Unlock()
					if sent {
						break
					}
					time.Sleep(time.Millisecond)
				}
				switch mode {
				case "short":
					return
				case "cancel":
					cancel()
					return
				case "error":
					pw.CloseWithError(errors.New("input failure"))
					return
				}
				pw.Write(b[PartSize:])
				if mode == "long" {
					pw.Write([]byte("x"))
				}
			}()
			var timing Timing
			r, err := Pipeline(ctx, s, c, old.Scope, old.Path, pr, int64(len(b)), 16<<20, func(*journal.Record) error { return nil }, &timing)
			if mode == "normal" || mode == "part" || mode == "confirm" {
				if err != nil || r.State != "Committed" || m.confirm != 1 || r.SHA256 != old.SHA256 || m.puts[2] != 1 {
					t.Fatal(err, r, m.confirm)
				}
				if mode == "normal" {
					t.Logf("bytes=%d stage=%v whole=%v parts=%v upload=%v through_parts=%v precommit=%v confirm=%v remote=%v local=%v", r.Size, timing.Staging, timing.WholeHash, timing.PartHash, timing.Upload, timing.ThroughParts, timing.Precommit, timing.Confirm, timing.Remote, timing.Local)
				}
				if mode == "normal" && (timing.Uploaded != old.Size || timing.Readback != old.Size || timing.ThroughParts < timing.Staging) {
					t.Fatal(timing)
				}
				return
			}
			if err == nil || m.confirm != 0 || m.published {
				t.Fatal(mode, err)
			}
			records, err := s.Records()
			if err != nil {
				t.Fatal(err)
			}
			for _, record := range records {
				if record.ID != old.ID && (record.State != "Staging" || record.SHA256 != "" || Resume(context.Background(), s, c, &record) == nil) {
					t.Fatal(record)
				}
			}
		})
	}
}

func TestIncompleteStageAbort(t *testing.T) {
	f, c, s, r := setupAbort(t)
	r.State = "Staging"
	r.SHA256 = ""
	if err := Abort(context.Background(), s, c, r); err != nil || !f.deleted || r.State != "Aborted" {
		t.Fatal(err, r.State)
	}
}

func TestCheckedPartWithholdsCorruptTail(t *testing.T) {
	for _, want := range []journal.Part{{SHA256: "different"}, {CRC64: testCRC([]byte("abc"))}} {
		p := &checkedPart{src: bytes.NewReader([]byte("bad")), left: 3, h: want.ExistingDigest(), want: want}
		if b, err := io.ReadAll(p); err == nil || len(b) == 3 || p.valid.Load() {
			t.Fatal(b, err)
		}
	}
}

func TestStageKilledBeforeEOF(t *testing.T) {
	if dir := os.Getenv("TBOX_TEST_KILL_STAGE"); dir != "" {
		s, err := journal.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		s.MaxSpoolBytes = 16
		_, err = s.StageParts(context.Background(), "scope", "file", bytes.NewReader([]byte("12345678")), 8, 8, &journal.PartPipeline{PartSize: 4, Ready: func(r *journal.Record) error {
			if err := s.Save(r); err != nil {
				return err
			}
			self, err := os.FindProcess(os.Getpid())
			if err != nil {
				return err
			}
			return self.Kill()
		}})
		t.Fatal("expected abrupt termination", err)
	}
	dir := filepath.Join(t.TempDir(), "state")
	child := exec.Command(os.Args[0], "-test.run=^TestStageKilledBeforeEOF$")
	child.Env = append(os.Environ(), "TBOX_TEST_KILL_STAGE="+dir)
	err := child.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		// Process.Kill calls TerminateProcess with exit code 1.
		if exit.ExitCode() != 1 {
			t.Fatal(exit)
		}
	} else if exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatal(exit)
	}
	s, err := journal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	records, err := s.Records()
	if err != nil || len(records) != 1 || records[0].State != "Staging" || len(records[0].Parts) != 1 || records[0].SHA256 != "" {
		t.Fatal(records, err)
	}
	if f, err := s.Data(&records[0]); err == nil {
		f.Close()
		t.Fatal("accepted preallocated partial file")
	}
}

func TestPipelineReplacementDuringReadback(t *testing.T) {
	m, c, s, old, b := fixture(t)
	defer s.Close()
	old.State = "Aborted"
	if err := s.Save(old); err != nil {
		t.Fatal(err)
	}
	var local string
	m.onContentRead = func() {
		if err := os.Rename(local, local+".old"); err != nil {
			t.Error(err)
		}
		if err := os.WriteFile(local, b, 0600); err != nil {
			t.Error(err)
		}
	}
	r, err := Pipeline(context.Background(), s, c, old.Scope, old.Path, bytes.NewReader(b), old.Size, old.Size, func(r *journal.Record) error {
		local = filepath.Join(s.Dir, r.ID+".data")
		return nil
	}, &Timing{})
	if err == nil || r == nil || r.State != "CommitSent" || m.confirm != 1 {
		t.Fatal(err, r)
	}
}
