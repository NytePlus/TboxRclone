package sjtu

import (
	"context"
	"sync"
)

type directoryEnsureKey struct {
	scope, path string
	full        bool
}
type directoryEnsure struct {
	done chan struct{}
	err  error
}

var directoryEnsures = struct {
	sync.Mutex
	active map[directoryEnsureKey]*directoryEnsure
}{active: make(map[directoryEnsureKey]*directoryEnsure)}

// Sibling uploads can need the same missing ancestor. Join only that identical
// idempotent ensure, never another kind of write or a failed/unknown mutation.
// The owner keeps the usual path lease; deletes and moves still fail fast.
func (f *Fs) mkdirComponent(ctx context.Context, current string) error {
	return f.ensureDirectory(ctx, current, false, f.mkdirComponentOnce)
}

// Join the fast existence probe as well. Otherwise its shared lease can
// prevent another sibling from upgrading to create the very same directory.
// Use separate keys for nested component checks to avoid joining ourselves.
func (f *Fs) mkdirCloudPath(ctx context.Context, p string) error {
	return f.ensureDirectory(ctx, p, true, f.mkdirCloudPathOnce)
}

func (f *Fs) ensureDirectory(ctx context.Context, current string, full bool, ensure func(context.Context, string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	key := directoryEnsureKey{f.Client.Endpoint + "/" + f.Client.Library + "/" + f.Client.Space, current, full}
	directoryEnsures.Lock()
	if active, ok := directoryEnsures.active[key]; ok {
		directoryEnsures.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-active.done:
			return active.err
		}
	}
	active := &directoryEnsure{done: make(chan struct{})}
	directoryEnsures.active[key] = active
	directoryEnsures.Unlock()
	err := ensure(ctx, current)
	directoryEnsures.Lock()
	active.err = err
	delete(directoryEnsures.active, key)
	close(active.done)
	directoryEnsures.Unlock()
	return err
}
