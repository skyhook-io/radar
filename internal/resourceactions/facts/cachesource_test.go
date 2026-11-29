package facts

import (
	"context"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/pkg/gitops"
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

	depArgo := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "web",
			UID:       "uid-web",
			Annotations: map[string]string{
				"argocd.argoproj.io/tracking-id": "web-app:apps/Deployment:prod/web",
			},
		},
	}
	depFlux := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "worker",
			UID:       "uid-worker",
		},
	}
	depPlain := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "plain",
			UID:       "uid-plain",
		},
	}
	minReplicas := int32(2)
	hpaWeb := &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "web-hpa", UID: "uid-hpa-web"},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "web",
			},
			MinReplicas: &minReplicas,
			MaxReplicas: 10,
		},
		Status: autoscalingv2.HorizontalPodAutoscalerStatus{CurrentReplicas: 3, DesiredReplicas: 3},
	}

	kedaWorker := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "keda.sh/v1alpha1",
		"kind":       "ScaledObject",
		"metadata":   map[string]any{"namespace": "prod", "name": "worker-keda", "uid": "uid-keda-worker"},
		"spec": map[string]any{
			"scaleTargetRef":  map[string]any{"name": "worker"},
			"minReplicaCount": int64(0),
			"maxReplicaCount": int64(12),
		},
	}}
	argoApp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata":   map[string]any{"namespace": "argocd", "name": "web-app", "uid": "uid-argo-web"},
		"spec": map[string]any{
			"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"},
			"syncPolicy":  map[string]any{"automated": map[string]any{"selfHeal": true, "prune": true}},
		},
		"status": map[string]any{
			"reconciledAt": "2026-11-29T12:00:00Z",
			"resources": []any{
				map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "web", "version": "v1"},
			},
		},
	}}
	fluxKS := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
		"kind":       "Kustomization",
		"metadata":   map[string]any{"namespace": "flux-system", "name": "workers", "uid": "uid-flux-workers"},
		"spec":       map[string]any{"prune": true, "suspend": false},
		"status": map[string]any{
			"inventory": map[string]any{
				"entries": []any{
					map[string]any{"id": "prod_worker_apps_Deployment", "v": "v1"},
				},
			},
		},
	}}

	typedClient := fake.NewClientset(depArgo, depFlux, depPlain, hpaWeb)
	typedClient.Discovery().(*fakediscovery.FakeDiscovery).Resources = []*metav1.APIResourceList{
		{GroupVersion: "apps/v1", APIResources: []metav1.APIResource{
			{Name: "deployments", Kind: "Deployment", Namespaced: true, Verbs: gcVerbs},
		}},
		{GroupVersion: "autoscaling/v2", APIResources: []metav1.APIResource{
			{Name: "horizontalpodautoscalers", Kind: "HorizontalPodAutoscaler", Namespaced: true, Verbs: gcVerbs},
		}},
		{GroupVersion: "keda.sh/v1alpha1", APIResources: []metav1.APIResource{
			{Name: "scaledobjects", Kind: "ScaledObject", Namespaced: true, Verbs: gcVerbs},
		}},
		{GroupVersion: "argoproj.io/v1alpha1", APIResources: []metav1.APIResource{
			{Name: "applications", Kind: "Application", Namespaced: true, Verbs: gcVerbs},
		}},
		{GroupVersion: "kustomize.toolkit.fluxcd.io/v1", APIResources: []metav1.APIResource{
			{Name: "kustomizations", Kind: "Kustomization", Namespaced: true, Verbs: gcVerbs},
		}},
	}
	disc, err := k8score.NewResourceDiscovery(typedClient.Discovery())
	if err != nil {
		t.Fatalf("NewResourceDiscovery: %v", err)
	}
	typedCache, err := k8score.NewResourceCache(k8score.CacheConfig{
		Client: typedClient,
		ResourceTypes: map[string]bool{
			k8score.Deployments:              true,
			k8score.HorizontalPodAutoscalers: true,
		},
	})
	if err != nil {
		t.Fatalf("NewResourceCache: %v", err)
	}
	t.Cleanup(typedCache.Stop)

	dynClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			scaledObjectGVR: "ScaledObjectList",
			argoAppGVR:      "ApplicationList",
			fluxKSGVR:       "KustomizationList",
		},
		kedaWorker, argoApp, fluxKS,
	)
	dynCache, err := k8score.NewDynamicResourceCache(k8score.DynamicCacheConfig{
		DynamicClient: dynClient,
		Discovery:     disc,
	})
	if err != nil {
		t.Fatalf("NewDynamicResourceCache: %v", err)
	}
	t.Cleanup(dynCache.Stop)

	caches := cachesource.Caches{Typed: typedCache, Dynamic: dynCache, Discovery: disc}
	src := cachesource.New(func() cachesource.Caches { return caches })
	r := NewReaderWithSession(func(context.Context) (ownership.ReadSession, error) {
		return src.Begin()
	}, nil)

	// Before dynamic watches start, served KEDA/Argo/Flux CRDs are unwatched:
	// plain Deployment must report incomplete (not falsely absent).
	preRes := r.Read(context.Background(), Request{
		ActionID: "apps/Deployment/scale",
		Target:   resourceid.NewRef("apps", "Deployment", "prod", "plain"),
		Object:   depPlain,
	})
	if preRes.Autoscaler == nil || preRes.Autoscaler.State != StateIncomplete || preRes.Autoscaler.Reason != readreason.RadarKindNotCollected {
		t.Fatalf("before KEDA watch: Autoscaler = %+v, want incomplete/radar_kind_not_collected", preRes.Autoscaler)
	}
	if preRes.GitOps == nil || preRes.GitOps.State != StateIncomplete || preRes.GitOps.Reason != readreason.RadarKindNotCollected {
		t.Fatalf("before GitOps watch: GitOps = %+v, want incomplete/radar_kind_not_collected", preRes.GitOps)
	}

	// Start and sync dynamic watches for KEDA, Argo CD, and Flux.
	for _, gvr := range []schema.GroupVersionResource{scaledObjectGVR, argoAppGVR, fluxKSGVR} {
		if err := dynCache.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching(%v): %v", gvr, err)
		}
		if !dynCache.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("WaitForSync(%v) timed out", gvr)
		}
	}

	// 1. Deployment with HPA + Argo CD Application.
	webRes := r.Read(context.Background(), Request{
		ActionID: "apps/Deployment/scale",
		Target:   resourceid.NewRef("apps", "Deployment", "prod", "web"),
		Object:   depArgo,
	})
	if !webRes.Autoscaler.Present() || len(webRes.Autoscaler.Value.Controllers) != 1 || webRes.Autoscaler.Value.Controllers[0].Name != "web-hpa" {
		t.Fatalf("web Autoscaler = %+v, want web-hpa", webRes.Autoscaler)
	}
	if !webRes.GitOps.Present() || webRes.GitOps.Value.Evidence != ownership.ManagerAgree || len(webRes.GitOps.Value.Controllers) != 1 {
		t.Fatalf("web GitOps = %+v, want known agree", webRes.GitOps)
	}
	if ctrl := webRes.GitOps.Value.Controllers[0]; ctrl.Tool != gitops.ToolArgoCD || ctrl.Name != "web-app" || !*ctrl.SelfHeal || !*ctrl.Prune {
		t.Fatalf("web Argo controller = %+v", ctrl)
	}

	// 2. Deployment with KEDA ScaledObject + Flux Kustomization.
	workerRes := r.Read(context.Background(), Request{
		ActionID: "apps/Deployment/scale",
		Target:   resourceid.NewRef("apps", "Deployment", "prod", "worker"),
		Object:   depFlux,
	})
	if !workerRes.Autoscaler.Present() || len(workerRes.Autoscaler.Value.Controllers) != 1 || workerRes.Autoscaler.Value.Controllers[0].Type != AutoscalerTypeKEDA {
		t.Fatalf("worker Autoscaler = %+v, want KEDA ScaledObject", workerRes.Autoscaler)
	}
	if !workerRes.GitOps.Present() || workerRes.GitOps.Value.Evidence != ownership.ManagerListed || len(workerRes.GitOps.Value.Controllers) != 1 {
		t.Fatalf("worker GitOps = %+v, want known listed Flux Kustomization", workerRes.GitOps)
	}
	if ctrl := workerRes.GitOps.Value.Controllers[0]; ctrl.Tool != gitops.ToolFluxCD || ctrl.Name != "workers" || !*ctrl.SelfHeal || !*ctrl.Prune {
		t.Fatalf("worker Flux controller = %+v", ctrl)
	}

	// 3. Plain Deployment with synced caches proves verified absent for both facts.
	plainRes := r.Read(context.Background(), Request{
		ActionID: "apps/Deployment/scale",
		Target:   resourceid.NewRef("apps", "Deployment", "prod", "plain"),
		Object:   depPlain,
	})
	if !plainRes.Autoscaler.Absent() {
		t.Fatalf("plain Autoscaler = %+v, want known absent", plainRes.Autoscaler)
	}
	if !plainRes.GitOps.Absent() {
		t.Fatalf("plain GitOps = %+v, want known absent", plainRes.GitOps)
	}

	// 4. Denied caller on real caches gets incomplete/user_forbidden without leaking web-hpa or web-app.
	denied := func(c *ownership.Catalog) ownership.Access {
		return NewExactAccess(c, func(group, resource, namespace, verb string) (bool, bool) {
			return group == "apps" && resource == "deployments" && namespace == "prod" && verb == "get", true
		})
	}
	deniedRes := r.Read(context.Background(), Request{
		ActionID: "apps/Deployment/scale",
		Target:   resourceid.NewRef("apps", "Deployment", "prod", "web"),
		Object:   depArgo,
		Access:   denied,
	})
	if deniedRes.Autoscaler.State != StateIncomplete || deniedRes.Autoscaler.Reason != readreason.UserForbidden {
		t.Fatalf("denied Autoscaler = %+v, want incomplete/user_forbidden", deniedRes.Autoscaler)
	}
	if deniedRes.GitOps.State != StateIncomplete || deniedRes.GitOps.Reason != readreason.UserForbidden {
		t.Fatalf("denied GitOps = %+v, want incomplete/user_forbidden", deniedRes.GitOps)
	}
}
