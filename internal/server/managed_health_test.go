package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

func newManagedHealthAuthServer(t *testing.T) *Server {
	t.Helper()
	srv := New(Config{AuthConfig: auth.Config{Mode: "proxy", Secret: "test-secret", UserHeader: "X-Forwarded-User", GroupsHeader: "X-Forwarded-Groups"}})
	t.Cleanup(srv.Stop)
	return srv
}

func getManagedHealth(handler http.Handler, user, secFetchSite string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/managed-health", nil)
	if user != "" {
		req.Header.Set("X-Forwarded-User", user)
	}
	req.Header.Set("Sec-Fetch-Site", secFetchSite)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

func TestManagedHealth(t *testing.T) {
	const ns = "health-canary"
	web := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: ns, UID: "web", Annotations: map[string]string{
			"meta.helm.sh/release-namespace": ns, "meta.helm.sh/release-name": "web",
		}},
		Spec:   appsv1.DeploymentSpec{Replicas: new(int32(1))},
		Status: appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{Name: "web-current", Namespace: ns, UID: "rs",
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(web, appsv1.SchemeGroupVersion.WithKind("Deployment"))}},
		Spec: appsv1.ReplicaSetSpec{Replicas: new(int32(1))},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "hidden-pod", Namespace: ns, UID: "pod",
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(rs, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))}},
		Status: corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{
			Name: "web", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
		}}},
	}
	other := web.DeepCopy()
	other.Name, other.UID = "other", "other"
	other.Annotations = map[string]string{
		"projectsveltos.io/owner-kind": "ClusterProfile", "projectsveltos.io/owner-name": "canary",
		"projectsveltos.io/cluster": "sveltos/fleet/east", "projectsveltos.io/deploymenttype": "Remote",
	}
	unmanaged := web.DeepCopy()
	unmanaged.Name, unmanaged.UID, unmanaged.Annotations = "unmanaged", "unmanaged", nil
	hidden := web.DeepCopy()
	hidden.Name, hidden.Namespace, hidden.UID = "hidden-workload", "hidden-ns", "hidden-workload"
	hidden.Annotations = map[string]string{
		"projectsveltos.io/owner-kind": "ClusterProfile", "projectsveltos.io/owner-name": "hidden-profile",
	}
	useTestResourceCache(t, fake.NewClientset(append(testNamespaces(ns, hidden.Namespace), web, rs, pod, other, unmanaged, hidden)...))
	seedSyncedCNPGWorkspace(t, nil)
	t.Cleanup(k8s.SetTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected}))

	srv := newManagedHealthAuthServer(t)
	handler := srv.Handler()
	for _, tt := range []struct {
		name, denied string
		rollups      int
		webLevel     health.Level
		wantGap      string
	}{
		{"denied kind", "deployments", 0, "", "Deployment"},
		{"denied namespace", "", 2, health.LevelDegraded, ""},
		{"unreadable replica sets", "replicasets", 2, health.LevelHealthy, "ReplicaSet"},
		{"unreadable pods", "pods", 2, health.LevelHealthy, "Pod"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := &auth.UserPermissions{AllowedNamespaces: []string{ns}}
			for _, kind := range append(slices.Clone(managedHealthKinds),
				managedHealthKind{"ReplicaSet", "apps", "replicasets"}, managedHealthKind{"Pod", "", "pods"}) {
				allow(p, kind.group, kind.resource, "", false)
				allow(p, kind.group, kind.resource, ns, kind.resource != tt.denied)
				allow(p, kind.group, kind.resource, hidden.Namespace, false)
			}
			srv.seedUserPerms(tt.name, nil, p)
			w := getManagedHealth(handler, tt.name, "same-origin")
			var got health.ManagedHealthResponse
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
				t.Fatalf("GET managed-health = %d %s", w.Code, w.Body)
			}
			if got.ObservedAt.IsZero() || strings.Count(w.Body.String(), `"observedAt"`) != 1 {
				t.Fatalf("expected a single response timestamp: %s", w.Body)
			}
			if len(got.Rollups) != tt.rollups || strings.Contains(w.Body.String(), "hidden-") {
				t.Fatalf("unexpected rollups or disclosed hidden identity: %s", w.Body)
			}
			if tt.wantGap != "" && (got.Coverage.Status != resourceapi.CoveragePartial ||
				!slices.ContainsFunc(got.Coverage.Gaps, func(g resourceapi.Gap) bool {
					return g.Code == readreason.UserForbidden && g.Kinds != nil && slices.ContainsFunc(g.Kinds.Names, func(k resourceapi.KindRef) bool {
						return k.Kind == tt.wantGap
					})
				})) {
				t.Fatalf("missing %s gap: %+v", tt.wantGap, got.Coverage)
			}
			if tt.rollups == 0 {
				return
			}
			graded, healthy := got.Rollups[0], got.Rollups[1]
			wantOwner := sveltos.Owner{
				Profile:        resourceid.NewRef("config.projectsveltos.io", "ClusterProfile", "", "canary"),
				Cluster:        resourceid.NewRef("lib.projectsveltos.io", "SveltosCluster", "fleet", "east"),
				DeploymentType: "Remote",
			}
			if tt.webLevel == health.LevelDegraded && (graded.Worst == nil || graded.Worst.Name != "web") {
				t.Fatalf("expected web as the worst workload: %s", w.Body)
			}
			if strings.Count(w.Body.String(), `"helm"`) != 1 || strings.Count(w.Body.String(), `"sveltos"`) != 1 {
				t.Fatalf("expected one owner per row: %s", w.Body)
			}
			if healthy.Owners != (health.ManagedOwners{Sveltos: wantOwner}) || healthy.Graded != 1 || healthy.Level != health.LevelHealthy ||
				graded.Owners.Helm != (health.HelmOwner{ReleaseNamespace: ns, ReleaseName: "web"}) ||
				graded.Graded != 1 || graded.Level != tt.webLevel ||
				(graded.PodsNotRead == 1) != (tt.wantGap != "") {
				t.Fatalf("unexpected rollups: %s", w.Body)
			}
		})
	}
}

// A Recreate upgrade scales the old ReplicaSet to zero and waits for its Pods to
// stop before creating the new one, so those Pods are the only sign of progress.
func TestManagedHealthRecreateUpgradeWaitingForOldPod(t *testing.T) {
	const ns = "recreate"
	old := metav1.NewTime(time.Now().Add(-time.Hour))
	db := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: ns, UID: "db", Generation: 2, CreationTimestamp: old, Annotations: map[string]string{
			"meta.helm.sh/release-namespace": ns, "meta.helm.sh/release-name": "db",
		}},
		Spec:   appsv1.DeploymentSpec{Replicas: new(int32(1)), Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}},
		Status: appsv1.DeploymentStatus{ObservedGeneration: 2},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{Name: "db-old", Namespace: ns, UID: "rs", CreationTimestamp: old,
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(db, appsv1.SchemeGroupVersion.WithKind("Deployment"))}},
		Spec: appsv1.ReplicaSetSpec{Replicas: new(int32(0))},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "db-old-1", Namespace: ns, UID: "pod", CreationTimestamp: old,
			DeletionTimestamp: new(metav1.Now()), Finalizers: []string{"test/hold"},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(rs, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	useTestResourceCache(t, fake.NewClientset(append(testNamespaces(ns), db, rs, pod)...))
	seedSyncedCNPGWorkspace(t, nil)
	t.Cleanup(k8s.SetTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected}))
	srv := New(Config{})
	t.Cleanup(srv.Stop)
	w := getManagedHealth(srv.Handler(), "", "same-origin")
	var got health.ManagedHealthResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || len(got.Rollups) != 1 {
		t.Fatalf("GET managed-health = %d %s", w.Code, w.Body)
	}
	if r := got.Rollups[0]; r.Level != health.LevelNeutral || r.Progressing != 1 {
		t.Fatalf("upgrade waiting for the old Pod to stop: %s", w.Body)
	}
}

// A reader with cluster-wide access is checked once per kind, so a cluster with
// more namespaces than the access budget still gets complete, pod-level grades.
func TestManagedHealthClusterWideReaderAcrossManyNamespaces(t *testing.T) {
	const count = 2 * readscope.MaxAccessChecks
	var objects []runtime.Object
	for i := range count {
		ns := fmt.Sprintf("team-%03d", i)
		ds := &appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: ns, UID: types.UID("ds-" + ns), Annotations: map[string]string{
				"meta.helm.sh/release-namespace": "agents", "meta.helm.sh/release-name": "agent",
			}},
			Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 1, CurrentNumberScheduled: 1, UpdatedNumberScheduled: 1, NumberReady: 1, NumberAvailable: 1},
		}
		objects = append(objects, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, ds, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "agent-0", Namespace: ns, UID: types.UID("pod-" + ns),
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(ds, appsv1.SchemeGroupVersion.WithKind("DaemonSet"))}},
			Status: corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{
				Name: "agent", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
			}}},
		})
	}
	useTestResourceCache(t, fake.NewClientset(objects...))
	seedSyncedCNPGWorkspace(t, nil)
	t.Cleanup(k8s.SetTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected}))
	srv := newManagedHealthAuthServer(t)
	p := &auth.UserPermissions{}
	for _, kind := range append(slices.Clone(managedHealthKinds), managedHealthKind{"ReplicaSet", "apps", "replicasets"}, managedHealthKind{"Pod", "", "pods"}) {
		allow(p, kind.group, kind.resource, "", true)
	}
	srv.seedUserPerms("fleet-admin", nil, p)
	noAuth := New(Config{})
	t.Cleanup(noAuth.Stop)
	for _, tc := range []struct {
		server *Server
		user   string
	}{{srv, "fleet-admin"}, {noAuth, ""}} {
		w := getManagedHealth(tc.server.Handler(), tc.user, "same-origin")
		var got health.ManagedHealthResponse
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("GET managed-health for %q = %d %s", tc.user, w.Code, w.Body)
		}
		if got.Coverage.Status != resourceapi.CoverageComplete || len(got.Rollups) != 1 || got.Rollups[0].Graded != count || got.Rollups[0].Impaired != count {
			t.Fatalf("want %d pod-level grades with complete coverage for %q, got %s", count, tc.user, w.Body)
		}
	}
}

func TestManagedHealthTruncatesWholeRollups(t *testing.T) {
	const count = 3000
	items := testNamespaces("app")
	for i := range count {
		name := fmt.Sprintf("web-%04d", i)
		items = append(items, &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "app", UID: types.UID(name), Annotations: map[string]string{
				"meta.helm.sh/release-namespace": "app", "meta.helm.sh/release-name": strings.Repeat("a", 300) + name,
			}},
		})
	}
	useTestResourceCache(t, fake.NewClientset(items...))
	seedSyncedCNPGWorkspace(t, nil)
	t.Cleanup(k8s.SetTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected}))
	srv := New(Config{ListenAddress: "0.0.0.0"})
	t.Cleanup(srv.Stop)
	h := srv.Handler()
	w := getManagedHealth(h, "", "same-origin")
	var got health.ManagedHealthResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
		t.Fatalf("GET managed-health = %d (%d bytes)", w.Code, w.Body.Len())
	}
	if w.Body.Len() > maxManagedHealthBytes || len(got.Rollups) == 0 || len(got.Rollups) >= count ||
		got.Coverage.Status != resourceapi.CoveragePartial ||
		!slices.ContainsFunc(got.Coverage.Gaps, func(g resourceapi.Gap) bool { return g.Code == readreason.ResponseTruncated }) {
		t.Fatalf("bytes = %d, rollups = %d, coverage = %+v", w.Body.Len(), len(got.Rollups), got.Coverage)
	}
	if crossSite := getManagedHealth(h, "", "cross-site"); crossSite.Code != http.StatusForbidden {
		t.Fatalf("cross-site read = %d, want 403", crossSite.Code)
	}
}

// A caller who can see no namespace must not fall through to an unscoped read.
func TestManagedHealthCallerWithoutNamespaces(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(append(testNamespaces("app"), &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "app", UID: "web", Annotations: map[string]string{
			"meta.helm.sh/release-namespace": "app", "meta.helm.sh/release-name": "web",
		}},
	})...))
	seedSyncedCNPGWorkspace(t, nil)
	t.Cleanup(k8s.SetTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected}))
	srv := newManagedHealthAuthServer(t)
	p := &auth.UserPermissions{AllowedNamespaces: []string{}}
	for _, kind := range managedHealthKinds {
		allow(p, kind.group, kind.resource, "", false)
	}
	srv.seedUserPerms("nobody", nil, p)
	w := getManagedHealth(srv.Handler(), "nobody", "same-origin")
	var got health.ManagedHealthResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
		t.Fatalf("GET managed-health = %d %s", w.Code, w.Body)
	}
	if len(got.Rollups) != 0 || strings.Contains(w.Body.String(), "web") {
		t.Fatalf("disclosed workloads: %s", w.Body)
	}
}
