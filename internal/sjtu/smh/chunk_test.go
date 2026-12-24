package smh

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// Each response fits the per-request deadline, while the complete file does not.
func TestLargeContentDeadlinePerRange(t *testing.T) {
	const size = (4 << 20) + 17
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-Match") != "\"version\"" {
			t.Error("missing version guard")
		}
		var start, end int64
		if _, e := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end); e != nil || end < start || end >= size || end-start+1 > 1<<20 {
			t.Error("large read was not bounded", r.Header.Get("Range"))
			w.WriteHeader(416)
			return
		}
		calls.Add(1)
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.Header().Set("ETag", "\"version\"")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		w.WriteHeader(206)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
		_, _ = io.CopyN(w, zeroStream{}, end-start+1)
	}))
	defer server.Close()
	c := &Client{Endpoint: server.URL, Library: "lib", Space: "space", HTTP: server.Client(), Token: func(context.Context) (string, error) { return "fixture", nil }}
	c.HTTP.Timeout = time.Second
	c.ReadChunkSize = 1 << 20
	item := Item{Size: size, ETag: "version"}
	begin := time.Now()
	r, e := c.Open(context.Background(), "big", item, 0, -1)
	if e != nil {
		t.Fatal(e)
	}
	n, e := io.Copy(io.Discard, r)
	closeErr := r.Close()
	if e != nil || closeErr != nil || n != size || calls.Load() < 5 || time.Since(begin) <= c.HTTP.Timeout {
		t.Fatalf("read %d bytes in %d requests: %v %v", n, calls.Load(), e, closeErr)
	}
}

type zeroStream struct{}

func (zeroStream) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestRangeStreamOffsetBoundaries(t *testing.T) {
	data := []byte("0123456789abcdefghijklmnopqr")
	for _, tc := range []struct {
		start, length int64
		want          string
	}{
		{0, -1, string(data)}, {1, 10, "123456789a"}, {2, 6, "234567"}, {18, -1, "ijklmnopqr"}, {21, 30, "lmnopqr"},
	} {
		c, item := contentFixture(t, data, nil)
		r, e := c.Open(context.Background(), "file", item, tc.start, tc.length)
		if e != nil {
			t.Fatal(e)
		}
		b, e := io.ReadAll(r)
		if e != nil || string(b) != tc.want || r.Close() != nil {
			t.Fatalf("bad interval %+v, data %s: %v", tc, b, e)
		}
	}
}

func TestRangeStreamSeekAndChange(t *testing.T) {
	for _, early := range []bool{true, false} {
		var calls atomic.Int32
		c, item := contentFixture(t, []byte("abcdefghijklmno"), func(_ *http.Request, r *http.Response, start int) {
			calls.Add(1)
			if start == 5 {
				r.Header.Set("ETag", "changed")
			}
		})
		reader, err := c.Open(context.Background(), "file", item, 0, -1)
		if err != nil {
			t.Fatal(err)
		}
		if early {
			if n, err := io.CopyN(io.Discard, reader, 2); err != nil || n != 2 {
				t.Fatal(n, err)
			}
		} else {
			b, err := io.ReadAll(reader)
			if string(b) != "abcde" || err == nil {
				t.Errorf("exposed changed bytes %q %v", b, err)
			}
		}
		if reader.Close() != nil {
			t.Fatal("close failed")
		}
		if early && calls.Load() != 1 || !early && calls.Load() != 2 {
			t.Fatal("unexpected read-ahead", calls.Load())
		}
	}
}
