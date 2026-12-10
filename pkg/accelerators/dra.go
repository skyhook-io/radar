package accelerators

import (
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// DRASliceInfo captures classified GPU or MIG inventory advertised by a
// populated Kubernetes DRA ResourceSlice (resource.k8s.io). Empty slices and
// slices containing only non-GPU typed devices are excluded.
//
// DeviceCount is the total number of advertised GPU/MIG devices in the slice
// (0 when Unquantified is true, e.g. dynamic/overlapping DRA MIG). TaintedCount
// counts the subset of those advertised devices carrying blocking NoSchedule or
// NoExecute taints without subtracting them from DeviceCount.
//
// NodeName is empty when spec.nodeName is not set (e.g. pool- or selector-
// scoped slices). PoolName falls back to NodeName or slice Name when
// spec.pool.name is absent.
type DRASliceInfo struct {
	Name           string
	NodeName       string
	PoolName       string
	Driver         string
	Product        string
	MIGProfile     string
	DeviceCount    int64
	TaintedCount   int64
	DeviceNames    []string
	Unquantified   bool
	PoolIncomplete bool
	PoolDuplicate  bool
}

// DRAInventory is the single-pass, winning-generation inventory parsed from a
// cluster's DRA ResourceSlices. Reuse it across discovery, issue prefiltering,
// and BuildWorkspace so each request parses ResourceSlices at most once.
type DRAInventory struct {
	WholeGPUSlices []DRASliceInfo
	MIGSlices      []DRASliceInfo
	Incomplete     bool
	// DuplicatePools tracks "<driver>\x00<pool>" pools whose winning-generation
	// slices declare the same device name more than once. Kubernetes rejects
	// duplicate-device pools for allocation, so supply and claim joins are
	// withheld while slices remain inspectable.
	DuplicatePools map[string]bool
	NodeNames      []string
}

// HasSlices reports whether the winning pool generations contain at least one
// populated GPU or MIG DRA ResourceSlice.
func (inv *DRAInventory) HasSlices() bool {
	return inv != nil && (len(inv.WholeGPUSlices) > 0 || len(inv.MIGSlices) > 0)
}

type rawDRASlice struct {
	name             string
	driver           string
	nodeName         string
	poolName         string
	generation       int64
	sliceCount       int64
	devices          []any
	hasSharedCounter bool
}

// extractRawDRASlice reads a GPU DRA ResourceSlice's fields directly from its
// map without deep-copying spec.devices. Returns ok=false for nil or non-GPU drivers.
func extractRawDRASlice(slice *unstructured.Unstructured) (rawDRASlice, bool) {
	if slice == nil || slice.Object == nil {
		return rawDRASlice{}, false
	}
	spec, ok := slice.Object["spec"].(map[string]any)
	if !ok {
		return rawDRASlice{}, false
	}
	driver, _ := spec["driver"].(string)
	driver = strings.TrimSpace(driver)
	if !isGPUDRADriver(driver) {
		return rawDRASlice{}, false
	}
	nodeName, _ := spec["nodeName"].(string)
	nodeName = strings.TrimSpace(nodeName)
	poolName := ""
	var generation, sliceCount int64
	if pool, ok := spec["pool"].(map[string]any); ok {
		poolName, _ = pool["name"].(string)
		poolName = strings.TrimSpace(poolName)
		generation = anyInt64(pool["generation"])
		sliceCount = anyInt64(pool["resourceSliceCount"])
	}
	if poolName == "" {
		if nodeName != "" {
			poolName = nodeName
		} else {
			poolName = slice.GetName()
		}
	}
	devices, _ := spec["devices"].([]any)
	sharedCounters, _ := spec["sharedCounters"].([]any)
	return rawDRASlice{
		name:             slice.GetName(),
		driver:           driver,
		nodeName:         nodeName,
		poolName:         poolName,
		generation:       generation,
		sliceCount:       sliceCount,
		devices:          devices,
		hasSharedCounter: len(sharedCounters) > 0,
	}, true
}

func anyInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	default:
		return 0
	}
}

func draDeviceNodeName(dev map[string]any, sliceNodeName string) string {
	if sliceNodeName != "" {
		return sliceNodeName
	}
	if n, ok := dev["nodeName"].(string); ok {
		if trimmed := strings.TrimSpace(n); trimmed != "" {
			return trimmed
		}
	}
	if basic, ok := dev["basic"].(map[string]any); ok {
		if n, ok := basic["nodeName"].(string); ok {
			if trimmed := strings.TrimSpace(n); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func draDeviceAttrs(dev map[string]any) map[string]any {
	if basic, ok := dev["basic"].(map[string]any); ok {
		if attrs, ok := basic["attributes"].(map[string]any); ok {
			return attrs
		}
	}
	if attrs, ok := dev["attributes"].(map[string]any); ok {
		return attrs
	}
	return nil
}

func draDeviceConsumesCounters(dev map[string]any) bool {
	if basic, ok := dev["basic"].(map[string]any); ok {
		if cc, ok := basic["consumesCounters"].([]any); ok && len(cc) > 0 {
			return true
		}
	}
	if cc, ok := dev["consumesCounters"].([]any); ok && len(cc) > 0 {
		return true
	}
	return false
}

// draDeviceHasBlockingTaint reports whether a DRA device carries a NoSchedule
// or NoExecute taint (e.g. NVIDIA DRA health checking marking a lost/XID-faulted
// GPU unschedulable while keeping it in the ResourceSlice).
func draDeviceHasBlockingTaint(dev map[string]any) bool {
	checkList := func(rawList any) bool {
		taints, ok := rawList.([]any)
		if !ok {
			return false
		}
		for _, item := range taints {
			t, ok := item.(map[string]any)
			if !ok {
				continue
			}
			effect, _ := t["effect"].(string)
			if effect == "NoSchedule" || effect == "NoExecute" {
				return true
			}
		}
		return false
	}
	if basic, ok := dev["basic"].(map[string]any); ok {
		if checkList(basic["taints"]) {
			return true
		}
	}
	return checkList(dev["taints"])
}

func countDRATaintedDevices(devices []any) (tainted int64) {
	for _, raw := range devices {
		dev, ok := raw.(map[string]any)
		if ok && draDeviceHasBlockingTaint(dev) {
			tainted++
		}
	}
	return tainted
}

// ParseDRASlices parses rawSlices in a single pass, retaining only the highest
// spec.pool.generation per (driver, pool), classifying both whole-GPU devices
// and static/dynamic MIG devices, detecting incomplete pool publications, and
// collecting unique current-generation GPU Node names.
func ParseDRASlices(rawSlices []*unstructured.Unstructured) *DRAInventory {
	inv := &DRAInventory{}
	if len(rawSlices) == 0 {
		return inv
	}
	type poolKey struct {
		driver string
		pool   string
	}
	maxGen := map[poolKey]int64{}
	parsed := make([]rawDRASlice, 0, len(rawSlices))
	for _, raw := range rawSlices {
		s, ok := extractRawDRASlice(raw)
		if !ok {
			continue
		}
		pk := poolKey{driver: s.driver, pool: s.poolName}
		if prev, exists := maxGen[pk]; !exists || s.generation > prev {
			maxGen[pk] = s.generation
		}
		parsed = append(parsed, s)
	}
	if len(parsed) == 0 {
		return inv
	}

	countByPool := map[poolKey]int64{}
	expectedByPool := map[poolKey]int64{}
	poolHasSharedCounters := map[poolKey]bool{}
	winning := make([]rawDRASlice, 0, len(parsed))
	for _, s := range parsed {
		pk := poolKey{driver: s.driver, pool: s.poolName}
		if s.generation != maxGen[pk] {
			continue
		}
		winning = append(winning, s)
		countByPool[pk]++
		if s.sliceCount > expectedByPool[pk] {
			expectedByPool[pk] = s.sliceCount
		}
		if s.hasSharedCounter {
			poolHasSharedCounters[pk] = true
		}
	}
	incompletePool := map[poolKey]bool{}
	for pk, expected := range expectedByPool {
		if expected > 0 && countByPool[pk] < expected {
			incompletePool[pk] = true
			inv.Incomplete = true
		}
	}
	// Detect duplicate device names within the winning generation of a pool
	// (Kubernetes requires unique device names per (driver, pool) and rejects
	// the duplicate pool for allocation). Mark the pool duplicate separately from
	// missing-slice publication so supply and claim attribution are withheld with
	// accurate status copy while slices remain visible.
	type poolDevKey struct {
		driver string
		pool   string
		device string
	}
	duplicatePool := map[poolKey]bool{}
	devSeen := map[poolDevKey]bool{}
	for _, s := range winning {
		pk := poolKey{driver: s.driver, pool: s.poolName}
		for _, rawDev := range s.devices {
			dev, ok := rawDev.(map[string]any)
			if !ok {
				continue
			}
			devName, _ := dev["name"].(string)
			if devName == "" {
				continue
			}
			pdk := poolDevKey{driver: s.driver, pool: s.poolName, device: devName}
			if devSeen[pdk] {
				duplicatePool[pk] = true
				inv.Incomplete = true
				if inv.DuplicatePools == nil {
					inv.DuplicatePools = map[string]bool{}
				}
				inv.DuplicatePools[s.driver+"\x00"+s.poolName] = true
			} else {
				devSeen[pdk] = true
			}
		}
	}

	type draGroupKind int
	const (
		draGroupWholeGPU draGroupKind = iota
		draGroupStaticMIG
		draGroupUnquantifiedMIG
		draGroupStaticAMDPartition
		draGroupUnquantifiedAMDGPU
		draGroupUnquantifiedAMDPartition
	)
	type draGroupKey struct {
		kind    draGroupKind
		node    string
		profile string
		product string
	}

	nodeSeen := map[string]struct{}{}
	for _, s := range winning {
		if len(s.devices) == 0 {
			continue
		}
		pk := poolKey{driver: s.driver, pool: s.poolName}
		hasShared := poolHasSharedCounters[pk]
		// Group devices by kind, effective Node, partition profile, and per-device
		// observed product so unlabeled devices never inherit a sibling's model
		// and counter-backed partitionable placements (including slices without
		// an explicit `type` attribute) stay unquantified.
		grouped := map[draGroupKey][]any{}
		for _, rawDev := range s.devices {
			dev, ok := rawDev.(map[string]any)
			if !ok {
				continue
			}
			effNode := draDeviceNodeName(dev, s.nodeName)
			attrs := draDeviceAttrs(dev)
			devType := strings.ToLower(firstAttributeString(attrs, "type"))
			profile := firstAttributeStringWithSuffix(attrs, "profile", "migProfile")
			consumesCounters := draDeviceConsumesCounters(dev)
			product := extractDRADeviceProduct(dev, s.driver)

			isMIGPartition := devType == "mig" || ((devType == "" || devType == "gpu") && (profile != "" || consumesCounters))
			if isMIGPartition {
				if !hasShared && !consumesCounters && profile != "" {
					k := draGroupKey{kind: draGroupStaticMIG, node: effNode, profile: profile, product: product}
					grouped[k] = append(grouped[k], rawDev)
				} else {
					k := draGroupKey{kind: draGroupUnquantifiedMIG, node: effNode, product: product}
					grouped[k] = append(grouped[k], rawDev)
				}
				continue
			}
			// ROCm/k8s-gpu-dra-driver emits type "amdgpu" for whole AMD GPUs
			// (including auto-partition SPX offers backed by consumesCounters),
			// "amdgpu-partition" for static or auto-partition DPX/CPX partitions,
			// and "amdgpu-synthetic-partition" for synthetic overlapping partitions.
			// Keep counter-backed whole-GPU offers distinct from partition offers
			// while keeping both unquantified because they compete for the same
			// physical GPU counters.
			if devType == "amdgpu" && consumesCounters {
				k := draGroupKey{kind: draGroupUnquantifiedAMDGPU, node: effNode, product: product}
				grouped[k] = append(grouped[k], rawDev)
				continue
			}
			if devType == "amdgpu-partition" || devType == "amdgpu-synthetic-partition" {
				partProfile := firstAttributeStringWithSuffix(attrs, "partitionProfile")
				if devType == "amdgpu-partition" && !hasShared && !consumesCounters {
					k := draGroupKey{kind: draGroupStaticAMDPartition, node: effNode, profile: partProfile, product: product}
					grouped[k] = append(grouped[k], rawDev)
				} else {
					k := draGroupKey{kind: draGroupUnquantifiedAMDPartition, node: effNode, product: product}
					grouped[k] = append(grouped[k], rawDev)
				}
				continue
			}
			if devType == "" || devType == "gpu" || devType == "amdgpu" {
				k := draGroupKey{kind: draGroupWholeGPU, node: effNode, product: product}
				grouped[k] = append(grouped[k], rawDev)
			}
		}
		if len(grouped) == 0 {
			continue
		}
		keys := make([]draGroupKey, 0, len(grouped))
		for k := range grouped {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].kind != keys[j].kind {
				return keys[i].kind < keys[j].kind
			}
			if keys[i].node != keys[j].node {
				return keys[i].node < keys[j].node
			}
			if keys[i].profile != keys[j].profile {
				return keys[i].profile < keys[j].profile
			}
			return keys[i].product < keys[j].product
		})
		for _, k := range keys {
			devs := grouped[k]
			tainted := countDRATaintedDevices(devs)
			if k.node != "" {
				nodeSeen[k.node] = struct{}{}
			}
			switch k.kind {
			case draGroupWholeGPU:
				// Report total advertised devices in the slice without subtracting
				// tolerable NoSchedule/NoExecute taints (claims with matching
				// tolerations can still schedule onto tainted DRA devices).
				inv.WholeGPUSlices = append(inv.WholeGPUSlices, DRASliceInfo{
					Name:           s.name,
					NodeName:       k.node,
					PoolName:       s.poolName,
					Driver:         s.driver,
					Product:        k.product,
					DeviceCount:    int64(len(devs)),
					TaintedCount:   tainted,
					DeviceNames:    extractDRADeviceNames(devs),
					PoolIncomplete: incompletePool[pk],
					PoolDuplicate:  duplicatePool[pk],
				})
			case draGroupStaticAMDPartition:
				product := k.product
				if k.profile != "" {
					if !strings.Contains(strings.ToLower(product), strings.ToLower(k.profile)) {
						product = fmt.Sprintf("%s (%s)", product, k.profile)
					}
				} else if !strings.Contains(strings.ToLower(product), "partition") {
					product = product + " (partition)"
				}
				inv.WholeGPUSlices = append(inv.WholeGPUSlices, DRASliceInfo{
					Name:           s.name,
					NodeName:       k.node,
					PoolName:       s.poolName,
					Driver:         s.driver,
					Product:        product,
					DeviceCount:    int64(len(devs)),
					TaintedCount:   tainted,
					DeviceNames:    extractDRADeviceNames(devs),
					PoolIncomplete: incompletePool[pk],
					PoolDuplicate:  duplicatePool[pk],
				})
			case draGroupUnquantifiedAMDGPU:
				product := k.product
				if !strings.Contains(strings.ToLower(product), "dra gpu") {
					product = product + " (DRA GPU)"
				}
				inv.WholeGPUSlices = append(inv.WholeGPUSlices, DRASliceInfo{
					Name:           s.name,
					NodeName:       k.node,
					PoolName:       s.poolName,
					Driver:         s.driver,
					Product:        product,
					DeviceCount:    0,
					TaintedCount:   tainted,
					DeviceNames:    extractDRADeviceNames(devs),
					Unquantified:   true,
					PoolIncomplete: incompletePool[pk],
					PoolDuplicate:  duplicatePool[pk],
				})
			case draGroupUnquantifiedAMDPartition:
				product := k.product
				if !strings.Contains(strings.ToLower(product), "partition") {
					product = product + " (DRA partition)"
				}
				inv.WholeGPUSlices = append(inv.WholeGPUSlices, DRASliceInfo{
					Name:           s.name,
					NodeName:       k.node,
					PoolName:       s.poolName,
					Driver:         s.driver,
					Product:        product,
					DeviceCount:    0,
					TaintedCount:   tainted,
					DeviceNames:    extractDRADeviceNames(devs),
					Unquantified:   true,
					PoolIncomplete: incompletePool[pk],
					PoolDuplicate:  duplicatePool[pk],
				})
			case draGroupStaticMIG:
				product := k.product
				if !strings.Contains(strings.ToLower(product), "mig") {
					product = fmt.Sprintf("%s MIG %s", product, k.profile)
				}
				inv.MIGSlices = append(inv.MIGSlices, DRASliceInfo{
					Name:           s.name,
					NodeName:       k.node,
					PoolName:       s.poolName,
					Driver:         s.driver,
					Product:        product,
					MIGProfile:     k.profile,
					DeviceCount:    int64(len(devs)),
					TaintedCount:   tainted,
					DeviceNames:    extractDRADeviceNames(devs),
					PoolIncomplete: incompletePool[pk],
					PoolDuplicate:  duplicatePool[pk],
				})
			case draGroupUnquantifiedMIG:
				product := k.product
				if !strings.Contains(strings.ToLower(product), "mig") {
					product = product + " (DRA MIG)"
				}
				inv.MIGSlices = append(inv.MIGSlices, DRASliceInfo{
					Name:           s.name,
					NodeName:       k.node,
					PoolName:       s.poolName,
					Driver:         s.driver,
					Product:        product,
					DeviceCount:    0,
					TaintedCount:   tainted,
					DeviceNames:    extractDRADeviceNames(devs),
					Unquantified:   true,
					PoolIncomplete: incompletePool[pk],
					PoolDuplicate:  duplicatePool[pk],
				})
			}
		}
	}
	if len(nodeSeen) > 0 {
		inv.NodeNames = make([]string, 0, len(nodeSeen))
		for n := range nodeSeen {
			inv.NodeNames = append(inv.NodeNames, n)
		}
		sort.Strings(inv.NodeNames)
	}
	return inv
}

// ClassifyResourceSlice returns (info, true) only when slice is a populated
// GPU DRA ResourceSlice (known GPU driver AND at least one retained device
// after excluding entries whose explicit `type` attribute is non-"gpu"; untyped
// devices from a known GPU driver are retained).
func ClassifyResourceSlice(slice *unstructured.Unstructured) (DRASliceInfo, bool) {
	s, ok := extractRawDRASlice(slice)
	if !ok || len(s.devices) == 0 {
		return DRASliceInfo{}, false
	}
	gpuDevices := filterDRAGPUDevices(s.devices)
	if len(gpuDevices) == 0 {
		return DRASliceInfo{}, false
	}
	tainted := countDRATaintedDevices(gpuDevices)
	return DRASliceInfo{
		Name:         s.name,
		NodeName:     s.nodeName,
		PoolName:     s.poolName,
		Driver:       s.driver,
		Product:      extractDRAProduct(gpuDevices, s.driver),
		DeviceCount:  int64(len(gpuDevices)),
		TaintedCount: tainted,
		DeviceNames:  extractDRADeviceNames(gpuDevices),
	}, true
}

func extractDRADeviceNames(devices []any) []string {
	out := make([]string, 0, len(devices))
	for _, raw := range devices {
		dev, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if name, ok := dev["name"].(string); ok {
			if trimmed := strings.TrimSpace(name); trimmed != "" {
				out = append(out, trimmed)
			}
		}
	}
	return out
}

// filterDRAGPUDevices filters a ResourceSlice's device list to exclude
// non-whole-GPU partitionable sub-entries (such as MIG placements, AMD
// partitions, or auxiliary fabric devices) when the driver explicitly
// annotates a `type` attribute.
func filterDRAGPUDevices(devices []any) []any {
	out := make([]any, 0, len(devices))
	for _, raw := range devices {
		dev, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		attrs := draDeviceAttrs(dev)
		devType := strings.ToLower(firstAttributeString(attrs, "type"))
		if devType != "" && devType != "gpu" && devType != "amdgpu" {
			continue
		}
		if firstAttributeStringWithSuffix(attrs, "profile", "migProfile") != "" ||
			draDeviceConsumesCounters(dev) {
			continue
		}
		out = append(out, raw)
	}
	return out
}

func extractDRADeviceProduct(dev map[string]any, driver string) string {
	if dev != nil {
		if candidate := firstAttributeString(draDeviceAttrs(dev), "productName", "model", "name"); candidate != "" {
			return humanizeProductName(candidate)
		}
	}
	return fmt.Sprintf("DRA %s", driver)
}

func extractDRAProduct(devices []any, driver string) string {
	product := ""
	for _, raw := range devices {
		dev, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		candidate := firstAttributeString(draDeviceAttrs(dev), "productName", "model", "name")
		if candidate == "" {
			return fmt.Sprintf("DRA %s", driver)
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

// firstAttributeStringWithSuffix checks exact attribute names first, then any
// driver-qualified attribute key ending with "/<key>" (e.g. "gpu.nvidia.com/profile"),
// scanning keys in sorted order for determinism.
func firstAttributeStringWithSuffix(attrs map[string]any, keys ...string) string {
	if s := firstAttributeString(attrs, keys...); s != "" {
		return s
	}
	if len(attrs) == 0 {
		return ""
	}
	attrNames := make([]string, 0, len(attrs))
	for k := range attrs {
		attrNames = append(attrNames, k)
	}
	sort.Strings(attrNames)
	for _, suffix := range keys {
		tail := "/" + suffix
		for _, k := range attrNames {
			if strings.HasSuffix(k, tail) {
				if s := firstAttributeString(attrs, k); s != "" {
					return s
				}
			}
		}
	}
	return ""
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

// HasCurrentDRAGPUSlices reports whether rawSlices contains at least one
// populated GPU or MIG ResourceSlice in the winning (highest) spec.pool.generation
// per (driver, pool) — matching BuildWorkspace's generation deduplication.
func HasCurrentDRAGPUSlices(rawSlices []*unstructured.Unstructured) bool {
	return ParseDRASlices(rawSlices).HasSlices()
}

// IsGPUResourceClaim reports whether claim has an allocated device from a known
// GPU DRA driver in status.allocation.devices.results[].driver. Unallocated
// claims are not classified from DeviceClass names because Kubernetes defines
// DeviceClass names independently of device selectors.
func IsGPUResourceClaim(claim *unstructured.Unstructured) bool {
	return gpuResourceClaimDriver(claim) != ""
}

type draClaimDeviceRef struct {
	driver string
	pool   string
	device string
}

// draClaimDeviceRefs returns all allocated non-admin GPU device references from
// status.allocation.devices.results[]. Entries with adminAccess: true are
// skipped (matching NVIDIA/KAI-Scheduler) so diagnostic or monitoring pods do
// not appear as GPU holders or double-count devices.
func draClaimDeviceRefs(claim *unstructured.Unstructured) []draClaimDeviceRef {
	if claim == nil {
		return nil
	}
	results, found, _ := unstructured.NestedSlice(claim.Object, "status", "allocation", "devices", "results")
	if !found || len(results) == 0 {
		return nil
	}
	var out []draClaimDeviceRef
	for _, item := range results {
		res, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if adminAccess, found, _ := unstructured.NestedBool(res, "adminAccess"); found && adminAccess {
			continue
		}
		driver, _, _ := unstructured.NestedString(res, "driver")
		driver = strings.TrimSpace(driver)
		if !isGPUDRADriver(driver) {
			continue
		}
		pool, _, _ := unstructured.NestedString(res, "pool")
		device, _, _ := unstructured.NestedString(res, "device")
		out = append(out, draClaimDeviceRef{
			driver: driver,
			pool:   strings.TrimSpace(pool),
			device: strings.TrimSpace(device),
		})
	}
	return out
}

// draClaimAllocatedNonGPU reports whether claim has a non-empty device
// allocation with no non-admin GPU driver allocations (e.g. non-GPU drivers or
// adminAccess-only diagnostic GPU attachments).
func draClaimAllocatedNonGPU(claim *unstructured.Unstructured) bool {
	if claim == nil {
		return false
	}
	results, found, _ := unstructured.NestedSlice(claim.Object, "status", "allocation", "devices", "results")
	if !found || len(results) == 0 {
		return false
	}
	return len(draClaimDeviceRefs(claim)) == 0
}

func gpuResourceClaimDriver(claim *unstructured.Unstructured) string {
	refs := draClaimDeviceRefs(claim)
	if len(refs) == 0 {
		return ""
	}
	return refs[0].driver
}

// podHasUnresolvedDeviceClassKey reports whether pod requests any
// deviceclass.resource.kubernetes.io/* extended resource key. Without reading
// DeviceClass objects, an unallocated DeviceClass key cannot be proven GPU vs
// non-GPU, so callers must not emit an unqualified exact 0 pending count or
// podHasUnresolvedDeviceClassKey reports whether pod requests a Kubernetes 1.34+
// implicit DRA DeviceClass extended resource (deviceclass.resource.kubernetes.io/*)
// whose backing implicit ResourceClaim has not yet been resolved (neither proven
// GPU nor positively allocated to a non-GPU driver).
func podHasUnresolvedDeviceClassKey(pod *corev1.Pod, allocatedNonGPU map[string]bool, gpuClaimDrivers map[string]string) bool {
	if pod == nil {
		return false
	}
	var resolvedDRABacked map[string]bool
	if ext := pod.Status.ExtendedResourceClaimStatus; ext != nil && ext.ResourceClaimName != "" {
		extKey := pod.Namespace + "/" + ext.ResourceClaimName
		if gpuClaimDrivers[extKey] != "" || allocatedNonGPU[extKey] {
			if len(ext.RequestMappings) == 0 {
				return false
			}
			resolvedDRABacked = DRABackedExtendedKeys(pod)
		}
	}
	checkList := func(rl corev1.ResourceList) bool {
		for k, q := range rl {
			if q.Value() <= 0 {
				continue
			}
			ks := string(k)
			if strings.HasPrefix(ks, DRADeviceClassResourcePrefix) && !resolvedDRABacked[ks] {
				return true
			}
		}
		return false
	}
	for _, c := range pod.Spec.Containers {
		if checkList(c.Resources.Requests) || checkList(c.Resources.Limits) {
			return true
		}
	}
	for _, c := range pod.Spec.InitContainers {
		if checkList(c.Resources.Requests) || checkList(c.Resources.Limits) {
			return true
		}
	}
	return false
}

// podHasUnresolvedDRAClaim reports whether pod references any DRA ResourceClaim
// (explicit spec.resourceClaims or status.extendedResourceClaimStatus) that is
// neither confirmed as a GPU claim nor positively proven non-GPU (i.e. missing
// from the informer cache or still lacking status.allocation).
func podHasUnresolvedDRAClaim(pod *corev1.Pod, allocatedNonGPU map[string]bool, gpuClaimDrivers map[string]string) bool {
	if pod == nil {
		return false
	}
	if len(pod.Spec.ResourceClaims) > 0 {
		statusSeen := make(map[string]bool, len(pod.Status.ResourceClaimStatuses))
		statusByRef := make(map[string]string, len(pod.Status.ResourceClaimStatuses))
		for _, st := range pod.Status.ResourceClaimStatuses {
			if st.Name == "" {
				continue
			}
			statusSeen[st.Name] = true
			if st.ResourceClaimName != nil && *st.ResourceClaimName != "" {
				statusByRef[st.Name] = *st.ResourceClaimName
			}
		}
		for _, ref := range pod.Spec.ResourceClaims {
			claimName := ""
			if ref.ResourceClaimName != nil && *ref.ResourceClaimName != "" {
				claimName = *ref.ResourceClaimName
			} else if gen := statusByRef[ref.Name]; gen != "" {
				claimName = gen
			} else if statusSeen[ref.Name] {
				// Per Kubernetes PodResourceClaimStatus contract, a matching status
				// entry with nil resourceClaimName means no claim was needed.
				continue
			}
			if claimName == "" {
				return true
			}
			key := pod.Namespace + "/" + claimName
			if gpuClaimDrivers[key] != "" || allocatedNonGPU[key] {
				continue
			}
			return true
		}
	}
	if ext := pod.Status.ExtendedResourceClaimStatus; ext != nil && ext.ResourceClaimName != "" {
		key := pod.Namespace + "/" + ext.ResourceClaimName
		if gpuClaimDrivers[key] == "" && !allocatedNonGPU[key] {
			return true
		}
	}
	return false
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
