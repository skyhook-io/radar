package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func TestMountedD4NodeDrainAccessChecksEvictionPerNamespace(t *testing.T) {
	yes := true
	owned := func(ns, name, kind string) corev1.Pod {
		return corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, OwnerReferences: []metav1.OwnerReference{{Kind: kind, Name: "o", Controller: &yes}}},
			Spec:       corev1.PodSpec{NodeName: "worker-1"},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning},
		}
	}
	pods := &corev1.PodList{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"},
		Items:    []corev1.Pod{owned("shop", "web-1", "ReplicaSet"), owned("data", "db-0", "StatefulSet"), owned("kube-system", "agent", "DaemonSet")},
	}

	var mu sync.Mutex
	var checked []authv1.ResourceAttributes
	deniedNamespace := ""
	var podListQuery string
	s := setupTypedAndDynamicK8sRoundTripStub(t, func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
			var sar authv1.SelfSubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&sar)
			attr := *sar.Spec.ResourceAttributes
			checked = append(checked, attr)
			sar.APIVersion, sar.Kind = authv1.SchemeGroupVersion.String(), "SelfSubjectAccessReview"
			sar.Status.Allowed = !(attr.Subresource == "eviction" && attr.Namespace == deniedNamespace)
			_ = json.NewEncoder(w).Encode(sar)
		case "/api/v1/pods":
			podListQuery = r.URL.Query().Get("fieldSelector")
			_ = json.NewEncoder(w).Encode(pods)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
		return w.Result(), nil
	})

	access := func() pkgactions.AccessVerdict {
		rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/drain/access", `{"target":{"name":"worker-1"}}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("access status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp pkgactions.AccessResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		return resp.Access
	}

	if got := access(); got != pkgactions.AccessAllowed {
		t.Fatalf("access = %q, want allowed", got)
	}
	type check struct{ resource, sub, verb, ns, name string }
	var got []check
	for _, a := range checked {
		got = append(got, check{a.Resource, a.Subresource, a.Verb, a.Namespace, a.Name})
	}
	want := []check{
		{"nodes", "", "get", "", "worker-1"},
		{"nodes", "", "patch", "", "worker-1"},
		{"pods", "", "list", "", ""},
		{"pods", "eviction", "create", "data", ""},
		{"pods", "eviction", "create", "shop", ""},
	}
	if len(got) != len(want) {
		t.Fatalf("SARs = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("SAR %d = %+v, want %+v (all: %+v)", i, got[i], want[i], got)
		}
	}
	if podListQuery != "spec.nodeName=worker-1" {
		t.Fatalf("pod list fieldSelector = %q", podListQuery)
	}

	mu.Lock()
	deniedNamespace, checked = "shop", nil
	mu.Unlock()
	if got := access(); got != pkgactions.AccessDenied {
		t.Fatalf("access with eviction denied in shop = %q, want denied", got)
	}
}

func TestMountedD4NodeDrainReportsAPartialDrain(t *testing.T) {
	bare := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "bare", UID: "bare-uid"},
		Spec:       corev1.PodSpec{NodeName: "worker-1"},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	node := func(unschedulable bool) corev1.Node {
		return corev1.Node{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Node"},
			ObjectMeta: metav1.ObjectMeta{Name: "worker-1", UID: "node-uid-1", ResourceVersion: "7"},
			Spec:       corev1.NodeSpec{Unschedulable: unschedulable},
		}
	}
	s := setupTypedAndDynamicK8sRoundTripStub(t, func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
			var sar authv1.SelfSubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&sar)
			sar.APIVersion, sar.Kind = authv1.SchemeGroupVersion.String(), "SelfSubjectAccessReview"
			sar.Status.Allowed = true
			_ = json.NewEncoder(w).Encode(sar)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/nodes/worker-1":
			_ = json.NewEncoder(w).Encode(node(false))
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/nodes/worker-1":
			_ = json.NewEncoder(w).Encode(node(true))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/pods":
			_ = json.NewEncoder(w).Encode(&corev1.PodList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"}, Items: []corev1.Pod{bare}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
		return w.Result(), nil
	})

	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/drain/preview", `{"target":{"name":"worker-1"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", rec.Code, rec.Body.String())
	}
	var prev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prev)

	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/drain/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Name: "worker-1"}, ExecutionID: "drain-partial-1", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("execute status=%d body=%s", rec.Code, rec.Body.String())
	}
	e := decodeD4Error(t, rec)
	if e.Code != pkgactions.ErrCodePartiallyApplied || e.Dispatch != pkgactions.DispatchPartial || e.Retry != pkgactions.RetryReapprove ||
		e.ExecutionID != "drain-partial-1" || !strings.Contains(e.Message, "left in place: shop/bare") {
		t.Fatalf("error = %+v", e)
	}
	if e.Partial == nil || e.Partial.RemainingTotal != 1 || len(e.Partial.Remaining) != 1 {
		t.Fatalf("partial = %+v", e.Partial)
	}
	got := e.Partial.Remaining[0]
	if got.Object != (pkgactions.ObjectRef{APIVersion: "v1", Kind: "Pod", Namespace: "shop", Name: "bare", UID: "bare-uid"}) ||
		got.State != pkgactions.RemainingLeftInPlace || got.Reason == "" {
		t.Fatalf("remaining = %+v", got)
	}
}
