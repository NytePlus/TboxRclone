package integration

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nyte/TboxRclone/backend/sjtu"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/fserrors"
	"github.com/rclone/rclone/fs/operations"
)

func mustObject(t *testing.T, f *sjtu.Fs, name string) fs.Object {
	t.Helper()
	obj, err := f.NewObject(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

func readContents(t *testing.T, f *sjtu.Fs, name string) string {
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

// Check both in flight and after completion. A native operation must never
// create an intent, task file, or data spool, even transiently.
func assertNoJournal(t *testing.T, f *sjtu.Fs) {
	t.Helper()
	entries, err := os.ReadDir(f.Opt.StateDir)
	if err != nil && !os.IsNotExist(err) {
		t.Error(err)
	}
	for _, entry := range entries {
		switch entry.Name() {
		case "instance.lock", "write-root":
		default:
			t.Errorf("native operation created state file %q", entry.Name())
		}
	}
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
			assertNoJournal(t, f)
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
	src := mustObject(t, f, "source").(*sjtu.Object)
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
	for _, other := range []fs.Object{nil, (*sjtu.Object)(nil), mustObject(t, ro, "source")} {
		if _, err := f.Copy(t.Context(), other, "to"); err != fs.ErrorCantCopy {
			t.Fatal("expected direct fallback", err)
		}
	}
	for _, change := range []func(*sjtu.Fs){
		func(other *sjtu.Fs) { other.Client.Library = "other" },
		func(other *sjtu.Fs) { other.Client.Space = "other" },
		func(other *sjtu.Fs) { other.Client.Endpoint = "https://other.invalid" },
		func(other *sjtu.Fs) { other.WriteBoundary = "different" },
		func(other *sjtu.Fs) { other.Opt.StateDir = "different" },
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
	for _, claim := range []sjtu.AccessRequest{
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
		if !errors.Is(err, sjtu.ErrPathBusy) {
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
	assertNoJournal(t, f)
	if !errors.Is(err, os.ErrExist) || writes.Load() != 1 || readContents(t, f, "dest") != "old" {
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
	assertNoJournal(t, f)
	// The caller still sees an error even though the server published dst.
	if got := mustObject(t, f, "dst"); got.Size() != src.Size() {
		t.Fatal("cannot refresh after response loss")
	}
	if writes.Load() != 1 || reads.Load() != 0 {
		t.Fatal("rclone replayed or fell back", writes.Load(), reads.Load())
	}
}

func TestCopyAsyncTaskInMemory(t *testing.T) {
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
					assertNoJournal(t, f)
					if release, err := f.AcquireFile(contractRoot+"/dst", true); !errors.Is(err, sjtu.ErrPathBusy) {
						if release != nil {
							release()
						}
						t.Fatal("destination released while polling", err)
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
					return apiResponse(r, 200, `{"name":"dst","path":["codex-api-lab","local-contract","dst"],"type":"file","size":4,"crc64":"18446744073709551615","inode":"local-codex-api-lab/local-contract/dst","eTag":"`+src.(*sjtu.Object).Item.ETag+`"}`)
				}
				return next.RoundTrip(r)
			})
			_, err := f.Copy(ctx, src, "dst")
			assertNoJournal(t, f)
			switch mode {
			case "poll":
				if err != nil || polls.Load() != 2 {
					t.Fatal("task did not complete", err)
				}
			case "interrupted":
				checkMutationError(t, err)
				if !errors.Is(err, context.Canceled) || !errors.Is(err, smh.ErrUnknown) || polls.Load() != 1 {
					t.Fatal("cancellation lost", err)
				}
			case "failed":
				checkMutationError(t, err)
				if !errors.Is(err, smh.ErrTaskFailed) || errors.Is(err, smh.ErrUnknown) {
					t.Fatal("definitive task failure misclassified", err)
				}
			default:
				checkMutationError(t, err)
				if !errors.Is(err, smh.ErrUnknown) {
					t.Fatalf("false success %v", err)
				}
			}
			if release, err := f.AcquireFile(contractRoot+"/dst", true); err != nil {
				t.Fatal("destination remained locked", err)
			} else {
				release()
			}
			if writes.Load() != 1 {
				t.Fatalf("submitted %d times", writes.Load())
			}
		})
	}
}
