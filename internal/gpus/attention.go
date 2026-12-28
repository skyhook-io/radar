package gpus

import (
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

// 6. Match active Radar Issues to GPU nodes, GPU pods, and resolved root
// GPU workloads using group-qualified subject keys, deduplicating by canonical
// issue ID so multi-pod failures fold 1:1 with /issues.
func (b *workspaceBuilder) foldAttention() {
	nodeIssueSeen := map[string]map[string]struct{}{}
	seenClassIssue := map[string]struct{}{}
	countClassIssue := func(cid, issID string) {
		if cid == "" {
			return
		}
		k := cid + "\x00" + issID
		if _, dup := seenClassIssue[k]; dup {
			return
		}
		seenClassIssue[k] = struct{}{}
		b.classIssueCounts[cid]++
	}
	type attentionGroupMeta struct {
		repPod           string
		titleAgreed      bool
		msgAgreed        bool
		reasonAgreed     bool
		perPodGPUAgreed  bool
		perPodGPUKey     string
		perPodGPUQty     int64
		sourceNamespaces map[string]struct{}
	}
	matchedByID := map[string]AttentionItem{}
	matchedMetaByID := map[string]*attentionGroupMeta{}
	matchedPodsByID := map[string]map[string]struct{}{}
	matchedOrder := make([]string, 0)
	attentionRowKey := func(inp AttentionInput) string {
		key := AttentionDedupKey(inp.Item)
		if inp.GroupKey != "" {
			key = key + "\x00" + inp.GroupKey
		}
		return key
	}
	recordMatched := func(inp AttentionInput) {
		iss := inp.Item
		sourceNS := iss.Namespace
		isPod := iss.Group == "" && iss.Kind == "Pod"
		sub := SubjectKey(iss.Group, iss.Kind, iss.Namespace, iss.Name)
		key := attentionRowKey(inp)
		if prev, exists := matchedByID[key]; exists {
			meta := matchedMetaByID[key]
			if sourceNS != "" {
				meta.sourceNamespaces[sourceNS] = struct{}{}
			}
			if isPod {
				seenPods := matchedPodsByID[key]
				if _, dupPod := seenPods[sub]; !dupPod {
					seenPods[sub] = struct{}{}
					prev.AffectedCount = len(seenPods)
					prev.RequestedByKey = mergePendingRequests(prev.RequestedByKey, iss.RequestedByKey)
					if meta.perPodGPUAgreed {
						if iss.WaitingSince == nil || len(iss.RequestedByKey) != 1 ||
							iss.RequestedByKey[0].ResourceKey != meta.perPodGPUKey ||
							iss.RequestedByKey[0].Quantity != meta.perPodGPUQty {
							meta.perPodGPUAgreed = false
						}
					}
					if iss.WaitingSince != nil && (prev.WaitingSince == nil || iss.WaitingSince.Before(*prev.WaitingSince)) {
						prev.WaitingSince = iss.WaitingSince
					}
					if strings.TrimSpace(iss.Title) != strings.TrimSpace(prev.Title) {
						meta.titleAgreed = false
					}
					if strings.TrimSpace(iss.Message) != strings.TrimSpace(prev.Message) {
						meta.msgAgreed = false
					}
					if iss.Reason != prev.Reason {
						meta.reasonAgreed = false
						if iss.Reason != "" && (prev.Reason == "" || iss.Reason < prev.Reason) {
							prev.Reason = iss.Reason
						}
					}
					if meta.repPod == "" || sub < meta.repPod {
						meta.repPod = sub
						if inp.OwnerKind != "" && inp.OwnerName != "" {
							prev.Kind = inp.OwnerKind
							prev.Group = inp.OwnerGroup
							prev.Namespace = inp.OwnerNamespace
							prev.Name = inp.OwnerName
						} else if isPod {
							prev.Name = iss.Name
						}
						if inp.IssueTarget != nil {
							target := *inp.IssueTarget
							prev.IssueTarget = &target
						}
					}
				}
			}
			// Keep higher-severity or device-categorized representative.
			if severityRank(iss.Severity) < severityRank(prev.Severity) ||
				(severityRank(iss.Severity) == severityRank(prev.Severity) && iss.Category == AttentionDevice && prev.Category != AttentionDevice) {
				prev.Severity = iss.Severity
				prev.Category = iss.Category
			}
			matchedByID[key] = prev
			return
		}
		if inp.OwnerKind != "" && inp.OwnerName != "" && isPod {
			iss.Kind = inp.OwnerKind
			iss.Group = inp.OwnerGroup
			iss.Namespace = inp.OwnerNamespace
			iss.Name = inp.OwnerName
			if inp.IssueTarget != nil {
				target := *inp.IssueTarget
				iss.IssueTarget = &target
			}
		}
		seenPods := map[string]struct{}{}
		repPod := ""
		if isPod {
			seenPods[sub] = struct{}{}
			iss.AffectedCount = 1
			repPod = sub
		}
		sourceNamespaces := map[string]struct{}{}
		if sourceNS != "" {
			sourceNamespaces[sourceNS] = struct{}{}
		}
		if iss.Namespace != "" {
			sourceNamespaces[iss.Namespace] = struct{}{}
		}
		perPodAgreed := isPod && iss.WaitingSince != nil && len(iss.RequestedByKey) == 1 && iss.RequestedByKey[0].Quantity > 0
		perPodKey := ""
		var perPodQty int64
		if perPodAgreed {
			perPodKey = iss.RequestedByKey[0].ResourceKey
			perPodQty = iss.RequestedByKey[0].Quantity
		}
		matchedByID[key] = iss
		matchedMetaByID[key] = &attentionGroupMeta{
			repPod:           repPod,
			titleAgreed:      true,
			msgAgreed:        true,
			reasonAgreed:     true,
			perPodGPUAgreed:  perPodAgreed,
			perPodGPUKey:     perPodKey,
			perPodGPUQty:     perPodQty,
			sourceNamespaces: sourceNamespaces,
		}
		matchedPodsByID[key] = seenPods
		matchedOrder = append(matchedOrder, key)
	}
	nodeFaults := map[string][]AttentionItem{}
	affectedPods := map[string][]AttentionAffectedPod{}
	podSeverity := map[string]issuesapi.Severity{}
	isGPUNode := func(iss AttentionItem) bool {
		return iss.Group == "" && iss.Kind == "Node" && iss.Namespace == "" && (b.gpuNodeNames[iss.Name] || b.attentionGPUNodeNames[iss.Name])
	}
	faultedNodes := map[string]bool{}
	for _, inp := range b.in.Issues {
		if inp.AcceleratorNodeFault && isGPUNode(inp.Item) {
			faultedNodes[inp.Item.Name] = true
		}
	}
	for _, inp := range b.in.Issues {
		iss := inp.Item
		dedupKey := AttentionDedupKey(iss)
		rowKey := attentionRowKey(inp)
		subKey := SubjectKey(iss.Group, iss.Kind, iss.Namespace, iss.Name)
		if isGPUNode(iss) {
			iss.Category = AttentionDevice
			inp.Item = iss
			if inp.AcceleratorNodeFault {
				rowKey = nodeFaultRowKey(iss.Name)
			}
			for cid := range b.nodeClassSets[iss.Name] {
				countClassIssue(cid, rowKey)
			}
			if nodeIssueSeen[iss.Name] == nil {
				nodeIssueSeen[iss.Name] = map[string]struct{}{}
			}
			if _, dup := nodeIssueSeen[iss.Name][dedupKey]; !dup {
				nodeIssueSeen[iss.Name][dedupKey] = struct{}{}
				b.nodeIssues[iss.Name] = append(b.nodeIssues[iss.Name], iss)
				if inp.AcceleratorNodeFault {
					nodeFaults[iss.Name] = append(nodeFaults[iss.Name], iss)
				}
			}
			if !inp.AcceleratorNodeFault {
				recordMatched(inp)
			}
		} else if node := b.gpuPodNode[subKey]; inp.UnhealthyDevice && faultedNodes[node] {
			for cid := range b.gpuPodClasses[subKey] {
				countClassIssue(cid, nodeFaultRowKey(node))
			}
			affected := AttentionAffectedPod{Namespace: iss.Namespace, Name: iss.Name, Message: iss.Message}
			if inp.OwnerKind != "" && inp.OwnerName != "" {
				affected.Workload = &AttentionTarget{Kind: inp.OwnerKind, Group: inp.OwnerGroup, Namespace: inp.OwnerNamespace, Name: inp.OwnerName}
			}
			affectedPods[node] = append(affectedPods[node], affected)
			if prev, ok := podSeverity[node]; !ok || severityRank(iss.Severity) < severityRank(prev) {
				podSeverity[node] = iss.Severity
			}
		} else if iss.Group == "" && iss.Kind == "Pod" && b.gpuPodKeys[subKey] {
			iss.Category = AttentionWorkload
			for cid := range b.gpuPodClasses[subKey] {
				countClassIssue(cid, rowKey)
			}
			if meta, ok := b.gpuPodPending[subKey]; ok {
				iss.WaitingSince = meta.waitingSince
				iss.RequestedByKey = sortedPendingRequests(meta.reqsByKey)
			}
			inp.Item = iss
			recordMatched(inp)
		} else if b.in.WorkloadSubjects[subKey] {
			iss.Category = AttentionWorkload
			inp.Item = iss
			recordMatched(inp)
		}
	}
	for node, faults := range nodeFaults {
		key := nodeFaultRowKey(node)
		matchedByID[key] = nodeFaultRow(faults, affectedPods[node], podSeverity[node])
		matchedOrder = append(matchedOrder, key)
	}
	matchedAttention := make([]AttentionItem, 0, len(matchedOrder))
	for _, key := range matchedOrder {
		iss := matchedByID[key]
		meta := matchedMetaByID[key]
		if meta != nil && iss.AffectedCount > 1 {
			if meta.perPodGPUAgreed && meta.perPodGPUQty > 0 {
				iss.PerPodRequestedGPUs = meta.perPodGPUQty
			}
			if !meta.titleAgreed {
				if meta.reasonAgreed && iss.Reason != "" {
					iss.Title = fmt.Sprintf("%s across %d pods — inspect individual pods for details", iss.Reason, iss.AffectedCount)
				} else {
					iss.Title = fmt.Sprintf("Multiple issues across %d pods — inspect individual pods for details", iss.AffectedCount)
				}
				iss.Message = ""
			} else if !meta.msgAgreed {
				iss.Message = ""
			}
		}
		if iss.Category == AttentionDevice {
			b.model.DeviceAttentionCount++
		} else {
			b.model.WorkloadAttentionCount++
			if meta != nil && len(meta.sourceNamespaces) > 0 {
				for ns := range meta.sourceNamespaces {
					b.model.WorkloadAttentionKeysByNS[ns] = append(b.model.WorkloadAttentionKeysByNS[ns], key)
				}
			} else if iss.Namespace != "" {
				b.model.WorkloadAttentionKeysByNS[iss.Namespace] = append(b.model.WorkloadAttentionKeysByNS[iss.Namespace], key)
			}
		}
		matchedAttention = append(matchedAttention, iss)
	}
	sort.Slice(matchedAttention, func(i, j int) bool {
		si, sj := severityRank(matchedAttention[i].Severity), severityRank(matchedAttention[j].Severity)
		if si != sj {
			return si < sj
		}
		if matchedAttention[i].Category != matchedAttention[j].Category {
			return matchedAttention[i].Category == AttentionDevice
		}
		if matchedAttention[i].AffectedCount != matchedAttention[j].AffectedCount {
			return matchedAttention[i].AffectedCount > matchedAttention[j].AffectedCount
		}
		if matchedAttention[i].Namespace != matchedAttention[j].Namespace {
			return matchedAttention[i].Namespace < matchedAttention[j].Namespace
		}
		if matchedAttention[i].Name != matchedAttention[j].Name {
			return matchedAttention[i].Name < matchedAttention[j].Name
		}
		if matchedAttention[i].Kind != matchedAttention[j].Kind {
			return matchedAttention[i].Kind < matchedAttention[j].Kind
		}
		if matchedAttention[i].Group != matchedAttention[j].Group {
			return matchedAttention[i].Group < matchedAttention[j].Group
		}
		if matchedAttention[i].Reason != matchedAttention[j].Reason {
			return matchedAttention[i].Reason < matchedAttention[j].Reason
		}
		if matchedAttention[i].ID != matchedAttention[j].ID {
			return matchedAttention[i].ID < matchedAttention[j].ID
		}
		return matchedAttention[i].Title < matchedAttention[j].Title
	})
	b.model.AttentionTotal = len(matchedAttention)
	attentionCap := b.in.AttentionLimit
	if attentionCap <= 0 {
		attentionCap = 5
	}
	if len(matchedAttention) > attentionCap {
		b.model.Attention = matchedAttention[:attentionCap]
	} else {
		b.model.Attention = matchedAttention
	}
	b.model.AttentionLowerBound = b.in.NodesState != SourceFull || b.in.PodsState != SourceFull || !b.claimsComplete || !b.slicesComplete || b.draIncomplete || b.hasUnresolvedAttentionDRAClaims
}

func nodeFaultRowKey(node string) string {
	return "node-fault\x00" + node
}

// nodeFaultRow is the one row for a Node with accelerator faults: headed by its
// most severe fault, as severe as anything folded into it.
func nodeFaultRow(faults []AttentionItem, pods []AttentionAffectedPod, podSeverity issuesapi.Severity) AttentionItem {
	sort.Slice(faults, func(i, j int) bool {
		if si, sj := severityRank(faults[i].Severity), severityRank(faults[j].Severity); si != sj {
			return si < sj
		}
		return faults[i].Reason < faults[j].Reason
	})
	sort.Slice(pods, func(i, j int) bool {
		if pods[i].Namespace != pods[j].Namespace {
			return pods[i].Namespace < pods[j].Namespace
		}
		return pods[i].Name < pods[j].Name
	})
	row := faults[0]
	for _, f := range faults[1:] {
		row.MoreFaults = append(row.MoreFaults, AttentionFault{ID: f.ID, Severity: f.Severity, Reason: f.Reason, Title: f.Title})
	}
	row.AffectedPods = pods
	row.AffectedCount = len(pods)
	if len(pods) > 0 && severityRank(podSeverity) < severityRank(row.Severity) {
		row.Severity = podSeverity
	}
	return row
}

// 9. Waiting summary: plain count of unbound, non-terminal, non-gated,
// non-DaemonSet GPU Pods and their per-resource-key requests within
// caller-readable namespaces.
func (b *workspaceBuilder) buildWaitingSummary() {
	var pendingFact accelerators.CountFact
	pendingReqs := sortedPendingRequests(b.pendingReqsByKey)
	switch b.in.PodsState {
	case SourceFull:
		if b.claimsComplete && !b.hasUnresolvedPendingDRAClaims {
			pendingFact = accelerators.ExactCount(b.pendingGPUPodCount)
		} else {
			pendingFact = accelerators.LowerBoundCount(b.pendingGPUPodCount)
		}
	case SourcePartial:
		pendingFact = accelerators.LowerBoundCount(b.pendingGPUPodCount)
	default:
		pendingFact = accelerators.UnknownCount()
	}
	var kueueFact *accelerators.CountFact
	if b.in.KueueWorkloadsState != "" && b.in.KueueWorkloadsState != SourceNotInstalled {
		var f accelerators.CountFact
		switch b.in.KueueWorkloadsState {
		case SourceFull:
			if b.hasUnresolvedKueueDRAAwaiting {
				f = accelerators.LowerBoundCount(b.kueueAwaitingCount)
			} else {
				f = accelerators.ExactCount(b.kueueAwaitingCount)
			}
		case SourcePartial:
			f = accelerators.LowerBoundCount(b.kueueAwaitingCount)
		default:
			f = accelerators.UnknownCount()
		}
		kueueFact = &f
	}
	b.model.Waiting = WaitingSummary{
		UnscheduledGPUPods:       pendingFact,
		UnscheduledRequestsByKey: pendingReqs,
		KueueAwaitingWorkloads:   kueueFact,
	}
}

func sortedPendingRequests(byKey map[string]int64) []PendingResourceRequest {
	if len(byKey) == 0 {
		return nil
	}
	out := make([]PendingResourceRequest, 0, len(byKey))
	for k, qty := range byKey {
		if qty > 0 {
			out = append(out, PendingResourceRequest{ResourceKey: k, Quantity: qty})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Quantity != out[j].Quantity {
			return out[i].Quantity > out[j].Quantity
		}
		return out[i].ResourceKey < out[j].ResourceKey
	})
	return out
}

func mergePendingRequests(a, b []PendingResourceRequest) []PendingResourceRequest {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	byKey := make(map[string]int64, len(a)+len(b))
	for _, r := range a {
		byKey[r.ResourceKey] += r.Quantity
	}
	for _, r := range b {
		byKey[r.ResourceKey] += r.Quantity
	}
	return sortedPendingRequests(byKey)
}

func podSchedulingWaitSince(pod *corev1.Pod) *time.Time {
	if pod == nil || pod.Spec.NodeName != "" {
		return nil
	}
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodScheduled && cond.Status == corev1.ConditionFalse && !cond.LastTransitionTime.IsZero() {
			t := cond.LastTransitionTime.Time.UTC()
			return &t
		}
	}
	return nil
}

func severityRank(sev issuesapi.Severity) int {
	switch sev {
	case issuesapi.SeverityCritical:
		return 0
	case issuesapi.SeverityWarning:
		return 1
	default:
		return 2
	}
}

// formatShareUnitLabel formats a disambiguated plural label for virtual GPU or
// MIG share units (e.g. "1g.5gb MPS 4× shares", "time-sliced 4× shares").
func formatShareUnitLabel(migProfile string, sharing accelerators.SharingMode, factor int) string {
	switch {
	case migProfile != "" && sharing == accelerators.SharingMPS && factor > 1:
		return fmt.Sprintf("%s MPS %d× shares", migProfile, factor)
	case migProfile != "" && sharing == accelerators.SharingMPS:
		return migProfile + " MPS shares"
	case migProfile != "" && factor > 1:
		return fmt.Sprintf("%s %d× shares", migProfile, factor)
	case migProfile != "":
		return migProfile + " shares"
	case sharing == accelerators.SharingMPS && factor > 1:
		return fmt.Sprintf("MPS %d× shares", factor)
	case sharing == accelerators.SharingMPS:
		return "MPS shares"
	case sharing == accelerators.SharingTimeSliced && factor > 1:
		return fmt.Sprintf("time-sliced %d× shares", factor)
	case factor > 1:
		return fmt.Sprintf("%d× shares", factor)
	default:
		return "shares"
	}
}

// ClassifyPodGPURequest classifies a single non-DRA extended-resource request
// key on a Pod using the resolved Node AcceleratorClass when available.
// Without a resolved class (unbound Pod or unreadable/missing Node), */gpu and
// unsuffixed MIG keys remain neutral (UnitUnknown with the resource key as
// UnitLabel) because they may map to time-sliced, MPS, or single-mode MIG
// units on the scheduling target.
func ClassifyPodGPURequest(resourceKey string, cls *AcceleratorClass) PodGPURequestUnit {
	if cls != nil {
		res := PodGPURequestUnit{
			Unit:          cls.Unit,
			Product:       cls.Product,
			Sharing:       cls.Sharing,
			SharingFactor: cls.SharingFactor,
			MIGProfile:    cls.MIGProfile,
		}
		switch {
		case cls.Unit == accelerators.UnitGPU && cls.Sharing == accelerators.SharingExclusive:
			res.ConfirmedExclusive = true
			if cls.UnitLabel != "" {
				res.UnitLabel = cls.UnitLabel
			} else {
				res.UnitLabel = accelerators.UnitPlural(accelerators.UnitGPU)
			}
		case cls.Unit == accelerators.UnitGPU:
			// Unconfirmed sharing on an observed GPU node (e.g. SharingUnknown)
			// may represent time-sliced or MPS shares rather than exclusive
			// physical cards; keep Unit neutral so it never plots or sums with
			// confirmed exclusive GPUs.
			res.Unit = accelerators.UnitUnknown
			res.UnitLabel = "GPU units"
		case cls.Unit == accelerators.UnitMIGSlice:
			if res.MIGProfile == "" {
				res.MIGProfile, _ = accelerators.ParseMIGProfile(resourceKey)
			}
			if res.MIGProfile != "" {
				res.UnitLabel = res.MIGProfile + " slices"
			} else if cls.UnitLabel != "" {
				res.UnitLabel = cls.UnitLabel
			} else {
				res.UnitLabel = accelerators.UnitPlural(accelerators.UnitMIGSlice)
			}
		case cls.Unit == accelerators.UnitShare:
			if res.MIGProfile == "" {
				res.MIGProfile, _ = accelerators.ParseMIGProfile(resourceKey)
			}
			res.UnitLabel = formatShareUnitLabel(res.MIGProfile, res.Sharing, res.SharingFactor)
		default:
			if cls.UnitLabel != "" {
				res.UnitLabel = cls.UnitLabel
			} else {
				res.UnitLabel = accelerators.UnitPlural(cls.Unit)
			}
		}
		return res
	}

	unit := accelerators.DefaultUnitForKey(resourceKey)
	if unit == accelerators.UnitGPU || unit == accelerators.UnitMIGSlice {
		return PodGPURequestUnit{
			Unit:      accelerators.UnitUnknown,
			UnitLabel: resourceKey,
			Sharing:   accelerators.SharingUnknown,
		}
	}
	res := PodGPURequestUnit{
		Unit:      unit,
		UnitLabel: accelerators.UnitPlural(unit),
		Sharing:   accelerators.SharingUnknown,
	}
	if unit == accelerators.UnitShare {
		res.MIGProfile, _ = accelerators.ParseMIGProfile(resourceKey)
		res.UnitLabel = formatShareUnitLabel(res.MIGProfile, accelerators.SharingUnknown, 0)
	}
	return res
}
