package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rclone/rclone/fs/config/obscure"
)

type onboardingTransport struct{}

func (onboardingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	code, body := 200, ""
	switch {
	case r.Method == "POST" && r.URL.Path == "/user/v1/space/1/personal":
		switch r.URL.Query().Get("user_token") {
		case "fake-user-only":
			body = `{"libraryId":"lib","spaceId":"space","accessToken":"fake-access-only","expiresIn":900}`
		case "fake-rotated-only":
			body = `{"libraryId":"lib","spaceId":"other","accessToken":"fake-access-only","expiresIn":900}`
		default:
			code, body = 401, "fake-denied-only"
		}
	case r.Method == "GET" && r.URL.Query().Get("access_token") == "fake-access-only":
		switch {
		case r.URL.Path == "/api/v1/usage/lib/space":
			body = `[{"spaceId":"space","size":5}]`
		case strings.Contains(r.URL.Path, "/directory/"):
			item := `{"name":"file","type":"file","size":5,"eTag":"v1","path":["file"]}`
			if strings.HasSuffix(r.URL.Path, "/file") {
				body = item
			} else if r.URL.Query().Get("info") == "1" {
				body = `{"type":"dir","name":"lab","path":["lab"]}`
			} else {
				body = `{"contents":[` + item + `],"nextMarker":""}`
			}
		case strings.Contains(r.URL.Path, "/file/"):
			body = "bytes"
		default:
			return nil, errors.New("unexpected read")
		}
	default:
		// Distinguish a rejected HTTP mutation from a local policy refusal.
		os.Stderr.WriteString("unexpected transport request\n")
		return nil, errors.New("unexpected request")
	}
	h := make(http.Header)
	h.Set("ETag", `"v1"`)
	return &http.Response{StatusCode: code, Request: r, Header: h, ContentLength: int64(len(body)), Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestOnboardingCLI(t *testing.T) {
	if os.Getenv("TBOX_CHILD_SETUP") == "1" {
		http.DefaultTransport = onboardingTransport{}
		os.Args = append([]string{"tboxrclone"}, os.Args[3:]...)
		main()
		return
	}
	if runtime.GOOS == "windows" {
		t.Skip("private POSIX token file")
	}
	dir := t.TempDir()
	conf, file := filepath.Join(dir, "rclone.conf"), filepath.Join(dir, "private")
	write := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(file, "fake-user-only")
	write(conf, "")
	var output string
	run := func(input string, success bool, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestOnboardingCLI$", "--", "--config", conf, "--retries", "1"}, args...)...)
		cmd.Env = []string{"HOME=" + dir, "XDG_CONFIG_HOME=" + dir, "TBOX_CHILD_SETUP=1", "PATH=" + os.Getenv("PATH")}
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		data, e := os.ReadFile(conf)
		if e != nil {
			t.Fatal(e)
		}
		for _, secret := range []string{"fake-user-only", "fake-access-only", "fake-denied-only", "fake-rotated-only"} {
			if strings.Contains(string(data)+string(out), secret) {
				t.Fatal("credential exposed")
			}
		}
		if (err == nil) != success || ctx.Err() != nil {
			t.Fatalf("%s: unexpected exit %v: %s", args[0], err, out)
		}
		output = string(out)
		return string(data)
	}
	data := run("n\ncloud\nsjtu\n"+file+"\n\nn\ny\nq\n", true, "config")
	for _, v := range []string{"library_id = lib", "space_id = space", "state_dir = " + dir} {
		if !strings.Contains(data, v) {
			t.Fatal("missing discovered field", v)
		}
	}
	if strings.Contains(data, "lab_writes = true") {
		t.Fatal("writes enabled")
	}
	run("", true, "about", "cloud:")
	write(conf, data+"\n[vault]\ntype = crypt\nremote = "+filepath.Join(dir, "cipher")+"\npassword = "+obscure.MustObscure("fixture")+"\n")
	run("", true, "copy", "cloud:", "vault:")
	run("", true, "check", "--download", "cloud:", "vault:")
	dst := filepath.Join(dir, "plain")
	run("", true, "copyto", "vault:file", dst)
	if b, err := os.ReadFile(dst); err != nil || string(b) != "bytes" {
		t.Fatal("round trip failed")
	}
	// Exercise destructive CLI paths against synthetic data only. Require
	// the backend refusal, not just a non-zero exit from command parsing.
	deny := func(reason string, args ...string) {
		t.Helper()
		run("", false, args...)
		if !strings.Contains(output, reason) || strings.Contains(output, "unexpected transport request") {
			t.Fatalf("%s did not report %q: %s", args[0], reason, output)
		}
	}
	deny("permission denied", "deletefile", "cloud:file")
	empty := filepath.Join(dir, "empty")
	if err := os.Mkdir(empty, 0700); err != nil {
		t.Fatal(err)
	}
	deny("permission denied", "sync", empty, "cloud:")
	deny("recursive deletion requires", "purge", "cloud:lab", "--sjtu-lab-writes", "--sjtu-lab-delete")
	deny("cannot purge the write root", "purge", "cloud:lab", "--sjtu-lab-writes", "--sjtu-lab-delete", "--sjtu-lab-purge")
	run("", false, "config", "create", "wrong", "sjtu", "user_token_file", file, "library_id", "other")
	write(file, "fake-rotated-only")
	run("", false, "about", "cloud:")
	write(file, "fake-denied-only")
	run("", false, "config", "create", "denied", "sjtu", "user_token_file", file)
}
