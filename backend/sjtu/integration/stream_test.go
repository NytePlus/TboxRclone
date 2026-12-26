package integration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nyte/TboxRclone/backend/sjtu"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/nyte/TboxRclone/internal/sjtu/transfer"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/object"
)

func streamFS(t *testing.T, s *contractSMH, mode string) *sjtu.Fs {
	t.Helper()
	f := capabilityFS(t, s, configmap.Simple{"upload_mode": mode, "max_spool": "1B", "multipart_part_size": "1Mi", "multipart_concurrency": "2", "multipart_batch_size": "2"})
	if f.Opt.MaxSpool != 1 || f.Client.MultipartPartSize != 1<<20 || f.Client.MultipartWorkers != 2 {
		t.Fatal("test must exercise an exact one-byte spool budget and two 1 MiB chunks")
	}
	return f
}

func putInput(ctx context.Context, f *sjtu.Fs, in io.Reader, size int64) error {
	src := object.NewStaticObjectInfo("stream.bin", time.Now(), size, true, nil, f)
	_, err := f.Put(ctx, in, src)
	return err
}

type countedInput struct {
	io.Reader
	n atomic.Int64
}

func (in *countedInput) Read(p []byte) (int, error) {
	n, err := in.Reader.Read(p)
	in.n.Add(int64(n))
	return n, err
}

func TestExplicitUploadModes(t *testing.T) {
	for _, mode := range []string{"simple", "multipart"} {
		t.Run(mode, func(t *testing.T) {
			sim := newContractSMH(t)
			f := streamFS(t, sim, mode)
			input := strings.Repeat("0123456789abcdef", 4096)
			if mode == "multipart" {
				input = strings.Repeat("multichunk", 420000)
			}
			size := int64(len(input))
			reader := &countedInput{Reader: strings.NewReader(input)}
			var inits, puts, renews, confirms, reads atomic.Int32
			observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
				q := r.URL.Query()
				switch {
				case strings.HasPrefix(r.URL.Path, "/data/"):
					if puts.Add(1) == 1 {
						consumed := reader.n.Load()
						if mode == "simple" && consumed != 0 || mode == "multipart" && consumed > 2<<20 {
							t.Errorf("%s read %d bytes before the first data request", mode, consumed)
						}
					}
					if r.Method != "PUT" || q.Has("access_token") || r.Header.Get("x-local-contract") != "1" {
						t.Error("invalid data request")
					}
					if (mode == "multipart") != q.Has("partNumber") {
						t.Error("wrong transport mode")
					}
				case q.Has("filesize"):
					inits.Add(1)
					if (mode == "simple") != (r.Method == "PUT") || q.Get("conflict_resolution_strategy") != "ask" {
						t.Error("wrong initialization")
					}
				case q.Has("renew"):
					renews.Add(1)
				case q.Has("confirm"):
					confirms.Add(1)
					if q.Get("conflict_resolution_strategy") != "ask" {
						t.Error("confirmation did not preserve ask")
					}
				case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/v1/file/") && !q.Has("upload"):
					reads.Add(1)
				}
				return next.RoundTrip(r)
			})
			if err := putInput(t.Context(), f, reader, size); err != nil {
				t.Fatal(err)
			}
			if inits.Load() != 1 || confirms.Load() != 1 || reads.Load() != 1 {
				t.Fatal("expected one init, confirm, and verification read", inits.Load(), confirms.Load(), reads.Load())
			}
			if mode == "multipart" && (puts.Load() != 5 || renews.Load() != 2) || mode == "simple" && (puts.Load() != 1 || renews.Load() != 0) {
				t.Fatalf("signed uploads %d, renewals %d", puts.Load(), renews.Load())
			}
			rec := oneRemoteRecord(t, f)
			digest := sha256.Sum256([]byte(input))
			if rec.Kind != mode || rec.State != "Committed" || rec.Size != size || rec.SHA256 != hex.EncodeToString(digest[:]) {
				t.Fatalf("invalid stream receipt: %+v", rec)
			}
			body, err := os.ReadFile(filepath.Join(f.Opt.StateDir, rec.ID+".json"))
			if err != nil || strings.Contains(string(body), "local-test-token") || strings.Contains(string(body), "x-local-contract") || strings.Contains(string(body), "/data/") || strings.Contains(string(body), "access_token") {
				t.Fatal("secret persisted in receipt", err)
			}
			if got := readContents(t, f, "stream.bin"); got != input {
				t.Fatal("independent read mismatch")
			}
		})
	}
}

func TestDurableUploadPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, mode, input string
		size              int64
		overwrite         bool
	}{
		{"default", "durable", "abc", 3, false},
		{"unknown", "multipart", "abc", -1, false},
		{"empty", "simple", "", 0, false},
		{"larger than simple limit", "simple", strings.Repeat("x", 1<<20+1), 1<<20 + 1, false},
		{"overwrite", "multipart", "abc", 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sim := newContractSMH(t)
			opt := configmap.Simple{}
			if tc.mode != "durable" {
				opt["upload_mode"] = tc.mode
			}
			f := capabilityFS(t, sim, opt)
			if tc.overwrite {
				sim.seedFile("stream.bin", "old", "")
			}
			if err := putInput(t.Context(), f, strings.NewReader(tc.input), tc.size); err != nil {
				t.Fatal(err)
			}
			s, err := journal.Open(f.Opt.StateDir)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			rs, err := s.Records()
			if err != nil || len(rs) != 1 || rs[0].Streaming() || rs[0].State != "Committed" || rs[0].Overwrite != tc.overwrite {
				t.Fatalf("durable policy: %+v %v", rs, err)
			}
			b, err := os.ReadFile(filepath.Join(f.Opt.StateDir, rs[0].ID+".data"))
			if err != nil || string(b) != tc.input {
				t.Fatal("durable source missing", err)
			}
		})
	}
}

type streamTerminalError struct {
	remaining int
	err       error
}

func (r *streamTerminalError) Read(p []byte) (int, error) {
	n := min(r.remaining, len(p))
	clear(p[:n])
	r.remaining -= n
	if r.remaining == 0 {
		return n, r.err
	}
	return n, nil
}

func TestStreamInputFailuresDoNotPublish(t *testing.T) {
	for _, mode := range []string{"simple", "multipart"} {
		for _, failure := range []string{"short", "extra", "last byte error", "cancelled", "HTTP 403", "bad renewal"} {
			if failure == "bad renewal" && mode == "simple" {
				continue
			}
			t.Run(mode+"/"+failure, func(t *testing.T) {
				sim := newContractSMH(t)
				f := streamFS(t, sim, mode)
				size := int64(31)
				if mode == "multipart" {
					size = 1 << 20
				}
				if failure == "bad renewal" {
					size = 3 << 20
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var input io.Reader = strings.NewReader(strings.Repeat("x", int(size)))
				terminal := errors.New("input lost on last byte")
				switch failure {
				case "short":
					input = strings.NewReader("short")
				case "extra":
					input = io.MultiReader(input, strings.NewReader("+"))
				case "last byte error":
					input = &streamTerminalError{int(size), terminal}
				}
				var confirms, aborts atomic.Int32
				observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
					if r.URL.Query().Has("confirm") {
						confirms.Add(1)
					}
					if r.Method == "DELETE" {
						if !r.URL.Query().Has("upload") || strings.HasSuffix(r.URL.Path, "/stream.bin") {
							t.Error("aborted a file path")
						}
						aborts.Add(1)
					}
					if strings.HasPrefix(r.URL.Path, "/data/") {
						switch failure {
						case "cancelled":
							cancel()
							r.Body.Close()
							return nil, context.Canceled
						case "HTTP 403":
							return apiResponse(r, 403, "denied")
						}
					}
					if failure == "bad renewal" && r.URL.Query().Has("renew") {
						return apiResponse(r, 200, `{"confirmKey":"other","uploadId":"other"}`)
					}
					return next.RoundTrip(r)
				})
				err := putInput(ctx, f, input, size)
				checkMutationError(t, err)
				if failure == "last byte error" && !errors.Is(err, terminal) {
					t.Fatal("lost source failure", err)
				}
				if confirms.Load() != 0 || aborts.Load() != 1 {
					t.Fatalf("confirm=%d abort=%d err=%v", confirms.Load(), aborts.Load(), err)
				}
				if rec := oneRemoteRecord(t, f); rec.State != "Aborted" {
					t.Fatal(rec.State, err)
				}
				if _, err = f.Client.Info(t.Context(), contractRoot+"/stream.bin"); !smh.IsStatus(err, 404) {
					t.Fatal("prefix appeared", err)
				}
			})
		}
	}
}

func TestStreamLostConfirmAndRecovery(t *testing.T) {
	for _, mode := range []string{"simple", "multipart"} {
		t.Run(mode, func(t *testing.T) {
			sim := newContractSMH(t)
			f := streamFS(t, sim, mode)
			var confirms, aborts atomic.Int32
			var deny atomic.Bool
			deny.Store(true)
			observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
				if r.Method == "DELETE" {
					aborts.Add(1)
				}
				if r.URL.Query().Has("confirm") {
					confirms.Add(1)
					res, err := next.RoundTrip(r)
					if err != nil {
						return res, err
					}
					res.Body.Close()
					return nil, io.ErrUnexpectedEOF
				}
				if r.URL.Query().Has("upload") && deny.Load() {
					return apiResponse(r, 403, "")
				}
				return next.RoundTrip(r)
			})
			err := putInput(t.Context(), f, strings.NewReader("content"), 7)
			checkMutationError(t, err)
			if !errors.Is(err, smh.ErrUnknown) {
				t.Fatal("unknown outcome lost", err)
			}
			rec := oneRemoteRecord(t, f)
			if rec.State != "Unknown" || rec.SHA256 == "" {
				t.Fatal(rec.State)
			}
			if err = putInput(t.Context(), f, strings.NewReader("overwrite"), 9); !errors.Is(err, journal.ErrPending) {
				t.Fatal("ambiguous upload did not reserve target", err)
			}
			deny.Store(false)
			if err = recoverRecord(t, f, &rec); err != nil || rec.State != "Committed" {
				t.Fatal("read-only verification failed", err)
			}
			if confirms.Load() != 1 || aborts.Load() != 0 {
				t.Fatal("commit replayed or aborted")
			}
			s, err := journal.Open(f.Opt.StateDir)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err = transfer.Resume(t.Context(), s, f.Client, &rec); err == nil {
				t.Fatal("streamed operation treated as durable")
			}
		})
	}
}
