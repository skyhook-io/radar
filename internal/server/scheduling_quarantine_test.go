package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
)

func TestSchedulingAdviceNeverToleratesAQuarantineTaint(t *testing.T) {
	const customKey = "acme.io/bad-node"
	node := func(name, key string) *corev1.Node {
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"group": name}, Annotations: map[string]string{
				"quarantineHealthEvent":              `[{"checkName":"GpuMemWatch"}]`,
				"quarantineHealthEventAppliedTaints": `[{"key":"` + key + `","value":"true","effect":"NoSchedule","preExisting":false}]`,
			}},
			Spec: corev1.NodeSpec{Taints: []corev1.Taint{{Key: key, Value: "true", Effect: corev1.TaintEffectNoSchedule}}},
		}
	}
	objects := append(testNamespaces("ml"), node("known", "nvidia.com/gpu-error"), node("custom", customKey))
	for name, verdict := range map[string]string{
		"known":  "2 node(s) had untolerated taint {nvidia.com/gpu-error: true}.",
		"custom": "2 node(s) had untolerated taint(s).",
	} {
		objects = append(objects, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ml", UID: types.UID("uid-" + name), CreationTimestamp: metav1.Now()},
			Spec:       corev1.PodSpec{NodeSelector: map[string]string{"group": name}},
			Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
				Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable,
				Message: "0/2 nodes are available: " + verdict,
			}}},
		})
	}
	useTestResourceCache(t, fake.NewClientset(objects...))

	for _, canListNodes := range []bool{true, false} {
		s := newAuthServer(auth.Config{Mode: "proxy"})
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
		perms.SetCanI("list", "", "pods", "ml", true)
		perms.SetCanI("list", "", "nodes", "", canListNodes)
		user := &auth.User{Username: "caller"}
		s.seedUserPerms(user.Username, nil, perms)
		router := chi.NewRouter()
		router.Get("/api/issues", s.handleIssues)
		router.Get("/api/issues/resource/{kind}/{namespace}/{name}", s.handleResourceIssues)
		get := func(path string) string {
			t.Helper()
			w := httptest.NewRecorder()
			router.ServeHTTP(w, requestWithUser(http.MethodGet, path, user))
			if w.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", path, w.Code, w.Body.String())
			}
			return w.Body.String()
		}

		known, custom, all := get("/api/issues/resource/Pod/ml/known"), get("/api/issues/resource/Pod/ml/custom"), get("/api/issues?namespace=ml")
		for path, body := range map[string]string{"known": known, "all": all} {
			if !strings.Contains(body, "quarantined for a GPU fault") || !strings.Contains(body, "waits for healthy capacity") {
				t.Errorf("list nodes = %v, %s: quarantine not explained: %s", canListNodes, path, body)
			}
		}
		if strings.Contains(known, "Add a toleration") {
			t.Errorf("list nodes = %v: advises tolerating a quarantine: %s", canListNodes, known)
		}
		for path, body := range map[string]string{"custom": custom, "all": all} {
			if got := strings.Contains(body, customKey); got != canListNodes {
				t.Errorf("list nodes = %v, %s: names the node's taint = %v: %s", canListNodes, path, got, body)
			}
		}
		if strings.Contains(custom, "Add a toleration") {
			t.Errorf("list nodes = %v, custom key: advises tolerating a quarantine: %s", canListNodes, custom)
		}
		if got := strings.Contains(custom, "can't tell which taint blocks this Pod"); got == canListNodes {
			t.Errorf("list nodes = %v, custom key: says the taint is unknown = %v: %s", canListNodes, got, custom)
		}
	}
}
