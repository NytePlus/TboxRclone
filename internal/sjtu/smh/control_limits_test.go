package smh

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
)

type observedBody struct {
	*strings.Reader
	closed bool
}

func (r *observedBody) Close() error {
	r.closed = true
	return nil
}

func TestRESTBoundedResponses(t *testing.T) {
	for _, tc := range []struct {
		method string
		code   int
		bytes  int64
		want   error
	}{
		{"GET", 200, defaults.MaxJSONResponseBytes, nil},
		{"GET", 200, defaults.MaxJSONResponseBytes + 1, ErrProtocol},
		{"PUT", 200, defaults.MaxJSONResponseBytes + 1, ErrUnknown},
		{"POST", 503, defaults.MaxJSONResponseBytes + 10, ErrUnknown},
	} {
		body := &observedBody{Reader: strings.NewReader("{}" + strings.Repeat(" ", int(tc.bytes)-2))}
		c, err := New("https://api.invalid", "library", "space", "")
		if err != nil {
			t.Fatal(err)
		}
		c.Token = func(context.Context) (string, error) { return "credential-for-test", nil }
		c.HTTP.Transport = readRetryTransport(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil {
				r.Body.Close()
			}
			return &http.Response{Request: r, StatusCode: tc.code, Header: make(http.Header), Body: body}, nil
		})
		err = c.JSON(t.Context(), tc.method, "file", "file", nil, nil, nil)
		if !errors.Is(err, tc.want) || !body.closed {
			t.Fatalf("method=%s code=%d bytes=%d closed=%t err=%v", tc.method, tc.code, tc.bytes, body.closed, err)
		}
		if tc.code == 503 && tc.bytes-int64(body.Len()) > 65537 {
			t.Fatal("unbounded error response read")
		}
	}
}

func TestRESTNoRedirectOrCredentialDisclosure(t *testing.T) {
	for _, method := range []string{"GET", "PUT", "POST", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			var calls int
			c, err := New("https://api.invalid", "library", "space", "")
			if err != nil {
				t.Fatal(err)
			}
			c.HTTP.CheckRedirect = nil // Force rest.Opts.NoRedirect to enforce the policy.
			c.Token = func(context.Context) (string, error) { return "secret", nil }
			c.HTTP.Transport = readRetryTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Body != nil {
					r.Body.Close()
				}
				if r.URL.Host != "api.invalid" {
					t.Fatal("followed redirect")
				}
				h := make(http.Header)
				h.Set("Location", "https://elsewhere.invalid/?access_token=secret")
				return &http.Response{Request: r, StatusCode: 302, Header: h, Body: io.NopCloser(strings.NewReader(`{"message":"secret"}`))}, nil
			})
			err = c.JSON(t.Context(), method, "file", "reserved", nil, nil, nil)
			if err == nil || calls != 1 || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "invalid/") {
				t.Fatalf("redirect handling: calls=%d err=%v", calls, err)
			}
		})
	}
}
