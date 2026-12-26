package sjtu

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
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
		d := Drive{Policy: Policy{UploadMode: tc.mode, MaxUpload: limit + 1}}
		if d.streamCandidate(tc.size) != tc.want {
			t.Errorf("%s, %d bytes: expected stream eligibility %t", tc.mode, tc.size, tc.want)
		}
	}
}

func TestVersionChecks(t *testing.T) {
	previous := smh.Item{Type: "file", ETag: "v1", Size: 7, CRC64: "42", CAS: "content", Inode: "node"}
	if !sameVersion(previous, previous) || !sameCopySource(previous, previous) {
		t.Fatal("unchanged version rejected")
	}
	for _, change := range []func(*smh.Item){
		func(i *smh.Item) { i.Type = "dir" },
		func(i *smh.Item) { i.Size++ },
		func(i *smh.Item) { i.ETag = "v2" },
	} {
		current := previous
		change(&current)
		if sameVersion(current, previous) || sameCopySource(current, previous) {
			t.Fatal("changed version accepted")
		}
	}
	for _, change := range []func(*smh.Item){
		func(i *smh.Item) { i.CRC64 = "43" },
		func(i *smh.Item) { i.CAS = "" },
		func(i *smh.Item) { i.Inode = "other" },
	} {
		current := previous
		change(&current)
		if sameCopySource(current, previous) {
			t.Fatal("copy ignored a known identifier")
		}
	}
	previous.ETag = "W/v1"
	if sameCopySource(previous, previous) {
		t.Fatal("copy accepted a weak validator")
	}
	previous.ETag = ""
	if sameVersion(previous, previous) {
		t.Fatal("missing validator accepted")
	}
}

// Direct callers of Drive must receive the same protection without a VFS.
func TestDriveGuardsBeforeUpload(t *testing.T) {
	d := Drive{Root: "root", Client: &smh.Client{Endpoint: "https://test.invalid", Library: "l", Space: "s"},
		Policy: Policy{StateDir: filepath.Join(t.TempDir(), "state"), LabWrites: true, MaxUpload: 8, MaxSpool: 8}}
	input := strings.NewReader("data")
	check := func(want error) {
		t.Helper()
		_, err := d.Upload(t.Context(), "root/file", input, 4)
		var stop *StopRetry
		if !errors.Is(err, want) || !errors.As(err, &stop) || input.Len() != 4 {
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
	d.UploadMode = "multipart"
	check(journal.ErrPending)
	release, err := d.AcquireFile("root/file", true)
	if err != nil {
		t.Fatal("failed upload leaked a claim", err)
	}
	release()
}
