package integration

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/nyte/TboxRclone/backend/sjtu"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/object"
	"github.com/rclone/rclone/fs/operations"
)

// Use the normal Rcat streaming path. Its ObjectInfo has size -1 even when
// WebDAV received a valid Content-Length. Reserving the entire allowed upload
// would exceed the remaining budget even for a four-byte upload.
func TestStreamSizeHint(t *testing.T) {
	for _, tc := range []struct {
		name      string
		hint      int64
		path      string
		wantQuota bool
		wantOK    bool
	}{
		{"exact", 4, "file", false, true},
		{"unknown", -1, "file", true, false},
		{"unrelated_file", 4, "another", true, false},
		{"unrelated_backend", 4, "file", true, false},
		{"short", 5, "file", false, false},
		{"excess", 3, "file", false, false},
		{"over_budget", 5, "file", true, false},
		{"over_upload_limit", 9, "file", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, sim := newSimulator(t, false)
			f.Opt.MaxUpload = 8
			f.Opt.MaxSpool = 4
			if tc.name == "short" {
				f.Opt.MaxSpool = 5
			}
			ctx, ci := fs.AddConfig(context.Background())
			ci.StreamingUploadCutoff = 1
			owner := f
			if tc.name == "unrelated_backend" {
				owner = &sjtu.Fs{}
			}
			ctx = owner.WithUploadSizeHint(ctx, tc.path, tc.hint)
			obj, err := operations.Rcat(ctx, f, "file", io.NopCloser(strings.NewReader("full")), time.Now(), nil)
			if (err == nil) != tc.wantOK || errors.Is(err, journal.ErrQuota) != tc.wantQuota {
				t.Fatalf("unexpected result: %v (want success=%t quota=%t)", err, tc.wantOK, tc.wantQuota)
			}
			if tc.wantOK {
				if obj.Size() != 4 || string(sim.bytes) != "full" || sim.confirm != 1 {
					t.Fatal("incorrectly published upload")
				}
			} else if sim.init != 0 || sim.confirm != 0 || sim.published {
				t.Fatal("invalid upload contacted the data plane")
			}
		})
	}
}

func TestStreamSizeCannotOverrideKnownSource(t *testing.T) {
	f, sim := newSimulator(t, false)
	f.Opt.MaxUpload = 8
	f.Opt.MaxSpool = 4
	ctx := context.Background()
	ctx = f.WithUploadSizeHint(ctx, "file", 4)
	src := object.NewStaticObjectInfo("file", time.Now(), 5, true, nil, f)
	_, err := f.Put(ctx, strings.NewReader("full"), src)
	if !errors.Is(err, journal.ErrQuota) || sim.init != 0 {
		t.Fatal("hint overrode the actual source size", err)
	}
}
