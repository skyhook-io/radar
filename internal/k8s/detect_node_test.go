package k8s

import (
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestDetectNodeProblems(t *testing.T) {
	tests := []struct {
		name         string
		nodes        []*corev1.Node
		wantCount    int
		wantSeverity string // first problem severity if any
		wantProblem  string // first problem type if any
	}{
		{
			name: "no problems",
			nodes: []*corev1.Node{
				{
					ObjectMeta: metav1.ObjectMeta{Name: "node1"},
					Status: corev1.NodeStatus{
						Conditions: []corev1.NodeCondition{
							{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
						},
					},
				},
			},
			wantCount: 0,
		},
		{
			name: "mixed problems",
			nodes: []*corev1.Node{
				{
					ObjectMeta: metav1.ObjectMeta{Name: "not-ready"},
					Status: corev1.NodeStatus{
						Conditions: []corev1.NodeCondition{
							{Type: corev1.NodeReady, Status: corev1.ConditionFalse},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Name: "cordoned"},
					Spec:       corev1.NodeSpec{Unschedulable: true},
					Status: corev1.NodeStatus{
						Conditions: []corev1.NodeCondition{
							{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
						},
					},
				},
			},
			wantCount:    1,
			wantSeverity: "critical",
			wantProblem:  "NotReady",
		},
		{
			name: "cordoned only",
			nodes: []*corev1.Node{
				{
					ObjectMeta: metav1.ObjectMeta{Name: "cordoned"},
					Spec:       corev1.NodeSpec{Unschedulable: true},
					Status: corev1.NodeStatus{
						Conditions: []corev1.NodeCondition{
							{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
						},
					},
				},
			},
			wantCount: 0,
		},
		{
			name: "pressure conditions",
			nodes: []*corev1.Node{
				{
					ObjectMeta: metav1.ObjectMeta{Name: "pressured"},
					Status: corev1.NodeStatus{
						Conditions: []corev1.NodeCondition{
							{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
							{Type: corev1.NodeMemoryPressure, Status: corev1.ConditionTrue},
							{Type: corev1.NodeDiskPressure, Status: corev1.ConditionTrue},
						},
					},
				},
			},
			wantCount:    2,
			wantSeverity: "critical",
			wantProblem:  "MemoryPressure",
		},
		{
			name: "not ready with pressure produces both",
			nodes: []*corev1.Node{
				{
					ObjectMeta: metav1.ObjectMeta{Name: "failing"},
					Status: corev1.NodeStatus{
						Conditions: []corev1.NodeCondition{
							{Type: corev1.NodeReady, Status: corev1.ConditionFalse, Message: "kubelet stopped"},
							{Type: corev1.NodeMemoryPressure, Status: corev1.ConditionTrue},
						},
					},
				},
			},
			wantCount:    2,
			wantSeverity: "critical",
			wantProblem:  "NotReady",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			problems := DetectNodeProblems(tt.nodes)
			if len(problems) != tt.wantCount {
				t.Errorf("DetectNodeProblems() returned %d problems, want %d", len(problems), tt.wantCount)
			}
			if tt.wantCount > 0 && len(problems) > 0 {
				if problems[0].Severity != tt.wantSeverity {
					t.Errorf("first problem severity = %q, want %q", problems[0].Severity, tt.wantSeverity)
				}
				if problems[0].Problem != tt.wantProblem {
					t.Errorf("first problem type = %q, want %q", problems[0].Problem, tt.wantProblem)
				}
			}
		})
	}
}

func TestDetectVersionSkew(t *testing.T) {
	tests := []struct {
		name    string
		nodes   []*corev1.Node
		wantNil bool
		wantMin string
		wantMax string
	}{
		{
			name:    "empty nodes",
			nodes:   nil,
			wantNil: true,
		},
		{
			name: "same version",
			nodes: []*corev1.Node{
				{Status: corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{KubeletVersion: "v1.28.3"}}},
				{Status: corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{KubeletVersion: "v1.28.5"}}},
			},
			wantNil: true, // same minor, different patch
		},
		{
			name: "different minor versions",
			nodes: []*corev1.Node{
				{ObjectMeta: metav1.ObjectMeta{Name: "node1"}, Status: corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{KubeletVersion: "v1.27.8"}}},
				{ObjectMeta: metav1.ObjectMeta{Name: "node2"}, Status: corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{KubeletVersion: "v1.28.3"}}},
			},
			wantNil: false,
			wantMin: "1.27",
			wantMax: "1.28",
		},
		{
			name: "same minor different patch is nil",
			nodes: []*corev1.Node{
				{Status: corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{KubeletVersion: "v1.29.0"}}},
				{Status: corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{KubeletVersion: "v1.29.4"}}},
			},
			wantNil: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DetectVersionSkew(tt.nodes)
			if tt.wantNil {
				if got != nil {
					t.Errorf("DetectVersionSkew() = %+v, want nil", got)
				}
				return
			}
			if got == nil {
				t.Fatal("DetectVersionSkew() = nil, want non-nil")
			}
			if got.MinVersion != tt.wantMin {
				t.Errorf("MinVersion = %q, want %q", got.MinVersion, tt.wantMin)
			}
			if got.MaxVersion != tt.wantMax {
				t.Errorf("MaxVersion = %q, want %q", got.MaxVersion, tt.wantMax)
			}
		})
	}
}

func TestNodeRemovalDoesNotHideFailures(t *testing.T) {
	now := time.Now().UTC()
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "removing"},
		Spec:       corev1.NodeSpec{Unschedulable: true, Taints: []corev1.Taint{{Key: "ToBeDeletedByClusterAutoscaler", Value: fmt.Sprint(now.Add(-time.Minute).Unix()), Effect: corev1.TaintEffectNoSchedule}}},
		Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionUnknown, LastTransitionTime: metav1.NewTime(now.Add(-10 * time.Second)), Message: "Kubelet stopped posting"}}},
	}
	if got := DetectNodeProblems([]*corev1.Node{node}); len(got) != 0 {
		t.Fatalf("normal removal reported as failure: %+v", got)
	}
	node.Status.Conditions[0].LastTransitionTime = metav1.NewTime(now.Add(-5 * time.Minute))
	if got := DetectNodeProblems([]*corev1.Node{node}); len(got) != 1 || got[0].Problem != "NotReady" || got[0].Severity != "critical" {
		t.Fatalf("preexisting failure hidden: %+v", got)
	}
	node.Status.Conditions[0].LastTransitionTime = metav1.NewTime(now.Add(-10 * time.Second))
	node.Status.Conditions = append(node.Status.Conditions, corev1.NodeCondition{Type: corev1.NodeDiskPressure, Status: corev1.ConditionTrue})
	if got := DetectNodeProblems([]*corev1.Node{node}); len(got) != 1 || got[0].Problem != "DiskPressure" {
		t.Fatalf("pressure hidden: %+v", got)
	}
	node.Status.Conditions = node.Status.Conditions[:1]
	node.Spec.Taints[0].Value = fmt.Sprint(now.Add(-15 * time.Minute).Unix())
	if got := DetectNodeProblems([]*corev1.Node{node}); len(got) != 1 || got[0].Problem != "Removal delayed" || got[0].Severity != "high" {
		t.Fatalf("delayed removal hidden: %+v", got)
	}
	node.Spec.Taints[0].Value = fmt.Sprint(now.Add(-31 * time.Minute).Unix())
	if got := DetectNodeProblems([]*corev1.Node{node}); len(got) != 1 || got[0].Severity != "critical" {
		t.Fatalf("long removal hidden: %+v", got)
	}
	node.DeletionTimestamp = &metav1.Time{Time: now.Add(-time.Minute)}
	if got := DetectNodeProblems([]*corev1.Node{node}); len(got) != 1 || got[0].Problem != "Removal delayed" || got[0].Severity != "critical" {
		t.Fatalf("deletion reset the removal clock: %+v", got)
	}
}

func TestDetectNodeFaultConditions(t *testing.T) {
	gpuNode := func(spec corev1.NodeSpec, conds ...corev1.NodeCondition) *corev1.Node {
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "gpu-1"},
			Spec:       spec,
			Status: corev1.NodeStatus{
				Conditions:  append([]corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}, conds...),
				Capacity:    corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("8")},
				Allocatable: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("7")},
			},
		}
	}
	tests := []struct {
		name         string
		node         *corev1.Node
		want         []string
		wantSeverity string
		wantReason   string
	}{
		{name: "fewer allocatable GPUs than capacity is not a problem", node: gpuNode(corev1.NodeSpec{})},
		{name: "plain cordon is not a problem", node: gpuNode(corev1.NodeSpec{Unschedulable: true})},
		{
			name: "NVSentinel fault",
			node: gpuNode(corev1.NodeSpec{}, corev1.NodeCondition{Type: "GpuMemWatch", Status: corev1.ConditionTrue, Reason: "GpuMemWatchIsNotHealthy", Message: "DBE detected"}),
			want: []string{"GpuMemWatch"}, wantSeverity: "critical",
			wantReason: "NVSentinel reports GpuMemWatch=True (GpuMemWatchIsNotHealthy): DBE detected",
		},
		{name: "NVSentinel recovered", node: gpuNode(corev1.NodeSpec{}, corev1.NodeCondition{Type: "GpuMemWatch", Status: corev1.ConditionFalse})},
		{name: "NVSentinel unknown", node: gpuNode(corev1.NodeSpec{}, corev1.NodeCondition{Type: "GpuMemWatch", Status: corev1.ConditionUnknown})},
		{
			name: "EKS False is the fault",
			node: gpuNode(corev1.NodeSpec{}, corev1.NodeCondition{Type: "AcceleratedHardwareReady", Status: corev1.ConditionFalse, Reason: "NvidiaXID79Error"}),
			want: []string{"AcceleratedHardwareReady"}, wantSeverity: "critical",
			wantReason: "EKS node monitoring agent reports AcceleratedHardwareReady=False (NvidiaXID79Error)",
		},
		{name: "EKS True is fine", node: gpuNode(corev1.NodeSpec{}, corev1.NodeCondition{Type: "AcceleratedHardwareReady", Status: corev1.ConditionTrue})},
		{
			name: "AKS NVLink inactive is a warning",
			node: gpuNode(corev1.NodeSpec{}, corev1.NodeCondition{Type: "NVLinkStatusInactive", Status: corev1.ConditionTrue}),
			want: []string{"NVLinkStatusInactive"}, wantSeverity: "high",
			wantReason: "AKS GPU health monitoring reports NVLinkStatusInactive=True",
		},
		{name: "unknown condition type ignored", node: gpuNode(corev1.NodeSpec{}, corev1.NodeCondition{Type: "VendorGpuWatch", Status: corev1.ConditionTrue})},
		{
			name: "quarantined node keeps its fault and raises no cordon problem",
			node: gpuNode(corev1.NodeSpec{Unschedulable: true}, corev1.NodeCondition{Type: "KernelDeadlock", Status: corev1.ConditionTrue, Reason: "DockerHung"}),
			want: []string{"KernelDeadlock"}, wantSeverity: "critical",
			wantReason: "node-problem-detector reports KernelDeadlock=True (DockerHung)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			problems := DetectNodeProblems([]*corev1.Node{tt.node})
			var got []string
			for _, p := range problems {
				got = append(got, p.Problem)
			}
			if fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Fatalf("problems %v, want %v", got, tt.want)
			}
			if len(problems) == 1 {
				p := problems[0]
				if p.Severity != tt.wantSeverity || p.Reason != tt.wantReason || p.Fault == nil {
					t.Fatalf("problem %+v", p)
				}
			}
		})
	}
}

// A namespace-filtered compose drops Node rows, so it must not pay for the
// cluster-wide accelerator Pod scan; the cluster-wide compose still links them.
func TestNodeFaultPodLinksOnlyOnClusterWideCompose(t *testing.T) {
	defer ResetTestState()
	if err := InitTestResourceCache(fake.NewClientset(NodeFaultTestObjects()...)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	scope := NewDetectScope()
	DetectProblemsInScope(GetResourceCache(), "ml", scope)
	if _, ok := scope.values["acceleratorPodsByNode"]; ok {
		t.Fatal("a namespace-filtered compose built the accelerator Pod index")
	}
	var refs []string
	for _, d := range DetectProblemsInScope(GetResourceCache(), "", scope) {
		if d.Kind == "Node" && d.Name == "gpu-1" {
			for _, r := range d.AffectedRefs {
				refs = append(refs, r.Namespace+"/"+r.Name)
			}
		}
	}
	if fmt.Sprint(refs) != "[ml/trainer other/hidden-trainer]" {
		t.Fatalf("gpu-1 affected Pods = %v", refs)
	}
}
