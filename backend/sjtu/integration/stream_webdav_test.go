package integration

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nyte/TboxRclone/internal/sjtu/smh"
)

// Use the registered WebDAV + VFS server over loopback. No mount or desktop
// application is involved. The single byte of spool budget excludes staging.
func TestWebDAVStreamUpload(t *testing.T) {
	for _, mode := range []string{"simple", "multipart"} {
		for _, framing := range []string{"declared", "chunked"} {
			t.Run(mode+"/"+framing, func(t *testing.T) {
				sim := newContractSMH(t)
				f := streamFS(t, sim, mode)
				in := strings.Repeat("tbox", 1<<15)
				if mode == "multipart" {
					in = strings.Repeat("tbox", 1<<19) + "!"
				}
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, startDAV(t, f)+"/stream.bin", strings.NewReader(in))
				if err != nil {
					t.Fatal(err)
				}
				if framing == "chunked" {
					req.ContentLength = -1
					req.Header.Set("X-Expected-Entity-Length", strconv.Itoa(len(in)))
				}
				client := http.Client{Timeout: 20 * time.Second}
				res, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				_, err = io.Copy(io.Discard, res.Body)
				res.Body.Close()
				if err != nil || res.StatusCode != http.StatusCreated {
					t.Fatalf("PUT status=%d, err=%v", res.StatusCode, err)
				}
				rec := oneRemoteRecord(t, f)
				if rec.Kind != mode || rec.State != "Committed" || rec.Size != int64(len(in)) || readContents(t, f, "stream.bin") != in {
					t.Fatal("wrong mode or payload", rec.Kind, rec.State)
				}
			})
		}
	}
}

type eofAfterParts chan struct{}

func (ready eofAfterParts) Read([]byte) (int, error) {
	select {
	case <-ready:
		return 0, io.EOF
	case <-time.After(8 * time.Second):
		return 0, io.ErrNoProgress
	}
}

// Stop a chunked request after two parts have been acknowledged. Once WebDAV
// reports failure the same path must be usable, without remount or replay.
func TestWebDAVInterruptedStream(t *testing.T) {
	sim := newContractSMH(t)
	f := streamFS(t, sim, "multipart")
	var confirmed, parts, aborted atomic.Int32
	ready := make(eofAfterParts)
	observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
		if r.URL.Query().Has("confirm") {
			confirmed.Add(1)
		}
		if r.Method == "DELETE" && r.URL.Query().Has("upload") {
			aborted.Add(1)
		}
		res, err := next.RoundTrip(r)
		if strings.HasPrefix(r.URL.Path, "/data/") && err == nil && res.StatusCode == 200 && parts.Add(1) == 2 {
			close(ready)
		}
		return res, err
	})
	addr := startDAV(t, f) + "/stream.bin"
	client := http.Client{Timeout: 15 * time.Second}
	put := func(payload string, size int) int {
		var body io.Reader = strings.NewReader(payload)
		if len(payload) < size {
			body = io.MultiReader(body, ready)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, addr, body)
		if err != nil {
			t.Fatal(err)
		}
		req.ContentLength = -1
		req.Header.Set("X-Expected-Entity-Length", strconv.Itoa(size))
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return res.StatusCode
	}
	content := strings.Repeat("x", 5<<20)
	if status := put(content[:(3<<20)+43], len(content)); status < 400 {
		t.Fatalf("short upload appeared successful: %d", status)
	}
	if confirmed.Load() != 0 || parts.Load() < 2 || aborted.Load() != 1 {
		t.Fatalf("parts=%d confirms=%d aborts=%d", parts.Load(), confirmed.Load(), aborted.Load())
	}
	if _, err := f.Client.Info(t.Context(), contractRoot+"/stream.bin"); !smh.IsStatus(err, 404) {
		t.Fatal("short prefix published", err)
	}
	if status := put(content, len(content)); status != http.StatusCreated && status != http.StatusNoContent {
		t.Fatalf("immediate retry failed with %d", status)
	}
	if confirmed.Load() != 1 || readContents(t, f, "stream.bin") != content {
		t.Fatal("retry did not publish exactly one complete file")
	}
}

func TestWebDAVCloudUnauthorized(t *testing.T) {
	f := streamFS(t, newContractSMH(t), "simple")
	var attempts atomic.Int32
	observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
		if r.Method == http.MethodPut && r.URL.Query().Has("filesize") {
			attempts.Add(1)
			return apiResponse(r, http.StatusUnauthorized, "denied")
		}
		return next.RoundTrip(r)
	})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, startDAV(t, f)+"/auth.bin", strings.NewReader("body"))
	if err != nil {
		t.Fatal(err)
	}
	client := http.Client{Timeout: 20 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if attempts.Load() != 1 || res.StatusCode != http.StatusForbidden || res.Header.Get("WWW-Authenticate") != "" {
		t.Fatalf("cloud PUT attempts=%d, WebDAV status=%d, challenge=%q", attempts.Load(), res.StatusCode, res.Header.Get("WWW-Authenticate"))
	}
}
