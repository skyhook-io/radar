package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/investigation"
	"github.com/skyhook-io/radar/pkg/investigation/scaleverify"
)

// Exercise the actual tool serializers. A change in a field name or omission
// rule must not silently turn every supported local check into inconclusive.
func TestScaleVerificationToolResults(t *testing.T) {
	t.Run("serving", func(t *testing.T) { checkScaleToolResults(t, 1) })
	t.Run("scaled to zero", func(t *testing.T) { checkScaleToolResults(t, 0) })
}

func checkScaleToolResults(t *testing.T, count int32) {
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop", UID: "uid-web", ResourceVersion: "13", Generation: 2},
		Spec:       appsv1.DeploymentSpec{Replicas: &count, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}},
		Status:     appsv1.DeploymentStatus{ObservedGeneration: 2, Replicas: count, UpdatedReplicas: count, AvailableReplicas: count, ReadyReplicas: count},
	}
	objects := fixtureNamespaces(deploy)
	if count > 0 {
		rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{
			Name: "rs", Namespace: "shop", UID: "uid-rs",
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(deploy, appsv1.SchemeGroupVersion.WithKind("Deployment"))},
		}}
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
			Name: "web-1", Namespace: "shop", UID: "uid-pod",
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(rs, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))},
		}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}}}
		objects = append(objects, rs, pod)
	}
	if err := k8s.InitTestResourceCache(fake.NewSimpleClientset(objects...)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	n := int64(count)
	obj := deploymentObj("web", 2, 2, n, n, n, n)
	if err := unstructured.SetNestedField(obj.Object, n, "status", "readyReplicas"); err != nil {
		t.Fatal(err)
	}
	w := waitForInput{Kind: "Deployment", Group: "apps", Name: "web", Namespace: "shop", UID: "uid-web", Condition: "rollout"}
	wait, _, err := waitFor(t.Context(), waitDynamic(obj), w)
	if err != nil {
		t.Fatal(err)
	}
	g := getResourceInput{Kind: "Deployment", Group: "apps", Name: "web", Namespace: "shop", Include: "identity"}
	read, _, err := handleGetResource(t.Context(), nil, g)
	if err != nil {
		t.Fatal(err)
	}
	// Without CRD discovery the issues tool reports incomplete coverage.
	i := issuesInput{Namespace: "shop"}
	partial, _, err := handleIssuesTool(t.Context(), nil, i)
	if err != nil {
		t.Fatal(err)
	}
	if err := k8s.InitTestDynamicResourceCache(waitDynamic(), nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	discovered := make(chan struct{})
	dc := k8s.GetDynamicResourceCache()
	dc.OnCRDDiscoveryComplete(func() { close(discovered) })
	dc.DiscoverAllCRDs()
	select {
	case <-discovered:
	case <-time.After(5 * time.Second):
		t.Fatal("empty CRD discovery did not complete")
	}
	issues, _, err := handleIssuesTool(t.Context(), nil, i)
	if err != nil {
		t.Fatal(err)
	}

	v := scaleverify.Check{Namespace: "shop", Name: "web", Kind: "Deployment", Group: "apps", UID: "uid-web", Replicas: count, Since: time.Unix(1779999900, 0)}
	observe := func(tool string, input any, output, ref string) {
		t.Helper()
		args, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		v.Observe(tool, string(args), output, ref, true)
	}
	observe("wait_for", w, extractText(t, wait), "wait")
	observe("get_resource", g, extractText(t, read), "read")
	assess := func(ref string, want bool) {
		t.Helper()
		got := v.Assess([]investigation.EvidenceItem{
			{Status: investigation.Linked, Ref: "wait"},
			{Status: investigation.Linked, Ref: "read"},
			{Status: investigation.Linked, Ref: ref, Role: investigation.RoleSymptom},
		})
		if got.Supported != want {
			t.Fatalf("symptom %s: supported=%v, want %v, %s", ref, got.Supported, want, got.Inconclusive.Summary)
		}
	}
	observe("issues", i, extractText(t, partial), "partial")
	assess("partial", false)
	observe("issues", i, extractText(t, issues), "complete")
	assess("complete", true)
	g.Include, g.Context = "", "none"
	contextRead, _, err := handleGetResource(t.Context(), nil, g)
	if err != nil {
		t.Fatal(err)
	}
	observe("get_resource", g, extractText(t, contextRead), "context")
	assess("complete", true)
	if count == 0 {
		return
	}

	f := setupFakeProm(t)
	f.queryBody = `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"deployment":"web","namespace":"shop"},"value":[1780000000,"0"]}]}}`
	query := queryPrometheusInput{Query: `pending_requests{namespace="shop",deployment="web"}`}
	metric, _, err := handleQueryPrometheus(t.Context(), nil, query)
	if err != nil {
		t.Fatal(err)
	}
	observe("query_prometheus", query, extractText(t, metric), "metric")
	assess("metric", true)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/namespaces/shop/pods/web-1/log" || r.URL.Query().Get("timestamps") != "true" {
			t.Errorf("expected timestamped workload logs, got %s", r.URL)
		}
		_, _ = w.Write([]byte("2026-05-28T20:25:30.702Z queue drained\n"))
	}))
	t.Cleanup(server.Close)
	client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	previous := k8s.SetTestClient(client)
	t.Cleanup(func() { k8s.SetTestClient(previous) })
	l := getWorkloadLogsInput{Kind: "deployment", Namespace: "shop", Name: "web"}
	logs, _, err := handleGetWorkloadLogs(t.Context(), nil, l)
	if err != nil {
		t.Fatal(err)
	}
	observe("get_workload_logs", l, extractText(t, logs), "logs")
	assess("logs", true)
}
