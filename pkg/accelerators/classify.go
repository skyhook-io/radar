package accelerators

import (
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
	labelNVIDIAMPSCapable         = "nvidia.com/mps.capable"
	labelGKEAccelerator           = "cloud.google.com/gke-accelerator"
	labelGKETPUAccelerator        = "cloud.google.com/gke-tpu-accelerator"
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
	Allocatable   int64
}

// ClassID returns an opaque grouping identifier derived from
// (family, vendor, product, sharing, resourceKey, optional migProfile,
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

// ClassifyNode extracts all positive recognized accelerator allocatable entries
// from node, resolving sharing from resource-key conventions and node
// labels/annotations. Returns nil when node has no positive recognized keys.
func ClassifyNode(node *corev1.Node) []NodeAcceleratorEntry {
	if node == nil || len(node.Status.Allocatable) == 0 {
		return nil
	}
	keys := make([]string, 0, len(node.Status.Allocatable))
	for name, qty := range node.Status.Allocatable {
		k := string(name)
		if IsAcceleratorCountKey(k) && qty.Value() > 0 {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return nil
	}
	entries := make([]NodeAcceleratorEntry, 0, len(keys))
	for _, key := range keys {
		qty := node.Status.Allocatable[corev1.ResourceName(key)]
		alloc := qty.Value()
		if alloc <= 0 {
			continue
		}
		family, _ := FamilyForKey(key)
		vendor := VendorForKey(key)
		sharing, factor, migProfile, unit := resolveNodeSharing(node, key, alloc)
		product := resolveNodeProduct(node, key, vendor, family, migProfile)
		entries = append(entries, NodeAcceleratorEntry{
			NodeName:      node.Name,
			Family:        family,
			Vendor:        vendor,
			Product:       product,
			Sharing:       sharing,
			SharingFactor: factor,
			MIGProfile:    migProfile,
			ResourceKey:   key,
			Unit:          unit,
			Allocatable:   alloc,
		})
	}
	return entries
}

func resolveNodeSharing(node *corev1.Node, key string, alloc int64) (SharingMode, int, string, Unit) {
	labels := node.Labels
	annotations := node.Annotations
	strategy := strings.ToLower(strings.TrimSpace(labels[labelNVIDIAGPUSharingStrategy]))
	replicas := parsePositiveInt(labels[labelNVIDIAGPUReplicas])

	if profile, ok := ParseMIGProfile(key); ok {
		migReplicas := parsePositiveInt(labels["nvidia.com/mig-"+profile+".replicas"])
		effectiveReplicas := migReplicas
		if effectiveReplicas == 0 {
			effectiveReplicas = replicas
		}
		if strings.HasSuffix(key, ".shared") || strategy == "time-slicing" || effectiveReplicas > 1 {
			if strategy == "mps" || (strategy != "time-slicing" && strings.EqualFold(labels[labelNVIDIAMPSCapable], "true")) {
				return SharingMPS, effectiveReplicas, profile, UnitShare
			}
			return SharingTimeSliced, effectiveReplicas, profile, UnitShare
		}
		return SharingMIG, 0, profile, UnitMIGSlice
	}
	if key == "nvidia.com/vgpu" {
		return SharingHAMi, 0, "", UnitVGPU
	}
	if key == "nvidia.com/gpu.shared" {
		if strategy == "mps" || (strategy != "time-slicing" && strings.EqualFold(labels[labelNVIDIAMPSCapable], "true")) {
			return SharingMPS, replicas, "", UnitShare
		}
		return SharingTimeSliced, replicas, "", UnitShare
	}
	if IsOtherAcceleratorKey(key) {
		return SharingUnknown, 0, "", DefaultUnitForKey(key)
	}
	if key == "nvidia.com/gpu" {
		if strings.EqualFold(labels[labelNVIDIAMIGStrategy], "single") {
			profile := extractMIGProfileFromProduct(labels[labelNVIDIAGPUProduct])
			if strategy == "time-slicing" || replicas > 1 {
				if strategy == "mps" || strings.EqualFold(labels[labelNVIDIAMPSCapable], "true") {
					return SharingMPS, replicas, profile, UnitShare
				}
				return SharingTimeSliced, replicas, profile, UnitShare
			}
			return SharingMIG, 0, profile, UnitMIGSlice
		}
		if annotations[annotationHAMiNVIDIARegister] != "" {
			return SharingHAMi, 0, "", UnitVGPU
		}
		if strategy == "mps" || (strings.EqualFold(labels[labelNVIDIAMPSCapable], "true") && replicas > 1) {
			return SharingMPS, replicas, "", UnitShare
		}
		if strategy == "time-slicing" || replicas > 1 {
			return SharingTimeSliced, replicas, "", UnitShare
		}
		// Only classify as exclusive when node evidence affirmatively confirms
		// 1:1 physical devices (replicas == 1, or gpu.count equals allocatable
		// with no sharing strategy or single-mode MIG).
		if replicas == 1 && (strategy == "" || strategy == "none") {
			return SharingExclusive, 1, "", UnitGPU
		}
		if gpuCount := parsePositiveInt64(labels[labelNVIDIAGPUCount]); gpuCount > 0 && gpuCount == alloc && (strategy == "" || strategy == "none") {
			return SharingExclusive, 1, "", UnitGPU
		}
		return SharingUnknown, 0, "", UnitGPU
	}
	return SharingUnknown, 0, "", DefaultUnitForKey(key)
}

func resolveNodeProduct(node *corev1.Node, key, vendor string, family Family, migProfile string) string {
	labels := node.Labels
	if family == FamilyAccelerator {
		switch {
		case strings.HasPrefix(key, "aws.amazon.com/neuron"):
			return "AWS Neuron"
		case key == "google.com/tpu":
			if raw := strings.TrimSpace(labels[labelGKETPUAccelerator]); raw != "" {
				return humanizeProductName(raw)
			}
			return "Google Cloud TPU"
		case key == "habana.ai/gaudi":
			return "Intel Gaudi"
		}
	}
	if vendor == "NVIDIA" {
		if raw := strings.TrimSpace(labels[labelNVIDIAGPUProduct]); raw != "" {
			cleaned := stripMIGSuffixFromProduct(raw)
			return humanizeProductName(cleaned)
		}
		if raw := strings.TrimSpace(labels[labelGKEAccelerator]); raw != "" {
			return humanizeProductName(raw)
		}
		if raw := strings.TrimSpace(labels[labelKarpenterGPUName]); raw != "" {
			return humanizeProductName(raw)
		}
		return "Unidentified NVIDIA GPU"
	}
	if vendor == "AMD" {
		if raw := strings.TrimSpace(labels[labelAMDProduct]); raw != "" {
			return humanizeProductName(raw)
		}
		if raw := strings.TrimSpace(labels[labelBetaAMDProduct]); raw != "" {
			return humanizeProductName(raw)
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
	// Strip any trailing "-SHARED" token.
	if before, _, ok := strings.Cut(profile, "-"); ok {
		profile = before
	}
	return strings.ToLower(profile)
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

func humanizeProductName(raw string) string {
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

// NodePhysicalGPUs resolves provable physical GPU count for a single Node,
// independently of class rows, so mixed-MIG or multi-key nodes are never
// double-counted. Non-GPU accelerators never contribute.
//
// Returns (count, true) only when node evidence affirmatively establishes the
// exact physical card count across every GPU vendor present on the node.
// Unlabeled nvidia.com/gpu, single-mode MIG, or nodes mixing NVIDIA with an
// unprovable non-NVIDIA GPU family return (0, false).
func NodePhysicalGPUs(node *corev1.Node) (int64, bool) {
	count, exact, provable := nodePhysicalGPUs(node)
	if !provable || !exact {
		return 0, false
	}
	return count, true
}

// nodePhysicalGPUs returns (count, exact, provable):
//   - exact=true when every GPU vendor on the node is provably accounted for.
//   - exact=false, provable=true when NVIDIA physical cards are proven but
//     another GPU vendor (e.g. AMD or Intel) is also advertised on the same node,
//     so the proven NVIDIA subtotal is a valid lower bound rather than exact.
func nodePhysicalGPUs(node *corev1.Node) (count int64, exact bool, provable bool) {
	if node == nil {
		return 0, false, false
	}
	hasNVIDIAGPU := false
	hasOtherVendorGPU := false
	var wholeGPUAlloc int64
	for name, qty := range node.Status.Allocatable {
		k := string(name)
		if !IsGPUCountKey(k) || qty.Value() <= 0 {
			continue
		}
		if strings.HasPrefix(k, "nvidia.com/") {
			hasNVIDIAGPU = true
			if k == "nvidia.com/gpu" || k == "nvidia.com/gpu.shared" {
				wholeGPUAlloc += qty.Value()
			}
		} else {
			hasOtherVendorGPU = true
		}
	}
	if !hasNVIDIAGPU {
		return 0, false, false
	}
	var nvidiaCount int64
	if reg := strings.TrimSpace(node.Annotations[annotationHAMiNVIDIARegister]); reg != "" {
		if n := countHAMiDevices(reg); n > 0 {
			nvidiaCount = n
		}
	}
	if nvidiaCount == 0 {
		// Under NVIDIA GFD single-mode MIG, nvidia.com/gpu.count reports the number
		// of MIG instances rather than physical cards, so do not claim a physical
		// card count from it.
		if !strings.EqualFold(node.Labels[labelNVIDIAMIGStrategy], "single") {
			if c := parsePositiveInt64(node.Labels[labelNVIDIAGPUCount]); c > 0 {
				nvidiaCount = c
			} else if wholeGPUAlloc > 0 {
				if replicas := parsePositiveInt64(node.Labels[labelNVIDIAGPUReplicas]); replicas >= 1 && wholeGPUAlloc%replicas == 0 {
					nvidiaCount = wholeGPUAlloc / replicas
				}
			}
		}
	}
	if nvidiaCount <= 0 {
		return 0, false, false
	}
	return nvidiaCount, !hasOtherVendorGPU, true
}

// countHAMiDevices parses HAMi's hami.io/node-nvidia-register annotation
// (entries separated by ":" with comma-separated fields starting with a
// physical GPU UUID such as "GPU-..."). Partition-only "MIG-..." entries and
// unrecognized formats are ignored so they stay unprovable rather than
// overcounting physical cards.
func countHAMiDevices(raw string) int64 {
	seen := map[string]struct{}{}
	for _, entry := range strings.Split(raw, ":") {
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

func parsePositiveInt(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func parsePositiveInt64(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}
