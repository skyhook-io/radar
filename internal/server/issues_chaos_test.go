package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

func TestIssuesEndpointChaosMeshContextAuthorization(t *testing.T) {
	restoreFixtureCache(t)
	k8s.ResetResourceCache()
	defer k8s.ResetTestDynamicState()

	tVal := true
	replicas := int32(1)
	client := fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shop"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "chaos-ops"}},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "checkout", Namespace: "shop", UID: "dep-checkout"},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "checkout"}},
				Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "checkout"}}},
			},
			Status: appsv1.DeploymentStatus{Replicas: 1, UnavailableReplicas: 1},
		},
		&appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Name: "checkout-rs", Namespace: "shop", UID: "rs-checkout",
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "checkout", UID: "dep-checkout", Controller: &tVal}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "checkout-pod-1", Namespace: "shop", Labels: map[string]string{"app": "checkout"},
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "checkout-rs", UID: "rs-checkout", Controller: &tVal}},
			},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "example/app:v1"}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:         "app",
					RestartCount: 4,
					State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
					LastTerminationState: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137, FinishedAt: metav1.NewTime(time.Now().Add(-1 * time.Minute))},
					},
				}},
			},
		},
	)
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}

	gvr := schema.GroupVersionResource{Group: "chaos-mesh.org", Version: "v1alpha1", Resource: "stresschaos"}
	dynClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		gvr: "StressChaosList",
	})
	stress := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "chaos-mesh.org/v1alpha1",
			"kind":       "StressChaos",
			"metadata":   map[string]any{"name": "mem-burn", "namespace": "chaos-ops"},
			"spec": map[string]any{
				"selector":  map[string]any{"namespaces": []any{"shop"}, "labelSelectors": map[string]any{"app": "checkout"}},
				"stressors": map[string]any{"memory": map[string]any{"workers": int64(2)}},
			},
			"status": map[string]any{
				"conditions": []any{
					map[string]any{"type": "Selected", "status": "True"},
					map[string]any{"type": "AllInjected", "status": "True"},
				},
				"experiment": map[string]any{
					"desiredPhase":     "Run",
					"containerRecords": []any{map[string]any{"id": "shop/checkout-pod-1/app", "phase": "Injected"}},
				},
			},
		},
	}
	if _, err := dynClient.Resource(gvr).Namespace("chaos-ops").Create(context.Background(), stress, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create stresschaos: %v", err)
	}
	if err := k8s.InitTestDynamicResourceCache(dynClient, []k8s.APIResource{
		{Group: "chaos-mesh.org", Version: "v1alpha1", Kind: "StressChaos", Name: "stresschaos", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	dc := k8s.GetDynamicResourceCache()
	if err := dc.EnsureWatching(gvr); err != nil || !dc.WaitForSync(gvr, 2*time.Second) {
		t.Fatalf("watch stresschaos: %v", err)
	}

	s := newAuthServer(auth.Config{Mode: "proxy"})

	query := func(allowed []string, canListChaos bool) (issuesapi.Response, string) {
		perms := &auth.UserPermissions{AllowedNamespaces: allowed}
		perms.SetCanI("list", "chaos-mesh.org", "stresschaos", "chaos-ops", canListChaos)
		s.seedUserPerms("pg-user", nil, perms)
		w := resourceIssuesRequest(t, s, "/api/issues?namespaces=shop")
		if w.Code != http.StatusOK {
			t.Fatalf("status %d (body %s)", w.Code, w.Body.String())
		}
		var resp issuesapi.Response
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return resp, w.Body.String()
	}

	// Caller scoped to "shop" only must not see chaos-ops experiment anywhere in body.
	respDeniedNS, bodyDeniedNS := query([]string{"shop"}, true)
	if respDeniedNS.ClusterContext != nil && respDeniedNS.ClusterContext.ActiveChaos != nil {
		t.Fatalf("shop-only caller got cross-namespace active_chaos: %+v", respDeniedNS.ClusterContext.ActiveChaos)
	}
	if strings.Contains(bodyDeniedNS, "mem-burn") || strings.Contains(bodyDeniedNS, "chaos-ops") {
		t.Fatalf("chaos-ops experiment leaked to shop-only caller: %s", bodyDeniedNS)
	}

	// Caller with namespace access to chaos-ops but without list on stresschaos.chaos-mesh.org must not see it.
	respDeniedRBAC, bodyDeniedRBAC := query([]string{"shop", "chaos-ops"}, false)
	if respDeniedRBAC.ClusterContext != nil && respDeniedRBAC.ClusterContext.ActiveChaos != nil {
		t.Fatalf("caller without stresschaos RBAC got active_chaos: %+v", respDeniedRBAC.ClusterContext.ActiveChaos)
	}
	if strings.Contains(bodyDeniedRBAC, "mem-burn") {
		t.Fatalf("stresschaos leaked without list RBAC: %s", bodyDeniedRBAC)
	}

	// Caller with namespace access + stresschaos list sees both cluster_context.active_chaos and the per-issue fact.
	respOK, _ := query([]string{"shop", "chaos-ops"}, true)
	if respOK.ClusterContext == nil || respOK.ClusterContext.ActiveChaos == nil || len(respOK.ClusterContext.ActiveChaos.Experiments) != 1 {
		t.Fatalf("authorized caller missing cluster_context.active_chaos: %+v", respOK.ClusterContext)
	}
	foundFact := false
	for _, iss := range respOK.Issues {
		if iss.DiagnosticContext == nil {
			continue
		}
		for _, f := range iss.DiagnosticContext.Facts {
			if f.Type == "active_chaos_experiment" && strings.Contains(f.Message, "chaos-ops/mem-burn") {
				foundFact = true
			}
		}
	}
	if !foundFact {
		t.Fatalf("authorized caller missing active_chaos_experiment diagnostic fact on checkout issue: %+v", respOK.Issues)
	}

	// Per-resource endpoint (?coverage=1) also surfaces active_chaos for the drawer, gated by caller RBAC.
	permsOK := &auth.UserPermissions{AllowedNamespaces: []string{"shop", "chaos-ops"}}
	permsOK.SetCanI("get", "apps", "replicasets", "shop", true)
	permsOK.SetCanI("list", "chaos-mesh.org", "stresschaos", "chaos-ops", true)
	s.seedUserPerms("pg-user", nil, permsOK)
	wRes := resourceIssuesRequest(t, s, "/api/issues/resource/Deployment/shop/checkout?coverage=1")
	if wRes.Code != http.StatusOK {
		t.Fatalf("resource issues status %d (body %s)", wRes.Code, wRes.Body.String())
	}
	var resResp ResourceIssuesResponse
	if err := json.Unmarshal(wRes.Body.Bytes(), &resResp); err != nil {
		t.Fatalf("decode resource issues: %v", err)
	}
	if resResp.ActiveChaos == nil || len(resResp.ActiveChaos.Experiments) != 1 || resResp.ActiveChaos.Experiments[0].Ref.Name != "mem-burn" || resResp.ActiveChaos.Experiments[0].State != issuesapi.ChaosStateInjecting {
		t.Fatalf("authorized resource issues active_chaos = %+v, want mem-burn injecting", resResp.ActiveChaos)
	}

	permsNoChaos := &auth.UserPermissions{AllowedNamespaces: []string{"shop"}}
	s.seedUserPerms("pg-user", nil, permsNoChaos)
	wDenied := resourceIssuesRequest(t, s, "/api/issues/resource/Deployment/shop/checkout?coverage=1")
	if wDenied.Code != http.StatusOK {
		t.Fatalf("denied resource issues status %d", wDenied.Code)
	}
	if strings.Contains(wDenied.Body.String(), "mem-burn") {
		t.Fatalf("resource issues leaked cross-namespace chaos experiment: %s", wDenied.Body.String())
	}

	// Dedicated lightweight drawer endpoint (/chaos) enforces the same subject + chaos RBAC.
	chaosRequest := func(path string) *httptest.ResponseRecorder {
		router := chi.NewRouter()
		router.Get("/api/issues/resource/{kind}/{namespace}/{name}/chaos", s.handleResourceActiveChaos)
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "pg-user"}))
		router.ServeHTTP(w, req)
		return w
	}

	s.seedUserPerms("pg-user", nil, permsOK)
	wChaosOK := chaosRequest("/api/issues/resource/Deployment/shop/checkout/chaos?group=apps")
	if wChaosOK.Code != http.StatusOK {
		t.Fatalf("resource chaos status %d (body %s)", wChaosOK.Code, wChaosOK.Body.String())
	}
	var chaosResp ResourceActiveChaosResponse
	if err := json.Unmarshal(wChaosOK.Body.Bytes(), &chaosResp); err != nil {
		t.Fatalf("decode resource chaos: %v", err)
	}
	if chaosResp.ActiveChaos == nil || len(chaosResp.ActiveChaos.Experiments) != 1 || chaosResp.ActiveChaos.Experiments[0].Ref.Name != "mem-burn" {
		t.Fatalf("authorized /chaos = %+v, want mem-burn", chaosResp.ActiveChaos)
	}

	s.seedUserPerms("pg-user", nil, permsNoChaos)
	wChaosDeniedNS := chaosRequest("/api/issues/resource/Deployment/shop/checkout/chaos?group=apps")
	if wChaosDeniedNS.Code != http.StatusOK || strings.Contains(wChaosDeniedNS.Body.String(), "mem-burn") {
		t.Fatalf("restricted /chaos leaked or failed: status=%d body=%s", wChaosDeniedNS.Code, wChaosDeniedNS.Body.String())
	}

	permsNoShop := &auth.UserPermissions{AllowedNamespaces: []string{"other"}}
	s.seedUserPerms("pg-user", nil, permsNoShop)
	wChaosForbidden := chaosRequest("/api/issues/resource/Deployment/shop/checkout/chaos?group=apps")
	if wChaosForbidden.Code != http.StatusForbidden {
		t.Fatalf("unauthorized subject /chaos status = %d, want 403", wChaosForbidden.Code)
	}
}
