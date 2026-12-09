package accelerators

import (
	"fmt"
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
// spec.pool.name is absent.
type DRASliceInfo struct {
	Name        string
	NodeName    string
	PoolName    string
	Driver      string
	Product     string
	DeviceCount int64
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
	if !isGPUDRADriver(driver) {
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
	if poolName == "" {
		if nodeName != "" {
			poolName = nodeName
		} else {
			poolName = slice.GetName()
		}
	}
	product := extractDRAProduct(gpuDevices, driver)
	return DRASliceInfo{
		Name:        slice.GetName(),
		NodeName:    strings.TrimSpace(nodeName),
		PoolName:    strings.TrimSpace(poolName),
		Driver:      driver,
		Product:     product,
		DeviceCount: int64(len(gpuDevices)),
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
	if !isGPUDRADriver(driver) {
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

// HasCurrentDRAGPUSlices reports whether rawSlices contains at least one
// populated GPU ResourceSlice in the winning (highest) spec.pool.generation
// per (driver, pool) — matching BuildWorkspace's generation deduplication.
func HasCurrentDRAGPUSlices(rawSlices []*unstructured.Unstructured) bool {
	slices, _ := latestDRASlices(rawSlices)
	return len(slices) > 0
}

// IsGPUResourceClaim reports whether claim has an allocated device from a known
// GPU DRA driver in status.allocation.devices.results[].driver.
func IsGPUResourceClaim(claim *unstructured.Unstructured) bool {
	return gpuResourceClaimDriver(claim) != ""
}

func gpuResourceClaimDriver(claim *unstructured.Unstructured) string {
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
			if isGPUDRADriver(driver) {
				return driver
			}
		}
	}
	return ""
}

// GPUClaimDrivers returns a map of "namespace/name" -> GPU DRA driver for all
// ResourceClaims allocated to a known GPU DRA driver.
func GPUClaimDrivers(claims []*unstructured.Unstructured) map[string]string {
	if len(claims) == 0 {
		return nil
	}
	out := map[string]string{}
	for _, claim := range claims {
		if driver := gpuResourceClaimDriver(claim); driver != "" {
			out[claim.GetNamespace()+"/"+claim.GetName()] = driver
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// PodGPUClaimKeys returns a map of "namespace/claimName" -> GPU DRA driver for
// all distinct readable GPU ResourceClaims referenced by pod, covering both
// direct spec.resourceClaims[].resourceClaimName and template-generated
// status.resourceClaimStatuses[].resourceClaimName.
func PodGPUClaimKeys(pod *corev1.Pod, claimDrivers map[string]string) map[string]string {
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
	if ext := pod.Status.ExtendedResourceClaimStatus; ext != nil && ext.ResourceClaimName != "" {
		key := pod.Namespace + "/" + ext.ResourceClaimName
		if drv, ok := claimDrivers[key]; ok {
			seen[key] = drv
		}
	}
	if len(seen) == 0 {
		return nil
	}
	return seen
}

// DRABackedExtendedKeys returns the set of extended resource names on pod that
// Kubernetes satisfied via DRA (status.extendedResourceClaimStatus.requestMappings)
// rather than Node extended-resource allocatable counters.
func DRABackedExtendedKeys(pod *corev1.Pod) map[string]bool {
	if pod == nil || pod.Status.ExtendedResourceClaimStatus == nil || len(pod.Status.ExtendedResourceClaimStatus.RequestMappings) == 0 {
		return nil
	}
	out := map[string]bool{}
	for _, m := range pod.Status.ExtendedResourceClaimStatus.RequestMappings {
		if m.ResourceName != "" {
			out[m.ResourceName] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// PodGPUClaimDrivers returns the count of distinct readable GPU ResourceClaims
// referenced by pod, grouped by DRA driver.
func PodGPUClaimDrivers(pod *corev1.Pod, claimDrivers map[string]string) map[string]int64 {
	seen := PodGPUClaimKeys(pod, claimDrivers)
	if len(seen) == 0 {
		return nil
	}
	out := map[string]int64{}
	for _, drv := range seen {
		out[drv]++
	}
	return out
}
