package test

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/operations"
)

func purgeFixture(t *testing.T) (*contractSMH, *Fs) {
	t.Helper()
	s := newContractSMH(t)
	s.putDir(contractRoot + "/tree")
	s.putDir(contractRoot + "/tree/sub")
	s.seedFile("tree/sub/file", "keep until purge", "")
	s.seedFile("treehouse", "sibling", "")
	return s, capabilityFS(t, s, configmap.Simple{"lab_purge": "true"})
}

func TestPurgeOneRequest(t *testing.T) {
	for _, mode := range []string{"child", "subroot", "async"} {
		t.Run(mode, func(t *testing.T) {
			sim, f := purgeFixture(t)
			var deletes, polls atomic.Int32
			observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
				if r.Method == "DELETE" {
					deletes.Add(1)
					if !strings.HasSuffix(r.URL.Path, "/"+contractRoot+"/tree") || r.URL.Query().Get("permanent") != "0" || r.URL.Query().Get("directory_only") != "0" {
						t.Error("unexpected or permanent deletion")
					}
					if mode == "async" {
						res, err := next.RoundTrip(r)
						if err != nil {
							return res, err
						}
						res.Body.Close()
						return apiResponse(r, 202, `{"taskId":99}`)
					}
				}
				if strings.HasPrefix(r.URL.Path, "/api/v1/task/") {
					polls.Add(1)
					return apiResponse(r, 200, `[{"taskId":99,"status":200,"result":{"recycledItemId":9007199254740993}}]`)
				}
				return next.RoundTrip(r)
			})
			dir := "tree"
			if mode == "subroot" {
				f.BackendRoot += "/tree"
				dir = ""
			}
			if f.Features().Purge == nil {
				t.Fatal("missing purge")
			}
			if err := operations.Purge(t.Context(), f, dir); err != nil {
				t.Fatal(err)
			}
			rec := oneRemoteRecord(t, f)
			if rec.Kind != "purge" || rec.State != "Committed" || rec.RecycledID != "9007199254740993" || deletes.Load() != 1 || mode == "async" && polls.Load() != 1 {
				t.Fatalf("unexpected receipt or number of submissions: %+v", rec)
			}
			f.BackendRoot = contractRoot
			if _, err := f.NewObject(t.Context(), "tree/sub/file"); !errors.Is(err, fs.ErrorObjectNotFound) {
				t.Fatal("child still present", err)
			}
			if readContents(t, f, "treehouse") != "sibling" {
				t.Fatal("sibling changed")
			}
			sim.mu.Lock()
			defer sim.mu.Unlock()
			if len(sim.recycled) != 2 {
				t.Fatal("unexpected number of recycle receipts")
			}
		})
	}
}

func TestPurgeGuards(t *testing.T) {
	sim, f := purgeFixture(t)
	var writes atomic.Int32
	noWrites := func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
		if r.Method != "GET" {
			writes.Add(1)
		}
		return next.RoundTrip(r)
	}
	observeRequests(f, noWrites)
	ordinary := capabilityFS(t, sim, nil)
	observeRequests(ordinary, noWrites)
	// A nil or CantPurge feature would trigger per-file deletion here.
	err := operations.Purge(t.Context(), ordinary, "tree")
	if !errors.Is(err, fs.ErrorPermissionDenied) {
		t.Fatal("ordinary deletes enabled recursion", err)
	}
	for _, flag := range []*bool{&f.Opt.LabWrites, &f.Opt.LabDelete, &f.Opt.LabPurge} {
		*flag = false
		err = f.Purge(t.Context(), "tree")
		*flag = true
		checkMutationError(t, err)
	}
	for _, test := range []struct{ root, path string }{
		{"", ""}, {"", contractRoot}, {"", "elsewhere"}, {"codex-api-lab", "local-contract"},
		{contractRoot, ""}, {contractRoot, "../escape"}, {contractRoot, "Tree"}, {contractRoot, "treehouse"}, {contractRoot, "missing"},
	} {
		f.BackendRoot = test.root
		checkMutationError(t, f.Purge(t.Context(), test.path))
	}
	f.BackendRoot = contractRoot
	if err = f.Rmdir(t.Context(), "tree"); !errors.Is(err, fs.ErrorDirectoryNotEmpty) {
		t.Fatal("Rmdir deleted children", err)
	}
	for _, p := range []string{"tree", "TREE/sub", "Tree/sub/file"} {
		release, err := f.AcquirePath(contractRoot+"/"+p, false, false)
		if err != nil {
			t.Fatal(err)
		}
		err = f.Purge(t.Context(), "tree")
		release()
		if !errors.Is(err, ErrPathBusy) {
			t.Fatal("busy subtree unprotected", p, err)
		}
	}
	s, err := f.BeginMutation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Store.BeginCopy(t.Context(), s.Scope, contractRoot+"/TREE/sub/file", contractRoot+"/out", "v1", "", 1, false)
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	err = f.Purge(t.Context(), "tree")
	if !errors.Is(err, journal.ErrPending) || writes.Load() != 0 {
		t.Fatal("purge crossed a pending source", err, writes.Load())
	}
}

func TestPurgeRequiresRetentionEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"empty", 200, `{"totalNum":0,"contents":[]}`},
		{"invalid", 200, `{}`},
		{"no remaining time", 200, `{"totalNum":1,"contents":[{"spaceId":"local-space","recycledItemId":7,"originalPath":["a"],"remainingTime":0}]}`},
		{"other space", 200, `{"totalNum":1,"contents":[{"spaceId":"other","recycledItemId":7,"originalPath":["a"],"remainingTime":4}]}`},
		{"denied", 403, `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, f := purgeFixture(t)
			var writes atomic.Int32
			observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
				if r.Method != "GET" {
					writes.Add(1)
				}
				if strings.HasPrefix(r.URL.Path, "/api/v1/recycled/") {
					return apiResponse(r, tc.status, tc.body)
				}
				return next.RoundTrip(r)
			})
			err := operations.Purge(t.Context(), f, "tree")
			checkMutationError(t, err)
			if writes.Load() != 0 || readContents(t, f, "tree/sub/file") != "keep until purge" {
				t.Fatal("unexpected delete without retention")
			}
		})
	}
}

func TestPurgeUnknownNeverFallsBackOrReplays(t *testing.T) {
	for _, mode := range []string{"lost", "partial", "no receipt", "missing ID", "wrong ID", "wrong path", "not visible yet", "recreated", "task failed", "task no result"} {
		t.Run(mode, func(t *testing.T) {
			sim, f := purgeFixture(t)
			var deletes, lookups atomic.Int32
			observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
				if strings.HasPrefix(r.URL.Path, "/api/v1/recycled/") && lookups.Add(1) > 1 {
					if mode == "wrong path" {
						return apiResponse(r, 200, `{"totalNum":1,"contents":[{"spaceId":"local-space","recycledItemId":9007199254740993,"originalPath":["other"],"type":"dir","remainingTime":2}]}`)
					}
					if mode == "not visible yet" && lookups.Load() == 2 {
						return apiResponse(r, 200, `{"totalNum":0,"contents":[]}`)
					}
				}
				if strings.HasPrefix(r.URL.Path, "/api/v1/task/") {
					if mode == "task failed" {
						return apiResponse(r, 200, `[{"taskId":12,"status":500}]`)
					}
					return apiResponse(r, 200, `[{"taskId":12,"status":204}]`)
				}
				if r.Method != "DELETE" {
					return next.RoundTrip(r)
				}
				deletes.Add(1)
				switch mode {
				case "partial":
					sim.mu.Lock()
					delete(sim.nodes, key(contractRoot+"/tree/sub/file"))
					sim.mu.Unlock()
					return apiResponse(r, 207, `{"recycledItemId":1}`)
				case "task failed", "task no result":
					return apiResponse(r, 202, `{"taskId":12}`)
				}
				res, err := next.RoundTrip(r)
				if err != nil {
					return res, err
				}
				switch mode {
				case "lost":
					res.Body.Close()
					return nil, io.ErrUnexpectedEOF
				case "no receipt":
					res.Body.Close()
					return apiResponse(r, 204, "")
				case "missing ID":
					res.Body.Close()
					return apiResponse(r, 200, `{}`)
				case "wrong ID":
					res.Body.Close()
					return apiResponse(r, 200, `{"recycledItemId":9007199254740994}`)
				case "recreated":
					sim.mu.Lock()
					sim.putDir(contractRoot + "/tree")
					sim.mu.Unlock()
					sim.seedFile("tree/new", "replacement", "")
				}
				return res, nil
			})
			err := operations.Purge(t.Context(), f, "tree")
			checkMutationError(t, err)
			if !errors.Is(err, smh.ErrUnknown) {
				t.Fatal("unsafe classified outcome", err)
			}
			rec := oneRemoteRecord(t, f)
			if rec.State == "Committed" || rec.State == "Rejected" {
				t.Fatal("unexpected terminal state", rec.State)
			}
			if err = f.Purge(t.Context(), "tree"); !errors.Is(err, journal.ErrPending) {
				t.Fatal("allowed replay", err)
			}
			if err = f.Mkdir(t.Context(), "TREE/new-child"); !errors.Is(err, journal.ErrPending) {
				t.Fatal("child creation bypassed reservation", err)
			}
			err = recoverRecord(t, f, &rec)
			if mode == "not visible yet" {
				if err != nil || rec.State != "Committed" {
					t.Fatal("receipt did not resolve", err)
				}
			} else if err == nil {
				t.Fatal("missing evidence led to false recovery")
			}
			if deletes.Load() != 1 {
				t.Fatal("dangerous fallback or replay", deletes.Load())
			}
			if mode == "recreated" {
				sim.mu.Lock()
				defer sim.mu.Unlock()
				if sim.nodes[key(contractRoot+"/tree/new")] == nil {
					t.Fatal("recreated child lost")
				}
			}
		})
	}
}

func TestWebDAVDeleteNeverPurges(t *testing.T) {
	_, f := purgeFixture(t)
	var deletes atomic.Int32
	observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
		if r.Method == "DELETE" {
			deletes.Add(1)
		}
		return next.RoundTrip(r)
	})
	client := http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequestWithContext(t.Context(), "DELETE", startDAV(t, f)+"/tree/", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusMethodNotAllowed || deletes.Load() != 0 || readContents(t, f, "tree/sub/file") != "keep until purge" {
		t.Fatalf("WebDAV DELETE returned %d, sent %d deletes", res.StatusCode, deletes.Load())
	}
}
