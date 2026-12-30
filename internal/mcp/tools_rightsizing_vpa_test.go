package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/readreason"
)

var vpaTestGVR = schema.GroupVersionResource{Group: vpaGroup, Version: "v1", Resource: "verticalpodautoscalers"}

func testVPA(namespace, name, mode string, targetRef map[string]any, recommendations ...any) *unstructured.Unstructured {
	spec := map[string]any{"targetRef": targetRef}
	if mode != "" {
		spec["updatePolicy"] = map[string]any{"updateMode": mode}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": vpaGroup + "/v1", "kind": vpaKind,
		"metadata": map[string]any{"namespace": namespace, "name": name},
		"spec":     spec,
		"status":   map[string]any{"recommendation": map[string]any{"containerRecommendations": recommendations}},
	}}
}

func deploymentRef(name string) map[string]any {
	return map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": name}
}

func recommends(container string, target map[string]any) map[string]any {
	return map[string]any{"containerName": container, "target": target}
}

// setupVPAs serves vpas; collected, when set, is the namespaces Radar's own
// identity may list them in.
func setupVPAs(t *testing.T, collected []string, vpas ...*unstructured.Unstructured) {
	t.Helper()
	if err := k8s.InitTestResourceCache(fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shop"}}, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "blog"}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop"}, Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}}},
		}},
	)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	t.Cleanup(k8s.SetTestPermissionResult(&k8s.PermissionCheckResult{Perms: &k8s.ResourcePermissions{}, ScopeCandidates: collected}))
	objects := make([]runtime.Object, 0, len(vpas))
	for _, vpa := range vpas {
		objects = append(objects, vpa)
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{vpaTestGVR: vpaKind + "List"}, objects...)
	if collected != nil {
		dyn.PrependReactor("list", vpaTestGVR.Resource, func(action ktesting.Action) (bool, runtime.Object, error) {
			if ns := action.GetNamespace(); !slices.Contains(collected, ns) {
				return true, nil, collectorRefusal(vpaTestGVR.GroupResource(), "list", ns)
			}
			return false, nil, nil
		})
	}
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{{Group: vpaGroup, Version: "v1", Kind: vpaKind, Name: vpaTestGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
}

func sizedWorkload(kind, namespace, name string, containers ...string) rightsizingWorkloadDTO {
	workload := rightsizingWorkloadDTO{Kind: kind, Namespace: namespace, Name: name}
	for _, container := range containers {
		workload.Rows = append(workload.Rows, rightsizingRowDTO{Container: container, Resource: "cpu"}, rightsizingRowDTO{Container: container, Resource: "memory"})
	}
	return workload
}

func TestRightsizingShowsTheVPATarget(t *testing.T) {
	setupVPAs(t, nil,
		testVPA("shop", "web-vpa", "Off", deploymentRef("web"), recommends("app", map[string]any{"cpu": "12m", "memory": "262144k"}), recommends("whole", map[string]any{"cpu": int64(2)})),
		testVPA("shop", "db-vpa", "", map[string]any{"kind": "StatefulSet", "name": "db"}),
		testVPA("shop", "b", "Off", deploymentRef("busy"), recommends("app", map[string]any{"cpu": "1"})),
		testVPA("shop", "a", "Recreate", deploymentRef("busy"), recommends("app", map[string]any{"cpu": "2"})),
		testVPA("shop", "custom", "Off", map[string]any{"apiVersion": "apps.example.test/v1", "kind": "Deployment", "name": "plain"}, recommends("app", map[string]any{"cpu": "3"})),
	)
	out := rightsizingResponse{Workloads: []rightsizingWorkloadDTO{
		sizedWorkload("Deployment", "shop", "web", "app", "whole", "sidecar"),
		sizedWorkload("Deployment", "blog", "web", "app"),
		sizedWorkload("StatefulSet", "shop", "db", "app"),
		sizedWorkload("Deployment", "shop", "busy", "app"),
		sizedWorkload("Deployment", "shop", "plain", "app"),
	}}
	attachRightsizingVPAs(context.Background(), &out)

	want := []string{
		`"vpas":[{"name":"web-vpa","updateMode":"Off","canSetPodRequests":false}] targets=12m,250Mi,2.00,,,`,
		` targets=,`,
		`"vpas":[{"name":"db-vpa","canSetPodRequests":true}] targets=,`,
		`"vpas":[{"name":"a","updateMode":"Recreate","canSetPodRequests":true},{"name":"b","updateMode":"Off","canSetPodRequests":false}] targets=,`,
		` targets=,`,
	}
	for i, workload := range out.Workloads {
		got := ""
		if workload.VPAs != nil {
			raw, _ := json.Marshal(workload.VPAs)
			got = `"vpas":` + string(raw)
		}
		targets := make([]string, len(workload.Rows))
		for j, row := range workload.Rows {
			targets[j] = row.VPATarget
		}
		if got += " targets=" + strings.Join(targets, ","); got != want[i] || workload.VPAGap != nil {
			t.Errorf("%s/%s:\n got %s gap=%+v\nwant %s", workload.Namespace, workload.Name, got, workload.VPAGap, want[i])
		}
	}
	guidance := strings.Join(out.Guidance, "\n")
	if !strings.Contains(guidance, "second opinion") || !strings.Contains(guidance, "canSetPodRequests=true") || strings.Contains(guidance, "vpaGap") {
		t.Errorf("guidance = %s", guidance)
	}

	recommendOnly := rightsizingResponse{Workloads: []rightsizingWorkloadDTO{sizedWorkload("Deployment", "shop", "web", "app")}}
	attachRightsizingVPAs(context.Background(), &recommendOnly)
	if guidance := strings.Join(recommendOnly.Guidance, "\n"); strings.Contains(guidance, "canSetPodRequests=true") {
		t.Errorf("a VPA in mode Off must not warn about Pods: %s", guidance)
	}
}

func TestRightsizingSaysWhereVPAsWereNotRead(t *testing.T) {
	vpas := []*unstructured.Unstructured{testVPA("shop", "web-vpa", "Off", deploymentRef("web")), testVPA("blog", "hidden-vpa", "Off", deploymentRef("web"))}
	for _, tc := range []struct {
		name      string
		collected []string
		allowed   bool
		blog      readreason.Code
	}{
		{name: "caller denied in one namespace", blog: readreason.UserForbidden},
		{name: "Radar doesn't collect one namespace", collected: []string{"shop"}, allowed: true, blog: readreason.RadarForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupVPAs(t, tc.collected, vpas...)
			ctx := withTestUserPerms(t, "vpa-reader", nil, []string{"shop", "blog"})
			perms := getPermCache().Get("vpa-reader", nil)
			perms.SetCanI("list", vpaGroup, vpaTestGVR.Resource, "", false)
			perms.SetCanI("list", vpaGroup, vpaTestGVR.Resource, "shop", true)
			perms.SetCanI("list", vpaGroup, vpaTestGVR.Resource, "blog", tc.allowed)

			out := rightsizingResponse{Workloads: []rightsizingWorkloadDTO{sizedWorkload("Deployment", "shop", "web", "app"), sizedWorkload("Deployment", "blog", "web", "app")}}
			attachRightsizingVPAs(ctx, &out)
			if shop := out.Workloads[0]; len(shop.VPAs) != 1 || shop.VPAGap != nil {
				t.Errorf("shop: vpas=%+v gap=%+v", shop.VPAs, shop.VPAGap)
			}
			if blog := out.Workloads[1]; len(blog.VPAs) != 0 || blog.VPAGap == nil || blog.VPAGap.Code != tc.blog {
				t.Errorf("blog: vpas=%+v gap=%+v, want %s", blog.VPAs, blog.VPAGap, tc.blog)
			}
			if raw, _ := json.Marshal(out); strings.Contains(string(raw), "hidden-vpa") || !strings.Contains(string(raw), `"action":`) {
				t.Errorf("wire = %s", raw)
			}
			if !strings.Contains(strings.Join(out.Guidance, "\n"), "may still target it") {
				t.Errorf("guidance = %v", out.Guidance)
			}
		})
	}
}

// No VPA CRD means no VPAs. Discovery that failed or never started can't say that.
func TestRightsizingSeparatesNoVPACRDFromUnknownDiscovery(t *testing.T) {
	attach := func() rightsizingResponse {
		out := rightsizingResponse{Workloads: []rightsizingWorkloadDTO{sizedWorkload("Deployment", "shop", "web", "app")}}
		attachRightsizingVPAs(context.Background(), &out)
		return out
	}
	setupFakeCacheForFilterTests(t)
	if gap := attach().Workloads[0].VPAGap; gap == nil || gap.Code != readreason.ReadError {
		t.Errorf("no discovery: gap=%+v", gap)
	}
	for _, broken := range []bool{false, true} {
		fd := fake.NewClientset().Discovery().(*fakediscovery.FakeDiscovery)
		fd.Resources = []*metav1.APIResourceList{{GroupVersion: "example.test/v1", APIResources: []metav1.APIResource{{Name: "widgets", Kind: "Widget", Namespaced: true, Verbs: metav1.Verbs{"get", "list", "watch"}}}}}
		if broken {
			fd.PrependReactor("get", "resource", func(ktesting.Action) (bool, runtime.Object, error) {
				return true, nil, &discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{{Group: vpaGroup, Version: "v1"}: apierrors.NewServiceUnavailable("down")}}
			})
		}
		restore, err := k8s.SetTestResourceDiscovery(fd)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(restore)
		out := attach()
		if gap := out.Workloads[0].VPAGap; (gap != nil) != broken || broken && gap.Code != readreason.ReadError || !broken && len(out.Guidance) != 0 {
			t.Errorf("broken discovery %v: gap=%+v guidance=%v", broken, gap, out.Guidance)
		}
	}
}

func TestRightsizingFindsVPAsInstalledSinceDiscovery(t *testing.T) {
	setupVPAs(t, nil, testVPA("shop", "web-vpa", "Off", deploymentRef("web")))
	fd := fake.NewClientset().Discovery().(*fakediscovery.FakeDiscovery)
	restore, err := k8s.SetTestResourceDiscovery(fd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	fd.Resources = []*metav1.APIResourceList{{GroupVersion: vpaGroup + "/v1", APIResources: []metav1.APIResource{{Name: vpaTestGVR.Resource, Kind: vpaKind, Namespaced: true, Verbs: metav1.Verbs{"get", "list", "watch"}}}}}
	out := rightsizingResponse{Workloads: []rightsizingWorkloadDTO{sizedWorkload("Deployment", "shop", "web", "app")}}
	attachRightsizingVPAs(context.Background(), &out)
	if web := out.Workloads[0]; len(web.VPAs) != 1 || web.VPAGap != nil {
		t.Errorf("vpas=%+v gap=%+v", web.VPAs, web.VPAGap)
	}
}

func TestRightsizingDoesNotWaitForSlowDiscovery(t *testing.T) {
	setupVPAs(t, nil)
	fd := fake.NewClientset().Discovery().(*fakediscovery.FakeDiscovery)
	restore, err := k8s.SetTestResourceDiscovery(fd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	fd.PrependReactor("get", "*", func(ktesting.Action) (bool, runtime.Object, error) {
		once.Do(func() { close(started) })
		<-release
		return false, nil, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := rightsizingResponse{Workloads: []rightsizingWorkloadDTO{sizedWorkload("Deployment", "shop", "web", "app")}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		attachRightsizingVPAs(ctx, &out)
	}()
	<-started
	cancel()
	select {
	case <-done:
		close(release)
	case <-time.After(2 * time.Second):
		close(release)
		<-done
		t.Fatal("the answer waited for discovery past its deadline")
	}
	if gap := out.Workloads[0].VPAGap; gap == nil || gap.Code != readreason.ReadError {
		t.Errorf("gap=%+v", gap)
	}
}

func TestRightsizingSaysVPAsWereNotReadInTime(t *testing.T) {
	setupVPAs(t, nil, testVPA("shop", "web-vpa", "Off", deploymentRef("web")))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out := rightsizingResponse{Workloads: []rightsizingWorkloadDTO{sizedWorkload("Deployment", "shop", "web", "app")}}
	attachRightsizingVPAs(ctx, &out)
	if gap := out.Workloads[0].VPAGap; gap == nil || gap.Code != readreason.ReadError {
		t.Errorf("gap=%+v", gap)
	}
}

func TestGetRightsizingAttachesVPAsInEveryScope(t *testing.T) {
	setupVPAs(t, nil, testVPA("shop", "web-vpa", "Off", deploymentRef("web"), recommends("app", map[string]any{"cpu": "12m"})))
	prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/query_range") {
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[]}}`))
			return
		}
		// One unlabelled series of each metric the scan needs to start; its rows need no usage.
		series := make([]string, 0, 4)
		for _, metric := range []string{"kube_pod_owner", "kube_replicaset_owner", "container_cpu_usage_seconds_total", "container_memory_working_set_bytes"} {
			series = append(series, fmt.Sprintf(`{"metric":{"radar_metric":%q},"value":[%d,"1"]}`, metric, time.Now().Unix()))
		}
		_, _ = fmt.Fprintf(w, `{"status":"success","data":{"resultType":"vector","result":[%s]}}`, strings.Join(series, ","))
	}))
	t.Cleanup(prom.Close)
	installTestMetrics(t, prom.URL)
	for _, input := range []getRightsizingInput{
		{Scope: "workload", Kind: "deployment", Namespace: "shop", Name: "web"},
		{Scope: "namespace", Namespace: "shop", IncludeAll: true},
		{Scope: "cluster", IncludeAll: true},
	} {
		result, _, err := handleGetRightsizing(context.Background(), nil, input)
		if err != nil {
			t.Fatalf("%s: %v", input.Scope, err)
		}
		if text := toolResultText(t, result); !strings.Contains(text, `"name":"web-vpa"`) || !strings.Contains(text, `"vpaTarget":"12m"`) {
			t.Errorf("%s: %s", input.Scope, text)
		}
	}
}
