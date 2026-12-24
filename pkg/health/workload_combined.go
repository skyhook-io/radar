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

// WorkloadGrade is a workload's health level, a short reason when there is one,
// and whether it is still progressing.
type WorkloadGrade struct {
	Level  Level
	Reason string
	// Progressing marks a workload that is rolling out, starting or running to
	// completion with nothing wrong found. Never set on a degraded or unhealthy one.
	Progressing bool
}

func verdictGrade(v Verdict) WorkloadGrade {
	return WorkloadGrade{Level: v.Level, Reason: v.Reason}
}

func isImpaired(l Level) bool { return l == LevelDegraded || l == LevelUnhealthy }

// GradeWorkloadWithPods grades a Deployment, StatefulSet, DaemonSet, Job or Argo
// Rollout from its status and its Pods, nil when they couldn't be read. Include
// terminating and failed Pods: they explain an upgrade waiting for its old Pods
// and a failed Job. A CronJob's Pods are ignored; use GradeCronJobWithJobs.
//
// Without a cause, a replica shortfall is what a normal install, scale-up or
// rolling update looks like too. A failing Pod, rejected Pods or a stalled rollout
// decides first; then the shortfall is forgiven only while the workload is new, or
// its Pods are starting or waiting out minReadySeconds.
func GradeWorkloadWithPods(obj any, pods []*corev1.Pod, now time.Time) WorkloadGrade {
	base := Workload(obj, now)
	rollout := WorkloadRollout(obj)
	available, rollingOut := rollout.Available, rollout.Active
	controllerFailure := ""
	var created time.Time
	var minReady int32
	switch o := obj.(type) {
	case *batchv1.CronJob:
		return verdictGrade(base)
	case *batchv1.Job:
		return gradeJob(o, base, pods, now)
	case *appsv1.Deployment:
		created, minReady = o.CreationTimestamp.Time, o.Spec.MinReadySeconds
		if rollout.Phase != RolloutApplying {
			for _, c := range o.Status.Conditions {
				switch {
				case c.Status != corev1.ConditionTrue:
				case c.Type == appsv1.DeploymentReplicaFailure:
					controllerFailure = cmp.Or(c.Reason, string(c.Type))
				// Still set after every replica is updated, until they are available.
				case c.Type == appsv1.DeploymentProgressing && (c.Reason == "ReplicaSetUpdated" || c.Reason == "NewReplicaSetCreated"):
					rollingOut = true
				}
			}
		}
	case *appsv1.StatefulSet:
		created, minReady, available = o.CreationTimestamp.Time, o.Spec.MinReadySeconds, o.Status.AvailableReplicas
	case *appsv1.DaemonSet:
		created, minReady = o.CreationTimestamp.Time, o.Spec.MinReadySeconds
		if o.Status.ObservedGeneration == 0 && o.Generation > 0 {
			// No desired count yet, which is not a count of zero.
			base = Verdict{Level: LevelUnhealthy, Reason: "NoneReady"}
		}
	case *unstructured.Unstructured:
		group, kind := resourceid.GroupFromAPIVersion(o.GetAPIVersion()), o.GetKind()
		if !strings.EqualFold(group, "argoproj.io") || !strings.EqualFold(kind, "Rollout") {
			return WorkloadGrade{Level: LevelUnknown}
		}
		base, created = argoRolloutBaseVerdict(o, rollout), o.GetCreationTimestamp().Time
		minReady = nestedInt32(o.Object, "spec", "minReadySeconds")
		controllerFailure = argoReplicaFailureReason(o, rollout)
	default:
		return WorkloadGrade{Level: LevelUnknown}
	}

	// Leftover Pods and rollout conditions say nothing about a workload meant to have no Pods.
	if base.Reason == "ScaledToZero" {
		return verdictGrade(base)
	}
	impaired := base.Level
	if !isImpaired(impaired) {
		impaired = LevelDegraded
		if available == 0 {
			impaired = LevelUnhealthy
		}
	}
	if reason := fatalPodReason(pods, now, false); reason != "" {
		return WorkloadGrade{Level: impaired, Reason: reason}
	}
	if controllerFailure != "" {
		return WorkloadGrade{Level: impaired, Reason: controllerFailure}
	}
	if rollout.Phase == RolloutStalled {
		return WorkloadGrade{Level: impaired, Reason: "RolloutStalled"}
	}
	if isImpaired(base.Level) {
		// Nothing available on an older workload that isn't rolling out is an outage, however new its Pods are.
		isNew := now.Sub(created) <= PodStartupGrace
		if isNew || (available > 0 || rollingOut) && podsStarting(pods, rollingOut, time.Duration(minReady)*time.Second, now) {
			return WorkloadGrade{Level: LevelNeutral, Reason: "Starting", Progressing: true}
		}
		return verdictGrade(base)
	}
	grade := verdictGrade(base)
	if !rollout.Manual {
		switch rollout.Phase {
		case RolloutApplying, RolloutProgressing, RolloutWaiting:
			grade.Progressing = true
		}
	}
	return grade
}

func argoReplicaFailureReason(r *unstructured.Unstructured, rollout WorkloadRolloutActivity) string {
	// Argo can still inherit a failure from an older ReplicaSet after recovery.
	if rollout.Phase == RolloutApplying || (rollout.Updated >= rollout.Desired && rollout.Available >= rollout.Desired) {
		return ""
	}
	conditions, _, _ := unstructured.NestedSlice(r.Object, "status", "conditions")
	for _, raw := range conditions {
		condition, _ := raw.(map[string]any)
		if condition["type"] == string(appsv1.DeploymentReplicaFailure) && condition["status"] == string(corev1.ConditionTrue) {
			reason, _ := condition["reason"].(string)
			return cmp.Or(reason, string(appsv1.DeploymentReplicaFailure))
		}
	}
	return ""
}

func gradeJob(job *batchv1.Job, base Verdict, pods []*corev1.Pod, now time.Time) WorkloadGrade {
	grade := verdictGrade(base)
	if base.Level == LevelDegraded || base.Reason == "Completed" {
		return grade
	}
	// Failure is the controller's call: until it gives up, failed attempts are retried.
	failure := ""
	for _, c := range job.Status.Conditions {
		if c.Status == corev1.ConditionTrue && (c.Type == batchv1.JobFailed || c.Type == batchv1.JobFailureTarget) {
			failure = cmp.Or(c.Reason, "Failed")
		}
	}
	if reason := fatalPodReason(pods, now, failure != ""); reason != "" {
		return WorkloadGrade{Level: LevelUnhealthy, Reason: reason}
	}
	if failure != "" {
		return WorkloadGrade{Level: LevelUnhealthy, Reason: failure}
	}
	switch {
	case base.Reason == "Suspended":
		return grade
	case job.Spec.Parallelism != nil && *job.Spec.Parallelism == 0:
		return WorkloadGrade{Level: LevelNeutral, Reason: "Paused"}
	case !job.Status.StartTime.IsZero() && !JobHasTerminalState(job):
		if reason := jobPodStartupReason(pods, now); reason != "" {
			return WorkloadGrade{Level: LevelDegraded, Reason: reason}
		}
		if jobWaitingTooLongForPod(job, pods, now) {
			return WorkloadGrade{Level: LevelDegraded, Reason: "NoActivePods"}
		}
	}
	switch {
	case base.Level != LevelUnhealthy && base.Level != LevelUnknown:
	case job.Status.Failed > 0:
		return WorkloadGrade{Level: LevelNeutral, Reason: "Retrying", Progressing: true}
	case job.Status.Succeeded > 0:
		return WorkloadGrade{Level: LevelNeutral, Reason: "Running", Progressing: true}
	case now.Sub(job.CreationTimestamp.Time) <= PodStartupGrace:
		return WorkloadGrade{Level: LevelNeutral, Reason: "Starting", Progressing: true}
	}
	grade.Progressing = base.Reason == "Running"
	return grade
}

func jobPodStartupReason(pods []*corev1.Pod, now time.Time) string {
	name, reason := "", ""
	for _, pod := range pods {
		if pod == nil || pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodPending || pod.Spec.NodeName == "" ||
			(reason != "" && pod.Name >= name) {
			continue
		}
		if slices.ContainsFunc(pod.Status.InitContainerStatuses, func(c corev1.ContainerStatus) bool {
			return c.State.Running != nil && (c.Started == nil || !*c.Started || !restartableInitContainer(pod, c.Name))
		}) {
			continue
		}
		waitStart := latestContainerFinish(pod.CreationTimestamp.Time, pod.Status.InitContainerStatuses)
		// Volumes are mounted by then, so a waiting container is only pulling its image.
		sandboxReady := false
		for _, c := range pod.Status.Conditions {
			switch {
			case c.Status != corev1.ConditionTrue:
			case c.Type == corev1.PodReadyToStartContainers:
				sandboxReady = true
			case (c.Type == corev1.PodScheduled || c.Type == corev1.PodInitialized) && c.LastTransitionTime.After(waitStart):
				waitStart = c.LastTransitionTime.Time
			}
		}
		if now.Sub(waitStart) <= PodStartupGrace {
			continue
		}
		if verdict := Pod(pod, now); verdict.Level == LevelDegraded && !(sandboxReady && (verdict.Reason == "ContainerCreating" || verdict.Reason == "PodInitializing")) {
			name, reason = pod.Name, verdict.Reason
		}
	}
	return reason
}

// Leave room for reconciliation after the Kubernetes Job controller's 10-minute Pod retry cap.
const jobPodCreationGrace = 15 * time.Minute

func jobWaitingTooLongForPod(job *batchv1.Job, pods []*corev1.Pod, now time.Time) bool {
	if job.Status.Active > 0 || job.Status.Terminating != nil && *job.Status.Terminating > 0 {
		return false
	}
	lastActivity := job.Status.StartTime.Time
	var finished int64
	for _, pod := range pods {
		if pod == nil {
			continue
		}
		if pod.Status.Phase != corev1.PodFailed && pod.Status.Phase != corev1.PodSucceeded {
			return false
		}
		finished++
		if pod.CreationTimestamp.After(lastActivity) {
			lastActivity = pod.CreationTimestamp.Time
		}
		for _, c := range pod.Status.Conditions {
			if c.LastTransitionTime.After(lastActivity) {
				lastActivity = c.LastTransitionTime.Time
			}
		}
		lastActivity = latestContainerFinish(lastActivity, pod.Status.ContainerStatuses, pod.Status.InitContainerStatuses, pod.Status.EphemeralContainerStatuses)
	}
	return finished >= int64(job.Status.Succeeded)+int64(job.Status.Failed) && now.Sub(lastActivity) > jobPodCreationGrace
}

func latestContainerFinish(latest time.Time, groups ...[]corev1.ContainerStatus) time.Time {
	for _, statuses := range groups {
		for _, c := range statuses {
			for _, term := range []*corev1.ContainerStateTerminated{c.State.Terminated, c.LastTerminationState.Terminated} {
				if term != nil && term.FinishedAt.After(latest) {
					latest = term.FinishedAt.Time
				}
			}
		}
	}
	return latest
}

// justReady is how long after a Pod counts as available its workload's status may
// still leave it out.
const justReady = time.Minute

// podsStarting reports whether new Pods can account for a replica shortfall: at
// least one is inside the startup grace, or ready but not yet available for
// minReady, and none is unready past the grace. During a rollout a Pod on its way
// out counts too, since its replacement waits for it.
func podsStarting(pods []*corev1.Pod, rollingOut bool, minReady time.Duration, now time.Time) bool {
	starting := false
	for _, pod := range pods {
		if pod == nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		if pod.DeletionTimestamp != nil {
			starting = starting || rollingOut && !IsStuckTerminating(pod, now)
			continue
		}
		ready := slices.IndexFunc(pod.Status.Conditions, func(c corev1.PodCondition) bool {
			return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
		})
		switch {
		case ready >= 0:
			starting = starting || now.Sub(pod.Status.Conditions[ready].LastTransitionTime.Time) <= minReady+justReady
		case now.Sub(pod.CreationTimestamp.Time) > PodStartupGrace:
			return false
		default:
			starting = true
		}
	}
	return starting
}

func argoRolloutBaseVerdict(r *unstructured.Unstructured, rollout WorkloadRolloutActivity) Verdict {
	if rollout.Desired == 0 {
		return Verdict{Level: LevelNeutral, Reason: "ScaledToZero"}
	}
	phase, _, _ := unstructured.NestedString(r.Object, "status", "phase")
	switch strings.ToLower(phase) {
	case "degraded", "error", "failed", "aborted":
		// Defer to active child Pod failure or RolloutStalled so Pod causes surface directly.
		return Verdict{Level: LevelNeutral, Reason: phase}
	}
	// With no phase the controller has never acted, so there is no lag to forgive.
	converging := phase != "" && rollout.Phase == RolloutApplying
	return replicaVerdict(rollout.Desired, rollout.Available, rollout.Available, true, converging)
}

// GradeCronJobWithJobs grades a CronJob by its own status and the Jobs that
// ActiveOrLatestJobsForCronJob selected, whichever is worse. Failed attempts of a
// Job that went on to succeed don't count, nor does a failed Job when a later run
// succeeded. A suspended CronJob is graded only by Jobs still running: nothing
// will replace an old failure.
func GradeCronJobWithJobs(cj *batchv1.CronJob, selectedJobs []*batchv1.Job, podsByJob map[types.UID][]*corev1.Pod, now time.Time) WorkloadGrade {
	if cj == nil {
		return WorkloadGrade{Level: LevelUnknown}
	}
	base := verdictGrade(Workload(cj, now))
	worst := base
	for _, j := range selectedJobs {
		if j == nil || j.Status.Active == 0 && (base.Reason == "Suspended" || laterRunSucceeded(cj, j)) {
			continue
		}
		if grade := GradeWorkloadWithPods(j, podsByJob[j.UID], now); isImpaired(grade.Level) && Rank(grade.Level) > Rank(worst.Level) {
			worst = grade
		}
	}
	return worst
}

// laterRunSucceeded reports whether a run scheduled after job succeeded, which
// history limits can leave as the only trace of a newer Job.
func laterRunSucceeded(cj *batchv1.CronJob, job *batchv1.Job) bool {
	scheduled, succeeded := cj.Status.LastScheduleTime, cj.Status.LastSuccessfulTime
	return scheduled != nil && succeeded != nil &&
		scheduled.After(job.CreationTimestamp.Time) && !succeeded.Before(scheduled)
}

// fatalPodReason returns the failure of the first failing Pod by name, or "".
func fatalPodReason(pods []*corev1.Pod, now time.Time, includeFailedPhase bool) string {
	name, reason := "", ""
	for _, pod := range pods {
		if pod == nil || pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodSucceeded ||
			!includeFailedPhase && pod.Status.Phase == corev1.PodFailed {
			continue
		}
		if r, fatal := fatalPodFailure(pod, now); fatal && (reason == "" || pod.Name < name) {
			name, reason = pod.Name, r
		}
	}
	return reason
}

func fatalPodFailure(pod *corev1.Pod, now time.Time) (string, bool) {
	if PodCannotSchedule(pod, now) {
		return corev1.PodReasonUnschedulable, true
	}
	if _, reason, _ := PodBlockingReason(pod); reason != "" {
		return reason, true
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

// ActiveOrLatestJobsForCronJob selects the Jobs that have active Pods or that the
// CronJob lists as active, or the newest Job when there are none.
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
		if j == nil || j.DeletionTimestamp != nil || (cj.UID != "" && !metav1.IsControlledBy(j, cj)) {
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
