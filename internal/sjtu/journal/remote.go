package journal

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"

	"github.com/nyte/TboxRclone/internal/durablefile"
	"github.com/nyte/TboxRclone/internal/localfile"
	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
)

// Streaming uploads keep an intent and final digest, never a local payload.
func (r *Record) Streaming() bool {
	return r.Kind == "simple" || r.Kind == "multipart"
}

func (s *Store) BeginStream(ctx context.Context, scope, target, mode string, size int64) (*Record, error) {
	r := &Record{Scope: scope, Kind: mode, Path: target, Size: size}
	if !r.Streaming() || size <= 0 {
		return nil, errors.New("streaming requires an explicit mode and known positive length")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !cloudpath.Descendant(s.WriteRoot, target) {
		return nil, errors.New("stream upload requires a descendant of the write root")
	}
	if err := s.PendingSubtree(scope, target); err != nil {
		return nil, err
	}
	r.State = "InitSent"
	return s.beginMetadata(r)
}

func (r *Record) Deletion() bool {
	return r.Kind == "delete" || r.Kind == "rmdir"
}

// BeginDelete writes the intent before a single non-recursive trash request.
// The caller holds the path lease and has checked pending operations.
func (s *Store) BeginDelete(ctx context.Context, scope, target string, dir bool, etag string, size int64) (*Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if scope == "" || !cloudpath.Descendant(s.WriteRoot, target) {
		return nil, errors.New("deletion requires a space and a descendant of the write root")
	}
	kind := "delete"
	if dir {
		kind = "rmdir"
	} else if etag == "" || size < 0 {
		return nil, errors.New("missing delete target identity")
	}
	return s.beginMetadata(&Record{Kind: kind, State: "DeleteSent", Scope: scope, Path: target,
		OldETag: etag, OldSize: size})
}

func (s *Store) beginMetadata(r *Record) (*Record, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	r.ID, r.WriteRoot = hex.EncodeToString(id[:]), s.WriteRoot
	r.SpoolReleased = true
	if err := s.Save(r); err != nil {
		return nil, err
	}
	return r, nil
}

// Keep completed per-item receipts out of the hot pending scan. Only
// inspection and offline recovery need to enumerate deletion history.
const deleteReceipts = "delete-receipts"

func checkReceiptDir(dir string) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !localfile.PrivateDir(dir, st) {
		return errors.New("delete receipts require a private directory")
	}
	return nil
}

func (s *Store) archiveDelete(name string) error {
	dir := filepath.Join(s.Dir, deleteReceipts)
	if err := os.Mkdir(dir, 0700); err == nil {
		if runtime.GOOS != "windows" {
			if err := durablefile.SyncDir(s.Dir); err != nil {
				return err
			}
		}
	} else if !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := checkReceiptDir(dir); err != nil {
		return err
	}
	return durablefile.Move(name, filepath.Join(dir, filepath.Base(name)))
}
