package k8s

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

func sinceDigest(c string) string { return "sha256:" + strings.Repeat(c, 64) }

func sinceReplicaSet(name string, created time.Time, image string, annotations map[string]string) *appsv1.ReplicaSet {
	isController := true
	return &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod", Name: name, UID: types.UID(name + "-uid"),
			CreationTimestamp: metav1.NewTime(created),
			Annotations:       annotations,
			OwnerReferences:   []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "api", UID: "dep-uid", Controller: &isController}},
		},
		Spec: appsv1.ReplicaSetSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "app", Image: image}},
				},
			},
		},
	}
}

func sincePod(name string, rs *appsv1.ReplicaSet, digest string) *corev1.Pod {
	isController := true
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: name, OwnerReferences: []metav1.OwnerReference{{
			APIVersion: "apps/v1", Kind: "ReplicaSet", Name: rs.Name, UID: rs.UID, Controller: &isController,
		}}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "app", ImageID: "ghcr.io/acme/api@" + digest}}},
	}
}

func TestDeploymentReplicaSetSince(t *testing.T) {
	created := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	want := "ghcr.io/acme/api@" + sinceDigest("a")
	fresh := sinceReplicaSet("api-new", created, want, map[string]string{deploymentRevisionAnnotation: "5"})
	mutableTag := sinceReplicaSet("api-tag", created, "ghcr.io/acme/api:v1.2.3", map[string]string{deploymentRevisionAnnotation: "5"})
	older := sinceReplicaSet("api-old", created.Add(-time.Hour), "ghcr.io/acme/api@"+sinceDigest("b"), map[string]string{deploymentRevisionAnnotation: "4"})
	reused := sinceReplicaSet("api-reused", created.Add(-2*time.Hour), want, map[string]string{deploymentRevisionHistoryAnnotation: "1,3"})
	reused.OwnerReferences[0].UID = "dep-reused-uid"
	if err := InitTestResourceCache(fake.NewClientset([]runtime.Object{fresh, mutableTag, older, reused}...)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ResetResourceCache)
	cache := GetResourceCache()

	cases := []struct {
		name   string
		depUID types.UID
		pods   []*corev1.Pod
		ok     bool
	}{
		{"one fresh digest-pinned ReplicaSet runs it", "dep-uid", []*corev1.Pod{sincePod("a", fresh, sinceDigest("a")), sincePod("b", older, sinceDigest("b"))}, true},
		{"mutable tag ReplicaSet omits runningSince", "dep-uid", []*corev1.Pod{sincePod("a", mutableTag, sinceDigest("a"))}, false},
		{"two ReplicaSets run it", "dep-uid", []*corev1.Pod{sincePod("a", fresh, sinceDigest("a")), sincePod("b", older, sinceDigest("a"))}, false},
		{"a Pod of the ReplicaSet runs another digest", "dep-uid", []*corev1.Pod{sincePod("a", fresh, sinceDigest("a")), sincePod("b", fresh, sinceDigest("b"))}, false},
		{"a reused ReplicaSet", "dep-reused-uid", []*corev1.Pod{sincePod("a", reused, sinceDigest("a"))}, false},
		{"no Pod runs it", "dep-uid", []*corev1.Pod{sincePod("a", fresh, sinceDigest("b"))}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			at, ok := DeploymentReplicaSetSince(cache, tc.depUID, tc.pods, "app", want)
			if ok != tc.ok || (ok && !at.Equal(created)) {
				t.Fatalf("got (%s, %v), want ok=%v at %s", at, ok, tc.ok, created)
			}
		})
	}
	if _, ok := DeploymentReplicaSetSince(cache, "other-dep", []*corev1.Pod{sincePod("a", fresh, sinceDigest("a"))}, "app", want); ok {
		t.Fatal("a ReplicaSet of another Deployment answered")
	}
}

func TestDeploymentReplicaSetSince_NonImageRolloutAndContinuity(t *testing.T) {
	base := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	digestA := "ghcr.io/acme/api@" + sinceDigest("a")
	digestB := "ghcr.io/acme/api@" + sinceDigest("b")

	t.Run("restart or config edit keeping same digest omits runningSince", func(t *testing.T) {
		rs1 := sinceReplicaSet("api-1", base, digestA, map[string]string{deploymentRevisionAnnotation: "1"})
		rs2 := sinceReplicaSet("api-2", base.Add(time.Hour), digestA, map[string]string{deploymentRevisionAnnotation: "2"})
		if err := InitTestResourceCache(fake.NewClientset([]runtime.Object{rs1, rs2}...)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(ResetResourceCache)

		if at, ok := DeploymentReplicaSetSince(GetResourceCache(), "dep-uid", []*corev1.Pod{sincePod("p2", rs2, sinceDigest("a"))}, "app", digestA); ok {
			t.Fatalf("got (%s, true), want false when an earlier ReplicaSet pins the same digest", at)
		}
	})

	t.Run("pruned previous revision omits runningSince", func(t *testing.T) {
		rs2 := sinceReplicaSet("api-2", base.Add(time.Hour), digestA, map[string]string{deploymentRevisionAnnotation: "2"})
		if err := InitTestResourceCache(fake.NewClientset([]runtime.Object{rs2}...)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(ResetResourceCache)

		if at, ok := DeploymentReplicaSetSince(GetResourceCache(), "dep-uid", []*corev1.Pod{sincePod("p2", rs2, sinceDigest("a"))}, "app", digestA); ok {
			t.Fatalf("got (%s, true), want false when revision 1 is missing from cache", at)
		}
	})

	t.Run("genuine image change with previous revision dates new ReplicaSet creation", func(t *testing.T) {
		rs1 := sinceReplicaSet("api-1", base, digestB, map[string]string{deploymentRevisionAnnotation: "1"})
		rs2At := base.Add(time.Hour)
		rs2 := sinceReplicaSet("api-2", rs2At, digestA, map[string]string{deploymentRevisionAnnotation: "2"})
		if err := InitTestResourceCache(fake.NewClientset([]runtime.Object{rs1, rs2}...)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(ResetResourceCache)

		at, ok := DeploymentReplicaSetSince(GetResourceCache(), "dep-uid", []*corev1.Pod{nil, sincePod("p2", rs2, sinceDigest("a"))}, "app", digestA)
		if !ok || !at.Equal(rs2At) {
			t.Fatalf("got (%s, %v), want (%s, true)", at, ok, rs2At)
		}
	})
}

func TestRecentRunningCodeChanges(t *testing.T) {
	store := timeline.NewMemoryStore(100)
	base := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	row := func(id, ctxName, uid string, at time.Time, digest string) timeline.TimelineEvent {
		return timeline.TimelineEvent{
			ID: id, Timestamp: at, ClusterContext: ctxName, Source: timeline.SourceInformer,
			Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "api", UID: uid,
			EventType: timeline.EventTypeUpdate, Reason: timeline.ReasonRunningCodeChanged,
			Diff: &timeline.DiffInfo{Fields: []timeline.FieldChange{{
				Path:     "running.app",
				OldValue: []RunningCodeSide{{Digest: "ghcr.io/acme/api@" + sinceDigest("0")}},
				NewValue: RunningCodeSide{Digest: digest},
			}}},
		}
	}
	// Arrival order differs from time order.
	for _, e := range []timeline.TimelineEvent{
		row("newer", "c1", "dep-uid", base.Add(time.Hour), "ghcr.io/acme/api@"+sinceDigest("b")),
		row("older", "c1", "dep-uid", base, "ghcr.io/acme/api@"+sinceDigest("a")),
		row("other-cluster", "c2", "dep-uid", base.Add(2*time.Hour), "ghcr.io/acme/api@"+sinceDigest("c")),
		row("other-uid", "c1", "old-uid", base.Add(3*time.Hour), "ghcr.io/acme/api@"+sinceDigest("d")),
	} {
		if err := store.Append(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	got, err := RecentRunningCodeChanges(context.Background(), store, "c1", resourceid.NewRef("apps", "Deployment", "prod", "api"), "dep-uid")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !SameImageDigest(got[0].New.Digest, sinceDigest("b")) || !got[1].At.Equal(base) || got[0].Container != "app" || len(got[0].Old) != 1 {
		t.Fatalf("changes = %+v, want this cluster's and incarnation's two rows, newest first", got)
	}
}
