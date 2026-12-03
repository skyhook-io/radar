package resourceactions

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/gitops"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func TestFluxReconcileSameClockBumpAndConflictRetryDeterminism(t *testing.T) {
	eng := DefaultEngine()
	def, ok := eng.Lookup(pkgactions.ActionFluxKustomizationReconcile)
	if !ok {
		t.Fatal("missing Flux Kustomization reconcile action")
	}

	const (
		fixedNowStr = "2026-12-01T10:00:00Z"
		bumpedStr   = "2026-12-01T10:00:00.000000001Z"
	)
	fixedNow, err := time.Parse(time.RFC3339Nano, fixedNowStr)
	if err != nil {
		t.Fatal(err)
	}

	var (
		mu          sync.Mutex
		rv          = "10"
		liveMarker  = "2026-12-01T09:59:00Z"
		statusPhase = "Progressing"
		patchBodies []string
	)
	dynClient, _ := newRealSingleAttemptClients(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path != "/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/flux-system/kustomizations/apps" {
			writeJSONResponse(w, http.StatusNotFound, nil, statusBody(404, metav1.StatusReasonNotFound, "not found", nil))
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSONResponse(w, http.StatusOK, nil, map[string]any{
				"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
				"kind":       "Kustomization",
				"metadata": map[string]any{
					"namespace":       "flux-system",
					"name":            "apps",
					"uid":             "uid-ks-1",
					"resourceVersion": rv,
					"annotations": map[string]any{
						gitops.FluxReconcileRequestedAtAnnotation: liveMarker,
					},
				},
				"spec":   map[string]any{"interval": "5m", "path": "./apps", "prune": true},
				"status": map[string]any{"lastAttemptedRevision": statusPhase},
			})
		case http.MethodPatch:
			raw, _ := io.ReadAll(r.Body)
			patchBodies = append(patchBodies, string(raw))
			if len(patchBodies) == 1 {
				// Simulate a concurrent Receiver or actor stamping fixedNowStr
				// and bumping RV, causing a guarded 409 Conflict.
				rv = "11"
				liveMarker = fixedNowStr
				statusPhase = "Reconciling"
				writeJSONResponse(w, http.StatusConflict, nil, statusBody(409, metav1.StatusReasonConflict, "object has been modified", nil))
				return
			}
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			ann := body["metadata"].(map[string]any)["annotations"].(map[string]any)
			writeJSONResponse(w, http.StatusOK, nil, map[string]any{
				"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
				"kind":       "Kustomization",
				"metadata": map[string]any{
					"namespace":       "flux-system",
					"name":            "apps",
					"uid":             "uid-ks-1",
					"resourceVersion": "12",
					"annotations":     ann,
				},
				"spec": map[string]any{"interval": "5m", "path": "./apps", "prune": true},
			})
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))

	resolve := func(group, kind, resource string) (schema.GroupVersionResource, bool) {
		if group == "kustomize.toolkit.fluxcd.io" && kind == "Kustomization" && resource == "kustomizations" {
			return schema.GroupVersionResource{Group: group, Version: "v1", Resource: resource}, true
		}
		return schema.GroupVersionResource{}, false
	}

	call := ActionCall{
		Client:     dynClient,
		ResolveGVR: resolve,
		Caller:     pkgactions.CallerIdentity{User: "alice"},
		Now:        fixedNow,
	}
	prev, prevErr := eng.Preview(context.Background(), def, call, pkgactions.PreviewRequest{
		Target: pkgactions.TargetRef{Namespace: "flux-system", Name: "apps"},
	})
	if prevErr != nil {
		t.Fatalf("Preview failed: %+v", prevErr)
	}
	if prev.Changes[0].Deltas[0].Before != nil {
		t.Fatalf("preview before = %v, want nil (prior marker is not a material before value)", prev.Changes[0].Deltas[0].Before)
	}

	resp, status, _, execErr := eng.Execute(context.Background(), def, call, pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: "apps"},
		ExecutionID: "exec-flux-retry",
		FromPreview: &prev.FromPreview,
	})
	if execErr != nil || status != http.StatusOK || resp.Outcome != pkgactions.OutcomeApplied {
		t.Fatalf("Execute = (%+v, %d, %+v), want 200 applied", resp, status, execErr)
	}
	if len(patchBodies) != 2 {
		t.Fatalf("patch count = %d, want 2 (initial + single bounded 409 retry)", len(patchBodies))
	}
	for i, want := range []struct{ rv, ts string }{
		{rv: "10", ts: fixedNowStr},
		{rv: "11", ts: bumpedStr},
	} {
		if !strings.Contains(patchBodies[i], `"resourceVersion":"`+want.rv+`"`) ||
			!strings.Contains(patchBodies[i], `"uid":"uid-ks-1"`) ||
			!strings.Contains(patchBodies[i], `"`+gitops.FluxReconcileRequestedAtAnnotation+`":"`+want.ts+`"`) {
			t.Fatalf("patch[%d] = %s, want UID, RV=%s and timestamp %s", i, patchBodies[i], want.rv, want.ts)
		}
	}
}
