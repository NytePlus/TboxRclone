package integration

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rclone/rclone/fs"
	rhttp "github.com/rclone/rclone/lib/http"
)

func TestSlowPUTResponseDeadline(t *testing.T) {
	for _, deadline := range []time.Duration{50 * time.Millisecond, 3 * time.Second} {
		cfg := rhttp.DefaultCfg()
		cfg.ListenAddr = []string{"127.0.0.1:0"}
		cfg.ServerWriteTimeout = fs.Duration(deadline)
		server, err := rhttp.NewServer(context.Background(), rhttp.WithConfig(cfg))
		if err != nil {
			t.Fatal(err)
		}
		committed := make(chan struct{})
		server.Router().Put("/file", func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(200 * time.Millisecond)
			close(committed)
			w.WriteHeader(http.StatusCreated)
		})
		server.Serve()
		req, _ := http.NewRequest("PUT", "http://"+server.Addr().String()+"/file", strings.NewReader("payload"))
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		server.Shutdown()
		select {
		case <-committed:
		default:
			t.Fatal("missing simulated commit")
		}
		if resp != nil {
			resp.Body.Close()
		}
		t.Log(deadline, err)
		if deadline < time.Second && err == nil || deadline > time.Second && (err != nil || resp.StatusCode != 201) {
			t.Fatal("unexpected response", resp, err)
		}
	}
}
