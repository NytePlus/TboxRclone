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
	Size      *Int64     `json:"size"`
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
func (c *Client) TrashDirectory(ctx context.Context, p string) (Result, error) {
	if p == "" || ValidatePath(p) != nil {
		return Result{}, ErrProtocol
	}
	result, err := c.mutate(ctx, http.MethodDelete, "directory", p,
		url.Values{"permanent": {"0"}, "directory_only": {"0"}}, nil)
	if err == nil && result.RecycledID == "" {
		return Result{}, errors.Join(ErrUnknown, errors.New("recursive deletion did not return a recycle ID"))
	}
	return result, err
}

// VerifyRecycledDirectory corroborates the specific SMH receipt. The same
// name in the recycle bin can represent any number of older versions.
func (c *Client) VerifyRecycledDirectory(ctx context.Context, p, id string) error {
	if id == "" || p == "" || ValidatePath(p) != nil {
		return ErrProtocol
	}
	found := false
	err := c.walkRecycle(ctx, func(item recycledItem) (bool, error) {
		if string(item.ID) != id {
			return false, nil
		}
		if item.Type != "dir" || item.Space != c.Space || item.Remaining <= 0 ||
			!slices.Equal(item.Path, strings.Split(p, "/")) {
			return false, errors.New("recycled directory identity or retention differs from the request")
		}
		found = true
		return true, nil
	})
	if err == nil && !found {
		return errors.New("directory receipt is not visible in the recycle bin")
	}
	return err
}

// RecycledFile is an independent check for a unique test fixture. It cannot
// establish the outcome of an arbitrary earlier DELETE on a reused path.
func (c *Client) RecycledFile(ctx context.Context, p string) (Identifier, int64, error) {
	if p == "" || ValidatePath(p) != nil {
		return "", 0, ErrProtocol
	}
	var match recycledItem
	parts := strings.Split(p, "/")
	err := c.walkRecycle(ctx, func(item recycledItem) (bool, error) {
		if item.Space != c.Space || !slices.Equal(item.Path, parts) {
			return false, nil
		}
		if match.ID != "" || item.Type != "file" || item.ID == "" || item.Remaining <= 0 || item.Size == nil {
			return false, errors.New("ambiguous or invalid recycle fixture")
		}
		match = item
		return false, nil
	})
	if err != nil {
		return "", 0, err
	}
	if match.ID == "" {
		return "", 0, errors.New("file fixture not visible in recycle bin")
	}
	return match.ID, int64(*match.Size), nil
}

func (c *Client) walkRecycle(ctx context.Context, visit func(recycledItem) (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, defaults.RecycleLookupTimeout)
	defer cancel()
	var count int64
	var marker pageMarker
	seen := map[pageMarker]bool{}
	for {
		page, err := c.recycled(ctx, marker)
		if err != nil {
			return err
		}
		for _, item := range page.Contents {
			stop, err := visit(item)
			if err != nil || stop {
				return err
			}
		}
		count += int64(len(page.Contents))
		if page.Next == "" {
			if count != int64(*page.Total) {
				return ErrProtocol
			}
			return nil
		}
		if seen[page.Next] || len(page.Contents) == 0 {
			return ErrProtocol
		}
		marker = page.Next
		seen[marker] = true
	}
}
