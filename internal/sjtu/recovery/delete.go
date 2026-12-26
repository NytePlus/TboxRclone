package recovery

import (
	"context"
	"errors"

	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
)

// reconcileDelete never replays a DELETE, even if the original object remains.
// Under the exclusive-writer contract a confirmed absence releases the path.
// A lost response may leave the recycle ID unknown; absence alone does not prove
// recycle retention, and callers must not report that retention as verified.
func reconcileDelete(ctx context.Context, s *journal.Store, c *smh.Client, r *journal.Record) error {
	if !smh.PathWithinRoot(r.WriteRoot, r.Path) {
		return errors.New("delete recovery path is outside its configured remote root")
	}
	switch r.State {
	case "Committed", "Rejected":
		return nil
	}
	if r.State != "DeleteSent" && r.State != "DeleteUnknown" {
		return errors.New("delete has no submitted intent")
	}
	if r.TaskID != "" {
		result, err := c.WaitTask(ctx, smh.Identifier(r.TaskID))
		if err != nil && !errors.Is(err, smh.ErrTaskFailed) {
			return errors.Join(smh.ErrUnknown, err)
		}
		return FinishDelete(s, r, result, err)
	}
	_, err := c.Info(ctx, r.Path)
	if !smh.IsStatus(err, 404) {
		if err != nil {
			return err
		}
		return errors.New("delete target still exists or was recreated; refusing replay")
	}
	return finishDelete(s, r, "Committed", r.RecycledID, nil)
}

// FinishDelete records the outcome of the original submission or its task.
// A transport or protocol failure never releases the reservation.
func FinishDelete(s *journal.Store, r *journal.Record, result smh.Result, err error) error {
	if err == nil {
		err = result.CheckTrash()
	}
	state := "Committed"
	if errors.Is(err, smh.ErrUnknown) {
		state = "DeleteUnknown"
	} else if err != nil {
		state = "Rejected"
	}
	return finishDelete(s, r, state, string(result.RecycledID), err)
}

func finishDelete(s *journal.Store, r *journal.Record, state, receipt string, err error) error {
	next := *r
	next.State, next.RecycledID = state, receipt
	if saveErr := s.Save(&next); saveErr != nil {
		return errors.Join(smh.ErrUnknown, err, saveErr)
	}
	*r = next
	return err
}
