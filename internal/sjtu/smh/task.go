package smh

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
)

// Result contains only the fields needed to check a mutation receipt.
type Result struct {
	NoContent  bool       `json:"-"`
	Path       []string   `json:"path"`
	RecycledID Identifier `json:"recycledItemId"`
}

// mutate sends a single native write. Only task status GETs may follow it.
func (c *Client) mutate(ctx context.Context, method, kind, p string, q url.Values, in any) (Result, error) {
	return c.mutateTracked(ctx, method, kind, p, q, in, nil)
}

// Record an accepted task before the first poll. A failed checkpoint
// must never lead to a second submission.
func (c *Client) mutateTracked(ctx context.Context, method, kind, p string, q url.Values, in any, accepted func(Identifier) error) (Result, error) {
	r, err := c.exchange(ctx, method, kind, p, q, in)
	if err != nil {
		return Result{}, err
	}
	if r.status == http.StatusNoContent && len(r.body) == 0 {
		return Result{NoContent: true}, nil
	}
	created := r.status == http.StatusCreated && method == http.MethodPut && kind == "directory"
	if created && len(r.body) == 0 {
		return Result{}, nil
	}
	var result Result
	id, err := decodeEnvelope(r.body, &result)
	if err != nil || (!created && r.status != http.StatusOK && r.status != http.StatusAccepted) ||
		(r.status == http.StatusAccepted && id == "") || (id != "" && !validTaskID(id)) {
		return Result{}, errors.Join(ErrUnknown, ErrProtocol)
	}
	if id == "" {
		return result, nil
	}
	if accepted != nil {
		if err := accepted(id); err != nil {
			return Result{}, errors.Join(ErrUnknown, err)
		}
	}
	result, err = c.WaitTask(ctx, id)
	if err != nil && !errors.Is(err, ErrTaskFailed) {
		return Result{}, errors.Join(ErrUnknown, err)
	}
	return result, err
}

// Do not allow an identifier to select a second task or path segment.
func validTaskID(id Identifier) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for _, ch := range id {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_') {
			return false
		}
	}
	return true
}

var ErrTaskFailed = errors.New("SMH asynchronous task failed")

// task queries exactly one task. The status code belongs to the task, not the
// HTTP response. SMH returns an array even when only one ID is requested.
func (c *Client) task(ctx context.Context, id Identifier) (Result, bool, error) {
	if !validTaskID(id) {
		return Result{}, false, ErrProtocol
	}
	r, err := c.exchange(ctx, http.MethodGet, "task", string(id), nil, nil)
	if err != nil {
		return Result{}, false, err
	}
	var tasks []struct {
		ID     Identifier      `json:"taskId"`
		Status int             `json:"status"`
		Result json.RawMessage `json:"result"`
	}
	if r.status != http.StatusOK || json.Unmarshal(r.body, &tasks) != nil || len(tasks) != 1 || tasks[0].ID != id {
		return Result{}, false, ErrProtocol
	}
	switch tasks[0].Status {
	case http.StatusAccepted:
		return Result{}, true, nil
	case http.StatusNoContent:
		// Reject contradictory business errors and nested task IDs even
		// if the task claims completion without a receipt.
		if raw := tasks[0].Result; len(raw) > 0 && string(raw) != "null" {
			if nested, err := decodeEnvelope(raw, nil); err != nil || nested != "" {
				return Result{}, false, ErrProtocol
			}
		}
		return Result{NoContent: true}, false, nil
	case http.StatusOK:
		var result Result
		if nested, err := decodeEnvelope(tasks[0].Result, &result); err != nil || nested != "" {
			return Result{}, false, ErrProtocol
		}
		return result, false, nil
	case http.StatusInternalServerError:
		return Result{}, false, ErrTaskFailed
	default:
		return Result{}, false, ErrProtocol
	}
}

// WaitTask performs only bounded, cancelable GETs.
func (c *Client) WaitTask(ctx context.Context, id Identifier) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, defaults.TaskWaitTimeout)
	defer cancel()
	for delay := 100 * time.Millisecond; ; delay = min(2*time.Second, delay*2) {
		result, pending, err := c.task(ctx, id)
		if !pending || err != nil {
			return result, err
		}
		select {
		case <-ctx.Done():
			return Result{}, ctx.Err()
		case <-time.After(delay):
		}
	}
}
