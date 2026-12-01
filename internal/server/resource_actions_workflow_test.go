package server

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	authv1 "k8s.io/api/authorization/v1"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func testD4WorkflowObject(apiVersion, ns, name, uid, rv, phase, shutdown string) map[string]any {
	spec := map[string]any{"workflowTemplateRef": map[string]any{"name": "migrate"}}
	if shutdown != "" {
		spec["shutdown"] = shutdown
	}
	return map[string]any{
		"apiVersion": apiVersion,
		"kind":       "Workflow",
		"metadata": map[string]any{
			"namespace":       ns,
			"name":            name,
			"uid":             uid,
			"resourceVersion": rv,
			"generation":      int64(1),
		},
		"spec":   spec,
		"status": map[string]any{"phase": phase},
	}
}

func TestMountedD4WorkflowStopLifecycleGuardsAndProgressRetry(t *testing.T) {
	const (
		apiVer   = "argoproj.io/v1beta1" // alternate served version proves discovery-driven GVR
		wfPath   = "/apis/" + apiVer + "/namespaces/jobs/workflows/migrate-1"
		basePath = "/api/resource-actions/argoproj.io/Workflow/stop"
	)

	var (
		mu             sync.Mutex
		live           = testD4WorkflowObject(apiVer, "jobs", "migrate-1", "wf-uid-1", "10", "Running", "")
		sarChecks      []authv1.ResourceAttributes
		conflictNext   bool
		onConflictEdit func(map[string]any)
	)

	s, calls := setupInProcessK8sStubWithResources(t, []k8s.APIResource{
		{Group: "argoproj.io", Version: "v1beta1", Kind: "Workflow", Name: "workflows", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch", "patch"}},
	}, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPost && r.URL.Path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews" {
			var review authv1.SelfSubjectAccessReview
			if err := json.NewDecoder(r.Body).Decode(&review); err != nil || review.Spec.ResourceAttributes == nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sarChecks = append(sarChecks, *review.Spec.ResourceAttributes)
			review.APIVersion = authv1.SchemeGroupVersion.String()
			review.Kind = "SelfSubjectAccessReview"
			review.Status.Allowed = true
			_ = json.NewEncoder(w).Encode(review)
			return
		}
		if r.URL.Path != wfPath {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
			return
		}
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(live)
		case http.MethodPatch:
			if conflictNext {
				conflictNext = false
				if onConflictEdit != nil {
					onConflictEdit(live)
					onConflictEdit = nil
				}
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"kind": "Status", "apiVersion": "v1", "status": "Failure",
					"reason": "Conflict", "message": "the object has been modified", "code": 409,
				})
				return
			}
			var patch map[string]any
			_ = json.NewDecoder(r.Body).Decode(&patch)
			if sp, ok := patch["spec"].(map[string]any); ok {
				spec := live["spec"].(map[string]any)
				for k, v := range sp {
					spec[k] = v
				}
			}
			meta := live["metadata"].(map[string]any)
			meta["resourceVersion"] = meta["resourceVersion"].(string) + "1"
			meta["generation"] = meta["generation"].(int64) + 1
			_ = json.NewEncoder(w).Encode(live)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})

	patchCalls := func() []recordedK8sCall {
		var out []recordedK8sCall
		for _, c := range *calls {
			if c.Method == http.MethodPatch && c.Path == wfPath {
				out = append(out, c)
			}
		}
		return out
	}

	// 1. Named /access checks served version, namespace, exact name, get + patch.
	accRec := doD4Request(t, s.router, http.MethodPost, basePath+"/access",
		`{"target":{"namespace":"jobs","name":"migrate-1"}}`, nil)
	if accRec.Code != http.StatusOK || strings.TrimSpace(accRec.Body.String()) != `{"access":"allowed"}` {
		t.Fatalf("access = (%d, %s), want 200 allowed", accRec.Code, accRec.Body.String())
	}
	if len(sarChecks) != 2 ||
		sarChecks[0].Group != "argoproj.io" || sarChecks[0].Version != "v1beta1" || sarChecks[0].Resource != "workflows" ||
		sarChecks[0].Namespace != "jobs" || sarChecks[0].Name != "migrate-1" || sarChecks[0].Verb != "get" ||
		sarChecks[1].Group != "argoproj.io" || sarChecks[1].Version != "v1beta1" || sarChecks[1].Resource != "workflows" ||
		sarChecks[1].Namespace != "jobs" || sarChecks[1].Name != "migrate-1" || sarChecks[1].Verb != "patch" {
		t.Fatalf("SAR checks = %+v", sarChecks)
	}

	// 2. Active "" -> "Stop": exact UID+RV merge patch, facts={}, no detail, 200 applied while phase stays Running.
	prevRec := doD4Request(t, s.router, http.MethodPost, basePath+"/preview",
		`{"target":{"namespace":"jobs","name":"migrate-1"}}`, nil)
	if prevRec.Code != http.StatusOK {
		t.Fatalf("preview = (%d, %s)", prevRec.Code, prevRec.Body.String())
	}
	if strings.Contains(prevRec.Body.String(), `"detail"`) {
		t.Fatalf("preview must omit detail: %s", prevRec.Body.String())
	}
	var prev pkgactions.PreviewResponse
	if err := json.Unmarshal(prevRec.Body.Bytes(), &prev); err != nil {
		t.Fatal(err)
	}
	if prev.Target.APIVersion != apiVer || prev.Target.UID != "wf-uid-1" || len(prev.Facts) != 0 {
		t.Fatalf("preview target/facts = (%+v, %+v)", prev.Target, prev.Facts)
	}
	if len(prev.Changes) != 1 || len(prev.Changes[0].Deltas) != 1 ||
		prev.Changes[0].Deltas[0].Path != "/spec/shutdown" ||
		prev.Changes[0].Deltas[0].Before != nil ||
		prev.Changes[0].Deltas[0].After != k8score.WorkflowShutdownStop {
		t.Fatalf("preview changes = %+v", prev.Changes)
	}
	if pre := decodeTestPrecondition(t, prev.FromPreview.Preconditions[0]); pre.Strategy != resourceactions.PreconditionResourceVersion || pre.UID != "wf-uid-1" || pre.ResourceVersion != "10" {
		t.Fatalf("precondition = %+v", pre)
	}

	execRec := doD4Request(t, s.router, http.MethodPost, basePath+"/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "jobs", Name: "migrate-1"},
		ExecutionID: "wf-stop-1",
		FromPreview: &prev.FromPreview,
	}, nil)
	if execRec.Code != http.StatusOK {
		t.Fatalf("execute = (%d, %s)", execRec.Code, execRec.Body.String())
	}
	var execResp pkgactions.ExecuteResponse
	if err := json.Unmarshal(execRec.Body.Bytes(), &execResp); err != nil {
		t.Fatal(err)
	}
	if execResp.Outcome != pkgactions.OutcomeApplied || execResp.ExecutedAs == nil || len(execResp.Effects) != 1 || execResp.Effects[0].Object.UID != "wf-uid-1" {
		t.Fatalf("execute response = %+v", execResp)
	}
	ps := patchCalls()
	if len(ps) != 1 || ps[0].ContentType != "application/merge-patch+json" {
		t.Fatalf("patches = %+v", ps)
	}
	var wirePatch map[string]any
	if err := json.Unmarshal([]byte(ps[0].Body), &wirePatch); err != nil {
		t.Fatal(err)
	}
	wantPatch := map[string]any{
		"metadata": map[string]any{"uid": "wf-uid-1", "resourceVersion": "10"},
		"spec":     map[string]any{"shutdown": k8score.WorkflowShutdownStop},
	}
	if !reflect.DeepEqual(wirePatch, wantPatch) {
		t.Fatalf("wire patch = %#v, want %#v", wirePatch, wantPatch)
	}

	// 3. No-op when active workflow already has spec.shutdown=="Stop" (0 PATCHes).
	noopPrevRec := doD4Request(t, s.router, http.MethodPost, basePath+"/preview",
		`{"target":{"namespace":"jobs","name":"migrate-1"}}`, nil)
	if noopPrevRec.Code != http.StatusOK {
		t.Fatalf("noop preview = (%d, %s)", noopPrevRec.Code, noopPrevRec.Body.String())
	}
	var noopPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(noopPrevRec.Body.Bytes(), &noopPrev)
	if len(noopPrev.Changes) != 0 {
		t.Fatalf("noop preview changes = %+v, want []", noopPrev.Changes)
	}
	beforeNoop := len(patchCalls())
	noopExecRec := doD4Request(t, s.router, http.MethodPost, basePath+"/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "jobs", Name: "migrate-1"},
		ExecutionID: "wf-stop-noop",
		FromPreview: &noopPrev.FromPreview,
	}, nil)
	var noopExec pkgactions.ExecuteResponse
	_ = json.Unmarshal(noopExecRec.Body.Bytes(), &noopExec)
	if noopExecRec.Code != http.StatusOK || noopExec.Outcome != pkgactions.OutcomeNoop || len(noopExec.Effects) != 0 || len(patchCalls()) != beforeNoop {
		t.Fatalf("noop execute = (%d, %+v) patches=%d/%d", noopExecRec.Code, noopExec, len(patchCalls()), beforeNoop)
	}

	// 4. Controller progress case: preview in Pending, advances to Running + progress/generation/RV
	//    with a 409 Conflict on attempt 1 -> single bounded retry patches with fresh UID+RV and succeeds.
	mu.Lock()
	live = testD4WorkflowObject(apiVer, "jobs", "migrate-1", "wf-uid-2", "20", "Pending", "")
	mu.Unlock()
	pendRec := doD4Request(t, s.router, http.MethodPost, basePath+"/preview",
		`{"target":{"namespace":"jobs","name":"migrate-1"}}`, nil)
	if pendRec.Code != http.StatusOK {
		t.Fatalf("pending preview = (%d, %s)", pendRec.Code, pendRec.Body.String())
	}
	var pendPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(pendRec.Body.Bytes(), &pendPrev)

	mu.Lock()
	live["metadata"].(map[string]any)["resourceVersion"] = "21"
	live["metadata"].(map[string]any)["generation"] = int64(2)
	live["status"] = map[string]any{
		"phase":     "Running",
		"startedAt": "2026-12-01T12:00:05Z",
		"progress":  "1/3",
		"nodes":     map[string]any{"step-1": map[string]any{"phase": "Running"}},
	}
	conflictNext = true
	onConflictEdit = func(obj map[string]any) {
		obj["metadata"].(map[string]any)["resourceVersion"] = "22"
		obj["metadata"].(map[string]any)["generation"] = int64(3)
		obj["status"].(map[string]any)["progress"] = "2/3"
	}
	beforeRetry := len(patchCalls())
	mu.Unlock()

	retryRec := doD4Request(t, s.router, http.MethodPost, basePath+"/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "jobs", Name: "migrate-1"},
		ExecutionID: "wf-stop-progress-retry",
		FromPreview: &pendPrev.FromPreview,
	}, nil)
	if retryRec.Code != http.StatusOK {
		t.Fatalf("progress retry execute = (%d, %s)", retryRec.Code, retryRec.Body.String())
	}
	ps = patchCalls()
	if len(ps) != beforeRetry+2 {
		t.Fatalf("progress retry patches = %d, want %d", len(ps)-beforeRetry, 2)
	}
	var retryPatch map[string]any
	_ = json.Unmarshal([]byte(ps[len(ps)-1].Body), &retryPatch)
	if meta := retryPatch["metadata"].(map[string]any); meta["uid"] != "wf-uid-2" || meta["resourceVersion"] != "22" {
		t.Fatalf("retry patch metadata = %+v, want uid=wf-uid-2 rv=22", meta)
	}

	// 5. Terminal transition and Terminate escalation during 409 retry refuse through Prepare with 0 second PATCH,
	//    and UID replacement refuses with 409 target_replaced before any PATCH.
	for _, tc := range []struct {
		name        string
		edit        func(map[string]any)
		conflict    bool
		wantStatus  int
		wantCode    pkgactions.ErrorCode
		wantPatches int
		wantMsg     string
	}{
		{
			name: "terminal_during_409_retry",
			edit: func(obj map[string]any) {
				obj["metadata"].(map[string]any)["resourceVersion"] = "31"
				obj["status"].(map[string]any)["phase"] = "Succeeded"
			},
			conflict:    true,
			wantStatus:  http.StatusUnprocessableEntity,
			wantCode:    pkgactions.ErrCodeActionNotApplicable,
			wantPatches: 1,
			wantMsg:     "finished",
		},
		{
			name: "terminate_escalation_during_409_retry",
			edit: func(obj map[string]any) {
				obj["metadata"].(map[string]any)["resourceVersion"] = "32"
				obj["spec"].(map[string]any)["shutdown"] = k8score.WorkflowShutdownTerminate
			},
			conflict:    true,
			wantStatus:  http.StatusUnprocessableEntity,
			wantCode:    pkgactions.ErrCodeActionNotApplicable,
			wantPatches: 1,
			wantMsg:     "exit handlers",
		},
		{
			name: "target_replaced_uid",
			edit: func(obj map[string]any) {
				obj["metadata"].(map[string]any)["uid"] = "wf-uid-replacement"
			},
			conflict:    false,
			wantStatus:  http.StatusConflict,
			wantCode:    pkgactions.ErrCodeTargetReplaced,
			wantPatches: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			live = testD4WorkflowObject(apiVer, "jobs", "migrate-1", "wf-uid-3", "30", "Running", "")
			mu.Unlock()
			pRec := doD4Request(t, s.router, http.MethodPost, basePath+"/preview",
				`{"target":{"namespace":"jobs","name":"migrate-1"}}`, nil)
			if pRec.Code != http.StatusOK {
				t.Fatalf("preview = (%d, %s)", pRec.Code, pRec.Body.String())
			}
			var p pkgactions.PreviewResponse
			_ = json.Unmarshal(pRec.Body.Bytes(), &p)

			mu.Lock()
			before := len(patchCalls())
			if tc.conflict {
				conflictNext = true
				onConflictEdit = tc.edit
			} else {
				tc.edit(live)
			}
			mu.Unlock()

			eRec := doD4Request(t, s.router, http.MethodPost, basePath+"/execute", pkgactions.ExecuteRequest{
				Target:      pkgactions.TargetRef{Namespace: "jobs", Name: "migrate-1"},
				ExecutionID: "wf-" + tc.name,
				FromPreview: &p.FromPreview,
			}, nil)
			e := decodeD4Error(t, eRec)
			if eRec.Code != tc.wantStatus || e.Code != tc.wantCode || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
				t.Fatalf("status=%d err=%+v, want %d/%s", eRec.Code, e, tc.wantStatus, tc.wantCode)
			}
			if tc.wantMsg != "" && !strings.Contains(e.Message, tc.wantMsg) {
				t.Fatalf("message %q missing %q", e.Message, tc.wantMsg)
			}
			if gotPatches := len(patchCalls()) - before; gotPatches != tc.wantPatches {
				t.Fatalf("patch count = %d, want %d", gotPatches, tc.wantPatches)
			}
		})
	}

	// 6. Observe is unsupported -> 422 action_not_applicable.
	obsRec := doD4Request(t, s.router, http.MethodPost, basePath+"/observe", pkgactions.ObserveRequest{
		ExecutionID: "wf-stop-1",
		Target:      pkgactions.TargetRef{Namespace: "jobs", Name: "migrate-1"},
		FromPreview: &prev.FromPreview,
	}, nil)
	if obsRec.Code != http.StatusUnprocessableEntity || decodeD4Error(t, obsRec).Code != pkgactions.ErrCodeActionNotApplicable {
		t.Fatalf("observe = (%d, %s)", obsRec.Code, obsRec.Body.String())
	}
}

func TestMountedD4WorkflowStopUnservedCRD(t *testing.T) {
	s, _ := setupInProcessK8sStubWithResources(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	const basePath = "/api/resource-actions/argoproj.io/Workflow/stop"

	accRec := doD4Request(t, s.router, http.MethodPost, basePath+"/access",
		`{"target":{"namespace":"jobs","name":"migrate-1"}}`, nil)
	if accRec.Code != http.StatusOK || strings.TrimSpace(accRec.Body.String()) != `{"access":"unknown"}` {
		t.Fatalf("unserved access = (%d, %s), want 200 unknown", accRec.Code, accRec.Body.String())
	}

	prevRec := doD4Request(t, s.router, http.MethodPost, basePath+"/preview",
		`{"target":{"namespace":"jobs","name":"migrate-1"}}`, nil)
	if prevRec.Code != http.StatusConflict || decodeD4Error(t, prevRec).Code != pkgactions.ErrCodeAPIVersionUnavailable {
		t.Fatalf("unserved preview = (%d, %s), want 409 api_version_unavailable", prevRec.Code, prevRec.Body.String())
	}
}
