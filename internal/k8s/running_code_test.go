package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/imagesource"
	"github.com/skyhook-io/radar/pkg/k8score"
)

func testDigest(hexChar string) string {
	return "ghcr.io/acme/api@sha256:" + strings.Repeat(hexChar, 64)
}

func testDeploymentPod(ns, name, uid, rsName, rsUID, container, image, imageID string, running bool) *corev1.Pod {
	controller := true
	status := corev1.ContainerStatus{
		Name:    container,
		Image:   image,
		ImageID: imageID,
	}
	if running {
		status.State.Running = &corev1.ContainerStateRunning{}
	} else {
		status.State.Terminated = &corev1.ContainerStateTerminated{}
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      name,
			UID:       types.UID(uid),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "ReplicaSet",
				Name:       rsName,
				UID:        types.UID(rsUID),
				Controller: &controller,
			}},
		},
		Spec: corev1.PodSpec{
			NodeName:         "node-1",
			ImagePullSecrets: []corev1.LocalObjectReference{{Name: "regcred"}},
			Containers: []corev1.Container{{
				Name:  container,
				Image: image,
			}},
		},
		Status: corev1.PodStatus{
			Phase:             corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{status},
		},
	}
}

func testDirectOwnerPod(ns, name, uid, ownerKind, ownerName, ownerUID, container, image, imageID string) *corev1.Pod {
	controller := true
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      name,
			UID:       types.UID(uid),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       ownerKind,
				Name:       ownerName,
				UID:        types.UID(ownerUID),
				Controller: &controller,
			}},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name:  container,
				Image: image,
			}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:    container,
				Image:   image,
				ImageID: imageID,
				State:   corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
			}},
		},
	}
}

func newTestRunningCodeCache(t *testing.T, objects ...runtime.Object) *ResourceCache {
	t.Helper()
	client := fake.NewClientset(objects...)
	core, err := k8score.NewResourceCache(k8score.CacheConfig{
		Client: client,
		ResourceScopes: map[string]k8score.ResourceScope{
			"deployments":  {Enabled: true},
			"replicasets":  {Enabled: true},
			"statefulsets": {Enabled: true},
			"daemonsets":   {Enabled: true},
			"pods":         {Enabled: true},
		},
	})
	if err != nil {
		t.Fatalf("NewResourceCache: %v", err)
	}
	t.Cleanup(core.Stop)
	return &ResourceCache{ResourceCache: core}
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock(t time.Time) *testClock {
	return &testClock{now: t}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return c.now
}

func (c *testClock) Add(d time.Duration) time.Time {
	return c.Now().Add(d)
}

func (c *testClock) UnixNano() int64 {
	return c.Now().UnixNano()
}

func newTestRunningCodeHarness(t *testing.T, objects ...runtime.Object) (*runningCodeTracker, *timeline.StoreBinding, *atomic.Bool, *testClock) {
	t.Helper()
	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 1000}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(timeline.ResetStore)

	binding := timeline.CaptureStore()
	cache := newTestRunningCodeCache(t, objects...)
	var synced atomic.Bool
	clock := newTestClock(time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC))

	tracker := newRunningCodeTrackerWithOptions(cache, synced.Load, binding, "test-ctx", runningCodeTrackerOptions{
		now:                   clock.Now,
		rollbackCheckInterval: 5 * time.Millisecond,
	})
	t.Cleanup(func() {
		tracker.stop()
		<-tracker.done
	})
	return tracker, binding, &synced, clock
}

func waitRunningCodeEvents(t *testing.T, binding *timeline.StoreBinding, want int) []timeline.TimelineEvent {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		store := binding.Store()
		if store != nil {
			events, err := store.Query(context.Background(), timeline.QueryOptions{
				ClusterContext: "test-ctx",
				Reasons:        []string{timeline.ReasonRunningCodeChanged},
				IncludeManaged: true,
				Limit:          100,
			})
			if err == nil && len(events) >= want {
				return events
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	store := binding.Store()
	var got int
	if store != nil {
		events, _ := store.Query(context.Background(), timeline.QueryOptions{
			ClusterContext: "test-ctx",
			Reasons:        []string{timeline.ReasonRunningCodeChanged},
			IncludeManaged: true,
			Limit:          100,
		})
		got = len(events)
	}
	t.Fatalf("timed out waiting for %d RunningCodeChanged events; got %d", want, got)
	return nil
}

func assertNoRunningCodeEvents(t *testing.T, binding *timeline.StoreBinding) {
	t.Helper()
	time.Sleep(40 * time.Millisecond)
	events, err := binding.Store().Query(context.Background(), timeline.QueryOptions{
		ClusterContext: "test-ctx",
		Reasons:        []string{timeline.ReasonRunningCodeChanged},
		IncludeManaged: true,
		Limit:          100,
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("expected 0 RunningCodeChanged events, got %d: %+v", len(events), events)
	}
}

func decodeFieldSides(t *testing.T, event timeline.TimelineEvent) (string, []RunningCodeSide, RunningCodeNewSide) {
	t.Helper()
	if event.Diff == nil || len(event.Diff.Fields) != 1 {
		t.Fatalf("expected 1 diff field, got %+v", event.Diff)
	}
	field := event.Diff.Fields[0]
	rawOld, err := json.Marshal(field.OldValue)
	if err != nil {
		t.Fatalf("marshal OldValue: %v", err)
	}
	var oldSides []RunningCodeSide
	if err := json.Unmarshal(rawOld, &oldSides); err != nil {
		t.Fatalf("unmarshal OldValue: %v", err)
	}
	rawNew, err := json.Marshal(field.NewValue)
	if err != nil {
		t.Fatalf("marshal NewValue: %v", err)
	}
	var newSide RunningCodeNewSide
	if err := json.Unmarshal(rawNew, &newSide); err != nil {
		t.Fatalf("unmarshal NewValue: %v", err)
	}
	return field.Path, oldSides, newSide
}

func TestRunningCodeTracker_TransitionsAndEdgeCases(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	controller := true
	created := metav1.NewTime(time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC))
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:         "prod",
			Name:              "api",
			UID:               "dep-api",
			CreationTimestamp: created,
			Labels:            map[string]string{"app": "api"},
		},
	}
	rs1 := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "api-rs1",
			UID:       "rs-1",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "api",
				UID:        "dep-api",
				Controller: &controller,
			}},
		},
	}
	rs2 := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "api-rs2",
			UID:       "rs-2",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "api",
				UID:        "dep-api",
				Controller: &controller,
			}},
		},
	}

	digestA := testDigest("a")
	digestB := testDigest("b")
	digestC := testDigest("c")

	tracker, binding, synced, clock := newTestRunningCodeHarness(t, dep, rs1, rs2)

	// 1. Baseline during initial sync emits nothing.
	podA1 := testDeploymentPod("prod", "api-a1", "pod-a1", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA, true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-a1"}, podA1, nil)
	assertNoRunningCodeEvents(t, binding)

	// Complete initial sync.
	synced.Store(true)

	// 2. Pod terminating with same imageID (still running -> no change; then non-running while another Pod exists) emits nothing.
	podA2 := testDeploymentPod("prod", "api-a2", "pod-a2", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA, true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-a2"}, podA2, nil)
	podA2Term := podA2.DeepCopy()
	nowMeta := metav1.NewTime(clock.Now())
	podA2Term.DeletionTimestamp = &nowMeta
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpUpdate, UID: "pod-a2"}, podA2Term, podA2)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpDelete, UID: "pod-a2"}, podA2Term, nil)
	assertNoRunningCodeEvents(t, binding)

	// 3. Started: A -> {A, B}.
	clock.Advance(time.Minute)
	podB1 := testDeploymentPod("prod", "api-b1", "pod-b1", "api-rs2", "rs-2", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB, true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-b1"}, podB1, nil)
	events := waitRunningCodeEvents(t, binding, 1)

	ev := events[0]
	wantID := fmt.Sprintf("running-code/dep-api/api/%s/%d", strings.Repeat("b", 12), clock.UnixNano())
	if ev.ID != wantID {
		t.Fatalf("event ID = %q, want %q", ev.ID, wantID)
	}
	if ev.Kind != "Deployment" || ev.APIVersion != "apps/v1" || ev.Namespace != "prod" || ev.Name != "api" || ev.UID != "dep-api" {
		t.Fatalf("unexpected identity: %+v", ev)
	}
	if ev.Labels["app"] != "api" || ev.CreatedAt == nil || !ev.CreatedAt.Equal(created.Time) {
		t.Fatalf("expected root labels and createdAt from cache, got labels=%v createdAt=%v", ev.Labels, ev.CreatedAt)
	}
	path, oldSides, newSide := decodeFieldSides(t, ev)
	if path != "running.api" || len(oldSides) != 1 || oldSides[0].Digest != digestA || oldSides[0].Unknown != "not_resolved" {
		t.Fatalf("unexpected old side: path=%q old=%+v", path, oldSides)
	}
	if newSide.Digest != digestB || newSide.Transition != RunningCodeTransitionStarted || newSide.Unknown != "not_resolved" {
		t.Fatalf("unexpected new side: %+v", newSide)
	}

	// 4. More Pods on B emits nothing.
	clock.Advance(time.Second)
	podB2 := testDeploymentPod("prod", "api-b2", "pod-b2", "api-rs2", "rs-2", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB, true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-b2"}, podB2, nil)
	time.Sleep(30 * time.Millisecond)
	if got := len(waitRunningCodeEvents(t, binding, 1)); got != 1 {
		t.Fatalf("expected still 1 event after second Pod on B, got %d", got)
	}

	// 5. Overlap old lists both digests: {A, B} -> {A, B, C}.
	clock.Advance(time.Minute)
	podC1 := testDeploymentPod("prod", "api-c1", "pod-c1", "api-rs2", "rs-2", "api", "ghcr.io/acme/api:v3", "docker-pullable://"+digestC, true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-c1"}, podC1, nil)
	events = waitRunningCodeEvents(t, binding, 2)
	_, oldSides, newSide = decodeFieldSides(t, events[0])
	if len(oldSides) != 2 || oldSides[0].Digest != digestA || oldSides[1].Digest != digestB || newSide.Digest != digestC {
		t.Fatalf("overlap mismatch: old=%+v new=%+v", oldSides, newSide)
	}
	if !strings.Contains(events[0].Diff.Summary, "2 versions") {
		t.Fatalf("expected multi-version summary, got %q", events[0].Diff.Summary)
	}

	// 6. Rollback: drop B and C so cohort becomes {A} while lastAnnounced=C -> rolled_back (old=[C], new=A) after grace period.
	clock.Advance(time.Minute)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpDelete, UID: "pod-b1"}, podB1, nil)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpDelete, UID: "pod-b2"}, podB2, nil)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpDelete, UID: "pod-c1"}, podC1, nil)
	clock.Advance(defaultRollbackGrace + time.Second)
	events = waitRunningCodeEvents(t, binding, 3)
	_, oldSides, newSide = decodeFieldSides(t, events[0])
	if len(oldSides) != 1 || oldSides[0].Digest != digestC || newSide.Digest != digestA || newSide.Transition != RunningCodeTransitionRolledBack {
		t.Fatalf("rollback mismatch: old=%+v new=%+v", oldSides, newSide)
	}
	if !strings.Contains(events[0].Diff.Summary, "rolled back to") {
		t.Fatalf("expected rollback summary, got %q", events[0].Diff.Summary)
	}

	// 7. Recreate strategy: A -> empty -> B emits with old=[A], new=B.
	clock.Advance(time.Minute)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpDelete, UID: "pod-a1"}, podA1, nil)
	time.Sleep(30 * time.Millisecond)
	if got := len(waitRunningCodeEvents(t, binding, 3)); got != 3 {
		t.Fatalf("scaling to 0 must not emit, got %d events", got)
	}
	clock.Advance(time.Minute)
	podB3 := testDeploymentPod("prod", "api-b3", "pod-b3", "api-rs2", "rs-2", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB, true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-b3"}, podB3, nil)
	events = waitRunningCodeEvents(t, binding, 4)
	_, oldSides, newSide = decodeFieldSides(t, events[0])
	if len(oldSides) != 1 || oldSides[0].Digest != digestA || newSide.Digest != digestB || newSide.Transition != RunningCodeTransitionStarted {
		t.Fatalf("recreate mismatch: old=%+v new=%+v", oldSides, newSide)
	}

	// 8. A -> B -> A emits twice (no recent-event suppression): we are on B, now go back to A.
	clock.Advance(time.Minute)
	podA3 := testDeploymentPod("prod", "api-a3", "pod-a3", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA, true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-a3"}, podA3, nil)
	events = waitRunningCodeEvents(t, binding, 5)
	_, oldSides, newSide = decodeFieldSides(t, events[0])
	if len(oldSides) != 1 || oldSides[0].Digest != digestB || newSide.Digest != digestA {
		t.Fatalf("B->A mismatch: old=%+v new=%+v", oldSides, newSide)
	}
}

func TestRunningCodeTracker_FilteringAndAttribution(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	controller := true
	rsReal := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "web-rs",
			UID:       "rs-real-uid",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "web",
				UID:        "dep-web",
				Controller: &controller,
			}},
		},
	}

	digestA := testDigest("a")
	digestB := testDigest("b")

	tracker, binding, synced, clock := newTestRunningCodeHarness(t, rsReal)
	synced.Store(true)

	// Brand-new root's first digest emits nothing.
	pod1 := testDeploymentPod("default", "web-1", "pod-1", "web-rs", "rs-real-uid", "web", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA, true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-1"}, pod1, nil)
	assertNoRunningCodeEvents(t, binding)

	// Local sha256: imageID (no repo@) is ignored.
	podLocal := testDeploymentPod("default", "web-local", "pod-local", "web-rs", "rs-real-uid", "web", "local-dev:latest", "sha256:"+strings.Repeat("d", 64), true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-local"}, podLocal, nil)
	assertNoRunningCodeEvents(t, binding)

	// RS with mismatched UID must not be attributed to dep-web.
	podMismatch := testDeploymentPod("default", "web-mismatch", "pod-mismatch", "web-rs", "rs-wrong-uid", "web", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB, true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-mismatch"}, podMismatch, nil)
	assertNoRunningCodeEvents(t, binding)

	// StatefulSet and DaemonSet direct attribution work.
	sts1 := testDirectOwnerPod("default", "db-0", "pod-db-0", "StatefulSet", "db", "sts-db", "postgres", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-db-0"}, sts1, nil)
	clock.Advance(time.Minute)
	sts2 := testDirectOwnerPod("default", "db-1", "pod-db-1", "StatefulSet", "db", "sts-db", "postgres", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-db-1"}, sts2, nil)

	ds1 := testDirectOwnerPod("default", "agent-1", "pod-ag-1", "DaemonSet", "agent", "ds-agent", "agent", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-ag-1"}, ds1, nil)
	clock.Advance(time.Minute)
	ds2 := testDirectOwnerPod("default", "agent-2", "pod-ag-2", "DaemonSet", "agent", "ds-agent", "agent", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-ag-2"}, ds2, nil)

	events := waitRunningCodeEvents(t, binding, 2)
	kinds := map[string]bool{events[0].Kind: true, events[1].Kind: true}
	if !kinds["StatefulSet"] || !kinds["DaemonSet"] {
		t.Fatalf("expected StatefulSet and DaemonSet events, got %+v", kinds)
	}
}

func TestRunningCodeTracker_BoundsAndStop(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	tracker, binding, synced, clock := newTestRunningCodeHarness(t)
	tracker.maxTrackedRoots = 1
	tracker.maxTrackedPods = 2
	synced.Store(true)

	digestA := testDigest("a")
	digestB := testDigest("b")

	// Root 1 fills the root cap.
	p1 := testDirectOwnerPod("default", "s1-0", "p1", "StatefulSet", "s1", "sts-1", "app", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "p1"}, p1, nil)

	// Root 2 is dropped by root cap.
	p2 := testDirectOwnerPod("default", "s2-0", "p2", "StatefulSet", "s2", "sts-2", "app", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "p2"}, p2, nil)
	p2b := testDirectOwnerPod("default", "s2-1", "p2b", "StatefulSet", "s2", "sts-2", "app", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "p2b"}, p2b, nil)

	tracker.mu.Lock()
	rootDrops := tracker.rootCapDrops
	tracker.mu.Unlock()
	if rootDrops < 2 {
		t.Fatalf("expected rootCapDrops >= 2, got %d", rootDrops)
	}
	assertNoRunningCodeEvents(t, binding)

	// Pod cap: add 2nd pod on root 1 (allowed), then 3rd pod on root 1 (dropped).
	p1b := testDirectOwnerPod("default", "s1-1", "p1b", "StatefulSet", "s1", "sts-1", "app", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "p1b"}, p1b, nil)
	clock.Advance(time.Minute)
	p1c := testDirectOwnerPod("default", "s1-2", "p1c", "StatefulSet", "s1", "sts-1", "app", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "p1c"}, p1c, nil)

	tracker.mu.Lock()
	podDrops := tracker.podCapDrops
	tracker.mu.Unlock()
	if podDrops != 1 {
		t.Fatalf("expected podCapDrops == 1, got %d", podDrops)
	}
	assertNoRunningCodeEvents(t, binding)

	// Stopping the tracker stops the worker goroutine and ignores further callbacks.
	tracker.stop()
	select {
	case <-tracker.done:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not exit after stop")
	}
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpDelete, UID: "p1"}, p1, nil)
	assertNoRunningCodeEvents(t, binding)
}

func TestRunningCodeTracker_ResolverErrorTimeoutRetiredAndSnapshotTrim(t *testing.T) {
	digestA := testDigest("a")
	digestB := testDigest("b")

	t.Run("snapshot trimmed to single container and resolver error falls back", func(t *testing.T) {
		var capturedJob RunningCodeJob
		var mu sync.Mutex
		prev := SetRunningCodeResolver(func(_ context.Context, job RunningCodeJob) (RunningCodeResolution, error) {
			mu.Lock()
			capturedJob = job
			mu.Unlock()
			return RunningCodeResolution{}, errors.New("boom")
		})
		t.Cleanup(func() { SetRunningCodeResolver(prev) })

		tracker, binding, synced, clock := newTestRunningCodeHarness(t)
		synced.Store(true)

		podA := testDirectOwnerPod("default", "sts-0", "p-a", "StatefulSet", "app", "sts-uid", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA)
		podA.Spec.NodeName = "node-a"
		podA.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "pull-a"}}
		podA.Spec.Containers[0].Env = []corev1.EnvVar{
			{Name: envDDGitRepoURL, Value: "https://github.com/acme/api"},
			{Name: "SECRET_TOKEN", Value: "do-not-retain"},
		}
		podA.Spec.Containers = append(podA.Spec.Containers, corev1.Container{
			Name:  "sidecar",
			Image: "envoy:v1",
			Env:   []corev1.EnvVar{{Name: envDDGitCommitSHA, Value: "1111111111111111111111111111111111111111"}},
		})
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "p-a"}, podA, nil)

		clock.Advance(time.Minute)
		podB := testDirectOwnerPod("default", "sts-1", "p-b", "StatefulSet", "app", "sts-uid", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "p-b"}, podB, nil)

		events := waitRunningCodeEvents(t, binding, 1)
		_, oldSides, newSide := decodeFieldSides(t, events[0])
		if oldSides[0].Unknown != "not_resolved" || newSide.Unknown != "not_resolved" {
			t.Fatalf("expected not_resolved on resolver error, got old=%+v new=%+v", oldSides, newSide)
		}

		mu.Lock()
		snapA := capturedJob.Snapshots[digestA]
		mu.Unlock()
		if snapA == nil || len(snapA.Spec.Containers) != 1 || snapA.Spec.Containers[0].Name != "api" {
			t.Fatalf("snapshot not trimmed to single container: %+v", snapA)
		}
		if snapA.Spec.NodeName != "node-a" || len(snapA.Spec.ImagePullSecrets) != 1 || snapA.Spec.ImagePullSecrets[0].Name != "pull-a" {
			t.Fatalf("snapshot missing nodeName or pullSecrets: %+v", snapA.Spec)
		}
		if len(snapA.Spec.Containers[0].Env) != 1 || snapA.Spec.Containers[0].Env[0].Name != envDDGitRepoURL {
			t.Fatalf("snapshot env should keep only DD_GIT_*: %+v", snapA.Spec.Containers[0].Env)
		}
	})

	t.Run("retired binding is skipped", func(t *testing.T) {
		prev := SetRunningCodeResolver(nil)
		t.Cleanup(func() { SetRunningCodeResolver(prev) })

		tracker, binding, synced, clock := newTestRunningCodeHarness(t)
		synced.Store(true)

		podA := testDirectOwnerPod("default", "sts-0", "p-a", "StatefulSet", "app", "sts-uid", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "p-a"}, podA, nil)

		// Retire the captured binding (simulates context switch / ResetStore).
		timeline.ResetStore()
		if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 1000}); err != nil {
			t.Fatalf("re-InitStore: %v", err)
		}
		newStore := timeline.GetStore()

		clock.Advance(time.Minute)
		podB := testDirectOwnerPod("default", "sts-1", "p-b", "StatefulSet", "app", "sts-uid", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "p-b"}, podB, nil)

		time.Sleep(50 * time.Millisecond)
		if !binding.Retired() {
			t.Fatal("expected captured binding to be retired")
		}
		got, err := newStore.Query(context.Background(), timeline.QueryOptions{IncludeManaged: true, Limit: 10})
		if err != nil {
			t.Fatalf("Query newStore: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("retired binding must not write into new store; got %+v", got)
		}
	})

	t.Run("stale job older than 5 minutes skips resolver", func(t *testing.T) {
		var called atomic.Bool
		prev := SetRunningCodeResolver(func(_ context.Context, _ RunningCodeJob) (RunningCodeResolution, error) {
			called.Store(true)
			return RunningCodeResolution{}, nil
		})
		t.Cleanup(func() { SetRunningCodeResolver(prev) })

		tracker, binding, _, clock := newTestRunningCodeHarness(t)
		staleJob := RunningCodeJob{
			Root:           RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "default", Name: "api", UID: "dep-1"},
			Container:      "api",
			OldDigests:     []string{digestA},
			NewDigest:      digestB,
			Images:         map[string]string{digestA: "ghcr.io/acme/api:v1", digestB: "ghcr.io/acme/api:v2"},
			Transition:     RunningCodeTransitionStarted,
			ObservedAt:     clock.Add(-6 * time.Minute),
			Binding:        binding,
			ClusterContext: "test-ctx",
		}
		tracker.enqueueJob(staleJob)

		events := waitRunningCodeEvents(t, binding, 1)
		if called.Load() {
			t.Fatal("resolver should not be called for jobs older than 5 minutes")
		}
		_, oldSides, newSide := decodeFieldSides(t, events[0])
		if oldSides[0].Unknown != "not_resolved" || newSide.Unknown != "not_resolved" {
			t.Fatalf("expected not_resolved for stale job, got old=%+v new=%+v", oldSides, newSide)
		}
	})

	t.Run("resolver timeout falls back to not_resolved", func(t *testing.T) {
		prev := SetRunningCodeResolver(func(ctx context.Context, _ RunningCodeJob) (RunningCodeResolution, error) {
			<-ctx.Done()
			return RunningCodeResolution{}, ctx.Err()
		})
		t.Cleanup(func() { SetRunningCodeResolver(prev) })

		tracker, binding, _, clock := newTestRunningCodeHarness(t)
		tracker.resolveBudget = 30 * time.Millisecond
		tracker.enqueueJob(RunningCodeJob{
			Root:           RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "default", Name: "api", UID: "dep-1"},
			Container:      "api",
			OldDigests:     []string{digestA},
			NewDigest:      digestB,
			Images:         map[string]string{digestA: "ghcr.io/acme/api:v1", digestB: "ghcr.io/acme/api:v2"},
			Transition:     RunningCodeTransitionStarted,
			ObservedAt:     clock.Now(),
			Binding:        binding,
			ClusterContext: "test-ctx",
		})

		events := waitRunningCodeEvents(t, binding, 1)
		_, oldSides, newSide := decodeFieldSides(t, events[0])
		if oldSides[0].Unknown != "not_resolved" || newSide.Unknown != "not_resolved" {
			t.Fatalf("expected not_resolved on timeout, got old=%+v new=%+v", oldSides, newSide)
		}
	})

	t.Run("full queue still writes unresolved row without blocking", func(t *testing.T) {
		gate := make(chan struct{})
		var closeGate sync.Once
		release := func() { closeGate.Do(func() { close(gate) }) }
		var entered atomic.Bool
		prev := SetRunningCodeResolver(func(ctx context.Context, _ RunningCodeJob) (RunningCodeResolution, error) {
			entered.Store(true)
			select {
			case <-gate:
			case <-ctx.Done():
			}
			return RunningCodeResolution{}, nil
		})
		t.Cleanup(func() {
			release()
			SetRunningCodeResolver(prev)
		})

		tracker, binding, _, clock := newTestRunningCodeHarness(t)
		makeJob := func(idx int) RunningCodeJob {
			return RunningCodeJob{
				Root:           RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "default", Name: "api", UID: "dep-1"},
				Container:      "api",
				OldDigests:     []string{digestA},
				NewDigest:      digestB,
				Images:         map[string]string{digestA: "ghcr.io/acme/api:v1", digestB: "ghcr.io/acme/api:v2"},
				Transition:     RunningCodeTransitionStarted,
				ObservedAt:     clock.Add(time.Duration(idx) * time.Nanosecond),
				Binding:        binding,
				ClusterContext: "test-ctx",
			}
		}

		// First job blocks the worker in resolver; fill the 64-slot queue plus 1 overflow job.
		tracker.enqueueJob(makeJob(0))
		deadline := time.Now().Add(time.Second)
		for !entered.Load() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		for i := 1; i <= runningCodeQueueSize+1; i++ {
			tracker.enqueueJob(makeJob(i))
		}

		tracker.queueMu.Lock()
		overflowCount := len(tracker.unresolved)
		tracker.queueMu.Unlock()
		if overflowCount != 1 {
			t.Fatalf("expected 1 job in unresolved overflow buffer, got %d", overflowCount)
		}

		// Release resolver gate so worker drains overflow + queued jobs.
		release()
		events := waitRunningCodeEvents(t, binding, runningCodeQueueSize+2)
		if len(events) != runningCodeQueueSize+2 {
			t.Fatalf("expected %d events, got %d", runningCodeQueueSize+2, len(events))
		}
	})
}

func TestRunningCodeTracker_LateReplicaSetAttribution(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	// Start cache WITHOUT ReplicaSet present yet.
	tracker, binding, synced, clock := newTestRunningCodeHarness(t)

	digestA := testDigest("a")
	digestB := testDigest("b")

	// Pod A arrives during initial sync while RS is not yet in cache.
	podA := testDeploymentPod("default", "api-a", "pod-a", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA, true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-a"}, podA, nil)

	// Initial sync completes before deferred ReplicaSets arrive.
	synced.Store(true)

	controller := true
	rs1 := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "api-rs1",
			UID:       "rs-1",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "api",
				UID:        "dep-api",
				Controller: &controller,
			}},
		},
	}
	// RS1 arrives: drains podA as baseline (no event emitted).
	tracker.observeChange(nil, ResourceChange{Kind: "ReplicaSet", Operation: k8score.OpAdd, UID: "rs-1"}, rs1, nil)
	assertNoRunningCodeEvents(t, binding)

	// Now Pod B arrives before RS2, then RS2 arrives -> emits A -> B.
	clock.Advance(time.Minute)
	podB := testDeploymentPod("default", "api-b", "pod-b", "api-rs2", "rs-2", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB, true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-b"}, podB, nil)
	rs2 := rs1.DeepCopy()
	rs2.Name = "api-rs2"
	rs2.UID = "rs-2"
	tracker.observeChange(nil, ResourceChange{Kind: "ReplicaSet", Operation: k8score.OpAdd, UID: "rs-2"}, rs2, nil)

	events := waitRunningCodeEvents(t, binding, 1)
	_, oldSides, newSide := decodeFieldSides(t, events[0])
	if len(oldSides) != 1 || oldSides[0].Digest != digestA || newSide.Digest != digestB {
		t.Fatalf("late RS transition mismatch: old=%+v new=%+v", oldSides, newSide)
	}
}

func TestFormatRunningCodeSummary(t *testing.T) {
	digestA := testDigest("a")
	digestB := testDigest("b")

	sideV1 := RunningCodeSide{
		Digest:     digestA,
		Repository: &imagesource.Fact{Value: "https://github.com/acme/api", Origin: imagesource.OriginOCILabel},
		Revision:   &imagesource.Fact{Value: "3f2a1bc999999999999999999999999999999999", Origin: imagesource.OriginOCILabel},
	}
	sideV2 := RunningCodeSide{
		Digest:     digestB,
		Repository: &imagesource.Fact{Value: "https://github.com/acme/api", Origin: imagesource.OriginOCILabel},
		Revision:   &imagesource.Fact{Value: "9e01d7a888888888888888888888888888888888", Origin: imagesource.OriginOCILabel},
	}
	sideUnkA := RunningCodeSide{Digest: digestA, Unknown: "not_resolved"}
	sideUnkB := RunningCodeSide{Digest: digestB, Unknown: "not_resolved"}

	cases := []struct {
		name       string
		transition RunningCodeTransition
		oldSides   []RunningCodeSide
		newSide    RunningCodeSide
		want       string
	}{
		{
			name:       "single old to new with repo and commits",
			transition: RunningCodeTransitionStarted,
			oldSides:   []RunningCodeSide{sideV1},
			newSide:    sideV2,
			want:       "api: acme/api 3f2a1bc → 9e01d7a",
		},
		{
			name:       "rollback with commit",
			transition: RunningCodeTransitionRolledBack,
			oldSides:   []RunningCodeSide{sideV2},
			newSide:    sideV1,
			want:       "api: rolled back to 3f2a1bc",
		},
		{
			name:       "unknown commits",
			transition: RunningCodeTransitionStarted,
			oldSides:   []RunningCodeSide{sideUnkA},
			newSide:    sideUnkB,
			want:       "api: sha256:aaaaaaaaaaaa → sha256:bbbbbbbbbbbb (commit unknown)",
		},
		{
			name:       "multiple old digests",
			transition: RunningCodeTransitionStarted,
			oldSides:   []RunningCodeSide{sideV1, sideUnkA},
			newSide:    sideV2,
			want:       "api: 2 versions → 9e01d7a",
		},
		{
			name:       "candidate with registry_auth_required is never bare",
			transition: RunningCodeTransitionStarted,
			oldSides: []RunningCodeSide{{
				Digest:            digestA,
				RevisionCandidate: &imagesource.Fact{Value: "3f2a1bc", Origin: imagesource.OriginImageTag},
				Unknown:           "registry_auth_required",
			}},
			newSide: RunningCodeSide{
				Digest:            digestB,
				RevisionCandidate: &imagesource.Fact{Value: "9e01d7a", Origin: imagesource.OriginImageTag},
				Unknown:           "registry_auth_required",
			},
			want: "api: tag 3f2a1bc (unverified) → tag 9e01d7a (unverified)",
		},
		{
			name:       "same tag re-pushed to a new image shows digests",
			transition: RunningCodeTransitionStarted,
			oldSides: []RunningCodeSide{{
				Digest:            digestA,
				RevisionCandidate: &imagesource.Fact{Value: "3f2a1bc", Origin: imagesource.OriginImageTag},
			}},
			newSide: RunningCodeSide{
				Digest:            digestB,
				RevisionCandidate: &imagesource.Fact{Value: "3f2a1bc", Origin: imagesource.OriginImageTag},
			},
			want: "api: tag 3f2a1bc (unverified) (" + shortDigestLabel(digestA) + ") → tag 3f2a1bc (unverified) (" + shortDigestLabel(digestB) + ")",
		},
		{
			name:       "rollback to candidate with registry_auth_required",
			transition: RunningCodeTransitionRolledBack,
			oldSides:   []RunningCodeSide{sideV2},
			newSide: RunningCodeSide{
				Digest:            digestA,
				RevisionCandidate: &imagesource.Fact{Value: "3f2a1bc", Origin: imagesource.OriginImageTag},
				Unknown:           "registry_auth_required",
			},
			want: "api: rolled back to tag 3f2a1bc (unverified)",
		},
		{
			name:       "rebuild from same commit shows digests",
			transition: RunningCodeTransitionStarted,
			oldSides:   []RunningCodeSide{sideV1},
			newSide: RunningCodeSide{
				Digest:     digestB,
				Repository: &imagesource.Fact{Value: "https://github.com/acme/api", Origin: imagesource.OriginOCILabel},
				Revision:   &imagesource.Fact{Value: "3f2a1bc999999999999999999999999999999999", Origin: imagesource.OriginOCILabel},
			},
			want: "api: acme/api 3f2a1bc rebuilt (sha256:aaaaaaaaaaaa → sha256:bbbbbbbbbbbb)",
		},
		{
			name:       "same-commit rollback shows digests",
			transition: RunningCodeTransitionRolledBack,
			oldSides: []RunningCodeSide{{
				Digest:     digestB,
				Repository: &imagesource.Fact{Value: "https://github.com/acme/api", Origin: imagesource.OriginOCILabel},
				Revision:   &imagesource.Fact{Value: "3f2a1bc999999999999999999999999999999999", Origin: imagesource.OriginOCILabel},
			}},
			newSide: sideV1,
			want:    "api: rolled back to 3f2a1bc (sha256:bbbbbbbbbbbb → sha256:aaaaaaaaaaaa)",
		},
		{
			name:       "multiple old with same commit shows digest",
			transition: RunningCodeTransitionStarted,
			oldSides:   []RunningCodeSide{sideV1, sideV2},
			newSide: RunningCodeSide{
				Digest:     testDigest("c"),
				Repository: &imagesource.Fact{Value: "https://github.com/acme/api", Origin: imagesource.OriginOCILabel},
				Revision:   &imagesource.Fact{Value: "3f2a1bc999999999999999999999999999999999", Origin: imagesource.OriginOCILabel},
			},
			want: "api: 2 versions → 3f2a1bc (sha256:cccccccccccc)",
		},
		{
			name:       "different forges with same owner/repo and commit are not conflated",
			transition: RunningCodeTransitionStarted,
			oldSides: []RunningCodeSide{{
				Digest:     digestA,
				Repository: &imagesource.Fact{Value: "https://github.com/acme/api", Origin: imagesource.OriginOCILabel},
				Revision:   &imagesource.Fact{Value: "3f2a1bc999999999999999999999999999999999", Origin: imagesource.OriginOCILabel},
			}},
			newSide: RunningCodeSide{
				Digest:     digestB,
				Repository: &imagesource.Fact{Value: "https://gitlab.com/acme/api", Origin: imagesource.OriginOCILabel},
				Revision:   &imagesource.Fact{Value: "3f2a1bc999999999999999999999999999999999", Origin: imagesource.OriginOCILabel},
			},
			want: "api: github.com/acme/api 3f2a1bc → gitlab.com/acme/api 3f2a1bc",
		},
		{
			name:       "same repo across scheme case and .git suffix still formats as rebuild",
			transition: RunningCodeTransitionStarted,
			oldSides: []RunningCodeSide{{
				Digest:     digestA,
				Repository: &imagesource.Fact{Value: "https://github.com/Acme/API.git", Origin: imagesource.OriginOCILabel},
				Revision:   &imagesource.Fact{Value: "3f2a1bc999999999999999999999999999999999", Origin: imagesource.OriginOCILabel},
			}},
			newSide: RunningCodeSide{
				Digest:     digestB,
				Repository: &imagesource.Fact{Value: "http://github.com/acme/api", Origin: imagesource.OriginOCILabel},
				Revision:   &imagesource.Fact{Value: "3f2a1bc999999999999999999999999999999999", Origin: imagesource.OriginOCILabel},
			},
			want: "api: acme/api 3f2a1bc rebuilt (sha256:aaaaaaaaaaaa → sha256:bbbbbbbbbbbb)",
		},
		{
			name:       "inherited commit and repository read as unverified and unnamed",
			transition: RunningCodeTransitionStarted,
			oldSides: []RunningCodeSide{{
				Digest:     digestA,
				Repository: &imagesource.Fact{Value: "https://github.com/base/img", Origin: imagesource.OriginOCILabel, Suspect: imagesource.SuspectMayBeInherited},
				Revision:   &imagesource.Fact{Value: "abcdef1999999999999999999999999999999999", Origin: imagesource.OriginOCILabel, Suspect: imagesource.SuspectMayBeInherited},
			}},
			newSide: sideV2,
			want:    "api: acme/api abcdef1 (unverified) → 9e01d7a",
		},
		{
			name:       "suspect new commit is unverified and its repository dropped",
			transition: RunningCodeTransitionStarted,
			oldSides:   []RunningCodeSide{sideUnkA},
			newSide: RunningCodeSide{
				Digest:     digestB,
				Repository: &imagesource.Fact{Value: "https://github.com/base/img", Origin: imagesource.OriginOCILabel, Suspect: imagesource.SuspectMayBeInherited},
				Revision:   &imagesource.Fact{Value: "9e01d7a888888888888888888888888888888888", Origin: imagesource.OriginOCILabel, Suspect: imagesource.SuspectMayBeInherited},
			},
			want: "api: sha256:aaaaaaaaaaaa → 9e01d7a (unverified)",
		},
		{
			name:       "unpaired commit is unverified",
			transition: RunningCodeTransitionStarted,
			oldSides:   []RunningCodeSide{sideV1},
			newSide: RunningCodeSide{
				Digest:   digestB,
				Revision: &imagesource.Fact{Value: "9e01d7a888888888888888888888888888888888", Origin: imagesource.OriginLabelSchema, Suspect: imagesource.SuspectUnpaired},
			},
			want: "api: acme/api 3f2a1bc → 9e01d7a (unverified)",
		},
		{
			name:       "the same inherited commit on both sides is not called a rebuild",
			transition: RunningCodeTransitionStarted,
			oldSides: []RunningCodeSide{{
				Digest:     digestA,
				Repository: &imagesource.Fact{Value: "https://github.com/base/img", Origin: imagesource.OriginOCILabel, Suspect: imagesource.SuspectMayBeInherited},
				Revision:   &imagesource.Fact{Value: "abcdef1999999999999999999999999999999999", Origin: imagesource.OriginOCILabel, Suspect: imagesource.SuspectMayBeInherited},
			}},
			newSide: RunningCodeSide{
				Digest:     digestB,
				Repository: &imagesource.Fact{Value: "https://github.com/base/img", Origin: imagesource.OriginOCILabel, Suspect: imagesource.SuspectMayBeInherited},
				Revision:   &imagesource.Fact{Value: "abcdef1999999999999999999999999999999999", Origin: imagesource.OriginOCILabel, Suspect: imagesource.SuspectMayBeInherited},
			},
			want: "api: abcdef1 (unverified) (" + shortDigestLabel(digestA) + ") → abcdef1 (unverified) (" + shortDigestLabel(digestB) + ")",
		},
		{
			name:       "rollback to a dirty-checkout commit is unverified",
			transition: RunningCodeTransitionRolledBack,
			oldSides:   []RunningCodeSide{sideV2},
			newSide: RunningCodeSide{
				Digest:   digestA,
				Revision: &imagesource.Fact{Value: "3f2a1bc999999999999999999999999999999999", Origin: imagesource.OriginProvenance, Suspect: imagesource.SuspectDirtyCheckout},
			},
			want: "api: rolled back to 3f2a1bc (unverified)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatRunningCodeSummary("api", tc.transition, tc.oldSides, RunningCodeNewSide{RunningCodeSide: tc.newSide}); got != tc.want {
				t.Fatalf("summary = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRunningCodeEvent_SQLiteRoundTrip(t *testing.T) {
	store, err := timeline.NewSQLiteStore(filepath.Join(t.TempDir(), "timeline.db"))
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	digestA := testDigest("a")
	digestB := testDigest("b")
	job := RunningCodeJob{
		Root:           RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "api", UID: "dep-1"},
		Container:      "api",
		OldDigests:     []string{digestA},
		NewDigest:      digestB,
		Images:         map[string]string{digestA: "ghcr.io/acme/api:v1", digestB: "ghcr.io/acme/api:v2"},
		Transition:     RunningCodeTransitionStarted,
		ObservedAt:     time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC),
		ClusterContext: "ctx-1",
	}
	resolved := RunningCodeResolution{
		Sides: RunningCodeSides{
			digestA: {
				Digest:     digestA,
				Repository: &imagesource.Fact{Value: "https://github.com/acme/api", Origin: imagesource.OriginProvenance},
				Revision:   &imagesource.Fact{Value: "3f2a1bc000000000000000000000000000000000", Origin: imagesource.OriginProvenance},
				Provenance: "read",
			},
			digestB: {
				Digest:     digestB,
				Repository: &imagesource.Fact{Value: "https://github.com/acme/api", Origin: imagesource.OriginOCILabel},
				Revision:   &imagesource.Fact{Value: "9e01d7a000000000000000000000000000000000", Origin: imagesource.OriginOCILabel},
				Provenance: "none",
			},
		},
		SetBy: &RunningCodeSetter{Manager: "argocd-controller"},
	}

	ev := buildRunningCodeTimelineEvent(job, resolved)
	if err := store.Append(context.Background(), ev); err != nil {
		t.Fatalf("Append: %v", err)
	}
	got, err := store.GetEvent(context.Background(), ev.ID)
	if err != nil || got == nil {
		t.Fatalf("GetEvent: got=%v err=%v", got, err)
	}
	path, oldSides, newSide := decodeFieldSides(t, *got)
	if path != "running.api" || len(oldSides) != 1 || oldSides[0].Revision.Value != "3f2a1bc000000000000000000000000000000000" || newSide.Revision.Value != "9e01d7a000000000000000000000000000000000" {
		t.Fatalf("round-trip mismatch: path=%q old=%+v new=%+v", path, oldSides, newSide)
	}
	if newSide.SetBy == nil || newSide.SetBy.Manager != "argocd-controller" {
		t.Fatalf("setBy round-trip mismatch: new=%+v", newSide.SetBy)
	}
}

func TestRunningCodeSide_JSONGolden(t *testing.T) {
	digestA := testDigest("a")
	digestB := testDigest("b")

	ordinary := buildRunningCodeTimelineEvent(RunningCodeJob{
		Root:           RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "api", UID: "dep-1"},
		Container:      "api",
		OldDigests:     []string{digestA},
		NewDigest:      digestB,
		Images:         map[string]string{digestA: "ghcr.io/acme/api:v1", digestB: "ghcr.io/acme/api:v2"},
		Transition:     RunningCodeTransitionStarted,
		ObservedAt:     time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC),
		ClusterContext: "ctx-1",
	}, RunningCodeResolution{
		Sides: RunningCodeSides{
			digestB: {Digest: digestB, Image: "ghcr.io/acme/api:v2"},
		},
		SetBy: &RunningCodeSetter{Manager: "argocd-controller"},
	})
	rawOld, err := json.Marshal(ordinary.Diff.Fields[0].OldValue)
	if err != nil {
		t.Fatal(err)
	}
	wantOrdinaryOld := `[{"digest":"` + digestA + `","image":"ghcr.io/acme/api:v1","unknown":"not_resolved"}]`
	if string(rawOld) != wantOrdinaryOld {
		t.Fatalf("ordinary oldValue JSON:\n got: %s\nwant: %s", rawOld, wantOrdinaryOld)
	}
	rawNew, err := json.Marshal(ordinary.Diff.Fields[0].NewValue)
	if err != nil {
		t.Fatal(err)
	}
	wantOrdinaryNew := `{"digest":"` + digestB + `","image":"ghcr.io/acme/api:v2","setBy":{"manager":"argocd-controller"}}`
	if string(rawNew) != wantOrdinaryNew {
		t.Fatalf("ordinary newValue JSON:\n got: %s\nwant: %s", rawNew, wantOrdinaryNew)
	}
	var roundTrippedNew RunningCodeNewSide
	if err := json.Unmarshal(rawNew, &roundTrippedNew); err != nil {
		t.Fatal(err)
	}
	if roundTrippedNew.Digest != digestB || roundTrippedNew.Transition != RunningCodeTransitionStarted || roundTrippedNew.SetBy == nil || roundTrippedNew.SetBy.Manager != "argocd-controller" {
		t.Fatalf("round-trip ordinary newSide = %+v", roundTrippedNew)
	}

	rollback := buildRunningCodeTimelineEvent(RunningCodeJob{
		Root:           RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "api", UID: "dep-1"},
		Container:      "api",
		OldDigests:     []string{digestB},
		OmittedOld:     2,
		NewDigest:      digestA,
		Images:         map[string]string{digestB: "ghcr.io/acme/api:v2", digestA: "ghcr.io/acme/api:v1"},
		Transition:     RunningCodeTransitionRolledBack,
		ObservedAt:     time.Date(2026, 11, 29, 10, 5, 0, 0, time.UTC),
		ClusterContext: "ctx-1",
	}, RunningCodeResolution{})
	rawRollback, err := json.Marshal(rollback.Diff.Fields[0].NewValue)
	if err != nil {
		t.Fatal(err)
	}
	wantRollback := `{"digest":"` + digestA + `","image":"ghcr.io/acme/api:v1","unknown":"not_resolved","transition":"rolled_back","omittedOld":2}`
	if string(rawRollback) != wantRollback {
		t.Fatalf("rollback newValue JSON:\n got: %s\nwant: %s", rawRollback, wantRollback)
	}
	var roundTrippedRB RunningCodeNewSide
	if err := json.Unmarshal(rawRollback, &roundTrippedRB); err != nil {
		t.Fatal(err)
	}
	if roundTrippedRB.Transition != RunningCodeTransitionRolledBack || roundTrippedRB.OmittedOld != 2 {
		t.Fatalf("round-trip rollback newSide = %+v", roundTrippedRB)
	}

	tagOnly, err := json.Marshal(RunningCodeSide{Image: "ghcr.io/acme/api:v2", Unknown: RunningCodeUnknownNotResolved})
	if err != nil {
		t.Fatal(err)
	}
	wantTagOnly := `{"image":"ghcr.io/acme/api:v2","unknown":"not_resolved"}`
	if string(tagOnly) != wantTagOnly {
		t.Fatalf("tag-only side JSON:\n got: %s\nwant: %s", tagOnly, wantTagOnly)
	}

	rebuiltNew, err := json.Marshal(RunningCodeNewSide{
		RunningCodeSide: RunningCodeSide{Image: "ghcr.io/acme/api:v2", Unknown: RunningCodeUnknownNotResolved},
		Reconstructed:   true,
		ApproximateTime: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	wantRebuiltNew := `{"image":"ghcr.io/acme/api:v2","unknown":"not_resolved","reconstructed":true,"approximateTime":true}`
	if string(rebuiltNew) != wantRebuiltNew {
		t.Fatalf("rebuilt newValue JSON:\n got: %s\nwant: %s", rebuiltNew, wantRebuiltNew)
	}
}

func TestRunningCodeTracker_CrashLoopingNewVersionRecordsOnce(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	controller := true
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "api", UID: "dep-api"}}
	rs := func(name, uid string) *appsv1.ReplicaSet {
		return &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod", Name: name, UID: types.UID(uid),
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "api", UID: "dep-api", Controller: &controller}},
		}}
	}
	digestA, digestB := testDigest("a"), testDigest("b")
	tracker, binding, synced, clock := newTestRunningCodeHarness(t, dep, rs("api-rs1", "rs-1"), rs("api-rs2", "rs-2"))

	podA := testDeploymentPod("prod", "api-a", "pod-a", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA, true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-a"}, podA, nil)
	synced.Store(true)

	// The new version starts, then its container crashes and restarts several
	// times. The Pod keeps its pulled imageID throughout.
	clock.Advance(time.Minute)
	running := testDeploymentPod("prod", "api-b", "pod-b", "api-rs2", "rs-2", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB, true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-b"}, running, nil)
	crashed := testDeploymentPod("prod", "api-b", "pod-b", "api-rs2", "rs-2", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB, false)
	prev := running
	for i := 0; i < 3; i++ {
		clock.Advance(10 * time.Second)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpUpdate, UID: "pod-b"}, crashed, prev)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpUpdate, UID: "pod-b"}, running, crashed)
		prev = running
	}

	events := waitRunningCodeEvents(t, binding, 1)
	time.Sleep(40 * time.Millisecond)
	events, err := binding.Store().Query(context.Background(), timeline.QueryOptions{
		ClusterContext: "test-ctx", Reasons: []string{timeline.ReasonRunningCodeChanged}, IncludeManaged: true, Limit: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("crash-looping new version recorded %d rows, want 1: %+v", len(events), events)
	}

	// A Pod that ends (Failed) leaves the set; with only A left past the rollback grace, that is a rollback.
	failed := crashed.DeepCopy()
	failed.Status.Phase = corev1.PodFailed
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpUpdate, UID: "pod-b"}, failed, running)
	clock.Advance(defaultRollbackGrace + time.Second)
	waitRunningCodeEvents(t, binding, 2)
}

func TestRunningCodeTracker_UpdateWithNewUID(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	digestA := testDigest("a")
	digestB := testDigest("b")

	tracker, binding, synced, clock := newTestRunningCodeHarness(t)
	synced.Store(true)

	// StatefulSet db-0 (UID u1) starts on A.
	podU1 := testDirectOwnerPod("prod", "db-0", "u1", "StatefulSet", "db", "sts-db", "postgres", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "u1"}, podU1, nil)
	assertNoRunningCodeEvents(t, binding)

	// Watch relist delivers an Update replacing db-0 UID u1 (on A) with UID u2 (on B).
	clock.Advance(time.Minute)
	podU2 := testDirectOwnerPod("prod", "db-0", "u2", "StatefulSet", "db", "sts-db", "postgres", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpUpdate, UID: "u2"}, podU2, podU1)

	events := waitRunningCodeEvents(t, binding, 1)
	_, oldSides, newSide := decodeFieldSides(t, events[0])
	if len(oldSides) != 1 || oldSides[0].Digest != digestA || newSide.Digest != digestB {
		t.Fatalf("expected A -> B, got old=%+v new=%+v", oldSides, newSide)
	}

	// Cohort must contain only B (u1 must have been removed).
	tracker.mu.Lock()
	cs := tracker.roots["sts-db"].containers["postgres"]
	cohortLen := len(cs.current)
	_, hasU1 := tracker.pods["u1"]
	tracker.mu.Unlock()
	if hasU1 {
		t.Fatal("expected old pod UID u1 to be removed from tracker.pods")
	}
	if cohortLen != 1 {
		t.Fatalf("expected cohort to contain only B (len 1), got len=%d", cohortLen)
	}

	// Restarting B (delete u2, add u3 on B) must emit nothing.
	clock.Advance(time.Minute)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpDelete, UID: "u2"}, podU2, nil)
	clock.Advance(10 * time.Second)
	podU3 := testDirectOwnerPod("prod", "db-0", "u3", "StatefulSet", "db", "sts-db", "postgres", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "u3"}, podU3, nil)

	time.Sleep(40 * time.Millisecond)
	allEvents, err := binding.Store().Query(context.Background(), timeline.QueryOptions{
		ClusterContext: "test-ctx", Reasons: []string{timeline.ReasonRunningCodeChanged}, IncludeManaged: true, Limit: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(allEvents) != 1 {
		t.Fatalf("restarting B must emit nothing, got %d total events: %+v", len(allEvents), allEvents)
	}
}

func TestRunningCodeTracker_BaselineAfterPromotion(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	digestA := testDigest("a")
	digestB := testDigest("b")

	tracker, binding, synced, clock := newTestRunningCodeHarness(t)
	synced.Store(true)

	// Both Pods were created long before the tracker started, arriving via OpAdd after synced=true.
	oldCreated := metav1.NewTime(clock.Add(-10 * time.Minute))
	podA := testDirectOwnerPod("prod", "db-0", "pod-a", "StatefulSet", "db", "sts-db", "postgres", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA)
	podA.CreationTimestamp = oldCreated
	podB := testDirectOwnerPod("prod", "db-1", "pod-b", "StatefulSet", "db", "sts-db", "postgres", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB)
	podB.CreationTimestamp = oldCreated

	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-a"}, podA, nil)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-b"}, podB, nil)

	assertNoRunningCodeEvents(t, binding)
}

// A Pod from just before the tracker started is inside the clock-skew margin,
// which only matters when nothing else says the Pod was already there.
func TestRunningCodeTracker_ExistingPodsAreBaselineWithinTheSkewMargin(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	tracker, binding, synced, clock := newTestRunningCodeHarness(t)
	synced.Store(true)
	for i, digest := range []string{testDigest("a"), testDigest("b")} {
		uid := fmt.Sprintf("pod-%d", i)
		pod := testDirectOwnerPod("prod", fmt.Sprintf("db-%d", i), uid, "StatefulSet", "db", "sts-db", "postgres", fmt.Sprintf("ghcr.io/acme/api:v%d", i), "docker-pullable://"+digest)
		pod.CreationTimestamp = metav1.NewTime(clock.Add(-5 * time.Second))
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: uid, Existing: true}, pod, nil)
	}
	assertNoRunningCodeEvents(t, binding)
}

func TestRunningCodeTracker_RollbackGrace(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	digestA := testDigest("a")
	digestB := testDigest("b")

	t.Run("transient delete during rollout emits no rollback or duplicate start", func(t *testing.T) {
		tracker, binding, synced, clock := newTestRunningCodeHarness(t)
		synced.Store(true)

		podA := testDirectOwnerPod("prod", "db-0", "pod-a", "StatefulSet", "db", "sts-db", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-a"}, podA, nil)

		clock.Advance(time.Minute)
		podB1 := testDirectOwnerPod("prod", "db-1", "pod-b1", "StatefulSet", "db", "sts-db", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-b1"}, podB1, nil)
		waitRunningCodeEvents(t, binding, 1)

		// Delete the only B pod, then a new B pod appears 10s later -> no additional rows.
		clock.Advance(10 * time.Second)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpDelete, UID: "pod-b1"}, podB1, nil)
		clock.Advance(10 * time.Second)
		podB2 := testDirectOwnerPod("prod", "db-1", "pod-b2", "StatefulSet", "db", "sts-db", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-b2"}, podB2, nil)

		// Even after advancing past the grace period, the cancelled rollback must not fire.
		clock.Advance(defaultRollbackGrace + time.Second)
		time.Sleep(50 * time.Millisecond)
		events, err := binding.Store().Query(context.Background(), timeline.QueryOptions{
			ClusterContext: "test-ctx", Reasons: []string{timeline.ReasonRunningCodeChanged}, IncludeManaged: true, Limit: 100,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 1 {
			t.Fatalf("expected only the initial 1 started row, got %d: %+v", len(events), events)
		}
	})

	t.Run("cohort held at old version past grace emits one rolled_back row", func(t *testing.T) {
		tracker, binding, synced, clock := newTestRunningCodeHarness(t)
		synced.Store(true)

		podA := testDirectOwnerPod("prod", "db-0", "pod-a", "StatefulSet", "db", "sts-db", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-a"}, podA, nil)

		clock.Advance(time.Minute)
		podB := testDirectOwnerPod("prod", "db-1", "pod-b", "StatefulSet", "db", "sts-db", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-b"}, podB, nil)
		waitRunningCodeEvents(t, binding, 1)

		// Delete B -> cohort is {A}. Before grace expires (30s), no rollback row yet.
		clock.Advance(10 * time.Second)
		rolledBackAt := clock.Now()
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpDelete, UID: "pod-b"}, podB, nil)
		clock.Advance(30 * time.Second)
		time.Sleep(40 * time.Millisecond)
		beforeGrace, err := binding.Store().Query(context.Background(), timeline.QueryOptions{
			ClusterContext: "test-ctx", Reasons: []string{timeline.ReasonRunningCodeChanged}, IncludeManaged: true, Limit: 100,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(beforeGrace) != 1 {
			t.Fatalf("rollback must not emit before grace period, got %d events", len(beforeGrace))
		}

		// Past grace (another 31s -> 61s total), exactly one rolled_back row is emitted.
		clock.Advance(31 * time.Second)
		events := waitRunningCodeEvents(t, binding, 2)
		_, oldSides, newSide := decodeFieldSides(t, events[0])
		if len(oldSides) != 1 || oldSides[0].Digest != digestB || newSide.Digest != digestA || newSide.Transition != RunningCodeTransitionRolledBack {
			t.Fatalf("expected rolled_back B -> A, got old=%+v new=%+v", oldSides, newSide)
		}
		// The row is dated when the old version became the only one running,
		// not when the grace period ran out.
		if !events[0].Timestamp.Equal(rolledBackAt.UTC()) {
			t.Fatalf("rolled_back timestamp = %v, want %v", events[0].Timestamp, rolledBackAt.UTC())
		}
	})

	t.Run("full rollouts A to B to A still emit two started rows", func(t *testing.T) {
		tracker, binding, synced, clock := newTestRunningCodeHarness(t)
		synced.Store(true)

		podA1 := testDirectOwnerPod("prod", "db-0", "pod-a1", "StatefulSet", "db", "sts-db", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-a1"}, podA1, nil)

		// Full rollout A -> B.
		clock.Advance(time.Minute)
		podB1 := testDirectOwnerPod("prod", "db-1", "pod-b1", "StatefulSet", "db", "sts-db", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-b1"}, podB1, nil)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpDelete, UID: "pod-a1"}, podA1, nil)
		waitRunningCodeEvents(t, binding, 1)

		// Full rollout B -> A.
		clock.Advance(time.Minute)
		podA2 := testDirectOwnerPod("prod", "db-2", "pod-a2", "StatefulSet", "db", "sts-db", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-a2"}, podA2, nil)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpDelete, UID: "pod-b1"}, podB1, nil)

		events := waitRunningCodeEvents(t, binding, 2)
		// Query returns newest first.
		_, old1, new1 := decodeFieldSides(t, events[1])
		_, old2, new2 := decodeFieldSides(t, events[0])
		if old1[0].Digest != digestA || new1.Digest != digestB || new1.Transition != RunningCodeTransitionStarted {
			t.Fatalf("first rollout mismatch: old=%+v new=%+v", old1, new1)
		}
		if old2[0].Digest != digestB || new2.Digest != digestA || new2.Transition != RunningCodeTransitionStarted {
			t.Fatalf("second rollout mismatch: old=%+v new=%+v", old2, new2)
		}
	})
}

func TestRunningCodeTracker_PodReplicaSetRace(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	controller := true
	rs1 := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "api-rs1",
			UID:       "rs-1",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "api",
				UID:        "dep-api",
				Controller: &controller,
			}},
		},
	}
	rs2 := rs1.DeepCopy()
	rs2.Name = "api-rs2"
	rs2.UID = "rs-2"

	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 1000}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(timeline.ResetStore)
	binding := timeline.CaptureStore()

	client := fake.NewClientset(rs1)
	core, err := k8score.NewResourceCache(k8score.CacheConfig{
		Client: client,
		ResourceScopes: map[string]k8score.ResourceScope{
			"deployments": {Enabled: true},
			"replicasets": {Enabled: true},
			"pods":        {Enabled: true},
		},
	})
	if err != nil {
		t.Fatalf("NewResourceCache: %v", err)
	}
	t.Cleanup(core.Stop)
	cache := &ResourceCache{ResourceCache: core}

	var synced atomic.Bool
	synced.Store(true)
	tracker := newRunningCodeTrackerWithDeps(cache, synced.Load, binding, "test-ctx")
	t.Cleanup(func() {
		tracker.stop()
		<-tracker.done
	})

	digestA := testDigest("a")
	digestB := testDigest("b")

	// Baseline pod on rs1 (already cached).
	podA := testDeploymentPod("default", "api-a", "pod-a", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA, true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-a"}, podA, nil)
	assertNoRunningCodeEvents(t, binding)

	// Deterministically interleave RS2 creation + observeChange between podB's RS lookup and stash.
	tracker.beforeStashPending = func() {
		if _, err := client.AppsV1().ReplicaSets("default").Create(context.Background(), rs2, metav1.CreateOptions{}); err != nil {
			t.Fatalf("Create rs2: %v", err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := cache.ReplicaSets().ReplicaSets("default").Get("api-rs2"); err == nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		// RS2 add callback runs BEFORE podB is stashed -> sees pendingRSCount == 0.
		tracker.observeChange(nil, ResourceChange{Kind: "ReplicaSet", Operation: k8score.OpAdd, UID: "rs-2"}, rs2, nil)
	}

	podB := testDeploymentPod("default", "api-b", "pod-b", "api-rs2", "rs-2", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB, true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-b"}, podB, nil)

	events := waitRunningCodeEvents(t, binding, 1)
	_, oldSides, newSide := decodeFieldSides(t, events[0])
	if len(oldSides) != 1 || oldSides[0].Digest != digestA || newSide.Digest != digestB {
		t.Fatalf("race drain mismatch: old=%+v new=%+v", oldSides, newSide)
	}
}

func TestRunningCodeTracker_RetiredContainerPruned(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	digestA := testDigest("a")
	digestSidecarOld := testDigest("c")
	digestSidecarNew := testDigest("d")

	tracker, _, synced, clock := newTestRunningCodeHarness(t)
	synced.Store(true)

	// Pod 1 runs api + sidecar-old.
	pod1 := testDirectOwnerPod("prod", "app-0", "pod-1", "StatefulSet", "app", "sts-app", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA)
	pod1.Spec.Containers = append(pod1.Spec.Containers, corev1.Container{Name: "sidecar-old", Image: "ghcr.io/acme/sidecar:v1"})
	pod1.Status.ContainerStatuses = append(pod1.Status.ContainerStatuses, corev1.ContainerStatus{
		Name:    "sidecar-old",
		Image:   "ghcr.io/acme/sidecar:v1",
		ImageID: "docker-pullable://" + digestSidecarOld,
		State:   corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
	})
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-1"}, pod1, nil)

	// Release replaces pod1 with pod2 running api + sidecar-new (renaming the sidecar).
	clock.Advance(time.Minute)
	pod2 := testDirectOwnerPod("prod", "app-0", "pod-2", "StatefulSet", "app", "sts-app", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA)
	pod2.Spec.Containers = append(pod2.Spec.Containers, corev1.Container{Name: "sidecar-new", Image: "ghcr.io/acme/sidecar:v2"})
	pod2.Status.ContainerStatuses = append(pod2.Status.ContainerStatuses, corev1.ContainerStatus{
		Name:    "sidecar-new",
		Image:   "ghcr.io/acme/sidecar:v2",
		ImageID: "docker-pullable://" + digestSidecarNew,
		State:   corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
	})
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpDelete, UID: "pod-1"}, pod1, nil)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-2"}, pod2, nil)

	// Before containerIdleTTL (30m), sidecar-old must still exist with lastCohort preserved (for Recreate).
	clock.Advance(30 * time.Minute)
	tracker.mu.Lock()
	tracker.evictIdleRootsLocked(clock.Now())
	oldBefore := tracker.roots["sts-app"].containers["sidecar-old"]
	tracker.mu.Unlock()
	if oldBefore == nil || len(oldBefore.lastCohort) == 0 {
		t.Fatalf("expected sidecar-old state + lastCohort retained before TTL, got %+v", oldBefore)
	}

	// After containerIdleTTL (> 1h), periodic eviction prunes sidecar-old while keeping api and sidecar-new.
	clock.Advance(31 * time.Minute)
	tracker.mu.Lock()
	tracker.evictIdleRootsLocked(clock.Now())
	root := tracker.roots["sts-app"]
	_, hasOld := root.containers["sidecar-old"]
	_, hasAPI := root.containers["api"]
	_, hasNew := root.containers["sidecar-new"]
	tracker.mu.Unlock()
	if hasOld {
		t.Fatal("expected retired container sidecar-old to be pruned after containerIdleTTL")
	}
	if !hasAPI || !hasNew {
		t.Fatalf("expected active containers api and sidecar-new to remain, got api=%v new=%v", hasAPI, hasNew)
	}
}

func TestRunningCodeTracker_BurstOverflowNoDrops(t *testing.T) {
	gate := make(chan struct{})
	var closeGate sync.Once
	release := func() { closeGate.Do(func() { close(gate) }) }
	var entered atomic.Bool
	prev := SetRunningCodeResolver(func(ctx context.Context, _ RunningCodeJob) (RunningCodeResolution, error) {
		entered.Store(true)
		select {
		case <-gate:
		case <-ctx.Done():
		}
		return RunningCodeResolution{
			Sides: RunningCodeSides{
				testDigest("a"): {Digest: testDigest("a"), Revision: &imagesource.Fact{Value: "3f2a1bc000000000000000000000000000000000", Origin: imagesource.OriginOCILabel}},
				testDigest("b"): {Digest: testDigest("b"), Revision: &imagesource.Fact{Value: "9e01d7a000000000000000000000000000000000", Origin: imagesource.OriginOCILabel}},
			},
		}, nil
	})
	t.Cleanup(func() {
		release()
		SetRunningCodeResolver(prev)
	})

	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 2000}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(timeline.ResetStore)
	binding := timeline.CaptureStore()
	cache := newTestRunningCodeCache(t)
	var synced atomic.Bool
	synced.Store(true)
	clock := newTestClock(time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC))

	tracker := newRunningCodeTrackerWithOptions(cache, synced.Load, binding, "test-ctx", runningCodeTrackerOptions{
		now: clock.Now,
	})
	t.Cleanup(func() {
		tracker.stop()
		<-tracker.done
	})

	digestA := testDigest("a")
	digestB := testDigest("b")
	snap := testDirectOwnerPod("default", "app-0", "pod-0", "StatefulSet", "app", "sts-1", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA)

	const totalJobs = 1000
	makeJob := func(idx int) RunningCodeJob {
		return RunningCodeJob{
			Root:           RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "default", Name: "api", UID: "dep-1"},
			Container:      "api",
			OldDigests:     []string{digestA},
			NewDigest:      digestB,
			Images:         map[string]string{digestA: "ghcr.io/acme/api:v1", digestB: "ghcr.io/acme/api:v2"},
			Snapshots:      map[string]*corev1.Pod{digestA: snap},
			Transition:     RunningCodeTransitionStarted,
			ObservedAt:     clock.Add(time.Duration(idx) * time.Nanosecond),
			Binding:        binding,
			ClusterContext: "test-ctx",
		}
	}

	tracker.enqueueJob(makeJob(0))
	deadline := time.Now().Add(2 * time.Second)
	for !entered.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	for i := 1; i < totalJobs; i++ {
		tracker.enqueueJob(makeJob(i))
	}

	// Overflow jobs must remain compact (no Pod snapshots).
	tracker.queueMu.Lock()
	overflowLen := len(tracker.unresolved)
	for i, j := range tracker.unresolved {
		if j.Snapshots != nil {
			tracker.queueMu.Unlock()
			t.Fatalf("overflow job %d retained Pod snapshots", i)
		}
	}
	tracker.queueMu.Unlock()
	if overflowLen != totalJobs-1-runningCodeQueueSize {
		t.Fatalf("overflow len = %d, want %d", overflowLen, totalJobs-1-runningCodeQueueSize)
	}

	release()

	waitDeadline := time.Now().Add(5 * time.Second)
	var events []timeline.TimelineEvent
	for time.Now().Before(waitDeadline) {
		var err error
		events, err = binding.Store().Query(context.Background(), timeline.QueryOptions{
			ClusterContext: "test-ctx",
			Reasons:        []string{timeline.ReasonRunningCodeChanged},
			IncludeManaged: true,
			Limit:          2000,
		})
		if err == nil && len(events) >= totalJobs {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(events) != totalJobs {
		t.Fatalf("got %d rows, want %d", len(events), totalJobs)
	}
	var digestOnlyCount, resolvedCount int
	for _, ev := range events {
		_, _, newSide := decodeFieldSides(t, ev)
		if newSide.Unknown == RunningCodeUnknownNotResolved {
			digestOnlyCount++
		} else if newSide.Revision != nil {
			resolvedCount++
		}
	}
	if digestOnlyCount != totalJobs-1-runningCodeQueueSize {
		t.Fatalf("digest-only overflow rows = %d, want %d (resolved=%d)", digestOnlyCount, totalJobs-1-runningCodeQueueSize, resolvedCount)
	}
	if resolvedCount != 1+runningCodeQueueSize {
		t.Fatalf("resolved rows = %d, want %d", resolvedCount, 1+runningCodeQueueSize)
	}
}

func TestRunningCodeTracker_SameDigestViaMirror(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	hash := "sha256:" + strings.Repeat("f", 64)
	quayRef := "quay.io/acme/api@" + hash
	ecrRef := "123456789012.dkr.ecr.us-east-1.amazonaws.com/acme/api@" + hash

	tracker, binding, synced, clock := newTestRunningCodeHarness(t)
	synced.Store(true)

	pod1 := testDirectOwnerPod("prod", "api-0", "pod-1", "StatefulSet", "api", "sts-api", "api", "quay.io/acme/api:v1", "docker-pullable://"+quayRef)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-1"}, pod1, nil)

	clock.Advance(time.Minute)
	pod2 := testDirectOwnerPod("prod", "api-1", "pod-2", "StatefulSet", "api", "sts-api", "api", "123456789012.dkr.ecr.us-east-1.amazonaws.com/acme/api:v1", "docker-pullable://"+ecrRef)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-2"}, pod2, nil)

	assertNoRunningCodeEvents(t, binding)
}

func TestRunningCodeTracker_RollbackMaturedBeforeTickerWhenVersionReturns(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 1000}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(timeline.ResetStore)
	binding := timeline.CaptureStore()
	cache := newTestRunningCodeCache(t)
	var synced atomic.Bool
	synced.Store(true)
	clock := newTestClock(time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC))

	// Use a 1-hour ticker interval so no tick fires during the test.
	tracker := newRunningCodeTrackerWithOptions(cache, synced.Load, binding, "test-ctx", runningCodeTrackerOptions{
		now:                   clock.Now,
		rollbackCheckInterval: time.Hour,
	})
	t.Cleanup(func() {
		tracker.stop()
		<-tracker.done
	})

	digestA := testDigest("a")
	digestB := testDigest("b")

	podA := testDirectOwnerPod("prod", "db-0", "pod-a", "StatefulSet", "db", "sts-db", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-a"}, podA, nil)

	clock.Advance(time.Minute)
	podB1 := testDirectOwnerPod("prod", "db-1", "pod-b1", "StatefulSet", "db", "sts-db", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-b1"}, podB1, nil)
	waitRunningCodeEvents(t, binding, 1)

	// B leaves, clock advances +61s with no tick, then B returns -> must emit rolled_back AND started.
	clock.Advance(10 * time.Second)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpDelete, UID: "pod-b1"}, podB1, nil)
	clock.Advance(61 * time.Second)
	podB2 := testDirectOwnerPod("prod", "db-1", "pod-b2", "StatefulSet", "db", "sts-db", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-b2"}, podB2, nil)

	events := waitRunningCodeEvents(t, binding, 3)
	// Query returns newest-first: events[0] is started (A->B), events[1] is rolled_back (B->A), events[2] is initial started (A->B).
	_, rbOld, rbNew := decodeFieldSides(t, events[1])
	if len(rbOld) != 1 || rbOld[0].Digest != digestB || rbNew.Digest != digestA || rbNew.Transition != RunningCodeTransitionRolledBack {
		t.Fatalf("expected rolled_back B -> A, got old=%+v new=%+v", rbOld, rbNew)
	}
	_, stOld, stNew := decodeFieldSides(t, events[0])
	if len(stOld) != 1 || stOld[0].Digest != digestA || stNew.Digest != digestB || stNew.Transition != RunningCodeTransitionStarted {
		t.Fatalf("expected started A -> B, got old=%+v new=%+v", stOld, stNew)
	}
}

func TestRunningCodeTracker_PendingPodDrainedOnTickWithoutRSEvent(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 1000}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(timeline.ResetStore)
	binding := timeline.CaptureStore()

	client := fake.NewClientset()
	core, err := k8score.NewResourceCache(k8score.CacheConfig{
		Client: client,
		ResourceScopes: map[string]k8score.ResourceScope{
			"deployments": {Enabled: true},
			"replicasets": {Enabled: true},
			"pods":        {Enabled: true},
		},
	})
	if err != nil {
		t.Fatalf("NewResourceCache: %v", err)
	}
	t.Cleanup(core.Stop)
	cache := &ResourceCache{ResourceCache: core}

	var synced atomic.Bool
	clock := newTestClock(time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC))
	tracker := newRunningCodeTrackerWithOptions(cache, synced.Load, binding, "test-ctx", runningCodeTrackerOptions{
		now:                   clock.Now,
		rollbackCheckInterval: 10 * time.Millisecond,
	})
	t.Cleanup(func() {
		tracker.stop()
		<-tracker.done
	})

	digestA := testDigest("a")
	digestB := testDigest("b")

	// Stash Pod A while RS1 is absent from cache.
	podA := testDeploymentPod("default", "api-a", "pod-a", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA, true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-a"}, podA, nil)
	if got := tracker.pendingRSCount.Load(); got != 1 {
		t.Fatalf("expected podA stashed (pendingRSCount=1), got %d", got)
	}

	// Make RS1 available in the cache WITHOUT delivering any ReplicaSet observeChange event.
	controller := true
	rs1 := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "api-rs1",
			UID:       "rs-1",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "api",
				UID:        "dep-api",
				Controller: &controller,
			}},
		},
	}
	if _, err := client.AppsV1().ReplicaSets("default").Create(context.Background(), rs1, metav1.CreateOptions{}); err != nil {
		t.Fatalf("Create rs1: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := cache.ReplicaSets().ReplicaSets("default").Get("api-rs1"); err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// After a ticker tick, pending podA must be drained and attributed to dep-api.
	drainDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(drainDeadline) {
		if tracker.pendingRSCount.Load() == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := tracker.pendingRSCount.Load(); got != 0 {
		t.Fatalf("expected pending podA to be drained on tick, pendingRSCount=%d", got)
	}

	// Verify attribution by completing sync and observing Pod B -> must emit A -> B.
	synced.Store(true)
	clock.Advance(time.Minute)
	podB := testDeploymentPod("default", "api-b", "pod-b", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB, true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-b"}, podB, nil)

	events := waitRunningCodeEvents(t, binding, 1)
	_, oldSides, newSide := decodeFieldSides(t, events[0])
	if len(oldSides) != 1 || oldSides[0].Digest != digestA || newSide.Digest != digestB {
		t.Fatalf("expected A -> B after tick drain, got old=%+v new=%+v", oldSides, newSide)
	}
}

func TestRunningCodeTracker_ScaleToZeroKeepsHistoryAcrossContainerIdleTTL(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	digestA := testDigest("a")
	digestB := testDigest("b")

	tracker, binding, synced, clock := newTestRunningCodeHarness(t)
	synced.Store(true)

	// Start on A, then scale to zero.
	podA := testDirectOwnerPod("prod", "app-0", "pod-a", "StatefulSet", "app", "sts-app", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-a"}, podA, nil)
	clock.Advance(time.Minute)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpDelete, UID: "pod-a"}, podA, nil)

	// Stay scaled to zero for 2h (> 1h containerIdleTTL, < 24h rootIdleTTL) while eviction sweep runs.
	clock.Advance(2 * time.Hour)
	tracker.mu.Lock()
	tracker.evictIdleRootsLocked(clock.Now())
	tracker.mu.Unlock()

	// Scale up on B -> must emit one A -> B row.
	podB := testDirectOwnerPod("prod", "app-0", "pod-b", "StatefulSet", "app", "sts-app", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-b"}, podB, nil)

	events := waitRunningCodeEvents(t, binding, 1)
	_, oldSides, newSide := decodeFieldSides(t, events[0])
	if len(oldSides) != 1 || oldSides[0].Digest != digestA || newSide.Digest != digestB || newSide.Transition != RunningCodeTransitionStarted {
		t.Fatalf("expected A -> B after 2h scale-to-zero, got old=%+v new=%+v", oldSides, newSide)
	}
}

func TestRunningCodeTracker_BoundedJobMetadataForLargeCohort(t *testing.T) {
	var capturedJob RunningCodeJob
	var mu sync.Mutex
	prev := SetRunningCodeResolver(func(_ context.Context, job RunningCodeJob) (RunningCodeResolution, error) {
		mu.Lock()
		capturedJob = job
		mu.Unlock()
		return RunningCodeResolution{}, nil
	})
	t.Cleanup(func() { SetRunningCodeResolver(prev) })

	tracker, binding, synced, clock := newTestRunningCodeHarness(t)
	// Add 20 distinct baseline digests during initial sync.
	for i := 0; i < 20; i++ {
		hex := fmt.Sprintf("%064x", i+1)
		digest := "ghcr.io/acme/api@sha256:" + hex
		pod := testDirectOwnerPod("prod", fmt.Sprintf("ds-%02d", i), fmt.Sprintf("pod-%02d", i), "DaemonSet", "agent", "ds-agent", "agent", fmt.Sprintf("ghcr.io/acme/api:v%d", i), "docker-pullable://"+digest)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: string(pod.UID)}, pod, nil)
	}

	synced.Store(true)
	clock.Advance(time.Minute)

	newHex := fmt.Sprintf("%064x", 99)
	newDigest := "ghcr.io/acme/api@sha256:" + newHex
	podNew := testDirectOwnerPod("prod", "ds-new", "pod-new", "DaemonSet", "agent", "ds-agent", "agent", "ghcr.io/acme/api:v99", "docker-pullable://"+newDigest)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: string(podNew.UID)}, podNew, nil)

	events := waitRunningCodeEvents(t, binding, 1)

	mu.Lock()
	job := capturedJob
	mu.Unlock()

	if len(job.OldDigests) > defaultMaxLastCohort {
		t.Fatalf("expected <= %d OldDigests in job, got %d", defaultMaxLastCohort, len(job.OldDigests))
	}
	if job.OmittedOld != 20-defaultMaxLastCohort {
		t.Fatalf("expected job.OmittedOld = %d, got %d", 20-defaultMaxLastCohort, job.OmittedOld)
	}
	if len(job.Images) > len(job.OldDigests)+1 {
		t.Fatalf("expected Images bounded to job digests (<= %d), got %d", len(job.OldDigests)+1, len(job.Images))
	}
	if len(job.Snapshots) > len(job.OldDigests)+1 {
		t.Fatalf("expected Snapshots bounded to job digests (<= %d), got %d", len(job.OldDigests)+1, len(job.Snapshots))
	}

	_, oldSides, newSide := decodeFieldSides(t, events[0])
	if len(oldSides) > defaultMaxLastCohort {
		t.Fatalf("expected <= %d oldSides in row, got %d", defaultMaxLastCohort, len(oldSides))
	}
	if newSide.OmittedOld != 20-defaultMaxLastCohort {
		t.Fatalf("expected newSide.OmittedOld = %d, got %d", 20-defaultMaxLastCohort, newSide.OmittedOld)
	}
	if !strings.Contains(events[0].Diff.Summary, "+12 more") {
		t.Fatalf("expected summary to mention omitted count (+12 more), got %q", events[0].Diff.Summary)
	}
}

func TestRunningCodeTracker_BlockedResolverDoesNotDelayTicker(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	prevResolver := SetRunningCodeResolver(func(ctx context.Context, _ RunningCodeJob) (RunningCodeResolution, error) {
		enterOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return RunningCodeResolution{}, nil
		case <-ctx.Done():
			return RunningCodeResolution{}, ctx.Err()
		}
	})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
		SetRunningCodeResolver(prevResolver)
	})

	tracker, binding, synced, clock := newTestRunningCodeHarness(t)
	// Queue a job directly so run() blocks inside the resolver before synced becomes true.
	tracker.enqueueJob(RunningCodeJob{
		Root:           RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "api", UID: "dep-1"},
		Container:      "api",
		OldDigests:     []string{testDigest("a")},
		NewDigest:      testDigest("b"),
		Transition:     RunningCodeTransitionStarted,
		ObservedAt:     clock.Now(),
		Binding:        binding,
		ClusterContext: "test-ctx",
	})
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("resolver did not start")
	}

	// While the resolver is still blocked, marking the cache synced must let the
	// ticker goroutine trigger reconstruction without waiting for the job.
	synced.Store(true)
	deadline := time.Now().Add(500 * time.Millisecond)
	for !tracker.reconstructPassDone.Load() {
		if time.Now().After(deadline) {
			t.Fatal("ticker was blocked by an in-flight resolver job")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Shutdown stops both goroutines cleanly even while a job is in flight.
	tracker.stop()
	select {
	case <-tracker.done:
	case <-time.After(2 * time.Second):
		t.Fatal("tracker did not shut down cleanly")
	}
}

type blockingAppendStore struct {
	timeline.EventStore
	entered chan struct{}
	exited  atomic.Bool
	gotCtx  atomic.Bool
}

func (s *blockingAppendStore) Append(ctx context.Context, event timeline.TimelineEvent) error {
	if ctx.Done() != nil {
		s.gotCtx.Store(true)
	}
	select {
	case <-s.entered:
	default:
		close(s.entered)
	}
	select {
	case <-ctx.Done():
		time.Sleep(25 * time.Millisecond)
		s.exited.Store(true)
		return ctx.Err()
	case <-time.After(2 * time.Second):
		s.exited.Store(true)
		return errors.New("append context was not cancelled")
	}
}

func TestRunningCodeTracker_StopWaitsAndCancelsStoreOps(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(timeline.ResetStore)

	spy := &blockingAppendStore{EventStore: timeline.GetStore(), entered: make(chan struct{})}
	timeline.SetStoreForTest(spy)
	binding := timeline.CaptureStore()

	cache := newTestRunningCodeCache(t)
	var synced atomic.Bool
	clock := newTestClock(time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC))
	tracker := newRunningCodeTrackerWithOptions(cache, synced.Load, binding, "test-ctx", runningCodeTrackerOptions{
		now:                   clock.Now,
		rollbackCheckInterval: 5 * time.Millisecond,
	})

	tracker.enqueueJob(RunningCodeJob{
		Root:           RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "api", UID: "dep-1"},
		Container:      "api",
		OldDigests:     []string{testDigest("a")},
		NewDigest:      testDigest("b"),
		Transition:     RunningCodeTransitionStarted,
		ObservedAt:     clock.Now(),
		Binding:        binding,
		ClusterContext: "test-ctx",
	})

	select {
	case <-spy.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("store.Append was not called")
	}

	tracker.stop()
	if !spy.exited.Load() {
		t.Fatal("stop() returned before tracker goroutines finished")
	}
	if !spy.gotCtx.Load() {
		t.Fatal("store.Append did not receive tracker's cancellable context")
	}
	select {
	case <-tracker.done:
	default:
		t.Fatal("tracker.done was not closed when stop() returned")
	}
}

type emptyListRoundTripper struct{}

func (emptyListRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"apiVersion":"v1","kind":"List","items":[]}`)),
	}, nil
}

func TestRunningCodeTracker_UsesConnectionTimelineBinding(t *testing.T) {
	t.Cleanup(ResetTestState)
	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(timeline.ResetStore)

	reqClient, err := kubernetes.NewForConfig(&rest.Config{
		Host:      "http://in-memory.invalid",
		Transport: emptyListRoundTripper{},
	})
	if err != nil {
		t.Fatalf("NewForConfig: %v", err)
	}
	conn := &Connection{
		clients:     &sharedKubernetesClients{clientset: reqClient, informerClientset: fake.NewClientset()},
		contextName: "conn-binding-test",
	}
	wantBinding := conn.captureTimeline()
	// Reset global store so timeline.CaptureStore() would return a different binding.
	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("re-InitStore: %v", err)
	}
	if timeline.CaptureStore() == wantBinding {
		t.Fatal("expected global CaptureStore to differ from connection's captured binding")
	}

	if err := conn.initResourceCache(context.Background()); err != nil {
		t.Fatalf("initResourceCache: %v", err)
	}
	t.Cleanup(conn.Close)
	cache := conn.ResourceCache()
	if cache == nil || cache.runningCode == nil {
		t.Fatal("expected runningCode tracker on cache")
	}
	if cache.runningCode.binding != wantBinding {
		t.Fatalf("tracker binding = %p, want connection's binding %p (global is %p)", cache.runningCode.binding, wantBinding, timeline.CaptureStore())
	}
}

func TestRunningCodeTracker_BlockedWorkloadDoesNotDelayUnrelatedWorkload(t *testing.T) {
	blockA1 := make(chan struct{})
	a1Entered := make(chan struct{})
	a1Done := atomic.Bool{}
	a2EnteredBeforeA1Done := atomic.Bool{}
	var aCalls atomic.Int32
	var a1Once sync.Once

	prev := SetRunningCodeResolver(func(ctx context.Context, job RunningCodeJob) (RunningCodeResolution, error) {
		if job.Root.UID == "dep-a" {
			call := aCalls.Add(1)
			if call == 1 {
				a1Once.Do(func() { close(a1Entered) })
				select {
				case <-blockA1:
				case <-ctx.Done():
					return RunningCodeResolution{}, ctx.Err()
				}
				a1Done.Store(true)
			} else if !a1Done.Load() {
				a2EnteredBeforeA1Done.Store(true)
			}
		}
		return RunningCodeResolution{}, nil
	})
	t.Cleanup(func() {
		select {
		case <-blockA1:
		default:
			close(blockA1)
		}
		SetRunningCodeResolver(prev)
	})

	tracker, binding, _, clock := newTestRunningCodeHarness(t)
	digestA, digestB, digestC := testDigest("a"), testDigest("b"), testDigest("c")

	tracker.enqueueJob(RunningCodeJob{
		Root:           RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "svc-a", UID: "dep-a"},
		Container:      "api",
		OldDigests:     []string{digestA},
		NewDigest:      digestB,
		Images:         map[string]string{digestA: "ghcr.io/acme/a:v1", digestB: "ghcr.io/acme/a:v2"},
		Transition:     RunningCodeTransitionStarted,
		ObservedAt:     clock.Now(),
		Binding:        binding,
		ClusterContext: "test-ctx",
	})
	select {
	case <-a1Entered:
	case <-time.After(2 * time.Second):
		t.Fatal("workload A job 1 did not enter resolver")
	}

	// Enqueue a second job for workload A (must wait behind A1) and a job for
	// unrelated workload B (must not be delayed by blocked A1).
	tracker.enqueueJob(RunningCodeJob{
		Root:           RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "svc-a", UID: "dep-a"},
		Container:      "api",
		OldDigests:     []string{digestB},
		NewDigest:      digestC,
		Images:         map[string]string{digestB: "ghcr.io/acme/a:v2", digestC: "ghcr.io/acme/a:v3"},
		Transition:     RunningCodeTransitionStarted,
		ObservedAt:     clock.Add(time.Second),
		Binding:        binding,
		ClusterContext: "test-ctx",
	})
	tracker.enqueueJob(RunningCodeJob{
		Root:           RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "svc-b", UID: "dep-b"},
		Container:      "api",
		OldDigests:     []string{digestA},
		NewDigest:      digestB,
		Images:         map[string]string{digestA: "ghcr.io/acme/b:v1", digestB: "ghcr.io/acme/b:v2"},
		Transition:     RunningCodeTransitionStarted,
		ObservedAt:     clock.Add(2 * time.Second),
		Binding:        binding,
		ClusterContext: "test-ctx",
	})

	events := waitRunningCodeEvents(t, binding, 1)
	if events[0].UID != "dep-b" {
		t.Fatalf("first completed event UID = %q, want dep-b while dep-a is blocked", events[0].UID)
	}
	if aCalls.Load() != 1 {
		t.Fatalf("workload A resolver calls while A1 blocked = %d, want 1 (per-workload ordering)", aCalls.Load())
	}

	close(blockA1)
	events = waitRunningCodeEvents(t, binding, 3)
	if len(events) != 3 {
		t.Fatalf("total events = %d, want 3", len(events))
	}
	if a2EnteredBeforeA1Done.Load() {
		t.Fatal("workload A job 2 entered resolver before job 1 finished")
	}
}

func TestRunningCodeTracker_ResolverConcurrencyIsBounded(t *testing.T) {
	gate := make(chan struct{})
	var closeGate sync.Once
	release := func() { closeGate.Do(func() { close(gate) }) }
	var cur, peak, entered atomic.Int32

	prev := SetRunningCodeResolver(func(ctx context.Context, _ RunningCodeJob) (RunningCodeResolution, error) {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		entered.Add(1)
		defer cur.Add(-1)
		select {
		case <-gate:
		case <-ctx.Done():
			return RunningCodeResolution{}, ctx.Err()
		}
		return RunningCodeResolution{}, nil
	})
	t.Cleanup(func() {
		release()
		SetRunningCodeResolver(prev)
	})

	tracker, binding, _, clock := newTestRunningCodeHarness(t)
	digestA, digestB := testDigest("a"), testDigest("b")
	const total = runningCodeResolveWorkers + 2
	for i := range total {
		uid := fmt.Sprintf("dep-%d", i)
		tracker.enqueueJob(RunningCodeJob{
			Root:           RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: uid, UID: uid},
			Container:      "api",
			OldDigests:     []string{digestA},
			NewDigest:      digestB,
			Images:         map[string]string{digestA: "ghcr.io/acme/a:v1", digestB: "ghcr.io/acme/a:v2"},
			Transition:     RunningCodeTransitionStarted,
			ObservedAt:     clock.Add(time.Duration(i) * time.Second),
			Binding:        binding,
			ClusterContext: "test-ctx",
		})
	}

	deadline := time.Now().Add(2 * time.Second)
	for entered.Load() < runningCodeResolveWorkers && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(30 * time.Millisecond)
	if got := entered.Load(); got != runningCodeResolveWorkers {
		t.Fatalf("entered while gated = %d, want %d", got, runningCodeResolveWorkers)
	}
	if got := peak.Load(); got > runningCodeResolveWorkers {
		t.Fatalf("peak concurrent resolutions = %d, want <= %d", got, runningCodeResolveWorkers)
	}

	release()
	events := waitRunningCodeEvents(t, binding, total)
	if len(events) != total {
		t.Fatalf("events = %d, want %d", len(events), total)
	}
}

func TestRunningCodeTracker_OverflowPreservesPerWorkloadOrder(t *testing.T) {
	// Construct a tracker without starting its worker loop so we can drive
	// enqueueJob / popRunnableJob / finishWorkloadJob deterministically.
	tracker := &runningCodeTracker{
		maxLastCohort: defaultMaxLastCohort,
		inFlight:      make(map[string]bool),
		workNotify:    make(chan struct{}, 1),
	}

	makeJob := func(uid, oldD, newD string) RunningCodeJob {
		return RunningCodeJob{
			Root:       RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: uid, UID: uid},
			Container:  "api",
			OldDigests: []string{oldD},
			NewDigest:  newD,
			Images:     map[string]string{oldD: "ghcr.io/acme/api:old", newD: "ghcr.io/acme/api:new"},
			Transition: RunningCodeTransitionStarted,
		}
	}

	d1, d2, d3, d4 := testDigest("1"), testDigest("2"), testDigest("3"), testDigest("4")

	// Fill the main queue with filler jobs for another workload so the next job
	// for target-dep spills into unresolved.
	for i := range runningCodeQueueSize {
		tracker.enqueueJob(makeJob("filler", d1, fmt.Sprintf("ghcr.io/acme/fill@sha256:%064x", i)))
	}

	// Target job 1 spills to unresolved because the main queue is full.
	tracker.enqueueJob(makeJob("target", d1, d2))

	// Pop one filler job so the main queue now has free capacity.
	fillJob, fillKey, ok := tracker.popRunnableJob()
	if !ok || fillKey != "filler" {
		t.Fatalf("first pop = (%q, %v), want filler", fillKey, ok)
	}
	_ = fillJob

	// Target job 2 arrives while the main queue has space, but target already
	// has job 1 waiting in unresolved. Job 2 must not overtake job 1.
	tracker.enqueueJob(makeJob("target", d2, d3))

	// Target job 3 also arrives while the main queue has space.
	tracker.enqueueJob(makeJob("target", d3, d4))

	// Drain all target jobs in pop order (filler is in-flight, so every
	// subsequent runnable job belongs to target).
	var gotDigests []string
	for {
		job, key, ok := tracker.popRunnableJob()
		if !ok {
			break
		}
		if key != "target" {
			t.Fatalf("unexpected popped workload %q while filler is in-flight", key)
		}
		gotDigests = append(gotDigests, job.NewDigest)
		tracker.finishWorkloadJob(key)
	}

	want := []string{d2, d3, d4}
	if len(gotDigests) != len(want) {
		t.Fatalf("popped %d target jobs (%v), want %d (%v)", len(gotDigests), gotDigests, len(want), want)
	}
	for i := range want {
		if gotDigests[i] != want[i] {
			t.Fatalf("target job %d = %s, want %s (full order: %v)", i, gotDigests[i], want[i], gotDigests)
		}
	}

	// Once target's overflow jobs have drained, a subsequent job for target can
	// use the main queue again (unresolvedByWorkload cleaned up).
	d5 := testDigest("5")
	tracker.enqueueJob(makeJob("target", d4, d5))
	job, key, ok := tracker.popRunnableJob()
	if !ok || key != "target" || job.NewDigest != d5 || job.skipResolve {
		t.Fatalf("post-drain job = (key=%q, digest=%s, skipResolve=%v, ok=%v), want resolved target job %s", key, job.NewDigest, job.skipResolve, ok, d5)
	}
	tracker.finishWorkloadJob(key)
	tracker.finishWorkloadJob(fillKey)
}

func TestRunningCodeTracker_UnwatchedReplicaSetsDoNotStashOrSpin(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	for _, tc := range []struct {
		name   string
		scopes map[string]k8score.ResourceScope
		podNS  string
	}{
		{
			name: "replicasets disabled",
			scopes: map[string]k8score.ResourceScope{
				"pods":        {Enabled: true},
				"replicasets": {Enabled: false},
			},
			podNS: "default",
		},
		{
			name: "replicasets does not cover pod namespace",
			scopes: map[string]k8score.ResourceScope{
				"pods":        {Enabled: true},
				"replicasets": {Enabled: true, Namespace: "watched"},
			},
			podNS: "unwatched",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 1000}); err != nil {
				t.Fatalf("InitStore: %v", err)
			}
			t.Cleanup(timeline.ResetStore)
			binding := timeline.CaptureStore()

			core, err := k8score.NewResourceCache(k8score.CacheConfig{
				Client:         fake.NewSimpleClientset(),
				ResourceScopes: tc.scopes,
			})
			if err != nil {
				t.Fatalf("NewResourceCache: %v", err)
			}
			t.Cleanup(core.Stop)

			var synced atomic.Bool
			tracker := newRunningCodeTrackerWithOptions(&ResourceCache{ResourceCache: core}, synced.Load, binding, "test-ctx", runningCodeTrackerOptions{
				rollbackCheckInterval: 5 * time.Millisecond,
			})
			t.Cleanup(tracker.stop)

			digestA := testDigest("a")
			podBefore := testDeploymentPod(tc.podNS, "api-before", "pod-before", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA, true)
			tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-before"}, podBefore, nil)

			synced.Store(true)
			tracker.flushPendingReplicaSets()
			if got := tracker.pendingRSCount.Load(); got != 0 {
				t.Fatalf("pendingRSCount after sync = %d, want 0 (unwatched RS must be dropped, not spin)", got)
			}

			podAfter := testDeploymentPod(tc.podNS, "api-after", "pod-after", "api-rs2", "rs-2", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA, true)
			tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-after"}, podAfter, nil)
			if got := tracker.pendingRSCount.Load(); got != 0 {
				t.Fatalf("pendingRSCount after post-sync pod = %d, want 0 (must not stash when RS informer is unavailable for namespace)", got)
			}
		})
	}
}

func TestRunningCodeTracker_RescansCachedPodsAfterReplicaSetSyncBeyondPendingCap(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 1000}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(timeline.ResetStore)
	binding := timeline.CaptureStore()

	digestA := testDigest("a")
	digestB := testDigest("b")
	controller := true

	pod1 := testDeploymentPod("default", "api1-a", "pod-1a", "api1-rs1", "rs-1", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA, true)
	pod2 := testDeploymentPod("default", "api2-a", "pod-2a", "api2-rs1", "rs-2", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA, true)
	rs1 := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default", Name: "api1-rs1", UID: "rs-1",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "Deployment", Name: "api1", UID: "dep-1", Controller: &controller,
			}},
		},
	}
	rs2 := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default", Name: "api2-rs1", UID: "rs-2",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "Deployment", Name: "api2", UID: "dep-2", Controller: &controller,
			}},
		},
	}

	client := fake.NewSimpleClientset(pod1, pod2, rs1, rs2)
	// Start cache with replicasets delayed so pods sync before replicasets, simulating Phase 1 -> Phase 2.
	core, err := k8score.NewResourceCache(k8score.CacheConfig{
		Client: client,
		ResourceScopes: map[string]k8score.ResourceScope{
			"deployments": {Enabled: true},
			"replicasets": {Enabled: true},
			"pods":        {Enabled: true},
		},
		DeferredTypes:   map[string]bool{"replicasets": true},
		DebugSyncDelays: map[string]time.Duration{"replicasets": 150 * time.Millisecond},
	})
	if err != nil {
		t.Fatalf("NewResourceCache: %v", err)
	}
	t.Cleanup(core.Stop)

	clock := newTestClock(time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC))
	var synced atomic.Bool
	tracker := newRunningCodeTrackerWithOptions(&ResourceCache{ResourceCache: core}, synced.Load, binding, "test-ctx", runningCodeTrackerOptions{
		now:                   clock.Now,
		rollbackCheckInterval: 10 * time.Millisecond,
	})
	// Tight pending cap so pod2 is dropped from the pending buffer during startup.
	tracker.mu.Lock()
	tracker.maxPendingPods = 1
	tracker.mu.Unlock()
	t.Cleanup(tracker.stop)

	// Feed both pods during initial sync while replicasets is still unsynced.
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: string(pod1.UID)}, pod1, nil)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: string(pod2.UID)}, pod2, nil)
	synced.Store(true)

	// Wait for replicasets informer to sync and the baseline rescan to populate dep-2.
	deadline := time.Now().Add(3 * time.Second)
	for {
		tracker.mu.Lock()
		_, hasPod2 := tracker.pods[pod2.UID]
		tracker.mu.Unlock()
		if hasPod2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("pod2 dropped by pending cap was not recovered into baseline after ReplicaSets synced")
		}
		time.Sleep(15 * time.Millisecond)
	}
	assertNoRunningCodeEvents(t, binding)

	// Now roll out dep-2 to digestB; because pod2's baseline was recovered, A -> B must be emitted.
	clock.Advance(time.Minute)
	pod2b := testDeploymentPod("default", "api2-b", "pod-2b", "api2-rs1", "rs-2", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB, true)
	pod2b.CreationTimestamp = metav1.NewTime(clock.Now())
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: string(pod2b.UID)}, pod2b, nil)

	events := waitRunningCodeEvents(t, binding, 1)
	_, oldSides, newSide := decodeFieldSides(t, events[0])
	if events[0].Name != "api2" || len(oldSides) != 1 || oldSides[0].Digest != digestA || newSide.Digest != digestB {
		t.Fatalf("expected api2 A->B after baseline rescan, got name=%s old=%+v new=%+v", events[0].Name, oldSides, newSide)
	}
}

func TestRunningCodeTracker_NoRollbackWhileWorkloadDeleting(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	controller := true
	rs1 := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default", Name: "api-rs1", UID: "rs-1",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "Deployment", Name: "api", UID: "dep-api", Controller: &controller,
			}},
		},
	}
	rs2 := rs1.DeepCopy()
	rs2.Name, rs2.UID = "api-rs2", "rs-2"

	tracker, binding, synced, clock := newTestRunningCodeHarness(t, rs1, rs2)
	digestA := testDigest("a")
	digestB := testDigest("b")

	podA := testDeploymentPod("default", "api-a", "pod-a", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA, true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-a"}, podA, nil)
	synced.Store(true)

	clock.Advance(time.Minute)
	podB := testDeploymentPod("default", "api-b", "pod-b", "api-rs2", "rs-2", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestB, true)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-b"}, podB, nil)
	waitRunningCodeEvents(t, binding, 1)

	// Workload is being deleted while both Pods are still active.
	tracker.observeChange(nil, ResourceChange{Kind: "Deployment", Namespace: "default", Name: "api", UID: "dep-api", Operation: k8score.OpDelete}, nil, nil)

	// New Pod exits first while old Pod lingers past rollbackGrace.
	clock.Advance(10 * time.Second)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpDelete, UID: "pod-b"}, podB, nil)

	clock.Advance(defaultRollbackGrace + 10*time.Second)
	tracker.flushPendingRollbacks()
	time.Sleep(30 * time.Millisecond)

	events := runningCodeRows(t, binding)
	if len(events) != 1 {
		t.Fatalf("expected no rolled_back event while workload is deleting, got %d events: %+v", len(events), events)
	}
}

func TestRunningCodeTracker_NoRollbackOnMixedArchScaleDown(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 1000}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(timeline.ResetStore)
	binding := timeline.CaptureStore()

	controller := true
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default", Name: "api-rs1", UID: "rs-1",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "Deployment", Name: "api", UID: "dep-api", Controller: &controller,
			}},
		},
	}
	nodeAmd := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-amd64"},
		Status:     corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{OperatingSystem: "linux", Architecture: "amd64"}},
	}
	nodeArm := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-arm64"},
		Status:     corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{OperatingSystem: "linux", Architecture: "arm64"}},
	}
	core, err := k8score.NewResourceCache(k8score.CacheConfig{
		Client: fake.NewClientset(rs, nodeAmd, nodeArm),
		ResourceScopes: map[string]k8score.ResourceScope{
			"deployments": {Enabled: true},
			"replicasets": {Enabled: true},
			"pods":        {Enabled: true},
			"nodes":       {Enabled: true},
		},
	})
	if err != nil {
		t.Fatalf("NewResourceCache: %v", err)
	}
	t.Cleanup(core.Stop)

	clock := newTestClock(time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC))
	var synced atomic.Bool
	tracker := newRunningCodeTrackerWithOptions(&ResourceCache{ResourceCache: core}, synced.Load, binding, "test-ctx", runningCodeTrackerOptions{
		now:                   clock.Now,
		rollbackCheckInterval: 5 * time.Millisecond,
	})
	t.Cleanup(tracker.stop)

	digestV1 := testDigest("1")
	digestAmd := testDigest("a")
	digestArm := testDigest("b")
	podV1 := testDeploymentPod("default", "api-v1", "pod-v1", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestV1, true)
	podV1.Spec.NodeName = "node-amd64"
	podAmd := testDeploymentPod("default", "api-amd", "pod-amd", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestAmd, true)
	podAmd.Spec.NodeName = "node-amd64"
	podArm := testDeploymentPod("default", "api-arm", "pod-arm", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestArm, true)
	podArm.Spec.NodeName = "node-arm64"

	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-v1"}, podV1, nil)
	synced.Store(true)

	// Roll out multi-arch v2 across amd64 and arm64; only one RunningCodeChanged row should fire.
	clock.Advance(time.Minute)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-amd"}, podAmd, nil)
	waitRunningCodeEvents(t, binding, 1)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-arm"}, podArm, nil)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpDelete, UID: "pod-v1"}, podV1, nil)

	// Scale down the announced amd64 node; only arm64 child digest remains. Must not emit rolled_back.
	clock.Advance(10 * time.Second)
	tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpDelete, UID: "pod-amd"}, podAmd, nil)

	clock.Advance(defaultRollbackGrace + 10*time.Second)
	tracker.flushPendingRollbacks()
	time.Sleep(30 * time.Millisecond)

	events := runningCodeRows(t, binding)
	if len(events) != 1 {
		t.Fatalf("expected no rolled_back event on mixed-arch scale-down, got %d events: %+v", len(events), events)
	}
}

func TestRunningCodeTracker_OrphanedAndDeletedPodCleanup(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	controller := true
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default", Name: "api-rs1", UID: "rs-1",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "Deployment", Name: "api", UID: "dep-api", Controller: &controller,
			}},
		},
	}

	t.Run("orphaning a pod on update removes it from tracking and its old cohort", func(t *testing.T) {
		tracker, _, synced, _ := newTestRunningCodeHarness(t, rs)
		digestA := testDigest("a")
		pod := testDeploymentPod("default", "api-1", "pod-1", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA, true)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-1"}, pod, nil)
		synced.Store(true)

		orphaned := pod.DeepCopy()
		orphaned.OwnerReferences = nil
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpUpdate, UID: "pod-1"}, orphaned, pod)

		tracker.mu.Lock()
		_, stillTracked := tracker.pods["pod-1"]
		var count int
		if root := tracker.roots["dep-api"]; root != nil && root.containers["api"] != nil {
			count = root.containers["api"].current[digestA]
		}
		tracker.mu.Unlock()
		if stillTracked || count != 0 {
			t.Fatalf("orphaned pod leaked: stillTracked=%v cohortCount=%d, want false and 0", stillTracked, count)
		}
	})

	t.Run("deleting a pod with missing owner references still removes it from tracking", func(t *testing.T) {
		tracker, _, synced, _ := newTestRunningCodeHarness(t, rs)
		digestA := testDigest("a")
		pod := testDeploymentPod("default", "api-1", "pod-1", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA, true)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-1"}, pod, nil)
		synced.Store(true)

		deletedNoOwner := pod.DeepCopy()
		deletedNoOwner.OwnerReferences = nil
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpDelete, UID: "pod-1"}, deletedNoOwner, nil)

		tracker.mu.Lock()
		_, stillTracked := tracker.pods["pod-1"]
		var count int
		if root := tracker.roots["dep-api"]; root != nil && root.containers["api"] != nil {
			count = root.containers["api"].current[digestA]
		}
		tracker.mu.Unlock()
		if stillTracked || count != 0 {
			t.Fatalf("deleted ownerless pod leaked: stillTracked=%v cohortCount=%d, want false and 0", stillTracked, count)
		}
	})
}

func TestRunningCodeTracker_StartupCoreCacheNoRace(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	controller := true
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "db", UID: "sts-db"},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "db-0",
			UID:       "pod-db-0",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "StatefulSet",
				Name:       "db",
				UID:        "sts-db",
				Controller: &controller,
			}},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "db", Image: "ghcr.io/acme/db:v1"}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:    "db",
				Image:   "ghcr.io/acme/db:v1",
				ImageID: "docker-pullable://" + testDigest("a"),
				State:   corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
			}},
		},
	}

	core := newTestRunningCodeCache(t, sts).ResourceCache
	wrapped := &ResourceCache{}
	var synced atomic.Bool
	tracker := newRunningCodeTrackerWithDeps(wrapped, synced.Load, nil, "test-ctx")
	t.Cleanup(func() {
		tracker.stop()
		<-tracker.done
	})

	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: string(pod.UID)}, pod, nil)
	}()
	go func() {
		defer wg.Done()
		<-start
		wrapped.ResourceCache = core
		tracker.setCoreCache(core)
	}()
	close(start)
	wg.Wait()
}

func TestRunningCodeTracker_NoExtraChangeOnMixedArchRolloutOrReschedule(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	newMixedArchHarness := func(t *testing.T) (*runningCodeTracker, *timeline.StoreBinding, *atomic.Bool, *testClock) {
		t.Helper()
		if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 1000}); err != nil {
			t.Fatalf("InitStore: %v", err)
		}
		t.Cleanup(timeline.ResetStore)
		binding := timeline.CaptureStore()

		controller := true
		rs := &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "default", Name: "api-rs1", UID: "rs-1",
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: "apps/v1", Kind: "Deployment", Name: "api", UID: "dep-api", Controller: &controller,
				}},
			},
		}
		nodeAmd := &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-amd64"},
			Status:     corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{OperatingSystem: "linux", Architecture: "amd64"}},
		}
		nodeArm := &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-arm64"},
			Status:     corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{OperatingSystem: "linux", Architecture: "arm64"}},
		}
		core, err := k8score.NewResourceCache(k8score.CacheConfig{
			Client: fake.NewClientset(rs, nodeAmd, nodeArm),
			ResourceScopes: map[string]k8score.ResourceScope{
				"deployments": {Enabled: true},
				"replicasets": {Enabled: true},
				"pods":        {Enabled: true},
				"nodes":       {Enabled: true},
			},
		})
		if err != nil {
			t.Fatalf("NewResourceCache: %v", err)
		}
		t.Cleanup(core.Stop)

		clock := newTestClock(time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC))
		var synced atomic.Bool
		tracker := newRunningCodeTrackerWithOptions(&ResourceCache{ResourceCache: core}, synced.Load, binding, "test-ctx", runningCodeTrackerOptions{
			now:                   clock.Now,
			rollbackCheckInterval: 5 * time.Millisecond,
		})
		t.Cleanup(func() {
			tracker.stop()
			<-tracker.done
		})
		return tracker, binding, &synced, clock
	}

	t.Run("mixed amd64 and arm64 rollout emits a single RunningCodeChanged row", func(t *testing.T) {
		tracker, binding, synced, clock := newMixedArchHarness(t)
		digestV1 := testDigest("1")
		digestV2Amd := testDigest("a")
		digestV2Arm := testDigest("b")

		podV1 := testDeploymentPod("default", "api-v1", "pod-v1", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestV1, true)
		podV1.Spec.NodeName = "node-amd64"
		podV2Amd := testDeploymentPod("default", "api-v2-amd", "pod-v2-amd", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestV2Amd, true)
		podV2Amd.Spec.NodeName = "node-amd64"
		podV2Arm := testDeploymentPod("default", "api-v2-arm", "pod-v2-arm", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestV2Arm, true)
		podV2Arm.Spec.NodeName = "node-arm64"

		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-v1"}, podV1, nil)
		synced.Store(true)

		clock.Advance(time.Minute)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-v2-amd"}, podV2Amd, nil)
		waitRunningCodeEvents(t, binding, 1)

		clock.Advance(10 * time.Second)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-v2-arm"}, podV2Arm, nil)
		time.Sleep(30 * time.Millisecond)

		events := runningCodeRows(t, binding)
		if len(events) != 1 {
			t.Fatalf("got %d RunningCodeChanged rows on mixed-arch rollout, want 1: %+v", len(events), events)
		}
	})

	t.Run("evicted pod rescheduled on another arch emits no RunningCodeChanged row", func(t *testing.T) {
		tracker, binding, synced, clock := newMixedArchHarness(t)
		digestAmd := testDigest("a")
		digestArm := testDigest("b")

		podAmd := testDeploymentPod("default", "api-amd", "pod-amd", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestAmd, true)
		podAmd.Spec.NodeName = "node-amd64"
		podArm := testDeploymentPod("default", "api-arm", "pod-arm", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v2", "docker-pullable://"+digestArm, true)
		podArm.Spec.NodeName = "node-arm64"

		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-amd"}, podAmd, nil)
		synced.Store(true)

		clock.Advance(time.Minute)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpDelete, UID: "pod-amd"}, podAmd, nil)
		clock.Advance(10 * time.Second)
		tracker.observeChange(nil, ResourceChange{Kind: "Pod", Operation: k8score.OpAdd, UID: "pod-arm"}, podArm, nil)
		time.Sleep(30 * time.Millisecond)

		events := runningCodeRows(t, binding)
		if len(events) != 0 {
			t.Fatalf("got %d RunningCodeChanged rows on arch reschedule, want 0: %+v", len(events), events)
		}
	})
}

func TestRunningCodeTracker_RescanSkipsPodTerminatedBeforeLock(t *testing.T) {
	prevResolver := SetRunningCodeResolver(nil)
	t.Cleanup(func() { SetRunningCodeResolver(prevResolver) })

	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 1000}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(timeline.ResetStore)
	binding := timeline.CaptureStore()

	controller := true
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default", Name: "api-rs1", UID: "rs-1",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "Deployment", Name: "api", UID: "dep-api", Controller: &controller,
			}},
		},
	}
	digestA := testDigest("a")
	pod := testDeploymentPod("default", "api-1", "pod-1", "api-rs1", "rs-1", "api", "ghcr.io/acme/api:v1", "docker-pullable://"+digestA, true)
	client := fake.NewClientset(rs, pod)
	core, err := k8score.NewResourceCache(k8score.CacheConfig{
		Client: client,
		ResourceScopes: map[string]k8score.ResourceScope{
			"deployments": {Enabled: true},
			"replicasets": {Enabled: true},
			"pods":        {Enabled: true},
		},
	})
	if err != nil {
		t.Fatalf("NewResourceCache: %v", err)
	}
	t.Cleanup(core.Stop)

	baseTime := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	var terminatePod atomic.Bool
	var synced atomic.Bool
	tracker := newRunningCodeTrackerWithOptions(&ResourceCache{ResourceCache: core}, synced.Load, binding, "test-ctx", runningCodeTrackerOptions{
		now: func() time.Time {
			if terminatePod.CompareAndSwap(true, false) {
				failed := pod.DeepCopy()
				failed.Status.Phase = corev1.PodFailed
				if _, err := client.CoreV1().Pods("default").UpdateStatus(context.Background(), failed, metav1.UpdateOptions{}); err != nil {
					t.Errorf("UpdateStatus PodFailed: %v", err)
				}
				deadline := time.Now().Add(2 * time.Second)
				for time.Now().Before(deadline) {
					if cur, err := core.Pods().Pods("default").Get("api-1"); err == nil && cur != nil && cur.Status.Phase == corev1.PodFailed {
						break
					}
					time.Sleep(5 * time.Millisecond)
				}
			}
			return baseTime
		},
	})
	t.Cleanup(func() {
		tracker.stop()
		<-tracker.done
	})

	synced.Store(true)
	terminatePod.Store(true)
	tracker.maybeRescanBaselineOnReplicaSetSync()

	tracker.mu.Lock()
	_, tracked := tracker.pods["pod-1"]
	tracker.mu.Unlock()
	if tracked {
		t.Fatal("terminated Pod was resurrected by maybeRescanBaselineOnReplicaSetSync")
	}
}
