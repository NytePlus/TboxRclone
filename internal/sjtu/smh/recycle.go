package smh

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
)

type recycledItem struct {
	ID        Identifier `json:"recycledItemId"`
	Space     string     `json:"spaceId"`
	Type      string     `json:"type"`
	Path      []string   `json:"originalPath"`
	Remaining Int64      `json:"remainingTime"`
}

type recyclePage struct {
	Total    *Int64         `json:"totalNum"`
	Contents []recycledItem `json:"contents"`
	Next     pageMarker     `json:"nextMarker"`
}

func (c *Client) recycled(ctx context.Context, marker pageMarker) (recyclePage, error) {
	var page recyclePage
	q := url.Values{"limit": {"100"}, "marker": {string(marker)}, "order_by": {"removalTime"}, "order_by_type": {"desc"}}
	if err := c.JSON(ctx, http.MethodGet, "recycled", "", q, nil, &page); err != nil {
		return recyclePage{}, err
	}
	if page.Total == nil || page.Contents == nil || int64(*page.Total) < int64(len(page.Contents)) {
		return recyclePage{}, ErrProtocol
	}
	return page, nil
}

// CheckRecycle requires observable retention in this space in addition to
// the administrator's explicit opt-in. Reading an empty list alone cannot
// establish that permanent=0 will be honoured by the library.
func (c *Client) CheckRecycle(ctx context.Context) error {
	page, err := c.recycled(ctx, "")
	if err != nil {
		return err
	}
	for _, item := range page.Contents {
		if item.ID != "" && item.Space == c.Space && item.Remaining > 0 && len(item.Path) > 0 {
			return nil
		}
	}
	return errors.New("no evidence of active recycle retention in this space; refusing recursive deletion")
}

// TrashDirectory is reserved for a guarded fs.Purger call. Ordinary Rmdir
// continues to use directory_only=1 after proving the directory is empty.
func (c *Client) TrashDirectory(ctx context.Context, p string) (Submission, error) {
	if p == "" || ValidatePath(p) != nil {
		return Submission{}, ErrProtocol
	}
	return c.submit(ctx, http.MethodDelete, "directory", p,
		url.Values{"permanent": {"0"}, "directory_only": {"0"}}, nil)
}

// VerifyRecycledDirectory corroborates the specific SMH receipt. The same
// name in the recycle bin can represent any number of older versions.
func (c *Client) VerifyRecycledDirectory(ctx context.Context, p, id string) error {
	if id == "" || p == "" || ValidatePath(p) != nil {
		return ErrProtocol
	}
	ctx, cancel := context.WithTimeout(ctx, defaults.RecycleLookupTimeout)
	defer cancel()
	var marker pageMarker
	seen := map[pageMarker]bool{}
	for {
		page, err := c.recycled(ctx, marker)
		if err != nil {
			return err
		}
		for _, item := range page.Contents {
			if string(item.ID) != id {
				continue
			}
			if item.Type != "dir" || item.Space != c.Space || item.Remaining <= 0 ||
				!slices.Equal(item.Path, strings.Split(p, "/")) {
				return errors.New("recycled directory identity or retention differs from the request")
			}
			return nil
		}
		if page.Next == "" {
			return errors.New("directory receipt is not visible in the recycle bin")
		}
		if seen[page.Next] || len(page.Contents) == 0 {
			return ErrProtocol
		}
		marker = page.Next
		seen[marker] = true
	}
}
