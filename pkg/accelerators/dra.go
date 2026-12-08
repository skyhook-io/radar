package accelerators

import (
	"fmt"
	"regexp"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// DRASliceInfo captures classified GPU inventory advertised by a populated
// Kubernetes DRA ResourceSlice (resource.k8s.io). Empty slices and slices
// containing only non-GPU typed devices are excluded.
//
// NodeName is empty when spec.nodeName is not set (e.g. pool- or selector-
// scoped slices). PoolName falls back to NodeName or slice Name when
// spec.pool.name is absent. ResourceSliceCount is spec.pool.resourceSliceCount
// (all slices declared in the pool, including slices without GPU devices).
type DRASliceInfo struct {
	Name               string
	NodeName           string
	PoolName           string
	PoolGeneration     int64
	ResourceSliceCount int64
	Driver             string
	Product            string
	DeviceCount        int64
}

// Strict positive CEL selector check for `device.driver == "<driver>"`:
//   - Rejects any negation (`!`, `!=`) or ternary (`?`) anywhere in the selector
//     so expressions like `device.driver == "gpu.nvidia.com" ? false : true` or
//     `! (device.driver == "gpu.nvidia.com")` never classify as GPU-only.
//   - Splits on top-level `||` and requires EVERY branch to have at least one
//     top-level `&&` conjunct of the exact form `device.driver == "<gpu-driver>"`
//     (optionally parenthesized), with every matched driver in the known GPU set.
var exactDriverEqConjunctRE = regexp.MustCompile(`^\(*\s*device\.driver\s*==\s*['"]([a-z0-9.-]+)['"]\s*\)*$`)

// GPUDeviceClasses returns a map of DeviceClass name -> GPU DRA driver for
// DeviceClasses whose CEL selectors affirmatively select a known GPU DRA driver.
func GPUDeviceClasses(classes []*unstructured.Unstructured) map[string]string {
	out := map[string]string{}
	for _, dc := range classes {
		if dc == nil {
			continue
		}
		selectors, found, _ := unstructured.NestedSlice(dc.Object, "spec", "selectors")
		if !found {
			continue
		}
		for _, item := range selectors {
			sel, ok := item.(map[string]any)
			if !ok {
				continue
			}
			expr, _, _ := unstructured.NestedString(sel, "cel", "expression")
			if driver := positiveGPUDriverInCEL(expr); driver != "" {
				out[dc.GetName()] = driver
				break
			}
		}
	}
	return out
}

func positiveGPUDriverInCEL(expr string) string {
	lower := strings.ToLower(strings.TrimSpace(expr))
	if lower == "" {
		return ""
	}
	// Conservatively reject any negation (`!`, `!=`) or ternary (`?`) expression.
	if strings.ContainsAny(lower, "!?") {
		return ""
	}
	// Strip outer balanced parens when the entire expression is wrapped once.
	branches := strings.Split(lower, "||")
	foundDriver := ""
	for _, branch := range branches {
		conjuncts := strings.Split(branch, "&&")
		branchDriver := ""
		for _, rawConj := range conjuncts {
			c := strings.TrimSpace(rawConj)
			m := exactDriverEqConjunctRE.FindStringSubmatch(c)
			if len(m) == 2 {
				candidate := m[1]
				if !IsGPUDRADriver(candidate) {
					return ""
				}
				if branchDriver == "" {
					branchDriver = candidate
				}
			} else if strings.Contains(c, "device.driver") {
				// Another predicate on device.driver (e.g. startsWith or in)
				// whose GPU exclusivity we cannot prove statically.
				return ""
			}
		}
		if branchDriver == "" {
			return ""
		}
		if foundDriver == "" {
			foundDriver = branchDriver
		}
	}
	return foundDriver
}

// ClassifyResourceSlice returns (info, true) only when slice is a populated
// GPU DRA ResourceSlice (known GPU driver AND at least one retained device
// after excluding entries whose explicit `type` attribute is non-"gpu"; untyped
// devices from a known GPU driver are retained).
func ClassifyResourceSlice(slice *unstructured.Unstructured) (DRASliceInfo, bool) {
	if slice == nil {
		return DRASliceInfo{}, false
	}
	driver, _, _ := unstructured.NestedString(slice.Object, "spec", "driver")
	driver = strings.TrimSpace(driver)
	if !IsGPUDRADriver(driver) {
		return DRASliceInfo{}, false
	}
	devices, found, _ := unstructured.NestedSlice(slice.Object, "spec", "devices")
	if !found || len(devices) == 0 {
		return DRASliceInfo{}, false
	}
	gpuDevices := filterDRAGPUDevices(devices)
	if len(gpuDevices) == 0 {
		return DRASliceInfo{}, false
	}
	nodeName, _, _ := unstructured.NestedString(slice.Object, "spec", "nodeName")
	poolName, _, _ := unstructured.NestedString(slice.Object, "spec", "pool", "name")
	poolGen, _, _ := unstructured.NestedInt64(slice.Object, "spec", "pool", "generation")
	sliceCount, _, _ := unstructured.NestedInt64(slice.Object, "spec", "pool", "resourceSliceCount")
	if poolName == "" {
		if nodeName != "" {
			poolName = nodeName
		} else {
			poolName = slice.GetName()
		}
	}
	product := extractDRAProduct(gpuDevices, driver)
	return DRASliceInfo{
		Name:               slice.GetName(),
		NodeName:           strings.TrimSpace(nodeName),
		PoolName:           strings.TrimSpace(poolName),
		PoolGeneration:     poolGen,
		ResourceSliceCount: sliceCount,
		Driver:             driver,
		Product:            product,
		DeviceCount:        int64(len(gpuDevices)),
	}, true
}

// filterDRAGPUDevices filters a ResourceSlice's device list to exclude
// non-whole-GPU partitionable sub-entries (such as MIG placements or auxiliary
// fabric devices) when the driver explicitly annotates a `type` attribute.
func filterDRAGPUDevices(devices []any) []any {
	out := make([]any, 0, len(devices))
	for _, raw := range devices {
		dev, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		attrs, found, _ := unstructured.NestedMap(dev, "basic", "attributes")
		if !found {
			attrs, _, _ = unstructured.NestedMap(dev, "attributes")
		}
		devType := strings.ToLower(firstAttributeString(attrs, "type"))
		if devType != "" && devType != "gpu" {
			continue
		}
		out = append(out, raw)
	}
	return out
}

func extractDRAProduct(devices []any, driver string) string {
	product := ""
	for _, raw := range devices {
		dev, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		attrs, found, _ := unstructured.NestedMap(dev, "basic", "attributes")
		if !found {
			attrs, _, _ = unstructured.NestedMap(dev, "attributes")
		}
		candidate := firstAttributeString(attrs, "productName", "model", "name")
		if candidate == "" {
			continue
		}
		if product == "" {
			product = candidate
		} else if product != candidate {
			return fmt.Sprintf("DRA %s", driver)
		}
	}
	if product != "" {
		return humanizeProductName(product)
	}
	return fmt.Sprintf("DRA %s", driver)
}

func firstAttributeString(attrs map[string]any, keys ...string) string {
	for _, k := range keys {
		raw, ok := attrs[k]
		if !ok {
			continue
		}
		if m, ok := raw.(map[string]any); ok {
			if s, ok := m["string"].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		if s, ok := raw.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// draPoolSliceMeta returns (driver, poolName, generation, resourceSliceCount, ok)
// for any ResourceSlice belonging to a known GPU DRA driver, including slices
// that contain zero retained GPU devices so pool generation completeness counts
// all slices in the pool rather than falsely marking mixed pools incomplete.
func draPoolSliceMeta(slice *unstructured.Unstructured) (driver, poolName string, generation, sliceCount int64, ok bool) {
	if slice == nil {
		return "", "", 0, 0, false
	}
	driver, _, _ = unstructured.NestedString(slice.Object, "spec", "driver")
	driver = strings.TrimSpace(driver)
	if !IsGPUDRADriver(driver) {
		return "", "", 0, 0, false
	}
	nodeName, _, _ := unstructured.NestedString(slice.Object, "spec", "nodeName")
	poolName, _, _ = unstructured.NestedString(slice.Object, "spec", "pool", "name")
	generation, _, _ = unstructured.NestedInt64(slice.Object, "spec", "pool", "generation")
	sliceCount, _, _ = unstructured.NestedInt64(slice.Object, "spec", "pool", "resourceSliceCount")
	if poolName == "" {
		if nodeName != "" {
			poolName = nodeName
		} else {
			poolName = slice.GetName()
		}
	}
	return driver, strings.TrimSpace(poolName), generation, sliceCount, true
}

// IsGPUResourceClaim reports whether claim is a typed GPU ResourceClaim —
// either its status.allocation names a known GPU DRA driver, or a
// spec.devices.requests entry affirmatively targets a discovered GPU
// DeviceClass (including firstAvailable alternatives where every alternative
// resolves to a GPU DeviceClass).
func IsGPUResourceClaim(claim *unstructured.Unstructured, gpuClasses map[string]string) bool {
	return gpuResourceClaimDriver(claim, gpuClasses) != ""
}

func gpuResourceClaimDriver(claim *unstructured.Unstructured, gpuClasses map[string]string) string {
	if claim == nil {
		return ""
	}
	if results, found, _ := unstructured.NestedSlice(claim.Object, "status", "allocation", "devices", "results"); found {
		for _, item := range results {
			res, ok := item.(map[string]any)
			if !ok {
				continue
			}
			driver, _, _ := unstructured.NestedString(res, "driver")
			driver = strings.TrimSpace(driver)
			if IsGPUDRADriver(driver) {
				return driver
			}
		}
	}
	if requests, found, _ := unstructured.NestedSlice(claim.Object, "spec", "devices", "requests"); found {
		for _, item := range requests {
			req, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if _, driver, ok := requestGPUDeviceClass(req, gpuClasses); ok && driver != "" {
				return driver
			}
		}
	}
	return ""
}

func requestGPUDeviceClass(req map[string]any, gpuClasses map[string]string) (dcName, driver string, ok bool) {
	// v1beta1 uses deviceClassName directly; v1beta2/v1 uses exactly.deviceClassName
	// or firstAvailable[].deviceClassName.
	direct, _, _ := unstructured.NestedString(req, "deviceClassName")
	if direct == "" {
		direct, _, _ = unstructured.NestedString(req, "exactly", "deviceClassName")
	}
	direct = strings.TrimSpace(direct)
	if direct != "" {
		if drv, exists := gpuClasses[direct]; exists {
			return direct, drv, true
		}
		return "", "", false
	}
	alts, found, _ := unstructured.NestedSlice(req, "firstAvailable")
	if !found || len(alts) == 0 {
		return "", "", false
	}
	// Only treat a firstAvailable request as GPU demand when every alternative
	// resolves to a GPU DeviceClass, avoiding false positives on mixed pools.
	var firstClass, firstDriver string
	for _, rawAlt := range alts {
		alt, isMap := rawAlt.(map[string]any)
		if !isMap {
			return "", "", false
		}
		altClass, _, _ := unstructured.NestedString(alt, "deviceClassName")
		altClass = strings.TrimSpace(altClass)
		drv, exists := gpuClasses[altClass]
		if !exists {
			return "", "", false
		}
		if firstClass == "" {
			firstClass = altClass
			firstDriver = drv
		}
	}
	return firstClass, firstDriver, firstClass != ""
}

// GPUClaimDrivers returns a map of "namespace/name" -> GPU DRA driver for all
// ResourceClaims that affirmatively express GPU demand (allocated GPU driver
// or GPU DeviceClass request).
func GPUClaimDrivers(claims []*unstructured.Unstructured, gpuClasses map[string]string) map[string]string {
	if len(claims) == 0 {
		return nil
	}
	out := map[string]string{}
	for _, claim := range claims {
		if driver := gpuResourceClaimDriver(claim, gpuClasses); driver != "" {
			out[claim.GetNamespace()+"/"+claim.GetName()] = driver
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// PodGPUClaimDrivers returns the count of distinct readable GPU ResourceClaims
// referenced by pod, grouped by DRA driver — covering both direct
// spec.resourceClaims[].resourceClaimName and template-generated
// status.resourceClaimStatuses[].resourceClaimName.
func PodGPUClaimDrivers(pod *corev1.Pod, claimDrivers map[string]string) map[string]int64 {
	if pod == nil || len(claimDrivers) == 0 {
		return nil
	}
	seen := map[string]string{}
	for _, ref := range pod.Spec.ResourceClaims {
		if ref.ResourceClaimName != nil && *ref.ResourceClaimName != "" {
			key := pod.Namespace + "/" + *ref.ResourceClaimName
			if drv, ok := claimDrivers[key]; ok {
				seen[key] = drv
			}
		}
	}
	for _, st := range pod.Status.ResourceClaimStatuses {
		if st.ResourceClaimName != nil && *st.ResourceClaimName != "" {
			key := pod.Namespace + "/" + *st.ResourceClaimName
			if drv, ok := claimDrivers[key]; ok {
				seen[key] = drv
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := map[string]int64{}
	for _, drv := range seen {
		out[drv]++
	}
	return out
}
