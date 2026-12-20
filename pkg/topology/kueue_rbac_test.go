package topology

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestKueueWorkloadRBACTuplesAndStrip(t *testing.T) {
	topo := &Topology{
		Nodes: []Node{
			{ID: "job/ml/train", Kind: KindJob, Name: "train", Data: map[string]any{"namespace": "ml"}},
			{ID: "workload/ml/job-train-1/kueue.x-k8s.io", Kind: NodeKind("Workload"), Name: "job-train-1", Data: map[string]any{
				"namespace": "ml", "apiVersion": "kueue.x-k8s.io/v1beta2",
			}},
			{ID: "workload/denied/job-other-1/kueue.x-k8s.io", Kind: NodeKind("Workload"), Name: "job-other-1", Data: map[string]any{
				"namespace": "denied", "apiVersion": "kueue.x-k8s.io/v1beta1",
			}},
			{ID: "workload/denied/foreign-1/example.com", Kind: NodeKind("Workload"), Name: "foreign-1", Data: map[string]any{
				"namespace": "denied", "apiVersion": "example.com/v1",
			}},
		},
		Edges: []Edge{
			{ID: "e1", Source: "job/ml/train", Target: "workload/ml/job-train-1/kueue.x-k8s.io", Type: EdgeManages},
			{ID: "e2", Source: "job/ml/train", Target: "workload/denied/job-other-1/kueue.x-k8s.io", Type: EdgeManages},
			{ID: "e3", Source: "job/ml/train", Target: "workload/denied/foreign-1/example.com", Type: EdgeManages},
		},
	}

	tuples := topo.KueueWorkloadRBACTuples()
	wantTuples := []SARTuple{
		{Group: "kueue.x-k8s.io", Resource: "workloads", Namespace: "denied"},
		{Group: "kueue.x-k8s.io", Resource: "workloads", Namespace: "ml"},
	}
	if len(tuples) != len(wantTuples) || tuples[0] != wantTuples[0] || tuples[1] != wantTuples[1] {
		t.Fatalf("KueueWorkloadRBACTuples() = %+v, want %+v", tuples, wantTuples)
	}

	topo.StripKueueWorkloadsExcept(map[SARTuple]bool{
		{Group: "kueue.x-k8s.io", Resource: "workloads", Namespace: "ml"}: true,
	})

	if nodeByID(topo.Nodes, "workload/ml/job-train-1/kueue.x-k8s.io") == nil {
		t.Fatal("authorized Kueue Workload was stripped")
	}
	if nodeByID(topo.Nodes, "workload/denied/job-other-1/kueue.x-k8s.io") != nil {
		t.Fatal("unauthorized Kueue Workload survived strip")
	}
	if nodeByID(topo.Nodes, "workload/denied/foreign-1/example.com") == nil {
		t.Fatal("unrelated example.com Workload was stripped")
	}
	if len(topo.Edges) != 2 {
		t.Fatalf("edges = %+v, want 2 remaining edges", topo.Edges)
	}
}

// Prove that real Builder-enrolled Kueue Workload nodes (via generic owner
// pass) match KueueWorkloadRBACTuples and StripKueueWorkloadsExcept end-to-end.
func TestKueueWorkloadRBACMatchesRealBuilderNodes(t *testing.T) {
	workloadGVR := schema.GroupVersionResource{Group: "kueue.x-k8s.io", Version: "v1beta2", Resource: "workloads"}
	root := testJobSetRoot("ml", "train", "jobset-uid", nil, nil)
	workload := genericIdentityObject(workloadGVR, "Workload", "ml", "jobset-train-abc12", jobSetOwnerRef("train", "jobset-uid"))
	dynamic := &genericIdentityDynamic{
		watched:   []schema.GroupVersionResource{jobSetTestGVR, workloadGVR},
		kinds:     map[schema.GroupVersionResource]string{jobSetTestGVR: "JobSet", workloadGVR: "Workload"},
		resources: map[schema.GroupVersionResource][]*unstructured.Unstructured{jobSetTestGVR: {root}, workloadGVR: {workload}},
		listCalls: map[schema.GroupVersionResource]int{},
	}

	topo := buildJobSetTopology(t, &mockProvider{}, dynamic, DefaultBuildOptions())
	tuples := topo.KueueWorkloadRBACTuples()
	want := SARTuple{Group: "kueue.x-k8s.io", Resource: "workloads", Namespace: "ml"}
	if len(tuples) != 1 || tuples[0] != want {
		t.Fatalf("KueueWorkloadRBACTuples() on real builder output = %+v, want [%+v]", tuples, want)
	}

	// Authorized caller keeps the JobSet -> Workload edge.
	authorized := buildJobSetTopology(t, &mockProvider{}, dynamic, DefaultBuildOptions())
	authorized.StripKueueWorkloadsExcept(map[SARTuple]bool{want: true})
	if nodeByID(authorized.Nodes, "workload/ml/jobset-train-abc12/kueue.x-k8s.io") == nil {
		t.Fatal("authorized real-builder Kueue Workload was stripped")
	}

	// Unauthorized caller loses the Workload node and its manages edge while keeping the JobSet.
	topo.StripKueueWorkloadsExcept(map[SARTuple]bool{})
	if nodeByID(topo.Nodes, "workload/ml/jobset-train-abc12/kueue.x-k8s.io") != nil {
		t.Fatal("unauthorized real-builder Kueue Workload survived strip")
	}
	if nodeByID(topo.Nodes, "jobset/ml/train/jobset.x-k8s.io") == nil {
		t.Fatal("parent JobSet was stripped when stripping its Workload")
	}
	if got := managesTargets(topo, "jobset/ml/train/jobset.x-k8s.io"); len(got) != 0 {
		t.Fatalf("manages edges to stripped Workload remained: %v", got)
	}
}
