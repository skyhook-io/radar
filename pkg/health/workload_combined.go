package health

import (
	"cmp"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/resourceid"
)

// FleetLevel extends Level with Progressing for fleet workload rollups without
// altering pkg/health.Level or Rank (which topology and packages depend on).
type FleetLevel string

const (
	FleetHealthy     FleetLevel = "healthy"
	FleetNeutral     FleetLevel = "neutral"
	FleetProgressing FleetLevel = "progressing"
	FleetDegraded    FleetLevel = "degraded"
	FleetUnhealthy   FleetLevel = "unhealthy"
	FleetUnknown     FleetLevel = "unknown"
)

var fleetLevelRanks = map[FleetLevel]int{
	FleetUnhealthy: 4, FleetDegraded: 3, FleetProgressing: 2, FleetHealthy: 1, FleetNeutral: 0,
}

func FleetLevelRank(l FleetLevel) int {
	if r, ok := fleetLevelRanks[l]; ok {
		return r
	}
	return -1
}

func WorseFleetLevel(a, b FleetLevel) FleetLevel {
	if a == "" || (b != "" && FleetLevelRank(b) > FleetLevelRank(a)) {
		return b
	}
	return a
}

type ClaimAttribution string

const (
	ClaimBound         ClaimAttribution = "bound"
	ClaimUnverified    ClaimAttribution = "unverified"
	ClaimContradictory ClaimAttribution = "contradictory"
)

type WorkloadGrade struct {
	Level        FleetLevel
	Reason       string
	Message      string
	PodName      string
	RolloutPhase RolloutPhase
}

func verdictGrade(v Verdict, rp RolloutPhase) WorkloadGrade {
	lvl := FleetLevel(v.Level)
	if _, ok := fleetLevelRanks[lvl]; !ok {
		lvl = FleetUnknown
	}
	return WorkloadGrade{Level: lvl, Reason: v.Reason, Message: v.Message, RolloutPhase: rp}
}

func GradeWorkloadWithPods(obj any, activePods []*corev1.Pod, now time.Time) WorkloadGrade {
	if obj == nil {
		return WorkloadGrade{Level: FleetUnknown}
	}
	var base Verdict
	var rollout WorkloadRolloutActivity
	var hasRollout bool
	var available int32

	switch o := obj.(type) {
	case *appsv1.Deployment:
		base, rollout, hasRollout, available = Workload(o, now), WorkloadRollout(o), true, o.Status.AvailableReplicas
	case *appsv1.StatefulSet:
		base, rollout, hasRollout, available = Workload(o, now), WorkloadRollout(o), true, o.Status.AvailableReplicas
	case *appsv1.DaemonSet:
		base, rollout, hasRollout, available = Workload(o, now), WorkloadRollout(o), true, o.Status.NumberAvailable
	case *appsv1.ReplicaSet:
		base, available = Workload(o, now), o.Status.AvailableReplicas
	case *batchv1.Job:
		base = Workload(o, now)
	case *batchv1.CronJob:
		base = Workload(o, now)
	case *corev1.PersistentVolumeClaim:
		return verdictGrade(Workload(o, now), "")
	case *corev1.Pod:
		g := verdictGrade(Pod(o, now), "")
		if g.Level == FleetUnhealthy || g.Level == FleetDegraded {
			g.PodName = o.Name
		}
		return g
	case *unstructured.Unstructured:
		group, kind := resourceid.GroupFromAPIVersion(o.GetAPIVersion()), o.GetKind()
		switch {
		case strings.EqualFold(group, "argoproj.io") && strings.EqualFold(kind, "Rollout"):
			rollout, hasRollout = WorkloadRollout(o), true
			available, base = rollout.Available, argoRolloutBaseVerdict(o, rollout)
		case strings.EqualFold(group, "flagger.app") && strings.EqualFold(kind, "Canary"):
			return verdictGrade(FlaggerCanary(o), "")
		case strings.EqualFold(group, "opentelemetry.io") && strings.EqualFold(kind, "OpenTelemetryCollector"):
			return verdictGrade(OpenTelemetryCollector(o), "")
		case (strings.EqualFold(group, "agents.x-k8s.io") && strings.EqualFold(kind, "Sandbox")) ||
			(strings.EqualFold(group, "extensions.agents.x-k8s.io") && strings.EqualFold(kind, "SandboxClaim")):
			return verdictGrade(AgentSandbox(o), "")
		default:
			return WorkloadGrade{Level: FleetUnknown}
		}
	default:
		return WorkloadGrade{Level: FleetUnknown}
	}

	var rp RolloutPhase
	if hasRollout && rollout.Phase != "" && rollout.Phase != RolloutIdle {
		rp = rollout.Phase
	}
	if base.Level == LevelUnhealthy || base.Level == LevelDegraded {
		return verdictGrade(base, rp)
	}
	if podName, podReason, podMsg, fatal := worstFatalActivePod(activePods, now); fatal {
		lvl := FleetDegraded
		if available == 0 {
			lvl = FleetUnhealthy
		}
		return WorkloadGrade{Level: lvl, Reason: podReason, Message: podMsg, PodName: podName, RolloutPhase: rp}
	}
	if hasRollout {
		switch rollout.Phase {
		case RolloutStalled:
			return WorkloadGrade{Level: FleetDegraded, Reason: "RolloutStalled", Message: rollout.Detail, RolloutPhase: rp}
		case RolloutApplying, RolloutProgressing, RolloutWaiting:
			return WorkloadGrade{Level: FleetProgressing, Reason: rollout.Label, Message: rollout.Detail, RolloutPhase: rp}
		}
	}
	return verdictGrade(base, rp)
}

func argoRolloutBaseVerdict(r *unstructured.Unstructured, rollout WorkloadRolloutActivity) Verdict {
	if rollout.Desired == 0 {
		return Verdict{Level: LevelNeutral, Reason: "ScaledToZero"}
	}
	phase, _, _ := unstructured.NestedString(r.Object, "status", "phase")
	switch strings.ToLower(phase) {
	case "healthy":
		return Verdict{Level: LevelHealthy}
	case "paused":
		return Verdict{Level: LevelNeutral, Reason: "Paused", Message: rollout.Detail}
	case "progressing":
		return Verdict{Level: LevelNeutral, Reason: "Progressing", Message: rollout.Detail}
	case "degraded", "error", "failed", "aborted":
		// Defer to active child Pod failure or RolloutStalled so Pod causes surface directly.
		return Verdict{Level: LevelNeutral, Reason: phase, Message: rollout.Detail}
	default:
		if rollout.Phase == RolloutIdle && rollout.Available >= rollout.Desired {
			return Verdict{Level: LevelHealthy}
		}
		return Verdict{Level: LevelUnknown}
	}
}

func worstFatalActivePod(pods []*corev1.Pod, now time.Time) (name, reason, message string, found bool) {
	for _, pod := range pods {
		if pod == nil || pod.DeletionTimestamp != nil {
			continue
		}
		r, msg, fatal := fatalPodFailure(pod, now)
		if fatal && (!found || pod.Name < name) {
			name, reason, message, found = pod.Name, r, msg, true
		}
	}
	return
}

func fatalPodFailure(pod *corev1.Pod, now time.Time) (string, string, bool) {
	for _, statuses := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
		for i := range statuses {
			if w := statuses[i].State.Waiting; w != nil && isFatalWaitingReason(w.Reason) {
				return w.Reason, w.Message, true
			}
		}
	}
	if podHasActiveOOMKilled(pod, now) {
		return "OOMKilled", PodProblemMessage(pod), true
	}
	if podStableCrashLoopLevel(pod, now) == LevelUnhealthy {
		return reasonCrashLoop, PodProblemMessage(pod), true
	}
	if pod.Status.Phase == corev1.PodFailed {
		r := PodProblemReason(pod, now)
		if r == "" {
			r = string(corev1.PodFailed)
		}
		return r, PodProblemMessage(pod), true
	}
	return "", "", false
}

// IsControlledBy excludes non-controller dependents returned by OwnerUIDIndex.
func IsControlledBy(obj metav1.Object, ownerUID types.UID, ownerKind string) bool {
	if obj == nil || ownerUID == "" {
		return false
	}
	ctrl := metav1.GetControllerOfNoCopy(obj)
	return ctrl != nil && ctrl.UID == ownerUID && (ownerKind == "" || ctrl.Kind == ownerKind)
}

func ActiveReplicaSetsForDeployment(dep *appsv1.Deployment, owned []*appsv1.ReplicaSet) []*appsv1.ReplicaSet {
	if dep == nil || len(owned) == 0 {
		return nil
	}
	currentRev := dep.Annotations["deployment.kubernetes.io/revision"]
	depHash := dep.Spec.Template.Labels[appsv1.DefaultDeploymentUniqueLabelKey]
	var desiredTmpl *corev1.PodTemplateSpec
	if len(dep.Spec.Template.Spec.Containers) > 0 || len(dep.Spec.Template.Labels) > 0 {
		desiredTmpl = dep.Spec.Template.DeepCopy()
		delete(desiredTmpl.Labels, appsv1.DefaultDeploymentUniqueLabelKey)
	}
	var active []*appsv1.ReplicaSet
	for _, rs := range owned {
		if rs == nil || rs.DeletionTimestamp != nil || (dep.UID != "" && !IsControlledBy(rs, dep.UID, "Deployment")) {
			continue
		}
		matches := (currentRev != "" && rs.Annotations["deployment.kubernetes.io/revision"] == currentRev) ||
			(depHash != "" && rs.Labels[appsv1.DefaultDeploymentUniqueLabelKey] == depHash) ||
			specReplicas(rs.Spec.Replicas) > 0
		if !matches && desiredTmpl != nil && (len(rs.Spec.Template.Spec.Containers) > 0 || len(rs.Spec.Template.Labels) > 0) {
			rsTmpl := rs.Spec.Template.DeepCopy()
			delete(rsTmpl.Labels, appsv1.DefaultDeploymentUniqueLabelKey)
			matches = equality.Semantic.DeepEqual(*rsTmpl, *desiredTmpl)
		}
		if matches {
			active = append(active, rs)
		}
	}
	slices.SortFunc(active, func(a, b *appsv1.ReplicaSet) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(string(a.UID), string(b.UID)))
	})
	return active
}

func ActiveReplicaSetsForRollout(rollout *unstructured.Unstructured, owned []*appsv1.ReplicaSet) []*appsv1.ReplicaSet {
	if rollout == nil || len(owned) == 0 {
		return nil
	}
	uid := rollout.GetUID()
	curHash, _, _ := unstructured.NestedString(rollout.Object, "status", "currentPodHash")
	stableHash, _, _ := unstructured.NestedString(rollout.Object, "status", "stableRS")
	var active []*appsv1.ReplicaSet
	for _, rs := range owned {
		if rs == nil || rs.DeletionTimestamp != nil || (uid != "" && !IsControlledBy(rs, uid, "Rollout")) {
			continue
		}
		hash, desired := rs.Labels["rollouts-pod-template-hash"], specReplicas(rs.Spec.Replicas)
		if (curHash != "" && hash == curHash) || (stableHash != "" && hash == stableHash && desired > 0) || desired > 0 {
			active = append(active, rs)
		}
	}
	slices.SortFunc(active, func(a, b *appsv1.ReplicaSet) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(string(a.UID), string(b.UID)))
	})
	return active
}

func ActiveOrLatestJobsForCronJob(cj *batchv1.CronJob, owned []*batchv1.Job) []*batchv1.Job {
	if cj == nil || len(owned) == 0 {
		return nil
	}
	activeUIDs := make(map[types.UID]bool, len(cj.Status.Active))
	for _, ref := range cj.Status.Active {
		if ref.UID != "" {
			activeUIDs[ref.UID] = true
		}
	}
	newestFirst := func(a, b *batchv1.Job) int {
		return cmp.Or(
			cmp.Compare(b.CreationTimestamp.UnixNano(), a.CreationTimestamp.UnixNano()),
			cmp.Compare(b.Name, a.Name),
			cmp.Compare(string(a.UID), string(b.UID)),
		)
	}
	var active []*batchv1.Job
	var latest *batchv1.Job
	for _, j := range owned {
		if j == nil || j.DeletionTimestamp != nil || (cj.UID != "" && !IsControlledBy(j, cj.UID, "CronJob")) {
			continue
		}
		if j.Status.Active > 0 || activeUIDs[j.UID] {
			active = append(active, j)
		}
		if latest == nil || newestFirst(j, latest) < 0 {
			latest = j
		}
	}
	if len(active) > 0 {
		slices.SortFunc(active, newestFirst)
		return active
	}
	if latest == nil {
		return nil
	}
	return []*batchv1.Job{latest}
}

type RollupMemberRef struct {
	resourceid.Ref
	ClusterID string `json:"clusterId,omitempty"`
	UID       string `json:"uid,omitempty"`
}

type RollupMemberClaim struct {
	ClaimID        string           `json:"claimId"`
	Source         string           `json:"source"`
	Attribution    ClaimAttribution `json:"attribution"`
	ClusterStamped bool             `json:"clusterStamped,omitempty"`
	ManagerID      string           `json:"-"`
}

type RollupMember struct {
	Ref             RollupMemberRef     `json:"ref"`
	KindClass       KindClass           `json:"kindClass"`
	CollectionState string              `json:"collectionState"`
	Exists          *bool               `json:"exists,omitempty"`
	Level           FleetLevel          `json:"level,omitempty"`
	Reason          string              `json:"reason,omitempty"`
	PodName         string              `json:"podName,omitempty"`
	RolloutPhase    RolloutPhase        `json:"rolloutPhase,omitempty"`
	Claims          []RollupMemberClaim `json:"claims"`
}

func BoolPtr(v bool) *bool { return &v }

type WorstWorkload struct {
	resourceid.Ref
	UID       string     `json:"uid,omitempty"`
	Level     FleetLevel `json:"level"`
	Reason    string     `json:"reason,omitempty"`
	PodName   string     `json:"podName,omitempty"`
	ClusterID string     `json:"clusterId,omitempty"`
}

type UnverifiedHealthRollup struct {
	Level      FleetLevel     `json:"level"`
	Checked    int            `json:"checked"`
	NotHealthy int            `json:"notHealthy,omitempty"`
	Neutral    int            `json:"neutral,omitempty"`
	Worst      *WorstWorkload `json:"worst,omitempty"`
}

type FleetHealthRollup struct {
	Level                FleetLevel              `json:"level"`
	UnknownReason        string                  `json:"unknownReason,omitempty"`
	Checked              int                     `json:"checked"`
	NotHealthy           int                     `json:"notHealthy,omitempty"`
	Neutral              int                     `json:"neutral,omitempty"`
	NotGraded            int                     `json:"notGraded,omitempty"`
	NotGradedKinds       []string                `json:"notGradedKinds,omitempty"`
	Worst                *WorstWorkload          `json:"worst,omitempty"`
	UnverifiedHealth     *UnverifiedHealthRollup `json:"unverifiedHealth,omitempty"`
	AttributionConflicts int                     `json:"attributionConflicts,omitempty"`
}

type healthAccumulator struct {
	level      FleetLevel
	checked    int
	notHealthy int
	neutral    int
	worst      *WorstWorkload
}

func (a *healthAccumulator) add(m RollupMember, lvl FleetLevel, reason string) {
	if lvl == "" || lvl == FleetUnknown {
		return
	}
	a.checked++
	if lvl == FleetUnhealthy || lvl == FleetDegraded {
		a.notHealthy++
	}
	if lvl == FleetNeutral {
		a.neutral++
	}
	a.level = WorseFleetLevel(a.level, lvl)
	if lvl == FleetUnhealthy || lvl == FleetDegraded || lvl == FleetProgressing {
		cand := WorstWorkload{Ref: m.Ref.Ref, UID: m.Ref.UID, Level: lvl, Reason: reason, PodName: m.PodName, ClusterID: m.Ref.ClusterID}
		if a.worst == nil || cmp.Or(
			cmp.Compare(FleetLevelRank(a.worst.Level), FleetLevelRank(cand.Level)),
			cmp.Compare(cand.Kind, a.worst.Kind),
			cmp.Compare(cand.Namespace, a.worst.Namespace),
			cmp.Compare(cand.Name, a.worst.Name),
			cmp.Compare(cand.UID, a.worst.UID),
			cmp.Compare(cand.ClusterID, a.worst.ClusterID),
		) < 0 {
			a.worst = &cand
		}
	}
}

func preferMemberObservation(cand, cur RollupMember) bool {
	obsRank := func(m RollupMember) int {
		if m.Exists == nil {
			return 0
		}
		if *m.Exists {
			return 2
		}
		if m.CollectionState == "synced" {
			return 1
		}
		return 0
	}
	return cmp.Or(
		cmp.Compare(obsRank(cur), obsRank(cand)),
		cmp.Compare(FleetLevelRank(cur.Level), FleetLevelRank(cand.Level)),
		cmp.Compare(cand.Reason, cur.Reason),
		cmp.Compare(cand.PodName, cur.PodName),
		cmp.Compare(string(cand.RolloutPhase), string(cur.RolloutPhase)),
	) < 0
}

// RollupFleetHealth folds caller-authorized workload members by distinct spoke
// workload identity across direct refs, Helm claims, and chunks.
func RollupFleetHealth(members []RollupMember, fallbackUnknownReason string) FleetHealthRollup {
	type claimKey struct{ claimID, source, managerID string }
	type folded struct {
		member RollupMember
		claims map[claimKey]RollupMemberClaim
	}
	attrRank := map[ClaimAttribution]int{ClaimBound: 0, ClaimUnverified: 1, ClaimContradictory: 2}

	byKey := make(map[RollupMemberRef]*folded, len(members))
	var order []RollupMemberRef
	for _, m := range members {
		entry := byKey[m.Ref]
		if entry == nil {
			entry = &folded{member: m, claims: make(map[claimKey]RollupMemberClaim, len(m.Claims))}
			byKey[m.Ref] = entry
			order = append(order, m.Ref)
		} else if preferMemberObservation(m, entry.member) {
			entry.member = m
		}
		for _, c := range m.Claims {
			ck := claimKey{c.ClaimID, c.Source, c.ManagerID}
			if prev, exists := entry.claims[ck]; !exists || attrRank[c.Attribution] > attrRank[prev.Attribution] {
				entry.claims[ck] = c
			}
		}
	}

	var confirmed, unverified healthAccumulator
	var out FleetHealthRollup
	notGradedKindSet := map[string]bool{}

	for _, key := range order {
		entry := byKey[key]
		m := entry.member
		if m.KindClass == KindClassNonWorkload {
			continue
		}
		boundManagers := map[string]bool{}
		for _, c := range entry.claims {
			if c.Attribution == ClaimBound && c.ManagerID != "" {
				boundManagers[c.ManagerID] = true
			}
		}
		multiManager := len(boundManagers) > 1
		var hasBound, hasUnverified, hasConflict bool
		for _, c := range entry.claims {
			attr := c.Attribution
			if attr == ClaimBound && multiManager && (c.Source == "helm" || !c.ClusterStamped) {
				attr = ClaimUnverified
			}
			switch attr {
			case ClaimBound:
				hasBound = true
			case ClaimUnverified:
				hasUnverified = true
			case ClaimContradictory:
				hasConflict = true
			}
		}
		if hasConflict {
			out.AttributionConflicts++
		}
		if m.KindClass == KindClassUngraded {
			if hasBound || hasUnverified {
				out.NotGraded++
				gk := m.Ref.Kind
				if m.Ref.Group != "" {
					gk = m.Ref.Group + "/" + m.Ref.Kind
				}
				notGradedKindSet[gk] = true
			}
			continue
		}
		if hasBound {
			if lvl, reason, ok := confirmedMemberLevel(m); ok {
				confirmed.add(m, lvl, reason)
			}
			continue
		}
		if hasUnverified && m.Exists != nil && *m.Exists {
			unverified.add(m, m.Level, m.Reason)
		}
	}

	out.Level, out.Checked, out.NotHealthy, out.Neutral, out.Worst =
		confirmed.level, confirmed.checked, confirmed.notHealthy, confirmed.neutral, confirmed.worst
	if len(notGradedKindSet) > 0 {
		out.NotGradedKinds = make([]string, 0, len(notGradedKindSet))
		for k := range notGradedKindSet {
			out.NotGradedKinds = append(out.NotGradedKinds, k)
		}
		slices.Sort(out.NotGradedKinds)
	}
	if unverified.checked > 0 {
		out.UnverifiedHealth = &UnverifiedHealthRollup{
			Level: unverified.level, Checked: unverified.checked,
			NotHealthy: unverified.notHealthy, Neutral: unverified.neutral, Worst: unverified.worst,
		}
	}
	if out.Checked == 0 {
		out.Level = FleetUnknown
		switch {
		case fallbackUnknownReason != "":
			out.UnknownReason = fallbackUnknownReason
		case unverified.checked > 0 || out.AttributionConflicts > 0:
			out.UnknownReason = "unverified_attribution"
		default:
			out.UnknownReason = "not_graded"
		}
	}
	return out
}

func confirmedMemberLevel(m RollupMember) (FleetLevel, string, bool) {
	if m.Exists == nil {
		return FleetUnknown, "", false
	}
	if !*m.Exists {
		if m.CollectionState == "synced" && m.KindClass == KindClassWorkload {
			r := m.Reason
			if r == "" {
				r = "Missing"
			}
			return FleetUnhealthy, r, true
		}
		return FleetUnknown, "", false
	}
	if m.Level == "" || m.Level == FleetUnknown {
		return FleetUnknown, "", false
	}
	return m.Level, m.Reason, true
}
