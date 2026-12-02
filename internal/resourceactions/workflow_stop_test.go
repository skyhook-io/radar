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

func previewTestWorkflow(eng *Engine, def ActionDefinition, client *dynamicfake.FakeDynamicClient) (*pkgactions.PreviewResponse, *Error) {
	return eng.Preview(context.Background(), def, ActionCall{
		Client:     client,
		ResolveGVR: testWorkflowResolver,
	}, pkgactions.PreviewRequest{
		Target: pkgactions.TargetRef{Namespace: "jobs", Name: "migrate-1"},
	})
}

func executeTestWorkflow(eng *Engine, def ActionDefinition, client *dynamicfake.FakeDynamicClient, execID string, from *pkgactions.FromPreview) (*pkgactions.ExecuteResponse, *Error) {
	res, _, _, err := eng.Execute(context.Background(), def, ActionCall{
		Client:     client,
		ResolveGVR: testWorkflowResolver,
	}, pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "jobs", Name: "migrate-1"},
		ExecutionID: execID,
		FromPreview: from,
	})
	return res, err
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
		{
			name: "malformed_suspend_not_bool",
			mutate: func(u *unstructured.Unstructured) {
				u.Object["spec"].(map[string]any)["suspend"] = "true"
			},
			wantContain: []string{"/spec/suspend"},
		},
		{
			name: "malformed_synchronization_not_object",
			mutate: func(u *unstructured.Unstructured) {
				u.Object["spec"].(map[string]any)["synchronization"] = "lock"
			},
			wantContain: []string{"/spec/synchronization"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			wf := makeTestWorkflow("wf-uid-1", "10", "Running", "")
			tc.mutate(wf)
			_, err := previewTestWorkflow(eng, def, newTestWorkflowClient(wf))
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

	prevPending, err := previewTestWorkflow(eng, def, client)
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
		"nodes":             map[string]any{"n1": map[string]any{"phase": "Running"}},
		"conditions":        []any{map[string]any{"type": "PodRunning", "status": "True"}},
		"resourcesDuration": map[string]any{"cpu": int64(12)},
	}
	if err := client.Tracker().Update(testWorkflowGVR, running, "jobs"); err != nil {
		t.Fatal(err)
	}

	prevRunning, err := previewTestWorkflow(eng, def, client)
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
	_, execErr := executeTestWorkflow(eng, def, client, "wf-spec-drift", &prevPending.FromPreview)
	if execErr == nil || execErr.Status != http.StatusConflict || execErr.Code != pkgactions.ErrCodePreviewMismatch || execErr.Retry != pkgactions.RetryReapprove {
		t.Fatalf("spec drift Execute err = %+v, want 409 preview_mismatch/reapprove", execErr)
	}
	for _, a := range client.Actions() {
		if a.GetVerb() == "patch" {
			t.Fatalf("spec drift unexpectedly dispatched patch: %#v", a)
		}
	}

	// Active Workflow already at spec.shutdown=Stop is a no-op with 0 PATCHes.
	stoppedClient := newTestWorkflowClient(makeTestWorkflow("wf-uid-2", "11", "Running", k8score.WorkflowShutdownStop))
	noopPrev, err := previewTestWorkflow(eng, def, stoppedClient)
	if err != nil || len(noopPrev.Changes) != 0 || !strings.Contains(noopPrev.Summary, "already has a stop requested") {
		t.Fatalf("noop Preview = (%+v, %+v)", noopPrev, err)
	}
	noopRes, execErr := executeTestWorkflow(eng, def, stoppedClient, "wf-stop-noop", &noopPrev.FromPreview)
	if execErr != nil || noopRes.Outcome != pkgactions.OutcomeNoop || len(noopRes.Effects) != 0 {
		t.Fatalf("noop Execute = (%+v, %+v)", noopRes, execErr)
	}
	for _, a := range stoppedClient.Actions() {
		if a.GetVerb() == "patch" {
			t.Fatalf("noop unexpectedly dispatched patch: %#v", a)
		}
	}
}

func TestWorkflowStopPreviewCaveats(t *testing.T) {
	eng := DefaultEngine()
	def, _ := eng.Lookup(pkgactions.ActionWorkflowStop)

	t.Run("suspended_spec", func(t *testing.T) {
		wf := makeTestWorkflow("wf-uid-susp", "10", "Running", "")
		wf.Object["spec"].(map[string]any)["suspend"] = true

		prev, err := previewTestWorkflow(eng, def, newTestWorkflowClient(wf))
		if err != nil || len(prev.Changes) != 1 || prev.Changes[0].Deltas[0].After != k8score.WorkflowShutdownStop {
			t.Fatalf("suspended Preview = (%+v, %+v), want available Stop delta", prev, err)
		}
		if !strings.Contains(prev.Summary, "spec.suspend is true") || !strings.Contains(prev.Summary, "exit handlers can be delayed until the workflow is resumed") {
			t.Fatalf("suspended summary missing caveat: %q", prev.Summary)
		}
		if strings.Contains(prev.Summary, "still queued") {
			t.Fatalf("suspended summary unexpectedly included lock caveat: %q", prev.Summary)
		}
	})

	t.Run("pending_or_uninitialized_workflow_lock", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			phase string
			sync  map[string]any
		}{
			{"pending_mutex", "Pending", map[string]any{"mutex": map[string]any{"name": "migrate-lock"}}},
			{"uninitialized_semaphores", "", map[string]any{"semaphores": []any{map[string]any{"configMapKeyRef": map[string]any{"name": "locks", "key": "wf"}}}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				wf := makeTestWorkflow("wf-uid-lock", "10", tc.phase, "")
				wf.Object["spec"].(map[string]any)["synchronization"] = tc.sync
				client := newTestWorkflowClient(wf)

				prev, err := previewTestWorkflow(eng, def, client)
				if err != nil || len(prev.Changes) != 1 || prev.Changes[0].Deltas[0].After != k8score.WorkflowShutdownStop {
					t.Fatalf("locked Preview = (%+v, %+v), want available Stop delta", prev, err)
				}
				if !strings.Contains(prev.Summary, "workflow-level lock") || !strings.Contains(prev.Summary, "still queued") {
					t.Fatalf("locked summary missing caveat: %q", prev.Summary)
				}

				running := wf.DeepCopy()
				running.SetResourceVersion("11")
				running.Object["status"].(map[string]any)["phase"] = "Running"
				if err := client.Tracker().Update(testWorkflowGVR, running, "jobs"); err != nil {
					t.Fatal(err)
				}
				prevRunning, err := previewTestWorkflow(eng, def, client)
				if err != nil || strings.Contains(prevRunning.Summary, "still queued") || prevRunning.FromPreview.Digest != prev.FromPreview.Digest {
					t.Fatalf("running Preview = (%+v, %+v), want no queued caveat and matching digest %s", prevRunning, err, prev.FromPreview.Digest)
				}
			})
		}
	})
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
			prev, err := previewTestWorkflow(eng, def, client)
			if err != nil {
				t.Fatalf("Preview: %+v", err)
			}
			client.PrependReactor("patch", "workflows", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, tc.returned, nil
			})

			_, execErr := executeTestWorkflow(eng, def, client, "wf-"+tc.name, &prev.FromPreview)
			if execErr == nil || execErr.Status != http.StatusServiceUnavailable ||
				execErr.Code != pkgactions.ErrCodeDispatchUnknown ||
				execErr.Dispatch != pkgactions.DispatchUnknown ||
				execErr.Retry != pkgactions.RetryNone {
				t.Fatalf("Execute err = %+v, want 503 dispatch_unknown/unknown/none", execErr)
			}
		})
	}
}
