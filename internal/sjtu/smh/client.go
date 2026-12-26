// Package smh implements the SJTU SMH control plane without replaying mutations.
package smh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
	"github.com/rclone/rclone/lib/rest"
)

// ErrUnknown means a mutation may have executed and must not be replayed.
var ErrUnknown = errors.New("remote outcome unknown, preserve local data and refresh cloud state before retrying")

// ErrTransport identifies sanitized network failures without exposing signed URLs.
var ErrTransport = errors.New("SMH transport failure")

// ErrSignedUploadAuthorization means an ephemeral data-plane signature was
// rejected. Callers may request fresh signatures for the same immutable part;
// it does not classify control-plane 401/403 responses as retryable.
var ErrSignedUploadAuthorization = errors.New("signed upload authorization rejected")

// ErrProtocol means the response cannot establish the promised result.
var ErrProtocol = errors.New("invalid or unsupported SMH response")

// Error retains status and a bounded server code without leaking credentials,
// URLs, free-form messages, or response bodies.
type Error struct {
	Status int
	Code   string
}

func (e *Error) Error() string { return fmt.Sprintf("SMH HTTP %d", e.Status) }

// HTTPStatus lets protocol adapters preserve a sanitized upstream status
// without depending on this package or exposing the response body.
func (e *Error) HTTPStatus() int {
	if e.Code == "QuotaLimitReached" {
		return http.StatusInsufficientStorage
	}
	// The WebDAV client cannot answer a cloud authentication challenge.
	// Keep the original status for token invalidation and IsStatus.
	if e.Status == http.StatusUnauthorized {
		return http.StatusForbidden
	}
	return e.Status
}

// IsStatus matches a sanitized HTTP error.
func IsStatus(err error, status int) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == status
}

// Int64 decodes integer numbers and decimal strings without float conversion.
type Int64 int64

func (n *Int64) UnmarshalJSON(b []byte) error {
	s := string(b)
	if len(b) > 0 && b[0] == '"' {
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v < 0 {
		return ErrProtocol
	}
	*n = Int64(v)
	return nil
}

// MediaType is optional metadata. A malformed hint must not hide an entire
// listing or prevent opening a file whose other metadata is valid.
type MediaType string

func (m *MediaType) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		s = ""
	}
	*m = MediaType(s)
	return nil
}

// Item is a file or directory; ETag is an opaque validator, not an MD5 hash.
type Item struct {
	Name        string    `json:"name"`
	Path        []string  `json:"path"`
	Type        string    `json:"type"`
	ContentType MediaType `json:"contentType,omitempty"`
	Size        Int64     `json:"size"`
	ETag        string    `json:"eTag"`
	CRC64       Checksum  `json:"crc64,omitempty"`
	CAS         string    `json:"contentCas"`
	Inode       string    `json:"inode"`
	Modified    time.Time `json:"modificationTime"`
}

func (i Item) IsFile() bool {
	return i.Type == "file" || i.Type == "image" || i.Type == "video"
}

// Upload contains short-lived data-plane credentials; never persist or log it.
type Upload struct {
	Domain   string                   `json:"domain"`
	Path     string                   `json:"path"`
	Headers  map[string]string        `json:"headers"`
	Key      string                   `json:"confirmKey"`
	UploadID string                   `json:"uploadId"`
	Parts    map[string]PartSignature `json:"parts"`
}

type PartSignature struct {
	Headers map[string]string `json:"headers"`
}

type UploadedPart struct {
	Number int    `json:"PartNumber"`
	Size   Int64  `json:"Size"`
	ETag   string `json:"ETag"`
}

// UploadStatus identifies the final path after confirmation.
type UploadStatus struct {
	Confirmed bool           `json:"confirmed"`
	UploadID  string         `json:"uploadId"`
	Parts     []UploadedPart `json:"parts"`
	Path      []string       `json:"path"`
}

// Client is bound to a single library and space. Token is read for every request.
type Client struct {
	Endpoint, Library, Space string
	Token                    func(context.Context) (string, error)
	HTTP                     *http.Client
	ReadRetries              int
	ReadRetryDelay           time.Duration
	ReadChunkSize            int64
	VerifyWorkers            int
	MultipartPartSize        int64
	MultipartWorkers         int
	MultipartBatchSize       int
	TransferRetries          int
	TransferRetryDelay       time.Duration
	invalidateToken          func(string)
	pacer                    *controlPacer
}

// New constructs a client with bounded requests and no automatic redirects.
func New(endpoint, library, space, tokenFile string) (*Client, error) {
	u, e := url.Parse(endpoint)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("endpoint must be an HTTPS origin")
	}
	if library == "" || space == "" || strings.ContainsAny(library+space, "/\\?#") {
		return nil, errors.New("library_id and space_id are required identifiers")
	}
	return &Client{pacer: newControlPacer(), Endpoint: strings.TrimRight(endpoint, "/"), Library: library, Space: space,
		HTTP:        &http.Client{Timeout: defaults.RequestTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		ReadRetries: defaults.ReadRetries, ReadRetryDelay: defaults.ReadRetryDelay,
		ReadChunkSize: defaults.ReadChunkSize, VerifyWorkers: defaults.VerifyWorkers,
		MultipartPartSize: defaults.MultipartPartSize, MultipartWorkers: defaults.MultipartWorkers, MultipartBatchSize: defaults.MultipartBatchSize,
		TransferRetries: defaults.TransferRetries, TransferRetryDelay: defaults.TransferRetryDelay,
		Token: func(ctx context.Context) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			b, err := os.ReadFile(tokenFile)
			if err != nil {
				return "", errors.New("cannot read access token file")
			}
			s := strings.TrimSpace(string(b))
			if s == "" {
				return "", errors.New("empty access token file")
			}
			return s, nil
		}}, nil
}

// ValidatePath refuses traversal and ambiguous separators, preserving Unicode exactly.
func ValidatePath(p string) error { return cloudpath.ValidatePath(p) }

// PathWithinRoot checks the exact write boundary, retaining the original case.
func PathWithinRoot(root, p string) bool { return cloudpath.PathWithinRoot(root, p) }

func escape(p string) string {
	a := strings.Split(p, "/")
	for i := range a {
		a[i] = url.PathEscape(a[i])
	}
	return strings.Join(a, "/")
}
func (c *Client) controlOptions(ctx context.Context, kind, p string, q url.Values) (*rest.Opts, error) {
	if err := ValidatePath(p); err != nil {
		return nil, err
	}
	token, err := c.Token(ctx)
	if err != nil {
		return nil, err
	}
	values := url.Values{}
	for k, v := range q {
		values[k] = append([]string(nil), v...)
	}
	values.Set("access_token", token)
	resource := "/api/v1/" + kind + "/" + escape(c.Library) + "/" + escape(c.Space)
	if p != "" || kind != "usage" && kind != "recycled" {
		resource += "/" + escape(p)
	}
	return &rest.Opts{RootURL: c.Endpoint, Path: resource, Parameters: values}, nil
}
func (c *Client) address(ctx context.Context, kind, p string, q url.Values) (string, error) {
	opts, err := c.controlOptions(ctx, kind, p, q)
	if err != nil {
		return "", err
	}
	return opts.RootURL + opts.Path + "?" + opts.Parameters.Encode(), nil
}
func safeTransportError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return classifyTransportError(err)
}

func readErrorCode(body io.Reader) string {
	b, err := io.ReadAll(io.LimitReader(body, 65537))
	if err != nil || len(b) > 65536 {
		return ""
	}
	var envelope struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(b, &envelope) != nil || len(envelope.Code) > 64 {
		return ""
	}
	for _, r := range envelope.Code {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
			return ""
		}
	}
	return envelope.Code
}
func unknownProtocol(mutation bool) error {
	if mutation {
		return errors.Join(ErrUnknown, ErrProtocol)
	}
	return ErrProtocol
}

// Scope identifies the space in journal records and local ownership checks.
func (c *Client) Scope() string { return c.Endpoint + "/" + c.Library + "/" + c.Space }

// Info returns file or directory metadata.
func (c *Client) Info(ctx context.Context, p string) (Item, error) {
	var i Item
	err := c.JSON(ctx, "GET", "directory", p, url.Values{"info": {"1"}, "with_content_cas": {"1"}, "with_inode": {"1"}}, nil, &i)
	if err == nil && i.Type == "" {
		err = ErrProtocol
	}
	return i, err
}

// pageMarker preserves opaque string cursors and exact nonnegative integer cursors.
// The deployed service returns JSON numbers for paginated directory offsets.
type pageMarker string

func (m *pageMarker) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*m = ""
		return nil
	}
	if len(b) > 0 && b[0] == '"' {
		var value string
		if err := json.Unmarshal(b, &value); err != nil {
			return ErrProtocol
		}
		*m = pageMarker(value)
		return nil
	}
	if len(b) == 0 || !json.Valid(b) {
		return ErrProtocol
	}
	for _, ch := range b {
		if ch < '0' || ch > '9' {
			return ErrProtocol
		}
	}
	*m = pageMarker(string(b))
	return nil
}

// List walks marker pages, failing on repeated names or markers instead of losing entries.
func (c *Client) List(ctx context.Context, p string) ([]Item, error) {
	var result []Item
	seen := map[string]bool{}
	markers := map[string]bool{}
	marker := ""
	for page := 0; page < defaults.MaxListPages; page++ {
		var data struct {
			Contents []Item     `json:"contents"`
			Next     pageMarker `json:"nextMarker"`
		}
		err := c.JSON(ctx, "GET", "directory", p, url.Values{"limit": {"1000"}, "marker": {marker}, "with_content_cas": {"1"}, "with_inode": {"1"}}, nil, &data)
		if err != nil {
			return nil, err
		}
		if data.Contents == nil {
			return nil, ErrProtocol
		}
		for _, i := range data.Contents {
			if i.Name == "" || strings.Contains(i.Name, "/") || ValidatePath(i.Name) != nil || seen[i.Name] || i.Type == "" {
				return nil, errors.New("directory changed or returned invalid entries; restart listing")
			}
			seen[i.Name] = true
			result = append(result, i)
		}
		if data.Next == "" {
			return result, nil
		}
		if markers[string(data.Next)] {
			return nil, errors.New("repeated directory cursor")
		}
		markers[string(data.Next)] = true
		marker = string(data.Next)
	}
	return nil, errors.New("directory page limit exceeded")
}
