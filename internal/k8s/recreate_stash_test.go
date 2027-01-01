package k8s

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	toolscache "k8s.io/client-go/tools/cache"

	"github.com/skyhook-io/radar/internal/timeline"
)

func testDeployment(uid, image string, created time.Time) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "web",
			Namespace:         "shop",
			UID:               types.UID(uid),
			CreationTimestamp: metav1.NewTime(created),
		},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "web", Image: image}},
				},
			},
		},
	}
}

// Delete + recreate under the same name must produce an add event that
// carries the diff against the deleted predecessor, marked ReasonRecreated.
func TestRecreateJoin_DeleteThenRecreateCarriesDiff(t *testing.T) {
	state := newConnectionCache()
	state.initialSyncComplete.Store(true)

	timeline.ResetStore()
	defer timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}

	oldDep := testDeployment("uid-1", "nginx:1.0", time.Now().Add(-time.Hour))
	state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "Deployment", "shop", "web", "uid-1", "delete", nil, oldDep, nil, false, false)

	newDep := testDeployment("uid-2", "nginx:2.0", time.Now())
	state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "Deployment", "shop", "web", "uid-2", "add", nil, newDep, nil, false, false)

	events, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{
		Kinds: []string{"Deployment"}, Namespaces: []string{"shop"},
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	var add, del *timeline.TimelineEvent
	for i := range events {
		switch events[i].EventType {
		case timeline.EventTypeAdd:
			add = &events[i]
		case timeline.EventTypeDelete:
			del = &events[i]
		}
	}
	if del == nil {
		t.Fatal("delete event missing — the timeline must keep the raw delete")
	}
	if add == nil {
		t.Fatal("add event missing")
	}
	if add.Reason != timeline.ReasonRecreated {
		t.Fatalf("add.Reason = %q, want %q", add.Reason, timeline.ReasonRecreated)
	}
	if add.Diff == nil || len(add.Diff.Fields) == 0 {
		t.Fatalf("recreate add carries no diff: %+v", add)
	}
	if !strings.HasPrefix(add.Diff.Summary, "recreated with changes: ") {
		t.Fatalf("summary = %q, want 'recreated with changes: …' prefix", add.Diff.Summary)
	}
	foundImage := false
	for _, f := range add.Diff.Fields {
		if strings.Contains(strings.ToLower(f.Path), "image") {
			foundImage = true
		}
	}
	if !foundImage {
		t.Fatalf("diff lacks the image change: %+v", add.Diff.Fields)
	}
}

// A re-add with the same UID is an informer replay, not a recreate.
func TestRecreateJoin_SameUIDReAdd_NoJoin(t *testing.T) {
	state := newConnectionCache()
	state.initialSyncComplete.Store(true)

	timeline.ResetStore()
	defer timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}

	dep := testDeployment("uid-1", "nginx:1.0", time.Now())
	state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "Deployment", "shop", "web", "uid-1", "delete", nil, dep, nil, false, false)
	state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "Deployment", "shop", "web", "uid-1", "add", nil, dep, nil, false, false)

	events, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{
		Kinds: []string{"Deployment"}, EventTypes: []timeline.EventType{timeline.EventTypeAdd},
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	for _, e := range events {
		if e.Reason == timeline.ReasonRecreated {
			t.Fatalf("same-UID re-add must not join: %+v", e)
		}
	}
}

func TestRecreateJoin_CrossGroupAddDoesNotConsumeDeletedService(t *testing.T) {
	state := newConnectionCache()
	state.initialSyncComplete.Store(true)

	timeline.ResetStore()
	defer timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}

	deletedCore := &corev1.Service{ObjectMeta: metav1.ObjectMeta{
		Name:              "api",
		Namespace:         "shop",
		UID:               types.UID("core-uid-1"),
		CreationTimestamp: metav1.NewTime(time.Now().Add(-time.Hour)),
	}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80}}}}
	state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "Service", "shop", "api", "core-uid-1", "delete", nil, deletedCore, nil, false, false)

	knative := &unstructured.Unstructured{}
	knative.SetAPIVersion("serving.knative.dev/v1")
	knative.SetKind("Service")
	knative.SetNamespace("shop")
	knative.SetName("api")
	knative.SetUID(types.UID("knative-uid-1"))
	knative.SetCreationTimestamp(metav1.Now())
	state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "Service", "shop", "api", "knative-uid-1", "add", nil, knative, nil, false, false)

	recreatedCore := &corev1.Service{ObjectMeta: metav1.ObjectMeta{
		Name:              "api",
		Namespace:         "shop",
		UID:               types.UID("core-uid-2"),
		CreationTimestamp: metav1.Now(),
	}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 8080}}}}
	state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "Service", "shop", "api", "core-uid-2", "add", nil, recreatedCore, nil, false, false)

	events, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{
		Kinds: []string{"Service"}, EventTypes: []timeline.EventType{timeline.EventTypeAdd},
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("add events = %d, want 2: %+v", len(events), events)
	}
	var knativeAdd, coreRecreate *timeline.TimelineEvent
	for i := range events {
		switch events[i].UID {
		case "knative-uid-1":
			knativeAdd = &events[i]
		case "core-uid-2":
			coreRecreate = &events[i]
		}
	}
	if knativeAdd == nil || knativeAdd.APIVersion != "serving.knative.dev/v1" || knativeAdd.Reason == timeline.ReasonRecreated {
		t.Fatalf("cross-group add was treated as a recreate: %+v", knativeAdd)
	}
	if coreRecreate == nil || coreRecreate.Reason != timeline.ReasonRecreated || coreRecreate.Diff == nil || len(coreRecreate.Diff.Fields) == 0 {
		t.Fatalf("same-group core Service did not consume its recreate stash: %+v", coreRecreate)
	}
}

func TestTimelineSeenIdentity_SameGroupSharesServedVersions(t *testing.T) {
	state := newConnectionCache()
	state.initialSyncComplete.Store(true)

	timeline.ResetStore()
	defer timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}

	first := &unstructured.Unstructured{}
	first.SetAPIVersion("serving.knative.dev/v1")
	first.SetKind("Service")
	first.SetNamespace("shop")
	first.SetName("api")
	first.SetUID(types.UID("knative-v1"))
	first.SetCreationTimestamp(metav1.Now())
	state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "Service", "shop", "api", "knative-v1", "add", nil, first, nil, false, false)

	second := first.DeepCopy()
	second.SetAPIVersion("serving.knative.dev/v1beta1")
	second.SetUID(types.UID("knative-v1beta1"))
	state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "Service", "shop", "api", "knative-v1beta1", "add", nil, second, nil, false, false)

	events, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{
		Kinds: []string{"Service"}, EventTypes: []timeline.EventType{timeline.EventTypeAdd},
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(events) != 1 || events[0].UID != "knative-v1" {
		t.Fatalf("same API group across served versions should produce one add, got %+v", events)
	}
	if !timeline.GetStore().IsResourceSeen(ActiveClusterContext(), "serving.knative.dev", "Service", "shop", "api") {
		t.Fatal("Knative Service group identity should be marked seen")
	}
}

func TestTimelineSeenIdentity_CrossGroupAddsBothRecorded(t *testing.T) {
	state := newConnectionCache()
	state.initialSyncComplete.Store(true)

	timeline.ResetStore()
	defer timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}

	coreService := &corev1.Service{ObjectMeta: metav1.ObjectMeta{
		Name: "api", Namespace: "shop", UID: types.UID("core-uid"), CreationTimestamp: metav1.Now(),
	}}
	state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "Service", "shop", "api", "core-uid", "add", nil, coreService, nil, false, false)

	knativeService := &unstructured.Unstructured{}
	knativeService.SetAPIVersion("serving.knative.dev/v1")
	knativeService.SetKind("Service")
	knativeService.SetNamespace("shop")
	knativeService.SetName("api")
	knativeService.SetUID(types.UID("knative-uid"))
	knativeService.SetCreationTimestamp(metav1.Now())
	state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "Service", "shop", "api", "knative-uid", "add", nil, knativeService, nil, false, false)

	store := timeline.GetStore()
	events, err := store.Query(context.Background(), timeline.QueryOptions{
		Kinds: []string{"Service"}, EventTypes: []timeline.EventType{timeline.EventTypeAdd},
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("cross-group adds = %d, want 2: %+v", len(events), events)
	}
	if !store.IsResourceSeen(ActiveClusterContext(), "", "Service", "shop", "api") ||
		!store.IsResourceSeen(ActiveClusterContext(), "serving.knative.dev", "Service", "shop", "api") {
		t.Fatal("core and Knative Services should be independently seen")
	}
}

func TestTimelineSeenIdentity_TypedBuiltinUsesCanonicalGroup(t *testing.T) {
	state := newConnectionCache()
	state.initialSyncComplete.Store(true)

	timeline.ResetStore()
	defer timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}

	role := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{
		Name: "reader", Namespace: "shop", UID: types.UID("role-uid"), CreationTimestamp: metav1.Now(),
	}}
	state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "Role", "shop", "reader", "role-uid", "add", nil, role, nil, false, false)

	store := timeline.GetStore()
	if !store.IsResourceSeen(ActiveClusterContext(), "rbac.authorization.k8s.io", "Role", "shop", "reader") {
		t.Fatal("typed Role should use its canonical API group")
	}
	if store.IsResourceSeen(ActiveClusterContext(), "", "Role", "shop", "reader") {
		t.Fatal("typed Role must not be keyed as a core-group resource")
	}
}

func TestRecreateJoin_KnativeDeleteTombstonePreservesGroupAndObject(t *testing.T) {
	state := newConnectionCache()
	state.initialSyncComplete.Store(true)

	timeline.ResetStore()
	defer timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}

	deletedKnative := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "serving.knative.dev/v1",
		"kind":       "Service",
		"metadata": map[string]any{
			"name":              "api",
			"namespace":         "shop",
			"uid":               "knative-uid-1",
			"creationTimestamp": time.Now().Add(-time.Hour).Format(time.RFC3339),
		},
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"containers": []any{map[string]any{"image": "example/api:v1"}},
				},
			},
		},
	}}
	state.recordToTimelineStore(timeline.CaptureStore(),
		ActiveClusterContext(),
		"Service",
		"shop",
		"api",
		"knative-uid-1",
		"delete",
		nil,
		toolscache.DeletedFinalStateUnknown{Key: "shop/api", Obj: deletedKnative},
		nil,
		false, false)

	core := &corev1.Service{ObjectMeta: metav1.ObjectMeta{
		Name:              "api",
		Namespace:         "shop",
		UID:               types.UID("core-uid-1"),
		CreationTimestamp: metav1.Now(),
	}}
	state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "Service", "shop", "api", "core-uid-1", "add", nil, core, nil, false, false)

	stashed, ok := state.recreates.takeRecreateMatch("serving.knative.dev", "Service", "shop", "api", "knative-uid-2")
	if !ok {
		t.Fatal("cross-group core Service add consumed the wrapped Knative Service stash")
	}
	stashedKnative, ok := stashed.(*unstructured.Unstructured)
	if !ok {
		t.Fatalf("stashed predecessor = %T, want *unstructured.Unstructured", stashed)
	}
	if stashedKnative != deletedKnative {
		t.Fatal("recreate stash did not preserve the original unstructured tombstone object")
	}
}

func TestTakeRecreateMatch_TTLExpiry(t *testing.T) {
	state := newConnectionCache()

	state.recreates.mu.Lock()
	state.recreates.entries = make(map[string]recreateEntry)
	state.recreates.entries[recreateKey("apps", "Deployment", "shop", "web")] = recreateEntry{
		obj: testDeployment("uid-1", "nginx:1.0", time.Now()), uid: "uid-1",
		deletedAt: time.Now().Add(-recreateJoinTTL - time.Minute),
	}
	state.recreates.mu.Unlock()

	if _, ok := state.recreates.takeRecreateMatch("apps", "Deployment", "shop", "web", "uid-2"); ok {
		t.Fatal("expired stash entry must not join")
	}
	state.recreates.mu.Lock()
	remaining := len(state.recreates.entries)
	state.recreates.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expired entry should be consumed, %d left", remaining)
	}
}

func TestRecreateStash_KindGateAndReset(t *testing.T) {
	state := newConnectionCache()

	state.recreates.stashDeletedForRecreate("", "Pod", "shop", "p", "uid-1", &corev1.Pod{})
	if _, ok := state.recreates.takeRecreateMatch("", "Pod", "shop", "p", "uid-2"); ok {
		t.Fatal("Pod is outside the stash allowlist")
	}

	state.recreates.stashDeletedForRecreate("apps", "Deployment", "shop", "web", "uid-1", testDeployment("uid-1", "nginx:1.0", time.Now()))
	state.recreates.clear()
	if _, ok := state.recreates.takeRecreateMatch("apps", "Deployment", "shop", "web", "uid-2"); ok {
		t.Fatal("reset must clear the stash")
	}
}

func TestRecreateStash_CapEviction(t *testing.T) {
	state := newConnectionCache()

	for i := 0; i < recreateStashCap+100; i++ {
		state.recreates.stashDeletedForRecreate("", "ConfigMap", "shop", fmt.Sprintf("cm-%d", i), fmt.Sprintf("uid-%d", i), &corev1.ConfigMap{})
	}
	state.recreates.mu.Lock()
	size := len(state.recreates.entries)
	state.recreates.mu.Unlock()
	if size > recreateStashCap {
		t.Fatalf("stash size %d exceeds cap %d", size, recreateStashCap)
	}
	// The newest entries must have survived eviction — recreates that matter
	// happen seconds after the delete.
	if _, ok := state.recreates.takeRecreateMatch("", "ConfigMap", "shop", fmt.Sprintf("cm-%d", recreateStashCap+99), "other-uid"); !ok {
		t.Fatal("newest entry was evicted; eviction must drop oldest first")
	}
}

// A spec-identical recreate (namespace re-apply) must NOT join: status resets
// across recreates are tautological, and a status-only "recreated with
// changes" entry reads as a config change that never happened.
func TestRecreateJoin_SpecIdenticalRecreate_NoJoin(t *testing.T) {
	state := newConnectionCache()
	state.initialSyncComplete.Store(true)

	timeline.ResetStore()
	defer timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}

	oldDep := testDeployment("uid-1", "nginx:1.0", time.Now().Add(-time.Hour))
	oldDep.Status = appsv1.DeploymentStatus{ReadyReplicas: 1, AvailableReplicas: 1}
	state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "Deployment", "shop", "web", "uid-1", "delete", nil, oldDep, nil, false, false)

	newDep := testDeployment("uid-2", "nginx:1.0", time.Now()) // same spec, fresh status
	state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "Deployment", "shop", "web", "uid-2", "add", nil, newDep, nil, false, false)

	events, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{
		Kinds: []string{"Deployment"}, EventTypes: []timeline.EventType{timeline.EventTypeAdd},
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	for _, e := range events {
		if e.Reason == timeline.ReasonRecreated {
			t.Fatalf("spec-identical recreate must not join (status-only diff): %+v", e.Diff)
		}
	}
}

// The recreate diff must cover desired state only, for typed and unstructured
// objects alike — GitOps CRDs (Application, Kustomization, HelmRelease) arrive
// unstructured, and a status leak there reintroduces status-only "recreated
// with changes" noise.
func TestStripStatusForRecreateDiff(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata":   map[string]any{"name": "web", "namespace": "argocd"},
		"spec":       map[string]any{"project": "default"},
		"status":     map[string]any{"sync": map[string]any{"status": "Synced"}},
	}}
	stripped, ok := stripStatusForRecreateDiff(u).(*unstructured.Unstructured)
	if !ok {
		t.Fatalf("unstructured input must come back unstructured, got %T", stripStatusForRecreateDiff(u))
	}
	if _, has := stripped.Object["status"]; has {
		t.Fatal("status must be stripped from the unstructured copy")
	}
	if _, has := stripped.Object["spec"]; !has {
		t.Fatal("spec must survive stripping")
	}
	if _, has := u.Object["status"]; !has {
		t.Fatal("the original object must not be mutated")
	}

	dep := testDeployment("uid-1", "nginx:1.0", time.Now())
	dep.Status = appsv1.DeploymentStatus{ReadyReplicas: 3}
	strippedDep, ok := stripStatusForRecreateDiff(dep).(*appsv1.Deployment)
	if !ok {
		t.Fatalf("typed input must come back typed, got %T", stripStatusForRecreateDiff(dep))
	}
	if strippedDep.Status.ReadyReplicas != 0 {
		t.Fatal("typed status must be zeroed in the copy")
	}
	if dep.Status.ReadyReplicas != 3 {
		t.Fatal("the original typed object must not be mutated")
	}
	if strippedDep.Spec.Template.Spec.Containers[0].Image != "nginx:1.0" {
		t.Fatal("typed spec must survive stripping")
	}

	if got := stripStatusForRecreateDiff(nil); got != nil {
		t.Fatalf("nil input must return nil, got %v", got)
	}
	notPtr := "plain"
	if got := stripStatusForRecreateDiff(notPtr); got != notPtr {
		t.Fatalf("non-pointer input must pass through unchanged, got %v", got)
	}
}
