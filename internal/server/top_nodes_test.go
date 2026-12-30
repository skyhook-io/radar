package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
)

func topNodesPod(namespace, name, node, cpu, memory string, phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec: corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{
			Requests: nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: cpu, corev1.ResourceMemory: memory}),
		}}}},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func topNodesClient() *fake.Clientset {
	allocatable := nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "4", corev1.ResourceMemory: "8Gi"})
	return fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "mine"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "hidden"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "busy"}, Status: corev1.NodeStatus{Allocatable: allocatable}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "idle"}, Status: corev1.NodeStatus{Allocatable: allocatable}},
		topNodesPod("mine", "a", "busy", "500m", "1Gi", corev1.PodRunning),
		topNodesPod("hidden", "b", "busy", "2", "3Gi", corev1.PodRunning),
		topNodesPod("hidden", "done", "busy", "1", "1Gi", corev1.PodSucceeded),
		topNodesPod("mine", "unscheduled", "", "1", "1Gi", corev1.PodPending),
	)
}

func getTopNodes(t *testing.T, srv *Server, username, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/metrics/top/nodes"+query, nil)
	if username != "" {
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: username}))
	}
	rr := httptest.NewRecorder()
	srv.handleTopNodes(rr, req)
	return rr
}

func decodeTopNodes(t *testing.T, rr *httptest.ResponseRecorder) (TopNodesResponse, map[string]topNode) {
	t.Helper()
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rr.Code, rr.Body)
	}
	var resp TopNodesResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v (body=%s)", err, rr.Body)
	}
	if err := resp.PodCoverage.Validate(); err != nil {
		t.Fatalf("podCoverage breaks resourceapi contract: %v (body=%s)", err, rr.Body)
	}
	rows := map[string]topNode{}
	for _, row := range resp.Nodes {
		rows[row.Name] = row
	}
	return resp, rows
}

func assertTopNode(t *testing.T, row topNode, pods int, cpuMilli, memory int64) {
	t.Helper()
	if row.PodCount == nil || row.CPURequest == nil || row.MemoryRequest == nil {
		t.Fatalf("%s: sums missing: %+v", row.Name, row)
	}
	if *row.PodCount != pods || *row.CPURequest != cpuMilli*nanocoresPerMillicore || *row.MemoryRequest != memory {
		t.Fatalf("%s: pods=%d cpu=%d memory=%d, want %d, %dm, %d", row.Name, *row.PodCount, *row.CPURequest, *row.MemoryRequest, pods, cpuMilli, memory)
	}
}

const gib = int64(1) << 30

func topNodesAuthServer(username string, namespaces []string, listNodes bool) *Server {
	srv := &Server{
		authConfig: auth.Config{Mode: "proxy"},
		permCache:  auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection),
	}
	perms := &auth.UserPermissions{AllowedNamespaces: namespaces}
	perms.SetCanI("list", "", "nodes", "", listNodes)
	srv.seedUserPerms(username, nil, perms)
	return srv
}

func TestTopNodes_RequestsAndPodCounts(t *testing.T) {
	useTestResourceCache(t, topNodesClient())

	t.Run("no auth: exact sums, with a real zero for an empty node and no usage sample", func(t *testing.T) {
		resp, rows := decodeTopNodes(t, getTopNodes(t, &Server{}, "", "?coverage=1"))
		if resp.Certainty != capacityapi.CertaintyExact {
			t.Fatalf("certainty = %q", resp.Certainty)
		}
		assertTopNode(t, rows["busy"], 2, 2500, 4*gib)
		assertTopNode(t, rows["idle"], 0, 0, 0)
		if rows["busy"].CPUAllocatable != 4000*nanocoresPerMillicore || rows["busy"].MemoryAllocatable != 8*gib {
			t.Fatalf("allocatable = %+v", rows["busy"])
		}
	})

	t.Run("the namespace filter does not narrow the sums", func(t *testing.T) {
		resp, rows := decodeTopNodes(t, getTopNodes(t, &Server{}, "", "?coverage=1&namespaces=mine"))
		if resp.Certainty != capacityapi.CertaintyExact {
			t.Fatalf("certainty = %q", resp.Certainty)
		}
		assertTopNode(t, rows["busy"], 2, 2500, 4*gib)
	})

	t.Run("limited user: only their Pods, as a lower bound", func(t *testing.T) {
		srv := topNodesAuthServer("bob", []string{"mine"}, true)
		resp, rows := decodeTopNodes(t, getTopNodes(t, srv, "bob", "?coverage=1"))
		if resp.Certainty != capacityapi.CertaintyLowerBound {
			t.Fatalf("certainty = %q", resp.Certainty)
		}
		assertTopNode(t, rows["busy"], 1, 500, gib)

		limit := maxSummedPods
		t.Cleanup(func() { maxSummedPods = limit })
		maxSummedPods = 2
		if resp, _ := decodeTopNodes(t, getTopNodes(t, srv, "bob", "?coverage=1")); resp.Certainty != capacityapi.CertaintyLowerBound {
			t.Fatalf("the limit counts Pods the user cannot read: %+v", resp)
		}

		var array []map[string]any
		if err := json.Unmarshal(getTopNodes(t, srv, "bob", "").Body.Bytes(), &array); err != nil {
			t.Fatal(err)
		}
		for _, row := range array {
			if row["name"] == "busy" && row["podCount"] != float64(1) {
				t.Fatalf("array row counts Pods the user cannot see: %v", row)
			}
			if _, has := row["cpuRequest"]; has {
				t.Fatalf("array row carries an unqualified request: %v", row)
			}
		}
	})

	t.Run("user with no namespaces: sums absent, not zero", func(t *testing.T) {
		srv := topNodesAuthServer("dave", []string{}, true)
		resp, rows := decodeTopNodes(t, getTopNodes(t, srv, "dave", "?coverage=1"))
		if resp.Certainty != capacityapi.CertaintyUnknown || len(resp.PodCoverage.Gaps) != 1 || resp.PodCoverage.Gaps[0].Code != readreason.UserNoNamespaceAccess {
			t.Fatalf("got %+v", resp)
		}
		if row := rows["busy"]; row.PodCount != nil || row.CPURequest != nil || row.MemoryRequest != nil || row.CPUAllocatable == 0 {
			t.Fatalf("row = %+v", row)
		}
	})

	t.Run("more Pods than one answer adds up: usage and the reason, no sums", func(t *testing.T) {
		stop, err := k8s.InitTestNodeMetrics("busy", "idle")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
		limit := maxSummedPods
		t.Cleanup(func() { maxSummedPods = limit })

		maxSummedPods = 4
		resp, rows := decodeTopNodes(t, getTopNodes(t, &Server{}, "", "?coverage=1"))
		if resp.Certainty != capacityapi.CertaintyExact {
			t.Fatalf("at the limit: certainty = %q", resp.Certainty)
		}
		assertTopNode(t, rows["busy"], 2, 2500, 4*gib)

		maxSummedPods = 3
		resp, rows = decodeTopNodes(t, getTopNodes(t, &Server{}, "", "?coverage=1"))
		if resp.Certainty != capacityapi.CertaintyUnknown || len(resp.PodCoverage.Gaps) != 1 || resp.PodCoverage.Gaps[0].Code != readreason.ListTooLarge {
			t.Fatalf("over the limit: %+v", resp)
		}
		if row := rows["busy"]; row.PodCount != nil || row.CPURequest != nil || row.MemoryRequest != nil || row.CPU == 0 || row.CPUAllocatable == 0 {
			t.Fatalf("over the limit: row = %+v", row)
		}

		pod := &corev1.Pod{Spec: corev1.PodSpec{NodeName: "busy"}}
		if _, ok := accountWithinLimit([]*corev1.Pod{pod, pod, pod}); !ok {
			t.Fatal("refused a list at the limit")
		}
		if sums, ok := accountWithinLimit([]*corev1.Pod{pod, pod, pod, pod}); ok || sums != nil {
			t.Fatal("added up a list over the limit")
		}
	})

	t.Run("user who cannot list nodes", func(t *testing.T) {
		srv := topNodesAuthServer("eve", nil, false)
		if rr := getTopNodes(t, srv, "eve", "?coverage=1"); rr.Code != http.StatusForbidden {
			t.Fatalf("status = %d, body=%s", rr.Code, rr.Body)
		}
	})
}

func TestTopResources_NodePodCountNeedsEveryPod(t *testing.T) {
	useTestResourceCache(t, topNodesClient())
	stop, err := k8s.InitTestNodeMetrics("busy", "idle")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	counts := func(srv *Server, username string) map[string]*int {
		req := httptest.NewRequest(http.MethodGet, "/api/metrics/top/resources?kind=nodes", nil)
		if username != "" {
			req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: username}))
		}
		rr := httptest.NewRecorder()
		srv.handleTopResources(rr, req)
		var resp k8s.TopMetricsResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil || len(resp.Items) != 2 {
			t.Fatalf("%q: err=%v body=%s", username, err, rr.Body)
		}
		out := map[string]*int{}
		for _, item := range resp.Items {
			out[item.Name] = item.PodCount
		}
		return out
	}

	for name, got := range map[string]map[string]*int{
		"no auth":         counts(&Server{}, ""),
		"every namespace": counts(topNodesAuthServer("ann", nil, true), "ann"),
	} {
		if got["busy"] == nil || *got["busy"] != 2 || got["idle"] == nil || *got["idle"] != 0 {
			t.Errorf("%s: podCounts = %v, want busy 2 and a stated 0 for idle", name, got)
		}
	}
	if got := counts(topNodesAuthServer("bob", []string{"mine"}, true), "bob"); got["busy"] != nil || got["idle"] != nil {
		t.Errorf("limited user got podCounts %v", got)
	}
}

func TestTopNodes_RadarScopedPods(t *testing.T) {
	client := topNodesClient()
	for _, tc := range []struct {
		name  string
		pods  k8score.ResourceScope
		check func(t *testing.T, resp TopNodesResponse, busy topNode)
	}{
		{"collected in one namespace", k8score.ResourceScope{Enabled: true, Namespace: "mine"}, func(t *testing.T, resp TopNodesResponse, busy topNode) {
			if resp.Certainty != capacityapi.CertaintyLowerBound {
				t.Fatalf("certainty = %q", resp.Certainty)
			}
			assertTopNode(t, busy, 1, 500, gib)
		}},
		{"not collected", k8score.ResourceScope{}, func(t *testing.T, resp TopNodesResponse, busy topNode) {
			if resp.Certainty != capacityapi.CertaintyUnknown || busy.PodCount != nil || busy.CPURequest != nil {
				t.Fatalf("certainty=%q row=%+v", resp.Certainty, busy)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useTestResourceCache(t, client)
			k8s.ResetResourceCache()
			scopes := map[string]k8score.ResourceScope{k8score.Nodes: {Enabled: true}, k8score.Pods: tc.pods}
			var err error
			if tc.pods.Namespace != "" {
				err = k8s.InitScopedTestResourceCacheNamespaces(client, scopes, map[string][]string{k8score.Pods: {tc.pods.Namespace}})
			} else {
				err = k8s.InitScopedTestResourceCache(client, scopes)
			}
			if err != nil {
				t.Fatal(err)
			}
			resp, rows := decodeTopNodes(t, getTopNodes(t, &Server{}, "", "?coverage=1"))
			tc.check(t, resp, rows["busy"])
		})
	}
}

func TestAccountScheduledByNodeMatchesSingleNode(t *testing.T) {
	pods := []*corev1.Pod{
		topNodesPod("a", "1", "n1", "333m", "100Mi", corev1.PodRunning),
		topNodesPod("a", "2", "n1", "1500m", "2Gi", corev1.PodPending),
		topNodesPod("a", "3", "n1", "1", "1Gi", corev1.PodFailed),
		topNodesPod("b", "4", "n2", "2", "3Gi", corev1.PodRunning),
	}
	list := func(cpu, memory string) corev1.ResourceList {
		return nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: cpu, corev1.ResourceMemory: memory})
	}
	always := corev1.ContainerRestartPolicyAlways
	nodes := []string{"n1", "n2"}
	for name, change := range map[string]func(*corev1.Pod){
		"status-equal": func(p *corev1.Pod) {
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "c", AllocatedResources: list("1", "1Gi"), Resources: &corev1.ResourceRequirements{Requests: list("1", "1Gi")}}}
		},
		"resizing-up": func(p *corev1.Pod) {
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "c", AllocatedResources: list("500m", "512Mi")}}
		},
		"resizing-down": func(p *corev1.Pod) {
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "c", Resources: &corev1.ResourceRequirements{Requests: list("3", "1Gi")}}}
		},
		"resize-infeasible": func(p *corev1.Pod) {
			p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodResizePending, Reason: corev1.PodReasonInfeasible}}
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "c", AllocatedResources: list("250m", "1Gi")}}
		},
		"init": func(p *corev1.Pod) {
			p.Spec.InitContainers = []corev1.Container{{Name: "i", Resources: corev1.ResourceRequirements{Requests: list("4", "1Mi")}}}
		},
		"sidecar": func(p *corev1.Pod) {
			p.Spec.InitContainers = []corev1.Container{{Name: "s", RestartPolicy: &always, Resources: corev1.ResourceRequirements{Requests: list("100m", "64Mi")}}}
		},
		"overhead":  func(p *corev1.Pod) { p.Spec.Overhead = list("250m", "120Mi") },
		"pod-level": func(p *corev1.Pod) { p.Spec.Resources = &corev1.ResourceRequirements{Requests: list("5", "6Gi")} },
		"device-claim": func(p *corev1.Pod) {
			quantity := resource.MustParse("2")
			p.Status.NodeAllocatableResourceClaimStatuses = []corev1.NodeAllocatableResourceClaimStatus{{
				ResourceClaimName: "claim",
				Mapping:           []corev1.NodeAllocatableMappedResources{{Name: corev1.ResourceCPU, Quantity: &quantity}},
			}}
		},
		"no-requests": func(p *corev1.Pod) {
			p.Spec.Containers[0].Resources = corev1.ResourceRequirements{}
		},
	} {
		pod := topNodesPod("c", name, name, "1", "1Gi", corev1.PodRunning)
		change(pod)
		pods, nodes = append(pods, pod), append(nodes, name)
	}
	byNode := capacity.AccountScheduledByNode(pods)
	for _, node := range nodes {
		want, _ := capacity.AccountNodeScheduledRequests(node, pods)
		got := byNode[node]
		if got.CPU.Cmp(want[corev1.ResourceCPU]) != 0 || got.Memory.Cmp(want[corev1.ResourceMemory]) != 0 || resource.NewQuantity(int64(got.Pods), resource.DecimalSI).Cmp(want[corev1.ResourcePods]) != 0 {
			t.Errorf("%s: bulk = %+v, single = %v", node, got, want)
		}
	}
	if len(byNode) != len(nodes) {
		t.Errorf("nodes = %d, want %d", len(byNode), len(nodes))
	}
}

func BenchmarkAccountScheduledByNode(b *testing.B) {
	for _, size := range []struct{ nodes, pods int }{{1000, 10_000}, {5000, 50_000}} {
		pods := make([]*corev1.Pod, size.pods)
		for i := range pods {
			pods[i] = topNodesPod("ns", fmt.Sprint(i), fmt.Sprintf("node-%d", i%size.nodes), "250m", "512Mi", corev1.PodRunning)
			pods[i].Spec.Containers = append(pods[i].Spec.Containers, pods[i].Spec.Containers[0])
		}
		b.Run(fmt.Sprintf("%dpods", size.pods), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				capacity.AccountScheduledByNode(pods)
			}
		})
	}
}
