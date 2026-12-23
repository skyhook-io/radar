package resourceactions

import (
	"context"
	"fmt"
	"slices"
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
	scaleDownClaimsBudget = 5 * time.Second
)

// scaleDownClaims names the claims Kubernetes deletes when sts scales down to
// replicas. The names come from the templates because a claim carries no owner
// reference to its Pod until that Pod is being removed.
func scaleDownClaims(sts *appsv1.StatefulSet, replicas int64) []string {
	policy := sts.Spec.PersistentVolumeClaimRetentionPolicy
	if policy == nil || policy.WhenScaled != appsv1.DeletePersistentVolumeClaimRetentionPolicyType {
		return nil
	}
	current, start := int64(1), int64(0)
	if sts.Spec.Replicas != nil {
		current = int64(*sts.Spec.Replicas)
	}
	if sts.Spec.Ordinals != nil {
		start = int64(sts.Spec.Ordinals.Start)
	}
	var names []string
	for ordinal := start + replicas; ordinal < start+current; ordinal++ {
		for _, template := range sts.Spec.VolumeClaimTemplates {
			names = append(names, fmt.Sprintf("%s-%s-%d", template.Name, sts.Name, ordinal))
		}
	}
	return names
}

// ScaleDownClaimWarnings warns when scaling sts to replicas deletes claims, and
// returns nil when none that exist would be. It lists claims with the caller's own
// client and warns without names when that fails.
func ScaleDownClaimWarnings(ctx context.Context, client dynamic.Interface, sts *appsv1.StatefulSet, replicas int64) []pkgactions.Warning {
	claims := scaleDownClaims(sts, replicas)
	if len(claims) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, scaleDownClaimsBudget)
	defer cancel()
	which := ". Radar could not list the claims to name them."
	list, err := client.Resource(corev1.SchemeGroupVersion.WithResource("persistentvolumeclaims")).Namespace(sts.Namespace).List(ctx, metav1.ListOptions{})
	if err == nil {
		existing := make(map[string]bool, len(list.Items))
		for i := range list.Items {
			existing[list.Items[i].GetName()] = true
		}
		claims = slices.DeleteFunc(claims, func(name string) bool { return !existing[name] })
		if len(claims) == 0 {
			return nil
		}
		which = ": " + strings.Join(claims[:min(len(claims), maxNamedClaims)], ", ")
		if more := len(claims) - maxNamedClaims; more > 0 {
			which += fmt.Sprintf(" and %d more", more)
		}
		which += "."
	}
	return []pkgactions.Warning{{
		Code:     "deletes_pvcs",
		Severity: pkgactions.WarningSeverityWarn,
		Message: "Scaling down also deletes the PersistentVolumeClaims created for the removed pods" + which +
			" What happens to the data depends on each volume's reclaim policy: Delete removes the volume and its data, Retain keeps them.",
	}}
}
