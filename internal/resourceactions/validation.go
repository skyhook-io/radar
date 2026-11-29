package resourceactions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	kjson "sigs.k8s.io/json"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

// PreconditionStrategy names how Radar guards a write on the API server.
// Guard mechanics stay internal to Radar; clients carry preconditions opaquely.
type PreconditionStrategy string

const (
	PreconditionResourceVersion PreconditionStrategy = "resource_version"
	PreconditionFieldTest       PreconditionStrategy = "field_test"
	PreconditionUIDOnly         PreconditionStrategy = "uid_only"
)

// FieldAssertion pins one JSON Pointer path and exact before-value for atomic JSON Patch test ops.
type FieldAssertion struct {
	Path  string `json:"path"`
	Value any    `json:"value"`
}

// Precondition is one internal per-object write guard serialized into
// FromPreview.Preconditions as opaque JSON and strictly parsed on return.
type Precondition struct {
	Object          pkgactions.ObjectRef `json:"object"`
	Strategy        PreconditionStrategy `json:"strategy"`
	UID             string               `json:"uid"`
	ResourceVersion string               `json:"resourceVersion,omitempty"`
	FieldTests      []FieldAssertion     `json:"fieldTests,omitempty"`
}

// UnmarshalStrictObject decodes a single JSON object into dst, rejecting null,
// non-objects, trailing tokens, duplicate keys, and unknown fields.
func UnmarshalStrictObject(data []byte, dst any) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return errors.New("request body is required")
	}
	if trimmed[0] != '{' {
		return errors.New("request body must be a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	if dec.More() {
		return errors.New("unexpected trailing data after JSON object")
	}
	var extra any
	if err := dec.Decode(&extra); err == nil {
		return errors.New("unexpected trailing data after JSON object")
	}
	strictErrs, err := kjson.UnmarshalStrict(trimmed, dst)
	if err != nil {
		return err
	}
	if len(strictErrs) > 0 {
		return errors.Join(strictErrs...)
	}
	return nil
}

// ParseAndValidateFromPreview strictly parses opaque preconditions and checks
// structural validity of a copy-through FromPreview block.
func ParseAndValidateFromPreview(fp *pkgactions.FromPreview) ([]Precondition, error) {
	if fp == nil {
		return nil, errors.New("fromPreview is required")
	}
	if !strings.HasPrefix(fp.Digest, pkgactions.DigestPrefix) || len(fp.Digest) != len(pkgactions.DigestPrefix)+64 {
		return nil, errors.New("fromPreview.digest must be a valid v1:sha256 digest")
	}
	for _, c := range fp.Digest[len(pkgactions.DigestPrefix):] {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return nil, errors.New("fromPreview.digest must contain lowercase hex")
		}
	}
	if fp.ActionVersion <= 0 {
		return nil, errors.New("fromPreview.actionVersion must be a positive integer")
	}
	if strings.TrimSpace(fp.APIVersion) == "" {
		return nil, errors.New("fromPreview.apiVersion is required")
	}
	if len(fp.Preconditions) == 0 {
		return nil, errors.New("fromPreview.preconditions must not be empty")
	}
	parsed := make([]Precondition, 0, len(fp.Preconditions))
	for i, raw := range fp.Preconditions {
		var pre Precondition
		if err := UnmarshalStrictObject(raw, &pre); err != nil {
			return nil, fmt.Errorf("fromPreview.preconditions[%d]: %w", i, err)
		}
		if strings.TrimSpace(pre.UID) == "" {
			return nil, fmt.Errorf("fromPreview.preconditions[%d].uid is required", i)
		}
		if strings.TrimSpace(pre.Object.APIVersion) == "" || strings.TrimSpace(pre.Object.Kind) == "" {
			return nil, fmt.Errorf("fromPreview.preconditions[%d].object must specify apiVersion and kind", i)
		}
		switch pre.Strategy {
		case PreconditionResourceVersion:
			if strings.TrimSpace(pre.ResourceVersion) == "" {
				return nil, fmt.Errorf("fromPreview.preconditions[%d].resourceVersion is required for strategy %q", i, pre.Strategy)
			}
			if len(pre.FieldTests) > 0 {
				return nil, fmt.Errorf("fromPreview.preconditions[%d].fieldTests must be omitted for strategy %q", i, pre.Strategy)
			}
		case PreconditionFieldTest:
			if len(pre.FieldTests) == 0 {
				return nil, fmt.Errorf("fromPreview.preconditions[%d].fieldTests is required for strategy %q", i, pre.Strategy)
			}
			if pre.ResourceVersion != "" {
				return nil, fmt.Errorf("fromPreview.preconditions[%d].resourceVersion must be omitted for strategy %q", i, pre.Strategy)
			}
			for j, ft := range pre.FieldTests {
				if !strings.HasPrefix(ft.Path, "/") {
					return nil, fmt.Errorf("fromPreview.preconditions[%d].fieldTests[%d].path must be a JSON pointer", i, j)
				}
			}
		case PreconditionUIDOnly:
			if pre.ResourceVersion != "" || len(pre.FieldTests) > 0 {
				return nil, fmt.Errorf("fromPreview.preconditions[%d] must not carry resourceVersion or fieldTests for strategy %q", i, pre.Strategy)
			}
		default:
			return nil, fmt.Errorf("fromPreview.preconditions[%d].strategy %q is not supported", i, pre.Strategy)
		}
		parsed = append(parsed, pre)
	}
	return parsed, nil
}

// MarshalPreconditions serializes internal preconditions into opaque wire JSON.
func MarshalPreconditions(pres []Precondition) ([]json.RawMessage, error) {
	out := make([]json.RawMessage, len(pres))
	for i, pre := range pres {
		b, err := json.Marshal(pre)
		if err != nil {
			return nil, err
		}
		out[i] = json.RawMessage(b)
	}
	return out, nil
}

// PreviewTargetUID best-effort extracts the primary target UID from an opaque
// FromPreview block for audit logging.
func PreviewTargetUID(fp *pkgactions.FromPreview) string {
	if fp == nil || len(fp.Preconditions) == 0 {
		return ""
	}
	var pre struct {
		UID string `json:"uid"`
	}
	if err := json.Unmarshal(fp.Preconditions[0], &pre); err != nil {
		return ""
	}
	return pre.UID
}
