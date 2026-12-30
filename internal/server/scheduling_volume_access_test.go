package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
)

func TestSchedulingDiagnosisNamesVolumePlacementOnlyToPersistentVolumeReaders(t *testing.T) {
	const verdict = "0/2 nodes are available: 1 node(s) didn't match Pod's node affinity/selector, 1 node(s) didn't match PersistentVolume's node affinity."
	objects := append(testNamespaces("db"),
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{"pool": "node-label"}}},
		&corev1.PersistentVolume{
			ObjectMeta: metav1.ObjectMeta{Name: "pv-1"},
			Spec: corev1.PersistentVolumeSpec{NodeAffinity: &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{{
					Key: "topology.kubernetes.io/zone", Operator: corev1.NodeSelectorOpIn, Values: []string{"volume-zone"},
				}}}},
			}}},
		},
		&corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: "db"},
			Spec:       corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, VolumeName: "pv-1"},
			Status:     corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
		},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "db", UID: "dep"},
			Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "db"}}}},
	)
	pod := func(name, message string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "db", UID: types.UID("uid-" + name), CreationTimestamp: metav1.Now()},
			Spec: corev1.PodSpec{
				Volumes: []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data"}}}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
				Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, Message: message,
			}}},
		}
	}
	pinned := pod("pinned", verdict)
	// Volcano checks resources before the selector, so node text can sit beside a
	// volume conflict; kube-scheduler's order rules that out.
	pinned.Spec.SchedulerName, pinned.Spec.NodeSelector = "volcano", map[string]string{"pool": "absent"}

	revision := func(name, number string, p *corev1.Pod) *corev1.Pod {
		labels := map[string]string{appsv1.DefaultDeploymentUniqueLabelKey: name, "app": "db"}
		objects = append(objects, &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "db", UID: types.UID(name), Labels: labels,
			Annotations:     map[string]string{"deployment.kubernetes.io/revision": number},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "db", UID: "dep", Controller: new(true)}}}})
		p.Labels = labels
		p.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: name, UID: types.UID(name), Controller: new(true)}}
		p.Spec.Affinity = &corev1.Affinity{PodAntiAffinity: &corev1.PodAntiAffinity{RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{
			LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "db"}}, TopologyKey: "kubernetes.io/hostname",
		}}}}
		return p
	}
	holder := revision("db-old", "1", pod("db-old-1", ""))
	holder.Spec.NodeName, holder.Status = "n1", corev1.PodStatus{Phase: corev1.PodRunning}
	blocked := revision("db-new", "2", pod("db-new-1", "0/2 nodes are available: 1 node(s) didn't satisfy existing pods anti-affinity rules, 1 node(s) didn't match PersistentVolume's node affinity."))
	useTestResourceCache(t, fake.NewClientset(append(objects, []runtime.Object{pinned, holder, blocked}...)...))

	for _, nodes := range []bool{false, true} {
		for _, volumes := range []bool{false, true} {
			t.Run(fmt.Sprintf("nodes=%v persistentvolumes=%v", nodes, volumes), func(t *testing.T) {
				s := newAuthServer(auth.Config{Mode: "proxy"})
				perms := &auth.UserPermissions{AllowedNamespaces: []string{"db"}}
				perms.SetCanI("list", "", "pods", "db", true)
				perms.SetCanI("list", "", "nodes", "", nodes)
				perms.SetCanI("list", "", "persistentvolumes", "", volumes)
				user := &auth.User{Username: "caller"}
				s.seedUserPerms(user.Username, nil, perms)
				router := chi.NewRouter()
				router.Get("/api/issues", s.handleIssues)
				router.Get("/api/issues/resource/{kind}/{namespace}/{name}", s.handleResourceIssues)
				router.Get("/api/dashboard", s.handleDashboard)
				get := func(path string) string {
					t.Helper()
					w := httptest.NewRecorder()
					router.ServeHTTP(w, requestWithUser(http.MethodGet, path, user))
					if w.Code != http.StatusOK {
						t.Fatalf("%s: status=%d body=%s", path, w.Code, w.Body.String())
					}
					return w.Body.String()
				}
				check := func(path, body, text string, want bool) {
					t.Helper()
					if got := strings.Contains(body, text); got != want {
						t.Errorf("%s contains %q = %v, want %v: %s", path, text, got, want, body)
					}
				}
				const pinnedPath, deploymentPath = "/api/issues/resource/Pod/db/pinned", "/api/issues/resource/Deployment/db/db"
				for _, path := range []string{"/api/issues?namespace=db", "/api/dashboard?namespace=db", pinnedPath, deploymentPath} {
					body := get(path)
					check(path, body, "0/2 nodes available", true)
					check(path, body, "volume-zone", volumes)
					check(path, body, "PersistentVolume pv-1", volumes)
					if path != deploymentPath {
						check(path, body, "node-label", nodes)
					}
					if path != pinnedPath {
						check(path, body, "Rollout deadlock: pod db-old-1", true)
					}
				}
				check(deploymentPath, get(deploymentPath), "strategy: Recreate", true)
			})
		}
	}
}
