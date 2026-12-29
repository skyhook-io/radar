package k8s

import (
	"fmt"
	"sort"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/duration"

	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/k8score"
)

type startupProbeWait struct {
	podName           string
	containerName     string
	hasReadinessProbe bool
	restartCount      int32
	elapsed           time.Duration
	hasElapsed        bool
	window            time.Duration
}

func deploymentStartupProbeReads(namespace string) []issuesapi.EvidenceRead {
	return []issuesapi.EvidenceRead{
		{Group: "apps", Resource: "replicasets", Namespace: namespace, Verb: "get", Exact: true},
		{Resource: "pods", Namespace: namespace, Verb: "list", Exact: true},
	}
}

// applyDeploymentStartupProbeDiagnosis enriches a Deployment's availability or
// Rollout stuck detection when every live unready Pod of its current ReplicaSet
// is running and waiting exclusively on container startupProbes. The enriched
// fields are gated behind exact ReplicaSet and Pod reads, preserving the
// existing Deployment-level detection (and onset) as the degraded form.
func applyDeploymentStartupProbeDiagnosis(
	cache *ResourceCache,
	d *appsv1.Deployment,
	det *Detection,
	now time.Time,
	deadlineExceeded bool,
	degradedMessage string,
) bool {
	cause, action, ok := deploymentStartupProbeDiagnosis(cache, d, now, deadlineExceeded)
	if !ok {
		return false
	}
	degraded := &issuesapi.DegradedFinding{
		Message:          degradedMessage,
		Cause:            det.Cause,
		Action:           det.Action,
		KeepSubjectOnset: true,
	}
	det.Cause = cause
	det.Action = action
	det.RequiredReads = deploymentStartupProbeReads(d.Namespace)
	det.Degraded = degraded
	return true
}

func deploymentStartupProbeDiagnosis(cache *ResourceCache, d *appsv1.Deployment, now time.Time, deadlineExceeded bool) (cause, action string, ok bool) {
	if cache == nil || d == nil || d.UID == "" || d.Generation == 0 ||
		d.Status.ObservedGeneration != d.Generation || d.DeletionTimestamp != nil || d.Spec.Paused {
		return "", "", false
	}
	if !deadlineExceeded && d.Status.UpdatedReplicas != d.Status.Replicas {
		// During a rolling update before the progress deadline, an availability
		// drop can come from an older ReplicaSet's pod rather than the current
		// ReplicaSet's starting surge pod.
		return "", "", false
	}
	revStr := d.Annotations[deploymentRevisionAnnotation]
	if revStr == "" {
		return "", "", false
	}
	rsObjs, ok := cache.ReadableDependents(k8score.ReplicaSets, []string{d.Namespace}, string(d.UID))
	if !ok {
		return "", "", false
	}
	var currentRS *appsv1.ReplicaSet
	for _, obj := range rsObjs {
		rs, isRS := obj.(*appsv1.ReplicaSet)
		if !isRS || rs == nil || rs.DeletionTimestamp != nil {
			continue
		}
		if !ControllerMatchesIdentity(metav1.GetControllerOf(rs), "Deployment", d.Name, "apps", d.UID) {
			continue
		}
		if rsRev, present, valid := parseReplicaSetRevision(rs); !present || !valid || fmt.Sprintf("%d", rsRev) != revStr {
			continue
		}
		if currentRS != nil {
			return "", "", false
		}
		currentRS = rs
	}
	if currentRS == nil {
		return "", "", false
	}

	podObjs, ok := cache.ReadableDependents(k8score.Pods, []string{d.Namespace}, string(currentRS.UID))
	if !ok {
		return "", "", false
	}
	var unreadyPods []*corev1.Pod
	for _, obj := range podObjs {
		pod, isPod := obj.(*corev1.Pod)
		if !isPod || pod == nil || pod.DeletionTimestamp != nil || isTerminalPod(pod) {
			continue
		}
		if !ControllerMatchesIdentity(metav1.GetControllerOf(pod), "ReplicaSet", currentRS.Name, "apps", currentRS.UID) {
			continue
		}
		if isPodReadyForProblem(pod) {
			continue
		}
		unreadyPods = append(unreadyPods, pod)
	}
	if len(unreadyPods) == 0 {
		return "", "", false
	}
	sort.Slice(unreadyPods, func(i, j int) bool { return unreadyPods[i].Name < unreadyPods[j].Name })

	var waits []startupProbeWait
	for _, pod := range unreadyPods {
		podWaits, valid := podWaitingOnlyOnStartupProbes(pod, now)
		if !valid {
			return "", "", false
		}
		waits = append(waits, podWaits...)
	}
	if len(waits) == 0 {
		return "", "", false
	}

	return formatStartupProbeDiagnosis(len(unreadyPods), waits, deadlineExceeded)
}

func podWaitingOnlyOnStartupProbes(pod *corev1.Pod, now time.Time) ([]startupProbeWait, bool) {
	if pod.Status.Phase != corev1.PodRunning || len(pod.Spec.Containers) == 0 {
		return nil, false
	}
	if health.PodHasActiveOOMKilled(pod, now) || len(health.ActiveCrashLoopContainerStatuses(pod, now)) > 0 {
		return nil, false
	}
	if !initContainersAllSatisfied(pod) || !readinessGatesAllTrue(pod) {
		return nil, false
	}

	statusByName := make(map[string]*corev1.ContainerStatus, len(pod.Status.ContainerStatuses))
	for i := range pod.Status.ContainerStatuses {
		cs := &pod.Status.ContainerStatuses[i]
		statusByName[cs.Name] = cs
	}

	var waits []startupProbeWait
	for i := range pod.Spec.Containers {
		c := &pod.Spec.Containers[i]
		cs, ok := statusByName[c.Name]
		if !ok {
			return nil, false
		}
		if cs.Ready {
			continue
		}
		if cs.State.Running == nil || c.StartupProbe == nil {
			return nil, false
		}
		if cs.Started == nil || *cs.Started {
			return nil, false
		}
		w := startupProbeWait{
			podName:           pod.Name,
			containerName:     c.Name,
			hasReadinessProbe: c.ReadinessProbe != nil,
			restartCount:      cs.RestartCount,
			window:            startupProbeWindow(c.StartupProbe),
		}
		if startedAt := cs.State.Running.StartedAt.Time; !startedAt.IsZero() && !startedAt.After(now) {
			w.elapsed = now.Sub(startedAt)
			w.hasElapsed = true
		}
		waits = append(waits, w)
	}
	if len(waits) == 0 {
		return nil, false
	}
	return waits, true
}

func initContainersAllSatisfied(pod *corev1.Pod) bool {
	if len(pod.Spec.InitContainers) == 0 {
		return true
	}
	statusByName := make(map[string]*corev1.ContainerStatus, len(pod.Status.InitContainerStatuses))
	for i := range pod.Status.InitContainerStatuses {
		cs := &pod.Status.InitContainerStatuses[i]
		statusByName[cs.Name] = cs
	}
	for i := range pod.Spec.InitContainers {
		ic := &pod.Spec.InitContainers[i]
		cs, ok := statusByName[ic.Name]
		if !ok {
			return false
		}
		if isRestartableInitContainer(*ic) {
			if cs.State.Running == nil || cs.Started == nil || !*cs.Started || !cs.Ready {
				return false
			}
			continue
		}
		if cs.State.Terminated == nil || cs.State.Terminated.ExitCode != 0 {
			return false
		}
	}
	return true
}

func readinessGatesAllTrue(pod *corev1.Pod) bool {
	for _, gate := range pod.Spec.ReadinessGates {
		satisfied := false
		for i := range pod.Status.Conditions {
			c := &pod.Status.Conditions[i]
			if c.Type == gate.ConditionType {
				satisfied = c.Status == corev1.ConditionTrue
				break
			}
		}
		if !satisfied {
			return false
		}
	}
	return true
}

// startupProbeWindow estimates the configured startupProbe allowance using
// Kubernetes defaults (periodSeconds=10, failureThreshold=3, initialDelay=0).
// Actual wall time can exceed this when individual probe checks approach
// timeoutSeconds.
func startupProbeWindow(p *corev1.Probe) time.Duration {
	if p == nil {
		return 0
	}
	initialDelay := int64(p.InitialDelaySeconds)
	if initialDelay < 0 {
		initialDelay = 0
	}
	period := int64(p.PeriodSeconds)
	if period <= 0 {
		period = 10
	}
	failures := int64(p.FailureThreshold)
	if failures <= 0 {
		failures = 3
	}
	return time.Duration(initialDelay+failures*period) * time.Second
}

func formatStartupProbeDiagnosis(podCount int, waits []startupProbeWait, deadlineExceeded bool) (cause, action string, ok bool) {
	first := waits[0]
	sameContainer := true
	sameWindow := true
	allHaveReadiness := true
	anyRestarted := false
	anyWindowExceeded := false
	maxElapsed := time.Duration(0)
	hasElapsed := false

	for _, w := range waits {
		if w.containerName != first.containerName {
			sameContainer = false
		}
		if w.window != first.window {
			sameWindow = false
		}
		if !w.hasReadinessProbe {
			allHaveReadiness = false
		}
		if w.restartCount > 0 {
			anyRestarted = true
		}
		if w.hasElapsed {
			if !hasElapsed || w.elapsed > maxElapsed {
				maxElapsed = w.elapsed
				hasElapsed = true
			}
			if w.window > 0 && w.elapsed > w.window {
				anyWindowExceeded = true
			}
		}
	}

	windowStr := duration.HumanDuration(first.window)
	switch {
	case podCount == 1 && len(waits) == 1:
		w := first
		timing := fmt.Sprintf("~%s configured startup window", windowStr)
		if w.hasElapsed {
			elapsedStr := duration.HumanDuration(w.elapsed)
			if w.restartCount > 0 {
				timing = fmt.Sprintf("%s on current attempt of ~%s configured startup window", elapsedStr, windowStr)
			} else {
				timing = fmt.Sprintf("%s elapsed of ~%s configured startup window", elapsedStr, windowStr)
			}
		}
		if w.restartCount > 0 {
			cause = fmt.Sprintf("Pod %s is running, but container %q has not passed its startupProbe yet after %d earlier restart(s) (%s).",
				w.podName, w.containerName, w.restartCount, timing)
		} else {
			cause = fmt.Sprintf("Pod %s is running, but container %q has not passed its startupProbe yet (%s).",
				w.podName, w.containerName, timing)
		}
		if w.hasReadinessProbe {
			cause += " Kubernetes does not run its readinessProbe until the startupProbe passes."
		}

	case sameContainer && sameWindow:
		timing := fmt.Sprintf("~%s configured startup window", windowStr)
		if hasElapsed {
			timing = fmt.Sprintf("up to %s elapsed of ~%s configured startup window", duration.HumanDuration(maxElapsed), windowStr)
		}
		cause = fmt.Sprintf("%d pods are running, with container %q still waiting for its startupProbe to pass (%s).",
			podCount, first.containerName, timing)
		if anyRestarted {
			cause += " At least one container has restarted earlier."
		}
		if allHaveReadiness {
			cause += " Kubernetes does not run its readinessProbe until the startupProbe passes."
		}

	default:
		if podCount == 1 {
			cause = fmt.Sprintf("Pod %s is running containers still waiting for their startupProbes to pass.", first.podName)
		} else {
			cause = fmt.Sprintf("%d pods are running containers still waiting for their startupProbes to pass.", podCount)
		}
		if anyRestarted {
			cause += " At least one container has restarted earlier."
		}
		if allHaveReadiness {
			cause += " Kubernetes does not run readiness probes for those containers until their startup probes pass."
		}
	}

	switch {
	case anyRestarted:
		action = "Check previous container logs and pod events for why the container exited (including startupProbe failures), and inspect current logs to see whether startup is progressing."
		if anyWindowExceeded {
			action += " The configured startup window has elapsed on the current attempt — check startupProbe thresholds and timeouts."
		}
		if deadlineExceeded {
			action += " Raise spec.progressDeadlineSeconds only if slow starts themselves are exceeding the rollout deadline."
		}
	case anyWindowExceeded && deadlineExceeded:
		action = "The configured startup window has elapsed (kubelet may be restarting the container, or probe checks may be approaching timeoutSeconds). Check pod logs, events, and startupProbe thresholds/timeouts first; only raise spec.progressDeadlineSeconds if slow starts themselves are exceeding the rollout deadline."
	case anyWindowExceeded:
		action = "The configured startup window has elapsed (kubelet may be restarting the container, or probe checks may be approaching timeoutSeconds). Check pod logs and events to see whether startup is still progressing."
	case deadlineExceeded:
		action = "Check pod logs to confirm startup is still progressing. spec.progressDeadlineSeconds limits the time allowed without rollout progress (including scheduling, image pull, and startup) — raise it if slow starts are expected."
	default:
		action = "Check pod logs to confirm startup is still progressing."
	}
	return cause, action, true
}
