package smh

import (
	"context"
	"io"
	"sync"

	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
)

func (c *Client) chunkSize() int64 {
	if c.ReadChunkSize <= 0 {
		return defaults.ReadChunkSize
	}
	return min(c.ReadChunkSize, defaults.MaxReadChunkSize)
}

// Open streams the requested interval, using a fresh HTTP deadline for each
// bounded range. The caller's context and the object's ETag span all ranges.
func (c *Client) Open(ctx context.Context, p string, item Item, start, length int64) (io.ReadCloser, error) {
	if start < 0 || length < -1 || item.Size < 0 {
		return nil, ErrProtocol
	}
	remaining := int64(item.Size) - start
	if length >= 0 {
		remaining = min(remaining, length)
	}
	chunk := c.chunkSize()
	if remaining <= chunk {
		return c.openContent(ctx, p, item, start, length)
	}
	ctx, cancel := context.WithCancel(ctx)
	first, err := c.openContent(ctx, p, item, start, chunk)
	if err != nil {
		cancel()
		return nil, err
	}
	return &rangeStream{body: first, next: start + chunk, end: start + remaining, cancel: cancel,
		open: func(offset, size int64) (io.ReadCloser, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return c.openContent(ctx, p, item, offset, size)
		}, chunk: chunk}, nil
}

// A short-lived reader may be closed after a seek. Start each subsequent
// request only when the consumer needs the next byte.
type rangeStream struct {
	mu               sync.Mutex
	cancel           context.CancelFunc
	open             func(int64, int64) (io.ReadCloser, error)
	body             io.ReadCloser
	next, end, chunk int64
	terminal         error
}

func (r *rangeStream) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(p) == 0 {
		return 0, nil
	}
	for r.terminal == nil {
		if r.body == nil {
			length := min(r.chunk, r.end-r.next)
			r.body, r.terminal = r.open(r.next, length)
			if r.terminal != nil {
				break
			}
			r.next += length
		}
		n, err := r.body.Read(p)
		if err == nil {
			return n, nil
		}
		closeErr := r.body.Close()
		r.body = nil
		switch {
		case err != io.EOF:
			r.terminal = err
		case closeErr != nil:
			r.terminal = closeErr
		case r.next == r.end:
			r.terminal = io.EOF
		}
		if n != 0 {
			return n, r.terminal
		}
	}
	return 0, r.terminal
}

func (r *rangeStream) Close() error {
	r.cancel()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.terminal = io.ErrClosedPipe
	if r.body == nil {
		return nil
	}
	err := r.body.Close()
	r.body = nil
	return err
}
