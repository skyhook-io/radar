package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/yaml"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/integration"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/kargo"
)

func kargoObject(t *testing.T, doc string) *unstructured.Unstructured {
	t.Helper()
	var m map[string]any
	if err := yaml.Unmarshal([]byte(doc), &m); err != nil {
		t.Fatal(err)
	}
	return &unstructured.Unstructured{Object: m}
}

// withGeneration sets what YAML would decode as a float.
func withGeneration(u *unstructured.Unstructured, generation int64) *unstructured.Unstructured {
	u.SetGeneration(generation)
	return u
}

// kargoActionObjects: project shop, uat holds "new" (verified there), prod
// holds "old" with auto-promotion off, so "new" waits to be promoted to prod.
func kargoActionObjects(t *testing.T) []runtime.Object {
	t.Helper()
	stage := func(name, holds, sources string) *unstructured.Unstructured {
		return withGeneration(kargoObject(t, fmt.Sprintf(`
apiVersion: kargo.akuity.io/v1alpha1
kind: Stage
metadata: {name: %[1]s, namespace: shop, uid: %[1]s-uid}
spec:
  requestedFreight: [{origin: {kind: Warehouse, name: shop}, sources: %[3]s}]
  promotionTemplate: {spec: {steps: [{uses: git-clone}]}}
status:
  freightHistory: [{items: {Warehouse/shop: {name: %[2]s, origin: {kind: Warehouse, name: shop}}}}]
`, name, holds, sources)), 3)
	}
	freight := func(name, discovered string) *unstructured.Unstructured {
		return kargoObject(t, fmt.Sprintf(`
apiVersion: kargo.akuity.io/v1alpha1
kind: Freight
metadata: {name: %s, namespace: shop, labels: {kargo.akuity.io/alias: singing-octopus}}
origin: {kind: Warehouse, name: shop}
discoveredAt: "%s"
images: [{repoURL: nginx, tag: "1.31.10"}]
status: {verifiedIn: {uat: {verifiedAt: "2026-11-25T09:00:00Z"}}}
`, name, discovered))
	}
	return []runtime.Object{
		stage("prod", "old", "{stages: [uat]}"),
		stage("uat", "new", "{direct: true}"),
		freight("new", "2026-11-25T10:00:00Z"),
		freight("old", "2026-11-25T08:00:00Z"),
	}
}

// kargoActionServer serves the objects through a fake dynamic client and
// answers every access review with allow(attributes).
func kargoActionServer(t *testing.T, allow func(attrs map[string]any) (bool, int), objs ...runtime.Object) (*Server, *dynamicfake.FakeDynamicClient, *atomic.Int32) {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kargo.StageGVR: "StageList", kargo.FreightGVR: "FreightList", kargo.PromotionGVR: "PromotionList",
	}, objs...)
	kinds := append(kargoTestKinds(), k8s.APIResource{Group: kargo.Group, Version: "v1alpha1", Kind: kargo.KindPromotion, Name: "promotions", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "create"}})
	if err := k8s.InitTestDynamicResourceCache(dyn, kinds); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	reviews := installReviewServer(t, allow)
	srv := New(Config{DevMode: true})
	t.Cleanup(srv.Stop)
	return srv, dyn, reviews
}

// installReviewServer makes the connection's clientset an apiserver that
// answers SelfSubjectAccessReviews and SubjectAccessReviews alike.
func installReviewServer(t *testing.T, allow func(attrs map[string]any) (bool, int)) *atomic.Int32 {
	t.Helper()
	return installReviewStatusServer(t, func(attrs map[string]any) (map[string]any, int) {
		allowed, code := allow(attrs)
		return map[string]any{"allowed": allowed}, code
	})
}

// installReviewStatusServer is installReviewServer answering a whole review
// status, for undecided reviews (evaluationError) and explicit denials.
func installReviewStatusServer(t *testing.T, answer func(attrs map[string]any) (map[string]any, int)) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var review map[string]any
		_ = json.NewDecoder(r.Body).Decode(&review)
		attrs, _ := review["spec"].(map[string]any)["resourceAttributes"].(map[string]any)
		status, code := answer(attrs)
		if code != 0 {
			w.WriteHeader(code)
			return
		}
		review["status"] = status
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(review)
	}))
	t.Cleanup(api.Close)
	client, err := kubernetes.NewForConfig(&rest.Config{Host: api.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	if err != nil {
		t.Fatal(err)
	}
	previous := k8s.SetTestClient(client)
	t.Cleanup(func() { k8s.SetTestClient(previous) })
	localCanIMu.Lock()
	localCanIMemo = map[string]localCanIEntry{}
	localCanIMu.Unlock()
	return &calls
}

func allowAll(map[string]any) (bool, int) { return true, 0 }

// promoteOnly is a Role that grants promote only on the named Stage.
func promoteOnly(stage string) func(map[string]any) (bool, int) {
	return func(attrs map[string]any) (bool, int) {
		if attrs["verb"] == "promote" {
			return attrs["name"] == stage, 0
		}
		return true, 0
	}
}

func getKargoCapabilities(t *testing.T, srv *Server, project string) (int, KargoCapabilitiesResponse, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/kargo/projects/"+project+"/capabilities", nil))
	var resp KargoCapabilitiesResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, resp, rec.Body.String()
}

func stageCapability(t *testing.T, resp KargoCapabilitiesResponse, name string) KargoStageCapability {
	t.Helper()
	for _, s := range resp.Stages {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no capability for stage %s in %+v", name, resp)
	return KargoStageCapability{}
}

func promoteBody(t *testing.T, c KargoStageCapability, freight string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"reviewedContext": c.Context, "uid": c.UID, "facts": c.Facts, "params": map[string]any{"freight": freight}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func postPromote(srv *Server, project, stage, body string) *httptest.ResponseRecorder {
	return postBackupNow(srv, "/api/kargo/projects/"+project+"/stages/"+stage+"/promote", body, nil)
}

func createdPromotions(dyn *dynamicfake.FakeDynamicClient) int {
	n := 0
	for _, a := range dyn.Actions() {
		if a.GetVerb() == "create" && a.GetResource().Resource == "promotions" {
			n++
		}
	}
	return n
}

// kargoWebhook plays Kargo's Promotion webhook: it names what it admits, or
// answers err.
func kargoWebhook(dyn *dynamicfake.FakeDynamicClient, err error) {
	dyn.PrependReactor("create", "promotions", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if err != nil {
			return true, nil, err
		}
		obj := action.(k8stesting.CreateAction).GetObject().(*unstructured.Unstructured).DeepCopy()
		obj.SetName("prod.01abc.c9e2bdd")
		return true, obj, nil
	})
}

func TestKargoCapabilities(t *testing.T) {
	t.Run("offers promote with the facts the confirmation binds", func(t *testing.T) {
		srv, _, _ := kargoActionServer(t, allowAll, kargoActionObjects(t)...)
		code, resp, body := getKargoCapabilities(t, srv, "shop")
		if code != http.StatusOK {
			t.Fatalf("status %d: %s", code, body)
		}
		prod := stageCapability(t, resp, "prod")
		if !prod.Actions.Promote.Allowed || prod.UID != "prod-uid" || prod.Facts.Generation != 3 || prod.Context == "" {
			t.Fatalf("prod = %+v", prod)
		}
		if len(prod.Facts.Waiting) != 1 || prod.Facts.Waiting[0] != (kargo.WaitingFact{Origin: "shop", Freight: "new", Promotable: true}) {
			t.Fatalf("waiting = %+v", prod.Facts.Waiting)
		}
	})

	t.Run("denied names the missing grant", func(t *testing.T) {
		srv, _, _ := kargoActionServer(t, promoteOnly("nothing"), kargoActionObjects(t)...)
		_, resp, _ := getKargoCapabilities(t, srv, "shop")
		promote := stageCapability(t, resp, "prod").Actions.Promote
		if promote.Allowed || promote.Permission != integration.PermissionDenied || promote.Grant == nil || promote.Grant.Name != "prod" {
			t.Fatalf("promote = %+v", promote)
		}
		if want := "The account Radar uses can't promote to prod (needs promote stages/prod (kargo.akuity.io) in namespace shop)."; promote.Reason != want {
			t.Fatalf("reason = %q, want %q", promote.Reason, want)
		}
	})

	t.Run("a Role naming one Stage allows only that Stage", func(t *testing.T) {
		srv, _, _ := kargoActionServer(t, promoteOnly("prod"), kargoActionObjects(t)...)
		_, resp, _ := getKargoCapabilities(t, srv, "shop")
		if p := stageCapability(t, resp, "prod").Actions.Promote; p.Permission != integration.PermissionAllowed {
			t.Fatalf("prod = %+v", p)
		}
		if u := stageCapability(t, resp, "uat").Actions.Promote; u.Permission != integration.PermissionDenied || u.Grant.Name != "uat" {
			t.Fatalf("uat = %+v", u)
		}
	})

	t.Run("a failed check leaves the action to the apiserver", func(t *testing.T) {
		srv, _, _ := kargoActionServer(t, func(map[string]any) (bool, int) { return false, http.StatusInternalServerError }, kargoActionObjects(t)...)
		_, resp, _ := getKargoCapabilities(t, srv, "shop")
		if p := stageCapability(t, resp, "prod").Actions.Promote; !p.Allowed || p.Permission != integration.PermissionUnknown {
			t.Fatalf("prod = %+v", p)
		}
	})

	t.Run("refuses a project outside the namespace pin", func(t *testing.T) {
		srv, _, _ := kargoActionServer(t, allowAll, kargoActionObjects(t)...)
		pinNamespaceScope(t)
		code, _, body := getKargoCapabilities(t, srv, "shop")
		if code != http.StatusForbidden || !strings.Contains(body, "namespace scope") {
			t.Fatalf("status %d: %s", code, body)
		}
	})
}

func TestKargoPromote(t *testing.T) {
	t.Run("creates the Promotion for the reviewed facts", func(t *testing.T) {
		srv, dyn, _ := kargoActionServer(t, allowAll, kargoActionObjects(t)...)
		kargoWebhook(dyn, nil)
		_, resp, _ := getKargoCapabilities(t, srv, "shop")
		rec := postPromote(srv, "shop", "prod", promoteBody(t, stageCapability(t, resp, "prod"), "new"))
		if rec.Code != http.StatusOK || createdPromotions(dyn) != 1 {
			t.Fatalf("status %d, %d created: %s", rec.Code, createdPromotions(dyn), rec.Body.String())
		}
		var res kargo.PromoteResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || res.Promotion != "prod.01abc.c9e2bdd" || res.Freight != "new" {
			t.Fatalf("result %+v (%v)", res, err)
		}
	})

	t.Run("requires the reviewed context and uid", func(t *testing.T) {
		srv, dyn, _ := kargoActionServer(t, allowAll, kargoActionObjects(t)...)
		rec := postPromote(srv, "shop", "prod", `{"reviewedContext":"x","params":{"freight":"new"}}`)
		if rec.Code != http.StatusBadRequest || createdPromotions(dyn) != 0 {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("a stale snapshot is changed, with the current facts", func(t *testing.T) {
		srv, dyn, _ := kargoActionServer(t, allowAll, kargoActionObjects(t)...)
		kargoWebhook(dyn, nil)
		_, resp, _ := getKargoCapabilities(t, srv, "shop")
		prod := stageCapability(t, resp, "prod")
		prod.Facts.LastPromotion = "prod.00"
		rec := postPromote(srv, "shop", "prod", promoteBody(t, prod, "new"))
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != http.StatusConflict || body["code"] != integration.ActionCodeChanged || body["current"] == nil || createdPromotions(dyn) != 0 {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("refuses a project outside the namespace pin before reading anything", func(t *testing.T) {
		srv, dyn, _ := kargoActionServer(t, allowAll, kargoActionObjects(t)...)
		_, resp, _ := getKargoCapabilities(t, srv, "shop")
		body := promoteBody(t, stageCapability(t, resp, "prod"), "new")
		pinNamespaceScope(t)
		dyn.ClearActions()
		rec := postPromote(srv, "shop", "prod", body)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "namespace scope") || len(dyn.Actions()) != 0 {
			t.Fatalf("status %d, %d actions: %s", rec.Code, len(dyn.Actions()), rec.Body.String())
		}
	})

	gk := schema.GroupKind{Group: kargo.Group, Kind: kargo.KindPromotion}
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{
			name:   "Kargo's webhook denial is a permission refusal, not an unknown outcome",
			err:    apierrors.NewInternalError(errors.New(`admission webhook "promotion.kargo.akuity.io" denied the request: subject "alice" is not permitted to create Promotions for Stage "prod"`)),
			status: http.StatusForbidden, code: kargo.RefusalDenied,
		},
		{
			name:   "Freight no longer available",
			err:    apierrors.NewInvalid(gk, "promo-x", field.ErrorList{field.Invalid(field.NewPath("spec", "freight"), "new", "Freight is not available to this Stage")}),
			status: http.StatusUnprocessableEntity, code: kargo.RefusalNotAvailable,
		},
		{
			name:   "Kargo's webhook is down",
			err:    apierrors.NewInternalError(errors.New(`failed calling webhook "promotion.kargo.akuity.io": connection refused`)),
			status: http.StatusServiceUnavailable, code: kargo.RefusalWebhookUnavailable,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, dyn, _ := kargoActionServer(t, allowAll, kargoActionObjects(t)...)
			kargoWebhook(dyn, tc.err)
			_, resp, _ := getKargoCapabilities(t, srv, "shop")
			rec := postPromote(srv, "shop", "prod", promoteBody(t, stageCapability(t, resp, "prod"), "new"))
			var body map[string]any
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if rec.Code != tc.status || body["code"] != tc.code {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestNamedGrantLocalCanI(t *testing.T) {
	reviews := installReviewServer(t, promoteOnly("prod"))
	prod := kargoGrantPromoteStage.In("shop").Named("prod")
	uat := kargoGrantPromoteStage.In("shop").Named("uat")
	if allowed, known := localCanI(context.Background(), prod); !allowed || !known {
		t.Fatalf("prod = %v known %v", allowed, known)
	}
	if allowed, known := localCanI(context.Background(), uat); allowed || !known {
		t.Fatalf("uat = %v known %v, want denied: the memo must not answer it from prod", allowed, known)
	}
	localCanI(context.Background(), prod)
	if reviews.Load() != 2 {
		t.Fatalf("reviews = %d, want one per Stage and the repeat from the memo", reviews.Load())
	}
}

func TestNamedGrantDecisionAsTheCaller(t *testing.T) {
	reviews := installReviewServer(t, promoteOnly("prod"))
	s := &Server{permCache: auth.NewPermissionCache()}
	perms := &auth.UserPermissions{}
	s.permCache.Set("alice", nil, perms)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "alice"}))
	prod := kargoGrantPromoteStage.In("shop").Named("prod")
	uat := kargoGrantPromoteStage.In("shop").Named("uat")
	if allowed, known := s.grantDecision(req, prod); !allowed || !known {
		t.Fatalf("prod = %v known %v", allowed, known)
	}
	if allowed, known := s.grantDecision(req, uat); allowed || !known {
		t.Fatalf("uat = %v known %v, want denied", allowed, known)
	}
	s.grantDecision(req, prod)
	s.grantDecision(req, uat)
	if reviews.Load() != 2 {
		t.Fatalf("reviews = %d, want each Stage reviewed once, then cached apart", reviews.Load())
	}
	if _, cached := perms.CanI("promote", kargo.Group, "stages", "shop"); cached {
		t.Fatal("a named answer was cached as the answer for every Stage")
	}
}

func TestUndecidedNamedReviewIsUnknownAndNotCached(t *testing.T) {
	undecided := func(map[string]any) (map[string]any, int) {
		return map[string]any{"allowed": false, "evaluationError": "webhook authorizer timed out"}, 0
	}
	prod := kargoGrantPromoteStage.In("shop").Named("prod")

	t.Run("as the caller", func(t *testing.T) {
		reviews := installReviewStatusServer(t, undecided)
		s := &Server{permCache: auth.NewPermissionCache()}
		perms := &auth.UserPermissions{}
		s.permCache.Set("alice", nil, perms)
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "alice"}))
		for range 2 {
			if allowed, known := s.grantDecision(req, prod); allowed || known {
				t.Fatalf("= %v known %v, want unknown", allowed, known)
			}
		}
		if reviews.Load() != 2 {
			t.Fatalf("reviews = %d, want the undecided answer asked again, not cached", reviews.Load())
		}
		if s.grantPermission(req, prod) != integration.PermissionUnknown {
			t.Fatal("an undecided review must read as unknown")
		}
	})

	t.Run("with auth off", func(t *testing.T) {
		reviews := installReviewStatusServer(t, undecided)
		for range 2 {
			if allowed, known := localCanI(context.Background(), prod); allowed || known {
				t.Fatalf("= %v known %v, want unknown", allowed, known)
			}
		}
		if reviews.Load() != 2 {
			t.Fatalf("reviews = %d, want the undecided answer asked again, not memoized", reviews.Load())
		}
	})

	t.Run("an explicit denial with an evaluation error is still a no", func(t *testing.T) {
		installReviewStatusServer(t, func(map[string]any) (map[string]any, int) {
			return map[string]any{"allowed": false, "denied": true, "evaluationError": "partial rule failure"}, 0
		})
		if allowed, known := localCanI(context.Background(), prod); allowed || !known {
			t.Fatalf("= %v known %v, want a definite denial", allowed, known)
		}
	})
}

func TestKargoPromoteAcceptsOnlyTheOfferedVersion(t *testing.T) {
	objs := kargoActionObjects(t)
	older := kargoObject(t, `
apiVersion: kargo.akuity.io/v1alpha1
kind: Freight
metadata: {name: older, namespace: shop}
origin: {kind: Warehouse, name: shop}
discoveredAt: "2026-11-25T07:00:00Z"
status: {verifiedIn: {uat: {verifiedAt: "2026-11-25T09:00:00Z"}}}
`)
	srv, dyn, _ := kargoActionServer(t, allowAll, append(objs, older)...)
	kargoWebhook(dyn, nil)
	_, resp, _ := getKargoCapabilities(t, srv, "shop")
	rec := postPromote(srv, "shop", "prod", promoteBody(t, stageCapability(t, resp, "prod"), "older"))
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != http.StatusConflict || body["code"] != integration.ActionCodeChanged || createdPromotions(dyn) != 0 {
		t.Fatalf("status %d, %d created: %s", rec.Code, createdPromotions(dyn), rec.Body.String())
	}
}

func TestKargoPromoteReadFailureIsUnavailable(t *testing.T) {
	srv, dyn, _ := kargoActionServer(t, allowAll, kargoActionObjects(t)...)
	_, resp, _ := getKargoCapabilities(t, srv, "shop")
	body := promoteBody(t, stageCapability(t, resp, "prod"), "new")
	dyn.PrependReactor("list", "stages", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewTimeoutError("list stages", 1)
	})
	rec := postPromote(srv, "shop", "prod", body)
	var answer map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &answer)
	if rec.Code != http.StatusServiceUnavailable || answer["code"] != integration.ActionCodeUnavailable || createdPromotions(dyn) != 0 {
		t.Fatalf("status %d: %s; want 503 unavailable, so the client knows nothing was written", rec.Code, rec.Body.String())
	}
}
