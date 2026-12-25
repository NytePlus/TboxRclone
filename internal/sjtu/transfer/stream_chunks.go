package transfer

import (
	"context"
	"errors"
	"io"
	"sync"

	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/lib/multipart"
)

// Keep this adapter private. Exposing OpenChunkWriter on the backend would
// let callers bypass the write boundary, path lease and upload policy.
type streamChunks struct {
	client              *smh.Client
	size, partSize      int64
	count, batch        int
	key, uploadID, path string

	mu      sync.Mutex
	batches map[int]*signatureBatch
}

type signatureBatch struct {
	upload smh.Upload
	left   int
}

type sizedSource struct {
	fs.ObjectInfo
	size int64
}

func (s sizedSource) Size() int64 { return s.size }

func uploadChunks(ctx context.Context, c *smh.Client, initial smh.Upload, src fs.ObjectInfo, size int64, in io.Reader) error {
	partSize := configuredPartSize(c)
	count := int(1 + (size-1)/partSize)
	batch := configuredBatchSize(c)
	w := &streamChunks{client: c, size: size, partSize: partSize, count: count, batch: batch,
		key: initial.Key, uploadID: initial.UploadID, path: initial.Path,
		batches: map[int]*signatureBatch{1: {initial, min(batch, count)}}}
	_, err := multipart.UploadMultipart(ctx, sizedSource{src, size}, in, multipart.UploadMultipartOptions{Open: w})
	return err
}

func (w *streamChunks) OpenChunkWriter(context.Context, string, fs.ObjectInfo, ...fs.OpenOption) (fs.ChunkWriterInfo, fs.ChunkWriter, error) {
	concurrency := min(configuredWorkers(w.client), w.count, int(defaults.MaxStreamBufferBytes/w.partSize))
	return fs.ChunkWriterInfo{ChunkSize: w.partSize, Concurrency: concurrency, LeavePartsOnError: true}, w, nil
}

// rclone may deliver chunks out of order. Renew each bounded range once,
// and discard its credentials as soon as all writers have claimed them.
func (w *streamChunks) signature(ctx context.Context, n int) (smh.Upload, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	first := (n-1)/w.batch*w.batch + 1
	b := w.batches[first]
	if b == nil {
		last := min(first+w.batch-1, w.count)
		u, err := w.client.Renew(ctx, w.key, first, last)
		if err != nil {
			return smh.Upload{}, err
		}
		if u.Key != w.key || u.UploadID != w.uploadID || u.Path != w.path {
			return smh.Upload{}, errors.New("renewal changed stream identity")
		}
		b = &signatureBatch{u, last - first + 1}
		w.batches[first] = b
	}
	b.left--
	if b.left == 0 {
		delete(w.batches, first)
	}
	return b.upload, nil
}

func (w *streamChunks) WriteChunk(ctx context.Context, index int, in io.ReadSeeker) (int64, error) {
	if index < 0 || index >= w.count {
		return 0, smh.ErrProtocol
	}
	size, err := in.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, err
	}
	if size != min(w.partSize, w.size-int64(index)*w.partSize) {
		return 0, io.ErrUnexpectedEOF
	}
	if _, err = in.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	u, err := w.signature(ctx, index+1)
	if err != nil {
		return 0, err
	}
	if _, err = w.client.PutPart(ctx, u, index+1, in, size); err != nil {
		return 0, err
	}
	return size, nil
}

// Only Stream may publish or cancel the session, after the pool has drained
// and the original reader's exact length and terminal error have been checked.
func (*streamChunks) Close(context.Context) error { return nil }
func (*streamChunks) Abort(context.Context) error { return nil }
