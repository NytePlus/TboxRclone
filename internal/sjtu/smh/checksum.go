package smh

import (
	"encoding/json"
	"strconv"
)

// Checksum is the optional decimal CRC64 returned by the file API. It can
// exceed int64 and must not pass through a floating point JSON value.
type Checksum string

func (c *Checksum) UnmarshalJSON(b []byte) error {
	*c = ""
	if string(b) == "null" || string(b) == `""` {
		return nil
	}
	var raw Identifier
	if err := json.Unmarshal(b, &raw); err != nil {
		return ErrProtocol
	}
	n, err := strconv.ParseUint(string(raw), 10, 64)
	if err != nil {
		return ErrProtocol
	}
	*c = Checksum(strconv.FormatUint(n, 10))
	return nil
}
