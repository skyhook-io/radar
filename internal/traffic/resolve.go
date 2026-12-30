package traffic

import (
	"github.com/skyhook-io/radar/internal/k8s"
)

// ResolveFlowWorkloads sets each pod endpoint's workload from Radar's pod
// cache: the controller that ultimately owns it, through ReplicaSets and
// Jobs. A source's own answer is kept for a pod the cache does not hold —
// one already deleted, or in a namespace Radar cannot list.
func ResolveFlowWorkloads(cache *k8s.ResourceCache, flows []Flow) []Flow {
	if cache == nil || cache.Pods() == nil {
		return flows
	}
	pods := cache.Pods()
	type owner struct{ kind, name string }
	resolved := map[string]*owner{}
	resolve := func(e *Endpoint) {
		if e.Kind != EndpointKindPod || e.Namespace == "" || e.Name == "" {
			return
		}
		key := e.Namespace + "/" + e.Name
		o, seen := resolved[key]
		if !seen {
			if pod, err := pods.Pods(e.Namespace).Get(e.Name); err == nil {
				// A pod nothing owns is its own unit, and so is a static pod,
				// which the kubelet marks as owned by its Node: grouping by
				// that would put a node's control-plane pods into one box.
				// Either way a stale guess from the source must not group it
				// with something else.
				o = &owner{}
				if top := k8s.TopOwnerForPod(cache, pod); top != nil && top.Kind != "Node" {
					o = &owner{kind: top.Kind, name: top.Name}
				}
			}
			resolved[key] = o
		}
		if o != nil {
			e.Workload, e.WorkloadKind = o.name, o.kind
		}
	}
	for i := range flows {
		resolve(&flows[i].Source)
		resolve(&flows[i].Destination)
	}
	return flows
}
