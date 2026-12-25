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

// FinishRemote records the result of the single mutation before issuing any
// reads. On a lost response the durable intent continues to reserve the paths.
func FinishRemote(ctx context.Context, s *journal.Store, c *smh.Client, r *journal.Record, sub smh.Submission, submitErr error) (smh.Item, error) {
	if r.State != "RemoteSent" {
		return smh.Item{}, errors.New("missing remote submission intent")
	}
	switch {
	case submitErr != nil:
		r.State = "Rejected"
		if errors.Is(submitErr, smh.ErrUnknown) {
			r.State = "RemoteUnknown"
		}
		return smh.Item{}, errors.Join(submitErr, s.Save(r))
	case sub.TaskID != "":
		r.State, r.TaskID = "RemoteTask", string(sub.TaskID)
		if err := s.Save(r); err != nil {
			return smh.Item{}, err
		}
	default:
		if err := acceptReceipt(s, r, sub.Result); err != nil {
			if errors.Is(err, smh.ErrUnknown) {
				r.State = "RemoteUnknown"
				err = errors.Join(err, s.Save(r))
			}
			return smh.Item{}, err
		}
	}
	return reconcileRemote(ctx, s, c, r)
}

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
func reconcileRemote(ctx context.Context, s *journal.Store, c *smh.Client, r *journal.Record) (smh.Item, error) {
	if r.State == "Committed" {
		return smh.Item{}, nil
	}
	if r.Scope != c.Endpoint+"/"+c.Library+"/"+c.Space || !cloudpath.Descendant(r.WriteRoot, r.Path) {
		return smh.Item{}, errors.New("remote intent does not match the space or write root")
	}
	if r.Kind == "copy" && (!cloudpath.Descendant(r.WriteRoot, r.SourcePath) || cloudpath.Key(r.SourcePath) == cloudpath.Key(r.Path) || r.OldETag == "" || r.Size < 0) {
		return smh.Item{}, errors.New("invalid remote journal identity")
	}
	if r.State == "RemoteTask" {
		result, err := c.WaitTask(ctx, smh.Identifier(r.TaskID))
		if err != nil {
			return smh.Item{}, errors.Join(smh.ErrUnknown, err)
		}
		if err := acceptReceipt(s, r, result); err != nil {
			return smh.Item{}, err
		}
	}
	if r.State != "RemoteAccepted" {
		return smh.Item{}, errors.Join(smh.ErrUnknown, errors.New("no confirmed receipt; retaining remote intent without replay"))
	}
	var item smh.Item
	var err error
	switch r.Kind {
	case "copy":
		item, err = verifyCopy(ctx, c, r)
	case "purge":
		err = verifyPurge(ctx, c, r)
	default:
		return smh.Item{}, errors.New("unsupported remote verification")
	}
	if err != nil {
		return smh.Item{}, errors.Join(smh.ErrUnknown, err)
	}
	r.State = "Committed"
	if err = s.Save(r); err != nil {
		r.State = "RemoteAccepted"
		return smh.Item{}, err
	}
	return item, nil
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

func verifyCopy(ctx context.Context, c *smh.Client, r *journal.Record) (smh.Item, error) {
	i, err := c.Info(ctx, r.Path)
	if err != nil {
		return smh.Item{}, err
	}
	if !i.IsFile() || int64(i.Size) != r.Size ||
		i.ETag == "" || strings.HasPrefix(i.ETag, "W/") || !slices.Equal(i.Path, strings.Split(r.Path, "/")) {
		return smh.Item{}, errors.New("copy destination metadata does not match")
	}
	// Prefer the service checksum. ETags are opaque validators, not hashes.
	// Where no checksum exists, require a matching validator in addition to
	// the exact success receipt, type, path and length.
	if r.SourceCRC64 != "" {
		if string(i.CRC64) != r.SourceCRC64 {
			return smh.Item{}, errors.New("copy destination checksum does not match")
		}
	} else if i.ETag != r.OldETag {
		return smh.Item{}, errors.New("copy destination validator does not match")
	}
	return i, nil
}
