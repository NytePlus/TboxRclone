package sjtu

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/nyte/TboxRclone/internal/sjtu/smh"
)

func newTestFs(t *testing.T) *Fs {
	t.Helper()
	return &Fs{
		Client:      &smh.Client{Endpoint: "https://test.invalid", Library: "library", Space: t.Name()},
		BackendRoot: "root",
		Opt:         Options{StateDir: filepath.Join(t.TempDir(), "state"), LabWrites: true, MaxSpool: 64 << 20},
	}
}

func TestRootSubtreeClaimConflictsWithRelativeChild(t *testing.T) {
	f := newTestFs(t)
	release, err := f.AcquirePath("", true, true)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if releaseChild, err := f.AcquireFile("child", false); err == nil {
		releaseChild()
		t.Fatal("root subtree did not protect its child")
	}
}

func TestPathPairAcquisitionIsAtomic(t *testing.T) {
	f := newTestFs(t)
	source, target := f.cloudRoot()+"/source", f.cloudRoot()+"/target"
	busy, err := f.AcquireFile(target, false)
	if err != nil {
		t.Fatal(err)
	}
	defer busy()
	if release, err := f.AcquirePaths(
		AccessRequest{Path: source, Write: true},
		AccessRequest{Path: target, Write: true},
	); !errors.Is(err, ErrPathBusy) {
		if release != nil {
			release()
		}
		t.Fatal(err)
	}
	free, err := f.AcquireFile(source, true)
	if err != nil {
		t.Fatal("failed pair retained source", err)
	}
	free()
	busy()
	pair, err := f.AcquirePaths(
		AccessRequest{Path: source, Write: true},
		AccessRequest{Path: target, Write: true},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer pair()
	for _, p := range []string{source, target} {
		if release, err := f.AcquireFile(p, false); !errors.Is(err, ErrPathBusy) {
			if release != nil {
				release()
			}
			t.Fatal("pair not protected", err)
		}
	}
	pair()
	pair()
	for _, p := range []string{source, target} {
		release, err := f.AcquireFile(p, true)
		if err != nil {
			t.Fatal("pair leaked", err)
		}
		release()
	}
}

func TestMutationCapacityAndCancellation(t *testing.T) {
	f := newTestFs(t)
	releases := make([]func(), 0, MaxActiveMutations)
	for range MaxActiveMutations {
		release, err := f.AcquireMutation(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, release)
		defer release()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if release, err := f.AcquireMutation(ctx); err == nil {
		release()
		t.Fatal("capacity exceeded")
	}
	releases[0]()
	releases[0]()
	release, err := f.AcquireMutation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	release()
}
