package resourceactions

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

const (
	maxNamedClaims        = 5
	scaleDownClaimsBudget = 2 * time.Second
)

// deletedClaimOrdinals returns the pod numbers, from first up to but not
// including end, whose claims Kubernetes deletes when sts scales from current to replicas.
func deletedClaimOrdinals(sts *appsv1.StatefulSet, current, replicas int64) (first, end int64) {
	policy := sts.Spec.PersistentVolumeClaimRetentionPolicy
	if policy == nil || policy.WhenScaled != appsv1.DeletePersistentVolumeClaimRetentionPolicyType || len(sts.Spec.VolumeClaimTemplates) == 0 {
		return 0, 0
	}
	start := int64(0)
	if sts.Spec.Ordinals != nil {
		start = int64(sts.Spec.Ordinals.Start)
	}
	return start + replicas, start + current
}

// ScaleDownClaimWarnings warns when scaling sts from current to replicas deletes
// claims. It names the ones the caller's own client can list, and still warns when
// that fails or finds none, because a claim can appear before the scale does.
func ScaleDownClaimWarnings(ctx context.Context, client dynamic.Interface, sts *appsv1.StatefulSet, current, replicas int64) []pkgactions.Warning {
	first, end := deletedClaimOrdinals(sts, current, replicas)
	if first >= end {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, scaleDownClaimsBudget)
	defer cancel()
	which := ". Radar could not list the claims to name them."
	list, err := client.Resource(corev1.SchemeGroupVersion.WithResource("persistentvolumeclaims")).Namespace(sts.Namespace).List(ctx, metav1.ListOptions{})
	if err == nil {
		// Matched by name: a claim has no owner reference to its Pod until that Pod is being removed.
		claims := map[int64][]string{}
		count := 0
		for i := range list.Items {
			name := list.Items[i].GetName()
			for _, template := range sts.Spec.VolumeClaimTemplates {
				prefix := template.Name + "-" + sts.Name + "-"
				ordinal, _ := strconv.ParseInt(strings.TrimPrefix(name, prefix), 10, 64)
				if ordinal >= first && ordinal < end && name == prefix+strconv.FormatInt(ordinal, 10) {
					claims[ordinal] = append(claims[ordinal], name)
					count++
				}
			}
		}
		var names []string
		for _, ordinal := range slices.Sorted(maps.Keys(claims)) {
			names = append(names, claims[ordinal]...)
		}
		which = ": " + strings.Join(names[:min(count, maxNamedClaims)], ", ")
		if count > maxNamedClaims {
			which += fmt.Sprintf(" and %d more", count-maxNamedClaims)
		}
		which += "."
		if count == 0 {
			which = ". Radar found none right now."
		}
	}
	return []pkgactions.Warning{{
		Code:     "deletes_pvcs",
		Severity: pkgactions.WarningSeverityWarn,
		Message: "Scaling down also deletes the PersistentVolumeClaims created for the removed pods" + which +
			" What happens to the data depends on each volume's reclaim policy: Delete removes the volume and its data, Retain keeps them.",
	}}
}
