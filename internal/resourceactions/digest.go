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

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

const (
	// ExecutionIDAnnotation rides only on writes that already carry metadata
	// (native restart pod-template annotations and Radar-created objects).
	ExecutionIDAnnotation = "radar.skyhook.io/execution-id"

	// ActionProvenanceAnnotation pairs with ExecutionIDAnnotation to bind an
	// execution ID to its original action ID, target UID, and preview digest.
	ActionProvenanceAnnotation = "radar.skyhook.io/action-provenance"
)

// ActionProvenance builds the bounded annotation value binding an attempt to
// its action ID, target UID, and preview digest.
func ActionProvenance(actionID ActionID, targetUID, digest string) string {
	return "v1:" + string(actionID) + ":" + targetUID + ":" + digest
}

// DigestTarget is the normalized target identity hashed into a preview digest.
type DigestTarget struct {
	Group      string `json:"group"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name"`
	UID        string `json:"uid"`
	APIVersion string `json:"apiVersion"`
}

// DigestInput is the versioned canonical payload hashed by ComputeDigest.
//
// Normalization rules (v1):
//   - Object keys are sorted lexicographically by UTF-8 byte order; arrays keep order.
//   - Integers (int*, uint*, json.Number, whole float64 in [-2^53, 2^53]) encode
//     in base-10; finite non-integer floats use shortest round-trip formatting.
//     NaN and Inf are rejected.
//   - Strings use standard JSON escaping with HTML escaping disabled.
//   - Explicit nil values encode as null; absent omitempty fields are omitted.
//   - Excluded by construction: resourceVersion, facts, warnings, display
//     strings, caller identity, and execute-time one-offs.
type DigestInput struct {
	Version       int                 `json:"v"`
	ActionID      ActionID            `json:"actionId"`
	ActionVersion int                 `json:"actionVersion"`
	Target        DigestTarget        `json:"target"`
	Parameters    map[string]any      `json:"parameters"`
	Changes       []pkgactions.Change `json:"changes"`
	Inputs        map[string]any      `json:"inputs,omitempty"`
}

// ComputeDigest hashes the v1 canonical JSON of input and returns "v1:sha256:<hex>".
func ComputeDigest(input DigestInput) (string, error) {
	if input.Version == 0 {
		input.Version = pkgactions.ContractVersion
	}
	if input.Version != pkgactions.ContractVersion {
		return "", fmt.Errorf("unsupported digest version %d", input.Version)
	}
	if input.Parameters == nil {
		input.Parameters = map[string]any{}
	}
	if input.Changes == nil {
		input.Changes = []pkgactions.Change{}
	}
	return canonicalSHA256(input)
}

func canonicalSHA256(v any) (string, error) {
	canonical, err := CanonicalJSON(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return pkgactions.DigestPrefix + hex.EncodeToString(sum[:]), nil
}

// CanonicalJSON serializes v to deterministic v1 canonical JSON.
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
	var w canonicalWriter
	w.strEnc = json.NewEncoder(&w.strBuf)
	w.strEnc.SetEscapeHTML(false)
	if err := w.writeValue(generic); err != nil {
		return nil, err
	}
	return w.out.Bytes(), nil
}

type canonicalWriter struct {
	out    bytes.Buffer
	strBuf bytes.Buffer
	strEnc *json.Encoder
}

func (w *canonicalWriter) writeValue(v any) error {
	switch val := v.(type) {
	case nil:
		w.out.WriteString("null")
	case bool:
		w.out.WriteString(strconv.FormatBool(val))
	case string:
		return w.writeString(val)
	case json.Number:
		return w.writeNumber(val)
	case float64:
		return w.writeFloat(val)
	case []any:
		w.out.WriteByte('[')
		for i, elem := range val {
			if i > 0 {
				w.out.WriteByte(',')
			}
			if err := w.writeValue(elem); err != nil {
				return err
			}
		}
		w.out.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		w.out.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				w.out.WriteByte(',')
			}
			if err := w.writeString(k); err != nil {
				return err
			}
			w.out.WriteByte(':')
			if err := w.writeValue(val[k]); err != nil {
				return err
			}
		}
		w.out.WriteByte('}')
	default:
		return fmt.Errorf("unsupported canonical JSON type %T", v)
	}
	return nil
}

func (w *canonicalWriter) writeString(s string) error {
	w.strBuf.Reset()
	if err := w.strEnc.Encode(s); err != nil {
		return err
	}
	w.out.Write(bytes.TrimSuffix(w.strBuf.Bytes(), []byte("\n")))
	return nil
}

func (w *canonicalWriter) writeNumber(n json.Number) error {
	if i, err := n.Int64(); err == nil {
		w.out.WriteString(strconv.FormatInt(i, 10))
		return nil
	}
	if u, err := strconv.ParseUint(string(n), 10, 64); err == nil {
		w.out.WriteString(strconv.FormatUint(u, 10))
		return nil
	}
	f, err := n.Float64()
	if err != nil {
		return fmt.Errorf("invalid JSON number %q: %w", n, err)
	}
	return w.writeFloat(f)
}

func (w *canonicalWriter) writeFloat(f float64) error {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return errors.New("non-finite float is not allowed in canonical JSON")
	}
	if f == 0 {
		w.out.WriteByte('0')
		return nil
	}
	if math.Trunc(f) == f && f >= -9007199254740992 && f <= 9007199254740992 {
		w.out.WriteString(strconv.FormatInt(int64(f), 10))
		return nil
	}
	w.out.WriteString(strconv.FormatFloat(f, 'g', -1, 64))
	return nil
}
