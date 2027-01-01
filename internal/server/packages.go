package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/packages"
	"github.com/skyhook-io/radar/pkg/subject"
)

// toPackagesOverlay maps the unified resolver's app-overlay (pkg/subject) into
// the plain packages.Overlay carried on the wire. nil → nil (raw-always: no
// app-overlay degrades to package/subject-only on the Applications surface).
func toPackagesOverlay(ao *subject.AppOverlay) *packages.Overlay {
	if ao == nil {
		return nil
	}
	return &packages.Overlay{
		Key:        ao.Winner.Key,
		Tier:       int(ao.Winner.Tier),
		Confidence: string(ao.Winner.Confidence),
	}
}

// declarationOverlay derives the app-overlay for a GitOps declaration from its
// own identity, mirroring the key format pkg/subject.ResolveOverlay produces
// for the workloads the controller stamps — so a Helm-labeled workload and its
// managing declaration collapse to one app. Argo App → tier 3; Flux HelmRelease
// → tier 1; Flux Kustomization → tier 2.
func declarationOverlay(kind string, d packages.Declaration) *packages.Overlay {
	switch kind {
	case "Application":
		return &packages.Overlay{Key: d.Namespace + "/Application/" + d.Name, Tier: int(subject.TierArgoTrackingID), Confidence: string(subject.ConfidenceHigh)}
	case "HelmRelease":
		return &packages.Overlay{Key: d.Namespace + "/HelmRelease/" + d.Name, Tier: int(subject.TierFluxHelmRelease), Confidence: string(subject.ConfidenceHigh)}
	case "Kustomization":
		return &packages.Overlay{Key: d.Namespace + "/Kustomization/" + d.Name, Tier: int(subject.TierFluxKustomize), Confidence: string(subject.ConfidenceHigh)}
	}
	return nil
}

// packagesCacheTTL bounds how often we recompute the merged package
// list. Aggregate is cheap; the inputs (Helm secret reads, dynamic-cache
// walks) are not. Cache is not event-invalidated; new installs become
// visible within TTL.
const packagesCacheTTL = 60 * time.Second

// packagesCacheMaxEntries caps cache map growth. Each (user, namespace
// set) tuple gets an entry; under multi-user Hub-mode use the map would
// otherwise grow unbounded. When the cap is exceeded we evict the
// oldest entry. Var (not const) so tests can lower the cap to drive
// the eviction-at-insert path with a small fixture.
var packagesCacheMaxEntries = 256

var (
	packagesCacheMu sync.Mutex
	packagesCache   = map[string]packagesCacheEntry{}
)

type packagesCacheEntry struct {
	at     time.Time
	rows   []packages.PackageRow
	errors []SourceError
}

// PackagesResponse is the on-wire shape returned by /api/packages.
type PackagesResponse struct {
	Packages       []packages.PackageRow `json:"packages"`
	GeneratedAt    time.Time             `json:"generatedAt"`
	SourcesUsed    []packages.SourceCode `json:"sourcesUsed"`
	SourcesErrored []SourceError         `json:"sourcesErrored,omitempty"`
}

// SourceError carries a per-source failure. Field names + JSON tags
// are part of the /api/packages public response shape — wire-stable.
// Code values are likewise stable (see ErrCode* below); add new codes,
// never rename. Renaming any of these fields silently breaks the frontend
// (radar-hub-web) and MCP fleet_list_packages clients.
type SourceError struct {
	Source     packages.SourceCode `json:"source"`
	StatusCode int                 `json:"statusCode,omitempty"`
	Error      string              `json:"error"`
	// Code is a machine-readable category for this failure. Stable
	// across phrasing changes in Error so consumers (the frontend's
	// categorize fn, MCP clients) can branch without string-matching
	// log messages. Populated for known failure shapes; empty for
	// generic errors (consumer falls back to category="failed").
	// Producer: errorCodeForHelm in this file. Consumer: the frontend's
	// categorizeSourceError in radar-hub-web.
	Code string `json:"code,omitempty"`
	// AffectedNamespaces, when set, lists the namespaces this error
	// applies to. Populated when the error is scoped (e.g., a
	// per-namespace Helm RBAC denial); empty when cluster-wide.
	// Lets consumers reason about partial-result scope without
	// reverse-parsing the Error string.
	AffectedNamespaces []string `json:"affectedNamespaces,omitempty"`
}

// Error code constants. Stable wire values that the frontend and MCP clients
// branch on. Add new codes here, never rename.
const (
	ErrCodeRBACDenied   = "rbac_denied"
	ErrCodeUnreachable  = "unreachable"
	ErrCodeTimedOut     = "timed_out"
	ErrCodeUnconfigured = "unconfigured"
	ErrCodeAuthRequired = "auth_required"
	// ErrCodeCollectionDisabledByPolicy: Radar doesn't read Helm's release
	// Secrets because --secret-access=none turned its own Secret reads off.
	ErrCodeCollectionDisabledByPolicy = "collection_disabled_by_policy"
)

// errorCodeForHelm classifies a Helm error string + status into a
// stable Code value. The frontend used to do this with regex on the user-
// visible string; doing it backend-side means a phrasing change in
// the SDK doesn't silently move errors into "failed" until someone
// updates the regex too.
func errorCodeForHelm(err string, statusCode int) string {
	e := strings.ToLower(err)
	switch {
	// First: the policy sentence names rbac.secretAccess, which the RBAC
	// case below would otherwise claim.
	case strings.Contains(err, k8s.SecretCollectionDisabledMessage):
		return ErrCodeCollectionDisabledByPolicy
	case statusCode == http.StatusUnauthorized,
		strings.Contains(e, "unauthorized"),
		strings.Contains(e, "credentials expired"),
		strings.Contains(e, "token expired"):
		return ErrCodeAuthRequired
	case statusCode == http.StatusForbidden,
		strings.Contains(e, "rbac"),
		strings.Contains(e, "forbidden"),
		strings.Contains(e, "not authorized"),
		strings.Contains(e, "cannot list"):
		return ErrCodeRBACDenied
	case strings.Contains(e, "no kubeconfig path"),
		strings.Contains(e, "no resolved rest.config"),
		strings.Contains(e, "no in-cluster rest config"),
		strings.Contains(e, "client not initialized"),
		strings.Contains(e, "connect in progress"):
		return ErrCodeUnconfigured
	case strings.Contains(e, "context deadline exceeded"),
		strings.Contains(e, "timed out"),
		strings.Contains(e, "timeout"):
		return ErrCodeTimedOut
	case strings.Contains(e, "connection refused"),
		strings.Contains(e, "no such host"),
		strings.Contains(e, "dial tcp"),
		strings.Contains(e, "cluster unreachable"):
		// Note: "i/o timeout" is dead here — the timed_out case above
		// matches "timeout" which subsumes it. The TimedOut classification
		// is the right one for that shape (see test "timeout + dial tcp").
		return ErrCodeUnreachable
	}
	return ""
}

// ListPackagesParams carries the filters the REST + MCP handlers both
// support.
type ListPackagesParams struct {
	// Namespaces filters returned rows by release-namespace.
	// nil = all namespaces. Empty (non-nil) slice = "no access" → returns
	// an empty response without consulting the cache.
	Namespaces []string
	Source     string // H/L/C/A/F or empty
	Chart      string // case-insensitive substring or empty
	// User identity for Helm release secret reads. Empty username means
	// "use the SA identity" (helm.ListReleasesAsUser convention).
	User   string
	Groups []string
	// StatusScope is where the caller may see live object status, which Helm
	// release health is computed from. Its zero value reads no status, so a
	// caller that leaves it out gets "unknown" health rather than health over
	// objects it can't read.
	StatusScope helm.NamespaceStatusScope
}

// ErrInvalidSourceCode is returned when ListPackagesParams.Source is set
// but doesn't match one of the five known source codes (H/L/C/A/F).
// REST handlers map this to 400; MCP returns it as a tool error so the
// agent doesn't get a silent empty list and conclude "nothing installed."
var ErrInvalidSourceCode = packagesError("invalid source code (want one of H, L, C, A, F)")

// ListPackages is the public entry point shared by the REST handler
// and the MCP tool.
func ListPackages(ctx context.Context, p ListPackagesParams) (PackagesResponse, error) {
	// Validate source filter at the boundary — without this, an invalid
	// or typo'd `?source=helm` would silently return an empty list
	// (HTTP 200) and a downstream consumer would conclude "nothing
	// installed via Helm."
	if p.Source != "" {
		if !packages.SourceCode(strings.ToUpper(p.Source)).Valid() {
			return PackagesResponse{}, ErrInvalidSourceCode
		}
	}

	// Auth-restricted to no namespaces → empty response, skip cache.
	if p.Namespaces != nil && len(p.Namespaces) == 0 {
		return PackagesResponse{
			Packages:       []packages.PackageRow{},
			GeneratedAt:    time.Now(),
			SourcesUsed:    []packages.SourceCode{},
			SourcesErrored: nil,
		}, nil
	}

	ctx = k8s.CaptureConnection(ctx)
	cache := k8s.ConnectionFrom(ctx).ResourceCache()
	if cache == nil {
		return PackagesResponse{}, errResourceCacheUnavailable
	}
	cacheKey := packagesCacheKeyFor(cache.Generation(), p.Namespaces, p.StatusScope)
	packagesCacheMu.Lock()
	entry, hit := packagesCache[cacheKey]
	packagesCacheMu.Unlock()

	var rows []packages.PackageRow
	var sourceErrs []SourceError
	var generatedAt time.Time
	if hit && time.Since(entry.at) < packagesCacheTTL {
		rows = entry.rows
		sourceErrs = entry.errors
		generatedAt = entry.at
	} else {
		var err error
		rows, sourceErrs, err = computePackagesInternal(ctx, cache, p.Namespaces, p.StatusScope)
		if err != nil {
			return PackagesResponse{}, err
		}
		// The entry is shared by every caller with this scope, so a read cut
		// short by this caller leaving must not be stored as the inventory.
		// A deadline is the server's own budget, and its partial result is
		// what every caller would get, so that one is kept.
		if errors.Is(ctx.Err(), context.Canceled) {
			return PackagesResponse{}, ctx.Err()
		}
		generatedAt = time.Now()
		if len(sourceErrs) > 0 {
			log.Printf("[packages] computed with %d source errors: %+v", len(sourceErrs), sourceErrs)
		}
		packagesCacheMu.Lock()
		for k, e := range packagesCache {
			if generatedAt.Sub(e.at) >= packagesCacheTTL {
				delete(packagesCache, k)
			}
		}
		if len(packagesCache) >= packagesCacheMaxEntries {
			evictOldestPackagesCacheEntry()
		}
		packagesCache[cacheKey] = packagesCacheEntry{at: generatedAt, rows: rows, errors: sourceErrs}
		packagesCacheMu.Unlock()
	}

	if p.Source != "" {
		rows = filterBySource(rows, packages.SourceCode(strings.ToUpper(p.Source)))
	}
	if p.Chart != "" {
		rows = filterByChartSubstring(rows, strings.ToLower(p.Chart))
	}

	if rows == nil {
		rows = []packages.PackageRow{}
	}
	used := sourcesUsed(rows)
	if used == nil {
		used = []packages.SourceCode{}
	}
	return PackagesResponse{
		Packages:       rows,
		GeneratedAt:    generatedAt,
		SourcesUsed:    used,
		SourcesErrored: sourceErrs,
	}, nil
}

// evictOldestPackagesCacheEntry drops the entry with the earliest `at`.
// Caller must hold packagesCacheMu.
func evictOldestPackagesCacheEntry() {
	var oldestKey string
	var oldestAt time.Time
	first := true
	for k, e := range packagesCache {
		if first || e.at.Before(oldestAt) {
			oldestKey = k
			oldestAt = e.at
			first = false
		}
	}
	if !first {
		delete(packagesCache, oldestKey)
	}
}

func clearPackagesCache() {
	packagesCacheMu.Lock()
	packagesCache = map[string]packagesCacheEntry{}
	packagesCacheMu.Unlock()
}

// packagesCacheKeyFor produces a stable cache key from the generation of
// the resource cache the list is computed from and the requested namespace
// set. The generation keeps a list computed from the previous cluster, which
// can finish after a context switch cleared the cache, out of the new
// cluster's entries. User identity is intentionally NOT part of the key:
// inventory reads run via the ServiceAccount (see computePackagesInternal),
// so the result is identical for any caller with the same namespace
// scope and status scope. Sharing entries across users avoids N-way
// duplication and premature LRU eviction in multi-user Cloud deployments.
// The status scope is in the key because Helm release health counts only
// objects the caller may see.
func packagesCacheKeyFor(generation uint64, namespaces []string, status helm.NamespaceStatusScope) string {
	var b strings.Builder
	b.WriteString(strconv.FormatUint(generation, 10))
	b.WriteByte('|')
	if namespaces == nil {
		b.WriteByte('*')
	} else {
		// Sort defensively; the handler already sorts, but MCP / direct
		// callers might not.
		ns := append([]string(nil), namespaces...)
		sort.Strings(ns)
		b.WriteString(strings.Join(ns, ","))
	}
	b.WriteString("|status:")
	b.WriteString(status.CacheKey())
	return b.String()
}

// handleListPackages serves GET /api/packages.
//
// Query params:
//
//	?namespaces=a,b,c | ?namespace=a — limit to release-namespace ∈ set.
//	?source=H|L|C|A|F                — limit to rows where this source contributed.
//	?chart=<substr>                  — case-insensitive substring on chart name.
//
// Returns 200 even when some sources failed (per-source failures are
// attributed in `sourcesErrored`).
func (s *Server) handleListPackages(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	r = r.WithContext(k8s.CaptureConnection(r.Context()))
	namespaces := s.parseNamespacesForUser(r)
	visible, checkFailed := s.getUserNamespacesWithStatus(r, nil)
	user, groups := userCredsForPackages(r)
	resp, err := ListPackages(r.Context(), ListPackagesParams{
		Namespaces:  namespaces,
		Source:      r.URL.Query().Get("source"),
		Chart:       r.URL.Query().Get("chart"),
		User:        user,
		Groups:      groups,
		StatusScope: helm.NamespaceStatusScope{Namespaces: visible, Checked: !checkFailed},
	})
	if err != nil {
		if errors.Is(err, errResourceCacheUnavailable) {
			s.writeError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		if errors.Is(err, ErrInvalidSourceCode) {
			s.writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if errors.Is(r.Context().Err(), context.Canceled) {
			return // the caller left; there is no one to answer
		}
		log.Printf("[packages] ListPackages failed: %v", err)
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Agents read this through the Hub.
	s.writeRedactedJSON(w, resp)
}

// computePackagesInternal reads from all sources, merges via
// packages.Aggregate, and post-filters by the requested namespace set.
// Per-source errors are attributed but non-fatal.
//
// User identity is intentionally NOT a parameter: every read source
// here is inventory metadata that uses the ServiceAccount under
// cloud-mode (see the helm comment below for the rationale). User
// identity does still flow through ListPackagesParams for cache
// scoping and for sensitive Helm endpoints invoked elsewhere.
func computePackagesInternal(ctx context.Context, cache *k8s.ResourceCache, namespaces []string, status helm.NamespaceStatusScope) ([]packages.PackageRow, []SourceError, error) {
	src := packages.Sources{}
	var errs []SourceError

	// Helm releases (source H). Inventory reads pass empty user/groups
	// so the SA does the read — see deploy/helm/radar/templates/clusterrole.yaml
	// for the secrets-rule rationale (radar:viewer → K8s `view` excludes
	// secrets, so impersonating would 403 viewers on inventory metadata
	// that isn't credential data). Sensitive Helm reads (GetValues,
	// GetManifest) and all writes still impersonate.
	helmReleases, helmErrs := collectHelmReleases(ctx, namespaces, nil, status)
	src.Helm = helmReleases
	errs = append(errs, helmErrs...)

	// Workloads (source L) — Deployments + DaemonSets + StatefulSets.
	workloads, listerErr := collectWorkloadInputs(cache, namespaces)
	src.Workloads = workloads
	if listerErr != nil {
		errs = append(errs, SourceError{Source: packages.SourceLabels, Error: listerErr.Error()})
	}

	// CRDs (source C). Always cluster-scoped.
	if crds, err := cache.ListDynamicWithGroup(ctx, "CustomResourceDefinition", "", "apiextensions.k8s.io"); err == nil {
		src.CRDs = make([]packages.CRD, 0, len(crds))
		for _, c := range crds {
			obj := c.Object
			specMap, _ := obj["spec"].(map[string]any)
			group, _ := specMap["group"].(string)
			names, _ := specMap["names"].(map[string]any)
			kind, _ := names["kind"].(string)
			plural, _ := names["plural"].(string)
			versions, _ := specMap["versions"].([]any)
			var versionNames []string
			for _, v := range versions {
				if vm, ok := v.(map[string]any); ok {
					if name, ok := vm["name"].(string); ok {
						versionNames = append(versionNames, name)
					}
				}
			}
			src.CRDs = append(src.CRDs, packages.CRD{
				Name:     c.GetName(),
				Group:    group,
				Kind:     kind,
				Plural:   plural,
				Versions: versionNames,
			})
		}
	} else {
		errs = append(errs, SourceError{Source: packages.SourceCRDs, Error: err.Error()})
	}

	// GitOps declarations (sources A + F). Listed cluster-wide regardless
	// of the requested namespaces: Argo Apps live in `argocd` but target
	// other namespaces (and Flux HRs use spec.targetNamespace), so the
	// declaration's own namespace is the wrong filter — the post-aggregate
	// step below scopes by target namespace via row.Namespace.
	src.GitOpsDeclarations = collectGitOpsDeclarations(ctx, cache, &errs)

	rows := packages.Aggregate(src)

	// Post-aggregate namespace filter. CRD-only rows (Namespace == "")
	// are dropped from namespaced queries.
	if namespaces != nil {
		allowed := map[string]bool{}
		for _, ns := range namespaces {
			allowed[ns] = true
		}
		filtered := make([]packages.PackageRow, 0, len(rows))
		for _, r := range rows {
			if allowed[r.Namespace] {
				filtered = append(filtered, r)
			}
		}
		rows = filtered
	}

	return rows, errs, nil
}

// manualHelmStorageScope splits the namespaces Radar can see into those whose
// Helm storage it may read and those it was refused. Tests replace it.
var manualHelmStorageScope = helm.ResolveNoAuthStorageScope

// manualSecretsGrantedNowhere reports whether, under manual, Radar collects
// Secrets in no namespace, and the namespaces it can see. Tests replace it.
var manualSecretsGrantedNowhere = func(ctx context.Context) (namespaces []string, nowhere bool) {
	cache := k8s.BoundOrCurrent(ctx).ResourceCache()
	if cache == nil || cache.KindReadinessFor(k8score.Secrets) != k8s.KindUnavailable {
		return nil, false
	}
	namespaces, _ = k8s.GetAccessibleNamespaces(ctx)
	return namespaces, true
}

// collectHelmReleases reads Helm releases for the requested namespace
// scope, attributing per-source errors. RBAC denials are non-fatal —
// they surface as a SourceError with StatusCode 403 so the caller can
// distinguish "cluster has no Helm" from "user can't read Helm secrets."
//
// nil namespaces → cluster-wide (one call)
// single namespace → that namespace (one call)
// multi-namespace → one call per namespace; per-namespace forbidden
// errors are coalesced into one SourceError so a user with access to
// ns-a but not ns-b still sees ns-a's releases.
func collectHelmReleases(ctx context.Context, namespaces []string, user *auth.User, status helm.NamespaceStatusScope) ([]packages.HelmRelease, []SourceError) {
	// Defensive: empty (non-nil) slice means "no namespaces authorized";
	// callers should short-circuit before reaching here, but guard
	// against a future caller that forgets and would otherwise fall
	// through to a cluster-wide read.
	if namespaces != nil && len(namespaces) == 0 {
		return nil, nil
	}
	ctx = k8s.CaptureConnection(ctx)
	hClient := helm.GetClient(ctx)
	if hClient == nil {
		return nil, []SourceError{{
			Source: packages.SourceHelm,
			Error:  "helm client not initialized (cluster connect in progress or failed)",
			Code:   ErrCodeUnconfigured,
		}}
	}
	scopes := []string{""}
	var forbiddenNamespaces []string
	switch {
	case len(namespaces) == 1:
		scopes = []string{namespaces[0]}
	case len(namespaces) > 1:
		scopes = namespaces
	case namespaces == nil && user == nil && k8s.ManualSecretAccess:
		// Under manual the admin grants Radar Secrets per namespace, so a
		// cluster-wide list would be refused and hide every grant. Read the
		// namespaces Radar's Secret scan found readable; the ones it saw
		// refused are reported below like any other refused namespace.
		if read, skipped := manualHelmStorageScope(ctx); len(read) > 0 {
			scopes = read
			forbiddenNamespaces = skipped
		} else if refused, nowhere := manualSecretsGrantedNowhere(ctx); nowhere && len(refused) > 0 {
			// No grant anywhere: every namespace is refused, so name them
			// rather than report one cluster-wide refusal.
			scopes = nil
			forbiddenNamespaces = refused
		}
	}
	var out []packages.HelmRelease
	var otherErrNamespaces []string
	var otherErrs []error
	for _, ns := range scopes {
		releases, err := hClient.ListReleasesAsUser(ctx, ns, user, status)
		if errors.Is(err, k8s.ErrSecretCollectionDisabled) {
			// Every namespace would refuse the same way: one entry says so.
			return nil, []SourceError{{
				Source: packages.SourceHelm,
				Error:  err.Error(),
				Code:   ErrCodeCollectionDisabledByPolicy,
			}}
		}
		if err == nil {
			for _, h := range releases {
				out = append(out, packages.HelmRelease{
					Name:           h.Name,
					Namespace:      h.Namespace,
					Chart:          h.Chart,
					ChartVersion:   h.ChartVersion,
					AppVersion:     h.AppVersion,
					Status:         h.Status,
					ResourceHealth: packages.Health(h.ResourceHealth),
				})
			}
			continue
		}
		if helm.IsForbiddenError(err) {
			forbiddenNamespaces = append(forbiddenNamespaces, ns)
			continue
		}
		otherErrNamespaces = append(otherErrNamespaces, ns)
		otherErrs = append(otherErrs, fmt.Errorf("ns=%q: %w", ns, err))
	}
	var errs []SourceError
	if len(forbiddenNamespaces) > 0 {
		errs = append(errs, SourceError{
			Source:             packages.SourceHelm,
			StatusCode:         http.StatusForbidden,
			Error:              "RBAC denied (helm release secrets): " + describeNamespaces(forbiddenNamespaces),
			Code:               ErrCodeRBACDenied,
			AffectedNamespaces: namespaceList(forbiddenNamespaces),
		})
	}
	if len(otherErrs) > 0 {
		joined := errors.Join(otherErrs...).Error()
		errs = append(errs, SourceError{
			Source:             packages.SourceHelm,
			Error:              joined,
			Code:               errorCodeForHelm(joined, 0),
			AffectedNamespaces: namespaceList(otherErrNamespaces),
		})
	}
	return out, errs
}

// describeNamespaces produces a human-readable label for a slice of
// namespace scopes. Empty string means "cluster-wide" — callers should
// continue to read AffectedNamespaces for structured access.
func describeNamespaces(scopes []string) string {
	labels := make([]string, 0, len(scopes))
	for _, ns := range scopes {
		if ns == "" {
			labels = append(labels, "cluster-wide")
			continue
		}
		labels = append(labels, ns)
	}
	return strings.Join(labels, ", ")
}

// namespaceList drops the "" sentinel (cluster-wide) — empty slice means
// the error applied cluster-wide; non-empty lists explicit namespaces.
func namespaceList(scopes []string) []string {
	out := make([]string, 0, len(scopes))
	for _, ns := range scopes {
		if ns != "" {
			out = append(out, ns)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// collectWorkloadInputs reads Deployments + DaemonSets + StatefulSets
// from the cache and converts them to the packages.Workload shape used
// by the merger. Only workloads with helm.sh/chart label OR
// meta.helm.sh/release-name annotation contribute. Errors from any
// lister/namespace combination are joined (with kind+ns context) so
// the caller can attribute them to source L without dropping any.
func collectWorkloadInputs(cache *k8s.ResourceCache, namespaces []string) ([]packages.Workload, error) {
	var out []packages.Workload
	var listerErrs []error
	noteErr := func(kind, ns string, err error) {
		if err == nil {
			return
		}
		nsLabel := ns
		if nsLabel == "" {
			nsLabel = "*"
		}
		listerErrs = append(listerErrs, fmt.Errorf("%s ns=%s: %w", kind, nsLabel, err))
	}
	add := func(kind, ns, name string, lbls, anns map[string]string, health packages.Health) {
		if lbls["helm.sh/chart"] == "" && anns["meta.helm.sh/release-name"] == "" {
			return
		}
		// Resolve the Tier-2 app-overlay from the workload's metadata via the
		// unified resolver. allowBareApp=false: a bare `app` label alone never
		// silently groups (raw-always — see pkg/subject.ResolveOverlay).
		meta := metav1.ObjectMeta{Namespace: ns, Name: name, Labels: lbls, Annotations: anns}
		out = append(out, packages.Workload{
			Kind:        kind,
			Namespace:   ns,
			Name:        name,
			Labels:      lbls,
			Annotations: anns,
			Health:      health,
			Overlay:     toPackagesOverlay(subject.ResolveOverlay(&meta, false)),
		})
	}

	// listFor expands the namespace set into per-namespace calls (or one
	// cluster-wide call when namespaces is nil).
	forEachNamespace := func(fn func(ns string)) {
		if namespaces == nil {
			fn("")
			return
		}
		for _, ns := range namespaces {
			fn(ns)
		}
	}

	if depLister := cache.Deployments(); depLister != nil {
		forEachNamespace(func(ns string) {
			if ns == "" {
				items, err := depLister.List(labels.Everything())
				noteErr("Deployment", ns, err)
				for _, d := range items {
					add("Deployment", d.Namespace, d.Name, d.Labels, d.Annotations,
						levelToPackagesHealth(health.Workload(d, time.Now()).Level))
				}
				return
			}
			items, err := depLister.Deployments(ns).List(labels.Everything())
			noteErr("Deployment", ns, err)
			for _, d := range items {
				add("Deployment", d.Namespace, d.Name, d.Labels, d.Annotations,
					levelToPackagesHealth(health.Workload(d, time.Now()).Level))
			}
		})
	}
	if dsLister := cache.DaemonSets(); dsLister != nil {
		forEachNamespace(func(ns string) {
			if ns == "" {
				items, err := dsLister.List(labels.Everything())
				noteErr("DaemonSet", ns, err)
				for _, d := range items {
					add("DaemonSet", d.Namespace, d.Name, d.Labels, d.Annotations,
						levelToPackagesHealth(health.Workload(d, time.Now()).Level))
				}
				return
			}
			items, err := dsLister.DaemonSets(ns).List(labels.Everything())
			noteErr("DaemonSet", ns, err)
			for _, d := range items {
				add("DaemonSet", d.Namespace, d.Name, d.Labels, d.Annotations,
					levelToPackagesHealth(health.Workload(d, time.Now()).Level))
			}
		})
	}
	if ssLister := cache.StatefulSets(); ssLister != nil {
		forEachNamespace(func(ns string) {
			if ns == "" {
				items, err := ssLister.List(labels.Everything())
				noteErr("StatefulSet", ns, err)
				for _, ss := range items {
					add("StatefulSet", ss.Namespace, ss.Name, ss.Labels, ss.Annotations,
						levelToPackagesHealth(health.Workload(ss, time.Now()).Level))
				}
				return
			}
			items, err := ssLister.StatefulSets(ns).List(labels.Everything())
			noteErr("StatefulSet", ns, err)
			for _, ss := range items {
				add("StatefulSet", ss.Namespace, ss.Name, ss.Labels, ss.Annotations,
					levelToPackagesHealth(health.Workload(ss, time.Now()).Level))
			}
		})
	}
	return out, errors.Join(listerErrs...)
}

// collectGitOpsDeclarations reads Argo Applications + Flux HelmReleases
// + Flux Kustomizations cluster-wide. Missing CRDs (controller not
// installed) are silently absent; real informer errors surface as
// per-source errors with controller-distinguishing messages.
func collectGitOpsDeclarations(ctx context.Context, cache *k8s.ResourceCache, errs *[]SourceError) []packages.Declaration {
	var out []packages.Declaration

	if items, err := cache.ListDynamicWithGroup(ctx, "Application", "", "argoproj.io"); err == nil {
		for _, item := range items {
			if d, ok := packages.ParseArgoApplication(item.Object); ok {
				d.Overlay = declarationOverlay("Application", d)
				out = append(out, d)
			} else {
				log.Printf("[packages] failed to parse Argo Application %s/%s — skipping", item.GetNamespace(), item.GetName())
			}
		}
	} else if !isMissingCRDErr(err) {
		*errs = append(*errs, SourceError{Source: packages.SourceArgoCD, Error: err.Error()})
	}

	if items, err := cache.ListDynamicWithGroup(ctx, "HelmRelease", "", "helm.toolkit.fluxcd.io"); err == nil {
		for _, item := range items {
			// Its release is installed in another cluster.
			if !gitops.FluxTargetsLocalCluster(item) {
				continue
			}
			if d, ok := packages.ParseFluxHelmRelease(item.Object); ok {
				d.Overlay = declarationOverlay("HelmRelease", d)
				out = append(out, d)
			} else {
				log.Printf("[packages] failed to parse Flux HelmRelease %s/%s — skipping", item.GetNamespace(), item.GetName())
			}
		}
	} else if !isMissingCRDErr(err) {
		*errs = append(*errs, SourceError{Source: packages.SourceFluxCD, Error: "HelmRelease: " + err.Error()})
	}

	if items, err := cache.ListDynamicWithGroup(ctx, "Kustomization", "", "kustomize.toolkit.fluxcd.io"); err == nil {
		for _, item := range items {
			if d, ok := packages.ParseFluxKustomization(item.Object); ok {
				d.Overlay = declarationOverlay("Kustomization", d)
				out = append(out, d)
			} else {
				log.Printf("[packages] failed to parse Flux Kustomization %s/%s — skipping", item.GetNamespace(), item.GetName())
			}
		}
	} else if !isMissingCRDErr(err) {
		*errs = append(*errs, SourceError{Source: packages.SourceFluxCD, Error: "Kustomization: " + err.Error()})
	}

	return out
}

// isMissingCRDErr matches the "unknown resource kind" error
// k8score returns when the requested CRD isn't installed. Pinned by
// `TestIsMissingCRDErr_PinsK8scoreErrorString` — change here breaks
// graceful degradation for clusters without ArgoCD/FluxCD.
func isMissingCRDErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "unknown resource kind")
}

func userCredsForPackages(r *http.Request) (string, []string) {
	if user := auth.UserFromContext(r.Context()); user != nil {
		return user.Username, user.Groups
	}
	return "", nil
}

func filterBySource(rows []packages.PackageRow, src packages.SourceCode) []packages.PackageRow {
	out := make([]packages.PackageRow, 0, len(rows))
	for _, r := range rows {
		for _, s := range r.Sources {
			if s == src {
				out = append(out, r)
				break
			}
		}
	}
	return out
}

func filterByChartSubstring(rows []packages.PackageRow, sub string) []packages.PackageRow {
	out := make([]packages.PackageRow, 0, len(rows))
	for _, r := range rows {
		if strings.Contains(strings.ToLower(r.Chart), sub) {
			out = append(out, r)
		}
	}
	return out
}

func sourcesUsed(rows []packages.PackageRow) []packages.SourceCode {
	seen := map[packages.SourceCode]bool{}
	for _, r := range rows {
		for _, s := range r.Sources {
			seen[s] = true
		}
	}
	out := make([]packages.SourceCode, 0, len(seen))
	for _, s := range packages.AllSourceCodes {
		if seen[s] {
			out = append(out, s)
		}
	}
	return out
}

var errResourceCacheUnavailable = packagesError("resource cache unavailable")

type packagesError string

func (e packagesError) Error() string { return string(e) }
