package smh

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

// SpaceUsage keeps absent counters unknown. A JSON null capacity explicitly
// indicates unlimited quota. The service may apply other limits to free space.
type SpaceUsage struct {
	Total, Used, Free *Int64
	Unlimited         bool
}

// Usage queries precisely one space. Listing a batch or using the user's
// personal-space endpoint could return a different quota from this remote.
func (c *Client) Usage(ctx context.Context) (SpaceUsage, error) {
	if c.Space == "" || strings.Contains(c.Space, ",") {
		return SpaceUsage{}, ErrProtocol
	}
	r, err := c.exchange(ctx, http.MethodGet, "usage", "", nil, nil)
	if err != nil {
		return SpaceUsage{}, err
	}
	var entries []struct {
		Space     string          `json:"spaceId"`
		Capacity  json.RawMessage `json:"capacity"`
		Available *Int64          `json:"availableSpace"`
		Size      *Int64          `json:"size"`
	}
	if r.status != http.StatusOK || json.Unmarshal(r.body, &entries) != nil ||
		len(entries) != 1 || entries[0].Space != c.Space {
		return SpaceUsage{}, ErrProtocol
	}
	entry := entries[0]
	usage := SpaceUsage{Used: entry.Size, Free: entry.Available}
	switch string(entry.Capacity) {
	case "null":
		usage.Unlimited = true
	case "":
		// Missing is distinct from a quota of zero or an unlimited space.
	default:
		if json.Unmarshal(entry.Capacity, &usage.Total) != nil {
			return SpaceUsage{}, ErrProtocol
		}
	}
	return usage, nil
}
