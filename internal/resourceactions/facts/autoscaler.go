package facts

import (
	"cmp"
	"math"
	"slices"
	"strings"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/cache"

	"github.com/skyhook-io/radar/pkg/configrefs"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

const (
	AutoscalerTypeHPA  = "hpa"
	AutoscalerTypeKEDA = "keda"
)

var (
	kindHPA          = resourceid.GroupKind{Group: "autoscaling", Kind: "HorizontalPodAutoscaler"}
	kindScaledObject = resourceid.GroupKind{Group: "keda.sh", Kind: "ScaledObject"}
)

// AutoscalerController describes one readable HPA or KEDA ScaledObject owning
// spec.replicas for the scale target.
type AutoscalerController struct {
	Type            string `json:"type"`
	Group           string `json:"group"`
	Kind            string `json:"kind"`
	Namespace       string `json:"namespace"`
	Name            string `json:"name"`
	MinReplicas     *int32 `json:"minReplicas,omitempty"`
	MaxReplicas     *int32 `json:"maxReplicas,omitempty"`
	CurrentReplicas *int32 `json:"currentReplicas,omitempty"`
	DesiredReplicas *int32 `json:"desiredReplicas,omitempty"`
	Paused          *bool  `json:"paused,omitempty"`
	ManagedByKEDA   bool   `json:"managedByKeda,omitempty"`
}

// AutoscalerValue holds the autoscaler(s) known to manage spec.replicas on the
// target workload.
type AutoscalerValue struct {
	Controllers []AutoscalerController `json:"controllers"`
}

// AutoscalerFact is the outcome of the autoscaler fact lookup:
//   - State == StateKnown && Value != nil: one or more readable autoscalers found.
//   - State == StateKnown && Value == nil: all served autoscaler kinds were checked
//     with caller authorization and complete caches, and none targeted the workload.
//   - State == StateIncomplete: at least one served autoscaler kind could not be
//     checked (Reason carries the primary pkg/readreason code).
type AutoscalerFact struct {
	State  State
	Value  *AutoscalerValue
	Reason readreason.Code
}

// Present reports whether a known autoscaler manages spec.replicas.
func (f *AutoscalerFact) Present() bool {
	return f != nil && f.State == StateKnown && f.Value != nil && len(f.Value.Controllers) > 0
}

// Absent reports whether the lookup proved no served autoscaler targets the workload.
func (f *AutoscalerFact) Absent() bool {
	return f != nil && f.State == StateKnown && (f.Value == nil || len(f.Value.Controllers) == 0)
}

func incompleteAutoscaler(reason readreason.Code) *AutoscalerFact {
	if reason == "" {
		reason = readreason.ReadError
	}
	return &AutoscalerFact{State: StateIncomplete, Reason: reason}
}

func readAutoscaler(session relations.Session, access ownership.Access, target resourceid.Ref) *AutoscalerFact {
	catalog := session.Catalog()
	scope := ownership.InNamespace(target.Namespace)
	var controllers []AutoscalerController
	var reasons []readreason.Code

	for _, gk := range []resourceid.GroupKind{kindHPA, kindScaledObject} {
		if catalog.Ambiguous(gk) {
			reasons = append(reasons, readreason.ReadError)
			continue
		}
		if _, served := catalog.Kind(gk); !served {
			if !catalog.CoversGroup(gk.Group) {
				reasons = append(reasons, readreason.ReadError)
			}
			continue
		}
		// Check caller access before inspecting the cache so denied callers
		// never get a different answer depending on whether an autoscaler exists.
		switch access.CanRead(gk, target.Namespace) {
		case ownership.Allowed:
		case ownership.Undecided:
			reasons = append(reasons, readreason.UserPermissionCheckFailed)
			continue
		default:
			reasons = append(reasons, readreason.UserForbidden)
			continue
		}

		read := session.Indexed(gk, cache.NamespaceIndex, []string{target.Namespace}, scope)
		for _, g := range read.Gaps {
			if g.Reason != "" {
				reasons = append(reasons, g.Reason)
			} else {
				reasons = append(reasons, readreason.ReadError)
			}
		}
		for _, item := range read.Objects {
			switch gk {
			case kindHPA:
				hpa, ok := item.Object.(*autoscalingv2.HorizontalPodAutoscaler)
				if !ok {
					continue
				}
				ref, ok := configrefs.HPAScaleTarget(hpa)
				if !ok || ref.Ref != target {
					continue
				}
				controllers = append(controllers, hpaController(hpa))
			case kindScaledObject:
				so, ok := item.Object.(*unstructured.Unstructured)
				if !ok {
					continue
				}
				ref, ok := configrefs.KEDAScaleTargetRef(so)
				if !ok || ref.Ref != target {
					continue
				}
				controllers = append(controllers, kedaController(so))
			}
		}
	}

	if len(controllers) > 0 {
		slices.SortFunc(controllers, func(a, b AutoscalerController) int {
			return cmp.Or(
				cmp.Compare(autoscalerTypeRank(a.Type), autoscalerTypeRank(b.Type)),
				cmp.Compare(a.Name, b.Name),
			)
		})
		return &AutoscalerFact{
			State: StateKnown,
			Value: &AutoscalerValue{Controllers: controllers},
		}
	}
	if len(reasons) > 0 {
		return incompleteAutoscaler(primaryReason(reasons))
	}
	return &AutoscalerFact{State: StateKnown}
}

func autoscalerTypeRank(t string) int {
	if t == AutoscalerTypeKEDA {
		return 0
	}
	return 1
}

func hpaController(hpa *autoscalingv2.HorizontalPodAutoscaler) AutoscalerController {
	ctrl := AutoscalerController{
		Type:            AutoscalerTypeHPA,
		Group:           kindHPA.Group,
		Kind:            kindHPA.Kind,
		Namespace:       hpa.Namespace,
		Name:            hpa.Name,
		MaxReplicas:     int32Ptr(hpa.Spec.MaxReplicas),
		CurrentReplicas: int32Ptr(hpa.Status.CurrentReplicas),
		DesiredReplicas: int32Ptr(hpa.Status.DesiredReplicas),
		ManagedByKEDA:   isKEDAOwnedHPA(hpa),
	}
	if hpa.Spec.MinReplicas != nil {
		ctrl.MinReplicas = int32Ptr(*hpa.Spec.MinReplicas)
	}
	return ctrl
}

func isKEDAOwnedHPA(hpa *autoscalingv2.HorizontalPodAutoscaler) bool {
	for _, or := range hpa.OwnerReferences {
		if or.Controller != nil && *or.Controller &&
			or.Kind == kindScaledObject.Kind &&
			resourceid.GroupFromAPIVersion(or.APIVersion) == kindScaledObject.Group {
			return true
		}
	}
	return false
}

func kedaController(so *unstructured.Unstructured) AutoscalerController {
	ctrl := AutoscalerController{
		Type:      AutoscalerTypeKEDA,
		Group:     kindScaledObject.Group,
		Kind:      kindScaledObject.Kind,
		Namespace: so.GetNamespace(),
		Name:      so.GetName(),
	}
	if v, ok := nestedInt32(so.Object, "spec", "minReplicaCount"); ok {
		ctrl.MinReplicas = int32Ptr(v)
	}
	if v, ok := nestedInt32(so.Object, "spec", "maxReplicaCount"); ok {
		ctrl.MaxReplicas = int32Ptr(v)
	}
	if paused, ok := kedaPaused(so.GetAnnotations()); ok {
		ctrl.Paused = boolPtr(paused)
	}
	return ctrl
}

func kedaPaused(annotations map[string]string) (bool, bool) {
	if len(annotations) == 0 {
		return false, false
	}
	if v, ok := annotations["autoscaling.keda.sh/paused"]; ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	}
	if v, ok := annotations["autoscaling.keda.sh/paused-replicas"]; ok && strings.TrimSpace(v) != "" {
		return true, true
	}
	return false, false
}

func nestedInt32(obj map[string]any, fields ...string) (int32, bool) {
	v, found, err := unstructured.NestedInt64(obj, fields...)
	if err != nil || !found || v < math.MinInt32 || v > math.MaxInt32 {
		return 0, false
	}
	return int32(v), true
}

func int32Ptr(v int32) *int32 { return &v }
func boolPtr(v bool) *bool    { return &v }

func primaryReason(reasons []readreason.Code) readreason.Code {
	if p := readreason.Primary(reasons); p != "" {
		return p
	}
	return readreason.ReadError
}
