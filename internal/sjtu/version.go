package sjtu

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
)

func sameVersion(current, previous smh.Item) bool {
	return current.IsFile() && previous.ETag != "" && current.ETag == previous.ETag && current.Size == previous.Size
}

// Copy additionally requires a strong validator and all known source identifiers.
func sameCopySource(current, previous smh.Item) bool {
	return sameVersion(current, previous) && !strings.HasPrefix(current.ETag, "W/") &&
		(previous.CRC64 == "" || previous.CRC64 == current.CRC64) &&
		(previous.CAS == "" || previous.CAS == current.CAS) &&
		(previous.Inode == "" || previous.Inode == current.Inode)
}

// Info can echo the requested case even when the stored spelling differs.
// Overwrite and purge use the parent listing to check exact spelling.
func (f *Drive) exactLeaf(ctx context.Context, p string, previous smh.Item) (bool, error) {
	actual := previous.Name
	if actual == "" && len(previous.Path) != 0 {
		actual = previous.Path[len(previous.Path)-1]
	}
	want := path.Base(p)
	if actual != "" && actual != want {
		return false, nil
	}
	siblings, err := f.Client.List(ctx, path.Dir(p))
	if err != nil {
		return false, fmt.Errorf("cannot verify exact target name: %w", err)
	}
	key := cloudpath.Key(want)
	exact := false
	for _, sibling := range siblings {
		if sibling.Name == want {
			exact = true
		} else if cloudpath.Key(sibling.Name) == key {
			return false, nil
		}
	}
	if !exact {
		return false, errors.New("target missing from parent listing")
	}
	return true, nil
}
