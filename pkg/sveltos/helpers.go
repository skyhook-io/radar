package sveltos

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func nestedString(obj map[string]any, fields ...string) string {
	if obj == nil {
		return ""
	}
	v, _, _ := unstructured.NestedString(obj, fields...)
	return v
}

func nestedBool(obj map[string]any, fields ...string) (bool, bool) {
	if obj == nil {
		return false, false
	}
	v, found, err := unstructured.NestedBool(obj, fields...)
	if err != nil || !found {
		return false, false
	}
	return v, true
}

func nestedInt64(obj map[string]any, fields ...string) (int64, bool) {
	if obj == nil {
		return 0, false
	}
	v, found, err := unstructured.NestedFieldNoCopy(obj, fields...)
	if err != nil || !found || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case int32:
		return int64(n), true
	case float64:
		if math.Trunc(n) == n && !math.IsInf(n, 0) && !math.IsNaN(n) {
			return int64(n), true
		}
		return int64(n), true
	default:
		return 0, false
	}
}

func nestedMap(obj map[string]any, fields ...string) map[string]any {
	if obj == nil {
		return nil
	}
	v, found, err := unstructured.NestedFieldNoCopy(obj, fields...)
	if err != nil || !found {
		return nil
	}
	m, _ := v.(map[string]any)
	return m
}

func nestedSlice(obj map[string]any, fields ...string) []any {
	if obj == nil {
		return nil
	}
	v, found, err := unstructured.NestedFieldNoCopy(obj, fields...)
	if err != nil || !found {
		return nil
	}
	s, _ := v.([]any)
	return s
}

func nestedStringSlice(obj map[string]any, fields ...string) []string {
	raw := nestedSlice(obj, fields...)
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func hasNonNilField(obj map[string]any, fields ...string) bool {
	if obj == nil {
		return false
	}
	v, found, err := unstructured.NestedFieldNoCopy(obj, fields...)
	return err == nil && found && v != nil
}

func nestedMaxUpdate(obj map[string]any) string {
	v, found, err := unstructured.NestedFieldNoCopy(obj, "spec", "maxUpdate")
	if err != nil || !found || v == nil {
		return ""
	}
	switch n := v.(type) {
	case string:
		return n
	case int64:
		return strconv.FormatInt(n, 10)
	case int:
		return strconv.Itoa(n)
	case int32:
		return strconv.FormatInt(int64(n), 10)
	case float64:
		if math.Trunc(n) == n && !math.IsInf(n, 0) && !math.IsNaN(n) {
			return strconv.FormatInt(int64(n), 10)
		}
		return strconv.FormatFloat(n, 'f', -1, 64)
	default:
		return ""
	}
}

func clusterRefFromMap(m map[string]any) (ClusterRef, bool) {
	if m == nil {
		return ClusterRef{}, false
	}
	kind, _ := m["kind"].(string)
	ns, _ := m["namespace"].(string)
	name, _ := m["name"].(string)
	apiVersion, _ := m["apiVersion"].(string)
	uid, _ := m["uid"].(string)
	if kind == "" && name == "" {
		return ClusterRef{}, false
	}
	return ClusterRef{
		Group:     resourceid.GroupFromAPIVersion(apiVersion),
		Kind:      kind,
		Namespace: ns,
		Name:      name,
		UID:       uid,
	}, true
}

// TargetsDigest returns a deterministic, order-independent SHA-256 hex digest
// of a profile's target membership normalized to (group, kind, namespace,
// name), deduplicated and sorted before hashing. Empty membership returns a
// defined non-empty digest.
func TargetsDigest(refs []ClusterRef) string {
	seen := make(map[TargetKey]struct{}, len(refs))
	keys := make([]TargetKey, 0, len(refs))
	for _, r := range refs {
		k, ok := normalizeDigestTarget(r)
		if !ok {
			continue
		}
		if _, exists := seen[k]; exists {
			continue
		}
		seen[k] = struct{}{}
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b TargetKey) int {
		return cmp.Or(
			cmp.Compare(a.Group, b.Group),
			cmp.Compare(a.Kind, b.Kind),
			cmp.Compare(a.Namespace, b.Namespace),
			cmp.Compare(a.Name, b.Name),
		)
	})
	h := sha256.New()
	for _, k := range keys {
		writeDigestField(h, k.Group)
		writeDigestField(h, k.Kind)
		writeDigestField(h, k.Namespace)
		writeDigestField(h, k.Name)
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func normalizeDigestTarget(ref ClusterRef) (TargetKey, bool) {
	if ref.Kind == "" && ref.Name == "" {
		return TargetKey{}, false
	}
	group := ref.Group
	if strings.Contains(group, "/") {
		group = resourceid.GroupFromAPIVersion(group)
	}
	return TargetKey{
		Group:     group,
		Kind:      ref.Kind,
		Namespace: ref.Namespace,
		Name:      ref.Name,
	}, true
}

func writeDigestField(h hash.Hash, s string) {
	var lenBuf [8]byte
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(s)))
	h.Write(lenBuf[:])
	h.Write([]byte(s))
}

func parseTimestamp(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func latestTimestamp(current, candidate string) string {
	if candidate == "" {
		return current
	}
	ct, cOK := parseTimestamp(candidate)
	if !cOK {
		return current
	}
	if current == "" {
		return candidate
	}
	lt, lOK := parseTimestamp(current)
	if !lOK || ct.After(lt) {
		return candidate
	}
	return current
}

func pluralize(n int, singular, plural string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, singular)
	}
	return fmt.Sprintf("%d %s", n, plural)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func firstReasonLine(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func formatObjectTimestamp(u *unstructured.Unstructured, field string) string {
	if u == nil {
		return ""
	}
	return nestedString(u.Object, "metadata", field)
}

const diagnosticTruncatedSuffix = "… [truncated]"

func truncateDiagnostic(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	if maxBytes <= len(diagnosticTruncatedSuffix) {
		return cutUTF8(s, maxBytes)
	}
	return cutUTF8(s, maxBytes-len(diagnosticTruncatedSuffix)) + diagnosticTruncatedSuffix
}

func clipDiagnostic(redact func(string) string, s string, maxBytes int) string {
	if redact != nil && s != "" {
		s = redact(s)
	}
	return truncateDiagnostic(s, maxBytes)
}

func cutUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
