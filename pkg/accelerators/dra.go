package accelerators

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// DRASliceInfo captures GPU inventory advertised by a populated Kubernetes DRA
// ResourceSlice (resource.k8s.io). Empty slices are ignored.
type DRASliceInfo struct {
	Name        string
	NodeName    string
	Driver      string
	Product     string
	DeviceCount int64
}

// DRAClaimInfo captures GPU demand expressed via a typed Kubernetes DRA
// ResourceClaim (resource.k8s.io).
type DRAClaimInfo struct {
	Namespace   string
	Name        string
	Driver      string
	DeviceClass string
	Allocated   bool
}

// GPUDeviceClasses returns a map of DeviceClass name -> GPU DRA driver for
// DeviceClasses whose CEL selectors reference a known GPU DRA driver.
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
			if driver := gpuDriverInCELExpression(expr); driver != "" {
				out[dc.GetName()] = driver
				break
			}
		}
	}
	return out
}

func gpuDriverInCELExpression(expr string) string {
	lower := strings.ToLower(expr)
	for _, driver := range []string{
		"gpu.nvidia.com",
		"dra.nvidia.com",
		"compute-domain.nvidia.com",
		"gpu.amd.com",
		"gpu.intel.com",
	} {
		if strings.Contains(lower, driver) {
			return driver
		}
	}
	return ""
}

// ClassifyResourceSlice returns (info, true) only when slice is a populated
// GPU DRA ResourceSlice (known GPU driver AND at least one advertised device).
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
	nodeName, _, _ := unstructured.NestedString(slice.Object, "spec", "nodeName")
	product := extractDRAProduct(devices, driver)
	return DRASliceInfo{
		Name:        slice.GetName(),
		NodeName:    strings.TrimSpace(nodeName),
		Driver:      driver,
		Product:     product,
		DeviceCount: int64(len(devices)),
	}, true
}

func extractDRAProduct(devices []any, driver string) string {
	product := ""
	for _, raw := range devices {
		dev, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		// DRA v1beta1/v1 puts attributes under basic.attributes or attributes.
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

// ClassifyResourceClaim returns (info, true) when claim is a typed GPU
// ResourceClaim — either its status.allocation names a known GPU DRA driver,
// or a spec.devices.requests entry targets a GPU DeviceClass.
func ClassifyResourceClaim(claim *unstructured.Unstructured, gpuClasses map[string]string) (DRAClaimInfo, bool) {
	if claim == nil {
		return DRAClaimInfo{}, false
	}
	if results, found, _ := unstructured.NestedSlice(claim.Object, "status", "allocation", "devices", "results"); found {
		for _, item := range results {
			res, ok := item.(map[string]any)
			if !ok {
				continue
			}
			driver, _, _ := unstructured.NestedString(res, "driver")
			if IsGPUDRADriver(driver) {
				return DRAClaimInfo{
					Namespace: claim.GetNamespace(),
					Name:      claim.GetName(),
					Driver:    strings.TrimSpace(driver),
					Allocated: true,
				}, true
			}
		}
	}
	if requests, found, _ := unstructured.NestedSlice(claim.Object, "spec", "devices", "requests"); found {
		for _, item := range requests {
			req, ok := item.(map[string]any)
			if !ok {
				continue
			}
			// v1beta1 uses deviceClassName directly; v1beta2/v1 also supports exactly.deviceClassName.
			dcName, _, _ := unstructured.NestedString(req, "deviceClassName")
			if dcName == "" {
				dcName, _, _ = unstructured.NestedString(req, "exactly", "deviceClassName")
			}
			dcName = strings.TrimSpace(dcName)
			if dcName == "" {
				continue
			}
			if driver, ok := gpuClasses[dcName]; ok {
				return DRAClaimInfo{
					Namespace:   claim.GetNamespace(),
					Name:        claim.GetName(),
					Driver:      driver,
					DeviceClass: dcName,
				}, true
			}
			if IsGPUDRADriver(dcName) {
				return DRAClaimInfo{
					Namespace:   claim.GetNamespace(),
					Name:        claim.GetName(),
					Driver:      dcName,
					DeviceClass: dcName,
				}, true
			}
		}
	}
	return DRAClaimInfo{}, false
}
