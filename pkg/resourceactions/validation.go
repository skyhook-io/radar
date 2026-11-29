package resourceactions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
)

const (
	minScaleReplicas  int64 = 0
	maxScaleReplicas  int64 = 10000
	maxExecutionIDLen       = 128
)

// ValidateTargetRef validates target scope and name rules.
func ValidateTargetRef(target TargetRef, scope TargetScope) error {
	if strings.TrimSpace(target.Name) == "" || target.Name != strings.TrimSpace(target.Name) {
		return errors.New("target.name must be a non-empty string without leading or trailing whitespace")
	}
	switch scope {
	case ScopeNamespaced:
		if strings.TrimSpace(target.Namespace) == "" || target.Namespace != strings.TrimSpace(target.Namespace) {
			return errors.New("target.namespace is required for namespaced actions")
		}
	case ScopeCluster:
		if target.Namespace != "" {
			return errors.New("target.namespace must be omitted for cluster-scoped actions")
		}
	default:
		return fmt.Errorf("unsupported target scope %q", scope)
	}
	return nil
}

// ValidateExecutionID validates a caller-supplied executionId.
func ValidateExecutionID(id string) error {
	if len(id) == 0 || len(id) > maxExecutionIDLen {
		return fmt.Errorf("executionId must be 1 to %d characters", maxExecutionIDLen)
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		valid := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == ':'
		if !valid {
			return fmt.Errorf("executionId contains disallowed character %q", c)
		}
	}
	return nil
}

// ValidateParameters validates raw JSON parameters against the closed v1
// parameter schema for id.
func ValidateParameters(id ActionID, raw json.RawMessage) error {
	_, err := DecodeParameters(id, raw)
	return err
}

// DecodeParameters validates raw JSON parameters against the closed v1
// parameter schema for id and returns the typed parameter struct
// (ScaleParams, RollbackParams, or struct{}).
func DecodeParameters(id ActionID, raw json.RawMessage) (any, error) {
	spec, ok := catalogByID[id]
	if !ok {
		return nil, fmt.Errorf("unknown resource action %q", id)
	}
	switch spec.schema {
	case paramSchemaScale:
		n, err := decodeBoundedIntParam(raw, "replicas", minScaleReplicas, maxScaleReplicas)
		if err != nil {
			return nil, err
		}
		return ScaleParams{Replicas: int32(n)}, nil
	case paramSchemaRollback:
		n, err := decodeBoundedIntParam(raw, "revision", 1, math.MaxInt64)
		if err != nil {
			return nil, err
		}
		return RollbackParams{Revision: n}, nil
	default:
		return decodeNoParams(raw)
	}
}

func decodeNoParams(raw json.RawMessage) (any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return struct{}{}, nil
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, errors.New("parameters must be an object, not null")
	}
	fields, err := decodeStrictObjectMap(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid parameters: %w", err)
	}
	if len(fields) > 0 {
		keys := make([]string, 0, len(fields))
		for k := range fields {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		return nil, fmt.Errorf("invalid parameters: unknown field %q", keys[0])
	}
	return struct{}{}, nil
}

func decodeBoundedIntParam(raw json.RawMessage, field string, minVal, maxVal int64) (int64, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, fmt.Errorf("parameters.%s is required", field)
	}
	fields, err := decodeStrictObjectMap(trimmed)
	if err != nil {
		return 0, fmt.Errorf("invalid parameters: %w", err)
	}
	valRaw, ok := fields[field]
	if !ok {
		return 0, fmt.Errorf("parameters.%s is required", field)
	}
	if len(fields) != 1 {
		keys := make([]string, 0, len(fields))
		for k := range fields {
			if k != field {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		return 0, fmt.Errorf("invalid parameters: unknown field %q", keys[0])
	}
	s := string(bytes.TrimSpace(valRaw))
	if s == "" || s[0] == '+' {
		return 0, fmt.Errorf("parameters.%s must be an integer", field)
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parameters.%s must be an integer: got %s", field, s)
	}
	if n < minVal || n > maxVal {
		if maxVal == math.MaxInt64 {
			return 0, fmt.Errorf("parameters.%s must be at least %d", field, minVal)
		}
		return 0, fmt.Errorf("parameters.%s must be between %d and %d", field, minVal, maxVal)
	}
	return n, nil
}

func decodeStrictObjectMap(trimmed []byte) (map[string]json.RawMessage, error) {
	if len(trimmed) == 0 {
		return nil, errors.New("request body is required")
	}
	if trimmed[0] != '{' {
		return nil, errors.New("request body must be a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := scanStrictJSONValue(dec); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("unexpected trailing data after JSON object")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	return fields, nil
}

func scanStrictJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return fmt.Errorf("invalid JSON: %w", err)
			}
			key, ok := keyTok.(string)
			if !ok {
				return errors.New("invalid JSON object key")
			}
			if _, dup := seen[key]; dup {
				return fmt.Errorf("duplicate key %q", key)
			}
			seen[key] = struct{}{}
			if err := scanStrictJSONValue(dec); err != nil {
				return err
			}
		}
		endTok, err := dec.Token()
		if err != nil || endTok != json.Delim('}') {
			return errors.New("unterminated JSON object")
		}
	case '[':
		for dec.More() {
			if err := scanStrictJSONValue(dec); err != nil {
				return err
			}
		}
		endTok, err := dec.Token()
		if err != nil || endTok != json.Delim(']') {
			return errors.New("unterminated JSON array")
		}
	default:
		return fmt.Errorf("unexpected JSON token %q", delim)
	}
	return nil
}
