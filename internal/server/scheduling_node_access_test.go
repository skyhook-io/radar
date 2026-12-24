package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/karpenter"
)

func TestSchedulingDiagnosisNamesNodeLabelsOnlyToNodeReaders(t *testing.T) {
	poolGVR := schema.GroupVersionResource{Group: karpenter.Group, Version: "v1", Resource: "nodepools"}
	nodePool := func(name, ready string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": karpenter.APIVersionV1, "kind": karpenter.NodePoolKind,
			"metadata": map[string]any{"name": name, "generation": int64(1)},
			"status":   map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": ready, "observedGeneration": int64(1)}}},
		}}
	}
	k8s.ResetTestDynamicState()
	t.Cleanup(k8s.ResetTestDynamicState)
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{poolGVR: "NodePoolList"}, nodePool("gpu-ready", "True"), nodePool("gpu-broken", "False"))
	if err := k8s.InitTestDynamicResourceCache(client, []k8s.APIResource{
		{Group: karpenter.Group, Version: "v1", Kind: karpenter.NodePoolKind, Name: "nodepools", IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	dc := k8s.GetDynamicResourceCache()
	if err := dc.EnsureWatching(poolGVR); err != nil {
		t.Fatal(err)
	}
	if !dc.WaitForSync(poolGVR, 2*time.Second) {
		t.Fatal("nodepools did not sync")
	}

	onPool := func(name string) corev1.PodSpec {
		return corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: name}}
	}
	specs := map[string]corev1.PodSpec{
		"selector":     onPool("absent"),
		"provisioning": onPool("gpu-ready"),
		"pinned":       onPool("gpu-broken"),
		"affinity": {Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
			NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: karpenter.NodePoolLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"absent"}}}}},
		}}}},
	}
	objects := append(testNamespaces("ml"),
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{karpenter.NodePoolLabelKey: "secret-pool"}}})
	for name, spec := range specs {
		objects = append(objects, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ml", UID: types.UID("uid-" + name), CreationTimestamp: metav1.Now()},
			Spec:       spec,
			Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
				Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable,
				Message: "0/1 nodes are available: 1 node(s) didn't match Pod's node affinity/selector.",
			}}},
		})
	}
	useTestResourceCache(t, fake.NewClientset(objects...))

	for _, caller := range []struct {
		name             string
		nodes, nodePools bool
	}{
		{"pods only", false, false},
		{"NodePools without Nodes", false, true},
		{"Nodes without NodePools", true, false},
		{"both", true, true},
	} {
		t.Run(caller.name, func(t *testing.T) {
			s := newAuthServer(auth.Config{Mode: "proxy"})
			perms := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
			perms.SetCanI("list", "", "pods", "ml", true)
			perms.SetCanI("list", "", "nodes", "", caller.nodes)
			for _, verb := range []string{"get", "list"} {
				perms.SetCanI(verb, karpenter.Group, "nodepools", "", caller.nodePools)
			}
			perms.SetCanI("list", karpenter.Group, "nodeclaims", "", caller.nodePools)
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

			paths := map[string]bool{
				"/api/issues?namespace=ml":    caller.nodes,
				"/api/dashboard?namespace=ml": caller.nodes,
			}
			for name := range specs {
				karpenterOwned := (name == "provisioning" || name == "pinned") && caller.nodePools
				paths["/api/issues/resource/Pod/ml/"+name] = caller.nodes && !karpenterOwned
			}
			for path, want := range paths {
				body := get(path)
				if !strings.Contains(body, "0/1 nodes available") {
					t.Errorf("%s lost the scheduler's verdict: %s", path, body)
				}
				if got := strings.Contains(body, "secret-pool"); got != want {
					t.Errorf("%s names the node label = %v, want %v: %s", path, got, want, body)
				}
			}
			if !caller.nodes {
				filtered := get(`/api/issues?namespace=ml&filter=message.contains("secret-pool")`)
				if strings.Contains(filtered, `"name":"selector"`) {
					t.Errorf("a filter matched the text withheld from the caller: %s", filtered)
				}
			}
		})
	}
}
