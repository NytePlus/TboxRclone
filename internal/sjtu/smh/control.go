package smh

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
	"github.com/rclone/rclone/lib/pacer"
	"github.com/rclone/rclone/lib/rest"
)

// One pacer per SMH client throttles control requests across concurrent files.
type controlPacer struct {
	*pacer.Pacer
	waiter chan struct{}
}

// CallNoRetry changes the spacing, never the number of submissions. Using the
// library directly avoids turning a failed mutation into a retryable fs error.
func newControlPacer() *controlPacer {
	p := pacer.New(pacer.CalculatorOption(pacer.NewDefault(
		pacer.MinSleep(time.Millisecond), pacer.MaxSleep(200*time.Millisecond),
		pacer.AttackConstant(0), pacer.DecayConstant(1),
	)))
	return &controlPacer{Pacer: p, waiter: make(chan struct{}, 1)}
}

// rclone's token wait has no context parameter. Keep at most one request
// inside that wait so a cancellation does not queue behind every transfer.
// Release this slot before any HTTP work, preserving network concurrency.
func (p *controlPacer) call(ctx context.Context, fn pacer.Paced) error {
	select {
	case p.waiter <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	return p.CallNoRetry(func() (bool, error) {
		<-p.waiter
		return fn()
	})
}

type response struct {
	status int
	body   []byte
}

func readOnly(method string) bool { return method == http.MethodGet || method == http.MethodHead }

// exchange owns the only retry budget for read-only control calls. Multipart
// recovery and read-side verification have separate, operation-specific rules.
func (c *Client) exchange(ctx context.Context, method, kind, p string, q url.Values, in any) (response, error) {
	retries, delay := c.ReadRetries, c.ReadRetryDelay
	if retries == 0 && delay == 0 {
		retries, delay = defaults.ReadRetries, defaults.ReadRetryDelay
	}
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return response{}, err
		}
		var result response
		call := func() (bool, error) {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			var err error
			result, err = c.exchangeOnce(ctx, method, kind, p, q, in)
			return IsStatus(err, http.StatusTooManyRequests) || IsStatus(err, http.StatusServiceUnavailable), err
		}
		var err error
		if c.pacer != nil {
			err = c.pacer.call(ctx, call)
		} else {
			_, err = call()
		}
		if !readOnly(method) || !errors.Is(err, ErrTransport) || attempt >= retries || ctx.Err() != nil {
			return result, err
		}
		timer := time.NewTimer(time.Duration(attempt+1) * delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return response{}, ctx.Err()
		case <-timer.C:
		}
	}
}

func (c *Client) exchangeOnce(ctx context.Context, method, kind, p string, q url.Values, in any) (response, error) {
	opts, err := c.controlOptions(ctx, kind, p, q)
	if err != nil {
		return response{}, err
	}
	opts.Method = method
	opts.ContentType = "application/json"
	opts.NoRedirect, opts.IgnoreStatus = true, true
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return response{}, err
		}
		opts.Body = bytes.NewReader(b)
	}
	// rest.CallJSON would decode the body before we could enforce the SMH
	// byte ceiling, task envelope and sanitized error contract.
	api := rest.NewClient(c.HTTP).SetSigner(func(req *http.Request) error {
		req.GetBody = nil
		return nil
	})
	mutation := !readOnly(method)
	uncertain := func(err error) (response, error) {
		if mutation {
			return response{}, errors.Join(ErrUnknown, err)
		}
		return response{}, err
	}
	resp, err := api.Call(ctx, opts)
	if err != nil {
		return uncertain(safeTransportError(ctx, err))
	}
	defer resp.Body.Close()
	if (resp.StatusCode == 401 || resp.StatusCode == 403) && c.invalidateToken != nil {
		c.invalidateToken(opts.Parameters.Get("access_token"))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		e := &Error{Status: resp.StatusCode, Code: readErrorCode(resp.Body)}
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout {
			return uncertain(e)
		}
		return response{}, e
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, defaults.MaxJSONResponseBytes+1))
	if err != nil {
		return uncertain(safeTransportError(ctx, err))
	}
	if int64(len(b)) > defaults.MaxJSONResponseBytes || resp.StatusCode == http.StatusMultiStatus {
		return uncertain(ErrProtocol)
	}
	return response{resp.StatusCode, b}, nil
}

// Only methods with explicit task reconciliation may interpret taskId or 202.
func (c *Client) JSON(ctx context.Context, method, kind, p string, q url.Values, in, out any) error {
	r, err := c.exchange(ctx, method, kind, p, q, in)
	if err != nil {
		return err
	}
	if r.status == http.StatusAccepted {
		return errors.Join(ErrUnknown, errors.New("asynchronous task requires reconciliation"))
	}
	if len(r.body) == 0 && out == nil {
		return nil
	}
	task, err := decodeEnvelope(r.body, out)
	if err != nil {
		return unknownProtocol(!readOnly(method))
	}
	if task != "" {
		return errors.Join(ErrUnknown, errors.New("asynchronous task not complete"))
	}
	return nil
}

func decodeEnvelope(b []byte, out any) (Identifier, error) {
	var envelope struct {
		Code   json.RawMessage `json:"code"`
		Task   *Identifier     `json:"taskId"`
		Status json.RawMessage `json:"status"`
	}
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' || json.Unmarshal(b, &envelope) != nil {
		return "", ErrProtocol
	}
	for _, v := range []json.RawMessage{envelope.Code, envelope.Status} {
		if len(v) > 0 && string(v) != "0" && string(v) != "\"0\"" && string(v) != "null" {
			return "", ErrProtocol
		}
	}
	if envelope.Task != nil {
		return *envelope.Task, nil
	}
	if out != nil && json.Unmarshal(b, out) != nil {
		return "", ErrProtocol
	}
	return "", nil
}
