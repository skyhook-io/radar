package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

const (
	kedaObjectPath = "/apis/keda.sh/v1alpha1/namespaces/shop/scaledobjects/web-scaler"
	kedaJobPath    = "/apis/keda.sh/v1alpha1/namespaces/shop/scaledjobs/worker"
	kedaPrefix     = "autoscaling.keda.sh/"
)

func kedaTestAPIResources() []k8s.APIResource {
	verbs := []string{"get", "list", "watch", "patch"}
	return []k8s.APIResource{
		{Group: "keda.sh", Version: "v1alpha1", Kind: "ScaledObject", Name: "scaledobjects", Namespaced: true, IsCRD: true, Verbs: verbs},
		{Group: "keda.sh", Version: "v1alpha1", Kind: "ScaledJob", Name: "scaledjobs", Namespaced: true, IsCRD: true, Verbs: verbs},
	}
}

func kedaTestObject(kind, rv string, annotations map[string]any, spec map[string]any) map[string]any {
	name := "web-scaler"
	if kind == "ScaledJob" {
		name = "worker"
	} else if spec == nil {
		spec = map[string]any{"scaleTargetRef": map[string]any{"name": "web"}}
	}
	obj := resourceActionFluxObject("keda.sh/v1alpha1", kind, "shop", name, "keda-uid-1", rv, spec)
	full := map[string]any{}
	for k, v := range annotations {
		full[kedaPrefix+k] = v
	}
	obj["metadata"].(map[string]any)["annotations"] = full
	return obj
}

func newKEDAStub(t *testing.T, obj map[string]any) *mountedFluxStub {
	path := kedaObjectPath
	if obj["kind"] == "ScaledJob" {
		path = kedaJobPath
	}
	return newMountedFluxStub(t, kedaTestAPIResources(), map[string]map[string]any{path: obj})
}

func kedaTarget(kind string) pkgactions.TargetRef {
	if kind == "ScaledJob" {
		return pkgactions.TargetRef{Namespace: "shop", Name: "worker"}
	}
	return pkgactions.TargetRef{Namespace: "shop", Name: "web-scaler"}
}

func kedaPreview(t *testing.T, s *Server, kind, verb, params string) pkgactions.PreviewResponse {
	t.Helper()
	body := map[string]any{"target": kedaTarget(kind)}
	if params != "" {
		body["parameters"] = json.RawMessage(params)
	}
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/keda.sh/"+kind+"/"+verb+"/preview", body, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s %s preview = %d: %s", verb, kind, rec.Code, rec.Body.String())
	}
	var prev pkgactions.PreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil {
		t.Fatal(err)
	}
	return prev
}

func kedaExecuteRequest(kind, id, params string, prev pkgactions.PreviewResponse) pkgactions.ExecuteRequest {
	req := pkgactions.ExecuteRequest{Target: kedaTarget(kind), ExecutionID: id, FromPreview: &prev.FromPreview}
	if params != "" {
		req.Parameters = json.RawMessage(params)
	}
	return req
}

func pausePatches(stub *mountedFluxStub) []string {
	var bodies []string
	for _, c := range *stub.calls {
		if c.Method == http.MethodPatch {
			bodies = append(bodies, c.Body)
		}
	}
	return bodies
}

func TestMountedD4KEDAPauseWritesOnePatch(t *testing.T) {
	const guard = `"resourceVersion":"10","uid":"keda-uid-1"}}`
	for _, tc := range []struct {
		name, kind, verb, params string
		annotations              map[string]any
		patch, summary           string
	}{
		{"keep", "ScaledObject", "pause", "", nil, `{"autoscaling.keda.sh/paused":"true"}`,
			"Pause autoscaling for ScaledObject shop/web-scaler. KEDA stops scaling Deployment web and removes its HPA until you resume. The workload keeps the replicas it has when KEDA pauses it. This needs KEDA 2.12 or newer."},
		{"hold", "ScaledObject", "pause", `{"replicas":3}`, nil, `{"autoscaling.keda.sh/paused-replicas":"3"}`,
			"Pause autoscaling for ScaledObject shop/web-scaler and hold Deployment web at 3 replicas, whatever the load."},
		{"keep to hold", "ScaledObject", "pause", `{"replicas":1}`, map[string]any{"paused": "true"}, `{"autoscaling.keda.sh/paused":null,"autoscaling.keda.sh/paused-replicas":"1"}`,
			"Keep autoscaling paused for ScaledObject shop/web-scaler and hold Deployment web at 1 replica, whatever the load."},
		{"hold to keep", "ScaledObject", "pause", `{}`, map[string]any{"paused-replicas": "3"}, `{"autoscaling.keda.sh/paused":"true","autoscaling.keda.sh/paused-replicas":null}`,
			"Keep autoscaling paused for ScaledObject shop/web-scaler. Deployment web keeps the replicas it has when KEDA pauses it. This needs KEDA 2.12 or newer."},
		{"paused=false does not pause", "ScaledObject", "pause", "", map[string]any{"paused": "false"}, `{"autoscaling.keda.sh/paused":"true"}`, ""},
		{"resume", "ScaledObject", "resume", "", map[string]any{"paused": "yes", "paused-replicas": "three"}, `{"autoscaling.keda.sh/paused":null,"autoscaling.keda.sh/paused-replicas":null}`,
			"Resume autoscaling for ScaledObject shop/web-scaler. KEDA recreates its HPA and can scale Deployment web right away, up or down."},
		{"resume next to a one-way pause", "ScaledObject", "resume", "", map[string]any{"paused": "true", "paused-scale-in": "true"}, `{"autoscaling.keda.sh/paused":null}`,
			"Resume autoscaling for ScaledObject shop/web-scaler. KEDA recreates its HPA for Deployment web."},
		{"job pause", "ScaledJob", "pause", "", nil, `{"autoscaling.keda.sh/paused":"true"}`,
			"Pause ScaledJob shop/worker. KEDA starts no new Jobs. Jobs already running continue. This needs KEDA 2.11 or newer."},
		{"job resume", "ScaledJob", "resume", "", map[string]any{"paused": "True"}, `{"autoscaling.keda.sh/paused":null}`,
			"Resume ScaledJob shop/worker. KEDA can start Jobs again right away."},
		{"job resume leaves a count KEDA ignores there", "ScaledJob", "resume", "", map[string]any{"paused": "true", "paused-replicas": "3"}, `{"autoscaling.keda.sh/paused":null}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := newKEDAStub(t, kedaTestObject(tc.kind, "10", tc.annotations, nil))
			prev := kedaPreview(t, stub.server, tc.kind, tc.verb, tc.params)
			if tc.summary != "" && prev.Summary != tc.summary {
				t.Errorf("summary = %q, want %q", prev.Summary, tc.summary)
			}
			rec := doD4Request(t, stub.server.router, http.MethodPost, "/api/resource-actions/keda.sh/"+tc.kind+"/"+tc.verb+"/execute",
				kedaExecuteRequest(tc.kind, "exec-keda", tc.params, prev), nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("execute = %d: %s", rec.Code, rec.Body.String())
			}
			if got, want := pausePatches(stub), `{"metadata":{"annotations":`+tc.patch+`,`+guard; len(got) != 1 || got[0] != want {
				t.Fatalf("patches = %v, want exactly %s", got, want)
			}
		})
	}
}

func TestMountedD4KEDAPreviewHidesUnreadableAnnotationValues(t *testing.T) {
	stub := newKEDAStub(t, kedaTestObject("ScaledObject", "10", map[string]any{"paused": "true", "paused-replicas": "token-abc"}, nil))
	prev := kedaPreview(t, stub.server, "ScaledObject", "resume", "")
	deltas := prev.Changes[0].Deltas
	if len(deltas) != 2 || deltas[0].Before != "true" || deltas[0].After != nil || deltas[1].Before != "<not shown>" {
		t.Fatalf("deltas = %+v", deltas)
	}
	if deltas[1].Path != "/metadata/annotations/autoscaling.keda.sh~1paused-replicas" {
		t.Fatalf("path = %q", deltas[1].Path)
	}
}

func TestMountedD4KEDANoopSendsNoPatch(t *testing.T) {
	for _, tc := range []struct {
		kind, verb, params string
		annotations        map[string]any
		summary            string
	}{
		{"ScaledObject", "pause", "", map[string]any{"paused": "yes"}, "ScaledObject shop/web-scaler is already set to pause"},
		{"ScaledObject", "pause", `{"replicas":3}`, map[string]any{"paused-replicas": "3"}, "ScaledObject shop/web-scaler is already set to pause at 3 replicas"},
		{"ScaledObject", "resume", "", nil, "ScaledObject shop/web-scaler has no full pause to remove"},
		{"ScaledJob", "pause", "", map[string]any{"paused": ""}, "ScaledJob shop/worker is already set to pause"},
		{"ScaledJob", "resume", "", nil, "ScaledJob shop/worker has no pause to remove"},
		{"ScaledJob", "resume", "", map[string]any{"paused-replicas": "3"}, "ScaledJob shop/worker has no pause to remove"},
	} {
		t.Run(tc.kind+" "+tc.verb+" "+tc.summary, func(t *testing.T) {
			stub := newKEDAStub(t, kedaTestObject(tc.kind, "10", tc.annotations, nil))
			prev := kedaPreview(t, stub.server, tc.kind, tc.verb, tc.params)
			if len(prev.Changes) != 0 || len(prev.Warnings) != 0 || prev.Summary != tc.summary {
				t.Fatalf("preview = %+v", prev)
			}
			rec := doD4Request(t, stub.server.router, http.MethodPost, "/api/resource-actions/keda.sh/"+tc.kind+"/"+tc.verb+"/execute",
				kedaExecuteRequest(tc.kind, "exec-keda-noop", tc.params, prev), nil)
			var resp pkgactions.ExecuteResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &resp)
			if rec.Code != http.StatusOK || resp.Outcome != pkgactions.OutcomeNoop || len(pausePatches(stub)) != 0 {
				t.Fatalf("execute = (%d, %+v), patches %v", rec.Code, resp, pausePatches(stub))
			}
		})
	}
}

func TestMountedD4KEDAExecuteBindsWhatWasReviewed(t *testing.T) {
	execute := func(t *testing.T, change func(obj map[string]any)) (*mountedFluxStub, int, string) {
		stub := newKEDAStub(t, kedaTestObject("ScaledObject", "10", nil, nil))
		prev := kedaPreview(t, stub.server, "ScaledObject", "pause", "")
		next := kedaTestObject("ScaledObject", "20", nil, nil)
		change(next)
		stub.mu.Lock()
		stub.objects[kedaObjectPath] = next
		stub.mu.Unlock()
		rec := doD4Request(t, stub.server.router, http.MethodPost, "/api/resource-actions/keda.sh/ScaledObject/pause/execute",
			kedaExecuteRequest("ScaledObject", "exec-keda-bind", "", prev), nil)
		return stub, rec.Code, rec.Body.String()
	}

	t.Run("a status update does not need a new review", func(t *testing.T) {
		stub, code, body := execute(t, func(obj map[string]any) {
			obj["status"] = map[string]any{"lastActiveTime": "2026-12-23T10:00:00Z"}
		})
		if patches := pausePatches(stub); code != http.StatusOK || len(patches) != 1 || !strings.Contains(patches[0], `"resourceVersion":"20"`) {
			t.Fatalf("execute = (%d, %s), patches %v", code, body, patches)
		}
	})
	for name, change := range map[string]func(map[string]any){
		"spec": func(obj map[string]any) { obj["spec"].(map[string]any)["maxReplicaCount"] = 4 },
		"one-way annotation": func(obj map[string]any) {
			obj["metadata"].(map[string]any)["annotations"] = map[string]any{kedaPrefix + "paused-scale-in": "true"}
		},
		"stale pause status": func(obj map[string]any) {
			obj["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Paused", "status": "True"}}}
		},
	} {
		t.Run("a changed "+name+" needs a new review", func(t *testing.T) {
			stub, code, body := execute(t, change)
			if code != http.StatusConflict || !strings.Contains(body, string(pkgactions.ErrCodePreviewMismatch)) || len(pausePatches(stub)) != 0 {
				t.Fatalf("execute = (%d, %s), patches %v", code, body, pausePatches(stub))
			}
		})
	}
}

func TestMountedD4KEDAWarnings(t *testing.T) {
	for _, tc := range []struct {
		name, kind, verb, params string
		annotations, spec        map[string]any
		code, message            string
	}{
		{"hold at 0", "ScaledObject", "pause", `{"replicas":0}`, nil, nil, "holds_at_zero", "all Pods stop"},
		{"keep", "ScaledObject", "pause", "", nil, nil, "", ""},
		{"full pause during a one-way pause", "ScaledObject", "pause", "", map[string]any{"paused-scale-in": "true"}, nil, "one_way_pause", "KEDA 2.18 and 2.19 can ignore this pause while autoscaling.keda.sh/paused-scale-in is set"},
		{"another count during a one-way pause", "ScaledObject", "pause", `{"replicas":3}`, map[string]any{"paused": "true", "paused-scale-in": "true"}, nil, "one_way_pause", "can ignore this pause"},
		{"nothing to resume but a one-way pause", "ScaledObject", "resume", "", map[string]any{"paused-scale-in": "true"}, nil, "one_way_pause", "so KEDA still won't remove replicas in response to load."},
		{"resume leaves a scale-out pause", "ScaledObject", "resume", "", map[string]any{"paused": "true", "paused-scale-out": "true"}, nil, "one_way_pause", "This doesn't remove autoscaling.keda.sh/paused-scale-out, so KEDA still won't add replicas in response to load."},
		{"job resume", "ScaledJob", "resume", "", map[string]any{"paused": "true"}, nil, "resume_may_delete_jobs", "even ones still running"},
		{"gradual job resume", "ScaledJob", "resume", "", map[string]any{"paused": "true"}, map[string]any{"rollout": map[string]any{"strategy": "gradual"}}, "", ""},
		{"gradual job resume, deprecated field", "ScaledJob", "resume", "", map[string]any{"paused": "true"}, map[string]any{"rolloutStrategy": "gradual"}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := newKEDAStub(t, kedaTestObject(tc.kind, "10", tc.annotations, tc.spec))
			prev := kedaPreview(t, stub.server, tc.kind, tc.verb, tc.params)
			if tc.code == "" {
				if len(prev.Warnings) != 0 {
					t.Fatalf("warnings = %+v, want none", prev.Warnings)
				}
				return
			}
			if len(prev.Warnings) != 1 || prev.Warnings[0].Code != tc.code || !strings.Contains(prev.Warnings[0].Message, tc.message) {
				t.Fatalf("warnings = %+v, want %s %q", prev.Warnings, tc.code, tc.message)
			}
		})
	}
}

func TestMountedD4KEDAPauseWarnsAboutAStaleStatus(t *testing.T) {
	stale := map[string]any{"conditions": []any{map[string]any{"type": "Paused", "status": "True"}}}
	for _, tc := range []struct {
		name, kind, verb string
		annotations      map[string]any
		message          string
	}{
		{"object", "ScaledObject", "pause", nil, "Until that clears, KEDA 2.19 and older can ignore a new one and keep scaling. After pausing, check that its HPA is gone from Related Resources."},
		{"job", "ScaledJob", "pause", nil, "check that no new Jobs start."},
		{"already paused", "ScaledObject", "pause", map[string]any{"paused": "true"}, ""},
		{"resume", "ScaledObject", "resume", map[string]any{"paused": "true"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := kedaTestObject(tc.kind, "10", tc.annotations, nil)
			obj["status"] = stale
			var got string
			for _, w := range kedaPreview(t, newKEDAStub(t, obj).server, tc.kind, tc.verb, "").Warnings {
				if w.Code == "stale_pause_status" {
					got = w.Message
				}
			}
			if tc.message == "" && got != "" || !strings.Contains(got, tc.message) {
				t.Fatalf("stale warning = %q, want %q", got, tc.message)
			}
		})
	}
}

func TestMountedD4KEDARefusals(t *testing.T) {
	preview := func(s *Server, kind, params string) (int, string) {
		body := map[string]any{"target": kedaTarget(kind)}
		if params != "" {
			body["parameters"] = json.RawMessage(params)
		}
		rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/keda.sh/"+kind+"/pause/preview", body, nil)
		return rec.Code, rec.Body.String()
	}
	stub := newKEDAStub(t, kedaTestObject("ScaledObject", "10", nil, nil))
	stub.objects[kedaJobPath] = kedaTestObject("ScaledJob", "10", nil, nil)
	for _, tc := range []struct{ kind, params string }{
		{"ScaledObject", `{"replicas":-1}`}, {"ScaledObject", `{"replicas":10001}`}, {"ScaledObject", `{"replicas":null}`},
		{"ScaledObject", `{"replicas":2.5}`}, {"ScaledObject", `{"count":2}`}, {"ScaledObject", `null`}, {"ScaledJob", `{"replicas":1}`},
	} {
		if code, body := preview(stub.server, tc.kind, tc.params); code != http.StatusBadRequest {
			t.Errorf("%s %s = (%d, %s), want 400", tc.kind, tc.params, code, body)
		}
	}
	stub.objects[kedaObjectPath]["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-23T10:00:00Z"
	if code, body := preview(stub.server, "ScaledObject", ""); code != http.StatusUnprocessableEntity || !strings.Contains(body, "is terminating") {
		t.Errorf("terminating = (%d, %s)", code, body)
	}
	if len(pausePatches(stub)) != 0 {
		t.Fatalf("refused requests sent %v", pausePatches(stub))
	}
}

func TestMountedD4KEDAWriteFailures(t *testing.T) {
	denied := func(message string) (int, map[string]any) {
		return http.StatusForbidden, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403, "message": message}
	}
	const managed = `the workload 'web' of type 'apps/v1.Deployment' is already managed by the hpa 'web-other'`
	for _, tc := range []struct {
		name     string
		onPatch  func(string, map[string]any) (int, map[string]any)
		status   int
		code     pkgactions.ErrorCode
		dispatch pkgactions.DispatchState
		message  string
	}{
		{"KEDA's webhook gives its reason", func(string, map[string]any) (int, map[string]any) {
			return denied(`admission webhook "vscaledobject.kb.io" denied the request: ` + managed)
		}, http.StatusUnprocessableEntity, pkgactions.ErrCodeActionNotApplicable, pkgactions.DispatchNotDispatched, "KEDA refused this change: " + managed},
		{"another webhook's text stays hidden", func(string, map[string]any) (int, map[string]any) {
			return denied(`admission webhook "policy.example.com" denied the request: secret detail`)
		}, http.StatusUnprocessableEntity, pkgactions.ErrCodeActionNotApplicable, pkgactions.DispatchNotDispatched, "An admission webhook or policy rejected the change for ScaledObject shop/web-scaler"},
		{"missing permission stays a permission error", func(string, map[string]any) (int, map[string]any) {
			return denied(`scaledobjects.keda.sh "web-scaler" is forbidden: User "alice" cannot patch resource "scaledobjects" in API group "keda.sh" in the namespace "shop"`)
		}, http.StatusForbidden, pkgactions.ErrCodeForbidden, pkgactions.DispatchNotDispatched, "caller is not permitted to modify ScaledObject shop/web-scaler"},
		{"a dropped annotation is not a success", func(string, map[string]any) (int, map[string]any) {
			return http.StatusOK, kedaTestObject("ScaledObject", "11", nil, nil)
		}, http.StatusServiceUnavailable, pkgactions.ErrCodeDispatchUnknown, pkgactions.DispatchUnknown, "did not confirm the expected pause annotations"},
		{"a pause annotation nobody reviewed is not a success", func(string, map[string]any) (int, map[string]any) {
			return http.StatusOK, kedaTestObject("ScaledObject", "11", map[string]any{"paused": "true", "paused-replicas": "0"}, nil)
		}, http.StatusServiceUnavailable, pkgactions.ErrCodeDispatchUnknown, pkgactions.DispatchUnknown, "did not confirm the expected pause annotations"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := newKEDAStub(t, kedaTestObject("ScaledObject", "10", nil, nil))
			prev := kedaPreview(t, stub.server, "ScaledObject", "pause", "")
			stub.onPatch = tc.onPatch
			rec := doD4Request(t, stub.server.router, http.MethodPost, "/api/resource-actions/keda.sh/ScaledObject/pause/execute",
				kedaExecuteRequest("ScaledObject", "exec-keda-refused", "", prev), nil)
			e := assertD4ErrorResponse(t, rec, tc.status, tc.code, pkgactions.RetryNone, tc.dispatch)
			if !strings.Contains(e.Message, tc.message) || strings.Contains(e.Message, "secret detail") {
				t.Fatalf("message = %q, want %q", e.Message, tc.message)
			}
		})
	}
}

func TestKEDAPauseFlagMatchesActions(t *testing.T) {
	want := map[pkgactions.ActionID]bool{
		pkgactions.ActionScaledObjectPause: true, pkgactions.ActionScaledObjectResume: true,
		pkgactions.ActionScaledJobPause: true, pkgactions.ActionScaledJobResume: true,
	}
	for _, a := range pkgactions.Catalog().Actions {
		if a.Family == pkgactions.FamilyKEDA {
			delete(want, a.ID)
		}
	}
	if len(want) != 0 {
		t.Fatalf("the kedaPause flag promises actions the catalog lacks: %v", want)
	}
}

func TestSveltosProfilePauseResume(t *testing.T) {
	const key = sveltos.PauseAnnotation
	for _, tc := range []struct {
		kind, ns, verb, value, mode, change, summary string
		deleting                                     bool
		status                                       int
	}{
		{"ClusterProfile", "", "pause", "", "Continuous", "status", "ConfigMaps, Secrets and Flux sources, retry failures and correct drift if drift detection is enabled", false, 200},
		{"Profile", "shop", "resume", "false", "Continuous", "", "right away", false, 200},
		{"Profile", "shop", "pause", "", "DryRun", "", "In DryRun, Sveltos stops checking for new matches and deploys nothing. Before Sveltos 1.19, previews for existing clusters can still refresh.", false, 200},
		{"ClusterProfile", "", "pause", "", "OneTime", "", "newly matching clusters", false, 200},
		{"Profile", "shop", "resume", "false", "OneTime", "", "start or finish OneTime deployments right away but skips completed ones on clusters that still match", false, 200},
		{"ClusterProfile", "", "resume", "private", "DryRun", "", "In DryRun it deploys nothing", false, 200},
		{"Profile", "shop", "resume", "private", "Continuous", "", "lets the deletion finish, which can remove what the profile deployed", true, 200},
		{"Profile", "shop", "pause", "", "Continuous", "", "", true, 422},
		{"Profile", "shop", "pause", "", "Continuous", "spec", "Before Sveltos 1.19", false, 409},
		{"Profile", "shop", "resume", "false", "Continuous", "annotation", "right away", false, 409},
		{"ClusterProfile", "", "resume", "false", "Continuous", "deletion", "right away", false, 409},
		{"ClusterProfile", "", "pause", "", "Continuous", "denied", "Before Sveltos 1.19", false, 403},
		{"Profile", "shop", "pause", "false", "Continuous", "noop", "already paused", false, 200},
		{"ClusterProfile", "", "resume", "", "Continuous", "noop", "isn't paused", false, 200},
	} {
		t.Run(tc.kind+tc.verb+tc.change+tc.mode, func(t *testing.T) {
			resource := strings.ToLower(tc.kind) + "s"
			path := "/apis/" + sveltos.ConfigGroup + "/v1beta1/"
			if tc.ns != "" {
				path += "namespaces/" + tc.ns + "/"
			}
			path += resource + "/demo"
			spec := map[string]any{"syncMode": tc.mode, "template": "sensitive"}
			obj := resourceActionFluxObject(sveltos.ConfigGroup+"/v1beta1", tc.kind, tc.ns, "demo", "profile-uid", "10", spec)
			meta := obj["metadata"].(map[string]any)
			annotations := map[string]any{"other": "preserve"}
			meta["annotations"] = annotations
			if tc.value != "" {
				annotations[key] = tc.value
			}
			if tc.deleting {
				meta["deletionTimestamp"] = "2026-01-01T00:00:00Z"
			}
			if tc.change == "status" {
				obj["status"] = map[string]any{"matchingClusters": []any{map[string]any{"name": "west"}}}
			}
			stub := newMountedFluxStub(t, []k8s.APIResource{{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: tc.kind, Name: resource, Namespaced: tc.ns != "", IsCRD: true, Verbs: []string{"get", "list", "watch", "patch"}}}, map[string]map[string]any{path: obj})
			target := pkgactions.TargetRef{Namespace: tc.ns, Name: "demo"}
			url := "/api/resource-actions/" + sveltos.ConfigGroup + "/" + tc.kind + "/" + tc.verb + "/"
			body := map[string]any{"target": target}
			if tc.status == 200 {
				access := doD4Request(t, stub.server.router, http.MethodPost, url+"access", body, nil)
				checks := stub.takeSAR()
				if access.Code != 200 || len(checks) != 2 || checks[0].Verb != "get" || checks[1].Verb != "patch" {
					t.Fatalf("access: %s, checks: %v", access.Body.String(), checks)
				}
				for _, c := range checks {
					if c.Group != sveltos.ConfigGroup || c.Resource != resource || c.Namespace != tc.ns || c.Name != target.Name {
						t.Fatal(c)
					}
				}
			}
			rec := doD4Request(t, stub.server.router, http.MethodPost, url+"preview", body, nil)
			if tc.status == 422 {
				if rec.Code != 422 || !strings.Contains(rec.Body.String(), "terminating") {
					t.Fatal(rec.Code, rec.Body.String())
				}
				return
			}
			var prev pkgactions.PreviewResponse
			if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &prev) != nil || !strings.Contains(prev.Summary, tc.summary) || strings.Contains(rec.Body.String(), "private") || strings.Contains(rec.Body.String(), "sensitive") {
				t.Fatal(rec.Code, rec.Body.String())
			}
			if tc.verb == "resume" && tc.value != "" && !tc.deleting && tc.mode != "DryRun" && !strings.Contains(prev.Summary, "no longer match can lose what") {
				t.Fatal(prev.Summary)
			}
			if strings.Contains(prev.Summary, "last matched") != (tc.change == "status") || tc.change == "status" && !strings.Contains(prev.Summary, "last matched 1 cluster.") {
				t.Fatal(prev.Summary)
			}
			stub.mu.Lock()
			meta["resourceVersion"] = "20"
			switch tc.change {
			case "spec":
				spec["syncMode"] = "DryRun"
			case "annotation":
				annotations[key] = "different"
			case "status":
				obj["status"] = map[string]any{"matchingClusters": []any{}}
			case "deletion":
				meta["deletionTimestamp"] = "2026-01-01T00:00:00Z"
			case "denied":
				stub.onPatch = func(string, map[string]any) (int, map[string]any) {
					return 403, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403}
				}
			}
			stub.mu.Unlock()
			rec = doD4Request(t, stub.server.router, http.MethodPost, url+"execute", pkgactions.ExecuteRequest{Target: target, ExecutionID: "exec-sveltos", FromPreview: &prev.FromPreview}, nil)
			if rec.Code != tc.status {
				t.Fatal(rec.Code, rec.Body.String())
			}
			patches := pausePatches(stub)
			if tc.change == "noop" || tc.status == 409 {
				if len(patches) != 0 {
					t.Fatal(patches)
				}
				return
			}
			if len(patches) != 1 || !strings.Contains(patches[0], `"resourceVersion":"20"`) {
				t.Fatal(patches)
			}
			if tc.status == 200 {
				v, ok := annotations[key]
				if ok != (tc.verb == "pause") || ok && v != "true" || annotations["other"] != "preserve" {
					t.Fatal(annotations)
				}
			}
		})
	}
}
