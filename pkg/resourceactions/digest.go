package resourceactions

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
)

// DigestTarget is the normalized target identity hashed into a preview digest.
// It excludes resourceVersion and display strings.
type DigestTarget struct {
	Group      string `json:"group"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name"`
	UID        string `json:"uid"`
	APIVersion string `json:"apiVersion"`
}

// DigestObject identifies an object within a DigestChange.
type DigestObject struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name,omitempty"`
	UID        string `json:"uid,omitempty"`
}

// DigestDelta is one normalized field transition hashed into the preview digest.
type DigestDelta struct {
	Path   string `json:"path"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

// DigestChange is one normalized object change hashed into the preview digest.
type DigestChange struct {
	Object     DigestObject  `json:"object"`
	ChangeType ChangeType    `json:"changeType"`
	Deltas     []DigestDelta `json:"deltas"`
}

// DigestInput is the versioned canonical payload hashed by ComputeDigest.
//
// Normalization rules (v1):
//   - Object keys are sorted lexicographically by UTF-8 byte order.
//   - Arrays preserve element order.
//   - Integer-valued numbers (int*, uint*, json.Number, or whole float64) encode
//     in base-10 without fractional or exponent parts; non-integer finite floats
//     use shortest round-trip decimal formatting. NaN and Inf are rejected.
//   - Strings use standard JSON escaping with HTML escaping disabled.
//   - Explicit nil values encode as null; absent optional struct fields with
//     omitempty are omitted (preserving null vs omitted distinction).
//   - No insignificant whitespace is emitted.
//   - Excluded by construction: resourceVersion, facts, warnings, display
//     strings (summary/messages), caller identity, and execute-time one-offs
//     (generated timestamps, Job names, executionId).
type DigestInput struct {
	Version       int            `json:"v"`
	ActionID      ActionID       `json:"actionId"`
	ActionVersion int            `json:"actionVersion"`
	Target        DigestTarget   `json:"target"`
	Parameters    map[string]any `json:"parameters"`
	Changes       []DigestChange `json:"changes"`
	Inputs        map[string]any `json:"inputs,omitempty"`
}

// ComputeDigest hashes the v1 canonical JSON of input and returns "v1:sha256:<hex>".
func ComputeDigest(input DigestInput) (string, error) {
	if input.Version == 0 {
		input.Version = ContractVersion
	}
	if input.Version != ContractVersion {
		return "", fmt.Errorf("unsupported digest version %d", input.Version)
	}
	if input.Parameters == nil {
		input.Parameters = map[string]any{}
	}
	if input.Changes == nil {
		input.Changes = []DigestChange{}
	}
	canonical, err := CanonicalJSON(input)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return DigestPrefix + hex.EncodeToString(sum[:]), nil
}

// ActionProvenance builds the bounded annotation value binding an attempt to
// its action ID, target UID, and preview digest.
func ActionProvenance(actionID ActionID, targetUID, digest string) string {
	return "v1:" + string(actionID) + ":" + targetUID + ":" + digest
}

// CanonicalJSON serializes v to deterministic canonical JSON following the v1
// normalization rules documented on DigestInput.
func CanonicalJSON(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal for canonicalization: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var generic any
	if err := dec.Decode(&generic); err != nil {
		return nil, fmt.Errorf("decode for canonicalization: %w", err)
	}
	var buf bytes.Buffer
	if err := writeCanonicalValue(&buf, generic); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeCanonicalValue(buf *bytes.Buffer, v any) error {
	switch val := v.(type) {
	case nil:
		buf.WriteString("null")
		return nil
	case bool:
		if val {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
		return nil
	case string:
		return writeCanonicalString(buf, val)
	case json.Number:
		return writeCanonicalNumber(buf, val)
	case float64:
		return writeCanonicalFloat(buf, val)
	case []any:
		buf.WriteByte('[')
		for i, elem := range val {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonicalValue(buf, elem); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
		return nil
	case map[string]any:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonicalString(buf, k); err != nil {
				return err
			}
			buf.WriteByte(':')
			if err := writeCanonicalValue(buf, val[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
		return nil
	default:
		return fmt.Errorf("unsupported canonical JSON type %T", v)
	}
}

func writeCanonicalString(buf *bytes.Buffer, s string) error {
	var tmp bytes.Buffer
	enc := json.NewEncoder(&tmp)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return err
	}
	encoded := bytes.TrimSuffix(tmp.Bytes(), []byte("\n"))
	buf.Write(encoded)
	return nil
}

func writeCanonicalNumber(buf *bytes.Buffer, n json.Number) error {
	if i, err := n.Int64(); err == nil {
		buf.WriteString(strconv.FormatInt(i, 10))
		return nil
	}
	if u, err := strconv.ParseUint(string(n), 10, 64); err == nil {
		buf.WriteString(strconv.FormatUint(u, 10))
		return nil
	}
	f, err := n.Float64()
	if err != nil {
		return fmt.Errorf("invalid JSON number %q: %w", n, err)
	}
	return writeCanonicalFloat(buf, f)
}

func writeCanonicalFloat(buf *bytes.Buffer, f float64) error {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return errors.New("non-finite float is not allowed in canonical JSON")
	}
	if f == 0 {
		buf.WriteByte('0')
		return nil
	}
	if math.Trunc(f) == f && f >= -9007199254740992 && f <= 9007199254740992 {
		buf.WriteString(strconv.FormatInt(int64(f), 10))
		return nil
	}
	buf.WriteString(strconv.FormatFloat(f, 'g', -1, 64))
	return nil
}
