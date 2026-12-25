package smh

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rclone/rclone/lib/pacer"
)

type pacingRecorder struct{ attempts []int }

func (p *pacingRecorder) Calculate(s pacer.State) time.Duration {
	p.attempts = append(p.attempts, s.ConsecutiveRetries)
	return 0
}

func TestControlPacerCancellableQueue(t *testing.T) {
	p := newControlPacer()
	// Model the head of a queue waiting for its next rclone pacing token.
	p.waiter <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := p.call(ctx, func() (bool, error) {
		t.Fatal("queued cancellation reached the network")
		return false, nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	<-p.waiter
	// The waiter must be released as soon as transport starts. One slow
	// exchange must not serialize all other already-admitted requests.
	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		_ = p.call(t.Context(), func() (bool, error) { close(entered); <-release; return false, nil })
	}()
	<-entered
	wait, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	err := p.call(wait, func() (bool, error) { return false, nil })
	close(release)
	<-finished
	if err != nil {
		t.Fatal(err)
	}
}

func TestControlPacingDoesNotReplayWrites(t *testing.T) {
	for _, method := range []string{"PUT", "POST", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			c, err := New("https://example.invalid", "library", "space", "")
			if err != nil {
				t.Fatal(err)
			}
			c.Token = func(context.Context) (string, error) { return "fake", nil }
			p := new(pacingRecorder)
			c.pacer.SetCalculator(p)
			requests := 0
			c.HTTP.Transport = readRetryTransport(func(r *http.Request) (*http.Response, error) {
				requests++
				if r.GetBody != nil || r.Header.Get("Content-Type") != "application/json" ||
					r.URL.EscapedPath() != "/api/v1/file/library/space/a%20b/%23%25" || r.URL.Query().Get("access_token") != "fake" {
					t.Error("incorrect request or replayable body")
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != "{}" || r.ContentLength != 2 {
					t.Error("unexpected request payload")
				}
				status := []int{429, 503, 200}[requests-1]
				return &http.Response{StatusCode: status, Request: r, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}"))}, nil
			})
			query := url.Values{"other": {"test"}}
			for idx, status := range []int{429, 503, 200} {
				err := c.JSON(t.Context(), method, "file", "a b/#%", query, struct{}{}, nil)
				if requests != idx+1 || (status == 200) != (err == nil) || (status == 503) != errors.Is(err, ErrUnknown) || query.Has("access_token") {
					t.Fatalf("status %d, attempts %d, %v", status, requests, err)
				}
				if status != 200 && !IsStatus(err, status) {
					t.Fatal(err)
				}
			}
			if len(p.attempts) < 3 || p.attempts[len(p.attempts)-3] != 1 || p.attempts[len(p.attempts)-2] != 2 || p.attempts[len(p.attempts)-1] != 0 {
				t.Fatalf("unexpected rate limit signals %v", p.attempts)
			}
		})
	}
}

func TestControlRejectsAmbiguousSuccessAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{{207, "{}"}, {200, "null"}, {202, `{"taskId":9007199254740993}`}, {200, `{"taskId":"abc"}`}} {
		c := clientAt(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status); io.WriteString(w, tc.body) })
		if err := c.JSON(t.Context(), "DELETE", "file", "name", nil, nil, nil); !errors.Is(err, ErrUnknown) {
			t.Fatalf("accepted ambiguous response %d: %v", tc.status, err)
		}
	}
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("local"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := New("https://example.invalid", "lib", "space", path)
	if err != nil {
		t.Fatal(err)
	}
	c.HTTP.Transport = readRetryTransport(func(r *http.Request) (*http.Response, error) {
		t.Error("cancelled operation escaped to transport")
		return nil, io.EOF
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err = c.JSON(ctx, "PUT", "file", "name", nil, struct{}{}, nil); !errors.Is(err, context.Canceled) || errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
}
