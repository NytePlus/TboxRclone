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

// Submission represents either a synchronous result or a task that must be
// recorded before polling. A task ID by itself is never evidence of success.
type Submission struct {
	TaskID Identifier
	Result
}

// Result contains only the fields needed to check a mutation receipt.
type Result struct {
	Path       []string   `json:"path"`
	RecycledID Identifier `json:"recycledItemId"`
}

// CopyFile makes exactly one copy request within the current library and space.
// The caller creates missing ancestors. Never rely on SMH's default auto-rename.
func (c *Client) CopyFile(ctx context.Context, source, target string, overwrite bool) (Submission, error) {
	if source == "" || target == "" || source == target || ValidatePath(source) != nil || ValidatePath(target) != nil {
		return Submission{}, ErrProtocol
	}
	strategy := "ask"
	if overwrite {
		strategy = "overwrite"
	}
	return c.submit(ctx, http.MethodPut, "file", target,
		url.Values{"conflict_resolution_strategy": {strategy}}, map[string]string{"copyFrom": source})
}

func (c *Client) submit(ctx context.Context, method, kind, p string, q url.Values, in any) (Submission, error) {
	r, err := c.exchange(ctx, method, kind, p, q, in)
	if err != nil {
		return Submission{}, err
	}
	var sub Submission
	id, err := decodeEnvelope(r.body, &sub.Result)
	if err != nil || (r.status != http.StatusOK && r.status != http.StatusAccepted) ||
		(r.status == http.StatusAccepted && id == "") || id != "" && !validTaskID(id) {
		return Submission{}, errors.Join(ErrUnknown, ErrProtocol)
	}
	sub.TaskID = id
	return sub, nil
}

// Do not allow a stored identifier to select a second task or path segment.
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
	case http.StatusOK:
		var result Result
		if nested, err := decodeEnvelope(tasks[0].Result, &result); err != nil || nested != "" {
			return Result{}, false, ErrProtocol
		}
		return result, false, nil
	case http.StatusNoContent:
		// No receipt. The operation-specific verifier still has to decide
		// whether a missing result is acceptable.
		return Result{}, false, nil
	case http.StatusInternalServerError:
		return Result{}, false, ErrTaskFailed
	default:
		return Result{}, false, ErrProtocol
	}
}

// WaitTask performs only bounded, cancelable GETs. An interrupted wait can be
// continued by the recovery tool using the ID in the durable operation record.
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
