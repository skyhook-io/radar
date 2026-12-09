package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apiruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
)

func nodeAllocatedResList(values map[corev1.ResourceName]string) corev1.ResourceList {
	list := corev1.ResourceList{}
	for name, qty := range values {
		list[name] = resource.MustParse(qty)
	}
	return list
}

func mountNodeAllocatedRouter(s *Server) *chi.Mux {
	r := chi.NewRouter()
	r.Get("/api/nodes/{name}/allocated", s.handleNodeAllocated)
	return r
}

func decodeNodeAllocated(t *testing.T, body []byte) NodeAllocatedResponse {
	t.Helper()
	var resp NodeAllocatedResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode NodeAllocatedResponse: %v (body=%s)", err, body)
	}
	if err := resp.PodCoverage.Validate(); err != nil {
		t.Fatalf("podCoverage breaks resourceapi contract: %v (body=%s)", err, body)
	}
	return resp
}

func TestNodeAllocated_SchedulerAccountingAndExactCoverage(t *testing.T) {
	always := corev1.ContainerRestartPolicyAlways
	client := fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml-research"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "data-pipelines"}},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "gpu-node-1", UID: "uid-gpu-node-1"},
			Status: corev1.NodeStatus{
				Capacity:    nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "96", corev1.ResourceMemory: "1100Gi", "nvidia.com/gpu": "8", "nvidia.com/mig-1g.5gb": "4", "hugepages-1Gi": "4Gi"}),
				Allocatable: nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "96", corev1.ResourceMemory: "1100Gi", "nvidia.com/gpu": "8", "nvidia.com/mig-1g.5gb": "4", "hugepages-1Gi": "4Gi"}),
			},
		},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "idle-gpu-node", UID: "uid-idle-gpu-node"},
			Status: corev1.NodeStatus{
				Capacity:    nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "32", "nvidia.com/gpu": "4"}),
				Allocatable: nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "32", "nvidia.com/gpu": "4"}),
			},
		},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "cpu-node-1", UID: "uid-cpu-node-1"},
			Status: corev1.NodeStatus{
				Capacity:    nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "16", corev1.ResourceMemory: "64Gi"}),
				Allocatable: nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "16", corev1.ResourceMemory: "64Gi"}),
			},
		},
		// Running pod with 2 containers (2 + 1 = 3 GPUs) + a restartable sidecar (+1 GPU = 4 total)
		// and a regular init container requesting 2 GPUs (max(4, 2) = 4).
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "train-a", Namespace: "ml-research"},
			Spec: corev1.PodSpec{
				NodeName: "gpu-node-1",
				InitContainers: []corev1.Container{
					{
						Name:          "sidecar-gpu",
						RestartPolicy: &always,
						Resources:     corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{"nvidia.com/gpu": "1"})},
					},
					{
						Name:      "init-check",
						Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{"nvidia.com/gpu": "2"})},
					},
				},
				Containers: []corev1.Container{
					{Name: "worker-1", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "4", "nvidia.com/gpu": "2", "hugepages-1Gi": "2Gi"})}},
					{Name: "worker-2", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "2", "nvidia.com/gpu": "1"})}},
				},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		// Pod whose non-sidecar init container dominates GPU request: max(regular=1, init=2) = 2 GPUs.
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "init-heavy", Namespace: "data-pipelines"},
			Spec: corev1.PodSpec{
				NodeName: "gpu-node-1",
				InitContainers: []corev1.Container{
					{Name: "prep", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{"nvidia.com/gpu": "2"})}},
				},
				Containers: []corev1.Container{
					{Name: "serve", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{"nvidia.com/gpu": "1", "nvidia.com/mig-1g.5gb": "3"})}},
				},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		// Succeeded and Failed pods MUST be excluded.
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "done-job", Namespace: "ml-research"},
			Spec: corev1.PodSpec{
				NodeName:   "gpu-node-1",
				Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{"nvidia.com/gpu": "4"})}}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodSucceeded},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "failed-job", Namespace: "ml-research"},
			Spec: corev1.PodSpec{
				NodeName:   "gpu-node-1",
				Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{"nvidia.com/gpu": "4"})}}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodFailed},
		},
		// Unscheduled pending pod and pod on another node MUST be excluded.
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "pending-unscheduled", Namespace: "ml-research"},
			Spec: corev1.PodSpec{
				NodeName:   "",
				Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{"nvidia.com/gpu": "8"})}}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodPending},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "cpu-web", Namespace: "data-pipelines"},
			Spec: corev1.PodSpec{
				NodeName:   "cpu-node-1",
				Containers: []corev1.Container{{Name: "web", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "500m", corev1.ResourceMemory: "1Gi"})}}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
	)
	useTestResourceCache(t, client)

	srv := &Server{}
	router := mountNodeAllocatedRouter(srv)

	// Query param ?namespaces=ml-research must be ignored — a node's allocations are cluster-wide.
	req := httptest.NewRequest(http.MethodGet, "/api/nodes/gpu-node-1/allocated?namespaces=ml-research", nil)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
	}
	resp := decodeNodeAllocated(t, rr.Body.Bytes())
	if resp.Node != "gpu-node-1" || resp.NodeUID != "uid-gpu-node-1" || resp.Certainty != capacityapi.CertaintyExact {
		t.Fatalf("got node=%q uid=%q certainty=%q, want gpu-node-1 uid-gpu-node-1 exact", resp.Node, resp.NodeUID, resp.Certainty)
	}
	if resp.PodCoverage.Status != resourceapi.CoverageComplete || resp.PodCoverage.Scope.Type != resourceapi.ScopeAllNamespaces || len(resp.PodCoverage.NarrowedBy) != 0 {
		t.Fatalf("unexpected exact coverage: %+v", resp.PodCoverage)
	}
	if resp.Requests == nil {
		t.Fatalf("expected non-nil requests map")
	}
	got := *resp.Requests
	if got["nvidia.com/gpu"] != "6" {
		t.Fatalf("nvidia.com/gpu = %q, want 6 (4 from train-a + 2 from init-heavy; terminal/other pods excluded)", got["nvidia.com/gpu"])
	}
	if got["nvidia.com/mig-1g.5gb"] != "3" {
		t.Fatalf("nvidia.com/mig-1g.5gb = %q, want 3", got["nvidia.com/mig-1g.5gb"])
	}
	if got["hugepages-1Gi"] != "2Gi" {
		t.Fatalf("hugepages-1Gi = %q, want 2Gi", got["hugepages-1Gi"])
	}
	if got["pods"] != "2" {
		t.Fatalf("pods = %q, want 2 non-terminal pods", got["pods"])
	}
	if resp.RequestingPods["nvidia.com/gpu"] != 2 || resp.RequestingPods["nvidia.com/mig-1g.5gb"] != 1 || resp.RequestingPods["hugepages-1Gi"] != 1 {
		t.Fatalf("unexpected requestingPods: %+v", resp.RequestingPods)
	}

	// Idle GPU node has exact certainty and empty requests map (serialized as {}, not omitted).
	rrIdle := httptest.NewRecorder()
	router.ServeHTTP(rrIdle, httptest.NewRequest(http.MethodGet, "/api/nodes/idle-gpu-node/allocated", nil))
	if rrIdle.Code != http.StatusOK {
		t.Fatalf("idle node status = %d, body=%s", rrIdle.Code, rrIdle.Body.String())
	}
	var rawIdle map[string]json.RawMessage
	if err := json.Unmarshal(rrIdle.Body.Bytes(), &rawIdle); err != nil {
		t.Fatal(err)
	}
	if _, ok := rawIdle["nodeUid"]; !ok {
		t.Fatalf("nodeUid must always be serialized, body=%s", rrIdle.Body.String())
	}
	if _, ok := rawIdle["requests"]; !ok {
		t.Fatalf("idle exact node must serialize empty requests map, body=%s", rrIdle.Body.String())
	}
	idleResp := decodeNodeAllocated(t, rrIdle.Body.Bytes())
	if idleResp.Certainty != capacityapi.CertaintyExact || idleResp.NodeUID != "uid-idle-gpu-node" || idleResp.Requests == nil || len(*idleResp.Requests) != 0 {
		t.Fatalf("unexpected idle response: %+v", idleResp)
	}

	rrCPU := httptest.NewRecorder()
	router.ServeHTTP(rrCPU, httptest.NewRequest(http.MethodGet, "/api/nodes/cpu-node-1/allocated", nil))
	cpuResp := decodeNodeAllocated(t, rrCPU.Body.Bytes())
	if cpuResp.Certainty != capacityapi.CertaintyExact || (*cpuResp.Requests)["cpu"] != "500m" || (*cpuResp.Requests)["memory"] != "1Gi" {
		t.Fatalf("unexpected cpu-node response: %+v", cpuResp)
	}
}

func TestNodeAllocated_PartialVisibilityAndRBAC(t *testing.T) {
	client := fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml-research"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "secret-team"}},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "demo-a100-1"},
			Status: corev1.NodeStatus{
				Capacity:    nodeAllocatedResList(map[corev1.ResourceName]string{"nvidia.com/gpu": "8"}),
				Allocatable: nodeAllocatedResList(map[corev1.ResourceName]string{"nvidia.com/gpu": "8"}),
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "visible-job", Namespace: "ml-research"},
			Spec: corev1.PodSpec{
				NodeName:   "demo-a100-1",
				Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{"nvidia.com/gpu": "4"})}}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "hidden-job", Namespace: "secret-team"},
			Spec: corev1.PodSpec{
				NodeName:   "demo-a100-1",
				Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{"nvidia.com/gpu": "4"})}}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
	)
	useTestResourceCache(t, client)

	newAuthServer := func() *Server {
		return &Server{
			authConfig: auth.Config{Mode: "proxy"},
			permCache:  auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection),
		}
	}

	t.Run("user denied get nodes gets 403", func(t *testing.T) {
		srv := newAuthServer()
		perms := &auth.UserPermissions{AllowedNamespaces: nil}
		perms.SetCanI("get", "", "nodes", "", false)
		perms.SetCanI("list", "", "pods", "", true)
		srv.seedUserPerms("alice", nil, perms)

		req := httptest.NewRequest(http.MethodGet, "/api/nodes/demo-a100-1/allocated", nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "alice"}))
		rr := httptest.NewRecorder()
		mountNodeAllocatedRouter(srv).ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 (body=%s)", rr.Code, rr.Body.String())
		}
	})

	t.Run("namespace-scoped user gets lower_bound and never sees hidden namespace pods", func(t *testing.T) {
		srv := newAuthServer()
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"ml-research"}}
		perms.SetCanI("get", "", "nodes", "", true)
		srv.seedUserPerms("bob", nil, perms)

		req := httptest.NewRequest(http.MethodGet, "/api/nodes/demo-a100-1/allocated", nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "bob"}))
		rr := httptest.NewRecorder()
		mountNodeAllocatedRouter(srv).ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
		}
		resp := decodeNodeAllocated(t, rr.Body.Bytes())
		if resp.Certainty != capacityapi.CertaintyLowerBound {
			t.Fatalf("certainty = %q, want lower_bound", resp.Certainty)
		}
		if resp.Requests == nil || (*resp.Requests)["nvidia.com/gpu"] != "4" {
			t.Fatalf("requests = %+v, want 4 visible GPUs (not 8)", resp.Requests)
		}
		if !slices.Contains(resp.PodCoverage.NarrowedBy, resourceapi.NarrowedByUserAccess) {
			t.Fatalf("expected NarrowedBy user_access, got %+v", resp.PodCoverage)
		}
		// Hidden namespace name must never appear in coverage.
		if resp.PodCoverage.Scope.Namespaces != nil && slices.Contains(resp.PodCoverage.Scope.Namespaces.Names, "secret-team") {
			t.Fatalf("hidden namespace leaked into coverage scope: %+v", resp.PodCoverage)
		}
	})

	t.Run("user with cluster namespace visibility gets exact sum matching /api/resources/pods", func(t *testing.T) {
		srv := newAuthServer()
		perms := &auth.UserPermissions{AllowedNamespaces: nil}
		perms.SetCanI("get", "", "nodes", "", true)
		srv.seedUserPerms("carol", nil, perms)

		req := httptest.NewRequest(http.MethodGet, "/api/nodes/demo-a100-1/allocated", nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "carol"}))
		rr := httptest.NewRecorder()
		mountNodeAllocatedRouter(srv).ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
		}
		resp := decodeNodeAllocated(t, rr.Body.Bytes())
		if resp.Certainty != capacityapi.CertaintyExact {
			t.Fatalf("certainty = %q, want exact", resp.Certainty)
		}
		if resp.Requests == nil || (*resp.Requests)["nvidia.com/gpu"] != "8" {
			t.Fatalf("requests = %+v, want 8 GPUs", resp.Requests)
		}
	})

	t.Run("user with get nodes but zero namespace access gets 200 unknown with requests omitted", func(t *testing.T) {
		srv := newAuthServer()
		perms := &auth.UserPermissions{AllowedNamespaces: []string{}}
		perms.SetCanI("get", "", "nodes", "", true)
		srv.seedUserPerms("dave", nil, perms)

		req := httptest.NewRequest(http.MethodGet, "/api/nodes/demo-a100-1/allocated", nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "dave"}))
		rr := httptest.NewRecorder()
		mountNodeAllocatedRouter(srv).ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(rr.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		if _, hasRequests := raw["requests"]; hasRequests {
			t.Fatalf("unknown certainty must omit requests so UI never reads 0, body=%s", rr.Body.String())
		}
		resp := decodeNodeAllocated(t, rr.Body.Bytes())
		if resp.Certainty != capacityapi.CertaintyUnknown || resp.PodCoverage.Read != nil || resp.PodCoverage.Status != resourceapi.CoveragePartial {
			t.Fatalf("unexpected unknown response: %+v", resp)
		}
		if len(resp.PodCoverage.Gaps) != 1 || resp.PodCoverage.Gaps[0].Code != readreason.UserNoNamespaceAccess {
			t.Fatalf("expected user_no_namespace_access gap, got %+v", resp.PodCoverage)
		}
	})

	t.Run("user with access outside --namespace-scope pin gets outside_namespace_pin gap instead of user_no_namespace_access", func(t *testing.T) {
		origForce := k8s.ForceNamespaceScope
		k8s.ForceNamespaceScope = true
		k8s.SetFallbackNamespace("pinned-ns")
		t.Cleanup(func() {
			k8s.ForceNamespaceScope = origForce
			k8s.SetFallbackNamespace("")
		})

		srv := newAuthServer()
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"ml-research"}}
		perms.SetCanI("get", "", "nodes", "", true)
		srv.seedUserPerms("pinned-user", nil, perms)

		req := httptest.NewRequest(http.MethodGet, "/api/nodes/demo-a100-1/allocated", nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "pinned-user"}))
		rr := httptest.NewRecorder()
		mountNodeAllocatedRouter(srv).ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
		}
		resp := decodeNodeAllocated(t, rr.Body.Bytes())
		if resp.Certainty != capacityapi.CertaintyUnknown || resp.Requests != nil {
			t.Fatalf("expected unknown with omitted requests, got %+v", resp)
		}
		if len(resp.PodCoverage.Gaps) != 1 || resp.PodCoverage.Gaps[0].Code != readreason.OutsideNamespacePin {
			t.Fatalf("expected outside_namespace_pin gap, got %+v", resp.PodCoverage)
		}
	})

	t.Run("nodeStillCurrent detects UID replacement or missing node", func(t *testing.T) {
		cache := k8s.GetResourceCache()
		node, err := cache.Nodes().Get("demo-a100-1")
		if err != nil {
			t.Fatal(err)
		}
		if !nodeStillCurrent(cache, "demo-a100-1", node.UID) {
			t.Fatalf("expected nodeStillCurrent true for unchanged UID %q", node.UID)
		}
		if nodeStillCurrent(cache, "demo-a100-1", "uid-replaced") {
			t.Fatalf("expected nodeStillCurrent false for mismatched UID")
		}
		if nodeStillCurrent(cache, "deleted-node", node.UID) {
			t.Fatalf("expected nodeStillCurrent false for missing node")
		}
	})

	t.Run("permission check failure when permCache is absent fails closed to 200 unknown", func(t *testing.T) {
		srv := &Server{authConfig: auth.Config{Mode: "proxy"}}
		req := httptest.NewRequest(http.MethodGet, "/api/nodes/demo-a100-1/allocated", nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "eve"}))
		// Pre-authorize nodes check directly via computeNodeAllocated with an authenticated user and nil permCache.
		cache := k8s.GetResourceCache()
		node, err := cache.Nodes().Get("demo-a100-1")
		if err != nil {
			t.Fatal(err)
		}
		resp := srv.computeNodeAllocated(req, cache, node, node.CreationTimestamp.Time)
		if err := resp.PodCoverage.Validate(); err != nil {
			t.Fatalf("invalid coverage: %v", err)
		}
		if resp.Certainty != capacityapi.CertaintyUnknown || resp.Requests != nil || len(resp.PodCoverage.Gaps) != 1 || resp.PodCoverage.Gaps[0].Code != readreason.UserPermissionCheckFailed {
			t.Fatalf("expected unknown with user_permission_check_failed gap, got %+v", resp)
		}
	})
}

func TestNodeAllocated_RadarScopedCollectionAndErrors(t *testing.T) {
	client := fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml-research"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "secret-team"}},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "demo-a100-1"},
			Status:     corev1.NodeStatus{Allocatable: nodeAllocatedResList(map[corev1.ResourceName]string{"nvidia.com/gpu": "8"})},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "p1", Namespace: "ml-research"},
			Spec: corev1.PodSpec{
				NodeName:   "demo-a100-1",
				Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{"nvidia.com/gpu": "4"})}}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "p2", Namespace: "secret-team"},
			Spec: corev1.PodSpec{
				NodeName:   "demo-a100-1",
				Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{"nvidia.com/gpu": "4"})}}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
	)

	t.Run("Radar namespace-scoped Pod collection yields lower_bound", func(t *testing.T) {
		useTestResourceCache(t, client)
		k8s.ResetResourceCache()
		if err := k8s.InitScopedTestResourceCacheNamespaces(
			client,
			map[string]k8score.ResourceScope{
				k8score.Nodes: {Enabled: true},
				k8score.Pods:  {Enabled: true, Namespace: "ml-research"},
			},
			map[string][]string{k8score.Pods: {"ml-research"}},
		); err != nil {
			t.Fatal(err)
		}

		// Also exercises shared-without-auth mode (auth disabled on 0.0.0.0).
		srv := &Server{listenAddress: "0.0.0.0"}
		rr := httptest.NewRecorder()
		mountNodeAllocatedRouter(srv).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/nodes/demo-a100-1/allocated", nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
		}
		resp := decodeNodeAllocated(t, rr.Body.Bytes())
		if resp.Certainty != capacityapi.CertaintyLowerBound {
			t.Fatalf("certainty = %q, want lower_bound", resp.Certainty)
		}
		if resp.Requests == nil || (*resp.Requests)["nvidia.com/gpu"] != "4" {
			t.Fatalf("requests = %+v, want 4", resp.Requests)
		}
		if !slices.Contains(resp.PodCoverage.NarrowedBy, resourceapi.NarrowedByNamespaceCollection) {
			t.Fatalf("expected namespace_collection narrowing, got %+v", resp.PodCoverage)
		}
	})

	t.Run("Radar cannot watch Pods yields 200 unknown with requests omitted", func(t *testing.T) {
		useTestResourceCache(t, client)
		k8s.ResetResourceCache()
		if err := k8s.InitScopedTestResourceCache(client, map[string]k8score.ResourceScope{
			k8score.Nodes: {Enabled: true},
			k8score.Pods:  {Enabled: false},
		}); err != nil {
			t.Fatal(err)
		}

		srv := &Server{}
		rr := httptest.NewRecorder()
		mountNodeAllocatedRouter(srv).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/nodes/demo-a100-1/allocated", nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
		}
		resp := decodeNodeAllocated(t, rr.Body.Bytes())
		if resp.Certainty != capacityapi.CertaintyUnknown || resp.Requests != nil || resp.PodCoverage.Read != nil {
			t.Fatalf("expected unknown with nil requests, got %+v", resp)
		}
	})

	t.Run("unknown node returns 404 object_not_found", func(t *testing.T) {
		useTestResourceCache(t, client)
		srv := &Server{}
		rr := httptest.NewRecorder()
		mountNodeAllocatedRouter(srv).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/nodes/does-not-exist/allocated", nil))
		if rr.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404 (body=%s)", rr.Code, rr.Body.String())
		}
	})

	t.Run("namespace-scoped user combined with Radar scoped Pod collection narrows cleanly", func(t *testing.T) {
		useTestResourceCache(t, client)
		k8s.ResetResourceCache()
		if err := k8s.InitScopedTestResourceCacheNamespaces(
			client,
			map[string]k8score.ResourceScope{
				k8score.Nodes: {Enabled: true},
				k8score.Pods:  {Enabled: true, Namespace: "ml-research"},
			},
			map[string][]string{k8score.Pods: {"ml-research"}},
		); err != nil {
			t.Fatal(err)
		}

		srv := &Server{
			authConfig: auth.Config{Mode: "proxy"},
			permCache:  auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection),
		}
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"ml-research", "secret-team"}}
		perms.SetCanI("get", "", "nodes", "", true)
		srv.seedUserPerms("frank", nil, perms)

		req := httptest.NewRequest(http.MethodGet, "/api/nodes/demo-a100-1/allocated", nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "frank"}))
		rr := httptest.NewRecorder()
		mountNodeAllocatedRouter(srv).ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
		}
		resp := decodeNodeAllocated(t, rr.Body.Bytes())
		if resp.Certainty != capacityapi.CertaintyLowerBound || resp.Requests == nil || (*resp.Requests)["nvidia.com/gpu"] != "4" {
			t.Fatalf("expected lower_bound with 4 GPUs, got %+v", resp)
		}
		if !slices.Contains(resp.PodCoverage.NarrowedBy, resourceapi.NarrowedByUserAccess) ||
			!slices.Contains(resp.PodCoverage.NarrowedBy, resourceapi.NarrowedByNamespaceCollection) {
			t.Fatalf("expected both user_access and namespace_collection narrowings, got %+v", resp.PodCoverage)
		}
	})

	t.Run("indexed lookup matches full-scan accounting across CPU, Memory, GPUs, and RBAC scopes", func(t *testing.T) {
		parityClient := fake.NewClientset(
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}},
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-b"}},
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-secret"}},
			&corev1.Node{
				ObjectMeta: metav1.ObjectMeta{Name: "cpu-node-1", UID: "uid-cpu-1"},
				Status: corev1.NodeStatus{
					Capacity:    nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "16", corev1.ResourceMemory: "64Gi"}),
					Allocatable: nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "15500m", corev1.ResourceMemory: "60Gi"}),
				},
			},
			&corev1.Node{
				ObjectMeta: metav1.ObjectMeta{Name: "cpu-node-2", UID: "uid-cpu-2"},
				Status: corev1.NodeStatus{
					Capacity:    nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "8", corev1.ResourceMemory: "32Gi"}),
					Allocatable: nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "8", corev1.ResourceMemory: "32Gi"}),
				},
			},
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "a-web", Namespace: "team-a"},
				Spec: corev1.PodSpec{
					NodeName:   "cpu-node-1",
					Containers: []corev1.Container{{Name: "web", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "1500m", corev1.ResourceMemory: "2Gi"})}}},
				},
				Status: corev1.PodStatus{Phase: corev1.PodRunning},
			},
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "b-worker", Namespace: "team-b"},
				Spec: corev1.PodSpec{
					NodeName:   "cpu-node-1",
					Containers: []corev1.Container{{Name: "worker", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "2", corev1.ResourceMemory: "4Gi"})}}},
				},
				Status: corev1.PodStatus{Phase: corev1.PodRunning},
			},
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "secret-job", Namespace: "team-secret"},
				Spec: corev1.PodSpec{
					NodeName:   "cpu-node-1",
					Containers: []corev1.Container{{Name: "secret", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "4", corev1.ResourceMemory: "8Gi"})}}},
				},
				Status: corev1.PodStatus{Phase: corev1.PodRunning},
			},
			// Terminal, unscheduled, and other-node pods must be excluded identically.
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "done-a", Namespace: "team-a"},
				Spec: corev1.PodSpec{
					NodeName:   "cpu-node-1",
					Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "3", corev1.ResourceMemory: "6Gi"})}}},
				},
				Status: corev1.PodStatus{Phase: corev1.PodSucceeded},
			},
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "pending-unsched", Namespace: "team-a"},
				Spec: corev1.PodSpec{
					NodeName:   "",
					Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "5", corev1.ResourceMemory: "10Gi"})}}},
				},
				Status: corev1.PodStatus{Phase: corev1.PodPending},
			},
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "other-node", Namespace: "team-a"},
				Spec: corev1.PodSpec{
					NodeName:   "cpu-node-2",
					Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "6", corev1.ResourceMemory: "12Gi"})}}},
				},
				Status: corev1.PodStatus{Phase: corev1.PodRunning},
			},
		)

		checkParity := func(t *testing.T, srv *Server, user *auth.User, allowedNS []string, wantCertainty capacityapi.Certainty) {
			t.Helper()
			req := httptest.NewRequest(http.MethodGet, "/api/nodes/cpu-node-1/allocated", nil)
			if user != nil {
				req = req.WithContext(auth.ContextWithUser(req.Context(), user))
			}
			rr := httptest.NewRecorder()
			mountNodeAllocatedRouter(srv).ServeHTTP(rr, req)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
			}
			resp := decodeNodeAllocated(t, rr.Body.Bytes())
			if resp.Certainty != wantCertainty || resp.Requests == nil {
				t.Fatalf("got certainty=%q requests=%+v, want %q", resp.Certainty, resp.Requests, wantCertainty)
			}

			// Compare against a reference full-scan over the same visible namespaces.
			fullPods := readscope.ListPodsScoped(k8s.GetResourceCache().Pods(), allowedNS)
			wantScheduled, wantPods := capacity.AccountNodeScheduledRequests("cpu-node-1", fullPods)
			wantVec := capacity.ResourceVector(wantScheduled)
			if len(*resp.Requests) != len(wantVec) {
				t.Fatalf("requests mismatch: got %+v, want %+v", *resp.Requests, wantVec)
			}
			for k, v := range wantVec {
				if (*resp.Requests)[k] != v {
					t.Fatalf("request[%s] = %q, want %q", k, (*resp.Requests)[k], v)
				}
			}
			if len(resp.RequestingPods) != len(wantPods) {
				t.Fatalf("requestingPods mismatch: got %+v, want %+v", resp.RequestingPods, wantPods)
			}
			for k, v := range wantPods {
				if resp.RequestingPods[k] != v {
					t.Fatalf("requestingPods[%s] = %d, want %d", k, resp.RequestingPods[k], v)
				}
			}
		}

		// Cluster-wide cache, full access + RBAC-narrowed user.
		useTestResourceCache(t, parityClient)
		checkParity(t, &Server{}, nil, nil, capacityapi.CertaintyExact)

		srvAuth := &Server{
			authConfig: auth.Config{Mode: "proxy"},
			permCache:  auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection),
		}
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"team-a", "team-b"}}
		perms.SetCanI("get", "", "nodes", "", true)
		srvAuth.seedUserPerms("grace", nil, perms)
		checkParity(t, srvAuth, &auth.User{Username: "grace"}, []string{"team-a", "team-b"}, capacityapi.CertaintyLowerBound)

		// Multi-namespace partitioned informer cache.
		k8s.ResetResourceCache()
		if err := k8s.InitScopedTestResourceCacheNamespaces(
			parityClient,
			map[string]k8score.ResourceScope{
				k8score.Nodes: {Enabled: true},
				k8score.Pods:  {Enabled: true, Namespace: "team-a"},
			},
			map[string][]string{k8score.Pods: {"team-a", "team-b"}},
		); err != nil {
			t.Fatal(err)
		}
		checkParity(t, &Server{}, nil, []string{"team-a", "team-b"}, capacityapi.CertaintyLowerBound)
	})

	t.Run("partitioned Pods with one unsynced partition returns lower_bound from synced partition and sync gap", func(t *testing.T) {
		mixedClient := fake.NewClientset(
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}},
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-b"}},
			&corev1.Node{
				ObjectMeta: metav1.ObjectMeta{Name: "cpu-node-1", UID: "uid-cpu-1"},
				Status: corev1.NodeStatus{
					Capacity:    nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "16", corev1.ResourceMemory: "32Gi"}),
					Allocatable: nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "16", corev1.ResourceMemory: "32Gi"}),
				},
			},
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "web-a", Namespace: "team-a"},
				Spec: corev1.PodSpec{
					NodeName:   "cpu-node-1",
					Containers: []corev1.Container{{Name: "web", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "500m", corev1.ResourceMemory: "1Gi"})}}},
				},
				Status: corev1.PodStatus{Phase: corev1.PodRunning},
			},
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "worker-b", Namespace: "team-b"},
				Spec: corev1.PodSpec{
					NodeName:   "cpu-node-1",
					Containers: []corev1.Container{{Name: "worker", Resources: corev1.ResourceRequirements{Requests: nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "2", corev1.ResourceMemory: "4Gi"})}}},
				},
				Status: corev1.PodStatus{Phase: corev1.PodRunning},
			},
		)
		mixedClient.PrependReactor("list", "pods", func(action k8stesting.Action) (bool, apiruntime.Object, error) {
			if action.GetNamespace() == "team-b" {
				return true, nil, errors.New("team-b initial list held")
			}
			return false, nil, nil
		})

		k8s.ResetResourceCache()
		t.Cleanup(k8s.ResetResourceCache)
		scopes := map[string]k8score.ResourceScope{
			k8score.Nodes:      {Enabled: true},
			k8score.Namespaces: {Enabled: true},
			k8score.Pods:       {Enabled: true, Namespace: "team-a"},
		}
		scopeNamespaces := map[string][]string{k8score.Pods: {"team-a", "team-b"}}
		if err := k8s.InitTestResourceCacheFromConfig(k8score.CacheConfig{
			Client:                  mixedClient,
			ResourceTypes:           map[string]bool{k8score.Nodes: true, k8score.Namespaces: true, k8score.Pods: true},
			ResourceScopes:          scopes,
			ResourceScopeNamespaces: scopeNamespaces,
			DeferredTypes:           map[string]bool{k8score.Pods: true},
			DeferredSyncTimeout:     time.Hour,
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(k8s.SetTestPermissionResult(&k8s.PermissionCheckResult{
			Perms:           &k8s.ResourcePermissions{},
			Scopes:          scopes,
			ScopeNamespaces: scopeNamespaces,
		}))

		deadline := time.Now().Add(5 * time.Second)
		for !k8s.GetResourceCache().AssessKindRead(k8score.Pods, []string{"team-a"}).Complete {
			if time.Now().After(deadline) {
				t.Fatal("team-a Pods partition never synced")
			}
			time.Sleep(10 * time.Millisecond)
		}

		rr := httptest.NewRecorder()
		mountNodeAllocatedRouter(&Server{}).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/nodes/cpu-node-1/allocated", nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
		}
		resp := decodeNodeAllocated(t, rr.Body.Bytes())
		if resp.Certainty != capacityapi.CertaintyLowerBound || resp.Requests == nil {
			t.Fatalf("got certainty=%q requests=%+v, want lower_bound with requests", resp.Certainty, resp.Requests)
		}
		if (*resp.Requests)["cpu"] != "500m" || (*resp.Requests)["memory"] != "1Gi" {
			t.Fatalf("requests = %+v, want cpu=500m memory=1Gi from synced team-a", *resp.Requests)
		}
		if resp.RequestingPods["cpu"] != 1 || resp.RequestingPods["memory"] != 1 {
			t.Fatalf("requestingPods = %+v, want cpu=1 memory=1", resp.RequestingPods)
		}
		hasPendingTeamB := slices.ContainsFunc(resp.PodCoverage.Gaps, func(g resourceapi.Gap) bool {
			return g.Code == readreason.KindSyncPending && g.Namespaces != nil && slices.Contains(g.Namespaces.Names, "team-b")
		})
		if !hasPendingTeamB {
			t.Fatalf("podCoverage.gaps = %+v, want kind_sync_pending naming team-b", resp.PodCoverage.Gaps)
		}
	})
}
