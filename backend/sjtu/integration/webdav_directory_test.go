package integration

import (
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nyte/TboxRclone/backend/sjtu"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/recovery"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs/config/configmap"
)

func checkDAVMutation(t *testing.T, base, method, src, dst, overwrite string, want int) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, base+"/"+src, nil)
	if err != nil {
		t.Fatal(err)
	}
	if dst != "" {
		req.Header.Set("Destination", base+"/"+dst)
	}
	if overwrite != "" {
		req.Header.Set("Overwrite", overwrite)
	}
	client := http.Client{Timeout: 10 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != want {
		t.Fatalf("%s /%s -> /%s: got %d, want %d", method, src, dst, res.StatusCode, want)
	}
}

// After a lost DELETE response the upstream VFS may still cache the entry.
// Verify the actual mutation independently of that cache.
func assertCloudMissing(t *testing.T, f *sjtu.Fs, remote string) {
	t.Helper()
	if _, err := f.Client.Info(t.Context(), contractRoot+"/"+remote); !smh.IsStatus(err, 404) {
		t.Fatalf("expected cloud 404 for %s, got %v", remote, err)
	}
}

func TestWebDAVDirectoryDelete(t *testing.T) {
	for _, mode := range []string{"recursive", "purge off", "empty", "root", "lost", "no retention", "busy", "no feature", "delete off", "partial"} {
		t.Run(mode, func(t *testing.T) {
			sim, f := purgeFixture(t)
			target, status := "tree/", 204
			want := []string{"tree/sub/file", "tree/sub", "tree"}
			switch mode {
			case "purge off":
				f.Opt.LabPurge = false
			case "no retention":
				sim.recycled = nil
			case "no feature":
				f.Features().Purge = nil
			case "empty":
				sim.putDir(contractRoot + "/empty")
				target, want = "empty", []string{"empty"}
			case "root":
				// Refuse the first child in the simulator to prove VFS started recursion.
				target, status, want = "", 405, want[:1]
			case "delete off":
				f.Opt.LabDelete = false
				status, want = 405, nil
			case "lost":
				status, want = 405, want[:1]
			case "partial":
				status, want = 405, want[:2]
			case "busy":
				release, err := f.AcquirePath(contractRoot+"/tree/sub/file", false, false)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				status, want = 405, nil
			}
			var deletes atomic.Int32
			observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
				if r.Method != "DELETE" {
					return next.RoundTrip(r)
				}
				i := int(deletes.Add(1)) - 1
				kind, p, ok := sim.apiPath(r)
				q := r.URL.Query()
				if !ok || i >= len(want) || p != contractRoot+"/"+want[i] || q.Get("permanent") != "0" ||
					(kind == "directory" && q.Get("directory_only") != "1") ||
					(kind == "file" && q.Has("directory_only")) {
					t.Errorf("unexpected deletion %s %s", kind, p)
					return apiResponse(r, 403, "denied")
				}
				if mode == "root" || mode == "partial" && i == 1 {
					return apiResponse(r, 403, "denied")
				}
				res, err := next.RoundTrip(r)
				if mode == "lost" && err == nil {
					res.Body.Close()
					return nil, io.ErrUnexpectedEOF
				}
				return res, err
			})
			base := startDAV(t, f)
			checkDAVMutation(t, base, "HEAD", "tree/sub/file", "", "", 200)
			checkDAVMutation(t, base, "DELETE", target, "", "", status)
			if mode == "lost" {
				assertCloudMissing(t, f, "tree/sub/file")
			} else if len(want) > 0 && mode != "empty" && mode != "root" {
				checkDAVMutation(t, base, "HEAD", "tree/sub/file", "", "", 404)
			} else if readContents(t, f, "tree/sub/file") != "keep until purge" {
				t.Fatal("unexpected descendant change")
			}
			if int(deletes.Load()) != len(want) || readContents(t, f, "treehouse") != "sibling" {
				t.Fatal("unexpected delete count or sibling change", deletes.Load())
			}
			if mode == "lost" || mode == "partial" {
				checkDAVMutation(t, base, "HEAD", "tree/sub/", "", "", 200)
			}
			s, err := journal.Open(f.Opt.StateDir)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			records, err := s.Records()
			if err != nil || len(records) != len(want) {
				t.Fatal("wrong number of journal entries", len(records), err)
			}
			byPath := map[string]journal.Record{}
			for _, r := range records {
				byPath[r.Path] = r
			}
			for i, name := range want {
				r := byPath[contractRoot+"/"+name]
				kind, state := "rmdir", "Committed"
				if name == "tree/sub/file" {
					kind = "delete"
				}
				if mode == "lost" {
					state = "DeleteUnknown"
				}
				if mode == "root" || mode == "partial" && i == 1 {
					state = "Rejected"
				}
				if r.Kind != kind || r.State != state || !r.SpoolReleased || (state == "Committed" && r.RecycledID != "local-recycle") {
					t.Fatalf("wrong journal record for %s: %+v", name, r)
				}
				if state == "DeleteUnknown" {
					if err := recovery.Reconcile(t.Context(), s, f.Client, &r); err != nil || r.State != "Committed" || deletes.Load() != 1 {
						t.Fatal("unsafe reconciliation", err)
					}
				}
			}
		})
	}
}

func TestWebDAVDirectoryOverwrite(t *testing.T) {
	for _, method := range []string{"COPY", "MOVE"} {
		for _, mode := range []string{"explicit", "default", "forbidden", "no purge", "no overwrite", "missing", "ancestor", "descendant", "alias", "lost delete", "no move", "stale source", "failed install", "busy source"} {
			if mode == "no move" && method != "MOVE" {
				continue
			}
			t.Run(method+"/"+mode, func(t *testing.T) {
				sim := newContractSMH(t)
				for _, dir := range []string{"src", "dst", "dst/sub"} {
					sim.putDir(contractRoot + "/" + dir)
				}
				sim.seedFile("src/new", "replacement", "")
				sim.seedFile("dst/sub/old", "original", "")
				config := configmap.Simple{"lab_move": "true", "lab_purge": "true"}
				src, dst, overwrite, status := "src", "dst", "T", 403
				switch mode {
				case "explicit":
					status = 204
				case "default":
					overwrite, status = "", 204
				case "forbidden":
					overwrite, status = "F", 412
				case "no purge":
					status = 204
					config["lab_purge"] = "false"
				case "no overwrite":
					status = 204
					config["lab_overwrite"] = "false"
				case "stale source", "busy source":
					if method == "COPY" {
						status = 500
					}
				case "no move":
					config["lab_move"] = "false"
				case "missing":
					src = "missing"
					if method == "COPY" {
						status = 404
					}
				case "ancestor":
					src = "dst/sub"
				case "descendant":
					src, dst = "dst", "dst/missing"
				case "alias":
					src = "DST/"
				}
				f := capabilityFS(t, sim, config)
				var deletes, writes atomic.Int32
				observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
					if r.Method != "DELETE" {
						if r.Method != "GET" && r.Method != "HEAD" {
							writes.Add(1)
							if mode == "failed install" {
								return apiResponse(r, 403, "denied")
							}
						}
						return next.RoundTrip(r)
					}
					i := int(deletes.Add(1)) - 1
					kind, p, ok := sim.apiPath(r)
					want := []string{"dst/sub/old", "dst/sub", "dst"}
					if !ok || i >= len(want) || p != contractRoot+"/"+want[i] || r.URL.Query().Get("permanent") != "0" ||
						(kind == "directory" && r.URL.Query().Get("directory_only") != "1") {
						t.Errorf("unexpected recursive removal %s %s", kind, p)
					}
					res, err := next.RoundTrip(r)
					if mode == "lost delete" && err == nil {
						res.Body.Close()
						return nil, io.ErrUnexpectedEOF
					}
					return res, err
				})
				base := startDAV(t, f)
				checkDAVMutation(t, base, "HEAD", "dst/sub/old", "", "", 200)
				if mode == "stale source" {
					checkDAVMutation(t, base, "HEAD", "src/new", "", "", 200)
					sim.mu.Lock()
					delete(sim.nodes, key(contractRoot+"/src"))
					delete(sim.nodes, key(contractRoot+"/src/new"))
					sim.mu.Unlock()
				}
				func() {
					if mode == "busy source" {
						release, err := f.AcquirePath(contractRoot+"/src/new", true, false)
						if err != nil {
							t.Fatal(err)
						}
						defer release()
					}
					checkDAVMutation(t, base, method, src, dst, overwrite, status)
				}()
				wantDeletes := int32(0)
				switch {
				case mode == "lost delete":
					wantDeletes = 1
				case status == 204 || mode == "failed install" || mode == "stale source" || mode == "busy source" || mode == "no move" || method == "MOVE" && mode == "missing":
					wantDeletes = 3
				}
				if deletes.Load() != wantDeletes {
					t.Fatalf("got %d deletes, want %d", deletes.Load(), wantDeletes)
				}
				if mode == "lost delete" {
					assertCloudMissing(t, f, "dst/sub/old")
				} else if wantDeletes > 0 {
					checkDAVMutation(t, base, "HEAD", "dst/sub/old", "", "", 404)
				} else if readContents(t, f, "dst/sub/old") != "original" {
					t.Fatal("rejection modified destination")
				}
				if status != 204 {
					if wantDeletes < 3 && writes.Load() != 0 {
						t.Fatal("unexpected write count", writes.Load())
					}
				} else if readContents(t, f, "dst/new") != "replacement" {
					t.Fatal("missing replacement")
				}
				if mode == "stale source" || method == "MOVE" && status == 204 {
					if _, err := f.Client.Info(t.Context(), contractRoot+"/src"); !smh.IsStatus(err, 404) {
						t.Fatal("source still present", err)
					}
				} else if readContents(t, f, "src/new") != "replacement" {
					t.Fatal("source damaged")
				}
			})
		}
	}
}

func TestWebDAVCrossTypeOverwrite(t *testing.T) {
	for _, method := range []string{"COPY", "MOVE"} {
		for _, source := range []string{"file", "tree"} {
			t.Run(method+"/"+source, func(t *testing.T) {
				sim := newContractSMH(t)
				sim.seedFile("file", "file data", "")
				sim.putDir(contractRoot + "/tree")
				sim.seedFile("tree/child", "child data", "")
				f := capabilityFS(t, sim, configmap.Simple{"lab_move": "true", "lab_overwrite": "false", "lab_purge": "false"})
				base := startDAV(t, f)
				dst, suffix, want := "tree", "", "file data"
				if source == "tree" {
					dst, suffix, want = "file", "/child", "child data"
				}
				checkDAVMutation(t, base, method, source, dst, "T", 204)
				if readContents(t, f, dst+suffix) != want {
					t.Fatal("incorrect replacement")
				}
				if method == "MOVE" {
					checkDAVMutation(t, base, "HEAD", source+suffix, "", "", 404)
				} else if readContents(t, f, source+suffix) != want {
					t.Fatal("source changed")
				}
			})
		}
	}
}

func TestWebDAVFileOverwriteWithoutPurge(t *testing.T) {
	for _, tc := range []struct {
		method, disabled string
		status, deletes  int
	}{
		{"COPY", "lab_move", 204, 1},
		{"COPY", "lab_delete", 403, 0},
		{"COPY", "lab_overwrite", 204, 1},
		{"MOVE", "lab_purge", 204, 1},
		{"MOVE", "lab_delete", 403, 0},
		{"MOVE", "lab_move", 204, 2},
		{"MOVE", "lab_overwrite", 204, 1},
	} {
		t.Run(tc.method+"/without_"+tc.disabled, func(t *testing.T) {
			sim := newContractSMH(t)
			sim.seedFile("src", "new contents", "")
			sim.seedFile("dst", "old", "")
			config := configmap.Simple{"lab_move": "true"}
			config[tc.disabled] = "false"
			f := capabilityFS(t, sim, config)
			var deletes atomic.Int32
			observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
				if r.Method == "DELETE" {
					deletes.Add(1)
				}
				return next.RoundTrip(r)
			})
			base := startDAV(t, f)
			checkDAVMutation(t, base, tc.method, "src", "dst", "F", 412)
			if readContents(t, f, "dst") != "old" || deletes.Load() != 0 {
				t.Fatal("destination modified despite Overwrite: F")
			}
			checkDAVMutation(t, base, tc.method, "src", "dst", "T", tc.status)
			want := "old"
			if tc.status == 204 {
				want = "new contents"
			}
			if got := readContents(t, f, "dst"); got != want || int(deletes.Load()) != tc.deletes {
				t.Fatalf("destination %q, deletes %d", got, deletes.Load())
			}
		})
	}
}

// After a partial failure a new user request traverses the current tree.
// It must never replay the removed child from a saved work list.
func TestWebDAVDirectoryDeleteRetry(t *testing.T) {
	sim, f := purgeFixture(t)
	f.Opt.LabPurge = false
	var calls atomic.Int32
	want := []string{"tree/sub/file", "tree/sub", "tree/sub", "tree"}
	observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
		if r.Method != http.MethodDelete {
			return next.RoundTrip(r)
		}
		i := int(calls.Add(1)) - 1
		_, p, ok := sim.apiPath(r)
		if !ok || i >= len(want) || p != contractRoot+"/"+want[i] {
			t.Errorf("unexpected deletion %s", p)
			return apiResponse(r, 403, "denied")
		}
		if i == 1 {
			return apiResponse(r, 403, "denied")
		}
		return next.RoundTrip(r)
	})
	base := startDAV(t, f)
	checkDAVMutation(t, base, "DELETE", "tree", "", "", 405)
	checkDAVMutation(t, base, "HEAD", "tree/sub/file", "", "", 404)
	if calls.Load() != 2 {
		t.Fatal("automatic retry")
	}
	checkDAVMutation(t, base, "DELETE", "tree", "", "", 204)
	checkDAVMutation(t, base, "HEAD", "tree", "", "", 404)
	records, err := (&journal.Store{Dir: f.Opt.StateDir}).Records()
	if err != nil || len(records) != len(want) || int(calls.Load()) != len(want) {
		t.Fatal("missing progress after manual retry", err, len(records), calls.Load())
	}
}
