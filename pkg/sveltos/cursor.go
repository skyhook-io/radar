package sveltos

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

const (
	CursorVersion = 1

	MaxJoinInventoryPageBytes = 512 << 10
	DefaultJoinInventoryLimit = 500
	MaxJoinInventoryLimit     = 1000
	DefaultOverviewPageLimit  = 200
	MaxOverviewPageLimit      = 1000
	MaxPostTargets            = 2048
	MaxPostBodyBytes          = 512 << 10
	MaxInlineCleanupRecords   = 200
)

var ErrInvalidCursor = errors.New("invalid cursor")

type CursorRoute string

const (
	CursorRouteOverviewProfiles       CursorRoute = "overview.profiles"
	CursorRouteOverviewRegistrations  CursorRoute = "overview.registrations"
	CursorRouteJoinInventory          CursorRoute = "join-inventory"
	CursorRouteApplied                CursorRoute = "applied"
	CursorRouteProfileTargets         CursorRoute = "profile.targets"
	CursorRouteProfileCleanup         CursorRoute = "profile.cleanup"
	CursorRouteProfileRemovalPreviews CursorRoute = "profile.removal-previews"
)

type PageCursor struct {
	V          int         `json:"v"`
	Route      CursorRoute `json:"r"`
	UID        string      `json:"uid,omitempty"`
	FilterHash string      `json:"fh,omitempty"`
	LastKey    string      `json:"k"`
}

func EncodePageCursor(c PageCursor) string {
	c.V = CursorVersion
	raw, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func DecodePageCursor(raw string, expectedRoute CursorRoute) (PageCursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		b, err = base64.URLEncoding.DecodeString(raw)
		if err != nil {
			return PageCursor{}, ErrInvalidCursor
		}
	}
	var c PageCursor
	if err := json.Unmarshal(b, &c); err != nil {
		return PageCursor{}, ErrInvalidCursor
	}
	if c.V != CursorVersion || c.Route != expectedRoute || c.LastKey == "" {
		return PageCursor{}, ErrInvalidCursor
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

func shortDigestHex(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = fmt.Fprintf(h, "%d:%s\x00", len(p), p)
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:8])
}
