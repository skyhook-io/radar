package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/architecture"
)

func TestArchPodReadScope_RequiresBothListAndGet(t *testing.T) {
	env := newAuthTestServer(t)

	// User with ONLY list pods (no get pods) must be denied pod-derived signals.
	listOnly := &auth.UserPermissions{AllowedNamespaces: []string{"app"}}
	listOnly.SetCanI("list", "", "pods", "app", true)
	listOnly.SetCanI("get", "", "pods", "app", false)
	env.srv.seedUserPerms("list-only", nil, listOnly)

	req := httptest.NewRequest("GET", "/api/architecture?namespaces=app&signals=1", nil)
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "list-only"}))
	cw, readable := env.srv.archPodReadScope(req, []string{"app"})
	if cw || len(readable) != 0 {
		t.Fatalf("list-only user must not pass archPodReadScope: clusterWide=%v readable=%v", cw, readable)
	}

	// User with both list + get pods in ns "a" only (denied in "b").
	partial := &auth.UserPermissions{AllowedNamespaces: []string{"a", "b"}}
	partial.SetCanI("list", "", "pods", "a", true)
	partial.SetCanI("get", "", "pods", "a", true)
	partial.SetCanI("list", "", "pods", "b", true)
	partial.SetCanI("get", "", "pods", "b", false)
	env.srv.seedUserPerms("partial", nil, partial)

	req2 := httptest.NewRequest("GET", "/api/architecture?namespaces=a,b&signals=1", nil)
	req2 = req2.WithContext(auth.ContextWithUser(req2.Context(), &auth.User{Username: "partial"}))
	cw2, readable2 := env.srv.archPodReadScope(req2, []string{"a", "b"})
	if cw2 || len(readable2) != 1 || readable2[0] != "a" {
		t.Fatalf("expected only namespace 'a' authorized, got clusterWide=%v readable=%v", cw2, readable2)
	}
}

func TestOverlayArchitectureSignals_RBACIsolationHistoricalPodsAndCacheImmutability(t *testing.T) {
	rsUID := types.UID("rs-api-uid-1")
	finishedJobUID := types.UID("job-cj-finished-uid")
	activeJobUID := types.UID("job-cj-active-uid")

	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "shop", UID: "dep-api-uid"},
		Spec: appsv1.DeploymentSpec{
			Replicas: int32Ptr(1),
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "api"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "api"}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "api", Image: "acme/api:v1"}},
				},
			},
		},
		Status: appsv1.DeploymentStatus{ReadyReplicas: 1},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "api-abc",
			Namespace: "shop",
			UID:       rsUID,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "api",
				UID:        dep.UID,
				Controller: boolPtr(true),
			}},
		},
	}
	// Live privileged running pod for api.
	livePod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "api-live",
			Namespace: "shop",
			Labels:    map[string]string{"app": "api"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "ReplicaSet",
				Name:       "api-abc",
				UID:        rsUID,
				Controller: boolPtr(true),
			}},
		},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{
				Name:            "init-priv",
				Image:           "busybox",
				SecurityContext: &corev1.SecurityContext{Privileged: boolPtr(true)},
			}},
			Containers: []corev1.Container{{Name: "api", Image: "acme/api:v1"}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			Conditions: []corev1.PodCondition{{
				Type:   corev1.PodReady,
				Status: corev1.ConditionTrue,
			}},
		},
	}
	// Evicted / historical Failed pod on the SAME healthy Deployment — MUST NOT count as unhealthy!
	evictedPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "api-evicted",
			Namespace: "shop",
			Labels:    map[string]string{"app": "api"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "ReplicaSet",
				Name:       "api-abc",
				UID:        rsUID,
				Controller: boolPtr(true),
			}},
		},
		Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "api", Image: "acme/api:v1"}}},
		Status: corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted"},
	}

	cj := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly-sync", Namespace: "shop", UID: "cj-uid"},
		Spec: batchv1.CronJobSpec{
			Schedule: "0 * * * *",
			JobTemplate: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "sync", Image: "acme/sync:v1"}}},
					},
				},
			},
		},
	}
	finishedJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nightly-sync-old",
			Namespace: "shop",
			UID:       finishedJobUID,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "batch/v1",
				Kind:       "CronJob",
				Name:       "nightly-sync",
				UID:        cj.UID,
				Controller: boolPtr(true),
			}},
		},
		Status: batchv1.JobStatus{Active: 0, Failed: 1},
	}
	activeJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nightly-sync-now",
			Namespace: "shop",
			UID:       activeJobUID,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "batch/v1",
				Kind:       "CronJob",
				Name:       "nightly-sync",
				UID:        cj.UID,
				Controller: boolPtr(true),
			}},
		},
		Status: batchv1.JobStatus{Active: 1, Failed: 1},
	}
	oldCJFailedPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nightly-sync-old-pod",
			Namespace: "shop",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "batch/v1",
				Kind:       "Job",
				Name:       finishedJob.Name,
				UID:        finishedJobUID,
				Controller: boolPtr(true),
			}},
		},
		Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "sync", Image: "acme/sync:v1"}}},
		Status: corev1.PodStatus{Phase: corev1.PodFailed},
	}
	activeCJFailedPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nightly-sync-now-pod",
			Namespace: "shop",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "batch/v1",
				Kind:       "Job",
				Name:       activeJob.Name,
				UID:        activeJobUID,
				Controller: boolPtr(true),
			}},
		},
		Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "sync", Image: "acme/sync:v1"}}},
		Status: corev1.PodStatus{Phase: corev1.PodFailed},
	}

	np := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "allow-api", Namespace: "shop"},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"app": "api"}},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
		},
	}

	// Stale ReplicaSet + Pod from a PREVIOUS deleted Deployment with the same name ("api")
	// and a DIFFERENT owner UID — must NOT contaminate the live replacement Deployment!
	staleRSUID := types.UID("rs-stale-old-dep")
	staleRS := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "api-stale",
			Namespace: "shop",
			UID:       staleRSUID,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "api",
				UID:        "dep-old-deleted-uid",
				Controller: boolPtr(true),
			}},
		},
	}
	staleCrashPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "api-stale-crash",
			Namespace: "shop",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "ReplicaSet",
				Name:       "api-stale",
				UID:        staleRSUID,
				Controller: boolPtr(true),
			}},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "api", Image: "acme/api:v0"}}},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:  "api",
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
			}},
		},
	}

	useTestResourceCache(t, fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shop"}},
		dep, rs, livePod, evictedPod, staleRS, staleCrashPod,
		cj, finishedJob, activeJob, oldCJFailedPod, activeCJFailedPod,
		np,
	))
	conn := k8s.Current()
	cache := conn.ResourceCache()

	// 1. MCP / base Structure build MUST NOT attach Signals or SignalsIncluded.
	baseGraph, err := BuildArchitectureGraph(context.Background(), conn, []string{"shop"}, false, 0, nil, false)
	if err != nil {
		t.Fatalf("BuildArchitectureGraph failed: %v", err)
	}
	if baseGraph.Coverage != nil && baseGraph.Coverage.SignalsIncluded {
		t.Fatalf("base/MCP graph must never have SignalsIncluded=true")
	}
	for _, n := range baseGraph.Nodes {
		if n.Signals != nil {
			t.Fatalf("base/MCP graph must never carry Signals on node %s: %+v", n.Name, n.Signals)
		}
	}

	// 2. Authorized user receives Signals on a shallow copy WITHOUT mutating baseGraph.
	authGraph := overlayArchitectureSignals(context.Background(), conn, cache, baseGraph, []string{"shop"}, archSignalOpts{
		enabled:          true,
		podsNamespaces:   []string{"shop"},
		netPolNamespaces: []string{"shop"},
	})
	if authGraph.Coverage == nil || !authGraph.Coverage.SignalsIncluded || !authGraph.Coverage.PodsComplete || !authGraph.Coverage.NetworkPoliciesComplete {
		t.Fatalf("expected complete signals coverage for authorized caller, got %+v", authGraph.Coverage)
	}
	var sawAPI, sawCJ bool
	for _, n := range authGraph.Nodes {
		switch n.Name {
		case "api":
			sawAPI = true
			if n.Signals == nil || !n.Signals.Privileged || n.Signals.UnhealthyPods != 0 {
				t.Fatalf("expected api Privileged=true (via initContainer) and UnhealthyPods=0 (evicted skipped), got %+v", n.Signals)
			}
			if n.Signals.NetworkPolicy == nil || !n.Signals.NetworkPolicy.IngressIsolated || len(n.Signals.NetworkPolicy.PolicyNames) != 1 || n.Signals.NetworkPolicy.PolicyNames[0] != "allow-api" {
				t.Fatalf("expected api selected by allow-api NetworkPolicy, got %+v", n.Signals.NetworkPolicy)
			}
		case "nightly-sync":
			sawCJ = true
			// Only the activeJob's failed pod counts (1), NOT the finished historical Job's failed pod!
			if n.Signals == nil || n.Signals.UnhealthyPods != 1 {
				t.Fatalf("expected nightly-sync UnhealthyPods=1 (active job only, historical finished skipped), got %+v", n.Signals)
			}
		}
	}
	if !sawAPI || !sawCJ {
		t.Fatalf("expected both api and nightly-sync nodes in graph, sawAPI=%v sawCJ=%v", sawAPI, sawCJ)
	}

	// Confirm baseGraph was NEVER mutated by authGraph overlay!
	for _, n := range baseGraph.Nodes {
		if n.Signals != nil {
			t.Fatalf("cached baseGraph node %s was mutated by overlay: %+v", n.Name, n.Signals)
		}
	}

	// 3. Subsequent caller DENIED pod reads (even if granted NetworkPolicy reads) gets ZERO pod/policy signals.
	deniedGraph := overlayArchitectureSignals(context.Background(), conn, cache, baseGraph, []string{"shop"}, archSignalOpts{
		enabled:          true,
		podsNamespaces:   nil,
		netPolNamespaces: []string{"shop"},
	})
	if deniedGraph.Coverage == nil || !deniedGraph.Coverage.SignalsIncluded || deniedGraph.Coverage.PodsComplete || deniedGraph.Coverage.NetworkPoliciesComplete {
		t.Fatalf("expected PodsComplete=false and NetworkPoliciesComplete=false for pod-denied caller, got %+v", deniedGraph.Coverage)
	}
	for _, n := range deniedGraph.Nodes {
		if n.Signals != nil && (n.Signals.Privileged || n.Signals.HostNetwork || n.Signals.NetworkPolicy != nil || n.Signals.UnhealthyPods > 0) {
			t.Fatalf("pod-denied caller leaked pod/policy signals on %s: %+v", n.Name, n.Signals)
		}
	}

	// 4. Canceled context must NEVER mark PodsComplete or NetworkPoliciesComplete true.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	canceledGraph := overlayArchitectureSignals(canceledCtx, conn, cache, baseGraph, []string{"shop"}, archSignalOpts{
		enabled:          true,
		podsNamespaces:   []string{"shop"},
		netPolNamespaces: []string{"shop"},
	})
	if canceledGraph.Coverage.PodsComplete || canceledGraph.Coverage.NetworkPoliciesComplete {
		t.Fatalf("canceled signal overlay must clear completeness flags, got %+v", canceledGraph.Coverage)
	}
}

func TestExtractGatewayRouteStatusAndRejected(t *testing.T) {
	makeRoute := func(gen int64, parents []any) *unstructured.Unstructured {
		return &unstructured.Unstructured{
			Object: map[string]any{
				"metadata": map[string]any{"name": "r", "namespace": "shop", "generation": gen},
				"status":   map[string]any{"parents": parents},
			},
		}
	}

	// Multi-Gateway: parent A accepts, parent B rejects -> unhealthy status, accepted=true, NOT rejected (still serves!).
	multi := makeRoute(2, []any{
		map[string]any{"conditions": []any{
			map[string]any{"type": "Accepted", "status": "True", "observedGeneration": int64(2)},
		}},
		map[string]any{"conditions": []any{
			map[string]any{"type": "Accepted", "status": "False", "observedGeneration": int64(2)},
		}},
	})
	if status, accepted, rejected := extractGatewayRouteStatusAndRejected(multi); status != "unhealthy" || !accepted || rejected {
		t.Fatalf("multi-gateway partial accept: got status=%q accepted=%v rejected=%v, want unhealthy/true/false", status, accepted, rejected)
	}

	// ResolvedRefs=False while Accepted=True -> unhealthy status, accepted=true, NOT rejected (valid sibling backends still serve!).
	badRef := makeRoute(2, []any{
		map[string]any{"conditions": []any{
			map[string]any{"type": "Accepted", "status": "True", "observedGeneration": int64(2)},
			map[string]any{"type": "ResolvedRefs", "status": "False", "observedGeneration": int64(2)},
		}},
	})
	if status, accepted, rejected := extractGatewayRouteStatusAndRejected(badRef); status != "unhealthy" || !accepted || rejected {
		t.Fatalf("ResolvedRefs=False with Accepted=True: got status=%q accepted=%v rejected=%v, want unhealthy/true/false", status, accepted, rejected)
	}

	// ResolvedRefs=False ONLY (no Accepted condition) -> unhealthy status, accepted=false, rejected=false (cannot clear sibling rejection).
	badRefOnly := makeRoute(2, []any{
		map[string]any{"conditions": []any{
			map[string]any{"type": "ResolvedRefs", "status": "False", "observedGeneration": int64(2)},
		}},
	})
	if status, accepted, rejected := extractGatewayRouteStatusAndRejected(badRefOnly); status != "unhealthy" || accepted || rejected {
		t.Fatalf("ResolvedRefs=False alone: got status=%q accepted=%v rejected=%v, want unhealthy/false/false", status, accepted, rejected)
	}

	// All parents Accepted=False -> unhealthy, accepted=false, rejected=true.
	allRejected := makeRoute(2, []any{
		map[string]any{"conditions": []any{
			map[string]any{"type": "Accepted", "status": "False", "observedGeneration": int64(2)},
		}},
	})
	if status, accepted, rejected := extractGatewayRouteStatusAndRejected(allRejected); status != "unhealthy" || accepted || !rejected {
		t.Fatalf("all parents rejected: got status=%q accepted=%v rejected=%v, want unhealthy/false/true", status, accepted, rejected)
	}

	// Stale generation Accepted=False ignored when current generation has Accepted=True.
	stale := makeRoute(3, []any{
		map[string]any{"conditions": []any{
			map[string]any{"type": "Accepted", "status": "False", "observedGeneration": int64(2)},
			map[string]any{"type": "Accepted", "status": "True", "observedGeneration": int64(3)},
		}},
	})
	if status, accepted, rejected := extractGatewayRouteStatusAndRejected(stale); status != "healthy" || !accepted || rejected {
		t.Fatalf("stale generation condition should be ignored: got status=%q accepted=%v rejected=%v, want healthy/true/false", status, accepted, rejected)
	}

	// Missing or zero observedGeneration when metadata.generation > 0 cannot prove Accepted or Rejected.
	missingGen := makeRoute(2, []any{
		map[string]any{"conditions": []any{
			map[string]any{"type": "Accepted", "status": "True"},
		}},
	})
	if status, accepted, rejected := extractGatewayRouteStatusAndRejected(missingGen); status != "" || accepted || rejected {
		t.Fatalf("missing observedGeneration should not prove acceptance: got status=%q accepted=%v rejected=%v, want \"\"/false/false", status, accepted, rejected)
	}
}

func TestReadyConditionStatusAndConvertContainerEnvFrom(t *testing.T) {
	// Elasticsearch ECK: health=yellow overrides phase=Ready.
	esYellow := &unstructured.Unstructured{
		Object: map[string]any{
			"status": map[string]any{"phase": "Ready", "health": "yellow"},
		},
	}
	if got := readyConditionStatus(esYellow); got != "degraded" {
		t.Fatalf("expected ECK health=yellow to yield degraded, got %q", got)
	}

	// RabbitmqCluster: ClusterAvailable=True + AllReplicasReady=False -> degraded (must not report healthy!).
	rmqPartial := &unstructured.Unstructured{
		Object: map[string]any{
			"status": map[string]any{
				"conditions": []any{
					map[string]any{"type": "ClusterAvailable", "status": "True"},
					map[string]any{"type": "AllReplicasReady", "status": "False"},
				},
			},
		},
	}
	if got := readyConditionStatus(rmqPartial); got != "degraded" {
		t.Fatalf("expected RabbitmqCluster ClusterAvailable=True + AllReplicasReady=False to yield degraded, got %q", got)
	}

	// RabbitmqCluster: AllReplicasReady=True condition -> healthy.
	rmq := &unstructured.Unstructured{
		Object: map[string]any{
			"status": map[string]any{
				"conditions": []any{
					map[string]any{"type": "AllReplicasReady", "status": "True"},
				},
			},
		},
	}
	if got := readyConditionStatus(rmq); got != "healthy" {
		t.Fatalf("expected RabbitmqCluster AllReplicasReady=True to yield healthy, got %q", got)
	}

	// Knative Broker: Ready=False -> degraded.
	broker := &unstructured.Unstructured{
		Object: map[string]any{
			"status": map[string]any{
				"conditions": []any{
					map[string]any{"type": "Ready", "status": "False"},
				},
			},
		},
	}
	if got := readyConditionStatus(broker); got != "degraded" {
		t.Fatalf("expected Broker Ready=False to yield degraded, got %q", got)
	}

	// extractExternalSecretOutputKeys: honors creationPolicy=None and template Replace vs Merge semantics.
	esNone := &unstructured.Unstructured{
		Object: map[string]any{
			"metadata": map[string]any{"name": "noop"},
			"spec": map[string]any{
				"target": map[string]any{"creationPolicy": "None"},
				"data":   []any{map[string]any{"secretKey": "OPENAI_API_KEY"}},
			},
		},
	}
	if _, _, ok := extractExternalSecretOutputKeys(esNone); ok {
		t.Fatalf("creationPolicy=None ExternalSecret must be skipped")
	}

	esReplace := &unstructured.Unstructured{
		Object: map[string]any{
			"metadata": map[string]any{"name": "templated"},
			"spec": map[string]any{
				"target": map[string]any{
					"name": "app-cfg",
					"template": map[string]any{
						"data": map[string]any{"config.json": `{"key":"{{ .OPENAI_API_KEY }}"}`},
					},
				},
				"data": []any{map[string]any{"secretKey": "OPENAI_API_KEY"}},
			},
		},
	}
	if target, keys, ok := extractExternalSecretOutputKeys(esReplace); !ok || target != "app-cfg" || len(keys) != 1 || keys[0] != "config.json" {
		t.Fatalf("template Replace should emit only template output keys, got target=%q keys=%v ok=%v", target, keys, ok)
	}

	esMerge := &unstructured.Unstructured{
		Object: map[string]any{
			"metadata": map[string]any{"name": "merged"},
			"spec": map[string]any{
				"target": map[string]any{
					"template": map[string]any{
						"mergePolicy": "Merge",
						"data":        map[string]any{"EXTRA": "1"},
					},
				},
				"data": []any{map[string]any{"secretKey": "S3_BUCKET"}},
			},
		},
	}
	if target, keys, ok := extractExternalSecretOutputKeys(esMerge); !ok || target != "merged" || len(keys) != 2 {
		t.Fatalf("template Merge should emit both template and spec.data keys, got target=%q keys=%v ok=%v", target, keys, ok)
	}

	esMetaOnly := &unstructured.Unstructured{
		Object: map[string]any{
			"metadata": map[string]any{"name": "labeled"},
			"spec": map[string]any{
				"target": map[string]any{
					"template": map[string]any{
						"type": "Opaque",
						"metadata": map[string]any{
							"labels": map[string]any{"app": "api"},
						},
					},
				},
				"data": []any{map[string]any{"secretKey": "OPENAI_API_KEY"}},
			},
		},
	}
	if target, keys, ok := extractExternalSecretOutputKeys(esMetaOnly); !ok || target != "labeled" || len(keys) != 1 || keys[0] != "OPENAI_API_KEY" {
		t.Fatalf("metadata-only template must preserve spec.data keys, got target=%q keys=%v ok=%v", target, keys, ok)
	}

	// knativeServingRevisionServices extracts active <rev>-private services and skips 0% and omitted-percent tagged candidates.
	ksvc := &unstructured.Unstructured{
		Object: map[string]any{
			"metadata": map[string]any{"name": "greeter", "namespace": "events"},
			"status": map[string]any{
				"traffic": []any{
					map[string]any{"revisionName": "greeter-00001", "percent": int64(100)},
					map[string]any{"revisionName": "greeter-00002", "percent": int64(0)},
					map[string]any{"revisionName": "greeter-00003", "tag": "candidate"},
				},
			},
		},
	}
	if revs := knativeServingRevisionServices(ksvc); len(revs) != 1 || revs[0] != "greeter-00001-private" {
		t.Fatalf("expected only 100%%-traffic greeter-00001-private (skipping 0%% and omitted-percent candidates), got %v", revs)
	}

	// convertContainer preserves EnvFrom prefixes for both ConfigMaps and Secrets.
	ci := convertContainer(corev1.Container{
		Name:  "api",
		Image: "acme/api:v1",
		EnvFrom: []corev1.EnvFromSource{
			{
				Prefix:       "AWS_",
				ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "aws-cfg"}},
			},
			{
				Prefix:    "EXT_",
				SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "eso-creds"}},
			},
		},
	}, false)
	if len(ci.EnvFromConfigMaps) != 1 || ci.EnvFromConfigMaps[0].Name != "aws-cfg" || ci.EnvFromConfigMaps[0].Prefix != "AWS_" {
		t.Fatalf("unexpected EnvFromConfigMaps: %+v", ci.EnvFromConfigMaps)
	}
	if len(ci.EnvFromSecrets) != 1 || ci.EnvFromSecrets[0].Name != "eso-creds" || ci.EnvFromSecrets[0].Prefix != "EXT_" {
		t.Fatalf("unexpected EnvFromSecrets: %+v", ci.EnvFromSecrets)
	}
}

func TestWriteArchitectureJSON_ETagAnd304(t *testing.T) {
	srv := &Server{}
	g1 := &architecture.Graph{
		Nodes: []architecture.Node{
			{ID: "wl/shop/Deployment/api", Name: "api", Namespace: "shop", Kind: "Deployment", Layer: architecture.LayerService, Status: "healthy"},
		},
		GeneratedAt: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC),
	}

	// 1. Initial 200 OK sets ETag, private Cache-Control, and connection/auth Vary.
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodGet, "/api/architecture", nil)
	srv.writeArchitectureJSON(rec1, req1, g1, "", nil)
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec1.Code)
	}
	etag1 := rec1.Header().Get("ETag")
	if !strings.HasPrefix(etag1, `W/"arch-`) {
		t.Fatalf("expected weak arch ETag, got %q", etag1)
	}
	if cc := rec1.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Fatalf("expected Cache-Control private, no-cache, got %q", cc)
	}
	if vary := rec1.Header().Get("Vary"); !strings.Contains(vary, "X-Radar-Connection") {
		t.Fatalf("expected Vary to include X-Radar-Connection, got %q", vary)
	}
	if rec1.Body.Len() == 0 {
		t.Fatalf("expected JSON body on 200 OK")
	}

	// 2. Identical snapshot with a later GeneratedAt produces the exact same ETag and 304 Not Modified.
	g2 := *g1
	g2.GeneratedAt = g1.GeneratedAt.Add(30 * time.Second)
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/architecture", nil)
	req2.Header.Set("If-None-Match", etag1)
	srv.writeArchitectureJSON(rec2, req2, &g2, "", nil)
	if rec2.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified for unchanged graph, got %d", rec2.Code)
	}
	if rec2.Body.Len() != 0 {
		t.Fatalf("expected empty body on 304 Not Modified, got %d bytes", rec2.Body.Len())
	}

	// Strong-quoted tag form in If-None-Match also matches under RFC 9110 weak comparison.
	recWeak := httptest.NewRecorder()
	reqWeak := httptest.NewRequest(http.MethodGet, "/api/architecture", nil)
	reqWeak.Header.Set("If-None-Match", `"other", `+strings.TrimPrefix(etag1, "W/"))
	srv.writeArchitectureJSON(recWeak, reqWeak, &g2, "", nil)
	if recWeak.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified for weak-equivalent If-None-Match, got %d", recWeak.Code)
	}

	// 3. Topology change yields a fresh ETag and 200 OK even when old If-None-Match is sent.
	g3 := *g1
	g3.Nodes = append(append([]architecture.Node(nil), g1.Nodes...), architecture.Node{
		ID: "wl/shop/Deployment/db", Name: "db", Namespace: "shop", Kind: "Deployment", Layer: architecture.LayerData, Status: "healthy",
	})
	rec3 := httptest.NewRecorder()
	req3 := httptest.NewRequest(http.MethodGet, "/api/architecture", nil)
	req3.Header.Set("If-None-Match", etag1)
	srv.writeArchitectureJSON(rec3, req3, &g3, "", nil)
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected 200 OK when graph changed, got %d", rec3.Code)
	}
	if etag3 := rec3.Header().Get("ETag"); etag3 == "" || etag3 == etag1 {
		t.Fatalf("expected new ETag on topology change, got %q (prev %q)", etag3, etag1)
	}
}

func TestArchCollector_NoExactNamespaceAccessGVRs(t *testing.T) {
	// Guardrail: architecture_collectors.go must never read resources that Radar's
	// read policy gates behind RequiresExactNamespaceAccess (e.g. Secrets, Roles).
	collected := []schema.GroupVersionResource{
		{Group: "", Version: "v1", Resource: "configmaps"},
		{Group: "", Version: "v1", Resource: "services"},
		{Group: "apps", Version: "v1", Resource: "deployments"},
		{Group: "apps", Version: "v1", Resource: "statefulsets"},
		{Group: "apps", Version: "v1", Resource: "daemonsets"},
		{Group: "batch", Version: "v1", Resource: "cronjobs"},
		{Group: "batch", Version: "v1", Resource: "jobs"},
		{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"},
		{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies"},
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"},
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "grpcroutes"},
		{Group: "argoproj.io", Version: "v1alpha1", Resource: "rollouts"},
		{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"},
		{Group: "keda.sh", Version: "v1alpha1", Resource: "scaledobjects"},
		{Group: "external-secrets.io", Version: "v1", Resource: "externalsecrets"},
		{Group: "eventing.knative.dev", Version: "v1", Resource: "brokers"},
		{Group: "eventing.knative.dev", Version: "v1", Resource: "triggers"},
		{Group: "sources.knative.dev", Version: "v1", Resource: "sinkbindings"},
		{Group: "serving.knative.dev", Version: "v1", Resource: "services"},
	}
	for _, gvr := range collected {
		if k8s.RequiresExactNamespaceAccess(gvr) {
			t.Fatalf("architecture collector GVR %v requires exact namespace access; must be gated via ExactAccess or removed", gvr)
		}
	}
	if !k8s.RequiresExactNamespaceAccess(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "secrets"}) {
		t.Fatalf("sanity check failed: expected secrets to require exact namespace access")
	}
}

func TestQuantizeArchSince(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
	}{
		{"", 15 * time.Minute},
		{"invalid", 15 * time.Minute},
		{"2m", 5 * time.Minute},
		{"5m", 5 * time.Minute},
		{"10m", 15 * time.Minute},
		{"45m", time.Hour},
		{"3h", 6 * time.Hour},
		{"12h", 24 * time.Hour},
		{"48h", 24 * time.Hour},
	}
	for _, tc := range cases {
		if got := quantizeArchSince(tc.in); got != tc.want {
			t.Fatalf("quantizeArchSince(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}
