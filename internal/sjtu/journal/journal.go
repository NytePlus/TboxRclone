// Package journal persists upload and per-item deletion progress.
package journal

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nyte/TboxRclone/internal/durablefile"
	"github.com/nyte/TboxRclone/internal/localfile"
	"github.com/nyte/TboxRclone/internal/pathclaims"
	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
)

// Record is the durable operation state; it contains no access token or signed URL.
type Record struct {
	VerifyMode    string          `json:"verify_mode,omitempty"`
	CRC64         string          `json:"crc64,omitempty"`
	ConfirmCRC64  string          `json:"confirm_crc64,omitempty"`
	ConfirmETag   string          `json:"confirm_etag,omitempty"`
	RemoteCRC64   string          `json:"remote_crc64,omitempty"`
	SpoolKind     string          `json:"spool_kind,omitempty"`
	Source        *SourceIdentity `json:"spool_source,omitempty"`
	SpoolReleased bool            `json:"spool_released,omitempty"`
	ID            string          `json:"id"`
	Kind          string          `json:"kind,omitempty"`
	Scope         string          `json:"scope"`
	WriteRoot     string          `json:"write_root,omitempty"`
	Path          string          `json:"path"`
	Size          int64           `json:"size"`
	SHA256        string          `json:"sha256,omitempty"`
	State         string          `json:"state"`
	ConfirmKey    string          `json:"confirm_key,omitempty"`
	OldCAS        string          `json:"old_cas,omitempty"`
	Overwrite     bool            `json:"overwrite,omitempty"`
	OldETag       string          `json:"old_etag,omitempty"`
	OldSize       int64           `json:"old_size,omitempty"`
	UploadID      string          `json:"upload_id,omitempty"`
	UploadPath    string          `json:"upload_path,omitempty"`
	PartSize      int64           `json:"part_size,omitempty"`
	Parts         []Part          `json:"parts,omitempty"`

	// Deletion receipts and legacy operation metadata.
	SourcePath  string `json:"source_path,omitempty"`
	RecycledID  string `json:"recycled_item_id,omitempty"`
	TaskID      string `json:"task_id,omitempty"`
	SourceCRC64 string `json:"source_crc64,omitempty"`
}

// Part records immutable spool identity and acknowledged remote content.
type Part struct {
	CRC64       string `json:"crc64,omitempty"`
	RemoteCRC64 string `json:"remote_crc64,omitempty"`
	Number      int    `json:"number"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256,omitempty"`
	ETag        string `json:"etag,omitempty"`
}

// Store holds a journal lock. Recovery uses an exclusive lock; backend operations
// may use shared locks while the service owns all relevant paths exclusively.
type Store struct {
	UploadPartSize int64
	VerifyMode     string
	// MaxSpoolBytes limits all .data files including completed and orphan data.
	// Zero is unlimited for standalone callers. Set before preparing operations.
	MaxSpoolBytes int64
	// WriteRoot is copied into every new record so recovery retains the same
	// remote boundary after the creating Fs no longer exists.
	WriteRoot     string
	Dir           string
	lock          *os.File
	exclusive     bool
	syncDirectory func(string) error
}

// ErrBusy indicates an existing owner of the store lock.
var ErrBusy = errors.New("state store busy; retry after active transfer completes")

// ErrPending identifies a durable reservation that survives process exit.
var ErrPending = errors.New("path has an unresolved operation")

// ErrUploadTooLarge indicates that one payload exceeds its configured limit.
var ErrUploadTooLarge = errors.New("upload exceeds configured spool limit")

// CheckPending reads atomically published records without taking the transfer
// lock. This lets unrelated reads continue while a different file is uploading.
// It is used under the backend's in-process path ownership; it does not replace
// service-instance exclusion or authorize a concurrent external writer.
func CheckPending(dir, scope, p string) error {
	return checkPending(dir, scope, p, false)
}

// CheckPendingSubtree is the read-only preflight for native cloud mutations.
// It also protects pending uploads inside directories without opening a writer.
func CheckPendingSubtree(dir, scope, p string) error {
	return checkPending(dir, scope, p, true)
}

func checkPending(dir, scope, p string, tree bool) error {
	if !filepath.IsAbs(dir) {
		return errors.New("state directory must be absolute")
	}
	st, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil // A fresh store has never accepted an upload.
	}
	if err != nil {
		return err
	}
	if !localfile.PrivateDir(dir, st) {
		return errors.New("state directory must be a private directory (0700)")
	}
	return (&Store{Dir: dir}).pending(scope, p, tree)
}

// OpenContext waits for an available store or context cancellation.
func OpenContext(ctx context.Context, dir string) (*Store, error) {
	return openContext(ctx, dir, localfile.Exclusive)
}

// OpenConcurrentContext permits disjoint backend operations to publish separate
// records concurrently. The caller MUST hold process-lifetime instance ownership
// and all affected path leases, including subtrees for directory mutations.
// A record has exactly one writer. Standalone recovery must still use Open.
func OpenConcurrentContext(ctx context.Context, dir string) (*Store, error) {
	return openContext(ctx, dir, localfile.Shared)
}

func openContext(ctx context.Context, dir string, mode int) (*Store, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s, err := openMode(dir, mode)
		if !errors.Is(err, ErrBusy) {
			return s, err
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

// Open takes a nonblocking process lock; callers must Close it.
func Open(dir string) (*Store, error) { return openMode(dir, localfile.Exclusive) }

func openMode(dir string, mode int) (*Store, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("state directory must be absolute")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !localfile.PrivateDir(dir, st) {
		return nil, errors.New("state directory must be a private directory (0700)")
	}
	f, err := localfile.OpenLock(filepath.Join(dir, "lock"))
	if err != nil {
		return nil, err
	}
	if err = localfile.TryLock(f, mode); err != nil {
		f.Close()
		if errors.Is(err, localfile.ErrBusy) {
			return nil, ErrBusy
		}
		return nil, err
	}
	return &Store{VerifyMode: defaults.VerifyMode, Dir: dir, lock: f, exclusive: mode == localfile.Exclusive}, nil
}

// Close releases the process lock.
func (s *Store) Close() error { return s.lock.Close() }

func validID(id string) bool { b, e := hex.DecodeString(id); return e == nil && len(b) == 16 }

// Each mutation opens its own Store and CheckPending uses a separate reader.
// Docker Desktop file sharing can return ENOENT for an enumerated record while
// another goroutine renames its replacement. Coordinate only local journal I/O
// across those handles. Never wait for a network transfer or skip a missing
// record: it may be the only evidence of an unresolved operation.
var recordPublication sync.RWMutex

// Save atomically replaces a record using the platform durability primitives.
func (s *Store) Save(r *Record) error {
	if !validID(r.ID) {
		return errors.New("invalid operation ID")
	}
	b, e := json.MarshalIndent(r, "", "  ")
	if e != nil {
		return e
	}
	recordPublication.Lock()
	defer recordPublication.Unlock()
	name := filepath.Join(s.Dir, r.ID+".json")
	// Legacy operations may only be updated by exclusive recovery.
	if r.Deletion() && r.SpoolReleased && r.SourcePath == "" && r.Scope != "" &&
		cloudpath.Descendant(r.WriteRoot, r.Path) {
		switch r.State {
		case "DeleteSent", "DeleteUnknown", "Committed", "Rejected":
		default:
			return errors.New("invalid deletion state")
		}
	} else if r.Kind != "" && r.Kind != "upload" && !r.Streaming() {
		old, err := readRecord(name)
		if err != nil || !s.exclusive || old.Kind != r.Kind || old.Scope != r.Scope ||
			old.Path != r.Path || old.SourcePath != r.SourcePath || old.WriteRoot != r.WriteRoot {
			return errors.New("legacy journals are restricted to existing recovery records")
		}
	}
	if err := durablefile.Replace(name, ".record-", b, s.syncDirectory); err != nil {
		return err
	}
	// Publish the terminal state in place first. If interrupted before the
	// move, it is still readable and no longer reserves the path.
	if r.Deletion() && r.SpoolReleased && (r.State == "Committed" || r.State == "Rejected") {
		return s.archiveDelete(name)
	}
	return nil
}

// Records lists all operations; malformed entries fail closed.
func (s *Store) Records() ([]Record, error) {
	recordPublication.RLock()
	defer recordPublication.RUnlock()
	records, err := readRecords(s.Dir)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(s.Dir, deleteReceipts)
	if err := checkReceiptDir(dir); errors.Is(err, os.ErrNotExist) {
		return records, nil
	} else if err != nil {
		return nil, err
	}
	receipts, err := readRecords(dir)
	if err != nil {
		return nil, err
	}
	for i := range receipts {
		r := &receipts[i]
		if !r.Deletion() || (r.State != "Committed" && r.State != "Rejected") {
			return nil, errors.New("invalid archived deletion receipt")
		}
	}
	return append(records, receipts...), nil
}

func readRecords(dir string) ([]Record, error) {
	// Read the directory literally. Glob interprets metacharacters in the
	// configured state path and silently ignores directory enumeration errors.
	entries, e := os.ReadDir(dir)
	if e != nil {
		return nil, e
	}
	var records []Record
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		r, err := readRecord(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		records = append(records, r)
	}
	return records, nil
}

func readRecord(name string) (Record, error) {
	b, err := localfile.ReadFile(name)
	if err != nil {
		return Record{}, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return Record{}, err
	}
	if !validID(r.ID) || filepath.Base(name) != r.ID+".json" {
		return Record{}, errors.New("invalid journal record")
	}
	return r, nil
}

// Pending prevents a later invocation from blindly replaying an unresolved write.
func (s *Store) Pending(scope, p string) error { return s.pending(scope, p, false) }

// PendingSubtree prevents a directory operation from crossing unresolved children.
func (s *Store) PendingSubtree(scope, p string) error { return s.pending(scope, p, true) }
func (s *Store) pending(scope, p string, tree bool) error {
	recordPublication.RLock()
	records, e := readRecords(s.Dir)
	recordPublication.RUnlock()
	if e != nil {
		return e
	}
	candidate := "/" + cloudpath.Key(p)
	for _, r := range records {
		if r.Scope != scope || r.State == "Committed" || r.State == "Aborted" || r.State == "Rejected" {
			continue
		}
		reservesTree := r.Kind == "rmdir" || r.Kind == "dirmove" || r.Kind == "purge"
		for _, reserved := range []string{r.Path, r.SourcePath} {
			if reserved == "" {
				continue
			}
			if pathclaims.Conflict(candidate, true, tree, "/"+cloudpath.Key(reserved), true, reservesTree) {
				return fmt.Errorf("%w: operation %s is %s; reconcile before retrying", ErrPending, r.ID, r.State)
			}
		}
	}
	return nil
}

// Prepare persists exact input bytes before any remote operation.
func (s *Store) Prepare(ctx context.Context, scope, p string, in io.Reader, size, max int64) (*Record, error) {
	return s.prepareWith(ctx, scope, p, in, size, max, DurableFileSpool{})
}

// PrepareSource records an existing local file without copying its bytes. The
// caller must keep the source unchanged until independent remote verification.
func (s *Store) PrepareSource(ctx context.Context, scope, p, source string, max int64) (*Record, error) {
	return s.prepareWith(ctx, scope, p, nil, -1, max, SourceFileSpool{Path: source})
}

func (s *Store) prepareWith(ctx context.Context, scope, p string, in io.Reader, size, max int64, spool Spool) (*Record, error) {
	if max < 0 || size > max {
		return nil, ErrUploadTooLarge
	}
	if e := s.Pending(scope, p); e != nil {
		return nil, e
	}
	var id [16]byte
	if _, e := rand.Read(id[:]); e != nil {
		return nil, e
	}
	r := &Record{ID: hex.EncodeToString(id[:]), Scope: scope, WriteRoot: s.WriteRoot, Path: p, State: "Prepared", Kind: "upload"}
	if !ValidMode(s.VerifyMode) {
		return nil, errors.New("invalid upload verification mode")
	}
	r.VerifyMode = s.VerifyMode
	if err := spool.Prepare(ctx, s, r, in, size, max); err != nil {
		return nil, err
	}
	if err := s.Save(r); err != nil {
		return nil, err
	}
	return r, nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if e := r.ctx.Err(); e != nil {
		return 0, e
	}
	return r.r.Read(p)
}

// Data validates content before opening a spool through its storage contract.
func (s *Store) Data(r *Record) (SpoolReader, error) {
	if r.SpoolReleased {
		return nil, errors.New("committed spool explicitly released")
	}
	if !validID(r.ID) {
		return nil, errors.New("invalid operation ID")
	}
	spool, err := spoolFor(r)
	if err != nil {
		return nil, err
	}
	return spool.Open(s, r)
}
