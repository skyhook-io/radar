package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/skyhook-io/radar/internal/podlogs"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/jobset"
	"github.com/skyhook-io/radar/pkg/k8score"
)

func TestSortRunsPrefersActiveThenNewest(t *testing.T) {
	runs := []WorkloadRun{
		{Name: "success-new", Phase: "Succeeded", StartedAt: "2026-01-03T00:00:00Z"},
		{Name: "failed-old", Phase: "Failed", StartedAt: "2026-01-01T00:00:00Z"},
		{Name: "active-old", Phase: "Running", Active: true, StartedAt: "2025-12-31T00:00:00Z"},
		{Name: "failed-new", Phase: "Failed", StartedAt: "2026-01-02T00:00:00Z"},
	}

	sortRuns(runs)

	got := []string{runs[0].Name, runs[1].Name, runs[2].Name, runs[3].Name}
	want := []string{"active-old", "success-new", "failed-new", "failed-old"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order[%d] = %q, want %q; full order %v", i, got[i], want[i], got)
		}
	}
}

func TestAuthorizePodLogReadAllowsLocalKubeconfigAccess(t *testing.T) {
	s := &Server{}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest("GET", "/api/pods/default/example/logs", nil)

	if !s.authorizePodLogRead(recorder, request, "default") {
		t.Fatalf("local kubeconfig request was denied: status %d, body %q", recorder.Code, recorder.Body.String())
	}
}

func TestBuildPodInfosForRevisionAttributesOnlyKnownIdentities(t *testing.T) {
	pods := []*corev1.Pod{
		{ObjectMeta: metav1.ObjectMeta{Name: "new", Labels: map[string]string{"pod-template-hash": "rev-2"}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "old", Labels: map[string]string{"pod-template-hash": "rev-1"}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "unknown"}},
	}

	infos := buildPodInfosForRevision(pods, workloadRevisionTarget{label: "pod-template-hash", value: "rev-2"})
	if infos[0].UpdatedRevision == nil || !*infos[0].UpdatedRevision {
		t.Fatalf("new revision attribution = %#v", infos[0])
	}
	if infos[1].UpdatedRevision == nil || *infos[1].UpdatedRevision {
		t.Fatalf("old revision attribution = %#v", infos[1])
	}
	if infos[2].UpdatedRevision != nil {
		t.Fatalf("unknown revision was guessed: %#v", infos[2])
	}
}

func TestLimitWorkloadPodInfosBoundsProblemFirst(t *testing.T) {
	infos := []podlogs.PodInfo{
		{Name: "healthy", HealthLevel: string(health.LevelHealthy)},
		{Name: "degraded-low-restarts", HealthLevel: string(health.LevelDegraded), RestartCount: 1},
		{Name: "unhealthy", HealthLevel: string(health.LevelUnhealthy)},
		{Name: "degraded-high-restarts", HealthLevel: string(health.LevelDegraded), RestartCount: 4},
	}

	limited, truncated := limitWorkloadPodInfos(infos, 3)

	if !truncated {
		t.Fatal("expected response to be truncated")
	}
	want := []string{"unhealthy", "degraded-high-restarts", "degraded-low-restarts"}
	for i, name := range want {
		if limited[i].Name != name {
			t.Fatalf("limited[%d] = %q, want %q; full result %#v", i, limited[i].Name, name, limited)
		}
	}
}

func TestDaemonSetRevisionLookupUsesWorkloadSelector(t *testing.T) {
	uid := types.UID("daemonset-uid")
	daemonSet := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ops", Name: "agent", UID: uid},
		Spec: appsv1.DaemonSetSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "agent"}},
		},
	}
	useTestResourceCache(t, fake.NewSimpleClientset(daemonSet))

	controllerRevisionsGVR := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "controllerrevisions"}
	dynamicClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		controllerRevisionsGVR: "ControllerRevisionList",
	})
	var selector string
	listCalls := 0
	dynamicClient.PrependReactor("list", "controllerrevisions", func(action clienttesting.Action) (bool, runtime.Object, error) {
		listCalls++
		selector = action.(clienttesting.ListAction).GetListRestrictions().Labels.String()
		return true, &unstructured.UnstructuredList{}, nil
	})

	server := &Server{}
	request := httptest.NewRequest("GET", "/api/workloads/daemonsets/ops/agent/pods", nil)
	server.workloadRevisionTargetForRequest(request, k8s.GetResourceCache(), dynamicClient, "test-context", "daemonsets", "ops", "agent")
	server.workloadRevisionTargetForRequest(request, k8s.GetResourceCache(), dynamicClient, "test-context", "daemonsets", "ops", "agent")
	if selector != "app=agent" {
		t.Fatalf("ControllerRevision selector = %q, want app=agent", selector)
	}
	if listCalls != 1 {
		t.Fatalf("ControllerRevision list calls = %d, want 1 within memo TTL", listCalls)
	}
}

func TestSortRunsUsesNewestRunTimestamp(t *testing.T) {
	runs := []WorkloadRun{
		{Name: "started-newer", Phase: "Succeeded", StartedAt: "2026-01-03T00:00:00Z"},
		{Name: "finished-newer", Phase: "Succeeded", StartedAt: "2026-01-01T00:00:00Z", FinishedAt: "2026-01-04T00:00:00Z"},
	}

	sortRuns(runs)

	if got := runs[0].Name; got != "finished-newer" {
		t.Fatalf("first run = %q, want finished-newer", got)
	}
}

func TestWorkflowRunInfo(t *testing.T) {
	workflow := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{
			"name":      "nightly-abc",
			"namespace": "ci",
			"annotations": map[string]any{
				"workflows.argoproj.io/scheduled-time": "2026-01-02T03:04:05Z",
			},
		},
		"status": map[string]any{
			"phase":      "Failed",
			"startedAt":  "2026-01-02T03:04:06Z",
			"finishedAt": "2026-01-02T03:05:06Z",
			"message":    "template failed",
		},
	}}

	run := workflowRunInfo(workflow)
	if run.Kind != "workflows" || run.Namespace != "ci" || run.Name != "nightly-abc" {
		t.Fatalf("unexpected identity: %#v", run)
	}
	if run.Phase != "Failed" || run.Active {
		t.Fatalf("unexpected phase/active: %#v", run)
	}
	if run.ScheduledAt != "2026-01-02T03:04:05Z" || run.Message != "template failed" {
		t.Fatalf("unexpected schedule/message: %#v", run)
	}
}

func TestApplyTerminalWorkflowEmptyStateWithoutNodes(t *testing.T) {
	metadata := workloadLogMetadata{
		EmptyReason:  "no-pods",
		EmptyMessage: "No Workflow pods found yet.",
		Command:      "argo logs finished -n ci",
	}

	applyTerminalWorkflowEmptyState(&metadata, map[string]any{
		"status": map[string]any{
			"phase": "Succeeded",
		},
	}, "ci", "finished")

	if metadata.EmptyReason != "pods-gone" {
		t.Fatalf("EmptyReason = %q, want pods-gone", metadata.EmptyReason)
	}
	if strings.Contains(metadata.EmptyMessage, "yet") {
		t.Fatalf("terminal workflow kept not-started message: %q", metadata.EmptyMessage)
	}
}

func TestApplyTerminalJobEmptyStateIgnoresRetryCounters(t *testing.T) {
	metadata := workloadLogMetadata{
		EmptyReason:  "no-pods",
		EmptyMessage: "No pods found for this Job yet.",
		Command:      "kubectl logs job/retrying -n ci",
	}
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "retrying",
			Namespace: "ci",
		},
		Status: batchv1.JobStatus{
			Failed: 1,
		},
	}

	applyTerminalJobEmptyState(&metadata, job, "ci", "retrying")

	if metadata.EmptyReason != "no-pods" {
		t.Fatalf("EmptyReason = %q, want no-pods", metadata.EmptyReason)
	}
	if strings.Contains(metadata.EmptyMessage, "finished") {
		t.Fatalf("retrying job got terminal message: %q", metadata.EmptyMessage)
	}
}

func TestApplyTerminalJobEmptyStateUsesDescribeCommand(t *testing.T) {
	metadata := workloadLogMetadata{EmptyReason: "no-pods", Command: "kubectl logs job/nightly -n ci"}
	job := &batchv1.Job{Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}}}

	applyTerminalJobEmptyState(&metadata, job, "ci", "nightly")

	if metadata.EmptyReason != "pods-gone" || metadata.Command != "kubectl describe job/nightly -n ci" {
		t.Fatalf("unexpected terminal metadata: %#v", metadata)
	}
}

func TestJobRunInfoUsesTerminalConditions(t *testing.T) {
	startedAt := metav1.NewTime(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	finishedAt := metav1.NewTime(time.Date(2026, 1, 2, 3, 5, 5, 0, time.UTC))
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "retry-then-pass",
			Namespace: "ci",
		},
		Status: batchv1.JobStatus{
			StartTime: &startedAt,
			Failed:    1,
			Succeeded: 1,
			Conditions: []batchv1.JobCondition{
				{
					Type:               batchv1.JobComplete,
					Status:             corev1.ConditionTrue,
					LastTransitionTime: finishedAt,
					Message:            "completed after retry",
				},
			},
		},
	}

	run := jobRunInfo(job)
	if run.Phase != "Succeeded" || run.Active {
		t.Fatalf("unexpected phase/active: %#v", run)
	}
	if run.FinishedAt != "2026-01-02T03:05:05Z" || run.Message != "completed after retry" {
		t.Fatalf("unexpected finished/message: %#v", run)
	}
}

func TestJobRunInfoDoesNotTreatCountersAsTerminal(t *testing.T) {
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "retrying",
			Namespace: "ci",
		},
		Status: batchv1.JobStatus{
			Failed: 1,
		},
	}

	run := jobRunInfo(job)

	if run.Phase != "Pending" || !run.Active {
		t.Fatalf("unexpected phase/active: %#v", run)
	}
}

func TestJobRunInfoTreatsPendingAsActive(t *testing.T) {
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "not-started",
			Namespace: "ci",
		},
	}

	run := jobRunInfo(job)

	if run.Phase != "Pending" || !run.Active {
		t.Fatalf("unexpected phase/active: %#v", run)
	}
}

func TestJobRunInfoSchedulingBlocked(t *testing.T) {
	notSuspended := false
	transition := metav1.NewTime(time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC))
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "train", Namespace: "ml"},
		Spec:       batchv1.JobSpec{Suspend: &notSuspended},
		Status: batchv1.JobStatus{
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobSuspended, Status: corev1.ConditionTrue},
				{Type: batchv1.JobConditionType("SchedulingBlocked"), Status: corev1.ConditionTrue, Reason: "SchedulingDependencyNotFound", Message: `Workload "train" not found`, LastTransitionTime: transition},
			},
		},
	}
	run := jobRunInfo(job)
	if run.Phase != "Scheduling blocked" || run.Active || run.FinishedAt != "" || run.Message != `Workload "train" not found` {
		t.Fatalf("unexpected SchedulingBlocked run: %#v", run)
	}
	// Finalizing and deleting Jobs stop updating SchedulingBlocked, so they must not report blocked.
	for _, tc := range []struct {
		name   string
		mutate func(*batchv1.Job)
	}{
		{"FailureTarget", func(j *batchv1.Job) {
			j.Status.Conditions = append(j.Status.Conditions, batchv1.JobCondition{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue})
		}},
		{"SuccessCriteriaMet", func(j *batchv1.Job) {
			j.Status.Conditions = append(j.Status.Conditions, batchv1.JobCondition{Type: batchv1.JobSuccessCriteriaMet, Status: corev1.ConditionTrue})
		}},
		{"Deleting", func(j *batchv1.Job) {
			now := metav1.Now()
			j.DeletionTimestamp = &now
		}},
	} {
		j := job.DeepCopy()
		tc.mutate(j)
		if got := jobRunInfo(j); got.Phase == "Scheduling blocked" {
			t.Fatalf("%s Job should not report Scheduling blocked: %#v", tc.name, got)
		}
	}
}

func TestJobRunInfoMarksDeletingJobs(t *testing.T) {
	now := metav1.Now()
	deleting := jobRunInfo(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "old-run", Namespace: "ci", DeletionTimestamp: &now}})
	if !deleting.Deleting {
		t.Fatalf("a Job with a deletion timestamp is not marked deleting: %#v", deleting)
	}
	if live := jobRunInfo(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "run", Namespace: "ci"}}); live.Deleting {
		t.Fatalf("a live Job is marked deleting: %#v", live)
	}
}

func TestJobRunInfoSuspendedAndLauncher(t *testing.T) {
	suspended := true
	controller := true
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "queue-worker-abc",
			Namespace:       "ci",
			OwnerReferences: []metav1.OwnerReference{{Kind: "ScaledJob", Name: "queue-worker", Controller: &controller}},
		},
		Spec: batchv1.JobSpec{Suspend: &suspended},
	}

	run := jobRunInfo(job)
	if run.Phase != "Suspended" || run.Active {
		t.Fatalf("unexpected suspended phase/active: %#v", run)
	}
	if run.Trigger != "event" || run.Launcher == nil || run.Launcher.Kind != "ScaledJob" || run.Launcher.Name != "queue-worker" || run.Launcher.Group != "keda.sh" {
		t.Fatalf("unexpected launcher: %#v", run)
	}
}

func TestDirectJobRunPreservesNonJobSetLauncher(t *testing.T) {
	controller := true
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name:      "nightly-abc",
		Namespace: "ci",
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: "batch/v1",
			Kind:       "CronJob",
			Name:       "nightly",
			Controller: &controller,
		}},
	}}
	useTestResourceCache(t, fake.NewSimpleClientset(job))

	runs, err := (&Server{}).getWorkloadRuns(context.Background(), "jobs", "ci", "nightly-abc", nil, true)
	if err != nil {
		t.Fatalf("get direct Job run: %v", err)
	}
	if len(runs) != 1 || runs[0].Launcher == nil || runs[0].Launcher.Kind != "CronJob" || runs[0].Launcher.Name != "nightly" {
		t.Fatalf("non-JobSet launcher was lost: %#v", runs)
	}
}

func TestJobSetMemberRunsRequireExactControllerIdentity(t *testing.T) {
	jobSet := testJobSet("training", "distributed", types.UID("jobset-current"))
	controller := true
	member := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "distributed-workers-2",
			Namespace: "training",
			Annotations: map[string]string{
				jobSetRestartAttemptAnnotation:    "1",
				jobSetJobRestartAttemptAnnotation: "2",
			},
			Labels: map[string]string{
				replicatedJobNameLabel:     "workers",
				replicatedJobReplicasLabel: "4",
				jobSetJobIndexLabel:        "2",
				jobSetGlobalReplicasLabel:  "5",
				jobSetJobGlobalIndexLabel:  "3",
				jobSetGroupNameLabel:       "trainers",
				jobSetGroupReplicasLabel:   "4",
				jobSetJobGroupIndexLabel:   "2",
			},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: jobset.APIVersion,
				Kind:       "JobSet",
				Name:       "distributed",
				UID:        types.UID("jobset-current"),
				Controller: &controller,
			}},
		},
	}
	wrongGroup := member.DeepCopy()
	wrongGroup.Name = "wrong-group"
	wrongGroup.OwnerReferences[0].APIVersion = "example.io/v1alpha2"
	staleUID := member.DeepCopy()
	staleUID.Name = "stale-uid"
	staleUID.OwnerReferences[0].UID = types.UID("jobset-deleted")
	nonController := member.DeepCopy()
	nonController.Name = "not-controller"
	nonController.OwnerReferences[0].Controller = nil
	labelOnly := member.DeepCopy()
	labelOnly.Name = "label-only"
	labelOnly.OwnerReferences = nil
	missingLabels := member.DeepCopy()
	missingLabels.Name = "distributed-chief-0"
	missingLabels.Labels = nil

	result := jobSetMemberRuns(jobSet, []*batchv1.Job{wrongGroup, staleUID, nonController, labelOnly, member, missingLabels}, jobSetMemberQuery{})

	if result.Collection != WorkloadRunCollectionMembers || result.Total != 2 || result.Truncated || len(result.Runs) != 2 {
		t.Fatalf("unexpected member bounds: %#v", result)
	}
	for _, run := range result.Runs {
		if run.Name == missingLabels.Name && (run.JobSet == nil || run.JobSet.ReplicatedJob != "" || run.JobSet.JobIndex != "") {
			t.Fatalf("unreported member identity was invented: %#v", run.JobSet)
		}
	}
	var got *WorkloadRun
	for i := range result.Runs {
		if result.Runs[i].Name == member.Name {
			got = &result.Runs[i]
			break
		}
	}
	if got == nil || got.JobSet == nil {
		t.Fatalf("owned member missing from %#v", result.Runs)
	}
	if got.JobSet.ReplicatedJob != "workers" || got.JobSet.ReplicatedJobReplicas != "4" || got.JobSet.JobIndex != "2" || got.JobSet.GlobalReplicas != "5" || got.JobSet.GlobalIndex != "3" {
		t.Fatalf("unexpected role/index metadata: %#v", got)
	}
	if got.JobSet.GroupName != "trainers" || got.JobSet.GroupReplicas != "4" || got.JobSet.GroupIndex != "2" {
		t.Fatalf("unexpected group metadata: %#v", got)
	}
	if got.JobSet.RestartAttempt != "1" || got.JobSet.JobRestartAttempt != "2" {
		t.Fatalf("unexpected restart metadata: %#v", got)
	}
	if got.Launcher == nil || got.Launcher.Kind != "JobSet" || got.Launcher.Group != "jobset.x-k8s.io" || got.Launcher.Name != "distributed" {
		t.Fatalf("unexpected JobSet backlink: %#v", got.Launcher)
	}
	missingUID := jobSet.DeepCopy()
	missingUID.SetUID("")
	if got := jobSetMemberRuns(missingUID, []*batchv1.Job{member}, jobSetMemberQuery{}); got.Total != 0 {
		t.Fatalf("JobSet without authoritative UID matched %d members", got.Total)
	}
}

func TestJobSetLauncherRequiresValidatedLiveParent(t *testing.T) {
	jobSet := testJobSet("training", "distributed", types.UID("jobset-current"))
	controller := true
	member := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name:      "distributed-workers-0",
		Namespace: "training",
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: jobset.APIVersion,
			Kind:       "JobSet",
			Name:       "distributed",
			UID:        types.UID("jobset-current"),
			Controller: &controller,
		}},
	}}

	launcher := jobSetLauncher(jobSet, member)
	if launcher == nil || launcher.Kind != "JobSet" || launcher.Name != "distributed" || launcher.Group != "jobset.x-k8s.io" {
		t.Fatalf("unexpected validated launcher: %#v", launcher)
	}

	stale := member.DeepCopy()
	stale.OwnerReferences[0].UID = types.UID("jobset-old")
	if launcher := jobSetLauncher(jobSet, stale); launcher != nil {
		t.Fatalf("stale parent UID produced launcher: %#v", launcher)
	}
}

func TestJobRunInfoDoesNotGuessJobSetBacklinkWithoutValidatedRoot(t *testing.T) {
	controller := true
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name:      "orphaned-member",
		Namespace: "training",
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: jobset.APIVersion,
			Kind:       "JobSet",
			Name:       "recreated",
			UID:        "deleted-root",
			Controller: &controller,
		}},
	}}

	if launcher := jobRunInfo(job).Launcher; launcher != nil {
		t.Fatalf("unvalidated JobSet backlink = %#v, want nil", launcher)
	}
}

func TestJobSetMemberRunsAreBoundedAndProblemFirst(t *testing.T) {
	jobSet := testJobSet("training", "wide", types.UID("wide-uid"))
	controller := true
	jobs := make([]*batchv1.Job, 0, maxJobSetMemberRuns+1)
	for i := 0; i <= maxJobSetMemberRuns; i++ {
		job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
			Name:      fmt.Sprintf("wide-worker-%03d", i),
			Namespace: "training",
			Labels: map[string]string{
				replicatedJobNameLabel: "workers",
				jobSetJobIndexLabel:    strconv.Itoa(i),
			},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: jobset.APIVersion,
				Kind:       "JobSet",
				Name:       "wide",
				UID:        types.UID("wide-uid"),
				Controller: &controller,
			}},
		}}
		if i == maxJobSetMemberRuns {
			job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}}
		} else if i == maxJobSetMemberRuns-1 {
			job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobConditionType("SchedulingBlocked"), Status: corev1.ConditionTrue}}
		} else {
			job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
		}
		jobs = append(jobs, job)
	}

	result := jobSetMemberRuns(jobSet, jobs, jobSetMemberQuery{})

	if result.Total != maxJobSetMemberRuns+1 || !result.Truncated || len(result.Runs) != maxJobSetMemberRuns {
		t.Fatalf("unexpected member bounds: total=%d returned=%d truncated=%v", result.Total, len(result.Runs), result.Truncated)
	}
	if result.Runs[0].Name != "wide-worker-200" || result.Runs[0].Phase != "Failed" {
		t.Fatalf("first member = %#v, want failed member", result.Runs[0])
	}
	if result.Runs[1].Name != "wide-worker-199" || result.Runs[1].Phase != "Scheduling blocked" {
		t.Fatalf("second member = %#v, want scheduling blocked member ahead of succeeded members", result.Runs[1])
	}
}

func TestJobSetMemberRunsPutTerminatingAttemptsAfterReplacements(t *testing.T) {
	jobSet := testJobSet("training", "restarting", types.UID("restarting-uid"))
	controller := true
	owner := metav1.OwnerReference{
		APIVersion: jobset.APIVersion,
		Kind:       "JobSet",
		Name:       "restarting",
		UID:        types.UID("restarting-uid"),
		Controller: &controller,
	}
	deletionTime := metav1.Now()
	old := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name:              "workers-old",
		Namespace:         "training",
		DeletionTimestamp: &deletionTime,
		Labels:            map[string]string{replicatedJobNameLabel: "workers", jobSetJobIndexLabel: "0"},
		OwnerReferences:   []metav1.OwnerReference{owner},
	}}
	replacement := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name:            "workers-new",
		Namespace:       "training",
		Labels:          map[string]string{replicatedJobNameLabel: "workers", jobSetJobIndexLabel: "0"},
		Annotations:     map[string]string{jobSetRestartAttemptAnnotation: "1"},
		OwnerReferences: []metav1.OwnerReference{owner},
	}}

	result := jobSetMemberRuns(jobSet, []*batchv1.Job{old, replacement}, jobSetMemberQuery{})

	if result.Runs[0].Name != "workers-new" || result.Runs[1].Phase != "Pending" || !result.Runs[1].Deleting || !result.Runs[1].Active {
		t.Fatalf("unexpected restart ordering: %#v", result.Runs)
	}
}

func TestSupportedJobSetRequiresV1Alpha2GVK(t *testing.T) {
	if !jobset.Supported(testJobSet("training", "supported", "uid")) {
		t.Fatal("expected v1alpha2 JobSet to be supported")
	}
	future := testJobSet("training", "future", "uid")
	future.SetAPIVersion("jobset.x-k8s.io/v1beta1")
	if jobset.Supported(future) {
		t.Fatal("future JobSet version was treated as supported")
	}
	foreign := testJobSet("training", "foreign", "uid")
	foreign.SetAPIVersion("example.io/v1alpha2")
	if jobset.Supported(foreign) {
		t.Fatal("foreign same-kind resource was treated as supported")
	}
}

func testJobSet(namespace, name string, uid types.UID) *unstructured.Unstructured {
	jobSet := &unstructured.Unstructured{}
	jobSet.SetAPIVersion(jobset.APIVersion)
	jobSet.SetKind("JobSet")
	jobSet.SetNamespace(namespace)
	jobSet.SetName(name)
	jobSet.SetUID(uid)
	return jobSet
}

func TestWorkflowRunInfoIncludesCronWorkflowLauncher(t *testing.T) {
	controller := true
	workflow := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{
			"name":      "nightly-abc",
			"namespace": "ci",
			"ownerReferences": []any{map[string]any{
				"apiVersion": "argoproj.io/v1alpha1",
				"kind":       "CronWorkflow",
				"name":       "nightly",
				"uid":        "abc",
				"controller": controller,
			}},
		},
	}}

	run := workflowRunInfo(workflow)
	if run.Launcher == nil || run.Launcher.Kind != "CronWorkflow" || run.Launcher.Namespace != "ci" || run.Launcher.Name != "nightly" {
		t.Fatalf("unexpected launcher: %#v", run)
	}
}

func TestWorkflowRunInfoUsesCronWorkflowLabelLauncher(t *testing.T) {
	workflow := &unstructured.Unstructured{}
	workflow.SetName("nightly-abc")
	workflow.SetNamespace("ci")
	workflow.SetLabels(map[string]string{"workflows.argoproj.io/cron-workflow": "nightly"})

	run := workflowRunInfo(workflow)
	if run.Launcher == nil || run.Launcher.Kind != "CronWorkflow" || run.Launcher.Namespace != "ci" || run.Launcher.Name != "nightly" {
		t.Fatalf("unexpected launcher: %#v", run)
	}
}

func TestJobRunInfoDistinguishesManualAndScheduledCronRuns(t *testing.T) {
	startedAt := metav1.NewTime(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	manual := jobRunInfo(&batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nightly-manual-1",
			Namespace: "ci",
			Annotations: map[string]string{
				"cronjob.kubernetes.io/instantiate":               "manual",
				"batch.kubernetes.io/cronjob-scheduled-timestamp": "2026-01-02T02:00:00Z",
			},
		},
		Status: batchv1.JobStatus{StartTime: &startedAt},
	})
	if manual.Trigger != "manual" || manual.ScheduledAt != "" {
		t.Fatalf("manual run trigger/schedule = %q/%q, want manual/empty", manual.Trigger, manual.ScheduledAt)
	}

	scheduled := jobRunInfo(&batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nightly-123",
			Namespace: "ci",
			Annotations: map[string]string{
				"batch.kubernetes.io/cronjob-scheduled-timestamp": "2026-01-02T02:00:00Z",
			},
		},
		Status: batchv1.JobStatus{StartTime: &startedAt},
	})
	if scheduled.Trigger != "schedule" || scheduled.ScheduledAt != "2026-01-02T02:00:00Z" {
		t.Fatalf("scheduled run trigger/schedule = %q/%q, want schedule/timestamp", scheduled.Trigger, scheduled.ScheduledAt)
	}
}

func TestFormatMetaTime(t *testing.T) {
	timestamp := metav1.NewTime(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	if got := formatMetaTime(&timestamp); got != "2026-01-02T03:04:05Z" {
		t.Fatalf("formatMetaTime() = %q", got)
	}
	if got := formatMetaTime(nil); got != "" {
		t.Fatalf("formatMetaTime(nil) = %q", got)
	}
}

func TestWorkloadParentGetErrorPreservesForbidden(t *testing.T) {
	err := apierrors.NewForbidden(schema.GroupResource{Group: "batch", Resource: "cronjobs"}, "nightly", nil)

	got := workloadParentGetError("cronjob", "ci", "nightly", err)

	if got.statusCode != 403 {
		t.Fatalf("statusCode = %d, want 403", got.statusCode)
	}
	if !strings.Contains(got.message, "insufficient permissions") {
		t.Fatalf("message = %q, want insufficient permissions", got.message)
	}
}

func TestWorkloadParentGetErrorClassifiesNotFoundAndUnexpectedErrors(t *testing.T) {
	notFound := workloadParentGetError("workflow", "ci", "nightly", fmt.Errorf("cache lookup: %w", k8score.ErrResourceNotFound))
	if notFound.statusCode != 404 {
		t.Fatalf("not found statusCode = %d, want 404", notFound.statusCode)
	}

	unexpected := workloadParentGetError("workflow", "ci", "nightly", errors.New("cache unavailable"))
	if unexpected.statusCode != 500 {
		t.Fatalf("unexpected statusCode = %d, want 500", unexpected.statusCode)
	}
	if !strings.Contains(unexpected.message, "cache unavailable") {
		t.Fatalf("message = %q, want original error context", unexpected.message)
	}
}

func TestWorkloadSelectorGetErrorPreservesKubernetesStatus(t *testing.T) {
	forbidden := fmt.Errorf("workflow dev/migration: %w", apierrors.NewForbidden(schema.GroupResource{Group: "argoproj.io", Resource: "workflows"}, "migration", nil))
	notFound := fmt.Errorf("job dev/nightly: %w", apierrors.NewNotFound(schema.GroupResource{Group: "batch", Resource: "jobs"}, "nightly"))

	if got := workloadSelectorGetError(forbidden); got.statusCode != 403 {
		t.Fatalf("forbidden statusCode = %d, want 403", got.statusCode)
	}
	if got := workloadSelectorGetError(notFound); got.statusCode != 404 {
		t.Fatalf("not found statusCode = %d, want 404", got.statusCode)
	}
	if got := workloadSelectorGetError(fmt.Errorf("workflow dev/migration: %w", k8score.ErrResourceNotFound)); got.statusCode != 404 {
		t.Fatalf("dynamic not found statusCode = %d, want 404", got.statusCode)
	}
	if got := workloadSelectorGetError(fmt.Errorf("%w: list jobs", k8s.ErrWorkloadAccessDenied)); got.statusCode != 403 {
		t.Fatalf("cache permission statusCode = %d, want 403", got.statusCode)
	}
	if got := workloadSelectorGetError(fmt.Errorf("rollout selector: %w", k8s.ErrWorkloadSelectorUnavailable)); got.statusCode != 400 {
		t.Fatalf("invalid selector statusCode = %d, want 400", got.statusCode)
	}
}

func TestShouldWaitForPodsInLogStream(t *testing.T) {
	cases := []struct {
		name     string
		kind     string
		metadata workloadLogMetadata
		want     bool
	}{
		{
			name: "pending job",
			kind: "jobs",
			metadata: workloadLogMetadata{
				EmptyReason: "no-pods",
			},
			want: true,
		},
		{
			name: "pending workflow",
			kind: "workflow",
			metadata: workloadLogMetadata{
				EmptyReason: "no-pods",
			},
			want: true,
		},
		{
			name: "terminal job pods gone",
			kind: "jobs",
			metadata: workloadLogMetadata{
				EmptyReason: "pods-gone",
			},
			want: false,
		},
		{
			name: "deployment ends without pods",
			kind: "deployments",
			metadata: workloadLogMetadata{
				EmptyReason: "no-pods",
			},
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldWaitForPodsInLogStream(tc.kind, tc.metadata); got != tc.want {
				t.Fatalf("shouldWaitForPodsInLogStream() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWorkloadLogEndPayloadIncludesEmptyMetadata(t *testing.T) {
	got := workloadLogEndPayload(workloadLogMetadata{
		EmptyReason:  "pods-gone",
		EmptyMessage: "finished and pods were removed",
		Command:      "kubectl logs job/nightly -n ci",
	})

	if got["reason"] != "pods-gone" || got["emptyReason"] != "pods-gone" {
		t.Fatalf("reason fields = %#v, want pods-gone", got)
	}
	if got["emptyMessage"] != "finished and pods were removed" {
		t.Fatalf("emptyMessage = %q", got["emptyMessage"])
	}
	if got["command"] != "kubectl logs job/nightly -n ci" {
		t.Fatalf("command = %q", got["command"])
	}
}

func TestJobSetDeletingMembersRetainTerminalOutcome(t *testing.T) {
	root := testJobSet("training", "root", "root-uid")
	deleted := metav1.Now()
	for _, test := range []struct {
		condition batchv1.JobConditionType
		phase     string
	}{{batchv1.JobFailed, "Failed"}, {batchv1.JobComplete, "Succeeded"}} {
		job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "member", Namespace: "training", DeletionTimestamp: &deleted}, Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: test.condition, Status: corev1.ConditionTrue}}}}
		got := jobSetMemberRunInfo(root, job)
		if got.Phase != test.phase || !got.Deleting || got.Active {
			t.Fatalf("deletion obscured outcome: %#v", got)
		}
	}
	runs := []WorkloadRun{{Name: "success", Phase: "Succeeded", JobSet: &JobSetMember{}}, {Name: "old-failure", Phase: "Failed", Deleting: true, JobSet: &JobSetMember{}}, {Name: "current-failure", Phase: "Failed", JobSet: &JobSetMember{}}}
	sortJobSetMembers(runs)
	if runs[0].Name != "current-failure" || runs[1].Name != "old-failure" {
		t.Fatalf("failed evidence demoted: %#v", runs)
	}
}

func TestJobSetDeletingMemberRetainsActivity(t *testing.T) {
	deleted := metav1.Now()
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "draining", DeletionTimestamp: &deleted}, Status: batchv1.JobStatus{Active: 1}}
	got := jobSetMemberRunInfo(testJobSet("training", "root", "root-uid"), job)
	if !got.Deleting || !got.Active || got.Phase != "Running" {
		t.Fatalf("deletion obscured activity: %#v", got)
	}
}

func TestWorkloadRunsHTTPContract(t *testing.T) {
	controller := true
	jobSet := testJobSet("training", "distributed", "jobset-current")
	emptyJobSet := testJobSet("training", "empty", "jobset-empty")
	member := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Namespace: "training", Name: "distributed-workers-0",
		OwnerReferences: []metav1.OwnerReference{{APIVersion: jobset.APIVersion, Kind: "JobSet", Name: "distributed", UID: "jobset-current", Controller: &controller}},
		Labels:          map[string]string{replicatedJobNameLabel: "workers", replicatedJobReplicasLabel: "1", jobSetJobIndexLabel: "0", jobSetGlobalReplicasLabel: "1", jobSetJobGlobalIndexLabel: "0", jobSetGroupNameLabel: "trainers", jobSetGroupReplicasLabel: "1", jobSetJobGroupIndexLabel: "0"},
		Annotations:     map[string]string{jobSetRestartAttemptAnnotation: "0", jobSetJobRestartAttemptAnnotation: "0"},
	}}
	ordinary := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "training", Name: "ordinary"}}
	cronJob := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Namespace: "training", Name: "empty"}}
	useTestResourceCache(t, fake.NewSimpleClientset(member, ordinary, cronJob))
	jobSetGVR := schema.GroupVersionResource{Group: "jobset.x-k8s.io", Version: "v1alpha2", Resource: "jobsets"}
	workflowGVR := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "workflows"}
	workflow := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "Workflow", "metadata": map[string]any{"name": "workflow", "namespace": "training"}}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{jobSetGVR: "JobSetList", workflowGVR: "WorkflowList"}, jobSet, emptyJobSet, workflow)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: jobSetGVR.Group, Version: jobSetGVR.Version, Name: jobSetGVR.Resource, Kind: "JobSet", Namespaced: true, Verbs: []string{"get", "list", "watch"}},
		{Group: workflowGVR.Group, Version: workflowGVR.Version, Name: workflowGVR.Resource, Kind: "Workflow", Namespaced: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	srv := &Server{}
	router := chi.NewRouter()
	router.Get("/api/workloads/{kind}/{namespace}/{name}/runs", srv.handleWorkloadRuns)
	for _, tc := range []struct {
		path, collection, group string
		count                   int
		member                  bool
	}{
		{"jobsets/training/distributed", "members", "batch", 1, true},
		{"jobsets/training/empty", "members", "", 0, false},
		{"cronjobs/training/empty", "runs", "", 0, false},
		{"jobs/training/ordinary", "runs", "batch", 1, false},
		{"jobs/training/distributed-workers-0", "runs", "batch", 1, false},
		{"workflows/training/workflow", "runs", "argoproj.io", 1, false},
	} {
		t.Run(tc.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest("GET", "/api/workloads/"+tc.path+"/runs", nil))
			if recorder.Code != 200 {
				t.Fatalf("status %d: %s", recorder.Code, recorder.Body.String())
			}
			var got map[string]any
			if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			runs, ok := got["runs"].([]any)
			if !ok || len(runs) != tc.count || got["collection"] != tc.collection || got["total"] != float64(tc.count) || got["truncated"] != false {
				t.Fatalf("unexpected collection: %s", recorder.Body.String())
			}
			if tc.count == 0 {
				return
			}
			run := runs[0].(map[string]any)
			if run["group"] != tc.group {
				t.Fatalf("group = %v", run["group"])
			}
			metadata, exists := run["jobset"]
			if exists != tc.member {
				t.Fatalf("unexpected member metadata: %v", run)
			}
			if tc.member {
				want := map[string]any{"replicatedJob": "workers", "replicatedJobReplicas": "1", "jobIndex": "0", "globalReplicas": "1", "globalIndex": "0", "groupName": "trainers", "groupReplicas": "1", "groupIndex": "0", "restartAttempt": "0", "jobRestartAttempt": "0"}
				if !reflect.DeepEqual(metadata, want) {
					t.Fatalf("metadata = %v, want %v", metadata, want)
				}
				for key := range want {
					if _, exists := run[key]; exists {
						t.Fatalf("native field %s leaked into shared run", key)
					}
				}
			}
		})
	}
}

func TestCronJobRunsRejectPredecessorAndWrongGroup(t *testing.T) {
	controller := true
	cj := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Namespace: "ci", Name: "nightly", UID: "current"}}
	job := func(name, uid, group string) *batchv1.Job {
		return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "ci", Name: name,
			OwnerReferences: []metav1.OwnerReference{{APIVersion: group + "/v1", Kind: "CronJob", Name: cj.Name, UID: types.UID(uid), Controller: &controller}},
		}}
	}
	useTestResourceCache(t, fake.NewSimpleClientset(cj,
		job("current-run", "current", "batch"),
		job("predecessor-run", "deleted", "batch"),
		job("different-controller", "current", "example.com"),
	))
	runs, err := (&Server{}).getWorkloadRuns(context.Background(), "cronjobs", "ci", cj.Name, nil, true)
	if err != nil || len(runs) != 1 || runs[0].Name != "current-run" {
		t.Fatalf("runs=%+v error=%v, want only current incarnation", runs, err)
	}
}

// The member API must list exactly the members the shared vectors name; the
// topology graph draws its JobSet → Job edges from the same file.
func TestJobSetMemberRunsAgreeWithMembershipVectors(t *testing.T) {
	raw, err := os.ReadFile("../../pkg/jobset/testdata/membership.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		JobSet  map[string]any `json:"jobSet"`
		Jobs    []batchv1.Job  `json:"jobs"`
		Members []string       `json:"members"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	jobs := make([]*batchv1.Job, 0, len(vectors.Jobs))
	for i := range vectors.Jobs {
		jobs = append(jobs, &vectors.Jobs[i])
	}
	result := jobSetMemberRuns(&unstructured.Unstructured{Object: vectors.JobSet}, jobs, jobSetMemberQuery{})
	var got []string
	for _, run := range result.Runs {
		got = append(got, run.Name)
	}
	sort.Strings(got)
	want := append([]string(nil), vectors.Members...)
	sort.Strings(want)
	if !slices.Equal(got, want) || result.Total != len(want) {
		t.Fatalf("member runs = %v (total %d), want %v", got, result.Total, want)
	}
}

// The informer cache trims Workflows, and these rows are read from it.
func TestWorkflowRowsReadTheSameFromATrimmedWorkflow(t *testing.T) {
	whole := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Workflow",
		"metadata": map[string]any{"name": "build-1", "namespace": "ci"},
		"spec":     map[string]any{"workflowTemplateRef": map[string]any{"name": "build"}},
		"status": map[string]any{
			"phase": "Running", "progress": "1/4", "startedAt": "2026-01-01T00:00:00Z",
			"nodes": map[string]any{
				"dag": map[string]any{"type": "DAG", "phase": "Running"},
				"a":   map[string]any{"type": "Pod", "phase": "Succeeded", "templateName": "step"},
				"b":   map[string]any{"type": "Pod", "phase": "Error", "templateName": "step"},
				"c":   map[string]any{"type": "Pod", "phase": "Running", "templateName": "step"},
				"d":   map[string]any{"type": "Pod", "phase": "Pending", "templateName": "step"},
			},
			"storedWorkflowTemplateSpec": map[string]any{"templates": []any{
				map[string]any{"name": "main", "dag": map[string]any{}},
				map[string]any{"name": "step", "container": map[string]any{"image": "example.com/build:v1", "args": []any{"make"}}},
			}},
		},
	}}
	cached, err := k8score.DropUnstructuredManagedFields(whole.DeepCopy())
	if err != nil {
		t.Fatal(err)
	}
	trimmed := cached.(*unstructured.Unstructured)
	want := workflowRunInfo(whole)
	if want.PodTotal != 4 || workflowPrimaryImage(whole) == "" {
		t.Fatalf("fixture has nothing to lose: %+v", want)
	}
	if got := workflowRunInfo(trimmed); !reflect.DeepEqual(got, want) {
		t.Errorf("run = %+v, want %+v", got, want)
	}
	if got, want := workflowPrimaryImage(trimmed), workflowPrimaryImage(whole); got != want {
		t.Errorf("image = %q, want %q", got, want)
	}
}
