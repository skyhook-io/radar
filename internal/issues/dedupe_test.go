package issues

import (
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/issuesapi"
)

func TestDedupePodSchedulingOverProblem(t *testing.T) {
	sched := Issue{Source: SourceScheduling, Kind: "Pod", Namespace: "ns", Name: "web-abc"}
	problemSamePod := Issue{Source: SourceProblem, Kind: "Pod", Namespace: "ns", Name: "web-abc"}
	problemOtherPod := Issue{Source: SourceProblem, Kind: "Pod", Namespace: "ns", Name: "api-xyz"}

	t.Run("drops problem row when scheduling row covers the same pod", func(t *testing.T) {
		out := dedupePodSchedulingOverProblem([]Issue{sched, problemSamePod})
		if len(out) != 1 || out[0].Source != SourceScheduling {
			t.Fatalf("expected only the scheduling row to survive, got %+v", out)
		}
	})

	// The >10m stuck-pod case the doc comment guards: a problem-source row with
	// no scheduling counterpart is the pod's only row and must NOT be dropped.
	t.Run("keeps problem row with no scheduling counterpart", func(t *testing.T) {
		out := dedupePodSchedulingOverProblem([]Issue{sched, problemOtherPod})
		var keptOther bool
		for _, i := range out {
			if i.Name == "api-xyz" {
				keptOther = true
			}
		}
		if !keptOther {
			t.Fatalf("expected the uncovered problem row to survive, got %+v", out)
		}
	})

	t.Run("keeps an unhealthy device row on the same pod", func(t *testing.T) {
		device := Issue{Source: SourceProblem, Kind: "Pod", Namespace: "ns", Name: "web-abc", Category: issuesapi.CategoryDeviceUnhealthy}
		out := dedupePodSchedulingOverProblem([]Issue{sched, problemSamePod, device})
		if len(out) != 2 || out[1].Category != issuesapi.CategoryDeviceUnhealthy {
			t.Fatalf("expected the scheduling and device rows to survive, got %+v", out)
		}
	})

	t.Run("no scheduling rows is a no-op", func(t *testing.T) {
		in := []Issue{problemSamePod, problemOtherPod}
		out := dedupePodSchedulingOverProblem(in)
		if len(out) != 2 {
			t.Fatalf("expected both rows to survive when no scheduling row exists, got %+v", out)
		}
	})
}

func TestDedupeWorkloadDegradedOverChild_Phase0(t *testing.T) {
	dep := Ref{Group: "apps", Kind: "Deployment", Namespace: "ns", Name: "web"}

	hasCategory := func(out []Issue, c issuesapi.Category) bool {
		for _, i := range out {
			if i.Category == c {
				return true
			}
		}
		return false
	}

	t.Run("job_failed folds into crashlooping child pod", func(t *testing.T) {
		job := Ref{Group: "batch", Kind: "Job", Namespace: "ns", Name: "import"}
		jobFailed := Issue{Source: SourceProblem, Group: "batch", Kind: "Job", Namespace: "ns", Name: "import",
			Category: issuesapi.CategoryJobFailed, Severity: SeverityCritical, Reason: "BackoffLimitExceeded"}
		childCrash := Issue{Source: SourceProblem, Kind: "Pod", Namespace: "ns", Name: "import-xyz",
			Owner: job, Category: issuesapi.CategoryCrashLoop, Severity: SeverityCritical}
		out := dedupeWorkloadDegradedOverChild([]Issue{jobFailed, childCrash})
		if hasCategory(out, issuesapi.CategoryJobFailed) {
			t.Fatalf("job_failed rollup should fold into the crashloop child, got %+v", out)
		}
		if !hasCategory(out, issuesapi.CategoryCrashLoop) {
			t.Fatalf("crashloop child should survive as the root cause, got %+v", out)
		}
	})

	t.Run("job_failed survives DeadlineExceeded with no crash child", func(t *testing.T) {
		jobFailed := Issue{Source: SourceProblem, Group: "batch", Kind: "Job", Namespace: "ns", Name: "slow",
			Category: issuesapi.CategoryJobFailed, Severity: SeverityCritical, Reason: "DeadlineExceeded"}
		out := dedupeWorkloadDegradedOverChild([]Issue{jobFailed})
		if !hasCategory(out, issuesapi.CategoryJobFailed) {
			t.Fatalf("DeadlineExceeded job_failed with no child must survive, got %+v", out)
		}
	})

	t.Run("named podFailurePolicy job_failed survives OOM child pod", func(t *testing.T) {
		job := Ref{Group: "batch", Kind: "Job", Namespace: "ns", Name: "train"}
		jobFailed := Issue{
			Source: SourceProblem, Group: "batch", Kind: "Job", Namespace: "ns", Name: "train",
			Category: issuesapi.CategoryJobFailed, Severity: SeverityCritical, Reason: "PodFailurePolicy",
			Cause: `Job failed because a Pod matched podFailurePolicy rule "out-of-memory".`,
		}
		childOOM := Issue{
			Source: SourceProblem, Kind: "Pod", Namespace: "ns", Name: "train-0",
			Owner: job, Category: issuesapi.CategoryOOMKilled, Severity: SeverityCritical,
		}
		out := dedupeWorkloadDegradedOverChild([]Issue{jobFailed, childOOM})
		if !hasCategory(out, issuesapi.CategoryJobFailed) || !hasCategory(out, issuesapi.CategoryOOMKilled) {
			t.Fatalf("both named podFailurePolicy job_failed and child oom_killed should survive, got %+v", out)
		}
	})

	t.Run("job SchedulingBlocked stays separate from unschedulable child pod via fingerprint", func(t *testing.T) {
		job := Ref{Group: "batch", Kind: "Job", Namespace: "ns", Name: "train"}
		jobBlocked := Issue{
			Source: SourceProblem, Group: "batch", Kind: "Job", Namespace: "ns", Name: "train",
			Category: issuesapi.CategoryUnschedulable, Severity: SeverityWarning,
			Reason: "SchedulingBlocked", Fingerprint: "job:scheduling-blocked",
			Cause: "The Job controller cannot create Pods because the Job's scheduling objects (Workload or PodGroup) are missing or invalid.",
		}
		podUnsched := Issue{
			Source: SourceScheduling, Kind: "Pod", Namespace: "ns", Name: "train-0",
			Owner: job, Category: issuesapi.CategoryUnschedulable, Severity: SeverityCritical,
			Reason: "Unschedulable", Message: "0/3 nodes are available: insufficient cpu",
		}
		enrichIdentity(&jobBlocked)
		enrichIdentity(&podUnsched)
		if jobBlocked.ID == podUnsched.ID {
			t.Fatalf("expected distinct IDs for Job SchedulingBlocked and Pod Unschedulable, both got %s", jobBlocked.ID)
		}
	})

	t.Run("rollout_stalled folds into admission rejection on same owner", func(t *testing.T) {
		rollout := Issue{Source: SourceProblem, Group: "apps", Kind: "Deployment", Namespace: "ns", Name: "web",
			Category: issuesapi.CategoryRolloutStalled, Severity: SeverityCritical, Reason: "ReplicaFailure"}
		admission := Issue{Source: SourceScheduling, Group: "apps", Kind: "ReplicaSet", Namespace: "ns", Name: "web-abc",
			Owner: dep, Category: issuesapi.CategoryAdmissionWebhookBlocking, Severity: SeverityCritical}
		out := dedupeWorkloadDegradedOverChild([]Issue{rollout, admission})
		if hasCategory(out, issuesapi.CategoryRolloutStalled) {
			t.Fatalf("rollout_stalled should fold into the admission rejection root, got %+v", out)
		}
		if !hasCategory(out, issuesapi.CategoryAdmissionWebhookBlocking) {
			t.Fatalf("admission rejection should survive as the root cause, got %+v", out)
		}
	})

	t.Run("rollout_stalled folds into rbac_forbidden on same owner", func(t *testing.T) {
		rollout := Issue{Source: SourceProblem, Group: "apps", Kind: "Deployment", Namespace: "ns", Name: "web",
			Category: issuesapi.CategoryRolloutStalled, Severity: SeverityCritical, Reason: "ReplicaFailure"}
		rbac := Issue{Source: SourceScheduling, Group: "apps", Kind: "ReplicaSet", Namespace: "ns", Name: "web-abc",
			Owner: dep, Category: issuesapi.CategoryRBACForbidden, Severity: SeverityCritical}
		out := dedupeWorkloadDegradedOverChild([]Issue{rollout, rbac})
		if hasCategory(out, issuesapi.CategoryRolloutStalled) {
			t.Fatalf("rollout_stalled should fold into rbac_forbidden, got %+v", out)
		}
	})

	t.Run("ReplicaFailure is not folded into a crashloop on an existing pod", func(t *testing.T) {
		rollout := Issue{Source: SourceProblem, Group: "apps", Kind: "Deployment", Namespace: "ns", Name: "web",
			Category: issuesapi.CategoryRolloutStalled, Severity: SeverityCritical, Reason: "ReplicaFailure"}
		crash := Issue{Source: SourceProblem, Kind: "Pod", Namespace: "ns", Name: "web-abc",
			Owner: dep, Category: issuesapi.CategoryCrashLoop, Severity: SeverityCritical}
		out := dedupeWorkloadDegradedOverChild([]Issue{rollout, crash})
		if !hasCategory(out, issuesapi.CategoryRolloutStalled) {
			t.Fatalf("pod creation failure is independent of a crashlooping pod and must survive, got %+v", out)
		}
	})

	t.Run("ReplicaFailure is not folded into a runtime RBAC denial on a running pod", func(t *testing.T) {
		rollout := Issue{Source: SourceProblem, Group: "apps", Kind: "Deployment", Namespace: "ns", Name: "web",
			Category: issuesapi.CategoryRolloutStalled, Severity: SeverityCritical, Reason: "ReplicaFailure"}
		runtimeDenial := Issue{Source: SourceProblem, Kind: "Pod", Namespace: "ns", Name: "web-old",
			Owner: dep, Category: issuesapi.CategoryRBACForbidden, Severity: SeverityCritical}
		out := dedupeWorkloadDegradedOverChild([]Issue{rollout, runtimeDenial})
		if !hasCategory(out, issuesapi.CategoryRolloutStalled) {
			t.Fatalf("a running pod's RBAC denial does not explain a pod creation failure, got %+v", out)
		}
	})

	t.Run("a warning restart loop folds its workload's critical availability row", func(t *testing.T) {
		degraded := Issue{Source: SourceProblem, Group: "apps", Kind: "Deployment", Namespace: "ns", Name: "web",
			Category: issuesapi.CategoryWorkloadDegraded, Severity: SeverityCritical, Reason: "9/10 available"}
		loop := Issue{Source: SourceProblem, Kind: "Pod", Namespace: "ns", Name: "web-abc", Owner: dep,
			Category: issuesapi.CategoryCrashLoop, Severity: SeverityWarning, RestartLoop: &issuesapi.RestartLoop{Container: "app"}}
		out := dedupeWorkloadDegradedOverChild([]Issue{degraded, loop})
		if hasCategory(out, issuesapi.CategoryWorkloadDegraded) {
			t.Fatalf("the loop explains the unavailability and must own it at any severity, got %+v", out)
		}
		stalled := Issue{Source: SourceProblem, Group: "apps", Kind: "Deployment", Namespace: "ns", Name: "web",
			Category: issuesapi.CategoryRolloutStalled, Severity: SeverityCritical, Reason: "Rollout stuck"}
		out = dedupeWorkloadDegradedOverChild([]Issue{stalled, loop})
		if !hasCategory(out, issuesapi.CategoryRolloutStalled) {
			t.Fatalf("rollout_stalled keeps the severity gate; a warning loop must not hide it, got %+v", out)
		}
	})

	t.Run("cronjob_failed is not a rollup and survives alongside an unrelated job_failed", func(t *testing.T) {
		cron := Issue{Source: SourceProblem, Group: "batch", Kind: "CronJob", Namespace: "ns", Name: "nightly",
			Category: issuesapi.CategoryCronJobFailed, Severity: SeverityWarning, Reason: "stale"}
		// Unrelated job (different subject) with a crashloop child — must not affect the cronjob row.
		otherJob := Ref{Group: "batch", Kind: "Job", Namespace: "ns", Name: "other"}
		jobFailed := Issue{Source: SourceProblem, Group: "batch", Kind: "Job", Namespace: "ns", Name: "other",
			Category: issuesapi.CategoryJobFailed, Severity: SeverityCritical}
		child := Issue{Source: SourceProblem, Kind: "Pod", Namespace: "ns", Name: "other-xyz",
			Owner: otherJob, Category: issuesapi.CategoryCrashLoop, Severity: SeverityCritical}
		out := dedupeWorkloadDegradedOverChild([]Issue{cron, jobFailed, child})
		if !hasCategory(out, issuesapi.CategoryCronJobFailed) {
			t.Fatalf("cronjob_failed must never be folded as a rollup, got %+v", out)
		}
	})

	t.Run("severity gate: critical rollup with only a warning child is kept", func(t *testing.T) {
		degraded := Issue{Source: SourceProblem, Group: "apps", Kind: "Deployment", Namespace: "ns", Name: "web",
			Category: issuesapi.CategoryWorkloadDegraded, Severity: SeverityCritical, Reason: "0/3 available"}
		waiting := Issue{Source: SourceProblem, Kind: "Pod", Namespace: "ns", Name: "web-abc",
			Owner: dep, Category: issuesapi.CategoryContainerWaiting, Severity: SeverityWarning}
		out := dedupeWorkloadDegradedOverChild([]Issue{degraded, waiting})
		if !hasCategory(out, issuesapi.CategoryWorkloadDegraded) {
			t.Fatalf("critical rollup must not be downgraded to a warning child, got %+v", out)
		}
	})
}

func TestDedupeRepeatedCronJobFailureOverChild(t *testing.T) {
	cronSubject := Ref{Group: "batch", Kind: "CronJob", Namespace: "ns", Name: "nightly"}
	repeated := Issue{
		Source: SourceProblem, Group: "batch", Kind: "CronJob", Namespace: "ns", Name: "nightly",
		Category: issuesapi.CategoryCronJobFailed, Severity: SeverityWarning, Reason: "repeated-without-success",
	}
	child := Issue{
		Source: SourceProblem, Kind: "Pod", Namespace: "ns", Name: "nightly-123",
		Owner: cronSubject, Category: issuesapi.CategoryCrashLoop, Severity: SeverityWarning,
	}

	t.Run("equal-or-worse child symptom replaces the schedule rollup", func(t *testing.T) {
		out := dedupeRepeatedCronJobFailureOverChild([]Issue{repeated, child})
		if len(out) != 1 || out[0].Category != issuesapi.CategoryCrashLoop {
			t.Fatalf("got %+v", out)
		}
	})

	t.Run("stale CronJob remains an independent schedule failure", func(t *testing.T) {
		stale := repeated
		stale.Reason = "stale"
		out := dedupeRepeatedCronJobFailureOverChild([]Issue{stale, child})
		if len(out) != 2 {
			t.Fatalf("stale row was folded: %+v", out)
		}
	})

	t.Run("different subject does not fold", func(t *testing.T) {
		other := child
		other.Owner.Name = "other"
		out := dedupeRepeatedCronJobFailureOverChild([]Issue{repeated, other})
		if len(out) != 2 {
			t.Fatalf("unrelated child folded the CronJob: %+v", out)
		}
	})

	t.Run("lower-severity child does not downgrade the rollup", func(t *testing.T) {
		critical := repeated
		critical.Severity = SeverityCritical
		out := dedupeRepeatedCronJobFailureOverChild([]Issue{critical, child})
		if len(out) != 2 {
			t.Fatalf("critical rollup was folded into warning child: %+v", out)
		}
	})
}

func TestStructuralRootOverSymptom_Phase1(t *testing.T) {
	dep := Ref{Group: "apps", Kind: "Deployment", Namespace: "ns", Name: "web"}

	has := func(out []Issue, src Source, c issuesapi.Category, name string) bool {
		for _, i := range out {
			if i.Source == src && i.Category == c && i.Name == name {
				return true
			}
		}
		return false
	}
	sevOf := func(out []Issue, c issuesapi.Category, name string) Severity {
		for _, i := range out {
			if i.Category == c && i.Name == name {
				return i.Severity
			}
		}
		return ""
	}

	t.Run("missing Secret folds container_waiting on same pod", func(t *testing.T) {
		missing := Issue{Source: SourceMissingRef, Kind: "Pod", Namespace: "ns", Name: "web-abc", Owner: dep,
			Category: issuesapi.CategoryMissingConfigRef, Reason: "Missing Secret", Severity: SeverityCritical}
		waiting := Issue{Source: SourceProblem, Kind: "Pod", Namespace: "ns", Name: "web-abc", Owner: dep,
			Category: issuesapi.CategoryContainerWaiting, Reason: "CreateContainerConfigError", Severity: SeverityWarning}
		out := dedupeContainerWaitingOverMissingRef([]Issue{missing, waiting})
		if has(out, SourceProblem, issuesapi.CategoryContainerWaiting, "web-abc") {
			t.Fatalf("container_waiting should fold into the missing-Secret root, got %+v", out)
		}
		if !has(out, SourceMissingRef, issuesapi.CategoryMissingConfigRef, "web-abc") {
			t.Fatalf("missing-ref root should survive, got %+v", out)
		}
	})

	t.Run("missing required key folds container_waiting on same pod", func(t *testing.T) {
		missing := Issue{Source: SourceMissingRef, Kind: "Pod", Namespace: "ns", Name: "web-abc", Owner: dep,
			Category: issuesapi.CategoryMissingConfigRef, Reason: "Missing ConfigMap key", Severity: SeverityCritical}
		waiting := Issue{Source: SourceProblem, Kind: "Pod", Namespace: "ns", Name: "web-abc", Owner: dep,
			Category: issuesapi.CategoryContainerWaiting, Reason: "CreateContainerConfigError", Severity: SeverityCritical}
		out := dedupeContainerWaitingOverMissingRef([]Issue{missing, waiting})
		if has(out, SourceProblem, issuesapi.CategoryContainerWaiting, "web-abc") || !has(out, SourceMissingRef, issuesapi.CategoryMissingConfigRef, "web-abc") {
			t.Fatalf("missing-key root should replace container-waiting symptom, got %+v", out)
		}
	})

	t.Run("image_pull_failed is NOT folded under a missing imagePullSecret", func(t *testing.T) {
		// We deliberately don't fold image_pull_failed: an ImagePullBackOff
		// alongside a missing pull secret is usually an unrelated pull error
		// (wrong tag / not-found / rate-limit) that must survive.
		missing := Issue{Source: SourceMissingRef, Kind: "Pod", Namespace: "ns", Name: "web-abc",
			Category: issuesapi.CategoryMissingConfigRef, Reason: "Missing imagePullSecret", Severity: SeverityCritical}
		imgPull := Issue{Source: SourceProblem, Kind: "Pod", Namespace: "ns", Name: "web-abc",
			Category: issuesapi.CategoryImagePullFailed, Reason: "ImagePullBackOff", Severity: SeverityWarning}
		out := dedupeContainerWaitingOverMissingRef([]Issue{missing, imgPull})
		if !has(out, SourceProblem, issuesapi.CategoryImagePullFailed, "web-abc") {
			t.Fatalf("image_pull_failed must survive — it is not folded by the missing-ref passes, got %+v", out)
		}
	})

	t.Run("missing imagePullSecret folds the pod's CreateContainerConfigError", func(t *testing.T) {
		// A *missing* pull-secret object manifests as CreateContainerConfigError;
		// that container_waiting row folds into the missing-ref root.
		missing := Issue{Source: SourceMissingRef, Kind: "Pod", Namespace: "ns", Name: "web-abc",
			Category: issuesapi.CategoryMissingConfigRef, Reason: "Missing imagePullSecret", Severity: SeverityCritical}
		waiting := Issue{Source: SourceProblem, Kind: "Pod", Namespace: "ns", Name: "web-abc",
			Category: issuesapi.CategoryContainerWaiting, Reason: "CreateContainerConfigError", Severity: SeverityWarning}
		out := dedupeContainerWaitingOverMissingRef([]Issue{missing, waiting})
		if has(out, SourceProblem, issuesapi.CategoryContainerWaiting, "web-abc") {
			t.Fatalf("container_waiting should fold into the missing-imagePullSecret root, got %+v", out)
		}
	})

	t.Run("HPA missing target folds the hpa condition row and promotes severity", func(t *testing.T) {
		now := time.Now()
		missing := Issue{Source: SourceMissingRef, Kind: "HorizontalPodAutoscaler", Group: "autoscaling", Namespace: "ns", Name: "web-hpa",
			Category: issuesapi.CategoryMissingConfigRef, Reason: "Missing scaleTargetRef", Severity: SeverityWarning,
			OnsetUnknown: true, ResourceCreatedAt: now.Add(-24 * time.Hour)}
		cond := Issue{Source: SourceProblem, Kind: "HorizontalPodAutoscaler", Group: "autoscaling", Namespace: "ns", Name: "web-hpa",
			Category: issuesapi.CategoryHPALimitedOrFailed, Severity: SeverityCritical,
			FirstSeen: now.Add(-time.Hour), IssueTiming: "started_after_resource_was_healthy", IssueTimingBasis: "condition"}
		out := dedupeHPAOverMissingTarget([]Issue{missing, cond})
		if has(out, SourceProblem, issuesapi.CategoryHPALimitedOrFailed, "web-hpa") {
			t.Fatalf("hpa condition should fold into the missing-target root, got %+v", out)
		}
		// Floor preserved: warning root absorbing a critical symptom is promoted.
		if sevOf(out, issuesapi.CategoryMissingConfigRef, "web-hpa") != SeverityCritical {
			t.Fatalf("surviving root must be promoted to critical so folding doesn't downgrade, got %s", sevOf(out, issuesapi.CategoryMissingConfigRef, "web-hpa"))
		}
		for _, issue := range out {
			if issue.Category != issuesapi.CategoryMissingConfigRef {
				continue
			}
			if !issue.FirstSeen.IsZero() || !issue.OnsetUnknown || issue.IssueTiming != "" || issue.IssueTimingBasis != "" {
				t.Fatalf("symptom timing must not be donated to a structural root: %+v", issue)
			}
		}
	})

	t.Run("no missing-ref root is a no-op", func(t *testing.T) {
		waiting := Issue{Source: SourceProblem, Kind: "Pod", Namespace: "ns", Name: "lonely",
			Category: issuesapi.CategoryContainerWaiting, Severity: SeverityWarning}
		out := dedupeContainerWaitingOverMissingRef([]Issue{waiting})
		if len(out) != 1 {
			t.Fatalf("expected the lone container_waiting to survive, got %+v", out)
		}
	})
}

func TestDedupeConditionOverMissingRef(t *testing.T) {
	missing := Issue{
		Source:    SourceMissingRef,
		Group:     "gateway.networking.k8s.io",
		Kind:      "HTTPRoute",
		Namespace: "prod",
		Name:      "broken",
		Category:  issuesapi.CategoryGatewayRouteInvalid,
	}
	conditionEcho := Issue{
		Source:    SourceCondition,
		Group:     "gateway.networking.k8s.io",
		Kind:      "HTTPRoute",
		Namespace: "prod",
		Name:      "broken",
		Reason:    "ResolvedRefs: BackendNotFound",
		Category:  issuesapi.CategoryGatewayRouteInvalid,
	}
	conditionAccepted := conditionEcho
	conditionAccepted.Reason = "Accepted: NoMatchingParent"
	conditionOtherCategory := conditionEcho
	conditionOtherCategory.Category = issuesapi.CategoryGatewayNotReady
	conditionOtherObject := conditionEcho
	conditionOtherObject.Name = "other"

	out := dedupeConditionOverMissingRef([]Issue{missing, conditionEcho, conditionAccepted, conditionOtherCategory, conditionOtherObject})
	if len(out) != 4 {
		t.Fatalf("expected only the ResolvedRefs echo to be dropped, got %+v", out)
	}
	var keptAccepted bool
	for _, i := range out {
		if i.Source == SourceCondition && i.Name == "broken" && i.Category == issuesapi.CategoryGatewayRouteInvalid && i.Reason == "ResolvedRefs: BackendNotFound" {
			t.Fatalf("same-object ResolvedRefs echo survived: %+v", out)
		}
		if i.Source == SourceCondition && i.Name == "broken" && i.Reason == "Accepted: NoMatchingParent" {
			keptAccepted = true
		}
	}
	if !keptAccepted {
		t.Fatalf("non-ResolvedRefs route condition was incorrectly dropped: %+v", out)
	}
}
