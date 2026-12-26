package server

import (
	"context"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

type accessPermKey struct {
	group       string
	resource    string
	subresource string
	verb        string
}

func resourceActionAccessChecks(def resourceactions.ActionDefinition, disc *k8s.ResourceDiscovery, ns, name string) ([]authv1.ResourceAttributes, bool) {
	targetGVR, _, err := def.ResolveTargetGVR(discoveryGVRResolver(disc))
	if err != nil {
		return nil, false
	}

	seen := make(map[accessPermKey]bool, len(def.Permissions))
	var targetChecks, auxChecks []authv1.ResourceAttributes

	for _, perm := range def.Permissions {
		if perm.Resource == "" || perm.Verb == "" {
			return nil, false
		}
		key := accessPermKey{
			group:       perm.Group,
			resource:    perm.Resource,
			subresource: perm.Subresource,
			verb:        perm.Verb,
		}
		if seen[key] {
			continue
		}
		seen[key] = true

		isTarget := perm.Group == targetGVR.Group && perm.Resource == targetGVR.Resource
		var (
			version    string
			namespaced bool
		)
		if isTarget {
			version = targetGVR.Version
			namespaced = def.Scope != pkgactions.ScopeCluster
		} else {
			var ok bool
			version, namespaced, ok = resolveAuxiliaryPermissionResource(perm.Group, perm.Resource, disc)
			if !ok {
				return nil, false
			}
		}

		attr := authv1.ResourceAttributes{
			Group:       perm.Group,
			Version:     version,
			Resource:    perm.Resource,
			Subresource: perm.Subresource,
			Verb:        perm.Verb,
		}
		if namespaced {
			attr.Namespace = ns
		}
		if isTarget && perm.Verb != "list" && perm.Verb != "watch" && perm.Verb != "deletecollection" && (perm.Verb != "create" || perm.Subresource != "") {
			attr.Name = name
		}
		if isTarget {
			targetChecks = append(targetChecks, attr)
		} else {
			auxChecks = append(auxChecks, attr)
		}
	}
	if len(targetChecks)+len(auxChecks) == 0 {
		return nil, false
	}
	return append(targetChecks, auxChecks...), true
}

func resolveAuxiliaryPermissionResource(group, resource string, disc *k8s.ResourceDiscovery) (version string, namespaced bool, ok bool) {
	for _, b := range resourceid.Builtins {
		if b.Group == group && b.Resource == resource && b.Version != "" {
			return b.Version, b.Namespaced, true
		}
	}
	if disc != nil {
		if res, found := disc.GetResourceWithGroup(resource, group); found && res.Version != "" && res.Group == group && res.Name == resource {
			return res.Version, res.Namespaced, true
		}
	}
	return "", false, false
}

// checkResourceActionAccess evaluates the caller's own effective RBAC for an
// action via SelfSubjectAccessReview without mutating the target. For
// argoproj.io/Rollout/restart, after exact Rollout permissions pass, it reads
// the Rollout under the caller-bound client and checks get on the named
// spec.workloadRef target when one is configured (inline Rollouts keep
// target-only permissions).
//
// A Radar policy denial carries its reason separately from user RBAC.
func checkResourceActionAccess(ctx context.Context, client dynamic.Interface, disc *k8s.ResourceDiscovery, def resourceactions.ActionDefinition, ns, name string) (pkgactions.AccessVerdict, k8s.AccessReason) {
	if client == nil {
		return pkgactions.AccessUnknown, ""
	}
	checks, ok := resourceActionAccessChecks(def, disc, ns, name)
	if !ok {
		return pkgactions.AccessUnknown, ""
	}

	verdict, reason := evaluateAccessChecks(ctx, client, checks)
	if verdict == pkgactions.AccessAllowed && def.ID == pkgactions.ActionNodeDrain {
		return checkNodeDrainEvictionAccess(ctx, client, name)
	}
	if verdict != pkgactions.AccessAllowed || def.ID != pkgactions.ActionRolloutRestart {
		return verdict, reason
	}

	targetGVR, _, err := def.ResolveTargetGVR(discoveryGVRResolver(disc))
	if err != nil {
		return pkgactions.AccessUnknown, ""
	}
	ro, err := client.Resource(targetGVR).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsForbidden(err) {
			return pkgactions.AccessDenied, impersonationReason(k8s.AccessReasonForError(err))
		}
		return pkgactions.AccessUnknown, ""
	}
	ref, err := resourceactions.ResolveRolloutWorkloadRef(ro)
	if err != nil {
		return pkgactions.AccessUnknown, ""
	}
	if ref == nil {
		return pkgactions.AccessAllowed, ""
	}
	return evaluateAccessChecks(ctx, client, []authv1.ResourceAttributes{{
		Group:     ref.Target.GVR.Group,
		Version:   ref.Target.GVR.Version,
		Resource:  ref.Target.GVR.Resource,
		Namespace: ns,
		Name:      ref.Target.Name,
		Verb:      "get",
	}})
}

// impersonationReason keeps only the reasons constrained impersonation
// gives; anything else is the caller's own permissions or a failed check.
func impersonationReason(reason k8s.AccessReason) k8s.AccessReason {
	switch reason {
	case k8s.ReasonRadarCeiling, k8s.ReasonIdentityUnsupported, k8s.ReasonImpersonationUnavailable:
		return reason
	}
	return ""
}

// evaluateAccessChecks lets the caller's own denial of any check lead: a
// larger ceiling would not help someone who lacks another permission. The
// ceiling is named only when it alone refuses.
func evaluateAccessChecks(ctx context.Context, client dynamic.Interface, checks []authv1.ResourceAttributes) (pkgactions.AccessVerdict, k8s.AccessReason) {
	verdict := pkgactions.AccessAllowed
	ceilingDenied := false
	reviews := client.Resource(authv1.SchemeGroupVersion.WithResource("selfsubjectaccessreviews"))
	for _, attr := range checks {
		attributes, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&attr)
		if err != nil {
			return pkgactions.AccessUnknown, ""
		}
		request := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": authv1.SchemeGroupVersion.String(),
			"kind":       "SelfSubjectAccessReview",
			"spec":       map[string]any{"resourceAttributes": attributes},
		}}
		result, err := reviews.Create(ctx, request, metav1.CreateOptions{})
		if reason := impersonationReason(k8s.AccessReasonForError(err)); reason == k8s.ReasonIdentityUnsupported || reason == k8s.ReasonImpersonationUnavailable {
			return pkgactions.AccessDenied, reason
		}
		if err != nil || result == nil || result.GetAPIVersion() != authv1.SchemeGroupVersion.String() || result.GetKind() != "SelfSubjectAccessReview" {
			verdict = pkgactions.AccessUnknown
			continue
		}
		allowed, present, allowedErr := unstructured.NestedBool(result.Object, "status", "allowed")
		denied, _, deniedErr := unstructured.NestedBool(result.Object, "status", "denied")
		evaluationErr, _, statusErr := unstructured.NestedString(result.Object, "status", "evaluationError")
		if !present || allowedErr != nil || deniedErr != nil || statusErr != nil || evaluationErr != "" || (allowed && denied) {
			verdict = pkgactions.AccessUnknown
			continue
		}
		if !allowed {
			reason, _, _ := unstructured.NestedString(result.Object, "status", "reason")
			if k8s.IsBlockedRefusal(reason) {
				return pkgactions.AccessDenied, k8s.ReasonNamespaceProtected
			}
			if reason != string(k8s.ReasonRadarCeiling) {
				return pkgactions.AccessDenied, ""
			}
			ceilingDenied = true
		}
	}
	if verdict == pkgactions.AccessAllowed && ceilingDenied {
		return pkgactions.AccessDenied, k8s.ReasonRadarCeiling
	}
	return verdict, ""
}

// checkNodeDrainEvictionAccess checks create pods/eviction in each namespace
// holding a pod the drain could evict, rather than across all namespaces.
// The reason follows checkResourceActionAccess.
func checkNodeDrainEvictionAccess(ctx context.Context, client dynamic.Interface, nodeName string) (pkgactions.AccessVerdict, k8s.AccessReason) {
	list, err := client.Resource(corev1.SchemeGroupVersion.WithResource("pods")).List(ctx, metav1.ListOptions{FieldSelector: "spec.nodeName=" + nodeName})
	if err != nil {
		if reason := impersonationReason(k8s.AccessReasonForError(err)); reason != "" {
			return pkgactions.AccessDenied, reason
		}
		if apierrors.IsForbidden(err) {
			return pkgactions.AccessDenied, ""
		}
		return pkgactions.AccessUnknown, ""
	}
	pods := make([]corev1.Pod, len(list.Items))
	for i := range list.Items {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(list.Items[i].Object, &pods[i]); err != nil {
			return pkgactions.AccessUnknown, ""
		}
	}
	namespaces := resourceactions.NodeDrainEvictionNamespaces(pods)
	if len(namespaces) == 0 {
		return pkgactions.AccessAllowed, ""
	}
	checks := make([]authv1.ResourceAttributes, 0, len(namespaces))
	for _, ns := range namespaces {
		checks = append(checks, authv1.ResourceAttributes{Version: "v1", Resource: "pods", Subresource: "eviction", Verb: "create", Namespace: ns})
	}
	return evaluateAccessChecks(ctx, client, checks)
}
