package health

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// FleetLevel extends Level with Progressing for fleet workload rollups without
// changing pkg/health.Level or Rank (which topology and packages depend on).
type FleetLevel string

const (
	FleetHealthy     FleetLevel = "healthy"
	FleetNeutral     FleetLevel = "neutral"
	FleetProgressing FleetLevel = "progressing"
	FleetDegraded    FleetLevel = "degraded"
	FleetUnhealthy   FleetLevel = "unhealthy"
	FleetUnknown     FleetLevel = "unknown"
)

func FleetLevelRank(l FleetLevel) int {
	switch l {
	case FleetUnhealthy:
		return 4
	case FleetDegraded:
		return 3
	case FleetProgressing:
		return 2
	case FleetHealthy:
		return 1
	case FleetNeutral:
		return 0
	default:
		return -1
	}
}

func WorseFleetLevel(a, b FleetLevel) FleetLevel {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	if FleetLevelRank(b) > FleetLevelRank(a) {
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

// GradeWorkloadWithPods grades a supported workload object together with its
// active child Pods (already scoped to the active revision/Job).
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
		base = Workload(o, now)
		rollout = WorkloadRollout(o)
		hasRollout = true
		available = o.Status.AvailableReplicas
	case *appsv1.StatefulSet:
		base = Workload(o, now)
		rollout = WorkloadRollout(o)
		hasRollout = true
		available = max(o.Status.AvailableReplicas, o.Status.ReadyReplicas)
	case *appsv1.DaemonSet:
		base = Workload(o, now)
		rollout = WorkloadRollout(o)
		hasRollout = true
		available = max(o.Status.NumberAvailable, o.Status.NumberReady)
	case *appsv1.ReplicaSet:
		base = Workload(o, now)
		available = max(o.Status.AvailableReplicas, o.Status.ReadyReplicas)
	case *batchv1.Job:
		base = Workload(o, now)
		available = 0
	case *batchv1.CronJob:
		base = Workload(o, now)
		available = 0
	case *corev1.PersistentVolumeClaim:
		base = Workload(o, now)
		return verdictToFleetGrade(base, "")
	case *corev1.Pod:
		base = Pod(o, now)
		g := verdictToFleetGrade(base, "")
		if g.Level == FleetUnhealthy || g.Level == FleetDegraded {
			g.PodName = o.Name
		}
		return g
	case *unstructured.Unstructured:
		group := apiGroupFromVersion(o.GetAPIVersion())
		kind := o.GetKind()
		switch {
		case strings.EqualFold(group, "argoproj.io") && strings.EqualFold(kind, "Rollout"):
			rollout = WorkloadRollout(o)
			hasRollout = true
			available = max(rollout.Available, rollout.Ready)
			base = argoRolloutBaseVerdict(o, rollout)
		case strings.EqualFold(group, "flagger.app") && strings.EqualFold(kind, "Canary"):
			base = FlaggerCanary(o)
			return verdictToFleetGrade(base, "")
		case strings.EqualFold(group, "opentelemetry.io") && strings.EqualFold(kind, "OpenTelemetryCollector"):
			base = OpenTelemetryCollector(o)
			return verdictToFleetGrade(base, "")
		case (strings.EqualFold(group, "agents.x-k8s.io") && strings.EqualFold(kind, "Sandbox")) ||
			(strings.EqualFold(group, "extensions.agents.x-k8s.io") && strings.EqualFold(kind, "SandboxClaim")):
			base = AgentSandbox(o)
			return verdictToFleetGrade(base, "")
		default:
			return WorkloadGrade{Level: FleetUnknown}
		}
	default:
		return WorkloadGrade{Level: FleetUnknown}
	}

	var rolloutPhase RolloutPhase
	if hasRollout && rollout.Phase != "" && rollout.Phase != RolloutIdle {
		rolloutPhase = rollout.Phase
	}

	// (1) Controller unhealthy / degraded.
	if base.Level == LevelUnhealthy || base.Level == LevelDegraded {
		return WorkloadGrade{
			Level:        FleetLevel(base.Level),
			Reason:       base.Reason,
			Message:      base.Message,
			RolloutPhase: rolloutPhase,
		}
	}

	// (2) Fatal non-terminating child Pod failure -> unhealthy if available==0, else degraded.
	if podName, podReason, podMsg, fatal := worstFatalActivePod(activePods, now); fatal {
		lvl := FleetDegraded
		if available == 0 {
			lvl = FleetUnhealthy
		}
		return WorkloadGrade{
			Level:        lvl,
			Reason:       podReason,
			Message:      podMsg,
			PodName:      podName,
			RolloutPhase: rolloutPhase,
		}
	}

	// (3) Rollout stalled -> degraded / RolloutStalled.
	if hasRollout && rollout.Phase == RolloutStalled {
		return WorkloadGrade{
			Level:        FleetDegraded,
			Reason:       "RolloutStalled",
			Message:      rollout.Detail,
			RolloutPhase: rolloutPhase,
		}
	}

	// (4) Rollout applying | progressing | waiting -> progressing.
	if hasRollout {
		switch rollout.Phase {
		case RolloutApplying, RolloutProgressing, RolloutWaiting:
			return WorkloadGrade{
				Level:        FleetProgressing,
				Reason:       rollout.Label,
				Message:      rollout.Detail,
				RolloutPhase: rolloutPhase,
			}
		}
	}

	// (5) healthy, (6) neutral, (7) unknown.
	return verdictToFleetGrade(base, rolloutPhase)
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
		// Defer to step (2) child pod failure or step (3) RolloutStalled.
		return Verdict{Level: LevelNeutral, Reason: phase, Message: rollout.Detail}
	default:
		if rollout.Phase == RolloutIdle && rollout.Available >= rollout.Desired {
			return Verdict{Level: LevelHealthy}
		}
		return Verdict{Level: LevelUnknown}
	}
}

func verdictToFleetGrade(v Verdict, rolloutPhase RolloutPhase) WorkloadGrade {
	switch v.Level {
	case LevelHealthy:
		return WorkloadGrade{Level: FleetHealthy, Reason: v.Reason, Message: v.Message, RolloutPhase: rolloutPhase}
	case LevelNeutral:
		return WorkloadGrade{Level: FleetNeutral, Reason: v.Reason, Message: v.Message, RolloutPhase: rolloutPhase}
	case LevelDegraded:
		return WorkloadGrade{Level: FleetDegraded, Reason: v.Reason, Message: v.Message, RolloutPhase: rolloutPhase}
	case LevelUnhealthy:
		return WorkloadGrade{Level: FleetUnhealthy, Reason: v.Reason, Message: v.Message, RolloutPhase: rolloutPhase}
	default:
		return WorkloadGrade{Level: FleetUnknown, Reason: v.Reason, Message: v.Message, RolloutPhase: rolloutPhase}
	}
}

func worstFatalActivePod(pods []*corev1.Pod, now time.Time) (name, reason, message string, found bool) {
	for _, pod := range pods {
		if pod == nil || pod.DeletionTimestamp != nil {
			continue
		}
		r, msg, fatal := fatalPodFailure(pod, now)
		if !fatal {
			continue
		}
		if !found || pod.Name < name {
			name, reason, message, found = pod.Name, r, msg, true
		}
	}
	return name, reason, message, found
}

func fatalPodFailure(pod *corev1.Pod, now time.Time) (reason, message string, fatal bool) {
	for _, statuses := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
		for i := range statuses {
			cs := &statuses[i]
			if cs.State.Waiting != nil && isFatalWaitingReason(cs.State.Waiting.Reason) {
				return cs.State.Waiting.Reason, cs.State.Waiting.Message, true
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

func apiGroupFromVersion(apiVersion string) string {
	group, _, ok := strings.Cut(apiVersion, "/")
	if !ok {
		return ""
	}
	return group
}

// ActiveReplicaSetsForDeployment selects the ReplicaSet(s) representing the
// current revision plus any actively scaling surge ReplicaSet, excluding
// scaled-to-zero historical ReplicaSets.
func ActiveReplicaSetsForDeployment(dep *appsv1.Deployment, owned []*appsv1.ReplicaSet) []*appsv1.ReplicaSet {
	if dep == nil || len(owned) == 0 {
		return nil
	}
	currentRev := dep.Annotations["deployment.kubernetes.io/revision"]
	var active []*appsv1.ReplicaSet
	for _, rs := range owned {
		if rs == nil || rs.DeletionTimestamp != nil {
			continue
		}
		desired := specReplicas(rs.Spec.Replicas)
		matchesCurrent := currentRev != "" && rs.Annotations["deployment.kubernetes.io/revision"] == currentRev
		if matchesCurrent || desired > 0 {
			active = append(active, rs)
		}
	}
	if len(active) > 0 || currentRev != "" {
		return active
	}
	// When no revision annotation and all RS are scaled to zero, return none.
	return nil
}

// ActiveReplicaSetsForRollout selects the active ReplicaSet(s) for an
// argoproj.io/Rollout using status.currentPodHash, status.stableRS, or active
// desired replicas, excluding scaled-to-zero historical ReplicaSets.
func ActiveReplicaSetsForRollout(rollout *unstructured.Unstructured, owned []*appsv1.ReplicaSet) []*appsv1.ReplicaSet {
	if rollout == nil || len(owned) == 0 {
		return nil
	}
	currentHash, _, _ := unstructured.NestedString(rollout.Object, "status", "currentPodHash")
	stableHash, _, _ := unstructured.NestedString(rollout.Object, "status", "stableRS")
	var active []*appsv1.ReplicaSet
	for _, rs := range owned {
		if rs == nil || rs.DeletionTimestamp != nil {
			continue
		}
		hash := rs.Labels["rollouts-pod-template-hash"]
		desired := specReplicas(rs.Spec.Replicas)
		isCurrent := currentHash != "" && hash == currentHash
		isActiveStable := stableHash != "" && hash == stableHash && desired > 0
		if isCurrent || isActiveStable || desired > 0 {
			active = append(active, rs)
		}
	}
	return active
}

// ActiveOrLatestJobsForCronJob returns all currently active owned Jobs, or if
// none are active, the single most recently created owned Job.
func ActiveOrLatestJobsForCronJob(cj *batchv1.CronJob, owned []*batchv1.Job) []*batchv1.Job {
	if cj == nil || len(owned) == 0 {
		return nil
	}
	activeUIDs := make(map[string]bool, len(cj.Status.Active))
	for _, ref := range cj.Status.Active {
		if ref.UID != "" {
			activeUIDs[string(ref.UID)] = true
		}
	}
	var active []*batchv1.Job
	for _, j := range owned {
		if j == nil || j.DeletionTimestamp != nil {
			continue
		}
		if j.Status.Active > 0 || (j.UID != "" && activeUIDs[string(j.UID)]) {
			active = append(active, j)
		}
	}
	if len(active) > 0 {
		return active
	}
	var latest *batchv1.Job
	for _, j := range owned {
		if j == nil || j.DeletionTimestamp != nil {
			continue
		}
		if latest == nil || compareJobNewestFirst(j, latest) < 0 {
			latest = j
		}
	}
	if latest == nil {
		return nil
	}
	return []*batchv1.Job{latest}
}

func compareJobNewestFirst(a, b *batchv1.Job) int {
	if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
		if a.CreationTimestamp.After(b.CreationTimestamp.Time) {
			return -1
		}
		return 1
	}
	if a.Name != b.Name {
		if a.Name > b.Name {
			return -1
		}
		return 1
	}
	return cmp.Compare(string(a.UID), string(b.UID))
}

// RollupMemberRef uniquely identifies a spoke workload for deduplicated fleet
// health rollups.
type RollupMemberRef struct {
	ClusterID string `json:"clusterId,omitempty"`
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	UID       string `json:"uid,omitempty"`
}

type RollupMemberClaim struct {
	ClaimID     string           `json:"claimId"`
	Source      string           `json:"source"`
	Attribution ClaimAttribution `json:"attribution"`
}

type RollupMember struct {
	Ref             RollupMemberRef     `json:"ref"`
	KindClass       KindClass           `json:"kindClass"`
	CollectionState string              `json:"collectionState"`
	Exists          bool                `json:"exists"`
	Level           FleetLevel          `json:"level,omitempty"`
	Reason          string              `json:"reason,omitempty"`
	PodName         string              `json:"podName,omitempty"`
	RolloutPhase    RolloutPhase        `json:"rolloutPhase,omitempty"`
	Claims          []RollupMemberClaim `json:"claims"`
}

type WorstWorkload struct {
	Group     string     `json:"group"`
	Kind      string     `json:"kind"`
	Namespace string     `json:"namespace,omitempty"`
	Name      string     `json:"name"`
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

type rollupDedupKey struct {
	clusterID string
	group     string
	kind      string
	namespace string
	name      string
	uid       string
}

func memberDedupKey(ref RollupMemberRef) rollupDedupKey {
	return rollupDedupKey{
		clusterID: ref.ClusterID,
		group:     ref.Group,
		kind:      ref.Kind,
		namespace: ref.Namespace,
		name:      ref.Name,
		uid:       ref.UID,
	}
}

func formatGroupKind(group, kind string) string {
	if group == "" {
		return kind
	}
	return group + "/" + kind
}

// RollupFleetHealth folds caller-authorized workload members by distinct spoke
// workload identity across direct refs and Helm claims, keeping observed level
// independent of coverage and separating bound, unverified, and contradictory
// claim attribution.
func RollupFleetHealth(members []RollupMember, fallbackUnknownReason string) FleetHealthRollup {
	type foldedMember struct {
		member        RollupMember
		hasBound      bool
		hasUnverified bool
		hasConflict   bool
	}

	byKey := make(map[rollupDedupKey]*foldedMember, len(members))
	var order []rollupDedupKey
	for _, m := range members {
		key := memberDedupKey(m.Ref)
		entry := byKey[key]
		if entry == nil {
			entry = &foldedMember{member: m}
			byKey[key] = entry
			order = append(order, key)
		} else {
			if FleetLevelRank(m.Level) > FleetLevelRank(entry.member.Level) {
				entry.member.Level = m.Level
				entry.member.Reason = m.Reason
				entry.member.PodName = m.PodName
				entry.member.RolloutPhase = m.RolloutPhase
			}
		}
		for _, c := range m.Claims {
			switch c.Attribution {
			case ClaimBound:
				entry.hasBound = true
			case ClaimUnverified:
				entry.hasUnverified = true
			case ClaimContradictory:
				entry.hasConflict = true
			}
		}
	}

	var out FleetHealthRollup
	notGradedKindSet := map[string]bool{}
	var unverified UnverifiedHealthRollup
	hasUnverifiedChecked := false

	for _, key := range order {
		entry := byKey[key]
		m := entry.member
		if m.KindClass == KindClassNonWorkload {
			continue
		}

		// Bound claims count toward confirmed delivery health.
		if entry.hasBound {
			if m.KindClass == KindClassUngraded {
				out.NotGraded++
				notGradedKindSet[formatGroupKind(m.Ref.Group, m.Ref.Kind)] = true
				continue
			}
			lvl, reason := effectiveMemberLevel(m)
			if lvl == "" || lvl == FleetUnknown {
				continue
			}
			out.Checked++
			if lvl == FleetUnhealthy || lvl == FleetDegraded {
				out.NotHealthy++
			}
			if lvl == FleetNeutral {
				out.Neutral++
			}
			out.Level = WorseFleetLevel(out.Level, lvl)
			if lvl == FleetUnhealthy || lvl == FleetDegraded || lvl == FleetProgressing {
				cand := WorstWorkload{
					Group:     m.Ref.Group,
					Kind:      m.Ref.Kind,
					Namespace: m.Ref.Namespace,
					Name:      m.Ref.Name,
					UID:       m.Ref.UID,
					Level:     lvl,
					Reason:    reason,
					PodName:   m.PodName,
					ClusterID: m.Ref.ClusterID,
				}
				if out.Worst == nil || worseWorkloadFirst(cand, *out.Worst) < 0 {
					c := cand
					out.Worst = &c
				}
			}
			continue
		}

		if entry.hasUnverified {
			if m.KindClass == KindClassUngraded {
				continue
			}
			lvl, reason := effectiveMemberLevel(m)
			if lvl != "" && lvl != FleetUnknown {
				hasUnverifiedChecked = true
				unverified.Checked++
				if lvl == FleetUnhealthy || lvl == FleetDegraded {
					unverified.NotHealthy++
				}
				if lvl == FleetNeutral {
					unverified.Neutral++
				}
				unverified.Level = WorseFleetLevel(unverified.Level, lvl)
				if lvl == FleetUnhealthy || lvl == FleetDegraded || lvl == FleetProgressing {
					cand := WorstWorkload{
						Group:     m.Ref.Group,
						Kind:      m.Ref.Kind,
						Namespace: m.Ref.Namespace,
						Name:      m.Ref.Name,
						UID:       m.Ref.UID,
						Level:     lvl,
						Reason:    reason,
						PodName:   m.PodName,
						ClusterID: m.Ref.ClusterID,
					}
					if unverified.Worst == nil || worseWorkloadFirst(cand, *unverified.Worst) < 0 {
						c := cand
						unverified.Worst = &c
					}
				}
			}
		}

		if entry.hasConflict {
			out.AttributionConflicts++
		}
	}

	if len(notGradedKindSet) > 0 {
		out.NotGradedKinds = make([]string, 0, len(notGradedKindSet))
		for k := range notGradedKindSet {
			out.NotGradedKinds = append(out.NotGradedKinds, k)
		}
		slices.Sort(out.NotGradedKinds)
	}
	if hasUnverifiedChecked {
		u := unverified
		out.UnverifiedHealth = &u
	}

	if out.Checked == 0 {
		out.Level = FleetUnknown
		switch {
		case fallbackUnknownReason != "":
			out.UnknownReason = fallbackUnknownReason
		case hasUnverifiedChecked || out.AttributionConflicts > 0:
			out.UnknownReason = "unverified_attribution"
		case out.NotGraded > 0:
			out.UnknownReason = "not_graded"
		default:
			out.UnknownReason = "not_graded"
		}
	}

	return out
}

func effectiveMemberLevel(m RollupMember) (FleetLevel, string) {
	if !m.Exists {
		if m.CollectionState == "synced" && m.KindClass == KindClassWorkload {
			reason := m.Reason
			if reason == "" {
				reason = "Missing"
			}
			return FleetUnhealthy, reason
		}
		return FleetUnknown, ""
	}
	return m.Level, m.Reason
}

func worseWorkloadFirst(a, b WorstWorkload) int {
	ra, rb := FleetLevelRank(a.Level), FleetLevelRank(b.Level)
	if ra != rb {
		if ra > rb {
			return -1
		}
		return 1
	}
	return cmp.Or(
		cmp.Compare(a.Kind, b.Kind),
		cmp.Compare(a.Namespace, b.Namespace),
		cmp.Compare(a.Name, b.Name),
		cmp.Compare(a.UID, b.UID),
		cmp.Compare(a.ClusterID, b.ClusterID),
	)
}

// ParseDeploymentRevision parses the deployment.kubernetes.io/revision
// annotation when numeric, returning 0 otherwise.
func ParseDeploymentRevision(ann map[string]string) int64 {
	if ann == nil {
		return 0
	}
	n, err := strconv.ParseInt(ann["deployment.kubernetes.io/revision"], 10, 64)
	if err != nil {
		return 0
	}
	return n
}
