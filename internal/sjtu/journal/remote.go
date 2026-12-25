package journal

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"

	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
)

// BeginCopy records source identity, not a local copy of its bytes. As for a
// move, OldETag describes the version at SourcePath before the request.
func (s *Store) BeginCopy(ctx context.Context, scope, source, target, etag, crc64 string, size int64, overwrite bool) (*Record, error) {
	if source == "" || cloudpath.Key(source) == cloudpath.Key(target) || etag == "" || size < 0 {
		return nil, errors.New("missing copy source identity")
	}
	return s.beginRemote(ctx, &Record{Scope: scope, Kind: "copy", SourcePath: source, Path: target,
		OldETag: etag, SourceCRC64: crc64, Size: size, Overwrite: overwrite})
}

// BeginPurge reserves a whole subtree without staging any of its contents.
func (s *Store) BeginPurge(ctx context.Context, scope, target string) (*Record, error) {
	return s.beginRemote(ctx, &Record{Scope: scope, Kind: "purge", Path: target})
}

// Streaming uploads keep an intent and final digest, never a local payload.
func (r *Record) Streaming() bool {
	return r.Kind == "simple" || r.Kind == "multipart"
}

func (s *Store) BeginStream(ctx context.Context, scope, target, mode string, size int64) (*Record, error) {
	r := &Record{Scope: scope, Kind: mode, Path: target, Size: size}
	if !r.Streaming() || size <= 0 {
		return nil, errors.New("streaming requires an explicit mode and known positive length")
	}
	return s.beginRemote(ctx, r)
}

// beginRemote publishes an intent before the only permitted submission. No
// spool is created. A crash after this point must never trigger blind replay.
func (s *Store) beginRemote(ctx context.Context, r *Record) (*Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	paths := []string{r.Path}
	if r.SourcePath != "" {
		paths = append(paths, r.SourcePath)
	}
	for _, p := range paths {
		if !cloudpath.Descendant(s.WriteRoot, p) {
			return nil, errors.New("remote intent requires a descendant of the write root")
		}
		if err := s.PendingSubtree(r.Scope, p); err != nil {
			return nil, err
		}
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	r.ID, r.WriteRoot = hex.EncodeToString(id[:]), s.WriteRoot
	r.State, r.SpoolReleased = "RemoteSent", true
	if r.Streaming() {
		r.State = "InitSent"
	}
	if err := s.Save(r); err != nil {
		return nil, err
	}
	return r, nil
}
