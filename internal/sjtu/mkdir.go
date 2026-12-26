package sjtu

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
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
func (f *Drive) mkdirCloudPath(ctx context.Context, p string) error {
	return f.ensureDirectory(ctx, p, false, f.mkdirCloudPathOnce)
}

func (f *Drive) mkdirComponent(ctx context.Context, p string) error {
	return f.ensureDirectory(ctx, p, true, f.mkdirComponentOnce)
}

// Sibling uploads can need the same missing ancestor. Join only that identical
// idempotent ensure, never another kind of write or a failed/unknown mutation.
// The owner keeps the usual path lease; deletes and moves still fail fast.
func (f *Drive) ensureDirectory(ctx context.Context, current string, component bool, run func(context.Context, string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	key := directoryEnsureKey{f.Client.Scope(), f.StateDir, current, component}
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

func (f *Drive) Mkdir(ctx context.Context, p string) error {
	if err := f.WriteAllowed(p); err != nil {
		return err
	}
	return f.mkdirCloudPath(ctx, p)
}

// mkdirCloudPathOnce accepts an already encoded cloud path.
func (f *Drive) mkdirCloudPathOnce(ctx context.Context, p string) error {
	if p == "" || p == "." {
		return nil
	}
	parts := strings.Split(p, "/")
	// A live lookup of the full directory proves its ancestors already exist.
	// Keep local reservations for every ancestor, but avoid a network round trip
	// per level on every small Finder/AppleDouble write. Missing paths still use
	// the component-by-component creation and conflict handling below.
	claims := make([]AccessRequest, len(parts))
	for n := range parts {
		claims[n] = AccessRequest{Path: strings.Join(parts[:n+1], "/")}
	}
	if release, err := f.AcquirePaths(claims...); err == nil {
		scope := f.Client.Scope()
		for _, claim := range claims {
			if err = journal.CheckPending(f.StateDir, scope, claim.Path); err != nil {
				release()
				return stopMutation(err)
			}
		}
		item, err := f.Client.Info(ctx, p)
		release()
		if err == nil {
			if item.Type != "dir" {
				return ErrIsFile
			}
			return nil
		}
		if !smh.IsStatus(err, 404) {
			return mapped(err, ErrDirNotFound)
		}
	}
	for n := 1; n <= len(parts); n++ {
		if err := f.mkdirComponent(ctx, strings.Join(parts[:n], "/")); err != nil {
			return err
		}
	}
	return nil
}

func (f *Drive) mkdirComponentOnce(ctx context.Context, current string) error {
	scope := f.Client.Scope()
	check := func() (bool, error) {
		if err := journal.CheckPending(f.StateDir, scope, current); err != nil {
			return false, stopMutation(err)
		}
		item, err := f.Client.Info(ctx, current)
		if err == nil {
			if item.Type != "dir" {
				return false, ErrIsFile
			}
			return true, nil
		}
		if !smh.IsStatus(err, 404) {
			return false, mapped(err, ErrDirNotFound)
		}
		return false, nil
	}
	// Existing directories need no exclusive ownership: sibling uploads may
	// independently ensure their shared ancestors without becoming conflicting.
	releaseRead, err := f.AcquireFile(current, false)
	if err != nil {
		return stopMutation(err)
	}
	exists, err := check()
	releaseRead()
	if err != nil || exists {
		return err
	}
	release, err := f.AcquireFile(current, true)
	if err != nil {
		return stopMutation(err)
	}
	defer release()
	// The path may have become reserved or been created since the first check.
	if exists, err := check(); err != nil || exists {
		return err
	}
	err = f.Client.CreateDirectory(ctx, current)
	if smh.IsStatus(err, 409) && !errors.Is(err, smh.ErrUnknown) {
		existing, checkErr := f.Client.Info(ctx, current)
		if checkErr == nil {
			if existing.Type == "dir" {
				return nil
			}
			return ErrIsFile
		}
		return stopMutation(errors.Join(err, checkErr))
	}
	if err != nil {
		return stopMutation(err)
	}
	return nil
}
