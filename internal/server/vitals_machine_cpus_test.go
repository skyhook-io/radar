package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

const (
	cpRoleKey     = "node-role.kubernetes.io/control-plane"
	masterRoleKey = "node-role.kubernetes.io/master"
)

func machineNode(t *testing.T, name, capacityCPU, allocatableCPU string, labels map[string]string, taints ...corev1.Taint) *corev1.Node {
	t.Helper()
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Spec:       corev1.NodeSpec{Taints: taints},
		Status: corev1.NodeStatus{
			Capacity:    corev1.ResourceList{},
			Allocatable: corev1.ResourceList{},
		},
	}
	if capacityCPU != "" {
		node.Status.Capacity[corev1.ResourceCPU] = mustQty(t, capacityCPU)
	}
	if allocatableCPU != "" {
		node.Status.Allocatable[corev1.ResourceCPU] = mustQty(t, allocatableCPU)
	}
	return node
}

func podOn(t *testing.T, ns, name, node, cpuRequest string, phase corev1.PodPhase) *corev1.Pod {
	t.Helper()
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: corev1.PodSpec{
			NodeName: node,
			Containers: []corev1.Container{{
				Name:      "c",
				Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: mustQty(t, cpuRequest)}},
			}},
		},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func noPodsNeeded(t *testing.T) func() clusterPods {
	return func() clusterPods {
		t.Helper()
		t.Fatal("pods read without a virtual-kubelet node")
		return clusterPods{}
	}
}

func podsReadable(pods ...*corev1.Pod) func() clusterPods {
	return func() clusterPods { return clusterPods{pods: pods, status: MachineCPUsOK} }
}

func TestCountMachineCPUsTable(t *testing.T) {
	cpTaint := corev1.Taint{Key: cpRoleKey, Effect: corev1.TaintEffectNoSchedule}
	masterTaint := corev1.Taint{Key: masterRoleKey, Effect: corev1.TaintEffectNoSchedule}
	cpLabel := map[string]string{cpRoleKey: ""}
	gpuTaint := corev1.Taint{Key: "nvidia.com/gpu", Value: "present", Effect: corev1.TaintEffectNoSchedule}
	vkLabels := map[string]string{"type": "virtual-kubelet", "kubernetes.io/role": "agent"}
	vkTaint := corev1.Taint{Key: "virtual-kubelet.io/provider", Value: "azure", Effect: corev1.TaintEffectNoSchedule}

	for _, tc := range []struct {
		name          string
		nodes         []*corev1.Node
		pods          func() clusterPods
		millis        int64
		standInMillis int64
		machines      int
		isVCluster    bool
		hostNodes     []string
	}{
		{
			name: "EKS-like workers: capacity, not allocatable, fractional kept",
			nodes: []*corev1.Node{
				machineNode(t, "ip-10-0-1-1", "8", "7910m", map[string]string{"eks.amazonaws.com/nodegroup": "ng"}),
				machineNode(t, "ip-10-0-1-2", "2500m", "2390m", map[string]string{"eks.amazonaws.com/nodegroup": "ng"}),
			},
			millis:   10500,
			machines: 2,
		},
		{
			name: "kubeadm: control plane tainted NoSchedule is skipped",
			nodes: []*corev1.Node{
				machineNode(t, "cp-1", "4", "4", cpLabel, cpTaint),
				machineNode(t, "w-1", "8", "8", nil),
				machineNode(t, "w-2", "8", "8", nil),
			},
			millis:   16000,
			machines: 2,
		},
		{
			name: "control plane with a NoSchedule or NoExecute taint is skipped, label or not",
			nodes: []*corev1.Node{
				machineNode(t, "cp-1", "4", "4", nil, corev1.Taint{Key: cpRoleKey, Effect: corev1.TaintEffectNoExecute}),
				machineNode(t, "old-master", "4", "4", map[string]string{masterRoleKey: ""}, masterTaint),
				machineNode(t, "w-1", "2", "2", nil),
			},
			millis:   2000,
			machines: 1,
		},
		{
			name: "control plane with a PreferNoSchedule taint counts",
			nodes: []*corev1.Node{
				machineNode(t, "cp-2", "4", "4", cpLabel, corev1.Taint{Key: cpRoleKey, Effect: corev1.TaintEffectPreferNoSchedule}),
				machineNode(t, "w-1", "2", "2", nil),
			},
			millis:   6000,
			machines: 2,
		},
		{
			name: "every node tainted control plane: all count",
			nodes: []*corev1.Node{
				machineNode(t, "cp-1", "4", "4", cpLabel, cpTaint),
				machineNode(t, "cp-2", "2", "2", nil, masterTaint),
			},
			millis:   6000,
			machines: 2,
		},
		{
			name: "control-plane label without the taint counts",
			nodes: []*corev1.Node{
				machineNode(t, "cp-1", "4", "4", cpLabel),
				machineNode(t, "w-1", "8", "8", nil),
			},
			millis:   12000,
			machines: 2,
		},
		{
			name:     "single-node kind counts in full",
			nodes:    []*corev1.Node{machineNode(t, "kind-control-plane", "10", "10", cpLabel)},
			millis:   10000,
			machines: 1,
		},
		{
			name: "single-node k3s counts in full, CriticalAddonsOnly is not a skip",
			nodes: []*corev1.Node{
				machineNode(t, "k3s-server", "4", "4",
					map[string]string{cpRoleKey: "true", masterRoleKey: "true"},
					corev1.Taint{Key: "CriticalAddonsOnly", Value: "true", Effect: corev1.TaintEffectNoExecute}),
			},
			millis:   4000,
			machines: 1,
		},
		{
			name: "tainted GPU worker counts",
			nodes: []*corev1.Node{
				machineNode(t, "gpu-1", "48", "47", map[string]string{"nvidia.com/gpu.present": "true"}, gpuTaint),
				machineNode(t, "w-1", "4", "4", nil),
			},
			millis:   52000,
			machines: 2,
		},
		{
			name: "EKS Fargate nodes count their capacity",
			nodes: []*corev1.Node{
				machineNode(t, "fargate-ip-10-0-2-1", "2", "2", map[string]string{"eks.amazonaws.com/compute-type": "fargate"}),
				machineNode(t, "fargate-ip-10-0-2-2", "250m", "250m", map[string]string{"eks.amazonaws.com/compute-type": "fargate"}),
				machineNode(t, "ip-10-0-1-1", "4", "4", nil),
			},
			millis:   6250,
			machines: 3,
		},
		{
			name: "virtual-kubelet node counts the requests of pods on it, not its capacity",
			nodes: []*corev1.Node{
				machineNode(t, "virtual-node-aci", "10k", "10k", vkLabels, vkTaint),
				machineNode(t, "w-1", "4", "4", nil),
			},
			pods: podsReadable(
				podOn(t, "a", "on-vk-1", "virtual-node-aci", "500m", corev1.PodRunning),
				podOn(t, "b", "on-vk-2", "virtual-node-aci", "1500m", corev1.PodPending),
				podOn(t, "b", "on-vk-done", "virtual-node-aci", "8", corev1.PodSucceeded),
				podOn(t, "b", "on-vk-failed", "virtual-node-aci", "8", corev1.PodFailed),
				podOn(t, "a", "on-worker", "w-1", "3", corev1.PodRunning),
			),
			millis:   6000,
			machines: 2,
		},
		{
			name:     "virtual-kubelet found by its taint alone",
			nodes:    []*corev1.Node{machineNode(t, "vk", "1k", "1k", nil, vkTaint)},
			pods:     podsReadable(podOn(t, "a", "p", "vk", "250m", corev1.PodRunning)),
			millis:   250,
			machines: 1,
		},
		{
			name: "vCluster stand-ins go apart from real machines, names kept",
			nodes: []*corev1.Node{
				machineNode(t, "host-b", "16", "16", map[string]string{vClusterFakeNodeLabel: "true"}),
				machineNode(t, "host-a", "8", "8", map[string]string{vClusterFakeNodeLabel: "true"}),
			},
			millis:        0,
			standInMillis: 24000,
			machines:      0,
			isVCluster:    true,
			hostNodes:     []string{"host-a", "host-b"},
		},
		{
			name: "vCluster with mirrored host nodes and private nodes: private nodes are real machines",
			nodes: []*corev1.Node{
				machineNode(t, "host-a", "8", "8", map[string]string{vClusterSyncedNodeLabel: "my-vcluster"}),
				machineNode(t, "private-1", "4", "4", nil),
			},
			millis:        4000,
			standInMillis: 8000,
			machines:      1,
			isVCluster:    true,
			hostNodes:     []string{"host-a"},
		},
		{
			name:     "no nodes is a count of 0",
			nodes:    nil,
			millis:   0,
			machines: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pods := tc.pods
			if pods == nil {
				pods = noPodsNeeded(t)
			}
			got := countMachineCPUs(tc.nodes, pods)
			if got.Status != MachineCPUsOK || got.Reason != "" || !got.NodeReadAllowed {
				t.Fatalf("status = %+v, want ok", got)
			}
			if got.Millis == nil || *got.Millis != tc.millis {
				t.Errorf("millis = %v, want %d", millisOf(got.Millis), tc.millis)
			}
			if got.VClusterStandInMillis == nil || *got.VClusterStandInMillis != tc.standInMillis {
				t.Errorf("vCluster stand-in millis = %v, want %d", millisOf(got.VClusterStandInMillis), tc.standInMillis)
			}
			if got.Machines == nil || *got.Machines != tc.machines {
				t.Errorf("machines = %v, want %d", got.Machines, tc.machines)
			}
			if got.IsVCluster != tc.isVCluster {
				t.Errorf("isVCluster = %v, want %v", got.IsVCluster, tc.isVCluster)
			}
			if !slices.Equal(got.HostNodes, tc.hostNodes) {
				t.Errorf("hostNodes = %v, want %v", got.HostNodes, tc.hostNodes)
			}
		})
	}
}

func millisOf(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestCountMachineCPUsVirtualKubeletWithoutPodRead(t *testing.T) {
	vk := machineNode(t, "virtual-node-aci", "10k", "10k", map[string]string{"type": "virtual-kubelet"})
	for _, tc := range []struct {
		name   string
		pods   clusterPods
		status MachineCPUStatus
		reason string
	}{
		{"pods denied", clusterPods{status: MachineCPUsUncountable, reason: reasonPodReadDenied}, MachineCPUsUncountable, reasonPodReadDenied},
		{"pods loading", clusterPods{status: MachineCPUsNotSynced, reason: reasonPodsSyncing}, MachineCPUsNotSynced, reasonPodsSyncing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := countMachineCPUs([]*corev1.Node{vk, machineNode(t, "w-1", "4", "4", nil)}, func() clusterPods { return tc.pods })
			if got.Status != tc.status || got.Reason != tc.reason || got.Millis != nil || got.Machines != nil || !got.NodeReadAllowed {
				t.Fatalf("got %+v, want %s/%s with no count", got, tc.status, tc.reason)
			}
		})
	}
}

func TestCountMachineCPUsNodeWithoutCapacityIsUncountable(t *testing.T) {
	got := countMachineCPUs([]*corev1.Node{
		machineNode(t, "w-1", "4", "4", nil),
		machineNode(t, "w-2", "", "", nil),
	}, noPodsNeeded(t))
	if got.Status != MachineCPUsUncountable || got.Reason != reasonNodeCapacityMissing || got.Millis != nil {
		t.Fatalf("got %+v", got)
	}
}

func swapVitalsCache(t *testing.T, cfg k8score.CacheConfig) *k8s.ResourceCache {
	t.Helper()
	t.Cleanup(func() {
		k8s.ResetResourceCache()
		if err := k8s.InitTestResourceCache(testFakeClient); err != nil {
			t.Fatal(err)
		}
	})
	k8s.ResetResourceCache()
	if err := k8s.InitTestResourceCacheFromConfig(cfg); err != nil {
		t.Fatal(err)
	}
	return k8s.GetResourceCache()
}

func getVitalsRaw(t *testing.T, req *http.Request) (VitalsResponse, map[string]json.RawMessage) {
	t.Helper()
	w := httptest.NewRecorder()
	testServerSrv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d: %s", w.Code, w.Body.String())
	}
	var typed VitalsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &typed); err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	return typed, raw
}

func requestAs(t *testing.T, username string, perms *pkgauth.UserPermissions) *http.Request {
	t.Helper()
	if testServerSrv.permCache == nil {
		testServerSrv.permCache = pkgauth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)
	}
	testServerSrv.seedUserPerms(username, nil, perms)
	req := httptest.NewRequest(http.MethodGet, "/api/vitals", nil)
	return req.WithContext(pkgauth.ContextWithUser(req.Context(), &pkgauth.User{Username: username}))
}

func TestVitals_MachineCPUsInJSON(t *testing.T) {
	client := fake.NewClientset(
		machineNode(t, "cp", "4", "4", map[string]string{cpRoleKey: ""}, corev1.Taint{Key: cpRoleKey, Effect: corev1.TaintEffectNoSchedule}),
		machineNode(t, "w1", "8", "7", nil),
		machineNode(t, "w2", "2500m", "2", nil),
		machineNode(t, "fake-1", "16", "16", map[string]string{vClusterFakeNodeLabel: "true"}),
	)
	cache := swapVitalsCache(t, k8score.CacheConfig{
		Client:        client,
		ResourceTypes: map[string]bool{"nodes": true, "pods": true},
	})
	waitFor(t, 5*time.Second, func() bool { return cache.KindReadinessFor(k8score.Nodes) == k8s.KindReady })

	_, raw := getVitalsRaw(t, httptest.NewRequest(http.MethodGet, "/api/vitals", nil))
	want := `{"status":"ok","nodeReadAllowed":true,"millis":10500,"vClusterStandInMillis":16000,"machines":2,"isVCluster":true,"hostNodes":["fake-1"]}`
	if got := string(raw["machineCPUs"]); got != want {
		t.Fatalf("machineCPUs = %s, want %s", got, want)
	}
}

func TestVitals_MachineCPUsVirtualKubeletPods(t *testing.T) {
	client := fake.NewClientset(
		machineNode(t, "vk", "1k", "1k", map[string]string{"type": "virtual-kubelet"}),
		podOn(t, "team-a", "p1", "vk", "750m", corev1.PodRunning),
		podOn(t, "team-b", "p2", "vk", "250m", corev1.PodRunning),
	)
	cache := swapVitalsCache(t, k8score.CacheConfig{
		Client:        client,
		ResourceTypes: map[string]bool{"nodes": true, "pods": true},
	})
	waitFor(t, 5*time.Second, func() bool {
		return cache.KindReadinessFor(k8score.Nodes) == k8s.KindReady && cache.KindReadinessFor(k8score.Pods) == k8s.KindReady
	})

	got, _ := getVitalsRaw(t, httptest.NewRequest(http.MethodGet, "/api/vitals", nil))
	if got.MachineCPUs.Status != MachineCPUsOK || millisOf(got.MachineCPUs.Millis) != int64(1000) {
		t.Fatalf("machineCPUs = %+v, want ok 1000", got.MachineCPUs)
	}

	perms := &pkgauth.UserPermissions{}
	perms.SetCanI("list", "", "nodes", "", true)
	perms.SetCanI("list", "", "pods", "", false)
	got, _ = getVitalsRaw(t, requestAs(t, "vitals-vk-pods-denied", perms))
	if m := got.MachineCPUs; m.Status != MachineCPUsUncountable || m.Reason != reasonPodReadDenied || m.Millis != nil || !m.NodeReadAllowed {
		t.Fatalf("pods denied: machineCPUs = %+v", m)
	}
}

func TestVitals_MachineCPUsVirtualKubeletNamespaceScopedPodCache(t *testing.T) {
	client := fake.NewClientset(
		machineNode(t, "vk", "1k", "1k", map[string]string{"type": "virtual-kubelet"}),
		podOn(t, "team-a", "p1", "vk", "750m", corev1.PodRunning),
	)
	cache := swapVitalsCache(t, k8score.CacheConfig{
		Client: client,
		ResourceScopes: map[string]k8score.ResourceScope{
			"nodes": {Enabled: true},
			"pods":  {Enabled: true, Namespace: "team-a"},
		},
	})
	waitFor(t, 5*time.Second, func() bool { return cache.KindReadinessFor(k8score.Nodes) == k8s.KindReady })

	got, _ := getVitalsRaw(t, httptest.NewRequest(http.MethodGet, "/api/vitals", nil))
	if m := got.MachineCPUs; m.Status != MachineCPUsUncountable || m.Reason != reasonPodReadDenied {
		t.Fatalf("machineCPUs = %+v, want uncountable pod_read_denied", m)
	}
}

func TestVitals_MachineCPUsNotSyncedWhileNodesLoad(t *testing.T) {
	client := fake.NewClientset(machineNode(t, "w1", "8", "8", nil))
	cache := swapVitalsCache(t, k8score.CacheConfig{
		Client:              client,
		ResourceTypes:       map[string]bool{"nodes": true, "pods": true},
		DeferredTypes:       map[string]bool{"nodes": true},
		DebugSyncDelays:     map[string]time.Duration{"nodes": time.Hour},
		DeferredSyncTimeout: time.Hour,
	})
	if cache.KindReadinessFor(k8score.Nodes) != k8s.KindPending {
		t.Fatal("the fixture must leave Nodes loading")
	}

	_, raw := getVitalsRaw(t, httptest.NewRequest(http.MethodGet, "/api/vitals", nil))
	if got, want := string(raw["machineCPUs"]), `{"status":"not_synced","reason":"nodes_syncing","nodeReadAllowed":true,"isVCluster":false}`; got != want {
		t.Fatalf("machineCPUs = %s, want %s", got, want)
	}
}

func TestVitals_MachineCPUsDeniedWhenCallerCannotListNodes(t *testing.T) {
	perms := &pkgauth.UserPermissions{}
	perms.SetCanI("list", "", "nodes", "", false)
	_, raw := getVitalsRaw(t, requestAs(t, "vitals-machine-cpus-node-denied", perms))
	if got, want := string(raw["machineCPUs"]), `{"status":"denied","reason":"node_read_denied","nodeReadAllowed":false,"isVCluster":false}`; got != want {
		t.Fatalf("machineCPUs = %s, want %s", got, want)
	}
}

func TestVitals_MachineCPUsDeniedWhenRadarCannotListNodes(t *testing.T) {
	swapVitalsCache(t, k8score.CacheConfig{
		Client:        fake.NewClientset(machineNode(t, "w1", "8", "8", nil)),
		ResourceTypes: map[string]bool{"pods": true},
	})
	_, raw := getVitalsRaw(t, httptest.NewRequest(http.MethodGet, "/api/vitals", nil))
	if got, want := string(raw["machineCPUs"]), `{"status":"denied","reason":"radar_node_read_denied","nodeReadAllowed":false,"isVCluster":false}`; got != want {
		t.Fatalf("machineCPUs = %s, want %s", got, want)
	}
}
