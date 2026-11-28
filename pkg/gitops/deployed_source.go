package gitops

import (
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/imagesource"
	"github.com/skyhook-io/radar/pkg/prom"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

const (
	DeploymentScopeManager = "manager"

	DeploymentToolArgoCD = "argocd"
	DeploymentToolFlux   = "flux"
	DeploymentToolHelm   = "helm"

	DeploymentUnknownNoManager          = "no_manager"
	DeploymentUnknownManagerAmbiguous   = "manager_ambiguous"
	DeploymentUnknownManagerUnreadable  = "manager_unreadable"
	DeploymentUnknownManagerUnsupported = "manager_unsupported"

	maxDeploymentFieldBytes = 512
)

// Deployment describes the synced source state reported by the workload's
// GitOps manager. Scope is always "manager": it reports what the manager
// synced, not proof that this specific workload matches it.
type Deployment struct {
	Scope    string             `json:"scope"`
	Manager  resourceid.Ref     `json:"manager"`
	Tool     string             `json:"tool"`
	Sources  []DeploymentSource `json:"sources"`
	SyncedAt string             `json:"syncedAt,omitempty"`
}

// DeploymentSource is one source entry from a GitOps manager's synced state.
type DeploymentSource struct {
	RepoURL        string `json:"repoURL,omitempty"`
	Path           string `json:"path,omitempty"`
	Chart          string `json:"chart,omitempty"`
	Ref            string `json:"ref,omitempty"`
	Revision       string `json:"revision,omitempty"`
	TargetRevision string `json:"targetRevision,omitempty"`
}

// DeploymentUnknown explains why no Deployment block was emitted.
type DeploymentUnknown struct {
	Reason string `json:"reason"`
}

// ManagerClaimSummary is the subset of an ownership checked claim needed to
// decide whether a claimed manager lead is eligible for deployment lookup.
type ManagerClaimSummary struct {
	Source ClaimSource
	Check  string
	Copied bool
}

// FluxSourceLookup returns a cached Flux source object (GitRepository,
// OCIRepository, Bucket, HelmRepository, HelmChart) only if the caller may
// read it and it is present in the informer cache.
type FluxSourceLookup func(ref resourceid.Ref) (*unstructured.Unstructured, bool)

// SelectDeployedManager reduces an ownership.ManagerAnswer (passed as plain
// values to keep pkg/gitops free of an import cycle with pkg/ownership) to a
// single manager Ref or a coded DeploymentUnknown reason.
//
// Only a single lead in state "agree", "listed", or "claimed" via a non-copied
// Argo tracking-id annotation is accepted. Claims marked "withheld" report
// manager_unreadable so callers denied access to the manager's namespace see
// that directly.
func SelectDeployedManager(state string, lead *resourceid.Ref, claims []ManagerClaimSummary) (resourceid.Ref, *DeploymentUnknown) {
	switch state {
	case "none":
		return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownNoManager}
	case "shared", "disagree", "unknown", "":
		return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerAmbiguous}
	case "agree", "listed":
		if lead == nil || lead.Name == "" {
			return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerAmbiguous}
		}
		if lead.Group == "" && lead.Kind == "HelmRelease" {
			return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerUnsupported}
		}
		if lead.Namespace == "" {
			return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerAmbiguous}
		}
		return *lead, nil
	case "claimed":
		if lead == nil || lead.Name == "" {
			return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerAmbiguous}
		}
		if lead.Group == "" && lead.Kind == "HelmRelease" {
			return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerUnsupported}
		}
		hasTrackingID := false
		for _, c := range claims {
			if c.Copied {
				continue
			}
			if c.Check == "withheld" {
				return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerUnreadable}
			}
			if c.Source == ClaimArgoTrackingID {
				hasTrackingID = true
			}
		}
		if !hasTrackingID || lead.Namespace == "" {
			return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerAmbiguous}
		}
		return *lead, nil
	default:
		return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerAmbiguous}
	}
}

// ResolveDeployedSource extracts a manager-level Deployment block from a
// cached GitOps manager object (Argo Application, Flux Kustomization, or Flux
// HelmRelease). No live API calls are made; Flux source resolution goes
// through lookupSource.
func ResolveDeployedSource(manager *unstructured.Unstructured, lookupSource FluxSourceLookup) (*Deployment, *DeploymentUnknown) {
	if manager == nil {
		return nil, &DeploymentUnknown{Reason: DeploymentUnknownManagerUnreadable}
	}
	group := resourceid.GroupFromAPIVersion(manager.GetAPIVersion())
	kind := manager.GetKind()
	ref := resourceid.NewRef(group, kind, manager.GetNamespace(), manager.GetName())

	switch {
	case group == argoApplicationKind.Group && kind == argoApplicationKind.Kind:
		return resolveArgoApplicationSource(ref, manager), nil
	case group == fluxKustomizationKind.Group && kind == fluxKustomizationKind.Kind:
		return resolveFluxKustomizationSource(ref, manager, lookupSource), nil
	case group == fluxHelmReleaseKind.Group && kind == fluxHelmReleaseKind.Kind:
		return resolveFluxHelmReleaseSource(ref, manager, lookupSource), nil
	default:
		return nil, &DeploymentUnknown{Reason: DeploymentUnknownManagerUnsupported}
	}
}

func resolveArgoApplicationSource(ref resourceid.Ref, app *unstructured.Unstructured) *Deployment {
	syncMap, _, _ := unstructured.NestedMap(app.Object, "status", "sync")
	comparedTo, _, _ := unstructured.NestedMap(syncMap, "comparedTo")

	comparedSources, _, _ := unstructured.NestedSlice(comparedTo, "sources")
	syncRevisions, _, _ := unstructured.NestedStringSlice(syncMap, "revisions")

	sources := []DeploymentSource{}
	if len(comparedSources) > 0 || len(syncRevisions) > 0 {
		n := max(len(comparedSources), len(syncRevisions))
		for i := range n {
			var srcMap map[string]any
			if i < len(comparedSources) {
				srcMap, _ = comparedSources[i].(map[string]any)
			}
			var rev string
			if i < len(syncRevisions) {
				rev = syncRevisions[i]
			}
			if entry, ok := argoDeploymentSource(srcMap, rev); ok {
				sources = append(sources, entry)
			}
		}
	} else {
		comparedSource, _, _ := unstructured.NestedMap(comparedTo, "source")
		syncRevision, _, _ := unstructured.NestedString(syncMap, "revision")
		if entry, ok := argoDeploymentSource(comparedSource, syncRevision); ok {
			sources = append(sources, entry)
		}
	}

	return &Deployment{
		Scope:    DeploymentScopeManager,
		Manager:  ref,
		Tool:     DeploymentToolArgoCD,
		Sources:  sources,
		SyncedAt: argoSyncedAt(app, syncMap),
	}
}

func argoDeploymentSource(src map[string]any, revision string) (DeploymentSource, bool) {
	entry := DeploymentSource{
		RepoURL:        redactDeploymentURL(StringValue(src["repoURL"])),
		Path:           sanitizeDeploymentField(StringValue(src["path"])),
		Chart:          sanitizeDeploymentField(StringValue(src["chart"])),
		Revision:       sanitizeDeploymentField(revision),
		TargetRevision: sanitizeDeploymentField(StringValue(src["targetRevision"])),
	}
	if entry == (DeploymentSource{}) {
		return DeploymentSource{}, false
	}
	return entry, true
}

func argoSyncedAt(app *unstructured.Unstructured, syncMap map[string]any) string {
	syncRevs := argoSyncRevisions(syncMap)
	if len(syncRevs) == 0 {
		return ""
	}

	if op, ok, _ := unstructured.NestedMap(app.Object, "status", "operationState"); ok {
		dryRun, _, _ := unstructured.NestedBool(op, "operation", "sync", "dryRun")
		if StringValue(op["phase"]) == "Succeeded" && !dryRun {
			syncResult, _, _ := unstructured.NestedMap(op, "syncResult")
			if slices.Equal(argoSyncRevisions(syncResult), syncRevs) {
				if ts, ok := formatRFC3339(StringValue(op["finishedAt"])); ok {
					return ts
				}
			}
		}
	}

	history, _, _ := unstructured.NestedSlice(app.Object, "status", "history")
	var bestTime time.Time
	var bestID int64 = -1
	for _, raw := range history {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if !slices.Equal(argoSyncRevisions(entry), syncRevs) {
			continue
		}
		parsed, ok := parseRFC3339(StringValue(entry["deployedAt"]))
		if !ok {
			continue
		}
		id, hasID := argoHistoryEntryID(entry)
		if !hasID {
			id = -1
		}
		if bestTime.IsZero() || parsed.After(bestTime) || (parsed.Equal(bestTime) && id > bestID) {
			bestTime = parsed
			bestID = id
		}
	}
	if !bestTime.IsZero() {
		return bestTime.UTC().Format(time.RFC3339)
	}
	return ""
}

func resolveFluxKustomizationSource(ref resourceid.Ref, ks *unstructured.Unstructured, lookupSource FluxSourceLookup) *Deployment {
	lastApplied, _, _ := unstructured.NestedString(ks.Object, "status", "lastAppliedRevision")
	path, _, _ := unstructured.NestedString(ks.Object, "spec", "path")

	revRef, rev := parseFluxRevision(lastApplied)
	var repoURL, targetRev string
	if lookupSource != nil {
		for _, srcRef := range FluxSourceReferences(ks) {
			if srcRef.Role != "source" {
				continue
			}
			if srcObj, ok := lookupSource(srcRef.Ref); ok && srcObj != nil {
				repoURL = fluxSourceObjectURL(srcObj)
				targetRev = fluxSourceTargetRevision(srcObj)
			}
			break
		}
	}

	entry := DeploymentSource{
		RepoURL:        repoURL,
		Path:           sanitizeDeploymentField(path),
		Ref:            sanitizeDeploymentField(revRef),
		Revision:       sanitizeDeploymentField(rev),
		TargetRevision: sanitizeDeploymentField(targetRev),
	}
	sources := []DeploymentSource{}
	if entry != (DeploymentSource{}) {
		sources = append(sources, entry)
	}

	return &Deployment{
		Scope:    DeploymentScopeManager,
		Manager:  ref,
		Tool:     DeploymentToolFlux,
		Sources:  sources,
		SyncedAt: fluxKustomizationSyncedAt(ks, lastApplied),
	}
}

func fluxKustomizationSyncedAt(ks *unstructured.Unstructured, lastApplied string) string {
	entries := FluxKustomizationHistory(ks)
	for _, e := range entries {
		if e.Status != "ReconciliationSucceeded" {
			continue
		}
		if lastApplied != "" && e.Revision != "" && e.Revision != lastApplied {
			continue
		}
		if ts, ok := formatRFC3339(e.LastReconciled); ok {
			return ts
		}
	}
	return ""
}

func resolveFluxHelmReleaseSource(ref resourceid.Ref, hr *unstructured.Unstructured, lookupSource FluxSourceLookup) *Deployment {
	deployed := FluxDeployedRelease(hr)

	var chartName, rev, syncedAt string
	if deployed != nil {
		chartName = deployed.ChartName
		rev = deployed.ChartVersion
		if rev == "" {
			rev = deployed.OCIDigest
		}
		if ts, ok := formatRFC3339(deployed.LastDeployed); ok {
			syncedAt = ts
		}
	}

	targetRev, _, _ := unstructured.NestedString(hr.Object, "spec", "chart", "spec", "version")
	repoURL := resolveFluxHelmReleaseURL(hr, lookupSource)

	entry := DeploymentSource{
		RepoURL:        repoURL,
		Chart:          sanitizeDeploymentField(chartName),
		Revision:       sanitizeDeploymentField(rev),
		TargetRevision: sanitizeDeploymentField(targetRev),
	}
	sources := []DeploymentSource{}
	if entry != (DeploymentSource{}) {
		sources = append(sources, entry)
	}

	return &Deployment{
		Scope:    DeploymentScopeManager,
		Manager:  ref,
		Tool:     DeploymentToolFlux,
		Sources:  sources,
		SyncedAt: syncedAt,
	}
}

func resolveFluxHelmReleaseURL(hr *unstructured.Unstructured, lookupSource FluxSourceLookup) string {
	if lookupSource == nil {
		return ""
	}
	for _, srcRef := range FluxSourceReferences(hr) {
		srcObj, ok := lookupSource(srcRef.Ref)
		if !ok || srcObj == nil {
			continue
		}
		if u := fluxSourceObjectURL(srcObj); u != "" {
			return u
		}
		// Follow a HelmChart one hop to its backing HelmRepository/GitRepository/Bucket.
		if srcObj.GetKind() == "HelmChart" && resourceid.GroupFromAPIVersion(srcObj.GetAPIVersion()) == "source.toolkit.fluxcd.io" {
			for _, upstream := range FluxSourceReferences(srcObj) {
				if upObj, ok := lookupSource(upstream.Ref); ok && upObj != nil {
					if u := fluxSourceObjectURL(upObj); u != "" {
						return u
					}
				}
			}
		}
	}
	return ""
}

func fluxSourceObjectURL(obj *unstructured.Unstructured) string {
	if obj == nil {
		return ""
	}
	switch obj.GetKind() {
	case "GitRepository", "OCIRepository", "HelmRepository":
		raw, _, _ := unstructured.NestedString(obj.Object, "spec", "url")
		return redactDeploymentURL(raw)
	case "Bucket":
		endpoint, _, _ := unstructured.NestedString(obj.Object, "spec", "endpoint")
		bucket, _, _ := unstructured.NestedString(obj.Object, "spec", "bucketName")
		if endpoint == "" || bucket == "" {
			return ""
		}
		return redactDeploymentURL(strings.TrimRight(endpoint, "/") + "/" + bucket)
	default:
		return ""
	}
}

func fluxSourceTargetRevision(obj *unstructured.Unstructured) string {
	if obj == nil {
		return ""
	}
	var fields []string
	switch obj.GetKind() {
	case "GitRepository":
		fields = []string{"commit", "name", "semver", "tag", "branch"}
	case "OCIRepository":
		fields = []string{"digest", "semver", "tag"}
	default:
		return ""
	}
	for _, f := range fields {
		if v, _, _ := unstructured.NestedString(obj.Object, "spec", "ref", f); v != "" {
			return v
		}
	}
	return ""
}

// parseFluxRevision splits Flux's "<ref>@sha1:<sha>" (or "<ref>@sha256:<hex>")
// revision format. For Git SHA-1 revisions the "sha1:" prefix is stripped so
// the commit SHA matches image source revisions directly.
func parseFluxRevision(raw string) (ref, revision string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ""
	}
	before, after, hasAt := strings.Cut(raw, "@")
	if !hasAt {
		return "", raw
	}
	ref = before
	if sha, ok := strings.CutPrefix(after, "sha1:"); ok {
		return ref, sha
	}
	return ref, after
}

func redactDeploymentURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		if norm, ok := imagesource.NormalizeRepositoryURL(raw); ok {
			return sanitizeDeploymentField(norm)
		}
	}
	return sanitizeDeploymentField(prom.SafeAddress(raw))
}

func sanitizeDeploymentField(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !utf8.ValidString(raw) {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(raw), maxDeploymentFieldBytes))
	for _, r := range raw {
		if unicode.IsControl(r) || !unicode.IsPrint(r) {
			return ""
		}
		if b.Len()+utf8.RuneLen(r) > maxDeploymentFieldBytes {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

func parseRFC3339(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || parsed.IsZero() {
		return time.Time{}, false
	}
	return parsed, true
}

func formatRFC3339(raw string) (string, bool) {
	parsed, ok := parseRFC3339(raw)
	if !ok {
		return "", false
	}
	return parsed.UTC().Format(time.RFC3339), true
}
