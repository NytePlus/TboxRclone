package integration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nyte/TboxRclone/backend/sjtu"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/operations"
	rclonesync "github.com/rclone/rclone/fs/sync"
)

type dirMoveNode struct {
	directory bool
	data      string
}

func TestDirectoryMoveNoTraversalOrPartialFallback(t *testing.T) {
	for _, mode := range []string{"root_target", "normal", "empty", "lost_response", "source_recreated", "wrong_receipt", "partial", "denied", "existing_target", "cli_existing_target", "tiny_quota", "pending_child", "overlap"} {
		t.Run(mode, func(t *testing.T) {
			f, _ := newSimulator(t, false)
			f.Opt.LabMove = true
			source, target := f.BackendRoot+"/source", f.BackendRoot+"/target"
			nodes := map[string]dirMoveNode{source: {directory: true}}
			if mode != "empty" {
				nodes[source+"/空 目录"] = dirMoveNode{directory: true}
				nodes[source+"/空 目录/child"] = dirMoveNode{data: "original contents"}
				nodes[source+"/empty"] = dirMoveNode{directory: true}
				nodes[source+"/zero"] = dirMoveNode{}
			}
			existing := mode == "existing_target" || mode == "cli_existing_target"
			if existing {
				nodes[target] = dirMoveNode{directory: true}
				nodes[target+"/keep"] = dirMoveNode{data: "keep"}
			}
			if mode == "tiny_quota" {
				f.Opt.MaxUpload, f.Opt.MaxSpool = 1, 1
			}
			mutations := 0
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				kind, p, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/v1/"), "/l/s/")
				if !ok {
					w.WriteHeader(400)
					return
				}
				if r.Method == "PUT" {
					mutations++
					if kind != "directory" || p != target || r.URL.Query().Get("conflict_resolution_strategy") != "ask" {
						t.Error("wrong mutation endpoint or strategy")
						w.WriteHeader(400)
						return
					}
					var body map[string]string
					json.NewDecoder(r.Body).Decode(&body)
					if body["from"] != source {
						t.Error("wrong source")
					}
					assertNoJournal(t, f)
					if mode == "denied" {
						w.WriteHeader(403)
						return
					}
					moved := map[string]dirMoveNode{}
					for name, node := range nodes {
						if name == source || strings.HasPrefix(name, source+"/") {
							moved[target+strings.TrimPrefix(name, source)] = node
							delete(nodes, name)
						}
					}
					for name, node := range moved {
						nodes[name] = node
					}
					switch mode {
					case "source_recreated":
						nodes[source] = dirMoveNode{directory: true}
					case "wrong_receipt":
						json.NewEncoder(w).Encode(map[string]any{"path": []string{"elsewhere"}})
						return
					case "partial":
						w.WriteHeader(207)
						return
					}
					if mode == "lost_response" {
						conn, _, _ := w.(http.Hijacker).Hijack()
						conn.Close()
						return
					}
					w.WriteHeader(204)
					return
				}
				node, exists := nodes[p]
				if p == f.BackendRoot || p == "codex-api-lab" {
					node = dirMoveNode{directory: true}
					exists = true
				}
				if !exists {
					w.WriteHeader(404)
					return
				}
				if kind != "directory" || !r.URL.Query().Has("info") || strings.HasPrefix(p, source+"/") || strings.HasPrefix(p, target+"/") {
					t.Error("directory traversal or content transfer", r.Method, p)
					w.WriteHeader(500)
					return
				}
				if !node.directory {
					t.Error("unexpected child metadata request")
				}
				json.NewEncoder(w).Encode(smh.Item{Type: "dir"})
			}))
			defer server.Close()
			f.Client.Endpoint = server.URL
			f.Client.HTTP = server.Client()
			if mode == "pending_child" {
				s, err := journal.Open(f.Opt.StateDir)
				if err != nil {
					t.Fatal(err)
				}
				_, err = s.Prepare(context.Background(), f.Client.Endpoint+"/l/s", source+"/unresolved", strings.NewReader("save"), 4, 4)
				s.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			remote := "target"
			if mode == "overlap" {
				remote = "source/target"
			}
			var err error
			if mode == "cli_existing_target" {
				src, dst := *f, *f
				src.BackendRoot, dst.BackendRoot = source, target
				dst.FeatureSet = (&fs.Features{}).Fill(t.Context(), &dst)
				err = rclonesync.MoveDir(t.Context(), &dst, &src, false, false)
			} else if mode == "root_target" {
				destination := *f
				destination.BackendRoot = target
				err = destination.DirMove(context.Background(), f, "source", "")
			} else {
				err = operations.DirMove(context.Background(), f, "source", remote)
			}
			success := mode == "root_target" || mode == "normal" || mode == "empty" || mode == "tiny_quota" || mode == "source_recreated"
			if (err == nil) != success {
				t.Fatal("unexpected outcome", err)
			}
			if existing && !errors.Is(err, fs.ErrorDirExists) {
				t.Fatal("nonstandard existing-directory error", err)
			}
			beforeSend := existing || mode == "pending_child" || mode == "overlap"
			if mode != "pending_child" {
				assertNoJournal(t, f)
			}
			if beforeSend {
				if mutations != 0 {
					t.Fatal("preflight failure mutated remote", mutations)
				}
				if _, ok := nodes[source]; !ok {
					t.Fatal("source lost")
				}
				if existing && nodes[target+"/keep"].data != "keep" {
					t.Fatal("existing directory modified")
				}
				return
			}
			if mutations != 1 {
				t.Fatal("directory move replayed or decomposed", mutations)
			}
			if mode == "lost_response" || mode == "wrong_receipt" || mode == "partial" {
				checkMutationError(t, err)
				if !errors.Is(err, smh.ErrUnknown) {
					t.Fatal("missing ambiguous move failure", err)
				}
			}
			if mode != "denied" && mode != "empty" {
				if !nodes[target+"/empty"].directory || nodes[target+"/空 目录/child"].data != "original contents" {
					t.Fatal("fixture tree changed")
				}
			}
			for _, p := range []string{source + "/child", target + "/child"} {
				release, err := f.AcquireFile(p, true)
				if err != nil {
					t.Fatal("subtree remained locked", err)
				}
				release()
			}
		})
	}
}

func TestDirectoryMoveBusySubtrees(t *testing.T) {
	f, _ := newSimulator(t, false)
	f.Opt.LabMove = true
	source, target := f.BackendRoot+"/source", f.BackendRoot+"/target"
	release, err := f.AcquireFile(source+"/open-child", false)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.DirMove(context.Background(), f, "source", "target"); !errors.Is(err, sjtu.ErrPathBusy) {
		t.Fatal(err)
	}
	release()
	pair, err := f.AcquirePaths(
		sjtu.AccessRequest{Path: source, Write: true, Tree: true},
		sjtu.AccessRequest{Path: target, Write: true, Tree: true},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer pair()
	for _, p := range []string{"source", "source/child", "target", "target/child"} {
		if _, err = f.List(context.Background(), p); !errors.Is(err, sjtu.ErrPathBusy) {
			t.Fatal("list crossed active subtree", p, err)
		}
	}
	free, err := f.AcquireFile(f.BackendRoot+"/unrelated", true)
	if err != nil {
		t.Fatal(err)
	}
	free()
}

var _ fs.DirMover = (*sjtu.Fs)(nil)
