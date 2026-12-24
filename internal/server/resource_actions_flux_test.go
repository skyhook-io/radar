package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	authv1 "k8s.io/api/authorization/v1"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	"github.com/skyhook-io/radar/pkg/gitops"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

type mountedFluxStub struct {
	mu        sync.Mutex
	objects   map[string]map[string]any
	sarChecks []authv1.ResourceAttributes
	onPatch   func(path string, patch map[string]any) (int, map[string]any)
	server    *Server
	calls     *[]recordedK8sCall
}

func newMountedFluxStub(t *testing.T, resources []k8s.APIResource, objects map[string]map[string]any) *mountedFluxStub {
	t.Helper()
	st := &mountedFluxStub{objects: objects}
	st.server, st.calls = setupInProcessK8sStubWithResources(t, resources, func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		if r.Method == http.MethodPost && r.URL.Path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews" {
			var review authv1.SelfSubjectAccessReview
			if err := json.NewDecoder(r.Body).Decode(&review); err != nil || review.Spec.ResourceAttributes == nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			st.sarChecks = append(st.sarChecks, *review.Spec.ResourceAttributes)
			review.APIVersion = authv1.SchemeGroupVersion.String()
			review.Kind = "SelfSubjectAccessReview"
			review.Status.Allowed = true
			_ = json.NewEncoder(w).Encode(review)
			return
		}
		obj, ok := st.objects[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
			return
		}
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(obj)
		case http.MethodPatch:
			var patch map[string]any
			_ = json.NewDecoder(r.Body).Decode(&patch)
			if st.onPatch != nil {
				if status, resp := st.onPatch(r.URL.Path, patch); status != 0 {
					w.WriteHeader(status)
					_ = json.NewEncoder(w).Encode(resp)
					return
				}
			}
			meta := obj["metadata"].(map[string]any)
			if sp, ok := patch["spec"].(map[string]any); ok {
				spec := obj["spec"].(map[string]any)
				for k, v := range sp {
					spec[k] = v
				}
				meta["generation"] = meta["generation"].(int64) + 1
			}
			if pMeta, ok := patch["metadata"].(map[string]any); ok {
				if pAnn, ok := pMeta["annotations"].(map[string]any); ok {
					ann, _ := meta["annotations"].(map[string]any)
					if ann == nil {
						ann = map[string]any{}
						meta["annotations"] = ann
					}
					for k, v := range pAnn {
						if v == nil {
							delete(ann, k)
						} else {
							ann[k] = v
						}
					}
				}
			}
			meta["resourceVersion"] = meta["resourceVersion"].(string) + "1"
			_ = json.NewEncoder(w).Encode(obj)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
	return st
}

func (st *mountedFluxStub) resetSAR() {
	st.mu.Lock()
	st.sarChecks = nil
	st.mu.Unlock()
}

func (st *mountedFluxStub) takeSAR() []authv1.ResourceAttributes {
	st.mu.Lock()
	defer st.mu.Unlock()
	return append([]authv1.ResourceAttributes(nil), st.sarChecks...)
}

func (st *mountedFluxStub) countCallsContaining(substr string) int {
	n := 0
	for _, c := range *st.calls {
		if strings.Contains(c.Path, substr) {
			n++
		}
	}
	return n
}

func assertD4ErrorResponse(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantCode pkgactions.ErrorCode, wantRetry pkgactions.RetryPolicy, wantDispatch pkgactions.DispatchState) pkgactions.ErrorResponse {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d: %s", rec.Code, wantStatus, rec.Body.String())
	}
	e := decodeD4Error(t, rec)
	if e.Code != wantCode || e.Retry != wantRetry || e.Dispatch != wantDispatch {
		t.Fatalf("error = %+v, want (%s, %s, %s)", e, wantCode, wantRetry, wantDispatch)
	}
	return e
}

func assertFluxNamedSAR(t *testing.T, got []authv1.ResourceAttributes, fk gitops.FluxKindEntry, ns, name string) {
	t.Helper()
	if len(got) != 2 ||
		got[0].Group != fk.GVR.Group || got[0].Version != fk.GVR.Version || got[0].Resource != fk.GVR.Resource ||
		got[0].Namespace != ns || got[0].Name != name || got[0].Verb != "get" ||
		got[1].Group != fk.GVR.Group || got[1].Version != fk.GVR.Version || got[1].Resource != fk.GVR.Resource ||
		got[1].Namespace != ns || got[1].Name != name || got[1].Verb != "patch" {
		t.Fatalf("unexpected SAR checks = %+v", got)
	}
}

func fluxTestAPIResources(versions map[string]string) []k8s.APIResource {
	verbs := []string{"get", "list", "watch", "patch"}
	out := make([]k8s.APIResource, 0, len(gitops.FluxKinds()))
	for _, fk := range gitops.FluxKinds() {
		ver := fk.GVR.Version
		if override, ok := versions[fk.Kind]; ok {
			if override == "" {
				continue // explicitly omit this kind from discovery
			}
			ver = override
		}
		out = append(out, k8s.APIResource{
			Group:      fk.GVR.Group,
			Version:    ver,
			Kind:       fk.Kind,
			Name:       fk.GVR.Resource,
			Namespaced: true,
			IsCRD:      true,
			Verbs:      verbs,
		})
	}
	return out
}

func resourceActionFluxObject(apiVersion, kind, ns, name, uid, rv string, spec map[string]any) map[string]any {
	if spec == nil {
		spec = map[string]any{}
	}
	return map[string]any{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata": map[string]any{
			"namespace":       ns,
			"name":            name,
			"uid":             uid,
			"resourceVersion": rv,
			"generation":      int64(1),
		},
		"spec": spec,
	}
}

func TestMountedD4FluxAll8KindsSuspendResumeAccessObserveAndFacts(t *testing.T) {
	objects := map[string]map[string]any{}
	for _, fk := range gitops.FluxKinds() {
		apiVersion := fk.GVR.GroupVersion().String()
		name := strings.ToLower(fk.Kind) + "-demo"
		path := "/apis/" + apiVersion + "/namespaces/flux-system/" + fk.GVR.Resource + "/" + name
		spec := map[string]any{}
		if fk.Kind == "HelmRepository" {
			spec["type"] = "default"
		}
		objects[path] = resourceActionFluxObject(apiVersion, fk.Kind, "flux-system", name, "uid-"+name, "10", spec)
	}

	stub := newMountedFluxStub(t, fluxTestAPIResources(nil), objects)
	s, calls := stub.server, stub.calls

	for _, fk := range gitops.FluxKinds() {
		name := strings.ToLower(fk.Kind) + "-demo"
		apiVersion := fk.GVR.GroupVersion().String()
		wantPatchPath := "/apis/" + apiVersion + "/namespaces/flux-system/" + fk.GVR.Resource + "/" + name
		basePath := "/api/resource-actions/" + fk.GVR.Group + "/" + fk.Kind

		t.Run(fk.Kind, func(t *testing.T) {
			representative := fk.Kind == "Kustomization"
			if representative {
				// 1. Named /access checks get + patch on served version, namespace, and exact name.
				stub.resetSAR()
				accRec := doD4Request(t, s.router, http.MethodPost, basePath+"/suspend/access",
					map[string]any{"target": map[string]string{"namespace": "flux-system", "name": name}}, nil)
				if accRec.Code != http.StatusOK || strings.TrimSpace(accRec.Body.String()) != `{"access":"allowed"}` {
					t.Fatalf("access = (%d, %s), want 200 allowed", accRec.Code, accRec.Body.String())
				}
				assertFluxNamedSAR(t, stub.takeSAR(), fk, "flux-system", name)
			}

			// 2. Preview + execute suspend (omitted spec.suspend normalizes to false -> true).
			rec := doD4Request(t, s.router, http.MethodPost, basePath+"/suspend/preview",
				map[string]any{"target": map[string]string{"namespace": "flux-system", "name": name}}, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("suspend preview = %d: %s", rec.Code, rec.Body.String())
			}
			var suspPrev pkgactions.PreviewResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &suspPrev); err != nil {
				t.Fatal(err)
			}
			if suspPrev.Target.APIVersion != apiVersion || suspPrev.FromPreview.APIVersion != apiVersion {
				t.Fatalf("apiVersion = (%q, %q), want %q", suspPrev.Target.APIVersion, suspPrev.FromPreview.APIVersion, apiVersion)
			}
			if len(suspPrev.Facts) != 0 {
				t.Fatalf("Flux suspend preview facts = %+v, want empty {}", suspPrev.Facts)
			}
			if len(suspPrev.Changes) != 1 || len(suspPrev.Changes[0].Deltas) != 1 ||
				suspPrev.Changes[0].Deltas[0].Path != "/spec/suspend" ||
				suspPrev.Changes[0].Deltas[0].Before != false || suspPrev.Changes[0].Deltas[0].After != true {
				t.Fatalf("suspend changes = %+v", suspPrev.Changes)
			}
			if fk.Kind == "Alert" {
				if suspPrev.Summary != "Pause notification delivery for Alert flux-system/"+name {
					t.Fatalf("Alert suspend summary = %q", suspPrev.Summary)
				}
			} else if suspPrev.Summary != "Suspend "+fk.Kind+" flux-system/"+name {
				t.Fatalf("%s suspend summary = %q", fk.Kind, suspPrev.Summary)
			}
			if pre := decodeTestPrecondition(t, suspPrev.FromPreview.Preconditions[0]); pre.Strategy != resourceactions.PreconditionResourceVersion || pre.UID != "uid-"+name || pre.ResourceVersion != "10" {
				t.Fatalf("suspend precondition = %+v", pre)
			}

			rec = doD4Request(t, s.router, http.MethodPost, basePath+"/suspend/execute", pkgactions.ExecuteRequest{
				Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: name},
				ExecutionID: "exec-susp-" + name,
				FromPreview: &suspPrev.FromPreview,
			}, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("suspend execute = %d: %s", rec.Code, rec.Body.String())
			}
			var suspExec pkgactions.ExecuteResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &suspExec)
			if suspExec.Outcome != pkgactions.OutcomeApplied || len(suspExec.Effects) != 1 || suspExec.Effects[0].Object.APIVersion != apiVersion {
				t.Fatalf("suspend execute resp = %+v", suspExec)
			}
			lastCall := (*calls)[len(*calls)-1]
			if lastCall.Method != http.MethodPatch || lastCall.Path != wantPatchPath || lastCall.ContentType != "application/merge-patch+json" ||
				!strings.Contains(lastCall.Body, `"uid":"uid-`+name+`"`) || !strings.Contains(lastCall.Body, `"resourceVersion":"10"`) ||
				!strings.Contains(lastCall.Body, `"suspend":true`) {
				t.Fatalf("suspend patch call = %+v", lastCall)
			}

			if representative || fk.Kind == "Alert" {
				// 3. Re-preview suspend -> no-op (zero PATCHes on execute).
				rec = doD4Request(t, s.router, http.MethodPost, basePath+"/suspend/preview",
					map[string]any{"target": map[string]string{"namespace": "flux-system", "name": name}}, nil)
				if rec.Code != http.StatusOK {
					t.Fatalf("suspend noop preview = %d: %s", rec.Code, rec.Body.String())
				}
				var noopPrev pkgactions.PreviewResponse
				_ = json.Unmarshal(rec.Body.Bytes(), &noopPrev)
				if fk.Kind == "Alert" && noopPrev.Summary != "Notification delivery for Alert flux-system/"+name+" is already paused" {
					t.Fatalf("Alert suspend noop summary = %q", noopPrev.Summary)
				}
				if noopPrev.Changes == nil || len(noopPrev.Changes) != 0 {
					t.Fatalf("suspend noop changes = %#v, want empty array", noopPrev.Changes)
				}
				if representative {
					beforeCalls := len(*calls)
					rec = doD4Request(t, s.router, http.MethodPost, basePath+"/suspend/execute", pkgactions.ExecuteRequest{
						Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: name},
						ExecutionID: "exec-susp-noop-" + name,
						FromPreview: &noopPrev.FromPreview,
					}, nil)
					if rec.Code != http.StatusOK {
						t.Fatalf("suspend noop execute = %d: %s", rec.Code, rec.Body.String())
					}
					var noopExec pkgactions.ExecuteResponse
					_ = json.Unmarshal(rec.Body.Bytes(), &noopExec)
					if noopExec.Outcome != pkgactions.OutcomeNoop || noopExec.Effects == nil || len(noopExec.Effects) != 0 {
						t.Fatalf("suspend noop resp = %+v", noopExec)
					}
					for _, c := range (*calls)[beforeCalls:] {
						if c.Method == http.MethodPatch {
							t.Fatalf("noop unexpectedly dispatched PATCH: %+v", c)
						}
					}
				}
			}

			// 4. Preview + execute resume (true -> false).
			rec = doD4Request(t, s.router, http.MethodPost, basePath+"/resume/preview",
				map[string]any{"target": map[string]string{"namespace": "flux-system", "name": name}}, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("resume preview = %d: %s", rec.Code, rec.Body.String())
			}
			var resPrev pkgactions.PreviewResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &resPrev)
			if fk.Kind == "Alert" {
				if resPrev.Summary != "Resume notification delivery for Alert flux-system/"+name {
					t.Fatalf("Alert resume summary = %q", resPrev.Summary)
				}
			} else if resPrev.Summary != "Resume "+fk.Kind+" flux-system/"+name {
				t.Fatalf("%s resume summary = %q", fk.Kind, resPrev.Summary)
			}
			rec = doD4Request(t, s.router, http.MethodPost, basePath+"/resume/execute", pkgactions.ExecuteRequest{
				Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: name},
				ExecutionID: "exec-res-" + name,
				FromPreview: &resPrev.FromPreview,
			}, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("resume execute = %d: %s", rec.Code, rec.Body.String())
			}
			lastCall = (*calls)[len(*calls)-1]
			if lastCall.Method != http.MethodPatch || lastCall.Path != wantPatchPath || !strings.Contains(lastCall.Body, `"suspend":false`) {
				t.Fatalf("resume patch call = %+v", lastCall)
			}
			if fk.Kind == "Alert" {
				rec = doD4Request(t, s.router, http.MethodPost, basePath+"/resume/preview",
					map[string]any{"target": map[string]string{"namespace": "flux-system", "name": name}}, nil)
				var resNoopPrev pkgactions.PreviewResponse
				_ = json.Unmarshal(rec.Body.Bytes(), &resNoopPrev)
				if resNoopPrev.Summary != "Notification delivery for Alert flux-system/"+name+" is already active" {
					t.Fatalf("Alert resume noop summary = %q", resNoopPrev.Summary)
				}
			}

			if representative {
				// 5. Observe is unsupported (observe: false -> 422 action_not_applicable).
				obsRec := doD4Request(t, s.router, http.MethodPost, basePath+"/suspend/observe", pkgactions.ObserveRequest{
					ExecutionID: "exec-obs-" + name,
					Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: name},
					FromPreview: &suspPrev.FromPreview,
				}, nil)
				assertD4ErrorResponse(t, obsRec, http.StatusUnprocessableEntity, pkgactions.ErrCodeActionNotApplicable, pkgactions.RetryNone, pkgactions.DispatchNotDispatched)
			}
		})
	}
}

func TestMountedD4FluxAlternateServedVersionAndUnavailableKind(t *testing.T) {
	// Serve older Flux API versions for OCIRepository (v1beta2), HelmRelease (v2beta2),
	// Alert (v1beta2), and omit Bucket from discovery to test unavailable kind.
	resources := fluxTestAPIResources(map[string]string{
		"OCIRepository": "v1beta2",
		"HelmRelease":   "v2beta2",
		"Alert":         "v1beta2",
		"Bucket":        "",
	})

	objects := map[string]map[string]any{
		"/apis/source.toolkit.fluxcd.io/v1beta2/namespaces/flux-system/ocirepositories/app-oci": resourceActionFluxObject(
			"source.toolkit.fluxcd.io/v1beta2", "OCIRepository", "flux-system", "app-oci", "uid-oci-1", "7", map[string]any{"suspend": false},
		),
		"/apis/helm.toolkit.fluxcd.io/v2beta2/namespaces/flux-system/helmreleases/podinfo": resourceActionFluxObject(
			"helm.toolkit.fluxcd.io/v2beta2", "HelmRelease", "flux-system", "podinfo", "uid-hr-1", "8", map[string]any{"suspend": true},
		),
		"/apis/notification.toolkit.fluxcd.io/v1beta2/namespaces/flux-system/alerts/pager": resourceActionFluxObject(
			"notification.toolkit.fluxcd.io/v1beta2", "Alert", "flux-system", "pager", "uid-alert-1", "9", map[string]any{},
		),
	}

	stub := newMountedFluxStub(t, resources, objects)
	s, calls := stub.server, stub.calls

	// 1. Alternate served versions flow through /access, /preview, and /execute.
	for _, tc := range []struct {
		actionPath     string
		name           string
		wantAPIVersion string
		wantVer        string
		wantPatchPath  string
	}{
		{
			actionPath:     "/api/resource-actions/source.toolkit.fluxcd.io/OCIRepository/suspend",
			name:           "app-oci",
			wantAPIVersion: "source.toolkit.fluxcd.io/v1beta2",
			wantVer:        "v1beta2",
			wantPatchPath:  "/apis/source.toolkit.fluxcd.io/v1beta2/namespaces/flux-system/ocirepositories/app-oci",
		},
		{
			actionPath:     "/api/resource-actions/helm.toolkit.fluxcd.io/HelmRelease/resume",
			name:           "podinfo",
			wantAPIVersion: "helm.toolkit.fluxcd.io/v2beta2",
			wantVer:        "v2beta2",
			wantPatchPath:  "/apis/helm.toolkit.fluxcd.io/v2beta2/namespaces/flux-system/helmreleases/podinfo",
		},
		{
			actionPath:     "/api/resource-actions/notification.toolkit.fluxcd.io/Alert/suspend",
			name:           "pager",
			wantAPIVersion: "notification.toolkit.fluxcd.io/v1beta2",
			wantVer:        "v1beta2",
			wantPatchPath:  "/apis/notification.toolkit.fluxcd.io/v1beta2/namespaces/flux-system/alerts/pager",
		},
	} {
		stub.resetSAR()
		accRec := doD4Request(t, s.router, http.MethodPost, tc.actionPath+"/access",
			map[string]any{"target": map[string]string{"namespace": "flux-system", "name": tc.name}}, nil)
		if accRec.Code != http.StatusOK || strings.TrimSpace(accRec.Body.String()) != `{"access":"allowed"}` {
			t.Fatalf("%s access = (%d, %s)", tc.actionPath, accRec.Code, accRec.Body.String())
		}
		if checks := stub.takeSAR(); len(checks) == 0 || checks[len(checks)-1].Version != tc.wantVer {
			t.Fatalf("%s SAR checks = %+v, want version %q", tc.actionPath, checks, tc.wantVer)
		}

		prevRec := doD4Request(t, s.router, http.MethodPost, tc.actionPath+"/preview",
			map[string]any{"target": map[string]string{"namespace": "flux-system", "name": tc.name}}, nil)
		if prevRec.Code != http.StatusOK {
			t.Fatalf("%s preview = %d: %s", tc.actionPath, prevRec.Code, prevRec.Body.String())
		}
		var prev pkgactions.PreviewResponse
		_ = json.Unmarshal(prevRec.Body.Bytes(), &prev)
		if prev.Target.APIVersion != tc.wantAPIVersion || prev.FromPreview.APIVersion != tc.wantAPIVersion || prev.Changes[0].Object.APIVersion != tc.wantAPIVersion {
			t.Fatalf("%s preview apiVersion = (%q, %q, %q), want %q", tc.actionPath, prev.Target.APIVersion, prev.FromPreview.APIVersion, prev.Changes[0].Object.APIVersion, tc.wantAPIVersion)
		}

		execRec := doD4Request(t, s.router, http.MethodPost, tc.actionPath+"/execute", pkgactions.ExecuteRequest{
			Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: tc.name},
			ExecutionID: "exec-alt-" + tc.name,
			FromPreview: &prev.FromPreview,
		}, nil)
		if execRec.Code != http.StatusOK {
			t.Fatalf("%s execute = %d: %s", tc.actionPath, execRec.Code, execRec.Body.String())
		}
		if gotPath := (*calls)[len(*calls)-1].Path; gotPath != tc.wantPatchPath {
			t.Fatalf("%s patch path = %q, want %q", tc.actionPath, gotPath, tc.wantPatchPath)
		}

		// Stale preview from a different served version returns 409 api_version_unavailable (reapprove).
		staleFP := prev.FromPreview
		staleFP.APIVersion = strings.Split(tc.wantAPIVersion, "/")[0] + "/v1"
		staleRec := doD4Request(t, s.router, http.MethodPost, tc.actionPath+"/execute", pkgactions.ExecuteRequest{
			Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: tc.name},
			ExecutionID: "exec-stale-" + tc.name,
			FromPreview: &staleFP,
		}, nil)
		assertD4ErrorResponse(t, staleRec, http.StatusConflict, pkgactions.ErrCodeAPIVersionUnavailable, pkgactions.RetryReapprove, pkgactions.DispatchNotDispatched)
	}

	// 2. Unavailable Flux kind (Bucket omitted from discovery) returns 409 api_version_unavailable
	// on /preview and /execute, and unknown on /access without touching the API server.
	accRec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/source.toolkit.fluxcd.io/Bucket/suspend/access",
		`{"target":{"namespace":"flux-system","name":"assets"}}`, nil)
	if accRec.Code != http.StatusOK || strings.TrimSpace(accRec.Body.String()) != `{"access":"unknown"}` {
		t.Fatalf("unavailable Bucket access = (%d, %s), want 200 unknown", accRec.Code, accRec.Body.String())
	}

	prevRec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/source.toolkit.fluxcd.io/Bucket/suspend/preview",
		`{"target":{"namespace":"flux-system","name":"assets"}}`, nil)
	assertD4ErrorResponse(t, prevRec, http.StatusConflict, pkgactions.ErrCodeAPIVersionUnavailable, pkgactions.RetryReapprove, pkgactions.DispatchNotDispatched)

	rawPre, _ := json.Marshal(resourceactions.Precondition{
		Object:          pkgactions.ObjectRef{APIVersion: "source.toolkit.fluxcd.io/v1", Kind: "Bucket", Namespace: "flux-system", Name: "assets", UID: "uid-bkt"},
		Strategy:        resourceactions.PreconditionResourceVersion,
		UID:             "uid-bkt",
		ResourceVersion: "1",
	})
	execRec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/source.toolkit.fluxcd.io/Bucket/suspend/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: "assets"},
		ExecutionID: "exec-unavail-bucket",
		FromPreview: &pkgactions.FromPreview{
			Digest:        "v1:sha256:0000000000000000000000000000000000000000000000000000000000000000",
			ActionVersion: 1,
			APIVersion:    "source.toolkit.fluxcd.io/v1",
			Preconditions: []json.RawMessage{rawPre},
		},
	}, nil)
	assertD4ErrorResponse(t, execRec, http.StatusConflict, pkgactions.ErrCodeAPIVersionUnavailable, pkgactions.RetryReapprove, pkgactions.DispatchNotDispatched)
	if gotBucketCalls := stub.countCallsContaining("/buckets/"); gotBucketCalls != 0 {
		t.Fatalf("unavailable Bucket issued %d API server calls, want 0", gotBucketCalls)
	}
}

func TestMountedD4FluxOCIHelmRepositoryRefusalBeforeNoop(t *testing.T) {
	objects := map[string]map[string]any{
		"/apis/source.toolkit.fluxcd.io/v1/namespaces/flux-system/helmrepositories/oci-false": resourceActionFluxObject(
			"source.toolkit.fluxcd.io/v1", "HelmRepository", "flux-system", "oci-false", "uid-oci-f", "10",
			map[string]any{"type": "oci", "suspend": false},
		),
		"/apis/source.toolkit.fluxcd.io/v1/namespaces/flux-system/helmrepositories/oci-true": resourceActionFluxObject(
			"source.toolkit.fluxcd.io/v1", "HelmRepository", "flux-system", "oci-true", "uid-oci-t", "11",
			map[string]any{"type": "oci", "suspend": true},
		),
		"/apis/source.toolkit.fluxcd.io/v1/namespaces/flux-system/helmrepositories/oci-omitted": resourceActionFluxObject(
			"source.toolkit.fluxcd.io/v1", "HelmRepository", "flux-system", "oci-omitted", "uid-oci-o", "12",
			map[string]any{"type": "OCI"},
		),
		"/apis/source.toolkit.fluxcd.io/v1/namespaces/flux-system/helmrepositories/bad-type": resourceActionFluxObject(
			"source.toolkit.fluxcd.io/v1", "HelmRepository", "flux-system", "bad-type", "uid-bad-t", "13",
			map[string]any{"type": int64(42)},
		),
		"/apis/source.toolkit.fluxcd.io/v1/namespaces/flux-system/helmrepositories/switches-to-oci": resourceActionFluxObject(
			"source.toolkit.fluxcd.io/v1", "HelmRepository", "flux-system", "switches-to-oci", "uid-switch", "14",
			map[string]any{"type": "default", "suspend": false},
		),
	}

	stub := newMountedFluxStub(t, fluxTestAPIResources(nil), objects)
	stub.onPatch = func(string, map[string]any) (int, map[string]any) {
		return http.StatusMethodNotAllowed, nil
	}
	s, calls := stub.server, stub.calls

	// All OCI HelmRepository states (including would-be no-op states!) refuse BOTH suspend and resume.
	for _, name := range []string{"oci-false", "oci-true", "oci-omitted", "bad-type"} {
		for _, verb := range []string{"suspend", "resume"} {
			rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/source.toolkit.fluxcd.io/HelmRepository/"+verb+"/preview",
				map[string]any{"target": map[string]string{"namespace": "flux-system", "name": name}}, nil)
			e := assertD4ErrorResponse(t, rec, http.StatusUnprocessableEntity, pkgactions.ErrCodeActionNotApplicable, pkgactions.RetryNone, pkgactions.DispatchNotDispatched)
			if name != "bad-type" && !strings.Contains(e.Message, "spec.type=oci") {
				t.Fatalf("HelmRepository %s %s message = %q, want mention of spec.type=oci", name, verb, e.Message)
			}
		}
	}

	// HelmRepository previewed as default, then switched in-place (same UID) to spec.type=oci
	// before execute must fail closed with 422 action_not_applicable and dispatch zero PATCHes.
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/source.toolkit.fluxcd.io/HelmRepository/suspend/preview",
		`{"target":{"namespace":"flux-system","name":"switches-to-oci"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("default HelmRepository preview = %d: %s", rec.Code, rec.Body.String())
	}
	var prev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prev)

	stub.mu.Lock()
	objects["/apis/source.toolkit.fluxcd.io/v1/namespaces/flux-system/helmrepositories/switches-to-oci"]["spec"].(map[string]any)["type"] = "oci"
	stub.mu.Unlock()

	beforeCalls := len(*calls)
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/source.toolkit.fluxcd.io/HelmRepository/suspend/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: "switches-to-oci"},
		ExecutionID: "exec-switched-oci",
		FromPreview: &prev.FromPreview,
	}, nil)
	assertD4ErrorResponse(t, rec, http.StatusUnprocessableEntity, pkgactions.ErrCodeActionNotApplicable, pkgactions.RetryNone, pkgactions.DispatchNotDispatched)
	for _, c := range (*calls)[beforeCalls:] {
		if c.Method == http.MethodPatch {
			t.Fatalf("OCI refusal unexpectedly dispatched PATCH: %+v", c)
		}
	}
}

func TestMountedD4FluxChangedFieldAndStoredResponse(t *testing.T) {
	var (
		mu         sync.Mutex
		uid        = "ks-uid-1"
		rv         = "10"
		suspend    = false
		patchCount int
		onPatch    func() (int, map[string]any)
	)

	s, _ := setupInProcessK8sStubWithResources(t, fluxTestAPIResources(nil), func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path != "/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/flux-system/kustomizations/apps" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(resourceActionFluxObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps", uid, rv, map[string]any{"suspend": suspend}))
		case http.MethodPatch:
			patchCount++
			if onPatch != nil {
				status, resp := onPatch()
				if status != 0 {
					w.WriteHeader(status)
					_ = json.NewEncoder(w).Encode(resp)
					return
				}
			}
			w.WriteHeader(http.StatusMethodNotAllowed)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})

	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/kustomize.toolkit.fluxcd.io/Kustomization/suspend/preview",
		`{"target":{"namespace":"flux-system","name":"apps"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
	}
	var suspPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &suspPrev)

	// 1. Changed field (spec.suspend flipped false -> true before execute) -> 409 preview_mismatch (reapprove), zero PATCHes.
	mu.Lock()
	rv = "20"
	suspend = true
	patchCount = 0
	onPatch = nil
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/kustomize.toolkit.fluxcd.io/Kustomization/suspend/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: "apps"},
		ExecutionID: "exec-flux-changed-field",
		FromPreview: &suspPrev.FromPreview,
	}, nil)
	assertD4ErrorResponse(t, rec, http.StatusConflict, pkgactions.ErrCodePreviewMismatch, pkgactions.RetryReapprove, pkgactions.DispatchNotDispatched)
	mu.Lock()
	gotPatches := patchCount
	mu.Unlock()
	if gotPatches != 0 {
		t.Fatalf("changed field unexpectedly dispatched %d PATCHes", gotPatches)
	}

	// 2. Stored response verification:
	// 2a. Suspend PATCH returns 200 but strips spec.suspend -> 503 dispatch_unknown (retry: none, dispatch: unknown).
	mu.Lock()
	rv = "30"
	suspend = false
	onPatch = func() (int, map[string]any) {
		return http.StatusOK, resourceActionFluxObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps", uid, "31", map[string]any{})
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/kustomize.toolkit.fluxcd.io/Kustomization/suspend/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: "apps"},
		ExecutionID: "exec-flux-stripped",
		FromPreview: &suspPrev.FromPreview,
	}, nil)
	assertD4ErrorResponse(t, rec, http.StatusServiceUnavailable, pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone, pkgactions.DispatchUnknown)

	// 2b. Resume PATCH returns 200 with omitted spec.suspend (CRD omitempty false) -> confirmed 200 applied.
	mu.Lock()
	rv = "40"
	suspend = true
	onPatch = nil
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/kustomize.toolkit.fluxcd.io/Kustomization/resume/preview",
		`{"target":{"namespace":"flux-system","name":"apps"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("resume preview = %d: %s", rec.Code, rec.Body.String())
	}
	var resPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resPrev)

	mu.Lock()
	onPatch = func() (int, map[string]any) {
		return http.StatusOK, resourceActionFluxObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps", uid, "41", map[string]any{})
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/kustomize.toolkit.fluxcd.io/Kustomization/resume/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: "apps"},
		ExecutionID: "exec-flux-resume-omitted",
		FromPreview: &resPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("resume omitted stored status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var resExec pkgactions.ExecuteResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resExec)
	if resExec.Outcome != pkgactions.OutcomeApplied || len(resExec.Effects) != 1 || resExec.Effects[0].ResourceVersion != "41" {
		t.Fatalf("resume omitted stored resp = %+v", resExec)
	}

	// 2c. Resume PATCH returns 200 with spec.suspend still true (admission reverted) -> 503 dispatch_unknown.
	mu.Lock()
	rv = "50"
	suspend = true
	onPatch = func() (int, map[string]any) {
		return http.StatusOK, resourceActionFluxObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps", uid, "51", map[string]any{"suspend": true})
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/kustomize.toolkit.fluxcd.io/Kustomization/resume/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: "apps"},
		ExecutionID: "exec-flux-resume-reverted",
		FromPreview: &resPrev.FromPreview,
	}, nil)
	assertD4ErrorResponse(t, rec, http.StatusServiceUnavailable, pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone, pkgactions.DispatchUnknown)

	// 2d. PATCH returns 200 with mismatched UID -> 503 dispatch_unknown.
	mu.Lock()
	rv = "60"
	suspend = false
	onPatch = func() (int, map[string]any) {
		return http.StatusOK, resourceActionFluxObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps", "different-uid", "61", map[string]any{"suspend": true})
	}
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/kustomize.toolkit.fluxcd.io/Kustomization/suspend/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: "apps"},
		ExecutionID: "exec-flux-wrong-uid",
		FromPreview: &suspPrev.FromPreview,
	}, nil)
	assertD4ErrorResponse(t, rec, http.StatusServiceUnavailable, pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone, pkgactions.DispatchUnknown)
}

func TestLegacyFluxSuspendResumeRoutesKeepExactReadsAndUnconditionalPatch(t *testing.T) {
	var (
		mu         sync.Mutex
		getCount   int
		patchCalls []recordedK8sCall
	)

	s, _ := setupInProcessK8sStubWithResources(t, fluxTestAPIResources(nil), func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			getCount++
			_ = json.NewEncoder(w).Encode(resourceActionFluxObject("source.toolkit.fluxcd.io/v1", "HelmRepository", "flux-system", "oci-repo", "uid-oci-legacy", "10", map[string]any{"type": "oci"}))
		case http.MethodPatch:
			body, _ := io.ReadAll(r.Body)
			patchCalls = append(patchCalls, recordedK8sCall{
				Method:      r.Method,
				Path:        r.URL.Path,
				ContentType: r.Header.Get("Content-Type"),
				Body:        string(body),
			})
			_ = json.NewEncoder(w).Encode(resourceActionFluxObject("source.toolkit.fluxcd.io/v1", "HelmRepository", "flux-system", "oci-repo", "uid-oci-legacy", "11", map[string]any{"type": "oci", "suspend": true}))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})

	user := &auth.User{Username: "ops-user", Groups: []string{"ops"}}
	for _, tc := range []struct {
		verb     string
		wantBody string
		wantMsg  string
	}{
		{"suspend", `{"spec":{"suspend":true}}`, `"FluxCD HelmRepository flux-system/oci-repo suspended"`},
		{"resume", `{"spec":{"suspend":false}}`, `"FluxCD HelmRepository flux-system/oci-repo resumed"`},
	} {
		mu.Lock()
		getCount = 0
		patchCalls = nil
		mu.Unlock()

		rec := doD4Request(t, s.router, http.MethodPost, "/api/flux/helmrepository/flux-system/oci-repo/"+tc.verb, "", user)
		if rec.Code != http.StatusOK {
			t.Fatalf("legacy %s status = %d: %s", tc.verb, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), tc.wantMsg) {
			t.Fatalf("legacy %s body = %s, want %s", tc.verb, rec.Body.String(), tc.wantMsg)
		}
		mu.Lock()
		gotGets := getCount
		gotPatches := append([]recordedK8sCall(nil), patchCalls...)
		mu.Unlock()
		if gotGets != 1 || len(gotPatches) != 1 {
			t.Fatalf("legacy %s calls: gets=%d patches=%d, want 1/1", tc.verb, gotGets, len(gotPatches))
		}
		if gotPatches[0].ContentType != "application/merge-patch+json" || gotPatches[0].Body != tc.wantBody {
			t.Fatalf("legacy %s patch = %+v, want unconditional %s", tc.verb, gotPatches[0], tc.wantBody)
		}
	}
}

func TestMountedD4FluxReconcileAll7KindsAndAlert404(t *testing.T) {
	objects := map[string]map[string]any{}
	for _, fk := range gitops.FluxKinds() {
		if !gitops.SupportsFluxReconcile(fk.Kind) {
			continue
		}
		apiVersion := fk.GVR.GroupVersion().String()
		name := strings.ToLower(fk.Kind) + "-demo"
		path := "/apis/" + apiVersion + "/namespaces/flux-system/" + fk.GVR.Resource + "/" + name
		spec := map[string]any{"interval": "5m"}
		if fk.Kind == "HelmRepository" {
			spec["type"] = "default"
		}
		objects[path] = resourceActionFluxObject(apiVersion, fk.Kind, "flux-system", name, "uid-"+name, "10", spec)
	}

	stub := newMountedFluxStub(t, fluxTestAPIResources(nil), objects)
	s, calls := stub.server, stub.calls

	for _, fk := range gitops.FluxKinds() {
		if !gitops.SupportsFluxReconcile(fk.Kind) {
			continue
		}
		name := strings.ToLower(fk.Kind) + "-demo"
		apiVersion := fk.GVR.GroupVersion().String()
		wantPatchPath := "/apis/" + apiVersion + "/namespaces/flux-system/" + fk.GVR.Resource + "/" + name
		basePath := "/api/resource-actions/" + fk.GVR.Group + "/" + fk.Kind + "/reconcile"

		t.Run(fk.Kind, func(t *testing.T) {
			representative := fk.Kind == "Kustomization"
			if representative {
				stub.resetSAR()
				accRec := doD4Request(t, s.router, http.MethodPost, basePath+"/access",
					map[string]any{"target": map[string]string{"namespace": "flux-system", "name": name}}, nil)
				if accRec.Code != http.StatusOK || strings.TrimSpace(accRec.Body.String()) != `{"access":"allowed"}` {
					t.Fatalf("access = (%d, %s), want 200 allowed", accRec.Code, accRec.Body.String())
				}
				assertFluxNamedSAR(t, stub.takeSAR(), fk, "flux-system", name)
			}

			rec := doD4Request(t, s.router, http.MethodPost, basePath+"/preview",
				map[string]any{"target": map[string]string{"namespace": "flux-system", "name": name}}, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("reconcile preview = %d: %s", rec.Code, rec.Body.String())
			}
			var prev pkgactions.PreviewResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil {
				t.Fatal(err)
			}
			if prev.Target.APIVersion != apiVersion || prev.FromPreview.APIVersion != apiVersion || len(prev.Facts) != 0 ||
				prev.Summary != "Request reconciliation for "+fk.Kind+" flux-system/"+name {
				t.Fatalf("reconcile preview metadata = %+v", prev)
			}
			if len(prev.Changes) != 1 || len(prev.Changes[0].Deltas) != 1 ||
				prev.Changes[0].Deltas[0].Path != "/metadata/annotations/reconcile.fluxcd.io~1requestedAt" ||
				prev.Changes[0].Deltas[0].Before != nil || prev.Changes[0].Deltas[0].After != "<generated-at-execute>" {
				t.Fatalf("reconcile changes = %+v", prev.Changes)
			}

			rec = doD4Request(t, s.router, http.MethodPost, basePath+"/execute", pkgactions.ExecuteRequest{
				Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: name},
				ExecutionID: "exec-rec-" + name,
				FromPreview: &prev.FromPreview,
			}, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("reconcile execute = %d: %s", rec.Code, rec.Body.String())
			}
			var execResp pkgactions.ExecuteResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &execResp)
			if execResp.Outcome != pkgactions.OutcomeApplied || len(execResp.Effects) != 1 || execResp.Effects[0].Object.APIVersion != apiVersion {
				t.Fatalf("reconcile execute resp = %+v", execResp)
			}

			lastCall := (*calls)[len(*calls)-1]
			if lastCall.Method != http.MethodPatch || lastCall.Path != wantPatchPath || lastCall.ContentType != "application/merge-patch+json" ||
				!strings.Contains(lastCall.Body, `"uid":"uid-`+name+`"`) || !strings.Contains(lastCall.Body, `"resourceVersion":"10"`) ||
				strings.Contains(lastCall.Body, "radar.skyhook.io") {
				t.Fatalf("reconcile patch call = %+v", lastCall)
			}
			var patchObj map[string]any
			if err := json.Unmarshal([]byte(lastCall.Body), &patchObj); err != nil {
				t.Fatalf("decode patch body: %v", err)
			}
			writtenTS, _ := patchObj["metadata"].(map[string]any)["annotations"].(map[string]any)[gitops.FluxReconcileRequestedAtAnnotation].(string)
			if _, err := time.Parse(time.RFC3339Nano, writtenTS); err != nil {
				t.Fatalf("patch requestedAt = %q, want RFC3339Nano: %v", writtenTS, err)
			}

			if representative {
				obsRec := doD4Request(t, s.router, http.MethodPost, basePath+"/observe", pkgactions.ObserveRequest{
					ExecutionID: "exec-obs-" + name,
					Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: name},
					FromPreview: &prev.FromPreview,
				}, nil)
				assertD4ErrorResponse(t, obsRec, http.StatusUnprocessableEntity, pkgactions.ErrCodeActionNotApplicable, pkgactions.RetryNone, pkgactions.DispatchNotDispatched)
			}
		})
	}

	// Alert/reconcile is statically omitted from the generic Resource Actions catalog -> 404 action_not_found.
	for _, stage := range []string{"preview", "execute"} {
		rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/notification.toolkit.fluxcd.io/Alert/reconcile/"+stage,
			`{"target":{"namespace":"flux-system","name":"pager"}}`, nil)
		assertD4ErrorResponse(t, rec, http.StatusNotFound, pkgactions.ErrCodeActionNotFound, pkgactions.RetryNone, pkgactions.DispatchNotDispatched)
	}
}

func TestMountedD4FluxReconcileSemantics(t *testing.T) {
	resources := fluxTestAPIResources(map[string]string{
		"OCIRepository": "v1beta2",
		"Bucket":        "",
	})
	objects := map[string]map[string]any{
		"/apis/source.toolkit.fluxcd.io/v1beta2/namespaces/flux-system/ocirepositories/app-oci": resourceActionFluxObject(
			"source.toolkit.fluxcd.io/v1beta2", "OCIRepository", "flux-system", "app-oci", "uid-oci-1", "7", map[string]any{"url": "oci://example/app"},
		),
		"/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/flux-system/kustomizations/suspended": resourceActionFluxObject(
			"kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "suspended", "uid-susp", "10", map[string]any{"interval": "5m", "suspend": true},
		),
		"/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/flux-system/kustomizations/bad-suspend": resourceActionFluxObject(
			"kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "bad-suspend", "uid-badsusp", "10", map[string]any{"interval": "5m", "suspend": "yes"},
		),
		"/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/flux-system/kustomizations/empty-spec": resourceActionFluxObject(
			"kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "empty-spec", "uid-empty", "10", map[string]any{},
		),
		"/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/flux-system/kustomizations/terminating": func() map[string]any {
			obj := resourceActionFluxObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "terminating", "uid-term", "10", map[string]any{"interval": "5m"})
			obj["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-01T00:00:00Z"
			return obj
		}(),
		"/apis/source.toolkit.fluxcd.io/v1/namespaces/flux-system/helmrepositories/oci-repo": resourceActionFluxObject(
			"source.toolkit.fluxcd.io/v1", "HelmRepository", "flux-system", "oci-repo", "uid-oci-hr", "10", map[string]any{"type": "oci", "url": "oci://example/charts"},
		),
		"/apis/source.toolkit.fluxcd.io/v1/namespaces/flux-system/helmrepositories/switches-to-oci": resourceActionFluxObject(
			"source.toolkit.fluxcd.io/v1", "HelmRepository", "flux-system", "switches-to-oci", "uid-switch-hr", "10", map[string]any{"type": "default", "url": "https://example.com/charts"},
		),
		"/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/flux-system/kustomizations/apps": func() map[string]any {
			obj := resourceActionFluxObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps", "uid-apps", "10", map[string]any{"interval": "5m", "path": "./v1"})
			obj["metadata"].(map[string]any)["annotations"] = map[string]any{
				gitops.FluxReconcileRequestedAtAnnotation: "secret-opaque-token",
			}
			return obj
		}(),
	}

	stub := newMountedFluxStub(t, resources, objects)
	s, calls := stub.server, stub.calls

	// 1. Discovery: alternate served version (OCIRepository v1beta2) and unavailable kind (Bucket -> 409, zero API calls).
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/source.toolkit.fluxcd.io/OCIRepository/reconcile/preview",
		`{"target":{"namespace":"flux-system","name":"app-oci"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("v1beta2 OCIRepository preview = %d: %s", rec.Code, rec.Body.String())
	}
	var ociPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &ociPrev)
	if ociPrev.Target.APIVersion != "source.toolkit.fluxcd.io/v1beta2" {
		t.Fatalf("OCIRepository apiVersion = %q, want v1beta2", ociPrev.Target.APIVersion)
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/source.toolkit.fluxcd.io/OCIRepository/reconcile/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: "app-oci"},
		ExecutionID: "exec-oci-v1beta2",
		FromPreview: &ociPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK || (*calls)[len(*calls)-1].Path != "/apis/source.toolkit.fluxcd.io/v1beta2/namespaces/flux-system/ocirepositories/app-oci" {
		t.Fatalf("v1beta2 OCIRepository execute = (%d, %s), lastCall=%+v", rec.Code, rec.Body.String(), (*calls)[len(*calls)-1])
	}

	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/source.toolkit.fluxcd.io/Bucket/reconcile/preview",
		`{"target":{"namespace":"flux-system","name":"assets"}}`, nil)
	assertD4ErrorResponse(t, rec, http.StatusConflict, pkgactions.ErrCodeAPIVersionUnavailable, pkgactions.RetryReapprove, pkgactions.DispatchNotDispatched)
	if n := stub.countCallsContaining("/buckets/"); n != 0 {
		t.Fatalf("unavailable Bucket made %d API calls, want 0", n)
	}

	// 2. Eligibility refusals: suspended, unreadable suspend, OCI HelmRepository, terminating, empty spec.
	for _, tc := range []struct {
		path, name, wantSubstr string
	}{
		{"/api/resource-actions/kustomize.toolkit.fluxcd.io/Kustomization/reconcile/preview", "suspended", "resume"},
		{"/api/resource-actions/kustomize.toolkit.fluxcd.io/Kustomization/reconcile/preview", "bad-suspend", "/spec/suspend"},
		{"/api/resource-actions/source.toolkit.fluxcd.io/HelmRepository/reconcile/preview", "oci-repo", "spec.type=oci"},
		{"/api/resource-actions/kustomize.toolkit.fluxcd.io/Kustomization/reconcile/preview", "terminating", "terminating"},
		{"/api/resource-actions/kustomize.toolkit.fluxcd.io/Kustomization/reconcile/preview", "empty-spec", "spec"},
	} {
		rec = doD4Request(t, s.router, http.MethodPost, tc.path,
			map[string]any{"target": map[string]string{"namespace": "flux-system", "name": tc.name}}, nil)
		e := assertD4ErrorResponse(t, rec, http.StatusUnprocessableEntity, pkgactions.ErrCodeActionNotApplicable, pkgactions.RetryNone, pkgactions.DispatchNotDispatched)
		if !strings.Contains(e.Message, tc.wantSubstr) {
			t.Fatalf("%s message = %q, want substring %q", tc.name, e.Message, tc.wantSubstr)
		}
	}

	// In-place HelmRepository switch default -> oci before execute fails closed with zero PATCHes.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/source.toolkit.fluxcd.io/HelmRepository/reconcile/preview",
		`{"target":{"namespace":"flux-system","name":"switches-to-oci"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("default HelmRepository preview = %d: %s", rec.Code, rec.Body.String())
	}
	var hrPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &hrPrev)
	stub.mu.Lock()
	objects["/apis/source.toolkit.fluxcd.io/v1/namespaces/flux-system/helmrepositories/switches-to-oci"]["spec"].(map[string]any)["type"] = "oci"
	stub.mu.Unlock()
	beforeCalls := len(*calls)
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/source.toolkit.fluxcd.io/HelmRepository/reconcile/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: "switches-to-oci"},
		ExecutionID: "exec-hr-switched-oci",
		FromPreview: &hrPrev.FromPreview,
	}, nil)
	assertD4ErrorResponse(t, rec, http.StatusUnprocessableEntity, pkgactions.ErrCodeActionNotApplicable, pkgactions.RetryNone, pkgactions.DispatchNotDispatched)
	for _, c := range (*calls)[beforeCalls:] {
		if c.Method == http.MethodPatch {
			t.Fatalf("switched-to-oci unexpectedly patched: %+v", c)
		}
	}

	// 3. Representative Kustomization case: prior marker omitted from preview/digest,
	// spec drift invalidates approval, and marker churn (incl. guarded 409 retry) succeeds.
	ksPath := "/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/flux-system/kustomizations/apps"
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/kustomize.toolkit.fluxcd.io/Kustomization/reconcile/preview",
		`{"target":{"namespace":"flux-system","name":"apps"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("apps preview = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "secret-opaque-token") {
		t.Fatalf("preview leaked prior annotation: %s", rec.Body.String())
	}
	var appsPrev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &appsPrev)
	if appsPrev.Changes[0].Deltas[0].Before != nil {
		t.Fatalf("prior before = %v, want nil", appsPrev.Changes[0].Deltas[0].Before)
	}

	// Spec drift invalidates digest -> 409 preview_mismatch, zero PATCHes.
	stub.mu.Lock()
	objects[ksPath]["spec"].(map[string]any)["path"] = "./v2"
	stub.mu.Unlock()
	beforeCalls = len(*calls)
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/kustomize.toolkit.fluxcd.io/Kustomization/reconcile/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: "apps"},
		ExecutionID: "exec-apps-spec-drift",
		FromPreview: &appsPrev.FromPreview,
	}, nil)
	assertD4ErrorResponse(t, rec, http.StatusConflict, pkgactions.ErrCodePreviewMismatch, pkgactions.RetryReapprove, pkgactions.DispatchNotDispatched)
	for _, c := range (*calls)[beforeCalls:] {
		if c.Method == http.MethodPatch {
			t.Fatalf("spec drift unexpectedly patched: %+v", c)
		}
	}

	// Marker + status + RV churn between preview and execute AND during a guarded 409 retry
	// keeps digest valid and retries once with the fresh RV and UID guard.
	conflictOnce := false
	stub.mu.Lock()
	objects[ksPath]["spec"].(map[string]any)["path"] = "./v1"
	objects[ksPath]["metadata"].(map[string]any)["annotations"].(map[string]any)[gitops.FluxReconcileRequestedAtAnnotation] = "receiver-webhook-1"
	objects[ksPath]["status"] = map[string]any{"lastHandledReconcileAt": "2026-12-01T00:00:00Z"}
	objects[ksPath]["metadata"].(map[string]any)["resourceVersion"] = "25"
	stub.onPatch = func(path string, _ map[string]any) (int, map[string]any) {
		if path == ksPath && !conflictOnce {
			conflictOnce = true
			objects[ksPath]["metadata"].(map[string]any)["annotations"].(map[string]any)[gitops.FluxReconcileRequestedAtAnnotation] = "receiver-webhook-2"
			objects[ksPath]["metadata"].(map[string]any)["resourceVersion"] = "26"
			return http.StatusConflict, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Conflict", "message": "object has been modified", "code": 409}
		}
		return 0, nil
	}
	stub.mu.Unlock()

	beforeCalls = len(*calls)
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/kustomize.toolkit.fluxcd.io/Kustomization/reconcile/execute", pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: "apps"},
		ExecutionID: "exec-apps-marker-churn-retry",
		FromPreview: &appsPrev.FromPreview,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("marker churn + guarded retry execute = (%d, %s)", rec.Code, rec.Body.String())
	}
	var churnPatches []recordedK8sCall
	for _, c := range (*calls)[beforeCalls:] {
		if c.Method == http.MethodPatch {
			churnPatches = append(churnPatches, c)
		}
	}
	if len(churnPatches) != 2 ||
		!strings.Contains(churnPatches[0].Body, `"resourceVersion":"25"`) || !strings.Contains(churnPatches[0].Body, `"uid":"uid-apps"`) ||
		!strings.Contains(churnPatches[1].Body, `"resourceVersion":"26"`) || !strings.Contains(churnPatches[1].Body, `"uid":"uid-apps"`) {
		t.Fatalf("marker churn retry patches = %+v, want 2 guarded patches (RV 25 -> 26)", churnPatches)
	}

	// Re-preview after a valid RFC3339 marker is stored still omits prior marker from before.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/kustomize.toolkit.fluxcd.io/Kustomization/reconcile/preview",
		`{"target":{"namespace":"flux-system","name":"apps"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("re-preview = %d: %s", rec.Code, rec.Body.String())
	}
	var appsPrev2 pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &appsPrev2)
	if appsPrev2.Changes[0].Deltas[0].Before != nil {
		t.Fatalf("valid RFC3339 prior before = %#v, want nil", appsPrev2.Changes[0].Deltas[0].Before)
	}

	// 4. Stored-response verification: stripped, newer/different (redacted!), or wrong UID -> 503 dispatch_unknown.
	for _, tc := range []struct {
		name    string
		respObj map[string]any
		noLeak  string
	}{
		{
			name:    "stripped annotation",
			respObj: resourceActionFluxObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps", "uid-apps", "31", map[string]any{"interval": "5m"}),
		},
		{
			name: "newer different annotation",
			respObj: func() map[string]any {
				o := resourceActionFluxObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps", "uid-apps", "32", map[string]any{"interval": "5m"})
				o["metadata"].(map[string]any)["annotations"] = map[string]any{gitops.FluxReconcileRequestedAtAnnotation: "2099-01-01T00:00:00Z-other-actor"}
				return o
			}(),
			noLeak: "other-actor",
		},
		{
			name:    "wrong uid",
			respObj: resourceActionFluxObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps", "different-uid", "33", map[string]any{"interval": "5m"}),
		},
	} {
		stub.mu.Lock()
		stub.onPatch = func(_ string, patch map[string]any) (int, map[string]any) {
			if tc.name == "wrong uid" {
				tc.respObj["metadata"].(map[string]any)["annotations"] = patch["metadata"].(map[string]any)["annotations"]
			}
			return http.StatusOK, tc.respObj
		}
		stub.mu.Unlock()
		rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/kustomize.toolkit.fluxcd.io/Kustomization/reconcile/execute", pkgactions.ExecuteRequest{
			Target:      pkgactions.TargetRef{Namespace: "flux-system", Name: "apps"},
			ExecutionID: "exec-stored-" + strings.ReplaceAll(tc.name, " ", "-"),
			FromPreview: &appsPrev2.FromPreview,
		}, nil)
		assertD4ErrorResponse(t, rec, http.StatusServiceUnavailable, pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone, pkgactions.DispatchUnknown)
		if tc.noLeak != "" && strings.Contains(rec.Body.String(), tc.noLeak) {
			t.Fatalf("%s leaked stored annotation in response: %s", tc.name, rec.Body.String())
		}
	}
}

func TestLegacyFluxReconcileRouteKeepsExactNamedWriteAndPayload(t *testing.T) {
	var (
		mu         sync.Mutex
		getCount   int
		patchCalls []recordedK8sCall
	)

	s, _ := setupInProcessK8sStubWithResources(t, fluxTestAPIResources(nil), func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			getCount++
			_ = json.NewEncoder(w).Encode(resourceActionFluxObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps", "uid-ks-legacy", "10", map[string]any{"suspend": false}))
		case http.MethodPatch:
			body, _ := io.ReadAll(r.Body)
			patchCalls = append(patchCalls, recordedK8sCall{
				Method:      r.Method,
				Path:        r.URL.Path,
				ContentType: r.Header.Get("Content-Type"),
				Body:        string(body),
			})
			_ = json.NewEncoder(w).Encode(resourceActionFluxObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps", "uid-ks-legacy", "11", map[string]any{"suspend": false}))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})

	user := &auth.User{Username: "ops-user", Groups: []string{"ops"}}
	rec := doD4Request(t, s.router, http.MethodPost, "/api/flux/kustomization/flux-system/apps/reconcile", "", user)
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy reconcile status = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"Reconciliation triggered for FluxCD Kustomization flux-system/apps"`) {
		t.Fatalf("legacy reconcile body = %s", rec.Body.String())
	}
	if getCount != 1 || len(patchCalls) != 1 {
		t.Fatalf("legacy reconcile calls: gets=%d patches=%d, want 1/1", getCount, len(patchCalls))
	}
	p := patchCalls[0]
	if p.Path != "/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/flux-system/kustomizations/apps" || p.ContentType != "application/merge-patch+json" {
		t.Fatalf("legacy reconcile patch = %+v", p)
	}
	if strings.Contains(p.Body, `"uid"`) || strings.Contains(p.Body, `"resourceVersion"`) {
		t.Fatalf("legacy reconcile unexpectedly included guard in patch: %s", p.Body)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(p.Body), &payload); err != nil {
		t.Fatalf("unmarshal legacy patch: %v", err)
	}
	meta, _ := payload["metadata"].(map[string]any)
	ann, _ := meta["annotations"].(map[string]any)
	if len(payload) != 1 || len(meta) != 1 || len(ann) != 1 {
		t.Fatalf("legacy reconcile patch shape = %s, want only metadata.annotations.reconcile.fluxcd.io/requestedAt", p.Body)
	}
	if _, err := time.Parse(time.RFC3339Nano, ann[gitops.FluxReconcileRequestedAtAnnotation].(string)); err != nil {
		t.Fatalf("legacy reconcile requestedAt = %v: %v", ann[gitops.FluxReconcileRequestedAtAnnotation], err)
	}
}
