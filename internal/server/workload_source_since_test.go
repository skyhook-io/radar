package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/images"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/imagesource"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

const (
	sinceTestOldRevision = "cccccccccccccccccccccccccccccccccccccccc"
	sinceTestRevision    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

func codeChangeRow(id, uid, container string, at time.Time, newSide k8s.RunningCodeNewSide, oldSides ...k8s.RunningCodeSide) timeline.TimelineEvent {
	return timeline.TimelineEvent{
		ID:             id,
		Timestamp:      at,
		Source:         timeline.SourceInformer,
		ClusterContext: k8s.ActiveClusterContext(),
		Kind:           "Deployment",
		APIVersion:     "apps/v1",
		Namespace:      "prod",
		Name:           "api",
		UID:            uid,
		EventType:      timeline.EventTypeUpdate,
		Reason:         timeline.ReasonRunningCodeChanged,
		Diff: &timeline.DiffInfo{Fields: []timeline.FieldChange{{
			Path:     "running." + container,
			OldValue: oldSides,
			NewValue: newSide,
		}}},
	}
}

func getWorkloadSource(t *testing.T) WorkloadSourceResponse {
	t.Helper()
	s := &Server{listenAddress: "127.0.0.1"}
	rec := httptest.NewRecorder()
	newUnauthWorkloadSourceRouter(s).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/api/source", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got WorkloadSourceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	t.Logf("response: %s", rec.Body.String())
	return got
}

func TestWorkloadSource_RunningSinceFromRecordedChange(t *testing.T) {
	host := newWorkloadSourceTestRegistry(t, nil)
	digestRef := pushTestOCIImage(t, host, "acme/api", "v1.2.3", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/api.git",
		"org.opencontainers.image.revision": sinceTestRevision,
	})
	dep, rs, pod := makeTestDeploymentAndPod("prod", "api", host+"/acme/api:v1.2.3", digestRef, "")
	initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, rs, pod), nil)

	store := useMemoryTimeline(t)
	changedAt := time.Date(2026, 11, 30, 9, 2, 0, 0, time.UTC)
	oldSide := k8s.RunningCodeSide{
		Digest:     host + "/acme/api@sha256:" + strings.Repeat("0", 64),
		Image:      host + "/acme/api:v1.2.2",
		Revision:   &imagesource.Fact{Value: sinceTestOldRevision, Origin: imagesource.OriginOCILabel},
		Repository: &imagesource.Fact{Value: "https://github.com/acme/api", Suspect: "mismatch"},
	}
	for _, row := range []timeline.TimelineEvent{
		// An earlier time this digest ran: the newest change decides.
		codeChangeRow("older", string(dep.UID), "app", changedAt.Add(-48*time.Hour), k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Digest: digestRef}}),
		codeChangeRow("current", string(dep.UID), "app", changedAt, k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Digest: digestRef}}, oldSide),
		// A previous Deployment of the same name is a different workload.
		codeChangeRow("other-incarnation", "old-uid", "app", changedAt.Add(time.Hour), k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Digest: digestRef}}),
	} {
		if err := store.Append(context.Background(), row); err != nil {
			t.Fatalf("append: %v", err)
		}
	}

	got := getWorkloadSource(t)
	if len(got.Images) != 1 {
		t.Fatalf("images = %+v", got.Images)
	}
	img := got.Images[0]
	if img.RunningSince != "2026-11-30T09:02:00Z" || img.RunningSinceFrom != images.RunningSinceRecorded {
		t.Fatalf("runningSince = %q from %q, want the newest recorded change", img.RunningSince, img.RunningSinceFrom)
	}
	want := images.PreviousImage{Revision: sinceTestOldRevision, Image: oldSide.Image, Digest: oldSide.Digest}
	if img.Previous == nil || *img.Previous != want {
		t.Fatalf("previous = %+v, want %+v (no suspect repository)", img.Previous, want)
	}
	// No API server here to read managedFields from.
	if got.ImageSetBy != nil {
		t.Fatalf("imageSetBy = %+v, want omitted when the read fails", got.ImageSetBy)
	}
}

func TestWorkloadSource_RunningSinceAfterRestartAndTaggedRollback(t *testing.T) {
	host := newWorkloadSourceTestRegistry(t, nil)
	digestRef := pushTestOCIImage(t, host, "acme/api", "v1.2.3", nil)
	dep, rs, pod := makeTestDeploymentAndPod("prod", "api", host+"/acme/api:v1.2.3", digestRef, "")
	// The running ReplicaSet was reused by the rollback, so it can't date the digest either.
	rs.Annotations = map[string]string{"deployment.kubernetes.io/revision": "6", "deployment.kubernetes.io/revision-history": "4"}
	initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, rs, pod), nil)

	store := useMemoryTimeline(t)
	liveAt := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	for _, row := range []timeline.TimelineEvent{
		// Seen live: this digest started.
		codeChangeRow("live", string(dep.UID), "app", liveAt, k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Digest: digestRef}}),
		// Rebuilt after a restart, by tag: moved away, then rolled back to it.
		codeChangeRow("rebuilt-away", string(dep.UID), "app", liveAt.Add(24*time.Hour),
			k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Image: host + "/acme/api:v1.2.4"}, Reconstructed: true},
			k8s.RunningCodeSide{Image: host + "/acme/api:v1.2.3"}),
		codeChangeRow("rebuilt-back", string(dep.UID), "app", liveAt.Add(30*time.Hour),
			k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Image: host + "/acme/api:v1.2.3"}, Reconstructed: true, ApproximateTime: true},
			k8s.RunningCodeSide{Image: host + "/acme/api:v1.2.4"}),
	} {
		if err := store.Append(context.Background(), row); err != nil {
			t.Fatalf("append: %v", err)
		}
	}

	img := getWorkloadSource(t).Images[0]
	if img.RunningSince != "" || img.RunningSinceFrom != "" || img.Previous != nil {
		t.Fatalf("row = %+v: the newest change names no digest, so the older live row must not date it", img)
	}
}

// serveWorkloadGET is an API server that answers GETs of one Deployment and
// records the identity each GET impersonated. denied users get 403.
func serveWorkloadGET(t *testing.T, dep *appsv1.Deployment, denied ...string) (*rest.Config, func() []string) {
	t.Helper()
	obj := dep.DeepCopy()
	obj.APIVersion, obj.Kind = "apps/v1", "Deployment"
	body, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apis/apps/v1/namespaces/"+dep.Namespace+"/deployments/"+dep.Name {
			http.NotFound(w, r)
			return
		}
		user := r.Header.Get("Impersonate-User")
		mu.Lock()
		seen = append(seen, user)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if slices.Contains(denied, user) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`))
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	cfg := &rest.Config{Host: srv.URL}
	prevCfg := k8s.SetTestConfig(cfg)
	prevClient := k8s.SetTestClient(kubernetes.NewForConfigOrDie(cfg))
	t.Cleanup(func() {
		k8s.SetTestClient(prevClient)
		k8s.SetTestConfig(prevCfg)
	})
	return cfg, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

func TestWorkloadSource_ImageSetBy(t *testing.T) {
	host := newWorkloadSourceTestRegistry(t, nil)
	digestRef := pushTestOCIImage(t, host, "acme/api", "v1.2.3", nil)
	setAt := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)

	newFixture := func(t *testing.T, ns, rv string) *appsv1.Deployment {
		dep, rs, pod := makeTestDeploymentAndPod(ns, "api", host+"/acme/api:v1.2.3", digestRef, "")
		dep.ResourceVersion = rv
		dep.ManagedFields = []metav1.ManagedFieldsEntry{
			managedEntry("kubectl-client-side-apply", metav1.ManagedFieldsOperationUpdate, setAt.Add(-time.Hour), `{"f:spec":{"f:replicas":{}}}`, ""),
			managedEntry("argocd-controller", metav1.ManagedFieldsOperationUpdate, setAt, imageFields("app"), ""),
		}
		initWorkloadSourceCaches(t, append(testNamespaces(ns), dep, rs, pod), nil)
		useMemoryTimeline(t)
		return dep
	}

	t.Run("reads captured manager without any live GET", func(t *testing.T) {
		dep := newFixture(t, "prod", "5")
		_, seen := serveWorkloadGET(t, dep)
		got := getWorkloadSource(t)
		setter, ok := got.ImageSetBy["app"]
		if !ok || setter.Manager != "argocd-controller" {
			t.Fatalf("imageSetBy = %+v", got.ImageSetBy)
		}
		raw, err := json.Marshal(got.ImageSetBy)
		if err != nil || string(raw) != `{"app":{"manager":"argocd-controller"}}` {
			t.Fatalf("imageSetBy JSON = %s (err=%v), want manager-only", raw, err)
		}
		if users := seen(); len(users) != 0 {
			t.Fatalf("live GETs = %q, want 0 (must read from informer transform capture)", users)
		}
	})

	t.Run("authorized signed-in user reads captured manager without live GET; unauthorized is denied", func(t *testing.T) {
		dep := newFixture(t, "team", "7")
		_, seen := serveWorkloadGET(t, dep)
		env := newAuthTestServer(t)
		alicePerms := &auth.UserPermissions{AllowedNamespaces: []string{"team"}}
		alicePerms.SetCanI("get", "apps", "deployments", "team", true)
		alicePerms.SetCanI("list", "", "pods", "team", true)
		alicePerms.SetCanI("get", "", "pods", "team", true)
		alicePerms.SetCanI("get", "apps", "replicasets", "team", true)
		alicePerms.SetCanI("list", "", "nodes", "", false)
		env.srv.seedUserPerms("alice", nil, alicePerms)

		malloryPerms := &auth.UserPermissions{AllowedNamespaces: []string{"team"}}
		malloryPerms.SetCanI("get", "apps", "deployments", "team", false)
		malloryPerms.SetCanI("list", "", "pods", "team", true)
		malloryPerms.SetCanI("get", "", "pods", "team", true)
		env.srv.seedUserPerms("mallory", nil, malloryPerms)

		resp := env.authGet(t, "/api/workloads/deployments/team/api/source", "alice", "")
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("alice: status = %d, body = %s", resp.StatusCode, body)
		}
		var got WorkloadSourceResponse
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		if got.ImageSetBy["app"].Manager != "argocd-controller" {
			t.Fatalf("alice: imageSetBy = %+v, want argocd-controller", got.ImageSetBy)
		}

		deniedResp := env.authGet(t, "/api/workloads/deployments/team/api/source", "mallory", "")
		_ = readBody(t, deniedResp)
		if deniedResp.StatusCode != http.StatusForbidden {
			t.Fatalf("mallory: status = %d, want 403", deniedResp.StatusCode)
		}
		if users := seen(); len(users) != 0 {
			t.Fatalf("live GETs = %q, want 0", users)
		}
	})
}

func TestWorkloadSource_RunningSinceFromReplicaSet(t *testing.T) {
	host := newWorkloadSourceTestRegistry(t, nil)
	digestRef := pushTestOCIImage(t, host, "acme/api", "v1.2.3", nil)
	created := metav1.NewTime(time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC))

	t.Run("a digest-pinned ReplicaSet created for its revision dates the digest", func(t *testing.T) {
		dep, rs, pod := makeTestDeploymentAndPod("prod", "api", digestRef, digestRef, "")
		rs.CreationTimestamp = created
		rs.Annotations = map[string]string{"deployment.kubernetes.io/revision": "4"}
		prevRS := rs.DeepCopy()
		prevRS.Name = rs.Name + "-prev"
		prevRS.UID = "rs-prev-uid"
		prevRS.CreationTimestamp = metav1.NewTime(created.Add(-time.Hour))
		prevRS.Annotations = map[string]string{"deployment.kubernetes.io/revision": "3"}
		prevRS.Spec.Template.Spec.Containers[0].Image = host + "/acme/api@sha256:" + strings.Repeat("9", 64)
		initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, prevRS, rs, pod), nil)
		useMemoryTimeline(t)

		img := getWorkloadSource(t).Images[0]
		if img.RunningSince != "2026-11-29T08:00:00Z" || img.RunningSinceFrom != images.RunningSinceReplicaSet || img.Previous != nil {
			t.Fatalf("row = %+v, want runningSince from the ReplicaSet and no previous", img)
		}
	})

	t.Run("a mutable-tag ReplicaSet omits runningSince rather than date a re-pull", func(t *testing.T) {
		dep, rs, pod := makeTestDeploymentAndPod("prod", "api", host+"/acme/api:v1.2.3", digestRef, "")
		rs.CreationTimestamp = created
		rs.Annotations = map[string]string{"deployment.kubernetes.io/revision": "1"}
		initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, rs, pod), nil)
		useMemoryTimeline(t)

		img := getWorkloadSource(t).Images[0]
		if img.RunningSince != "" || img.RunningSinceFrom != "" {
			t.Fatalf("row = %+v, want no runningSince for mutable tag", img)
		}
	})

	t.Run("a ReplicaSet a rollback reused answers nothing", func(t *testing.T) {
		dep, rs, pod := makeTestDeploymentAndPod("prod", "api", host+"/acme/api:v1.2.3", digestRef, "")
		rs.CreationTimestamp = created
		rs.Annotations = map[string]string{
			"deployment.kubernetes.io/revision":         "6",
			"deployment.kubernetes.io/revision-history": "2,4",
		}
		initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, rs, pod), nil)
		useMemoryTimeline(t)

		img := getWorkloadSource(t).Images[0]
		if img.RunningSince != "" || img.RunningSinceFrom != "" {
			t.Fatalf("row = %+v, want no runningSince", img)
		}
	})

	t.Run("a rebuilt change with an approximate time answers nothing", func(t *testing.T) {
		dep, rs, pod := makeTestDeploymentAndPod("prod", "api", host+"/acme/api:v1.2.3", digestRef, "")
		rs.CreationTimestamp = created
		rs.Annotations = map[string]string{"deployment.kubernetes.io/revision-history": "1"}
		initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, rs, pod), nil)
		store := useMemoryTimeline(t)
		row := codeChangeRow("rebuilt", string(dep.UID), "app", created.Add(time.Hour),
			k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Digest: digestRef}, Reconstructed: true, ApproximateTime: true},
			k8s.RunningCodeSide{Image: host + "/acme/api:v1.2.2"})
		row.Source = timeline.SourceHistorical
		if err := store.Append(context.Background(), row); err != nil {
			t.Fatal(err)
		}
		img := getWorkloadSource(t).Images[0]
		if img.RunningSince != "" || img.Previous != nil {
			t.Fatalf("row = %+v, want neither runningSince nor previous", img)
		}
	})

	t.Run("a recorded change for another digest leaves the ReplicaSet rule", func(t *testing.T) {
		dep, rs, pod := makeTestDeploymentAndPod("prod", "api", digestRef, digestRef, "")
		rs.CreationTimestamp = created
		initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, rs, pod), nil)
		store := useMemoryTimeline(t)
		other := host + "/acme/api@sha256:" + strings.Repeat("1", 64)
		if err := store.Append(context.Background(), codeChangeRow("other", string(dep.UID), "app", created.Add(time.Hour), k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Digest: other}})); err != nil {
			t.Fatal(err)
		}
		img := getWorkloadSource(t).Images[0]
		if img.RunningSinceFrom != images.RunningSinceReplicaSet {
			t.Fatalf("row = %+v, want the ReplicaSet rule", img)
		}
	})
}

func TestWorkloadSource_RebuiltRunningSinceRequiresGetReplicaSets(t *testing.T) {
	host := newWorkloadSourceTestRegistry(t, nil)
	digestRef := pushTestOCIImage(t, host, "acme/api", "v1.2.3", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/api.git",
		"org.opencontainers.image.revision": sinceTestRevision,
	})
	prevDigest := host + "/acme/api@sha256:" + strings.Repeat("0", 64)
	rebuiltAt := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

	seedUsers := func(t *testing.T) *authTestEnv {
		t.Helper()
		env := newAuthTestServer(t)
		for user, canRS := range map[string]bool{"no-rs": false, "with-rs": true} {
			perms := &auth.UserPermissions{AllowedNamespaces: []string{"prod"}}
			perms.SetCanI("get", "apps", "deployments", "prod", true)
			perms.SetCanI("list", "", "pods", "prod", true)
			perms.SetCanI("get", "", "pods", "prod", true)
			perms.SetCanI("get", "apps", "replicasets", "prod", canRS)
			perms.SetCanI("list", "", "nodes", "", false)
			env.srv.seedUserPerms(user, nil, perms)
		}
		return env
	}

	readSource := func(t *testing.T, env *authTestEnv, user string) WorkloadSourceResponse {
		t.Helper()
		resp := env.authGet(t, "/api/workloads/deployments/prod/api/source", user, "")
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status = %d, body = %s", user, resp.StatusCode, body)
		}
		var got WorkloadSourceResponse
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatalf("%s: decode: %v", user, err)
		}
		return got
	}

	t.Run("rebuilt row does not populate runningSince or previous without get replicasets", func(t *testing.T) {
		dep, rs, pod := makeTestDeploymentAndPod("prod", "api", host+"/acme/api:v1.2.3", digestRef, "")
		rs.CreationTimestamp = metav1.NewTime(rebuiltAt.Add(-time.Hour))
		initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, rs, pod), nil)
		store := useMemoryTimeline(t)
		row := codeChangeRow("rebuilt-current", string(dep.UID), "app", rebuiltAt,
			k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Digest: digestRef, Image: host + "/acme/api:v1.2.3"}, Reconstructed: true},
			k8s.RunningCodeSide{
				Digest:   prevDigest,
				Image:    host + "/acme/api:v1.2.2",
				Revision: &imagesource.Fact{Value: sinceTestOldRevision, Origin: imagesource.OriginOCILabel},
			})
		row.Source = timeline.SourceHistorical
		if err := store.Append(context.Background(), row); err != nil {
			t.Fatalf("append: %v", err)
		}

		env := seedUsers(t)
		denied := readSource(t, env, "no-rs").Images[0]
		if denied.RunningSince != "" || denied.RunningSinceFrom != "" || denied.Previous != nil {
			t.Fatalf("no-rs leaked rebuilt runningSince/previous: %+v", denied)
		}

		allowed := readSource(t, env, "with-rs").Images[0]
		if allowed.RunningSince != "" || allowed.RunningSinceFrom != "" || allowed.Previous != nil {
			t.Fatalf("with-rs must not populate runningSince/previous from rebuilt row: %+v", allowed)
		}
	})

	t.Run("unreadable newer rebuilt row is filtered before choosing newest row per container", func(t *testing.T) {
		dep, rs, pod := makeTestDeploymentAndPod("prod", "api", host+"/acme/api:v1.2.3", digestRef, "")
		rs.CreationTimestamp = metav1.NewTime(rebuiltAt.Add(-2 * time.Hour))
		rs.Annotations = map[string]string{"deployment.kubernetes.io/revision-history": "1"}
		initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, rs, pod), nil)
		store := useMemoryTimeline(t)

		liveAt := rebuiltAt.Add(-time.Hour)
		live := codeChangeRow("live-row", string(dep.UID), "app", liveAt,
			k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Digest: digestRef, Image: host + "/acme/api:v1.2.3"}},
			k8s.RunningCodeSide{Digest: prevDigest, Image: host + "/acme/api:v1.2.2"})
		rebuilt := codeChangeRow("rebuilt-newer", string(dep.UID), "app", rebuiltAt,
			k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Image: host + "/acme/api:v1.2.4"}, Reconstructed: true},
			k8s.RunningCodeSide{Image: host + "/acme/api:v1.2.3"})
		rebuilt.Source = timeline.SourceHistorical
		for _, row := range []timeline.TimelineEvent{live, rebuilt} {
			if err := store.Append(context.Background(), row); err != nil {
				t.Fatalf("append %s: %v", row.ID, err)
			}
		}

		env := seedUsers(t)
		// Caller without ReplicaSet access only sees the live row, so the
		// unreadable newer rebuilt row does not shadow it.
		denied := readSource(t, env, "no-rs").Images[0]
		if denied.RunningSince != liveAt.Format(time.RFC3339) || denied.RunningSinceFrom != images.RunningSinceRecorded {
			t.Fatalf("no-rs runningSince = %q from %q, want live row %q", denied.RunningSince, denied.RunningSinceFrom, liveAt.Format(time.RFC3339))
		}
		if denied.Previous == nil || denied.Previous.Digest != prevDigest {
			t.Fatalf("no-rs previous = %+v, want live row's previous %q", denied.Previous, prevDigest)
		}

		// Caller with ReplicaSet access sees the newer rebuilt row, whose digest
		// is absent/different, so the older live row does not date it.
		allowed := readSource(t, env, "with-rs").Images[0]
		if allowed.RunningSince != "" || allowed.RunningSinceFrom != "" || allowed.Previous != nil {
			t.Fatalf("with-rs = %+v, want empty since newer rebuilt row supersedes older live row", allowed)
		}
	})
}

func TestReadCachedImageSetBy(t *testing.T) {
	setAt := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	ref := resourceid.NewRef("apps", "Deployment", "prod", "api")
	newDep := func(rv, manager string) *appsv1.Deployment {
		dep, _, _ := makeTestDeploymentAndPod("prod", "api", "ghcr.io/acme/api:v1", "", "")
		dep.ResourceVersion = rv
		dep.ManagedFields = []metav1.ManagedFieldsEntry{managedEntry(manager, metav1.ManagedFieldsOperationApply, setAt, imageFields("app"), "")}
		return dep
	}

	t.Run("reads captured manager from cache while managedFields are stripped", func(t *testing.T) {
		cached := newDep("11", "argocd-controller")
		useTestResourceCache(t, fake.NewClientset(cached))
		got := readCachedImageSetBy(k8s.GetResourceCache(), ref, cached.UID)
		if got["app"].Manager != "argocd-controller" {
			t.Fatalf("imageSetBy = %+v, want argocd-controller", got)
		}
	})

	t.Run("a replaced workload answers nothing", func(t *testing.T) {
		cached := newDep("13", "argocd-controller")
		useTestResourceCache(t, fake.NewClientset(cached))
		if got := readCachedImageSetBy(k8s.GetResourceCache(), ref, "another-uid"); got != nil {
			t.Fatalf("imageSetBy = %+v, want nil", got)
		}
	})

	t.Run("nil cache or unsupported kind answers nothing", func(t *testing.T) {
		if got := readCachedImageSetBy(nil, ref, "uid"); got != nil {
			t.Fatalf("imageSetBy = %+v, want nil", got)
		}
		cached := newDep("14", "argocd-controller")
		useTestResourceCache(t, fake.NewClientset(cached))
		jobRef := resourceid.NewRef("batch", "Job", "prod", "api")
		if got := readCachedImageSetBy(k8s.GetResourceCache(), jobRef, cached.UID); got != nil {
			t.Fatalf("job imageSetBy = %+v, want nil", got)
		}
	})
}

func TestAnnotateRunningSince_AmbiguousAndSameCommitPrevious(t *testing.T) {
	curDigest := "ghcr.io/acme/api@sha256:" + strings.Repeat("b", 64)
	oldDigest1 := "ghcr.io/acme/api@sha256:" + strings.Repeat("a", 64)
	oldDigest2 := "ghcr.io/acme/api@sha256:" + strings.Repeat("c", 64)
	changedAt := time.Date(2026, 11, 30, 9, 2, 0, 0, time.UTC)
	dep, rs, pod := makeTestDeploymentAndPod("prod", "api", "ghcr.io/acme/api:v2", curDigest, "")
	initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, rs, pod), nil)
	ref := resourceid.NewRef("apps", "Deployment", "prod", "api")

	t.Run("multiple old digests omit previous", func(t *testing.T) {
		store := useMemoryTimeline(t)
		row := codeChangeRow("multi-old", string(dep.UID), "app", changedAt,
			k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Digest: curDigest}},
			k8s.RunningCodeSide{Digest: oldDigest1, Image: "ghcr.io/acme/api:v1"},
			k8s.RunningCodeSide{Digest: oldDigest2, Image: "ghcr.io/acme/api:v1b"},
		)
		if err := store.Append(context.Background(), row); err != nil {
			t.Fatal(err)
		}
		rows := []images.ImageSource{{Container: "app", Digest: curDigest, Image: "ghcr.io/acme/api:v2"}}
		annotateRunningSince(context.Background(), WorkloadSourceOptions{Conn: k8s.Current(), Cache: k8s.GetResourceCache()}, rows, nil, ref, dep.UID)
		if rows[0].RunningSince == "" {
			t.Fatalf("expected runningSince to be set")
		}
		if rows[0].Previous != nil {
			t.Fatalf("previous = %+v, want nil when old side had multiple digests", rows[0].Previous)
		}
	})

	t.Run("truncated old digests (omittedOld > 0) omit previous", func(t *testing.T) {
		store := useMemoryTimeline(t)
		row := codeChangeRow("omitted-old", string(dep.UID), "app", changedAt,
			k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Digest: curDigest}, OmittedOld: 1},
			k8s.RunningCodeSide{Digest: oldDigest1, Image: "ghcr.io/acme/api:v1"},
		)
		if err := store.Append(context.Background(), row); err != nil {
			t.Fatal(err)
		}
		rows := []images.ImageSource{{Container: "app", Digest: curDigest, Image: "ghcr.io/acme/api:v2"}}
		annotateRunningSince(context.Background(), WorkloadSourceOptions{Conn: k8s.Current(), Cache: k8s.GetResourceCache()}, rows, nil, ref, dep.UID)
		if rows[0].Previous != nil {
			t.Fatalf("previous = %+v, want nil when omittedOld > 0", rows[0].Previous)
		}
	})

	t.Run("same-commit rebuild omits duplicate revision and identical tag", func(t *testing.T) {
		store := useMemoryTimeline(t)
		row := codeChangeRow("same-commit", string(dep.UID), "app", changedAt,
			k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Digest: curDigest, Image: "ghcr.io/acme/api:latest"}},
			k8s.RunningCodeSide{
				Digest:     oldDigest1,
				Image:      "ghcr.io/acme/api:latest",
				Revision:   &imagesource.Fact{Value: sinceTestRevision, Origin: imagesource.OriginProvenance},
				Repository: &imagesource.Fact{Value: "https://github.com/acme/api", Origin: imagesource.OriginProvenance},
			},
		)
		if err := store.Append(context.Background(), row); err != nil {
			t.Fatal(err)
		}
		rows := []images.ImageSource{{
			Container: "app",
			Digest:    curDigest,
			Image:     "ghcr.io/acme/api:latest",
			Source: imagesource.Evidence{
				Revision:   &imagesource.Fact{Value: sinceTestRevision, Origin: imagesource.OriginProvenance},
				Repository: &imagesource.Fact{Value: "https://github.com/acme/api", Origin: imagesource.OriginProvenance},
			},
		}}
		annotateRunningSince(context.Background(), WorkloadSourceOptions{Conn: k8s.Current(), Cache: k8s.GetResourceCache()}, rows, nil, ref, dep.UID)
		if rows[0].Previous == nil {
			t.Fatal("expected previous with differing digest on same-commit rebuild")
		}
		if rows[0].Previous.Revision != "" || rows[0].Previous.Repository != "" {
			t.Fatalf("same-commit rebuild must not repeat revision/repository: %+v", rows[0].Previous)
		}
		if rows[0].Previous.Image != "" {
			t.Fatalf("same-commit rebuild with identical tag must omit image so UI shows digest: %+v", rows[0].Previous)
		}
		if rows[0].Previous.Digest != oldDigest1 {
			t.Fatalf("previous digest = %q, want %q", rows[0].Previous.Digest, oldDigest1)
		}
	})
}

func TestWorkloadSource_RunningSinceAcrossRestartPersistedStore(t *testing.T) {
	host := newWorkloadSourceTestRegistry(t, nil)
	digestRef := pushTestOCIImage(t, host, "acme/api", "v1", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/api",
		"org.opencontainers.image.revision": sinceTestRevision,
	})
	oldDigest := host + "/acme/api@sha256:" + strings.Repeat("0", 64)

	sq, err := timeline.NewSQLiteStore(filepath.Join(t.TempDir(), "timeline.db"))
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = sq.Close() })
	timeline.SetStoreForTest(sq)
	t.Cleanup(timeline.ResetStore)

	// Persisted row from an earlier Radar run, before this process started tracking.
	persistedAt := time.Now().UTC().Truncate(time.Second).Add(-1 * time.Hour)
	dep, rs, pod := makeTestDeploymentAndPod("prod", "api", host+"/acme/api:v1", digestRef, "")
	if err := sq.Append(context.Background(), codeChangeRow(
		"persisted-v1", string(dep.UID), "app", persistedAt,
		k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Digest: digestRef, Image: host + "/acme/api:v1"}},
		k8s.RunningCodeSide{Digest: oldDigest, Image: host + "/acme/api:v0", Revision: &imagesource.Fact{Value: sinceTestOldRevision, Origin: imagesource.OriginOCILabel}},
	)); err != nil {
		t.Fatalf("append persisted row: %v", err)
	}

	trackerStarted := persistedAt.Add(40 * time.Minute)

	t.Run("omits runningSince and previous when running pod was created after persisted row (change+revert while down)", func(t *testing.T) {
		replacedPod := pod.DeepCopy()
		replacedPod.CreationTimestamp = metav1.NewTime(persistedAt.Add(30 * time.Minute))
		initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, rs, replacedPod), nil)
		k8s.GetResourceCache().SetRunningCodeStartedAtForTest(trackerStarted)

		got := getWorkloadSource(t)
		if len(got.Images) != 1 {
			t.Fatalf("images = %+v", got.Images)
		}
		if got.Images[0].RunningSince != "" || got.Images[0].RunningSinceFrom != "" || got.Images[0].Previous != nil {
			t.Fatalf("expected runningSince/previous omitted after restart with newer pod, got %+v", got.Images[0])
		}
	})

	t.Run("answers runningSince and previous when a running pod with that digest predates the persisted row", func(t *testing.T) {
		originalPod := pod.DeepCopy()
		originalPod.CreationTimestamp = metav1.NewTime(persistedAt.Add(-5 * time.Second))
		initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, rs, originalPod), nil)
		k8s.GetResourceCache().SetRunningCodeStartedAtForTest(trackerStarted)

		got := getWorkloadSource(t)
		if len(got.Images) != 1 {
			t.Fatalf("images = %+v", got.Images)
		}
		if got.Images[0].RunningSince != persistedAt.Format(time.RFC3339) || got.Images[0].RunningSinceFrom != images.RunningSinceRecorded {
			t.Fatalf("runningSince = (%q, %q), want (%q, recorded)", got.Images[0].RunningSince, got.Images[0].RunningSinceFrom, persistedAt.Format(time.RFC3339))
		}
		if got.Images[0].Previous == nil || got.Images[0].Previous.Digest != oldDigest {
			t.Fatalf("previous = %+v, want %q", got.Images[0].Previous, oldDigest)
		}
	})

	t.Run("answers runningSince for a row recorded after this tracker started even when pods were recreated later", func(t *testing.T) {
		liveAt := trackerStarted.Add(5 * time.Minute)
		if err := sq.Append(context.Background(), codeChangeRow(
			"live-after-start", string(dep.UID), "app", liveAt,
			k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Digest: digestRef, Image: host + "/acme/api:v1"}},
			k8s.RunningCodeSide{Digest: oldDigest, Image: host + "/acme/api:v0"},
		)); err != nil {
			t.Fatalf("append live row: %v", err)
		}
		restartedPod := pod.DeepCopy()
		restartedPod.CreationTimestamp = metav1.NewTime(liveAt.Add(10 * time.Minute))
		initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, rs, restartedPod), nil)
		k8s.GetResourceCache().SetRunningCodeStartedAtForTest(trackerStarted)

		got := getWorkloadSource(t)
		if len(got.Images) != 1 {
			t.Fatalf("images = %+v", got.Images)
		}
		if got.Images[0].RunningSince != liveAt.Format(time.RFC3339) || got.Images[0].RunningSinceFrom != images.RunningSinceRecorded {
			t.Fatalf("runningSince = (%q, %q), want (%q, recorded)", got.Images[0].RunningSince, got.Images[0].RunningSinceFrom, liveAt.Format(time.RFC3339))
		}
	})
}
