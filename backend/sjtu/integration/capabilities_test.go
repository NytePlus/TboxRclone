package integration

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nyte/TboxRclone/backend/sjtu"
	"github.com/nyte/TboxRclone/internal/testkit/leasefixture"
	"github.com/rclone/rclone/fs/config/configmap"
)

func TestMain(m *testing.M) { os.Exit(leasefixture.Run(m)) }

const contractRoot = "codex-api-lab/local-contract"

// Use the real constructor and feature selection. The empty initial root avoids
// contacting the server before we install the test TLS transport.
func capabilityFS(t *testing.T, sim *contractSMH, overrides configmap.Simple) *sjtu.Fs {
	t.Helper()
	dir := leasefixture.TempDir(t)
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
	instance, err := sjtu.NewFs(t.Context(), fmt.Sprintf("test%v", capabilityID.Add(1)), "", config)
	if err != nil {
		t.Fatal(err)
	}
	f := instance.(*sjtu.Fs)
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

func (s *contractSMH) copyFile(w http.ResponseWriter, source, target, strategy string) {
	from, to := s.nodes[key(source)], s.nodes[key(target)]
	parent := s.nodes[key(path.Dir(target))]
	if from == nil || from.dir || from.path != source || parent == nil || !parent.dir {
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "NotFound"})
		return
	}
	if strategy != "ask" && strategy != "overwrite" || to != nil && (to.dir || strategy != "overwrite") {
		writeJSON(w, http.StatusConflict, map[string]string{"code": "AlreadyExists"})
		return
	}
	dst := *from
	dst.path = target
	dst.data = append([]byte(nil), from.data...)
	s.nodes[key(target)] = &dst
	writeJSON(w, http.StatusOK, map[string]any{"path": strings.Split(target, "/")})
}

func recycleFixture(id uint64, name string) map[string]any {
	return map[string]any{"recycledItemId": id, "spaceId": "local-space", "type": "dir",
		"originalPath": strings.Split(name, "/"), "remainingTime": 30}
}

func (s *contractSMH) trashDirectory(w http.ResponseWriter, p string) {
	n := s.nodes[key(p)]
	if n == nil || !n.dir {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	for k := range s.nodes {
		if k == key(p) || strings.HasPrefix(k, key(p)+"/") {
			delete(s.nodes, k)
		}
	}
	id := 9007199254740992 + s.serial.Add(1)
	s.recycled = append(s.recycled, recycleFixture(id, n.path))
	writeJSON(w, http.StatusOK, map[string]any{"recycledItemId": id})
}

type intercept func(*http.Request) (*http.Response, error)

func (fn intercept) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

// Observe requests without changing the original transport or contacting a
// real cloud library. The interceptor receives the next transport explicitly.
func observeRequests(f *sjtu.Fs, fn func(*http.Request, http.RoundTripper) (*http.Response, error)) {
	next := f.Client.HTTP.Transport
	f.Client.HTTP.Transport = intercept(func(r *http.Request) (*http.Response, error) { return fn(r, next) })
}
