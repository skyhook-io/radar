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
	// CursorVersion is the schema version embedded in opaque pagination cursors.
	CursorVersion = 1

	// MaxJoinInventoryPageBytes caps one serialized POST /api/sveltos/join-inventory page (512 KiB).
	MaxJoinInventoryPageBytes = 512 << 10
	// DefaultJoinInventoryLimit is the default page size for POST /api/sveltos/join-inventory.
	DefaultJoinInventoryLimit = 500
	// MaxJoinInventoryLimit is the maximum page size for POST /api/sveltos/join-inventory.
	MaxJoinInventoryLimit = 1000
	// DefaultOverviewPageLimit is the default display page size for overview sections.
	DefaultOverviewPageLimit = 200
	// MaxOverviewPageLimit is the maximum display page size for overview sections.
	MaxOverviewPageLimit = 1000
	// MaxPostTargets is the maximum number of target keys accepted by POST overview / join-inventory.
	MaxPostTargets = 2048
	// MaxPostBodyBytes is the maximum JSON request body size accepted by POST overview / join-inventory (512 KiB).
	MaxPostBodyBytes = 512 << 10
	// MaxInlineCleanupRecords caps inline cleanup[] and removalPreviews[] on ProfileDetail.
	MaxInlineCleanupRecords = 200
)

// ErrInvalidCursor indicates a structurally malformed cursor token (400 invalid_request).
var ErrInvalidCursor = errors.New("invalid cursor")

// CursorRoute identifies the route and section a PageCursor belongs to so
// tokens cannot be replayed across endpoints or sections.
type CursorRoute string

const (
	CursorRouteOverviewProfiles       CursorRoute = "overview.profiles"
	CursorRouteOverviewRegistrations  CursorRoute = "overview.registrations"
	CursorRouteJoinInventory          CursorRoute = "join-inventory"
	CursorRouteProfileTargets         CursorRoute = "profile.targets"
	CursorRouteProfileCleanup         CursorRoute = "profile.cleanup"
	CursorRouteProfileRemovalPreviews CursorRoute = "profile.removal-previews"
)

// PageCursor is the single versioned seek token shared across Sveltos paged
// routes. Every request rebuilds and authorizes its rows and revalidates route,
// session/UID, auth digest, filter digest, and order revision before seeking.
type PageCursor struct {
	V          int         `json:"v"`
	Route      CursorRoute `json:"r"`
	SessionGen string      `json:"sg,omitempty"`
	UID        string      `json:"uid,omitempty"`
	AuthDigest string      `json:"ad,omitempty"`
	FilterHash string      `json:"fh,omitempty"`
	Revision   string      `json:"rev,omitempty"`
	NextIndex  int         `json:"i"`
}

// EncodePageCursor encodes a versioned seek token as base64url JSON.
func EncodePageCursor(c PageCursor) string {
	c.V = CursorVersion
	raw, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// DecodePageCursor parses and validates the schema, version, non-negative seek
// index, and expected route/section claim of a cursor token.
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
	if c.V != CursorVersion || c.Route != expectedRoute || c.NextIndex < 0 {
		return PageCursor{}, ErrInvalidCursor
	}
	return c, nil
}

func shortDigestHex(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = fmt.Fprintf(h, "%d:%s\x00", len(p), p)
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:8])
}
