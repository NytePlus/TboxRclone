package transfer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
)

type remote struct {
	native                               string
	reads                                int
	mu                                   sync.Mutex
	parts                                map[int][]byte
	puts                                 map[int]int
	init, confirm, renew                 int
	published                            bool
	dropPart, dropConfirm, rejectConfirm bool
	badRenew, badPart                    bool
	expireSignature, expireSession       bool
	onContentRead                        func()
	server                               *httptest.Server
}

func fixture(t *testing.T, contents ...[]byte) (*remote, *smh.Client, *journal.Store, *journal.Record, []byte) {
	t.Helper()
	return spoolFixture(t, false, contents...)
}

func spoolFixture(t *testing.T, source bool, contents ...[]byte) (*remote, *smh.Client, *journal.Store, *journal.Record, []byte) {
	t.Helper()
	m := &remote{parts: map[int][]byte{}, puts: map[int]int{}}
	payload := make([]byte, 2*PartSize+13)
	for i := range payload {
		payload[i] = byte(i*17 + i/97)
	}
	if len(contents) > 0 {
		payload = contents[0]
	}
	m.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		q := req.URL.Query()
		switch {
		case req.URL.Path == "/data" && req.Method == "PUT":
			if q.Get("access_token") != "" || q.Get("uploadId") != "upload" || req.Header.Get("Authorization") != "signed" {
				t.Error("incorrect data plane identity")
			}
			n, _ := strconv.Atoi(q.Get("partNumber"))
			m.puts[n]++
			if m.expireSignature {
				m.expireSignature = false
				w.WriteHeader(http.StatusForbidden)
				return
			}
			b, e := io.ReadAll(req.Body)
			if e != nil {
				w.WriteHeader(400)
				return
			}
			m.parts[n] = b
			if m.native != "" && m.native != "noPartHeader" {
				crc := testCRC(b)
				if m.native == "badPart" {
					crc = "1"
				}
				w.Header().Set("X-Amz-Hash-Crc64ecma", crc)
			}
			if m.dropPart && n == 2 {
				m.dropPart = false
				conn, _, _ := w.(http.Hijacker).Hijack()
				conn.Close()
				return
			}
			w.Header().Set("ETag", fmt.Sprintf(`"part%d"`, n))
		case q.Has("multipart") || q.Has("renew"):
			if q.Has("multipart") {
				m.init++
			} else {
				m.renew++
			}
			var b struct {
				Range []int `json:"partNumberRange"`
			}
			if json.NewDecoder(req.Body).Decode(&b) != nil || len(b.Range) == 0 {
				t.Error("missing part range")
				w.WriteHeader(400)
				return
			}
			u := smh.Upload{Key: "K", UploadID: "upload", Domain: m.server.URL, Path: "/data", Parts: map[string]smh.PartSignature{}}
			for _, n := range b.Range {
				u.Parts[strconv.Itoa(n)] = smh.PartSignature{Headers: map[string]string{"Authorization": "signed"}}
			}
			if q.Has("renew") && m.badRenew {
				u.UploadID = "different"
			}
			json.NewEncoder(w).Encode(u)
		case q.Has("upload"):
			if m.expireSession {
				m.expireSession = false
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if q.Get("no_upload_part_info") != "1" {
				t.Error("unsupported status query")
			}
			status := smh.UploadStatus{UploadID: "upload", Path: []string{"codex-api-lab", "run", "file"}, Confirmed: m.published}
			if m.published {
				status.UploadID = ""
			} // Deployed API clears uploadId after confirmation.
			for n, b := range m.parts {
				tag := fmt.Sprintf(`"part%d"`, n)
				if m.badPart {
					tag = "changed"
				}
				status.Parts = append(status.Parts, smh.UploadedPart{Number: n, Size: smh.Int64(len(b)), ETag: tag})
			}
			json.NewEncoder(w).Encode(status)
		case q.Has("confirm"):
			m.confirm++
			if m.rejectConfirm {
				w.WriteHeader(http.StatusConflict)
				return
			}
			var actual []byte
			for n := 1; n <= 3; n++ {
				actual = append(actual, m.parts[n]...)
			}
			if !bytes.Equal(actual, payload) {
				t.Error("published incomplete or incorrect file")
				w.WriteHeader(400)
				return
			}
			if m.native != "" {
				var body map[string]string
				if json.NewDecoder(req.Body).Decode(&body) != nil || body["crc64"] != testCRC(actual) {
					t.Error("missing or incorrect confirm CRC64")
				}
				if m.native == "rejected" {
					w.WriteHeader(400)
					io.WriteString(w, `{"code":"BadCrc64"}`)
					return
				}
			}
			m.published = true
			if m.dropConfirm {
				conn, _, _ := w.(http.Hijacker).Hijack()
				conn.Close()
				return
			}
			if m.native != "" {
				crc := testCRC(payload)
				if m.native == "badConfirm" {
					crc = "1"
				}
				json.NewEncoder(w).Encode(map[string]any{"path": []string{"codex-api-lab", "run", "file"}, "size": len(payload), "eTag": "opaque-multipart", "crc64": crc})
				return
			}
			json.NewEncoder(w).Encode(smh.Item{Path: []string{"codex-api-lab", "run", "file"}, Size: smh.Int64(len(payload))})
		case strings.Contains(req.URL.Path, "/directory/"):
			if !m.published {
				w.WriteHeader(404)
				return
			}
			item := smh.Item{Type: "file", ETag: "opaque-multipart", Size: smh.Int64(len(payload))}
			if m.native != "" && m.native != "probe" && m.native != "missing" {
				item.CRC64 = smh.Checksum(testCRC(payload))
			}
			if m.native == "badInfo" {
				item.CRC64 = "1"
			}
			if m.native == "changed" {
				item.ETag = "replaced"
			}
			json.NewEncoder(w).Encode(item)
		case req.Method == "GET":
			m.reads++
			if m.native != "" {
				if req.Header.Get("Range") != "bytes=0-0" || req.Header.Get("If-Match") != `"opaque-multipart"` {
					t.Error("unexpected native content read")
				}
				w.Header().Set("ETag", `"opaque-multipart"`)
				w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", len(payload)))
				if m.native != "missing" {
					w.Header().Set("X-Amz-Hash-Crc64ecma", testCRC(payload))
				}
				w.WriteHeader(206)
				w.Write(payload[:1])
				return
			}
			if m.onContentRead != nil {
				m.onContentRead()
			}
			w.Header().Set("ETag", `"opaque-multipart"`)
			for n := 1; n <= 3; n++ {
				w.Write(m.parts[n])
			}
		default:
			t.Errorf("unexpected request %s", req.Method)
			w.WriteHeader(400)
		}
	}))
	t.Cleanup(m.server.Close)
	c := &smh.Client{Endpoint: m.server.URL, Library: "l", Space: "s", HTTP: m.server.Client(), Token: func(context.Context) (string, error) { return "secret", nil }}
	s, e := journal.Open(filepath.Join(t.TempDir(), "state"))
	if e != nil {
		t.Fatal(e)
	}
	s.VerifyMode = journal.VerifyStrict
	s.WriteRoot = "codex-api-lab/run"
	var r *journal.Record
	if source {
		path := filepath.Join(t.TempDir(), "source")
		if err := os.WriteFile(path, payload, 0600); err != nil {
			t.Fatal(err)
		}
		r, e = s.PrepareSource(context.Background(), c.Endpoint+"/l/s", "codex-api-lab/run/file", path, 16<<20)
	} else {
		r, e = s.Prepare(context.Background(), c.Endpoint+"/l/s", "codex-api-lab/run/file", bytes.NewReader(payload), int64(len(payload)), 16<<20)
	}
	if e != nil {
		t.Fatal(e)
	}
	return m, c, s, r, payload
}
func TestMultipartRoundTrip(t *testing.T) {
	for _, source := range []bool{false, true} {
		t.Run(fmt.Sprintf("source=%t", source), func(t *testing.T) {
			m, c, s, r, _ := spoolFixture(t, source)
			defer s.Close()
			if e := Start(context.Background(), s, c, r); e != nil {
				t.Fatal(e)
			}
			if r.State != "Committed" || m.init != 1 || m.confirm != 1 || m.renew != 0 {
				t.Fatalf("%s init=%d confirm=%d", r.State, m.init, m.confirm)
			}
			for _, p := range r.Parts {
				if p.ETag == "" || p.SHA256 == "" {
					t.Fatal("missing durable part identity")
				}
			}
			b, e := os.ReadFile(filepath.Join(s.Dir, r.ID+".json"))
			if e != nil {
				t.Fatal(e)
			}
			if bytes.Contains(b, []byte("signed")) || bytes.Contains(b, []byte("secret")) {
				t.Fatal("credential persisted")
			}

		})
	}
}

func TestPreferTransferErrorKeepsRecoveryCause(t *testing.T) {
	signature := errors.Join(smh.ErrSignedUploadAuthorization, &smh.Error{Status: http.StatusForbidden})
	if got := preferTransferError(context.Canceled, signature); !errors.Is(got, smh.ErrSignedUploadAuthorization) {
		t.Fatalf("cancellation hid signature failure: %v", got)
	}
	if got := preferTransferError(signature, context.Canceled); !errors.Is(got, smh.ErrSignedUploadAuthorization) {
		t.Fatalf("signature failure was replaced: %v", got)
	}
}

func TestMultipartDuplicateRejectionIsTerminal(t *testing.T) {
	_, c, s, r, payload := fixture(t)
	defer s.Close()
	transport := c.HTTP.Transport
	c.HTTP.Transport = retryTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Query().Has("multipart") {
			return &http.Response{
				StatusCode: http.StatusConflict,
				Body:       io.NopCloser(strings.NewReader(`{"error":"duplicate"}`)),
				Header:     make(http.Header),
				Request:    req,
			}, nil
		}
		return transport.RoundTrip(req)
	})
	err := Start(context.Background(), s, c, r)
	if !smh.IsStatus(err, http.StatusConflict) || r.State != "Rejected" {
		t.Fatalf("err=%v state=%s", err, r.State)
	}
	if err := s.Pending(r.Scope, r.Path); err != nil {
		t.Fatalf("definitively rejected upload kept path pending: %v", err)
	}
	data, err := s.Data(r)
	if err != nil {
		t.Fatal(err)
	}
	defer data.Close()
	got, err := io.ReadAll(data)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatal("rejected upload spool was not retained", err)
	}
}

func TestMultipartInitRejectionBoundary(t *testing.T) {
	for _, source := range []bool{false, true} {
		for _, tc := range []struct {
			name     string
			status   int
			body     string
			rejected bool
		}{
			{"authentication", 401, `{}`, true},
			{"permission", 403, `{}`, true},
			{"quota", 403, `{"code":"QuotaLimitReached"}`, true},
			{"duplicate", 409, `{}`, true},
			{"rate_limit", 429, `{}`, true},
			{"request_timeout", 408, `{}`, false},
			{"server_failure", 503, `{}`, false},
		} {
			t.Run(fmt.Sprintf("source=%v/%s", source, tc.name), func(t *testing.T) {
				_, c, s, r, payload := spoolFixture(t, source, []byte("retain rejected input"))
				defer s.Close()
				calls := 0
				c.HTTP.Transport = retryTransport(func(req *http.Request) (*http.Response, error) {
					calls++
					if !req.URL.Query().Has("multipart") {
						t.Error("unexpected request after initialization failure")
					}
					return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body)), Header: make(http.Header), Request: req}, nil
				})
				err := Start(context.Background(), s, c, r)
				if !smh.IsStatus(err, tc.status) || calls != 1 {
					t.Fatalf("err=%v calls=%d", err, calls)
				}
				want := "InitSent"
				if tc.rejected {
					want = "Rejected"
				}
				if r.State != want {
					t.Fatalf("state=%s want=%s", r.State, want)
				}
				pending := s.Pending(r.Scope, r.Path)
				if tc.rejected && pending != nil || !tc.rejected && !errors.Is(pending, journal.ErrPending) {
					t.Fatalf("pending=%v rejected=%v", pending, tc.rejected)
				}
				data, err := s.Data(r)
				if err != nil {
					t.Fatal(err)
				}
				defer data.Close()
				got, err := io.ReadAll(data)
				if err != nil || !bytes.Equal(got, payload) {
					t.Fatal("failure discarded spool data", err)
				}
			})
		}
	}
}

func TestMultipartConfirmDuplicateRejectionIsTerminal(t *testing.T) {
	m, c, s, r, payload := fixture(t)
	defer s.Close()
	m.rejectConfirm = true
	err := Start(context.Background(), s, c, r)
	if !smh.IsStatus(err, http.StatusConflict) || r.State != "Rejected" || m.confirm != 1 || m.published {
		t.Fatalf("err=%v state=%s confirm=%d published=%t", err, r.State, m.confirm, m.published)
	}
	if err := s.Pending(r.Scope, r.Path); err != nil {
		t.Fatalf("definitively rejected confirmation kept path pending: %v", err)
	}
	data, err := s.Data(r)
	if err != nil {
		t.Fatal(err)
	}
	defer data.Close()
	got, err := io.ReadAll(data)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatal("confirmation-rejected upload spool was not retained", err)
	}
}

func TestResumableUploadSizeBoundaries(t *testing.T) {
	for _, payload := range [][]byte{{}, {1}, []byte("tiny"), make([]byte, PartSize-1), make([]byte, PartSize), make([]byte, PartSize+1)} {
		t.Run(fmt.Sprint(len(payload)), func(t *testing.T) {
			m, c, s, r, _ := fixture(t, payload)
			defer s.Close()
			if e := Start(context.Background(), s, c, r); e != nil {
				t.Fatal(e)
			}
			if r.State != "Committed" || len(r.Parts) != max(1, (len(payload)+int(PartSize)-1)/int(PartSize)) || r.UploadID == "" || m.init != 1 || m.confirm != 1 || m.renew != 0 {
				t.Fatal("small file did not use resumable session")
			}
		})
	}
}
