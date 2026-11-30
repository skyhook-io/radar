package facts

import (
	"cmp"

	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

var (
	kindHPA          = resourceid.GroupKind{Group: "autoscaling", Kind: "HorizontalPodAutoscaler"}
	kindScaledObject = resourceid.GroupKind{Group: "keda.sh", Kind: "ScaledObject"}
)

// replicaAutoscalers projects relations.Autoscalers to replica-owning sources
// (KEDA ScaledObject before HPA, excluding VPA which tunes resources rather
// than spec.replicas).
var replicaAutoscalers = func() *relations.Family {
	f := *relations.Autoscalers
	var keda, hpa []relations.Source
	for _, src := range relations.Autoscalers.Sources {
		switch src.Kind {
		case kindScaledObject:
			keda = append(keda, src)
		case kindHPA:
			hpa = append(hpa, src)
		}
	}
	f.Sources = append(keda, hpa...)
	return &f
}()

// AutoscalerValue holds the coordinates of readable HPA / KEDA ScaledObject
// controllers that Radar found targeting spec.replicas on the scale target.
// A non-empty list is positive evidence, not a claim of complete inventory.
type AutoscalerValue struct {
	Controllers []resourceid.Ref
}

func readAutoscaler(session relations.Session, access ownership.Access, target resourceid.Ref, fetched runtime.Object) *Fact[AutoscalerValue] {
	if fetched == nil {
		if _, read := session.Borrow(target); read.State != ownership.Present {
			if read.State == ownership.Unavailable {
				return incompleteFact[AutoscalerValue](read.Gap.Reason)
			}
			return incompleteFact[AutoscalerValue](readreason.ObjectNotFound)
		}
	}

	catalog := session.Catalog()
	var allowed []relations.Source
	var reasons []readreason.Code

	for _, src := range replicaAutoscalers.Sources {
		served, reason := kindServed(catalog, src.Kind)
		if !served {
			if reason != "" {
				reasons = append(reasons, reason)
			}
			continue
		}
		// Check access before reading the cache so denied callers get no existence oracle.
		if reason := accessDenyReason(access.CanRead(src.Kind, target.Namespace)); reason != "" {
			reasons = append(reasons, reason)
			continue
		}
		allowed = append(allowed, src)
	}

	var controllers []resourceid.Ref
	if len(allowed) > 0 {
		fam := *replicaAutoscalers
		fam.Sources = allowed
		ans := relations.NewView(session, access).WithLimit(0).Referrers(&fam, target, fetched)
		for _, g := range ans.Coverage.NotChecked {
			reasons = append(reasons, cmp.Or(g.Reason, readreason.ReadError))
		}
		if ans.Coverage.Narrowed {
			reasons = append(reasons, readreason.UserForbidden)
		}
		for _, ref := range ans.Referrers {
			controllers = append(controllers, ref.Ref)
		}
	}

	if len(controllers) > 0 {
		return &Fact[AutoscalerValue]{State: StateKnown, Value: &AutoscalerValue{Controllers: controllers}}
	}
	if len(reasons) > 0 {
		return incompleteFact[AutoscalerValue](primaryReason(reasons))
	}
	return &Fact[AutoscalerValue]{State: StateKnown}
}
