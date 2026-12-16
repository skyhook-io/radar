package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	authv1 "k8s.io/api/authorization/v1"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func TestMountedD4RestartsReplayObserveAndRolloutSemantics(t *testing.T) {
	objects := map[string]map[string]any{
		"/apis/apps/v1/namespaces/shop/deployments/web": {
			"apiVersion": "apps/v1", "kind": "Deployment",
			"metadata": map[string]any{"namespace": "shop", "name": "web", "uid": "uid-dep", "resourceVersion": "10", "generation": int64(1)},
			"spec": map[string]any{
				"template": map[string]any{"metadata": map[string]any{"annotations": map[string]any{}}},
			},
		},
		"/apis/apps/v1/namespaces/shop/deployments/paused": {
			"apiVersion": "apps/v1", "kind": "Deployment",
			"metadata": map[string]any{"namespace": "shop", "name": "paused", "uid": "uid-paused", "resourceVersion": "10"},
			"spec":     map[string]any{"paused": true},
		},
		"/apis/apps/v1/namespaces/shop/statefulsets/db": {
			"apiVersion": "apps/v1", "kind": "StatefulSet",
			"metadata": map[string]any{"namespace": "shop", "name": "db", "uid": "uid-sts", "resourceVersion": "20", "generation": int64(1)},
			"spec":     map[string]any{"updateStrategy": map[string]any{"type": "RollingUpdate"}, "template": map[string]any{"metadata": map[string]any{}}},
		},
		"/apis/apps/v1/namespaces/shop/statefulsets/partitioned": {
			"apiVersion": "apps/v1", "kind": "StatefulSet",
			"metadata": map[string]any{"namespace": "shop", "name": "partitioned", "uid": "uid-sts-p", "resourceVersion": "20"},
			"spec": map[string]any{
				"updateStrategy": map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"partition": int64(2)}},
			},
		},
		"/apis/apps/v1/namespaces/shop/daemonsets/agent": {
			"apiVersion": "apps/v1", "kind": "DaemonSet",
			"metadata": map[string]any{"namespace": "shop", "name": "agent", "uid": "uid-ds", "resourceVersion": "30", "generation": int64(1)},
			"spec":     map[string]any{"updateStrategy": map[string]any{"type": "RollingUpdate"}, "template": map[string]any{"metadata": map[string]any{}}},
		},
		"/apis/apps/v1/namespaces/shop/daemonsets/ondelete": {
			"apiVersion": "apps/v1", "kind": "DaemonSet",
			"metadata": map[string]any{"namespace": "shop", "name": "ondelete", "uid": "uid-ds-od", "resourceVersion": "30"},
			"spec":     map[string]any{"updateStrategy": map[string]any{"type": "OnDelete"}},
		},
		"/apis/argoproj.io/v1alpha1/namespaces/shop/rollouts/canary": {
			"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
			"metadata": map[string]any{"namespace": "shop", "name": "canary", "uid": "uid-ro", "resourceVersion": "40", "generation": int64(1)},
			"spec": map[string]any{
				"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "app", "image": "canary:v1"}}}},
			},
		},
		"/apis/argoproj.io/v1alpha1/namespaces/shop/rollouts/future-cutoff": {
			"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
			"metadata": map[string]any{"namespace": "shop", "name": "future-cutoff", "uid": "uid-ro-f", "resourceVersion": "41", "generation": int64(1)},
			"spec": map[string]any{
				"restartAt": "2099-01-01T00:00:00Z",
				"template":  map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "app", "image": "canary:v1"}}}},
			},
		},
	}

	var mu sync.Mutex
	stripMarkerNext := false
	plainText404Next := false
	patchCount := 0
	s, calls := setupInProcessK8sStub(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if plainText404Next && r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "proxy 404")
			return
		}
		obj, ok := objects[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
			return
		}
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(obj)
			return
		}
		if r.Method == http.MethodPatch {
			patchCount++
			body, _ := io.ReadAll(r.Body)
			var patch map[string]any
			_ = json.Unmarshal(body, &patch)
			if !stripMarkerNext {
				if specPatch, ok := patch["spec"].(map[string]any); ok {
					spec := obj["spec"].(map[string]any)
					if ra, ok := specPatch["restartAt"].(string); ok {
						spec["restartAt"] = ra
					}
					if tmplPatch, ok := specPatch["template"].(map[string]any); ok {
						if metaPatch, ok := tmplPatch["metadata"].(map[string]any); ok {
							if annPatch, ok := metaPatch["annotations"].(map[string]any); ok {
								tmpl, _ := spec["template"].(map[string]any)
								if tmpl == nil {
									tmpl = map[string]any{}
									spec["template"] = tmpl
								}
								tmeta, _ := tmpl["metadata"].(map[string]any)
								if tmeta == nil {
									tmeta = map[string]any{}
									tmpl["metadata"] = tmeta
								}
								tann, _ := tmeta["annotations"].(map[string]any)
								if tann == nil {
									tann = map[string]any{}
									tmeta["annotations"] = tann
								}
								for k, v := range annPatch {
									tann[k] = v
								}
							}
						}
					}
				}
			}
			meta := obj["metadata"].(map[string]any)
			meta["resourceVersion"] = meta["resourceVersion"].(string) + "1"
			if g, ok := meta["generation"].(int64); ok {
				meta["generation"] = g + 1
			}
			_ = json.NewEncoder(w).Encode(obj)
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	})

	// 1. Applicability refusals -> 422 action_not_applicable.
	for _, tc := range []struct{ id, name string }{
		{"apps/Deployment/restart", "paused"},
		{"apps/StatefulSet/restart", "partitioned"},
		{"apps/DaemonSet/restart", "ondelete"},
	} {
		rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/"+tc.id+"/preview",
			map[string]any{"target": map[string]string{"namespace": "shop", "name": tc.name}}, nil)
		if rec.Code != http.StatusUnprocessableEntity || decodeD4Error(t, rec).Code != pkgactions.ErrCodeActionNotApplicable {
			t.Fatalf("%s (%s): status=%d body=%s", tc.id, tc.name, rec.Code, rec.Body.String())
		}
	}

	// 2. Native Deployment restart: preview -> execute -> replay (no 2nd patch) -> conflict -> observe -> overwrite -> unknown.
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/preview",
		`{"target":{"namespace":"shop","name":"web"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("restart preview = %d: %s", rec.Code, rec.Body.String())
	}
	var prev1 pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prev1)

	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, ExecutionID: "restart-1", FromPreview: &prev1.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("restart execute = %d: %s", rec.Code, rec.Body.String())
	}
	if patchCount != 1 {
		t.Fatalf("patchCount = %d, want 1", patchCount)
	}

	// Replay with same executionId & same fromPreview recovers applied without another PATCH or false executedAs.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, ExecutionID: "restart-1", FromPreview: &prev1.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK || patchCount != 1 {
		t.Fatalf("restart replay status=%d patchCount=%d body=%s", rec.Code, patchCount, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"executedAs"`) {
		t.Fatalf("restart replay must omit executedAs: %s", rec.Body.String())
	}

	// Replay with same executionId & different digest -> 409 execution_conflict.
	badFP := prev1.FromPreview
	badFP.Digest = "v1:sha256:1111111111111111111111111111111111111111111111111111111111111111"
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, ExecutionID: "restart-1", FromPreview: &badFP,
	}, nil)
	if rec.Code != http.StatusConflict || decodeD4Error(t, rec).Code != pkgactions.ErrCodeExecutionConflict {
		t.Fatalf("restart conflict status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Observe matching executionId -> landed.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/observe", pkgactions.ObserveRequest{
		ExecutionID: "restart-1", Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, FromPreview: &prev1.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("restart observe status=%d body=%s", rec.Code, rec.Body.String())
	}
	var obs pkgactions.ObserveResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &obs)
	if obs.Dispatch.State != pkgactions.ObserveStateLanded || !obs.Dispatch.Terminal {
		t.Fatalf("observe = %+v, want landed/terminal", obs)
	}

	// Next preview has a DIFFERENT digest (because before restartedAt changed!), and executing it overwrites marker.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/preview",
		`{"target":{"namespace":"shop","name":"web"}}`, nil)
	var prev2 pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prev2)
	if prev2.FromPreview.Digest == prev1.FromPreview.Digest {
		t.Fatalf("second restart preview reused same digest despite updated restartedAt")
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, ExecutionID: "restart-2", FromPreview: &prev2.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("second restart execute status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Observing the overwritten executionId "restart-1" now returns unknown (non-terminal).
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/observe", pkgactions.ObserveRequest{
		ExecutionID: "restart-1", Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, FromPreview: &prev1.FromPreview,
	}, nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &obs)
	if obs.Dispatch.State != pkgactions.ObserveStateUnknown || obs.Dispatch.Terminal {
		t.Fatalf("overwritten observe = %+v, want unknown/false", obs)
	}

	// Observing a mismatched actionVersion or apiVersion fails with 409 and retry:none
	// (never suggests reapproving a new write; dispatch:not_dispatched is about the read).
	badVerFP := prev1.FromPreview
	badVerFP.ActionVersion = 99
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/observe", pkgactions.ObserveRequest{
		ExecutionID: "restart-1", Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, FromPreview: &badVerFP,
	}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("observe version mismatch status=%d body=%s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeActionVersionMismatch || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("observe version mismatch error = %+v, want action_version_mismatch/none/not_dispatched", e)
	}
	badAPIFP := prev1.FromPreview
	badAPIFP.APIVersion = "apps/v1beta2"
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/observe", pkgactions.ObserveRequest{
		ExecutionID: "restart-1", Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, FromPreview: &badAPIFP,
	}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("observe apiVersion mismatch status=%d body=%s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeAPIVersionUnavailable || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("observe apiVersion mismatch error = %+v, want api_version_unavailable/none/not_dispatched", e)
	}

	// Native restart: a different-UID target destroys the sole evidence carrier -> terminal unknown on /observe,
	// while /execute preserves replay ordering and still reports 409 target_replaced.
	mu.Lock()
	origDep := objects["/apis/apps/v1/namespaces/shop/deployments/web"]
	objects["/apis/apps/v1/namespaces/shop/deployments/web"] = map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"namespace": "shop", "name": "web", "uid": "uid-dep-replaced", "resourceVersion": "99", "generation": int64(1)},
		"spec":     map[string]any{"template": map[string]any{"metadata": map[string]any{"annotations": map[string]any{}}}},
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/observe", pkgactions.ObserveRequest{
		ExecutionID: "restart-1", Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, FromPreview: &prev1.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("replaced restart observe status=%d body=%s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &obs)
	if obs.Dispatch.State != pkgactions.ObserveStateUnknown || !obs.Dispatch.Terminal {
		t.Fatalf("replaced restart observe = %+v, want unknown/true", obs)
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, ExecutionID: "restart-1", FromPreview: &prev1.FromPreview,
	}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("replaced restart execute status=%d body=%s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeTargetReplaced || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("replaced restart execute error = %+v", e)
	}

	// Native restart: a missing target destroys the sole evidence carrier -> terminal unknown on /observe,
	// while /execute still reports 404 target_not_found.
	mu.Lock()
	delete(objects, "/apis/apps/v1/namespaces/shop/deployments/web")
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/observe", pkgactions.ObserveRequest{
		ExecutionID: "restart-1", Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, FromPreview: &prev1.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("missing restart observe status=%d body=%s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &obs)
	if obs.Dispatch.State != pkgactions.ObserveStateUnknown || !obs.Dispatch.Terminal {
		t.Fatalf("missing restart observe = %+v, want unknown/true", obs)
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, ExecutionID: "restart-1", FromPreview: &prev1.FromPreview,
	}, nil)
	if rec.Code != http.StatusNotFound || decodeD4Error(t, rec).Code != pkgactions.ErrCodeTargetNotFound {
		t.Fatalf("missing restart execute status=%d body=%s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	objects["/apis/apps/v1/namespaces/shop/deployments/web"] = origDep
	plainText404Next = true
	patchesBefore := patchCount
	mu.Unlock()
	var auditBuf bytes.Buffer
	prevLogOut := log.Writer()
	log.SetOutput(&auditBuf)
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/observe", pkgactions.ObserveRequest{
		ExecutionID: "restart-proxy-404", Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, FromPreview: &prev1.FromPreview,
	}, nil)
	if rec.Code != http.StatusServiceUnavailable || decodeD4Error(t, rec).Retry != pkgactions.RetryLater {
		log.SetOutput(prevLogOut)
		t.Fatalf("proxy 404 restart observe status=%d body=%s, want 503 retry:later", rec.Code, rec.Body.String())
	}
	auditBuf.Reset()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, ExecutionID: "restart-proxy-404", FromPreview: &prev1.FromPreview,
	}, nil)
	log.SetOutput(prevLogOut)
	mu.Lock()
	plainText404Next = false
	mu.Unlock()
	if e := decodeD4Error(t, rec); rec.Code != http.StatusServiceUnavailable || e.Code != pkgactions.ErrCodeTemporarilyUnavailable ||
		e.Retry != pkgactions.RetryLater || e.Dispatch != pkgactions.DispatchNotDispatched || patchCount != patchesBefore {
		t.Fatalf("proxy 404 restart execute status=%d err=%+v patches=%d/%d", rec.Code, e, patchCount, patchesBefore)
	}
	if logged := auditBuf.String(); !strings.Contains(logged, `outcome="no-write"`) || !strings.Contains(logged, `invocationID="restart-proxy-404"`) {
		t.Fatalf("proxy 404 restart audit = %q, want outcome=\"no-write\" and invocationID", logged)
	}

	// 3. Admission stripping restart marker -> 503 dispatch_unknown, retry: none.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/StatefulSet/restart/preview",
		`{"target":{"namespace":"shop","name":"db"}}`, nil)
	var stsPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &stsPrev)
	mu.Lock()
	stripMarkerNext = true
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/StatefulSet/restart/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "db"}, ExecutionID: "sts-stripped", FromPreview: &stsPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("stripped restart status=%d, want 503", rec.Code)
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeDispatchUnknown || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchUnknown {
		t.Fatalf("stripped restart error = %+v", e)
	}
	mu.Lock()
	stripMarkerNext = false
	mu.Unlock()

	// DaemonSet restart succeeds.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/DaemonSet/restart/preview",
		`{"target":{"namespace":"shop","name":"agent"}}`, nil)
	var dsPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &dsPrev)
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/DaemonSet/restart/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "agent"}, ExecutionID: "ds-1", FromPreview: &dsPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("daemonset restart = %d: %s", rec.Code, rec.Body.String())
	}

	// 4. Argo Rollout restart: sets ONLY spec.restartAt, leaves NO marker, observe=false, future cutoff -> noop.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/preview",
		`{"target":{"namespace":"shop","name":"canary"}}`, nil)
	var roPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &roPrev)
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "canary"}, ExecutionID: "ro-1", FromPreview: &roPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("rollout restart = %d: %s", rec.Code, rec.Body.String())
	}
	lastCall := (*calls)[len(*calls)-1]
	if !strings.Contains(lastCall.Body, `"restartAt"`) || strings.Contains(lastCall.Body, "execution-id") || strings.Contains(lastCall.Body, "template") {
		t.Fatalf("rollout restart patch must only set spec.restartAt, got: %s", lastCall.Body)
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/observe", pkgactions.ObserveRequest{
		ExecutionID: "ro-1", Target: pkgactions.TargetRef{Namespace: "shop", Name: "canary"}, FromPreview: &roPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusUnprocessableEntity || decodeD4Error(t, rec).Code != pkgactions.ErrCodeActionNotApplicable {
		t.Fatalf("rollout observe status=%d body=%s", rec.Code, rec.Body.String())
	}
	// Future cutoff -> preview explicitly labels no-op with raw empty changes array, execute returns 200 noop with no PATCH,
	// and real drift rejects the stale no-op approval with 409 preview_mismatch.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/preview",
		`{"target":{"namespace":"shop","name":"future-cutoff"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("rollout noop preview status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"changes":[]`) {
		t.Fatalf("rollout noop preview must serialize raw empty changes array: %s", rec.Body.String())
	}
	var roNoopPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &roNoopPrev)
	if !strings.Contains(roNoopPrev.Summary, "(no-op)") || !strings.Contains(roNoopPrev.Summary, "2099-01-01T00:00:00Z") {
		t.Fatalf("rollout noop preview summary = %q, want (no-op) label and cutoff timestamp", roNoopPrev.Summary)
	}
	if len(roNoopPrev.Changes) != 0 {
		t.Fatalf("rollout noop preview changes = %+v, want empty changes", roNoopPrev.Changes)
	}
	beforeNoop := patchCount
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "future-cutoff"}, ExecutionID: "ro-noop", FromPreview: &roNoopPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK || patchCount != beforeNoop {
		t.Fatalf("rollout noop status=%d patchCount=%d/%d body=%s", rec.Code, patchCount, beforeNoop, rec.Body.String())
	}
	var noopResp pkgactions.ExecuteResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &noopResp)
	if noopResp.Outcome != pkgactions.OutcomeNoop {
		t.Fatalf("rollout noop outcome = %q", noopResp.Outcome)
	}
	mu.Lock()
	objects["/apis/argoproj.io/v1alpha1/namespaces/shop/rollouts/future-cutoff"]["spec"].(map[string]any)["restartAt"] = "2020-01-01T00:00:00Z"
	objects["/apis/argoproj.io/v1alpha1/namespaces/shop/rollouts/future-cutoff"]["metadata"].(map[string]any)["resourceVersion"] = "51"
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "future-cutoff"}, ExecutionID: "ro-noop-stale", FromPreview: &roNoopPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusConflict || patchCount != beforeNoop {
		t.Fatalf("stale rollout noop status=%d patchCount=%d/%d body=%s", rec.Code, patchCount, beforeNoop, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodePreviewMismatch || e.Retry != pkgactions.RetryReapprove || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("stale rollout noop error = %+v", e)
	}
}

func TestMountedD4DeploymentRollbackRedactionUnstructuredDigestAndNoop(t *testing.T) {
	deploy := map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{
			"namespace": "shop", "name": "web", "uid": "uid-dep", "resourceVersion": "10", "generation": int64(3),
			"annotations": map[string]any{
				"deployment.kubernetes.io/revision": "3",
				"kubernetes.io/change-cause":        "SECRET_LIVE_CAUSE",
			},
		},
		"spec": map[string]any{
			"replicas": int64(2),
			"strategy": map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxSurge": "25%", "maxUnavailable": "25%"}},
			"template": map[string]any{
				"metadata": map[string]any{"labels": map[string]any{"app": "web"}},
				"spec": map[string]any{
					"containers": []any{map[string]any{
						"name":  "app",
						"image": "app:v3",
						"env":   []any{map[string]any{"name": "API_SECRET", "value": "SUPER_SECRET_LIVE_VALUE"}},
					}},
				},
			},
		},
	}
	rsRev2 := map[string]any{
		"apiVersion": "apps/v1", "kind": "ReplicaSet",
		"metadata": map[string]any{
			"namespace": "shop", "name": "web-rs-2", "uid": "uid-rs-2",
			"annotations": map[string]any{
				"deployment.kubernetes.io/revision": "2",
				"kubernetes.io/change-cause":        "SECRET_TARGET_CAUSE",
			},
			"ownerReferences": []any{map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "web", "uid": "uid-dep", "controller": true}},
		},
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{"labels": map[string]any{"app": "web", "pod-template-hash": "abc123"}},
				"spec": map[string]any{
					"containers": []any{map[string]any{
						"name":  "app",
						"image": "app:v2",
						"env":   []any{map[string]any{"name": "API_SECRET", "value": "SUPER_SECRET_TARGET_VALUE"}},
					}},
				},
			},
		},
	}
	rsRev3Same := map[string]any{
		"apiVersion": "apps/v1", "kind": "ReplicaSet",
		"metadata": map[string]any{
			"namespace": "shop", "name": "web-rs-3", "uid": "uid-rs-3",
			"annotations": map[string]any{
				"deployment.kubernetes.io/revision": "3",
				"kubernetes.io/change-cause":        "DIFFERENT_METADATA_ONLY",
			},
			"ownerReferences": []any{map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "web", "uid": "uid-dep", "controller": true}},
		},
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{"labels": map[string]any{"app": "web", "pod-template-hash": "def456"}},
				"spec": map[string]any{
					"containers": []any{map[string]any{
						"name":  "app",
						"image": "app:v3",
						"env":   []any{map[string]any{"name": "API_SECRET", "value": "SUPER_SECRET_LIVE_VALUE"}},
					}},
				},
			},
		},
	}

	var mu sync.Mutex
	patchCalls := 0
	var patchErrStatus map[string]any
	var mutateStoredTemplate func(map[string]any)
	conflictNextRollback := false
	s, calls := setupInProcessK8sStub(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web":
			_ = json.NewEncoder(w).Encode(deploy)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/shop/replicasets":
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "apps/v1", "kind": "ReplicaSetList", "items": []any{rsRev2, rsRev3Same}})
		case r.Method == http.MethodPatch && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web":
			patchCalls++
			if patchErrStatus != nil {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_ = json.NewEncoder(w).Encode(patchErrStatus)
				return
			}
			if conflictNextRollback {
				conflictNextRollback = false
				deploy["metadata"].(map[string]any)["resourceVersion"] = "11"
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Conflict", "code": 409,
				})
				return
			}
			body, _ := io.ReadAll(r.Body)
			var ops []map[string]any
			_ = json.Unmarshal(body, &ops)
			for _, op := range ops {
				switch op["path"] {
				case "/spec/template":
					deploy["spec"].(map[string]any)["template"] = op["value"]
				case "/metadata/annotations":
					deploy["metadata"].(map[string]any)["annotations"] = op["value"]
				}
			}
			if mutateStoredTemplate != nil {
				mutateStoredTemplate(deploy["spec"].(map[string]any)["template"].(map[string]any))
			}
			meta := deploy["metadata"].(map[string]any)
			meta["resourceVersion"] = "12"
			meta["generation"] = int64(4)
			_ = json.NewEncoder(w).Encode(deploy)
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
		}
	})

	// 1. Preview revision 2: check strict redaction (no secrets, no annotation values, no templateDigest).
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/rollback/preview",
		`{"target":{"namespace":"shop","name":"web"},"parameters":{"revision":2}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("rollback preview = %d: %s", rec.Code, rec.Body.String())
	}
	rawBody := rec.Body.String()
	for _, forbidden := range []string{"SUPER_SECRET_LIVE_VALUE", "SUPER_SECRET_TARGET_VALUE", "SECRET_LIVE_CAUSE", "SECRET_TARGET_CAUSE", "templateDigest"} {
		if strings.Contains(rawBody, forbidden) {
			t.Fatalf("rollback preview leaked %q in payload: %s", forbidden, rawBody)
		}
	}
	var prev2 pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prev2)
	if len(prev2.Changes) != 1 || len(prev2.Changes[0].Deltas) != 1 ||
		prev2.Changes[0].Deltas[0].Path != "/spec/template/spec/containers/0/image" ||
		prev2.Changes[0].Deltas[0].Before != "app:v3" || prev2.Changes[0].Deltas[0].After != "app:v2" {
		t.Fatalf("rollback deltas = %+v, want /spec/template/spec/containers/0/image app:v3 -> app:v2", prev2.Changes)
	}
	if pre := decodeTestPrecondition(t, prev2.FromPreview.Preconditions[0]); pre.Strategy != resourceactions.PreconditionResourceVersion {
		t.Fatalf("rollback strategy = %q, want resource_version", pre.Strategy)
	}

	// 2. Mutating an unknown unstructured field on target ReplicaSet, live strategy alone, or live replicas alone changes digest -> 409 preview_mismatch with zero writes.
	mu.Lock()
	rsRev2["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["xUnknownField"] = "changed"
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/rollback/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"revision":2}`),
		ExecutionID: "rb-unknown-field", FromPreview: &prev2.FromPreview,
	}, nil)
	if rec.Code != http.StatusConflict || decodeD4Error(t, rec).Code != pkgactions.ErrCodePreviewMismatch || patchCalls != 0 {
		t.Fatalf("unstructured unknown field change should cause preview_mismatch with zero writes: status=%d patchCalls=%d body=%s", rec.Code, patchCalls, rec.Body.String())
	}
	mu.Lock()
	delete(rsRev2["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any), "xUnknownField")
	origStrategy := deploy["spec"].(map[string]any)["strategy"]
	deploy["spec"].(map[string]any)["strategy"] = map[string]any{"type": "Recreate"}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/rollback/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"revision":2}`),
		ExecutionID: "rb-strategy-drift", FromPreview: &prev2.FromPreview,
	}, nil)
	if rec.Code != http.StatusConflict || decodeD4Error(t, rec).Code != pkgactions.ErrCodePreviewMismatch || patchCalls != 0 {
		t.Fatalf("strategy-only drift should cause preview_mismatch with zero writes: status=%d patchCalls=%d body=%s", rec.Code, patchCalls, rec.Body.String())
	}
	mu.Lock()
	deploy["spec"].(map[string]any)["strategy"] = origStrategy
	deploy["spec"].(map[string]any)["replicas"] = int64(5)
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/rollback/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"revision":2}`),
		ExecutionID: "rb-replicas-drift", FromPreview: &prev2.FromPreview,
	}, nil)
	if rec.Code != http.StatusConflict || decodeD4Error(t, rec).Code != pkgactions.ErrCodePreviewMismatch || patchCalls != 0 {
		t.Fatalf("replicas-only drift should cause preview_mismatch with zero writes: status=%d patchCalls=%d body=%s", rec.Code, patchCalls, rec.Body.String())
	}
	mu.Lock()
	deploy["spec"].(map[string]any)["replicas"] = int64(2)
	mu.Unlock()

	// 3. Metadata-only rollback (revision 3 matches live template) -> preview emits no displayed
	// changes/diff sections for skipped annotation writes while keeping summary & revision identity;
	// execute returns 200 noop, zero PATCHes.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/rollback/preview",
		`{"target":{"namespace":"shop","name":"web"},"parameters":{"revision":3}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("noop rollback preview status=%d body=%s", rec.Code, rec.Body.String())
	}
	var prev3 pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prev3)
	if !strings.Contains(prev3.Summary, "(no-op)") || len(prev3.Changes) != 0 {
		t.Fatalf("noop rollback preview summary=%q changes=%+v, want (no-op) and empty changes", prev3.Summary, prev3.Changes)
	}
	var noopPrevDetail struct {
		Detail struct {
			Revision              int64    `json:"revision"`
			ReplicaSetName        string   `json:"replicaSetName"`
			ReplicaSetUID         string   `json:"replicaSetUid"`
			ChangedSections       []string `json:"changedSections"`
			ChangedAnnotationKeys []string `json:"changedAnnotationKeys"`
		} `json:"detail"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &noopPrevDetail); err != nil {
		t.Fatalf("decode noop rollback detail: %v", err)
	}
	if noopPrevDetail.Detail.Revision != 3 || noopPrevDetail.Detail.ReplicaSetName != "web-rs-3" || noopPrevDetail.Detail.ReplicaSetUID != "uid-rs-3" {
		t.Fatalf("noop rollback detail identity = %+v", noopPrevDetail.Detail)
	}
	if len(noopPrevDetail.Detail.ChangedSections) != 0 || len(noopPrevDetail.Detail.ChangedAnnotationKeys) != 0 ||
		strings.Contains(rec.Body.String(), `"changedSections"`) || strings.Contains(rec.Body.String(), `"changedAnnotationKeys"`) {
		t.Fatalf("noop rollback preview must omit unwritten annotation diffs: %s", rec.Body.String())
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/rollback/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"revision":3}`),
		ExecutionID: "rb-noop", FromPreview: &prev3.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK || patchCalls != 0 {
		t.Fatalf("noop rollback status=%d patchCalls=%d body=%s", rec.Code, patchCalls, rec.Body.String())
	}
	var noopResp pkgactions.ExecuteResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &noopResp)
	if noopResp.Outcome != pkgactions.OutcomeNoop {
		t.Fatalf("outcome = %q, want noop", noopResp.Outcome)
	}

	// 3b. Container image change alongside an unsummarized podSpec field (hostPID) reports BOTH
	// containers and podSpec in preview detail without leaking field names or values.
	mu.Lock()
	rsRev2["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["hostPID"] = true
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/rollback/preview",
		`{"target":{"namespace":"shop","name":"web"},"parameters":{"revision":2}}`, nil)
	mu.Lock()
	delete(rsRev2["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any), "hostPID")
	mu.Unlock()
	if rec.Code != http.StatusOK {
		t.Fatalf("containers+podSpec preview status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "hostPID") {
		t.Fatalf("containers+podSpec preview leaked hostPID: %s", rec.Body.String())
	}
	var mixedDetail struct {
		Detail struct {
			ChangedSections []string `json:"changedSections"`
		} `json:"detail"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &mixedDetail); err != nil {
		t.Fatalf("decode mixed rollback detail: %v", err)
	}
	if !reflect.DeepEqual(mixedDetail.Detail.ChangedSections, []string{"annotations", "containers", "podSpec"}) {
		t.Fatalf("containers+hostPID preview changedSections = %v, want [annotations containers podSpec]", mixedDetail.Detail.ChangedSections)
	}

	// 4. Policy-shaped cause-less 422 with unchanged UID stays 422 action_not_applicable (retry: none, no false preview_mismatch).
	mu.Lock()
	patchErrStatus = map[string]any{
		"kind": "Status", "apiVersion": "v1", "status": "Failure",
		"message": "ValidatingAdmissionPolicy 'no-legacy-images' denied request: image app:v2 is disallowed",
		"reason":  "Invalid", "code": 422,
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/rollback/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"revision":2}`),
		ExecutionID: "rb-policy-422", FromPreview: &prev2.FromPreview,
	}, nil)
	if rec.Code != http.StatusUnprocessableEntity || patchCalls != 1 {
		t.Fatalf("rollback policy 422 status=%d patchCalls=%d body=%s", rec.Code, patchCalls, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeActionNotApplicable || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched || strings.Contains(rec.Body.String(), "no-legacy-images") {
		t.Fatalf("rollback policy 422 error = %+v body=%s", e, rec.Body.String())
	}
	mu.Lock()
	patchErrStatus = nil
	mu.Unlock()

	// 5. Execute revision 2 with one status-only RV conflict retry -> 200 applied,
	// JSON Patch on Deployment only (no write to ReplicaSet), using replace /metadata/uid (never test) and exact map replacement.
	mu.Lock()
	conflictNextRollback = true
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/rollback/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"revision":2}`),
		ExecutionID: "rb-apply", FromPreview: &prev2.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK || patchCalls != 3 {
		t.Fatalf("rollback execute status=%d patchCalls=%d body=%s", rec.Code, patchCalls, rec.Body.String())
	}
	lastCall := (*calls)[len(*calls)-1]
	if lastCall.ContentType != "application/json-patch+json" {
		t.Fatalf("rollback content-type = %q, want json-patch", lastCall.ContentType)
	}
	var ops []map[string]any
	if err := json.Unmarshal([]byte(lastCall.Body), &ops); err != nil {
		t.Fatalf("unmarshal rollback patch: %v", err)
	}
	if len(ops) != 4 ||
		ops[0]["op"] != "replace" || ops[0]["path"] != "/metadata/resourceVersion" || ops[0]["value"] != "11" ||
		ops[1]["op"] != "replace" || ops[1]["path"] != "/metadata/uid" || ops[1]["value"] != "uid-dep" ||
		ops[2]["op"] != "replace" || ops[2]["path"] != "/spec/template" ||
		ops[3]["op"] != "add" || ops[3]["path"] != "/metadata/annotations" {
		t.Fatalf("rollback JSON patch ops = %+v, want replace RV=11 + replace UID + exact template/annotations maps", ops)
	}
	if strings.Contains(lastCall.Body, `"op":"test"`) {
		t.Fatalf("rollback patch must not contain RFC 6902 test ops: %s", lastCall.Body)
	}

	// 6. Stored-template confirmation failures: admission mutating a known field or stripping an
	// unknown unstructured field that typed normalization drops must both return 503 dispatch_unknown.
	mu.Lock()
	rsRev3Same["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["xUnknownField"] = "kept-in-rev3"
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/rollback/preview",
		`{"target":{"namespace":"shop","name":"web"},"parameters":{"revision":3}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview rev3 with unknown field = %d: %s", rec.Code, rec.Body.String())
	}
	var prev3Unknown pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prev3Unknown)

	// Known field mutated in stored reply -> 503 dispatch_unknown.
	mu.Lock()
	savedTemplate := deploy["spec"].(map[string]any)["template"]
	savedAnnotations := deploy["metadata"].(map[string]any)["annotations"]
	mutateStoredTemplate = func(tpl map[string]any) {
		tpl["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["image"] = "app:mutated-by-admission"
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/rollback/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"revision":3}`),
		ExecutionID: "rb-confirm-known-mutated", FromPreview: &prev3Unknown.FromPreview,
	}, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("stored known-field mutation status=%d body=%s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeDispatchUnknown || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchUnknown {
		t.Fatalf("stored known-field mutation error = %+v", e)
	}

	// Unknown unstructured field stripped in stored reply -> 503 dispatch_unknown.
	mu.Lock()
	deploy["spec"].(map[string]any)["template"] = savedTemplate
	deploy["metadata"].(map[string]any)["annotations"] = savedAnnotations
	mutateStoredTemplate = func(tpl map[string]any) {
		delete(tpl["spec"].(map[string]any), "xUnknownField")
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/rollback/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"revision":3}`),
		ExecutionID: "rb-confirm-unknown-stripped", FromPreview: &prev3Unknown.FromPreview,
	}, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("stored unknown-field strip status=%d body=%s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeDispatchUnknown || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchUnknown {
		t.Fatalf("stored unknown-field strip error = %+v", e)
	}

	// 7. Generic no-op respects unknown unstructured field differences: when live and target differ
	// ONLY in spec.xUnknownField (plus Deployment annotations), generic rollback is NOT a no-op,
	// preview reports both annotations and podSpec without leaking values, and execute dispatches the PATCH.
	mu.Lock()
	deploy["metadata"].(map[string]any)["annotations"] = savedAnnotations
	deploy["spec"].(map[string]any)["template"] = map[string]any{
		"metadata": map[string]any{"labels": map[string]any{"app": "web"}},
		"spec": map[string]any{
			"containers": []any{map[string]any{
				"name":  "app",
				"image": "app:v3",
				"env":   []any{map[string]any{"name": "API_SECRET", "value": "SUPER_SECRET_LIVE_VALUE"}},
			}},
			"xUnknownField": "live-only",
		},
	}
	mutateStoredTemplate = nil
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/rollback/preview",
		`{"target":{"namespace":"shop","name":"web"},"parameters":{"revision":3}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview unknown-only diff = %d: %s", rec.Code, rec.Body.String())
	}
	var prevUnknownOnly pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prevUnknownOnly)
	rawUnknownPreview := rec.Body.String()
	for _, forbidden := range []string{"SUPER_SECRET_LIVE_VALUE", "SECRET_TARGET_CAUSE", "DIFFERENT_METADATA_ONLY", "xUnknownField", "live-only", "kept-in-rev3"} {
		if strings.Contains(rawUnknownPreview, forbidden) {
			t.Fatalf("unknown-only rollback preview leaked %q: %s", forbidden, rawUnknownPreview)
		}
	}
	var unknownPreview struct {
		Detail struct {
			ChangedSections       []string `json:"changedSections"`
			ChangedAnnotationKeys []string `json:"changedAnnotationKeys"`
		} `json:"detail"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &unknownPreview); err != nil {
		t.Fatalf("decode unknown-only detail: %v", err)
	}
	if !reflect.DeepEqual(unknownPreview.Detail.ChangedSections, []string{"annotations", "podSpec"}) {
		t.Fatalf("unknown-only preview changedSections = %v, want [annotations podSpec]", unknownPreview.Detail.ChangedSections)
	}
	if !reflect.DeepEqual(unknownPreview.Detail.ChangedAnnotationKeys, []string{"kubernetes.io/change-cause"}) {
		t.Fatalf("unknown-only preview changedAnnotationKeys = %v, want [kubernetes.io/change-cause]", unknownPreview.Detail.ChangedAnnotationKeys)
	}
	beforePatch := patchCalls
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/rollback/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"revision":3}`),
		ExecutionID: "rb-unknown-only-apply", FromPreview: &prevUnknownOnly.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK || patchCalls != beforePatch+1 {
		t.Fatalf("unknown-only rollback status=%d patchCalls=%d (want %d) body=%s", rec.Code, patchCalls, beforePatch+1, rec.Body.String())
	}
	var appliedUnknown pkgactions.ExecuteResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &appliedUnknown)
	if appliedUnknown.Outcome != pkgactions.OutcomeApplied {
		t.Fatalf("unknown-only rollback outcome = %q, want applied", appliedUnknown.Outcome)
	}

	// 8. Legacy HTTP rollback route restores frozen "revision 42 not found" message on 404.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/workloads/deployments/shop/web/rollback", `{"revision":42}`, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("legacy missing revision status=%d body=%s", rec.Code, rec.Body.String())
	}
	var legacyErr struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &legacyErr); err != nil || legacyErr.Error != "revision 42 not found" {
		t.Fatalf("legacy missing revision body = %s, want exact error %q", rec.Body.String(), "revision 42 not found")
	}
}

func TestMountedD4CronJobTriggerReplayObserveAccessAndConflicts(t *testing.T) {
	cronJob := map[string]any{
		"apiVersion": "batch/v1", "kind": "CronJob",
		"metadata": map[string]any{"namespace": "ops", "name": "nightly", "uid": "uid-cj", "resourceVersion": "5"},
		"spec": map[string]any{
			"schedule": "0 0 * * *",
			"jobTemplate": map[string]any{
				"spec": map[string]any{
					"template": map[string]any{
						"spec": map[string]any{
							"restartPolicy": "Never",
							"containers":    []any{map[string]any{"name": "run", "image": "busybox:1.36", "env": []any{map[string]any{"name": "TOKEN", "value": "CRON_SECRET_TOKEN"}}}},
						},
					},
				},
			},
		},
	}

	var mu sync.Mutex
	jobs := map[string]map[string]any{}
	createCount := 0
	cronJobDeleted := false
	denyJobGetSAR := false
	synthetic409OnCreate := false
	plainText404JobGet := false
	raceJobOnCreate := map[string]map[string]any{}
	var sarChecked []authv1.ResourceAttributes
	var onCronJobGet func()

	s, _ := setupInProcessK8sStub(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews" {
			var sar authv1.SelfSubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&sar)
			allowed := true
			if sar.Spec.ResourceAttributes != nil {
				sarChecked = append(sarChecked, *sar.Spec.ResourceAttributes)
				if denyJobGetSAR && sar.Spec.ResourceAttributes.Resource == "jobs" && sar.Spec.ResourceAttributes.Verb == "get" {
					allowed = false
				}
			}
			sar.APIVersion = authv1.SchemeGroupVersion.String()
			sar.Kind = "SelfSubjectAccessReview"
			sar.Status.Allowed = allowed
			_ = json.NewEncoder(w).Encode(sar)
			return
		}
		if r.URL.Path == "/apis/batch/v1/namespaces/ops/cronjobs/nightly" && r.Method == http.MethodGet {
			if onCronJobGet != nil {
				onCronJobGet()
			}
			if cronJobDeleted {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
				return
			}
			_ = json.NewEncoder(w).Encode(cronJob)
			return
		}
		if r.URL.Path == "/apis/batch/v1/namespaces/ops/jobs" && r.Method == http.MethodPost {
			createCount++
			var job map[string]any
			_ = json.NewDecoder(r.Body).Decode(&job)
			meta := job["metadata"].(map[string]any)
			// Simulate OwnerReferencesPermissionEnforcement for a caller holding
			// only the permissions advertised by /access (no cronjobs/finalizers update).
			if refs, ok := meta["ownerReferences"].([]any); ok {
				for _, rawRef := range refs {
					if ref, ok := rawRef.(map[string]any); ok {
						if blocking, _ := ref["blockOwnerDeletion"].(bool); blocking {
							w.WriteHeader(http.StatusForbidden)
							_ = json.NewEncoder(w).Encode(map[string]any{
								"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403,
								"message": "cannot set blockOwnerDeletion if an ownerReference refers to a resource you can't set finalizers on",
							})
							return
						}
					}
				}
			}
			name := meta["name"].(string)
			if raced, ok := raceJobOnCreate[name]; ok {
				delete(raceJobOnCreate, name)
				jobs[name] = raced
			}
			if synthetic409OnCreate {
				synthetic409OnCreate = false
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, "gateway conflict")
				return
			}
			if _, exists := jobs[name]; exists {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "AlreadyExists", "code": 409})
				return
			}
			meta["uid"] = "uid-job-" + name
			meta["resourceVersion"] = "100"
			meta["generation"] = int64(1)
			jobs[name] = job
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(job)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/apis/batch/v1/namespaces/ops/jobs/") && r.Method == http.MethodGet {
			if plainText404JobGet {
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, "proxy 404")
				return
			}
			name := strings.TrimPrefix(r.URL.Path, "/apis/batch/v1/namespaces/ops/jobs/")
			job, ok := jobs[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
				return
			}
			_ = json.NewEncoder(w).Encode(job)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})

	// 1. Access checks exact named cronjobs/get and namespace jobs/get + jobs/create.
	denyJobGetSAR = true
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/access",
		`{"target":{"namespace":"ops","name":"nightly"}}`, nil)
	var acc pkgactions.AccessResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &acc)
	if acc.Access != pkgactions.AccessDenied {
		t.Fatalf("access when batch/jobs get denied = %q, want denied", acc.Access)
	}
	denyJobGetSAR = false
	mu.Lock()
	sarChecked = nil
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/access",
		`{"target":{"namespace":"ops","name":"nightly"}}`, nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &acc)
	if rec.Code != http.StatusOK || acc.Access != pkgactions.AccessAllowed || len(sarChecked) != 3 {
		t.Fatalf("allowed access = %d %q sarChecked=%+v", rec.Code, acc.Access, sarChecked)
	}
	if sarChecked[0].Group != "batch" || sarChecked[0].Resource != "cronjobs" || sarChecked[0].Verb != "get" || sarChecked[0].Namespace != "ops" || sarChecked[0].Name != "nightly" ||
		sarChecked[1].Group != "batch" || sarChecked[1].Resource != "jobs" || sarChecked[1].Verb != "get" || sarChecked[1].Namespace != "ops" || sarChecked[1].Name != "" ||
		sarChecked[2].Group != "batch" || sarChecked[2].Resource != "jobs" || sarChecked[2].Verb != "create" || sarChecked[2].Namespace != "ops" || sarChecked[2].Name != "" {
		t.Fatalf("cronjob trigger access SARs = %+v, want named cronjobs/get and namespace jobs/get + jobs/create", sarChecked)
	}

	// 2. Preview redacts raw template & secret env values.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/preview",
		`{"target":{"namespace":"ops","name":"nightly"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("cronjob trigger preview = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "CRON_SECRET_TOKEN") {
		t.Fatalf("cronjob trigger preview leaked secret value: %s", rec.Body.String())
	}
	var prev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prev)
	if pre := decodeTestPrecondition(t, prev.FromPreview.Preconditions[0]); pre.Strategy != resourceactions.PreconditionUIDOnly {
		t.Fatalf("cronjob trigger precondition strategy = %q, want uid_only", pre.Strategy)
	}

	// 2b. Status-only RV churn on CronJob (e.g. lastScheduleTime tick) does NOT stale-reject execute.
	mu.Lock()
	cronJob["metadata"].(map[string]any)["resourceVersion"] = "25"
	mu.Unlock()

	// 3. Fresh execute creates exactly one Job and identifies its actual caller in executedAs.
	alice := &auth.User{Username: "alice@example.com", Groups: []string{"devs"}}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}, ExecutionID: "cj-exec-1", FromPreview: &prev.FromPreview,
	}, alice)
	if rec.Code != http.StatusOK || createCount != 1 {
		t.Fatalf("trigger execute status=%d createCount=%d body=%s", rec.Code, createCount, rec.Body.String())
	}
	var execResp pkgactions.ExecuteResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &execResp)
	wantJobName := k8score.DeriveCronJobTriggerJobName("ops", "nightly", "cj-exec-1")
	if len(execResp.Effects) != 1 || execResp.Effects[0].Object.Name != wantJobName {
		t.Fatalf("effects = %+v, want job %q", execResp.Effects, wantJobName)
	}
	if execResp.ExecutedAs == nil || execResp.ExecutedAs.User != "alice@example.com" {
		t.Fatalf("fresh trigger executedAs = %+v, want alice@example.com", execResp.ExecutedAs)
	}
	// Created Job preserves controller ownerReference without blockOwnerDeletion.
	mu.Lock()
	createdOwnerRefs := jobs[wantJobName]["metadata"].(map[string]any)["ownerReferences"].([]any)
	mu.Unlock()
	if len(createdOwnerRefs) != 1 {
		t.Fatalf("created job ownerReferences = %+v", createdOwnerRefs)
	}
	ownerRef := createdOwnerRefs[0].(map[string]any)
	if ownerRef["uid"] != "uid-cj" || ownerRef["name"] != "nightly" || ownerRef["controller"] != true {
		t.Fatalf("created job ownerRef = %+v, want controller ref for uid-cj/nightly", ownerRef)
	}
	if _, hasBlocking := ownerRef["blockOwnerDeletion"]; hasBlocking {
		t.Fatalf("reviewed CronJob trigger Job must omit blockOwnerDeletion: %+v", ownerRef)
	}

	// 3b. Matching Job receipt recovered on AlreadyExists race is treated as an unattributed replay (omits executedAs).
	raceJobName := k8score.DeriveCronJobTriggerJobName("ops", "nightly", "cj-race-1")
	raceProvenance := resourceactions.ActionProvenance(pkgactions.ActionCronJobTrigger, "uid-cj", prev.FromPreview.Digest)
	mu.Lock()
	raceJobOnCreate[raceJobName] = map[string]any{
		"apiVersion": "batch/v1", "kind": "Job",
		"metadata": map[string]any{
			"namespace":       "ops",
			"name":            raceJobName,
			"uid":             "uid-job-raced",
			"resourceVersion": "200",
			"generation":      int64(1),
			"annotations": map[string]any{
				resourceactions.ExecutionIDAnnotation:      "cj-race-1",
				resourceactions.ActionProvenanceAnnotation: raceProvenance,
			},
			"ownerReferences": []any{map[string]any{
				"apiVersion": "batch/v1", "kind": "CronJob", "name": "nightly", "uid": "uid-cj", "controller": true,
			}},
		},
	}
	mu.Unlock()
	bob := &auth.User{Username: "bob@example.com", Groups: []string{"ops"}}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}, ExecutionID: "cj-race-1", FromPreview: &prev.FromPreview,
	}, bob)
	if rec.Code != http.StatusOK {
		t.Fatalf("AlreadyExists matching race status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"executedAs"`) || strings.Contains(rec.Body.String(), "bob@example.com") {
		t.Fatalf("AlreadyExists matching receipt must omit executedAs: %s", rec.Body.String())
	}
	var raceResp pkgactions.ExecuteResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &raceResp)
	if raceResp.Outcome != pkgactions.OutcomeApplied || len(raceResp.Effects) != 1 || raceResp.Effects[0].Object.UID != "uid-job-raced" {
		t.Fatalf("AlreadyExists matching race resp = %+v", raceResp)
	}
	// Reset createCount expectation for subsequent step 4 check.
	createCountBeforeReplay := createCount

	// 4. Edit/delete the CronJob source AFTER create -> replay with SAME executionId + provenance STILL recovers applied without a second Create or false executedAs!
	mu.Lock()
	cronJobDeleted = true
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}, ExecutionID: "cj-exec-1", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK || createCount != createCountBeforeReplay {
		t.Fatalf("replay after source deletion status=%d createCount=%d/%d body=%s", rec.Code, createCount, createCountBeforeReplay, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"executedAs"`) {
		t.Fatalf("cronjob replay must omit executedAs: %s", rec.Body.String())
	}

	// 5. Same executionId with different digest -> 409 execution_conflict.
	badFP := prev.FromPreview
	badFP.Digest = "v1:sha256:2222222222222222222222222222222222222222222222222222222222222222"
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}, ExecutionID: "cj-exec-1", FromPreview: &badFP,
	}, nil)
	if rec.Code != http.StatusConflict || decodeD4Error(t, rec).Code != pkgactions.ErrCodeExecutionConflict {
		t.Fatalf("replay mismatch status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 6. Occupied Job name (unrelated Job with same derived name) -> 409 execution_conflict.
	occupiedName := k8score.DeriveCronJobTriggerJobName("ops", "nightly", "cj-occupied")
	mu.Lock()
	cronJobDeleted = false
	jobs[occupiedName] = map[string]any{
		"apiVersion": "batch/v1", "kind": "Job",
		"metadata": map[string]any{"namespace": "ops", "name": occupiedName, "uid": "uid-other"},
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}, ExecutionID: "cj-occupied", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusConflict || decodeD4Error(t, rec).Code != pkgactions.ErrCodeExecutionConflict {
		t.Fatalf("occupied name status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 7. Observe checks the deterministic Job independently of the source CronJob:
	// matching Job -> landed even when source CronJob is deleted or replaced; missing Job -> non-terminal unknown.
	mu.Lock()
	cronJobDeleted = true
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/observe", pkgactions.ObserveRequest{
		ExecutionID: "cj-exec-1", Target: pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}, FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("observe with deleted CronJob status=%d body=%s", rec.Code, rec.Body.String())
	}
	var obs pkgactions.ObserveResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &obs)
	if obs.Dispatch.State != pkgactions.ObserveStateLanded || !obs.Dispatch.Terminal {
		t.Fatalf("observe landed with deleted CronJob = %+v", obs)
	}

	// Replace CronJob with a different UID -> observe STILL finds matching Job evidence.
	mu.Lock()
	cronJobDeleted = false
	cronJob["metadata"].(map[string]any)["uid"] = "uid-cj-replaced"
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/observe", pkgactions.ObserveRequest{
		ExecutionID: "cj-exec-1", Target: pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}, FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("observe with replaced CronJob status=%d body=%s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &obs)
	if obs.Dispatch.State != pkgactions.ObserveStateLanded || !obs.Dispatch.Terminal {
		t.Fatalf("observe landed with replaced CronJob = %+v", obs)
	}

	// Deleted Job (even with replaced CronJob) -> non-terminal unknown (never infers write failed).
	mu.Lock()
	delete(jobs, wantJobName)
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/observe", pkgactions.ObserveRequest{
		ExecutionID: "cj-exec-1", Target: pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}, FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("observe after Job loss status=%d body=%s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &obs)
	if obs.Dispatch.State != pkgactions.ObserveStateUnknown || obs.Dispatch.Terminal {
		t.Fatalf("observe after loss = %+v, want unknown/false", obs)
	}

	// 8. Orphaned Job (matching annotations, controller ownerReference stripped by orphan GC)
	// does NOT weaken receipt proof: returns 409 execution_conflict describing incomplete provenance.
	orphanJobName := k8score.DeriveCronJobTriggerJobName("ops", "nightly", "cj-orphaned-1")
	orphanProv := resourceactions.ActionProvenance(pkgactions.ActionCronJobTrigger, "uid-cj", prev.FromPreview.Digest)
	mu.Lock()
	jobs[orphanJobName] = map[string]any{
		"apiVersion": "batch/v1", "kind": "Job",
		"metadata": map[string]any{
			"namespace": "ops", "name": orphanJobName, "uid": "uid-job-orphaned",
			"annotations": map[string]any{
				resourceactions.ExecutionIDAnnotation:      "cj-orphaned-1",
				resourceactions.ActionProvenanceAnnotation: orphanProv,
			},
		},
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/observe", pkgactions.ObserveRequest{
		ExecutionID: "cj-orphaned-1", Target: pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}, FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("orphaned observe status=%d body=%s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeExecutionConflict || e.Retry != pkgactions.RetryNone || !strings.Contains(e.Message, "without matching attempt provenance") {
		t.Fatalf("orphaned observe error = %+v, want execution_conflict provenance diagnostic", e)
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/execute", pkgactions.ExecuteRequest{
		ExecutionID: "cj-orphaned-1", Target: pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}, FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("orphaned execute status=%d body=%s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeExecutionConflict || !strings.Contains(e.Message, "without matching attempt provenance") {
		t.Fatalf("orphaned execute error = %+v, want execution_conflict provenance diagnostic", e)
	}

	// 9. Sibling replay interleaving: concurrent Job lands AND source CronJob is deleted between
	// initial checkReplay and Prepare -> bounded replay recheck recovers unattributed 200 applied.
	interleaveJobName := k8score.DeriveCronJobTriggerJobName("ops", "nightly", "cj-interleave-1")
	interleaveProv := resourceactions.ActionProvenance(pkgactions.ActionCronJobTrigger, "uid-cj", prev.FromPreview.Digest)
	mu.Lock()
	cronJobDeleted = false
	cronJob["metadata"].(map[string]any)["uid"] = "uid-cj"
	createCountBeforeInterleave := createCount
	onCronJobGet = func() {
		onCronJobGet = nil
		cronJobDeleted = true
		jobs[interleaveJobName] = map[string]any{
			"apiVersion": "batch/v1", "kind": "Job",
			"metadata": map[string]any{
				"namespace": "ops", "name": interleaveJobName, "uid": "uid-job-interleaved",
				"resourceVersion": "301", "generation": int64(1),
				"annotations": map[string]any{
					resourceactions.ExecutionIDAnnotation:      "cj-interleave-1",
					resourceactions.ActionProvenanceAnnotation: interleaveProv,
				},
				"ownerReferences": []any{map[string]any{
					"apiVersion": "batch/v1", "kind": "CronJob", "name": "nightly", "uid": "uid-cj", "controller": true,
				}},
			},
		}
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/execute", pkgactions.ExecuteRequest{
		ExecutionID: "cj-interleave-1", Target: pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}, FromPreview: &prev.FromPreview,
	}, bob)
	if rec.Code != http.StatusOK || createCount != createCountBeforeInterleave {
		t.Fatalf("interleaved CronJob replay status=%d createCount=%d/%d body=%s", rec.Code, createCount, createCountBeforeInterleave, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"executedAs"`) || strings.Contains(rec.Body.String(), "bob@example.com") {
		t.Fatalf("interleaved CronJob replay must omit executedAs: %s", rec.Body.String())
	}

	// 10. Synthetic plain-text POST 409 recovers matching durable Job as unattributed 200 applied,
	// but returns 503 dispatch_unknown (never definite execution_conflict) if GET finds a different holder.
	synthMatchName := k8score.DeriveCronJobTriggerJobName("ops", "nightly", "cj-synth-match")
	synthDiffName := k8score.DeriveCronJobTriggerJobName("ops", "nightly", "cj-synth-diff")
	mu.Lock()
	cronJobDeleted = false
	raceJobOnCreate[synthMatchName] = map[string]any{
		"apiVersion": "batch/v1", "kind": "Job",
		"metadata": map[string]any{
			"namespace": "ops", "name": synthMatchName, "uid": "uid-synth-match",
			"annotations": map[string]any{
				resourceactions.ExecutionIDAnnotation:      "cj-synth-match",
				resourceactions.ActionProvenanceAnnotation: interleaveProv,
			},
			"ownerReferences": []any{map[string]any{
				"apiVersion": "batch/v1", "kind": "CronJob", "name": "nightly", "uid": "uid-cj", "controller": true,
			}},
		},
	}
	synthetic409OnCreate = true
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/execute", pkgactions.ExecuteRequest{
		ExecutionID: "cj-synth-match", Target: pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}, FromPreview: &prev.FromPreview,
	}, bob)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"executedAs"`) {
		t.Fatalf("synthetic 409 matching receipt status=%d body=%s, want unattributed 200", rec.Code, rec.Body.String())
	}

	mu.Lock()
	raceJobOnCreate[synthDiffName] = map[string]any{
		"apiVersion": "batch/v1", "kind": "Job",
		"metadata": map[string]any{"namespace": "ops", "name": synthDiffName, "uid": "uid-other-holder"},
	}
	synthetic409OnCreate = true
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/execute", pkgactions.ExecuteRequest{
		ExecutionID: "cj-synth-diff", Target: pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}, FromPreview: &prev.FromPreview,
	}, bob)
	if e := decodeD4Error(t, rec); rec.Code != http.StatusServiceUnavailable || e.Code != pkgactions.ErrCodeDispatchUnknown ||
		e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchUnknown {
		t.Fatalf("synthetic 409 different holder status=%d err=%+v, want 503 dispatch_unknown/none/unknown", rec.Code, e)
	}

	// 11. Unstructured proxy 404 on Job replay lookup fails closed as retryable 503 (never proves absence or dispatches).
	mu.Lock()
	plainText404JobGet = true
	createsBefore404 := createCount
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/observe", pkgactions.ObserveRequest{
		ExecutionID: "cj-proxy-404", Target: pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}, FromPreview: &prev.FromPreview,
	}, nil)
	if e := decodeD4Error(t, rec); rec.Code != http.StatusServiceUnavailable || e.Code != pkgactions.ErrCodeTemporarilyUnavailable || e.Retry != pkgactions.RetryLater {
		t.Fatalf("proxy 404 cronjob observe status=%d err=%+v, want 503 retry:later", rec.Code, e)
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/execute", pkgactions.ExecuteRequest{
		ExecutionID: "cj-proxy-404", Target: pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}, FromPreview: &prev.FromPreview,
	}, bob)
	mu.Lock()
	plainText404JobGet = false
	mu.Unlock()
	if e := decodeD4Error(t, rec); rec.Code != http.StatusServiceUnavailable || e.Code != pkgactions.ErrCodeTemporarilyUnavailable ||
		e.Retry != pkgactions.RetryLater || e.Dispatch != pkgactions.DispatchNotDispatched || createCount != createsBefore404 {
		t.Fatalf("proxy 404 cronjob execute status=%d err=%+v creates=%d/%d", rec.Code, e, createCount, createsBefore404)
	}
}

func TestLegacyHTTPPatchOnlyParityForStatefulSetAndDaemonSetRestart(t *testing.T) {
	var mu sync.Mutex
	getCount := 0
	patchCount := 0

	s, _ := setupInProcessK8sStub(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodGet {
			getCount++
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403})
			return
		}
		if r.Method == http.MethodPatch {
			patchCount++
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet", "metadata": map[string]any{"name": "x", "namespace": "shop"}})
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	})

	user := &auth.User{Username: "patch-only-user", Groups: []string{"ops"}}
	for _, path := range []string{
		"/api/workloads/statefulsets/shop/db/restart",
		"/api/workloads/daemonsets/shop/agent/restart",
	} {
		rec := doD4Request(t, s.router, http.MethodPost, path, nil, user)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
	}
	if getCount != 0 || patchCount != 2 {
		t.Fatalf("legacy unconditional StatefulSet/DaemonSet restart: getCount=%d patchCount=%d, want 0/2", getCount, patchCount)
	}
}

func TestMountedD4RolloutGVRDiscoveryAndMissingCRD(t *testing.T) {
	// 1. Missing Rollout CRD in discovery -> 409 api_version_unavailable (retry: reapprove) on preview/execute,
	// and access reports unknown without hitting the cluster.
	t.Run("missing_crd", func(t *testing.T) {
		s, calls := setupInProcessK8sStubWithResources(t, []k8s.APIResource{
			{Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true, Verbs: []string{"get", "patch"}},
		}, func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("unexpected Kubernetes API call when Rollout CRD is missing: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		})

		for _, tc := range []struct {
			action string
			body   string
		}{
			{"argoproj.io/Rollout/scale", `{"target":{"namespace":"shop","name":"canary"},"parameters":{"replicas":3}}`},
			{"argoproj.io/Rollout/restart", `{"target":{"namespace":"shop","name":"canary"}}`},
		} {
			rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/"+tc.action+"/preview", tc.body, nil)
			if rec.Code != http.StatusConflict {
				t.Fatalf("%s preview missing CRD status=%d, want 409: %s", tc.action, rec.Code, rec.Body.String())
			}
			if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeAPIVersionUnavailable || e.Retry != pkgactions.RetryReapprove || e.Dispatch != pkgactions.DispatchNotDispatched {
				t.Fatalf("%s preview missing CRD error = %+v", tc.action, e)
			}

			rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/"+tc.action+"/access",
				`{"target":{"namespace":"shop","name":"canary"}}`, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s access missing CRD status=%d body=%s", tc.action, rec.Code, rec.Body.String())
			}
			var acc pkgactions.AccessResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &acc)
			if acc.Access != pkgactions.AccessUnknown {
				t.Fatalf("%s access missing CRD = %q, want unknown", tc.action, acc.Access)
			}
		}

		// Execute with a previously captured fromPreview also fails closed with 409 api_version_unavailable.
		fp := &pkgactions.FromPreview{
			Digest:        "v1:sha256:" + strings.Repeat("a", 64),
			ActionVersion: 1,
			APIVersion:    "argoproj.io/v1alpha1",
			Preconditions: []json.RawMessage{json.RawMessage(`{"object":{"apiVersion":"argoproj.io/v1alpha1","kind":"Rollout","namespace":"shop","name":"canary","uid":"uid-ro"},"strategy":"resource_version","uid":"uid-ro","resourceVersion":"10"}`)},
		}
		rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/execute", pkgactions.ExecuteRequest{
			Target: pkgactions.TargetRef{Namespace: "shop", Name: "canary"}, ExecutionID: "ro-missing-crd", FromPreview: fp,
		}, nil)
		if rec.Code != http.StatusConflict || decodeD4Error(t, rec).Code != pkgactions.ErrCodeAPIVersionUnavailable {
			t.Fatalf("execute missing CRD status=%d body=%s", rec.Code, rec.Body.String())
		}
		if len(*calls) != 0 {
			t.Fatalf("expected zero Kubernetes API calls when Rollout CRD is missing, got %+v", *calls)
		}
	})

	// 2. Non-default served Rollout version in discovery (argoproj.io/v1beta1) is discovered and used for both scale and restart.
	t.Run("discovered_non_default_version", func(t *testing.T) {
		rolloutObj := map[string]any{
			"apiVersion": "argoproj.io/v1beta1", "kind": "Rollout",
			"metadata": map[string]any{"namespace": "shop", "name": "canary", "uid": "uid-ro-b1", "resourceVersion": "10", "generation": int64(1)},
			"spec": map[string]any{
				"replicas": int64(2),
				"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "app", "image": "canary:v1"}}}},
			},
		}
		var mu sync.Mutex
		s, calls := setupInProcessK8sStubWithResources(t, []k8s.APIResource{
			{Group: "argoproj.io", Version: "v1beta1", Kind: "Rollout", Name: "rollouts", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch", "patch"}},
		}, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			if r.URL.Path != "/apis/argoproj.io/v1beta1/namespaces/shop/rollouts/canary" {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
				return
			}
			if r.Method == http.MethodGet {
				_ = json.NewEncoder(w).Encode(rolloutObj)
				return
			}
			if r.Method == http.MethodPatch {
				body, _ := io.ReadAll(r.Body)
				spec := rolloutObj["spec"].(map[string]any)
				var patch map[string]any
				_ = json.Unmarshal(body, &patch)
				if sp, ok := patch["spec"].(map[string]any); ok {
					if rep, ok := sp["replicas"].(float64); ok {
						spec["replicas"] = int64(rep)
					}
					if ra, ok := sp["restartAt"].(string); ok {
						spec["restartAt"] = ra
					}
				}
				meta := rolloutObj["metadata"].(map[string]any)
				meta["resourceVersion"] = meta["resourceVersion"].(string) + "1"
				_ = json.NewEncoder(w).Encode(rolloutObj)
				return
			}
			w.WriteHeader(http.StatusMethodNotAllowed)
		})

		// Scale uses discovered argoproj.io/v1beta1.
		rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/scale/preview",
			`{"target":{"namespace":"shop","name":"canary"},"parameters":{"replicas":4}}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("v1beta1 scale preview status=%d body=%s", rec.Code, rec.Body.String())
		}
		var scalePrev pkgactions.PreviewResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &scalePrev)
		if scalePrev.Target.APIVersion != "argoproj.io/v1beta1" || scalePrev.FromPreview.APIVersion != "argoproj.io/v1beta1" {
			t.Fatalf("v1beta1 scale apiVersion = target:%q fromPreview:%q", scalePrev.Target.APIVersion, scalePrev.FromPreview.APIVersion)
		}
		rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/scale/execute", pkgactions.ExecuteRequest{
			Target: pkgactions.TargetRef{Namespace: "shop", Name: "canary"}, Parameters: json.RawMessage(`{"replicas":4}`),
			ExecutionID: "ro-v1beta1-scale", FromPreview: &scalePrev.FromPreview,
		}, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("v1beta1 scale execute status=%d body=%s", rec.Code, rec.Body.String())
		}

		// Restart uses discovered argoproj.io/v1beta1.
		rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/preview",
			`{"target":{"namespace":"shop","name":"canary"}}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("v1beta1 restart preview status=%d body=%s", rec.Code, rec.Body.String())
		}
		var restartPrev pkgactions.PreviewResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &restartPrev)
		if restartPrev.Target.APIVersion != "argoproj.io/v1beta1" || restartPrev.FromPreview.APIVersion != "argoproj.io/v1beta1" {
			t.Fatalf("v1beta1 restart apiVersion = target:%q fromPreview:%q", restartPrev.Target.APIVersion, restartPrev.FromPreview.APIVersion)
		}
		rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/execute", pkgactions.ExecuteRequest{
			Target: pkgactions.TargetRef{Namespace: "shop", Name: "canary"}, ExecutionID: "ro-v1beta1-restart", FromPreview: &restartPrev.FromPreview,
		}, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("v1beta1 restart execute status=%d body=%s", rec.Code, rec.Body.String())
		}
		for _, c := range *calls {
			if c.Path != "/apis/argoproj.io/v1beta1/namespaces/shop/rollouts/canary" {
				t.Fatalf("unexpected non-v1beta1 Rollout API call: %+v", c)
			}
		}
	})
}

func TestMountedD4RestartDigestDriftAndFixedTimestampRetry(t *testing.T) {
	dep := map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"namespace": "shop", "name": "web", "uid": "uid-dep", "resourceVersion": "10", "generation": int64(1)},
		"spec": map[string]any{
			"replicas": int64(2),
			"strategy": map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxSurge": "25%", "maxUnavailable": "25%"}},
			"template": map[string]any{
				"metadata": map[string]any{"labels": map[string]any{"app": "web"}, "annotations": map[string]any{}},
				"spec": map[string]any{
					"containers": []any{map[string]any{
						"name":  "app",
						"image": "app:v1",
						"env":   []any{map[string]any{"name": "DB_PASSWORD", "value": "TOP_SECRET_RESTART_PW"}},
					}},
				},
			},
		},
	}

	var mu sync.Mutex
	var patchRVs []string
	var patchTimestamps []string
	conflictRemaining := 0
	getCount := 0
	var onGet func(getNum int)
	s, _ := setupInProcessK8sStub(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web":
			getCount++
			if onGet != nil {
				onGet(getCount)
			}
			_ = json.NewEncoder(w).Encode(dep)
		case r.Method == http.MethodPatch && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web":
			body, _ := io.ReadAll(r.Body)
			var patch map[string]any
			_ = json.Unmarshal(body, &patch)
			meta := patch["metadata"].(map[string]any)
			patchRVs = append(patchRVs, meta["resourceVersion"].(string))
			ann := patch["spec"].(map[string]any)["template"].(map[string]any)["metadata"].(map[string]any)["annotations"].(map[string]any)
			patchTimestamps = append(patchTimestamps, ann[k8score.RestartedAtAnnotation].(string))

			if conflictRemaining > 0 {
				conflictRemaining--
				depMeta := dep["metadata"].(map[string]any)
				depMeta["resourceVersion"] = depMeta["resourceVersion"].(string) + "-churn"
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Conflict", "code": 409,
				})
				return
			}
			tann := dep["spec"].(map[string]any)["template"].(map[string]any)["metadata"].(map[string]any)["annotations"].(map[string]any)
			for k, v := range ann {
				tann[k] = v
			}
			depMeta := dep["metadata"].(map[string]any)
			depMeta["resourceVersion"] = depMeta["resourceVersion"].(string) + "-applied"
			_ = json.NewEncoder(w).Encode(dep)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	// 1. Preview redacts sensitive env vars and podTemplateHash.
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/preview",
		`{"target":{"namespace":"shop","name":"web"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("restart preview = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "TOP_SECRET_RESTART_PW") || strings.Contains(rec.Body.String(), "podTemplateHash") {
		t.Fatalf("restart preview leaked sensitive input: %s", rec.Body.String())
	}
	var prev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prev)

	// 2. Material image change -> 409 preview_mismatch (reapprove), zero PATCHes.
	mu.Lock()
	dep["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["image"] = "app:v2"
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, ExecutionID: "restart-img-drift", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusConflict || decodeD4Error(t, rec).Code != pkgactions.ErrCodePreviewMismatch || len(patchRVs) != 0 {
		t.Fatalf("image drift: status=%d patchCount=%d body=%s", rec.Code, len(patchRVs), rec.Body.String())
	}
	mu.Lock()
	dep["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["image"] = "app:v1"
	mu.Unlock()

	// 3. Status-only RV churn between preview and execute + one mid-dispatch 409 conflict ->
	// single retry succeeds with fresh RV and IDENTICAL fixed execute timestamp across both attempts.
	mu.Lock()
	dep["metadata"].(map[string]any)["resourceVersion"] = "11"
	conflictRemaining = 1
	patchRVs = nil
	patchTimestamps = nil
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, ExecutionID: "restart-retry-ok", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("restart retry status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(patchRVs) != 2 || patchRVs[0] != "11" || patchRVs[1] != "11-churn" {
		t.Fatalf("patchRVs = %v, want [11 11-churn]", patchRVs)
	}
	if len(patchTimestamps) != 2 || patchTimestamps[0] != patchTimestamps[1] {
		t.Fatalf("execute timestamp drifted across retry: %v", patchTimestamps)
	}

	// 4. Same-ID restart landing between checkReplay and Prepare (initial and post-409 conflict re-prepare):
	// recovers unattributed 200 applied without another PATCH, and preserves 409 execution_conflict on mismatched provenance.
	resetCleanDep := func(rv string) {
		mu.Lock()
		defer mu.Unlock()
		dep["metadata"].(map[string]any)["resourceVersion"] = rv
		dep["spec"].(map[string]any)["template"].(map[string]any)["metadata"].(map[string]any)["annotations"] = map[string]any{}
		conflictRemaining = 0
		getCount = 0
		patchRVs = nil
		patchTimestamps = nil
		onGet = nil
	}
	stampRestart := func(rv, execID, provenance string) {
		dep["metadata"].(map[string]any)["resourceVersion"] = rv
		dep["spec"].(map[string]any)["template"].(map[string]any)["metadata"].(map[string]any)["annotations"] = map[string]any{
			k8score.RestartedAtAnnotation:              "2026-06-01T12:00:00Z",
			resourceactions.ExecutionIDAnnotation:      execID,
			resourceactions.ActionProvenanceAnnotation: provenance,
		}
	}
	wantProv := resourceactions.ActionProvenance(pkgactions.ActionDeploymentRestart, "uid-dep", prev.FromPreview.Digest)
	wrongProv := resourceactions.ActionProvenance(pkgactions.ActionDeploymentRestart, "uid-dep", "v1:sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff")
	bob := &auth.User{Username: "bob@example.com", Groups: []string{"ops"}}

	for _, tc := range []struct {
		name         string
		execID       string
		conflictOnce bool
		triggerOnGet int
		provenance   string
		wantStatus   int
		wantPatches  int
		wantGets     int
		wantErrCode  pkgactions.ErrorCode
	}{
		{"initial_prepare_matching_replay", "restart-race-initial-match", false, 2, wantProv, http.StatusOK, 0, 3, ""},
		{"initial_prepare_mismatched_provenance", "restart-race-initial-conflict", false, 2, wrongProv, http.StatusConflict, 0, 3, pkgactions.ErrCodeExecutionConflict},
		{"conflict_reprepare_matching_replay", "restart-race-retry-match", true, 4, wantProv, http.StatusOK, 1, 5, ""},
		{"conflict_reprepare_mismatched_provenance", "restart-race-retry-conflict", true, 4, wrongProv, http.StatusConflict, 1, 5, pkgactions.ErrCodeExecutionConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetCleanDep("10")
			mu.Lock()
			if tc.conflictOnce {
				conflictRemaining = 1
			}
			onGet = func(n int) {
				if n == tc.triggerOnGet {
					stampRestart("12-landed", tc.execID, tc.provenance)
				}
			}
			mu.Unlock()

			rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/execute", pkgactions.ExecuteRequest{
				Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, ExecutionID: tc.execID, FromPreview: &prev.FromPreview,
			}, bob)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status=%d, want %d: %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if len(patchRVs) != tc.wantPatches || getCount != tc.wantGets {
				t.Fatalf("patches=%d gets=%d, want %d/%d", len(patchRVs), getCount, tc.wantPatches, tc.wantGets)
			}
			if tc.wantErrCode != "" {
				e := decodeD4Error(t, rec)
				if e.Code != tc.wantErrCode || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
					t.Fatalf("error = %+v, want %q/none/not_dispatched", e, tc.wantErrCode)
				}
				return
			}
			if strings.Contains(rec.Body.String(), `"executedAs"`) || strings.Contains(rec.Body.String(), "bob@example.com") {
				t.Fatalf("recovered restart replay must omit executedAs: %s", rec.Body.String())
			}
			var resp pkgactions.ExecuteResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &resp)
			if resp.Outcome != pkgactions.OutcomeApplied || len(resp.Effects) != 1 || resp.Effects[0].ResourceVersion != "12-landed" {
				t.Fatalf("resp = %+v, want applied with RV 12-landed", resp)
			}
		})
	}
}

func TestMountedD4RolloutWorkloadRefScopedAccessPreviewExecuteAndDenial(t *testing.T) {
	inlineRO := map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
		"metadata": map[string]any{"namespace": "shop", "name": "inline-ro", "uid": "uid-inline-ro", "resourceVersion": "10"},
		"spec": map[string]any{
			"replicas": int64(2),
			"strategy": map[string]any{"canary": map[string]any{"steps": []any{map[string]any{"setWeight": int64(20)}}}},
			"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "app", "image": "app:v1"}}}},
		},
	}
	refRO := map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
		"metadata": map[string]any{"namespace": "shop", "name": "ref-ro", "uid": "uid-ref-ro", "resourceVersion": "40", "generation": int64(1)},
		"spec": map[string]any{
			"replicas":    int64(3),
			"strategy":    map[string]any{"canary": map[string]any{"steps": []any{map[string]any{"setWeight": int64(25)}}}},
			"workloadRef": map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "web-ref", "scaleDown": "onsuccess"},
		},
	}
	refDep := map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"namespace": "shop", "name": "web-ref", "uid": "uid-web-ref", "resourceVersion": "50"},
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{"containers": []any{map[string]any{
					"name": "app", "image": "app:v1",
					"env": []any{map[string]any{"name": "SECRET", "value": "REF_DEPLOY_SECRET"}},
				}}},
			},
		},
	}
	badRefRO := map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
		"metadata": map[string]any{"namespace": "shop", "name": "bad-ref-ro", "uid": "uid-bad-ro", "resourceVersion": "1"},
		"spec": map[string]any{
			"workloadRef": map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet", "name": "db"},
		},
	}

	var mu sync.Mutex
	var sarChecked []authv1.ResourceAttributes
	denyRolloutPatchSAR := false
	denyRefGetSAR := false
	forbidRefGet := false
	missingRef := false
	conflictOnce := false
	mutateRefOnConflict := false
	rolloutPatchCount := 0
	var lastRefImpersonateUser string

	s, _ := setupInProcessK8sStub(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
			var sar authv1.SelfSubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&sar)
			allowed := true
			if ra := sar.Spec.ResourceAttributes; ra != nil {
				sarChecked = append(sarChecked, *ra)
				if denyRolloutPatchSAR && ra.Resource == "rollouts" && ra.Verb == "patch" {
					allowed = false
				}
				if denyRefGetSAR && ra.Group == "apps" && ra.Resource == "deployments" && ra.Name == "web-ref" && ra.Verb == "get" {
					allowed = false
				}
			}
			sar.APIVersion = authv1.SchemeGroupVersion.String()
			sar.Kind = "SelfSubjectAccessReview"
			sar.Status.Allowed = allowed
			_ = json.NewEncoder(w).Encode(sar)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/argoproj.io/v1alpha1/namespaces/shop/rollouts/inline-ro":
			_ = json.NewEncoder(w).Encode(inlineRO)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/argoproj.io/v1alpha1/namespaces/shop/rollouts/ref-ro":
			_ = json.NewEncoder(w).Encode(refRO)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/argoproj.io/v1alpha1/namespaces/shop/rollouts/bad-ref-ro":
			_ = json.NewEncoder(w).Encode(badRefRO)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web-ref":
			lastRefImpersonateUser = r.Header.Get("Impersonate-User")
			if forbidRefGet {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403})
				return
			}
			if missingRef {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
				return
			}
			_ = json.NewEncoder(w).Encode(refDep)
		case r.Method == http.MethodPatch && r.URL.Path == "/apis/argoproj.io/v1alpha1/namespaces/shop/rollouts/ref-ro":
			rolloutPatchCount++
			if conflictOnce {
				conflictOnce = false
				refRO["metadata"].(map[string]any)["resourceVersion"] = "41"
				if mutateRefOnConflict {
					mutateRefOnConflict = false
					refDep["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["image"] = "app:v2"
				}
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Conflict", "code": 409})
				return
			}
			body, _ := io.ReadAll(r.Body)
			var patch map[string]any
			_ = json.Unmarshal(body, &patch)
			refRO["spec"].(map[string]any)["restartAt"] = patch["spec"].(map[string]any)["restartAt"]
			refRO["metadata"].(map[string]any)["resourceVersion"] = "42"
			_ = json.NewEncoder(w).Encode(refRO)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	s.cloudConnectCfg.CloudTunnelConfigured = true
	alice := &auth.User{Username: "alice@example.com", Groups: []string{"devs"}}

	// 1. /access for inline Rollout checks ONLY target Rollout permissions (no Deployment/ReplicaSet/PodTemplate SARs).
	sarChecked = nil
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/access",
		`{"target":{"namespace":"shop","name":"inline-ro"}}`, alice)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"access":"allowed"}` {
		t.Fatalf("inline Rollout access = %d %s", rec.Code, rec.Body.String())
	}
	if len(sarChecked) != 2 || sarChecked[0].Resource != "rollouts" || sarChecked[1].Resource != "rollouts" {
		t.Fatalf("inline Rollout SARs = %+v, want strictly target-only rollouts get+patch", sarChecked)
	}

	// 2. /access for workloadRef Rollout checks exact Rollout perms AND exact named ref Deployment get.
	sarChecked = nil
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/access",
		`{"target":{"namespace":"shop","name":"ref-ro"}}`, alice)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"access":"allowed"}` {
		t.Fatalf("ref Rollout access = %d %s", rec.Code, rec.Body.String())
	}
	if len(sarChecked) != 3 || sarChecked[2].Group != "apps" || sarChecked[2].Resource != "deployments" || sarChecked[2].Name != "web-ref" || sarChecked[2].Verb != "get" {
		t.Fatalf("ref Rollout SARs = %+v, want exact named deployments/web-ref get", sarChecked)
	}

	// 3. /access denies workloadRef Rollout when caller lacks get on referenced Deployment.
	denyRefGetSAR = true
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/access",
		`{"target":{"namespace":"shop","name":"ref-ro"}}`, alice)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"access":"denied"}` {
		t.Fatalf("ref Rollout denied access = %d %s", rec.Code, rec.Body.String())
	}
	denyRefGetSAR = false

	// 4. /access returns unknown for unsupported workloadRef kind.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/access",
		`{"target":{"namespace":"shop","name":"bad-ref-ro"}}`, alice)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"access":"unknown"}` {
		t.Fatalf("bad ref Rollout access = %d %s", rec.Code, rec.Body.String())
	}

	// 5. /access short-circuits to denied when Rollout patch is denied (no ref SAR).
	denyRolloutPatchSAR = true
	sarChecked = nil
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/access",
		`{"target":{"namespace":"shop","name":"ref-ro"}}`, alice)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"access":"denied"}` {
		t.Fatalf("rollout patch denied access = %d %s", rec.Code, rec.Body.String())
	}
	for _, ra := range sarChecked {
		if ra.Resource != "rollouts" {
			t.Fatalf("should not check ref SAR after Rollout SAR denied: %+v", sarChecked)
		}
	}
	denyRolloutPatchSAR = false

	// 6. Preview + execute with scoped workloadRef succeeds under caller-bound impersonation and retries once on status-only Rollout conflict.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/preview",
		`{"target":{"namespace":"shop","name":"ref-ro"}}`, alice)
	if rec.Code != http.StatusOK {
		t.Fatalf("ref Rollout preview = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "REF_DEPLOY_SECRET") {
		t.Fatalf("ref Rollout preview leaked referenced secret: %s", rec.Body.String())
	}
	if lastRefImpersonateUser != "alice@example.com" {
		t.Fatalf("referenced Deployment GET impersonated %q, want alice@example.com", lastRefImpersonateUser)
	}
	var prev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prev)

	// Referenced workload read denial at execute fails closed with 403 forbidden and zero PATCHes.
	forbidRefGet = true
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "ref-ro"}, ExecutionID: "ref-denied", FromPreview: &prev.FromPreview,
	}, alice)
	if rec.Code != http.StatusForbidden || decodeD4Error(t, rec).Code != pkgactions.ErrCodeForbidden || rolloutPatchCount != 0 {
		t.Fatalf("ref read denial: status=%d patchCount=%d body=%s", rec.Code, rolloutPatchCount, rec.Body.String())
	}
	forbidRefGet = false

	// Missing referenced workload fails closed with 404 target_not_found and zero PATCHes.
	missingRef = true
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "ref-ro"}, ExecutionID: "ref-missing", FromPreview: &prev.FromPreview,
	}, alice)
	if rec.Code != http.StatusNotFound || decodeD4Error(t, rec).Code != pkgactions.ErrCodeTargetNotFound || rolloutPatchCount != 0 {
		t.Fatalf("ref missing: status=%d patchCount=%d body=%s", rec.Code, rolloutPatchCount, rec.Body.String())
	}
	missingRef = false

	// Unsupported workloadRef fails closed with 422 action_not_applicable.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/preview",
		`{"target":{"namespace":"shop","name":"bad-ref-ro"}}`, alice)
	if rec.Code != http.StatusUnprocessableEntity || decodeD4Error(t, rec).Code != pkgactions.ErrCodeActionNotApplicable {
		t.Fatalf("unsupported ref preview: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Mid-dispatch Rollout conflict + status-only RV churn -> single retry succeeds!
	conflictOnce = true
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "ref-ro"}, ExecutionID: "ref-retry-ok", FromPreview: &prev.FromPreview,
	}, alice)
	if rec.Code != http.StatusOK || rolloutPatchCount != 2 {
		t.Fatalf("ref Rollout retry: status=%d patchCount=%d body=%s", rec.Code, rolloutPatchCount, rec.Body.String())
	}

	// Reset restartAt to past, re-preview, then mutate referenced Deployment template mid-conflict ->
	// re-prepare detects digest mismatch (409 preview_mismatch, no retry).
	refRO["spec"].(map[string]any)["restartAt"] = "2026-01-01T00:00:00Z"
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/preview",
		`{"target":{"namespace":"shop","name":"ref-ro"}}`, alice)
	var prev2 pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prev2)
	beforePatches := rolloutPatchCount
	conflictOnce = true
	mutateRefOnConflict = true
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/argoproj.io/Rollout/restart/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "ref-ro"}, ExecutionID: "ref-drift-on-retry", FromPreview: &prev2.FromPreview,
	}, alice)
	if rec.Code != http.StatusConflict || decodeD4Error(t, rec).Code != pkgactions.ErrCodePreviewMismatch || rolloutPatchCount != beforePatches+1 {
		t.Fatalf("ref drift on conflict: status=%d patchCount=%d (want %d) body=%s", rec.Code, rolloutPatchCount, beforePatches+1, rec.Body.String())
	}
}

func TestMountedD4CronJobTriggerDoesNotRetryOnConflict(t *testing.T) {
	cronJob := map[string]any{
		"apiVersion": "batch/v1", "kind": "CronJob",
		"metadata": map[string]any{"namespace": "ops", "name": "nightly", "uid": "uid-cj", "resourceVersion": "5"},
		"spec": map[string]any{
			"schedule": "0 0 * * *",
			"jobTemplate": map[string]any{
				"spec": map[string]any{
					"template": map[string]any{
						"spec": map[string]any{
							"restartPolicy": "Never",
							"containers":    []any{map[string]any{"name": "run", "image": "busybox:1.36"}},
						},
					},
				},
			},
		},
	}
	createCalls := 0
	s, _ := setupInProcessK8sStub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/apis/batch/v1/namespaces/ops/cronjobs/nightly":
			_ = json.NewEncoder(w).Encode(cronJob)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/apis/batch/v1/namespaces/ops/jobs/"):
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
		case r.Method == http.MethodPost && r.URL.Path == "/apis/batch/v1/namespaces/ops/jobs":
			createCalls++
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Conflict", "code": 409})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/preview",
		`{"target":{"namespace":"ops","name":"nightly"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
	}
	var prev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prev)

	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "ops", Name: "nightly"}, ExecutionID: "cj-conflict-no-retry", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("cronjob create 409 status=%d, want 422: %s", rec.Code, rec.Body.String())
	}
	if e := decodeD4Error(t, rec); e.Code != pkgactions.ErrCodeActionNotApplicable || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("cronjob create 409 error = %+v", e)
	}
	if createCalls != 1 {
		t.Fatalf("cronjob create retried: createCalls=%d, want 1", createCalls)
	}
}
