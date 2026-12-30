package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

func TestApplyMCPTerminalJobEmptyState(t *testing.T) {
	metadata := mcpWorkloadLogEmptyMetadata{
		Reason:  "no-pods",
		Message: "No pods found for this Job yet.",
		Command: "kubectl logs job/nightly -n ci",
	}
	job := &batchv1.Job{
		Status: batchv1.JobStatus{
			Conditions: []batchv1.JobCondition{
				{
					Type:   batchv1.JobComplete,
					Status: corev1.ConditionTrue,
				},
			},
		},
	}

	applyMCPTerminalJobEmptyState(&metadata, job, "ci", "nightly")

	if metadata.Reason != "pods-gone" {
		t.Fatalf("Reason = %q, want pods-gone", metadata.Reason)
	}
	if !strings.Contains(metadata.Message, "finished") || !strings.Contains(metadata.Message, "conditions and events") {
		t.Fatalf("Message = %q, want terminal inspection guidance", metadata.Message)
	}
	if metadata.Command != "kubectl describe job/nightly -n ci" {
		t.Fatalf("Command = %q", metadata.Command)
	}
}

func TestWorkloadSelectorMCPError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "missing lister is forbidden",
			err:  fmt.Errorf("%w: list jobs", k8s.ErrWorkloadAccessDenied),
			want: "forbidden: cannot access job ci/nightly",
		},
		{
			name: "kubernetes forbidden is explicit",
			err: apierrors.NewForbidden(
				schema.GroupResource{Group: "batch", Resource: "jobs"},
				"nightly",
				fmt.Errorf("denied"),
			),
			want: "forbidden: cannot access job ci/nightly",
		},
		{
			name: "not found is actionable",
			err: apierrors.NewNotFound(
				schema.GroupResource{Group: "batch", Resource: "jobs"},
				"nightly",
			),
			want: "resource not found:",
		},
		{
			name: "invalid selector is explicit",
			err:  fmt.Errorf("rollout selector: %w", k8s.ErrWorkloadSelectorUnavailable),
			want: "invalid job ci/nightly:",
		},
		{
			name: "a workload the synced cache does not hold is not found",
			err:  fmt.Errorf("%w: Job ci/nightly", k8s.ErrWorkloadNotFound),
			want: "resource not found:",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := workloadSelectorMCPError(context.Background(), tt.err, "job", "ci", "nightly")
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %q, want substring %q", err, tt.want)
			}
		})
	}
}

func TestWorkloadSelectorMCPErrorNamesAnAbsentRolloutCRD(t *testing.T) {
	err := workloadSelectorMCPError(context.Background(), fmt.Errorf("%w: read Rollout", k8s.ErrUnknownDynamicKind), "rollouts", "shop", "api")
	if err.Error() != "Rollout (argoproj.io) is not installed or not yet discovered in this cluster" {
		t.Fatalf("error = %q", err)
	}
}

func TestApplyMCPTerminalWorkflowEmptyStateWithArchiveLogs(t *testing.T) {
	metadata := mcpWorkloadLogEmptyMetadata{
		Reason:  "no-pods",
		Message: "No Workflow pods found yet.",
		Command: "argo logs nightly -n ci",
	}
	workflow := map[string]any{
		"status": map[string]any{
			"phase": "Succeeded",
		},
		"spec": map[string]any{
			"archiveLogs": true,
		},
	}

	applyMCPTerminalWorkflowEmptyState(&metadata, workflow, "ci", "nightly")

	if metadata.Reason != "pods-gone" {
		t.Fatalf("Reason = %q, want pods-gone", metadata.Reason)
	}
	if !strings.Contains(metadata.Message, "Archived logs") || !strings.Contains(metadata.Message, "argo logs nightly -n ci") {
		t.Fatalf("Message = %q, want archived-log guidance", metadata.Message)
	}
	if metadata.Command != "argo logs nightly -n ci" {
		t.Fatalf("Command = %q", metadata.Command)
	}
}

func TestDescribeNodeDrain(t *testing.T) {
	daemonSetSkip := k8score.PodDrainDecision{Namespace: "kube-system", Name: "agent", Outcome: k8score.DrainOutcomeSkip, Reason: "managed by a DaemonSet", ExpectedSkip: true}
	bareSkip := k8score.PodDrainDecision{Namespace: "shop", Name: "debug", Outcome: k8score.DrainOutcomeSkip, Reason: "not managed by a controller"}

	tests := []struct {
		name        string
		result      k8s.DrainResult
		wantStatus  string
		wantContain []string
		wantAbsent  []string
	}{
		{
			name:        "a skipped bare pod is still on the node",
			result:      k8s.DrainResult{EvictedPods: []string{"shop/web-1"}, SkippedPods: []k8score.PodDrainDecision{bareSkip}, WaitedForDeletion: true},
			wantStatus:  "partial",
			wantContain: []string{"Skipped pods requiring attention: 1", "Do not take the node down"},
			wantAbsent:  []string{"confirmed gone"},
		},
		{
			name:        "DaemonSet pods do not stop the node being drained",
			result:      k8s.DrainResult{EvictedPods: []string{"shop/web-1"}, SkippedPods: []k8score.PodDrainDecision{daemonSetSkip}, WaitedForDeletion: true},
			wantStatus:  "ok",
			wantContain: []string{"1 pod removed and confirmed gone", "Pods left in place by design: 1"},
		},
		{
			name:        "failed evictions are partial",
			result:      k8s.DrainResult{EvictedPods: []string{"shop/web-1"}, Errors: []string{"shop/db-1: refused"}, WaitedForDeletion: true},
			wantStatus:  "partial",
			wantContain: []string{"Failed evictions: 1"},
		},
		{
			name:        "pending pods are partial",
			result:      k8s.DrainResult{EvictedPods: []string{"shop/web-1"}, PendingPods: []string{"shop/web-1"}, WaitedForDeletion: true},
			wantStatus:  "partial",
			wantContain: []string{"Evicted pods still on the node: 1"},
		},
		{
			name:        "nothing to evict says so",
			result:      k8s.DrainResult{WaitedForDeletion: false},
			wantStatus:  "ok",
			wantContain: []string{"nothing to evict"},
			wantAbsent:  []string{"may still be terminating", "0 evictions"},
		},
		{
			name:        "not waiting keeps the terminating caveat",
			result:      k8s.DrainResult{EvictedPods: []string{"shop/web-1"}},
			wantStatus:  "ok",
			wantContain: []string{"1 accepted; pod deletion has not been confirmed"},
		},
		{
			name:        "not waiting with already-terminating pods only is started",
			result:      k8s.DrainResult{TerminatingPods: []string{"shop/web-old"}},
			wantStatus:  "ok",
			wantContain: []string{"Drain started on node worker-1: 1 already-terminating pod still leaving; pod deletion has not been confirmed"},
			wantAbsent:  []string{"Drain complete", "nothing to evict"},
		},
		{
			name:        "waited for already-terminating pods only is complete",
			result:      k8s.DrainResult{TerminatingPods: []string{"shop/web-old"}, WaitedForDeletion: true},
			wantStatus:  "ok",
			wantContain: []string{"Drain complete on node worker-1: 1 already-terminating pod confirmed gone"},
			wantAbsent:  []string{"nothing to evict"},
		},
		{
			name:        "pending already-terminating pods are partial",
			result:      k8s.DrainResult{TerminatingPods: []string{"shop/web-old"}, PendingPods: []string{"shop/web-old"}, WaitedForDeletion: true},
			wantStatus:  "partial",
			wantContain: []string{"Terminating pods still on the node: 1"},
		},
		{
			name:        "mixed evicted and terminating drain with pending pod uses neutral wording",
			result:      k8s.DrainResult{EvictedPods: []string{"shop/web-1"}, TerminatingPods: []string{"shop/web-old"}, PendingPods: []string{"shop/web-old"}, WaitedForDeletion: true},
			wantStatus:  "partial",
			wantContain: []string{"Pods still on the node: 1"},
			wantAbsent:  []string{"Evicted pods still on the node"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, msg := describeNodeDrain("worker-1", &tt.result)
			if status != tt.wantStatus {
				t.Fatalf("status = %q, want %q (message %q)", status, tt.wantStatus, msg)
			}
			for _, want := range tt.wantContain {
				if !strings.Contains(msg, want) {
					t.Errorf("message %q missing %q", msg, want)
				}
			}
			for _, absent := range tt.wantAbsent {
				if strings.Contains(msg, absent) {
					t.Errorf("message %q must not contain %q", msg, absent)
				}
			}
		})
	}
}

func TestSkippedPodsForMCPKeepsReasons(t *testing.T) {
	got := skippedPodsForMCP([]k8score.PodDrainDecision{{Namespace: "shop", Name: "debug", Reason: "not managed by a controller"}})
	if len(got) != 1 || got[0].Pod != "shop/debug" || got[0].Reason != "not managed by a controller" {
		t.Fatalf("got %+v", got)
	}
	if got := skippedPodsForMCP(nil); got == nil || len(got) != 0 {
		t.Fatalf("no skips must serialize as an empty list, got %#v", got)
	}
}

func TestDescribeNodeDrainExpectedExclusionsAndUnknownState(t *testing.T) {
	for _, mutate := range []func(*corev1.Pod){
		func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded },
		func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed },
		func(p *corev1.Pod) { p.Annotations = map[string]string{corev1.MirrorPodAnnotationKey: "static"} },
	} {
		pod := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "excluded", Namespace: "system"}}
		mutate(&pod)
		decision := k8score.ClassifyPodForDrain(pod, k8score.DrainOptions{IgnoreDaemonSets: true}, nil)
		status, message := describeNodeDrain("worker", &k8s.DrainResult{SkippedPods: []k8score.PodDrainDecision{decision}})
		if status != "ok" || !strings.Contains(message, "left in place by design") || strings.Contains(message, "Do not take the node down") {
			t.Fatalf("expected exclusion became a blocker: %s %s", status, message)
		}
	}
	status, message := describeNodeDrain("worker", &k8s.DrainResult{EvictedPods: []string{"shop/web"}, WaitedForDeletion: true, UnconfirmedPods: []string{"shop/web"}, VerificationError: "pod listing unavailable"})
	if status != "partial" || !strings.Contains(message, "Could not confirm") || !strings.Contains(message, "pod listing unavailable") || strings.Contains(message, "still on the node") {
		t.Fatalf("wrong unknown result: %s %s", status, message)
	}
	status, message = describeNodeDrain("worker", &k8s.DrainResult{EvictedPods: []string{"shop/web"}})
	if status != "ok" || !strings.HasPrefix(message, "Evictions started") || strings.Contains(message, "Drain complete") {
		t.Fatalf("admission-only result overclaims: %s %s", status, message)
	}
}

func TestRollbackResult(t *testing.T) {
	unchanged := fmt.Errorf("revision 2 of Deployment ns/web: %w", rollouts.ErrTemplateUnchanged)
	resp, err := rollbackResult("deployments", "ns", "web", 2, unchanged)
	if err != nil {
		t.Fatalf("a no-op rollback must not be an error, got %v", err)
	}
	if resp["status"] != "unchanged" || resp["next"] != nil {
		t.Fatalf("no-op result = %v, want status unchanged and no next step", resp)
	}
	if msg, _ := resp["message"].(string); !strings.Contains(msg, "already matches revision 2") {
		t.Fatalf("no-op message = %q", msg)
	}

	paused := fmt.Errorf("Deployment ns/web: %w", k8score.ErrWorkloadPaused)
	if _, err := rollbackResult("deployments", "ns", "web", 2, paused); err == nil || !errors.Is(err, k8score.ErrWorkloadPaused) || !strings.Contains(err.Error(), "action=resume") {
		t.Fatalf("paused rollback error = %v, want a failure that names action=resume", err)
	}

	resp, err = rollbackResult("deployments", "ns", "web", 2, nil)
	if err != nil || resp["status"] != "ok" || resp["next"] == nil {
		t.Fatalf("success result = %v, %v", resp, err)
	}
}

func TestManageWorkloadRestartConfirmation(t *testing.T) {
	native := []string{"spec", "template", "metadata", "annotations", k8score.RestartedAtAnnotation}
	for _, tc := range []struct {
		kind     string
		gvr      schema.GroupVersionResource
		path     []string
		guidance string
	}{
		{"Deployment", deploymentsGVR, native, "wait_for Deployment"},
		{"StatefulSet", schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "statefulsets"}, native, "partition"},
		{"DaemonSet", schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "daemonsets"}, native, "OnDelete"},
		{"Rollout", rollouts.GVR, []string{"spec", rollouts.RestartAtField}, "spec.restartAt"},
	} {
		for _, admission := range []string{"stored", "removed", "rewritten"} {
			t.Run(tc.kind+"/"+admission, func(t *testing.T) {
				obj := &unstructured.Unstructured{}
				obj.SetGroupVersionKind(tc.gvr.GroupVersion().WithKind(tc.kind))
				obj.SetName("web")
				obj.SetNamespace("shop")
				resource := k8s.APIResource{Group: tc.gvr.Group, Version: tc.gvr.Version, Kind: tc.kind, Name: tc.gvr.Resource, Namespaced: true, Verbs: []string{"get", "patch"}}
				dyn := setupMCPDynamicResource(t, tc.gvr, tc.kind+"List", resource, obj).(*dynamicfake.FakeDynamicClient)
				const replacement = "2000-01-01T00:00:00Z"
				if admission != "stored" {
					dyn.PrependReactor("patch", tc.gvr.Resource, func(clienttesting.Action) (bool, runtime.Object, error) {
						post := obj.DeepCopy()
						if admission == "rewritten" {
							if err := unstructured.SetNestedField(post.Object, replacement, tc.path...); err != nil {
								t.Fatal(err)
							}
						}
						return true, post, nil
					})
				}
				res, _, err := handleManageWorkload(t.Context(), nil, manageWorkloadInput{Action: "restart", Kind: tc.kind, Namespace: "shop", Name: "web"})
				if err != nil {
					t.Fatal(err)
				}
				body := decodeToolResult(t, res)
				if admission == "stored" {
					if body["status"] != "ok" || !strings.Contains(toolResultText(t, res), tc.guidance) {
						t.Fatalf("stored restart = %v", body)
					}
					return
				}
				text := toolResultText(t, res)
				if body["status"] != "unconfirmed" || !strings.Contains(text, "before retrying") || strings.Contains(text, replacement) || strings.Contains(text, "wait_for") {
					t.Fatalf("unconfirmed restart = %v", body)
				}
			})
		}
	}
}

func TestRestartFailureNamesResumeForAPausedDeployment(t *testing.T) {
	paused := fmt.Errorf("Deployment ns/web: %w", k8score.ErrRestartPaused)
	if err := restartFailure(paused); !errors.Is(err, k8score.ErrRestartPaused) || !strings.Contains(err.Error(), "action=resume") {
		t.Fatalf("paused restart error = %v, want a failure that names action=resume", err)
	}
	if err := restartFailure(errors.New("forbidden")); strings.Contains(err.Error(), "action=resume") {
		t.Fatalf("other restart error = %v, should not point at resume", err)
	}
}
