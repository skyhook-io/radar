package accelerators

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

const (
	labelNVIDIAGPUProduct         = "nvidia.com/gpu.product"
	labelNVIDIAGPUCount           = "nvidia.com/gpu.count"
	labelNVIDIAGPUReplicas        = "nvidia.com/gpu.replicas"
	labelNVIDIAGPUSharingStrategy = "nvidia.com/gpu.sharing-strategy"
	labelNVIDIAMIGStrategy        = "nvidia.com/mig.strategy"
	labelGKEAccelerator           = "cloud.google.com/gke-accelerator"
	labelGKEAcceleratorCount      = "cloud.google.com/gke-accelerator-count"
	labelGKETPUAccelerator        = "cloud.google.com/gke-tpu-accelerator"
	labelGKEGPUSharingStrategy    = "cloud.google.com/gke-gpu-sharing-strategy"
	labelGKEMaxSharedClients      = "cloud.google.com/gke-max-shared-clients-per-gpu"
	labelGKEGPUPartitionSize      = "cloud.google.com/gke-gpu-partition-size"
	labelKarpenterGPUName         = "karpenter.k8s.aws/instance-gpu-name"
	labelAMDProduct               = "amd.com/gpu.product-name"
	labelBetaAMDProduct           = "beta.amd.com/gpu.product-name"
	annotationHAMiNVIDIARegister  = "hami.io/node-nvidia-register"
)

// NodeAcceleratorEntry describes one classified accelerator supply entry
// (advertised by a Node, a DRA ResourceSlice, or Pod-inferred fallback when
// Nodes are unreadable) with its display product, sharing mode, and unit.
type NodeAcceleratorEntry struct {
	NodeName      string
	Family        Family
	Vendor        string
	Product       string
	Sharing       SharingMode
	SharingFactor int
	MIGProfile    string
	ResourceKey   string
	Unit          Unit
	Capacity      int64
	Allocatable   int64
}

// ClassID returns an opaque grouping identifier derived from
// (family, vendor, product, sharing, resourceKey, unit, optional migProfile,
// optional sharingFactor > 1). Because product comes from mutable node/DRA
// labels, callers should treat ClassID as opaque within a cluster observation
// rather than a permanently stable cross-version or cross-cluster join key.
func (e NodeAcceleratorEntry) ClassID() string {
	parts := []string{
		string(e.Family),
		slugSegment(e.Vendor),
		slugSegment(e.Product),
		string(e.Sharing),
		slugSegment(e.ResourceKey),
	}
	if e.MIGProfile != "" {
		parts = append(parts, slugSegment(e.MIGProfile))
	}
	if e.SharingFactor > 1 {
		parts = append(parts, fmt.Sprintf("%dx", e.SharingFactor))
	}
	raw := strings.Join([]string{
		string(e.Family),
		e.Vendor,
		e.Product,
		string(e.Sharing),
		e.ResourceKey,
		string(e.Unit),
		e.MIGProfile,
		strconv.Itoa(e.SharingFactor),
	}, "\x00")
	sum := sha256.Sum256([]byte(raw))
	parts = append(parts, hex.EncodeToString(sum[:4]))
	return strings.Join(parts, "/")
}

func slugSegment(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		isAlnum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if isAlnum || r == '.' {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}

// ClassifyNode extracts all recognized accelerator entries from node where
// either status.allocatable or status.capacity is positive, resolving sharing
// from resource-key conventions and node labels/annotations. Keeping positive
// capacity keys when allocatable drops to 0 preserves class visibility and
// bound Pod requests during device-plugin faults.
func ClassifyNode(node *corev1.Node) []NodeAcceleratorEntry {
	if node == nil || (len(node.Status.Allocatable) == 0 && len(node.Status.Capacity) == 0) {
		return nil
	}
	seen := map[string]struct{}{}
	for name, qty := range node.Status.Allocatable {
		k := string(name)
		if IsAcceleratorCountKey(k) && qty.Value() > 0 {
			seen[k] = struct{}{}
		}
	}
	for name, qty := range node.Status.Capacity {
		k := string(name)
		if IsAcceleratorCountKey(k) && qty.Value() > 0 {
			seen[k] = struct{}{}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	entries := make([]NodeAcceleratorEntry, 0, len(keys))
	for _, key := range keys {
		entries = append(entries, ClassifyNodeKey(node, key))
	}
	return entries
}

// ClassifyNodeKey classifies a single accelerator resource key on node using
// its status capacity/allocatable and sharing labels/annotations.
func ClassifyNodeKey(node *corev1.Node, key string) NodeAcceleratorEntry {
	alloc := int64(0)
	capVal := int64(0)
	if node != nil {
		if qty, ok := node.Status.Allocatable[corev1.ResourceName(key)]; ok && qty.Value() > 0 {
			alloc = qty.Value()
		}
		if qty, ok := node.Status.Capacity[corev1.ResourceName(key)]; ok && qty.Value() > 0 {
			capVal = qty.Value()
		}
	}
	family, _ := FamilyForKey(key)
	vendor := VendorForKey(key)
	res := classifyNodeResourceSharing(node, key)
	product := resolveNodeProduct(node, key, vendor, family, res.MIGProfile)
	nodeName := ""
	if node != nil {
		nodeName = node.Name
	}
	return NodeAcceleratorEntry{
		NodeName:      nodeName,
		Family:        family,
		Vendor:        vendor,
		Product:       product,
		Sharing:       res.Mode,
		SharingFactor: res.SharingFactor,
		MIGProfile:    res.MIGProfile,
		ResourceKey:   key,
		Unit:          res.Unit,
		Capacity:      capVal,
		Allocatable:   alloc,
	}
}

func resolveNodeProduct(node *corev1.Node, key, vendor string, family Family, migProfile string) string {
	var labels map[string]string
	if node != nil {
		labels = node.Labels
	}
	if family == FamilyAccelerator {
		switch {
		case strings.HasPrefix(key, "aws.amazon.com/neuron"):
			return "AWS Neuron"
		case key == "google.com/tpu":
			if raw := strings.TrimSpace(labels[labelGKETPUAccelerator]); raw != "" {
				return HumanizeProductName(raw)
			}
			return "Google Cloud TPU"
		case key == "habana.ai/gaudi":
			return "Intel Gaudi"
		}
	}
	if vendor == "NVIDIA" {
		if raw := strings.TrimSpace(labels[labelNVIDIAGPUProduct]); raw != "" {
			cleaned := stripMIGSuffixFromProduct(raw)
			return HumanizeProductName(cleaned)
		}
		if raw := strings.TrimSpace(labels[labelGKEAccelerator]); raw != "" {
			return HumanizeProductName(raw)
		}
		if raw := strings.TrimSpace(labels[labelKarpenterGPUName]); raw != "" {
			return HumanizeProductName(raw)
		}
		return "Unidentified NVIDIA GPU"
	}
	if vendor == "AMD" {
		if raw := strings.TrimSpace(labels[labelAMDProduct]); raw != "" {
			return HumanizeProductName(raw)
		}
		if raw := strings.TrimSpace(labels[labelBetaAMDProduct]); raw != "" {
			return HumanizeProductName(raw)
		}
		return "Unidentified AMD GPU"
	}
	if vendor == "Intel" {
		return "Intel GPU"
	}
	return fmt.Sprintf("Unidentified %s GPU", vendor)
}

func extractMIGProfileFromProduct(product string) string {
	upper := strings.ToUpper(product)
	idx := strings.Index(upper, "-MIG-")
	if idx < 0 {
		return ""
	}
	profile := strings.TrimSpace(product[idx+len("-MIG-"):])
	// Keep only the first hyphen-delimited token (e.g. "3g.40gb" from
	// "3g.40gb-SHARED"); standard NVIDIA MIG profiles never contain hyphens.
	if before, _, ok := strings.Cut(profile, "-"); ok {
		profile = before
	}
	profile = strings.ToLower(profile)
	// GFD newInvalidMigStrategyLabeler emits "<MODEL>-MIG-INVALID" when single-mode
	// MIG is misconfigured; never treat the sentinel as a valid MIG profile.
	if profile == "" || profile == "invalid" {
		return ""
	}
	return profile
}

func stripMIGSuffixFromProduct(product string) string {
	upper := strings.ToUpper(product)
	if idx := strings.Index(upper, "-MIG-"); idx > 0 {
		product = product[:idx]
	}
	if strings.HasSuffix(strings.ToUpper(product), "-SHARED") {
		product = product[:len(product)-len("-SHARED")]
	}
	return strings.TrimSpace(product)
}

// HumanizeProductName formats raw node/DRA GPU product labels (such as
// "NVIDIA-A100-SXM4-80GB" or "nvidia-tesla-a100") for display.
func HumanizeProductName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return s
	}
	s = strings.TrimSuffix(s, "-SHARED")
	s = strings.TrimSuffix(s, "-shared")
	// Replace hyphens with spaces so GFD labels like "NVIDIA-A100-SXM4-80GB"
	// or "nvidia-tesla-a100" read naturally in the ledger.
	parts := strings.Split(s, "-")
	for i, p := range parts {
		lower := strings.ToLower(p)
		switch lower {
		case "nvidia":
			parts[i] = "NVIDIA"
		case "amd":
			parts[i] = "AMD"
		case "tesla":
			parts[i] = "Tesla"
		case "tpu":
			parts[i] = "TPU"
		case "l4", "l40", "l40s", "a10", "a10g", "a100", "h100", "h200", "b100", "b200", "t4", "v100", "p100", "p4", "mi250", "mi250x", "mi300x":
			parts[i] = strings.ToUpper(p)
		}
	}
	return strings.Join(parts, " ")
}

// NodePhysicalGPUCount resolves the provable physical GPU count for a single
// Node, shared by the /gpus inventory ledger and DCGM telemetry co-residency
// checks so mixed-MIG or heterogeneous nodes never disagree across surfaces.
// Non-GPU accelerators never contribute.
//   - exact=true when every GPU vendor on the node is provably accounted for.
//   - exact=false, provable=true when NVIDIA physical cards are proven but
//     another GPU vendor (e.g. AMD or Intel) is also advertised on the same node,
//     so the proven NVIDIA subtotal is a valid lower bound rather than exact.
func NodePhysicalGPUCount(node *corev1.Node) (count int64, exact bool, provable bool) {
	if node == nil {
		return 0, false, false
	}
	hasNVIDIAGPU := false
	hasOtherVendorGPU := false
	hasMIGKeys := false
	var wholeGPUAlloc, wholeGPUCap int64
	inspectMap := func(rl corev1.ResourceList, sumAlloc bool) {
		for name, qty := range rl {
			k := string(name)
			if !IsGPUCountKey(k) || qty.Value() <= 0 {
				continue
			}
			if strings.HasPrefix(k, "nvidia.com/") {
				hasNVIDIAGPU = true
				if k == "nvidia.com/gpu" || k == "nvidia.com/gpu.shared" {
					if sumAlloc {
						wholeGPUAlloc += qty.Value()
					} else {
						wholeGPUCap += qty.Value()
					}
				} else if _, ok := ParseMIGProfile(k); ok {
					hasMIGKeys = true
				}
			} else {
				hasOtherVendorGPU = true
			}
		}
	}
	inspectMap(node.Status.Allocatable, true)
	inspectMap(node.Status.Capacity, false)
	if !hasNVIDIAGPU {
		return 0, false, false
	}
	wholeGPUObserved := max(wholeGPUCap, wholeGPUAlloc)
	nvidiaReplicas := parsePositiveInt64(node.Labels[labelNVIDIAGPUReplicas])
	gkeClients := parsePositiveInt64(node.Labels[labelGKEMaxSharedClients])
	minCardsFor := func(factor int64) int64 {
		var minCards int64
		if wholeGPUObserved > 0 {
			minWhole := int64(1)
			if factor >= 1 {
				minWhole = (wholeGPUObserved + factor - 1) / factor
			}
			minCards += minWhole
		}
		if hasMIGKeys {
			minCards++
		}
		return minCards
	}
	singleMIG := IsSingleModeMIG(node)
	gkeCount := parsePositiveInt64(node.Labels[labelGKEAcceleratorCount])
	gpuCount := parsePositiveInt64(node.Labels[labelNVIDIAGPUCount])

	var nvidiaCount int64
	if reg := strings.TrimSpace(node.Annotations[annotationHAMiNVIDIARegister]); reg != "" {
		if n := countHAMiDevices(reg); n > 0 {
			// Validate HAMi registration against explicit hardware counts and
			// explicit NVIDIA/GKE sharing factors so a stale 1-card HAMi
			// annotation on a multi-GPU node fails closed instead of triggering
			// single-card co-residency shortcuts.
			if gkeCount > 0 && gkeCount != n {
				return 0, false, false
			}
			if !singleMIG && gpuCount > 0 && gpuCount != n {
				return 0, false, false
			}
			if hasMIGKeys && wholeGPUObserved > 0 && n < 2 {
				return 0, false, false
			}
			if explicitFactor := max(nvidiaReplicas, gkeClients); explicitFactor > 1 && n < minCardsFor(explicitFactor) {
				return 0, false, false
			}
			nvidiaCount = n
		}
	}
	if nvidiaCount == 0 {
		// Prefer GKE's explicit physical accelerator count when present: validate
		// it with GKE's managed sharing factor first (so a coexisting GFD
		// replicas=1 never invalidates a GKE time-sharing node). If the explicit
		// hardware count conflicts with NVIDIA GFD's physical count (outside
		// single-mode MIG where gpu.count reports slices) or with advertised
		// resources, fail closed rather than falling through to slot-division.
		if gkeCount > 0 {
			if !singleMIG && gpuCount > 0 && gkeCount != gpuCount {
				return 0, false, false
			}
			gkeFactor := gkeClients
			if gkeFactor == 0 {
				gkeFactor = nvidiaReplicas
			}
			if singleMIG || gkeCount >= minCardsFor(gkeFactor) {
				nvidiaCount = gkeCount
			}
		} else if !singleMIG {
			// Under active NVIDIA GFD single-mode MIG, nvidia.com/gpu.count reports
			// the number of MIG instances rather than physical cards, so do not claim
			// a physical card count from it. Also withhold gpu.count when it cannot
			// account for the minimum physical cards implied by advertised whole
			// GPUs and MIG partitions (e.g. GFD's per-model gpu.count=1 on a
			// heterogeneous L4 + A100-MIG node). When both GKE and NVIDIA sharing
			// factors are present without an explicit GKE hardware count and they
			// disagree (e.g. GKE max-shared-clients=8 vs GFD replicas=1), fail closed
			// rather than dividing by 1 and overstating physical GPUs.
			if gkeClients > 0 && nvidiaReplicas > 0 && gkeClients != nvidiaReplicas {
				return 0, false, false
			}
			factor := gkeClients
			if factor == 0 {
				factor = nvidiaReplicas
			}
			if gpuCount > 0 {
				if gpuCount >= minCardsFor(factor) {
					nvidiaCount = gpuCount
				}
			} else if !hasMIGKeys && factor >= 1 {
				// Use capacity (falling back to allocatable when capacity is absent)
				// so a degraded multi-GPU shared node (capacity=16, allocatable=8,
				// max-clients=8) still reports 2 physical cards rather than 1.
				wholeBasis := wholeGPUCap
				if wholeBasis == 0 {
					wholeBasis = wholeGPUAlloc
				}
				if wholeBasis > 0 && wholeBasis%factor == 0 {
					nvidiaCount = wholeBasis / factor
				}
			}
		}
	}
	if nvidiaCount <= 0 {
		return 0, false, false
	}
	return nvidiaCount, !hasOtherVendorGPU, true
}

// countHAMiDevices parses HAMi's hami.io/node-nvidia-register annotation in
// either its documented JSON array format ([{"id":"GPU-...",...}]) or its
// delimiter format (entries separated by ":" with comma-separated fields
// starting with a physical GPU UUID such as "GPU-..."). Partition-only "MIG-..."
// entries and unrecognized formats are ignored so they stay unprovable rather
// than overcounting physical cards.
func countHAMiDevices(raw string) int64 {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0
	}
	seen := map[string]struct{}{}
	if strings.HasPrefix(trimmed, "[") {
		var entries []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(trimmed), &entries); err == nil {
			for _, e := range entries {
				id := strings.TrimSpace(e.ID)
				if strings.HasPrefix(id, "GPU-") {
					seen[id] = struct{}{}
				}
			}
			return int64(len(seen))
		}
	}
	for _, entry := range strings.Split(trimmed, ":") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		id, _, _ := strings.Cut(entry, ",")
		id = strings.TrimSpace(id)
		if strings.HasPrefix(id, "GPU-") {
			seen[id] = struct{}{}
		}
	}
	return int64(len(seen))
}

func parsePositiveInt64(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}
