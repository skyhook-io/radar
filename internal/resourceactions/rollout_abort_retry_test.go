package resourceactions

import (
	"context"
	"net/http"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clienttesting "k8s.io/client-go/testing"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func rolloutForAbortRetryTest(mutate func(map[string]any)) *unstructured.Unstructured {
	ro := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Rollout",
		"metadata": map[string]any{
			"namespace":       "shop",
			"name":            "canary",
			"uid":             "uid-ro-1",
			"resourceVersion": "40",
			"generation":      int64(3),
		},
		"spec": map[string]any{
			"replicas": int64(3),
			"paused":   false,
			"strategy": map[string]any{
				"canary": map[string]any{
					"steps": []any{map[string]any{"setWeight": int64(20)}},
				},
			},
		},
		"status": map[string]any{
			"currentPodHash": "hash-v2",
			"stableRS":       "hash-v1",
			"phase":          "Paused",
		},
	}}
	if mutate != nil {
		mutate(ro.Object)
	}
	return ro
}

func previewRolloutDelivery(t *testing.T, id ActionID, ro *unstructured.Unstructured) (*pkgactions.PreviewResponse, *Error) {
	t.Helper()
	def, ok := DefaultEngine().Lookup(id)
	if !ok {
		t.Fatalf("missing action %s", id)
	}
	return DefaultEngine().Preview(context.Background(), def, ActionCall{
		Client:     newRestartFakeClient(ro.DeepCopy()),
		ResolveGVR: testResolveRolloutGVR,
		Caller:     pkgactions.CallerIdentity{User: "alice", Groups: []string{"devs"}},
		Now:        time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
	}, pkgactions.PreviewRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "canary"},
	})
}

func TestRolloutAbortRetryEligibilityAndParseSafeguards(t *testing.T) {
	now := metav1.NewTime(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	cases := []struct {
		name   string
		id     ActionID
		mutate func(map[string]any)
	}{
		{
			name: "abort_terminating",
			id:   pkgactions.ActionRolloutAbort,
			mutate: func(o map[string]any) {
				o["metadata"].(map[string]any)["deletionTimestamp"] = now.UTC().Format(time.RFC3339)
			},
		},
		{
			name: "retry_terminating_even_when_not_aborted",
			id:   pkgactions.ActionRolloutRetry,
			mutate: func(o map[string]any) {
				o["metadata"].(map[string]any)["deletionTimestamp"] = now.UTC().Format(time.RFC3339)
			},
		},
		{
			name: "abort_settled_equal_hashes",
			id:   pkgactions.ActionRolloutAbort,
			mutate: func(o map[string]any) {
				o["status"] = map[string]any{"currentPodHash": "hash-v1", "stableRS": "hash-v1"}
			},
		},
		{
			name: "abort_missing_stable_hash",
			id:   pkgactions.ActionRolloutAbort,
			mutate: func(o map[string]any) {
				o["status"] = map[string]any{"currentPodHash": "hash-v2"}
			},
		},
		{
			name: "abort_missing_current_hash",
			id:   pkgactions.ActionRolloutAbort,
			mutate: func(o map[string]any) {
				o["status"] = map[string]any{"stableRS": "hash-v1"}
			},
		},
		{
			name: "abort_missing_both_hashes",
			id:   pkgactions.ActionRolloutAbort,
			mutate: func(o map[string]any) {
				o["status"] = map[string]any{}
			},
		},
		{
			name: "abort_unreadable_status_abort",
			id:   pkgactions.ActionRolloutAbort,
			mutate: func(o map[string]any) {
				o["status"].(map[string]any)["abort"] = "true"
			},
		},
		{
			name: "retry_unreadable_status_abort",
			id:   pkgactions.ActionRolloutRetry,
			mutate: func(o map[string]any) {
				o["status"].(map[string]any)["abort"] = int64(1)
			},
		},
		{
			name: "retry_unreadable_currentPodHash",
			id:   pkgactions.ActionRolloutRetry,
			mutate: func(o map[string]any) {
				o["status"].(map[string]any)["currentPodHash"] = int64(42)
			},
		},
		{
			name: "retry_unreadable_stableRS",
			id:   pkgactions.ActionRolloutRetry,
			mutate: func(o map[string]any) {
				o["status"].(map[string]any)["stableRS"] = true
			},
		},
		{
			name: "abort_unreadable_spec_strategy",
			id:   pkgactions.ActionRolloutAbort,
			mutate: func(o map[string]any) {
				o["spec"].(map[string]any)["strategy"] = "canary"
			},
		},
		{
			name: "retry_unreadable_spec_paused",
			id:   pkgactions.ActionRolloutRetry,
			mutate: func(o map[string]any) {
				o["spec"].(map[string]any)["paused"] = "yes"
			},
		},
		{
			name: "retry_unreadable_spec_replicas",
			id:   pkgactions.ActionRolloutRetry,
			mutate: func(o map[string]any) {
				o["spec"].(map[string]any)["replicas"] = "3"
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, actErr := previewRolloutDelivery(t, tc.id, rolloutForAbortRetryTest(tc.mutate))
			if actErr == nil || actErr.Status != http.StatusUnprocessableEntity || actErr.Code != pkgactions.ErrCodeActionNotApplicable {
				t.Fatalf("preview %s = %+v, want 422 action_not_applicable", tc.id, actErr)
			}
		})
	}
}

func TestRolloutAbortRetryNoopTransitions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		id     ActionID
		mutate func(map[string]any)
	}{
		{
			// Already aborted is a no-op even when hashes are equal or unset.
			name: "abort_already_aborted_settled",
			id:   pkgactions.ActionRolloutAbort,
			mutate: func(o map[string]any) {
				o["status"] = map[string]any{"abort": true, "currentPodHash": "hash-v1", "stableRS": "hash-v1"}
			},
		},
		{
			name: "retry_omitted_abort",
			id:   pkgactions.ActionRolloutRetry,
			mutate: func(o map[string]any) {
				o["status"] = map[string]any{"currentPodHash": "hash-v1", "stableRS": "hash-v1"}
			},
		},
		{
			name: "retry_explicit_false_abort",
			id:   pkgactions.ActionRolloutRetry,
			mutate: func(o map[string]any) {
				o["status"] = map[string]any{"abort": false, "currentPodHash": "hash-v2", "stableRS": "hash-v1"}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ro := rolloutForAbortRetryTest(tc.mutate)
			client := newRestartFakeClient(ro)
			def, _ := DefaultEngine().Lookup(tc.id)
			call := ActionCall{
				Client:     client,
				ResolveGVR: testResolveRolloutGVR,
				Caller:     pkgactions.CallerIdentity{User: "alice", Groups: []string{"devs"}},
				Now:        time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
			}
			prev, actErr := DefaultEngine().Preview(context.Background(), def, call, pkgactions.PreviewRequest{
				Target: pkgactions.TargetRef{Namespace: "shop", Name: "canary"},
			})
			if actErr != nil {
				t.Fatalf("preview failed: %+v", actErr)
			}
			if len(prev.Changes) != 0 {
				t.Fatalf("noop preview changes = %+v, want empty", prev.Changes)
			}

			execResp, status, _, execErr := DefaultEngine().Execute(context.Background(), def, call, pkgactions.ExecuteRequest{
				Target:      pkgactions.TargetRef{Namespace: "shop", Name: "canary"},
				ExecutionID: "exec-" + tc.name,
				FromPreview: &prev.FromPreview,
			})
			if execErr != nil || status != http.StatusOK || execResp.Outcome != pkgactions.OutcomeNoop || len(execResp.Effects) != 0 {
				t.Fatalf("noop execute = (status=%d resp=%+v err=%+v), want 200 noop", status, execResp, execErr)
			}
			for _, a := range client.Actions() {
				if a.GetVerb() == "patch" {
					t.Fatalf("noop execute unexpectedly patched cluster: %+v", a)
				}
			}
		})
	}
}

func TestRolloutAbortRetryDigestStabilityAndDrift(t *testing.T) {
	base, actErr := previewRolloutDelivery(t, pkgactions.ActionRolloutAbort, rolloutForAbortRetryTest(nil))
	if actErr != nil {
		t.Fatalf("base preview failed: %+v", actErr)
	}

	// Volatile controller/status churn must not change the digest.
	churned, actErr := previewRolloutDelivery(t, pkgactions.ActionRolloutAbort, rolloutForAbortRetryTest(func(o map[string]any) {
		o["metadata"].(map[string]any)["resourceVersion"] = "99"
		st := o["status"].(map[string]any)
		st["phase"] = "Progressing"
		st["currentStepIndex"] = int64(2)
		st["pauseConditions"] = []any{map[string]any{"reason": "CanaryPauseStep"}}
		st["conditions"] = []any{map[string]any{"type": "Progressing", "status": "True", "message": "heartbeat"}}
		st["replicas"] = int64(4)
		st["availableReplicas"] = int64(3)
		st["readyReplicas"] = int64(3)
		st["updatedReplicas"] = int64(1)
	}))
	if actErr != nil {
		t.Fatalf("churned preview failed: %+v", actErr)
	}
	if churned.FromPreview.Digest != base.FromPreview.Digest {
		t.Fatalf("benign status churn changed digest: %s != %s", churned.FromPreview.Digest, base.FromPreview.Digest)
	}

	// Meaningful rollout evidence changes MUST change the digest.
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"currentPodHash", func(o map[string]any) { o["status"].(map[string]any)["currentPodHash"] = "hash-v3" }},
		{"stableRS", func(o map[string]any) { o["status"].(map[string]any)["stableRS"] = "hash-v0" }},
		{"generation", func(o map[string]any) { o["metadata"].(map[string]any)["generation"] = int64(4) }},
		{"strategy_steps", func(o map[string]any) {
			o["spec"].(map[string]any)["strategy"] = map[string]any{
				"canary": map[string]any{"steps": []any{map[string]any{"setWeight": int64(50)}}},
			}
		}},
		{"paused", func(o map[string]any) { o["spec"].(map[string]any)["paused"] = true }},
		{"replicas", func(o map[string]any) { o["spec"].(map[string]any)["replicas"] = int64(5) }},
		{"uid", func(o map[string]any) { o["metadata"].(map[string]any)["uid"] = "uid-ro-2" }},
		{"abort_flag", func(o map[string]any) { o["status"].(map[string]any)["abort"] = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			diff, err := previewRolloutDelivery(t, pkgactions.ActionRolloutAbort, rolloutForAbortRetryTest(tc.mutate))
			if err != nil {
				t.Fatalf("preview(%s) failed: %+v", tc.name, err)
			}
			if diff.FromPreview.Digest == base.FromPreview.Digest {
				t.Fatalf("changing %s did not alter digest (%s)", tc.name, base.FromPreview.Digest)
			}
		})
	}
}

func TestRolloutAbortRetryReceiptConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		id        ActionID
		initAbort bool
		returned  func(ro *unstructured.Unstructured)
		wantCode  pkgactions.ErrorCode // empty => expect 200 applied
	}{
		{
			name:      "abort_confirmed_true",
			id:        pkgactions.ActionRolloutAbort,
			initAbort: false,
			returned:  func(ro *unstructured.Unstructured) { ro.Object["status"].(map[string]any)["abort"] = true },
		},
		{
			name:      "abort_omitted_fails_dispatch_unknown",
			id:        pkgactions.ActionRolloutAbort,
			initAbort: false,
			returned:  func(ro *unstructured.Unstructured) { delete(ro.Object["status"].(map[string]any), "abort") },
			wantCode:  pkgactions.ErrCodeDispatchUnknown,
		},
		{
			name:      "abort_uid_mismatch_fails_dispatch_unknown",
			id:        pkgactions.ActionRolloutAbort,
			initAbort: false,
			returned: func(ro *unstructured.Unstructured) {
				ro.Object["metadata"].(map[string]any)["uid"] = "uid-other"
				ro.Object["status"].(map[string]any)["abort"] = true
			},
			wantCode: pkgactions.ErrCodeDispatchUnknown,
		},
		{
			name:      "retry_confirmed_false",
			id:        pkgactions.ActionRolloutRetry,
			initAbort: true,
			returned:  func(ro *unstructured.Unstructured) { ro.Object["status"].(map[string]any)["abort"] = false },
		},
		{
			name:      "retry_confirmed_omitted",
			id:        pkgactions.ActionRolloutRetry,
			initAbort: true,
			returned:  func(ro *unstructured.Unstructured) { delete(ro.Object["status"].(map[string]any), "abort") },
		},
		{
			name:      "retry_still_true_fails_dispatch_unknown",
			id:        pkgactions.ActionRolloutRetry,
			initAbort: true,
			returned:  func(ro *unstructured.Unstructured) { ro.Object["status"].(map[string]any)["abort"] = true },
			wantCode:  pkgactions.ErrCodeDispatchUnknown,
		},
		{
			name:      "retry_uid_mismatch_fails_dispatch_unknown",
			id:        pkgactions.ActionRolloutRetry,
			initAbort: true,
			returned: func(ro *unstructured.Unstructured) {
				ro.Object["metadata"].(map[string]any)["uid"] = "uid-other"
				ro.Object["status"].(map[string]any)["abort"] = false
			},
			wantCode: pkgactions.ErrCodeDispatchUnknown,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ro := rolloutForAbortRetryTest(func(o map[string]any) {
				if tc.initAbort {
					o["status"].(map[string]any)["abort"] = true
				}
			})
			client := newRestartFakeClient(ro)
			client.PrependReactor("patch", "rollouts", func(a clienttesting.Action) (bool, runtime.Object, error) {
				pa := a.(clienttesting.PatchAction)
				if pa.GetSubresource() != "status" {
					t.Errorf("unexpected patch subresource %q, want status", pa.GetSubresource())
				}
				out := ro.DeepCopy()
				out.SetResourceVersion("41")
				tc.returned(out)
				return true, out, nil
			})
			def, _ := DefaultEngine().Lookup(tc.id)
			call := ActionCall{
				Client:     client,
				ResolveGVR: testResolveRolloutGVR,
				Caller:     pkgactions.CallerIdentity{User: "alice", Groups: []string{"devs"}},
				Now:        time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
			}
			prev, actErr := DefaultEngine().Preview(context.Background(), def, call, pkgactions.PreviewRequest{
				Target: pkgactions.TargetRef{Namespace: "shop", Name: "canary"},
			})
			if actErr != nil {
				t.Fatalf("preview failed: %+v", actErr)
			}
			resp, status, _, execErr := DefaultEngine().Execute(context.Background(), def, call, pkgactions.ExecuteRequest{
				Target:      pkgactions.TargetRef{Namespace: "shop", Name: "canary"},
				ExecutionID: "exec-" + tc.name,
				FromPreview: &prev.FromPreview,
			})
			if tc.wantCode != "" {
				if execErr == nil || execErr.Status != http.StatusServiceUnavailable || execErr.Code != tc.wantCode || execErr.Dispatch != pkgactions.DispatchUnknown {
					t.Fatalf("execute = (status=%d resp=%+v err=%+v), want 503 %s", status, resp, execErr, tc.wantCode)
				}
				return
			}
			if execErr != nil || status != http.StatusOK || resp.Outcome != pkgactions.OutcomeApplied || len(resp.Effects) != 1 || resp.Effects[0].ResourceVersion != "41" {
				t.Fatalf("execute = (status=%d resp=%+v err=%+v), want 200 applied rv=41", status, resp, execErr)
			}
		})
	}
}
