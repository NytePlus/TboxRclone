package integration

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nyte/TboxRclone/backend/sjtu"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/operations"
)

func purgeFixture(t *testing.T) (*contractSMH, *sjtu.Fs) {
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
			assertNoJournal(t, f)
			if deletes.Load() != 1 || mode == "async" && polls.Load() != 1 {
				t.Fatal("unexpected number of submissions or polls", deletes.Load(), polls.Load())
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
		if !errors.Is(err, sjtu.ErrPathBusy) {
			t.Fatal("busy subtree unprotected", p, err)
		}
	}
	s, err := f.BeginMutation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Store.BeginStream(t.Context(), s.Scope, contractRoot+"/TREE/sub/file", "multipart", 1)
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	err = f.Purge(t.Context(), "tree")
	if !errors.Is(err, journal.ErrPending) || writes.Load() != 0 {
		t.Fatal("purge crossed a pending upload", err, writes.Load())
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
	for _, mode := range []string{"lost", "partial", "no receipt", "missing ID", "recreated", "task failed", "task no result"} {
		t.Run(mode, func(t *testing.T) {
			sim, f := purgeFixture(t)
			var deletes, lookups atomic.Int32
			observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
				if strings.HasPrefix(r.URL.Path, "/api/v1/recycled/") {
					lookups.Add(1)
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
				case "recreated":
					sim.mu.Lock()
					sim.putDir(contractRoot + "/tree")
					sim.mu.Unlock()
					sim.seedFile("tree/new", "replacement", "")
					res.Body.Close()
					return nil, io.ErrUnexpectedEOF
				}
				return res, nil
			})
			err := operations.Purge(t.Context(), f, "tree")
			checkMutationError(t, err)
			want := smh.ErrUnknown
			if mode == "task failed" {
				want = smh.ErrTaskFailed
			}
			if !errors.Is(err, want) {
				t.Fatal("unsafe classified outcome", err)
			}
			assertNoJournal(t, f)
			if lookups.Load() != 1 {
				t.Fatal("unexpected recycle scan after request", lookups.Load())
			}
			if _, err := f.List(t.Context(), ""); err != nil {
				t.Fatal("cannot refresh parent", err)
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
