package smh

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCopySubmission(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		wantTask string
		unknown  bool
	}{
		{"exact", 200, `{"path":["to","a +%?"]}`, "", false},
		{"number task", 202, `{"taskId":18446744073709551615}`, "18446744073709551615", false},
		{"accepted with 200", 200, `{"taskId":"task-1"}`, "task-1", false},
		{"no receipt", 204, "", "", true},
		{"partial", 207, `{"path":["to","a +%?"]}`, "", true},
		{"no task", 202, `{}`, "", true},
		{"empty task", 202, `{"taskId":""}`, "", true},
		{"invalid task", 202, `{"taskId":"x,y"}`, "", true},
		{"rejected envelope", 200, `{"code":"SameNameDirectoryOrFileExists"}`, "", true},
		{"truncated", 200, `{"path":`, "", true},
		{"timeout", 408, "", "", true},
		{"unavailable", 503, "not a receipt", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			c := clientAt(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" && tc.wantTask != "" && r.URL.Path == "/api/v1/task/lib/space/"+tc.wantTask {
					_, _ = io.WriteString(w, `[{"taskId":"`+tc.wantTask+`","status":200,"result":{"path":["to","a +%?"]}}]`)
					return
				}
				calls.Add(1)
				if r.Method != "PUT" || r.URL.Path != "/api/v1/file/lib/space/to/a +%?" || r.URL.Query().Get("conflict_resolution_strategy") != "ask" {
					t.Error("wrong copy request")
				}
				var m map[string]string
				if json.NewDecoder(r.Body).Decode(&m) != nil || len(m) != 1 || m["copyFrom"] != "from/文件" {
					t.Error("expected only the relative copyFrom field")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			err := c.CopyFile(t.Context(), "from/文件", "to/a +%?", false)
			if calls.Load() != 1 || (err != nil) != tc.unknown || errors.Is(err, ErrUnknown) != tc.unknown {
				t.Fatalf("calls=%d, err=%v", calls.Load(), err)
			}
		})
	}
}

func TestTaskPolling(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       error
	}{
		{"success", `[{"taskId":"9","status":200,"result":{"path":["dir","ok"]}}]`, nil},
		{"wrong task", `[{"taskId":"8","status":200,"result":{}}]`, ErrProtocol},
		{"multiple", `[{"taskId":9,"status":204},{"taskId":9,"status":204}]`, ErrProtocol},
		{"failed", `[{"taskId":9,"status":500,"result":{"message":"SECRET"}}]`, ErrTaskFailed},
		{"invalid", `[{"taskId":9,"status":207}]`, ErrProtocol},
		{"missing", `[{"taskId":9,"status":200}]`, ErrProtocol},
		{"nested", `[{"taskId":9,"status":200,"result":{"taskId":11}}]`, ErrProtocol},
		{"partial", `[{"taskId":9,"status":200,"result":{"status":207,"path":["dir","ok"]}}]`, ErrProtocol},
		{"contradictory 204", `[{"taskId":9,"status":204,"result":{"status":207}}]`, ErrProtocol},
		{"nested 204", `[{"taskId":9,"status":204,"result":{"taskId":11}}]`, ErrProtocol},
		{"bare object", `{"taskId":9,"status":200}`, ErrProtocol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			c := clientAt(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/api/v1/task/lib/space/9" {
					t.Error("wrong task request")
				}
				if calls.Add(1) == 1 && tc.want == nil {
					_, _ = io.WriteString(w, `[{"taskId":9,"status":202}]`)
					return
				}
				_, _ = io.WriteString(w, tc.body)
			})
			result, err := c.WaitTask(t.Context(), "9")
			if !errors.Is(err, tc.want) || err != nil && strings.Contains(err.Error(), "SECRET") {
				t.Fatalf("unexpected task result %v", err)
			}
			if tc.want == nil && (strings.Join(result.Path, "/") != "dir/ok" || calls.Load() != 2) {
				t.Fatal("returned before task success")
			}
		})
	}
}

func TestTaskCancellationAndInvalidID(t *testing.T) {
	var calls atomic.Int32
	c := clientAt(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `[{"taskId":9,"status":202}]`)
	})
	for _, id := range []Identifier{"", "..", "a/b", "a?b", "1,2", "9#", "%2f", Identifier(strings.Repeat("1", 129))} {
		if _, err := c.WaitTask(t.Context(), id); !errors.Is(err, ErrProtocol) {
			t.Error(id, err)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid task ID reached transport")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.WaitTask(ctx, "9"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if calls.Load() > 1 {
		t.Fatalf("continued after cancellation: %d requests", calls.Load())
	}
}

func TestFileChecksumExact(t *testing.T) {
	for _, value := range []string{`18446744073709551615`, `"18446744073709551615"`} {
		var i Item
		if err := json.Unmarshal([]byte(`{"crc64":`+value+`}`), &i); err != nil || i.CRC64 != "18446744073709551615" {
			t.Fatal(i.CRC64, err)
		}
	}
	for _, value := range []string{`-1`, `"bad"`, `"18446744073709551616"`, `1.2`, `1e3`} {
		var i Item
		if err := json.Unmarshal([]byte(`{"crc64":`+value+`}`), &i); err == nil {
			t.Fatal("invalid checksum accepted:", value)
		}
	}
}

func TestDeleteTaskCheckpointFailure(t *testing.T) {
	var calls atomic.Int32
	c := clientAt(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) != 1 || r.Method != "DELETE" {
			t.Error("checkpoint failure triggered poll or retry")
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"taskId":"accepted"}`)
	})
	diskErr := errors.New("could not persist task")
	_, err := c.Trash(t.Context(), "file", false, func(id Identifier) error {
		if id != "accepted" {
			t.Fatal("wrong task ID")
		}
		return diskErr
	})
	if !errors.Is(err, diskErr) || !errors.Is(err, ErrUnknown) || calls.Load() != 1 {
		t.Fatal(err, calls.Load())
	}
}
