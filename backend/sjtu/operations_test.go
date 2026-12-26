package sjtu

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rclone/rclone/fs/object"
)

// Account-root construction is allowed for reads, but cannot establish a write
// boundary even with every experimental switch enabled.
func TestAccountRootRefusesMutations(t *testing.T) {
	f := &Fs{Opt: Options{Enc: DefaultEncoding, LabWrites: true, LabMove: true, LabDelete: true, LabOverwrite: true}}
	ctx := context.Background()
	if err := f.Mkdir(ctx, "personal/new"); err == nil {
		t.Fatal("Mkdir allowed")
	}
	if err := f.Rmdir(ctx, "personal/old"); err == nil {
		t.Fatal("Rmdir allowed")
	}
	o := &Object{Backend: f, RemotePath: "personal/file"}
	if err := o.Remove(ctx); err == nil {
		t.Fatal("Remove allowed")
	}
	if _, err := f.Move(ctx, o, "personal/new"); err == nil {
		t.Fatal("Move allowed")
	}
	if err := f.DirMove(ctx, f, "personal/old", "personal/new"); err == nil {
		t.Fatal("DirMove allowed")
	}
	src := object.NewStaticObjectInfo(o.RemotePath, time.Now(), 1, true, nil, f)
	if _, err := f.Put(ctx, strings.NewReader("x"), src); err == nil {
		t.Fatal("Put allowed")
	}
}

func TestWriteScopeUsesResolvedPath(t *testing.T) {
	for _, root := range []string{"mac_cloud", "team/managed"} {
		f := &Fs{BackendRoot: root, Opt: Options{Enc: DefaultEncoding, LabWrites: true}}
		if err := f.WriteAllowed("file"); err != nil {
			t.Fatal(err)
		}
	}
	for _, remote := range []string{"", "personal/file", "codex-api-lab", "codex-api-lab/../personal/file", "codex-api-lab//file"} {
		f := &Fs{Opt: Options{Enc: DefaultEncoding, LabWrites: true}}
		if f.WriteAllowed(remote) == nil {
			t.Fatalf("allowed %q", remote)
		}
	}
}
