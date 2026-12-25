package test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/recovery"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/fserrors"
	"github.com/rclone/rclone/fs/operations"
)

func mustObject(t *testing.T, f *Fs, name string) fs.Object {
	t.Helper()
	obj, err := f.NewObject(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

func readContents(t *testing.T, f *Fs, name string) string {
	t.Helper()
	r, err := mustObject(t, f, name).Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r)
	if closeErr := r.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	return string(b)
}

func oneRemoteRecord(t *testing.T, f *Fs) journal.Record {
	t.Helper()
	s, err := journal.Open(f.Opt.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rs, err := s.Records()
	if err != nil || len(rs) != 1 {
		t.Fatalf("records=%d, err=%v", len(rs), err)
	}
	if !rs[0].SpoolReleased || (!rs[0].Streaming() && rs[0].SHA256 != "") {
		t.Fatal("unexpected local payload")
	}
	if _, err = os.Stat(filepath.Join(f.Opt.StateDir, rs[0].ID+".data")); !os.IsNotExist(err) {
		t.Fatal("remote operation created file spool")
	}
	return rs[0]
}

func recoverRecord(t *testing.T, f *Fs, r *journal.Record) error {
	t.Helper()
	s, err := journal.Open(f.Opt.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	return recovery.Reconcile(t.Context(), s, f.Client, r)
}

func apiResponse(r *http.Request, status int, body string) (*http.Response, error) {
	if r.Body != nil {
		r.Body.Close()
	}
	return &http.Response{Request: r, StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
}

func checkMutationError(t *testing.T, err error) {
	t.Helper()
	if err == nil || errors.Is(err, fs.ErrorCantCopy) || errors.Is(err, fs.ErrorCantPurge) ||
		!fserrors.IsNoRetryError(err) || !fserrors.IsNoLowLevelRetryError(err) || fserrors.ShouldRetry(err) {
		t.Fatalf("unexpected success, fallback, or retriable mutation: %v", err)
	}
}

func TestServerSideCopy(t *testing.T) {
	for _, overwrite := range []bool{false, true} {
		t.Run(map[bool]string{false: "new", true: "overwrite"}[overwrite], func(t *testing.T) {
			sim := newContractSMH(t)
			f := capabilityFS(t, sim, configmap.Simple{"max_upload": "1B", "max_spool": "1B"})
			const data = "cloud-only source bytes"
			sim.seedFile("源 +.txt", data, "text/plain")
			name, strategy := "nested/new.txt", "ask"
			if overwrite {
				name, strategy = "existing", "overwrite"
				sim.seedFile(name, "old", "")
			}
			src := mustObject(t, f, "源 +.txt")
			var copies, transfers atomic.Int32
			observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
				if strings.HasPrefix(r.URL.Path, "/api/v1/file/") {
					if r.Method == "PUT" && r.URL.Query().Get("conflict_resolution_strategy") == strategy {
						copies.Add(1)
					} else {
						transfers.Add(1)
					}
				}
				return next.RoundTrip(r)
			})
			if f.Features().Copy == nil {
				t.Fatal("Copy not advertised")
			}
			dst, err := f.Features().Copy(t.Context(), src, name)
			if err != nil || dst.Remote() != name || dst.Size() != src.Size() {
				t.Fatal(dst, err)
			}
			if copies.Load() != 1 || transfers.Load() != 0 {
				t.Fatalf("copies=%d data or delete calls=%d", copies.Load(), transfers.Load())
			}
			rec := oneRemoteRecord(t, f)
			if rec.State != "Committed" || rec.Kind != "copy" || rec.Overwrite != overwrite || rec.Size != int64(len(data)) {
				t.Fatalf("unexpected receipt: %+v", rec)
			}
			if readContents(t, f, src.Remote()) != data || readContents(t, f, name) != data || transfers.Load() != 2 {
				t.Fatal("source and destination failed independent reads")
			}
		})
	}
}

func TestCopyPreflight(t *testing.T) {
	sim := newContractSMH(t)
	sim.seedFile("source", "source bytes", "")
	sim.seedFile("Target", "before", "")
	sim.putDir(contractRoot + "/directory")
	f := capabilityFS(t, sim, nil)
	src := mustObject(t, f, "source").(*Object)
	var submissions atomic.Int32
	observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
		if r.Method != "GET" {
			submissions.Add(1)
		}
		return next.RoundTrip(r)
	})
	ro := capabilityFS(t, sim, configmap.Simple{"lab_writes": "false"})
	if ro.Features().Copy != nil {
		t.Fatal("read-only remote advertises Copy")
	}
	for _, other := range []fs.Object{nil, (*Object)(nil), mustObject(t, ro, "source")} {
		if _, err := f.Copy(t.Context(), other, "to"); err != fs.ErrorCantCopy {
			t.Fatal("expected direct fallback", err)
		}
	}
	for _, change := range []func(*Fs){
		func(other *Fs) { other.Client.Library = "other" },
		func(other *Fs) { other.Client.Space = "other" },
		func(other *Fs) { other.Client.Endpoint = "https://other.invalid" },
		func(other *Fs) { other.WriteBoundary = "different" },
		func(other *Fs) { other.Opt.StateDir = "different" },
	} {
		// Construct a separate client to avoid mutating the live test transport.
		other := capabilityFS(t, sim, nil)
		other.Opt.StateDir = f.Opt.StateDir
		o := *src
		o.Backend = other
		change(other)
		if _, err := f.Copy(t.Context(), &o, "to"); err != fs.ErrorCantCopy {
			t.Fatal("unsafe combination accepted", err)
		}
	}
	for _, target := range []string{"", "../escape", "source", "SOURCE", "target", "directory"} {
		_, err := f.Copy(t.Context(), src, target)
		checkMutationError(t, err)
	}
	f.Opt.LabOverwrite = false
	_, err := f.Copy(t.Context(), src, "Target")
	if !errors.Is(err, os.ErrExist) {
		t.Fatal("missing overwrite gate", err)
	}
	f.Opt.LabOverwrite = true
	for _, claim := range []AccessRequest{
		{Path: contractRoot + "/SOURCE", Write: true},
		{Path: contractRoot + "/cafe\u0301"},
		{Path: contractRoot, Tree: true, Write: true},
	} {
		release, err := f.AcquirePaths(claim)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.Copy(t.Context(), src, "CAFÉ")
		release()
		if !errors.Is(err, ErrPathBusy) {
			t.Fatal("busy path unprotected", claim, err)
		}
	}
	before := f.BackendRoot
	f.BackendRoot = ""
	_, err = f.Copy(t.Context(), src, "escape")
	f.BackendRoot = before
	checkMutationError(t, err)
	sim.seedFile("source", "source BYTES", "")
	_, err = f.Copy(t.Context(), src, "new")
	checkMutationError(t, err)
	if submissions.Load() != 0 || readContents(t, f, "Target") != "before" {
		t.Fatal("preflight changed remote")
	}
}

func TestCopyDefinitiveConflictPreservesTarget(t *testing.T) {
	sim := newContractSMH(t)
	f := capabilityFS(t, sim, nil)
	sim.seedFile("source", "new", "")
	sim.seedFile("dest", "old", "")
	var writes atomic.Int32
	observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
		if r.Method != "GET" {
			writes.Add(1)
			if r.Method != "PUT" || r.URL.Query().Get("conflict_resolution_strategy") != "overwrite" {
				t.Error("target was pre-deleted or copied locally")
			}
			return apiResponse(r, 409, `{"code":"SameNameDirectoryOrFileExists"}`)
		}
		return next.RoundTrip(r)
	})
	_, err := f.Copy(t.Context(), mustObject(t, f, "source"), "dest")
	checkMutationError(t, err)
	if !errors.Is(err, os.ErrExist) || writes.Load() != 1 || readContents(t, f, "dest") != "old" || oneRemoteRecord(t, f).State != "Rejected" {
		t.Fatalf("lost conflict information or old destination: %v", err)
	}
}

func TestCopyLostResponseNeverFallsBack(t *testing.T) {
	sim := newContractSMH(t)
	f := capabilityFS(t, sim, nil)
	sim.seedFile("src", "source", "")
	src := mustObject(t, f, "src")
	var writes, reads atomic.Int32
	observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
		resp, err := next.RoundTrip(r)
		if r.Method != "GET" {
			writes.Add(1)
			if resp != nil {
				resp.Body.Close()
			}
			return nil, io.ErrUnexpectedEOF
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/file/") {
			reads.Add(1)
		}
		return resp, err
	})
	_, err := operations.Copy(t.Context(), f, nil, "dst", src)
	if !errors.Is(err, smh.ErrUnknown) {
		t.Fatal(err)
	}
	r := oneRemoteRecord(t, f)
	if r.State != "RemoteUnknown" || !errors.Is(recoverRecord(t, f, &r), smh.ErrUnknown) {
		t.Fatal("false completion after lost response")
	}
	for _, target := range []string{"dst", "DST", "other"} {
		if _, err = f.Copy(t.Context(), src, target); !errors.Is(err, journal.ErrPending) {
			t.Fatal("missing reservation", err)
		}
	}
	if writes.Load() != 1 || reads.Load() != 0 {
		t.Fatal("rclone replayed or fell back", writes.Load(), reads.Load())
	}
}

func TestCopyAsyncTaskAndRecovery(t *testing.T) {
	for _, mode := range []string{"poll", "interrupted", "failed", "missing path", "renamed", "different bytes", "wrong CRC", "no result"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			sim := newContractSMH(t)
			f := capabilityFS(t, sim, nil)
			sim.seedFile("src", "data", "")
			src := mustObject(t, f, "src")
			var writes, polls atomic.Int32
			const task = "18446744073709551615"
			observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
				if r.Method == "PUT" {
					writes.Add(1)
					res, err := next.RoundTrip(r)
					if err != nil {
						return res, err
					}
					res.Body.Close()
					if mode == "different bytes" {
						sim.seedFile("dst", "xxxx", "")
					}
					return apiResponse(r, 202, `{"taskId":`+task+`}`)
				}
				if strings.HasPrefix(r.URL.Path, "/api/v1/task/") {
					if !strings.HasSuffix(r.URL.Path, "/"+task) || r.Method != "GET" {
						t.Fatal("invalid task lookup")
					}
					if polls.Add(1) == 1 {
						if mode == "interrupted" {
							cancel()
						}
						return apiResponse(r, 200, `[{"taskId":`+task+`,"status":202}]`)
					}
					body := `"status":200,"result":{"path":["codex-api-lab","local-contract","dst"]}`
					switch mode {
					case "failed":
						body = `"status":500`
					case "missing path":
						body = `"status":200,"result":{"path":null}`
					case "renamed":
						body = strings.ReplaceAll(body, "dst", "dst (1)")
					case "no result":
						body = `"status":204`
					}
					return apiResponse(r, 200, `[{"taskId":`+task+`,`+body+`}]`)
				}
				if mode == "wrong CRC" && r.Method == "GET" && writes.Load() == 1 && strings.HasSuffix(r.URL.Path, "/dst") {
					return apiResponse(r, 200, `{"name":"dst","path":["codex-api-lab","local-contract","dst"],"type":"file","size":4,"crc64":"18446744073709551615","inode":"local-codex-api-lab/local-contract/dst","eTag":"`+src.(*Object).Item.ETag+`"}`)
				}
				return next.RoundTrip(r)
			})
			_, err := f.Copy(ctx, src, "dst")
			record := oneRemoteRecord(t, f)
			if record.TaskID != task {
				t.Fatal("lost durable task ID")
			}
			switch mode {
			case "poll":
				if err != nil || record.State != "Committed" || polls.Load() != 2 {
					t.Fatal(record.State, err)
				}
			case "interrupted":
				if !errors.Is(err, context.Canceled) || record.State != "RemoteTask" {
					t.Fatal("cancellation lost", err)
				}
				if err = recoverRecord(t, f, &record); err != nil || record.State != "Committed" || polls.Load() != 2 {
					t.Fatal("read-only recovery", err)
				}
			default:
				checkMutationError(t, err)
				if record.State == "Committed" || !errors.Is(err, smh.ErrUnknown) {
					t.Fatalf("false success %v", err)
				}
				if mode == "failed" && !errors.Is(err, smh.ErrTaskFailed) {
					t.Fatal(err)
				}
				if _, err = f.Copy(t.Context(), src, "dst"); !errors.Is(err, journal.ErrPending) {
					t.Fatal(err)
				}
			}
			if writes.Load() != 1 {
				t.Fatalf("submitted %d times", writes.Load())
			}
		})
	}
}
