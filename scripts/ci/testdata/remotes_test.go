// Run explicitly against an unpacked CLI. All storage is in memory.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"github.com/rclone/rclone/fs/config/obscure"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func serveSFTP(t *testing.T, dir string) string {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	hosts := filepath.Join(dir, "known_hosts")
	if err = os.WriteFile(hosts, []byte(knownhosts.Line([]string{listener.Addr().String()}, signer.PublicKey())+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	storage := sftp.InMemHandler()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, channels, requests, err := ssh.NewServerConn(conn, cfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(requests)
				for ch := range channels {
					stream, reqs, err := ch.Accept()
					if err != nil {
						return
					}
					go func() {
						defer stream.Close()
						for req := range reqs {
							ok := req.Type == "subsystem" && string(req.Payload) == "\x00\x00\x00\x04sftp"
							req.Reply(ok, nil)
							if ok {
								server := sftp.NewRequestServer(stream, storage)
								defer server.Close()
								server.Serve()
								return
							}
						}
					}()
				}
			}()
		}
	}()
	return fmt.Sprintf(`[lab]
type = sftp
host = 127.0.0.1
port = %d
user = fixture
pass = %s
known_hosts_file = %s
shell_type = none
disable_hashcheck = true
`, listener.Addr().(*net.TCPAddr).Port, obscure.MustObscure("fixture"), hosts)
}

func serveS3(t *testing.T) string {
	var mu sync.Mutex
	var data []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path != "/bucket/model" {
			w.WriteHeader(404)
			return
		}
		if r.Method == "PUT" {
			var err error
			data, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
			if err != nil {
				w.WriteHeader(400)
				return
			}
		}
		if data == nil {
			w.WriteHeader(404)
			return
		}
		w.Header().Set("ETag", `"fixture"`)
		w.Header().Set("Last-Modified", "Mon, 02 Jan 2006 15:04:05 GMT")
		if r.Method != "PUT" {
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			if r.Method == "GET" {
				w.Write(data)
			}
		}
	}))
	t.Cleanup(server.Close)
	return fmt.Sprintf(`[objects]
type = s3
provider = Other
endpoint = %s
region = us-east-1
force_path_style = true
no_check_bucket = true
`, server.URL)
}

func TestPackagedRemotes(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "rclone.conf")
	if err := os.WriteFile(config, []byte(serveSFTP(t, dir)+serveS3(t)), 0600); err != nil {
		t.Fatal(err)
	}
	src, dst := filepath.Join(dir, "source"), filepath.Join(dir, "dest")
	const payload = "local fixture\x00bytes"
	if err := os.WriteFile(src, []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	copyTo := func(from, to string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, os.Getenv("TBOX_BINARY"), "--config", config, "copyto", from, to, "--retries", "1", "--low-level-retries", "1")
		cmd.Env = []string{"HOME=" + dir, "AWS_EC2_METADATA_DISABLED=true", "NO_PROXY=*"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("copyto: %v %s", err, out)
		}
	}
	copyTo(src, "lab:/model")
	copyTo("lab:/model", "objects:bucket/model")
	copyTo("objects:bucket/model", dst)
	if got, err := os.ReadFile(dst); err != nil || string(got) != payload {
		t.Fatal("cross-backend bytes differ")
	}
}
