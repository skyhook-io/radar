package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
)

func TestListPodsScoped_SentinelContract(t *testing.T) {
	client := fake.NewSimpleClientset(
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "ns1"}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "b", Namespace: "ns2"}},
	)
	f := informers.NewSharedInformerFactory(client, 0)
	informer := f.Core().V1().Pods()
	_ = informer.Informer()
	stop := make(chan struct{})
	defer close(stop)
	f.Start(stop)
	f.WaitForCacheSync(stop)
	lister := informer.Lister()

	if got := readscope.ListPodsScoped(lister, nil); len(got) != 2 {
		t.Errorf("nil scope = %d pods, want 2 (cluster-wide)", len(got))
	}
	if got := readscope.ListPodsScoped(lister, []string{}); len(got) != 0 {
		t.Errorf("empty scope = %d pods, want 0 (no namespace access)", len(got))
	}
	if got := readscope.ListPodsScoped(lister, []string{"ns1"}); len(got) != 1 {
		t.Errorf("ns1 scope = %d pods, want 1", len(got))
	}
	if got := readscope.ListPodsScoped(nil, nil); got != nil {
		t.Errorf("nil lister must yield nil")
	}
}

func TestComputeCapacityRequests_UsesAllocatableScheduledNonterminalPods(t *testing.T) {
	nodes := []*corev1.Node{{Status: corev1.NodeStatus{
		Capacity: corev1.ResourceList{
			corev1.ResourceCPU: mustQty(t, "8"), corev1.ResourceMemory: mustQty(t, "16Gi"),
		},
		Allocatable: corev1.ResourceList{
			corev1.ResourceCPU: mustQty(t, "4"), corev1.ResourceMemory: mustQty(t, "8Gi"),
		},
	}}}
	req := corev1.ResourceList{corev1.ResourceCPU: mustQty(t, "500m"), corev1.ResourceMemory: mustQty(t, "1Gi")}
	running := &corev1.Pod{
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
		Spec: corev1.PodSpec{
			NodeName:   "node-a",
			Containers: []corev1.Container{{Resources: corev1.ResourceRequirements{Requests: req}}},
		},
	}
	done := running.DeepCopy()
	done.Status.Phase = corev1.PodSucceeded
	pending := running.DeepCopy()
	pending.Spec.NodeName = ""
	pending.Status.Phase = corev1.PodPending

	cr := computeCapacityRequests(nodes, []*corev1.Pod{running, done, pending})
	if cr.cpuCapMillis != 4000 {
		t.Errorf("cpuCap = %d, want 4000 allocatable", cr.cpuCapMillis)
	}
	if cr.cpuReqMillis != 500 {
		t.Errorf("cpuReq = %d, want 500 (terminal and unassigned pods excluded)", cr.cpuReqMillis)
	}
}

func mustQty(t *testing.T, s string) resource.Quantity {
	t.Helper()
	q, err := resource.ParseQuantity(s)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return q
}

func TestBuildMetricSummaries_SubMiBAndSmallMemoryPercentages(t *testing.T) {
	t.Run("sub-MiB capacity does not divide by zero", func(t *testing.T) {
		cr := capacityRequests{
			memCapBytes: 512 * 1024,
			memReqBytes: 256 * 1024,
		}
		_, mem := buildMetricSummaries(cr, 0, 128*1024)
		if mem == nil {
			t.Fatal("expected non-nil memory summary")
		}
		if mem.CapacityMillis != 0 || mem.RequestsMillis != 0 || mem.UsageMillis != 0 {
			t.Errorf("MiB wire fields = %+v, want 0 MiB for sub-MiB quantities", mem)
		}
		if mem.RequestPercent != 50 {
			t.Errorf("requestPercent = %d, want 50", mem.RequestPercent)
		}
		if mem.UsagePercent != 25 {
			t.Errorf("usagePercent = %d, want 25", mem.UsagePercent)
		}
	})

	t.Run("byte percentages avoid MiB truncation skew", func(t *testing.T) {
		cr := capacityRequests{
			memCapBytes: 2 * 1024 * 1024,
			memReqBytes: 1536 * 1024,
		}
		_, mem := buildMetricSummaries(cr, 0, 512*1024) // 0.5 MiB
		if mem == nil {
			t.Fatal("expected non-nil memory summary")
		}
		if mem.CapacityMillis != 2 || mem.RequestsMillis != 1 || mem.UsageMillis != 0 {
			t.Errorf("MiB wire fields = %+v, want cap=2 req=1 use=0", mem)
		}
		if mem.RequestPercent != 75 {
			t.Errorf("requestPercent = %d, want 75", mem.RequestPercent)
		}
		if mem.UsagePercent != 25 {
			t.Errorf("usagePercent = %d, want 25", mem.UsagePercent)
		}
	})
}

func TestDashboardAndVitals_MetricsRequestsScope(t *testing.T) {
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		Status: corev1.NodeStatus{
			Allocatable: corev1.ResourceList{
				corev1.ResourceCPU:    mustQty(t, "4"),
				corev1.ResourceMemory: mustQty(t, "8Gi"),
			},
		},
	}
	pod := func(ns, name, cpu, mem string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning},
			Spec: corev1.PodSpec{
				NodeName: "node-1",
				Containers: []corev1.Container{{
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    mustQty(t, cpu),
							corev1.ResourceMemory: mustQty(t, mem),
						},
					},
				}},
			},
		}
	}

	client := fake.NewClientset(
		node,
		pod("istio-system", "istiod", "500m", "1Gi"),
		pod("team-a", "api", "1", "2Gi"),
		pod("team-b", "worker", "500m", "1Gi"),
	)
	t.Cleanup(func() {
		k8s.ResetResourceCache()
		if err := k8s.InitTestResourceCache(testFakeClient); err != nil {
			t.Fatal(err)
		}
	})
	k8s.ResetResourceCache()
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatal(err)
	}

	serveJSON := func(t *testing.T, srv *Server, path string, user *pkgauth.User) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if user != nil {
			req = req.WithContext(pkgauth.ContextWithUser(req.Context(), user))
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d: %s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.Bytes()
	}

	t.Run("cluster-wide omits requestsNamespaces", func(t *testing.T) {
		dashBytes := serveJSON(t, testServerSrv, "/api/dashboard", nil)
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(dashBytes, &raw); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw["metrics"]), "requestsNamespaces") {
			t.Errorf("cluster-wide dashboard metrics unexpectedly carried requestsNamespaces: %s", raw["metrics"])
		}
		var m DashboardMetrics
		if err := json.Unmarshal(raw["metrics"], &m); err != nil {
			t.Fatal(err)
		}
		if m.RequestsNamespaces != nil {
			t.Errorf("requestsNamespaces = %+v, want nil", m.RequestsNamespaces)
		}
		if m.CPU == nil || m.CPU.RequestsMillis != 2000 {
			t.Errorf("cpu = %+v, want requestsMillis 2000", m.CPU)
		}

		vitalsBytes := serveJSON(t, testServerSrv, "/api/vitals", nil)
		if strings.Contains(string(vitalsBytes), "requestsNamespaces") {
			t.Errorf("cluster-wide vitals unexpectedly carried requestsNamespaces: %s", vitalsBytes)
		}
	})

	t.Run("picked single namespace reports requestsNamespaces", func(t *testing.T) {
		var body DashboardResponse
		if err := json.Unmarshal(serveJSON(t, testServerSrv, "/api/dashboard?namespaces=istio-system", nil), &body); err != nil {
			t.Fatal(err)
		}
		if body.Metrics == nil || body.Metrics.RequestsNamespaces == nil {
			t.Fatalf("expected requestsNamespaces on narrowed dashboard metrics: %+v", body.Metrics)
		}
		if body.Metrics.RequestsNamespaces.Count != 1 || !slices.Equal(body.Metrics.RequestsNamespaces.Names, []string{"istio-system"}) {
			t.Errorf("dashboard requestsNamespaces = %+v, want {1 [istio-system]}", body.Metrics.RequestsNamespaces)
		}
		if body.Metrics.CPU == nil || body.Metrics.CPU.RequestsMillis != 500 || body.Metrics.CPU.CapacityMillis != 4000 {
			t.Errorf("dashboard cpu = %+v, want req=500 cap=4000", body.Metrics.CPU)
		}

		var vitals VitalsResponse
		if err := json.Unmarshal(serveJSON(t, testServerSrv, "/api/vitals?namespaces=istio-system", nil), &vitals); err != nil {
			t.Fatal(err)
		}
		if vitals.RequestsNamespaces == nil || vitals.RequestsNamespaces.Count != 1 || !slices.Equal(vitals.RequestsNamespaces.Names, []string{"istio-system"}) {
			t.Errorf("vitals requestsNamespaces = %+v, want {1 [istio-system]}", vitals.RequestsNamespaces)
		}
		if vitals.CPU == nil || vitals.CPU.RequestsMillis != 500 || vitals.CPU.CapacityMillis != 4000 {
			t.Errorf("vitals cpu = %+v, want req=500 cap=4000", vitals.CPU)
		}
	})

	t.Run("restricted user with no picker reports accessible namespaces", func(t *testing.T) {
		if testServerSrv.permCache == nil {
			testServerSrv.permCache = pkgauth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)
		}
		const username = "metrics-ns-operator"
		perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"team-b", "team-a"}}
		perms.SetCanI("list", "", "nodes", "", true)
		perms.SetCanI("list", "", "pods", "team-a", true)
		perms.SetCanI("list", "", "pods", "team-b", true)
		testServerSrv.seedUserPerms(username, nil, perms)
		user := &pkgauth.User{Username: username}

		var body DashboardResponse
		if err := json.Unmarshal(serveJSON(t, testServerSrv, "/api/dashboard", user), &body); err != nil {
			t.Fatal(err)
		}
		if body.Metrics == nil || body.Metrics.RequestsNamespaces == nil {
			t.Fatalf("expected requestsNamespaces for restricted user: %+v", body.Metrics)
		}
		if body.Metrics.RequestsNamespaces.Count != 2 || !slices.Equal(body.Metrics.RequestsNamespaces.Names, []string{"team-a", "team-b"}) {
			t.Errorf("dashboard requestsNamespaces = %+v, want {2 [team-a team-b]}", body.Metrics.RequestsNamespaces)
		}
		if body.Metrics.CPU == nil || body.Metrics.CPU.RequestsMillis != 1500 {
			t.Errorf("dashboard cpu = %+v, want req=1500", body.Metrics.CPU)
		}

		var vitals VitalsResponse
		if err := json.Unmarshal(serveJSON(t, testServerSrv, "/api/vitals", user), &vitals); err != nil {
			t.Fatal(err)
		}
		if vitals.RequestsNamespaces == nil || vitals.RequestsNamespaces.Count != 2 || !slices.Equal(vitals.RequestsNamespaces.Names, []string{"team-a", "team-b"}) {
			t.Errorf("vitals requestsNamespaces = %+v, want {2 [team-a team-b]}", vitals.RequestsNamespaces)
		}
		if vitals.CPU == nil || vitals.CPU.RequestsMillis != 1500 {
			t.Errorf("vitals cpu = %+v, want req=1500", vitals.CPU)
		}
	})

	t.Run("collector-scoped pods report collected namespaces", func(t *testing.T) {
		if err := k8s.InitScopedTestResourceCache(client, map[string]k8score.ResourceScope{
			k8score.Nodes: {Enabled: true},
			k8score.Pods:  {Enabled: true, Namespace: "istio-system"},
		}); err != nil {
			t.Fatal(err)
		}

		var body DashboardResponse
		if err := json.Unmarshal(serveJSON(t, testServerSrv, "/api/dashboard", nil), &body); err != nil {
			t.Fatal(err)
		}
		if body.Metrics == nil || body.Metrics.RequestsNamespaces == nil {
			t.Fatalf("expected requestsNamespaces for collector-scoped pods: %+v", body.Metrics)
		}
		if body.Metrics.RequestsNamespaces.Count != 1 || !slices.Equal(body.Metrics.RequestsNamespaces.Names, []string{"istio-system"}) {
			t.Errorf("requestsNamespaces = %+v, want {1 [istio-system]}", body.Metrics.RequestsNamespaces)
		}

		var uncollected DashboardResponse
		if err := json.Unmarshal(serveJSON(t, testServerSrv, "/api/dashboard?namespaces=team-a", nil), &uncollected); err != nil {
			t.Fatal(err)
		}
		if uncollected.Metrics == nil || uncollected.Metrics.RequestsNamespaces == nil || uncollected.Metrics.RequestsNamespaces.Count != 0 {
			t.Errorf("uncollected pick requestsNamespaces = %+v, want count=0", uncollected.Metrics)
		}

		// Seeing every namespace and listing Nodes, but not Pods: vitals reads
		// no Pods, so it must name no namespace, not the ones Radar collects.
		if testServerSrv.permCache == nil {
			testServerSrv.permCache = pkgauth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)
		}
		const username = "metrics-nodes-only"
		perms := &pkgauth.UserPermissions{}
		perms.SetCanI("list", "", "nodes", "", true)
		perms.SetCanI("list", "", "pods", "", false)
		testServerSrv.seedUserPerms(username, nil, perms)
		var vitals VitalsResponse
		if err := json.Unmarshal(serveJSON(t, testServerSrv, "/api/vitals", &pkgauth.User{Username: username}), &vitals); err != nil {
			t.Fatal(err)
		}
		if vitals.RequestsNamespaces == nil || vitals.RequestsNamespaces.Count != 0 || len(vitals.RequestsNamespaces.Names) != 0 {
			t.Errorf("vitals requestsNamespaces for a caller without pod access = %+v, want count=0 and no names", vitals.RequestsNamespaces)
		}
	})
}

func TestDashboardAndVitals_SubMiBNodeMemoryDoesNotPanic(t *testing.T) {
	client := fake.NewClientset(
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "tiny-node"},
			Status: corev1.NodeStatus{
				Allocatable: corev1.ResourceList{
					corev1.ResourceCPU:    mustQty(t, "1"),
					corev1.ResourceMemory: mustQty(t, "512Ki"),
				},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "tiny-pod", Namespace: "default"},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning},
			Spec: corev1.PodSpec{
				NodeName: "tiny-node",
				Containers: []corev1.Container{{
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceMemory: mustQty(t, "256Ki"),
						},
					},
				}},
			},
		},
	)
	t.Cleanup(func() {
		k8s.ResetResourceCache()
		if err := k8s.InitTestResourceCache(testFakeClient); err != nil {
			t.Fatal(err)
		}
	})
	k8s.ResetResourceCache()
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatal(err)
	}

	dRec := httptest.NewRecorder()
	testServerSrv.Handler().ServeHTTP(dRec, httptest.NewRequest(http.MethodGet, "/api/dashboard", nil))
	if dRec.Code != http.StatusOK {
		t.Fatalf("dashboard status = %d: %s", dRec.Code, dRec.Body.String())
	}
	var dash DashboardResponse
	if err := json.Unmarshal(dRec.Body.Bytes(), &dash); err != nil {
		t.Fatal(err)
	}
	if dash.Metrics == nil || dash.Metrics.Memory == nil {
		t.Fatalf("expected memory metrics: %+v", dash.Metrics)
	}
	if dash.Metrics.Memory.RequestPercent != 50 || dash.Metrics.Memory.CapacityMillis != 0 {
		t.Errorf("dashboard memory = %+v, want requestPercent=50 capacityMillis=0", dash.Metrics.Memory)
	}

	vRec := httptest.NewRecorder()
	testServerSrv.handleVitals(vRec, httptest.NewRequest(http.MethodGet, "/api/vitals", nil))
	if vRec.Code != http.StatusOK {
		t.Fatalf("vitals status = %d: %s", vRec.Code, vRec.Body.String())
	}
	var vitals VitalsResponse
	if err := json.Unmarshal(vRec.Body.Bytes(), &vitals); err != nil {
		t.Fatal(err)
	}
	if vitals.Memory == nil || vitals.Memory.RequestPercent != 50 || vitals.Memory.CapacityMillis != 0 {
		t.Errorf("vitals memory = %+v, want requestPercent=50 capacityMillis=0", vitals.Memory)
	}
}
