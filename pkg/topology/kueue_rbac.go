package topology

import "sort"

const kueueWorkloadGroup = "kueue.x-k8s.io"

func isKueueWorkloadNode(n *Node) bool {
	return n.Kind == NodeKind("Workload") && nodeAPIGroupFromData(n) == kueueWorkloadGroup
}

// KueueWorkloadRBACTuples returns the distinct per-namespace SAR tuples needed
// to authorize Kueue Workload nodes present in the topology.
func (t *Topology) KueueWorkloadRBACTuples() []SARTuple {
	if t == nil {
		return nil
	}
	seen := map[string]bool{}
	var tuples []SARTuple
	for i := range t.Nodes {
		n := &t.Nodes[i]
		if !isKueueWorkloadNode(n) {
			continue
		}
		ns := nodeNamespaceFromData(n)
		if !seen[ns] {
			seen[ns] = true
			tuples = append(tuples, SARTuple{Group: kueueWorkloadGroup, Resource: "workloads", Namespace: ns})
		}
	}
	sort.Slice(tuples, func(i, j int) bool { return tuples[i].Namespace < tuples[j].Namespace })
	return tuples
}

// StripKueueWorkloadsExcept removes Kueue Workload nodes whose namespace is not
// authorized in allowed, along with their incident edges.
func (t *Topology) StripKueueWorkloadsExcept(allowed map[SARTuple]bool) {
	if t == nil {
		return
	}
	deny := map[string]bool{}
	for i := range t.Nodes {
		n := &t.Nodes[i]
		if !isKueueWorkloadNode(n) {
			continue
		}
		tuple := SARTuple{Group: kueueWorkloadGroup, Resource: "workloads", Namespace: nodeNamespaceFromData(n)}
		if !allowed[tuple] {
			deny[n.ID] = true
		}
	}
	t.StripNodeIDs(deny)
}
