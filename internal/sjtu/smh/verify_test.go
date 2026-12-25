package smh

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func contentFixture(t *testing.T, data []byte, customize func(*http.Request, *http.Response, int)) (*Client, Item) {
	t.Helper()
	item := Item{Size: Int64(len(data)), ETag: "immutable"}
	c := &Client{Endpoint: "https://fixture.invalid", Library: "l", Space: "s", Token: func(context.Context) (string, error) { return "fixture", nil }, ReadChunkSize: 5, VerifyWorkers: 3, ReadRetries: 1, ReadRetryDelay: time.Microsecond}
	c.HTTP = &http.Client{Transport: readRetryTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.Header.Get("If-Match") != "\"immutable\"" {
			t.Error("missing version guard")
		}
		var start, end int
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end); err != nil || start < 0 || end < start || end >= len(data) || int64(end-start+1) > c.ReadChunkSize {
			return nil, fmt.Errorf("unexpected range %s", r.Header.Get("Range"))
		}
		resp := &http.Response{Request: r, StatusCode: 206, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(data[start : end+1])), ContentLength: int64(end - start + 1)}
		resp.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		resp.Header.Set("ETag", "\"immutable\"")
		if customize != nil {
			customize(r, resp, start)
		}
		return resp, nil
	})}
	return c, item
}

func TestVerifyOrderedRangesAndRetry(t *testing.T) {
	data := []byte("abcdeFGHIJ12345klmnoPQRST67890abcdeFGHIJ")
	var mu sync.Mutex
	calls := map[int]int{}
	ahead := make(chan struct{})
	var firstPending atomic.Bool
	firstPending.Store(true)
	c, item := contentFixture(t, data, func(req *http.Request, resp *http.Response, start int) {
		mu.Lock()
		calls[start]++
		attempt := calls[start]
		mu.Unlock()
		switch start {
		case 0:
			select {
			case <-ahead:
			case <-req.Context().Done():
				return
			}
			firstPending.Store(false)
		case 5:
			if attempt == 1 {
				resp.Body = io.NopCloser(bytes.NewReader([]byte("bad")))
			}
		case 25:
			close(ahead) // sixth range completed before the first, with three workers
		default:
			if start >= 30 && firstPending.Load() {
				t.Error("read past verification window")
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got, err := c.ContentSHA256(ctx, "file", item)
	if err != nil || got != fmt.Sprintf("%x", sha256.Sum256(data)) {
		t.Fatalf("digest %q: %v", got, err)
	}
	for i := 0; i < len(data); i += 5 {
		want := 1
		if i == 5 {
			want = 2
		}
		if calls[i] != want {
			t.Fatalf("unexpected fetches %v", calls)
		}
	}
}

func TestVerificationStopsOnInvalidRange(t *testing.T) {
	for _, mode := range []string{"etag", "ignored", "content-range", "length", "extra", "short", "close", "denied"} {
		t.Run(mode, func(t *testing.T) {
			var attempts atomic.Int32
			c, item := contentFixture(t, []byte("abcdefghijklmnopq"), func(_ *http.Request, r *http.Response, start int) {
				if start != 5 {
					return
				}
				attempts.Add(1)
				switch mode {
				case "etag":
					r.Header.Set("ETag", "\"other\"")
				case "ignored":
					r.StatusCode = 200
				case "content-range":
					r.Header.Set("Content-Range", "bytes 0-4/17")
				case "length":
					r.ContentLength++
				case "extra":
					r.ContentLength = -1
					r.Body = io.NopCloser(bytes.NewReader([]byte("abcdef")))
				case "short":
					r.Body = io.NopCloser(bytes.NewReader([]byte("abc")))
				case "close":
					r.Body = badContentClose{r.Body}
				case "denied":
					r.StatusCode = 403
				}
			})
			if got, err := c.ContentSHA256(context.Background(), "file", item); err == nil || got != "" {
				t.Fatalf("accepted invalid response: %q %v", got, err)
			}
			want := int32(1)
			if mode == "short" {
				want = 2
			}
			if attempts.Load() != want {
				t.Errorf("attempts %d, want %d", attempts.Load(), want)
			}
		})
	}
}

type badContentClose struct{ io.ReadCloser }

func (b badContentClose) Close() error {
	_ = b.ReadCloser.Close()
	return errors.New("injected close failure")
}

func TestVerificationCancelsAndJoinsWorkers(t *testing.T) {
	for _, fromCaller := range []bool{false, true} {
		t.Run(strconv.FormatBool(fromCaller), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			waiting := make(chan struct{})
			var exited atomic.Bool
			c, item := contentFixture(t, []byte("abcdefghijklmno"), func(req *http.Request, r *http.Response, start int) {
				switch start {
				case 0:
					close(waiting)
					select {
					case <-req.Context().Done():
					case <-time.After(4 * time.Second):
						t.Error("worker still running")
					}
					exited.Store(true)
				case 5:
					<-waiting
					if fromCaller {
						cancel()
					} else {
						r.Header.Set("ETag", "\"changed\"")
					}
				}
			})
			got, err := c.ContentSHA256(ctx, "file", item)
			if err == nil || got != "" || !exited.Load() || fromCaller && !errors.Is(err, context.Canceled) {
				t.Fatalf("%q %v, joined=%v", got, err, exited.Load())
			}
		})
	}
}
