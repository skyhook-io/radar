package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func TestMountedD4NodeDrainAccessChecksEvictionPerNamespace(t *testing.T) {
	setConstrainedImpersonation(t)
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
	deniedNamespace, deniedReason := "", ""
	var podListStatus *metav1.Status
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
			if !sar.Status.Allowed {
				sar.Status.Reason = deniedReason
			}
			_ = json.NewEncoder(w).Encode(sar)
		case "/api/v1/pods":
			podListQuery = r.URL.Query().Get("fieldSelector")
			if podListStatus != nil {
				w.WriteHeader(int(podListStatus.Code))
				_ = json.NewEncoder(w).Encode(podListStatus)
				break
			}
			_ = json.NewEncoder(w).Encode(pods)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
		return w.Result(), nil
	})

	answer := func() pkgactions.AccessResponse {
		rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Node/drain/access", `{"target":{"name":"worker-1"}}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("access status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp pkgactions.AccessResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		return resp
	}
	access := func() pkgactions.AccessVerdict { return answer().Access }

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
	if got := answer(); got.Access != pkgactions.AccessDenied || got.ReasonCode != "" {
		t.Fatalf("access with eviction denied in shop = %+v, want denied with no reasonCode", got)
	}

	mu.Lock()
	deniedReason = string(k8s.ReasonRadarCeiling)
	mu.Unlock()
	if got := answer(); got.Access != pkgactions.AccessDenied || got.ReasonCode != string(k8s.ReasonRadarCeiling) {
		t.Fatalf("access with eviction refused by the ceiling in shop = %+v, want denied with radar_ceiling", got)
	}

	failure := func(code int32, reason string) *metav1.Status {
		return &metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusFailure, Code: code, Reason: metav1.StatusReason(reason)}
	}
	for _, tc := range []struct {
		name       string
		status     *metav1.Status
		wantAccess pkgactions.AccessVerdict
		wantReason k8s.AccessReason
	}{
		{"ceiling", failure(http.StatusForbidden, k8s.ErrorCodeRadarCeiling), pkgactions.AccessDenied, k8s.ReasonRadarCeiling},
		{"identity", failure(http.StatusForbidden, k8s.ErrorCodeIdentityUnsupported), pkgactions.AccessDenied, k8s.ReasonIdentityUnsupported},
		{"unavailable", failure(http.StatusServiceUnavailable, k8s.ErrorCodeImpersonationUnavailable), pkgactions.AccessDenied, k8s.ReasonImpersonationUnavailable},
		{"forbidden", failure(http.StatusForbidden, string(metav1.StatusReasonForbidden)), pkgactions.AccessDenied, ""},
		{"server error", failure(http.StatusInternalServerError, string(metav1.StatusReasonInternalError)), pkgactions.AccessUnknown, ""},
	} {
		mu.Lock()
		deniedNamespace, deniedReason, podListStatus = "", "", tc.status
		mu.Unlock()
		if got := answer(); got.Access != tc.wantAccess || got.ReasonCode != string(tc.wantReason) {
			t.Fatalf("pod list %s: access = %+v, want %q with reasonCode %q", tc.name, got, tc.wantAccess, tc.wantReason)
		}
	}
}
