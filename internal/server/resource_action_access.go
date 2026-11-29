package server

import (
	"context"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceid"
	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
)

type accessCheckSpec struct {
	attributes       authv1.ResourceAttributes
	selectorNarrowed bool
}

type accessPermKey struct {
	group       string
	resource    string
	subresource string
	verb        string
}

func resourceActionAccessChecks(entry resourceactions.Entry, disc *k8s.ResourceDiscovery, ns, name string) ([]accessCheckSpec, bool) {
	resolveGVR := discoveryGVRResolver(disc)
	targetGVR, err := entry.ResolveGVR(resolveGVR)
	if err != nil {
		return nil, false
	}

	type trackedCheck struct {
		isTarget bool
		index    int
	}
	seen := make(map[accessPermKey]trackedCheck, len(entry.Spec.PreviewPermissions)+len(entry.Spec.ExecutePermissions))
	var targetChecks, auxChecks []accessCheckSpec

	add := func(perm pkgactions.Permission) bool {
		if perm.Resource == "" || perm.Verb == "" {
			return false
		}
		key := accessPermKey{
			group:       perm.Group,
			resource:    perm.Resource,
			subresource: perm.Subresource,
			verb:        perm.Verb,
		}
		narrowed := perm.SelectorNarrowed && perm.Verb == "list"
		if prev, dup := seen[key]; dup {
			// If any stage needs an un-narrowed list, a denial is definitive.
			if !narrowed {
				if prev.isTarget {
					targetChecks[prev.index].selectorNarrowed = false
				} else {
					auxChecks[prev.index].selectorNarrowed = false
				}
			}
			return true
		}

		isTarget := perm.Group == targetGVR.Group && perm.Resource == targetGVR.Resource
		var (
			version    string
			namespaced bool
		)
		if isTarget {
			version = targetGVR.Version
			namespaced = entry.Spec.Target.Scope != pkgactions.ScopeCluster
		} else {
			var ok bool
			version, namespaced, ok = resolveAuxiliaryPermissionResource(perm.Group, perm.Resource, disc)
			if !ok {
				return false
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
		check := accessCheckSpec{
			attributes:       attr,
			selectorNarrowed: narrowed,
		}
		if isTarget {
			seen[key] = trackedCheck{isTarget: true, index: len(targetChecks)}
			targetChecks = append(targetChecks, check)
		} else {
			seen[key] = trackedCheck{isTarget: false, index: len(auxChecks)}
			auxChecks = append(auxChecks, check)
		}
		return true
	}

	for _, perm := range entry.Spec.PreviewPermissions {
		if !add(perm) {
			return nil, false
		}
	}
	for _, perm := range entry.Spec.ExecutePermissions {
		if !add(perm) {
			return nil, false
		}
	}
	if len(targetChecks)+len(auxChecks) == 0 {
		return nil, false
	}
	return append(targetChecks, auxChecks...), true
}

func resolveAuxiliaryPermissionResource(group, resource string, disc *k8s.ResourceDiscovery) (version string, namespaced bool, ok bool) {
	if version, namespaced, ok := builtinResourceVersion(group, resource); ok {
		return version, namespaced, true
	}
	if disc != nil {
		if res, found := disc.GetResourceWithGroup(resource, group); found && res.Version != "" && res.Group == group && res.Name == resource {
			return res.Version, res.Namespaced, true
		}
	}
	return "", false, false
}

func builtinResourceVersion(group, resource string) (version string, namespaced bool, ok bool) {
	for _, b := range resourceid.Builtins {
		if b.Group == group && b.Resource == resource && b.Version != "" {
			return b.Version, b.Namespaced, true
		}
	}
	return "", false, false
}

// checkResourceActionAccess evaluates the caller's own effective RBAC for an
// action via SelfSubjectAccessReview without reading or mutating the target.
// The verdict is advisory; Kubernetes still enforces real RBAC on preview and execute.
func checkResourceActionAccess(ctx context.Context, client dynamic.Interface, disc *k8s.ResourceDiscovery, entry resourceactions.Entry, ns, name string) pkgactions.AccessVerdict {
	if client == nil {
		return pkgactions.AccessUnknown
	}
	checks, ok := resourceActionAccessChecks(entry, disc, ns, name)
	if !ok {
		return pkgactions.AccessUnknown
	}

	verdict := pkgactions.AccessAllowed
	reviews := client.Resource(authv1.SchemeGroupVersion.WithResource("selfsubjectaccessreviews"))
	for _, check := range checks {
		attributes, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&check.attributes)
		if err != nil {
			return pkgactions.AccessUnknown
		}
		// Decode allowed as an explicitly present boolean. The typed API's zero
		// value cannot distinguish a malformed response from an actual denial.
		request := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": authv1.SchemeGroupVersion.String(),
			"kind":       "SelfSubjectAccessReview",
			"spec":       map[string]any{"resourceAttributes": attributes},
		}}
		result, err := reviews.Create(ctx, request, metav1.CreateOptions{})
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
		// With a complete result, no authorizer allowing the request is a denial.
		if !allowed {
			// When live execution narrows a list with a selector, a
			// selector-aware authorizer may still allow the narrower request
			// even when a namespace-wide list was denied.
			if check.selectorNarrowed {
				verdict = pkgactions.AccessUnknown
				continue
			}
			return pkgactions.AccessDenied
		}
	}
	return verdict
}
