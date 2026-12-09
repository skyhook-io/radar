package accelerators

import (
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// NodeSharingResult is the canonical node-level GPU sharing classification
// shared by the /gpus inventory classifier (pkg/accelerators) and the DCGM
// telemetry engine (internal/prometheus).
type NodeSharingResult struct {
	Mode          SharingMode
	Shared        bool
	SharingFactor int
	MIG           bool
	MIGProfile    string
	Unit          Unit
}

// NodeHasHAMi reports whether node carries HAMi virtual-GPU capacity/allocatable
// resources or hami.io/* labels/annotations.
func NodeHasHAMi(node *corev1.Node) bool {
	if node == nil {
		return false
	}
	for _, resName := range []corev1.ResourceName{
		"nvidia.com/vgpu",
		"nvidia.com/gpumem",
		"nvidia.com/gpucores",
		"nvidia.com/gpumem-percentage",
	} {
		if nodeResourceInt64(node.Status.Capacity, resName) > 0 || nodeResourceInt64(node.Status.Allocatable, resName) > 0 {
			return true
		}
	}
	for k := range node.Annotations {
		if strings.HasPrefix(k, "hami.io/") {
			return true
		}
	}
	for k := range node.Labels {
		if strings.HasPrefix(k, "hami.io/") {
			return true
		}
	}
	return false
}

// ClassifyNodeResourceSharing resolves the canonical sharing mode, sharing
// factor, MIG profile, and scheduler unit for one resource key advertised on
// node. refCount is the caller's positive reference count (allocatable, or
// capacity when allocatable is 0) when known, or 0 to read from node status.
//
// Only explicit sharing-strategy=mps (per-profile first, then node-level)
// classifies as SharingMPS; nvidia.com/mps.capable=true only indicates hardware
// capability and never implies active MPS.
func ClassifyNodeResourceSharing(node *corev1.Node, key string, refCount int64) NodeSharingResult {
	var labels map[string]string
	if node != nil {
		labels = node.Labels
	}

	if profile, ok := ParseMIGProfile(key); ok {
		return classifyMIGProfileSharing(node, profile, strings.HasSuffix(key, ".shared"))
	}
	if key == "nvidia.com/vgpu" {
		return NodeSharingResult{Mode: SharingHAMi, Shared: true, Unit: UnitVGPU}
	}
	if key == "nvidia.com/gpu.shared" {
		if IsSingleModeMIG(node) {
			return classifySingleModeMIG(node, "", refCount, true)
		}
		if NodeHasHAMi(node) {
			return NodeSharingResult{Mode: SharingHAMi, Shared: true, Unit: UnitVGPU}
		}
		strategy := labels[labelNVIDIAGPUSharingStrategy]
		replicas, hasReplicas, replicasValid := parseReplicasLabel(labels[labelNVIDIAGPUReplicas])
		mode, stratRec, stratActive := classifySharingStrategy(strategy)
		if !stratRec {
			return NodeSharingResult{Mode: SharingUnknown, Shared: true, SharingFactor: replicas, Unit: UnitShare}
		}
		if stratActive {
			return NodeSharingResult{Mode: mode, Shared: true, SharingFactor: replicas, Unit: UnitShare}
		}
		if hasReplicas && !replicasValid {
			return NodeSharingResult{Mode: SharingUnknown, Shared: true, Unit: UnitShare}
		}
		return NodeSharingResult{Mode: SharingTimeSliced, Shared: true, SharingFactor: replicas, Unit: UnitShare}
	}
	if IsOtherAcceleratorKey(key) {
		return NodeSharingResult{Mode: SharingUnknown, Unit: DefaultUnitForKey(key)}
	}
	if key == "nvidia.com/gpu" {
		if IsSingleModeMIG(node) {
			return classifySingleModeMIG(node, "", refCount, false)
		}
		if NodeHasHAMi(node) {
			return NodeSharingResult{Mode: SharingHAMi, Shared: true, Unit: UnitVGPU}
		}

		strategy := labels[labelNVIDIAGPUSharingStrategy]
		replicas, hasReplicas, replicasValid := parseReplicasLabel(labels[labelNVIDIAGPUReplicas])
		mode, stratRec, stratActive := classifySharingStrategy(strategy)
		if !stratRec {
			return NodeSharingResult{Mode: SharingUnknown, Shared: true, Unit: UnitGPU}
		}
		if stratActive {
			return NodeSharingResult{Mode: mode, Shared: true, SharingFactor: replicas, Unit: UnitShare}
		}

		if nodeHasSharedProductSuffix(node) || nodeHasPositiveResource(node, "nvidia.com/gpu.shared") {
			return NodeSharingResult{Mode: SharingTimeSliced, Shared: true, SharingFactor: replicas, Unit: UnitShare}
		}

		if hasReplicas && !replicasValid {
			return NodeSharingResult{Mode: SharingUnknown, Shared: true, Unit: UnitGPU}
		}
		if replicas > 1 {
			return NodeSharingResult{Mode: SharingTimeSliced, Shared: true, SharingFactor: replicas, Unit: UnitShare}
		}

		physicalCount := parsePositiveInt64(labels[labelNVIDIAGPUCount])
		virtualCount := effectiveVirtualGPUCount(node, refCount)
		// When gpu.replicas=1 explicitly claims 1:1 scheduling while advertised
		// nvidia.com/gpu exceeds gpu.count (e.g. GFD's per-model gpu.count on a
		// heterogeneous multi-GPU node or stale labels), the signals disagree:
		// treat as unresolved rather than fabricating time-slicing or exclusive.
		if physicalCount > 0 && virtualCount > physicalCount {
			if hasReplicas && replicas == 1 {
				return NodeSharingResult{Mode: SharingUnknown, Unit: UnitGPU}
			}
			return NodeSharingResult{Mode: SharingTimeSliced, Shared: true, Unit: UnitShare}
		}

		// Only classify as exclusive when node evidence affirmatively confirms
		// non-oversubscribed 1:1 physical devices (replicas == 1, or GFD's
		// gpu.count is present and >= advertised nvidia.com/gpu count — covering
		// both full-node 1:1 and mixed-MIG nodes where only a subset of cards
		// stay whole — with no sharing strategy).
		if hasReplicas && replicas == 1 {
			return NodeSharingResult{Mode: SharingExclusive, SharingFactor: 1, Unit: UnitGPU}
		}
		if physicalCount > 0 && virtualCount > 0 && virtualCount <= physicalCount {
			return NodeSharingResult{Mode: SharingExclusive, SharingFactor: 1, Unit: UnitGPU}
		}
		return NodeSharingResult{Mode: SharingUnknown, Unit: UnitGPU}
	}
	return NodeSharingResult{Mode: SharingUnknown, Unit: DefaultUnitForKey(key)}
}

// ClassifyNodeGPUSharing classifies node-level GPU sharing for a telemetry
// device observation on node (where no single Kubernetes resource key is
// pre-selected). Pass migProfile when DCGM reports GPU_I_PROFILE, and set
// hasDCGMMIGLabel when any DCGM MIG label (GPU_I_ID, GPU_CI_ID, GPU_I_PROFILE)
// is present on the series.
func ClassifyNodeGPUSharing(node *corev1.Node, migProfile string, hasDCGMMIGLabel bool) NodeSharingResult {
	profile := strings.ToLower(strings.TrimSpace(migProfile))
	isMIG := hasDCGMMIGLabel || profile != ""
	if node == nil {
		if isMIG {
			return NodeSharingResult{Mode: SharingUnknown, MIG: true, MIGProfile: profile, Unit: UnitMIGSlice}
		}
		return NodeSharingResult{Mode: SharingUnknown, Unit: UnitGPU}
	}
	if profile != "" {
		if IsSingleModeMIG(node) {
			return classifySingleModeMIG(node, profile, 0, false)
		}
		if nodeHasMIGProfileEvidence(node, profile) {
			keyIsShared := nodeHasPositiveResource(node, corev1.ResourceName("nvidia.com/mig-"+profile+".shared"))
			return classifyMIGProfileSharing(node, profile, keyIsShared)
		}
		// DCGM's GPU_I_PROFILE can differ from Kubernetes/GFD resource profile
		// names (e.g. DCGM "7g.79gb" vs advertised "nvidia.com/mig-7g.80gb.shared").
		// Fall back to evaluating the node's advertised/labeled MIG profiles so
		// shared or disagreeing profiles fail closed instead of looking unshared.
		res := classifyAllMIGNodeSharing(node)
		if res.MIGProfile == "" {
			res.MIGProfile = profile
		}
		return res
	}
	if hasDCGMMIGLabel {
		if IsSingleModeMIG(node) {
			return classifySingleModeMIG(node, "", 0, false)
		}
		return classifyAllMIGNodeSharing(node)
	}
	if IsSingleModeMIG(node) {
		return classifySingleModeMIG(node, "", 0, false)
	}
	if NodeHasHAMi(node) {
		return NodeSharingResult{Mode: SharingHAMi, Shared: true, Unit: UnitVGPU}
	}
	if nodeIsAllMIG(node) {
		return classifyAllMIGNodeSharing(node)
	}
	if nodeHasPositiveResource(node, "nvidia.com/gpu.shared") && !nodeHasPositiveResource(node, "nvidia.com/gpu") {
		return ClassifyNodeResourceSharing(node, "nvidia.com/gpu.shared", 0)
	}
	return ClassifyNodeResourceSharing(node, "nvidia.com/gpu", 0)
}

func classifyMIGProfileSharing(node *corev1.Node, profile string, keyIsShared bool) NodeSharingResult {
	var labels map[string]string
	if node != nil {
		labels = node.Labels
	}
	defaultUnit := UnitMIGSlice
	if keyIsShared {
		defaultUnit = UnitShare
	}

	migStrategy := labels["nvidia.com/mig-"+profile+".sharing-strategy"]
	migReplicas, hasMigReplicas, migReplicasValid := parseReplicasLabel(labels["nvidia.com/mig-"+profile+".replicas"])
	migProductShared := strings.HasSuffix(strings.ToUpper(strings.TrimSpace(labels["nvidia.com/mig-"+profile+".product"])), "-SHARED")
	nodeStrategy := labels[labelNVIDIAGPUSharingStrategy]
	nodeReplicas, hasNodeReplicas, nodeReplicasValid := parseReplicasLabel(labels[labelNVIDIAGPUReplicas])

	if hasMigReplicas && !migReplicasValid {
		return NodeSharingResult{Mode: SharingUnknown, Shared: true, MIG: true, MIGProfile: profile, Unit: defaultUnit}
	}
	migMode, migStratRec, migStratActive := classifySharingStrategy(migStrategy)
	if !migStratRec {
		return NodeSharingResult{Mode: SharingUnknown, Shared: true, MIG: true, MIGProfile: profile, Unit: defaultUnit}
	}
	if migStratActive {
		factor := migReplicas
		if factor == 0 && keyIsShared {
			factor = nodeReplicas
		}
		return NodeSharingResult{Mode: migMode, Shared: true, SharingFactor: factor, MIG: true, MIGProfile: profile, Unit: UnitShare}
	}

	if migReplicas > 1 || keyIsShared || migProductShared {
		factor := migReplicas
		if factor == 0 && (keyIsShared || migProductShared) {
			factor = nodeReplicas
		}
		if strings.ToLower(strings.TrimSpace(migStrategy)) != "none" {
			nodeMode, nodeStratRec, nodeStratActive := classifySharingStrategy(nodeStrategy)
			if !nodeStratRec {
				return NodeSharingResult{Mode: SharingUnknown, Shared: true, SharingFactor: factor, MIG: true, MIGProfile: profile, Unit: UnitShare}
			}
			if nodeStratActive {
				return NodeSharingResult{Mode: nodeMode, Shared: true, SharingFactor: factor, MIG: true, MIGProfile: profile, Unit: UnitShare}
			}
		}
		return NodeSharingResult{Mode: SharingTimeSliced, Shared: true, SharingFactor: factor, MIG: true, MIGProfile: profile, Unit: UnitShare}
	}

	if strings.ToLower(strings.TrimSpace(migStrategy)) == "none" || (hasMigReplicas && migReplicas == 1) {
		return NodeSharingResult{Mode: SharingMIG, Shared: false, MIG: true, MIGProfile: profile, Unit: UnitMIGSlice}
	}

	// Whole-GPU time-slicing/MPS must not override an unshared MIG profile on a
	// mixed node that also advertises whole GPUs or per-profile MIG sharing on
	// another profile. When neither is present, node-level sharing labels apply
	// to the MIG slices.
	if !nodeHasWholeGPU(node) && !nodeHasAnyPerProfileMIGSharing(node) {
		nodeMode, nodeStratRec, nodeStratActive := classifySharingStrategy(nodeStrategy)
		if !nodeStratRec {
			return NodeSharingResult{Mode: SharingUnknown, Shared: true, MIG: true, MIGProfile: profile, Unit: UnitMIGSlice}
		}
		if nodeStratActive {
			return NodeSharingResult{Mode: nodeMode, Shared: true, SharingFactor: nodeReplicas, MIG: true, MIGProfile: profile, Unit: UnitShare}
		}
		if hasNodeReplicas && !nodeReplicasValid {
			return NodeSharingResult{Mode: SharingUnknown, Shared: true, MIG: true, MIGProfile: profile, Unit: UnitMIGSlice}
		}
		if nodeReplicas > 1 || nodeHasSharedProductSuffix(node) {
			return NodeSharingResult{Mode: SharingTimeSliced, Shared: true, SharingFactor: nodeReplicas, MIG: true, MIGProfile: profile, Unit: UnitShare}
		}
	}

	return NodeSharingResult{Mode: SharingMIG, Shared: false, MIG: true, MIGProfile: profile, Unit: UnitMIGSlice}
}

func classifySingleModeMIG(node *corev1.Node, overrideProfile string, refCount int64, keyIsShared bool) NodeSharingResult {
	var labels map[string]string
	if node != nil {
		labels = node.Labels
	}
	profile := strings.ToLower(strings.TrimSpace(overrideProfile))
	if profile == "" {
		profile = extractMIGProfileFromProduct(labels[labelNVIDIAGPUProduct])
	}

	var migStrategy string
	var migReplicas int
	var hasMigReplicas bool
	var migProductShared bool
	migReplicasValid := true
	if profile != "" {
		migStrategy = labels["nvidia.com/mig-"+profile+".sharing-strategy"]
		migReplicas, hasMigReplicas, migReplicasValid = parseReplicasLabel(labels["nvidia.com/mig-"+profile+".replicas"])
		migProductShared = strings.HasSuffix(strings.ToUpper(strings.TrimSpace(labels["nvidia.com/mig-"+profile+".product"])), "-SHARED")
	}
	nodeStrategy := labels[labelNVIDIAGPUSharingStrategy]
	nodeReplicas, hasNodeReplicas, nodeReplicasValid := parseReplicasLabel(labels[labelNVIDIAGPUReplicas])

	defaultUnit := UnitMIGSlice
	if keyIsShared {
		defaultUnit = UnitShare
	}

	if hasMigReplicas && !migReplicasValid {
		return NodeSharingResult{Mode: SharingUnknown, Shared: true, MIG: true, MIGProfile: profile, Unit: defaultUnit}
	}

	effStrategy := migStrategy
	if strings.TrimSpace(effStrategy) == "" {
		effStrategy = nodeStrategy
	}
	effReplicas := migReplicas
	if effReplicas == 0 {
		effReplicas = nodeReplicas
	}

	mode, stratRec, stratActive := classifySharingStrategy(effStrategy)
	if !stratRec {
		return NodeSharingResult{Mode: SharingUnknown, Shared: true, MIG: true, MIGProfile: profile, Unit: defaultUnit}
	}
	if stratActive {
		return NodeSharingResult{Mode: mode, Shared: true, SharingFactor: effReplicas, MIG: true, MIGProfile: profile, Unit: UnitShare}
	}

	if !hasMigReplicas && hasNodeReplicas && !nodeReplicasValid {
		return NodeSharingResult{Mode: SharingUnknown, Shared: true, MIG: true, MIGProfile: profile, Unit: defaultUnit}
	}
	if keyIsShared || nodeHasSharedProductSuffix(node) || migProductShared || nodeHasPositiveResource(node, "nvidia.com/gpu.shared") {
		return NodeSharingResult{Mode: SharingTimeSliced, Shared: true, SharingFactor: effReplicas, MIG: true, MIGProfile: profile, Unit: UnitShare}
	}
	if effReplicas > 1 {
		return NodeSharingResult{Mode: SharingTimeSliced, Shared: true, SharingFactor: effReplicas, MIG: true, MIGProfile: profile, Unit: UnitShare}
	}

	gpuCount := parsePositiveInt64(labels[labelNVIDIAGPUCount])
	virtualCount := effectiveVirtualGPUCount(node, refCount)
	if gpuCount > 0 && virtualCount > gpuCount {
		return NodeSharingResult{Mode: SharingTimeSliced, Shared: true, MIG: true, MIGProfile: profile, Unit: UnitShare}
	}

	return NodeSharingResult{Mode: SharingMIG, Shared: false, MIG: true, MIGProfile: profile, Unit: UnitMIGSlice}
}

func classifyAllMIGNodeSharing(node *corev1.Node) NodeSharingResult {
	migKeys := advertisedMIGKeys(node)
	if len(migKeys) > 0 {
		var results []NodeSharingResult
		for _, k := range migKeys {
			if profile, ok := ParseMIGProfile(k); ok {
				results = append(results, classifyMIGProfileSharing(node, profile, strings.HasSuffix(k, ".shared")))
			}
		}
		if len(results) == 1 {
			return results[0]
		}
		if len(results) > 1 {
			return mergeMIGResults(results)
		}
	}

	// Fallback when DCGM emits MIG labels (e.g. GPU_I_ID without GPU_I_PROFILE)
	// before node MIG resource keys are present in status.
	profiles := labeledMIGProfiles(node)
	if len(profiles) > 0 {
		var results []NodeSharingResult
		for _, p := range profiles {
			results = append(results, classifyMIGProfileSharing(node, p, false))
		}
		if len(results) == 1 {
			return results[0]
		}
		return mergeMIGResults(results)
	}

	// No per-profile keys or labels at all: check node-level sharing only if no
	// whole GPUs are advertised on the node.
	if node != nil && !nodeHasWholeGPU(node) {
		nodeStrategy := node.Labels[labelNVIDIAGPUSharingStrategy]
		nodeReplicas, hasNodeReplicas, nodeReplicasValid := parseReplicasLabel(node.Labels[labelNVIDIAGPUReplicas])
		mode, stratRec, stratActive := classifySharingStrategy(nodeStrategy)
		if !stratRec {
			return NodeSharingResult{Mode: SharingUnknown, Shared: true, MIG: true, Unit: UnitMIGSlice}
		}
		if stratActive {
			return NodeSharingResult{Mode: mode, Shared: true, SharingFactor: nodeReplicas, MIG: true, Unit: UnitShare}
		}
		if hasNodeReplicas && !nodeReplicasValid {
			return NodeSharingResult{Mode: SharingUnknown, Shared: true, MIG: true, Unit: UnitMIGSlice}
		}
		if nodeReplicas > 1 || nodeHasSharedProductSuffix(node) {
			return NodeSharingResult{Mode: SharingTimeSliced, Shared: true, SharingFactor: nodeReplicas, MIG: true, Unit: UnitShare}
		}
	}
	return NodeSharingResult{Mode: SharingMIG, Shared: false, MIG: true, Unit: UnitMIGSlice}
}

func mergeMIGResults(results []NodeSharingResult) NodeSharingResult {
	// When multiple MIG profiles exist on a node and telemetry did not carry a
	// GPU_I_PROFILE label to identify which slice produced a series:
	// - If every candidate profile agrees on (Mode, Shared), return that mode.
	// - If candidate profiles disagree, report SharingUnknown while preserving
	//   Shared=true if any candidate is shared so readings fail closed to
	//   device scope rather than asserting a specific mode we cannot prove.
	first := results[0]
	allSame := true
	anyShared := first.Shared
	sameFactor := true
	for _, r := range results[1:] {
		if r.Shared {
			anyShared = true
		}
		if r.Mode != first.Mode || r.Shared != first.Shared {
			allSame = false
		}
		if r.SharingFactor != first.SharingFactor {
			sameFactor = false
		}
	}
	if allSame {
		factor := first.SharingFactor
		if !sameFactor {
			factor = 0
		}
		return NodeSharingResult{
			Mode:          first.Mode,
			Shared:        first.Shared,
			SharingFactor: factor,
			MIG:           true,
			Unit:          first.Unit,
		}
	}
	return NodeSharingResult{
		Mode:   SharingUnknown,
		Shared: anyShared,
		MIG:    true,
		Unit:   UnitMIGSlice,
	}
}

func classifySharingStrategy(raw string) (mode SharingMode, recognized bool, active bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "none":
		return "", true, false
	case "mps":
		return SharingMPS, true, true
	case "time-slicing":
		return SharingTimeSliced, true, true
	default:
		return SharingUnknown, false, true
	}
}

func parseReplicasLabel(raw string) (replicas int, present bool, valid bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false, true
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil || n < 1 {
		return 0, true, false
	}
	return n, true, true
}

// IsSingleModeMIG reports whether node has active NVIDIA GFD single-mode MIG
// partitioning (mig.strategy=single with a "-MIG-" profile suffix on
// nvidia.com/gpu.product). GPU Operator defaults to mig.strategy=single on all
// GPU nodes even when MIG is disabled or unsupported (T4/L4/A10G).
func IsSingleModeMIG(node *corev1.Node) bool {
	if node == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(node.Labels[labelNVIDIAMIGStrategy]), "single") &&
		strings.Contains(strings.ToUpper(node.Labels[labelNVIDIAGPUProduct]), "-MIG-")
}

func nodeIsAllMIG(node *corev1.Node) bool {
	if node == nil {
		return false
	}
	return len(advertisedMIGKeys(node)) > 0 && !nodeHasWholeGPU(node)
}

func nodeHasWholeGPU(node *corev1.Node) bool {
	if node == nil {
		return false
	}
	return nodeHasPositiveResource(node, "nvidia.com/gpu") || nodeHasPositiveResource(node, "nvidia.com/gpu.shared")
}

func nodeHasSharedProductSuffix(node *corev1.Node) bool {
	if node == nil {
		return false
	}
	return strings.HasSuffix(strings.ToUpper(strings.TrimSpace(node.Labels[labelNVIDIAGPUProduct])), "-SHARED")
}

func effectiveVirtualGPUCount(node *corev1.Node, refCount int64) int64 {
	var virtualCap, virtualAlloc int64
	if node != nil {
		virtualCap = nodeResourceInt64(node.Status.Capacity, "nvidia.com/gpu")
		virtualAlloc = nodeResourceInt64(node.Status.Allocatable, "nvidia.com/gpu")
	}
	if virtualCap > 0 {
		return virtualCap
	}
	if virtualAlloc > 0 {
		return virtualAlloc
	}
	return refCount
}

func nodeHasMIGProfileEvidence(node *corev1.Node, profile string) bool {
	if node == nil || profile == "" {
		return false
	}
	prefix := "nvidia.com/mig-" + profile
	if nodeHasPositiveResource(node, corev1.ResourceName(prefix)) ||
		nodeHasPositiveResource(node, corev1.ResourceName(prefix+".shared")) {
		return true
	}
	if node.Labels[prefix+".sharing-strategy"] != "" ||
		node.Labels[prefix+".replicas"] != "" ||
		node.Labels[prefix+".product"] != "" {
		return true
	}
	return false
}

func nodeHasPositiveResource(node *corev1.Node, name corev1.ResourceName) bool {
	if node == nil {
		return false
	}
	return nodeResourceInt64(node.Status.Capacity, name) > 0 || nodeResourceInt64(node.Status.Allocatable, name) > 0
}

func nodeResourceInt64(list corev1.ResourceList, name corev1.ResourceName) int64 {
	if q, ok := list[name]; ok {
		return q.Value()
	}
	return 0
}

func advertisedMIGKeys(node *corev1.Node) []string {
	if node == nil {
		return nil
	}
	seen := map[string]struct{}{}
	collect := func(list corev1.ResourceList) {
		for k, q := range list {
			name := string(k)
			if q.Value() > 0 {
				if _, ok := ParseMIGProfile(name); ok {
					seen[name] = struct{}{}
				}
			}
		}
	}
	collect(node.Status.Capacity)
	collect(node.Status.Allocatable)
	if len(seen) == 0 {
		return nil
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func labeledMIGProfiles(node *corev1.Node) []string {
	if node == nil {
		return nil
	}
	seen := map[string]struct{}{}
	for k := range node.Labels {
		rest, ok := strings.CutPrefix(k, "nvidia.com/mig-")
		if !ok {
			continue
		}
		if p, ok := strings.CutSuffix(rest, ".replicas"); ok && p != "" {
			seen[p] = struct{}{}
		} else if p, ok := strings.CutSuffix(rest, ".sharing-strategy"); ok && p != "" {
			seen[p] = struct{}{}
		} else if p, ok := strings.CutSuffix(rest, ".product"); ok && p != "" {
			seen[p] = struct{}{}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	profiles := make([]string, 0, len(seen))
	for p := range seen {
		profiles = append(profiles, p)
	}
	sort.Strings(profiles)
	return profiles
}

func nodeHasAnyPerProfileMIGSharing(node *corev1.Node) bool {
	if node == nil {
		return false
	}
	for _, k := range advertisedMIGKeys(node) {
		if strings.HasSuffix(k, ".shared") {
			return true
		}
	}
	for k, v := range node.Labels {
		if !strings.HasPrefix(k, "nvidia.com/mig-") {
			continue
		}
		if strings.HasSuffix(k, ".replicas") {
			if n, present, valid := parseReplicasLabel(v); present && (!valid || n > 1) {
				return true
			}
		}
		if strings.HasSuffix(k, ".sharing-strategy") {
			if _, rec, active := classifySharingStrategy(v); !rec || active {
				return true
			}
		}
		if strings.HasSuffix(k, ".product") && strings.HasSuffix(strings.ToUpper(strings.TrimSpace(v)), "-SHARED") {
			return true
		}
	}
	return false
}
