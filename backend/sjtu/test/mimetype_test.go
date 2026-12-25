package test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/rclone/rclone/cmd/serve/webdav"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/cache"
	"github.com/rclone/rclone/fs/object"
	"github.com/rclone/rclone/fs/rc"
)

func TestMetadataMimeType(t *testing.T) {
	sim := newContractSMH(t)
	f := capabilityFS(t, sim, nil)
	if !f.Features().ReadMimeType || f.Features().WriteMimeType {
		t.Fatal("expected read-only MIME support")
	}
	fixtures := map[string]string{
		"not-a-png.png": "application/pdf",
		"no-extension":  "text/csv; charset=utf-8",
		"unknown":       "",
		"invalid.png":   "garbage",
		"wildcard.png":  "image/*",
		"generic.png":   "application/octet-stream",
		"newline.png":   "text/html\r\nX-Fake: yes",
	}
	for name, ct := range fixtures {
		sim.seedFile(name, "hello", ct)
	}
	var calls atomic.Int32
	observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
		calls.Add(1)
		return next.RoundTrip(r)
	})
	entries, err := f.List(t.Context(), "")
	if err != nil || len(entries) != len(fixtures) {
		t.Fatalf("list: %d, %v", len(entries), err)
	}
	for _, entry := range entries {
		want := fs.MimeTypeFromName(entry.Remote())
		if entry.Remote() == "not-a-png.png" || entry.Remote() == "no-extension" {
			want = fixtures[entry.Remote()]
		}
		if got := fs.MimeType(t.Context(), entry); got != want {
			t.Errorf("%q: got %q want %q", entry.Remote(), got, want)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("listing triggered %d metadata or content requests", calls.Load())
	}
	o, err := f.NewObject(t.Context(), "not-a-png.png")
	if err != nil || fs.MimeType(t.Context(), o) != "application/pdf" || calls.Load() != 2 {
		t.Fatalf("info MIME or request count: %v", err)
	}
	src := object.NewStaticObjectInfo(o.Remote(), time.Now(), 3, true, nil, f)
	if err = o.Update(t.Context(), strings.NewReader("new"), src); err != nil {
		t.Fatal(err)
	}
	if after := fs.MimeType(t.Context(), o); after != "image/png" {
		t.Fatalf("stale MIME after update: %q", after)
	}
}

func startDAV(t *testing.T, f *Fs) string {
	t.Helper()
	key := fs.ConfigString(f)
	cache.Put(key, f)
	t.Cleanup(func() { cache.ClearConfig(f.Name()) })
	out, err := rc.Calls.Get("serve/start").Fn(t.Context(), rc.Params{"type": "webdav", "fs": key, "addr": "127.0.0.1:0", "no_recursive_delete": true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := rc.Calls.Get("serve/stop").Fn(context.Background(), rc.Params{"id": out["id"]}); err != nil {
			t.Error(err)
		}
	})
	addr := out["addr"].(string)
	if !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Fatalf("non-loopback server: %s", addr)
	}
	return "http://" + addr
}

func TestWebDAVMetadataMimeType(t *testing.T) {
	sim := newContractSMH(t)
	f := capabilityFS(t, sim, nil)
	sim.seedFile("mismatch.png", "plain text", "application/pdf")
	sim.seedFile("noext", "plain text", "audio/ogg")
	sim.seedFile("unknown", "plain text", "")
	var downloads atomic.Int32
	observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/file/") {
			downloads.Add(1)
		}
		return next.RoundTrip(r)
	})
	base := startDAV(t, f)
	client := http.Client{Timeout: 5 * time.Second}
	prop, err := http.NewRequestWithContext(t.Context(), "PROPFIND", base+"/mismatch.png", strings.NewReader(`<propfind xmlns="DAV:"><prop><getcontenttype/></prop></propfind>`))
	if err != nil {
		t.Fatal(err)
	}
	prop.Header.Set("Depth", "0")
	prop.Header.Set("Content-Type", "application/xml")
	resp, err := client.Do(prop)
	if err != nil {
		t.Fatal(err)
	}
	xml, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 207 || !strings.Contains(string(xml), ">application/pdf<") || downloads.Load() != 0 {
		t.Fatalf("PROPFIND did not use cached MIME: %d %q, downloads=%d, err=%v", resp.StatusCode, xml, downloads.Load(), err)
	}
	for _, method := range []string{"HEAD", "GET"} {
		for name, want := range map[string]string{"mismatch.png": "application/pdf", "noext": "audio/ogg", "unknown": "application/octet-stream"} {
			req, err := http.NewRequestWithContext(t.Context(), method, base+"/"+name, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || resp.StatusCode != 200 || resp.Header.Get("Content-Type") != want || method == "GET" && string(b) != "plain text" {
				t.Errorf("%s %s: HTTP %d %q body %q (%v)", method, name, resp.StatusCode, resp.Header.Get("Content-Type"), b, err)
			}
		}
		if method == "HEAD" && downloads.Load() != 0 {
			t.Errorf("HEAD read the file %d times", downloads.Load())
		}
	}
	req, err := http.NewRequestWithContext(t.Context(), "GET", base+"/mismatch.png", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=1-4")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 206 || resp.Header.Get("Content-Type") != "application/pdf" || resp.Header.Get("Content-Range") != "bytes 1-4/10" || string(b) != "lain" {
		t.Fatalf("range MIME: %d %v %q %v", resp.StatusCode, resp.Header, b, err)
	}
}
