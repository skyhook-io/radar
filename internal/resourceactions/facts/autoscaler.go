package facts

import (
	"cmp"
	"slices"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/cache"

	"github.com/skyhook-io/radar/pkg/configrefs"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

var (
	kindHPA          = resourceid.GroupKind{Group: "autoscaling", Kind: "HorizontalPodAutoscaler"}
	kindScaledObject = resourceid.GroupKind{Group: "keda.sh", Kind: "ScaledObject"}
)

// AutoscalerValue holds the coordinates of readable HPA / KEDA ScaledObject
// controllers managing spec.replicas on the scale target.
type AutoscalerValue struct {
	Controllers []resourceid.Ref
}

func readAutoscaler(session relations.Session, access ownership.Access, target resourceid.Ref) *Fact[AutoscalerValue] {
	catalog := session.Catalog()
	scope := ownership.InNamespace(target.Namespace)
	var controllers []resourceid.Ref
	var reasons []readreason.Code

	for _, gk := range []resourceid.GroupKind{kindHPA, kindScaledObject} {
		served, reason := kindServed(catalog, gk)
		if !served {
			if reason != "" {
				reasons = append(reasons, reason)
			}
			continue
		}
		// Check access before reading the cache so denied callers get no existence oracle.
		if reason := accessDenyReason(access.CanRead(gk, target.Namespace)); reason != "" {
			reasons = append(reasons, reason)
			continue
		}

		read := session.Indexed(gk, cache.NamespaceIndex, []string{target.Namespace}, scope)
		for _, g := range read.Gaps {
			reasons = append(reasons, cmp.Or(g.Reason, readreason.ReadError))
		}
		for _, item := range read.Objects {
			if autoscalerTargets(gk, item.Object, target) {
				controllers = append(controllers, item.Ref)
			}
		}
	}

	if len(controllers) > 0 {
		// KEDA ScaledObjects ("keda.sh") before HPAs ("autoscaling"), then by name.
		slices.SortFunc(controllers, func(a, b resourceid.Ref) int {
			return cmp.Or(cmp.Compare(b.Group, a.Group), cmp.Compare(a.Name, b.Name))
		})
		return &Fact[AutoscalerValue]{State: StateKnown, Value: &AutoscalerValue{Controllers: controllers}}
	}
	if len(reasons) > 0 {
		return incompleteFact[AutoscalerValue](primaryReason(reasons))
	}
	return &Fact[AutoscalerValue]{State: StateKnown}
}

func autoscalerTargets(gk resourceid.GroupKind, obj any, target resourceid.Ref) bool {
	switch gk {
	case kindHPA:
		hpa, ok := obj.(*autoscalingv2.HorizontalPodAutoscaler)
		if !ok {
			return false
		}
		ref, ok := configrefs.HPAScaleTarget(hpa)
		return ok && ref.Ref == target
	case kindScaledObject:
		so, ok := obj.(*unstructured.Unstructured)
		if !ok {
			return false
		}
		ref, ok := configrefs.KEDAScaleTargetRef(so)
		return ok && ref.Ref == target
	}
	return false
}
