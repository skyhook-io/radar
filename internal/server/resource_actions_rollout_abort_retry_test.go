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

func TestMountedD4RolloutAbortRetryAuthConflictDriftReceiptAndLegacy(t *testing.T) {
	// Representative end-to-end HTTP harness using served CRD version v1beta1 for
	// D4 reviewed routes while also serving v1alpha1 for legacy /api/rollouts/...
	const (
		d4Path     = "/apis/argoproj.io/v1beta1/namespaces/shop/rollouts/canary"
		legacyPath = "/apis/argoproj.io/v1alpha1/namespaces/shop/rollouts/canary"
		targetJSON = `{"target":{"namespace":"shop","name":"canary"}}`
	)
	target := pkgactions.TargetRef{Namespace: "shop", Name: "canary"}
	writeStatus := func(w http.ResponseWriter, code int, reason string) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": reason, "code": code})
	}

	var (
		mu                                     sync.Mutex
		allowRootPatch, allowStatus, omitFalse bool
		conflictNext                           bool
		conflictMutate                         func(map[string]any)
		sarChecked                             []authv1.ResourceAttributes
		workloadRefGets                        int
	)

	ro := map[string]any{
		"apiVersion": "argoproj.io/v1beta1",
		"kind":       "Rollout",
		"metadata":   map[string]any{"namespace": "shop", "name": "canary", "uid": "uid-ro-1", "resourceVersion": "10", "generation": int64(2)},
		// Present to prove abort/retry neither read nor SAR-check workloadRef.
		"spec":   map[string]any{"workloadRef": map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "web-ref"}},
		"status": map[string]any{"observedGeneration": "2", "currentPodHash": "hash-v2", "stableRS": "hash-v1", "phase": "Paused"},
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
			sar.APIVersion, sar.Kind, sar.Status.Allowed = authv1.SchemeGroupVersion.String(), "SelfSubjectAccessReview", allowed
			_ = json.NewEncoder(w).Encode(sar)

		case strings.HasPrefix(r.URL.Path, "/apis/apps/v1/namespaces/shop/deployments/"):
			workloadRefGets++
			writeStatus(w, http.StatusForbidden, "Forbidden")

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
				writeStatus(w, http.StatusConflict, "Conflict")
				return
			}
			meta := ro["metadata"].(map[string]any)
			if pMeta, ok := patch["metadata"].(map[string]any); ok {
				if rv, ok := pMeta["resourceVersion"].(string); ok && rv != "" && rv != meta["resourceVersion"] {
					writeStatus(w, http.StatusConflict, "Conflict")
					return
				}
			}
			if pStatus, ok := patch["status"].(map[string]any); ok {
				if v, present := pStatus["abort"]; present {
					st := ro["status"].(map[string]any)
					if v == false && omitFalse {
						delete(st, "abort")
					} else {
						st["abort"] = v
					}
				}
			}
			meta["resourceVersion"] = meta["resourceVersion"].(string) + "1"
			_ = json.NewEncoder(w).Encode(ro)

		default:
			writeStatus(w, http.StatusNotFound, "NotFound")
		}
	})

	patchesSince := func(start int) (out []recordedK8sCall) {
		for _, c := range (*calls)[start:] {
			if c.Method == http.MethodPatch {
				out = append(out, c)
			}
		}
		return out
	}
	previewOK := func(verb string) pkgactions.PreviewResponse {
		t.Helper()
		rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/"+verb+"/preview", targetJSON, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s preview = %d: %s", verb, rec.Code, rec.Body.String())
		}
		var out pkgactions.PreviewResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}

	// 1. Named /status-only auth on served v1beta1; root-only patch is denied, workloadRef is never read.
	for _, verb := range []string{"abort", "retry"} {
		mu.Lock()
		allowRootPatch, allowStatus, sarChecked = true, false, nil
		mu.Unlock()
		if rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/"+verb+"/access", targetJSON, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"access":"denied"`) {
			t.Fatalf("%s root-only access = (%d %s), want 200 denied", verb, rec.Code, rec.Body.String())
		}

		mu.Lock()
		allowRootPatch, allowStatus, sarChecked = false, true, nil
		mu.Unlock()
		if rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/"+verb+"/access", targetJSON, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"access":"allowed"`) {
			t.Fatalf("%s status access = (%d %s), want 200 allowed", verb, rec.Code, rec.Body.String())
		}
		mu.Lock()
		gotSAR, refGets := append([]authv1.ResourceAttributes(nil), sarChecked...), workloadRefGets
		mu.Unlock()
		if len(gotSAR) != 2 ||
			gotSAR[0].Group != "argoproj.io" || gotSAR[0].Version != "v1beta1" || gotSAR[0].Resource != "rollouts" || gotSAR[0].Subresource != "" || gotSAR[0].Verb != "get" || gotSAR[0].Namespace != "shop" || gotSAR[0].Name != "canary" ||
			gotSAR[1].Group != "argoproj.io" || gotSAR[1].Version != "v1beta1" || gotSAR[1].Resource != "rollouts" || gotSAR[1].Subresource != "status" || gotSAR[1].Verb != "patch" || gotSAR[1].Namespace != "shop" || gotSAR[1].Name != "canary" {
			t.Fatalf("%s SARs = %+v, want named v1beta1 rollouts/get + rollouts/status/patch", verb, gotSAR)
		}
		if refGets != 0 {
			t.Fatalf("%s read workloadRef (%d GETs)", verb, refGets)
		}
	}

	// 2. Active abort preview + bounded 409 conflict retry with benign status churn -> RV-only /status merge patch.
	abortPrev := previewOK("abort")
	if abortPrev.Target.APIVersion != "argoproj.io/v1beta1" || len(abortPrev.Facts) != 0 || len(abortPrev.Changes) != 1 ||
		!strings.Contains(abortPrev.Summary, "stop rollout progression") || !strings.Contains(abortPrev.Summary, "hash-v1") {
		t.Fatalf("abort preview = %+v", abortPrev)
	}
	mu.Lock()
	conflictNext = true
	conflictMutate = func(o map[string]any) {
		o["metadata"].(map[string]any)["resourceVersion"] = "11"
		st := o["status"].(map[string]any)
		st["phase"], st["currentStepIndex"] = "Progressing", int64(1)
		st["conditions"] = []any{map[string]any{"type": "Progressing", "status": "True"}}
	}
	beforeAbort := len(*calls)
	mu.Unlock()

	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/abort/execute", pkgactions.ExecuteRequest{
		Target: target, ExecutionID: "exec-ro-abort-1", FromPreview: &abortPrev.FromPreview,
	}, nil)
	var abortExec pkgactions.ExecuteResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &abortExec)
	if rec.Code != http.StatusOK || abortExec.Outcome != pkgactions.OutcomeApplied || len(abortExec.Effects) != 1 || abortExec.Effects[0].ResourceVersion != "111" {
		t.Fatalf("abort execute = (%d %+v)", rec.Code, abortExec)
	}
	patchCalls := patchesSince(beforeAbort)
	if len(patchCalls) != 2 || patchCalls[0].Path != d4Path+"/status" || patchCalls[1].Path != d4Path+"/status" || patchCalls[1].ContentType != string(types.MergePatchType) {
		t.Fatalf("expected 2 v1beta1 /status merge-patches across bounded retry, got %+v", patchCalls)
	}
	var retryPatchBody map[string]any
	_ = json.Unmarshal([]byte(patchCalls[1].Body), &retryPatchBody)
	wantRetryPatch := map[string]any{"metadata": map[string]any{"resourceVersion": "11"}, "status": map[string]any{"abort": true}}
	if !reflect.DeepEqual(retryPatchBody, wantRetryPatch) {
		t.Fatalf("guarded retry patch = %#v, want %#v", retryPatchBody, wantRetryPatch)
	}

	// 3. Hot revision mismatch (currentPodHash drift after retry preview) -> 409 preview_mismatch, zero PATCHes.
	retryPrev := previewOK("retry")
	if !strings.Contains(retryPrev.Summary, "resume rollout progression") {
		t.Fatalf("retry preview summary = %q, want resume progression copy", retryPrev.Summary)
	}
	mu.Lock()
	ro["status"].(map[string]any)["currentPodHash"] = "hash-v3"
	beforeDrift := len(*calls)
	mu.Unlock()

	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/retry/execute", pkgactions.ExecuteRequest{
		Target: target, ExecutionID: "exec-ro-retry-drift", FromPreview: &retryPrev.FromPreview,
	}, nil)
	if driftErr := decodeD4Error(t, rec); rec.Code != http.StatusConflict || driftErr.Code != pkgactions.ErrCodePreviewMismatch || driftErr.Retry != pkgactions.RetryReapprove || len(patchesSince(beforeDrift)) != 0 {
		t.Fatalf("hash drift execute = (%d %+v patches=%d), want 409 preview_mismatch reapprove", rec.Code, driftErr, len(patchesSince(beforeDrift)))
	}

	// 4. Fresh retry execute accepting omitted status.abort receipt -> 200 applied on /status.
	retryPrev = previewOK("retry")
	mu.Lock()
	omitFalse = true
	mu.Unlock()
	if rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/retry/execute", pkgactions.ExecuteRequest{
		Target: target, ExecutionID: "exec-ro-retry-1", FromPreview: &retryPrev.FromPreview,
	}, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"outcome":"applied"`) {
		t.Fatalf("fresh retry execute = (%d %s), want 200 applied", rec.Code, rec.Body.String())
	}

	// 5. Legacy /api/rollouts/{ns}/{name}/{abort,retry} parity: exact unconditional /status PATCH even when equal-hash.
	for _, tc := range []struct{ verb, wantBody string }{
		{"abort", `{"status":{"abort":true}}`},
		{"retry", `{"status":{"abort":false}}`},
	} {
		mu.Lock()
		ro["status"].(map[string]any)["currentPodHash"], ro["status"].(map[string]any)["stableRS"] = "hash-v1", "hash-v1"
		beforeLegacy := len(*calls)
		mu.Unlock()

		rec = doD4Request(t, s.router, http.MethodPost, "/api/rollouts/shop/canary/"+tc.verb, nil, nil)
		legacyPatches := patchesSince(beforeLegacy)
		if rec.Code != http.StatusOK || len(legacyPatches) != 1 || legacyPatches[0].Path != legacyPath+"/status" || legacyPatches[0].Body != tc.wantBody {
			t.Fatalf("legacy %s = (%d patches=%+v), want 200 single %s/status %s", tc.verb, rec.Code, legacyPatches, legacyPath, tc.wantBody)
		}
	}
}
