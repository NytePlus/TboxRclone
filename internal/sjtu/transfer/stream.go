package transfer

import (
	"context"
	"errors"
	"io"

	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/recovery"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
)

func boundStream(c *smh.Client, r *journal.Record) error {
	if !r.Streaming() || !r.SpoolReleased || r.Size <= 0 || r.Overwrite || r.Scope != c.Endpoint+"/"+c.Library+"/"+c.Space ||
		!cloudpath.Descendant(r.WriteRoot, r.Path) || r.SourcePath != "" {
		return errors.New("invalid create-only stream identity")
	}
	return nil
}

// Stream sends new, known-length files without a durable copy. The caller
// retains its source. A failed transfer may require a complete new input.
func Stream(ctx context.Context, s *journal.Store, c *smh.Client, r *journal.Record, src fs.ObjectInfo, in io.Reader) error {
	if err := boundStream(c, r); err != nil {
		return err
	}
	if r.State != "InitSent" || r.ConfirmKey != "" || r.UploadID != "" || r.SHA256 != "" {
		return errors.New("stream requires a fresh intent")
	}
	var u smh.Upload
	var err error
	if r.Kind == "simple" {
		u, err = c.Simple(ctx, r.Path, r.Size)
	} else {
		r.PartSize = configuredPartSize(c)
		if r.PartSize < defaults.MinMultipartPartSize || r.PartSize > defaults.MaxMultipartPartSize || 1+(r.Size-1)/r.PartSize > defaults.MaxMultipartParts {
			return errors.Join(smh.ErrProtocol, setState(s, r, "Rejected"))
		}
		parts := int(1 + (r.Size-1)/r.PartSize)
		u, err = c.Multipart(ctx, r.Path, r.Size, min(configuredBatchSize(c), parts))
	}
	if err != nil {
		if !errors.Is(err, smh.ErrUnknown) {
			return errors.Join(err, setState(s, r, "Rejected"))
		}
		return err
	}
	if u.Key == "" || u.Path == "" || smh.ValidatePath(u.Key) != nil || u.Key == r.Path || r.Kind == "multipart" && u.UploadID == "" {
		return errors.Join(smh.ErrUnknown, smh.ErrProtocol)
	}
	r.ConfirmKey, r.UploadID = u.Key, u.UploadID
	if err = setState(s, r, "Uploading"); err != nil {
		return err
	}

	reader := newStreamInput(ctx, in, r.Size)
	if r.Kind == "simple" {
		err = c.PutData(ctx, u, reader, r.Size)
	} else {
		err = uploadChunks(ctx, c, u, src, r.Size, reader)
	}
	r.SHA256, err = reader.finish(err)
	if err == nil {
		err = confirm(ctx, s, c, r, nil)
	}
	switch {
	case err == nil:
		return nil
	case r.State == "Uploading":
		// No confirmation was submitted. Only cancel this session, after
		// checking its identity. Never delete the destination path.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaults.StreamAbortTimeout)
		defer cancel()
		return errors.Join(err, Abort(cleanup, s, c, r))
	case r.State == "Unknown" && ctx.Err() == nil && errors.Is(err, smh.ErrUnknown):
		// A lost acknowledgment can be resolved by an independent GET of
		// the original session and a version-bound full SHA-256 readback.
		if check := recovery.Reconcile(ctx, s, c, r); check != nil {
			return errors.Join(err, check)
		}
		return nil
	default:
		return err
	}
}
