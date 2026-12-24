package sveltos

import (
	"github.com/skyhook-io/radar/pkg/prune"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

var (
	lastAppliedAnnotationPath = []string{"metadata", "annotations", "kubectl.kubernetes.io/last-applied-configuration"}

	profileStrip = prune.Profile{
		Drop: [][]string{lastAppliedAnnotationPath},
		ElementDrops: []prune.ElementDrop{
			{Path: []string{"spec", "helmCharts"}, Keys: []string{"values"}},
			{Path: []string{"spec", "kustomizationRefs"}, Keys: []string{"values"}},
			{Path: []string{"spec", "patches"}, Keys: []string{"patch"}},
		},
	}

	summaryStrip = prune.Profile{
		Drop: [][]string{lastAppliedAnnotationPath},
		ElementDrops: []prune.ElementDrop{
			{Path: []string{"spec", "clusterProfileSpec", "helmCharts"}, Keys: []string{"values"}},
			{Path: []string{"spec", "clusterProfileSpec", "kustomizationRefs"}, Keys: []string{"values"}},
			{Path: []string{"spec", "clusterProfileSpec", "patches"}, Keys: []string{"patch"}},
		},
	}

	clusterStrip = prune.Profile{
		Drop: [][]string{lastAppliedAnnotationPath, {"spec", "data"}},
	}
)

// StripInlineConfig removes inline Helm/Kustomize values, patch bodies,
// last-applied-configuration annotations, and SveltosCluster spec.data from
// obj in place. Callers holding shared informer objects must deep-copy before
// calling StripInlineConfig. Non-Sveltos objects and nil are ignored.
func StripInlineConfig(obj *unstructured.Unstructured) {
	if obj == nil || obj.Object == nil {
		return
	}
	group := resourceid.GroupFromAPIVersion(obj.GetAPIVersion())
	kind := obj.GetKind()
	switch {
	case group == ConfigGroup && (kind == "ClusterProfile" || kind == "Profile"):
		prune.ApplyInPlace(obj.Object, profileStrip)
	case group == ConfigGroup && kind == "ClusterSummary":
		prune.ApplyInPlace(obj.Object, summaryStrip)
	case group == ClusterGroup && kind == "SveltosCluster":
		prune.ApplyInPlace(obj.Object, clusterStrip)
	}
}
