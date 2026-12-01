package facts

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/ownership/cachesource"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

func TestReaderWithRealCachesourceInformersAndIndexes(t *testing.T) {
	scaledObjectGVR := schema.GroupVersionResource{Group: "keda.sh", Version: "v1alpha1", Resource: "scaledobjects"}
	argoAppGVR := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	fluxKSGVR := schema.GroupVersionResource{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"}

	depArgo := makeDeployment("prod", "web", "uid-web", map[string]string{"argocd.argoproj.io/tracking-id": "web-app:apps/Deployment:prod/web"}, nil)
	depFlux := makeDeployment("prod", "worker", "uid-worker", nil, nil)
	depPlain := makeDeployment("prod", "plain", "uid-plain", nil, nil)
	hpaWeb := makeHPA("prod", "web-hpa", "apps/v1", "Deployment", "web")
	kedaWorker := makeScaledObject("prod", "worker-keda", "", "", "worker")

	argoApp := makeArgoApp("argocd", "web-app", map[string]any{"selfHeal": true, "prune": true})
	argoApp.Object["status"] = map[string]any{
		"reconciledAt": "2026-11-29T12:00:00Z",
		"resources":    []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "web", "version": "v1"}},
	}
	fluxKS := makeFluxKustomization("flux-system", "workers", true, false)
	fluxKS.Object["status"] = map[string]any{
		"inventory": map[string]any{"entries": []any{map[string]any{"id": "prod_worker_apps_Deployment", "v": "v1"}}},
	}

	typedClient := fake.NewClientset(depArgo, depFlux, depPlain, hpaWeb)
	typedClient.Discovery().(*fakediscovery.FakeDiscovery).Resources = []*metav1.APIResourceList{
		{GroupVersion: "apps/v1", APIResources: []metav1.APIResource{{Name: "deployments", Kind: "Deployment", Namespaced: true, Verbs: gcVerbs}}},
		{GroupVersion: "autoscaling/v2", APIResources: []metav1.APIResource{{Name: "horizontalpodautoscalers", Kind: "HorizontalPodAutoscaler", Namespaced: true, Verbs: gcVerbs}}},
		{GroupVersion: "keda.sh/v1alpha1", APIResources: []metav1.APIResource{{Name: "scaledobjects", Kind: "ScaledObject", Namespaced: true, Verbs: gcVerbs}}},
		{GroupVersion: "argoproj.io/v1alpha1", APIResources: []metav1.APIResource{{Name: "applications", Kind: "Application", Namespaced: true, Verbs: gcVerbs}}},
		{GroupVersion: "kustomize.toolkit.fluxcd.io/v1", APIResources: []metav1.APIResource{{Name: "kustomizations", Kind: "Kustomization", Namespaced: true, Verbs: gcVerbs}}},
	}
	disc, err := k8score.NewResourceDiscovery(typedClient.Discovery())
	if err != nil {
		t.Fatalf("NewResourceDiscovery: %v", err)
	}
	typedCache, err := k8score.NewResourceCache(k8score.CacheConfig{
		Client:        typedClient,
		ResourceTypes: map[string]bool{k8score.Deployments: true, k8score.HorizontalPodAutoscalers: true},
	})
	if err != nil {
		t.Fatalf("NewResourceCache: %v", err)
	}
	t.Cleanup(typedCache.Stop)

	dynClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{scaledObjectGVR: "ScaledObjectList", argoAppGVR: "ApplicationList", fluxKSGVR: "KustomizationList"},
		kedaWorker, argoApp, fluxKS,
	)
	dynCache, err := k8score.NewDynamicResourceCache(k8score.DynamicCacheConfig{DynamicClient: dynClient, Discovery: disc})
	if err != nil {
		t.Fatalf("NewDynamicResourceCache: %v", err)
	}
	t.Cleanup(dynCache.Stop)

	caches := cachesource.Caches{Typed: typedCache, Dynamic: dynCache, Discovery: disc}
	src := cachesource.New(func() cachesource.Caches { return caches })
	r := &Reader{openSession: func(context.Context) (ownership.ReadSession, error) { return src.Begin() }}

	// Before dynamic watches start, plain Deployment must report incomplete (not falsely absent).
	preRes := r.Read(context.Background(), Request{Scope: scopeScale, Target: resourceid.NewRef("apps", "Deployment", "prod", "plain"), Object: depPlain})
	if preRes.Autoscaler.Reason != readreason.RadarKindNotCollected || preRes.GitOps.Reason != readreason.RadarKindNotCollected {
		t.Fatalf("before dynamic watches: res = (autoscaler=%+v, gitops=%+v), want radar_kind_not_collected", preRes.Autoscaler, preRes.GitOps)
	}

	for _, gvr := range []schema.GroupVersionResource{scaledObjectGVR, argoAppGVR, fluxKSGVR} {
		if err := dynCache.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching(%v): %v", gvr, err)
		}
		if !dynCache.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("WaitForSync(%v) timed out", gvr)
		}
	}

	// 1. Deployment with HPA + Argo CD Application.
	webRes := r.Read(context.Background(), Request{Scope: scopeScale, Target: resourceid.NewRef("apps", "Deployment", "prod", "web"), Object: depArgo})
	if !webRes.Autoscaler.Present() || webRes.Autoscaler.Value.Controllers[0].Name != "web-hpa" {
		t.Fatalf("web Autoscaler = %+v, want web-hpa", webRes.Autoscaler)
	}
	if !webRes.GitOps.Present() || len(webRes.GitOps.Value.Controllers) != 1 {
		t.Fatalf("web GitOps = %+v, want known controller", webRes.GitOps)
	}
	if c := webRes.GitOps.Value.Controllers[0]; c.Ref.Group != "argoproj.io" || c.Ref.Kind != "Application" || c.Ref.Name != "web-app" || !*c.Policy.SelfHeal || !*c.Policy.Prune {
		t.Fatalf("web Argo controller = %+v", c)
	}

	// 2. Deployment with KEDA ScaledObject + Flux Kustomization.
	workerRes := r.Read(context.Background(), Request{Scope: scopeScale, Target: resourceid.NewRef("apps", "Deployment", "prod", "worker"), Object: depFlux})
	if !workerRes.Autoscaler.Present() || workerRes.Autoscaler.Value.Controllers[0].GroupKind() != kindScaledObject {
		t.Fatalf("worker Autoscaler = %+v, want KEDA ScaledObject", workerRes.Autoscaler)
	}
	if !workerRes.GitOps.Present() || len(workerRes.GitOps.Value.Controllers) != 1 {
		t.Fatalf("worker GitOps = %+v, want known controller", workerRes.GitOps)
	}
	if c := workerRes.GitOps.Value.Controllers[0]; c.Ref.Group != "kustomize.toolkit.fluxcd.io" || c.Ref.Kind != "Kustomization" || c.Ref.Name != "workers" || !*c.Policy.SelfHeal || !*c.Policy.Prune {
		t.Fatalf("worker Flux controller = %+v", c)
	}

	// 3. Plain Deployment with synced caches proves verified absent for both facts.
	plainRes := r.Read(context.Background(), Request{Scope: scopeScale, Target: resourceid.NewRef("apps", "Deployment", "prod", "plain"), Object: depPlain})
	if !plainRes.Autoscaler.Absent() || !plainRes.GitOps.Absent() {
		t.Fatalf("plain = (autoscaler=%+v, gitops=%+v), want both known absent", plainRes.Autoscaler, plainRes.GitOps)
	}

	// 4. Denied caller on real caches gets incomplete/user_forbidden without leaking controllers.
	denied := exactAccessFn(func(group, resource, namespace, verb string) (bool, bool) {
		return group == "apps" && resource == "deployments" && namespace == "prod" && verb == "get", true
	})
	deniedRes := r.Read(context.Background(), Request{Scope: scopeScale, Target: resourceid.NewRef("apps", "Deployment", "prod", "web"), Object: depArgo, Access: denied})
	if deniedRes.Autoscaler.Reason != readreason.UserForbidden || deniedRes.GitOps.Reason != readreason.UserForbidden {
		t.Fatalf("denied = (autoscaler=%+v, gitops=%+v), want user_forbidden", deniedRes.Autoscaler, deniedRes.GitOps)
	}
}
