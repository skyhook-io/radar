package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	kubefake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	clienttesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/topology"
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

func TestBoundDeletionPreviewReadsOnlyBoundConnectionDependents(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	oldStatus := k8s.GetConnectionStatus()
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(oldStatus) })

	const rootUID = types.UID("dep-shared-uid")
	controllerTrue := true
	depMeta := metav1.ObjectMeta{Name: "web", Namespace: "default", UID: rootUID}
	ownerRef := metav1.OwnerReference{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
		Name:       "web",
		UID:        rootUID,
		Controller: &controllerTrue,
	}
	nsObj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}}
	depObj := &appsv1.Deployment{ObjectMeta: depMeta}
	rsA := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "rs-a", Namespace: "default", UID: "rs-a-uid", OwnerReferences: []metav1.OwnerReference{ownerRef}}}
	rsB := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "rs-b", Namespace: "default", UID: "rs-b-uid", OwnerReferences: []metav1.OwnerReference{ownerRef}}}

	depUnstructured := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata":   map[string]any{"name": "web", "namespace": "default", "uid": string(rootUID)},
	}}
	gvr := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	listKinds := map[schema.GroupVersionResource]string{gvr: "DeploymentList"}
	resources := []k8s.APIResource{
		{Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true, Verbs: metav1.Verbs{"get", "list", "watch", "delete"}},
		{Group: "apps", Version: "v1", Kind: "ReplicaSet", Name: "replicasets", Namespaced: true, Verbs: metav1.Verbs{"get", "list", "watch", "delete"}},
	}

	entered, release := make(chan struct{}), make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()

	dynA := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, depUnstructured.DeepCopy())
	dynA.PrependReactor("get", "deployments", func(_ clienttesting.Action) (bool, runtime.Object, error) {
		enteredOnce.Do(func() { close(entered) })
		<-release
		return true, depUnstructured.DeepCopy(), nil
	})
	dynB := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, depUnstructured.DeepCopy())

	k8s.InstallTestConnection("cluster-a", nil, nil, dynA)
	if err := k8s.InitTestResourceCache(kubefake.NewClientset(nsObj.DeepCopy(), depObj.DeepCopy(), rsA)); err != nil {
		t.Fatal(err)
	}
	if err := k8s.InitTestDynamicResourceCache(dynA, resources); err != nil {
		t.Fatal(err)
	}
	connA := k8s.Current()
	t.Cleanup(func() {
		if rc := connA.ResourceCache(); rc != nil {
			rc.Stop()
		}
		if dc := connA.DynamicResourceCache(); dc != nil {
			dc.Stop()
		}
	})
	k8s.RetireServingConnection()
	if !k8s.AdmitStartup(context.Background(), connA, k8s.ConnectionStatus{State: k8s.StateConnected, Context: "cluster-a"}) {
		t.Fatal("admit connection A")
	}

	srv := New(Config{DevMode: true})
	t.Cleanup(srv.Stop)

	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest(http.MethodGet, "/api/resources/deployments/default/web/cascade-preview", nil)
		srv.Handler().ServeHTTP(rec, req)
	}()

	select {
	case <-entered:
	case <-done:
		t.Fatalf("preview finished before connection A's root GET ran: status=%d body=%s", rec.Code, rec.Body.String())
	case <-time.After(10 * time.Second):
		t.Fatal("connection A never received the root GET")
	}

	k8s.InstallTestConnection("cluster-b", nil, nil, dynB)
	if err := k8s.InitTestResourceCache(kubefake.NewClientset(nsObj.DeepCopy(), depObj.DeepCopy(), rsB)); err != nil {
		t.Fatal(err)
	}
	if err := k8s.InitTestDynamicResourceCache(dynB, resources); err != nil {
		t.Fatal(err)
	}
	connB := k8s.Current()
	t.Cleanup(func() {
		if rc := connB.ResourceCache(); rc != nil {
			rc.Stop()
		}
		if dc := connB.DynamicResourceCache(); dc != nil {
			dc.Stop()
		}
	})
	if connA == connB || connA.ResourceCache() == connB.ResourceCache() {
		t.Fatal("connection B did not install a distinct cache")
	}

	unblock()
	<-done

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var preview topology.CascadeDeletePreview
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if !preview.RootResolved || preview.UnavailableReason != "" {
		t.Fatalf("preview not resolved: %+v", preview)
	}
	if len(preview.Dependents) != 1 || preview.Dependents[0].Kind != "ReplicaSet" || preview.Dependents[0].Name != "rs-a" {
		t.Fatalf("dependents = %+v, want only connection A's rs-a", preview.Dependents)
	}
}

func TestBoundIssuesReadUsesBoundConnectionCache(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	oldStatus := k8s.GetConnectionStatus()
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(oldStatus) })

	crashingPod := func(name string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", UID: types.UID(name + "-uid")},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:         "app",
					RestartCount: 5,
					State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: "back-off restarting failed container"}},
				}},
			},
		}
	}

	k8s.InstallTestConnection("cluster-a", nil, nil, nil)
	if err := k8s.InitTestResourceCache(kubefake.NewClientset(crashingPod("pod-a"))); err != nil {
		t.Fatal(err)
	}
	connA := k8s.Current()
	t.Cleanup(func() {
		if rc := connA.ResourceCache(); rc != nil {
			rc.Stop()
		}
	})
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "cluster-a"})

	k8s.InstallTestConnection("cluster-b", nil, nil, nil)
	if err := k8s.InitTestResourceCache(kubefake.NewClientset(crashingPod("pod-b"))); err != nil {
		t.Fatal(err)
	}
	connB := k8s.Current()
	t.Cleanup(func() {
		if rc := connB.ResourceCache(); rc != nil {
			rc.Stop()
		}
	})

	srv := New(Config{DevMode: true})
	t.Cleanup(srv.Stop)

	req := httptest.NewRequest(http.MethodGet, "/api/issues", nil)
	req = req.WithContext(k8s.WithConnection(req.Context(), connA))
	rec := httptest.NewRecorder()
	srv.handleIssues(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Issues []issues.Issue `json:"issues"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode issues: %v", err)
	}
	var sawA, sawB bool
	for _, iss := range resp.Issues {
		if iss.Name == "pod-a" {
			sawA = true
		}
		if iss.Name == "pod-b" {
			sawB = true
		}
	}
	if !sawA || sawB {
		t.Fatalf("issues = %+v, want only pod-a from bound connection A (sawA=%v sawB=%v)", resp.Issues, sawA, sawB)
	}
}

func TestBoundDashboardReadStaysOnConnectionAAcrossSwitch(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	oldStatus := k8s.GetConnectionStatus()
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(oldStatus) })

	entered, release := make(chan struct{}), make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }

	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var review authv1.SubjectAccessReview
		if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if review.Spec.ResourceAttributes != nil && review.Spec.ResourceAttributes.Resource == "pods" {
			enteredOnce.Do(func() { close(entered) })
			<-release
		}
		review.Status.Allowed = true
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(review)
	}))
	defer srvA.Close()
	defer unblock()

	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var review authv1.SubjectAccessReview
		_ = json.NewDecoder(r.Body).Decode(&review)
		review.Status.Allowed = true
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(review)
	}))
	defer srvB.Close()

	cfgA := &rest.Config{Host: srvA.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	clientA, err := kubernetes.NewForConfig(cfgA)
	if err != nil {
		t.Fatal(err)
	}
	cfgB := &rest.Config{Host: srvB.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	clientB, err := kubernetes.NewForConfig(cfgB)
	if err != nil {
		t.Fatal(err)
	}

	crashingPod := func(name string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", UID: types.UID(name + "-uid")},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:         "app",
					RestartCount: 5,
					State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: "back-off restarting failed container"}},
				}},
			},
		}
	}
	healthyPod := func(name string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", UID: types.UID(name + "-uid")},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:  "app",
					Ready: true,
					State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
				}},
			},
		}
	}

	k8s.InstallTestConnection("cluster-a", cfgA, clientA, nil)
	if err := k8s.InitTestResourceCache(kubefake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
		crashingPod("pod-a-crash"),
		healthyPod("pod-a-ok"),
	)); err != nil {
		t.Fatal(err)
	}
	connA := k8s.Current()
	t.Cleanup(func() {
		if rc := connA.ResourceCache(); rc != nil {
			rc.Stop()
		}
	})
	k8s.RetireServingConnection()
	if !k8s.AdmitStartup(context.Background(), connA, k8s.ConnectionStatus{State: k8s.StateConnected, Context: "cluster-a"}) {
		t.Fatal("admit connection A")
	}

	env := newAuthTestServer(t)

	type result struct {
		status int
		body   []byte
		err    error
	}
	done := make(chan result, 1)
	go func() {
		req, err := http.NewRequest(http.MethodGet, env.ts.URL+"/api/dashboard", nil)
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
		defer resp.Body.Close()
		var body []byte
		if resp.Body != nil {
			var decoded json.RawMessage
			_ = json.NewDecoder(resp.Body).Decode(&decoded)
			body = decoded
		}
		done <- result{status: resp.StatusCode, body: body}
	}()

	select {
	case <-entered:
	case res := <-done:
		t.Fatalf("dashboard finished before connection A's access review ran: status=%d err=%v body=%s", res.status, res.err, res.body)
	case <-time.After(10 * time.Second):
		t.Fatal("connection A never received the access review")
	}

	k8s.InstallTestConnection("cluster-b", cfgB, clientB, nil)
	if err := k8s.InitTestResourceCache(kubefake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
		crashingPod("pod-b-crash"),
		healthyPod("pod-b-ok-1"),
		healthyPod("pod-b-ok-2"),
	)); err != nil {
		t.Fatal(err)
	}
	connB := k8s.Current()
	t.Cleanup(func() {
		if rc := connB.ResourceCache(); rc != nil {
			rc.Stop()
		}
	})
	if connA == connB || connA.ResourceCache() == connB.ResourceCache() {
		t.Fatal("connection B did not install a distinct cache")
	}

	unblock()
	res := <-done
	if res.err != nil {
		t.Fatalf("dashboard request failed: %v", res.err)
	}
	if res.status != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", res.status, res.body)
	}
	var dash DashboardResponse
	if err := json.Unmarshal(res.body, &dash); err != nil {
		t.Fatalf("decode dashboard: %v", err)
	}
	if dash.ResourceCounts.Pods.Total != 2 {
		t.Fatalf("pods total = %d, want 2 from connection A (never 3 from connection B)", dash.ResourceCounts.Pods.Total)
	}
	var sawA, sawB bool
	for _, p := range dash.Problems {
		if p.Name == "pod-a-crash" {
			sawA = true
		}
		if p.Name == "pod-b-crash" {
			sawB = true
		}
	}
	if !sawA || sawB {
		t.Fatalf("problems = %+v, want only pod-a-crash from connection A (sawA=%v sawB=%v)", dash.Problems, sawA, sawB)
	}
}

func TestBoundResourceIssuesReadRefusesWhenConnectionCachesCloseMidRead(t *testing.T) {
	t.Run("typed and dynamic caches", func(t *testing.T) { testBoundResourceIssuesRefusal(t, false) })
	t.Run("dynamic cache only", func(t *testing.T) { testBoundResourceIssuesRefusal(t, true) })
}

func testBoundResourceIssuesRefusal(t *testing.T, dynamicOnly bool) {
	t.Cleanup(k8s.SnapshotTestConnection())
	oldStatus := k8s.GetConnectionStatus()
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(oldStatus) })

	entered, release := make(chan struct{}), make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }

	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var review authv1.SubjectAccessReview
		if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if attrs := review.Spec.ResourceAttributes; attrs != nil && attrs.Resource == "nodes" && attrs.Verb == "list" {
			enteredOnce.Do(func() { close(entered) })
			<-release
		}
		review.Status.Allowed = true
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(review)
	}))
	defer srvA.Close()
	defer unblock()

	cfgA := &rest.Config{Host: srvA.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	clientA, err := kubernetes.NewForConfig(cfgA)
	if err != nil {
		t.Fatal(err)
	}

	unreadyNode := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-a", UID: "node-a-uid"},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{{
				Type:    corev1.NodeReady,
				Status:  corev1.ConditionFalse,
				Reason:  "KubeletNotReady",
				Message: "kubelet stopped posting node status",
			}},
		},
	}

	dynA := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	k8s.InstallTestConnection("cluster-a", cfgA, clientA, dynA)
	if err := k8s.InitTestResourceCache(kubefake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
		unreadyNode,
	)); err != nil {
		t.Fatal(err)
	}
	if err := k8s.InitTestDynamicResourceCache(dynA, nil); err != nil {
		t.Fatal(err)
	}
	connA := k8s.Current()
	t.Cleanup(func() { k8s.CloseTestConnectionCaches(connA) })
	k8s.RetireServingConnection()
	if !k8s.AdmitStartup(context.Background(), connA, k8s.ConnectionStatus{State: k8s.StateConnected, Context: "cluster-a"}) {
		t.Fatal("admit connection A")
	}

	env := newAuthTestServer(t)

	type result struct {
		status int
		body   []byte
		err    error
	}
	done := make(chan result, 1)
	go func() {
		req, err := http.NewRequest(http.MethodGet, env.ts.URL+"/api/issues/resource/Node/_/node-a", nil)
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
		defer resp.Body.Close()
		var body []byte
		if resp.Body != nil {
			var decoded json.RawMessage
			_ = json.NewDecoder(resp.Body).Decode(&decoded)
			body = decoded
		}
		done <- result{status: resp.StatusCode, body: body}
	}()

	select {
	case <-entered:
	case res := <-done:
		t.Fatalf("resource issues read finished before scan paused: status=%d err=%v body=%s", res.status, res.err, res.body)
	case <-time.After(10 * time.Second):
		t.Fatal("connection A never reached the mid-scan node list access review")
	}

	// Simulate retirement closing connection A's caches mid-scan.
	if dynamicOnly {
		k8s.CloseTestConnectionDynamicCache(connA)
	} else {
		k8s.CloseTestConnectionCaches(connA)
	}
	unblock()

	res := <-done
	if res.err != nil {
		t.Fatalf("resource issues request failed: %v", res.err)
	}
	if res.status != http.StatusConflict {
		t.Fatalf("status = %d, want 409 connection_changed (not 200 []): %s", res.status, res.body)
	}
	var readErr resourceapi.ReadError
	if err := json.Unmarshal(res.body, &readErr); err != nil {
		t.Fatalf("decode error body %s: %v", res.body, err)
	}
	if readErr.ErrorCode != readreason.ConnectionChanged {
		t.Fatalf("error_code = %q, want %q: %s", readErr.ErrorCode, readreason.ConnectionChanged, res.body)
	}
}

func allNamespaceNames() []string {
	return namespaceNamesInCache(k8s.GetResourceCache())
}
