package k8s

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"
	"k8s.io/utils/ptr"

	capacitymodel "github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/k8score"
)

// acceleratorRolloutHolder captures a single-replica Deployment RollingUpdate
// whose new Pending surge pod is blocked on an insufficient accelerator
// resource currently held by the Deployment's sole live previous-revision pod.
type acceleratorRolloutHolder struct {
	deployment          string
	podName             string
	nodeName            string
	resource            string
	heldQty             int64
	unresolvedPlacement bool
	holderNodeUnhealthy bool
}

func (h *acceleratorRolloutHolder) cause() string {
	return fmt.Sprintf("Old pod %s of Deployment %s holds %d %s on node %s while the rolling update waits for the new pod to become ready.",
		h.podName, h.deployment, h.heldQty, h.resource, h.nodeName)
}

func (h *acceleratorRolloutHolder) action() string {
	if h.holderNodeUnhealthy {
		return fmt.Sprintf("Add %s capacity (or wait for an autoscaler if configured) to preserve availability. Node %s has an active fault or quarantine mark — do not stop the running pod to reuse it.",
			h.resource, h.nodeName)
	}
	if h.unresolvedPlacement {
		return fmt.Sprintf("Add %s capacity (or wait for an autoscaler if configured) to preserve availability. Verify the replacement pod's placement constraints (such as volumes, affinity, topology spread, host ports, or resource claims) allow it to schedule on node %s before stopping the old pod.",
			h.resource, h.nodeName)
	}
	return fmt.Sprintf("Add %s capacity (or wait for an autoscaler if configured) to preserve availability. If downtime is acceptable and you have confirmed no other placement constraint or pending pod will block or claim the freed capacity, consider setting spec.strategy.type to Recreate (removing spec.strategy.rollingUpdate), or maxSurge: 0 with maxUnavailable: 1, on Deployment %s so the old pod stops first — the workload will be unavailable until the replacement schedules and becomes ready.",
		h.resource, h.deployment)
}

func (h *acceleratorRolloutHolder) requiredReads(namespace string) []issuesapi.EvidenceRead {
	return []issuesapi.EvidenceRead{
		{Resource: "nodes", Verb: "list"},
		{Group: "apps", Resource: "deployments", Namespace: namespace, Verb: "get", Exact: true},
		{Group: "apps", Resource: "replicasets", Namespace: namespace, Verb: "get", Exact: true},
		{Resource: "pods", Namespace: namespace, Verb: "list", Exact: true},
	}
}

// acceleratorRolloutHolderFor identifies the single-replica RollingUpdate case
// where the Deployment's previous-revision pod holds at least the accelerator
// (and any other insufficient) resources requested by the unschedulable
// current-revision surge pod on an eligible Ready, non-removing node.
func acceleratorRolloutHolderFor(
	cache *ResourceCache,
	pod *corev1.Pod,
	reasons []SchedulingReason,
	nodesLoaded bool,
	now time.Time,
) *acceleratorRolloutHolder {
	if cache == nil || pod == nil || !nodesLoaded || pod.DeletionTimestamp != nil ||
		pod.Spec.NodeName != "" || !usesDefaultScheduler(pod) {
		return nil
	}
	if !cache.IsKindReady(k8score.Deployments) || !cache.KindCoversNamespace(k8score.Deployments, pod.Namespace) ||
		!cache.IsKindReady(k8score.ReplicaSets) || !cache.KindCoversNamespace(k8score.ReplicaSets, pod.Namespace) ||
		!cache.IsKindReady(k8score.Pods) || !cache.KindCoversNamespace(k8score.Pods, pod.Namespace) {
		return nil
	}
	if cache.Nodes() == nil || cache.Deployments() == nil || cache.ReplicaSets() == nil {
		return nil
	}

	insufficient, accelResources, ok := extractInsufficientAcceleratorResources(reasons)
	if !ok {
		return nil
	}

	dep, currentRS, currentRev := strictOwningDeploymentForPod(cache, pod)
	if dep == nil || currentRS == nil {
		return nil
	}
	if !isSingleReplicaSurgeWithoutUnavailable(dep) {
		return nil
	}

	holder := soleLiveOldDeploymentPod(cache, dep, currentRS, currentRev, pod)
	if holder == nil {
		return nil
	}

	newReqs := capacitymodel.EffectivePodRequests(pod)
	oldReqs := capacitymodel.EffectivePodRequests(holder)
	for _, res := range insufficient {
		rName := corev1.ResourceName(res)
		newQty := newReqs[rName]
		oldQty := oldReqs[rName]
		if newQty.Sign() <= 0 || oldQty.Cmp(newQty) < 0 {
			return nil
		}
	}

	node, err := cache.Nodes().Get(holder.Spec.NodeName)
	if err != nil || node == nil {
		return nil
	}
	nh := health.Node(node)
	if !nh.Ready || nh.Unschedulable || health.NodeLifecycle(node, now).Removing {
		return nil
	}
	match, err := nodeaffinity.GetRequiredNodeAffinity(pod).Match(node)
	if err != nil || !match {
		return nil
	}
	for _, taint := range node.Spec.Taints {
		if (taint.Effect == corev1.TaintEffectNoSchedule || taint.Effect == corev1.TaintEffectNoExecute) &&
			!tolerates(pod.Spec.Tolerations, taint) {
			return nil
		}
	}
	for _, res := range insufficient {
		rName := corev1.ResourceName(res)
		alloc := node.Status.Allocatable[rName]
		if alloc.Cmp(newReqs[rName]) < 0 {
			return nil
		}
	}

	primaryAccel := accelResources[0]
	heldResource := oldReqs[corev1.ResourceName(primaryAccel)]
	heldQty := heldResource.Value()
	if heldQty <= 0 {
		return nil
	}
	return &acceleratorRolloutHolder{
		deployment:          dep.Name,
		podName:             holder.Name,
		nodeName:            holder.Spec.NodeName,
		resource:            primaryAccel,
		heldQty:             heldQty,
		unresolvedPlacement: podHasUnresolvedPlacementConstraints(pod, holder),
		holderNodeUnhealthy: nodeHasFaultOrQuarantine(node),
	}
}

// nodeHasFaultOrQuarantine reports whether node carries a recognized fault
// condition, an active NVSentinel quarantine, or a known quarantine taint,
// regardless of whether a replacement Pod's tolerations would bypass the taint.
func nodeHasFaultOrQuarantine(node *corev1.Node) bool {
	if len(health.NodeFaults(node)) > 0 || health.NVSentinelQuarantineActive(node.Annotations) ||
		len(health.NVSentinelQuarantineTaints(node)) > 0 {
		return true
	}
	for _, t := range node.Spec.Taints {
		if _, ok := health.KnownNodeQuarantineTaint(t.Key, t.Value); ok {
			return true
		}
	}
	return false
}

// quarantineKeepAdvice preserves quarantine taint / NVSentinel cordon warnings
// for other candidate nodes when the GPU rollout holder action replaces the
// generic scheduler action.
func quarantineKeepAdvice(pod *corev1.Pod, reasons []SchedulingReason, nodes []NodeFacts) string {
	targets := placementNodes(pod, nodes)
	var cordons []NodeFacts
	if blockedByCordon(reasons) {
		cordons = nvsentinelCordons(pod, targets)
	}
	var quarantineKeys []string
	if slices.ContainsFunc(reasons, func(r SchedulingReason) bool { return r.Class == SchedUntoleratedTaint }) {
		for _, n := range targets {
			for _, t := range n.Taints {
				if (t.Effect != corev1.TaintEffectNoSchedule && t.Effect != corev1.TaintEffectNoExecute) ||
					tolerates(pod.Spec.Tolerations, t) {
					continue
				}
				if quarantineMarks(t.Key, t.Value, []NodeFacts{n}) != "" {
					quarantineKeys = appendNew(quarantineKeys, t.Key)
				}
			}
		}
	}
	slices.Sort(quarantineKeys)
	return strings.TrimSpace(leaveQuarantineTaints(quarantineKeys) + " " + leaveNVSentinelCordons(cordons))
}

// extractInsufficientAcceleratorResources verifies that the scheduler verdict
// has at least one insufficient accelerator resource and no non-resource hard
// placement blocker (e.g. volume affinity, pod affinity, host ports).
func extractInsufficientAcceleratorResources(reasons []SchedulingReason) (insufficient []string, accel []string, ok bool) {
	seen := make(map[string]bool)
	for _, r := range reasons {
		if r.NodeCount <= 0 {
			continue
		}
		switch r.Class {
		case SchedInsufficientResource:
			if r.Resource == "" || r.Resource == "pods" {
				return nil, nil, false
			}
			if !seen[r.Resource] {
				seen[r.Resource] = true
				insufficient = append(insufficient, r.Resource)
				if accelerators.IsAcceleratorCountKey(r.Resource) {
					accel = append(accel, r.Resource)
				}
			}
		case SchedNodeAffinitySelector, SchedUntoleratedTaint, SchedNodeUnschedulable:
			// Allowed when other nodes fail earlier/selector filters while the
			// matching node fails Insufficient <accelerator>.
		default:
			return nil, nil, false
		}
	}
	if len(accel) == 0 {
		return nil, nil, false
	}
	sort.Strings(insufficient)
	sort.Strings(accel)
	return insufficient, accel, true
}

// podHasUnresolvedPlacementConstraints reports whether the replacement pod
// carries hard placement constraints that NodeResourcesFit does not verify for
// the holder's node (for example a newly introduced PVC, generic ephemeral
// volume, DRA resource claim, required pod affinity/anti-affinity, hard
// topology spread, host port, scheduling gate, or changed runtimeClassName).
// When true, the holder observation stays factual while disruptive strategy
// advice (Recreate / maxSurge: 0) is withheld.
func podHasUnresolvedPlacementConstraints(pod, holder *corev1.Pod) bool {
	if aff := pod.Spec.Affinity; aff != nil {
		if aff.PodAffinity != nil && len(aff.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution) > 0 {
			return true
		}
		if aff.PodAntiAffinity != nil && len(aff.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution) > 0 {
			return true
		}
	}
	for _, c := range pod.Spec.TopologySpreadConstraints {
		if c.WhenUnsatisfiable == corev1.DoNotSchedule {
			return true
		}
	}
	if len(pod.Spec.ResourceClaims) > 0 || len(pod.Spec.SchedulingGates) > 0 {
		return true
	}
	if !ptr.Equal(pod.Spec.RuntimeClassName, holder.Spec.RuntimeClassName) {
		return true
	}
	holderPVCs := make(map[string]bool)
	for _, v := range holder.Spec.Volumes {
		if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName != "" {
			holderPVCs[v.PersistentVolumeClaim.ClaimName] = true
		}
	}
	for _, v := range pod.Spec.Volumes {
		if v.Ephemeral != nil {
			return true
		}
		if v.PersistentVolumeClaim != nil && !holderPVCs[v.PersistentVolumeClaim.ClaimName] {
			return true
		}
	}
	for _, c := range pod.Spec.InitContainers {
		for _, p := range c.Ports {
			if p.HostPort > 0 {
				return true
			}
		}
	}
	for _, c := range pod.Spec.Containers {
		for _, p := range c.Ports {
			if p.HostPort > 0 {
				return true
			}
		}
	}
	return false
}

func strictOwningDeploymentForPod(cache *ResourceCache, pod *corev1.Pod) (*appsv1.Deployment, *appsv1.ReplicaSet, int64) {
	podOwner := metav1.GetControllerOf(pod)
	if podOwner == nil || podOwner.UID == "" || podOwner.Kind != "ReplicaSet" {
		return nil, nil, 0
	}
	rs, err := cache.ReplicaSets().ReplicaSets(pod.Namespace).Get(podOwner.Name)
	if err != nil || rs == nil || rs.DeletionTimestamp != nil || rs.Status.Replicas <= 0 {
		return nil, nil, 0
	}
	if !ControllerMatchesIdentity(podOwner, "ReplicaSet", rs.Name, "apps", rs.UID) {
		return nil, nil, 0
	}
	rsOwner := metav1.GetControllerOf(rs)
	if rsOwner == nil || rsOwner.UID == "" || rsOwner.Kind != "Deployment" {
		return nil, nil, 0
	}
	dep, err := cache.Deployments().Deployments(pod.Namespace).Get(rsOwner.Name)
	if err != nil || dep == nil || dep.UID == "" || dep.Generation == 0 ||
		dep.Status.ObservedGeneration != dep.Generation || dep.DeletionTimestamp != nil || dep.Spec.Paused {
		return nil, nil, 0
	}
	if !ControllerMatchesIdentity(rsOwner, "Deployment", dep.Name, "apps", dep.UID) {
		return nil, nil, 0
	}
	depRev, err := strconv.ParseInt(strings.TrimSpace(dep.Annotations[deploymentRevisionAnnotation]), 10, 64)
	if err != nil || depRev <= 0 {
		return nil, nil, 0
	}
	rsRev, present, valid := parseReplicaSetRevision(rs)
	if !present || !valid || rsRev <= 0 || rsRev != depRev {
		return nil, nil, 0
	}
	return dep, rs, depRev
}

func isSingleReplicaSurgeWithoutUnavailable(dep *appsv1.Deployment) bool {
	replicas := int(schedDesiredReplicas(dep.Spec.Replicas))
	if replicas != 1 {
		return false
	}
	strategy := dep.Spec.Strategy
	if strategy.Type != "" && strategy.Type != appsv1.RollingUpdateDeploymentStrategyType {
		return false
	}
	defaultPct := intstr.FromString("25%")
	maxSurge := &defaultPct
	maxUnavailable := &defaultPct
	if ru := strategy.RollingUpdate; ru != nil {
		if ru.MaxSurge != nil {
			maxSurge = ru.MaxSurge
		}
		if ru.MaxUnavailable != nil {
			maxUnavailable = ru.MaxUnavailable
		}
	}
	surge, err := intstr.GetScaledValueFromIntOrPercent(maxSurge, replicas, true)
	if err != nil || surge <= 0 {
		return false
	}
	unavailable, err := intstr.GetScaledValueFromIntOrPercent(maxUnavailable, replicas, false)
	return err == nil && unavailable == 0
}

func soleLiveOldDeploymentPod(
	cache *ResourceCache,
	dep *appsv1.Deployment,
	currentRS *appsv1.ReplicaSet,
	currentRev int64,
	pendingPod *corev1.Pod,
) *corev1.Pod {
	rsObjs, ok := cache.ReadableDependents(k8score.ReplicaSets, []string{dep.Namespace}, string(dep.UID))
	if !ok {
		return nil
	}
	var holder *corev1.Pod
	for _, rsObj := range rsObjs {
		oldRS, isRS := rsObj.(*appsv1.ReplicaSet)
		if !isRS || oldRS == nil || oldRS.UID == currentRS.UID || oldRS.DeletionTimestamp != nil ||
			oldRS.Status.Replicas <= 0 || schedDesiredReplicas(oldRS.Spec.Replicas) <= 0 {
			continue
		}
		if !ControllerMatchesIdentity(metav1.GetControllerOf(oldRS), "Deployment", dep.Name, "apps", dep.UID) {
			continue
		}
		oldRev, present, valid := parseReplicaSetRevision(oldRS)
		if !present || !valid || oldRev <= 0 || oldRev >= currentRev {
			continue
		}
		podObjs, ok := cache.ReadableDependents(k8score.Pods, []string{dep.Namespace}, string(oldRS.UID))
		if !ok {
			return nil
		}
		for _, podObj := range podObjs {
			other, isPod := podObj.(*corev1.Pod)
			if !isPod || other == nil || other.UID == pendingPod.UID || other.Spec.NodeName == "" ||
				other.DeletionTimestamp != nil || isTerminalPod(other) {
				continue
			}
			if !ControllerMatchesIdentity(metav1.GetControllerOf(other), "ReplicaSet", oldRS.Name, "apps", oldRS.UID) {
				continue
			}
			if holder != nil {
				return nil
			}
			holder = other
		}
	}
	return holder
}
