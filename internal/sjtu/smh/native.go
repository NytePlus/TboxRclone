package smh

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

func strategy(overwrite bool) url.Values {
	value := "ask"
	if overwrite {
		value = "overwrite"
	}
	return url.Values{"conflict_resolution_strategy": {value}}
}

// A native move may return 204. A server-side copy must identify the exact
// destination so an automatically renamed copy cannot look successful.
func (c *Client) place(ctx context.Context, kind, field, source, target string, overwrite bool) error {
	if source == "" || target == "" || source == target || ValidatePath(source) != nil || ValidatePath(target) != nil {
		return ErrProtocol
	}
	result, err := c.mutate(ctx, http.MethodPut, kind, target, strategy(overwrite), map[string]string{field: source})
	if err != nil {
		return err
	}
	if (field == "copyFrom" || result.Path != nil) && !slices.Equal(result.Path, strings.Split(target, "/")) {
		return errors.Join(ErrUnknown, errors.New("missing or unexpected destination in SMH receipt"))
	}
	return nil
}

func (c *Client) CopyFile(ctx context.Context, source, target string, overwrite bool) error {
	return c.place(ctx, "file", "copyFrom", source, target, overwrite)
}

func (c *Client) Move(ctx context.Context, source, target string, directory, overwrite bool) error {
	if directory {
		if overwrite {
			return ErrProtocol
		}
		return c.place(ctx, "directory", "from", source, target, false)
	}
	return c.place(ctx, "file", "from", source, target, overwrite)
}

func (c *Client) CreateDirectory(ctx context.Context, p string) error {
	result, err := c.mutate(ctx, http.MethodPut, "directory", p, strategy(false), struct{}{})
	if err == nil && result.Path != nil && !slices.Equal(result.Path, strings.Split(p, "/")) {
		return errors.Join(ErrUnknown, ErrProtocol)
	}
	return err
}

// Trash never requests a recursive delete. Only TrashDirectory may do that.
func (c *Client) Trash(ctx context.Context, p string, directory bool, accepted func(Identifier) error) (Result, error) {
	if p == "" || ValidatePath(p) != nil {
		return Result{}, ErrProtocol
	}
	kind := "file"
	q := url.Values{"permanent": {"0"}}
	if directory {
		kind = "directory"
		q.Set("directory_only", "1")
	}
	return c.mutateTracked(ctx, http.MethodDelete, kind, p, q, nil, accepted)
}

func (result Result) CheckTrash() error {
	if !result.NoContent && result.RecycledID == "" {
		return errors.Join(ErrUnknown, errors.New("missing trash receipt"))
	}
	return nil
}

// CopyInfo checks destination metadata without transferring file contents.
func (c *Client) CopyInfo(ctx context.Context, target, etag, crc64 string, size int64) (Item, error) {
	i, err := c.Info(ctx, target)
	if err != nil {
		return Item{}, err
	}
	if !i.IsFile() || int64(i.Size) != size ||
		i.ETag == "" || strings.HasPrefix(i.ETag, "W/") || !slices.Equal(i.Path, strings.Split(target, "/")) {
		return Item{}, errors.New("copy destination metadata does not match")
	}
	// Prefer the service checksum. ETags are opaque validators, not hashes.
	// Where no checksum exists, require a matching validator in addition to
	// the exact success receipt, type, path and length.
	if crc64 != "" {
		if string(i.CRC64) != crc64 {
			return Item{}, errors.New("copy destination checksum does not match")
		}
	} else if i.ETag != etag {
		return Item{}, errors.New("copy destination validator does not match")
	}
	return i, nil
}
