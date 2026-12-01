package resourceactions

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

var testWorkflowGVR = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "workflows"}

func testWorkflowResolver(group, kind, resource string) (schema.GroupVersionResource, bool) {
	if group == "argoproj.io" && (kind == "Workflow" || resource == "workflows") {
		return testWorkflowGVR, true
	}
	return schema.GroupVersionResource{}, false
}

func makeTestWorkflow(uid, rv, phase, shutdown string) *unstructured.Unstructured {
	spec := map[string]any{"workflowTemplateRef": map[string]any{"name": "migrate"}}
	if shutdown != "" {
		spec["shutdown"] = shutdown
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Workflow",
		"metadata": map[string]any{
			"namespace":       "jobs",
			"name":            "migrate-1",
			"uid":             uid,
			"resourceVersion": rv,
			"generation":      int64(1),
		},
		"spec":   spec,
		"status": map[string]any{"phase": phase},
	}}
}

func newTestWorkflowClient(objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		testWorkflowGVR: "WorkflowList",
	}, objs...)
}

func TestWorkflowStopEligibilityAndRefusals(t *testing.T) {
	eng := DefaultEngine()
	def, ok := eng.Lookup(pkgactions.ActionWorkflowStop)
	if !ok {
		t.Fatalf("missing %s in DefaultEngine", pkgactions.ActionWorkflowStop)
	}

	tests := []struct {
		name        string
		mutate      func(*unstructured.Unstructured)
		wantContain []string
		forbid      []string
	}{
		{
			name: "terminating_deletion_timestamp",
			mutate: func(u *unstructured.Unstructured) {
				u.Object["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-01T12:00:00Z"
			},
			wantContain: []string{"terminating"},
		},
		{
			name: "terminal_succeeded_beats_stop_noop",
			mutate: func(u *unstructured.Unstructured) {
				u.Object["status"].(map[string]any)["phase"] = "Succeeded"
				u.Object["spec"].(map[string]any)["shutdown"] = k8score.WorkflowShutdownStop
			},
			wantContain: []string{"finished", "Succeeded"},
		},
		{
			name: "terminal_failed_beats_stop_noop",
			mutate: func(u *unstructured.Unstructured) {
				u.Object["status"].(map[string]any)["phase"] = "Failed"
				u.Object["spec"].(map[string]any)["shutdown"] = k8score.WorkflowShutdownStop
			},
			wantContain: []string{"finished", "Failed"},
		},
		{
			name: "terminal_error",
			mutate: func(u *unstructured.Unstructured) {
				u.Object["status"].(map[string]any)["phase"] = "Error"
			},
			wantContain: []string{"finished", "Error"},
		},
		{
			name: "existing_terminate_refused_with_plain_explanation",
			mutate: func(u *unstructured.Unstructured) {
				u.Object["spec"].(map[string]any)["shutdown"] = k8score.WorkflowShutdownTerminate
			},
			wantContain: []string{"Terminate", "exit handlers", "cannot reverse"},
		},
		{
			name: "unknown_nonempty_shutdown_refused_and_redacted",
			mutate: func(u *unstructured.Unstructured) {
				u.Object["spec"].(map[string]any)["shutdown"] = "secret-custom-mode"
			},
			wantContain: []string{"unrecognized", "/spec/shutdown"},
			forbid:      []string{"secret-custom-mode"},
		},
		{
			name: "malformed_status_phase",
			mutate: func(u *unstructured.Unstructured) {
				u.Object["status"].(map[string]any)["phase"] = int64(42)
			},
			wantContain: []string{"/status/phase"},
		},
		{
			name: "malformed_status_not_object",
			mutate: func(u *unstructured.Unstructured) {
				u.Object["status"] = "Running"
			},
			wantContain: []string{"/status/phase"},
		},
		{
			name: "malformed_spec_not_object",
			mutate: func(u *unstructured.Unstructured) {
				u.Object["spec"] = "bad"
			},
			wantContain: []string{"/spec"},
		},
		{
			name: "malformed_shutdown_not_string",
			mutate: func(u *unstructured.Unstructured) {
				u.Object["spec"].(map[string]any)["shutdown"] = true
			},
			wantContain: []string{"/spec/shutdown"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			wf := makeTestWorkflow("wf-uid-1", "10", "Running", "")
			tc.mutate(wf)
			client := newTestWorkflowClient(wf)
			_, err := eng.Preview(context.Background(), def, ActionCall{
				Client:     client,
				ResolveGVR: testWorkflowResolver,
			}, pkgactions.PreviewRequest{
				Target: pkgactions.TargetRef{Namespace: "jobs", Name: "migrate-1"},
			})
			if err == nil || err.Status != http.StatusUnprocessableEntity || err.Code != pkgactions.ErrCodeActionNotApplicable {
				t.Fatalf("Preview err = %+v, want 422 action_not_applicable", err)
			}
			for _, want := range tc.wantContain {
				if !strings.Contains(err.Message, want) {
					t.Errorf("message %q missing %q", err.Message, want)
				}
			}
			for _, bad := range tc.forbid {
				if strings.Contains(err.Message, bad) {
					t.Errorf("message %q leaked %q", err.Message, bad)
				}
			}
		})
	}
}

func TestWorkflowStopDigestStabilityAndSpecDrift(t *testing.T) {
	eng := DefaultEngine()
	def, _ := eng.Lookup(pkgactions.ActionWorkflowStop)

	pending := makeTestWorkflow("wf-uid-1", "10", "Pending", "")
	client := newTestWorkflowClient(pending)

	prevPending, err := eng.Preview(context.Background(), def, ActionCall{
		Client:     client,
		ResolveGVR: testWorkflowResolver,
	}, pkgactions.PreviewRequest{
		Target: pkgactions.TargetRef{Namespace: "jobs", Name: "migrate-1"},
	})
	if err != nil {
		t.Fatalf("pending Preview: %+v", err)
	}
	if prevPending.Detail != nil {
		t.Fatalf("expected omitted detail, got %#v", prevPending.Detail)
	}
	if !strings.Contains(prevPending.Summary, "Request a stop") || !strings.Contains(prevPending.Summary, "exit handlers") {
		t.Fatalf("unexpected active summary: %q", prevPending.Summary)
	}
	if strings.Contains(strings.ToLower(prevPending.Summary), "running steps finish") {
		t.Fatalf("summary must not promise running steps finish: %q", prevPending.Summary)
	}

	// Transition Pending -> Running with startedAt, node progress, RV, and generation churn.
	running := pending.DeepCopy()
	running.SetResourceVersion("19")
	running.SetGeneration(4)
	running.Object["status"] = map[string]any{
		"phase":             "Running",
		"startedAt":         "2026-12-01T12:00:05Z",
		"progress":          "2/5",
		"message":           "step-2 running",
		"nodes":             map[string]any{"n1": map[string]any{"phase": "Running"}},
		"conditions":        []any{map[string]any{"type": "PodRunning", "status": "True"}},
		"resourcesDuration": map[string]any{"cpu": int64(12)},
	}
	if err := client.Tracker().Update(testWorkflowGVR, running, "jobs"); err != nil {
		t.Fatal(err)
	}

	prevRunning, err := eng.Preview(context.Background(), def, ActionCall{
		Client:     client,
		ResolveGVR: testWorkflowResolver,
	}, pkgactions.PreviewRequest{
		Target: pkgactions.TargetRef{Namespace: "jobs", Name: "migrate-1"},
	})
	if err != nil {
		t.Fatalf("running Preview: %+v", err)
	}
	if prevRunning.FromPreview.Digest != prevPending.FromPreview.Digest {
		t.Fatalf("Pending->Running + status/generation churn changed digest:\npending: %s\nrunning: %s",
			prevPending.FromPreview.Digest, prevRunning.FromPreview.Digest)
	}

	// Spec mutation must invalidate the preview digest and refuse with 409 preview_mismatch (0 PATCHes).
	specEdited := running.DeepCopy()
	specEdited.Object["spec"].(map[string]any)["suspend"] = true
	specEdited.SetResourceVersion("20")
	if err := client.Tracker().Update(testWorkflowGVR, specEdited, "jobs"); err != nil {
		t.Fatal(err)
	}
	_, _, _, execErr := eng.Execute(context.Background(), def, ActionCall{
		Client:     client,
		ResolveGVR: testWorkflowResolver,
	}, pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "jobs", Name: "migrate-1"},
		ExecutionID: "wf-spec-drift",
		FromPreview: &prevPending.FromPreview,
	})
	if execErr == nil || execErr.Status != http.StatusConflict || execErr.Code != pkgactions.ErrCodePreviewMismatch || execErr.Retry != pkgactions.RetryReapprove {
		t.Fatalf("spec drift Execute err = %+v, want 409 preview_mismatch/reapprove", execErr)
	}
	for _, a := range client.Actions() {
		if a.GetVerb() == "patch" {
			t.Fatalf("spec drift unexpectedly dispatched patch: %#v", a)
		}
	}
}

func TestWorkflowStopUnconfirmedReceiptReturnsDispatchUnknown(t *testing.T) {
	eng := DefaultEngine()
	def, _ := eng.Lookup(pkgactions.ActionWorkflowStop)

	for _, tc := range []struct {
		name     string
		returned *unstructured.Unstructured
	}{
		{"stripped_shutdown", makeTestWorkflow("wf-uid-1", "11", "Running", "")},
		{"rewritten_to_terminate", makeTestWorkflow("wf-uid-1", "11", "Running", k8score.WorkflowShutdownTerminate)},
		{"wrong_uid", makeTestWorkflow("wf-uid-other", "11", "Running", k8score.WorkflowShutdownStop)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newTestWorkflowClient(makeTestWorkflow("wf-uid-1", "10", "Running", ""))
			prev, err := eng.Preview(context.Background(), def, ActionCall{
				Client:     client,
				ResolveGVR: testWorkflowResolver,
			}, pkgactions.PreviewRequest{
				Target: pkgactions.TargetRef{Namespace: "jobs", Name: "migrate-1"},
			})
			if err != nil {
				t.Fatalf("Preview: %+v", err)
			}
			client.PrependReactor("patch", "workflows", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, tc.returned, nil
			})

			_, _, _, execErr := eng.Execute(context.Background(), def, ActionCall{
				Client:     client,
				ResolveGVR: testWorkflowResolver,
			}, pkgactions.ExecuteRequest{
				Target:      pkgactions.TargetRef{Namespace: "jobs", Name: "migrate-1"},
				ExecutionID: "wf-" + tc.name,
				FromPreview: &prev.FromPreview,
			})
			if execErr == nil || execErr.Status != http.StatusServiceUnavailable ||
				execErr.Code != pkgactions.ErrCodeDispatchUnknown ||
				execErr.Dispatch != pkgactions.DispatchUnknown ||
				execErr.Retry != pkgactions.RetryNone {
				t.Fatalf("Execute err = %+v, want 503 dispatch_unknown/unknown/none", execErr)
			}
		})
	}
}
