package sjtu

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/fserrors"
	"github.com/rclone/rclone/fs/object"
)

func TestStreamEligibility(t *testing.T) {
	const limit = defaults.SimpleUploadThreshold
	for _, tc := range []struct {
		mode string
		size int64
		want bool
	}{
		{"durable", 1, false},
		{"simple", -1, false},
		{"simple", 0, false},
		{"simple", limit, true},
		{"simple", limit + 1, false},
		{"multipart", -1, false},
		{"multipart", 0, false},
		{"multipart", limit + 1, true},
		{"multipart", limit + 2, false},
	} {
		d := Fs{Opt: Options{UploadMode: tc.mode, MaxUpload: fs.SizeSuffix(limit + 1)}}
		if d.streamCandidate(tc.size) != tc.want {
			t.Errorf("%s, %d bytes: expected stream eligibility %t", tc.mode, tc.size, tc.want)
		}
	}
}

// Direct backend callers must receive the same protection without a VFS.
func TestGuardsBeforeUpload(t *testing.T) {
	d := Fs{BackendRoot: "root", Client: &smh.Client{Endpoint: "https://test.invalid", Library: "l", Space: "s"},
		Opt: Options{StateDir: filepath.Join(t.TempDir(), "state"), LabWrites: true, MaxUpload: 8, MaxSpool: 8}}
	input := strings.NewReader("data")
	check := func(want error) {
		t.Helper()
		o := &Object{Backend: &d, RemotePath: "file"}
		err := o.Update(t.Context(), input, object.NewStaticObjectInfo("file", time.Time{}, 4, true, nil, &d))

		if !errors.Is(err, want) || !fserrors.IsNoRetryError(err) || input.Len() != 4 {
			t.Fatalf("got %v, unread %d bytes, expected %v before input", err, input.Len(), want)
		}
	}
	free, err := d.AcquirePath("ROOT", true, true)
	if err != nil {
		t.Fatal(err)
	}
	defer free()
	check(ErrPathBusy)
	free()
	session, err := d.BeginMutation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	_, err = session.Store.Prepare(t.Context(), session.Scope, "root/file", strings.NewReader("old"), 3, 8)
	if err != nil {
		t.Fatal(err)
	}
	if err = session.Close(); err != nil {
		t.Fatal(err)
	}
	check(journal.ErrPending)
	d.Opt.UploadMode = "multipart"
	check(journal.ErrPending)
	release, err := d.AcquireFile("root/file", true)
	if err != nil {
		t.Fatal("failed upload leaked a claim", err)
	}
	release()
}
