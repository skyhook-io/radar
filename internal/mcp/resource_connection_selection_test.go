package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"
)

func TestResourceSelectionRejectsCapturedCacheAfterConnectionChange(t *testing.T) {
	if err := k8s.InitTestResourceCache(fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "read-a"}})); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	started := currentReadCache(k8s.Current())
	k8s.ResetResourceCache()
	if err := k8s.InitTestResourceCache(fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveReadTargetFrom(context.Background(), started, []string{"read-a"}); err == nil || !strings.HasPrefix(err.Error(), "connection_changed:") {
		t.Fatalf("stale namespace selection: %v", err)
	}
}

func TestResourceScopeFailureAfterConnectionChange(t *testing.T) {
	for _, verb := range []string{"get", "list"} {
		t.Run(verb, func(t *testing.T) {
			if err := k8s.InitTestResourceCache(fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "read-a"}})); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(k8s.ResetTestState)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				once.Do(func() { close(entered); <-release })
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(&authorizationv1.SubjectAccessReview{Status: authorizationv1.SubjectAccessReviewStatus{Allowed: true}})
			}))
			defer api.Close()
			client, err := kubernetes.NewForConfig(&rest.Config{Host: api.URL})
			if err != nil {
				t.Fatal(err)
			}
			previous := k8s.SetTestClient(client)
			defer k8s.SetTestClient(previous)
			ctx := pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: "switching-reader-" + verb})
			result := make(chan error, 1)
			go func() {
				var err error
				if verb == "get" {
					_, _, err = handleGetResource(ctx, nil, getResourceInput{Kind: "services", Namespace: "read-a", Name: "api", Context: "none"})
				} else {
					_, _, err = handleListResources(ctx, nil, listResourcesInput{Kind: "services", Namespace: "read-a", Context: "none"})
				}
				result <- err
			}()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				close(release)
				t.Fatal("authorization did not start")
			}
			k8s.ResetResourceCache()
			err = k8s.InitTestResourceCache(fake.NewClientset())
			close(release)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-result:
				if err == nil || !strings.HasPrefix(err.Error(), "connection_changed:") {
					t.Fatalf("connection change: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("request did not finish")
			}
		})
	}
}

func TestBoundMCPToolReadsOnlyBoundConnection(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	oldStatus := k8s.GetConnectionStatus()
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(oldStatus) })

	widgetGVR := schema.GroupVersionResource{Group: "example.test", Version: "v1", Resource: "widgets"}
	clusterWidgetGVR := schema.GroupVersionResource{Group: "example.test", Version: "v1", Resource: "clusterwidgets"}
	podMetricsGVR := schema.GroupVersionResource{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "pods"}
	listKinds := map[schema.GroupVersionResource]string{
		widgetGVR:        "WidgetList",
		clusterWidgetGVR: "ClusterWidgetList",
		podMetricsGVR:    "PodMetricsList",
	}
	makeWidget := func(name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "example.test/v1",
			"kind":       "Widget",
			"metadata":   map[string]any{"name": name, "namespace": "default"},
		}}
	}
	makeClusterWidget := func(name, ns string) *unstructured.Unstructured {
		meta := map[string]any{"name": name}
		if ns != "" {
			meta["namespace"] = ns
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "example.test/v1",
			"kind":       "ClusterWidget",
			"metadata":   meta,
		}}
	}
	makePodMetrics := func(name, cpu string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "metrics.k8s.io/v1beta1",
			"kind":       "PodMetrics",
			"metadata":   map[string]any{"name": name, "namespace": "default"},
			"containers": []any{map[string]any{"name": "app", "usage": map[string]any{"cpu": cpu, "memory": "10Mi"}}},
		}}
	}
	installCluster := func(ctxName, podName, widgetName, clusterWidgetName, podACPU string, clusterWidgetNamespaced bool) *k8s.Connection {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}}
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: podName, Namespace: "default"}}
		cwNS := ""
		if clusterWidgetNamespaced {
			cwNS = "default"
		}
		resources := []k8s.APIResource{
			{
				Group: widgetGVR.Group, Version: widgetGVR.Version, Name: widgetGVR.Resource, Kind: "Widget",
				Namespaced: true, Verbs: metav1.Verbs{"get", "list", "watch"},
			},
			{
				Group: clusterWidgetGVR.Group, Version: clusterWidgetGVR.Version, Name: clusterWidgetGVR.Resource, Kind: "ClusterWidget",
				Namespaced: clusterWidgetNamespaced, Verbs: metav1.Verbs{"get", "list", "watch"},
			},
			{
				Group: podMetricsGVR.Group, Version: podMetricsGVR.Version, Name: podMetricsGVR.Resource, Kind: "PodMetrics",
				Namespaced: true, Verbs: metav1.Verbs{"get", "list"},
			},
		}
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, makeWidget(widgetName), makeClusterWidget(clusterWidgetName, cwNS))
		if _, err := dyn.Resource(podMetricsGVR).Namespace("default").Create(context.Background(), makePodMetrics("pod-a", podACPU), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		k8s.InstallTestConnection(ctxName, nil, nil, dyn)
		if err := k8s.InitTestResourceCache(fake.NewClientset(ns, pod)); err != nil {
			t.Fatal(err)
		}
		if err := k8s.InitTestDynamicResourceCache(dyn, resources); err != nil {
			t.Fatal(err)
		}
		conn := k8s.Current()
		t.Cleanup(func() { k8s.CloseTestConnectionCaches(conn) })
		return conn
	}

	// ClusterWidget is cluster-scoped on A and namespaced on installed B so
	// installed-discovery ClassifyKindScope disagrees with A's discovery.
	connA := installCluster("cluster-a", "pod-a", "widget-a", "cwidget-a", "111m", false)
	connB := installCluster("cluster-b", "pod-b", "widget-b", "cwidget-b", "999m", true)
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "cluster-b"})

	if connA == connB || connA.ResourceCache() == connB.ResourceCache() || connA.DynamicResourceCache() == connB.DynamicResourceCache() {
		t.Fatal("fixture did not install distinct caches for cluster A and cluster B")
	}

	ctx := k8s.WithConnection(context.Background(), connA)

	listRes, _, err := handleListResources(ctx, nil, listResourcesInput{Kind: "pods", Namespace: "default"})
	if err != nil {
		t.Fatalf("list pods bound to A: %v", err)
	}
	listText := extractText(t, listRes)
	if !strings.Contains(listText, `"pod-a"`) || strings.Contains(listText, `"pod-b"`) {
		t.Fatalf("list pods bound to A = %s, want only pod-a", listText)
	}

	getRes, _, err := handleGetResource(ctx, nil, getResourceInput{Kind: "pods", Namespace: "default", Name: "pod-a"})
	if err != nil {
		t.Fatalf("get pod-a bound to A: %v", err)
	}
	if text := extractText(t, getRes); !strings.Contains(text, `"pod-a"`) {
		t.Fatalf("get pod-a bound to A = %s, want pod-a", text)
	}
	extras := map[string]any{}
	attachResourceExtras(ctx, connA.ResourceCache(), extras, map[string]bool{"metrics": true}, "pods", "", "default", "pod-a", "", "")
	if metrics, ok := extras["metrics"].(*k8s.PodMetrics); !ok || len(metrics.Containers) != 1 || metrics.Containers[0].Usage.CPU != "111m" {
		t.Fatalf("pod-a metrics bound to A = %#v (err=%v), want A's metrics (111m), not B's (999m)", extras["metrics"], extras["metricsError"])
	}
	if _, _, err := handleGetResource(ctx, nil, getResourceInput{Kind: "pods", Namespace: "default", Name: "pod-b"}); err == nil || !strings.HasPrefix(err.Error(), "object_not_found:") {
		t.Fatalf("get pod-b bound to A = %v, want object_not_found", err)
	}

	dynListRes, _, err := handleListResources(ctx, nil, listResourcesInput{Kind: "widgets", Group: "example.test", Namespace: "default"})
	if err != nil {
		t.Fatalf("list widgets bound to A: %v", err)
	}
	dynListText := extractText(t, dynListRes)
	if !strings.Contains(dynListText, `"widget-a"`) || strings.Contains(dynListText, `"widget-b"`) {
		t.Fatalf("list widgets bound to A = %s, want only widget-a", dynListText)
	}

	dynGetRes, _, err := handleGetResource(ctx, nil, getResourceInput{Kind: "widgets", Group: "example.test", Namespace: "default", Name: "widget-a"})
	if err != nil {
		t.Fatalf("get widget-a bound to A: %v", err)
	}
	if text := extractText(t, dynGetRes); !strings.Contains(text, `"widget-a"`) {
		t.Fatalf("get widget-a bound to A = %s, want widget-a", text)
	}
	if _, _, err := handleGetResource(ctx, nil, getResourceInput{Kind: "widgets", Group: "example.test", Namespace: "default", Name: "widget-b"}); err == nil || !strings.HasPrefix(err.Error(), "object_not_found:") {
		t.Fatalf("get widget-b bound to A = %v, want object_not_found", err)
	}

	cwListRes, _, err := handleListResources(ctx, nil, listResourcesInput{Kind: "clusterwidgets", Group: "example.test"})
	if err != nil {
		t.Fatalf("list clusterwidgets bound to A: %v", err)
	}
	cwListText := extractText(t, cwListRes)
	if !strings.Contains(cwListText, `"cwidget-a"`) || strings.Contains(cwListText, `"cwidget-b"`) {
		t.Fatalf("list clusterwidgets bound to A = %s, want only cwidget-a", cwListText)
	}

	// Empty namespace succeeds only when scope comes from A's discovery (cluster-scoped),
	// not installed B's discovery (namespaced, which would require a namespace).
	cwGetRes, _, err := handleGetResource(ctx, nil, getResourceInput{Kind: "clusterwidgets", Group: "example.test", Name: "cwidget-a"})
	if err != nil {
		t.Fatalf("get cwidget-a bound to A: %v", err)
	}
	if text := extractText(t, cwGetRes); !strings.Contains(text, `"cwidget-a"`) {
		t.Fatalf("get cwidget-a bound to A = %s, want cwidget-a", text)
	}

	// Cluster-scoped SAR must also follow A's discovery rather than installed B's.
	userCtx := pkgauth.ContextWithUser(ctx, &pkgauth.User{Username: "bound-cluster-reader"})
	perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"default"}}
	perms.SetCanI("get", "example.test", "clusterwidgets", "", false)
	k8s.PermissionCacheFor(userCtx, getPermCache()).Set("bound-cluster-reader", nil, perms)
	if _, _, err := handleGetResource(userCtx, nil, getResourceInput{Kind: "clusterwidgets", Group: "example.test", Name: "cwidget-a"}); err == nil || !strings.HasPrefix(err.Error(), "user_forbidden:") {
		t.Fatalf("get cwidget-a denied on A = %v, want user_forbidden", err)
	}
}

func TestBoundMCPToolRejectsRetiredBoundCachesMidRead(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	oldStatus := k8s.GetConnectionStatus()
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(oldStatus) })

	crdGVR := schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
	listKinds := map[schema.GroupVersionResource]string{crdGVR: "CustomResourceDefinitionList"}
	resources := []k8s.APIResource{{
		Group: crdGVR.Group, Version: crdGVR.Version, Name: crdGVR.Resource, Kind: "CustomResourceDefinition",
		Namespaced: false, Verbs: metav1.Verbs{"get", "list", "watch"},
	}}

	dynA := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)
	k8s.InstallTestConnection("cluster-a", nil, nil, dynA)
	if err := k8s.InitTestResourceCache(fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}})); err != nil {
		t.Fatal(err)
	}
	if err := k8s.InitTestDynamicResourceCache(dynA, resources); err != nil {
		t.Fatal(err)
	}
	connA := k8s.Current()
	t.Cleanup(func() { k8s.CloseTestConnectionCaches(connA) })

	var retiredMidRead atomic.Bool
	dynA.PrependReactor("get", "customresourcedefinitions", func(ktesting.Action) (bool, runtime.Object, error) {
		k8s.CloseTestConnectionCaches(connA)
		retiredMidRead.Store(true)
		return false, nil, nil
	})

	dynB := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)
	k8s.InstallTestConnection("cluster-b", nil, nil, dynB)
	if err := k8s.InitTestResourceCache(fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}})); err != nil {
		t.Fatal(err)
	}
	if err := k8s.InitTestDynamicResourceCache(dynB, resources); err != nil {
		t.Fatal(err)
	}
	connB := k8s.Current()
	t.Cleanup(func() { k8s.CloseTestConnectionCaches(connB) })
	var bGets atomic.Int32
	dynB.PrependReactor("get", "*", func(ktesting.Action) (bool, runtime.Object, error) {
		bGets.Add(1)
		return false, nil, nil
	})
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "cluster-b"})

	ctx := k8s.WithConnection(context.Background(), connA)
	_, _, err := handleGetResource(ctx, nil, getResourceInput{
		Kind:    "customresourcedefinitions",
		Group:   "apiextensions.k8s.io",
		Name:    "missing.example.test",
		Context: "none",
	})
	if err == nil || !strings.HasPrefix(err.Error(), "connection_changed:") || isObjectNotFound(err) {
		t.Fatalf("retiring bound connection A mid-read = %v, want connection_changed (not object_not_found)", err)
	}
	if !retiredMidRead.Load() {
		t.Fatal("the read never reached connection A's GET, so the retirement path was not exercised")
	}
	if got := bGets.Load(); got != 0 {
		t.Fatalf("connection B received %d GETs from a read bound to A", got)
	}
	if connB.ResourceCache() == nil || connB.DynamicResourceCache() == nil {
		t.Fatal("retiring connection A unexpectedly detached installed connection B's caches")
	}
}
