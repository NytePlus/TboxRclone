package test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
)

func TestAboutSpaceUsage(t *testing.T) {
	for _, tc := range []struct {
		name       string
		code       int
		body, want string
		unlimited  bool
	}{
		{"over53bits", 200, `[{"spaceId":"s","capacity":9223372036854775807,"size":"9007199254740993","availableSpace":"4321"}]`, `{"total":9223372036854775807,"used":9007199254740993,"free":4321}`, false},
		{"full", 200, `[{"spaceId":"s","capacity":"10","size":10,"availableSpace":"0"}]`, `{"total":10,"used":10,"free":0}`, false},
		{"no-quota", 200, `[{"spaceId":"s","capacity":null,"size":"42","availableSpace":null}]`, `{"used":42}`, true},
		{"unknown", 200, `[{"spaceId":"s","size":0}]`, `{"used":0}`, false},
		{"zero-quota", 200, `[{"spaceId":"s","capacity":"0","size":0,"availableSpace":0}]`, `{"total":0,"used":0,"free":0}`, false},
		{"overflow", 200, `[{"spaceId":"s","size":"9223372036854775808"}]`, "", false},
		{"negative", 200, `[{"spaceId":"s","capacity":"-1"}]`, "", false},
		{"wrong-space", 200, `[{"spaceId":"other","size":1}]`, "", false},
		{"ambiguous", 200, `[{"spaceId":"s"},{"spaceId":"s"}]`, "", false},
		{"no-result", 200, "[]", "", false},
		{"entry-error", 200, `[{"spaceId":"s","code":"AccessDenied","message":"SENSITIVE"}]`, "", false},
		{"entry-pending", 200, `[{"spaceId":"s","taskId":1,"capacity":"12"}]`, "", false},
		{"entry-status", 200, `[{"spaceId":"s","status":403,"size":0}]`, "", false},
		{"denied", 403, `{"message":"SENSITIVE"}`, "", false},
		{"expired", 401, "", "", false},
		{"async", 202, `[{"spaceId":"s"}]`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/api/v1/usage/l/s" || r.URL.Query().Get("access_token") != "mock" {
					t.Errorf("incorrect quota request %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(tc.code)
				io.WriteString(w, tc.body)
			}))
			t.Cleanup(server.Close)
			c := &smh.Client{Endpoint: server.URL, Library: "l", Space: "s", Token: func(context.Context) (string, error) { return "mock", nil }, HTTP: server.Client()}
			f := &Fs{Client: c}
			got, err := f.About(t.Context())
			if tc.want == "" {
				if err == nil || got != nil || strings.Contains(err.Error(), "SENSITIVE") {
					t.Fatalf("got %v, %v", got, err)
				}
				if tc.code == 401 || tc.code == 403 {
					if !errors.Is(err, fs.ErrorPermissionDenied) || !smh.IsStatus(err, tc.code) {
						t.Fatal(err)
					}
				} else if !errors.Is(err, smh.ErrProtocol) {
					t.Fatal(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			out, err := json.Marshal(got)
			if err != nil || string(out) != tc.want {
				t.Fatalf("got %s, want %s, %v", out, tc.want, err)
			}
			usage, err := c.Usage(t.Context())
			if err != nil || usage.Unlimited != tc.unlimited {
				t.Fatalf("unlimited=%v error=%v", usage.Unlimited, err)
			}
		})
	}
}
