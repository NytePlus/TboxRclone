package test

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rclone/rclone/fs/config/configmap"
)

const contractRoot = "codex-api-lab/local-contract"

// Use the real constructor and feature selection. The empty initial root avoids
// contacting the server before we install the test TLS transport.
func capabilityFS(t *testing.T, sim *contractSMH, overrides configmap.Simple) *Fs {
	t.Helper()
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	token := filepath.Join(dir, "token")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "write-root"), []byte(contractRoot+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(token, []byte("local-test-token"), 0600); err != nil {
		t.Fatal(err)
	}
	config := configmap.Simple{"endpoint": sim.server.URL, "library_id": "local-library", "space_id": "local-space",
		"token_file": token, "state_dir": state, "ownership_dir": filepath.Join(dir, "owners"), "lab_writes": "true", "lab_delete": "true", "lab_overwrite": "true"}
	for k, v := range overrides {
		config[k] = v
	}
	instance, err := NewFs(t.Context(), fmt.Sprintf("test%v", capabilityID.Add(1)), "", config)
	if err != nil {
		t.Fatal(err)
	}
	f := instance.(*Fs)
	f.BackendRoot = contractRoot
	f.Client.HTTP.Transport = loopbackOnlyTransport{host: sim.server.Listener.Addr().String(), next: sim.server.Client().Transport}
	return f
}

var capabilityID atomic.Uint64

func (s *contractSMH) seedFile(name, data, contentType string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := contractRoot + "/" + name
	s.nodes[key(p)] = &contractNode{path: p, data: []byte(data), etag: fmt.Sprintf("%x", sha256.Sum256([]byte(data))), modified: time.Now().UTC(), contentType: contentType}
}

type intercept func(*http.Request) (*http.Response, error)

func (fn intercept) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

// Observe requests without changing the original transport or contacting a
// real cloud library. The interceptor receives the next transport explicitly.
func observeRequests(f *Fs, fn func(*http.Request, http.RoundTripper) (*http.Response, error)) {
	next := f.Client.HTTP.Transport
	f.Client.HTTP.Transport = intercept(func(r *http.Request) (*http.Response, error) { return fn(r, next) })
}
