package topology

import "testing"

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
