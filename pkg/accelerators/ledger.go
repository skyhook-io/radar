package accelerators

import (
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	resourcehelper "k8s.io/component-helpers/resource"
)

// SourceState summarizes how completely one underlying kind was read.
type SourceState string

const (
	SourceFull         SourceState = "full"
	SourcePartial      SourceState = "partial"
	SourceDenied       SourceState = "denied"
	SourceNotInstalled SourceState = "notInstalled"
	SourceSyncing      SourceState = "syncing"
	SourceUncached     SourceState = "uncached"
	SourceError        SourceState = "error"
)

// PhysicalGPUInventory is the cluster-wide physical GPU summary computed once
// per Node independently of class rows, so MIG slices or virtual shares are
// never double-counted as physical cards.
type PhysicalGPUInventory struct {
	Total           CountFact `json:"total"`
	ProvableNodes   int       `json:"provableNodes"`
	TotalGPUNodes   int       `json:"totalGpuNodes"`
	UnprovableNodes int       `json:"unprovableNodes"`
}

// AcceleratorClass is one unit-honest row in the Accelerator-Class Ledger.
// It carries plain per-unit Allocatable and Requested figures — never mixed
// across units, no scheduling bars, and no placement claims.
type AcceleratorClass struct {
	ID             string      `json:"id"`
	Family         Family      `json:"family"`
	Vendor         string      `json:"vendor"`
	Product        string      `json:"product"`
	Sharing        SharingMode `json:"sharing"`
	SharingFactor  int         `json:"sharingFactor,omitempty"`
	MIGProfile     string      `json:"migProfile,omitempty"`
	ResourceKey    string      `json:"resourceKey"`
	Unit           Unit        `json:"unit"`
	UnitLabel      string      `json:"unitLabel"`
	Nodes          CountFact   `json:"nodes"`
	SingleNodeName string      `json:"singleNodeName,omitempty"`
	Allocatable    CountFact   `json:"allocatable"`
	Requested      CountFact   `json:"requested"`
	AttentionCount int         `json:"attentionCount"`
}

// AttentionItem is a bounded GPU-related Radar Issue surfaced in Needs attention.
type AttentionItem struct {
	ID        string `json:"id"`
	Severity  string `json:"severity"` // "critical" | "high" | "medium" | "low" (Radar Issue severity)
	Reason    string `json:"reason"`
	Title     string `json:"title"`
	Message   string `json:"message,omitempty"`
	Kind      string `json:"kind"`
	Group     string `json:"group,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	ClassID   string `json:"classId,omitempty"`
	Category  string `json:"category"` // "device" | "workload"
}

// DeviceRow is one node's accelerator entry for /gpus/devices.
type DeviceRow struct {
	ID             string          `json:"id"`
	NodeName       string          `json:"nodeName"`
	NodeAccessible bool            `json:"nodeAccessible"`
	ClassID        string          `json:"classId"`
	Family         Family          `json:"family"`
	Vendor         string          `json:"vendor"`
	Product        string          `json:"product"`
	Sharing        SharingMode     `json:"sharing"`
	SharingFactor  int             `json:"sharingFactor,omitempty"`
	MIGProfile     string          `json:"migProfile,omitempty"`
	ResourceKey    string          `json:"resourceKey"`
	Unit           Unit            `json:"unit"`
	UnitLabel      string          `json:"unitLabel"`
	Allocatable    CountFact       `json:"allocatable"`
	Requested      CountFact       `json:"requested"`
	PodCount       CountFact       `json:"podCount"`
	NodeReady      *bool           `json:"nodeReady,omitempty"`
	Unschedulable  *bool           `json:"unschedulable,omitempty"`
	Issues         []AttentionItem `json:"issues"`
}

// TelemetryStatus describes the progressive DCGM / Prometheus connection state.
type TelemetryStatus struct {
	State  string `json:"state"` // "prometheus_unavailable" | "exporter_absent" | "configured_failed"
	Detail string `json:"detail"`
}

// WaitingSummary carries only the plain pending GPU Pod count and an authorized
// link target — never duplicating Kueue pre-admission counts/bars or Karpenter
// provisioning bars.
type WaitingSummary struct {
	PendingGPUPods CountFact `json:"pendingGpuPods"`
	LinkTarget     string    `json:"linkTarget"` // "capacity" | "workloads"
}

// WorkspaceInput holds all caller-authorized observations for BuildWorkspace.
type WorkspaceInput struct {
	Nodes              []*corev1.Node
	NodesState         SourceState
	Pods               []*corev1.Pod // Cluster-wide readable pods (independent of namespace picker)
	PodsState          SourceState
	KueueWorkloads     []*unstructured.Unstructured
	KueueState         SourceState
	DeviceClasses      []*unstructured.Unstructured
	ResourceSlices     []*unstructured.Unstructured
	ResourceSlicesState SourceState
	ResourceClaims     []*unstructured.Unstructured
	ResourceClaimsState SourceState
	Issues             []AttentionItem // Caller-visible active Radar Issues
	CapacityAccessible bool
	Telemetry          TelemetryStatus
}

// WorkspaceModel is the pure computed read model shared by /api/gpus/workspace
// and /api/gpus/devices.
type WorkspaceModel struct {
	Discovered             bool
	DiscoverySources       []string
	OnlyOtherAccelerators  bool
	PhysicalInventory      PhysicalGPUInventory
	Classes                []AcceleratorClass
	Devices                []DeviceRow
	Attention              []AttentionItem
	AttentionTotal         int
	AttentionLowerBound    bool
	DeviceAttentionCount   int
	WorkloadAttentionCount int
	Waiting                WaitingSummary
	Telemetry              TelemetryStatus
	// NodeClassByKey maps (nodeName + "\x00" + resourceKey) -> classID so
	// workload aggregation can tag each pod request with its exact class.
	NodeClassByKey map[string]string
	// NodeProducts maps nodeName -> primary GPU product for device-less lookups.
	NodeClasses map[string][]string
}

// EffectivePodAcceleratorRequests computes effective accelerator requests per
// recognized count key for a Pod using Kubernetes scheduling semantics:
// max(sum(regular containers), max(init containers)), with limits fallback
// when requests are unset.
func EffectivePodAcceleratorRequests(pod *corev1.Pod) map[string]int64 {
	if pod == nil {
		return nil
	}
	// Start from component-helpers PodRequests (handles init containers,
	// sidecars, overhead, pod-level resources, DRA status).
	k8sReqs := resourcehelper.PodRequests(pod, resourcehelper.PodResourcesOptions{
		UseStatusResources: true,
		InPlacePodLevelResourcesVerticalScalingEnabled: true,
		UseDRANodeAllocatableResourceClaimStatus:       true,
	})
	out := map[string]int64{}
	for name, qty := range k8sReqs {
		k := string(name)
		if IsAcceleratorCountKey(k) && qty.Value() > 0 {
			out[k] = qty.Value()
		}
	}
	// Also check container limits fallback for un-defaulted pods/fixtures where
	// only limits specify extended resources.
	regular := map[string]int64{}
	for _, c := range pod.Spec.Containers {
		for k, v := range containerEffectiveAccelerators(c.Resources) {
			regular[k] += v
		}
	}
	initMax := map[string]int64{}
	for _, c := range pod.Spec.InitContainers {
		for k, v := range containerEffectiveAccelerators(c.Resources) {
			if v > initMax[k] {
				initMax[k] = v
			}
		}
	}
	for k, v := range regular {
		if v > out[k] {
			out[k] = v
		}
	}
	for k, v := range initMax {
		if v > out[k] {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func containerEffectiveAccelerators(res corev1.ResourceRequirements) map[string]int64 {
	out := map[string]int64{}
	for name, qty := range res.Requests {
		k := string(name)
		if IsAcceleratorCountKey(k) && qty.Value() > 0 {
			out[k] = qty.Value()
		}
	}
	for name, qty := range res.Limits {
		k := string(name)
		if !IsAcceleratorCountKey(k) || qty.Value() <= 0 {
			continue
		}
		if _, exists := out[k]; !exists {
			out[k] = qty.Value()
		}
	}
	return out
}

func isTerminalPod(pod *corev1.Pod) bool {
	return pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
}

func isDaemonSetPod(pod *corev1.Pod) bool {
	owner := metav1.GetControllerOf(pod)
	if owner == nil || owner.Kind != "DaemonSet" {
		return false
	}
	return schema.FromAPIVersionAndKind(owner.APIVersion, owner.Kind).Group == "apps"
}

func isPendingUnscheduledPod(pod *corev1.Pod) bool {
	if pod == nil || isTerminalPod(pod) {
		return false
	}
	if pod.Spec.NodeName != "" || pod.DeletionTimestamp != nil {
		return false
	}
	if isDaemonSetPod(pod) || len(pod.Spec.SchedulingGates) > 0 {
		return false
	}
	return true
}

func isNodeReady(node *corev1.Node) *bool {
	if node == nil {
		return nil
	}
	for _, cond := range node.Status.Conditions {
		if cond.Type == corev1.NodeReady {
			ready := cond.Status == corev1.ConditionTrue
			return &ready
		}
	}
	return nil
}

// BuildWorkspace builds the pure GPU/accelerator workspace model.
func BuildWorkspace(in WorkspaceInput) WorkspaceModel {
	model := WorkspaceModel{
		DiscoverySources: []string{},
		Classes:          []AcceleratorClass{},
		Devices:          []DeviceRow{},
		Attention:        []AttentionItem{},
		Telemetry:        in.Telemetry,
		NodeClassByKey:   map[string]string{},
		NodeClasses:      map[string][]string{},
	}

	hasGPU := false
	hasOtherAccel := false
	sourceSet := map[string]bool{}
	addSource := func(src string) {
		if !sourceSet[src] {
			sourceSet[src] = true
			model.DiscoverySources = append(model.DiscoverySources, src)
		}
	}

	nodesReadable := in.NodesState == SourceFull || in.NodesState == SourcePartial
	podsReadable := in.PodsState == SourceFull || in.PodsState == SourcePartial

	// 1. Classify readable Nodes + compute physical GPU inventory once per node.
	type classAgg struct {
		class       AcceleratorClass
		nodeNames   map[string]struct{}
		allocTotal  int64
		reqTotal    int64
		hasReqData  bool
	}
	classesByID := map[string]*classAgg{}
	nodeEntriesByNode := map[string][]NodeAcceleratorEntry{}
	nodeByName := map[string]*corev1.Node{}
	gpuNodeNames := map[string]bool{}

	var provablePhysical int64
	provableNodes := 0
	totalGPUNodes := 0
	unprovableNodes := 0

	for _, node := range in.Nodes {
		if node == nil {
			continue
		}
		nodeByName[node.Name] = node
		entries := ClassifyNode(node)
		if len(entries) == 0 {
			continue
		}
		nodeHasGPU := false
		for _, e := range entries {
			if e.Family == FamilyGPU {
				hasGPU = true
				nodeHasGPU = true
			} else {
				hasOtherAccel = true
			}
			addSource("nodes")
			cid := e.ClassID()
			model.NodeClassByKey[node.Name+"\x00"+e.ResourceKey] = cid
			model.NodeClasses[node.Name] = append(model.NodeClasses[node.Name], cid)

			agg, ok := classesByID[cid]
			if !ok {
				agg = &classAgg{
					class: AcceleratorClass{
						ID:            cid,
						Family:        e.Family,
						Vendor:        e.Vendor,
						Product:       e.Product,
						Sharing:       e.Sharing,
						SharingFactor: e.SharingFactor,
						MIGProfile:    e.MIGProfile,
						ResourceKey:   e.ResourceKey,
						Unit:          e.Unit,
						UnitLabel:     UnitPlural(e.Unit),
					},
					nodeNames: map[string]struct{}{},
				}
				classesByID[cid] = agg
			}
			agg.nodeNames[node.Name] = struct{}{}
			agg.allocTotal += e.Allocatable
		}
		nodeEntriesByNode[node.Name] = entries
		if nodeHasGPU {
			gpuNodeNames[node.Name] = true
			totalGPUNodes++
			if phys, ok := NodePhysicalGPUs(node); ok {
				provablePhysical += phys
				provableNodes++
			} else {
				unprovableNodes++
			}
		}
	}

	// 2. Populated GPU DRA ResourceSlices (advertised inventory, separate unit).
	draNodeEntries := map[string][]NodeAcceleratorEntry{}
	for _, slice := range in.ResourceSlices {
		info, ok := ClassifyResourceSlice(slice)
		if !ok {
			continue
		}
		hasGPU = true
		addSource("resourceSlices")
		entry := NodeAcceleratorEntry{
			NodeName:    info.NodeName,
			Family:      FamilyGPU,
			Vendor:      VendorForKey(info.Driver),
			Product:     info.Product,
			Sharing:     SharingDRA,
			ResourceKey: "dra:" + info.Driver,
			Unit:        UnitDRADevice,
			Allocatable: info.DeviceCount,
		}
		cid := entry.ClassID()
		if info.NodeName != "" {
			model.NodeClassByKey[info.NodeName+"\x00"+entry.ResourceKey] = cid
			model.NodeClasses[info.NodeName] = append(model.NodeClasses[info.NodeName], cid)
			draNodeEntries[info.NodeName] = append(draNodeEntries[info.NodeName], entry)
			gpuNodeNames[info.NodeName] = true
		}
		agg, exists := classesByID[cid]
		if !exists {
			agg = &classAgg{
				class: AcceleratorClass{
					ID:          cid,
					Family:      entry.Family,
					Vendor:      entry.Vendor,
					Product:     entry.Product,
					Sharing:     entry.Sharing,
					ResourceKey: entry.ResourceKey,
					Unit:        entry.Unit,
					UnitLabel:   UnitPlural(entry.Unit),
				},
				nodeNames: map[string]struct{}{},
			}
			classesByID[cid] = agg
		}
		if info.NodeName != "" {
			agg.nodeNames[info.NodeName] = struct{}{}
		}
		agg.allocTotal += info.DeviceCount
	}

	// 3. Typed GPU DRA ResourceClaims (demand evidence).
	gpuDeviceClasses := GPUDeviceClasses(in.DeviceClasses)
	for _, claim := range in.ResourceClaims {
		if _, ok := ClassifyResourceClaim(claim, gpuDeviceClasses); ok {
			hasGPU = true
			addSource("resourceClaims")
		}
	}

	// 4. Kueue Workloads requesting GPU/accelerator keys (pre-Pod demand evidence).
	for _, wl := range in.KueueWorkloads {
		demand := InspectKueueWorkload(wl)
		if demand.HasGPU {
			hasGPU = true
			addSource("kueueWorkloads")
		}
		if demand.HasOtherAccelerator {
			hasOtherAccel = true
			addSource("kueueWorkloads")
		}
	}

	// 5. Pods requesting GPU/accelerator keys: discovery, scheduled requests per
	// (node, resourceKey), pending GPU pod count, and denied-nodes fallback!
	// Track requests per (nodeName, resourceKey) for bound non-terminal pods.
	type nodeKeyPair struct {
		node string
		key  string
	}
	requestedByNodeKey := map[nodeKeyPair]int64{}
	podsByNodeKey := map[nodeKeyPair]int64{}
	gpuPodKeys := map[string]bool{}       // namespace/name
	gpuPodClass := map[string]string{}    // namespace/name -> first classID
	var pendingGPUPodCount int64

	// When list nodes is denied, we still discover pods and build requested-only
	// classes keyed by resourceKey with product "Unknown (no Node access)".
	type deniedNodeKeyAgg struct {
		nodeName string
		key      string
		req      int64
		pods     int64
	}
	deniedDeviceMap := map[nodeKeyPair]*deniedNodeKeyAgg{}

	for _, pod := range in.Pods {
		if pod == nil {
			continue
		}
		reqs := EffectivePodAcceleratorRequests(pod)
		if len(reqs) == 0 {
			continue
		}
		podHasGPU := false
		for k := range reqs {
			if IsGPUCountKey(k) {
				hasGPU = true
				podHasGPU = true
			} else if IsOtherAcceleratorKey(k) {
				hasOtherAccel = true
			}
			addSource("pods")
		}
		podKey := pod.Namespace + "/" + pod.Name
		gpuPodKeys[podKey] = true

		if isTerminalPod(pod) {
			continue
		}
		if isPendingUnscheduledPod(pod) && podHasGPU {
			pendingGPUPodCount++
		}
		if pod.Spec.NodeName == "" {
			continue
		}
		for k, qty := range reqs {
			pair := nodeKeyPair{node: pod.Spec.NodeName, key: k}
			requestedByNodeKey[pair] += qty
			podsByNodeKey[pair]++

			cid := model.NodeClassByKey[pod.Spec.NodeName+"\x00"+k]
			if cid != "" {
				if _, set := gpuPodClass[podKey]; !set {
					gpuPodClass[podKey] = cid
				}
				if agg, ok := classesByID[cid]; ok {
					agg.reqTotal += qty
					agg.hasReqData = true
				}
			} else if !nodesReadable {
				// Denied-nodes graceful degradation: group by resourceKey.
				family, _ := FamilyForKey(k)
				vendor := VendorForKey(k)
				unit := DefaultUnitForKey(k)
				sharing := SharingUnknown
				migProfile := ""
				if p, ok := ParseMIGProfile(k); ok {
					sharing = SharingMIG
					migProfile = p
				} else if k == "nvidia.com/gpu.shared" {
					sharing = SharingTimeSliced
				} else if k == "nvidia.com/vgpu" {
					sharing = SharingHAMi
				}
				entry := NodeAcceleratorEntry{
					NodeName:    pod.Spec.NodeName,
					Family:      family,
					Vendor:      vendor,
					Product:     "Unknown (no Node access)",
					Sharing:     sharing,
					MIGProfile:  migProfile,
					ResourceKey: k,
					Unit:        unit,
				}
				cid = entry.ClassID()
				model.NodeClassByKey[pod.Spec.NodeName+"\x00"+k] = cid
				if _, set := gpuPodClass[podKey]; !set {
					gpuPodClass[podKey] = cid
				}
				agg, exists := classesByID[cid]
				if !exists {
					agg = &classAgg{
						class: AcceleratorClass{
							ID:          cid,
							Family:      family,
							Vendor:      vendor,
							Product:     entry.Product,
							Sharing:     sharing,
							MIGProfile:  migProfile,
							ResourceKey: k,
							Unit:        unit,
							UnitLabel:   UnitPlural(unit),
						},
						nodeNames: map[string]struct{}{},
					}
					classesByID[cid] = agg
				}
				agg.nodeNames[pod.Spec.NodeName] = struct{}{}
				agg.reqTotal += qty
				agg.hasReqData = true

				dAgg, ok := deniedDeviceMap[pair]
				if !ok {
					dAgg = &deniedNodeKeyAgg{nodeName: pod.Spec.NodeName, key: k}
					deniedDeviceMap[pair] = dAgg
				}
				dAgg.req += qty
				dAgg.pods++
			}
		}
	}

	// Discovery decision: real GPU or other accelerator evidence only.
	sort.Strings(model.DiscoverySources)
	model.Discovered = hasGPU || hasOtherAccel
	model.OnlyOtherAccelerators = !hasGPU && hasOtherAccel

	// Physical GPU inventory certainty.
	model.PhysicalInventory = PhysicalGPUInventory{
		ProvableNodes:   provableNodes,
		TotalGPUNodes:   totalGPUNodes,
		UnprovableNodes: unprovableNodes,
	}
	switch {
	case !nodesReadable:
		model.PhysicalInventory.Total = UnknownCount()
	case totalGPUNodes == 0:
		if in.NodesState == SourceFull {
			model.PhysicalInventory.Total = ExactCount(0)
		} else {
			model.PhysicalInventory.Total = LowerBoundCount(0)
		}
	case provableNodes == 0:
		model.PhysicalInventory.Total = UnknownCount()
	case unprovableNodes == 0 && in.NodesState == SourceFull:
		model.PhysicalInventory.Total = ExactCount(provablePhysical)
	default:
		model.PhysicalInventory.Total = LowerBoundCount(provablePhysical)
	}

	// 6. Match active Radar Issues to GPU nodes and GPU pods/workloads.
	nodeIssues := map[string][]AttentionItem{}
	classIssueCounts := map[string]int{}
	var matchedAttention []AttentionItem
	for _, iss := range in.Issues {
		matched := false
		if iss.Kind == "Node" && iss.Namespace == "" && gpuNodeNames[iss.Name] {
			matched = true
			iss.Category = "device"
			if cids := model.NodeClasses[iss.Name]; len(cids) > 0 {
				iss.ClassID = cids[0]
				for _, cid := range cids {
					classIssueCounts[cid]++
				}
			}
			nodeIssues[iss.Name] = append(nodeIssues[iss.Name], iss)
			model.DeviceAttentionCount++
		} else if iss.Kind == "Pod" && gpuPodKeys[iss.Namespace+"/"+iss.Name] {
			matched = true
			iss.Category = "workload"
			if cid := gpuPodClass[iss.Namespace+"/"+iss.Name]; cid != "" {
				iss.ClassID = cid
				classIssueCounts[cid]++
			}
			model.WorkloadAttentionCount++
		}
		if matched {
			matchedAttention = append(matchedAttention, iss)
		}
	}
	sort.Slice(matchedAttention, func(i, j int) bool {
		si, sj := severityRank(matchedAttention[i].Severity), severityRank(matchedAttention[j].Severity)
		if si != sj {
			return si < sj
		}
		if matchedAttention[i].Category != matchedAttention[j].Category {
			return matchedAttention[i].Category == "device"
		}
		if matchedAttention[i].Namespace != matchedAttention[j].Namespace {
			return matchedAttention[i].Namespace < matchedAttention[j].Namespace
		}
		return matchedAttention[i].Name < matchedAttention[j].Name
	})
	model.AttentionTotal = len(matchedAttention)
	if len(matchedAttention) > 5 {
		model.Attention = matchedAttention[:5]
	} else {
		model.Attention = matchedAttention
	}
	model.AttentionLowerBound = in.NodesState != SourceFull || in.PodsState != SourceFull

	// 7. Finalize AcceleratorClass ledger rows with honest certainty.
	reqCertainty := func() Certainty {
		switch in.PodsState {
		case SourceFull:
			if in.NodesState == SourceFull {
				return CertaintyExact
			}
			return CertaintyLowerBound
		case SourcePartial:
			return CertaintyLowerBound
		default:
			return CertaintyUnknown
		}
	}
	nodeCertainty := func() Certainty {
		if in.NodesState == SourceFull {
			return CertaintyExact
		}
		if in.NodesState == SourcePartial {
			return CertaintyLowerBound
		}
		return CertaintyUnknown
	}

	for _, agg := range classesByID {
		c := agg.class
		nCount := int64(len(agg.nodeNames))
		if nodesReadable {
			c.Nodes = CountFact{Value: &nCount, Certainty: nodeCertainty()}
			alloc := agg.allocTotal
			c.Allocatable = CountFact{Value: &alloc, Certainty: nodeCertainty()}
			if nCount == 1 {
				for name := range agg.nodeNames {
					c.SingleNodeName = name
				}
			}
		} else {
			// Denied nodes: nodes count is a lower bound from readable pods,
			// supply (allocatable) is unknown.
			if nCount > 0 {
				c.Nodes = LowerBoundCount(nCount)
			} else {
				c.Nodes = UnknownCount()
			}
			c.Allocatable = UnknownCount()
		}

		if c.Sharing == SharingDRA {
			// DRA requests come from ResourceClaims rather than extended pod
			// resource keys; do not misreport 0 requested from pod extended keys.
			c.Requested = UnknownCount()
		} else if podsReadable {
			req := agg.reqTotal
			c.Requested = CountFact{Value: &req, Certainty: reqCertainty()}
		} else {
			c.Requested = UnknownCount()
		}
		c.AttentionCount = classIssueCounts[c.ID]
		model.Classes = append(model.Classes, c)
	}

	sort.Slice(model.Classes, func(i, j int) bool {
		a, b := model.Classes[i], model.Classes[j]
		if a.Family != b.Family {
			return a.Family == FamilyGPU
		}
		av, bv := factSortValue(a.Allocatable), factSortValue(b.Allocatable)
		if av != bv {
			return av > bv
		}
		ar, br := factSortValue(a.Requested), factSortValue(b.Requested)
		if ar != br {
			return ar > br
		}
		if a.Product != b.Product {
			return a.Product < b.Product
		}
		return a.ID < b.ID
	})

	// 8. Build Devices rows (problems first, then most requested, then node name).
	if nodesReadable {
		addDeviceEntries := func(nodeName string, entries []NodeAcceleratorEntry) {
			node := nodeByName[nodeName]
			var ready *bool
			var unsched *bool
			if node != nil {
				ready = isNodeReady(node)
				u := node.Spec.Unschedulable
				unsched = &u
			}
			issues := nodeIssues[nodeName]
			if issues == nil {
				issues = []AttentionItem{}
			}
			for _, e := range entries {
				cid := e.ClassID()
				pair := nodeKeyPair{node: nodeName, key: e.ResourceKey}
				alloc := ExactCount(e.Allocatable)
				var req CountFact
				var pCount CountFact
				if e.Sharing == SharingDRA {
					req = UnknownCount()
					pCount = UnknownCount()
				} else if podsReadable {
					rc := reqCertainty()
					rv := requestedByNodeKey[pair]
					pv := podsByNodeKey[pair]
					req = CountFact{Value: &rv, Certainty: rc}
					pCount = CountFact{Value: &pv, Certainty: rc}
				} else {
					req = UnknownCount()
					pCount = UnknownCount()
				}
				model.Devices = append(model.Devices, DeviceRow{
					ID:             fmt.Sprintf("%s/%s", nodeName, e.ResourceKey),
					NodeName:       nodeName,
					NodeAccessible: node != nil,
					ClassID:        cid,
					Family:         e.Family,
					Vendor:         e.Vendor,
					Product:        e.Product,
					Sharing:        e.Sharing,
					SharingFactor:  e.SharingFactor,
					MIGProfile:     e.MIGProfile,
					ResourceKey:    e.ResourceKey,
					Unit:           e.Unit,
					UnitLabel:      UnitPlural(e.Unit),
					Allocatable:    alloc,
					Requested:      req,
					PodCount:       pCount,
					NodeReady:      ready,
					Unschedulable:  unsched,
					Issues:         issues,
				})
			}
		}
		for nodeName, entries := range nodeEntriesByNode {
			addDeviceEntries(nodeName, entries)
		}
		for nodeName, entries := range draNodeEntries {
			addDeviceEntries(nodeName, entries)
		}
	} else {
		// Denied list nodes: synthesize rows for nodes caller's pods run on.
		for pair, dAgg := range deniedDeviceMap {
			cid := model.NodeClassByKey[pair.node+"\x00"+pair.key]
			agg := classesByID[cid]
			if agg == nil {
				continue
			}
			model.Devices = append(model.Devices, DeviceRow{
				ID:             fmt.Sprintf("%s/%s", pair.node, pair.key),
				NodeName:       pair.node,
				NodeAccessible: false,
				ClassID:        cid,
				Family:         agg.class.Family,
				Vendor:         agg.class.Vendor,
				Product:        agg.class.Product,
				Sharing:        agg.class.Sharing,
				MIGProfile:     agg.class.MIGProfile,
				ResourceKey:    pair.key,
				Unit:           agg.class.Unit,
				UnitLabel:      agg.class.UnitLabel,
				Allocatable:    UnknownCount(),
				Requested:      LowerBoundCount(dAgg.req),
				PodCount:       LowerBoundCount(dAgg.pods),
				Issues:         []AttentionItem{},
			})
		}
	}

	sort.Slice(model.Devices, func(i, j int) bool {
		a, b := model.Devices[i], model.Devices[j]
		aProb := deviceProblemRank(a)
		bProb := deviceProblemRank(b)
		if aProb != bProb {
			return aProb < bProb
		}
		ar, br := factSortValue(a.Requested), factSortValue(b.Requested)
		if ar != br {
			return ar > br
		}
		if a.NodeName != b.NodeName {
			return a.NodeName < b.NodeName
		}
		return a.ResourceKey < b.ResourceKey
	})

	// 9. Waiting summary: plain pending GPU pod count + authorized link target.
	linkTarget := "workloads"
	if in.CapacityAccessible {
		linkTarget = "capacity"
	}
	var pendingFact CountFact
	switch in.PodsState {
	case SourceFull:
		pendingFact = ExactCount(pendingGPUPodCount)
	case SourcePartial:
		pendingFact = LowerBoundCount(pendingGPUPodCount)
	default:
		pendingFact = UnknownCount()
	}
	model.Waiting = WaitingSummary{
		PendingGPUPods: pendingFact,
		LinkTarget:     linkTarget,
	}

	return model
}

func deviceProblemRank(d DeviceRow) int {
	if len(d.Issues) > 0 {
		best := 10
		for _, iss := range d.Issues {
			if r := severityRank(iss.Severity); r < best {
				best = r
			}
		}
		return best
	}
	if d.NodeReady != nil && !*d.NodeReady {
		return 15
	}
	if d.Unschedulable != nil && *d.Unschedulable {
		return 20
	}
	return 100
}

func severityRank(sev string) int {
	switch strings.ToLower(sev) {
	case "critical":
		return 0
	case "high":
		return 1
	case "medium", "warning":
		return 2
	case "low", "info":
		return 3
	default:
		return 4
	}
}

func factSortValue(f CountFact) int64 {
	if f.Value == nil {
		return -1
	}
	return *f.Value
}
