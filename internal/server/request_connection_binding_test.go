package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	kubefake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
)

func TestBoundReadKeepsConnectionAAuthorizationAcrossSwitch(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	oldStatus := k8s.GetConnectionStatus()
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(oldStatus) })
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})

	useTestResourceCache(t, kubefake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "top-secret", Namespace: "team-a"},
			Data:       map[string][]byte{"token": []byte("from-cluster-a")},
		},
	))

	entered, release := make(chan struct{}), make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()

	var aSecretSARs atomic.Int32
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var review authv1.SubjectAccessReview
		if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		attrs := review.Spec.ResourceAttributes
		if attrs != nil && attrs.Resource == "pods" && attrs.Verb == "list" {
			enteredOnce.Do(func() { close(entered) })
			<-release
			review.Status.Allowed = true
		} else if attrs != nil && attrs.Resource == "secrets" {
			aSecretSARs.Add(1)
			review.Status.Allowed = false
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(review)
	}))
	defer srvA.Close()

	var bSARs atomic.Int32
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bSARs.Add(1)
		var review authv1.SubjectAccessReview
		if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		review.Status.Allowed = true
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(review)
	}))
	defer srvB.Close()

	clientA, err := kubernetes.NewForConfig(&rest.Config{Host: srvA.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	if err != nil {
		t.Fatal(err)
	}
	clientB, err := kubernetes.NewForConfig(&rest.Config{Host: srvB.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	if err != nil {
		t.Fatal(err)
	}

	k8s.SetTestClient(clientA)
	env := newAuthTestServer(t)

	type result struct {
		status int
		err    error
	}
	done := make(chan result, 1)
	go func() {
		req, err := http.NewRequest(http.MethodGet, env.ts.URL+"/api/resources/secrets/team-a/top-secret", nil)
		if err != nil {
			done <- result{err: err}
			return
		}
		req.Header.Set("X-Forwarded-User", "alice")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- result{err: err}
			return
		}
		resp.Body.Close()
		done <- result{status: resp.StatusCode}
	}()

	select {
	case <-entered:
	case res := <-done:
		t.Fatalf("request finished before connection A's access review ran: status=%d err=%v", res.status, res.err)
	case <-time.After(10 * time.Second):
		t.Fatal("connection A never received the pods access review")
	}
	k8s.SetTestClient(clientB)
	permsB := &auth.UserPermissions{AllowedNamespaces: nil}
	permsB.SetCanI("get", "", "secrets", "team-a", true)
	env.srv.seedUserPerms("alice", nil, permsB)
	unblock()

	res := <-done
	if res.err != nil {
		t.Fatalf("request failed: %v", res.err)
	}
	if res.status != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 from connection A's permissions (never connection B's allow)", res.status)
	}
	if got := bSARs.Load(); got != 0 {
		t.Fatalf("connection B received %d SAR calls from a read bound to A", got)
	}
	if got := aSecretSARs.Load(); got == 0 {
		t.Fatal("connection A never received the secret SAR after the switch")
	}
}

func TestRequestBindingSkipsConnectionLifecycleRoutes(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	k8s.SetTestClient(&kubernetes.Clientset{})

	for _, tc := range []struct {
		method, path string
		bound        bool
	}{
		{http.MethodGet, "/api/resources/pods", true},
		{http.MethodPost, "/api/workloads/Deployment/default/web/restart", true},
		{http.MethodGet, "/api/contexts", true},
		{http.MethodPost, "/api/contexts/cluster-b", false},
		{http.MethodGet, "/api/connection", false},
		{http.MethodPost, "/api/connection/retry", false},
		{http.MethodPost, "/api/cluster/namespace", false},
		{http.MethodPost, "/api/capi/clusters/default/workload/connect", false},
	} {
		var got *k8s.Connection
		var sawBinding bool
		handler := bindRequestConnection(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got = k8s.ConnectionFrom(r.Context())
			sawBinding = got != nil
		}))
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(tc.method, tc.path, nil))
		if sawBinding != tc.bound {
			t.Errorf("%s %s bound = %v, want %v", tc.method, tc.path, sawBinding, tc.bound)
		}
		if tc.bound && got != k8s.Current() {
			t.Errorf("%s %s bound to %p, want the installed connection %p", tc.method, tc.path, got, k8s.Current())
		}
	}
}

func TestCanListNodePoolsUsesBoundConnectionPermissionCache(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	s := newAuthServer(auth.Config{Mode: "proxy"})

	for _, tc := range []struct {
		name     string
		allowOnA bool
		allowOnB bool
	}{
		{name: "allowed on A denied on B", allowOnA: true, allowOnB: false},
		{name: "denied on A allowed on B", allowOnA: false, allowOnB: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k8s.SetTestClient(&kubernetes.Clientset{})
			connA := k8s.Current()
			r := requestWithUser(http.MethodGet, "/api/capabilities", &auth.User{Username: "alice"})
			r = r.WithContext(k8s.WithConnection(r.Context(), connA))

			permsA := &auth.UserPermissions{AllowedNamespaces: nil}
			permsA.SetCanI("list", karpenterGroup, karpenterNodePoolResource, "", tc.allowOnA)
			k8s.PermissionCacheFor(r.Context(), s.permCache).Set("alice", nil, permsA)

			k8s.SetTestClient(&kubernetes.Clientset{})
			permsB := &auth.UserPermissions{AllowedNamespaces: nil}
			permsB.SetCanI("list", karpenterGroup, karpenterNodePoolResource, "", tc.allowOnB)
			s.seedUserPerms("alice", nil, permsB)

			if got := s.canListNodePools(r); got != tc.allowOnA {
				t.Fatalf("canListNodePools(bound to A) = %v, want %v (from A's permission cache, not B's %v)", got, tc.allowOnA, tc.allowOnB)
			}
		})
	}
}
