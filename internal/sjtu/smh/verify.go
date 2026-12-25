package smh

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
)

// ContentSHA256 reads every byte of one remote version. Workers can finish
// out of order, but only the caller feeds the digest, in file order.
func (c *Client) ContentSHA256(ctx context.Context, p string, item Item) (string, error) {
	size := int64(item.Size)
	if size < 0 {
		return "", ErrProtocol
	}
	chunk := c.chunkSize()
	h := sha256.New()
	if size <= chunk {
		if err := c.copyContent(ctx, p, item, 0, -1, h); err != nil {
			return "", err
		}
	} else if err := c.verifyRanges(ctx, p, item, chunk, h); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (c *Client) verifyRanges(parent context.Context, p string, item Item, chunk int64, dst io.Writer) error {
	ctx, cancel := context.WithCancelCause(parent)
	var wg sync.WaitGroup
	defer func() { cancel(nil); wg.Wait() }()
	count := 1 + (int64(item.Size)-1)/chunk
	workers := c.VerifyWorkers
	if workers <= 0 {
		workers = defaults.VerifyWorkers
	}
	// Separate request concurrency from the reorder window. Workers can
	// refill ahead of a delayed range, but only the hash consumer frees slots.
	workers = min(workers, defaults.MaxVerifyWorkers)
	window := min(int64(2*workers), defaults.MaxVerifyBufferBytes/chunk, count)
	type slot struct {
		ready chan struct{}
		data  *bytes.Buffer
	}
	slots := make([]slot, window)
	jobs := make(chan int64, window)
	for i := range slots {
		slots[i] = slot{make(chan struct{}, 1), bytes.NewBuffer(make([]byte, 0, chunk+bytes.MinRead))}
		jobs <- int64(i)
	}
	for range min(workers, len(slots)) {
		wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case index := <-jobs:
					if ctx.Err() != nil {
						return
					}
					s := &slots[index%window]
					start := index * chunk
					length := min(chunk, int64(item.Size)-start)
					if err := c.fetchRange(ctx, p, item, start, length, s.data); err != nil {
						cancel(err)
						return
					}
					s.ready <- struct{}{}
				}
			}
		})
	}
	for i := int64(0); i < count; i++ {
		s := &slots[i%window]
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-s.ready:
		}
		if err := context.Cause(ctx); err != nil {
			return err
		}
		if _, err := s.data.WriteTo(dst); err != nil {
			return err
		}
		if i+window < count {
			jobs <- i + window
		}
	}
	return nil
}

// Only unconsumed range buffers may be retried. Never retry a mismatched
// validator, invalid Content-Range, or a failed hash comparison.
func (c *Client) fetchRange(ctx context.Context, p string, item Item, start, length int64, buf *bytes.Buffer) error {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		buf.Reset()
		err := c.copyContent(ctx, p, item, start, length, buf)
		if err == nil || attempt >= c.ReadRetries {
			return err
		}
		var ne net.Error
		if !errors.Is(err, ErrTransport) && !errors.Is(err, io.ErrUnexpectedEOF) && !(errors.As(err, &ne) && ne.Timeout()) {
			return err
		}
		timer := time.NewTimer(time.Duration(attempt+1) * c.ReadRetryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (c *Client) copyContent(ctx context.Context, p string, item Item, start, length int64, dst io.Writer) error {
	body, err := c.openContent(ctx, p, item, start, length)
	if err != nil {
		return err
	}
	n, err := io.Copy(dst, body)
	closeErr := body.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if length < 0 {
		length = int64(item.Size)
	}
	if n != length {
		return io.ErrUnexpectedEOF
	}
	return nil
}
