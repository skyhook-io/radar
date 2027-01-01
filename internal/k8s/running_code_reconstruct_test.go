package k8s

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/imagesource"
	"github.com/skyhook-io/radar/pkg/k8score"
)

// The harness clock reads 2026-11-29 10:00; these ReplicaSets are a day older,
// inside the window a store with no age limit rebuilds.
var (
	reconstructNow  = time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	reconstructBase = reconstructNow.Add(-26 * time.Hour)
)

func reconstructDeployment() *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "api", UID: "dep-uid", CreationTimestamp: metav1.NewTime(reconstructBase.Add(-time.Hour))},
	}
}

func reconstructRS(name, uid string, revision int, created time.Time, replicas int32, containers ...corev1.Container) *appsv1.ReplicaSet {
	controller := true
	return &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:         "prod",
			Name:              name,
			UID:               types.UID(uid),
			CreationTimestamp: metav1.NewTime(created),
			Annotations:       map[string]string{deploymentRevisionAnnotation: strconv.Itoa(revision)},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "Deployment", Name: "api", UID: "dep-uid", Controller: &controller,
			}},
		},
		Spec: appsv1.ReplicaSetSpec{
			Replicas: &replicas,
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: containers}},
		},
		Status: appsv1.ReplicaSetStatus{Replicas: replicas, ReadyReplicas: replicas, AvailableReplicas: replicas},
	}
}

func apiContainer(image string, env ...corev1.EnvVar) corev1.Container {
	return corev1.Container{Name: "api", Image: image, Env: env}
}

func startReconstruction(t *testing.T, tracker *runningCodeTracker, synced *atomic.Bool) {
	t.Helper()
	synced.Store(true)
	deadline := time.Now().Add(3 * time.Second)
	for !tracker.reconstructPassDone.Load() {
		if time.Now().After(deadline) {
			t.Fatal("reconstruction pass did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func runningCodeRows(t *testing.T, binding *timeline.StoreBinding) []timeline.TimelineEvent {
	t.Helper()
	events, err := binding.Store().Query(context.Background(), timeline.QueryOptions{
		ClusterContext: "test-ctx",
		Reasons:        []string{timeline.ReasonRunningCodeChanged},
		IncludeManaged: true,
		Limit:          100,
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	return events
}

func TestRunningCodeReconstruct_TagChangeBecomesOneRow(t *testing.T) {
	prev := SetRunningCodeCachedSource(nil)
	t.Cleanup(func() { SetRunningCodeCachedSource(prev) })

	v42At := reconstructBase.Add(2 * time.Hour)
	tracker, binding, synced, _ := newTestRunningCodeHarness(t,
		reconstructDeployment(),
		reconstructRS("api-41", "rs-41", 1, reconstructBase, 0, apiContainer("ghcr.io/acme/api:v41")),
		reconstructRS("api-42", "rs-42", 2, v42At, 3, apiContainer("ghcr.io/acme/api:v42")),
	)
	startReconstruction(t, tracker, synced)

	rows := runningCodeRows(t, binding)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1: %+v", len(rows), rows)
	}
	row := rows[0]
	if !row.Timestamp.Equal(v42At) || row.Source != timeline.SourceHistorical || row.UID != "dep-uid" || row.Kind != "Deployment" {
		t.Fatalf("row = %+v, want a historical Deployment row at %s", row, v42At)
	}
	if row.Message != "api: v41 → v42 (from ReplicaSet history)" {
		t.Fatalf("summary = %q", row.Message)
	}
	path, oldSides, newSide := decodeFieldSides(t, row)
	if path != "running.api" || len(oldSides) != 1 || oldSides[0].Image != "ghcr.io/acme/api:v41" || newSide.Image != "ghcr.io/acme/api:v42" {
		t.Fatalf("sides: path=%q old=%+v new=%+v", path, oldSides, newSide)
	}
	if !newSide.Reconstructed || newSide.Transition != RunningCodeTransitionStarted {
		t.Fatalf("new side must carry reconstructed and omit transition: %+v", newSide)
	}
	if newSide.Digest != "" || newSide.Revision != nil || newSide.Unknown != RunningCodeUnknownNotResolved {
		t.Fatalf("a tag must never be resolved to a digest or a commit: %+v", newSide)
	}
}

func TestRunningCodeReconstruct_PinnedDigestTakesCachedCommit(t *testing.T) {
	oldImage := "ghcr.io/acme/api@sha256:" + strings.Repeat("a", 64)
	newImage := "ghcr.io/acme/api@sha256:" + strings.Repeat("b", 64)
	var asked atomic.Int32
	prev := SetRunningCodeCachedSource(func(_ context.Context, _ *ResourceCache, namespace string, spec *corev1.PodSpec, image string) (RunningCodeSide, bool) {
		asked.Add(1)
		if namespace != "prod" || spec == nil || image != newImage {
			return RunningCodeSide{}, false
		}
		return RunningCodeSide{
			Repository: &imagesource.Fact{Value: "https://github.com/acme/api", Origin: imagesource.OriginOCILabel},
			Revision:   &imagesource.Fact{Value: "9e01d7a" + strings.Repeat("0", 33), Origin: imagesource.OriginOCILabel},
			Provenance: "none",
		}, true
	})
	t.Cleanup(func() { SetRunningCodeCachedSource(prev) })

	tracker, binding, synced, _ := newTestRunningCodeHarness(t,
		reconstructDeployment(),
		reconstructRS("api-1", "rs-1", 4, reconstructBase, 0, apiContainer(oldImage)),
		reconstructRS("api-2", "rs-2", 5, reconstructBase.Add(time.Hour), 2, apiContainer(newImage)),
	)
	startReconstruction(t, tracker, synced)

	rows := runningCodeRows(t, binding)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	_, oldSides, newSide := decodeFieldSides(t, rows[0])
	if newSide.Revision == nil || !strings.HasPrefix(newSide.Revision.Value, "9e01d7a") || newSide.Digest != newImage || !newSide.Reconstructed {
		t.Fatalf("new side = %+v, want the cached commit", newSide)
	}
	if oldSides[0].Revision != nil || oldSides[0].Digest != oldImage || oldSides[0].Unknown != RunningCodeUnknownNotResolved {
		t.Fatalf("old side = %+v, want an uncached digest left unknown", oldSides[0])
	}
	if rows[0].Message != "api: sha256:aaaaaaaaaaaa → 9e01d7a (from ReplicaSet history)" {
		t.Fatalf("summary = %q", rows[0].Message)
	}
	if asked.Load() != 2 {
		t.Fatalf("cached source asked %d times, want once per side", asked.Load())
	}
}

func TestRunningCodeReconstruct_ConfigOnlyRevisionHasNoRow(t *testing.T) {
	prev := SetRunningCodeCachedSource(nil)
	t.Cleanup(func() { SetRunningCodeCachedSource(prev) })

	tracker, binding, synced, _ := newTestRunningCodeHarness(t,
		reconstructDeployment(),
		reconstructRS("api-1", "rs-1", 1, reconstructBase, 0, apiContainer("ghcr.io/acme/api:v41", corev1.EnvVar{Name: "LOG", Value: "info"})),
		reconstructRS("api-2", "rs-2", 2, reconstructBase.Add(time.Hour), 2, apiContainer("ghcr.io/acme/api:v41", corev1.EnvVar{Name: "LOG", Value: "debug"})),
	)
	startReconstruction(t, tracker, synced)
	if rows := runningCodeRows(t, binding); len(rows) != 0 {
		t.Fatalf("a revision that changed no image must add no row, got %+v", rows)
	}
}

func TestRunningCodeReconstruct_RestartTwiceWritesOnce(t *testing.T) {
	prev := SetRunningCodeCachedSource(nil)
	t.Cleanup(func() { SetRunningCodeCachedSource(prev) })

	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeSQLite, Path: filepath.Join(t.TempDir(), "timeline.db")}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(timeline.ResetStore)
	binding := timeline.CaptureStore()
	cache := newTestRunningCodeCache(t,
		reconstructDeployment(),
		reconstructRS("api-41", "rs-41", 1, reconstructBase, 0, apiContainer("ghcr.io/acme/api:v41")),
		reconstructRS("api-42", "rs-42", 2, reconstructBase.Add(time.Hour), 0, apiContainer("ghcr.io/acme/api:v42")),
		reconstructRS("api-43", "rs-43", 3, reconstructBase.Add(2*time.Hour), 2, apiContainer("ghcr.io/acme/api:v43")),
	)

	for range 2 {
		var synced atomic.Bool
		tracker := newRunningCodeTrackerWithOptions(cache, synced.Load, binding, "test-ctx", runningCodeTrackerOptions{rollbackCheckInterval: 5 * time.Millisecond, now: func() time.Time { return reconstructNow }})
		startReconstruction(t, tracker, &synced)
		tracker.stop()
		<-tracker.done
	}

	rows := runningCodeRows(t, binding)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2 (v41→v42, v42→v43) after two restarts: %+v", len(rows), rows)
	}
}

func TestRunningCodeReconstruct_LiveRowAlreadyCoversTheChange(t *testing.T) {
	prev := SetRunningCodeCachedSource(nil)
	t.Cleanup(func() { SetRunningCodeCachedSource(prev) })

	tracker, binding, synced, _ := newTestRunningCodeHarness(t,
		reconstructDeployment(),
		reconstructRS("api-41", "rs-41", 1, reconstructBase, 0, apiContainer("ghcr.io/acme/api:v41")),
		reconstructRS("api-42", "rs-42", 2, reconstructBase.Add(time.Hour), 2, apiContainer("ghcr.io/acme/api:v42")),
	)
	digestA, digestB := testDigest("a"), testDigest("b")
	live := buildRunningCodeTimelineEvent(RunningCodeJob{
		Root:           RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "api", UID: "dep-uid"},
		Container:      "api",
		OldDigests:     []string{digestA},
		NewDigest:      digestB,
		Images:         map[string]string{digestA: "ghcr.io/acme/api:v41", digestB: "ghcr.io/acme/api:v42"},
		Transition:     RunningCodeTransitionStarted,
		ObservedAt:     reconstructBase.Add(time.Hour + time.Minute),
		ClusterContext: "test-ctx",
	}, RunningCodeResolution{})
	if err := binding.Store().Append(context.Background(), live); err != nil {
		t.Fatalf("Append: %v", err)
	}

	startReconstruction(t, tracker, synced)
	rows := runningCodeRows(t, binding)
	if len(rows) != 1 || rows[0].ID != live.ID {
		t.Fatalf("rows = %+v, want only the live row", rows)
	}
}

func TestRunningCodeReconstruct_DeploymentSeenAfterStartup(t *testing.T) {
	prev := SetRunningCodeCachedSource(nil)
	t.Cleanup(func() { SetRunningCodeCachedSource(prev) })

	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 1000}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(timeline.ResetStore)
	binding := timeline.CaptureStore()

	client := fake.NewClientset()
	core, err := k8score.NewResourceCache(k8score.CacheConfig{
		SyncPollInterval: testSyncPollInterval,
		Client:           client,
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
	var synced atomic.Bool
	tracker := newRunningCodeTrackerWithOptions(&ResourceCache{ResourceCache: core}, synced.Load, binding, "test-ctx", runningCodeTrackerOptions{rollbackCheckInterval: 5 * time.Millisecond, now: func() time.Time { return reconstructNow }})
	t.Cleanup(func() {
		tracker.stop()
		<-tracker.done
	})
	startReconstruction(t, tracker, &synced)

	for _, obj := range []runtime.Object{
		reconstructRS("api-41", "rs-41", 1, reconstructBase, 0, apiContainer("ghcr.io/acme/api:v41")),
		reconstructRS("api-42", "rs-42", 2, reconstructBase.Add(time.Hour), 2, apiContainer("ghcr.io/acme/api:v42")),
		reconstructDeployment(),
	} {
		var err error
		switch o := obj.(type) {
		case *appsv1.Deployment:
			_, err = client.AppsV1().Deployments("prod").Create(context.Background(), o, metav1.CreateOptions{})
		case *appsv1.ReplicaSet:
			_, err = client.AppsV1().ReplicaSets("prod").Create(context.Background(), o, metav1.CreateOptions{})
		}
		if err != nil {
			t.Fatalf("create: %v", err)
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		dep, _ := core.Deployments().Deployments("prod").Get("api")
		rss, _ := core.ReplicaSets().ReplicaSets("prod").List(labels.Everything())
		if dep != nil && len(rss) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cache never saw the objects")
		}
		time.Sleep(5 * time.Millisecond)
	}
	tracker.queueDeploymentReconstruction("prod", "api")
	waitRunningCodeEvents(t, binding, 1)
}

func TestReconstructedImageChanges_SkipsWhatReplicaSetsCannotDate(t *testing.T) {
	dep := reconstructDeployment()
	rs := func(name string, revision int, created time.Time, replicas int32, image string) *appsv1.ReplicaSet {
		return reconstructRS(name, "uid-"+name, revision, created, replicas, apiContainer(image))
	}
	cases := []struct {
		name string
		rss  []*appsv1.ReplicaSet
		want int
	}{
		{
			name: "a missing revision between two ReplicaSets",
			rss:  []*appsv1.ReplicaSet{rs("a", 1, reconstructBase, 0, "x:1"), rs("c", 3, reconstructBase.Add(2*time.Hour), 1, "x:3")},
		},
		{
			name: "a rollout still in progress is left to the live tracker",
			rss:  []*appsv1.ReplicaSet{rs("a", 1, reconstructBase, 2, "x:1"), rs("b", 2, reconstructBase.Add(time.Hour), 1, "x:2")},
		},
		{
			name: "a ReplicaSet another Deployment controls",
			rss: func() []*appsv1.ReplicaSet {
				other := rs("b", 2, reconstructBase.Add(time.Hour), 1, "x:2")
				other.OwnerReferences[0].UID = "other-dep"
				return []*appsv1.ReplicaSet{rs("a", 1, reconstructBase, 0, "x:1"), other}
			}(),
		},
		{
			name: "latest revision with zero ready and available replicas (typo image)",
			rss: func() []*appsv1.ReplicaSet {
				unready := rs("b", 2, reconstructBase.Add(time.Hour), 2, "x:typo")
				unready.Status.ReadyReplicas = 0
				unready.Status.AvailableReplicas = 0
				return []*appsv1.ReplicaSet{rs("a", 1, reconstructBase, 0, "x:1"), unready}
			}(),
		},
		{
			name: "latest revision scaled to zero",
			rss:  []*appsv1.ReplicaSet{rs("a", 1, reconstructBase, 0, "x:1"), rs("b", 2, reconstructBase.Add(time.Hour), 0, "x:2")},
		},
		{
			name: "consecutive finished revisions",
			rss:  []*appsv1.ReplicaSet{rs("b", 2, reconstructBase.Add(time.Hour), 1, "x:2"), rs("a", 1, reconstructBase, 0, "x:1")},
			want: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := reconstructedImageChanges(deploymentRevisions(dep, tc.rss)); len(got) != tc.want {
				t.Fatalf("changes = %+v, want %d", got, tc.want)
			}
		})
	}
}

func TestReconstructedImageChanges_ReusedReplicaSetIsApproximate(t *testing.T) {
	dep := reconstructDeployment()
	rs := func(name string, revision int, created time.Time, replicas int32, image string, history string) *appsv1.ReplicaSet {
		r := reconstructRS(name, "uid-"+name, revision, created, replicas, apiContainer(image))
		if history != "" {
			r.Annotations[deploymentRevisionHistoryAnnotation] = history
		}
		return r
	}
	t1, t2 := reconstructBase, reconstructBase.Add(time.Hour)
	cases := []struct {
		name        string
		rss         []*appsv1.ReplicaSet
		at          time.Time
		approximate bool
	}{
		{
			// a (rev 1) → b (rev 2) → back to a, renumbered 3: the rollback came
			// after b existed, and a's creation time is an hour too early.
			name:        "a rollback to an older ReplicaSet is timed at the one it left",
			rss:         []*appsv1.ReplicaSet{rs("b", 2, t2, 0, "x:2", ""), rs("a", 3, t1, 1, "x:1", "1")},
			at:          t2,
			approximate: true,
		},
		{
			// a (1) → b (2) → a (3) → b (4): b is newer than a but was reused,
			// so its creation time is not when it last took over.
			name:        "a reused ReplicaSet created after the older one is timed at its own creation",
			rss:         []*appsv1.ReplicaSet{rs("a", 3, t1, 0, "x:1", "1"), rs("b", 4, t2, 1, "x:2", "2")},
			at:          t2,
			approximate: true,
		},
		{
			name: "a ReplicaSet created for its revision is exact",
			rss:  []*appsv1.ReplicaSet{rs("a", 1, t1, 0, "x:1", ""), rs("b", 2, t2, 1, "x:2", "")},
			at:   t2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := reconstructedImageChanges(deploymentRevisions(dep, tc.rss))
			if len(got) != 1 || !got[0].at.Equal(tc.at) || got[0].approximate != tc.approximate {
				t.Fatalf("changes = %+v, want one at %s approximate=%v", got, tc.at, tc.approximate)
			}
		})
	}
}

func TestRunningCodeReconstruct_RollbackRowIsApproximate(t *testing.T) {
	prev := SetRunningCodeCachedSource(nil)
	t.Cleanup(func() { SetRunningCodeCachedSource(prev) })

	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeSQLite, Path: filepath.Join(t.TempDir(), "timeline.db")}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(timeline.ResetStore)
	binding := timeline.CaptureStore()
	v42At := reconstructBase.Add(time.Hour)
	reused := reconstructRS("api-41", "rs-41", 3, reconstructBase, 2, apiContainer("ghcr.io/acme/api:v41"))
	reused.Annotations[deploymentRevisionHistoryAnnotation] = "1"
	cache := newTestRunningCodeCache(t,
		reconstructDeployment(),
		reused,
		reconstructRS("api-42", "rs-42", 2, v42At, 0, apiContainer("ghcr.io/acme/api:v42")),
	)

	for range 2 {
		var synced atomic.Bool
		tracker := newRunningCodeTrackerWithOptions(cache, synced.Load, binding, "test-ctx", runningCodeTrackerOptions{rollbackCheckInterval: 5 * time.Millisecond, now: func() time.Time { return reconstructNow }})
		startReconstruction(t, tracker, &synced)
		tracker.stop()
		<-tracker.done
	}

	rows := runningCodeRows(t, binding)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want the one rollback after two restarts: %+v", len(rows), rows)
	}
	row := rows[0]
	if !row.Timestamp.Equal(v42At) || row.Message != "api: v42 → v41 (from ReplicaSet history, time approximate)" {
		t.Fatalf("row at %s %q, want the lower bound %s and the approximate summary", row.Timestamp, row.Message, v42At)
	}
	_, _, newSide := decodeFieldSides(t, row)
	if !newSide.Reconstructed || !newSide.ApproximateTime || !RunningCodeTimeApproximate(row) {
		t.Fatalf("new side = %+v, want reconstructed and approximateTime", newSide)
	}
	if row.ID != "running-code/replicaset/dep-uid/api/rs-41/3" {
		t.Fatalf("ID = %q", row.ID)
	}
}

func TestRunningCodeReconstruct_BoundedForAStoreWithoutAgeLimit(t *testing.T) {
	prev := SetRunningCodeCachedSource(nil)
	t.Cleanup(func() { SetRunningCodeCachedSource(prev) })

	// Eight finished revisions an hour apart, then the running one; the
	// first two are older than the 7-day window.
	start := reconstructNow.Add(-8*24*time.Hour - 30*time.Minute)
	objects := []runtime.Object{reconstructDeployment()}
	for i := 1; i <= 9; i++ {
		created := start.Add(time.Duration(i-1) * time.Hour)
		if i > 2 {
			created = reconstructNow.Add(-time.Duration(10-i) * time.Hour)
		}
		replicas := int32(0)
		if i == 9 {
			replicas = 2
		}
		objects = append(objects, reconstructRS("api-"+strconv.Itoa(i), "rs-"+strconv.Itoa(i), i, created, replicas, apiContainer("ghcr.io/acme/api:v"+strconv.Itoa(i))))
	}
	tracker, binding, synced, _ := newTestRunningCodeHarness(t, objects...)
	startReconstruction(t, tracker, synced)

	rows := runningCodeRows(t, binding)
	if len(rows) != runningCodeReconstructPerDeployment {
		t.Fatalf("rows = %d, want the newest %d", len(rows), runningCodeReconstructPerDeployment)
	}
	for _, row := range rows {
		if row.Timestamp.Before(reconstructNow.Add(-runningCodeReconstructWindow)) {
			t.Fatalf("row %s at %s is older than the window", row.ID, row.Timestamp)
		}
	}
	if rows[0].Message != "api: v8 → v9 (from ReplicaSet history)" {
		t.Fatalf("newest row = %q, want v8 → v9", rows[0].Message)
	}
}

func TestRunningCodeReconstruct_CapsRowsToAShareOfTheStore(t *testing.T) {
	prev := SetRunningCodeCachedSource(nil)
	t.Cleanup(func() { SetRunningCodeCachedSource(prev) })

	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 60}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(timeline.ResetStore)
	binding := timeline.CaptureStore()

	var objects []runtime.Object
	controller := true
	for d := range 4 {
		uid := types.UID("dep-" + strconv.Itoa(d))
		name := "api-" + strconv.Itoa(d)
		objects = append(objects, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: name, UID: uid}})
		for i := 1; i <= 2; i++ {
			rs := reconstructRS(name+"-"+strconv.Itoa(i), string(uid)+"-rs-"+strconv.Itoa(i), i, reconstructBase.Add(time.Duration(d*2+i)*time.Minute), int32(i-1), apiContainer("x:"+strconv.Itoa(i)))
			rs.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: name, UID: uid, Controller: &controller}}
			objects = append(objects, rs)
		}
	}
	cache := newTestRunningCodeCache(t, objects...)
	var synced atomic.Bool
	tracker := newRunningCodeTrackerWithOptions(cache, synced.Load, binding, "test-ctx", runningCodeTrackerOptions{rollbackCheckInterval: 5 * time.Millisecond, now: func() time.Time { return reconstructNow }})
	t.Cleanup(func() {
		tracker.stop()
		<-tracker.done
	})
	startReconstruction(t, tracker, &synced)

	rows := runningCodeRows(t, binding)
	if want := 60 / runningCodeReconstructCapacityShare; len(rows) != want {
		t.Fatalf("rows = %d, want %d (a share of a 60-row store)", len(rows), want)
	}
	for _, row := range rows {
		if row.Name == "api-0" {
			t.Fatalf("the oldest change should be the one left out, got %+v", row)
		}
	}
}

func TestRunningCodeReconstruct_OneIndexCoversEveryDeployment(t *testing.T) {
	prev := SetRunningCodeCachedSource(nil)
	t.Cleanup(func() { SetRunningCodeCachedSource(prev) })

	controller := true
	other := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "web", UID: "web-uid"}}
	webRS := func(name string, rev int, created time.Time, replicas int32, image string) *appsv1.ReplicaSet {
		rs := reconstructRS(name, "uid-"+name, rev, created, replicas, apiContainer(image))
		rs.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "web", UID: "web-uid", Controller: &controller}}
		return rs
	}
	tracker, binding, synced, _ := newTestRunningCodeHarness(t,
		reconstructDeployment(),
		reconstructRS("api-41", "rs-41", 1, reconstructBase, 0, apiContainer("ghcr.io/acme/api:v41")),
		reconstructRS("api-42", "rs-42", 2, reconstructBase.Add(time.Hour), 2, apiContainer("ghcr.io/acme/api:v42")),
		other,
		webRS("web-1", 1, reconstructBase, 0, "ghcr.io/acme/api:v41"),
		webRS("web-2", 2, reconstructBase.Add(time.Hour), 1, "ghcr.io/acme/api:v42"),
	)
	digestA, digestB := testDigest("a"), testDigest("b")
	live := buildRunningCodeTimelineEvent(RunningCodeJob{
		Root:           RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "api", UID: "dep-uid"},
		Container:      "api",
		OldDigests:     []string{digestA},
		NewDigest:      digestB,
		Images:         map[string]string{digestA: "ghcr.io/acme/api:v41", digestB: "ghcr.io/acme/api:v42"},
		Transition:     RunningCodeTransitionStarted,
		ObservedAt:     reconstructBase.Add(time.Hour + time.Minute),
		ClusterContext: "test-ctx",
	}, RunningCodeResolution{})
	if err := binding.Store().Append(context.Background(), live); err != nil {
		t.Fatalf("Append: %v", err)
	}

	startReconstruction(t, tracker, synced)
	rows := runningCodeRows(t, binding)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want the live api row and a rebuilt web row: %+v", len(rows), rows)
	}
	for _, row := range rows {
		if row.Source == timeline.SourceHistorical && row.Name != "web" {
			t.Fatalf("a live row on api must not credit web's identical change or vice versa: %+v", row)
		}
	}
}

func TestRunningCodeReconstruct_SkipsChangesOlderThanTheWindow(t *testing.T) {
	prev := SetRunningCodeCachedSource(nil)
	t.Cleanup(func() { SetRunningCodeCachedSource(prev) })

	old := reconstructNow.Add(-runningCodeReconstructWindow - time.Hour)
	tracker, binding, synced, _ := newTestRunningCodeHarness(t,
		reconstructDeployment(),
		reconstructRS("api-41", "rs-41", 1, old.Add(-time.Hour), 0, apiContainer("ghcr.io/acme/api:v41")),
		reconstructRS("api-42", "rs-42", 2, old, 2, apiContainer("ghcr.io/acme/api:v42")),
	)
	startReconstruction(t, tracker, synced)
	if rows := runningCodeRows(t, binding); len(rows) != 0 {
		t.Fatalf("a memory store must not take a change from before the window: %+v", rows)
	}
}

func TestRunningCodeReconstruct_WaitsUntilStoreAttached(t *testing.T) {
	prev := SetRunningCodeCachedSource(nil)
	t.Cleanup(func() { SetRunningCodeCachedSource(prev) })

	timeline.ResetStore()
	t.Cleanup(timeline.ResetStore)
	binding := timeline.CaptureStore()
	if binding.Store() != nil {
		t.Fatal("expected nil store before InitStore")
	}

	cache := newTestRunningCodeCache(t,
		reconstructDeployment(),
		reconstructRS("api-1", "rs-1", 1, reconstructBase, 0, apiContainer("ghcr.io/acme/api:v1")),
		reconstructRS("api-2", "rs-2", 2, reconstructBase.Add(time.Hour), 2, apiContainer("ghcr.io/acme/api:v2")),
	)
	var synced atomic.Bool
	synced.Store(true)
	tracker := newRunningCodeTrackerWithOptions(cache, synced.Load, binding, "test-ctx", runningCodeTrackerOptions{
		now:                   func() time.Time { return reconstructNow },
		rollbackCheckInterval: 5 * time.Millisecond,
	})
	t.Cleanup(tracker.stop)

	// Let several ticks pass while the store is still unattached.
	time.Sleep(40 * time.Millisecond)

	// Attach the store now; the startup rebuild must run instead of having burned its pass.
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 1000}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for !tracker.reconstructPassDone.Load() {
		if time.Now().After(deadline) {
			t.Fatal("reconstruction did not run after store was attached")
		}
		time.Sleep(5 * time.Millisecond)
	}
	rows := runningCodeRows(t, binding)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1 reconstructed row after late store attach: %+v", len(rows), rows)
	}
}

type statsCountingStore struct {
	timeline.EventStore
	statsCalls atomic.Int32
}

func (s *statsCountingStore) Stats() timeline.StoreStats {
	s.statsCalls.Add(1)
	return s.EventStore.Stats()
}

func TestRunningCodeReconstruct_NoStatsCallWithoutCandidateTransitions(t *testing.T) {
	prev := SetRunningCodeCachedSource(nil)
	t.Cleanup(func() { SetRunningCodeCachedSource(prev) })

	spy := &statsCountingStore{EventStore: timeline.NewMemoryStore(1000)}
	timeline.SetStoreForTest(spy)
	t.Cleanup(timeline.ResetStore)
	binding := timeline.CaptureStore()

	cache := newTestRunningCodeCache(t,
		reconstructDeployment(),
		reconstructRS("api-1", "rs-1", 1, reconstructBase, 2, apiContainer("ghcr.io/acme/api:v1")),
	)
	var synced atomic.Bool
	tracker := newRunningCodeTrackerWithOptions(cache, synced.Load, binding, "test-ctx", runningCodeTrackerOptions{
		now:                   func() time.Time { return reconstructNow },
		rollbackCheckInterval: 5 * time.Millisecond,
	})
	t.Cleanup(tracker.stop)

	startReconstruction(t, tracker, &synced)
	if got := spy.statsCalls.Load(); got != 0 {
		t.Fatalf("Stats() called %d times for a Deployment with <2 ReplicaSets, want 0", got)
	}
}

type retentionConfigSpyStore struct {
	*timeline.SQLiteStore
	statsCalls atomic.Int32
}

func (s *retentionConfigSpyStore) Stats() timeline.StoreStats {
	s.statsCalls.Add(1)
	return s.SQLiteStore.Stats()
}

func TestRunningCodeReconstruct_UsesRetentionConfigWithoutStats(t *testing.T) {
	prev := SetRunningCodeCachedSource(nil)
	t.Cleanup(func() { SetRunningCodeCachedSource(prev) })

	sq, err := timeline.NewSQLiteStore(filepath.Join(t.TempDir(), "timeline.db"))
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = sq.Close() })

	spy := &retentionConfigSpyStore{SQLiteStore: sq}
	timeline.SetStoreForTest(spy)
	t.Cleanup(timeline.ResetStore)
	binding := timeline.CaptureStore()

	cache := newTestRunningCodeCache(t,
		reconstructDeployment(),
		reconstructRS("api-1", "rs-1", 1, reconstructBase, 0, apiContainer("ghcr.io/acme/api:v1")),
		reconstructRS("api-2", "rs-2", 2, reconstructBase.Add(time.Hour), 2, apiContainer("ghcr.io/acme/api:v2")),
	)
	var synced atomic.Bool
	tracker := newRunningCodeTrackerWithOptions(cache, synced.Load, binding, "test-ctx", runningCodeTrackerOptions{
		now:                   func() time.Time { return reconstructNow },
		rollbackCheckInterval: 5 * time.Millisecond,
	})
	t.Cleanup(tracker.stop)

	startReconstruction(t, tracker, &synced)
	if got := spy.statsCalls.Load(); got != 0 {
		t.Fatalf("Stats() called %d times on SQLiteStore implementing RetentionConfig, want 0", got)
	}
	if rows := runningCodeRows(t, binding); len(rows) != 1 {
		t.Fatalf("rows = %d, want 1 reconstructed row: %+v", len(rows), rows)
	}
}

func TestCloseResourceCache_DoesNotHoldLockDuringStop(t *testing.T) {
	conn := &Connection{}
	stopEntered := make(chan struct{})
	releaseStop := make(chan struct{})

	tCtx, cancel := context.WithCancel(context.Background())
	tracker := &runningCodeTracker{
		ctx:    tCtx,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	go func() {
		<-tCtx.Done()
		close(stopEntered)
		<-releaseStop
		close(tracker.done)
	}()

	cache := &ResourceCache{runningCode: tracker}
	state := conn.cacheState()
	state.promoted.Store(cache)

	closed := make(chan struct{})
	go func() {
		conn.closeResourceCache()
		close(closed)
	}()

	select {
	case <-stopEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("closeResourceCache did not reach tracker stop")
	}

	acquired := make(chan struct{})
	go func() {
		state.mu.RLock()
		state.mu.RUnlock()
		close(acquired)
	}()

	select {
	case <-acquired:
	case <-time.After(500 * time.Millisecond):
		close(releaseStop)
		<-closed
		t.Fatal("closeResourceCache held state.mu while waiting for cache.Stop()")
	}

	close(releaseStop)
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("closeResourceCache did not finish after stop released")
	}
}
