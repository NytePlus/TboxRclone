package recovery

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
)

// Legacy copy and purge records can still be checked with read-only requests.
func acceptReceipt(s *journal.Store, r *journal.Record, result smh.Result) error {
	switch r.Kind {
	case "copy":
		// An auto-renamed copy, deleted parent or a missing path cannot
		// establish that the requested destination was published.
		if !slices.Equal(result.Path, strings.Split(r.Path, "/")) {
			return errors.Join(smh.ErrUnknown, errors.New("copy returned no exact destination receipt"))
		}
	case "purge":
		if result.RecycledID == "" {
			return errors.Join(smh.ErrUnknown, errors.New("recursive deletion did not return a recycle ID"))
		}
		r.RecycledID = string(result.RecycledID)
	default:
		return errors.New("unsupported remote receipt")
	}
	r.State = "RemoteAccepted"
	return s.Save(r)
}

// reconcileRemote never resubmits or falls back to another operation. An
// unrelated file appearing during a pending task cannot satisfy that task.
func reconcileRemote(ctx context.Context, s *journal.Store, c *smh.Client, r *journal.Record) error {
	if r.State == "Committed" {
		return nil
	}
	if r.Scope != c.Scope() || !cloudpath.Descendant(r.WriteRoot, r.Path) {
		return errors.New("remote intent does not match the space or write root")
	}
	if r.Kind == "copy" && (!cloudpath.Descendant(r.WriteRoot, r.SourcePath) || cloudpath.Key(r.SourcePath) == cloudpath.Key(r.Path) || r.OldETag == "" || r.Size < 0) {
		return errors.New("invalid remote journal identity")
	}
	if r.State == "RemoteTask" {
		result, err := c.WaitTask(ctx, smh.Identifier(r.TaskID))
		if err != nil {
			return errors.Join(smh.ErrUnknown, err)
		}
		if err := acceptReceipt(s, r, result); err != nil {
			return err
		}
	}
	if r.State != "RemoteAccepted" {
		return errors.Join(smh.ErrUnknown, errors.New("no confirmed receipt; retaining remote intent without replay"))
	}
	var err error
	switch r.Kind {
	case "copy":
		_, err = CopyInfo(ctx, c, r.Path, r.OldETag, r.SourceCRC64, r.Size)
	case "purge":
		err = verifyPurge(ctx, c, r)
	default:
		return errors.New("unsupported remote verification")
	}
	if err != nil {
		return errors.Join(smh.ErrUnknown, err)
	}
	r.State = "Committed"
	if err = s.Save(r); err != nil {
		r.State = "RemoteAccepted"
		return err
	}
	return nil
}

func verifyPurge(ctx context.Context, c *smh.Client, r *journal.Record) error {
	if err := c.VerifyRecycledDirectory(ctx, r.Path, r.RecycledID); err != nil {
		return err
	}
	_, err := c.Info(ctx, r.Path)
	if smh.IsStatus(err, 404) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("purge target still exists or was recreated; refusing replay")
}

// CopyInfo checks destination metadata without transferring file contents.
func CopyInfo(ctx context.Context, c *smh.Client, target, etag, crc64 string, size int64) (smh.Item, error) {
	i, err := c.Info(ctx, target)
	if err != nil {
		return smh.Item{}, err
	}
	if !i.IsFile() || int64(i.Size) != size ||
		i.ETag == "" || strings.HasPrefix(i.ETag, "W/") || !slices.Equal(i.Path, strings.Split(target, "/")) {
		return smh.Item{}, errors.New("copy destination metadata does not match")
	}
	// Prefer the service checksum. ETags are opaque validators, not hashes.
	// Where no checksum exists, require a matching validator in addition to
	// the exact success receipt, type, path and length.
	if crc64 != "" {
		if string(i.CRC64) != crc64 {
			return smh.Item{}, errors.New("copy destination checksum does not match")
		}
	} else if i.ETag != etag {
		return smh.Item{}, errors.New("copy destination validator does not match")
	}
	return i, nil
}
