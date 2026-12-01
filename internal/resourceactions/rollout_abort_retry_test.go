package resourceactions

import (
	"context"
	"net/http"
	"strings"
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
			"namespace": "shop", "name": "canary", "uid": "uid-ro-1",
			"resourceVersion": "40", "generation": int64(3),
		},
		"spec": map[string]any{},
		"status": map[string]any{
			"observedGeneration": "3", "currentPodHash": "hash-v2", "stableRS": "hash-v1", "phase": "Paused",
		},
	}}
	if mutate != nil {
		mutate(ro.Object)
	}
	return ro
}

func rolloutAbortRetryCall(ro *unstructured.Unstructured) (ActionCall, *clienttesting.Fake) {
	client := newRestartFakeClient(ro)
	return ActionCall{
		Client: client, ResolveGVR: testResolveRolloutGVR,
		Caller: pkgactions.CallerIdentity{User: "alice", Groups: []string{"devs"}},
		Now:    time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
	}, &client.Fake
}

func previewRolloutDelivery(t *testing.T, id ActionID, ro *unstructured.Unstructured) (*pkgactions.PreviewResponse, *Error, *clienttesting.Fake) {
	t.Helper()
	def, ok := DefaultEngine().Lookup(id)
	if !ok {
		t.Fatalf("missing action %s", id)
	}
	call, fake := rolloutAbortRetryCall(ro.DeepCopy())
	prev, err := DefaultEngine().Preview(context.Background(), def, call, pkgactions.PreviewRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "canary"},
	})
	return prev, err, fake
}

func TestRolloutAbortControllerCatchup(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mutate     func(map[string]any)
		wantStatus int
		wantCode   pkgactions.ErrorCode
		wantRetry  pkgactions.RetryPolicy
		forbidSub  []string
		wantSub    []string
	}{
		{
			name: "inline_unobserved_equal_hashes_503",
			mutate: func(o map[string]any) {
				o["metadata"].(map[string]any)["generation"] = int64(4)
				o["status"] = map[string]any{"observedGeneration": "3", "currentPodHash": "hash-v1", "stableRS": "hash-v1"}
			},
			wantStatus: http.StatusServiceUnavailable, wantCode: pkgactions.ErrCodeTemporarilyUnavailable, wantRetry: pkgactions.RetryLater,
			wantSub: []string{"generation 4", "retry later"},
		},
		{
			name: "inline_unobserved_missing_hashes_503",
			mutate: func(o map[string]any) {
				o["metadata"].(map[string]any)["generation"] = int64(4)
				o["status"] = map[string]any{"observedGeneration": "3"}
			},
			wantStatus: http.StatusServiceUnavailable, wantCode: pkgactions.ErrCodeTemporarilyUnavailable, wantRetry: pkgactions.RetryLater,
		},
		{
			name: "inline_observed_equal_hashes_422",
			mutate: func(o map[string]any) {
				o["metadata"].(map[string]any)["generation"] = int64(4)
				o["status"] = map[string]any{"observedGeneration": "4", "currentPodHash": "hash-v1", "stableRS": "hash-v1"}
			},
			wantStatus: http.StatusUnprocessableEntity, wantCode: pkgactions.ErrCodeActionNotApplicable, wantRetry: pkgactions.RetryNone,
		},
		{
			name: "workloadref_equal_hashes_422_no_settled_claim_no_ref_read",
			mutate: func(o map[string]any) {
				o["metadata"].(map[string]any)["generation"] = int64(4)
				o["spec"].(map[string]any)["workloadRef"] = map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "web-ref"}
				o["status"] = map[string]any{"observedGeneration": "3", "currentPodHash": "hash-v1", "stableRS": "hash-v1"}
			},
			wantStatus: http.StatusUnprocessableEntity, wantCode: pkgactions.ErrCodeActionNotApplicable, wantRetry: pkgactions.RetryNone,
			forbidSub: []string{"settled", "already at its stable"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err, fake := previewRolloutDelivery(t, pkgactions.ActionRolloutAbort, rolloutForAbortRetryTest(tc.mutate))
			if err == nil || err.Status != tc.wantStatus || err.Code != tc.wantCode || err.Retry != tc.wantRetry || err.Dispatch != pkgactions.DispatchNotDispatched {
				t.Fatalf("%s = %+v, want %d %s retry=%s", tc.name, err, tc.wantStatus, tc.wantCode, tc.wantRetry)
			}
			lower := strings.ToLower(err.Message)
			for _, sub := range tc.wantSub {
				if !strings.Contains(lower, sub) {
					t.Fatalf("%s message %q missing %q", tc.name, err.Message, sub)
				}
			}
			for _, sub := range tc.forbidSub {
				if strings.Contains(lower, sub) {
					t.Fatalf("%s message %q must not contain %q", tc.name, err.Message, sub)
				}
			}
			for _, a := range fake.Actions() {
				if a.GetResource().Resource != "rollouts" {
					t.Fatalf("%s touched non-rollout resource: %+v", tc.name, a)
				}
			}
		})
	}

	// Unobserved inline spec does NOT block abort when hashes already show an active candidate.
	prev, err, _ := previewRolloutDelivery(t, pkgactions.ActionRolloutAbort, rolloutForAbortRetryTest(func(o map[string]any) {
		o["metadata"].(map[string]any)["generation"] = int64(4)
		o["status"].(map[string]any)["observedGeneration"] = "3"
	}))
	if err != nil || !strings.Contains(prev.Summary, "stop rollout progression") || !strings.Contains(prev.Summary, "hash-v1") {
		t.Fatalf("inline active candidate preview = (%+v, %+v), want 200 succinct abort summary", prev, err)
	}
}

func TestRolloutAbortRetryEligibilityNoopAndDigest(t *testing.T) {
	ts := metav1.NewTime(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)).UTC().Format(time.RFC3339)
	for _, tc := range []struct {
		name   string
		id     ActionID
		mutate func(map[string]any)
	}{
		{"abort_terminating", pkgactions.ActionRolloutAbort, func(o map[string]any) { o["metadata"].(map[string]any)["deletionTimestamp"] = ts }},
		{"retry_terminating_beats_noop", pkgactions.ActionRolloutRetry, func(o map[string]any) { o["metadata"].(map[string]any)["deletionTimestamp"] = ts }},
		{"abort_missing_stable", pkgactions.ActionRolloutAbort, func(o map[string]any) {
			o["status"] = map[string]any{"observedGeneration": "3", "currentPodHash": "hash-v2"}
		}},
		{"abort_missing_current", pkgactions.ActionRolloutAbort, func(o map[string]any) { o["status"] = map[string]any{"observedGeneration": "3", "stableRS": "hash-v1"} }},
		{"unreadable_status_abort", pkgactions.ActionRolloutAbort, func(o map[string]any) { o["status"].(map[string]any)["abort"] = "true" }},
		{"unreadable_currentPodHash", pkgactions.ActionRolloutRetry, func(o map[string]any) { o["status"].(map[string]any)["currentPodHash"] = int64(42) }},
		{"unreadable_stableRS", pkgactions.ActionRolloutRetry, func(o map[string]any) { o["status"].(map[string]any)["stableRS"] = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err, _ := previewRolloutDelivery(t, tc.id, rolloutForAbortRetryTest(tc.mutate)); err == nil || err.Status != http.StatusUnprocessableEntity || err.Code != pkgactions.ErrCodeActionNotApplicable {
				t.Fatalf("preview %s = %+v, want 422 action_not_applicable", tc.name, err)
			}
		})
	}

	// Unique no-op transitions: already-aborted beats equal-hash refusal, and omitted status.abort normalizes to false.
	target := pkgactions.TargetRef{Namespace: "shop", Name: "canary"}
	for _, tc := range []struct {
		name   string
		id     ActionID
		mutate func(map[string]any)
	}{
		{"abort_already_aborted_equal_hashes", pkgactions.ActionRolloutAbort, func(o map[string]any) {
			o["status"] = map[string]any{"abort": true, "currentPodHash": "hash-v1", "stableRS": "hash-v1"}
		}},
		{"retry_omitted_abort", pkgactions.ActionRolloutRetry, func(o map[string]any) {
			o["status"] = map[string]any{"currentPodHash": "hash-v1", "stableRS": "hash-v1"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def, _ := DefaultEngine().Lookup(tc.id)
			call, fake := rolloutAbortRetryCall(rolloutForAbortRetryTest(tc.mutate))
			prev, err := DefaultEngine().Preview(context.Background(), def, call, pkgactions.PreviewRequest{Target: target})
			if err != nil || len(prev.Changes) != 0 {
				t.Fatalf("noop preview = (%+v, %+v), want empty changes", prev, err)
			}
			resp, status, _, execErr := DefaultEngine().Execute(context.Background(), def, call, pkgactions.ExecuteRequest{
				Target: target, ExecutionID: "exec-" + tc.name, FromPreview: &prev.FromPreview,
			})
			if execErr != nil || status != http.StatusOK || resp.Outcome != pkgactions.OutcomeNoop || len(resp.Effects) != 0 {
				t.Fatalf("noop execute = (%d %+v %+v), want 200 noop", status, resp, execErr)
			}
			for _, a := range fake.Actions() {
				if a.GetVerb() == "patch" {
					t.Fatalf("noop execute patched cluster: %+v", a)
				}
			}
		})
	}

	// Conservative digest binding: generation, stableRS, and status.abort alter digest.
	base, err, _ := previewRolloutDelivery(t, pkgactions.ActionRolloutAbort, rolloutForAbortRetryTest(nil))
	if err != nil {
		t.Fatalf("base preview: %+v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"generation", func(o map[string]any) { o["metadata"].(map[string]any)["generation"] = int64(4) }},
		{"stableRS", func(o map[string]any) { o["status"].(map[string]any)["stableRS"] = "hash-v0" }},
		{"abort_flag", func(o map[string]any) { o["status"].(map[string]any)["abort"] = true }},
	} {
		if diff, diffErr, _ := previewRolloutDelivery(t, pkgactions.ActionRolloutAbort, rolloutForAbortRetryTest(tc.mutate)); diffErr != nil || diff.FromPreview.Digest == base.FromPreview.Digest {
			t.Fatalf("mutating %s = (%+v, %+v), want distinct digest", tc.name, diff, diffErr)
		}
	}
}

func TestRolloutAbortRetryReceiptConfirmation(t *testing.T) {
	target := pkgactions.TargetRef{Namespace: "shop", Name: "canary"}
	for _, tc := range []struct {
		name      string
		id        ActionID
		initAbort bool
		returned  func(ro *unstructured.Unstructured)
		wantErr   bool
	}{
		{"abort_omitted_fails", pkgactions.ActionRolloutAbort, false, func(ro *unstructured.Unstructured) { delete(ro.Object["status"].(map[string]any), "abort") }, true},
		{"uid_mismatch_fails", pkgactions.ActionRolloutAbort, false, func(ro *unstructured.Unstructured) {
			ro.Object["metadata"].(map[string]any)["uid"] = "uid-other"
			ro.Object["status"].(map[string]any)["abort"] = true
		}, true},
		{"retry_still_true_fails", pkgactions.ActionRolloutRetry, true, func(ro *unstructured.Unstructured) { ro.Object["status"].(map[string]any)["abort"] = true }, true},
		{"retry_explicit_false_confirmed", pkgactions.ActionRolloutRetry, true, func(ro *unstructured.Unstructured) { ro.Object["status"].(map[string]any)["abort"] = false }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ro := rolloutForAbortRetryTest(func(o map[string]any) {
				if tc.initAbort {
					o["status"].(map[string]any)["abort"] = true
				}
			})
			client := newRestartFakeClient(ro)
			client.PrependReactor("patch", "rollouts", func(a clienttesting.Action) (bool, runtime.Object, error) {
				if pa := a.(clienttesting.PatchAction); pa.GetSubresource() != "status" {
					t.Errorf("patch subresource = %q, want status", pa.GetSubresource())
				}
				out := ro.DeepCopy()
				out.SetResourceVersion("41")
				tc.returned(out)
				return true, out, nil
			})
			def, _ := DefaultEngine().Lookup(tc.id)
			call := ActionCall{
				Client: client, ResolveGVR: testResolveRolloutGVR,
				Caller: pkgactions.CallerIdentity{User: "alice", Groups: []string{"devs"}},
				Now:    time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
			}
			prev, err := DefaultEngine().Preview(context.Background(), def, call, pkgactions.PreviewRequest{Target: target})
			if err != nil {
				t.Fatalf("preview: %+v", err)
			}
			resp, status, _, execErr := DefaultEngine().Execute(context.Background(), def, call, pkgactions.ExecuteRequest{
				Target: target, ExecutionID: "exec-" + tc.name, FromPreview: &prev.FromPreview,
			})
			if tc.wantErr {
				if execErr == nil || execErr.Status != http.StatusServiceUnavailable || execErr.Code != pkgactions.ErrCodeDispatchUnknown || execErr.Dispatch != pkgactions.DispatchUnknown {
					t.Fatalf("execute = (%d %+v %+v), want 503 dispatch_unknown", status, resp, execErr)
				}
				return
			}
			if execErr != nil || status != http.StatusOK || resp.Outcome != pkgactions.OutcomeApplied || len(resp.Effects) != 1 || resp.Effects[0].ResourceVersion != "41" {
				t.Fatalf("execute = (%d %+v %+v), want 200 applied rv=41", status, resp, execErr)
			}
		})
	}
}
