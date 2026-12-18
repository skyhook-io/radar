package k8s

import (
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// ErrUnknownKind is returned by FetchResourceList/FetchResource when the kind
// is not a built-in typed resource. The caller should fall through to the dynamic cache.
var ErrUnknownKind = fmt.Errorf("unknown typed kind")

// builtinGVRs maps every lowercase spelling of a built-in resource (Kind,
// plural, kubectl alias) to its GroupVersionResource. The facts come from
// resourceid.Builtins; built-ins whose served version varies by cluster are
// left to discovery.
//
// One table, two jobs:
//   - TypedKindOwnsGroup decides typed-vs-dynamic routing for the resource
//     GET/LIST handlers. Only kinds in typedBuiltinKinds participate there.
//   - BuiltinGVR is a static fallback for live/dynamic fetches when API
//     discovery can't resolve a built-in's GVR (partial discovery under
//     restricted RBAC, or a transient refresh miss). The drift/insights live
//     GET (GetDynamicWithGroupPreserveLastApplied) can't use the typed cache —
//     it needs last-applied, which the typed cache strips — so without this it
//     would silently return nil and drop drift for built-in managed resources.
var builtinGVRs, typedBuiltinGVRs, builtinKindByResource = func() (map[string]schema.GroupVersionResource, map[string]schema.GroupVersionResource, map[string]string) {
	m := make(map[string]schema.GroupVersionResource)
	typed := make(map[string]schema.GroupVersionResource)
	kinds := make(map[string]string)
	for _, b := range resourceid.Builtins {
		typedKind, served := staticBuiltinKinds[b.Kind]
		if !served || b.Version == "" {
			continue
		}
		gvr := schema.GroupVersionResource{Group: b.Group, Version: b.Version, Resource: b.Resource}
		kinds[b.Resource] = b.Kind
		for _, name := range b.Names() {
			m[name] = gvr
			if typedKind {
				typed[name] = gvr
			}
		}
	}
	return m, typed, kinds
}()

// staticBuiltinKinds lists the built-ins this package resolves without
// discovery, mapped to whether a typed cache lister serves them. Keep the true
// entries in sync with the typed switches in this file and internal/server.
var staticBuiltinKinds = map[string]bool{
	"Pod": true, "Service": true, "ConfigMap": true, "Secret": true, "Event": true,
	"Endpoints": false, "PersistentVolumeClaim": true, "Node": true, "Namespace": true,
	"PersistentVolume": true, "ServiceAccount": true, "LimitRange": true, "ResourceQuota": true,
	"Deployment": true, "DaemonSet": true, "StatefulSet": true, "ReplicaSet": true,
	"Job": true, "CronJob": true, "HorizontalPodAutoscaler": true,
	"Ingress": true, "NetworkPolicy": true, "IngressClass": true, "EndpointSlice": false,
	"Lease": false, "PriorityClass": false, "RuntimeClass": false,
	"MutatingWebhookConfiguration": false, "ValidatingWebhookConfiguration": false,
	"ValidatingAdmissionPolicy": false, "ValidatingAdmissionPolicyBinding": false,
	"VolumeAttachment": false, "PodDisruptionBudget": true, "StorageClass": true,
	"Role": true, "ClusterRole": true, "RoleBinding": true, "ClusterRoleBinding": true,
}

// lookupTypedBuiltinGVR returns the canonical GVR for a built-in kind (or alias)
// that is served by the typed cache, regardless of group. Callers that must
// be CRD-collision-safe should pair this with a group check (see
// TypedKindOwnsGroup); an empty group in the caller's hands conventionally
// means "the built-in resource" across the server (the REST/MCP handlers
// dispatch the same way).
func lookupTypedBuiltinGVR(kind string) (schema.GroupVersionResource, bool) {
	gvr, ok := typedBuiltinGVRs[strings.ToLower(kind)]
	return gvr, ok
}

// BuiltinKindForResource returns the canonical CamelCase Kind for a built-in
// plural resource name ("deployments" → "Deployment"). Used to stamp
// apiVersion/kind on unstructured conversions of typed lister objects, which
// carry no TypeMeta, and by API boundaries that canonicalize a user-supplied
// kind alias without depending on live discovery.
func BuiltinKindForResource(resource string) (string, bool) {
	k, ok := builtinKindByResource[resource]
	return k, ok
}

// TypedKindOwnsGroup reports whether (kind, group) names a built-in kind
// addressed by its own API group — i.e. it must resolve via the typed cache,
// not the dynamic/CRD cache. `deployments`+`apps` is a typed lookup;
// `services`+`serving.knative.dev` is a CRD (dynamic) lookup; `services` with
// an empty group is the core typed Service. Handlers use this to gate the "explicit group ⇒
// dynamic cache" dispatch so built-in workloads addressed with their real group
// don't fall through to the dynamic cache (which has no informer for them).
func TypedKindOwnsGroup(kind, group string) bool {
	gvr, ok := typedBuiltinGVRs[strings.ToLower(kind)]
	return ok && gvr.Group == group
}

// CanonicalBuiltinKind returns the canonical plural resource name for a built-in
// kind or kubectl-style alias. Unknown kinds are returned lowercased so CRD
// lookups keep their original dynamic-cache behavior.
func CanonicalBuiltinKind(kind string) string {
	k := strings.ToLower(kind)
	if gvr, ok := builtinGVRs[k]; ok {
		return gvr.Resource
	}
	return k
}

// BuiltinGVR returns the canonical GroupVersionResource for a built-in kind in
// the given group, for use as a static fallback when API discovery can't
// resolve it. group must match the kind's canonical group ("" for core kinds);
// a mismatch (e.g. a CRD whose plural shadows a built-in) returns ok=false so
// the caller keeps treating it as unknown rather than mis-resolving.
func BuiltinGVR(kind, group string) (schema.GroupVersionResource, bool) {
	gvr, ok := builtinGVRs[strings.ToLower(kind)]
	if !ok || gvr.Group != group {
		return schema.GroupVersionResource{}, false
	}
	return gvr, true
}

// BuiltinGVRAnyGroup returns the canonical GroupVersionResource for a built-in
// kind or kubectl-style alias without requiring the caller to know its API
// group. Use this only where an omitted group intentionally means "the built-in
// resource if this name is built-in"; CRD-collision-safe paths should keep using
// BuiltinGVR with an explicit group check.
func BuiltinGVRAnyGroup(kind string) (schema.GroupVersionResource, bool) {
	gvr, ok := builtinGVRs[strings.ToLower(kind)]
	if !ok {
		return schema.GroupVersionResource{}, false
	}
	return gvr, true
}

// ToRuntimeObjects converts a typed slice to []runtime.Object using generics.
func ToRuntimeObjects[T runtime.Object](items []T) []runtime.Object {
	out := make([]runtime.Object, len(items))
	for i, item := range items {
		out[i] = item
	}
	return out
}

// FetchResourceList returns typed resources as []runtime.Object.
// Returns ErrUnknownKind when the kind should fall through to dynamic cache.
// Returns a "forbidden:" prefixed error string when RBAC forbids access.
func FetchResourceList(cache *ResourceCache, kind string, namespaces []string) ([]runtime.Object, error) {
	kind = CanonicalBuiltinKind(kind)

	// listPerNs merges results across namespaces using generic conversion.
	listPerNs := func(listAll func() ([]runtime.Object, error), listNs func(string) ([]runtime.Object, error)) ([]runtime.Object, error) {
		if namespaces == nil {
			return listAll()
		}
		if len(namespaces) == 1 {
			return listNs(namespaces[0])
		}
		var merged []runtime.Object
		for _, ns := range namespaces {
			items, err := listNs(ns)
			if err != nil {
				return nil, err
			}
			merged = append(merged, items...)
		}
		return merged, nil
	}

	switch kind {
	case "pods":
		if cache.Pods() == nil {
			return nil, fmt.Errorf("forbidden: pods")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.Pods().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.Pods().Pods(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "services":
		if cache.Services() == nil {
			return nil, fmt.Errorf("forbidden: services")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.Services().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.Services().Services(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "deployments":
		if cache.Deployments() == nil {
			return nil, fmt.Errorf("forbidden: deployments")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.Deployments().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.Deployments().Deployments(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "daemonsets":
		if cache.DaemonSets() == nil {
			return nil, fmt.Errorf("forbidden: daemonsets")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.DaemonSets().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.DaemonSets().DaemonSets(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "statefulsets":
		if cache.StatefulSets() == nil {
			return nil, fmt.Errorf("forbidden: statefulsets")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.StatefulSets().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.StatefulSets().StatefulSets(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "replicasets":
		if cache.ReplicaSets() == nil {
			return nil, fmt.Errorf("forbidden: replicasets")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.ReplicaSets().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.ReplicaSets().ReplicaSets(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "ingresses":
		if cache.Ingresses() == nil {
			return nil, fmt.Errorf("forbidden: ingresses")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.Ingresses().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.Ingresses().Ingresses(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "configmaps":
		if cache.ConfigMaps() == nil {
			return nil, fmt.Errorf("forbidden: configmaps")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.ConfigMaps().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.ConfigMaps().ConfigMaps(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "secrets":
		if ForceDisableSecretCollection {
			return nil, ErrSecretCollectionDisabled
		}
		if cache.Secrets() == nil {
			return nil, fmt.Errorf("forbidden: secrets")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.Secrets().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(ServableSecrets(items)), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.Secrets().Secrets(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(ServableSecrets(items)), nil
			},
		)
	case "events":
		if cache.Events() == nil {
			return nil, fmt.Errorf("forbidden: events")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.Events().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.Events().Events(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "persistentvolumeclaims":
		if cache.PersistentVolumeClaims() == nil {
			return nil, fmt.Errorf("forbidden: persistentvolumeclaims")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.PersistentVolumeClaims().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.PersistentVolumeClaims().PersistentVolumeClaims(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "jobs":
		if cache.Jobs() == nil {
			return nil, fmt.Errorf("forbidden: jobs")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.Jobs().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.Jobs().Jobs(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "cronjobs":
		if cache.CronJobs() == nil {
			return nil, fmt.Errorf("forbidden: cronjobs")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.CronJobs().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.CronJobs().CronJobs(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "horizontalpodautoscalers":
		if cache.HorizontalPodAutoscalers() == nil {
			return nil, fmt.Errorf("forbidden: horizontalpodautoscalers")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.HorizontalPodAutoscalers().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.HorizontalPodAutoscalers().HorizontalPodAutoscalers(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "nodes":
		if cache.Nodes() == nil {
			return nil, fmt.Errorf("forbidden: nodes")
		}
		items, err := cache.Nodes().List(labels.Everything())
		if err != nil {
			return nil, err
		}
		return ToRuntimeObjects(items), nil
	case "namespaces":
		if cache.Namespaces() == nil {
			return nil, fmt.Errorf("forbidden: namespaces")
		}
		items, err := cache.Namespaces().List(labels.Everything())
		if err != nil {
			return nil, err
		}
		return ToRuntimeObjects(items), nil
	case "persistentvolumes":
		if cache.PersistentVolumes() == nil {
			return nil, fmt.Errorf("forbidden: persistentvolumes")
		}
		items, err := cache.PersistentVolumes().List(labels.Everything())
		if err != nil {
			return nil, err
		}
		return ToRuntimeObjects(items), nil
	case "storageclasses":
		if cache.StorageClasses() == nil {
			return nil, fmt.Errorf("forbidden: storageclasses")
		}
		items, err := cache.StorageClasses().List(labels.Everything())
		if err != nil {
			return nil, err
		}
		return ToRuntimeObjects(items), nil
	case "poddisruptionbudgets":
		if cache.PodDisruptionBudgets() == nil {
			return nil, fmt.Errorf("forbidden: poddisruptionbudgets")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.PodDisruptionBudgets().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.PodDisruptionBudgets().PodDisruptionBudgets(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "networkpolicies":
		if cache.NetworkPolicies() == nil {
			return nil, fmt.Errorf("forbidden: networkpolicies")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.NetworkPolicies().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.NetworkPolicies().NetworkPolicies(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "serviceaccounts":
		if cache.ServiceAccounts() == nil {
			return nil, fmt.Errorf("forbidden: serviceaccounts")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.ServiceAccounts().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.ServiceAccounts().ServiceAccounts(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "limitranges":
		if cache.LimitRanges() == nil {
			return nil, fmt.Errorf("forbidden: limitranges")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.LimitRanges().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.LimitRanges().LimitRanges(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "resourcequotas":
		if cache.ResourceQuotas() == nil {
			return nil, fmt.Errorf("forbidden: resourcequotas")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.ResourceQuotas().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.ResourceQuotas().ResourceQuotas(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "roles":
		if cache.Roles() == nil {
			return nil, fmt.Errorf("forbidden: roles")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.Roles().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.Roles().Roles(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "clusterroles":
		if cache.ClusterRoles() == nil {
			return nil, fmt.Errorf("forbidden: clusterroles")
		}
		items, err := cache.ClusterRoles().List(labels.Everything())
		if err != nil {
			return nil, err
		}
		return ToRuntimeObjects(items), nil
	case "rolebindings":
		if cache.RoleBindings() == nil {
			return nil, fmt.Errorf("forbidden: rolebindings")
		}
		return listPerNs(
			func() ([]runtime.Object, error) {
				items, err := cache.RoleBindings().List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
			func(ns string) ([]runtime.Object, error) {
				items, err := cache.RoleBindings().RoleBindings(ns).List(labels.Everything())
				if err != nil {
					return nil, err
				}
				return ToRuntimeObjects(items), nil
			},
		)
	case "clusterrolebindings":
		if cache.ClusterRoleBindings() == nil {
			return nil, fmt.Errorf("forbidden: clusterrolebindings")
		}
		items, err := cache.ClusterRoleBindings().List(labels.Everything())
		if err != nil {
			return nil, err
		}
		return ToRuntimeObjects(items), nil
	case "ingressclasses":
		if cache.IngressClasses() == nil {
			return nil, fmt.Errorf("forbidden: ingressclasses")
		}
		items, err := cache.IngressClasses().List(labels.Everything())
		if err != nil {
			return nil, err
		}
		return ToRuntimeObjects(items), nil
	default:
		return nil, ErrUnknownKind
	}
}

// FetchResource returns a single typed resource as runtime.Object.
// Returns ErrUnknownKind when the kind should fall through to dynamic cache.
func FetchResource(cache *ResourceCache, kind, namespace, name string) (runtime.Object, error) {
	kind = CanonicalBuiltinKind(kind)

	switch kind {
	case "pods":
		if cache.Pods() == nil {
			return nil, fmt.Errorf("forbidden: pods")
		}
		return cache.Pods().Pods(namespace).Get(name)
	case "services":
		if cache.Services() == nil {
			return nil, fmt.Errorf("forbidden: services")
		}
		return cache.Services().Services(namespace).Get(name)
	case "deployments":
		if cache.Deployments() == nil {
			return nil, fmt.Errorf("forbidden: deployments")
		}
		return cache.Deployments().Deployments(namespace).Get(name)
	case "daemonsets":
		if cache.DaemonSets() == nil {
			return nil, fmt.Errorf("forbidden: daemonsets")
		}
		return cache.DaemonSets().DaemonSets(namespace).Get(name)
	case "statefulsets":
		if cache.StatefulSets() == nil {
			return nil, fmt.Errorf("forbidden: statefulsets")
		}
		return cache.StatefulSets().StatefulSets(namespace).Get(name)
	case "replicasets":
		if cache.ReplicaSets() == nil {
			return nil, fmt.Errorf("forbidden: replicasets")
		}
		return cache.ReplicaSets().ReplicaSets(namespace).Get(name)
	case "ingresses":
		if cache.Ingresses() == nil {
			return nil, fmt.Errorf("forbidden: ingresses")
		}
		return cache.Ingresses().Ingresses(namespace).Get(name)
	case "configmaps":
		if cache.ConfigMaps() == nil {
			return nil, fmt.Errorf("forbidden: configmaps")
		}
		return cache.ConfigMaps().ConfigMaps(namespace).Get(name)
	case "secrets":
		if ForceDisableSecretCollection {
			return nil, ErrSecretCollectionDisabled
		}
		if cache.Secrets() == nil {
			return nil, fmt.Errorf("forbidden: secrets")
		}
		secret, err := cache.Secrets().Secrets(namespace).Get(name)
		if err != nil {
			return nil, err
		}
		return k8score.WithoutHelmReleaseValues(secret), nil
	case "events":
		if cache.Events() == nil {
			return nil, fmt.Errorf("forbidden: events")
		}
		return cache.Events().Events(namespace).Get(name)
	case "persistentvolumeclaims":
		if cache.PersistentVolumeClaims() == nil {
			return nil, fmt.Errorf("forbidden: persistentvolumeclaims")
		}
		return cache.PersistentVolumeClaims().PersistentVolumeClaims(namespace).Get(name)
	case "horizontalpodautoscalers":
		if cache.HorizontalPodAutoscalers() == nil {
			return nil, fmt.Errorf("forbidden: horizontalpodautoscalers")
		}
		return cache.HorizontalPodAutoscalers().HorizontalPodAutoscalers(namespace).Get(name)
	case "jobs":
		if cache.Jobs() == nil {
			return nil, fmt.Errorf("forbidden: jobs")
		}
		return cache.Jobs().Jobs(namespace).Get(name)
	case "cronjobs":
		if cache.CronJobs() == nil {
			return nil, fmt.Errorf("forbidden: cronjobs")
		}
		return cache.CronJobs().CronJobs(namespace).Get(name)
	case "nodes":
		if cache.Nodes() == nil {
			return nil, fmt.Errorf("forbidden: nodes")
		}
		return cache.Nodes().Get(name)
	case "namespaces":
		if cache.Namespaces() == nil {
			return nil, fmt.Errorf("forbidden: namespaces")
		}
		return cache.Namespaces().Get(name)
	case "persistentvolumes":
		if cache.PersistentVolumes() == nil {
			return nil, fmt.Errorf("forbidden: persistentvolumes")
		}
		return cache.PersistentVolumes().Get(name)
	case "storageclasses":
		if cache.StorageClasses() == nil {
			return nil, fmt.Errorf("forbidden: storageclasses")
		}
		return cache.StorageClasses().Get(name)
	case "poddisruptionbudgets":
		if cache.PodDisruptionBudgets() == nil {
			return nil, fmt.Errorf("forbidden: poddisruptionbudgets")
		}
		return cache.PodDisruptionBudgets().PodDisruptionBudgets(namespace).Get(name)
	case "networkpolicies":
		if cache.NetworkPolicies() == nil {
			return nil, fmt.Errorf("forbidden: networkpolicies")
		}
		return cache.NetworkPolicies().NetworkPolicies(namespace).Get(name)
	case "serviceaccounts":
		if cache.ServiceAccounts() == nil {
			return nil, fmt.Errorf("forbidden: serviceaccounts")
		}
		return cache.ServiceAccounts().ServiceAccounts(namespace).Get(name)
	case "limitranges":
		if cache.LimitRanges() == nil {
			return nil, fmt.Errorf("forbidden: limitranges")
		}
		return cache.LimitRanges().LimitRanges(namespace).Get(name)
	case "resourcequotas":
		if cache.ResourceQuotas() == nil {
			return nil, fmt.Errorf("forbidden: resourcequotas")
		}
		return cache.ResourceQuotas().ResourceQuotas(namespace).Get(name)
	case "roles":
		if cache.Roles() == nil {
			return nil, fmt.Errorf("forbidden: roles")
		}
		return cache.Roles().Roles(namespace).Get(name)
	case "clusterroles":
		if cache.ClusterRoles() == nil {
			return nil, fmt.Errorf("forbidden: clusterroles")
		}
		return cache.ClusterRoles().Get(name)
	case "rolebindings":
		if cache.RoleBindings() == nil {
			return nil, fmt.Errorf("forbidden: rolebindings")
		}
		return cache.RoleBindings().RoleBindings(namespace).Get(name)
	case "clusterrolebindings":
		if cache.ClusterRoleBindings() == nil {
			return nil, fmt.Errorf("forbidden: clusterrolebindings")
		}
		return cache.ClusterRoleBindings().Get(name)
	case "ingressclasses":
		if cache.IngressClasses() == nil {
			return nil, fmt.Errorf("forbidden: ingressclasses")
		}
		return cache.IngressClasses().Get(name)
	default:
		return nil, ErrUnknownKind
	}
}

// WithTypeMeta returns resource with APIVersion and Kind set, which informers
// leave empty. A typed object is returned as a shallow copy, because the
// original may be a cached object, which must never be modified; other values
// are returned unchanged.
func WithTypeMeta[T any](resource T) T {
	if out, ok := withTypeMeta(any(resource)).(T); ok {
		return out
	}
	return resource
}

func withTypeMeta(resource any) any {
	switch r := resource.(type) {
	case *corev1.Pod:
		return copyWithTypeMeta(r, "v1", "Pod")
	case *corev1.Service:
		return copyWithTypeMeta(r, "v1", "Service")
	case *corev1.Node:
		return copyWithTypeMeta(r, "v1", "Node")
	case *corev1.Namespace:
		return copyWithTypeMeta(r, "v1", "Namespace")
	case *corev1.Event:
		return copyWithTypeMeta(r, "v1", "Event")
	case *corev1.ConfigMap:
		return copyWithTypeMeta(r, "v1", "ConfigMap")
	case *corev1.Secret:
		return copyWithTypeMeta(r, "v1", "Secret")
	case *corev1.PersistentVolumeClaim:
		return copyWithTypeMeta(r, "v1", "PersistentVolumeClaim")
	case *appsv1.Deployment:
		return copyWithTypeMeta(r, "apps/v1", "Deployment")
	case *appsv1.DaemonSet:
		return copyWithTypeMeta(r, "apps/v1", "DaemonSet")
	case *appsv1.StatefulSet:
		return copyWithTypeMeta(r, "apps/v1", "StatefulSet")
	case *appsv1.ReplicaSet:
		return copyWithTypeMeta(r, "apps/v1", "ReplicaSet")
	case *networkingv1.Ingress:
		return copyWithTypeMeta(r, "networking.k8s.io/v1", "Ingress")
	case *batchv1.Job:
		return copyWithTypeMeta(r, "batch/v1", "Job")
	case *batchv1.CronJob:
		return copyWithTypeMeta(r, "batch/v1", "CronJob")
	case *autoscalingv2.HorizontalPodAutoscaler:
		return copyWithTypeMeta(r, "autoscaling/v2", "HorizontalPodAutoscaler")
	case *corev1.PersistentVolume:
		return copyWithTypeMeta(r, "v1", "PersistentVolume")
	case *storagev1.StorageClass:
		return copyWithTypeMeta(r, "storage.k8s.io/v1", "StorageClass")
	case *policyv1.PodDisruptionBudget:
		return copyWithTypeMeta(r, "policy/v1", "PodDisruptionBudget")
	case *networkingv1.NetworkPolicy:
		return copyWithTypeMeta(r, "networking.k8s.io/v1", "NetworkPolicy")
	case *networkingv1.IngressClass:
		return copyWithTypeMeta(r, "networking.k8s.io/v1", "IngressClass")
	case *corev1.ServiceAccount:
		return copyWithTypeMeta(r, "v1", "ServiceAccount")
	case *corev1.LimitRange:
		return copyWithTypeMeta(r, "v1", "LimitRange")
	case *corev1.ResourceQuota:
		return copyWithTypeMeta(r, "v1", "ResourceQuota")
	case *rbacv1.Role:
		return copyWithTypeMeta(r, "rbac.authorization.k8s.io/v1", "Role")
	case *rbacv1.ClusterRole:
		return copyWithTypeMeta(r, "rbac.authorization.k8s.io/v1", "ClusterRole")
	case *rbacv1.RoleBinding:
		return copyWithTypeMeta(r, "rbac.authorization.k8s.io/v1", "RoleBinding")
	case *rbacv1.ClusterRoleBinding:
		return copyWithTypeMeta(r, "rbac.authorization.k8s.io/v1", "ClusterRoleBinding")
	}
	return resource
}

type typedObject[T any] interface {
	*T
	GetObjectKind() schema.ObjectKind
}

func copyWithTypeMeta[T any, P typedObject[T]](r P, apiVersion, kind string) P {
	if r == nil {
		return r
	}
	c := *(*T)(r)
	P(&c).GetObjectKind().SetGroupVersionKind(schema.FromAPIVersionAndKind(apiVersion, kind))
	return &c
}

// ServableSecrets returns cached Secrets as they may be served: Secrets with
// digested cache values have those values blanked (see k8score.WithoutHelmReleaseValues).
func ServableSecrets(items []*corev1.Secret) []*corev1.Secret {
	out := make([]*corev1.Secret, len(items))
	for i, item := range items {
		out[i] = k8score.WithoutHelmReleaseValues(item)
	}
	return out
}
