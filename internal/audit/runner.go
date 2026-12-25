package audit

import (
	"context"
	"log"
	"slices"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/internal/k8s"
	bp "github.com/skyhook-io/radar/pkg/audit"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/k8score"
)

// RunOptions provides optional data sources for checks that need them.
type RunOptions struct {
	Connection     *k8s.Connection `json:"-"`
	Scope          *ReadScope
	ClusterVersion string   // e.g. "1.30"
	ServedAPIs     []string // e.g. ["apps/v1", "batch/v1beta1"]
}

// RunFromCache fetches resources from Radar's cache and runs all best-practice
// checks. namespaces filters to specific namespaces; empty = all.
func RunFromCache(cache *k8s.ResourceCache, namespaces []string, opts *RunOptions) *bp.ScanResults {
	if cache == nil {
		return &bp.ScanResults{Summary: bp.ScanSummary{Categories: map[string]bp.CategorySummary{}}}
	}

	var scope *ReadScope
	var conn *k8s.Connection
	if opts != nil {
		scope = opts.Scope
		conn = opts.Connection
	}
	if conn == nil {
		conn = k8s.BoundOrCurrent(context.Background())
	}
	dynamic := conn.DynamicResourceCache()
	discovery := conn.Discovery()
	namespaces = scope.subjectNamespaces(namespaces)
	if scope != nil && scope.Namespaces != nil && len(namespaces) == 0 {
		return &bp.ScanResults{Summary: bp.ScanSummary{Categories: map[string]bp.CategorySummary{}}}
	}
	storage := collectStorageInput(cache, namespaces, scope)
	// Read consumers after storage coverage checks, so a snapshot taken before
	// initial informer sync cannot be treated as evidence of absence.
	secretsLoaded := cache.IsKindReady(k8score.Secrets)
	input := CollectTypedInput(cache, namespaces)
	input.NetworkPoliciesAuthoritative, input.NetworkPolicyAuthoritativeNamespaces = networkPolicyInventoryCoverage(cache, scope)
	if input.ServiceAccountsNamespace == "" {
		input.ServiceAccountsNamespace = serviceAccountScopeNamespace(conn.CachedPermissionResult())
	}
	input.ServiceBackedByIdleDaemonSet = func(svc *corev1.Service) bool { return k8s.ServiceBackedByIdleDaemonSet(cache, svc) }
	input.PersistentVolumeClaims = storage.PersistentVolumeClaims
	input.PersistentVolumes = storage.PersistentVolumes
	input.StorageClasses = storage.StorageClasses
	input.Events = storage.Events
	input.PVCConsumerNamespaces = storage.PVCConsumerNamespaces
	input.PVDeletionEventsComplete = storage.PVDeletionEventsComplete
	allSecrets := input.Secrets
	if !scope.hasSecretSubjects(namespaces) {
		input.Secrets = nil
	} else if scope != nil {
		visible := input.Secrets[:0:0]
		for _, sec := range input.Secrets {
			if scope.allows(schema.GroupVersionResource{Resource: "secrets"}, sec.Namespace) {
				visible = append(visible, sec)
			}
		}
		input.Secrets = visible
	}
	input.GitOpsToolsPresent, input.ArgoAppNames = gitOpsRoots(discovery, dynamic)
	input.Namespaces = CollectNamespaces(cache)

	if opts != nil {
		if opts.ClusterVersion != "" {
			input.ClusterVersion = opts.ClusterVersion
		}
		input.ServedAPIs = opts.ServedAPIs
	}
	if input.ClusterVersion == "" {
		input.ClusterVersion = k8s.EffectiveAPIVersionFor(conn)
		input.BinaryVersion = k8s.ServerVersionFor(conn)
	}

	// Crossplane Managed Resources / Composites / Claims live in the dynamic
	// cache (unbounded kind set — one CRD per provider service). Listing here
	// is best-effort: if Crossplane isn't installed, discovery is unavailable,
	// or the dynamic cache hasn't synced, we leave the fields nil and the
	// crossplaneStuck check no-ops.
	mrs, xrs := listCrossplaneDynamic(dynamic, namespaces, scope)
	input.ManagedResources = mrs
	input.CompositeResources = xrs
	input.ConfigReferenceEvidence = collectConfigEvidence(cache, discovery, dynamic, input, namespaces, scope)

	// Traefik routers + their reference targets for the dangling-reference checks.
	// Routes are scoped to the audited namespaces (they're the subjects we report
	// on); the target inventories (Middlewares/TraefikServices) are gathered
	// CLUSTER-WIDE so a legitimate cross-namespace reference resolves rather than
	// being fabricated as "missing". `authoritative` marks which target GVRs are
	// served by a synced cluster-wide informer — only those let the check assert
	// absence (see checkTraefikDanglingRefs).
	input.IngressRoutes, input.Middlewares, input.TraefikServices, input.MiddlewareSubjects, input.TraefikAuthoritativeKinds = listTraefikDynamic(dynamic, namespaces)
	// Core Services for Traefik ref resolution. Only populate (→ only assert a
	// missing-Service finding) when the Services informer is cluster-wide, so
	// absence is authoritative for every namespace — same coverage gate the
	// dynamic Traefik kinds use. Namespace-scoped fallback → leave nil → skip.
	// Middleware subjects (errors.service refs) need it too, not just routes.
	if (len(input.IngressRoutes) > 0 || len(input.MiddlewareSubjects) > 0) && cache.IsKindClusterWide("services") {
		input.AllServices = ListNamespaced(cache.Services(), nil)
	}

	// CloudNativePG clusters + their backup schedules for the declarative-backup
	// posture check. Nil inventory (CNPG absent / RBAC denied) → check no-ops.
	input.CNPGClusters, input.CNPGScheduledBackups, input.CNPGScheduledBackupsAuthoritative = listCNPGDynamic(dynamic, namespaces)
	input.PDPlacement = collectPDPlacement(cache, namespaces, scope)

	results := bp.RunChecks(input)
	if cache.CustomResourcesPendingWith(dynamic) {
		results.MissingInputs = append(results.MissingInputs, "custom resources")
	}
	// One listing answers both, so a namespace that appears meanwhile counts for
	// both or neither.
	targets, targetsKnown := secretScopeNamespaces(cache, namespaces)
	if !allowsSecretsIn(scope, targets, targetsKnown) && !slices.Contains(results.MissingInputs, "secrets") {
		results.MissingInputs = append(results.MissingInputs, "secrets")
	}
	results.OnlyProtectedSecretsUnread = secretsLoaded && targetsKnown && slices.Contains(results.MissingInputs, "secrets") &&
		onlyProtectedSecretsUnread(cache, scope, targets, allSecrets)
	return results
}

// CollectNamespaces returns the Namespace objects that carry namespace-wide
// check opt-outs, or nil when the informer isn't synced cluster-wide. A
// partial list could only show more findings, never hide more, but nil keeps
// NamespaceIgnoreChecks from claiming an opt-out Radar can't fully read.
func CollectNamespaces(cache *k8s.ResourceCache) []*corev1.Namespace {
	if cache == nil || !typedConfigCoverage(cache, k8score.Namespaces, "") {
		return nil
	}
	return ListNamespaced(cache.Namespaces(), nil)
}

func hasCompleteSecretInput(cache *k8s.ResourceCache, namespaces []string, scope *ReadScope) bool {
	targets, known := secretScopeNamespaces(cache, namespaces)
	return allowsSecretsIn(scope, targets, known)
}

// allowsSecretsIn reports whether scope reads the Secrets of every target;
// known is whether targets are all the namespaces there are to read.
func allowsSecretsIn(scope *ReadScope, targets []string, known bool) bool {
	if scope == nil || scope.SecretNamespaces == nil {
		return true
	}
	return known && !slices.ContainsFunc(targets, func(ns string) bool {
		return !scope.allows(schema.GroupVersionResource{Resource: "secrets"}, ns)
	})
}

// secretScopeNamespaces lists the namespaces a scan covers: the selected ones,
// or all of them. It is false when Radar can't list them all.
func secretScopeNamespaces(cache *k8s.ResourceCache, selected []string) ([]string, bool) {
	if len(selected) > 0 {
		return selected, true
	}
	if !cache.IsKindReady(k8score.Namespaces) || !cache.IsKindClusterWide(k8score.Namespaces) {
		return nil, false
	}
	all, err := cache.Namespaces().List(labels.Everything())
	if err != nil {
		return nil, false
	}
	names := make([]string, 0, len(all))
	for _, ns := range all {
		names = append(names, ns.Name)
	}
	return names, true
}

// onlyProtectedSecretsUnread reports whether the scan reads every Secret in
// targets except those in the namespace Radar protects. snapshot is the scan's
// Secrets before scope filtering, nil when it had no Secret lister. One there
// that the scope drops proves a gap the Namespace list may not show yet.
func onlyProtectedSecretsUnread(cache *k8s.ResourceCache, scope *ReadScope, targets []string, snapshot []*corev1.Secret) bool {
	own := k8s.ProtectedNamespace()
	if own == "" || scope == nil || snapshot == nil || !slices.Contains(targets, own) {
		return false
	}
	secrets := schema.GroupVersionResource{Resource: "secrets"}
	return !slices.ContainsFunc(targets, func(ns string) bool {
		return ns != own && !(scope.allows(secrets, ns) && cache.KindCoversNamespace(k8score.Secrets, ns))
	}) && !slices.ContainsFunc(snapshot, func(sec *corev1.Secret) bool {
		return sec.Namespace != own && !scope.allows(secrets, sec.Namespace)
	})
}

func CollectTypedInput(cache *k8s.ResourceCache, namespaces []string) *bp.CheckInput {
	input := collectWorkloadInput(cache, namespaces)
	input.Services = ListNamespaced(cache.Services(), namespaces)
	input.Ingresses = ListNamespaced(cache.Ingresses(), namespaces)
	input.NetworkPolicies = ListNamespaced(cache.NetworkPolicies(), namespaces)
	input.HorizontalPodAutoscalers = ListNamespaced(cache.HorizontalPodAutoscalers(), namespaces)
	input.PodDisruptionBudgets = ListNamespaced(cache.PodDisruptionBudgets(), namespaces)
	input.ConfigMaps = ListNamespaced(cache.ConfigMaps(), namespaces)
	input.Secrets = ListNamespaced(cache.Secrets(), namespaces)
	input.ServiceAccounts = ListNamespaced(cache.ServiceAccounts(), namespaces)
	input.ServiceAccountsNamespace = serviceAccountScopeNamespace(cache.PermissionResult())
	input.LimitRanges = ListNamespaced(cache.LimitRanges(), namespaces)
	return input
}

func networkPolicyInventoryCoverage(cache *k8s.ResourceCache, scope *ReadScope) (bool, map[string]bool) {
	if cache == nil || cache.NetworkPolicies() == nil || !cache.IsKindReady("networkpolicies") {
		return false, map[string]bool{}
	}
	cacheClusterWide := cache.IsKindClusterWide("networkpolicies")
	cacheNamespaces := cache.KindNamespaces("networkpolicies")
	if !cacheClusterWide && cacheNamespaces == nil && cache.KindCoversNamespace("networkpolicies", "__radar_clusterwide_probe__") {
		cacheClusterWide = true
	}
	allowedClusterWide := true
	var allowedNamespaces []string
	if scope != nil && !scope.NetworkPoliciesClusterWide && scope.NetworkPolicyNamespaces != nil {
		allowedClusterWide = false
		allowedNamespaces = scope.NetworkPolicyNamespaces
	}
	if cacheClusterWide && allowedClusterWide {
		return true, nil
	}
	authoritative := make(map[string]bool)
	switch {
	case cacheClusterWide:
		for _, ns := range allowedNamespaces {
			authoritative[ns] = true
		}
	case allowedClusterWide:
		for _, ns := range cacheNamespaces {
			authoritative[ns] = true
		}
	default:
		allowed := make(map[string]bool, len(allowedNamespaces))
		for _, ns := range allowedNamespaces {
			allowed[ns] = true
		}
		for _, ns := range cacheNamespaces {
			if allowed[ns] {
				authoritative[ns] = true
			}
		}
	}
	return false, authoritative
}

func collectWorkloadInput(cache *k8s.ResourceCache, namespaces []string) *bp.CheckInput {
	return &bp.CheckInput{
		Pods:         ListNamespaced(cache.Pods(), namespaces),
		Deployments:  ListNamespaced(cache.Deployments(), namespaces),
		ReplicaSets:  ListNamespaced(cache.ReplicaSets(), namespaces),
		StatefulSets: ListNamespaced(cache.StatefulSets(), namespaces),
		DaemonSets:   ListNamespaced(cache.DaemonSets(), namespaces),
		Jobs:         ListNamespaced(cache.Jobs(), namespaces),
		CronJobs:     ListNamespaced(cache.CronJobs(), namespaces),
	}
}

// listCrossplaneDynamic enumerates the dynamic cache's already-watching
// informers and classifies their contents by spec shape (providerConfigRef
// for MRs, resourceRefs / resourceRef+compositionRef for XRs/Claims). No
// API-group filter — XRs and Claims live in user-defined groups (e.g.
// platform.example.com) that an enumerator can't predict, and a group-
// based filter would silently miss them.
//
// We deliberately don't iterate API discovery and call cache.List() per
// CRD: that path calls EnsureWatching, which starts a persistent informer
// per GVR. On a cluster with the Upbound AWS provider (~1000 CRDs), one
// audit run would permanently start informers for every kind and the
// process would grow unbounded. Instead, the audit acts on what Radar is
// already observing — MRs/XRs in groups nobody has navigated to yet won't
// surface until they're watched for some other reason. Acceptable trade-
// off for an audit pass.
func listCrossplaneDynamic(cache *k8s.DynamicResourceCache, namespaces []string, scope *ReadScope) (mrs, xrs []*unstructured.Unstructured) {
	if cache == nil {
		return nil, nil
	}
	nsSet := make(map[string]bool, len(namespaces))
	for _, ns := range namespaces {
		nsSet[ns] = true
	}
	for _, gvr := range cache.WatchedGVRs() {
		// Skip Crossplane meta groups — XRDs / Compositions / Provider
		// packages have neither providerConfigRef nor resourceRefs so the
		// shape-detection would no-op anyway, but skipping early saves the
		// indexer walk.
		if gvr.Group == "pkg.crossplane.io" || gvr.Group == "apiextensions.crossplane.io" {
			continue
		}
		items, err := cache.ListWatchedReadOnly(gvr)
		if err != nil {
			if !apierrors.IsForbidden(err) && !apierrors.IsUnauthorized(err) {
				log.Printf("[audit] Crossplane scan: skipping %s/%s: %v", gvr.GroupResource(), gvr.Version, err)
			}
			continue
		}
		if len(items) == 0 {
			continue
		}
		for _, u := range items {
			if u == nil || !scope.allows(gvr, u.GetNamespace()) {
				continue
			}
			if len(namespaces) > 0 {
				if ns := u.GetNamespace(); ns != "" && !nsSet[ns] {
					continue
				}
			}
			if isCrossplaneMR(u) {
				mrs = append(mrs, u)
			} else if isCrossplaneComposite(u) {
				xrs = append(xrs, u)
			}
		}
	}
	return mrs, xrs
}

const cnpgGroup = "postgresql.cnpg.io"

// listCNPGDynamic gathers CNPG Clusters (scoped to the audited namespaces —
// they're the subjects the check reports on) plus ScheduledBackups. A
// ScheduledBackup always lives in its Cluster's namespace, so the targets need
// no cross-namespace widening; what they DO need is absence-authority.
//
// `scheduledAuthoritative` is true only when a synced cluster-wide
// ScheduledBackup informer backs the list. Under a namespace-scoped fallback the
// cache knows a subset of namespaces, so "no schedule targets this cluster"
// could just mean "not listed" — the check must not run at all there.
func listCNPGDynamic(cache *k8s.DynamicResourceCache, namespaces []string) (clusters, scheduledBackups []*unstructured.Unstructured, scheduledAuthoritative bool) {
	if cache == nil {
		return nil, nil, false
	}

	clustersGVR := schema.GroupVersionResource{Group: cnpgGroup, Version: "v1", Resource: "clusters"}
	scheduledGVR := schema.GroupVersionResource{Group: cnpgGroup, Version: "v1", Resource: "scheduledbackups"}
	_ = cache.EnsureWatching(clustersGVR) // best-effort; unserved/denied → no-op
	_ = cache.EnsureWatching(scheduledGVR)

	nsSet := make(map[string]bool, len(namespaces))
	for _, ns := range namespaces {
		nsSet[ns] = true
	}
	inScope := func(u *unstructured.Unstructured) bool {
		if len(namespaces) == 0 {
			return true
		}
		ns := u.GetNamespace()
		return ns == "" || nsSet[ns]
	}

	list := func(gvr schema.GroupVersionResource) []*unstructured.Unstructured {
		items, err := cache.ListWatchedReadOnly(gvr)
		if err != nil {
			if !apierrors.IsForbidden(err) && !apierrors.IsUnauthorized(err) {
				log.Printf("[audit] CNPG scan: skipping %s: %v", gvr.GroupResource(), err)
			}
			return nil
		}
		var out []*unstructured.Unstructured
		for _, u := range items {
			if u == nil || !inScope(u) {
				continue
			}
			out = append(out, u)
		}
		return out
	}

	clusters = list(clustersGVR)
	scheduledBackups = list(scheduledGVR)
	scheduledAuthoritative = cache.IsClusterWideSynced(scheduledGVR)
	return clusters, scheduledBackups, scheduledAuthoritative
}

// traefikGroups are the two CRD groups Traefik has shipped — current and legacy.
var traefikGroups = []string{"traefik.io", "traefik.containo.us"}

// traefikRefKinds are the bounded kinds the dangling-ref checks need: routers
// plus their reference targets. (resource, kind) pairs, both v1alpha1.
var traefikRefKinds = []struct{ resource, kind string }{
	{"ingressroutes", "IngressRoute"},
	{"ingressroutetcps", "IngressRouteTCP"},
	{"ingressrouteudps", "IngressRouteUDP"},
	{"middlewares", "Middleware"},
	{"middlewaretcps", "MiddlewareTCP"},
	{"traefikservices", "TraefikService"},
}

// traefikKindForResource maps the bounded ref-resources to their Kind.
var traefikKindForResource = func() map[string]string {
	m := make(map[string]string, len(traefikRefKinds))
	for _, rk := range traefikRefKinds {
		m[rk.resource] = rk.kind
	}
	return m
}()

// listTraefikDynamic gathers Traefik routers (scoped to `namespaces`) plus their
// reference TARGETS (Middlewares + TraefikServices, gathered CLUSTER-WIDE so a
// legitimate cross-namespace reference resolves). The kind set is bounded
// (≤ 6 kinds × 2 groups), so we ensure-watch each up front (cheap; EnsureWatching
// rejects unserved/denied GVRs via SupportsWatchGVR).
//
// `authoritative` keys (group\x00Kind) mark target GVRs served by a SYNCED,
// CLUSTER-WIDE informer. Only those are authoritative for "object X is absent
// from the cluster" — under a namespace-scoped fallback the cache knows only a
// subset of namespaces, so the check must NOT assert absence there. This single
// per-GVR gate fixes the false-positive (partial coverage), the per-kind
// granularity (Middleware vs MiddlewareTCP, each its own GVR), and the
// one-stuck-informer-suppresses-all problems together — each GVR is independent.
func listTraefikDynamic(cache *k8s.DynamicResourceCache, namespaces []string) (routes, middlewares, traefikServices, middlewareSubjects []*unstructured.Unstructured, authoritative map[string]bool) {
	if cache == nil {
		return nil, nil, nil, nil, nil
	}

	for _, group := range traefikGroups {
		for _, rk := range traefikRefKinds {
			gvr := schema.GroupVersionResource{Group: group, Version: "v1alpha1", Resource: rk.resource}
			_ = cache.EnsureWatching(gvr) // best-effort; unserved/denied → no-op
		}
	}

	nsSet := make(map[string]bool, len(namespaces))
	for _, ns := range namespaces {
		nsSet[ns] = true
	}

	authoritative = map[string]bool{}
	for _, gvr := range cache.WatchedGVRs() {
		if gvr.Group != "traefik.io" && gvr.Group != "traefik.containo.us" {
			continue
		}
		kind := traefikKindForResource[gvr.Resource]
		if kind == "" {
			continue // not a kind the checks read
		}
		items, err := cache.ListWatchedReadOnly(gvr)
		if err != nil {
			if !apierrors.IsForbidden(err) && !apierrors.IsUnauthorized(err) {
				log.Printf("[audit] Traefik scan: skipping %s/%s: %v", gvr.GroupResource(), gvr.Version, err)
			}
			continue
		}
		// A target kind is authoritative for absence only when a synced
		// cluster-wide informer serves it.
		isTarget := gvr.Resource != "ingressroutes" && gvr.Resource != "ingressroutetcps" && gvr.Resource != "ingressrouteudps"
		if isTarget && cache.IsClusterWideSynced(gvr) {
			authoritative[gvr.Group+"\x00"+kind] = true
		}
		for _, u := range items {
			if u == nil {
				continue
			}
			switch u.GetKind() {
			case "IngressRoute", "IngressRouteTCP", "IngressRouteUDP":
				// Routes are the audited subjects → scope to the requested namespaces.
				if len(namespaces) > 0 {
					if ns := u.GetNamespace(); ns != "" && !nsSet[ns] {
						continue
					}
				}
				routes = append(routes, u)
			case "Middleware", "MiddlewareTCP":
				middlewares = append(middlewares, u) // cluster-wide (cross-ns resolution)
				// Also a subject for the chain/errors checks when in an audited ns.
				if len(namespaces) == 0 || nsSet[u.GetNamespace()] {
					middlewareSubjects = append(middlewareSubjects, u)
				}
			case "TraefikService":
				traefikServices = append(traefikServices, u)
			}
		}
	}
	return routes, middlewares, traefikServices, middlewareSubjects, authoritative
}

// isCrossplaneMR mirrors the frontend heuristic — a Managed Resource always
// has a providerConfigRef (v1: spec.providerConfigRef, v2: spec.crossplane.providerConfigRef).
// We require the ref to be a non-empty object, not just a present key: TS-side
// uses truthiness (a `null` ref is "no ref"), and a key-existence check would
// flag `providerConfigRef: null` as an MR here but not in the UI.
func isCrossplaneMR(u *unstructured.Unstructured) bool {
	if u == nil {
		return false
	}
	spec, ok := u.Object["spec"].(map[string]interface{})
	if !ok {
		return false
	}
	if _, ok := spec["providerConfigRef"].(map[string]interface{}); ok {
		return true
	}
	if cp, ok := spec["crossplane"].(map[string]interface{}); ok {
		if _, ok := cp["providerConfigRef"].(map[string]interface{}); ok {
			return true
		}
	}
	return false
}

// isCrossplaneComposite matches XRs and v1 Claims. XRs expose
// spec.resourceRefs (v1) or spec.crossplane.resourceRefs (v2); v1 Claims
// expose singular spec.resourceRef + spec.compositionRef pointing at their
// bound XR. Without the singular-ref arm a stuck Claim would never appear in
// crossplaneStuck findings — a documented audit feature would be silently
// missing for the entire Claim category.
// MRs are excluded by the providerConfigRef check above; they share the same
// group set as XRs/Claims and need to be discriminated by spec shape.
func isCrossplaneComposite(u *unstructured.Unstructured) bool {
	if u == nil {
		return false
	}
	if isCrossplaneMR(u) {
		return false
	}
	spec, ok := u.Object["spec"].(map[string]interface{})
	if !ok {
		return false
	}
	if _, ok := spec["resourceRefs"].([]interface{}); ok {
		return true
	}
	if cp, ok := spec["crossplane"].(map[string]interface{}); ok {
		if _, ok := cp["resourceRefs"].([]interface{}); ok {
			return true
		}
	}
	// v1 Claim: singular resourceRef pointing at the XR, plus compositionRef.
	// Both must be present — singular resourceRef alone shows up in unrelated
	// CRDs.
	if _, hasRef := spec["resourceRef"].(map[string]interface{}); hasRef {
		if _, hasComp := spec["compositionRef"].(map[string]interface{}); hasComp {
			return true
		}
	}
	return false
}

// lister is a generic interface that all typed K8s listers satisfy.
type Lister[T any] interface {
	List(selector labels.Selector) ([]*T, error)
}

// ListNamespaced fetches all objects from a lister, optionally filtered by
// namespaces. Returns nil ONLY for a nil lister (kind disabled / RBAC denied);
// an available lister with zero matches returns an empty non-nil slice.
// CheckInput distinguishes the two — nil skips the dependent checks and lands
// in ScanResults.MissingInputs, so conflating "none exist" with "couldn't
// list" would both suppress findings (e.g. missingPDB on a PDB-less cluster)
// and misreport scan completeness.
// FilterEventsNamespaced filters cached Events across namespaces (empty means
// all namespaces) without materializing non-matching Events. Returns nil when
// the Events informer is unavailable and a non-nil empty slice when readable
// with zero matches, preserving ListNamespaced's availability contract.
func FilterEventsNamespaced(cache *k8s.ResourceCache, namespaces []string, match func(k8score.EventView) bool) []*corev1.Event {
	if cache == nil || cache.Events() == nil {
		return nil
	}
	out := []*corev1.Event{}
	if len(namespaces) == 0 {
		items, _ := cache.FilterEvents("", match)
		out = append(out, items...)
		return out
	}
	seen := make(map[string]struct{}, len(namespaces))
	for _, ns := range namespaces {
		if _, dup := seen[ns]; dup {
			continue
		}
		seen[ns] = struct{}{}
		items, _ := cache.FilterEvents(ns, match)
		out = append(out, items...)
	}
	return out
}

func ListNamespaced[T any, L Lister[T]](l L, namespaces []string) []*T {
	var zero L
	if any(l) == any(zero) {
		return nil
	}
	if len(namespaces) == 0 {
		items, _ := l.List(labels.Everything())
		if items == nil {
			items = []*T{}
		}
		return items
	}
	// For namespace-filtered queries we rely on the global list + filter approach
	// since typed listers use different namespace lister types that don't share
	// a common interface. This is simple and fast for cached data.
	all, _ := l.List(labels.Everything())
	nsSet := make(map[string]bool, len(namespaces))
	for _, ns := range namespaces {
		nsSet[ns] = true
	}
	filtered := []*T{}
	for _, item := range all {
		ns, ok := extractNamespace(item)
		if !ok {
			continue
		}
		if ns == "" || nsSet[ns] {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

func extractNamespace(obj any) (string, bool) {
	metadata, ok := obj.(metav1.Object)
	if !ok {
		return "", false
	}
	return metadata.GetNamespace(), true
}

// gitOpsRoots reports whether the cluster actually does GitOps — at least one
// Argo Application / Flux Kustomization / Flux HelmRelease OBJECT exists — and
// collects the Argo Application names for the coverage check's label-tracking
// cross-reference. CRD registration alone is deliberately not enough: leftover
// CRDs after an uninstall (or CRDs applied without a controller) would gate the
// coverage check open and flag every workload on a cluster that doesn't do
// GitOps at all.
//
// Argo app names matter because Argo's label tracking mode
// (application.resourceTrackingMethod: label) stamps managed resources with
// only app.kubernetes.io/instance — by shape indistinguishable from a generic
// Helm/kustomize label. The coverage check treats that label as GitOps-managed
// only when its value names a real Application.
func gitOpsRoots(discovery *k8s.ResourceDiscovery, dc *k8s.DynamicResourceCache) (present bool, argoAppNames map[string]struct{}) {
	if discovery == nil || dc == nil {
		return false, nil
	}
	list := func(kind, group string) []*unstructured.Unstructured {
		gvr, ok := discovery.GetGVRWithGroup(kind, group)
		if !ok {
			return nil
		}
		items, err := dc.ListWatchedReadOnly(gvr)
		if err != nil {
			return nil
		}
		return items
	}
	apps := list("Application", "argoproj.io")
	if len(apps) > 0 {
		present = true
		argoAppNames = localArgoAppNames(apps)
	}
	if !present {
		present = len(list("Kustomization", "kustomize.toolkit.fluxcd.io")) > 0 ||
			len(list("HelmRelease", "helm.toolkit.fluxcd.io")) > 0
	}
	return present, argoAppNames
}

// localArgoAppNames names the Applications that deploy to this cluster. A
// remote-destination Application's instance label names nothing local.
func localArgoAppNames(apps []*unstructured.Unstructured) map[string]struct{} {
	out := make(map[string]struct{}, len(apps))
	for _, app := range apps {
		if gitops.IsInClusterDestination(app) {
			out[app.GetName()] = struct{}{}
		}
	}
	return out
}

// serviceAccountScopeNamespace reports the single namespace the SA informer
// is scoped to when the startup probe fell back from cluster-wide, or ""
// for cluster-wide coverage. Checks use it to avoid evaluating SA-dependent
// subjects outside the inventory's reach.
func serviceAccountScopeNamespace(perm *k8s.PermissionCheckResult) string {
	if perm == nil {
		return ""
	}
	if scope, ok := perm.Scopes[k8score.ServiceAccounts]; ok && scope.Enabled {
		return scope.Namespace
	}
	return ""
}
