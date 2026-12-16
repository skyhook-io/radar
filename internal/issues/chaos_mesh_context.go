package issues

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/conditions"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

const (
	chaosMeshGroup             = "chaos-mesh.org"
	chaosMeshPauseAnnotation   = "experiment.chaos-mesh.org/pause"
	factActiveChaosExperiment  = "active_chaos_experiment"
	chaosOneShotRecentWindow   = 15 * time.Minute
	chaosScheduleRecentWindow  = 1 * time.Hour
	maxChaosIssueExperiments   = 3
	maxClusterChaosExperiments = 10
	maxChaosIssueWitnessPods   = 200
	maxChaosFieldLen           = 64
	maxChaosSelectorSummaryLen = 160
)

type chaosKindSpec struct {
	kind          string
	resource      string
	scheduleField string
}

var chaosMeshDirectKinds = []chaosKindSpec{
	{kind: "PodChaos", resource: "podchaos", scheduleField: "podChaos"},
	{kind: "NetworkChaos", resource: "networkchaos", scheduleField: "networkChaos"},
	{kind: "StressChaos", resource: "stresschaos", scheduleField: "stressChaos"},
	{kind: "DNSChaos", resource: "dnschaos", scheduleField: "dnsChaos"},
	{kind: "HTTPChaos", resource: "httpchaos", scheduleField: "httpChaos"},
	{kind: "IOChaos", resource: "iochaos", scheduleField: "ioChaos"},
	{kind: "TimeChaos", resource: "timechaos", scheduleField: "timeChaos"},
}

var chaosMeshScheduleKind = chaosKindSpec{
	kind:     "Schedule",
	resource: "schedules",
}

var chaosMeshScheduleFieldByType = func() map[string]chaosKindSpec {
	m := make(map[string]chaosKindSpec, len(chaosMeshDirectKinds))
	for _, spec := range chaosMeshDirectKinds {
		m[spec.kind] = spec
	}
	return m
}()

// HasChaosMeshCRDs reports whether discovery serves any supported Chaos Mesh
// CRD, so callers can bail out before building provider state on clusters
// without Chaos Mesh.
func HasChaosMeshCRDs(disc *k8s.ResourceDiscovery) bool {
	if disc == nil {
		return false
	}
	for _, spec := range chaosMeshDirectKinds {
		if _, ok := disc.GetGVRWithGroup(spec.kind, chaosMeshGroup); ok {
			return true
		}
	}
	_, ok := disc.GetGVRWithGroup(chaosMeshScheduleKind.kind, chaosMeshGroup)
	return ok
}

type chaosSelector struct {
	namespaces          []string
	hasExplicitPods     bool
	pods                map[string][]string
	labelSelector       labels.Selector
	annotationSelectors map[string]string
	fieldSelectors      map[string]string
	podPhaseSelectors   []string
	nodes               []string
	nodeSelector        labels.Selector
	peer                bool
	valid               bool
	summary             string
}

type chaosExperiment struct {
	ref              Ref
	uid              types.UID
	gvr              schema.GroupVersionResource
	chaosKind        string
	rawAction        string
	action           string
	schedule         string
	duration         string
	selectors        []chaosSelector
	targetNamespaces []string
	injected         bool
	recentlyInjected bool
	latestInjectedAt time.Time
	hasRecords       bool
	hasPeerRecords   bool
	recovering       bool
	injectedPods     map[string]bool
	recordPods       map[string]bool
	peerRecordPods   map[string]bool
	scheduledBy      *Ref
	scheduledByUID   types.UID
}

type chaosAccess struct {
	cluster  func(kind, group string) bool
	related  func(Ref) bool
	evidence func(EvidenceRead) bool
}

func (a chaosAccess) canReadNode() bool {
	return a.cluster == nil || a.cluster("Node", "")
}

func (a chaosAccess) canReadRelated(ref Ref) bool {
	return a.related == nil || a.related(ref)
}

func (a chaosAccess) canReadChaos(resource, namespace, name, kind string) bool {
	ref := Ref{Group: chaosMeshGroup, Kind: kind, Namespace: namespace, Name: name}
	if a.related != nil && !a.related(ref) {
		return false
	}
	if a.evidence != nil && !a.evidence(EvidenceRead{
		Group:     chaosMeshGroup,
		Resource:  resource,
		Namespace: namespace,
		Verb:      "list",
		Exact:     true,
	}) {
		return false
	}
	return true
}

type chaosExperimentProvider interface {
	activeChaosExperiments() []chaosExperiment
	chaosIssueTargets(issue Issue, members []Issue, access chaosAccess) (pods []*corev1.Pod, tmplLabels, tmplAnnotations map[string]string, hasTemplate bool)
	chaosNodeLabels(nodeName string, canReadNode bool) (map[string]string, bool)
}

func (p *CacheProvider) activeChaosExperiments() []chaosExperiment {
	if p == nil || p.dynamic == nil || p.discovery == nil {
		return nil
	}
	p.chaosExperimentsOnce.Do(func() {
		p.chaosExperiments = loadActiveChaosExperiments(p, time.Now())
	})
	return p.chaosExperiments
}

func loadActiveChaosExperiments(p *CacheProvider, now time.Time) []chaosExperiment {
	if !HasChaosMeshCRDs(p.discovery) {
		return nil
	}
	var out []chaosExperiment
	readKind := func(spec chaosKindSpec) {
		gvr, ok := p.discovery.GetGVRWithGroup(spec.kind, chaosMeshGroup)
		if !ok {
			return
		}
		items, err := p.dynamic.ListWatchedReadOnly(gvr)
		if err != nil || len(items) == 0 {
			return
		}
		for _, item := range items {
			if item == nil {
				continue
			}
			if exp, ok := parseChaosExperiment(gvr, spec.kind, item, now); ok {
				out = append(out, exp)
			}
		}
	}
	for _, spec := range chaosMeshDirectKinds {
		readKind(spec)
	}
	readKind(chaosMeshScheduleKind)
	sort.Slice(out, func(i, j int) bool {
		if out[i].injected != out[j].injected {
			return out[i].injected
		}
		// Direct chaos CRs ahead of recurring Schedules when tied.
		iSched := out[i].ref.Kind == chaosMeshScheduleKind.kind
		jSched := out[j].ref.Kind == chaosMeshScheduleKind.kind
		if iSched != jSched {
			return !iSched
		}
		if out[i].ref.Kind != out[j].ref.Kind {
			return out[i].ref.Kind < out[j].ref.Kind
		}
		if out[i].ref.Namespace != out[j].ref.Namespace {
			return out[i].ref.Namespace < out[j].ref.Namespace
		}
		return out[i].ref.Name < out[j].ref.Name
	})
	return out
}

func parseChaosExperiment(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured, now time.Time) (chaosExperiment, bool) {
	if u == nil || u.GetNamespace() == "" || u.GetName() == "" {
		return chaosExperiment{}, false
	}
	if kind == chaosMeshScheduleKind.kind {
		return parseChaosSchedule(gvr, u, now)
	}
	return parseDirectChaosExperiment(gvr, kind, u, now)
}

func isChaosPausedByAnnotation(u *unstructured.Unstructured) bool {
	return strings.EqualFold(strings.TrimSpace(u.GetAnnotations()[chaosMeshPauseAnnotation]), "true")
}

func isOneShotChaosAction(kind, action string) bool {
	return kind == "PodChaos" && (action == "pod-kill" || action == "container-kill")
}

func chaosConditionTransitionTime(u *unstructured.Unstructured, condType string) time.Time {
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, raw := range conds {
		c, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if t, _ := c["type"].(string); t != condType {
			continue
		}
		tsStr, _ := c["lastTransitionTime"].(string)
		if tsStr == "" {
			continue
		}
		if parsed, err := time.Parse(time.RFC3339Nano, tsStr); err == nil {
			return parsed
		}
	}
	return time.Time{}
}

func parseDirectChaosExperiment(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured, now time.Time) (chaosExperiment, bool) {
	specMap, _, _ := unstructured.NestedMap(u.Object, "spec")
	if specMap == nil {
		return chaosExperiment{}, false
	}
	// Remote-cluster experiments target pods in another cluster; never join
	// their status records or selectors against identically named local pods.
	if remoteCluster, _, _ := unstructured.NestedString(specMap, "remoteCluster"); strings.TrimSpace(remoteCluster) != "" {
		return chaosExperiment{}, false
	}
	rawAction, _, _ := unstructured.NestedString(specMap, "action")
	direction, _, _ := unstructured.NestedString(specMap, "direction")
	oneShot := isOneShotChaosAction(kind, rawAction)

	pausedCond, _ := conditions.Find(u, "Paused")
	allInjectedCond, _ := conditions.Find(u, "AllInjected")
	allRecoveredCond, _ := conditions.Find(u, "AllRecovered")
	selectedCond, _ := conditions.Find(u, "Selected")
	desiredPhase, _, _ := unstructured.NestedString(u.Object, "status", "experiment", "desiredPhase")
	injectedPods, recordPods, peerRecordPods, totalRecords, allRecordsInjected, latestInjectedAt := parseChaosRecords(kind, rawAction, direction, u)
	hasRecords := totalRecords > 0
	hasPeerRecords := len(peerRecordPods) > 0
	recentlyInjected := false

	// Chaos Mesh leaves completed one-shot PodChaos (pod-kill / container-kill)
	// in desiredPhase=Run with records permanently Injected. Keep completed
	// kills for a bounded recent window so the restarts they just caused are
	// still explained, then drop stale CRs.
	if oneShot {
		if u.GetDeletionTimestamp() != nil || isChaosPausedByAnnotation(u) || pausedCond.Status == "True" ||
			strings.EqualFold(desiredPhase, "Stop") || strings.EqualFold(desiredPhase, "Pause") {
			return chaosExperiment{}, false
		}
		completedOneShot := allInjectedCond.Status == "True" || (hasRecords && allRecordsInjected)
		if completedOneShot {
			ts := latestInjectedAt
			if ts.IsZero() {
				ts = chaosConditionTransitionTime(u, "AllInjected")
			}
			if ts.IsZero() {
				ts = u.GetCreationTimestamp().Time
			}
			if ts.IsZero() || now.Sub(ts) > chaosOneShotRecentWindow {
				return chaosExperiment{}, false
			}
			latestInjectedAt = ts
			recentlyInjected = true
		} else {
			if selectedCond.Status == "False" && len(injectedPods) == 0 {
				return chaosExperiment{}, false
			}
			if !strings.EqualFold(desiredPhase, "Run") && len(injectedPods) == 0 {
				return chaosExperiment{}, false
			}
		}
	} else {
		stopping := u.GetDeletionTimestamp() != nil ||
			isChaosPausedByAnnotation(u) ||
			pausedCond.Status == "True" ||
			strings.EqualFold(desiredPhase, "Stop") ||
			strings.EqualFold(desiredPhase, "Pause")
		if stopping {
			// A paused, stopped, or deleting fault is still affecting pods until
			// Chaos Mesh recovers every fault-bearing injected record.
			if len(injectedPods) == 0 {
				return chaosExperiment{}, false
			}
		} else {
			injected := allInjectedCond.Status == "True" || len(injectedPods) > 0
			if allRecoveredCond.Status == "True" && !injected {
				return chaosExperiment{}, false
			}
			if selectedCond.Status == "False" && !injected {
				return chaosExperiment{}, false
			}
			// If a timed experiment is past creationTimestamp + duration and has no
			// confirmed injection, treat it as expired even if reconciliation stalled.
			durationStr, _, _ := unstructured.NestedString(specMap, "duration")
			createdAt := u.GetCreationTimestamp().Time
			if durationStr != "" && !createdAt.IsZero() {
				if dur, err := time.ParseDuration(durationStr); err == nil && dur >= 0 && createdAt.Add(dur).Before(now) {
					if !injected {
						return chaosExperiment{}, false
					}
				}
			}
			// Require positive controller evidence so stale/unreconciled CRs stay quiet.
			if !strings.EqualFold(desiredPhase, "Run") && !injected {
				return chaosExperiment{}, false
			}
		}
	}

	selectors := parseChaosSpecSelectors(kind, specMap, u.GetNamespace())
	if len(selectors) == 0 && len(injectedPods) == 0 {
		return chaosExperiment{}, false
	}
	duration, _, _ := unstructured.NestedString(specMap, "duration")
	recovering := !oneShot && (u.GetDeletionTimestamp() != nil ||
		isChaosPausedByAnnotation(u) ||
		pausedCond.Status == "True" ||
		strings.EqualFold(desiredPhase, "Stop") ||
		strings.EqualFold(desiredPhase, "Pause"))
	ownerRef, ownerUID := chaosScheduleOwnerRef(u)

	return chaosExperiment{
		ref:              Ref{Group: chaosMeshGroup, Kind: kind, Namespace: u.GetNamespace(), Name: u.GetName()},
		uid:              u.GetUID(),
		gvr:              gvr,
		chaosKind:        kind,
		rawAction:        rawAction,
		action:           truncateChaosField(chaosActionSummary(kind, specMap), maxChaosFieldLen),
		duration:         truncateChaosField(duration, maxChaosFieldLen),
		selectors:        selectors,
		targetNamespaces: collectChaosTargetNamespaces(selectors, injectedPods, peerRecordPods),
		injected:         allInjectedCond.Status == "True" || len(injectedPods) > 0,
		recentlyInjected: recentlyInjected,
		latestInjectedAt: latestInjectedAt,
		hasRecords:       hasRecords,
		hasPeerRecords:   hasPeerRecords,
		recovering:       recovering,
		injectedPods:     injectedPods,
		recordPods:       recordPods,
		peerRecordPods:   peerRecordPods,
		scheduledBy:      ownerRef,
		scheduledByUID:   ownerUID,
	}, true
}

func parseChaosSchedule(gvr schema.GroupVersionResource, u *unstructured.Unstructured, now time.Time) (chaosExperiment, bool) {
	if u.GetDeletionTimestamp() != nil || isChaosPausedByAnnotation(u) {
		return chaosExperiment{}, false
	}
	specMap, _, _ := unstructured.NestedMap(u.Object, "spec")
	if specMap == nil {
		return chaosExperiment{}, false
	}
	scheduleExpr, _, _ := unstructured.NestedString(specMap, "schedule")
	chaosType, _, _ := unstructured.NestedString(specMap, "type")
	if scheduleExpr == "" || chaosType == "" {
		return chaosExperiment{}, false
	}
	kindSpec, ok := chaosMeshScheduleFieldByType[chaosType]
	if !ok {
		return chaosExperiment{}, false
	}
	embedded, _, _ := unstructured.NestedMap(specMap, kindSpec.scheduleField)
	if embedded == nil {
		return chaosExperiment{}, false
	}
	if remoteCluster, _, _ := unstructured.NestedString(embedded, "remoteCluster"); strings.TrimSpace(remoteCluster) != "" {
		return chaosExperiment{}, false
	}
	// Chaos Mesh keeps finished children in status.active under historyLimit, so
	// status.active alone does not prove recency. Gate on a recent status.time;
	// any still-running child already appears as its own direct experiment.
	lastTime, _, _ := unstructured.NestedString(u.Object, "status", "time")
	if lastTime == "" {
		return chaosExperiment{}, false
	}
	parsed, err := time.Parse(time.RFC3339, lastTime)
	if err != nil {
		parsed, err = time.Parse(time.RFC3339Nano, lastTime)
	}
	if err != nil || now.Sub(parsed) > chaosScheduleRecentWindow {
		return chaosExperiment{}, false
	}
	selectors := parseChaosSpecSelectors(kindSpec.kind, embedded, u.GetNamespace())
	if len(selectors) == 0 {
		return chaosExperiment{}, false
	}
	duration, _, _ := unstructured.NestedString(embedded, "duration")
	return chaosExperiment{
		ref:              Ref{Group: chaosMeshGroup, Kind: chaosMeshScheduleKind.kind, Namespace: u.GetNamespace(), Name: u.GetName()},
		uid:              u.GetUID(),
		gvr:              gvr,
		chaosKind:        kindSpec.kind,
		action:           truncateChaosField(chaosActionSummary(kindSpec.kind, embedded), maxChaosFieldLen),
		schedule:         truncateChaosField(scheduleExpr, maxChaosFieldLen),
		duration:         truncateChaosField(duration, maxChaosFieldLen),
		selectors:        selectors,
		targetNamespaces: collectChaosTargetNamespaces(selectors, nil, nil),
		injected:         false,
	}, true
}

func isChaosRecordInjected(phase string) bool {
	return phase == "Injected" || strings.HasPrefix(phase, "Injected/")
}

func networkChaosRecordInstallsFault(action, direction, selectorKey string) bool {
	isTarget := selectorKey == ".Target"
	if action == "partition" || strings.EqualFold(direction, "both") {
		return true
	}
	if strings.EqualFold(direction, "from") {
		return isTarget
	}
	// Default / direction="to": traffic control rules install on the source (".") pods.
	return !isTarget
}

func parseChaosRecords(kind, action, direction string, u *unstructured.Unstructured) (injectedPods map[string]bool, recordPods map[string]bool, peerRecordPods map[string]bool, total int, allInjected bool, latestInjectedAt time.Time) {
	records, _, _ := unstructured.NestedSlice(u.Object, "status", "experiment", "containerRecords")
	if len(records) == 0 {
		return nil, nil, nil, 0, false, time.Time{}
	}
	allInjected = true
	for _, raw := range records {
		rec, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		total++
		id, _ := rec["id"].(string)
		parts := strings.Split(id, "/")
		podKey := ""
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			podKey = parts[0] + "/" + parts[1]
		}
		selectorKey, _ := rec["selectorKey"].(string)
		installsFault := kind != "NetworkChaos" || networkChaosRecordInstallsFault(action, direction, selectorKey)
		phase, _ := rec["phase"].(string)
		injected := isChaosRecordInjected(phase)
		if !injected {
			allInjected = false
		}
		if podKey != "" {
			if !installsFault {
				if peerRecordPods == nil {
					peerRecordPods = map[string]bool{}
				}
				peerRecordPods[podKey] = true
			} else {
				if recordPods == nil {
					recordPods = map[string]bool{}
				}
				recordPods[podKey] = true
				if injected {
					if injectedPods == nil {
						injectedPods = map[string]bool{}
					}
					injectedPods[podKey] = true
				}
			}
		}
		if !injected {
			continue
		}
		if events, ok := rec["events"].([]any); ok {
			for _, rawEv := range events {
				ev, ok := rawEv.(map[string]any)
				if !ok {
					continue
				}
				op, _ := ev["operation"].(string)
				typ, _ := ev["type"].(string)
				if (op == "" || strings.EqualFold(op, "Apply")) && (typ == "" || strings.EqualFold(typ, "Succeeded")) {
					if tsStr, _ := ev["timestamp"].(string); tsStr != "" {
						if parsed, err := time.Parse(time.RFC3339Nano, tsStr); err == nil && parsed.After(latestInjectedAt) {
							latestInjectedAt = parsed
						}
					}
				}
			}
		}
	}
	if total == 0 {
		allInjected = false
	}
	return injectedPods, recordPods, peerRecordPods, total, allInjected, latestInjectedAt
}

func chaosScheduleOwnerRef(u *unstructured.Unstructured) (*Ref, types.UID) {
	for _, owner := range u.GetOwnerReferences() {
		if owner.Controller == nil || !*owner.Controller || owner.Kind != chaosMeshScheduleKind.kind || owner.Name == "" {
			continue
		}
		gv, err := schema.ParseGroupVersion(owner.APIVersion)
		if err != nil || gv.Group != chaosMeshGroup {
			continue
		}
		return &Ref{Group: chaosMeshGroup, Kind: chaosMeshScheduleKind.kind, Namespace: u.GetNamespace(), Name: owner.Name}, owner.UID
	}
	return nil, ""
}

func parseChaosSpecSelectors(kind string, spec map[string]any, defaultNamespace string) []chaosSelector {
	var selectors []chaosSelector
	if rawSel, ok := spec["selector"].(map[string]any); ok {
		if sel := parseChaosSelector(rawSel, defaultNamespace, false); sel.valid {
			selectors = append(selectors, sel)
		}
	}
	if kind == "NetworkChaos" {
		if rawTarget, ok := spec["target"].(map[string]any); ok {
			if rawTargetSel, ok := rawTarget["selector"].(map[string]any); ok {
				if sel := parseChaosSelector(rawTargetSel, defaultNamespace, true); sel.valid {
					selectors = append(selectors, sel)
				}
			}
		}
	}
	return selectors
}

func parseChaosSelector(raw map[string]any, defaultNamespace string, peer bool) chaosSelector {
	sel := chaosSelector{valid: true, peer: peer}

	if rawPods, ok := raw["pods"].(map[string]any); ok && len(rawPods) > 0 {
		sel.hasExplicitPods = true
		sel.pods = make(map[string][]string, len(rawPods))
		for ns, v := range rawPods {
			if ns == "" {
				continue
			}
			slice, ok := v.([]any)
			if !ok {
				continue
			}
			var names []string
			for _, item := range slice {
				if name, ok := item.(string); ok && name != "" {
					names = append(names, name)
				}
			}
			if len(names) > 0 {
				sort.Strings(names)
				sel.pods[ns] = names
			}
		}
		if len(sel.pods) == 0 {
			sel.valid = false
			return sel
		}
		// In Chaos Mesh, explicit selector.pods overrides all other selector fields.
		sel.summary = truncateChaosField(formatChaosSelectorSummary(sel), maxChaosSelectorSummaryLen)
		return sel
	}

	if nsList, ok, _ := unstructured.NestedStringSlice(raw, "namespaces"); ok {
		for _, ns := range nsList {
			if ns != "" && !slices.Contains(sel.namespaces, ns) {
				sel.namespaces = append(sel.namespaces, ns)
			}
		}
		sort.Strings(sel.namespaces)
	}

	// Chaos Mesh defaults omitted selector.namespaces to the experiment's own namespace.
	if len(sel.namespaces) == 0 && defaultNamespace != "" {
		sel.namespaces = []string{defaultNamespace}
	}

	matchLabels, _, _ := unstructured.NestedStringMap(raw, "labelSelectors")
	var matchExpressions []metav1.LabelSelectorRequirement
	if rawExprs, ok, _ := unstructured.NestedSlice(raw, "expressionSelectors"); ok {
		for _, item := range rawExprs {
			m, ok := item.(map[string]any)
			if !ok {
				sel.valid = false
				return sel
			}
			key, _ := m["key"].(string)
			op, _ := m["operator"].(string)
			vals, _, _ := unstructured.NestedStringSlice(m, "values")
			matchExpressions = append(matchExpressions, metav1.LabelSelectorRequirement{
				Key:      key,
				Operator: metav1.LabelSelectorOperator(op),
				Values:   vals,
			})
		}
	}
	if len(matchLabels) > 0 || len(matchExpressions) > 0 {
		compiled, err := metav1.LabelSelectorAsSelector(&metav1.LabelSelector{
			MatchLabels:      matchLabels,
			MatchExpressions: matchExpressions,
		})
		if err != nil {
			sel.valid = false
			return sel
		}
		sel.labelSelector = compiled
	}

	if ann, _, _ := unstructured.NestedStringMap(raw, "annotationSelectors"); len(ann) > 0 {
		sel.annotationSelectors = ann
	}
	if fields, _, _ := unstructured.NestedStringMap(raw, "fieldSelectors"); len(fields) > 0 {
		sel.fieldSelectors = fields
	}
	if phases, _, _ := unstructured.NestedStringSlice(raw, "podPhaseSelectors"); len(phases) > 0 {
		for _, phase := range phases {
			if phase != "" {
				sel.podPhaseSelectors = append(sel.podPhaseSelectors, phase)
			}
		}
	}
	if nodes, _, _ := unstructured.NestedStringSlice(raw, "nodes"); len(nodes) > 0 {
		for _, n := range nodes {
			if n != "" {
				sel.nodes = append(sel.nodes, n)
			}
		}
		sort.Strings(sel.nodes)
	}
	if nodeSelectors, _, _ := unstructured.NestedStringMap(raw, "nodeSelectors"); len(nodeSelectors) > 0 {
		sel.nodeSelector = labels.SelectorFromSet(labels.Set(nodeSelectors))
	}

	sel.summary = truncateChaosField(formatChaosSelectorSummary(sel), maxChaosSelectorSummaryLen)
	return sel
}

func truncateChaosField(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if maxLen <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen-1]) + "…"
}

func formatChaosSelectorSummary(sel chaosSelector) string {
	var parts []string
	if sel.hasExplicitPods {
		namespaces := make([]string, 0, len(sel.pods))
		totalPods := 0
		for ns, names := range sel.pods {
			namespaces = append(namespaces, ns)
			totalPods += len(names)
		}
		sort.Strings(namespaces)
		parts = append(parts, fmt.Sprintf("%d explicit pod(s) in %s", totalPods, strings.Join(namespaces, ", ")))
	} else if len(sel.namespaces) > 0 {
		parts = append(parts, "namespaces="+strings.Join(sel.namespaces, ","))
	}
	if sel.labelSelector != nil && !sel.labelSelector.Empty() {
		parts = append(parts, "labels="+sel.labelSelector.String())
	}
	if len(sel.nodes) > 0 {
		parts = append(parts, "nodes="+strings.Join(sel.nodes, ","))
	}
	if sel.nodeSelector != nil && !sel.nodeSelector.Empty() {
		parts = append(parts, "nodeSelectors="+sel.nodeSelector.String())
	}
	if len(sel.annotationSelectors) > 0 {
		keys := make([]string, 0, len(sel.annotationSelectors))
		for k := range sel.annotationSelectors {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts = append(parts, "annotations="+strings.Join(keys, ","))
	}
	return strings.Join(parts, ", ")
}

func collectChaosTargetNamespaces(selectors []chaosSelector, injectedPods, peerRecordPods map[string]bool) []string {
	seen := map[string]bool{}
	var out []string
	add := func(ns string) {
		if ns == "" || seen[ns] {
			return
		}
		seen[ns] = true
		out = append(out, ns)
	}
	for _, sel := range selectors {
		for _, ns := range sel.namespaces {
			add(ns)
		}
		for ns := range sel.pods {
			add(ns)
		}
	}
	for key := range injectedPods {
		if ns, _, ok := strings.Cut(key, "/"); ok {
			add(ns)
		}
	}
	for key := range peerRecordPods {
		if ns, _, ok := strings.Cut(key, "/"); ok {
			add(ns)
		}
	}
	sort.Strings(out)
	return out
}

func chaosActionSummary(kind string, spec map[string]any) string {
	switch kind {
	case "PodChaos", "NetworkChaos", "DNSChaos", "IOChaos":
		action, _, _ := unstructured.NestedString(spec, "action")
		return action
	case "StressChaos":
		var stressors []string
		if cpu, ok, _ := unstructured.NestedMap(spec, "stressors", "cpu"); ok && len(cpu) > 0 {
			stressors = append(stressors, "cpu")
		}
		if mem, ok, _ := unstructured.NestedMap(spec, "stressors", "memory"); ok && len(mem) > 0 {
			stressors = append(stressors, "memory")
		}
		if len(stressors) > 0 {
			return strings.Join(stressors, "+") + " stress"
		}
		if extra, _, _ := unstructured.NestedString(spec, "stressngStressors"); extra != "" {
			return "stress-ng"
		}
		return "stress"
	case "HTTPChaos":
		// Name fault modes only — never copy replace/patch headers or bodies.
		var modes []string
		if abort, _, _ := unstructured.NestedBool(spec, "abort"); abort {
			modes = append(modes, "abort")
		}
		if delay, _, _ := unstructured.NestedString(spec, "delay"); delay != "" {
			modes = append(modes, "delay")
		}
		if rep, ok, _ := unstructured.NestedMap(spec, "replace"); ok && len(rep) > 0 {
			modes = append(modes, "replace")
		}
		if patch, ok, _ := unstructured.NestedMap(spec, "patch"); ok && len(patch) > 0 {
			modes = append(modes, "patch")
		}
		if len(modes) > 0 {
			return strings.Join(modes, "+")
		}
		return "http fault"
	case "TimeChaos":
		if offset, _, _ := unstructured.NestedString(spec, "timeOffset"); offset != "" {
			return "time offset " + offset
		}
		return "time offset"
	default:
		return ""
	}
}

func (e chaosExperiment) matchesNamespace(ns string) bool {
	return slices.Contains(e.targetNamespaces, ns)
}

func (e chaosExperiment) injectedInNamespaces(namespaces []string) bool {
	if !e.injected {
		return false
	}
	if !e.hasRecords || len(namespaces) == 0 {
		return true
	}
	for key := range e.injectedPods {
		if ns, _, ok := strings.Cut(key, "/"); ok && slices.Contains(namespaces, ns) {
			return true
		}
	}
	return false
}

func podControllerPrefix(pod *corev1.Pod) string {
	for _, owner := range pod.OwnerReferences {
		if owner.Controller != nil && *owner.Controller && owner.Name != "" {
			return owner.Name + "-"
		}
	}
	return ""
}

func (e chaosExperiment) killedSiblingOf(pod *corev1.Pod) bool {
	if e.latestInjectedAt.IsZero() || pod.CreationTimestamp.IsZero() || !pod.CreationTimestamp.Time.After(e.latestInjectedAt) {
		return false
	}
	prefix := podControllerPrefix(pod)
	if prefix == "" {
		return false
	}
	nsPrefix := pod.Namespace + "/" + prefix
	for recKey := range e.injectedPods {
		suffix, ok := strings.CutPrefix(recKey, nsPrefix)
		// Single suffix segment (no further '-') prevents e.g. StatefulSet "worker"
		// from matching a killed pod belonging to "worker-canary".
		if ok && suffix != "" && !strings.Contains(suffix, "-") {
			return true
		}
	}
	return false
}

func (e chaosExperiment) matchesPod(pod *corev1.Pod, nodeLabels func(string) (map[string]string, bool)) (matched bool, confirmedInjected bool, peerOnly bool) {
	if pod == nil || pod.Namespace == "" || pod.Name == "" {
		return false, false, false
	}
	key := pod.Namespace + "/" + pod.Name
	if e.injectedPods[key] {
		// A StatefulSet pod killed by pod-kill is recreated with the same name;
		// if the live pod was created after the kill, match it as a recent
		// replacement rather than claiming this pod instance itself was killed.
		if e.recentlyInjected && e.chaosKind == "PodChaos" && e.rawAction == "pod-kill" &&
			!e.latestInjectedAt.IsZero() && pod.CreationTimestamp.Time.After(e.latestInjectedAt) {
			return true, false, false
		}
		return true, true, false
	}
	// Once Chaos Mesh populates containerRecords, those records reflect the exact
	// pods chosen by spec.mode and namespace filtering. Avoid blaming unselected
	// sibling pods via primary selectors; for pod-kill, match a replacement pod
	// only when its controller prefix matches a recorded killed pod (without
	// falsely claiming the replacement pod itself was killed).
	if e.hasRecords {
		if e.chaosKind == "PodChaos" && e.rawAction == "pod-kill" {
			if e.killedSiblingOf(pod) {
				return true, false, false
			}
			return false, false, false
		}
		if e.recordPods[key] && !e.recovering && !e.recentlyInjected {
			return true, false, false
		}
		if e.hasPeerRecords {
			if e.peerRecordPods[key] {
				return true, false, true
			}
			return false, false, false
		}
		for _, sel := range e.selectors {
			if sel.peer && sel.matchesPod(pod, nodeLabels) {
				return true, false, true
			}
		}
		return false, false, false
	}
	matchedPrimary := false
	matchedPeer := false
	for _, sel := range e.selectors {
		if sel.matchesPod(pod, nodeLabels) {
			if sel.peer {
				matchedPeer = true
			} else {
				matchedPrimary = true
			}
		}
	}
	if matchedPrimary {
		return true, false, false
	}
	if matchedPeer {
		return true, false, true
	}
	return false, false, false
}

func (e chaosExperiment) matchesTemplate(namespace string, podLabels, podAnnotations map[string]string) (matched bool, peerOnly bool) {
	if namespace == "" || e.hasRecords {
		return false, false
	}
	matchedPrimary := false
	matchedPeer := false
	for _, sel := range e.selectors {
		if sel.matchesTemplate(namespace, podLabels, podAnnotations) {
			if sel.peer {
				matchedPeer = true
			} else {
				matchedPrimary = true
			}
		}
	}
	if matchedPrimary {
		return true, false
	}
	if matchedPeer {
		return true, true
	}
	return false, false
}

func (s chaosSelector) matchesPod(pod *corev1.Pod, nodeLabels func(string) (map[string]string, bool)) bool {
	if !s.valid || pod == nil {
		return false
	}
	// In Chaos Mesh, explicit selector.pods overrides all other selector fields.
	if s.hasExplicitPods {
		return slices.Contains(s.pods[pod.Namespace], pod.Name)
	}
	if !slices.Contains(s.namespaces, pod.Namespace) {
		return false
	}
	if s.labelSelector != nil && !s.labelSelector.Matches(labels.Set(pod.Labels)) {
		return false
	}
	for k, v := range s.annotationSelectors {
		if pod.Annotations[k] != v {
			return false
		}
	}
	for k, v := range s.fieldSelectors {
		switch k {
		case "metadata.name":
			if pod.Name != v {
				return false
			}
		case "metadata.namespace":
			if pod.Namespace != v {
				return false
			}
		case "spec.nodeName":
			if pod.Spec.NodeName != v {
				return false
			}
		case "spec.schedulerName":
			if pod.Spec.SchedulerName != v {
				return false
			}
		case "spec.serviceAccountName":
			if pod.Spec.ServiceAccountName != v {
				return false
			}
		case "spec.restartPolicy":
			if string(pod.Spec.RestartPolicy) != v {
				return false
			}
		case "status.phase":
			if string(pod.Status.Phase) != v {
				return false
			}
		case "status.podIP":
			if pod.Status.PodIP != v {
				return false
			}
		case "status.hostIP":
			if pod.Status.HostIP != v {
				return false
			}
		case "status.nominatedNodeName":
			if pod.Status.NominatedNodeName != v {
				return false
			}
		default:
			return false
		}
	}
	if len(s.podPhaseSelectors) > 0 {
		if !slices.Contains(s.podPhaseSelectors, string(pod.Status.Phase)) {
			return false
		}
	}
	if len(s.nodes) > 0 {
		if pod.Spec.NodeName == "" || !slices.Contains(s.nodes, pod.Spec.NodeName) {
			return false
		}
	}
	if s.nodeSelector != nil {
		if pod.Spec.NodeName == "" || nodeLabels == nil {
			return false
		}
		lbls, ok := nodeLabels(pod.Spec.NodeName)
		if !ok || !s.nodeSelector.Matches(labels.Set(lbls)) {
			return false
		}
	}
	return true
}

func (s chaosSelector) matchesTemplate(namespace string, podLabels, podAnnotations map[string]string) bool {
	if !s.valid || s.hasExplicitPods || len(s.nodes) > 0 || s.nodeSelector != nil || len(s.fieldSelectors) > 0 || len(s.podPhaseSelectors) > 0 {
		return false
	}
	if !slices.Contains(s.namespaces, namespace) {
		return false
	}
	if s.labelSelector != nil && !s.labelSelector.Matches(labels.Set(podLabels)) {
		return false
	}
	for k, v := range s.annotationSelectors {
		if podAnnotations[k] != v {
			return false
		}
	}
	return true
}

func (e chaosExperiment) summary(injected bool, canReadSchedule bool) issuesapi.ChaosExperimentSummary {
	out := issuesapi.ChaosExperimentSummary{
		Ref:        e.ref,
		Action:     e.action,
		Schedule:   e.schedule,
		Namespaces: slices.Clone(e.targetNamespaces),
		Duration:   e.duration,
		Injected:   injected,
	}
	if e.ref.Kind == chaosMeshScheduleKind.kind {
		out.ChaosKind = e.chaosKind
	}
	if len(e.selectors) > 0 {
		parts := make([]string, 0, len(e.selectors))
		for _, sel := range e.selectors {
			if sel.summary != "" {
				parts = append(parts, sel.summary)
			}
		}
		out.Selector = strings.Join(parts, " | ")
	}
	if e.scheduledBy != nil && canReadSchedule {
		ref := *e.scheduledBy
		out.ScheduledBy = &ref
	}
	return out
}

func chaosPlausibleForIssue(chaosKind string, category issuesapi.Category) bool {
	switch category {
	case issuesapi.CategoryCrashLoop,
		issuesapi.CategoryHighRestart,
		issuesapi.CategoryLivenessProbeFail,
		issuesapi.CategoryReadinessFailed,
		issuesapi.CategoryWorkloadDegraded,
		issuesapi.CategoryServiceNoEndpoints,
		issuesapi.CategoryServiceMixedBackends,
		issuesapi.CategoryJobFailed,
		issuesapi.CategoryCronJobFailed,
		issuesapi.CategoryRolloutStalled:
		return true
	case issuesapi.CategoryOOMKilled:
		return chaosKind == "StressChaos"
	case issuesapi.CategoryPodEvicted:
		return chaosKind == "PodChaos" || chaosKind == "StressChaos"
	case issuesapi.CategoryContainerWaiting:
		return chaosKind == "PodChaos"
	case issuesapi.CategoryInitContainerFailed:
		return chaosKind == "PodChaos" || chaosKind == "NetworkChaos" || chaosKind == "DNSChaos" || chaosKind == "IOChaos" || chaosKind == "TimeChaos"
	case issuesapi.CategoryDNSFailure:
		return chaosKind == "DNSChaos" || chaosKind == "NetworkChaos"
	default:
		return false
	}
}

func isChaosContextCandidateIssue(i Issue) bool {
	if i.Namespace == "" {
		return false
	}
	if i.DiagnosticContext != nil {
		if len(i.DiagnosticContext.Facts) >= maxDiagnosticFacts {
			return false
		}
		if slices.ContainsFunc(i.DiagnosticContext.Facts, func(f issuesapi.DiagnosticFact) bool {
			return f.Type == factActiveChaosExperiment
		}) {
			return false
		}
	}
	switch i.Category {
	case issuesapi.CategoryCrashLoop,
		issuesapi.CategoryHighRestart,
		issuesapi.CategoryLivenessProbeFail,
		issuesapi.CategoryReadinessFailed,
		issuesapi.CategoryWorkloadDegraded,
		issuesapi.CategoryServiceNoEndpoints,
		issuesapi.CategoryServiceMixedBackends,
		issuesapi.CategoryJobFailed,
		issuesapi.CategoryCronJobFailed,
		issuesapi.CategoryRolloutStalled,
		issuesapi.CategoryOOMKilled,
		issuesapi.CategoryPodEvicted,
		issuesapi.CategoryContainerWaiting,
		issuesapi.CategoryInitContainerFailed,
		issuesapi.CategoryDNSFailure:
		return true
	default:
		return false
	}
}

type matchedChaosExperiment struct {
	exp               chaosExperiment
	confirmedInjected bool
	injectedPodName   string
	peerOnly          bool
	summaryInjected   bool
	canReadSchedule   bool
}

func dedupeMatchedChaosExperiments(matched []matchedChaosExperiment) []matchedChaosExperiment {
	if len(matched) <= 1 {
		return matched
	}
	type scheduleOwner struct {
		ns   string
		name string
		uid  types.UID
	}
	var activeOwners []scheduleOwner
	for _, m := range matched {
		if m.exp.scheduledBy != nil && m.canReadSchedule {
			activeOwners = append(activeOwners, scheduleOwner{
				ns:   m.exp.scheduledBy.Namespace,
				name: m.exp.scheduledBy.Name,
				uid:  m.exp.scheduledByUID,
			})
		}
	}
	if len(activeOwners) == 0 {
		return matched
	}
	out := make([]matchedChaosExperiment, 0, len(matched))
	for _, m := range matched {
		if m.exp.ref.Kind == chaosMeshScheduleKind.kind {
			covered := false
			for _, owner := range activeOwners {
				if owner.ns != m.exp.ref.Namespace || owner.name != m.exp.ref.Name {
					continue
				}
				// Prefer UID equality so an older child cannot suppress a recreated same-name Schedule.
				if owner.uid != "" && m.exp.uid != "" {
					if owner.uid == m.exp.uid {
						covered = true
						break
					}
					continue
				}
				covered = true
				break
			}
			if covered {
				continue
			}
		}
		out = append(out, m)
	}
	return out
}

func enrichChaosMeshContext(shaped, flat []Issue, p Provider, access chaosAccess, grouped bool) []Issue {
	if len(shaped) == 0 {
		return shaped
	}
	provider, ok := p.(chaosExperimentProvider)
	if !ok {
		return shaped
	}
	allExperiments := provider.activeChaosExperiments()
	if len(allExperiments) == 0 {
		return shaped
	}

	canReadCache := map[string]bool{}
	canReadChaos := func(resource, namespace, name, kind string) bool {
		if access.related == nil {
			key := resource + "\x00" + namespace
			if allowed, seen := canReadCache[key]; seen {
				return allowed
			}
			allowed := access.canReadChaos(resource, namespace, name, kind)
			canReadCache[key] = allowed
			return allowed
		}
		return access.canReadChaos(resource, namespace, name, kind)
	}

	var readable []chaosExperiment
	for _, exp := range allExperiments {
		if canReadChaos(exp.gvr.Resource, exp.ref.Namespace, exp.ref.Name, exp.ref.Kind) {
			readable = append(readable, exp)
		}
	}
	if len(readable) == 0 {
		return shaped
	}

	var flatByID map[string][]Issue
	if grouped && len(flat) > 0 {
		flatByID = make(map[string][]Issue, len(shaped))
		for _, f := range flat {
			flatByID[f.ID] = append(flatByID[f.ID], f)
		}
	}

	var out []Issue
	for idx := range shaped {
		issue := shaped[idx]
		if !isChaosContextCandidateIssue(issue) {
			continue
		}
		var relevant []chaosExperiment
		for _, exp := range readable {
			if exp.matchesNamespace(issue.Namespace) && chaosPlausibleForIssue(exp.chaosKind, issue.Category) {
				relevant = append(relevant, exp)
			}
		}
		if len(relevant) == 0 {
			continue
		}
		members := flatByID[issue.ID]
		pods, tmplLabels, tmplAnnotations, hasTemplate := provider.chaosIssueTargets(issue, members, access)
		if len(pods) == 0 && !hasTemplate {
			continue
		}

		nodeLabels := func(nodeName string) (map[string]string, bool) {
			return provider.chaosNodeLabels(nodeName, access.canReadNode())
		}
		var matched []matchedChaosExperiment
		for _, exp := range relevant {
			hit := false
			confirmed := false
			injectedPod := ""
			peerOnly := true
			for _, pod := range pods {
				m, inj, peer := exp.matchesPod(pod, nodeLabels)
				if m {
					hit = true
					if !peer {
						peerOnly = false
					}
					if inj && !confirmed {
						confirmed = true
						injectedPod = pod.Name
					}
				}
			}
			if !hit && len(pods) == 0 && hasTemplate {
				if m, peer := exp.matchesTemplate(issue.Namespace, tmplLabels, tmplAnnotations); m {
					hit = true
					peerOnly = peer
				}
			}
			if !hit {
				continue
			}
			canReadSched := exp.scheduledBy != nil && canReadChaos(chaosMeshScheduleKind.resource, exp.scheduledBy.Namespace, exp.scheduledBy.Name, chaosMeshScheduleKind.kind)
			matched = append(matched, matchedChaosExperiment{
				exp:               exp,
				confirmedInjected: confirmed,
				injectedPodName:   injectedPod,
				peerOnly:          peerOnly,
				canReadSchedule:   canReadSched,
			})
		}
		matched = dedupeMatchedChaosExperiments(matched)
		if len(matched) == 0 {
			continue
		}

		fact := buildChaosDiagnosticFact(issue, matched)
		if out == nil {
			out = append([]Issue(nil), shaped...)
		}
		ctx := issuesapi.DiagnosticContext{Role: issuesapi.DiagnosticRoleContext}
		if issue.DiagnosticContext != nil {
			ctx = *issue.DiagnosticContext
			ctx.Facts = slices.Clone(ctx.Facts)
		}
		ctx.Facts = append(ctx.Facts, fact)
		out[idx].DiagnosticContext = &ctx
	}
	if out == nil {
		return shaped
	}
	return out
}

func buildChaosDiagnosticFact(issue Issue, matched []matchedChaosExperiment) issuesapi.DiagnosticFact {
	shown := matched
	if len(shown) > maxChaosIssueExperiments {
		shown = shown[:maxChaosIssueExperiments]
	}
	descriptions := make([]string, 0, len(shown))
	var refs []Ref
	anyConfirmed := false
	allSchedules := true
	for _, m := range shown {
		descriptions = append(descriptions, describeMatchedChaos(m))
		refs = append(refs, m.exp.ref)
		if m.exp.scheduledBy != nil && m.canReadSchedule {
			refs = append(refs, *m.exp.scheduledBy)
		}
		if m.confirmedInjected || (!m.exp.hasRecords && m.exp.injected && !m.peerOnly) {
			anyConfirmed = true
		}
		if m.exp.ref.Kind != chaosMeshScheduleKind.kind {
			allSchedules = false
		}
	}
	var msg strings.Builder
	confidence := issuesapi.ConfidenceLow
	if anyConfirmed {
		confidence = issuesapi.ConfidenceMedium
	}
	if len(shown) == 1 {
		m := shown[0]
		switch {
		case m.exp.ref.Kind == chaosMeshScheduleKind.kind:
			fmt.Fprintf(&msg, "Recurring Chaos Mesh %s selects %s %s/%s.", descriptions[0], issue.Kind, issue.Namespace, issue.Name)
		case m.exp.recentlyInjected:
			fmt.Fprintf(&msg, "Recently injected Chaos Mesh %s targeted %s %s/%s.", descriptions[0], issue.Kind, issue.Namespace, issue.Name)
		case m.confirmedInjected || (!m.exp.hasRecords && m.exp.injected && !m.peerOnly):
			fmt.Fprintf(&msg, "Active Chaos Mesh %s targets %s %s/%s.", descriptions[0], issue.Kind, issue.Namespace, issue.Name)
		default:
			fmt.Fprintf(&msg, "Active Chaos Mesh %s selects %s %s/%s (injection not confirmed in controller records).", descriptions[0], issue.Kind, issue.Namespace, issue.Name)
		}
	} else if allSchedules {
		fmt.Fprintf(&msg, "Recurring Chaos Mesh schedules select %s %s/%s: %s.", issue.Kind, issue.Namespace, issue.Name, strings.Join(descriptions, "; "))
	} else {
		fmt.Fprintf(&msg, "Active Chaos Mesh experiments match %s %s/%s: %s.", issue.Kind, issue.Namespace, issue.Name, strings.Join(descriptions, "; "))
	}
	if len(matched) > len(shown) {
		fmt.Fprintf(&msg, " %d more matching chaos experiment(s) are not listed.", len(matched)-len(shown))
	}
	msg.WriteString(" Verify whether fault injection explains these symptoms before remediating the workload.")
	return issuesapi.DiagnosticFact{
		Type:       factActiveChaosExperiment,
		Message:    msg.String(),
		Confidence: confidence,
		Refs:       limitRefs(dedupeRefs(refs), maxDiagnosticRefs),
	}
}

func describeMatchedChaos(m matchedChaosExperiment) string {
	exp := m.exp
	var details []string
	if exp.ref.Kind == chaosMeshScheduleKind.kind {
		if exp.schedule != "" {
			details = append(details, exp.schedule)
		}
		if exp.action != "" {
			details = append(details, exp.chaosKind+" "+exp.action)
		} else if exp.chaosKind != "" {
			details = append(details, exp.chaosKind)
		}
	} else {
		if exp.action != "" {
			details = append(details, exp.action)
		}
		if exp.recovering {
			details = append(details, "recovering")
		}
		if m.confirmedInjected && m.injectedPodName != "" {
			if exp.recentlyInjected {
				details = append(details, "recently injected into "+m.injectedPodName)
			} else {
				details = append(details, "injected into "+m.injectedPodName)
			}
		} else if m.peerOnly {
			details = append(details, "peer target")
		} else if exp.recentlyInjected {
			details = append(details, "recently injected")
		} else if exp.injected && !exp.hasRecords {
			details = append(details, "injected")
		}
		if exp.scheduledBy != nil && m.canReadSchedule {
			details = append(details, fmt.Sprintf("scheduled by Schedule %s/%s", exp.scheduledBy.Namespace, exp.scheduledBy.Name))
		}
	}
	if len(details) == 0 {
		return fmt.Sprintf("%s %s/%s", exp.ref.Kind, exp.ref.Namespace, exp.ref.Name)
	}
	return fmt.Sprintf("%s %s/%s (%s)", exp.ref.Kind, exp.ref.Namespace, exp.ref.Name, strings.Join(details, ", "))
}

func (p *CacheProvider) chaosIssueTargets(issue Issue, members []Issue, access chaosAccess) ([]*corev1.Pod, map[string]string, map[string]string, bool) {
	if p == nil || p.cache == nil {
		return nil, nil, nil, false
	}
	var pods []*corev1.Pod
	seenPod := map[string]bool{}
	addPod := func(ns, name string) {
		if ns == "" || name == "" || len(pods) >= maxChaosIssueWitnessPods {
			return
		}
		key := ns + "/" + name
		if seenPod[key] {
			return
		}
		seenPod[key] = true
		if p.cache.Pods() == nil || !access.canReadRelated(Ref{Kind: "Pod", Namespace: ns, Name: name}) {
			return
		}
		pod, err := p.cache.Pods().Pods(ns).Get(name)
		if err == nil && pod != nil {
			pods = append(pods, pod)
		}
	}

	if issue.Kind == "Pod" && issue.Group == "" {
		addPod(issue.Namespace, issue.Name)
	}
	for _, m := range members {
		if m.Kind == "Pod" && m.Group == "" {
			addPod(m.Namespace, m.Name)
		}
	}
	for _, m := range issue.Members {
		if m.Kind == "Pod" && m.Group == "" {
			addPod(m.Namespace, m.Name)
		}
	}
	if issue.Kind == "Service" && issue.Group == "" {
		for _, podRef := range p.SelectedPodsForService(issue.Namespace, issue.Name) {
			addPod(podRef.Namespace, podRef.Name)
		}
	}
	if len(pods) == 0 {
		for _, pod := range p.ownedPodsForChaosWorkload(issue.Group, issue.Kind, issue.Namespace, issue.Name, access) {
			if len(pods) >= maxChaosIssueWitnessPods {
				break
			}
			key := pod.Namespace + "/" + pod.Name
			if seenPod[key] {
				continue
			}
			seenPod[key] = true
			pods = append(pods, pod)
		}
	}
	if len(pods) > 0 {
		return pods, nil, nil, false
	}
	tmplLabels, tmplAnnotations, ok := p.workloadTemplateLabelsAndAnnotations(issue.Group, issue.Kind, issue.Namespace, issue.Name, access)
	return nil, tmplLabels, tmplAnnotations, ok
}

func (p *CacheProvider) chaosNodeLabels(nodeName string, canReadNode bool) (map[string]string, bool) {
	if p == nil || p.cache == nil || p.cache.Nodes() == nil || nodeName == "" || !canReadNode {
		return nil, false
	}
	node, err := p.cache.Nodes().Get(nodeName)
	if err != nil || node == nil {
		return nil, false
	}
	return node.Labels, true
}

func (p *CacheProvider) ownedPodsForChaosWorkload(group, kind, namespace, name string, access chaosAccess) []*corev1.Pod {
	if p == nil || p.cache == nil || p.cache.Pods() == nil || namespace == "" || name == "" {
		return nil
	}
	if !access.canReadRelated(Ref{Kind: "Pod", Namespace: namespace}) {
		return nil
	}
	owners := map[types.UID]bool{}
	switch {
	case kind == "Deployment" && (group == "apps" || group == "") && p.cache.Deployments() != nil && p.cache.ReplicaSets() != nil:
		if !access.canReadRelated(Ref{Group: "apps", Kind: "Deployment", Namespace: namespace, Name: name}) ||
			!access.canReadRelated(Ref{Group: "apps", Kind: "ReplicaSet", Namespace: namespace}) {
			return nil
		}
		dep, err := p.cache.Deployments().Deployments(namespace).Get(name)
		if err != nil || dep == nil {
			return nil
		}
		rss, err := p.cache.ReplicaSets().ReplicaSets(namespace).List(labels.Everything())
		if err != nil {
			return nil
		}
		for _, rs := range rss {
			for _, ref := range rs.OwnerReferences {
				if ref.Controller != nil && *ref.Controller && ref.UID == dep.UID {
					owners[rs.UID] = true
				}
			}
		}
	case kind == "StatefulSet" && (group == "apps" || group == "") && p.cache.StatefulSets() != nil:
		if !access.canReadRelated(Ref{Group: "apps", Kind: "StatefulSet", Namespace: namespace, Name: name}) {
			return nil
		}
		if s, err := p.cache.StatefulSets().StatefulSets(namespace).Get(name); err == nil && s != nil {
			owners[s.UID] = true
		}
	case kind == "DaemonSet" && (group == "apps" || group == "") && p.cache.DaemonSets() != nil:
		if !access.canReadRelated(Ref{Group: "apps", Kind: "DaemonSet", Namespace: namespace, Name: name}) {
			return nil
		}
		if d, err := p.cache.DaemonSets().DaemonSets(namespace).Get(name); err == nil && d != nil {
			owners[d.UID] = true
		}
	case kind == "ReplicaSet" && (group == "apps" || group == "") && p.cache.ReplicaSets() != nil:
		if !access.canReadRelated(Ref{Group: "apps", Kind: "ReplicaSet", Namespace: namespace, Name: name}) {
			return nil
		}
		if r, err := p.cache.ReplicaSets().ReplicaSets(namespace).Get(name); err == nil && r != nil {
			owners[r.UID] = true
		}
	case kind == "Job" && (group == "batch" || group == "") && p.cache.Jobs() != nil:
		if !access.canReadRelated(Ref{Group: "batch", Kind: "Job", Namespace: namespace, Name: name}) {
			return nil
		}
		if j, err := p.cache.Jobs().Jobs(namespace).Get(name); err == nil && j != nil {
			owners[j.UID] = true
		}
	default:
		return nil
	}
	if len(owners) == 0 {
		return nil
	}
	allPods, err := p.cache.Pods().Pods(namespace).List(labels.Everything())
	if err != nil {
		return nil
	}
	var out []*corev1.Pod
	for _, pod := range allPods {
		if pod == nil {
			continue
		}
		for _, ref := range pod.OwnerReferences {
			if ref.Controller != nil && *ref.Controller && owners[ref.UID] {
				if access.canReadRelated(Ref{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name}) {
					out = append(out, pod)
				}
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (p *CacheProvider) workloadTemplateLabelsAndAnnotations(group, kind, namespace, name string, access chaosAccess) (map[string]string, map[string]string, bool) {
	if p == nil || p.cache == nil || namespace == "" || name == "" {
		return nil, nil, false
	}
	ref := Ref{Group: group, Kind: kind, Namespace: namespace, Name: name}
	if !access.canReadRelated(ref) {
		return nil, nil, false
	}
	switch {
	case kind == "Deployment" && (group == "apps" || group == "") && p.cache.Deployments() != nil:
		if d, err := p.cache.Deployments().Deployments(namespace).Get(name); err == nil && d != nil {
			return d.Spec.Template.Labels, d.Spec.Template.Annotations, true
		}
	case kind == "StatefulSet" && (group == "apps" || group == "") && p.cache.StatefulSets() != nil:
		if s, err := p.cache.StatefulSets().StatefulSets(namespace).Get(name); err == nil && s != nil {
			return s.Spec.Template.Labels, s.Spec.Template.Annotations, true
		}
	case kind == "DaemonSet" && (group == "apps" || group == "") && p.cache.DaemonSets() != nil:
		if d, err := p.cache.DaemonSets().DaemonSets(namespace).Get(name); err == nil && d != nil {
			return d.Spec.Template.Labels, d.Spec.Template.Annotations, true
		}
	case kind == "ReplicaSet" && (group == "apps" || group == "") && p.cache.ReplicaSets() != nil:
		if r, err := p.cache.ReplicaSets().ReplicaSets(namespace).Get(name); err == nil && r != nil {
			return r.Spec.Template.Labels, r.Spec.Template.Annotations, true
		}
	case kind == "Job" && (group == "batch" || group == "") && p.cache.Jobs() != nil:
		if j, err := p.cache.Jobs().Jobs(namespace).Get(name); err == nil && j != nil {
			return j.Spec.Template.Labels, j.Spec.Template.Annotations, true
		}
	case kind == "CronJob" && (group == "batch" || group == "") && p.cache.CronJobs() != nil:
		if cj, err := p.cache.CronJobs().CronJobs(namespace).Get(name); err == nil && cj != nil {
			return cj.Spec.JobTemplate.Spec.Template.Labels, cj.Spec.JobTemplate.Spec.Template.Annotations, true
		}
	case kind == "Service" && group == "" && p.cache.Services() != nil:
		if svc, err := p.cache.Services().Services(namespace).Get(name); err == nil && svc != nil && len(svc.Spec.Selector) > 0 {
			return svc.Spec.Selector, nil, true
		}
	}
	return nil, nil, false
}

func (p *CacheProvider) clusterChaosContext(namespaces []string, returnedIssues []Issue, canReadInNamespace func(group, resource, namespace string) bool) *issuesapi.ClusterChaosContext {
	all := p.activeChaosExperiments()
	if len(all) == 0 {
		return nil
	}
	referencedByIssues := map[Ref]bool{}
	for _, iss := range returnedIssues {
		if iss.DiagnosticContext == nil {
			continue
		}
		for _, fact := range iss.DiagnosticContext.Facts {
			if fact.Type != factActiveChaosExperiment {
				continue
			}
			for _, r := range fact.Refs {
				referencedByIssues[r] = true
			}
		}
	}
	accessCache := map[string]bool{}
	canRead := func(resource, ns string) bool {
		if canReadInNamespace == nil {
			return true
		}
		key := resource + "\x00" + ns
		if allowed, seen := accessCache[key]; seen {
			return allowed
		}
		allowed := canReadInNamespace(chaosMeshGroup, resource, ns)
		accessCache[key] = allowed
		return allowed
	}

	var matched []matchedChaosExperiment
	for _, exp := range all {
		if len(namespaces) > 0 && !slices.ContainsFunc(namespaces, exp.matchesNamespace) {
			continue
		}
		if !canRead(exp.gvr.Resource, exp.ref.Namespace) {
			continue
		}
		summaryInjected := exp.injectedInNamespaces(namespaces)
		// Surface experiments actively/recently injected in scope, plus any
		// uninjected experiment or recurring Schedule already implicated by a
		// returned issue. Idle schedules with no matching issues stay quiet.
		if !summaryInjected && !referencedByIssues[exp.ref] {
			continue
		}
		canReadSched := exp.scheduledBy != nil && canRead(chaosMeshScheduleKind.resource, exp.scheduledBy.Namespace)
		matched = append(matched, matchedChaosExperiment{
			exp:             exp,
			summaryInjected: summaryInjected,
			canReadSchedule: canReadSched,
		})
	}
	matched = dedupeMatchedChaosExperiments(matched)
	return buildClusterChaosContext(matched, "Active Chaos Mesh experiments target workloads in this scope. Verify whether fault injection explains restarts, OOMKills, DNS errors, or latency before remediating application workloads.")
}

// ActiveChaosForWorkload returns active, caller-readable Chaos Mesh experiments
// targeting a specific workload's pods (or pod template when hasTemplate is true
// and no pods exist).
func (p *CacheProvider) ActiveChaosForWorkload(namespace string, pods []*corev1.Pod, templateLabels, templateAnnotations map[string]string, hasTemplate bool, canReadInNamespace func(group, resource, namespace string) bool, canReadClusterScoped func(kind, group string) bool) *issuesapi.ClusterChaosContext {
	if p == nil || namespace == "" {
		return nil
	}
	if len(pods) == 0 && !hasTemplate {
		return nil
	}
	all := p.activeChaosExperiments()
	if len(all) == 0 {
		return nil
	}
	canReadNode := canReadClusterScoped == nil || canReadClusterScoped("Node", "")
	nodeLabels := func(nodeName string) (map[string]string, bool) {
		return p.chaosNodeLabels(nodeName, canReadNode)
	}
	accessCache := map[string]bool{}
	canRead := func(resource, ns string) bool {
		if canReadInNamespace == nil {
			return true
		}
		key := resource + "\x00" + ns
		if allowed, seen := accessCache[key]; seen {
			return allowed
		}
		allowed := canReadInNamespace(chaosMeshGroup, resource, ns)
		accessCache[key] = allowed
		return allowed
	}

	var matched []matchedChaosExperiment
	for _, exp := range all {
		if !exp.matchesNamespace(namespace) {
			continue
		}
		if !canRead(exp.gvr.Resource, exp.ref.Namespace) {
			continue
		}
		hit := false
		confirmed := false
		peerOnly := true
		matchedViaTemplate := false
		for _, pod := range pods {
			if m, inj, peer := exp.matchesPod(pod, nodeLabels); m {
				hit = true
				if !peer {
					peerOnly = false
				}
				confirmed = confirmed || inj
			}
		}
		if !hit && len(pods) == 0 && hasTemplate {
			if m, peer := exp.matchesTemplate(namespace, templateLabels, templateAnnotations); m {
				hit = true
				peerOnly = peer
				matchedViaTemplate = true
			}
		}
		if !hit {
			continue
		}
		canReadSched := exp.scheduledBy != nil && canRead(chaosMeshScheduleKind.resource, exp.scheduledBy.Namespace)
		// Report Injected only when records confirm one of THIS workload's pods
		// (or when AllInjected is true on an experiment with no per-pod records
		// matching a live pod as a primary target, never from a template-only match).
		summaryInjected := confirmed || (!matchedViaTemplate && !exp.hasRecords && exp.injected && !peerOnly)
		matched = append(matched, matchedChaosExperiment{
			exp:               exp,
			confirmedInjected: confirmed,
			peerOnly:          peerOnly,
			summaryInjected:   summaryInjected,
			canReadSchedule:   canReadSched,
		})
	}
	matched = dedupeMatchedChaosExperiments(matched)
	return buildClusterChaosContext(matched, "Active Chaos Mesh experiments target this workload. Verify whether fault injection explains the observed symptoms before remediating the workload.")
}

func buildClusterChaosContext(matched []matchedChaosExperiment, hint string) *issuesapi.ClusterChaosContext {
	if len(matched) == 0 {
		return nil
	}
	omitted := 0
	if len(matched) > maxClusterChaosExperiments {
		omitted = len(matched) - maxClusterChaosExperiments
		matched = matched[:maxClusterChaosExperiments]
	}
	summaries := make([]issuesapi.ChaosExperimentSummary, 0, len(matched))
	for _, m := range matched {
		summaries = append(summaries, m.exp.summary(m.summaryInjected, m.canReadSchedule))
	}
	return &issuesapi.ClusterChaosContext{
		Experiments: summaries,
		Omitted:     omitted,
		Hint:        hint,
	}
}
