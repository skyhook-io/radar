package sveltos

import (
	"crypto/hmac"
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

// ProfileDetailCursor is the opaque authenticated payload encoded in
// GET /api/sveltos/profiles/{kind}/{ns}/{name}?cursor=.
type ProfileDetailCursor struct {
	V          int    `json:"v"`
	UID        string `json:"uid"`
	FilterHash string `json:"filterHash"`
	AuthDigest string `json:"authDigest"`
	OrderHash  string `json:"orderHash"`
	NextIndex  int    `json:"nextIndex"`
	Sig        string `json:"sig,omitempty"`
}

// OverviewPageCursor is the opaque authenticated payload encoded in
// POST /api/sveltos/overview display paging cursors.
type OverviewPageCursor struct {
	V          int    `json:"v"`
	Section    string `json:"section"`
	SessionGen string `json:"sessionGen"`
	FilterHash string `json:"filterHash"`
	AuthDigest string `json:"authDigest"`
	OrderHash  string `json:"orderHash"`
	NextIndex  int    `json:"nextIndex"`
	Sig        string `json:"sig,omitempty"`
}

// JoinInventoryCursor is the opaque authenticated payload encoded in
// POST /api/sveltos/join-inventory stream cursors.
type JoinInventoryCursor struct {
	V                 int    `json:"v"`
	ManagerSessionGen string `json:"managerSessionGen"`
	AuthDigest        string `json:"authDigest"`
	OrderRevision     string `json:"orderRevision"`
	InputDigest       string `json:"inputDigest"`
	NextIndex         int    `json:"nextIndex"`
	Sig               string `json:"sig,omitempty"`
}

func cursorMAC(key []byte, payload []byte) string {
	if len(key) == 0 {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(payload)
	sum := mac.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

func verifyCursorMAC(key []byte, payload []byte, got string) bool {
	if len(key) == 0 {
		return true
	}
	want := cursorMAC(key, payload)
	return hmac.Equal([]byte(want), []byte(got))
}

func encodeSignedCursor(key []byte, unsigned any, withSig func(sig string) any) string {
	raw, err := json.Marshal(unsigned)
	if err != nil {
		return ""
	}
	sig := cursorMAC(key, raw)
	full, err := json.Marshal(withSig(sig))
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(full)
}

func decodeBase64Cursor(raw string, dst any) error {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		// Accept padded base64url as well in case a caller re-encoded.
		b, err = base64.URLEncoding.DecodeString(raw)
		if err != nil {
			return ErrInvalidCursor
		}
	}
	if err := json.Unmarshal(b, dst); err != nil {
		return ErrInvalidCursor
	}
	return nil
}

// EncodeProfileDetailCursor encodes and signs a ProfileDetail pagination cursor.
func EncodeProfileDetailCursor(c ProfileDetailCursor, key []byte) string {
	c.V = CursorVersion
	c.Sig = ""
	return encodeSignedCursor(key, c, func(sig string) any {
		c.Sig = sig
		return c
	})
}

// DecodeProfileDetailCursor parses and verifies a ProfileDetail cursor.
// Returns (cursor, sigOK, nil) for structurally valid tokens, or ErrInvalidCursor
// when malformed.
func DecodeProfileDetailCursor(raw string, key []byte) (ProfileDetailCursor, bool, error) {
	var c ProfileDetailCursor
	if err := decodeBase64Cursor(raw, &c); err != nil {
		return ProfileDetailCursor{}, false, err
	}
	if c.V != CursorVersion || c.NextIndex < 0 {
		return ProfileDetailCursor{}, false, ErrInvalidCursor
	}
	sig := c.Sig
	c.Sig = ""
	unsigned, err := json.Marshal(c)
	if err != nil {
		return ProfileDetailCursor{}, false, ErrInvalidCursor
	}
	return c, verifyCursorMAC(key, unsigned, sig), nil
}

// EncodeOverviewPageCursor encodes and signs an Overview display-page cursor.
func EncodeOverviewPageCursor(c OverviewPageCursor, key []byte) string {
	c.V = CursorVersion
	c.Sig = ""
	return encodeSignedCursor(key, c, func(sig string) any {
		c.Sig = sig
		return c
	})
}

// DecodeOverviewPageCursor parses and verifies an Overview display-page cursor.
func DecodeOverviewPageCursor(raw string, key []byte) (OverviewPageCursor, bool, error) {
	var c OverviewPageCursor
	if err := decodeBase64Cursor(raw, &c); err != nil {
		return OverviewPageCursor{}, false, err
	}
	if c.V != CursorVersion || c.NextIndex < 0 {
		return OverviewPageCursor{}, false, ErrInvalidCursor
	}
	sig := c.Sig
	c.Sig = ""
	unsigned, err := json.Marshal(c)
	if err != nil {
		return OverviewPageCursor{}, false, ErrInvalidCursor
	}
	return c, verifyCursorMAC(key, unsigned, sig), nil
}

// EncodeJoinInventoryCursor encodes and signs a join-inventory stream cursor.
func EncodeJoinInventoryCursor(c JoinInventoryCursor, key []byte) string {
	c.V = CursorVersion
	c.Sig = ""
	return encodeSignedCursor(key, c, func(sig string) any {
		c.Sig = sig
		return c
	})
}

// DecodeJoinInventoryCursor parses and verifies a join-inventory stream cursor.
func DecodeJoinInventoryCursor(raw string, key []byte) (JoinInventoryCursor, bool, error) {
	var c JoinInventoryCursor
	if err := decodeBase64Cursor(raw, &c); err != nil {
		return JoinInventoryCursor{}, false, err
	}
	if c.V != CursorVersion || c.NextIndex < 0 {
		return JoinInventoryCursor{}, false, ErrInvalidCursor
	}
	sig := c.Sig
	c.Sig = ""
	unsigned, err := json.Marshal(c)
	if err != nil {
		return JoinInventoryCursor{}, false, ErrInvalidCursor
	}
	return c, verifyCursorMAC(key, unsigned, sig), nil
}

func shortDigestHex(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = fmt.Fprintf(h, "%d:%s\x00", len(p), p)
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:8])
}
