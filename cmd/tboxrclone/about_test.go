package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Exercise the actual registry and formatting of the embedded CLI. The child
// gets a single fake transport, never a real config, cloud credential or URL.
type aboutTransport struct{}

func (aboutTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != "GET" || req.URL.Host != "about.invalid" || req.URL.Path != "/api/v1/usage/lib/space" ||
		req.URL.Query().Get("access_token") != "only-for-test" {
		return nil, errors.New("unexpected request from about")
	}
	return &http.Response{StatusCode: 200, Request: req, Header: make(http.Header),
		Body: io.NopCloser(strings.NewReader(`[{"spaceId":"space","capacity":"9007199254740993","size":"9007199254740993","availableSpace":"0"}]`))}, nil
}

func TestAboutCLI(t *testing.T) {
	if format := os.Getenv("TBOX_CHILD_ABOUT_FORMAT"); format != "" {
		http.DefaultTransport = aboutTransport{}
		os.Args = []string{"tboxrclone", "about", "abouttest:", "--config", os.Getenv("TBOX_CHILD_ABOUT_CONFIG"), "--retries", "1"}
		if format == "json" {
			os.Args = append(os.Args, "--json")
		}
		main()
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			dir := t.TempDir()
			token := filepath.Join(dir, "token")
			if err := os.WriteFile(token, []byte("only-for-test"), 0600); err != nil {
				t.Fatal(err)
			}
			conf := filepath.Join(dir, "rclone.conf")
			if err := os.WriteFile(conf, []byte("[abouttest]\ntype = sjtu\nendpoint = https://about.invalid\nlibrary_id = lib\nspace_id = space\n"+
				"token_file = "+token+"\nstate_dir = "+filepath.Join(dir, "state")+"\nownership_dir = "+filepath.Join(dir, "owners")+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestAboutCLI$")
			for _, env := range os.Environ() {
				if !strings.HasPrefix(env, "RCLONE_") && !strings.HasPrefix(env, "TBOX_") {
					cmd.Env = append(cmd.Env, env)
				}
			}
			cmd.Env = append(cmd.Env, "TBOX_CHILD_ABOUT_FORMAT="+format, "TBOX_CHILD_ABOUT_CONFIG="+conf)
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("about %s failed: %v", format, err)
			}
			if format == "json" {
				var got map[string]int64
				if json.Unmarshal(out, &got) != nil || len(got) != 3 || got["total"] != 9007199254740993 || got["used"] != 9007199254740993 || got["free"] != 0 {
					t.Fatalf("wrong JSON quota: %q", out)
				}
			} else {
				for _, label := range []string{"Total:", "Used:", "Free:"} {
					if !strings.Contains(string(out), label) {
						t.Fatalf("missing %s in %q", label, out)
					}
				}
			}
		})
	}
}
