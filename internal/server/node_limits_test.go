package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/pkg/capacityapi"
)

func limitsPod(namespace, name, cpuLimit, memoryLimit string) *corev1.Pod {
	limits := map[corev1.ResourceName]string{}
	if cpuLimit != "" {
		limits[corev1.ResourceCPU] = cpuLimit
	}
	if memoryLimit != "" {
		limits[corev1.ResourceMemory] = memoryLimit
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec: corev1.PodSpec{NodeName: "busy", Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{
			Requests: nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "100m", corev1.ResourceMemory: "128Mi"}),
			Limits:   nodeAllocatedResList(limits),
		}}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

// busy: mine/a 500m+1Gi, hidden/b 2+3Gi, hidden/nomem 300m and no memory
// limit, and a finished Pod that counts for nothing.
func nodeLimitsClient() *fake.Clientset {
	allocatable := nodeAllocatedResList(map[corev1.ResourceName]string{corev1.ResourceCPU: "4", corev1.ResourceMemory: "8Gi"})
	done := limitsPod("hidden", "done", "8", "64Gi")
	done.Status.Phase = corev1.PodSucceeded
	return fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "mine"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "hidden"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "busy", UID: "uid-busy"}, Status: corev1.NodeStatus{Allocatable: allocatable}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "idle", UID: "uid-idle"}, Status: corev1.NodeStatus{Allocatable: allocatable}},
		limitsPod("mine", "a", "500m", "1Gi"),
		limitsPod("hidden", "b", "2", "3Gi"),
		limitsPod("hidden", "nomem", "300m", ""),
		done,
	)
}

func assertTopNodeLimits(t *testing.T, row topNode, cpuMilli, memory int64, cpuUnlimited, memoryUnlimited int) {
	t.Helper()
	if row.CPULimit == nil || row.MemoryLimit == nil || row.CPUUnlimitedPods == nil || row.MemoryUnlimitedPods == nil {
		t.Fatalf("%s: limits missing: %+v", row.Name, row)
	}
	if *row.CPULimit != cpuMilli*nanocoresPerMillicore || *row.MemoryLimit != memory ||
		*row.CPUUnlimitedPods != cpuUnlimited || *row.MemoryUnlimitedPods != memoryUnlimited {
		t.Fatalf("%s: cpu=%d memory=%d unlimited=%d/%d, want %dm %d %d/%d", row.Name, *row.CPULimit, *row.MemoryLimit,
			*row.CPUUnlimitedPods, *row.MemoryUnlimitedPods, cpuMilli, memory, cpuUnlimited, memoryUnlimited)
	}
}

func TestTopNodes_Limits(t *testing.T) {
	useTestResourceCache(t, nodeLimitsClient())

	t.Run("exact: every Pod's limits, the Pod without a memory limit counted", func(t *testing.T) {
		resp, rows := decodeTopNodes(t, getTopNodes(t, &Server{}, "", "?coverage=1"))
		if resp.Certainty != capacityapi.CertaintyExact {
			t.Fatalf("certainty = %q", resp.Certainty)
		}
		assertTopNodeLimits(t, rows["busy"], 2800, 4*gib, 0, 1)
		assertTopNodeLimits(t, rows["idle"], 0, 0, 0, 0)
	})

	t.Run("limited user: only their Pods, as a lower bound", func(t *testing.T) {
		srv := topNodesAuthServer("bob", []string{"mine"}, true)
		resp, rows := decodeTopNodes(t, getTopNodes(t, srv, "bob", "?coverage=1"))
		if resp.Certainty != capacityapi.CertaintyLowerBound {
			t.Fatalf("certainty = %q", resp.Certainty)
		}
		assertTopNodeLimits(t, rows["busy"], 500, gib, 0, 0)
	})

	t.Run("no namespaces: no limits, not zeros", func(t *testing.T) {
		srv := topNodesAuthServer("dave", []string{}, true)
		resp, rows := decodeTopNodes(t, getTopNodes(t, srv, "dave", "?coverage=1"))
		if resp.Certainty != capacityapi.CertaintyUnknown {
			t.Fatalf("certainty = %q", resp.Certainty)
		}
		if row := rows["busy"]; row.CPULimit != nil || row.MemoryLimit != nil || row.CPUUnlimitedPods != nil || row.MemoryUnlimitedPods != nil {
			t.Fatalf("row = %+v", row)
		}
	})

	t.Run("the bare array carries no limits", func(t *testing.T) {
		body := getTopNodes(t, &Server{}, "", "").Body.String()
		for _, field := range []string{"cpuLimit", "memoryLimit", "UnlimitedPods"} {
			if contains(body, field) {
				t.Fatalf("bare array has %s: %s", field, body)
			}
		}
	})
}

func TestNodeAllocated_Limits(t *testing.T) {
	useTestResourceCache(t, nodeLimitsClient())
	get := func(srv *Server, username string) NodeAllocatedResponse {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/nodes/busy/allocated", nil)
		if username != "" {
			req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: username}))
		}
		rr := httptest.NewRecorder()
		mountNodeAllocatedRouter(srv).ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, body=%s", rr.Code, rr.Body)
		}
		return decodeNodeAllocated(t, rr.Body.Bytes())
	}

	resp := get(&Server{}, "")
	if resp.Certainty != capacityapi.CertaintyExact || resp.Limits == nil {
		t.Fatalf("got %+v", resp)
	}
	if (*resp.Limits)["cpu"] != "2800m" || (*resp.Limits)["memory"] != "4Gi" {
		t.Fatalf("limits = %v", *resp.Limits)
	}
	if resp.UnlimitedPods["cpu"] != 0 || resp.UnlimitedPods["memory"] != 1 || len(resp.UnlimitedPods) != 2 {
		t.Fatalf("unlimitedPods = %v", resp.UnlimitedPods)
	}

	srv := &Server{authConfig: auth.Config{Mode: "proxy"}, permCache: auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)}
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"mine"}}
	perms.SetCanI("get", "", "nodes", "", true)
	srv.seedUserPerms("bob", nil, perms)
	resp = get(srv, "bob")
	if resp.Certainty != capacityapi.CertaintyLowerBound || resp.Limits == nil || (*resp.Limits)["cpu"] != "500m" || resp.UnlimitedPods["memory"] != 0 {
		t.Fatalf("limited user got %+v", resp)
	}
}
