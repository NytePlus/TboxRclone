package journal

import (
	"context"
	"errors"
)

// PruneCommitted releases one completed operation's local content, retaining its
// journal receipt. It never prunes cancelled, ambiguous or orphan data. The
// durable marker precedes unlink, so retry after interruption is idempotent.
// It requires an exclusive store: callers must stop active service operations.
func (s *Store) PruneCommitted(ctx context.Context, id string) error {
	if !s.exclusive || s.lock == nil {
		return errors.New("spool pruning requires exclusive store ownership")
	}
	if !validID(id) {
		return errors.New("invalid operation ID")
	}
	records, err := s.Records()
	if err != nil {
		return err
	}
	for _, r := range records {
		if r.ID != id {
			continue
		}
		if r.State != "Committed" {
			return errors.New("only committed spool data can be released")
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if r.Kind == "copy" || r.Kind == "purge" || r.Streaming() || (r.Deletion() && r.SpoolReleased) {
			// A metadata-only intent has no local payload to remove.
			return nil
		}
		if !r.SpoolReleased {
			// Corrupt or unexpectedly missing content needs diagnosis, not cleanup.
			f, err := s.Data(&r)
			if err != nil {
				return err
			}
			if err = f.Close(); err != nil {
				return err
			}
			r.SpoolReleased = true
			if err = s.Save(&r); err != nil {
				return err
			}
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		spool, err := spoolFor(&r)
		if err != nil {
			return err
		}
		return spool.Release(s, &r)
	}
	return errors.New("operation ID not found")
}
