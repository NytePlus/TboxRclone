package sjtu

import (
	"testing"

	"github.com/nyte/TboxRclone/internal/sjtu/smh"
)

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
