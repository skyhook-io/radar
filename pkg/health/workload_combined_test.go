package health

import (
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

func i32(v int32) *int32 { return &v }

func ctrlRef(apiVersion, kind, name, uid string, isCtrl bool) metav1.OwnerReference {
	return metav1.OwnerReference{
		APIVersion: apiVersion,
		Kind:       kind,
		Name:       name,
		UID:        types.UID(uid),
		Controller: &isCtrl,
	}
}

func TestGradeWorkloadWithPods_RunningExampleAndAvailabilityRules(t *testing.T) {
	now := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)

	t.Run("running example surge pod degraded", func(t *testing.T) {
		dep := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name: "podinfo", Namespace: "edge", UID: "u-dep-pod", Generation: 2,
				Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"},
			},
			Spec: appsv1.DeploymentSpec{Replicas: i32(1)},
			Status: appsv1.DeploymentStatus{
				ObservedGeneration: 2, Replicas: 2, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1,
			},
		}
		surgePod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "podinfo-7f9b8c-x2k9p", Namespace: "edge"},
			Status: corev1.PodStatus{
				Phase: corev1.PodPending,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:  "podinfo",
					State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
				}},
			},
		}
		got := GradeWorkloadWithPods(dep, []*corev1.Pod{surgePod}, now)
		if got.Level != LevelDegraded || got.Reason != "ImagePullBackOff" {
			t.Fatalf("got %+v, want degraded/ImagePullBackOff/podinfo-7f9b8c-x2k9p/progressing", got)
		}
	})

	t.Run("daemonset ready-but-unavailable uses zero-available branch", func(t *testing.T) {
		ds := &appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: "kube-system", Generation: 1},
			Status: appsv1.DaemonSetStatus{
				ObservedGeneration:     1,
				DesiredNumberScheduled: 1,
				UpdatedNumberScheduled: 1,
				NumberReady:            1,
				NumberAvailable:        0, // ready != available
			},
		}
		badPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "agent-bad", Namespace: "kube-system"},
			Status: corev1.PodStatus{
				Phase: corev1.PodPending,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:  "agent",
					State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
				}},
			},
		}
		got := GradeWorkloadWithPods(ds, []*corev1.Pod{badPod}, now)
		if got.Level != LevelUnhealthy || got.Reason != "CrashLoopBackOff" {
			t.Fatalf("ready-but-unavailable DaemonSet got %+v, want unhealthy", got)
		}
	})

	t.Run("terminal pods ignored and stalled/progressing rollouts", func(t *testing.T) {
		delTime := metav1.NewTime(now.Add(-10 * time.Second))
		dep := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", Generation: 1},
			Spec:       appsv1.DeploymentSpec{Replicas: i32(1)},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
		}
		termPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "web-old", Namespace: "default", DeletionTimestamp: &delTime},
			Status: corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
			}}},
		}
		evicted := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "web-evicted"},
			Status:     corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted"},
		}
		if got := GradeWorkloadWithPods(dep, []*corev1.Pod{termPod, evicted}, now); got.Level != LevelHealthy {
			t.Fatalf("terminating and evicted Pods should leave the ready Deployment healthy, got %+v", got)
		}

		stalled := dep.DeepCopy()
		stalled.Generation = 2
		stalled.Status.ObservedGeneration = 2
		stalled.Status.Replicas = 2
		stalled.Status.Conditions = []appsv1.DeploymentCondition{{
			Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded",
		}}
		if got := GradeWorkloadWithPods(stalled, nil, now); got.Level != LevelDegraded || got.Reason != "RolloutStalled" {
			t.Fatalf("stalled rollout got %+v", got)
		}

		prog := dep.DeepCopy()
		prog.Generation = 2
		prog.Status.ObservedGeneration = 2
		prog.Status.Replicas = 2
		if got := GradeWorkloadWithPods(prog, nil, now); got.Level != LevelHealthy || !got.Progressing {
			t.Fatalf("progressing rollout got %+v", got)
		}
	})

	t.Run("Argo Rollout dispatch", func(t *testing.T) {
		cases := []struct {
			name string
			obj  any
			want Level
		}{
			{
				name: "Argo Rollout progressing",
				obj: &unstructured.Unstructured{Object: map[string]any{
					"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
					"metadata": map[string]any{"name": "app", "namespace": "prod", "generation": int64(2)},
					"spec":     map[string]any{"replicas": int64(2)},
					"status":   map[string]any{"phase": "Progressing", "updatedReplicas": int64(1), "readyReplicas": int64(2), "availableReplicas": int64(2)},
				}},
				want: LevelHealthy,
			},
		}
		for _, tc := range cases {
			if got := GradeWorkloadWithPods(tc.obj, nil, now); got.Level != tc.want || !got.Progressing {
				t.Errorf("%s: got %+v, want %q", tc.name, got, tc.want)
			}
		}
	})
}

func TestActiveOrLatestJobsForCronJob(t *testing.T) {
	now := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)

	t.Run("cronjob excludes non-controller jobs and selects active or latest", func(t *testing.T) {
		cj := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "nightly", UID: "cj-uid"}}
		older := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{
				Name: "nightly-1", UID: "j1", CreationTimestamp: metav1.NewTime(now.Add(-2 * time.Hour)),
				OwnerReferences: []metav1.OwnerReference{ctrlRef("batch/v1", "CronJob", "nightly", "cj-uid", true)},
			},
			Status: batchv1.JobStatus{Failed: 1},
		}
		latest := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{
				Name: "nightly-2", UID: "j2", CreationTimestamp: metav1.NewTime(now.Add(-1 * time.Hour)),
				OwnerReferences: []metav1.OwnerReference{ctrlRef("batch/v1", "CronJob", "nightly", "cj-uid", true)},
			},
			Status: batchv1.JobStatus{Succeeded: 1},
		}
		nonCtrl := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{
				Name: "nightly-9", UID: "j9", CreationTimestamp: metav1.NewTime(now),
				OwnerReferences: []metav1.OwnerReference{ctrlRef("batch/v1", "CronJob", "nightly", "cj-uid", false)},
			},
			Status: batchv1.JobStatus{Active: 1},
		}
		jobs := ActiveOrLatestJobsForCronJob(cj, []*batchv1.Job{older, latest, nonCtrl})
		if len(jobs) != 1 || jobs[0].Name != "nightly-2" {
			t.Fatalf("no active got %v, want [nightly-2]", jobs)
		}
		older.Status.Active = 1
		jobs = ActiveOrLatestJobsForCronJob(cj, []*batchv1.Job{older, latest, nonCtrl})
		if len(jobs) != 1 || jobs[0].Name != "nightly-1" {
			t.Fatalf("active got %v, want [nightly-1]", jobs)
		}
	})
}

func TestGradeWorkloadWithPods_RetriedCompletedJobAndCronJob(t *testing.T) {
	now := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)
	failedPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "job-1-attempt1", Namespace: "ns"},
		Status:     corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Error"},
	}
	succeededPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "job-1-attempt2", Namespace: "ns"},
		Status:     corev1.PodStatus{Phase: corev1.PodSucceeded},
	}

	completedJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "job-1", Namespace: "ns", UID: "j-1"},
		Status: batchv1.JobStatus{
			Succeeded: 1,
			Failed:    1,
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
			},
		},
	}
	got := GradeWorkloadWithPods(completedJob, []*corev1.Pod{failedPod, succeededPod}, now)
	if got.Level != LevelNeutral || got.Reason != "Completed" {
		t.Fatalf("completed job with retained failed retry pod = %+v, want neutral/Completed", got)
	}

	runningPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "job-1-attempt2", Namespace: "ns"},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	retryingJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "job-1", Namespace: "ns", UID: "j-1"},
		Status:     batchv1.JobStatus{Active: 1, Failed: 1},
	}
	gotRetry := GradeWorkloadWithPods(retryingJob, []*corev1.Pod{failedPod, runningPod}, now)
	if gotRetry.Level != LevelNeutral || !gotRetry.Progressing {
		t.Fatalf("running retry job with retained failed attempt = %+v, want neutral and progressing", gotRetry)
	}

	lastSched := metav1.NewTime(now.Add(-5 * time.Minute))
	cj := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "ns", UID: "cj-1"},
		Spec:       batchv1.CronJobSpec{Schedule: "0 * * * *"},
		Status:     batchv1.CronJobStatus{LastScheduleTime: &lastSched},
	}
	t.Run("running child", func(t *testing.T) {
		got := GradeCronJobWithJobs(cj, []*batchv1.Job{retryingJob}, map[types.UID][]*corev1.Pod{"j-1": {failedPod, runningPod}}, now)
		if got.Level != LevelNeutral {
			t.Fatalf("CronJob with running child = %+v, want neutral", got)
		}
	})
	t.Run("normal run", func(t *testing.T) {
		job := &batchv1.Job{Status: batchv1.JobStatus{Active: 1}}
		got := GradeCronJobWithJobs(cj, []*batchv1.Job{job}, nil, now)
		if got.Level != LevelNeutral {
			t.Fatalf("CronJob with healthy active Job = %+v, want neutral", got)
		}
	})
	t.Run("latest run has no Pod", func(t *testing.T) {
		job := &batchv1.Job{Status: batchv1.JobStatus{StartTime: &metav1.Time{Time: now.Add(-time.Hour)}}}
		got := GradeCronJobWithJobs(cj, []*batchv1.Job{job}, nil, now)
		if got != (WorkloadGrade{Level: LevelDegraded, Reason: "NoActivePods"}) {
			t.Fatalf("CronJob with stalled latest Job = %+v, want degraded/NoActivePods", got)
		}
	})
	gotCJ := GradeCronJobWithJobs(cj, []*batchv1.Job{completedJob}, map[types.UID][]*corev1.Pod{"j-1": {failedPod, succeededPod}}, now)
	if gotCJ.Level != LevelNeutral {
		t.Fatalf("CronJob with completed retried Job = %+v, want neutral", gotCJ)
	}

	failedJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "job-2", Namespace: "ns", UID: "j-2"},
		Status: batchv1.JobStatus{
			Failed: 2,
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobFailed, Status: corev1.ConditionTrue},
			},
		},
	}
	gotCJFail := GradeCronJobWithJobs(cj, []*batchv1.Job{retryingJob, failedJob}, map[types.UID][]*corev1.Pod{"j-2": {failedPod}}, now)
	if gotCJFail.Level != LevelUnhealthy {
		t.Fatalf("CronJob with terminally failed Job = %+v, want unhealthy", gotCJFail)
	}

	olderFailure := failedJob.DeepCopy()
	olderFailure.CreationTimestamp = metav1.NewTime(lastSched.Add(-time.Hour))
	succeeded := metav1.NewTime(lastSched.Add(time.Minute))
	recovered := cj.DeepCopy()
	recovered.Status.LastSuccessfulTime = &succeeded
	if got := GradeCronJobWithJobs(recovered, []*batchv1.Job{olderFailure}, nil, now); got.Level != LevelNeutral {
		t.Fatalf("CronJob whose later run succeeded = %+v, want neutral", got)
	}
	if got := GradeCronJobWithJobs(cj, []*batchv1.Job{olderFailure}, nil, now); got.Level != LevelUnhealthy {
		t.Fatalf("CronJob with no later success = %+v, want unhealthy", got)
	}

	suspend := true
	suspended := cj.DeepCopy()
	suspended.Spec.Suspend = &suspend
	if got := GradeCronJobWithJobs(suspended, []*batchv1.Job{failedJob}, nil, now); got.Level != LevelNeutral || got.Reason != "Suspended" {
		t.Fatalf("suspended CronJob with an old failed Job = %+v, want neutral", got)
	}
}

func TestGradeScaledToZeroIgnoresLeftoverPods(t *testing.T) {
	leftover := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "web-old"},
		Status: corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{
			Name: "web", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
		}}},
	}
	dep := &appsv1.Deployment{
		Spec: appsv1.DeploymentSpec{Replicas: i32(0)},
		Status: appsv1.DeploymentStatus{Conditions: []appsv1.DeploymentCondition{{
			Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded",
		}}},
	}
	if got := GradeWorkloadWithPods(dep, []*corev1.Pod{leftover}, time.Now()); got.Level != LevelNeutral || got.Reason != "ScaledToZero" {
		t.Fatalf("got %+v, want neutral/ScaledToZero", got)
	}
}

func TestGradeStaleCronJobKeepsWorseJobFailure(t *testing.T) {
	now := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)
	last := metav1.NewTime(now.Add(-72 * time.Hour))
	cj := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly", CreationTimestamp: last},
		Spec:       batchv1.CronJobSpec{Schedule: "0 * * * *"},
		Status:     batchv1.CronJobStatus{LastScheduleTime: &last},
	}
	if got := GradeCronJobWithJobs(cj, nil, nil, now); got.Level != LevelDegraded || got.Reason != "Stale" {
		t.Fatalf("without Jobs = %+v, want degraded/Stale", got)
	}
	// Pods may be unreadable; the Job's own status still counts.
	failed := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly-1", UID: "j"},
		Status:     batchv1.JobStatus{Failed: 1, Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"}}},
	}
	if got := GradeCronJobWithJobs(cj, []*batchv1.Job{failed}, nil, now); got.Level != LevelUnhealthy {
		t.Fatalf("with a failed Job = %+v, want unhealthy", got)
	}
}

func TestGradeSeparatesStartupFromFailure(t *testing.T) {
	now := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)
	const recent, old = time.Minute, time.Hour
	pod := func(age time.Duration, ready bool, edit func(*corev1.Pod)) *corev1.Pod {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", CreationTimestamp: metav1.NewTime(now.Add(-age))}}
		p.Status.Phase = corev1.PodRunning
		status := corev1.ConditionFalse
		if ready {
			status = corev1.ConditionTrue
		}
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: status}}
		if edit != nil {
			edit(p)
		}
		return p
	}
	badImage := func(p *corev1.Pod) {
		p.Status.Phase = corev1.PodPending
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}}}
	}
	unschedulable := func(p *corev1.Pod) {
		p.Status.Phase = corev1.PodPending
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable}}
	}
	readySince := func(d time.Duration) func(*corev1.Pod) {
		return func(p *corev1.Pod) { p.Status.Conditions[0].LastTransitionTime = metav1.NewTime(now.Add(-d)) }
	}
	failed := func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed }
	unseenDaemonSet := func(age time.Duration) *appsv1.DaemonSet {
		return &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Generation: 1, CreationTimestamp: metav1.NewTime(now.Add(-age))}}
	}
	terminating := func(p *corev1.Pod) { p.DeletionTimestamp = &metav1.Time{Time: now.Add(-10 * time.Second)} }
	deployment := func(age time.Duration, desired, ready, updated int32) *appsv1.Deployment {
		return &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Generation: 1, CreationTimestamp: metav1.NewTime(now.Add(-age))},
			Spec:       appsv1.DeploymentSpec{Replicas: i32(desired)},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, Replicas: desired, UpdatedReplicas: updated, ReadyReplicas: ready, AvailableReplicas: ready},
		}
	}
	slowReady := deployment(old, 4, 4, 4)
	slowReady.Spec.MinReadySeconds, slowReady.Status.AvailableReplicas = 600, 3
	unobserved := deployment(0, 3, 0, 0)
	unobserved.Status = appsv1.DeploymentStatus{}
	stalled := deployment(old, 3, 0, 3)
	stalled.Status.Conditions = []appsv1.DeploymentCondition{{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded"}}
	daemonSet := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Generation: 2, CreationTimestamp: metav1.NewTime(now.Add(-old))},
		Status:     appsv1.DaemonSetStatus{ObservedGeneration: 2, DesiredNumberScheduled: 10, UpdatedNumberScheduled: 4, NumberReady: 9, NumberAvailable: 9},
	}
	job := &batchv1.Job{Status: batchv1.JobStatus{Active: 1}}
	failingJob := job.DeepCopy()
	failingJob.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Reason: "DeadlineExceeded"}}
	quota := deployment(old, 2, 2, 0)
	quota.Status.Conditions = []appsv1.DeploymentCondition{{Type: appsv1.DeploymentReplicaFailure, Status: corev1.ConditionTrue, Reason: "FailedCreate"}}
	recreating := deployment(old, 1, 0, 1)
	recreating.Status.Conditions = []appsv1.DeploymentCondition{{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "ReplicaSetUpdated"}}
	statefulSet := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Generation: 2, CreationTimestamp: metav1.NewTime(now.Add(-old))},
		Spec:       appsv1.StatefulSetSpec{Replicas: i32(1)},
		Status:     appsv1.StatefulSetStatus{ObservedGeneration: 2, Replicas: 1, UpdatedReplicas: 1, CurrentRevision: "a", UpdateRevision: "b"},
	}
	argo := func(age time.Duration, phase string, available int64) *unstructured.Unstructured {
		r := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
			"spec": map[string]any{"replicas": int64(3)},
		}}
		r.SetCreationTimestamp(metav1.NewTime(now.Add(-age)))
		if phase != "" {
			r.Object["status"] = map[string]any{"phase": phase, "updatedReplicas": int64(3), "readyReplicas": available, "availableReplicas": available}
		}
		return r
	}
	argoReplicaFailure := func(phase string, available, updated int64, status string) *unstructured.Unstructured {
		r := argo(old, phase, available)
		r.Object["status"].(map[string]any)["updatedReplicas"] = updated
		r.Object["status"].(map[string]any)["conditions"] = []any{
			map[string]any{"type": "ReplicaFailure", "status": status, "reason": "FailedCreate"},
		}
		return r
	}
	startedJob := func(active, succeeded, failed int32) *batchv1.Job {
		return &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(now.Add(-2 * old))},
			Spec:       batchv1.JobSpec{Completions: i32(2)},
			Status: batchv1.JobStatus{
				StartTime: &metav1.Time{Time: now.Add(-old)}, Active: active, Succeeded: succeeded, Failed: failed,
			},
		}
	}
	finishedPod := func(phase corev1.PodPhase, finishedAgo time.Duration) *corev1.Pod {
		return pod(old, false, func(p *corev1.Pod) {
			p.Status.Phase = phase
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{State: corev1.ContainerState{
				Terminated: &corev1.ContainerStateTerminated{FinishedAt: metav1.NewTime(now.Add(-finishedAgo))},
			}}}
		})
	}
	condition := func(kind corev1.PodConditionType, status corev1.ConditionStatus, age time.Duration) corev1.PodCondition {
		return corev1.PodCondition{Type: kind, Status: status, LastTransitionTime: metav1.NewTime(now.Add(-age))}
	}
	waitingPod := func(age time.Duration, conditions ...corev1.PodCondition) *corev1.Pod {
		return pod(age, false, func(p *corev1.Pod) {
			p.Spec.NodeName = "worker"
			p.Status.Phase = corev1.PodPending
			p.Status.Conditions = conditions
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{State: corev1.ContainerState{
				Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"},
			}}}
		})
	}
	suspended := startedJob(0, 0, 1)
	suspend := true
	suspended.Spec.Suspend = &suspend
	paused := startedJob(0, 0, 1)
	paused.Spec.Parallelism = i32(0)
	initRunning := waitingPod(old)
	initRunning.Spec.InitContainers = []corev1.Container{{Name: "init"}}
	initRunning.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "init", State: corev1.ContainerState{
		Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-30 * time.Minute))},
	}}}
	initRunning.Status.ContainerStatuses[0].State.Waiting.Reason = "PodInitializing"
	initFinished := initRunning.DeepCopy()
	initFinished.Status.InitContainerStatuses[0].State = corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{FinishedAt: metav1.NewTime(now.Add(-recent))},
	}
	initFinished.Status.ContainerStatuses[0].State.Waiting.Reason = "ContainerCreating"
	initPulling := initRunning.DeepCopy()
	initPulling.Status.Conditions = []corev1.PodCondition{condition(corev1.PodReadyToStartContainers, corev1.ConditionTrue, old)}
	initPulling.Status.InitContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}
	initBlocked := initPulling.DeepCopy()
	initBlocked.Status.Conditions[0].Status = corev1.ConditionFalse
	sidecar := initRunning.DeepCopy()
	sidecarPolicy := corev1.ContainerRestartPolicyAlways
	started := true
	sidecar.Spec.InitContainers[0].RestartPolicy = &sidecarPolicy
	sidecar.Status.InitContainerStatuses[0].Started = &started
	sidecar.Status.ContainerStatuses[0].State.Waiting.Reason = "ContainerCreating"
	gated := pod(old, false, func(p *corev1.Pod) {
		p.Status.Phase = corev1.PodPending
		p.Spec.SchedulingGates = []corev1.PodSchedulingGate{{Name: "example.com/admission"}}
	})
	notStarted := startedJob(0, 0, 0)
	notStarted.Status.StartTime = nil
	resumed := startedJob(0, 0, 1)
	resumed.Status.StartTime = &metav1.Time{Time: now.Add(-recent)}
	backingOff := startedJob(0, 0, 7)
	backingOff.Spec.BackoffLimit = i32(10)
	var attempts []*corev1.Pod
	for _, minutesAgo := range []time.Duration{23, 22, 21, 20, 18, 15, 9} {
		p := finishedPod(corev1.PodFailed, minutesAgo*time.Minute)
		p.CreationTimestamp = metav1.NewTime(now.Add(-minutesAgo*time.Minute - 5*time.Second))
		attempts = append(attempts, p)
	}
	orphan := pod(old, true, failed)
	orphan.Status.Conditions = append(orphan.Status.Conditions, condition(corev1.DisruptionTarget, corev1.ConditionTrue, recent))
	running := startedJob(1, 0, 0)

	for _, tt := range []struct {
		name        string
		obj         any
		pods        []*corev1.Pod
		want        Level
		reason      string
		progressing bool
	}{
		{"install, not observed yet", unobserved, nil, LevelNeutral, "Starting", true},
		{"install, Pods starting", deployment(recent, 3, 0, 3), []*corev1.Pod{pod(recent, false, nil)}, LevelNeutral, "Starting", true},
		{"install, image can't be pulled", deployment(recent, 1, 0, 1), []*corev1.Pod{pod(recent, false, badImage)}, LevelUnhealthy, "ImagePullBackOff", false},
		{"install, still not ready after the grace", deployment(old, 3, 0, 3), []*corev1.Pod{pod(old, false, nil)}, LevelUnhealthy, "NoneReady", false},
		{"install, Pods not created yet", deployment(recent, 3, 0, 0), nil, LevelNeutral, "Starting", true},
		{"scale up", deployment(old, 10, 3, 10), []*corev1.Pod{pod(old, true, nil), pod(recent, false, nil)}, LevelNeutral, "Starting", true},
		{"scale up beside a Pod that stopped being ready", deployment(old, 10, 3, 10), []*corev1.Pod{pod(old, false, nil), pod(recent, false, nil)}, LevelDegraded, "PartiallyReady", false},
		{"rolling update with a replica down", deployment(old, 4, 3, 2), []*corev1.Pod{pod(old, true, nil), pod(recent, false, nil)}, LevelNeutral, "Starting", true},
		{"established workload with nothing serving", deployment(old, 3, 0, 3), []*corev1.Pod{pod(recent, false, nil)}, LevelUnhealthy, "NoneReady", false},
		{"no Pods to explain the shortfall", deployment(old, 3, 2, 3), []*corev1.Pod{pod(old, true, nil)}, LevelDegraded, "PartiallyReady", false},
		{"stalled rollout", stalled, []*corev1.Pod{pod(recent, false, nil)}, LevelUnhealthy, "RolloutStalled", false},
		{"DaemonSet update waiting for the old Pod", daemonSet, []*corev1.Pod{pod(old, true, nil), pod(old, false, terminating)}, LevelNeutral, "Starting", true},
		{"upgrade whose Pods are rejected", quota, []*corev1.Pod{pod(old, true, nil)}, LevelDegraded, "FailedCreate", false},
		{"Recreate upgrade of one replica", recreating, []*corev1.Pod{pod(recent, false, nil)}, LevelNeutral, "Starting", true},
		{"Recreate upgrade that never gets ready", recreating, []*corev1.Pod{pod(old, false, nil)}, LevelUnhealthy, "NoneReady", false},
		{"StatefulSet upgrade of one replica", statefulSet, []*corev1.Pod{pod(recent, false, nil)}, LevelNeutral, "Starting", true},
		{"Argo install, no status yet", argo(recent, "", 0), nil, LevelNeutral, "Starting", true},
		{"Argo Rollout no controller acted on", argo(old, "", 0), nil, LevelUnhealthy, "NoneReady", false},
		{"Argo rolling out", argo(old, "Progressing", 2), []*corev1.Pod{pod(old, true, nil), pod(recent, false, nil)}, LevelNeutral, "Starting", true},
		{"Argo progressing with nothing serving", argo(old, "Progressing", 0), []*corev1.Pod{pod(old, false, nil)}, LevelUnhealthy, "NoneReady", false},
		{"Argo paused and serving", argo(old, "Paused", 3), []*corev1.Pod{pod(old, true, nil)}, LevelHealthy, "", false},
		{"Argo paused with nothing serving", argo(old, "Paused", 0), []*corev1.Pod{pod(old, false, nil)}, LevelUnhealthy, "NoneReady", false},
		{"Argo paused below capacity", argo(old, "Paused", 1), []*corev1.Pod{pod(old, true, nil), pod(old, false, nil)}, LevelDegraded, "PartiallyReady", false},
		{"Argo failed revision with nothing serving", argo(old, "Degraded", 0), []*corev1.Pod{pod(old, false, nil)}, LevelUnhealthy, "RolloutStalled", false},
		{"Job past its deadline, Pods stopping", failingJob, []*corev1.Pod{pod(old, true, nil)}, LevelUnhealthy, "DeadlineExceeded", false},
		{"Job between attempts", &batchv1.Job{Status: batchv1.JobStatus{Failed: 1}}, []*corev1.Pod{pod(recent, false, failed)}, LevelNeutral, "Retrying", true},
		{"Job with some completions between attempts", &batchv1.Job{Spec: batchv1.JobSpec{Completions: i32(2)}, Status: batchv1.JobStatus{Succeeded: 1, Failed: 1}}, nil, LevelNeutral, "Retrying", true},
		{"Job just created", &batchv1.Job{ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(now)}}, nil, LevelNeutral, "Starting", true},
		{"new Pod just became ready", deployment(old, 4, 3, 4), []*corev1.Pod{pod(old, true, nil), pod(recent, true, readySince(time.Second))}, LevelNeutral, "Starting", true},
		{"new Pod waiting out minReadySeconds", slowReady, []*corev1.Pod{pod(old, true, nil), pod(8*time.Minute, true, readySince(7*time.Minute))}, LevelNeutral, "Starting", true},
		{"Job between completions", &batchv1.Job{Spec: batchv1.JobSpec{Completions: i32(2)}, Status: batchv1.JobStatus{Succeeded: 1}}, nil, LevelNeutral, "Running", true},
		{"new Pod ready, another never created", deployment(old, 5, 4, 4), []*corev1.Pod{pod(old, true, nil), pod(4*time.Minute, true, readySince(3*time.Minute))}, LevelDegraded, "PartiallyReady", false},
		{"DaemonSet just installed", unseenDaemonSet(recent), nil, LevelNeutral, "Starting", true},
		{"DaemonSet no controller acted on", unseenDaemonSet(old), nil, LevelUnhealthy, "NoneReady", false},
		{"Job waiting for a node", job, []*corev1.Pod{pod(recent, false, unschedulable)}, LevelNeutral, "Running", true},
		{"Job that can't be scheduled", job, []*corev1.Pod{pod(old, false, unschedulable)}, LevelUnhealthy, corev1.PodReasonUnschedulable, false},
		{"Argo rejected Pods with old revision serving", argoReplicaFailure("Progressing", 3, 0, "True"), nil, LevelDegraded, "FailedCreate", false},
		{"Argo rejected Pods with nothing serving", argoReplicaFailure("Progressing", 0, 0, "True"), nil, LevelUnhealthy, "FailedCreate", false},
		{"Argo failure condition no longer true", argoReplicaFailure("Progressing", 3, 1, "False"), nil, LevelHealthy, "", true},
		{"Argo recovered with old ReplicaSet failure", argoReplicaFailure("Progressing", 3, 3, "True"), nil, LevelHealthy, "", true},
		{"Job replacement missing after a success", startedJob(0, 1, 0), []*corev1.Pod{finishedPod(corev1.PodSucceeded, 20*time.Minute)}, LevelDegraded, "NoActivePods", false},
		{"Job retry never created", startedJob(0, 0, 1), []*corev1.Pod{finishedPod(corev1.PodFailed, 20*time.Minute)}, LevelDegraded, "NoActivePods", false},
		{"Job first Pod never created", startedJob(0, 0, 0), []*corev1.Pod{}, LevelDegraded, "NoActivePods", false},
		{"Job still backing off from last failure", backingOff, attempts, LevelNeutral, "Retrying", true},
		{"Job with finished Pod deleted", startedJob(0, 1, 0), []*corev1.Pod{}, LevelNeutral, "Running", true},
		{"Job with unreadable Pods", startedJob(0, 0, 1), nil, LevelNeutral, "Retrying", true},
		{"Job missing one counted attempt", startedJob(0, 1, 1), []*corev1.Pod{finishedPod(corev1.PodSucceeded, 20*time.Minute)}, LevelNeutral, "Retrying", true},
		{"Job Pod just failed before starting", startedJob(0, 0, 1), []*corev1.Pod{pod(recent, false, failed)}, LevelNeutral, "Retrying", true},
		{"Job Pod just marked orphaned", startedJob(0, 0, 1), []*corev1.Pod{orphan}, LevelNeutral, "Retrying", true},
		{"Job retry just resumed", resumed, []*corev1.Pod{finishedPod(corev1.PodFailed, 20*time.Minute)}, LevelNeutral, "Retrying", true},
		{"Job never picked up by controller but has a visible Pod", notStarted, []*corev1.Pod{sidecar}, LevelUnknown, "", false},
		{"Job suspended", suspended, nil, LevelNeutral, "Suspended", false},
		{"Job parallelism zero", paused, nil, LevelNeutral, "Paused", false},
		{"Job Pod sandbox still blocked", running, []*corev1.Pod{waitingPod(old, condition(corev1.PodReadyToStartContainers, corev1.ConditionFalse, old))}, LevelDegraded, "ContainerCreating", false},
		{"Job Pod sandbox ready during slow pull", running, []*corev1.Pod{waitingPod(old, condition(corev1.PodReadyToStartContainers, corev1.ConditionTrue, old))}, LevelNeutral, "Running", true},
		{"Job init container during slow pull", running, []*corev1.Pod{initPulling}, LevelNeutral, "Running", true},
		{"Job init container with sandbox still blocked", running, []*corev1.Pod{initBlocked}, LevelDegraded, "PodInitializing", false},
		{"Job Pod stuck beside a started native sidecar without sandbox status", running, []*corev1.Pod{sidecar}, LevelDegraded, "ContainerCreating", false},
		{"Job Pod inside startup grace", running, []*corev1.Pod{waitingPod(recent)}, LevelNeutral, "Running", true},
		{"Job Pod just scheduled after a gate", running, []*corev1.Pod{waitingPod(old, condition(corev1.PodScheduled, corev1.ConditionTrue, recent))}, LevelNeutral, "Running", true},
		{"Job Pod just initialized", running, []*corev1.Pod{waitingPod(old, condition(corev1.PodInitialized, corev1.ConditionTrue, recent))}, LevelNeutral, "Running", true},
		{"Job Pod just finished a long init container", running, []*corev1.Pod{initFinished}, LevelNeutral, "Running", true},
		{"Job with long-running init container", running, []*corev1.Pod{initRunning}, LevelNeutral, "Running", true},
		{"Job with a gated Pod", running, []*corev1.Pod{gated}, LevelNeutral, "Running", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := GradeWorkloadWithPods(tt.obj, tt.pods, now)
			if got.Level != tt.want || got.Reason != tt.reason || got.Progressing != tt.progressing {
				t.Fatalf("got %+v, want %s/%s progressing=%v", got, tt.want, tt.reason, tt.progressing)
			}
		})
	}
}
