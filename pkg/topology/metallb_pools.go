package topology

import (
	"cmp"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// metalLBPoolName is the MetalLB pool a LoadBalancer Service's address came
// from, or "". Older MetalLB releases wrote the metallb.universe.tf name.
func metalLBPoolName(svc *corev1.Service) string {
	if svc == nil || svc.Spec.Type != corev1.ServiceTypeLoadBalancer || len(svc.Status.LoadBalancer.Ingress) == 0 {
		return ""
	}
	return cmp.Or(svc.Annotations["metallb.io/ip-allocated-from-pool"], svc.Annotations["metallb.universe.tf/ip-allocated-from-pool"])
}

// coverMetalLB marks what a MetalLB link couldn't cover, on the answer and on
// the field that lists the link.
func (n *neighborhood) coverMetalLB(field string, c relations.Coverage) {
	n.cover("direct", c)
	n.extras.cover(field, c)
}

// allowedMetalLB is allowed for an object that field would list.
func (n *neighborhood) allowedMetalLB(field string, r resourceid.Ref) bool {
	switch n.decide(r) {
	case ownership.Allowed:
		return true
	case ownership.Undecided:
		n.coverMetalLB(field, relations.Coverage{NotChecked: []ownership.Gap{{Kind: r.GroupKind(), Reason: readreason.UserPermissionCheckFailed}}})
	default:
		n.coverMetalLB(field, relations.Coverage{Narrowed: true})
	}
	return false
}

// metalLBPoolsNamed are the IPAddressPools with this name in every namespace,
// read with Radar's identity: a Service's annotation names no namespace, so it
// identifies a pool only when no other shares the name, whether or not the
// caller may see that other one. ok is false when some pools couldn't be read.
func (n *neighborhood) metalLBPoolsNamed(session relations.Session, field, name string) (refs []resourceid.Ref, ok bool) {
	read := session.Indexed(relations.KindMetalLBPool, "", nil, ownership.SearchScope{AllNamespaces: true})
	if len(read.Gaps) > 0 {
		for _, gap := range read.Gaps {
			// Without its namespace, which the caller may not be allowed to know.
			n.coverMetalLB(field, relations.Coverage{NotChecked: []ownership.Gap{{Kind: gap.Kind, Reason: gap.Reason}}})
		}
		return nil, false
	}
	for _, o := range read.Objects {
		if o.Ref.Name == name {
			refs = append(refs, o.Ref)
		}
	}
	return refs, true
}

// metalLBPools links a LoadBalancer Service and the IPAddressPool MetalLB
// recorded as the source of its address, in both directions, only when exactly
// one pool has that name.
func (n *neighborhood) metalLBPools(session relations.Session, subject resourceid.Ref, obj runtime.Object, rel *Relationships) {
	switch subject.GroupKind() {
	case resourceid.GroupKind{Kind: "Service"}:
		svc, _ := obj.(*corev1.Service)
		name := metalLBPoolName(svc)
		if name == "" {
			return
		}
		pools, ok := n.metalLBPoolsNamed(session, "Dependencies", name)
		if ok && len(pools) == 1 && n.allowedMetalLB("Dependencies", pools[0]) {
			rel.Dependencies = appendResourceRef(rel.Dependencies, refOf(pools[0]))
		}
	case relations.KindMetalLBPool:
		if pools, ok := n.metalLBPoolsNamed(session, "Dependents", subject.Name); !ok || len(pools) != 1 || pools[0] != subject {
			return
		}
		serviceKind := resourceid.GroupKind{Kind: "Service"}
		if _, all := n.access.Namespaces(); !all || n.access.CanRead(serviceKind, "") == ownership.Denied {
			// Only Services in the caller's namespaces are read.
			n.coverMetalLB("Dependents", relations.Coverage{Narrowed: true})
		}
		provider := relationDirectProvider{session: session, n: n}
		services, err := provider.objects(serviceKind)
		if err != nil {
			// The read recorded its gap; the Services it did return still stand.
			for _, gap := range n.coverage["direct"].NotChecked {
				if gap.Kind == serviceKind {
					n.extras.cover("Dependents", relations.Coverage{NotChecked: []ownership.Gap{gap}})
				}
			}
		}
		for _, o := range services {
			svc, ok := o.(*corev1.Service)
			if !ok || metalLBPoolName(svc) != subject.Name {
				continue
			}
			if ref := resourceid.NewRef("", "Service", svc.Namespace, svc.Name); n.allowedMetalLB("Dependents", ref) {
				rel.Dependents = appendResourceRef(rel.Dependents, refOf(ref))
			}
		}
	}
}
