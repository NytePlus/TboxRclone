package sjtu

import (
	"context"
	"sync"
)

type directoryEnsureKey struct {
	scope, state, path string
	component          bool
}
type directoryEnsure struct {
	done chan struct{}
	err  error
}

var directoryEnsures = struct {
	sync.Mutex
	active map[directoryEnsureKey]*directoryEnsure
}{active: make(map[directoryEnsureKey]*directoryEnsure)}

// Join before the full-path read lease. Otherwise one sibling can still
// hold that lease while another upgrades a missing component to a writer.
// Full-path and component work use different keys to avoid joining ourselves.
func (f *Fs) mkdirCloudPath(ctx context.Context, p string) error {
	return f.ensureDirectory(ctx, p, false, f.mkdirCloudPathOnce)
}

func (f *Fs) mkdirComponent(ctx context.Context, p string) error {
	return f.ensureDirectory(ctx, p, true, f.mkdirComponentOnce)
}

// Sibling uploads can need the same missing ancestor. Join only that identical
// idempotent ensure, never another kind of write or a failed/unknown mutation.
// The owner keeps the usual path lease; deletes and moves still fail fast.
func (f *Fs) ensureDirectory(ctx context.Context, current string, component bool, run func(context.Context, string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	key := directoryEnsureKey{f.Client.Endpoint + "/" + f.Client.Library + "/" + f.Client.Space, f.Opt.StateDir, current, component}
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
	err := run(ctx, current)
	directoryEnsures.Lock()
	active.err = err
	delete(directoryEnsures.active, key)
	close(active.done)
	directoryEnsures.Unlock()
	return err
}
