package health

import (
	"cmp"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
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

// fleetLevelRank ranks observed health levels from best to worst.
func fleetLevelRank(l FleetLevel) int {
	if r, ok := fleetLevelRanks[l]; ok {
		return r
	}
	return -1
}

// worseFleetLevel returns the less healthy of two observed levels.
func worseFleetLevel(a, b FleetLevel) FleetLevel {
	if a == "" || (b != "" && fleetLevelRank(b) > fleetLevelRank(a)) {
		return b
	}
	return a
}

// WorkloadGrade carries a workload verdict and the evidence used to explain it.
type WorkloadGrade struct {
	Level   FleetLevel
	Reason  string
	podName string
}

func verdictGrade(v Verdict) WorkloadGrade {
	lvl := FleetLevel(v.Level)
	if _, ok := fleetLevelRanks[lvl]; !ok {
		lvl = FleetUnknown
	}
	return WorkloadGrade{Level: lvl, Reason: v.Reason}
}

// GradeWorkloadWithPods grades a workload using its state and active pod evidence.
func GradeWorkloadWithPods(obj any, activePods []*corev1.Pod, now time.Time) WorkloadGrade {
	if obj == nil {
		return WorkloadGrade{Level: FleetUnknown}
	}
	var base Verdict
	var rollout WorkloadRolloutActivity
	var hasRollout bool
	var available int32

	var isJob bool
	switch o := obj.(type) {
	case *appsv1.Deployment:
		base, rollout, hasRollout, available = Workload(o, now), WorkloadRollout(o), true, o.Status.AvailableReplicas
	case *appsv1.StatefulSet:
		base, rollout, hasRollout, available = Workload(o, now), WorkloadRollout(o), true, o.Status.AvailableReplicas
	case *appsv1.DaemonSet:
		base, rollout, hasRollout, available = Workload(o, now), WorkloadRollout(o), true, o.Status.NumberAvailable
	case *batchv1.Job:
		base, isJob = Workload(o, now), true
	case *batchv1.CronJob:
		base = Workload(o, now)
	case *unstructured.Unstructured:
		group, kind := resourceid.GroupFromAPIVersion(o.GetAPIVersion()), o.GetKind()
		if !strings.EqualFold(group, "argoproj.io") || !strings.EqualFold(kind, "Rollout") {
			return WorkloadGrade{Level: FleetUnknown}
		}
		rollout, hasRollout = WorkloadRollout(o), true
		available, base = rollout.Available, argoRolloutBaseVerdict(o, rollout)
	default:
		return WorkloadGrade{Level: FleetUnknown}
	}

	if base.Level == LevelUnhealthy || base.Level == LevelDegraded {
		g := verdictGrade(base)
		if isJob && base.Level == LevelUnhealthy {
			if podName, podReason, fatal := worstFatalPod(activePods, now, true); fatal {
				g.podName = podName
				if podReason != "" {
					g.Reason = podReason
				}
			}
		}
		return g
	}
	// Leftover Pods and rollout conditions say nothing about a workload meant to have no Pods.
	if base.Level == LevelNeutral && (base.Reason == "ScaledToZero" || isJob && base.Reason == "Completed") {
		return verdictGrade(base)
	}
	if podName, podReason, fatal := worstFatalPod(activePods, now, false); fatal {
		lvl := FleetDegraded
		if available == 0 {
			lvl = FleetUnhealthy
		}
		return WorkloadGrade{Level: lvl, Reason: podReason, podName: podName}
	}
	if isJob && base.Level == LevelNeutral && base.Reason == "Running" {
		return WorkloadGrade{Level: FleetProgressing, Reason: "Running"}
	}
	if hasRollout {
		switch rollout.Phase {
		case RolloutStalled:
			return WorkloadGrade{Level: FleetDegraded, Reason: "RolloutStalled"}
		case RolloutApplying, RolloutProgressing, RolloutWaiting:
			return WorkloadGrade{Level: FleetProgressing, Reason: rollout.Label}
		}
	}
	return verdictGrade(base)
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
		return Verdict{Level: LevelNeutral, Reason: "Paused"}
	case "progressing":
		return Verdict{Level: LevelNeutral, Reason: "Progressing"}
	case "degraded", "error", "failed", "aborted":
		// Defer to active child Pod failure or RolloutStalled so Pod causes surface directly.
		return Verdict{Level: LevelNeutral, Reason: phase}
	default:
		if rollout.Phase == RolloutIdle && rollout.Available >= rollout.Desired {
			return Verdict{Level: LevelHealthy}
		}
		return Verdict{Level: LevelUnknown}
	}
}

// GradeCronJobWithJobs grades a CronJob by evaluating each selected active or
// latest Job's terminal status before considering its Pods, so retained failed
// attempts from a retried-and-succeeded Job do not degrade the CronJob.
func GradeCronJobWithJobs(cj *batchv1.CronJob, selectedJobs []*batchv1.Job, podsByJob map[types.UID][]*corev1.Pod, now time.Time) WorkloadGrade {
	if cj == nil {
		return WorkloadGrade{Level: FleetUnknown}
	}
	base := verdictGrade(Workload(cj, now))
	var worst *WorkloadGrade
	for _, j := range selectedJobs {
		if j == nil {
			continue
		}
		jg := GradeWorkloadWithPods(j, podsByJob[j.UID], now)
		if jg.Level != FleetUnhealthy && jg.Level != FleetDegraded {
			continue
		}
		if worst == nil ||
			fleetLevelRank(jg.Level) > fleetLevelRank(worst.Level) ||
			(jg.Level == worst.Level && jg.podName < worst.podName) {
			cp := jg
			worst = &cp
		}
	}
	if worst != nil && fleetLevelRank(worst.Level) > fleetLevelRank(base.Level) {
		return *worst
	}
	return base
}

func worstFatalPod(pods []*corev1.Pod, now time.Time, includeFailedPhase bool) (name, reason string, found bool) {
	for _, pod := range pods {
		if pod == nil || pod.DeletionTimestamp != nil {
			continue
		}
		if pod.Status.Phase == corev1.PodSucceeded {
			continue
		}
		if !includeFailedPhase && pod.Status.Phase == corev1.PodFailed {
			continue
		}
		r, fatal := fatalPodFailure(pod, now)
		if fatal && (!found || pod.Name < name) {
			name, reason, found = pod.Name, r, true
		}
	}
	return
}

func fatalPodFailure(pod *corev1.Pod, now time.Time) (string, bool) {
	for _, statuses := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
		for i := range statuses {
			if w := statuses[i].State.Waiting; w != nil && isFatalWaitingReason(w.Reason) {
				return w.Reason, true
			}
		}
	}
	if podHasActiveOOMKilled(pod, now) {
		return "OOMKilled", true
	}
	if podStableCrashLoopLevel(pod, now) == LevelUnhealthy {
		return reasonCrashLoop, true
	}
	if pod.Status.Phase == corev1.PodFailed {
		r := PodProblemReason(pod, now)
		if r == "" {
			r = string(corev1.PodFailed)
		}
		return r, true
	}
	return "", false
}

// IsControlledBy excludes non-controller dependents returned by OwnerUIDIndex.
func IsControlledBy(obj metav1.Object, ownerUID types.UID, ownerKind string) bool {
	if obj == nil || ownerUID == "" {
		return false
	}
	ctrl := metav1.GetControllerOfNoCopy(obj)
	return ctrl != nil && ctrl.UID == ownerUID && (ownerKind == "" || ctrl.Kind == ownerKind)
}

// ActiveOrLatestJobsForCronJob selects active Jobs, or the most recent finished Job.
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
