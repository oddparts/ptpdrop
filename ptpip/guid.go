package ptpip

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// GUID is a 16-byte PTP/IP client identifier, written verbatim on the wire.
type GUID [16]byte

// ErrInvalidGUID reports a string that cannot be parsed as a GUID.
var ErrInvalidGUID = errors.New("invalid GUID")

// GUIDFromPairs encodes two uint64 halves in airnef's little-endian wire order.
func GUIDFromPairs(high, low uint64) GUID {
	var g GUID
	binary.LittleEndian.PutUint64(g[0:8], high)
	binary.LittleEndian.PutUint64(g[8:16], low)
	return g
}

// ParseGUID parses hyphenated UUID text, 32 hex characters, or airnef's 0x-high-0x-low form.
func ParseGUID(s string) (GUID, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		parts := strings.Split(s, "-")
		if len(parts) != 2 {
			return GUID{}, fmt.Errorf("%w: expected 0x-high-0x-low pair", ErrInvalidGUID)
		}
		h, err1 := parseHexUint64(parts[0])
		l, err2 := parseHexUint64(parts[1])
		if err1 != nil || err2 != nil {
			return GUID{}, fmt.Errorf("%w: bad uint64 pair in %q", ErrInvalidGUID, s)
		}
		return GUIDFromPairs(h, l), nil
	}
	clean := strings.ReplaceAll(s, "-", "")
	if len(clean) != 32 {
		return GUID{}, fmt.Errorf("%w: expected 32 hex digits, got %q", ErrInvalidGUID, s)
	}
	b, err := hex.DecodeString(clean)
	if err != nil {
		return GUID{}, fmt.Errorf("%w: %w", ErrInvalidGUID, err)
	}
	var g GUID
	copy(g[:], b)
	return g, nil
}

func parseHexUint64(s string) (uint64, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		s = s[2:]
	}
	b, err := hex.DecodeString(padHex(s))
	if err != nil {
		return 0, err
	}
	var v uint64
	for _, by := range b {
		v = (v << 8) | uint64(by)
	}
	return v, nil
}

func padHex(s string) string {
	if len(s)%2 == 1 {
		return "0" + s
	}
	return s
}

// String returns canonical hyphenated lowercase hex text.
func (g GUID) String() string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", g[0:4], g[4:6], g[6:8], g[8:10], g[10:16])
}

// IsZero reports whether all bytes are zero.
func (g GUID) IsZero() bool {
	return g == GUID{}
}

// MarshalText encodes the GUID in canonical text form.
func (g GUID) MarshalText() ([]byte, error) {
	return []byte(g.String()), nil
}

// UnmarshalText decodes canonical or airnef-form GUID text.
func (g *GUID) UnmarshalText(b []byte) error {
	parsed, err := ParseGUID(string(b))
	if err != nil {
		return err
	}
	*g = parsed
	return nil
}
