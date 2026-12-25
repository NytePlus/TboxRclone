package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"sync"
)

// streamInput hashes bytes in source order and latches the terminal error.
// io.CopyN may suppress an error delivered with the last byte of a chunk.
// Let the generic uploader join its workers on EOF, then check the latched
// error before permitting any confirm request.
type streamInput struct {
	mu   sync.Mutex
	ctx  context.Context
	in   io.Reader
	left int64
	hash hash.Hash
	err  error
	done bool
}

func newStreamInput(ctx context.Context, in io.Reader, size int64) *streamInput {
	return &streamInput{ctx: ctx, in: in, left: size, hash: sha256.New()}
}

// Readers may transiently return (0, nil). As in bufio, do not spin forever
// if a broken source never makes progress.
func (s *streamInput) readNonEmpty(p []byte) (int, error) {
	for range 100 {
		if err := s.ctx.Err(); err != nil {
			return 0, err
		}
		if n, err := s.in.Read(p); n != 0 || err != nil {
			return n, err
		}
	}
	return 0, io.ErrNoProgress
}

func (s *streamInput) Read(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	p = p[:min(int64(len(p)), s.left+1)]
	n, err := s.readNonEmpty(p)
	if n < 0 || n > len(p) {
		s.done, s.err = true, errors.New("invalid upload read count")
		return 0, io.EOF
	}
	if int64(n) > s.left {
		n = int(s.left)
		err = errors.New("upload source exceeds its declared length")
	}
	s.left -= int64(n)
	_, _ = s.hash.Write(p[:n])
	if err != nil {
		s.done = true
		if err != io.EOF {
			s.err = err
		} else if s.left != 0 {
			s.err = io.ErrUnexpectedEOF
		}
		return n, io.EOF
	}
	return n, nil
}

// finish also proves EOF for a transport that stopped at Content-Length.
// No transport may touch the caller's reader after this operation returns.
func (s *streamInput) finish(transferErr error) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() { s.done = true }()
	if err := errors.Join(s.err, transferErr, s.ctx.Err()); err != nil {
		return "", err
	}
	if s.left != 0 {
		return "", io.ErrUnexpectedEOF
	}
	if !s.done {
		var extra [1]byte
		n, err := s.readNonEmpty(extra[:])
		if n != 0 || err != io.EOF {
			return "", errors.Join(err, errors.New("upload source did not end at its declared length"))
		}
	}
	return hex.EncodeToString(s.hash.Sum(nil)), nil
}
