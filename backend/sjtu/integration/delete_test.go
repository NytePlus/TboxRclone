package integration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nyte/TboxRclone/backend/sjtu"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/recovery"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
)

func TestNativeDeleteNeverReplays(t *testing.T) {
	for _, mode := range []string{"ack", "ack_numeric", "ack_204", "drop_response", "recreated", "denied", "no_post_read", "stale_object", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			f, _ := newSimulator(t, false)
			f.Opt.LabDelete = mode != "disabled"
			exists := true
			deletes := 0
			etag := "old"
			failRead := false
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "DELETE" {
					deletes++
					if r.URL.Query().Get("permanent") != "0" || r.URL.Query().Has("upload") {
						t.Error("not a trash file deletion")
					}
					assertDeleteState(t, f, "delete", "DeleteSent")
					if mode == "ack_204" {
						exists = false
						w.WriteHeader(204)
						return
					}
					if mode == "denied" {
						w.WriteHeader(403)
						return
					}
					exists = false
					if mode == "no_post_read" {
						failRead = true
					}
					if mode == "recreated" {
						exists = true
						etag = "new"
					}
					if mode == "drop_response" || mode == "recreated" {
						conn, _, _ := w.(http.Hijacker).Hijack()
						conn.Close()
						return
					}
					if mode == "ack_numeric" {
						json.NewEncoder(w).Encode(map[string]int64{"recycledItemId": 9007199254740993})
					} else {
						json.NewEncoder(w).Encode(map[string]string{"recycledItemId": "fixture-trash-id"})
					}
					return
				}
				if r.Method != "GET" || !strings.Contains(r.URL.Path, "/directory/") {
					t.Error("unexpected request", r.Method)
					w.WriteHeader(500)
					return
				}
				if failRead {
					t.Error("unexpected read after terminal delete receipt")
					w.WriteHeader(503)
					return
				}
				if !exists {
					w.WriteHeader(404)
					return
				}
				json.NewEncoder(w).Encode(smh.Item{Type: "file", Size: 3, ETag: etag})
			}))
			defer server.Close()
			f.Client.Endpoint = server.URL
			f.Client.HTTP = server.Client()
			obj, err := f.NewObject(context.Background(), "file")
			if err != nil {
				t.Fatal(err)
			}
			if mode == "stale_object" {
				etag = "new"
			}
			err = obj.Remove(context.Background())
			state := "Committed"
			switch mode {
			case "disabled", "stale_object":
				state = ""
			case "denied":
				state = "Rejected"
			case "drop_response", "recreated":
				state = "DeleteUnknown"
			}
			record := assertDeleteState(t, f, "delete", state)
			if state != "" && (record.OldETag != "old" || record.OldSize != 3) {
				t.Fatal("missing original identity")
			}
			if mode == "ack_numeric" && record.RecycledID != "9007199254740993" {
				t.Fatal("numeric receipt lost precision")
			}
			switch mode {
			case "ack", "ack_numeric", "ack_204", "no_post_read":
				if err != nil || exists || deletes != 1 {
					t.Fatal("delete failed", err, deletes)
				}
			case "disabled", "stale_object":
				checkMutationError(t, err)
				if deletes != 0 || !exists {
					t.Fatal("forbidden deletion sent")
				}
			case "denied":
				checkMutationError(t, err)
				if !smh.IsStatus(err, 403) || !exists || deletes != 1 || errors.Is(err, smh.ErrUnknown) {
					t.Fatal("definitive rejection lost", err)
				}
			default:
				checkMutationError(t, err)
				if !errors.Is(err, smh.ErrUnknown) {
					t.Fatal("lost response should be unknown", err)
				}
				got, refreshErr := f.NewObject(t.Context(), "file")
				if mode == "recreated" {
					if refreshErr != nil || got.(*sjtu.Object).Item.ETag != "new" {
						t.Fatal("cannot refresh replacement", refreshErr)
					}
				} else if !errors.Is(refreshErr, fs.ErrorObjectNotFound) {
					t.Fatal("cannot refresh deleted name", refreshErr)
				}
				if err := obj.Remove(t.Context()); !errors.Is(err, journal.ErrPending) {
					t.Fatal("unresolved delete did not block replay", err)
				}
				store, e := journal.Open(f.Opt.StateDir)
				if e != nil {
					t.Fatal(e)
				}
				defer store.Close()
				e = recovery.Reconcile(t.Context(), store, f.Client, &record)
				if mode == "recreated" {
					if e == nil || record.State != "DeleteUnknown" {
						t.Fatal("replacement mistaken for original")
					}
				} else if e != nil || record.State != "Committed" {
					t.Fatal("missing object not reconciled", e)
				}
				if deletes != 1 {
					t.Fatal("delete replayed", deletes)
				}
			}
		})
	}
}

// Also called while the service owns a shared journal handle.
func assertDeleteState(t *testing.T, f *sjtu.Fs, kind, state string) journal.Record {
	t.Helper()
	records, err := (&journal.Store{Dir: f.Opt.StateDir}).Records()
	if state == "" && (os.IsNotExist(err) || err == nil && len(records) == 0) {
		return journal.Record{}
	}
	if err != nil || len(records) != 1 || records[0].Kind != kind || records[0].State != state || !records[0].SpoolReleased {
		t.Errorf("expected one %s in %s, got %+v (%v)", kind, state, records, err)
		return journal.Record{}
	}
	r := records[0]
	if _, err := os.Stat(filepath.Join(f.Opt.StateDir, r.ID+".data")); !os.IsNotExist(err) {
		t.Error("deletion must not create a data spool", err)
	}
	return r
}
