package k8s

import (
	"maps"
	"reflect"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/sveltos"
)

// SveltosDeliveryChangeNeedsSSE reports whether an update to a Sveltos delivery
// or managed cluster object changes what the GitOps board, profile detail, or
// cluster detail shows, independent of timeline storage.
func SveltosDeliveryChangeNeedsSSE(kind, group string, oldObj, newObj any, timelineDiffComputed bool) bool {
	oldU, newU, ok := unstructuredPair(oldObj, newObj)
	if !ok {
		return false
	}
	switch group {
	case sveltos.ConfigGroup:
		switch kind {
		case "ClusterProfile", "Profile":
			if !maps.Equal(oldU.GetLabels(), newU.GetLabels()) || !reflect.DeepEqual(oldU.GetOwnerReferences(), newU.GetOwnerReferences()) {
				return true
			}
			return !timelineDiffComputed && ComputeDiff(kind, oldU, newU) != nil
		case "ClusterSummary":
			if sveltosSummaryDisplayFieldsChanged(oldU, newU) {
				return true
			}
			return !timelineDiffComputed && ComputeDiff(kind, oldU, newU) != nil
		default:
			return false
		}
	case sveltos.ClusterGroup:
		if kind != "SveltosCluster" {
			return false
		}
		return !timelineDiffComputed && ComputeDiff(kind, oldU, newU) != nil
	case sveltos.CAPIGroup:
		if kind != "Cluster" {
			return false
		}
		if !maps.Equal(oldU.GetLabels(), newU.GetLabels()) {
			return true
		}
		return capiClusterPaused(oldU) != capiClusterPaused(newU)
	default:
		return false
	}
}

func capiClusterPaused(u *unstructured.Unstructured) bool {
	if paused, ok, _ := unstructured.NestedBool(u.Object, "spec", "paused"); ok && paused {
		return true
	}
	_, hasAnn := u.GetAnnotations()[sveltos.CAPIPauseAnnotation]
	return hasAnn
}

func sveltosSummaryDisplayFieldsChanged(oldU, newU *unstructured.Unstructured) bool {
	if !reflect.DeepEqual(oldU.GetOwnerReferences(), newU.GetOwnerReferences()) {
		return true
	}
	oldSpec, _, _ := unstructured.NestedMap(oldU.Object, "spec")
	newSpec, _, _ := unstructured.NestedMap(newU.Object, "spec")
	if !reflect.DeepEqual(oldSpec, newSpec) {
		return true
	}
	return !maps.Equal(sveltosSummaryBoardFeatureSnapshot(oldU), sveltosSummaryBoardFeatureSnapshot(newU))
}

type sveltosBoardFeatureSnapshot struct {
	rawStatus           string
	lastAppliedTime     string
	consecutiveFailures int64
}

func sveltosSummaryBoardFeatureSnapshot(u *unstructured.Unstructured) map[string]sveltosBoardFeatureSnapshot {
	items, _, _ := unstructured.NestedSlice(u.Object, "status", "featureSummaries")
	if len(items) == 0 {
		return nil
	}
	out := make(map[string]sveltosBoardFeatureSnapshot, len(items))
	for _, item := range items {
		fm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		ef := sveltos.EffectiveFeatureState(fm, false)
		if ef.FeatureID == "" {
			continue
		}
		out[ef.FeatureID] = sveltosBoardFeatureSnapshot{
			rawStatus:           ef.RawStatus,
			lastAppliedTime:     ef.LastAppliedTime,
			consecutiveFailures: ef.ConsecutiveFailures,
		}
	}
	return out
}
