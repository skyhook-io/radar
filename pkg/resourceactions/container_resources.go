package resourceactions

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strconv"
)

// ContainerResourceValue represents a canonical container CPU or memory quantity.
// Missing values compare by value in the action snapshot and serialize as null
// on responses. On requests, omission is the only way to retain a field.
type ContainerResourceValue string

func (v *ContainerResourceValue) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil || s == "" {
		return errors.New("resource action fields must be nonempty strings; omit a request or limit to keep it")
	}
	*v = ContainerResourceValue(s)
	return nil
}

func (v ContainerResourceValue) MarshalJSON() ([]byte, error) {
	if v == "" {
		return []byte("null"), nil
	}
	return json.Marshal(string(v))
}

// ContainerResourcePair holds the request and limit for one resource dimension
// ("cpu" or "memory") on a Deployment container.
type ContainerResourcePair struct {
	Request ContainerResourceValue `json:"request"`
	Limit   ContainerResourceValue `json:"limit"`
}

func (p ContainerResourcePair) String() string {
	request, limit := string(p.Request), string(p.Limit)
	if request == "" {
		request = "unset"
	}
	if limit == "" {
		limit = "unset"
	}
	return "request=" + request + ", limit=" + limit
}

// ContainerResourcesParams are the validated parameters for
// apps/Deployment/setContainerResources.
type ContainerResourcesParams struct {
	Container string                 `json:"container"`
	Resource  string                 `json:"resource"`
	Request   ContainerResourceValue `json:"request,omitempty"`
	Limit     ContainerResourceValue `json:"limit,omitempty"`
}

var desiredQuantityRE = regexp.MustCompile(`^([0-9]+(?:\.[0-9]{1,9})?|\.[0-9]{1,9})([a-zA-Z]*)$`)

var memoryUnitBytes = map[string]int64{
	"": 1, "k": 1e3, "M": 1e6, "G": 1e9, "T": 1e12, "P": 1e15, "E": 1e18,
	"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40, "Pi": 1 << 50, "Ei": 1 << 60,
}

var (
	decimalSISuffixes = [...]string{"", "k", "M", "G", "T", "P", "E"}
	binarySISuffixes  = [...]string{"", "Ki", "Mi", "Gi", "Ti", "Pi", "Ei"}
)

func formatScaledInt64(n, base int64, suffixes [7]string) string {
	idx := 0
	for n%base == 0 && idx < len(suffixes)-1 {
		n /= base
		idx++
	}
	return strconv.FormatInt(n, 10) + suffixes[idx]
}

// CanonicalResourceValue formats a non-negative integer count of millicores
// (for "cpu") or bytes (for "memory") using the shortest canonical Kubernetes
// quantity spelling.
func CanonicalResourceValue(n int64, dimension string) ContainerResourceValue {
	if dimension == "cpu" {
		if n%1000 == 0 {
			return ContainerResourceValue(strconv.FormatInt(n/1000, 10))
		}
		return ContainerResourceValue(strconv.FormatInt(n, 10) + "m")
	}
	if n == 0 {
		return "0"
	}
	decimal := formatScaledInt64(n, 1000, decimalSISuffixes)
	binary := formatScaledInt64(n, 1024, binarySISuffixes)
	if len(binary) <= len(decimal) {
		return ContainerResourceValue(binary)
	}
	return ContainerResourceValue(decimal)
}

// DesiredResourceQuantity parses and normalizes a user-supplied positive CPU or
// memory quantity using exact rational arithmetic before converting to 64-bit
// millicores or bytes.
func DesiredResourceQuantity(raw, dimension string) (ContainerResourceValue, error) {
	if raw == "" {
		return "", nil
	}
	if len(raw) > 40 {
		return "", errors.New("a resource quantity may contain up to 40 characters")
	}
	match := desiredQuantityRE.FindStringSubmatch(raw)
	if match == nil {
		return "", fmt.Errorf("invalid %s quantity; use a positive decimal with a Kubernetes unit", dimension)
	}
	unit := memoryUnitBytes[match[2]]
	if dimension == "cpu" {
		switch match[2] {
		case "":
			unit = 1000
		case "m":
			unit = 1
		default:
			unit = 0
		}
	}
	number, ok := new(big.Rat).SetString(match[1])
	if !ok || unit == 0 {
		return "", fmt.Errorf("invalid %s unit", dimension)
	}
	number.Mul(number, new(big.Rat).SetInt64(unit))
	if !number.IsInt() || number.Sign() <= 0 || !number.Num().IsInt64() {
		return "", fmt.Errorf("%s must be positive, fit in 64 bits and be exact in millicores or bytes", dimension)
	}
	return CanonicalResourceValue(number.Num().Int64(), dimension), nil
}

func isValidDNS1123Label(name string) bool {
	if len(name) == 0 || len(name) > maxLabelValueLength {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if isLower || isDigit {
			continue
		}
		if c == '-' && i > 0 && i < len(name)-1 {
			continue
		}
		return false
	}
	return true
}

// ValidateContainerResourcesParams validates a regular container name, resource
// dimension ("cpu" or "memory"), and at least one positive canonical quantity.
func ValidateContainerResourcesParams(container, dimension, request, limit string) (ContainerResourcesParams, error) {
	if !isValidDNS1123Label(container) || (dimension != "cpu" && dimension != "memory") || (request == "" && limit == "") {
		return ContainerResourcesParams{}, errors.New("setContainerResources requires a regular container name, resource cpu or memory, and a request or limit")
	}
	reqVal, err := DesiredResourceQuantity(request, dimension)
	if err != nil {
		return ContainerResourcesParams{}, err
	}
	limVal, err := DesiredResourceQuantity(limit, dimension)
	if err != nil {
		return ContainerResourcesParams{}, err
	}
	return ContainerResourcesParams{
		Container: container,
		Resource:  dimension,
		Request:   reqVal,
		Limit:     limVal,
	}, nil
}

// DecodeContainerResourcesParams strictly decodes and validates
// {"container": "...", "resource": "cpu"|"memory", "request"?: "...", "limit"?: "..."} JSON.
func DecodeContainerResourcesParams(raw json.RawMessage) (ContainerResourcesParams, error) {
	var wire struct {
		Container ContainerResourceValue `json:"container"`
		Resource  ContainerResourceValue `json:"resource"`
		Request   ContainerResourceValue `json:"request,omitempty"`
		Limit     ContainerResourceValue `json:"limit,omitempty"`
	}
	if err := DecodeStrictObject(raw, &wire); err != nil {
		return ContainerResourcesParams{}, err
	}
	return ValidateContainerResourcesParams(string(wire.Container), string(wire.Resource), string(wire.Request), string(wire.Limit))
}
