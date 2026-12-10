package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	authv1 "k8s.io/api/authorization/v1"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

const (
	kueueTestWorkloadPath = "/apis/kueue.x-k8s.io/v1beta2/namespaces/kueue-demo/workloads/job-train"
	kueueTestActionBase   = "/api/resource-actions/kueue.x-k8s.io/Workload"
)

func kueueTestAPIResources() []k8s.APIResource {
	return []k8s.APIResource{{
		Group: "kueue.x-k8s.io", Version: "v1beta2", Kind: "Workload", Name: "workloads",
		Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch", "patch"},
	}}
}

func kueueTestWorkload(rv string, spec map[string]any) map[string]any {
	spec["queueName"] = "ready"
	return resourceActionFluxObject("kueue.x-k8s.io/v1beta2", "Workload", "kueue-demo", "job-train", "wl-uid-1", rv, spec)
}

func kueuePreview(t *testing.T, s *Server, verb string) pkgactions.PreviewResponse {
	t.Helper()
	rec := doD4Request(t, s.router, http.MethodPost, kueueTestActionBase+"/"+verb+"/preview",
		map[string]any{"target": map[string]string{"namespace": "kueue-demo", "name": "job-train"}}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s preview = %d: %s", verb, rec.Code, rec.Body.String())
	}
	var prev pkgactions.PreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil {
		t.Fatal(err)
	}
	return prev
}

func kueueExecute(t *testing.T, s *Server, verb, executionID string, prev pkgactions.PreviewResponse) pkgactions.ExecuteResponse {
	t.Helper()
	rec := doD4Request(t, s.router, http.MethodPost, kueueTestActionBase+"/"+verb+"/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "kueue-demo", Name: "job-train"},
		ExecutionID: executionID,
		FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s execute = %d: %s", verb, rec.Code, rec.Body.String())
	}
	var resp pkgactions.ExecuteResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	return resp
}

func TestMountedD4KueueWorkloadStopResume(t *testing.T) {
	stub := newMountedFluxStub(t, kueueTestAPIResources(), map[string]map[string]any{
		kueueTestWorkloadPath: kueueTestWorkload("10", map[string]any{}),
	})
	s, calls := stub.server, stub.calls

	stub.resetSAR()
	rec := doD4Request(t, s.router, http.MethodPost, kueueTestActionBase+"/stop/access",
		map[string]any{"target": map[string]string{"namespace": "kueue-demo", "name": "job-train"}}, nil)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"access":"allowed"}` {
		t.Fatalf("access = (%d, %s), want 200 allowed", rec.Code, rec.Body.String())
	}
	sar := stub.takeSAR()
	if len(sar) != 2 || sar[0].Verb != "get" || sar[1].Verb != "patch" {
		t.Fatalf("SAR checks = %+v, want named get + patch", sar)
	}
	for _, a := range sar {
		if a.Group != "kueue.x-k8s.io" || a.Version != "v1beta2" || a.Resource != "workloads" || a.Namespace != "kueue-demo" || a.Name != "job-train" {
			t.Fatalf("SAR attributes = %+v", a)
		}
	}

	// Kueue defaults an omitted spec.active to true, so Stop is a real change.
	stopPrev := kueuePreview(t, s, "stop")
	if stopPrev.Target.APIVersion != "kueue.x-k8s.io/v1beta2" || len(stopPrev.Facts) != 0 {
		t.Fatalf("stop preview target/facts = %+v / %+v", stopPrev.Target, stopPrev.Facts)
	}
	if len(stopPrev.Changes) != 1 || len(stopPrev.Changes[0].Deltas) != 1 ||
		stopPrev.Changes[0].Deltas[0].Path != "/spec/active" ||
		stopPrev.Changes[0].Deltas[0].Before != true || stopPrev.Changes[0].Deltas[0].After != false {
		t.Fatalf("stop changes = %+v", stopPrev.Changes)
	}
	if !strings.HasPrefix(stopPrev.Summary, "Stop Workload kueue-demo/job-train by setting spec.active=false") {
		t.Fatalf("stop summary = %q", stopPrev.Summary)
	}
	if pre := decodeTestPrecondition(t, stopPrev.FromPreview.Preconditions[0]); pre.Strategy != resourceactions.PreconditionResourceVersion || pre.UID != "wl-uid-1" || pre.ResourceVersion != "10" {
		t.Fatalf("stop precondition = %+v", pre)
	}

	stopExec := kueueExecute(t, s, "stop", "exec-kueue-stop", stopPrev)
	if stopExec.Outcome != pkgactions.OutcomeApplied || len(stopExec.Effects) != 1 {
		t.Fatalf("stop execute = %+v", stopExec)
	}
	last := (*calls)[len(*calls)-1]
	if last.Method != http.MethodPatch || last.Path != kueueTestWorkloadPath || last.ContentType != "application/merge-patch+json" ||
		last.Body != `{"metadata":{"resourceVersion":"10","uid":"wl-uid-1"},"spec":{"active":false}}` {
		t.Fatalf("stop patch = %+v", last)
	}

	noopPrev := kueuePreview(t, s, "stop")
	if len(noopPrev.Changes) != 0 || noopPrev.Summary != "Workload kueue-demo/job-train is already stopped (spec.active=false)" {
		t.Fatalf("stop noop preview = %+v", noopPrev)
	}
	before := len(*calls)
	if resp := kueueExecute(t, s, "stop", "exec-kueue-stop-noop", noopPrev); resp.Outcome != pkgactions.OutcomeNoop {
		t.Fatalf("stop noop execute = %+v", resp)
	}
	for _, c := range (*calls)[before:] {
		if c.Method == http.MethodPatch {
			t.Fatalf("noop dispatched PATCH: %+v", c)
		}
	}

	resPrev := kueuePreview(t, s, "resume")
	if len(resPrev.Changes) != 1 || resPrev.Changes[0].Deltas[0].Before != false || resPrev.Changes[0].Deltas[0].After != true {
		t.Fatalf("resume changes = %+v", resPrev.Changes)
	}
	if !strings.Contains(resPrev.Summary, "evict other Workloads") {
		t.Fatalf("resume summary does not warn about preemption: %q", resPrev.Summary)
	}
	if resp := kueueExecute(t, s, "resume", "exec-kueue-resume", resPrev); resp.Outcome != pkgactions.OutcomeApplied {
		t.Fatalf("resume execute = %+v", resp)
	}
	last = (*calls)[len(*calls)-1]
	if last.Method != http.MethodPatch || last.Body != `{"metadata":{"resourceVersion":"101","uid":"wl-uid-1"},"spec":{"active":true}}` {
		t.Fatalf("resume patch = %+v", last)
	}
	if resNoop := kueuePreview(t, s, "resume"); len(resNoop.Changes) != 0 || resNoop.Summary != "Workload kueue-demo/job-train is already active (spec.active=true)" {
		t.Fatalf("resume noop preview = %+v", resNoop)
	}
}

func TestMountedD4KueueWorkloadStopRefusesChangedWorkload(t *testing.T) {
	stub := newMountedFluxStub(t, kueueTestAPIResources(), map[string]map[string]any{
		kueueTestWorkloadPath: kueueTestWorkload("10", map[string]any{"active": true}),
	})
	s, calls := stub.server, stub.calls
	setLive := func(rv string, active bool) {
		stub.mu.Lock()
		stub.objects[kueueTestWorkloadPath] = kueueTestWorkload(rv, map[string]any{"active": active})
		stub.mu.Unlock()
	}
	countPatches := func() int {
		n := 0
		for _, c := range *calls {
			if c.Method == http.MethodPatch {
				n++
			}
		}
		return n
	}

	// Someone stopped it after the review: the reviewed change no longer holds.
	prev := kueuePreview(t, s, "stop")
	setLive("20", false)
	rec := doD4Request(t, s.router, http.MethodPost, kueueTestActionBase+"/stop/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "kueue-demo", Name: "job-train"}, ExecutionID: "exec-kueue-changed", FromPreview: &prev.FromPreview,
	}, nil)
	assertD4ErrorResponse(t, rec, http.StatusConflict, pkgactions.ErrCodePreviewMismatch, pkgactions.RetryReapprove, pkgactions.DispatchNotDispatched)
	if n := countPatches(); n != 0 {
		t.Fatalf("changed Workload dispatched %d PATCHes", n)
	}

	// A write racing the PATCH: Kubernetes rejects the stale resourceVersion, and the
	// re-read shows the Workload was already stopped, so Radar asks for a new review.
	setLive("30", true)
	prev = kueuePreview(t, s, "stop")
	stub.onPatch = func(path string, _ map[string]any) (int, map[string]any) {
		stub.objects[path] = kueueTestWorkload("31", map[string]any{"active": false})
		return http.StatusConflict, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Conflict", "code": 409}
	}
	rec = doD4Request(t, s.router, http.MethodPost, kueueTestActionBase+"/stop/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "kueue-demo", Name: "job-train"}, ExecutionID: "exec-kueue-race", FromPreview: &prev.FromPreview,
	}, nil)
	assertD4ErrorResponse(t, rec, http.StatusConflict, pkgactions.ErrCodePreviewMismatch, pkgactions.RetryReapprove, pkgactions.DispatchNotDispatched)
	if n := countPatches(); n != 1 {
		t.Fatalf("race PATCH count = %d, want exactly the one rejected attempt", n)
	}
}

func TestMountedD4KueueWorkloadRefusesFinishedWorkload(t *testing.T) {
	stub := newMountedFluxStub(t, kueueTestAPIResources(), map[string]map[string]any{
		kueueTestWorkloadPath: kueueTestWorkload("10", map[string]any{"active": true}),
	})
	s, calls := stub.server, stub.calls

	// The Workload finishes after the review; Execute must not patch it.
	prev := kueuePreview(t, s, "stop")
	finished := kueueTestWorkload("20", map[string]any{"active": true})
	finished["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Finished", "status": "True"}}}
	stub.mu.Lock()
	stub.objects[kueueTestWorkloadPath] = finished
	stub.mu.Unlock()

	rec := doD4Request(t, s.router, http.MethodPost, kueueTestActionBase+"/stop/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "kueue-demo", Name: "job-train"}, ExecutionID: "exec-kueue-finished", FromPreview: &prev.FromPreview,
	}, nil)
	assertD4ErrorResponse(t, rec, http.StatusUnprocessableEntity, pkgactions.ErrCodeActionNotApplicable, pkgactions.RetryNone, pkgactions.DispatchNotDispatched)
	for _, verb := range []string{"stop", "resume"} {
		rec = doD4Request(t, s.router, http.MethodPost, kueueTestActionBase+"/"+verb+"/preview",
			map[string]any{"target": map[string]string{"namespace": "kueue-demo", "name": "job-train"}}, nil)
		assertD4ErrorResponse(t, rec, http.StatusUnprocessableEntity, pkgactions.ErrCodeActionNotApplicable, pkgactions.RetryNone, pkgactions.DispatchNotDispatched)
	}
	for _, c := range *calls {
		if c.Method == http.MethodPatch {
			t.Fatalf("finished Workload dispatched PATCH: %+v", c)
		}
	}
}

func TestMountedD4KueueWorkloadStopAccessDenied(t *testing.T) {
	s, calls := setupInProcessK8sStubWithResources(t, kueueTestAPIResources(), func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews" {
			var review authv1.SelfSubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&review)
			review.APIVersion = authv1.SchemeGroupVersion.String()
			review.Kind = "SelfSubjectAccessReview"
			review.Status.Allowed = review.Spec.ResourceAttributes != nil && review.Spec.ResourceAttributes.Verb == "get"
			_ = json.NewEncoder(w).Encode(review)
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403})
	})

	rec := doD4Request(t, s.router, http.MethodPost, kueueTestActionBase+"/stop/access",
		map[string]any{"target": map[string]string{"namespace": "kueue-demo", "name": "job-train"}}, nil)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"access":"denied"}` {
		t.Fatalf("access = (%d, %s), want 200 denied", rec.Code, rec.Body.String())
	}

	rec = doD4Request(t, s.router, http.MethodPost, kueueTestActionBase+"/stop/preview",
		map[string]any{"target": map[string]string{"namespace": "kueue-demo", "name": "job-train"}}, nil)
	assertD4ErrorResponse(t, rec, http.StatusForbidden, pkgactions.ErrCodeForbidden, pkgactions.RetryNone, pkgactions.DispatchNotDispatched)
	for _, c := range *calls {
		if c.Method == http.MethodPatch {
			t.Fatalf("denied caller dispatched PATCH: %+v", c)
		}
	}
}
