package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/auth"
)

type nodeFaultAttention struct {
	Attention []struct {
		Kind          string `json:"kind"`
		Namespace     string `json:"namespace"`
		Name          string `json:"name"`
		Reason        string `json:"reason"`
		Severity      string `json:"severity"`
		AffectedCount int    `json:"affectedCount"`
		MoreFaults    []struct {
			Reason string `json:"reason"`
		} `json:"moreFaults"`
		AffectedPods []struct {
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
			Message   string `json:"message"`
			Workload  *struct {
				Kind string `json:"kind"`
				Name string `json:"name"`
			} `json:"workload"`
		} `json:"affectedPods"`
	} `json:"attention"`
	AttentionTotal         int `json:"attentionTotal"`
	DeviceAttentionCount   int `json:"deviceAttentionCount"`
	WorkloadAttentionCount int `json:"workloadAttentionCount"`
	WorkloadsInScope       struct {
		AttentionCount int `json:"attentionCount"`
	} `json:"workloadsInScope"`
	Classes []struct {
		AttentionCount int `json:"attentionCount"`
	} `json:"classes"`
}

// rows renders each attention row on one line, in response order.
func (a nodeFaultAttention) rows() []string {
	out := []string{}
	for _, r := range a.Attention {
		s := fmt.Sprintf("%s %s %s %s", r.Severity, r.Kind, r.Name, r.Reason)
		if len(r.MoreFaults) > 0 {
			s += " more="
			for i, f := range r.MoreFaults {
				if i > 0 {
					s += ","
				}
				s += f.Reason
			}
		}
		if r.AffectedCount > 0 {
			s += fmt.Sprintf(" count=%d", r.AffectedCount)
		}
		if len(r.AffectedPods) > 0 {
			names := []string{}
			for _, p := range r.AffectedPods {
				n := p.Namespace + "/" + p.Name
				if p.Workload != nil {
					n += "(" + p.Workload.Kind + " " + p.Workload.Name + ")"
				}
				names = append(names, n)
			}
			s += " pods=" + strings.Join(names, ",")
		}
		out = append(out, s)
	}
	return out
}

func faultTestNode(name string, conds ...string) *corev1.Node {
	n := gpuTestNode(name, map[string]string{"nvidia.com/gpu.count": "8"}, map[string]string{"nvidia.com/gpu": "8"}, true)
	for _, c := range conds {
		n.Status.Conditions = append(n.Status.Conditions, corev1.NodeCondition{Type: corev1.NodeConditionType(c), Status: corev1.ConditionTrue, Message: c + " tripped"})
	}
	return n
}

// badDevicePod requests a GPU on node and has the kubelet report it Unhealthy.
func badDevicePod(ns, name, node, job string) *corev1.Pod {
	var owner *metav1.OwnerReference
	if job != "" {
		ctrl := true
		owner = &metav1.OwnerReference{APIVersion: "batch/v1", Kind: "Job", Name: job, UID: types.UID("uid-" + job), Controller: &ctrl}
	}
	p := gpuTestPod(ns, name, node, corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"}, owner)
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name:  "worker",
		Ready: true,
		State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
		AllocatedResourcesStatus: []corev1.ResourceStatus{{
			Name:      "nvidia.com/gpu",
			Resources: []corev1.ResourceHealth{{ResourceID: corev1.ResourceID("GPU-" + name), Health: corev1.ResourceHealthStatusUnhealthy}},
		}},
	}}
	return p
}

func seedNodeFaultCluster(t *testing.T, objs ...runtime.Object) {
	t.Helper()
	seedGPUsTestCluster(t, append(objs,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "other"}},
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "train", UID: "uid-train"}},
	), nil)
}

func getNodeFaultAttention(t *testing.T, s *Server, path, user string) (nodeFaultAttention, []byte) {
	t.Helper()
	req := requestWithUser(http.MethodGet, path, &auth.User{Username: user})
	return getGPUsJSONRaw[nodeFaultAttention](t, s.handleGPUsWorkspace, req)
}

func nodeFaultUser(s *Server, name string, nodes bool, namespaces ...string) {
	perms := &auth.UserPermissions{AllowedNamespaces: namespaces}
	perms.SetCanI("list", "", "nodes", "", nodes)
	perms.SetCanI("get", "", "nodes", "", nodes)
	for _, ns := range namespaces {
		perms.SetCanI("list", "", "pods", ns, true)
		perms.SetCanI("get", "", "pods", ns, true)
		perms.SetCanI("get", "batch", "jobs", ns, true)
	}
	s.seedUserPerms(name, nil, perms)
}

func TestGPUsAttentionFoldsDeviceIssuesUnderNodeFault(t *testing.T) {
	const xid = "XIDErrors"
	tests := []struct {
		name     string
		objs     []runtime.Object
		rows     []string
		device   int
		workload int
		class    int
	}{
		{
			name: "matching Pods fold under the node",
			objs: []runtime.Object{
				faultTestNode("gpu-1", xid),
				badDevicePod("ml", "train-a", "gpu-1", "train"), badDevicePod("ml", "train-b", "gpu-1", "train"), badDevicePod("other", "infer", "gpu-1", ""),
			},
			rows:   []string{"critical Node gpu-1 XIDErrors count=3 pods=ml/train-a(Job train),ml/train-b(Job train),other/infer"},
			device: 1, class: 1,
		},
		{
			name: "no node fault keeps the workload row",
			objs: []runtime.Object{
				faultTestNode("gpu-1"),
				badDevicePod("ml", "train-a", "gpu-1", "train"), badDevicePod("ml", "train-b", "gpu-1", "train"),
			},
			rows:     []string{"critical Job train DeviceUnhealthy count=2"},
			workload: 1, class: 1,
		},
		{
			name: "only the faulted node's Pods of a workload fold",
			objs: []runtime.Object{
				faultTestNode("gpu-1", xid), faultTestNode("gpu-2"),
				badDevicePod("ml", "train-a", "gpu-1", "train"),
				badDevicePod("ml", "train-b", "gpu-2", "train"), badDevicePod("ml", "train-c", "gpu-2", "train"),
			},
			rows: []string{
				"critical Node gpu-1 XIDErrors count=1 pods=ml/train-a(Job train)",
				"critical Job train DeviceUnhealthy count=2",
			},
			device: 1, workload: 1, class: 2,
		},
		{
			name: "non-accelerator faults never fold Pods",
			objs: []runtime.Object{
				faultTestNode("gpu-1", "KernelDeadlock", "ReadonlyFilesystem"),
				badDevicePod("ml", "train-a", "gpu-1", "train"),
			},
			rows: []string{
				"critical Node gpu-1 KernelDeadlock",
				"critical Node gpu-1 ReadonlyFilesystem",
				"critical Job train DeviceUnhealthy count=1",
			},
			device: 2, workload: 1, class: 3,
		},
		{
			name: "several accelerator faults make one row listing each Pod once",
			objs: []runtime.Object{
				faultTestNode("gpu-1", "NVLinkDown", xid, "GpuMemWatch", "KernelDeadlock"),
				badDevicePod("ml", "train-a", "gpu-1", "train"),
			},
			rows: []string{
				"critical Node gpu-1 GpuMemWatch more=XIDErrors,NVLinkDown count=1 pods=ml/train-a(Job train)",
				"critical Node gpu-1 KernelDeadlock",
			},
			device: 2, class: 2,
		},
		{
			name: "a warning fault takes its Pods' severity",
			objs: []runtime.Object{
				faultTestNode("gpu-1", "NVLinkDown"), faultTestNode("gpu-2", "NVLinkDown"),
				badDevicePod("ml", "train-a", "gpu-1", "train"),
			},
			rows: []string{
				"critical Node gpu-1 NVLinkDown count=1 pods=ml/train-a(Job train)",
				"warning Node gpu-2 NVLinkDown",
			},
			device: 2, class: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			seedNodeFaultCluster(t, tt.objs...)
			s := newAuthServer(auth.Config{Mode: "proxy"})
			nodeFaultUser(s, "admin", true, "ml", "other")
			got, _ := getNodeFaultAttention(t, s, "/api/gpus/workspace", "admin")
			if !slices.Equal(got.rows(), tt.rows) {
				t.Errorf("rows =\n%s\nwant\n%s", strings.Join(got.rows(), "\n"), strings.Join(tt.rows, "\n"))
			}
			if got.AttentionTotal != len(tt.rows) || got.DeviceAttentionCount != tt.device || got.WorkloadAttentionCount != tt.workload || got.WorkloadsInScope.AttentionCount != tt.workload {
				t.Errorf("counts total=%d device=%d workload=%d inScope=%d, want %d/%d/%d/%d", got.AttentionTotal, got.DeviceAttentionCount, got.WorkloadAttentionCount, got.WorkloadsInScope.AttentionCount, len(tt.rows), tt.device, tt.workload, tt.workload)
			}
			if len(got.Classes) != 1 || got.Classes[0].AttentionCount != tt.class {
				t.Errorf("classes = %+v, want one with attentionCount %d", got.Classes, tt.class)
			}
		})
	}
}

// A caller who can't read Nodes gets the same attention whether or not the
// node is faulted.
func TestGPUsAttentionNodeFaultHiddenWithoutNodeAccess(t *testing.T) {
	read := func(conds ...string) string {
		seedNodeFaultCluster(t, faultTestNode("gpu-1", conds...), faultTestNode("gpu-2"),
			badDevicePod("ml", "train-a", "gpu-1", "train"), badDevicePod("ml", "train-b", "gpu-2", "train"), badDevicePod("ml", "solo", "gpu-1", ""))
		s := newAuthServer(auth.Config{Mode: "proxy"})
		nodeFaultUser(s, "pods-only", false, "ml")
		got, raw := getNodeFaultAttention(t, s, "/api/gpus/workspace", "pods-only")
		if want := []string{"critical Job train DeviceUnhealthy count=2", "critical Pod solo DeviceUnhealthy count=1"}; !slices.Equal(got.rows(), want) {
			t.Fatalf("rows = %q, want %q", got.rows(), want)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		delete(body, "generatedAt")
		out, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	healthy, faulted := read(), read("GpuMemWatch")
	if healthy != faulted {
		t.Errorf("response reveals the node fault:\nhealthy %s\nfaulted %s", healthy, faulted)
	}
}

func TestGPUsAttentionNodeFaultListsOnlyReadablePods(t *testing.T) {
	seedNodeFaultCluster(t, faultTestNode("gpu-1", "GpuMemWatch"),
		badDevicePod("ml", "train-a", "gpu-1", "train"), badDevicePod("other", "hidden", "gpu-1", ""))
	s := newAuthServer(auth.Config{Mode: "proxy"})
	nodeFaultUser(s, "ml-only", true, "ml")
	got, raw := getNodeFaultAttention(t, s, "/api/gpus/workspace", "ml-only")
	if want := []string{"critical Node gpu-1 GpuMemWatch count=1 pods=ml/train-a(Job train)"}; !slices.Equal(got.rows(), want) {
		t.Errorf("rows = %q, want %q", got.rows(), want)
	}
	if strings.Contains(string(raw), "hidden") {
		t.Errorf("response names an unreadable Pod: %s", raw)
	}
}
