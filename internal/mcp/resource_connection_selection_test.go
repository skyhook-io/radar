package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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
	listKinds := map[schema.GroupVersionResource]string{widgetGVR: "WidgetList"}
	resources := []k8s.APIResource{{
		Group: widgetGVR.Group, Version: widgetGVR.Version, Name: widgetGVR.Resource, Kind: "Widget",
		Namespaced: true, Verbs: metav1.Verbs{"get", "list", "watch"},
	}}
	makeWidget := func(name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "example.test/v1",
			"kind":       "Widget",
			"metadata":   map[string]any{"name": name, "namespace": "default"},
		}}
	}
	installCluster := func(ctxName, podName, widgetName string) *k8s.Connection {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}}
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: podName, Namespace: "default"}}
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, makeWidget(widgetName))
		k8s.InstallTestConnection(ctxName, nil, nil, dyn)
		if err := k8s.InitTestResourceCache(fake.NewClientset(ns, pod)); err != nil {
			t.Fatal(err)
		}
		if err := k8s.InitTestDynamicResourceCache(dyn, resources); err != nil {
			t.Fatal(err)
		}
		conn := k8s.Current()
		t.Cleanup(func() {
			if rc := conn.ResourceCache(); rc != nil {
				rc.Stop()
			}
			if dc := conn.DynamicResourceCache(); dc != nil {
				dc.Stop()
			}
		})
		return conn
	}

	connA := installCluster("cluster-a", "pod-a", "widget-a")
	connB := installCluster("cluster-b", "pod-b", "widget-b")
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
}
