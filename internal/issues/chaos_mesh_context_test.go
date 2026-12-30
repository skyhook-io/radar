package issues

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func initChaosMeshDynamicCache(t *testing.T, objs ...*unstructured.Unstructured) {
	t.Helper()
	listKinds := map[schema.GroupVersionResource]string{}
	var apiResources []k8s.APIResource
	var gvrs []schema.GroupVersionResource
	gvrByKind := map[string]schema.GroupVersionResource{}
	addKind := func(kind, resource string) {
		gvr := schema.GroupVersionResource{Group: chaosMeshGroup, Version: "v1alpha1", Resource: resource}
		gvrByKind[kind] = gvr
		listKinds[gvr] = kind + "List"
		apiResources = append(apiResources, k8s.APIResource{
			Group:      chaosMeshGroup,
			Version:    "v1alpha1",
			Kind:       kind,
			Name:       resource,
			Namespaced: true,
			IsCRD:      true,
			Verbs:      []string{"get", "list", "watch"},
		})
		gvrs = append(gvrs, gvr)
	}
	for _, spec := range chaosMeshDirectKinds {
		addKind(spec.kind, spec.resource)
	}
	addKind(chaosMeshScheduleKind.kind, chaosMeshScheduleKind.resource)

	// Seed via Create on the exact irregular-plural GVR (e.g. "podchaos", not
	// client-go's UnsafeGuessKindToResource "podchaoses").
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)
	for _, u := range objs {
		gvr, ok := gvrByKind[u.GetKind()]
		if !ok {
			t.Fatalf("unknown chaos kind %q", u.GetKind())
		}
		if _, err := client.Resource(gvr).Namespace(u.GetNamespace()).Create(context.Background(), u, metav1.CreateOptions{}); err != nil {
			t.Fatalf("create %s %s/%s: %v", gvr.Resource, u.GetNamespace(), u.GetName(), err)
		}
	}
	if err := k8s.InitTestDynamicResourceCache(client, apiResources); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	dc := k8s.GetDynamicResourceCache()
	for _, gvr := range gvrs {
		if err := dc.EnsureWatching(gvr); err != nil || !dc.WaitForSync(gvr, 2*time.Second) {
			t.Fatalf("watch %s: %v", gvr.Resource, err)
		}
	}
}

func makeChaosObj(kind, namespace, name string, spec, status map[string]any, annotations map[string]string, owners ...metav1.OwnerReference) *unstructured.Unstructured {
	u := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": chaosMeshGroup + "/v1alpha1",
			"kind":       kind,
			"metadata": map[string]any{
				"name":      name,
				"namespace": namespace,
			},
			"spec": spec,
		},
	}
	if status != nil {
		u.Object["status"] = status
	}
	if len(annotations) > 0 {
		u.SetAnnotations(annotations)
	}
	if len(owners) > 0 {
		u.SetOwnerReferences(owners)
	}
	return u
}

func activeChaosStatus(injectedPods ...string) map[string]any {
	records := make([]any, 0, len(injectedPods))
	for _, id := range injectedPods {
		records = append(records, map[string]any{
			"id":    id,
			"phase": "Injected",
		})
	}
	exp := map[string]any{"desiredPhase": "Run"}
	if len(records) > 0 {
		exp["containerRecords"] = records
	}
	return map[string]any{
		"conditions": []any{
			map[string]any{"type": "Selected", "status": "True"},
			map[string]any{"type": "AllInjected", "status": "True"},
			map[string]any{"type": "AllRecovered", "status": "False"},
			map[string]any{"type": "Paused", "status": "False"},
		},
		"experiment": exp,
	}
}

func findChaosFact(i Issue) *issuesapi.DiagnosticFact {
	if i.DiagnosticContext == nil {
		return nil
	}
	for idx := range i.DiagnosticContext.Facts {
		if i.DiagnosticContext.Facts[idx].Type == factActiveChaosExperiment {
			return &i.DiagnosticContext.Facts[idx]
		}
	}
	return nil
}

func oomDeploymentFixtures() []runtime.Object {
	tVal := true
	replicas := int32(1)
	mkWorkload := func(name string) (*appsv1.Deployment, *appsv1.ReplicaSet, *corev1.Pod) {
		d := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop", UID: types.UID("dep-" + name)},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
				Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": name}}},
			},
			Status: appsv1.DeploymentStatus{Replicas: 1, UnavailableReplicas: 1},
		}
		rs := &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Name: name + "-rs", Namespace: "shop", UID: types.UID("rs-" + name),
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: name, UID: d.UID, Controller: &tVal}},
			},
		}
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: name + "-pod-1", Namespace: "shop", Labels: map[string]string{"app": name},
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: rs.Name, UID: rs.UID, Controller: &tVal}},
			},
			Spec: corev1.PodSpec{
				NodeName:   "node-a",
				Containers: []corev1.Container{{Name: "app", Image: "example/app:v1"}},
			},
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
		}
		return d, rs, pod
	}
	d1, rs1, p1 := mkWorkload("checkout")
	d2, rs2, p2 := mkWorkload("billing")
	// Add a structural missing-ConfigMap ref on checkout to verify non-chaos categories stay quiet.
	p1.Spec.Containers[0].EnvFrom = []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "missing-cm"}}}}
	return []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shop"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "chaos-ops"}},
		d1, rs1, p1, d2, rs2, p2,
	}
}

func TestChaosMeshActiveExperimentEnrichesMatchingIssues(t *testing.T) {
	defer k8s.ResetTestState()
	defer k8s.ResetTestDynamicState()

	if err := k8s.InitTestResourceCache(fake.NewClientset(oomDeploymentFixtures()...)); err != nil {
		t.Fatal(err)
	}
	stress := makeChaosObj("StressChaos", "chaos-ops", "mem-burn", map[string]any{
		"mode": "all",
		"selector": map[string]any{
			"namespaces":     []any{"shop"},
			"labelSelectors": map[string]any{"app": "checkout"},
		},
		"stressors": map[string]any{
			"memory": map[string]any{"workers": int64(2), "size": "256MB"},
		},
	}, activeChaosStatus("shop/checkout-pod-1/app"), nil)
	initChaosMeshDynamicCache(t, stress)

	p := NewCacheProviderFor(k8s.Current())
	got := Compose(p, Filters{Namespaces: []string{"shop"}, Grouped: true})

	var checkoutOOM, checkoutMissingCM, billingOOM *Issue
	for idx := range got {
		i := &got[idx]
		switch {
		case i.Name == "checkout" && (i.Category == issuesapi.CategoryOOMKilled || i.Category == issuesapi.CategoryCrashLoop):
			checkoutOOM = i
		case i.Name == "checkout" && i.Category == issuesapi.CategoryMissingConfigRef:
			checkoutMissingCM = i
		case i.Name == "billing" && (i.Category == issuesapi.CategoryOOMKilled || i.Category == issuesapi.CategoryCrashLoop):
			billingOOM = i
		}
	}
	if checkoutOOM == nil {
		t.Fatalf("expected OOM/CrashLoop issue on checkout, got %+v", got)
	}
	fact := findChaosFact(*checkoutOOM)
	if fact == nil {
		t.Fatalf("expected active_chaos_experiment fact on checkout issue, got %+v", checkoutOOM.DiagnosticContext)
	}
	if fact.Confidence != issuesapi.ConfidenceMedium {
		t.Errorf("confidence = %q, want %q", fact.Confidence, issuesapi.ConfidenceMedium)
	}
	if !strings.Contains(fact.Message, "StressChaos chaos-ops/mem-burn") || !strings.Contains(fact.Message, "memory (2 workers, 256MB)") || !strings.Contains(fact.Message, "injected into checkout-pod-1") {
		t.Errorf("unexpected chaos fact message: %q", fact.Message)
	}
	if len(fact.Refs) != 1 || fact.Refs[0] != (Ref{Group: chaosMeshGroup, Kind: "StressChaos", Namespace: "chaos-ops", Name: "mem-burn"}) {
		t.Errorf("unexpected chaos fact refs: %+v", fact.Refs)
	}
	if checkoutMissingCM != nil && findChaosFact(*checkoutMissingCM) != nil {
		t.Errorf("structural MissingConfigRef must not be blamed on chaos experiment: %+v", checkoutMissingCM.DiagnosticContext)
	}
	if billingOOM == nil {
		t.Fatalf("expected billing issue in fixture")
	}
	if findChaosFact(*billingOOM) != nil {
		t.Errorf("unrelated billing workload must not match checkout selector: %+v", billingOOM.DiagnosticContext)
	}

	// RelatedIssues must also surface the chaos fact without duplicating it.
	related := RelatedIssues(p, RelatedIssueOptions{Namespaces: []string{"shop"}}, "apps", "Deployment", "shop", "checkout")
	foundRelated := 0
	for _, r := range related {
		if f := findChaosFact(r); f != nil {
			foundRelated++
			chaosFacts := 0
			for _, ff := range r.DiagnosticContext.Facts {
				if ff.Type == factActiveChaosExperiment {
					chaosFacts++
				}
			}
			if chaosFacts != 1 {
				t.Errorf("expected exactly 1 chaos fact on related issue, got %d", chaosFacts)
			}
		}
	}
	if foundRelated == 0 {
		t.Fatalf("expected RelatedIssues on checkout to include active_chaos_experiment fact, got %+v", related)
	}

	// ClusterContextForIssues surfaces the cross-namespace StressChaos for "shop", not for "other".
	cc := p.ClusterContextForIssues([]string{"shop"}, got, nil)
	if cc == nil || cc.ActiveChaos == nil || len(cc.ActiveChaos.Experiments) != 1 {
		t.Fatalf("ClusterContextForIssues(shop) = %+v, want 1 active chaos experiment", cc)
	}
	if exp := cc.ActiveChaos.Experiments[0]; exp.Ref.Name != "mem-burn" || exp.Action != "memory (2 workers, 256MB)" || exp.State != issuesapi.ChaosStateInjecting || exp.InjectedPods != 1 {
		t.Errorf("unexpected cluster chaos summary: %+v", exp)
	}
	if strings.Contains(cc.ActiveChaos.Experiments[0].Selector, "namespaces=") {
		t.Errorf("Selector must not duplicate namespaces: %q", cc.ActiveChaos.Experiments[0].Selector)
	}
	if other := p.ClusterContextForIssues([]string{"other"}, nil, nil); other != nil {
		t.Errorf("ClusterContextForIssues(other) = %+v, want nil", other)
	}
}

func TestChaosMeshIgnoresPausedFinishedDeletingAndUnreconciled(t *testing.T) {
	defer k8s.ResetTestState()
	defer k8s.ResetTestDynamicState()

	if err := k8s.InitTestResourceCache(fake.NewClientset(oomDeploymentFixtures()...)); err != nil {
		t.Fatal(err)
	}
	sel := map[string]any{"namespaces": []any{"shop"}, "labelSelectors": map[string]any{"app": "checkout"}}

	// Paused via annotation with NO remaining injected records -> inactive.
	pausedAnn := makeChaosObj("StressChaos", "shop", "paused-ann", map[string]any{"selector": sel}, map[string]any{
		"conditions": []any{map[string]any{"type": "Paused", "status": "True"}, map[string]any{"type": "AllRecovered", "status": "True"}},
		"experiment": map[string]any{"desiredPhase": "Stop"},
	}, map[string]string{chaosMeshPauseAnnotation: "true"})
	pausedCond := makeChaosObj("StressChaos", "shop", "paused-cond", map[string]any{"selector": sel}, map[string]any{
		"conditions": []any{map[string]any{"type": "Paused", "status": "True"}},
		"experiment": map[string]any{"desiredPhase": "Run"},
	}, nil)
	// Stale completed one-shot PodChaos (older than recent window): Chaos Mesh keeps
	// desiredPhase=Run and containerRecords phase=Injected forever once done.
	staleTime := metav1.NewTime(time.Now().Add(-2 * time.Hour))
	completedOneShot := makeChaosObj("PodChaos", "shop", "done-pod-kill", map[string]any{"action": "pod-kill", "selector": sel}, activeChaosStatus("shop/checkout-pod-1"), nil)
	completedOneShot.SetCreationTimestamp(staleTime)
	completedContainerKill := makeChaosObj("PodChaos", "shop", "done-container-kill", map[string]any{"action": "container-kill", "selector": sel}, activeChaosStatus("shop/checkout-pod-1/app"), nil)
	completedContainerKill.SetCreationTimestamp(staleTime)
	// Remote-cluster experiment & Schedule must never match local pods.
	remoteDirect := makeChaosObj("StressChaos", "shop", "remote-stress", map[string]any{
		"remoteCluster": "eu-west-2",
		"selector":      sel,
		"stressors":     map[string]any{"memory": map[string]any{"workers": int64(1)}},
	}, activeChaosStatus("shop/checkout-pod-1"), nil)
	remoteSched := makeChaosObj("Schedule", "chaos-ops", "remote-sched", map[string]any{
		"schedule": "@every 2m",
		"type":     "PodChaos",
		"podChaos": map[string]any{"remoteCluster": "eu-west-2", "action": "pod-kill", "selector": sel},
	}, map[string]any{"time": time.Now().UTC().Format(time.RFC3339)}, nil)
	// Idle Schedule (last fired > 1h ago, even with non-empty status.active history) must stay quiet.
	idleSched := makeChaosObj("Schedule", "chaos-ops", "idle-sched", map[string]any{
		"schedule": "0 3 * * *",
		"type":     "PodChaos",
		"podChaos": map[string]any{"action": "pod-kill", "selector": sel},
	}, map[string]any{
		"time":   time.Now().Add(-3 * time.Hour).UTC().Format(time.RFC3339),
		"active": []any{map[string]any{"name": "idle-sched-old", "namespace": "chaos-ops"}},
	}, nil)
	finished := makeChaosObj("PodChaos", "shop", "finished-failure", map[string]any{"action": "pod-failure", "selector": sel}, map[string]any{
		"conditions": []any{
			map[string]any{"type": "Selected", "status": "True"},
			map[string]any{"type": "AllInjected", "status": "False"},
			map[string]any{"type": "AllRecovered", "status": "True"},
		},
		"experiment": map[string]any{"desiredPhase": "Stop"},
	}, nil)
	// Timed fault past creationTimestamp + duration without confirmed injection -> expired.
	expiredTimed := makeChaosObj("NetworkChaos", "shop", "expired-delay", map[string]any{"action": "delay", "duration": "1m", "selector": sel}, map[string]any{
		"conditions": []any{
			map[string]any{"type": "Selected", "status": "True"},
			map[string]any{"type": "AllInjected", "status": "False"},
		},
		"experiment": map[string]any{"desiredPhase": "Run"},
	}, nil)
	expiredTimed.SetCreationTimestamp(metav1.NewTime(time.Now().Add(-10 * time.Minute)))
	notSelected := makeChaosObj("StressChaos", "shop", "not-selected", map[string]any{"selector": sel}, map[string]any{
		"conditions": []any{
			map[string]any{"type": "Selected", "status": "False"},
			map[string]any{"type": "AllInjected", "status": "False"},
		},
		"experiment": map[string]any{"desiredPhase": "Run"},
	}, nil)
	// Deleting with all records recovered -> inactive.
	deleting := makeChaosObj("StressChaos", "shop", "deleting", map[string]any{"selector": sel}, map[string]any{
		"conditions": []any{map[string]any{"type": "AllRecovered", "status": "True"}},
		"experiment": map[string]any{
			"desiredPhase":     "Stop",
			"containerRecords": []any{map[string]any{"id": "shop/checkout-pod-1/app", "phase": "Not Injected"}},
		},
	}, nil)
	now := metav1.Now()
	deleting.SetDeletionTimestamp(&now)
	unreconciled := makeChaosObj("StressChaos", "shop", "no-status", map[string]any{"selector": sel}, nil, nil)
	pausedSched := makeChaosObj("Schedule", "chaos-ops", "paused-sched", map[string]any{
		"schedule": "@every 2m",
		"type":     "PodChaos",
		"podChaos": map[string]any{"action": "pod-kill", "selector": sel},
	}, map[string]any{"time": time.Now().UTC().Format(time.RFC3339)}, map[string]string{chaosMeshPauseAnnotation: "true"})
	unfiredSched := makeChaosObj("Schedule", "chaos-ops", "unfired-sched", map[string]any{
		"schedule": "@every 2m",
		"type":     "PodChaos",
		"podChaos": map[string]any{"action": "pod-kill", "selector": sel},
	}, map[string]any{}, nil)

	initChaosMeshDynamicCache(t, pausedAnn, pausedCond, completedOneShot, completedContainerKill, remoteDirect, remoteSched, idleSched, finished, expiredTimed, notSelected, deleting, unreconciled, pausedSched, unfiredSched)

	p := NewCacheProviderFor(k8s.Current())
	if active := p.activeChaosExperiments(); len(active) != 0 {
		t.Fatalf("expected 0 active experiments, got %+v", active)
	}
	for _, i := range Compose(p, Filters{Namespaces: []string{"shop"}, Grouped: true}) {
		if f := findChaosFact(i); f != nil {
			t.Errorf("inactive experiment falsely blamed on %s: %+v", i.Name, f)
		}
	}
	if cc := p.ClusterContextForIssues([]string{"shop"}, nil, nil); cc != nil {
		t.Errorf("expected nil cluster context for inactive experiments, got %+v", cc)
	}
}

func TestChaosMeshCrossNamespaceScheduleAndDeduplication(t *testing.T) {
	defer k8s.ResetTestState()
	defer k8s.ResetTestDynamicState()

	fixtures := oomDeploymentFixtures()
	// Make checkout's failure a non-OOM CrashLoop (SIGKILL / exit 137 from pod-kill,
	// not OOMKilled) so PodChaos is a plausible cause.
	for _, obj := range fixtures {
		if pod, ok := obj.(*corev1.Pod); ok && pod.Name == "checkout-pod-1" {
			pod.Status.ContainerStatuses[0].LastTerminationState.Terminated.Reason = "Error"
			pod.Status.ContainerStatuses[0].LastTerminationState.Terminated.ExitCode = 137
		}
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(fixtures...)); err != nil {
		t.Fatal(err)
	}
	exprSel := map[string]any{
		"namespaces": []any{"shop"},
		"expressionSelectors": []any{
			map[string]any{"key": "app", "operator": "In", "values": []any{"checkout", "cart"}},
		},
	}
	sched := makeChaosObj("Schedule", "chaos-ops", "kill-checkout", map[string]any{
		"schedule": "@every 2m",
		"type":     "PodChaos",
		"podChaos": map[string]any{
			"action":   "pod-kill",
			"selector": exprSel,
		},
	}, map[string]any{"time": time.Now().Add(-1 * time.Minute).UTC().Format(time.RFC3339)}, nil)

	// Case 1: Between ticks — only the recurring Schedule is active.
	// Without matching returned issues, an uninjected Schedule stays out of ClusterContextForIssues;
	// once returned issues implicate it, ClusterContextForIssues includes it.
	initChaosMeshDynamicCache(t, sched)
	p := NewCacheProviderFor(k8s.Current())
	if ccEmpty := p.ClusterContextForIssues([]string{"shop"}, nil, nil); ccEmpty != nil {
		t.Fatalf("expected nil cluster context for uninjected Schedule with no matching issues, got %+v", ccEmpty)
	}

	got := Compose(p, Filters{Namespaces: []string{"shop"}, Grouped: true})
	matched := false
	for _, i := range got {
		if i.Name == "checkout" {
			if f := findChaosFact(i); f != nil {
				matched = true
				if !strings.Contains(f.Message, "Recurring Chaos Mesh Schedule chaos-ops/kill-checkout (@every 2m, PodChaos pod-kill)") {
					t.Errorf("unexpected schedule fact message: %q", f.Message)
				}
				if f.Confidence != issuesapi.ConfidenceLow {
					t.Errorf("schedule-only fact confidence = %q, want low", f.Confidence)
				}
			}
		}
	}
	if !matched {
		t.Fatalf("expected checkout issue to carry cross-namespace Schedule fact")
	}

	cc := p.ClusterContextForIssues([]string{"shop"}, got, nil)
	if cc == nil || cc.ActiveChaos == nil || len(cc.ActiveChaos.Experiments) != 1 {
		t.Fatalf("between-ticks cluster context with matching issues = %+v, want 1 Schedule", cc)
	}
	s0 := cc.ActiveChaos.Experiments[0]
	if s0.Ref.Kind != "Schedule" || s0.Ref.Namespace != "chaos-ops" || s0.ChaosKind != "PodChaos" || s0.Action != "pod-kill" || s0.Schedule != "@every 2m" || s0.State != issuesapi.ChaosStateScheduled || s0.LastRun == "" {
		t.Errorf("unexpected Schedule summary: %+v", s0)
	}

	// Case 2: Mid-injection — Schedule AND its spawned active pod-failure child are both present;
	// the child carries ScheduledBy and the duplicate standalone Schedule entry is collapsed by UID.
	sched.SetUID("sched-uid-1")
	tVal := true
	child := makeChaosObj("PodChaos", "chaos-ops", "kill-checkout-abc", map[string]any{
		"action":   "pod-failure",
		"selector": exprSel,
	}, activeChaosStatus("shop/checkout-pod-1"), nil, metav1.OwnerReference{
		APIVersion: chaosMeshGroup + "/v1alpha1",
		Kind:       "Schedule",
		Name:       "kill-checkout",
		UID:        "sched-uid-1",
		Controller: &tVal,
	})
	k8s.ResetTestDynamicState()
	initChaosMeshDynamicCache(t, sched, child)
	p2 := NewCacheProviderFor(k8s.Current())

	cc2 := p2.ClusterContextForIssues([]string{"shop"}, nil, nil)
	if cc2 == nil || cc2.ActiveChaos == nil || len(cc2.ActiveChaos.Experiments) != 1 {
		t.Fatalf("mid-injection cluster context = %+v, want 1 deduplicated child experiment", cc2)
	}
	c0 := cc2.ActiveChaos.Experiments[0]
	if c0.Ref.Kind != "PodChaos" || c0.Ref.Name != "kill-checkout-abc" {
		t.Errorf("expected child PodChaos, got %+v", c0)
	}
	if c0.ScheduledBy == nil || c0.ScheduledBy.Kind != "Schedule" || c0.ScheduledBy.Name != "kill-checkout" {
		t.Errorf("expected ScheduledBy Schedule chaos-ops/kill-checkout, got %+v", c0.ScheduledBy)
	}

	// Case 3: Recreated Schedule with a new UID must NOT be suppressed by a stale child from an older UID.
	recreatedSched := sched.DeepCopy()
	recreatedSched.SetUID("sched-uid-2")
	k8s.ResetTestDynamicState()
	initChaosMeshDynamicCache(t, recreatedSched, child)
	p3 := NewCacheProviderFor(k8s.Current())
	got3 := Compose(p3, Filters{Namespaces: []string{"shop"}, Grouped: true})
	cc3 := p3.ClusterContextForIssues([]string{"shop"}, got3, nil)
	if cc3 == nil || cc3.ActiveChaos == nil || len(cc3.ActiveChaos.Experiments) != 2 {
		t.Fatalf("recreated schedule UID cluster context = %+v, want both child and recreated Schedule", cc3)
	}
}

func TestChaosMeshRecoveringFaultAndPerPodSemantics(t *testing.T) {
	defer k8s.ResetTestState()
	defer k8s.ResetTestDynamicState()

	podA := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "api-0", Namespace: "shop", Labels: map[string]string{"app": "api"}}}
	podB := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "api-1", Namespace: "shop", Labels: map[string]string{"app": "api"}}}
	if err := k8s.InitTestResourceCache(fake.NewClientset(podA, podB)); err != nil {
		t.Fatal(err)
	}

	// Stopping StressChaos whose containerRecords still show Injected on api-0 (recovery not done yet).
	recovering := makeChaosObj("StressChaos", "shop", "recovering-stress", map[string]any{
		"selector":  map[string]any{"namespaces": []any{"shop"}, "labelSelectors": map[string]any{"app": "api"}},
		"stressors": map[string]any{"memory": map[string]any{"workers": int64(1)}},
	}, map[string]any{
		"conditions": []any{map[string]any{"type": "AllInjected", "status": "True"}, map[string]any{"type": "AllRecovered", "status": "False"}},
		"experiment": map[string]any{
			"desiredPhase":     "Stop",
			"containerRecords": []any{map[string]any{"id": "shop/api-0/app", "phase": "Injected"}},
		},
	}, nil)

	// Explicit selector.pods overrides labelSelectors (Chaos Mesh upstream semantics).
	explicitPodsOverride := makeChaosObj("PodChaos", "chaos-ops", "pods-override", map[string]any{
		"action": "pod-failure",
		"selector": map[string]any{
			"pods":           map[string]any{"shop": []any{"api-1"}},
			"labelSelectors": map[string]any{"app": "completely-different"},
		},
	}, activeChaosStatus(), nil)

	initChaosMeshDynamicCache(t, recovering, explicitPodsOverride)
	p := NewCacheProviderFor(k8s.Current())

	// api-0: recovering-stress IS confirmed injected on api-0, with state=recovering.
	ctxA := p.ActiveChaosForWorkload("shop", []*corev1.Pod{podA}, nil, nil, false, nil, nil)
	if ctxA == nil || len(ctxA.Experiments) != 1 || ctxA.Experiments[0].Ref.Name != "recovering-stress" || ctxA.Experiments[0].State != issuesapi.ChaosStateRecovering || ctxA.Experiments[0].InjectedPods != 1 {
		t.Fatalf("api-0 active chaos = %+v, want recovering-stress with state=recovering", ctxA)
	}

	// api-1: recovering-stress has authoritative containerRecords listing ONLY api-0,
	// so api-1 must NOT be blamed by recovering-stress!
	// And explicitPodsOverride (no containerRecords) matches api-1 despite non-matching labelSelectors.
	ctxB := p.ActiveChaosForWorkload("shop", []*corev1.Pod{podB}, nil, nil, false, nil, nil)
	if ctxB == nil || len(ctxB.Experiments) != 1 || ctxB.Experiments[0].Ref.Name != "pods-override" {
		t.Fatalf("api-1 active chaos = %+v, want only pods-override (not recovering-stress)", ctxB)
	}
}

func TestChaosMeshSelectorModesTargetAndSecretSafety(t *testing.T) {
	defer k8s.ResetTestState()
	defer k8s.ResetTestDynamicState()

	podA := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "api-0", Namespace: "shop", Labels: map[string]string{"app": "api"}}}
	podB := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "api-1", Namespace: "shop", Labels: map[string]string{"app": "api"}}}
	frontend := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "frontend-0", Namespace: "shop", Labels: map[string]string{"app": "frontend"}}}
	db := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "db-0", Namespace: "data", Labels: map[string]string{"app": "db"}}}

	// Explicit pods map only matches api-0, not api-1.
	podsOnly := makeChaosObj("PodChaos", "chaos-ops", "kill-api-0", map[string]any{
		"action": "pod-failure",
		"selector": map[string]any{
			"pods": map[string]any{"shop": []any{"api-0"}},
		},
	}, activeChaosStatus(), nil)

	// Omitted namespaces defaults to the CR's own namespace ("chaos-ops"), NOT "shop".
	localDefault := makeChaosObj("PodChaos", "chaos-ops", "local-only", map[string]any{
		"action":   "pod-failure",
		"selector": map[string]any{"labelSelectors": map[string]any{"app": "api"}},
	}, activeChaosStatus(), nil)

	// NetworkChaos with target.selector matches both frontend and db.
	netPartition := makeChaosObj("NetworkChaos", "chaos-ops", "cut-db", map[string]any{
		"action":    "partition",
		"direction": "both",
		"selector":  map[string]any{"namespaces": []any{"shop"}, "labelSelectors": map[string]any{"app": "frontend"}},
		"target": map[string]any{
			"mode":     "all",
			"selector": map[string]any{"namespaces": []any{"data"}, "labelSelectors": map[string]any{"app": "db"}},
		},
	}, activeChaosStatus(), nil)

	// HTTPChaos must summarize fault modes without echoing replace/patch headers or body.
	httpChaos := makeChaosObj("HTTPChaos", "shop", "inject-503", map[string]any{
		"delay":    "500ms",
		"selector": map[string]any{"labelSelectors": map[string]any{"app": "api"}},
		"replace": map[string]any{
			"headers": map[string]any{"Authorization": "Bearer top-secret-token"},
			"body":    "secret-payload",
		},
	}, activeChaosStatus(), nil)

	// DNSChaos, IOChaos, TimeChaos action parsing.
	dnsChaos := makeChaosObj("DNSChaos", "shop", "dns-err", map[string]any{
		"action":   "error",
		"selector": map[string]any{"labelSelectors": map[string]any{"app": "frontend"}},
	}, activeChaosStatus(), nil)
	ioChaos := makeChaosObj("IOChaos", "shop", "io-slow", map[string]any{
		"action":   "latency",
		"selector": map[string]any{"labelSelectors": map[string]any{"app": "db"}},
	}, activeChaosStatus(), nil)
	timeChaos := makeChaosObj("TimeChaos", "shop", "clock-skew", map[string]any{
		"timeOffset": "+10m",
		"selector":   map[string]any{"labelSelectors": map[string]any{"app": "frontend"}},
	}, activeChaosStatus(), nil)

	if err := k8s.InitTestResourceCache(fake.NewClientset(podA, podB, frontend, db)); err != nil {
		t.Fatal(err)
	}
	initChaosMeshDynamicCache(t, podsOnly, localDefault, netPartition, httpChaos, dnsChaos, ioChaos, timeChaos)

	p := NewCacheProviderFor(k8s.Current())

	// api-0 matches podsOnly + httpChaos (NOT localDefault).
	ctxA := p.ActiveChaosForWorkload("shop", []*corev1.Pod{podA}, nil, nil, false, nil, nil)
	if ctxA == nil || len(ctxA.Experiments) != 2 {
		t.Fatalf("api-0 active chaos = %+v, want 2 (kill-api-0 + inject-503)", ctxA)
	}
	// api-1 matches ONLY httpChaos (NOT podsOnly, NOT localDefault).
	ctxB := p.ActiveChaosForWorkload("shop", []*corev1.Pod{podB}, nil, nil, false, nil, nil)
	if ctxB == nil || len(ctxB.Experiments) != 1 || ctxB.Experiments[0].Ref.Name != "inject-503" {
		t.Fatalf("api-1 active chaos = %+v, want only inject-503", ctxB)
	}
	if ctxB.Experiments[0].Action != "delay (500ms) + replace" {
		t.Errorf("HTTPChaos action = %q, want delay (500ms) + replace", ctxB.Experiments[0].Action)
	}
	if rawJSON, err := json.Marshal(ctxB); err != nil {
		t.Fatalf("marshal ctxB: %v", err)
	} else if strings.Contains(string(rawJSON), "top-secret-token") || strings.Contains(string(rawJSON), "secret-payload") {
		t.Fatalf("HTTPChaos serialized summary leaked inline header or body: %s", rawJSON)
	}
	if strings.Contains(ctxB.Experiments[0].Action+ctxB.Experiments[0].Selector, "top-secret-token") {
		t.Fatalf("HTTPChaos leaked header secret: %+v", ctxB.Experiments[0])
	}

	// db in namespace "data" matches NetworkChaos via spec.target.selector (NOT ioChaos which defaulted to "shop").
	ctxDB := p.ActiveChaosForWorkload("data", []*corev1.Pod{db}, nil, nil, false, nil, nil)
	if ctxDB == nil || len(ctxDB.Experiments) != 1 || ctxDB.Experiments[0].Ref.Name != "cut-db" {
		t.Fatalf("db active chaos = %+v, want cut-db via target.selector", ctxDB)
	}

	// frontend in namespace "shop" matches NetworkChaos + DNSChaos + TimeChaos.
	ctxFE := p.ActiveChaosForWorkload("shop", []*corev1.Pod{frontend}, nil, nil, false, nil, nil)
	if ctxFE == nil || len(ctxFE.Experiments) != 3 {
		t.Fatalf("frontend active chaos = %+v, want 3 (cut-db, dns-err, clock-skew)", ctxFE)
	}
	actions := map[string]string{}
	for _, e := range ctxFE.Experiments {
		actions[e.Ref.Name] = e.Action
	}
	if actions["cut-db"] != "partition (both)" || actions["dns-err"] != "error" || actions["clock-skew"] != "time offset +10m" {
		t.Errorf("unexpected actions: %+v", actions)
	}
}

func TestChaosMeshAbsentCRDsZeroAPICalls(t *testing.T) {
	defer k8s.ResetTestState()
	defer k8s.ResetTestDynamicState()

	if err := k8s.InitTestResourceCache(fake.NewClientset(oomDeploymentFixtures()...)); err != nil {
		t.Fatal(err)
	}
	client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	client.PrependReactor("*", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		t.Errorf("unexpected dynamic API call when Chaos Mesh CRDs are absent: %s %s", action.GetVerb(), action.GetResource())
		return false, nil, nil
	})
	if err := k8s.InitTestDynamicResourceCache(client, nil); err != nil {
		t.Fatal(err)
	}

	p := NewCacheProviderFor(k8s.Current())
	if active := p.activeChaosExperiments(); len(active) != 0 {
		t.Fatalf("expected nil active experiments, got %+v", active)
	}
	if cc := p.ClusterContextForIssues([]string{"shop"}, nil, nil); cc != nil {
		t.Fatalf("expected nil cluster context, got %+v", cc)
	}
	if wc := p.ActiveChaosForWorkload("shop", nil, map[string]string{"app": "checkout"}, nil, true, nil, nil); wc != nil {
		t.Fatalf("expected nil workload chaos context, got %+v", wc)
	}
	for _, i := range Compose(p, Filters{Namespaces: []string{"shop"}, Grouped: true}) {
		if f := findChaosFact(i); f != nil {
			t.Errorf("unexpected chaos fact without CRDs: %+v", f)
		}
	}
}

func TestChaosMeshRBACForbiddenReads(t *testing.T) {
	defer k8s.ResetTestState()
	defer k8s.ResetTestDynamicState()

	if err := k8s.InitTestResourceCache(fake.NewClientset(oomDeploymentFixtures()...)); err != nil {
		t.Fatal(err)
	}
	tVal := true
	sched := makeChaosObj("Schedule", "chaos-ops", "kill-sched", map[string]any{
		"schedule": "@every 2m",
		"type":     "StressChaos",
		"stressChaos": map[string]any{
			"selector":  map[string]any{"namespaces": []any{"shop"}, "labelSelectors": map[string]any{"app": "checkout"}},
			"stressors": map[string]any{"memory": map[string]any{"workers": int64(1)}},
		},
	}, map[string]any{"time": time.Now().UTC().Format(time.RFC3339)}, nil)
	crossNS := makeChaosObj("StressChaos", "chaos-ops", "cross-ns-burn", map[string]any{
		"selector":  map[string]any{"namespaces": []any{"shop"}, "labelSelectors": map[string]any{"app": "checkout"}},
		"stressors": map[string]any{"memory": map[string]any{"workers": int64(1)}},
	}, activeChaosStatus("shop/checkout-pod-1"), nil, metav1.OwnerReference{
		APIVersion: chaosMeshGroup + "/v1alpha1",
		Kind:       "Schedule",
		Name:       "kill-sched",
		Controller: &tVal,
	})
	sameNS := makeChaosObj("StressChaos", "shop", "local-burn", map[string]any{
		"selector":  map[string]any{"namespaces": []any{"shop"}, "labelSelectors": map[string]any{"app": "checkout"}},
		"stressors": map[string]any{"cpu": map[string]any{"workers": int64(2)}},
	}, activeChaosStatus("shop/checkout-pod-1"), nil)

	initChaosMeshDynamicCache(t, sched, crossNS, sameNS)
	p := NewCacheProviderFor(k8s.Current())

	// Caller A: can read shop (including chaos CRDs in shop), cannot read chaos-ops.
	shopOnlyRelated := func(ref Ref) bool { return ref.Namespace == "shop" }
	shopOnlyEvidence := func(r EvidenceRead) bool { return r.Namespace == "shop" }
	gotA := Compose(p, Filters{
		Namespaces:      []string{"shop"},
		Grouped:         true,
		CanReadRelated:  shopOnlyRelated,
		CanReadEvidence: shopOnlyEvidence,
	})
	var factA *issuesapi.DiagnosticFact
	for _, i := range gotA {
		if i.Name == "checkout" {
			if f := findChaosFact(i); f != nil {
				factA = f
			}
		}
	}
	if factA == nil {
		t.Fatalf("expected caller A to see local shop StressChaos")
	}
	if strings.Contains(factA.Message, "chaos-ops") || strings.Contains(factA.Message, "cross-ns-burn") || strings.Contains(factA.Message, "kill-sched") {
		t.Fatalf("caller A saw forbidden chaos-ops objects: %q", factA.Message)
	}
	if !strings.Contains(factA.Message, "shop/local-burn") {
		t.Errorf("caller A missing readable shop/local-burn: %q", factA.Message)
	}

	// Caller B: can read shop Pods/Deployments, but forbidden from chaos-mesh.org CRDs.
	noChaosEvidence := func(r EvidenceRead) bool {
		return r.Group != chaosMeshGroup
	}
	gotB := Compose(p, Filters{
		Namespaces:      []string{"shop"},
		Grouped:         true,
		CanReadRelated:  func(Ref) bool { return true },
		CanReadEvidence: noChaosEvidence,
	})
	for _, i := range gotB {
		if f := findChaosFact(i); f != nil {
			t.Fatalf("caller without chaos-mesh.org RBAC must not see chaos fact: %+v", f)
		}
	}
	if ccB := p.ClusterContextForIssues([]string{"shop"}, nil, func(group, _, _ string) bool { return group != chaosMeshGroup }); ccB != nil {
		t.Fatalf("caller without chaos-mesh.org RBAC must not see cluster chaos context: %+v", ccB)
	}

	// Caller C: can read stresschaos in chaos-ops, but NOT schedules in chaos-ops — ScheduledBy must be stripped.
	ccC := p.ClusterContextForIssues([]string{"shop"}, nil, func(group, resource, ns string) bool {
		return group == chaosMeshGroup && resource == "stresschaos" && ns == "chaos-ops"
	})
	if ccC == nil || ccC.ActiveChaos == nil || len(ccC.ActiveChaos.Experiments) != 1 {
		t.Fatalf("caller C cluster context = %+v, want only cross-ns-burn", ccC)
	}
	if ccC.ActiveChaos.Experiments[0].ScheduledBy != nil {
		t.Errorf("unreadable Schedule leaked via ScheduledBy: %+v", ccC.ActiveChaos.Experiments[0].ScheduledBy)
	}

	// SkipPodTemplateContext must skip chaos enrichment, and RedactIssueRelatedRefs must strip unreadable chaos facts.
	skipped := Compose(p, Filters{Namespaces: []string{"shop"}, Grouped: true, SkipPodTemplateContext: true})
	for _, i := range skipped {
		if f := findChaosFact(i); f != nil {
			t.Fatalf("SkipPodTemplateContext=true must skip chaos enrichment, got %+v", f)
		}
	}
	redacted := RedactIssueRelatedRefs(gotA[0], func(ref Ref) bool { return ref.Group != chaosMeshGroup })
	if f := findChaosFact(redacted); f != nil {
		t.Fatalf("RedactIssueRelatedRefs must drop active_chaos_experiment when refs are unreadable: %+v", f)
	}
}

func TestChaosMeshRecentOneShotNodeSelectorsAndLivePods(t *testing.T) {
	defer k8s.ResetTestState()
	defer k8s.ResetTestDynamicState()

	recentApply := time.Now().Add(-3 * time.Minute).UTC().Format(time.RFC3339)
	nodeGPU := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-gpu", Labels: map[string]string{"pool": "gpu"}}}
	nodeCPU := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-cpu", Labels: map[string]string{"pool": "cpu"}}}
	podGPU := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "api-gpu", Namespace: "shop", Labels: map[string]string{"app": "api"}},
		Spec:       corev1.PodSpec{NodeName: "node-gpu"},
	}
	podCPU := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "api-cpu", Namespace: "shop", Labels: map[string]string{"app": "api"}},
		Spec:       corev1.PodSpec{NodeName: "node-cpu"},
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(nodeGPU, nodeCPU, podGPU, podCPU)); err != nil {
		t.Fatal(err)
	}

	// Recent completed one-shot container-kill (3m ago) stays surfaced to explain fresh restarts.
	recentKill := makeChaosObj("PodChaos", "shop", "recent-container-kill", map[string]any{
		"action":   "container-kill",
		"selector": map[string]any{"namespaces": []any{"shop"}, "labelSelectors": map[string]any{"app": "api"}},
	}, map[string]any{
		"conditions": []any{
			map[string]any{"type": "Selected", "status": "True"},
			map[string]any{"type": "AllInjected", "status": "True", "lastTransitionTime": recentApply},
		},
		"experiment": map[string]any{
			"desiredPhase": "Run",
			"containerRecords": []any{
				map[string]any{
					"id":    "shop/api-gpu/app",
					"phase": "Injected",
					"events": []any{
						map[string]any{"type": "Succeeded", "operation": "Apply", "timestamp": recentApply},
					},
				},
			},
		},
	}, nil)

	// nodeSelectors-scoped NetworkChaos (no records yet) must only match pod on pool=gpu when caller can read Nodes.
	nodeScoped := makeChaosObj("NetworkChaos", "shop", "gpu-net-loss", map[string]any{
		"action": "loss",
		"selector": map[string]any{
			"namespaces":     []any{"shop"},
			"labelSelectors": map[string]any{"app": "api"},
			"nodeSelectors":  map[string]any{"pool": "gpu"},
		},
	}, activeChaosStatus(), nil)

	initChaosMeshDynamicCache(t, recentKill, nodeScoped)
	p := NewCacheProviderFor(k8s.Current())

	// api-gpu with Node read access: matches both recent-container-kill AND gpu-net-loss.
	ctxGPU := p.ActiveChaosForWorkload("shop", []*corev1.Pod{podGPU}, nil, nil, false, nil, nil)
	if ctxGPU == nil || len(ctxGPU.Experiments) != 2 {
		t.Fatalf("podGPU active chaos = %+v, want 2 (recent-container-kill + gpu-net-loss)", ctxGPU)
	}
	// api-gpu WITHOUT Node read access: gpu-net-loss selector cannot be evaluated, while recent-container-kill still matches via containerRecords!
	ctxGPUNoNode := p.ActiveChaosForWorkload("shop", []*corev1.Pod{podGPU}, nil, nil, false, nil, func(kind, _ string) bool { return kind != "Node" })
	if ctxGPUNoNode == nil || len(ctxGPUNoNode.Experiments) != 1 || ctxGPUNoNode.Experiments[0].Ref.Name != "recent-container-kill" {
		t.Fatalf("podGPU without Node RBAC = %+v, want only recent-container-kill via containerRecords", ctxGPUNoNode)
	}
	// api-cpu: neither matches (containerRecords only injected api-gpu; nodeSelectors requires pool=gpu).
	if ctxCPU := p.ActiveChaosForWorkload("shop", []*corev1.Pod{podCPU}, nil, nil, false, nil, nil); ctxCPU != nil {
		t.Fatalf("podCPU active chaos = %+v, want nil", ctxCPU)
	}
	// Non-pod-template resource with 0 pods (hasTemplate=false) must NOT match namespace-wide chaos.
	if ctxNoTemplate := p.ActiveChaosForWorkload("shop", nil, nil, nil, false, nil, nil); ctxNoTemplate != nil {
		t.Fatalf("non-pod-template object with 0 pods must not match chaos: %+v", ctxNoTemplate)
	}

	// Rune-safe truncation must not split multibyte UTF-8.
	truncated := truncateChaosField("αβγδεζηθ", 5)
	if truncated != "αβγδ…" {
		t.Errorf("truncateChaosField multibyte = %q, want %q", truncated, "αβγδ…")
	}
}

func TestChaosMeshInjectedWaitPeerRecordsFieldSelectorsAndPodKillLineage(t *testing.T) {
	defer k8s.ResetTestState()
	defer k8s.ResetTestDynamicState()

	tVal := true
	recentApplyTime := time.Now().Add(-2 * time.Minute)
	recentApply := recentApplyTime.UTC().Format(time.RFC3339)
	workerAReplacement := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "worker-a-rs1-new99",
			Namespace:         "shop",
			CreationTimestamp: metav1.NewTime(recentApplyTime.Add(30 * time.Second)),
			Labels:            map[string]string{"app": "worker"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "worker-a-rs1", UID: "rs1", Controller: &tVal,
			}},
		},
		Spec: corev1.PodSpec{ServiceAccountName: "worker-sa"},
	}
	workerAOlderSibling := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "worker-a-rs1-old01",
			Namespace:         "shop",
			CreationTimestamp: metav1.NewTime(recentApplyTime.Add(-10 * time.Minute)),
			Labels:            map[string]string{"app": "worker"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "worker-a-rs1", UID: "rs1", Controller: &tVal,
			}},
		},
		Spec: corev1.PodSpec{ServiceAccountName: "other-sa"},
	}
	workerB := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "worker-b-rs2-abc11",
			Namespace: "shop",
			Labels:    map[string]string{"app": "worker"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "worker-b-rs2", UID: "rs2", Controller: &tVal,
			}},
		},
		Spec: corev1.PodSpec{ServiceAccountName: "other-sa"},
	}
	peerA := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "db-0", Namespace: "data", Labels: map[string]string{"app": "db"}}}
	peerB := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "db-1", Namespace: "data", Labels: map[string]string{"app": "db"}}}
	if err := k8s.InitTestResourceCache(fake.NewClientset(workerAReplacement, workerAOlderSibling, workerB, peerA, peerB)); err != nil {
		t.Fatal(err)
	}

	// 1. Injected/Wait during Stop keeps fault visible as recovering.
	waitRecovering := makeChaosObj("NetworkChaos", "shop", "net-wait", map[string]any{
		"action":    "delay",
		"direction": "to",
		"selector":  map[string]any{"namespaces": []any{"shop"}, "labelSelectors": map[string]any{"app": "worker"}},
		"target": map[string]any{
			"mode":     "one",
			"selector": map[string]any{"namespaces": []any{"data"}, "labelSelectors": map[string]any{"app": "db"}},
		},
	}, map[string]any{
		"conditions": []any{map[string]any{"type": "AllInjected", "status": "True"}},
		"experiment": map[string]any{
			"desiredPhase": "Stop",
			"containerRecords": []any{
				map[string]any{"id": "shop/worker-a-rs1-new99", "selectorKey": ".", "phase": "Injected/Wait"},
				map[string]any{"id": "data/db-0", "selectorKey": ".Target", "phase": "Injected"},
			},
		},
	}, nil)

	// 2. Recent namespace-wide pod-kill that killed worker-a-rs1-old00 matches worker-a-rs1-new99, NOT worker-b.
	podKill := makeChaosObj("PodChaos", "shop", "one-shot-kill", map[string]any{
		"action":   "pod-kill",
		"mode":     "one",
		"selector": map[string]any{"namespaces": []any{"shop"}, "labelSelectors": map[string]any{"app": "worker"}},
	}, map[string]any{
		"conditions": []any{map[string]any{"type": "AllInjected", "status": "True", "lastTransitionTime": recentApply}},
		"experiment": map[string]any{
			"desiredPhase": "Run",
			"containerRecords": []any{
				map[string]any{"id": "shop/worker-a-rs1-old00", "phase": "Injected"},
			},
		},
	}, nil)

	// 3. Unknown fieldSelector must fail closed; spec.serviceAccountName matches only worker-a.
	unknownField := makeChaosObj("StressChaos", "shop", "unknown-field", map[string]any{
		"selector": map[string]any{
			"namespaces":     []any{"shop"},
			"fieldSelectors": map[string]any{"spec.priorityClassName": "high"},
		},
		"stressors": map[string]any{"cpu": map[string]any{"workers": int64(1)}},
	}, activeChaosStatus(), nil)
	saField := makeChaosObj("StressChaos", "shop", "sa-field", map[string]any{
		"selector": map[string]any{
			"namespaces":     []any{"shop"},
			"fieldSelectors": map[string]any{"spec.serviceAccountName": "worker-sa"},
		},
		"stressors": map[string]any{"cpu": map[string]any{"workers": int64(1)}},
	}, activeChaosStatus(), nil)

	initChaosMeshDynamicCache(t, waitRecovering, podKill, unknownField, saField)
	p := NewCacheProviderFor(k8s.Current())

	// worker-a matches waitRecovering (Injected/Wait), podKill (same RS prefix), and saField (NOT unknownField).
	ctxA := p.ActiveChaosForWorkload("shop", []*corev1.Pod{workerAReplacement}, nil, nil, false, nil, nil)
	if ctxA == nil || len(ctxA.Experiments) != 3 {
		t.Fatalf("worker-a active chaos = %+v, want 3 (net-wait, one-shot-kill, sa-field)", ctxA)
	}
	// worker-a older living sibling created BEFORE the kill must NOT match one-shot-kill.
	if ctxOlder := p.ActiveChaosForWorkload("shop", []*corev1.Pod{workerAOlderSibling}, nil, nil, false, nil, nil); ctxOlder != nil {
		t.Fatalf("worker-a older sibling created before pod-kill = %+v, want nil", ctxOlder)
	}
	// worker-b matches NONE (different RS prefix for pod-kill, not in net-wait records, different SA, unknownField fails closed).
	if ctxB := p.ActiveChaosForWorkload("shop", []*corev1.Pod{workerB}, nil, nil, false, nil, nil); ctxB != nil {
		t.Fatalf("worker-b active chaos = %+v, want nil", ctxB)
	}
	// peerA (data/db-0) matches net-wait via .Target record as peer (state=recovering, InjectedPods=0); peerB (data/db-1) does NOT match!
	ctxPeerA := p.ActiveChaosForWorkload("data", []*corev1.Pod{peerA}, nil, nil, false, nil, nil)
	if ctxPeerA == nil || len(ctxPeerA.Experiments) != 1 || ctxPeerA.Experiments[0].Ref.Name != "net-wait" || ctxPeerA.Experiments[0].InjectedPods != 0 {
		t.Fatalf("peerA active chaos = %+v, want net-wait with InjectedPods=0 (peer impact)", ctxPeerA)
	}
	if ctxPeerB := p.ActiveChaosForWorkload("data", []*corev1.Pod{peerB}, nil, nil, false, nil, nil); ctxPeerB != nil {
		t.Fatalf("peerB active chaos = %+v, want nil (not in .Target records)", ctxPeerB)
	}

	// StatefulSet "worker" must NOT treat a killed "worker-canary-0" pod as its sibling,
	// and direction="from" must mark .Target as injected while keeping stopping faults alive on .Target Injected/Wait.
	stsWorker := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "worker-0",
			Namespace: "shop",
			Labels:    map[string]string{"app": "worker"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "StatefulSet", Name: "worker", UID: "sts-1", Controller: &tVal,
			}},
		},
		Spec: corev1.PodSpec{SchedulerName: "custom-sched"},
	}
	canaryKill := makeChaosObj("PodChaos", "shop", "kill-canary", map[string]any{
		"action":   "pod-kill",
		"selector": map[string]any{"namespaces": []any{"shop"}, "labelSelectors": map[string]any{"app": "worker"}},
	}, map[string]any{
		"conditions": []any{map[string]any{"type": "AllInjected", "status": "True", "lastTransitionTime": recentApply}},
		"experiment": map[string]any{
			"desiredPhase":     "Run",
			"containerRecords": []any{map[string]any{"id": "shop/worker-canary-0", "phase": "Injected"}},
		},
	}, nil)
	fromTargetWait := makeChaosObj("NetworkChaos", "shop", "net-from-wait", map[string]any{
		"action":    "delay",
		"direction": "from",
		"selector":  map[string]any{"namespaces": []any{"shop"}, "labelSelectors": map[string]any{"app": "worker"}},
		"target":    map[string]any{"mode": "one", "selector": map[string]any{"namespaces": []any{"data"}, "labelSelectors": map[string]any{"app": "db"}}},
	}, map[string]any{
		"experiment": map[string]any{
			"desiredPhase": "Stop",
			"containerRecords": []any{
				map[string]any{"id": "shop/worker-0", "selectorKey": ".", "phase": "Not Injected"},
				map[string]any{"id": "data/db-0", "selectorKey": ".Target", "phase": "Injected/Wait"},
			},
		},
	}, nil)
	// Stopping direction="to" whose source has recovered must NOT stay active solely due to a .Target peer record.
	recoveredToSource := makeChaosObj("NetworkChaos", "shop", "net-to-recovered", map[string]any{
		"action":    "delay",
		"direction": "to",
		"selector":  map[string]any{"namespaces": []any{"shop"}, "labelSelectors": map[string]any{"app": "worker"}},
		"target":    map[string]any{"mode": "one", "selector": map[string]any{"namespaces": []any{"data"}, "labelSelectors": map[string]any{"app": "db"}}},
	}, map[string]any{
		"experiment": map[string]any{
			"desiredPhase": "Stop",
			"containerRecords": []any{
				map[string]any{"id": "shop/worker-0", "selectorKey": ".", "phase": "Not Injected"},
				map[string]any{"id": "data/db-0", "selectorKey": ".Target", "phase": "Injected"},
			},
		},
	}, nil)
	// Running-only podPhaseSelectors must NOT match a pod whose status.phase is empty.
	runningOnly := makeChaosObj("StressChaos", "shop", "running-only", map[string]any{
		"selector": map[string]any{
			"namespaces":        []any{"shop"},
			"labelSelectors":    map[string]any{"app": "worker"},
			"podPhaseSelectors": []any{"Running"},
		},
		"stressors": map[string]any{"cpu": map[string]any{"workers": int64(1)}},
	}, activeChaosStatus(), nil)
	schedNameField := makeChaosObj("StressChaos", "shop", "sched-field", map[string]any{
		"selector": map[string]any{
			"namespaces":     []any{"shop"},
			"fieldSelectors": map[string]any{"spec.schedulerName": "custom-sched"},
		},
		"stressors": map[string]any{"cpu": map[string]any{"workers": int64(1)}},
	}, activeChaosStatus(), nil)
	k8s.ResetTestDynamicState()
	if err := k8s.InitTestResourceCache(fake.NewClientset(stsWorker, peerA)); err != nil {
		t.Fatal(err)
	}
	initChaosMeshDynamicCache(t, canaryKill, fromTargetWait, recoveredToSource, runningOnly, schedNameField)
	p2 := NewCacheProviderFor(k8s.Current())
	ctxSts := p2.ActiveChaosForWorkload("shop", []*corev1.Pod{stsWorker}, nil, nil, false, nil, nil)
	if ctxSts == nil || len(ctxSts.Experiments) != 2 {
		t.Fatalf("stsWorker active chaos = %+v, want 2 (sched-field + net-from-wait peer, NOT kill-canary)", ctxSts)
	}
	for _, e := range ctxSts.Experiments {
		if e.Ref.Name == "kill-canary" {
			t.Errorf("StatefulSet worker-0 falsely matched killed worker-canary-0")
		}
		if e.Ref.Name == "net-from-wait" && e.InjectedPods > 0 {
			t.Errorf("direction=from source pod must not have InjectedPods > 0")
		}
	}
	ctxFromTarget := p2.ActiveChaosForWorkload("data", []*corev1.Pod{peerA}, nil, nil, false, nil, nil)
	if ctxFromTarget == nil || len(ctxFromTarget.Experiments) != 1 || ctxFromTarget.Experiments[0].Ref.Name != "net-from-wait" || ctxFromTarget.Experiments[0].State != issuesapi.ChaosStateRecovering || ctxFromTarget.Experiments[0].InjectedPods != 1 {
		t.Fatalf("direction=from .Target with Injected/Wait = %+v, want net-from-wait recovering with 1 injected pod", ctxFromTarget)
	}
}

func TestChaosContextForResourcesAggregationCronJobAndLazyNodeAccess(t *testing.T) {
	t.Cleanup(func() {
		k8s.ResetTestDynamicState()
		k8s.ResetTestState()
	})
	isCtrl := true
	svcA := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "svc-a", Namespace: "shop"},
		Spec:       corev1.ServiceSpec{Selector: map[string]string{"app": "web", "shard": "a"}},
	}
	svcB := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "svc-b", Namespace: "shop"},
		Spec:       corev1.ServiceSpec{Selector: map[string]string{"app": "web", "shard": "b"}},
	}
	svcExt := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "svc-ext", Namespace: "shop"},
		Spec: corev1.ServiceSpec{
			Type:         corev1.ServiceTypeExternalName,
			ExternalName: "example.com",
			Selector:     map[string]string{"app": "web", "shard": "a"},
		},
	}
	podA := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "web-a-0", Namespace: "shop", Labels: map[string]string{"app": "web", "shard": "a"}},
		Spec:       corev1.PodSpec{NodeName: "node-1"},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	podB := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "web-b-0", Namespace: "shop", Labels: map[string]string{"app": "web", "shard": "b"}},
		Spec:       corev1.PodSpec{NodeName: "node-1"},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	cj := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "shop", UID: types.UID("cj-1")},
		Spec: batchv1.CronJobSpec{
			Schedule: "0 * * * *",
			JobTemplate: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"job": "nightly"}}},
				},
			},
		},
	}
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: "nightly-1", Namespace: "shop", UID: types.UID("job-1"),
			OwnerReferences: []metav1.OwnerReference{{Kind: "CronJob", Name: "nightly", UID: types.UID("cj-1"), Controller: &isCtrl}},
		},
	}
	cjPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "nightly-1-abc", Namespace: "shop", Labels: map[string]string{"job": "nightly"},
			OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: "nightly-1", UID: types.UID("job-1"), Controller: &isCtrl}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}

	var chaosObjs []*unstructured.Unstructured
	// 12 NetworkChaos experiments targeting both services; exp-00 has distinct injected pods on svc-a and svc-b.
	for i := 0; i < 12; i++ {
		status := activeChaosStatus()
		if i == 0 {
			status = map[string]any{
				"conditions": []any{
					map[string]any{"type": "Selected", "status": "True"},
					map[string]any{"type": "AllInjected", "status": "True"},
				},
				"experiment": map[string]any{
					"desiredPhase": "Run",
					"containerRecords": []any{
						map[string]any{"id": "shop/web-a-0", "phase": "Injected"},
						map[string]any{"id": "shop/web-b-0", "phase": "Injected"},
					},
				},
			}
		}
		chaosObjs = append(chaosObjs, makeChaosObj("NetworkChaos", "chaos-ops", fmt.Sprintf("exp-%02d", i), map[string]any{
			"action":   "delay",
			"delay":    map[string]any{"latency": "50ms"},
			"selector": map[string]any{"namespaces": []any{"shop"}, "labelSelectors": map[string]any{"app": "web"}},
		}, status, nil))
	}
	// CronJob pod chaos with containerRecords.
	cjChaos := makeChaosObj("StressChaos", "chaos-ops", "cj-stress", map[string]any{
		"selector":  map[string]any{"namespaces": []any{"shop"}, "labelSelectors": map[string]any{"job": "nightly"}},
		"stressors": map[string]any{"cpu": map[string]any{"workers": int64(1)}},
	}, map[string]any{
		"conditions": []any{
			map[string]any{"type": "Selected", "status": "True"},
			map[string]any{"type": "AllInjected", "status": "True"},
		},
		"experiment": map[string]any{
			"desiredPhase":     "Run",
			"containerRecords": []any{map[string]any{"id": "shop/nightly-1-abc/worker", "phase": "Injected"}},
		},
	}, nil)
	chaosObjs = append(chaosObjs, cjChaos)

	if err := k8s.InitTestResourceCache(fake.NewClientset(svcA, svcB, svcExt, podA, podB, cj, job, cjPod)); err != nil {
		t.Fatal(err)
	}
	initChaosMeshDynamicCache(t, chaosObjs...)
	p := NewCacheProviderFor(k8s.Current())

	// 1. Multi-Service aggregation preserves exact Omitted (12 - 10 = 2) and sums distinct injected pods across both Services (2).
	agg := p.ChaosContextForResources([]Ref{
		{Kind: "Service", Namespace: "shop", Name: "svc-a"},
		{Kind: "Service", Namespace: "shop", Name: "svc-b"},
	}, "hint", nil, nil, nil)
	if agg == nil || len(agg.Experiments) != maxClusterChaosExperiments || agg.Omitted != 2 {
		t.Fatalf("aggregated chaos = %+v, want %d experiments with Omitted=2", agg, maxClusterChaosExperiments)
	}
	if got := agg.Experiments[0]; got.Ref.Name != "exp-00" || got.InjectedPods != 2 {
		t.Errorf("exp-00 across two Services = %+v, want InjectedPods=2", got)
	}

	// 2. Service read gate blocks Service pod lookup when caller cannot read the Service.
	deniedSvc := p.ChaosContextForResource("", "Service", "shop", "svc-a", func(ref Ref) bool {
		return ref.Kind != "Service"
	}, nil, nil)
	if deniedSvc != nil {
		t.Errorf("expected nil when caller cannot read Service, got %+v", deniedSvc)
	}

	// 2b. ExternalName Services must never match pod chaos even if a stale selector is set
	// (neither via SelectedPodsForService, template fallback, nor issue enrichment).
	if pods := p.SelectedPodsForService("shop", "svc-ext"); len(pods) != 0 {
		t.Errorf("SelectedPodsForService(ExternalName) = %+v, want empty", pods)
	}
	if extCtx := p.ChaosContextForResource("", "Service", "shop", "svc-ext", nil, nil, nil); extCtx != nil {
		t.Errorf("expected nil for ExternalName Service, got %+v", extCtx)
	}
	extIssue := Issue{
		ID: "ext-svc-issue", Severity: issuesapi.SeverityWarning, Category: issuesapi.CategoryServiceNoEndpoints,
		Kind: "Service", Namespace: "shop", Name: "svc-ext",
	}
	enrichedExt := enrichChaosMeshContext([]Issue{extIssue}, []Issue{extIssue}, p, chaosAccess{}, false)
	if len(enrichedExt) != 1 || findChaosFact(enrichedExt[0]) != nil {
		t.Errorf("ExternalName Service issue falsely blamed on pod chaos: %+v", enrichedExt)
	}

	// 3. CronJob resolves owned Job -> Pod and surfaces injecting state.
	cjCtx := p.ChaosContextForResource("batch", "CronJob", "shop", "nightly", nil, nil, nil)
	if cjCtx == nil || len(cjCtx.Experiments) != 1 || cjCtx.Experiments[0].Ref.Name != "cj-stress" || cjCtx.Experiments[0].State != issuesapi.ChaosStateInjecting || cjCtx.Experiments[0].InjectedPods != 1 {
		t.Fatalf("CronJob chaos = %+v, want cj-stress injecting with 1 injected pod", cjCtx)
	}

	// 4. Hidden/unreadable experiments must NOT trigger a Node cluster-scoped access check (no timing side-channel).
	nodeChecked := false
	hidden := p.ActiveChaosForWorkload("shop", []*corev1.Pod{podA}, nil, nil, false,
		func(group, resource, namespace string) bool { return false },
		func(kind, group string) bool {
			nodeChecked = true
			return false
		},
	)
	if hidden != nil {
		t.Errorf("expected nil for unreadable experiments, got %+v", hidden)
	}
	if nodeChecked {
		t.Errorf("unreadable experiments triggered cluster-scoped Node access check")
	}
}
