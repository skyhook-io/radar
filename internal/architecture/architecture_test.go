package architecture

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
)

func int32Ptr(v int32) *int32 { return &v }
func boolPtr(v bool) *bool    { return &v }

func useTestResourceCache(t testing.TB, client *fake.Clientset) {
	t.Helper()
	t.Cleanup(k8s.SwapResourceCacheForTest(nil))
	t.Cleanup(k8s.ResetResourceCache)
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("initialize test resource cache: %v", err)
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
	baseGraph, err := Build(context.Background(), conn, []string{"shop"}, false, 0, nil, false)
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
	authGraph := overlayArchitectureSignals(context.Background(), conn, cache, baseGraph, []string{"shop"}, SignalOptions{
		Enabled:          true,
		PodsNamespaces:   []string{"shop"},
		NetPolNamespaces: []string{"shop"},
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
	deniedGraph := overlayArchitectureSignals(context.Background(), conn, cache, baseGraph, []string{"shop"}, SignalOptions{
		Enabled:          true,
		PodsNamespaces:   nil,
		NetPolNamespaces: []string{"shop"},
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
	canceledGraph := overlayArchitectureSignals(canceledCtx, conn, cache, baseGraph, []string{"shop"}, SignalOptions{
		Enabled:          true,
		PodsNamespaces:   []string{"shop"},
		NetPolNamespaces: []string{"shop"},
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

func TestArchCollector_NoExactNamespaceAccessGVRs(t *testing.T) {
	// Boundary guardrail: listArchDynamic must refuse any resource gated behind
	// k8s.RequiresExactNamespaceAccess (e.g. Secrets) while allowing ordinary
	// architecture CRDs (e.g. KEDA ScaledObject).
	scaledGVR := schema.GroupVersionResource{Group: "keda.sh", Version: "v1alpha1", Resource: "scaledobjects"}
	secretGVR := schema.GroupVersionResource{Group: "", Version: "v1", Resource: "secrets"}

	scaledObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "keda.sh/v1alpha1",
		"kind":       "ScaledObject",
		"metadata":   map[string]any{"namespace": "shop", "name": "orders-scaler"},
	}}
	secretObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]any{"namespace": "shop", "name": "db-creds"},
	}}

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			scaledGVR: "ScaledObjectList",
			secretGVR: "SecretList",
		},
		scaledObj, secretObj,
	)
	resources := []k8s.APIResource{
		{Group: "keda.sh", Version: "v1alpha1", Kind: "ScaledObject", Name: "scaledobjects", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: "", Version: "v1", Kind: "Secret", Name: "secrets", Namespaced: true, Verbs: []string{"get", "list", "watch"}},
	}
	if err := k8s.InitTestDynamicResourceCache(dyn, resources); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	dc := k8s.GetDynamicResourceCache()
	if err := dc.EnsureWatching(scaledGVR); err != nil {
		t.Fatalf("EnsureWatching scaledobjects: %v", err)
	}
	if !dc.WaitForSync(scaledGVR, 5*time.Second) {
		t.Fatalf("scaledobjects cache did not sync")
	}

	cache := &k8s.ResourceCache{}
	items, err := listArchDynamic(context.Background(), cache, "ScaledObject", "keda.sh")
	if err != nil {
		t.Fatalf("expected allowed ScaledObject read to succeed, got %v", err)
	}
	if len(items) != 1 || items[0].GetName() != "orders-scaler" {
		t.Fatalf("expected 1 ScaledObject from listArchDynamic, got %d", len(items))
	}

	denied, err := listArchDynamic(context.Background(), cache, "Secret", "")
	if err == nil || len(denied) != 0 {
		t.Fatalf("expected listArchDynamic to refuse exact-access Secret, got items=%d err=%v", len(denied), err)
	}
	if !strings.Contains(err.Error(), "refused exact-access") {
		t.Fatalf("expected refusal error for Secret, got %v", err)
	}
}

func TestBuildEndpoints_CollectorIntegrationAndServiceAccountRBAC(t *testing.T) {
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "payments-api", Namespace: "shop"},
		Spec: appsv1.DeploymentSpec{
			Replicas: int32Ptr(1),
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "payments-api"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "payments-api"}},
				Spec: corev1.PodSpec{
					ServiceAccountName: "payments-sa",
					Containers: []corev1.Container{{
						Name:  "api",
						Image: "acme/payments-api:v1",
						Env: []corev1.EnvVar{
							{Name: "S3_BUCKET", Value: "shop-receipts-prod"},
							{
								Name: "DATABASE_URL",
								ValueFrom: &corev1.EnvVarSource{
									SecretKeyRef: &corev1.SecretKeySelector{
										LocalObjectReference: corev1.LocalObjectReference{Name: "db-creds"},
										Key:                  "url",
									},
								},
							},
						},
					}},
				},
			},
		},
		Status: appsv1.DeploymentStatus{ReadyReplicas: 1},
	}
	sa := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "payments-sa",
			Namespace: "shop",
			Annotations: map[string]string{
				"eks.amazonaws.com/role-arn":     "arn:aws:iam::111122223333:role/payments-api",
				"iam.gke.io/gcp-service-account": "payments@shop-prod.iam.gserviceaccount.com",
			},
		},
	}
	lbSvc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "payments-lb", Namespace: "shop"},
		Spec: corev1.ServiceSpec{
			Type:     corev1.ServiceTypeLoadBalancer,
			Selector: map[string]string{"app": "payments-api"},
			Ports:    []corev1.ServicePort{{Port: 443}},
		},
		Status: corev1.ServiceStatus{
			LoadBalancer: corev1.LoadBalancerStatus{
				Ingress: []corev1.LoadBalancerIngress{
					{Hostname: "k8s-shop-payments.elb.us-east-1.amazonaws.com"},
					{IP: "35.190.10.20"},
				},
			},
		},
	}
	pathType := networkingv1.PathTypePrefix
	ing := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-ing", Namespace: "shop"},
		Spec: networkingv1.IngressSpec{
			TLS: []networkingv1.IngressTLS{{Hosts: []string{"pay.acme.io"}}},
			Rules: []networkingv1.IngressRule{
				{
					Host: "pay.acme.io",
					IngressRuleValue: networkingv1.IngressRuleValue{
						HTTP: &networkingv1.HTTPIngressRuleValue{
							Paths: []networkingv1.HTTPIngressPath{{
								Path:     "/",
								PathType: &pathType,
								Backend: networkingv1.IngressBackend{
									Service: &networkingv1.IngressServiceBackend{
										Name: "payments-lb",
										Port: networkingv1.ServiceBackendPort{Number: 443},
									},
								},
							}},
						},
					},
				},
				{
					Host: "checkout.acme.io",
					IngressRuleValue: networkingv1.IngressRuleValue{
						HTTP: &networkingv1.HTTPIngressRuleValue{
							Paths: []networkingv1.HTTPIngressPath{{
								Path:     "/v1",
								PathType: &pathType,
								Backend: networkingv1.IngressBackend{
									Service: &networkingv1.IngressServiceBackend{
										Name: "payments-lb",
										Port: networkingv1.ServiceBackendPort{Number: 443},
									},
								},
							}},
						},
					},
				},
			},
		},
	}

	useTestResourceCache(t, fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shop"}},
		dep, sa, lbSvc, ing,
	))
	conn := k8s.Current()

	// 1. Authorized SA caller receives IRSA + GKE Workload Identity, distinct Ingress + LB hosts, and not_requested traffic.
	authResp, err := BuildEndpoints(context.Background(), conn, []string{"shop"}, false, 0, nil, false, ServiceAccountReadScope{Namespaces: []string{"shop"}})
	if err != nil {
		t.Fatalf("BuildEndpoints authorized failed: %v", err)
	}
	if !authResp.Coverage.ServiceAccountsComplete {
		t.Fatalf("expected ServiceAccountsComplete=true, got %+v", authResp.Coverage)
	}
	if authResp.Coverage.TrafficStatus != "not_requested" {
		t.Fatalf("expected trafficStatus=not_requested, got %q", authResp.Coverage.TrafficStatus)
	}
	if authResp.Coverage.UninspectedSecretWorkloads != 1 {
		t.Fatalf("expected uninspectedSecretWorkloads=1, got %d", authResp.Coverage.UninspectedSecretWorkloads)
	}

	hosts := map[string]bool{}
	for _, e := range authResp.Entries {
		hosts[e.Kind+":"+e.Host] = true
	}
	for _, want := range []string{
		"Ingress:pay.acme.io",
		"Ingress:checkout.acme.io",
		"Service:k8s-shop-payments.elb.us-east-1.amazonaws.com",
		"Service:35.190.10.20",
	} {
		if !hosts[want] {
			t.Errorf("missing expected entry %q in %+v", want, authResp.Entries)
		}
	}

	cids := map[string]bool{}
	for _, c := range authResp.CloudIdentities {
		cids[c.Kind+":"+c.Identifier] = true
	}
	for _, want := range []string{
		"aws_iam_role:arn:aws:iam::111122223333:role/payments-api",
		"gcp_service_account:payments@shop-prod.iam.gserviceaccount.com",
		"aws_s3_bucket:shop-receipts-prod",
	} {
		if !cids[want] {
			t.Errorf("missing expected cloud identity %q in %+v", want, authResp.CloudIdentities)
		}
	}

	// 2. Denied SA caller MUST NOT receive SA annotations (even after memo warm-up!) and MUST get ServiceAccountsComplete=false + partial reason.
	deniedResp, err := BuildEndpoints(context.Background(), conn, []string{"shop"}, false, 0, nil, false, ServiceAccountReadScope{})
	if err != nil {
		t.Fatalf("BuildEndpoints denied SA failed: %v", err)
	}
	if deniedResp.Coverage.ServiceAccountsComplete {
		t.Fatalf("expected ServiceAccountsComplete=false when SA access denied")
	}
	for _, c := range deniedResp.CloudIdentities {
		if c.Kind == "aws_iam_role" || c.Kind == "gcp_service_account" {
			t.Fatalf("denied SA caller leaked ServiceAccount cloud identity: %+v", c)
		}
	}
	foundSAReason := false
	for _, r := range deniedResp.Coverage.PartialReasons {
		if strings.Contains(r, "ServiceAccounts") {
			foundSAReason = true
			break
		}
	}
	if !foundSAReason {
		t.Fatalf("expected ServiceAccounts partial reason when denied, got %+v", deniedResp.Coverage.PartialReasons)
	}
}

func TestExtractExternalSecretRemoteRef(t *testing.T) {
	es := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "external-secrets.io/v1beta1",
			"kind":       "ExternalSecret",
			"metadata":   map[string]any{"name": "payments-secrets", "namespace": "shop"},
			"spec": map[string]any{
				"secretStoreRef": map[string]any{"name": "aws-sm", "kind": "ClusterSecretStore"},
				"target":         map[string]any{"name": "payments-synced"},
				"data": []any{
					map[string]any{"secretKey": "STRIPE_API_KEY", "remoteRef": map[string]any{"key": "prod/payments/stripe"}},
					map[string]any{"secretKey": "DB_URL", "remoteRef": map[string]any{"key": "prod/payments/db"}},
				},
			},
		},
	}
	ref, ok := extractExternalSecretRemoteRef(es)
	if !ok {
		t.Fatalf("expected extractExternalSecretRemoteRef ok=true")
	}
	if ref.TargetSecretName != "payments-synced" || ref.SecretStoreName != "aws-sm" || len(ref.RemoteKeys) != 2 {
		t.Fatalf("unexpected ExternalSecretRefInput: %+v", ref)
	}

	// creationPolicy: None must be skipped.
	esNone := &unstructured.Unstructured{
		Object: map[string]any{
			"metadata": map[string]any{"name": "noop", "namespace": "shop"},
			"spec": map[string]any{
				"target": map[string]any{"creationPolicy": "None"},
				"data":   []any{map[string]any{"secretKey": "K", "remoteRef": map[string]any{"key": "prod/ignored"}}},
			},
		},
	}
	if _, ok := extractExternalSecretRemoteRef(esNone); ok {
		t.Fatalf("expected creationPolicy=None ExternalSecret to be skipped")
	}
}

func TestBuildWorkloadInput_MountedConfigMapItems(t *testing.T) {
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "shop"},
	}
	podSpec := corev1.PodSpec{
		Volumes: []corev1.Volume{
			{
				Name: "direct-items",
				VolumeSource: corev1.VolumeSource{
					ConfigMap: &corev1.ConfigMapVolumeSource{
						LocalObjectReference: corev1.LocalObjectReference{Name: "shared-cm"},
						Items:                []corev1.KeyToPath{{Key: "app.yaml", Path: "app.yaml"}},
					},
				},
			},
			{
				Name: "projected-items",
				VolumeSource: corev1.VolumeSource{
					Projected: &corev1.ProjectedVolumeSource{
						Sources: []corev1.VolumeProjection{{
							ConfigMap: &corev1.ConfigMapProjection{
								LocalObjectReference: corev1.LocalObjectReference{Name: "proj-cm"},
								Items:                []corev1.KeyToPath{{Key: "only.properties", Path: "only.properties"}},
							},
						}},
					},
				},
			},
			{
				Name: "mixed-items-first",
				VolumeSource: corev1.VolumeSource{
					ConfigMap: &corev1.ConfigMapVolumeSource{
						LocalObjectReference: corev1.LocalObjectReference{Name: "all-cm"},
						Items:                []corev1.KeyToPath{{Key: "one.yaml", Path: "one.yaml"}},
					},
				},
			},
			{
				Name: "mixed-all-second",
				VolumeSource: corev1.VolumeSource{
					ConfigMap: &corev1.ConfigMapVolumeSource{
						LocalObjectReference: corev1.LocalObjectReference{Name: "all-cm"},
					},
				},
			},
		},
	}

	wl := buildWorkloadInput("Deployment", dep, podSpec, nil, 1, 1, "healthy", false, nil)
	if got := wl.MountedConfigMapKeys["shared-cm"]; len(got) != 1 || got[0] != "app.yaml" {
		t.Fatalf("expected shared-cm MountedConfigMapKeys=[app.yaml], got %v", got)
	}
	if got := wl.MountedConfigMapKeys["proj-cm"]; len(got) != 1 || got[0] != "only.properties" {
		t.Fatalf("expected proj-cm MountedConfigMapKeys=[only.properties], got %v", got)
	}
	if _, restricted := wl.MountedConfigMapKeys["all-cm"]; restricted {
		t.Fatalf("expected all-cm mounted without items in second volume to remain unrestricted, got %v", wl.MountedConfigMapKeys["all-cm"])
	}
}
