package test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/recovery"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/operations"
)

func TestNativeMoveWithoutBackupOrReplay(t *testing.T) {
	for _, mode := range []string{"ack", "drop_response", "source_recreated", "wrong_target", "denied", "existing_target", "overwrite", "operations_overwrite"} {
		t.Run(mode, func(t *testing.T) {
			f, _ := newSimulator(t, false)
			f.Opt.LabMove = true
			f.Opt.MaxUpload, f.Opt.MaxSpool = 1, 1
			f.Opt.LabOverwrite = mode == "overwrite" || mode == "operations_overwrite"
			f.Opt.LabDelete = mode == "operations_overwrite"
			sourceExists := true
			targetExists := mode == "existing_target" || f.Opt.LabOverwrite
			moves := 0
			payload := "source contents"
			target := "old target"
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "DELETE" && f.Opt.LabDelete && targetExists && strings.HasSuffix(r.URL.Path, "/target") {
					targetExists = false
					io.WriteString(w, `{"recycledItemId":"old-target"}`)
					return
				}
				if r.Method == "PUT" {
					moves++
					expected := "ask"
					if mode == "overwrite" {
						expected = "overwrite"
					}
					if r.URL.Query().Get("conflict_resolution_strategy") != expected {
						t.Error("unexpected overwrite")
					}
					var body map[string]string
					json.NewDecoder(r.Body).Decode(&body)
					if body["from"] != f.BackendRoot+"/source" {
						t.Error("wrong source")
					}
					if !f.Opt.LabDelete {
						assertNoJournal(t, f)
					}
					if mode == "denied" {
						w.WriteHeader(403)
						return
					}
					sourceExists = false
					targetExists = true
					target = payload
					if mode == "source_recreated" {
						sourceExists = true
					}
					if mode == "wrong_target" {
						target = "wrong contents!"
					}
					if mode == "drop_response" || mode == "source_recreated" {
						conn, _, _ := w.(http.Hijacker).Hijack()
						conn.Close()
						return
					}
					io.WriteString(w, `{}`)
					return
				}
				isSource := strings.HasSuffix(r.URL.Path, "/source")
				isTarget := strings.HasSuffix(r.URL.Path, "/target")
				if (!sourceExists && isSource) || (!targetExists && isTarget) {
					w.WriteHeader(404)
					return
				}
				bytes := payload
				if isTarget {
					bytes = target
				}
				if strings.Contains(r.URL.Path, "/directory/") {
					if !isSource && !isTarget {
						io.WriteString(w, `{"type":"dir"}`)
						return
					}
					json.NewEncoder(w).Encode(smh.Item{Type: "file", ETag: "v1", Size: smh.Int64(len(bytes)), CRC64: smh.Checksum(nativeChecksum([]byte(bytes)))})
					return
				}
				t.Error("move requested file contents or attempted a fallback", r.Method)
				io.WriteString(w, bytes)
			}))
			defer server.Close()
			f.Client.Endpoint = server.URL
			f.Client.HTTP = server.Client()
			src, err := f.NewObject(context.Background(), "source")
			if err != nil {
				t.Fatal(err)
			}
			move := f.Move
			if mode == "operations_overwrite" {
				move = func(ctx context.Context, src fs.Object, remote string) (fs.Object, error) {
					dst, e := f.NewObject(ctx, remote)
					if e != nil {
						return nil, e
					}
					return operations.Move(ctx, f, dst, remote, src)
				}
			}
			dst, err := move(context.Background(), src, "target")
			if f.Opt.LabDelete {
				assertDeleteState(t, f, "delete", "Committed")
			} else {
				assertNoJournal(t, f)
			}
			if mode == "ack" || f.Opt.LabOverwrite {
				if err != nil || dst.Remote() != "target" || sourceExists || moves != 1 {
					t.Fatal(dst, err, moves)
				}
			} else if err == nil {
				t.Fatal("conflict reported success")
			}
			if mode == "existing_target" {
				if moves != 0 || target != "old target" || !sourceExists {
					t.Fatal("existing target changed")
				}
				return
			}
			if mode == "drop_response" || mode == "source_recreated" || mode == "wrong_target" {
				checkMutationError(t, err)
				if !errors.Is(err, smh.ErrUnknown) {
					t.Fatal("expected uncertain outcome", err)
				}
				if _, err := f.NewObject(t.Context(), "target"); err != nil {
					t.Fatal("target not refreshable", err)
				}
			}
			if moves != 1 {
				t.Fatal("move replayed", moves)
			}
		})
	}
}

func TestPathPairAcquisitionIsAtomic(t *testing.T) {
	f, _ := newSimulator(t, false)
	source, target := f.BackendRoot+"/source", f.BackendRoot+"/target"
	busy, err := f.AcquireFile(target, false)
	if err != nil {
		t.Fatal(err)
	}
	defer busy()
	if release, err := f.AcquirePaths(
		AccessRequest{Path: source, Write: true},
		AccessRequest{Path: target, Write: true},
	); !errors.Is(err, ErrPathBusy) {
		if release != nil {
			release()
		}
		t.Fatal(err)
	}
	free, err := f.AcquireFile(source, true)
	if err != nil {
		t.Fatal("failed pair retained source", err)
	}
	free()
	busy()
	pair, err := f.AcquirePaths(
		AccessRequest{Path: source, Write: true},
		AccessRequest{Path: target, Write: true},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer pair()
	for _, p := range []string{source, target} {
		if release, err := f.AcquireFile(p, false); !errors.Is(err, ErrPathBusy) {
			if release != nil {
				release()
			}
			t.Fatal("pair not protected", err)
		}
	}
	pair()
	pair()
	for _, p := range []string{source, target} {
		release, err := f.AcquireFile(p, true)
		if err != nil {
			t.Fatal("pair leaked", err)
		}
		release()
	}
}

func TestLegacyPreparedMoveReconcileDoesNotTouchCloud(t *testing.T) {
	f, _ := newSimulator(t, false)
	s, err := journal.Open(f.Opt.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.WriteRoot = f.BackendRoot
	scope := f.Client.Endpoint + "/" + f.Client.Library + "/" + f.Client.Space
	r, err := s.Prepare(t.Context(), scope, f.BackendRoot+"/target", strings.NewReader("backup"), 6, 10)
	if err != nil {
		t.Fatal(err)
	}
	r.Kind, r.SourcePath = "move", f.BackendRoot+"/source"
	legacy, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, r.ID+".json"), legacy, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Any cloud request would fail.
	if err := recovery.Reconcile(ctx, s, f.Client, r); err != nil {
		t.Fatal(err)
	}
	if r.State != "Aborted" {
		t.Fatal(r.State)
	}
	for _, p := range []string{r.SourcePath, r.Path} {
		if err := s.Pending(scope, p); err != nil {
			t.Fatal(err)
		}
	}
	data, err := s.Data(r)
	if err != nil {
		t.Fatal(err)
	}
	data.Close()
	if err := recovery.Reconcile(ctx, s, f.Client, r); err != nil {
		t.Fatal(err)
	}
}

func TestDisabledDirectoryMoveDoesNotFallBackToPartialMoves(t *testing.T) {
	f, _ := newSimulator(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := operations.DirMove(ctx, f, "source-dir", "target-dir")
	if err == nil || !strings.Contains(err.Error(), "whole-tree") {
		t.Fatal(err)
	}
}
