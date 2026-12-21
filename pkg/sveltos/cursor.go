package sveltos

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// Pagination bounds cap request work and the resulting response sizes.
const (
	cursorVersion = 1

	MaxJoinInventoryPageBytes = 3 << 20
	DefaultJoinInventoryLimit = 5000
	defaultOverviewPageLimit  = 200
	MaxOverviewPageLimit      = 1000
	MaxQueryTargets           = 1024
	MaxTargetQueryBytes       = 512 << 10
)

// ErrInvalidCursor indicates a malformed cursor or one for a different route.
var ErrInvalidCursor = errors.New("invalid cursor")

// cursorRoute identifies the result set a cursor can resume.
type cursorRoute string

// Cursor routes keep a seek position bound to its own result set.
const (
	cursorRouteOverviewProfiles      cursorRoute = "overview.profiles"
	cursorRouteOverviewRegistrations cursorRoute = "overview.registrations"
	cursorRouteJoinInventory         cursorRoute = "join-inventory"
	cursorRouteProfileTargets        cursorRoute = "profile.targets"
)

// pageCursor holds server-side seek state. API clients treat its encoded form as opaque.
type pageCursor struct {
	V          int         `json:"v"`
	Route      cursorRoute `json:"r"`
	UID        string      `json:"uid,omitempty"`
	FilterHash string      `json:"fh,omitempty"`
	LastKey    string      `json:"k"`
}

// encodePageCursor encodes seek state as an opaque API cursor.
func encodePageCursor(c pageCursor) string {
	c.V = cursorVersion
	raw, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// decodePageCursor validates an opaque cursor and returns its seek state for the expected route.
func decodePageCursor(raw string, expectedRoute cursorRoute) (pageCursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return pageCursor{}, ErrInvalidCursor
	}
	var c pageCursor
	if err := json.Unmarshal(b, &c); err != nil {
		return pageCursor{}, ErrInvalidCursor
	}
	if c.V != cursorVersion || c.Route != expectedRoute || c.LastKey == "" {
		return pageCursor{}, ErrInvalidCursor
	}
	return c, nil
}

func seekAfterKey[T any](items []T, lastKey string, keyFn func(T) string) int {
	for i, item := range items {
		if keyFn(item) > lastKey {
			return i
		}
	}
	return len(items)
}

func longestSeekKey[T any](items []T, keyFn func(T) string) string {
	var longest string
	for _, item := range items {
		if k := keyFn(item); len(k) > len(longest) {
			longest = k
		}
	}
	return longest
}

func CursorFilterDigest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = fmt.Fprintf(h, "%d:%s\x00", len(p), p)
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:8])
}
