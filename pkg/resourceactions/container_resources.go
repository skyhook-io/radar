package resourceactions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	maxResourceQuantityLen     = 40
	maxLiveResourceQuantityLen = 64
)

// ContainerResourcesParams are the validated, canonical parameters for
// apps/Deployment/setContainerResources.
type ContainerResourcesParams struct {
	Container string `json:"container"`
	Resource  string `json:"resource"`
	Request   string `json:"request,omitempty"`
	Limit     string `json:"limit,omitempty"`
}

var (
	desiredQuantityRE    = regexp.MustCompile(`^([0-9]+(?:\.[0-9]{1,9})?|\.[0-9]{1,9})([a-zA-Z]*)$`)
	liveQuantityExponent = regexp.MustCompile(`[eE]([+-]?[0-9]+)$`)

	memoryUnitBytes = map[string]int64{
		"": 1, "k": 1e3, "M": 1e6, "G": 1e9, "T": 1e12, "P": 1e15, "E": 1e18,
		"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40, "Pi": 1 << 50, "Ei": 1 << 60,
	}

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
func CanonicalResourceValue(n int64, dimension string) string {
	if dimension == "cpu" {
		if n%1000 == 0 {
			return strconv.FormatInt(n/1000, 10)
		}
		return strconv.FormatInt(n, 10) + "m"
	}
	if n == 0 {
		return "0"
	}
	decimal := formatScaledInt64(n, 1000, decimalSISuffixes)
	binary := formatScaledInt64(n, 1024, binarySISuffixes)
	if len(binary) <= len(decimal) {
		return binary
	}
	return decimal
}

// ParseDesiredResourceQuantity parses and normalizes a user-supplied positive
// CPU or memory quantity using exact rational arithmetic before converting to
// 64-bit millicores ("cpu") or bytes ("memory").
func ParseDesiredResourceQuantity(raw, dimension string) (string, int64, error) {
	if raw == "" {
		return "", 0, nil
	}
	if len(raw) > maxResourceQuantityLen {
		return "", 0, fmt.Errorf("resource quantity may contain up to %d characters", maxResourceQuantityLen)
	}
	match := desiredQuantityRE.FindStringSubmatch(raw)
	if match == nil {
		return "", 0, fmt.Errorf("invalid %s quantity; use a positive decimal with a Kubernetes unit", dimension)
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
		return "", 0, fmt.Errorf("invalid %s unit", dimension)
	}
	number.Mul(number, new(big.Rat).SetInt64(unit))
	if !number.IsInt() || number.Sign() <= 0 || !number.Num().IsInt64() {
		return "", 0, fmt.Errorf("%s must be positive, fit in 64 bits, and be exact in millicores or bytes", dimension)
	}
	scaled := number.Num().Int64()
	return CanonicalResourceValue(scaled, dimension), scaled, nil
}

// ParseLiveResourceQuantity parses a non-negative Kubernetes quantity returned
// by the API server, bounding length and exponent width before delegating to
// k8s.io/apimachinery/pkg/api/resource.ParseQuantity.
func ParseLiveResourceQuantity(raw, dimension string) (string, int64, error) {
	if len(raw) > maxLiveResourceQuantityLen {
		return "", 0, errors.New("live resource quantity exceeds the supported range")
	}
	if exponent := liveQuantityExponent.FindStringSubmatch(raw); exponent != nil && len(strings.TrimLeft(exponent[1], "+-")) > 2 {
		return "", 0, errors.New("live resource exponent exceeds the supported range")
	}
	q, err := resource.ParseQuantity(raw)
	if err != nil || q.Sign() < 0 {
		return "", 0, errors.New("Kubernetes returned an invalid resource quantity")
	}
	scale := resource.Scale(0)
	bound := resource.NewQuantity(math.MaxInt64, resource.DecimalSI)
	if dimension == "cpu" {
		scale = resource.Milli
		bound = resource.NewMilliQuantity(math.MaxInt64, resource.DecimalSI)
	}
	if _, exact := q.AsScale(scale); !exact || q.Cmp(*bound) > 0 {
		return "", 0, fmt.Errorf("live %s cannot be represented exactly in millicores or bytes", dimension)
	}
	scaled := q.ScaledValue(scale)
	return CanonicalResourceValue(scaled, dimension), scaled, nil
}

func decodeContainerResourcesParams(raw json.RawMessage) (ContainerResourcesParams, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ContainerResourcesParams{}, errors.New("parameters are required for apps/Deployment/setContainerResources")
	}
	fields, err := decodeStrictObjectMap(trimmed)
	if err != nil {
		return ContainerResourcesParams{}, fmt.Errorf("invalid parameters: %w", err)
	}

	var unknown []string
	for k := range fields {
		switch k {
		case "container", "resource", "request", "limit":
		default:
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return ContainerResourcesParams{}, fmt.Errorf("invalid parameters: unknown field %q", unknown[0])
	}

	container, err := decodeRequiredNonEmptyString(fields, "container")
	if err != nil {
		return ContainerResourcesParams{}, err
	}
	if len(validation.IsDNS1123Label(container)) != 0 {
		return ContainerResourcesParams{}, errors.New("parameters.container must be a valid Kubernetes DNS-1123 container name")
	}

	dimension, err := decodeRequiredNonEmptyString(fields, "resource")
	if err != nil {
		return ContainerResourcesParams{}, err
	}
	if dimension != "cpu" && dimension != "memory" {
		return ContainerResourcesParams{}, errors.New(`parameters.resource must be "cpu" or "memory"`)
	}

	reqRaw, hasReq, err := decodeOptionalNonEmptyString(fields, "request")
	if err != nil {
		return ContainerResourcesParams{}, err
	}
	limRaw, hasLim, err := decodeOptionalNonEmptyString(fields, "limit")
	if err != nil {
		return ContainerResourcesParams{}, err
	}
	if !hasReq && !hasLim {
		return ContainerResourcesParams{}, errors.New("parameters must specify at least one of request or limit")
	}

	reqVal, _, err := ParseDesiredResourceQuantity(reqRaw, dimension)
	if err != nil {
		return ContainerResourcesParams{}, fmt.Errorf("parameters.request: %w", err)
	}
	limVal, _, err := ParseDesiredResourceQuantity(limRaw, dimension)
	if err != nil {
		return ContainerResourcesParams{}, fmt.Errorf("parameters.limit: %w", err)
	}

	return ContainerResourcesParams{
		Container: container,
		Resource:  dimension,
		Request:   reqVal,
		Limit:     limVal,
	}, nil
}

func decodeRequiredNonEmptyString(fields map[string]json.RawMessage, field string) (string, error) {
	raw, ok := fields[field]
	if !ok {
		return "", fmt.Errorf("parameters.%s is required", field)
	}
	return decodeNonEmptyJSONString(raw, field)
}

func decodeOptionalNonEmptyString(fields map[string]json.RawMessage, field string) (string, bool, error) {
	raw, ok := fields[field]
	if !ok {
		return "", false, nil
	}
	s, err := decodeNonEmptyJSONString(raw, field)
	if err != nil {
		return "", true, err
	}
	return s, true, nil
}

func decodeNonEmptyJSONString(raw json.RawMessage, field string) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", fmt.Errorf("parameters.%s must be a non-empty string", field)
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil || s == "" {
		return "", fmt.Errorf("parameters.%s must be a non-empty string", field)
	}
	return s, nil
}
