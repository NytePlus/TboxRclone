package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nyte/TboxRclone/backend/sjtu"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/recovery"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/nyte/TboxRclone/internal/sjtu/transfer"
	"github.com/nyte/TboxRclone/internal/testkit/leasefixture"
	"github.com/rclone/rclone/fs/config/configmap"
)

// Simulate a task that already took effect, but whose final response may
// never reach the caller. A later listing must not trigger another write.
func TestNativeAsyncOperations(t *testing.T) {
	for _, action := range []string{"mkdir", "move", "dirmove", "delete", "rmdir"} {
		for _, outcome := range []string{"done", "cancel", "partial", "failure"} {
			t.Run(action+"/"+outcome, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				sim := newContractSMH(t)
				sim.seedFile("file", "original", "")
				sim.putDir(contractRoot + "/dir")
				f := capabilityFS(t, sim, configmap.Simple{"lab_move": "true"})
				file := mustObject(t, f, "file")
				writes, polls := 0, 0
				observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
					if action != "delete" && action != "rmdir" {
						assertNoJournal(t, f)
					} else if strings.HasPrefix(r.URL.Path, "/api/v1/task/") {
						if r := assertDeleteState(t, f, action, "DeleteSent"); r.TaskID != "native" {
							t.Error("task ID not saved before polling")
						}
					}
					if r.Method != "GET" {
						writes++
						if outcome != "failure" {
							resp, err := next.RoundTrip(r)
							if err != nil {
								return nil, err
							}
							resp.Body.Close()
							if resp.StatusCode != 200 {
								t.Fatal("bad fixture", resp.StatusCode)
							}
						}
						return apiResponse(r, 202, `{"taskId":"native"}`)
					}
					if strings.HasPrefix(r.URL.Path, "/api/v1/task/") {
						polls++
						switch outcome {
						case "cancel":
							cancel()
							return apiResponse(r, 200, `[{"taskId":"native","status":202}]`)
						case "failure":
							return apiResponse(r, 200, `[{"taskId":"native","status":500}]`)
						case "partial":
							return apiResponse(r, 200, `[{"taskId":"native","status":207}]`)
						}
						return apiResponse(r, 200, `[{"taskId":"native","status":204}]`)
					}
					return next.RoundTrip(r)
				})
				var err error
				switch action {
				case "mkdir":
					err = f.Mkdir(ctx, "new")
				case "move":
					_, err = f.Move(ctx, file, "new")
				case "dirmove":
					err = f.DirMove(ctx, f, "dir", "new")
				case "delete":
					err = file.Remove(ctx)
				case "rmdir":
					err = f.Rmdir(ctx, "dir")
				}
				if outcome == "done" {
					if err != nil {
						t.Fatal(err)
					}
				} else {
					checkMutationError(t, err)
					if outcome == "failure" {
						if !errors.Is(err, smh.ErrTaskFailed) {
							t.Fatal(err)
						}
					} else if !errors.Is(err, smh.ErrUnknown) || outcome == "cancel" && !errors.Is(err, context.Canceled) {
						t.Fatal("expected uncertain outcome", err)
					}
				}
				if _, err := f.List(t.Context(), ""); err != nil {
					t.Fatal(err)
				}
				if action == "delete" || action == "rmdir" {
					state := map[string]string{"done": "Committed", "failure": "Rejected", "cancel": "DeleteUnknown", "partial": "DeleteUnknown"}[outcome]
					assertDeleteState(t, f, action, state)
				} else {
					assertNoJournal(t, f)
				}
				if writes != 1 || polls != 1 {
					t.Fatal("unexpected submissions or polls", writes, polls)
				}
			})
		}
	}
}

func TestNativeOperationsRespectPendingUpload(t *testing.T) {
	sim := newContractSMH(t)
	sim.seedFile("pending", "original", "")
	sim.seedFile("other", "second", "")
	f := capabilityFS(t, sim, configmap.Simple{"lab_move": "true"})
	src, other := mustObject(t, f, "pending"), mustObject(t, f, "other")
	session, err := f.BeginMutation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rec, err := session.Store.Prepare(t.Context(), session.Scope, contractRoot+"/pending", strings.NewReader("safe"), 4, 4)
	session.Close()
	if err != nil {
		t.Fatal(err)
	}
	observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
		t.Fatal("pending upload bypassed", r.Method)
		return nil, io.ErrUnexpectedEOF
	})
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if !errors.Is(err, journal.ErrPending) {
			t.Fatal("pending upload ignored", err)
		}
	}
	check(src.Remove(ctx))
	_, err = f.Copy(ctx, src, "elsewhere")
	check(err)
	_, err = f.Copy(ctx, other, "PENDING")
	check(err)
	_, err = f.Move(ctx, src, "elsewhere")
	check(err)
	_, err = f.Move(ctx, other, "PENDING")
	check(err)
	records, err := session.Store.Records()
	if err != nil || len(records) != 1 || records[0].ID != rec.ID || records[0].State != "Prepared" {
		t.Fatal("upload record changed", err)
	}
}

// Use rclone's real VFS and HTTP handler. Lose the reply only after the
// loopback SMH server has applied the write, then query the backend afresh.
func TestWebDAVNativeResponseLoss(t *testing.T) {
	for _, action := range []string{"DELETE", "MOVE", "DirMove"} {
		t.Run(action, func(t *testing.T) {
			sim := newContractSMH(t)
			f := capabilityFS(t, sim, configmap.Simple{"lab_move": "true", "max_upload": "1B", "max_spool": "1B"})
			const data = "existing cloud file"
			method, name, target := action, "src", "dst"
			if action == "DirMove" {
				method = "MOVE"
				sim.putDir(contractRoot + "/src")
				sim.seedFile("src/child", data, "")
				target = "dst/child"
			} else {
				sim.seedFile(name, data, "")
			}
			var writes, transfers atomic.Int32
			observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
				if r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/v1/file/") {
					transfers.Add(1)
				}
				res, err := next.RoundTrip(r)
				if r.Method == "GET" || err != nil {
					return res, err
				}
				writes.Add(1)
				res.Body.Close()
				if res.StatusCode != http.StatusOK {
					t.Errorf("unexpected fixture response %d", res.StatusCode)
				}
				return nil, io.ErrUnexpectedEOF
			})
			base := startDAV(t, f)
			req, err := http.NewRequestWithContext(t.Context(), method, base+"/"+name, nil)
			if err != nil {
				t.Fatal(err)
			}
			if method == "MOVE" {
				req.Header.Set("Destination", base+"/dst")
			}
			client := &http.Client{Timeout: 10 * time.Second}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode < 400 || writes.Load() != 1 || transfers.Load() != 0 {
				t.Fatal("false success, fallback or replay", resp.StatusCode, writes.Load(), transfers.Load())
			}
			if action == "DELETE" {
				assertDeleteState(t, f, "delete", "DeleteUnknown")
			} else {
				assertNoJournal(t, f)
			}
			if _, err := f.Client.Info(t.Context(), contractRoot+"/src"); !smh.IsStatus(err, 404) {
				t.Fatal("source still present", err)
			}
			if method == "MOVE" && readContents(t, f, target) != data {
				t.Fatal("destination changed")
			}
			if writes.Load() != 1 {
				t.Fatal("refresh triggered a write")
			}
		})
	}
}

// Simulate an upgrade with a pending non-upload record already on disk.
// Reconciliation may update this record but must never reissue the write.
func TestLegacyNativeRecovery(t *testing.T) {
	for _, kind := range []string{"delete", "rmdir", "copy", "purge"} {
		t.Run(kind, func(t *testing.T) {
			sim := newContractSMH(t)
			f := capabilityFS(t, sim, nil)
			s, err := journal.Open(f.Opt.StateDir)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			r := journal.Record{ID: strings.Repeat("1", 32), Kind: kind, State: "DeleteUnknown",
				Scope:     f.Client.Endpoint + "/" + f.Client.Library + "/" + f.Client.Space,
				WriteRoot: contractRoot, Path: contractRoot + "/dst", SpoolReleased: true}
			var taskResult string
			switch kind {
			case "copy":
				sim.seedFile("dst", "abc", "")
				r.State, r.TaskID, r.SourcePath = "RemoteTask", "7", contractRoot+"/src"
				r.Size, r.OldETag = 3, mustObject(t, f, "dst").(*sjtu.Object).Item.ETag
				taskResult = `{"path":["codex-api-lab","local-contract","dst"]}`
			case "purge":
				sim.recycled = append(sim.recycled, recycleFixture(123, r.Path))
				r.State, r.TaskID = "RemoteTask", "7"
				taskResult = `{"recycledItemId":123}`
			}
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(s.Dir, r.ID+".json"), b, 0600); err != nil {
				t.Fatal(err)
			}
			observeRequests(f, func(req *http.Request, next http.RoundTripper) (*http.Response, error) {
				if req.Method != "GET" {
					t.Fatal("write during legacy recovery", req.Method)
				}
				if strings.HasPrefix(req.URL.Path, "/api/v1/task/") {
					return apiResponse(req, 200, `[{"taskId":7,"status":200,"result":`+taskResult+`}]`)
				}
				return next.RoundTrip(req)
			})
			ctx := t.Context()
			if transfer.Resume(ctx, s, f.Client, &r) == nil || transfer.Abort(ctx, s, f.Client, &r) == nil {
				t.Fatal("upload command accepted a legacy record")
			}
			if err := recovery.Reconcile(ctx, s, f.Client, &r); err != nil {
				t.Fatal(err)
			}
			records, err := s.Records()
			if err != nil || len(records) != 1 || records[0].ID != r.ID || records[0].State != "Committed" {
				t.Fatal("legacy recovery did not complete in place", err)
			}
		})
	}
}

// Kill the backend process while it is waiting for an accepted DELETE.
// Reopen the same state directory and simulate a new file at the old name.
func TestNativeTaskProcessDeath(t *testing.T) {
	const childDir = "TBOX_TEST_NATIVE_TASK_DIR"
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	dir := os.Getenv(childDir)
	child := dir != ""
	if !child {
		dir = leasefixture.TempDir(t)
		if err := os.Mkdir(filepath.Join(dir, "state"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "state", "write-root"), []byte(contractRoot), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "token"), []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNativeTaskProcessDeath$")
		cmd.Env = append(os.Environ(), childDir+"="+dir)
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		scan := bufio.NewScanner(out)
		for scan.Scan() && scan.Text() != "polling" {
		}
		killErr := cmd.Process.Kill()
		waitErr := cmd.Wait()
		if scan.Text() != "polling" || killErr != nil || waitErr == nil || ctx.Err() != nil {
			t.Fatal("failed to interrupt pending task", killErr, waitErr, ctx.Err())
		}
	}
	instance, err := sjtu.NewFs(ctx, "native-crash", "", configmap.Simple{
		"endpoint": "https://local.invalid", "library_id": "lib", "space_id": "space",
		"state_dir": filepath.Join(dir, "state"), "ownership_dir": filepath.Join(dir, "owners"),
		"token_file": filepath.Join(dir, "token"), "lab_writes": "true", "lab_delete": "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	f := instance.(*sjtu.Fs)
	f.BackendRoot = contractRoot
	f.Client.HTTP.Transport = intercept(func(r *http.Request) (*http.Response, error) {
		switch {
		case child && r.Method == "DELETE":
			return apiResponse(r, 202, `{"taskId":"old-delete"}`)
		case child && r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/old-delete"):
			_, _ = os.Stdout.WriteString("polling\n")
			<-ctx.Done()
			return nil, ctx.Err()
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/file"):
			if child {
				return apiResponse(r, 200, `{"type":"file","eTag":"old","size":3}`)
			}
			return apiResponse(r, 200, `{"type":"file","eTag":"replacement","size":5}`)
		default:
			t.Fatalf("unexpected replay or poll: %s %s", r.Method, r.URL.Path)
			return nil, smh.ErrProtocol
		}
	})
	obj := mustObject(t, f, "file")
	if child {
		t.Fatal("expected interruption", obj.Remove(ctx))
	}
	r := assertDeleteState(t, f, "delete", "DeleteSent")
	if r.TaskID != "old-delete" || r.OldETag != "old" {
		t.Fatal("lost pending task or identity")
	}
	if err := obj.Remove(ctx); !errors.Is(err, journal.ErrPending) {
		t.Fatal("replacement not protected", err)
	}
	if obj.(*sjtu.Object).Item.ETag != "replacement" {
		t.Fatal("recreated file missing after restart")
	}
	s, err := journal.Open(f.Opt.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	polls := 0
	f.Client.HTTP.Transport = intercept(func(req *http.Request) (*http.Response, error) {
		if req.Method != "GET" || !strings.HasSuffix(req.URL.Path, "/old-delete") {
			t.Fatalf("unexpected recovery call %s %s", req.Method, req.URL.Path)
		}
		polls++
		return apiResponse(req, 200, `[{"taskId":"old-delete","status":200,"result":{"recycledItemId":123}}]`)
	})
	if err := recovery.Reconcile(ctx, s, f.Client, &r); err != nil || polls != 1 || r.State != "Committed" || r.RecycledID != "123" {
		t.Fatal("failed to finish original task", err, r.State, polls)
	}
}
