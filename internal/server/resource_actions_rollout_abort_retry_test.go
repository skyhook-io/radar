package server

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func TestMountedD4RolloutAbortRetryPermissionsWireChurnDriftNoopAndLegacy(t *testing.T) {
	// Representative end-to-end HTTP harness using a non-v1alpha1 served CRD
	// version (v1beta1) for D4 reviewed routes while also serving v1alpha1 for
	// the frozen legacy /api/rollouts/{ns}/{name}/{abort,retry} route.
	const (
		d4Path     = "/apis/argoproj.io/v1beta1/namespaces/shop/rollouts/canary"
		legacyPath = "/apis/argoproj.io/v1alpha1/namespaces/shop/rollouts/canary"
	)

	var (
		mu              sync.Mutex
		allowRootPatch  bool
		allowStatus     bool
		sarChecked      []authv1.ResourceAttributes
		conflictNext    bool
		conflictMutate  func(map[string]any)
		omitRetryFalse  bool
		workloadRefGets int
	)

	ro := map[string]any{
		"apiVersion": "argoproj.io/v1beta1",
		"kind":       "Rollout",
		"metadata": map[string]any{
			"namespace":       "shop",
			"name":            "canary",
			"uid":             "uid-ro-1",
			"resourceVersion": "10",
			"generation":      int64(2),
		},
		"spec": map[string]any{
			"replicas": int64(3),
			"paused":   false,
			// Present to prove abort/retry neither read nor SAR-check workloadRef.
			"workloadRef": map[string]any{
				"apiVersion": "apps/v1",
				"kind":       "Deployment",
				"name":       "web-ref",
			},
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
	}

	s, calls := setupInProcessK8sStubWithResources(t, []k8s.APIResource{
		{Group: "argoproj.io", Version: "v1beta1", Kind: "Rollout", Name: "rollouts", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch", "patch"}},
	}, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		switch {
		case r.URL.Path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
			var sar authv1.SelfSubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&sar)
			allowed := false
			if ra := sar.Spec.ResourceAttributes; ra != nil {
				sarChecked = append(sarChecked, *ra)
				switch {
				case ra.Group == "argoproj.io" && ra.Resource == "rollouts" && ra.Subresource == "" && ra.Verb == "get":
					allowed = true
				case ra.Group == "argoproj.io" && ra.Resource == "rollouts" && ra.Subresource == "" && ra.Verb == "patch":
					allowed = allowRootPatch
				case ra.Group == "argoproj.io" && ra.Resource == "rollouts" && ra.Subresource == "status" && ra.Verb == "patch":
					allowed = allowStatus
				}
			}
			sar.APIVersion = authv1.SchemeGroupVersion.String()
			sar.Kind = "SelfSubjectAccessReview"
			sar.Status.Allowed = allowed
			_ = json.NewEncoder(w).Encode(sar)

		case strings.HasPrefix(r.URL.Path, "/apis/apps/v1/namespaces/shop/deployments/"):
			workloadRefGets++
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403})

		case r.Method == http.MethodGet && (r.URL.Path == d4Path || r.URL.Path == legacyPath):
			_ = json.NewEncoder(w).Encode(ro)

		case r.Method == http.MethodPatch && (r.URL.Path == d4Path+"/status" || r.URL.Path == legacyPath+"/status"):
			body, _ := io.ReadAll(r.Body)
			var patch map[string]any
			_ = json.Unmarshal(body, &patch)

			if conflictNext {
				conflictNext = false
				if conflictMutate != nil {
					conflictMutate(ro)
					conflictMutate = nil
				}
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"kind": "Status", "apiVersion": "v1", "status": "Failure",
					"reason": "Conflict", "message": "the object has been modified", "code": 409,
				})
				return
			}

			meta := ro["metadata"].(map[string]any)
			if pMeta, ok := patch["metadata"].(map[string]any); ok {
				if rv, ok := pMeta["resourceVersion"].(string); ok && rv != "" && rv != meta["resourceVersion"] {
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"kind": "Status", "apiVersion": "v1", "status": "Failure",
						"reason": "Conflict", "message": "stale resourceVersion", "code": 409,
					})
					return
				}
			}
			if pStatus, ok := patch["status"].(map[string]any); ok {
				st := ro["status"].(map[string]any)
				if v, present := pStatus["abort"]; present {
					if v == false && omitRetryFalse {
						delete(st, "abort")
					} else {
						st["abort"] = v
					}
				}
			}
			meta["resourceVersion"] = meta["resourceVersion"].(string) + "1"
			_ = json.NewEncoder(w).Encode(ro)

		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
		}
	})

	// 1. /access: requires exact named get rollouts + patch rollouts/status on served v1beta1;
	// root-only patch rollouts is denied, status-only without root patch is allowed, and workloadRef is never read.
	for _, verb := range []string{"abort", "retry"} {
		mu.Lock()
		allowRootPatch, allowStatus = true, false
		sarChecked = nil
		mu.Unlock()
		rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/"+verb+"/access",
			`{"target":{"namespace":"shop","name":"canary"}}`, nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"access":"denied"`) {
			t.Fatalf("%s access with root-only patch = (%d %s), want 200 denied", verb, rec.Code, rec.Body.String())
		}

		mu.Lock()
		allowRootPatch, allowStatus = false, true
		sarChecked = nil
		mu.Unlock()
		rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/"+verb+"/access",
			`{"target":{"namespace":"shop","name":"canary"}}`, nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"access":"allowed"`) {
			t.Fatalf("%s access with get+status patch (no root patch) = (%d %s), want 200 allowed", verb, rec.Code, rec.Body.String())
		}
		mu.Lock()
		gotSAR := append([]authv1.ResourceAttributes(nil), sarChecked...)
		refGets := workloadRefGets
		mu.Unlock()
		if len(gotSAR) != 2 ||
			gotSAR[0].Group != "argoproj.io" || gotSAR[0].Version != "v1beta1" || gotSAR[0].Resource != "rollouts" || gotSAR[0].Subresource != "" || gotSAR[0].Verb != "get" || gotSAR[0].Namespace != "shop" || gotSAR[0].Name != "canary" ||
			gotSAR[1].Group != "argoproj.io" || gotSAR[1].Version != "v1beta1" || gotSAR[1].Resource != "rollouts" || gotSAR[1].Subresource != "status" || gotSAR[1].Verb != "patch" || gotSAR[1].Namespace != "shop" || gotSAR[1].Name != "canary" {
			t.Fatalf("%s SARs = %+v, want named v1beta1 rollouts/get + rollouts/status/patch", verb, gotSAR)
		}
		if refGets != 0 {
			t.Fatalf("%s unexpectedly read workloadRef (%d GETs)", verb, refGets)
		}
	}

	// 2. Active abort preview + execute: served v1beta1 PATCH .../status only, exact merge-patch body, empty facts.
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/abort/preview",
		`{"target":{"namespace":"shop","name":"canary"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("abort preview = %d: %s", rec.Code, rec.Body.String())
	}
	var abortPrev pkgactions.PreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &abortPrev); err != nil {
		t.Fatal(err)
	}
	if abortPrev.Target.APIVersion != "argoproj.io/v1beta1" || len(abortPrev.Facts) != 0 || len(abortPrev.Changes) != 1 {
		t.Fatalf("abort preview = %+v, want v1beta1, empty facts, 1 change", abortPrev)
	}

	// Simulate harmless controller RV + heartbeat churn on first PATCH -> single guarded retry succeeds.
	mu.Lock()
	conflictNext = true
	conflictMutate = func(o map[string]any) {
		o["metadata"].(map[string]any)["resourceVersion"] = "11"
		st := o["status"].(map[string]any)
		st["phase"] = "Progressing"
		st["currentStepIndex"] = int64(1)
		st["conditions"] = []any{map[string]any{"type": "Progressing", "status": "True"}}
	}
	beforeAbortCalls := len(*calls)
	mu.Unlock()

	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/abort/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "canary"},
		ExecutionID: "exec-ro-abort-1",
		FromPreview: &abortPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("abort execute with harmless RV churn = %d: %s", rec.Code, rec.Body.String())
	}
	var abortExec pkgactions.ExecuteResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &abortExec)
	if abortExec.Outcome != pkgactions.OutcomeApplied || len(abortExec.Effects) != 1 || abortExec.Effects[0].ResourceVersion != "111" {
		t.Fatalf("abort execute resp = %+v", abortExec)
	}
	var patchCalls []recordedK8sCall
	for _, c := range (*calls)[beforeAbortCalls:] {
		if c.Method == http.MethodPatch {
			patchCalls = append(patchCalls, c)
		}
	}
	if len(patchCalls) != 2 {
		t.Fatalf("expected 2 status PATCHes across bounded RV retry, got %d: %+v", len(patchCalls), patchCalls)
	}
	for i, pc := range patchCalls {
		if pc.Path != d4Path+"/status" || pc.ContentType != string(types.MergePatchType) {
			t.Fatalf("patch[%d] = (%s %s), want %s/status merge-patch", i, pc.Path, pc.ContentType, d4Path)
		}
	}
	var retryPatchBody map[string]any
	_ = json.Unmarshal([]byte(patchCalls[1].Body), &retryPatchBody)
	wantRetryPatch := map[string]any{
		"metadata": map[string]any{"uid": "uid-ro-1", "resourceVersion": "11"},
		"status":   map[string]any{"abort": true},
	}
	if !reflect.DeepEqual(retryPatchBody, wantRetryPatch) {
		t.Fatalf("guarded retry patch body = %#v, want %#v", retryPatchBody, wantRetryPatch)
	}

	// 3. No-op abort when already aborted -> preview changes: [], execute 200 noop, zero PATCHes.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/abort/preview",
		`{"target":{"namespace":"shop","name":"canary"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("noop abort preview = %d: %s", rec.Code, rec.Body.String())
	}
	var noopPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &noopPrev)
	if len(noopPrev.Changes) != 0 {
		t.Fatalf("noop abort preview changes = %+v, want empty", noopPrev.Changes)
	}
	beforeNoop := len(*calls)
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/abort/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "canary"},
		ExecutionID: "exec-ro-abort-noop",
		FromPreview: &noopPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"outcome":"noop"`) || !strings.Contains(rec.Body.String(), `"effects":[]`) {
		t.Fatalf("noop abort execute = (%d %s), want 200 noop", rec.Code, rec.Body.String())
	}
	for _, c := range (*calls)[beforeNoop:] {
		if c.Method == http.MethodPatch {
			t.Fatalf("noop abort issued PATCH: %+v", c)
		}
	}

	// 4. Hash drift after retry preview -> 409 preview_mismatch with zero PATCHes.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/retry/preview",
		`{"target":{"namespace":"shop","name":"canary"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("retry preview = %d: %s", rec.Code, rec.Body.String())
	}
	var retryPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &retryPrev)

	mu.Lock()
	ro["status"].(map[string]any)["currentPodHash"] = "hash-v3"
	beforeDrift := len(*calls)
	mu.Unlock()

	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/retry/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "canary"},
		ExecutionID: "exec-ro-retry-drift",
		FromPreview: &retryPrev.FromPreview,
	}, nil)
	driftErr := decodeD4Error(t, rec)
	if rec.Code != http.StatusConflict || driftErr.Code != pkgactions.ErrCodePreviewMismatch || driftErr.Retry != pkgactions.RetryReapprove {
		t.Fatalf("hash drift execute = (%d %+v), want 409 preview_mismatch reapprove", rec.Code, driftErr)
	}
	for _, c := range (*calls)[beforeDrift:] {
		if c.Method == http.MethodPatch {
			t.Fatalf("hash drift execute issued PATCH: %+v", c)
		}
	}

	// 5. Fresh retry execute accepting omitted status.abort in API response -> 200 applied on /status.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/retry/preview",
		`{"target":{"namespace":"shop","name":"canary"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("fresh retry preview = %d: %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &retryPrev)
	mu.Lock()
	omitRetryFalse = true
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/retry/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "canary"},
		ExecutionID: "exec-ro-retry-1",
		FromPreview: &retryPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"outcome":"applied"`) {
		t.Fatalf("fresh retry execute = (%d %s), want 200 applied", rec.Code, rec.Body.String())
	}

	// 6. /observe is unsupported (observe: false) -> 422 action_not_applicable.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/abort/observe", pkgactions.ObserveRequest{
		ExecutionID: "exec-ro-abort-1",
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "canary"},
		FromPreview: &abortPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusUnprocessableEntity || decodeD4Error(t, rec).Code != pkgactions.ErrCodeActionNotApplicable {
		t.Fatalf("abort observe = (%d %s), want 422 action_not_applicable", rec.Code, rec.Body.String())
	}

	// 7. Legacy /api/rollouts/{ns}/{name}/{abort,retry} parity: GET + exact unconditional /status PATCH, no root PATCH.
	for _, tc := range []struct {
		verb     string
		wantBody string
	}{
		{"abort", `{"status":{"abort":true}}`},
		{"retry", `{"status":{"abort":false}}`},
	} {
		mu.Lock()
		// Even on a settled Rollout, legacy abort preserves original behavior.
		ro["status"].(map[string]any)["currentPodHash"] = "hash-v1"
		ro["status"].(map[string]any)["stableRS"] = "hash-v1"
		beforeLegacy := len(*calls)
		mu.Unlock()

		rec = doD4Request(t, s.router, http.MethodPost, "/api/rollouts/shop/canary/"+tc.verb, nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("legacy %s = (%d %s), want 200", tc.verb, rec.Code, rec.Body.String())
		}
		var legacyPatches []recordedK8sCall
		for _, c := range (*calls)[beforeLegacy:] {
			if c.Method == http.MethodPatch {
				legacyPatches = append(legacyPatches, c)
			}
		}
		if len(legacyPatches) != 1 || legacyPatches[0].Path != legacyPath+"/status" || legacyPatches[0].Body != tc.wantBody {
			t.Fatalf("legacy %s patches = %+v, want single %s/status with %s", tc.verb, legacyPatches, legacyPath, tc.wantBody)
		}
	}

	// 8. Missing Rollout CRD -> 409 api_version_unavailable on preview.
	sNoCRD, _ := setupInProcessK8sStubWithResources(t, []k8s.APIResource{}, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	rec = doD4Request(t, sNoCRD.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/abort/preview",
		`{"target":{"namespace":"shop","name":"canary"}}`, nil)
	if rec.Code != http.StatusConflict || decodeD4Error(t, rec).Code != pkgactions.ErrCodeAPIVersionUnavailable {
		t.Fatalf("missing CRD abort preview = (%d %s), want 409 api_version_unavailable", rec.Code, rec.Body.String())
	}
}
