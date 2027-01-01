package gitops

import (
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/imagesource"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

const (
	DeploymentScopeManager = "manager"

	DeploymentToolArgoCD = "argocd"
	DeploymentToolFlux   = ToolFluxCD

	DeploymentUnknownNoManager = "no_manager"
	// DeploymentUnknownNoManagerFound: nothing names a GitOps manager (no
	// manager's list, label or annotation), but some managers' records
	// couldn't be checked (unreadable, remote, or without an inventory), so
	// Radar can't rule one out. GitOps tools stamp what they apply, so this
	// usually means none.
	DeploymentUnknownNoManagerFound     = "no_manager_found"
	DeploymentUnknownManagerUnknown     = "manager_unknown"
	DeploymentUnknownManagerAmbiguous   = "manager_ambiguous"
	DeploymentUnknownManagerUnreadable  = "manager_unreadable"
	DeploymentUnknownManagerUnsupported = "manager_unsupported"
	DeploymentUnknownManagerUnavailable = "manager_unavailable"

	maxDeploymentFieldBytes = 512
)

// Deployment describes the deployed source state reported by the workload's
// GitOps manager. Scope is always "manager": it reports what the manager last
// deployed, not proof that this specific workload matches it.
type Deployment struct {
	Scope      string             `json:"scope"`
	Manager    resourceid.Ref     `json:"manager"`
	Tool       string             `json:"tool"`
	SyncStatus string             `json:"syncStatus,omitempty"`
	Sources    []DeploymentSource `json:"sources"`
	SyncedAt   string             `json:"syncedAt,omitempty"`
	// SourceCurrent is explicitly set to false when a Flux manager's source
	// has changed (or couldn't be confirmed) since the recorded deployment;
	// repoURL and path are the current ones when readable.
	SourceCurrent *bool `json:"sourceCurrent,omitempty"`
}

// DeploymentSource is one source entry from a GitOps manager's synced state.
type DeploymentSource struct {
	RepoURL          string `json:"repoURL,omitempty"`
	Path             string `json:"path,omitempty"`
	Chart            string `json:"chart,omitempty"`
	Ref              string `json:"ref,omitempty"`
	AppliedRef       string `json:"appliedRef,omitempty"`
	Revision         string `json:"revision,omitempty"`
	ComparedRevision string `json:"comparedRevision,omitempty"`
	TargetRevision   string `json:"targetRevision,omitempty"`
}

// DeploymentUnknown explains why no Deployment block was emitted.
type DeploymentUnknown struct {
	Reason string `json:"reason"`
	Tool   string `json:"tool,omitempty"`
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
// Argo tracking-id annotation whose check is "unreadable" or "unchecked" is
// accepted. State "unknown" (no evidence readable) reports manager_unknown;
// A Sveltos lead returns manager_unsupported even when missing locally.
// Other claims marked "withheld" report manager_unreadable; claims whose named
// manager is "missing" report no_manager; "shared", "disagree", "omitted",
// "remote", and "unresolved" report manager_ambiguous.
func SelectDeployedManager(state string, lead *resourceid.Ref, claims []ManagerClaimSummary) (resourceid.Ref, *DeploymentUnknown) {
	switch state {
	case "none":
		return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownNoManager}
	case "unknown":
		return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerUnknown}
	case "shared", "disagree", "":
		return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerAmbiguous}
	case "agree", "listed":
		if lead == nil || lead.Name == "" {
			return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerAmbiguous}
		}
		if lead.Group == "" && lead.Kind == "HelmRelease" {
			return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerUnsupported, Tool: "helm"}
		}
		if lead.Namespace == "" {
			return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerAmbiguous}
		}
		return *lead, nil
	case "claimed":
		if lead != nil && lead.Group == sveltos.ConfigGroup {
			return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerUnsupported, Tool: "sveltos"}
		}
		if lead == nil || lead.Name == "" {
			return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerAmbiguous}
		}
		if lead.Group == "" && lead.Kind == "HelmRelease" {
			return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerUnsupported, Tool: "helm"}
		}
		acceptedClaim := false
		sawMissing := false
		sawOther := false
		for _, c := range claims {
			if c.Copied {
				continue
			}
			// Flux helm-controller writes native Helm release annotations too;
			// ignore them when the lead is a GitOps manager.
			if lead.Group != "" && c.Source == ClaimHelmRelease {
				continue
			}
			if c.Check == "withheld" {
				return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerUnreadable}
			}
			switch c.Source {
			case ClaimArgoTrackingID, ClaimFluxHelmRelease, ClaimFluxKustomization, ClaimFluxResourceSet:
				switch c.Check {
				case "unreadable", "unchecked":
					acceptedClaim = true
				case "missing":
					sawMissing = true
				default:
					sawOther = true
				}
			default:
				if c.Check == "missing" {
					sawMissing = true
				} else {
					sawOther = true
				}
			}
		}
		if acceptedClaim && lead.Namespace != "" {
			return *lead, nil
		}
		if sawMissing && !sawOther {
			return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownNoManager}
		}
		return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerAmbiguous}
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

type argoDeployedRecord struct {
	revisions []string
	sources   []any
	syncedAt  string
}

func resolveArgoApplicationSource(ref resourceid.Ref, app *unstructured.Unstructured) *Deployment {
	syncMap, _, _ := unstructured.NestedMap(app.Object, "status", "sync")
	syncStatus := sanitizeDeploymentField(StringValue(syncMap["status"]))
	comparedRevs := argoSyncRevisions(syncMap)

	histRec, hasHist := argoNewestHistoryRecord(app)
	opRec, hasOp := argoSucceededOpRecord(app)

	var deployed argoDeployedRecord
	hasDeployed := false
	switch {
	case hasHist:
		deployed = histRec
		hasDeployed = true
	case hasOp:
		deployed = opRec
		hasDeployed = true
	}

	// Minimal/older history entries may record revision(s) without source(s).
	// Fill sources only from a matching succeeded FULL sync operation, never
	// from current spec or from comparison state (status.sync.comparedTo).
	if hasDeployed && len(deployed.sources) == 0 {
		if hasOp && len(opRec.sources) > 0 && slices.Equal(opRec.revisions, deployed.revisions) {
			deployed.sources = opRec.sources
		}
	}

	sources := []DeploymentSource{}
	if hasDeployed {
		sources = pairArgoDeploymentSources(deployed.sources, deployed.revisions, comparedRevs)
	}

	return &Deployment{
		Scope:      DeploymentScopeManager,
		Manager:    ref,
		Tool:       DeploymentToolArgoCD,
		SyncStatus: syncStatus,
		Sources:    sources,
		SyncedAt:   deployed.syncedAt,
	}
}

func pairArgoDeploymentSources(rawSources []any, revisions, comparedRevs []string) []DeploymentSource {
	n := max(len(rawSources), len(revisions))
	sources := make([]DeploymentSource, 0, n)
	for i := range n {
		var srcMap map[string]any
		if i < len(rawSources) {
			srcMap, _ = rawSources[i].(map[string]any)
		}
		var rev string
		if i < len(revisions) {
			rev = revisions[i]
		}
		var comparedRev string
		if i < len(comparedRevs) && comparedRevs[i] != "" && comparedRevs[i] != rev {
			comparedRev = comparedRevs[i]
		}
		if entry, ok := argoDeploymentSource(srcMap, rev, comparedRev); ok {
			sources = append(sources, entry)
		}
	}
	return sources
}

func argoDeploymentSource(src map[string]any, revision, comparedRevision string) (DeploymentSource, bool) {
	entry := DeploymentSource{
		RepoURL:          redactDeploymentURL(StringValue(src["repoURL"])),
		Path:             sanitizeDeploymentField(StringValue(src["path"])),
		Chart:            sanitizeDeploymentField(StringValue(src["chart"])),
		Ref:              sanitizeDeploymentField(StringValue(src["ref"])),
		Revision:         sanitizeDeploymentField(revision),
		ComparedRevision: sanitizeDeploymentField(comparedRevision),
		TargetRevision:   sanitizeDeploymentField(StringValue(src["targetRevision"])),
	}
	if entry == (DeploymentSource{}) {
		return DeploymentSource{}, false
	}
	return entry, true
}

func argoNewestHistoryRecord(app *unstructured.Unstructured) (argoDeployedRecord, bool) {
	history, _, _ := unstructured.NestedSlice(app.Object, "status", "history")
	var best argoDeployedRecord
	var bestTime time.Time
	var bestID int64 = -1
	found := false

	for _, raw := range history {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		revs := argoSyncRevisions(entry)
		srcs := argoSyncSources(entry)
		if len(revs) == 0 && len(srcs) == 0 {
			continue
		}
		parsed, hasTime := parseRFC3339(StringValue(entry["deployedAt"]))
		id, hasID := argoHistoryEntryID(entry)
		if !hasID {
			id = -1
		}
		better := !found
		if !better {
			switch {
			case hasTime && bestTime.IsZero():
				better = true
			case hasTime && !bestTime.IsZero():
				better = parsed.After(bestTime) || (parsed.Equal(bestTime) && id > bestID)
			case !hasTime && bestTime.IsZero():
				better = id >= bestID
			}
		}
		if better {
			found = true
			bestTime = parsed
			bestID = id
			syncedAt := ""
			if hasTime {
				syncedAt = parsed.UTC().Format(time.RFC3339)
			}
			best = argoDeployedRecord{
				revisions: revs,
				sources:   srcs,
				syncedAt:  syncedAt,
			}
		}
	}
	return best, found
}

func argoSucceededOpRecord(app *unstructured.Unstructured) (argoDeployedRecord, bool) {
	op, ok, _ := unstructured.NestedMap(app.Object, "status", "operationState")
	if !ok {
		return argoDeployedRecord{}, false
	}
	dryRun, _, _ := unstructured.NestedBool(op, "operation", "sync", "dryRun")
	if StringValue(op["phase"]) != "Succeeded" || dryRun {
		return argoDeployedRecord{}, false
	}
	// Selective syncs (operation.sync.resources non-empty) do not deploy the
	// full Application and Argo itself does not record them in status.history.
	if selectedResources, _, _ := unstructured.NestedSlice(op, "operation", "sync", "resources"); len(selectedResources) > 0 {
		return argoDeployedRecord{}, false
	}
	syncResult, _, _ := unstructured.NestedMap(op, "syncResult")
	revs := argoSyncRevisions(syncResult)
	srcs := argoSyncSources(syncResult)
	if len(revs) == 0 && len(srcs) == 0 {
		return argoDeployedRecord{}, false
	}
	syncedAt, _ := formatRFC3339(StringValue(op["finishedAt"]))
	return argoDeployedRecord{
		revisions: revs,
		sources:   srcs,
		syncedAt:  syncedAt,
	}, true
}

func fluxDeploymentSyncStatus(obj *unstructured.Unstructured) string {
	st := FluxStatus(obj)
	if st.Sync == "" || st.Sync == "Unknown" {
		return ""
	}
	return st.Sync
}

func fluxBoolPtr(v bool) *bool { return &v }

func fluxNestedGeneration(obj *unstructured.Unstructured, fields ...string) (int64, bool) {
	if obj == nil {
		return 0, false
	}
	raw, ok, _ := unstructured.NestedFieldNoCopy(obj.Object, fields...)
	if !ok || raw == nil {
		return 0, false
	}
	switch g := raw.(type) {
	case int64:
		return g, true
	case int:
		return int64(g), true
	case float64:
		if float64(int64(g)) == g {
			return int64(g), true
		}
	}
	return 0, false
}

// fluxReadyAndObserved reports whether a Flux object's controller has provably
// reconciled its current spec (Ready=True, observedGeneration == generation,
// not Stalled).
func fluxReadyAndObserved(obj *unstructured.Unstructured) bool {
	gen, genOK := fluxNestedGeneration(obj, "metadata", "generation")
	obs, obsOK := fluxNestedGeneration(obj, "status", "observedGeneration")
	if !genOK || !obsOK || gen <= 0 || obs != gen {
		return false
	}
	ready := false
	for _, c := range fluxConditions(obj) {
		switch c.typ {
		case "Ready":
			if c.status == "True" && (!c.observedGenerationKnown || c.observedGeneration == gen) {
				ready = true
			}
		case "Stalled":
			if c.status == "True" {
				return false
			}
		}
	}
	return ready
}

func fluxArtifactRevision(obj *unstructured.Unstructured) string {
	if obj == nil {
		return ""
	}
	rev, _, _ := unstructured.NestedString(obj.Object, "status", "artifact", "revision")
	return strings.TrimSpace(rev)
}

func resolveFluxKustomizationSource(ref resourceid.Ref, ks *unstructured.Unstructured, lookupSource FluxSourceLookup) *Deployment {
	syncStatus := fluxDeploymentSyncStatus(ks)
	lastApplied, _, _ := unstructured.NestedString(ks.Object, "status", "lastAppliedRevision")
	lastApplied = strings.TrimSpace(lastApplied)
	if lastApplied == "" {
		return &Deployment{
			Scope:      DeploymentScopeManager,
			Manager:    ref,
			Tool:       DeploymentToolFlux,
			SyncStatus: syncStatus,
			Sources:    []DeploymentSource{},
		}
	}

	revRef, rev := parseFluxRevision(lastApplied)
	lastAttempted, _, _ := unstructured.NestedString(ks.Object, "status", "lastAttemptedRevision")
	lastAttempted = strings.TrimSpace(lastAttempted)
	ksCurrent := fluxReadyAndObserved(ks) && lastAttempted == lastApplied

	var comparedRev string
	if lastAttempted != "" && lastAttempted != lastApplied {
		_, attemptedRev := parseFluxRevision(lastAttempted)
		if attemptedRev != "" && attemptedRev != rev {
			comparedRev = attemptedRev
		}
	}

	path, _, _ := unstructured.NestedString(ks.Object, "spec", "path")
	var repoURL, targetRev string
	var sourceCurrent *bool
	proven := false
	if lookupSource != nil {
		for _, srcRef := range FluxSourceReferences(ks) {
			if srcRef.Role != "source" {
				continue
			}
			if srcObj, ok := lookupSource(srcRef.Ref); ok && srcObj != nil {
				repoURL = fluxSourceObjectURL(srcObj)
				targetRev = fluxSourceTargetRevision(srcObj)
				if ksCurrent && fluxReadyAndObserved(srcObj) && fluxArtifactRevision(srcObj) == lastApplied {
					proven = true
				}
			}
			break
		}
	}
	if !proven {
		sourceCurrent = fluxBoolPtr(false)
	}

	entry := DeploymentSource{
		RepoURL:          repoURL,
		Path:             sanitizeDeploymentField(path),
		AppliedRef:       sanitizeDeploymentField(revRef),
		Revision:         sanitizeDeploymentField(rev),
		ComparedRevision: sanitizeDeploymentField(comparedRev),
		TargetRevision:   sanitizeDeploymentField(targetRev),
	}
	sources := []DeploymentSource{}
	if entry != (DeploymentSource{}) {
		sources = append(sources, entry)
	}

	return &Deployment{
		Scope:         DeploymentScopeManager,
		Manager:       ref,
		Tool:          DeploymentToolFlux,
		SyncStatus:    syncStatus,
		Sources:       sources,
		SyncedAt:      fluxKustomizationSyncedAt(ks, lastApplied),
		SourceCurrent: sourceCurrent,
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

func fluxHelmReleaseCurrent(hr *unstructured.Unstructured, deployed *FluxDeployedSnapshot) bool {
	if !fluxReadyAndObserved(hr) || deployed == nil {
		return false
	}
	// A newer history entry (for example a failed upgrade) means the deployed
	// snapshot is no longer the latest attempt.
	for _, snap := range FluxReleaseSnapshots(hr) {
		if snap.Version > deployed.Version {
			return false
		}
	}
	lastAttempted, _, _ := unstructured.NestedString(hr.Object, "status", "lastAttemptedRevision")
	lastAttempted = strings.TrimSpace(lastAttempted)
	lastApplied, _, _ := unstructured.NestedString(hr.Object, "status", "lastAppliedRevision")
	lastApplied = strings.TrimSpace(lastApplied)
	if lastAttempted != "" {
		if lastApplied != "" && lastAttempted != lastApplied {
			return false
		}
		if deployed.ChartVersion != "" && lastAttempted != deployed.ChartVersion &&
			(deployed.OCIDigest == "" || lastAttempted != deployed.OCIDigest) {
			return false
		}
	}
	sourceKind, _, _ := unstructured.NestedString(hr.Object, "spec", "chart", "spec", "sourceRef", "kind")
	specChart, _, _ := unstructured.NestedString(hr.Object, "spec", "chart", "spec", "chart")
	if specChart = strings.TrimSpace(specChart); sourceKind == "HelmRepository" && specChart != "" && !strings.Contains(specChart, "/") &&
		deployed.ChartName != "" && specChart != deployed.ChartName {
		return false
	}
	return true
}

func resolveFluxHelmReleaseSource(ref resourceid.Ref, hr *unstructured.Unstructured, lookupSource FluxSourceLookup) *Deployment {
	syncStatus := fluxDeploymentSyncStatus(hr)
	deployed := FluxDeployedRelease(hr)
	if deployed == nil {
		return &Deployment{
			Scope:      DeploymentScopeManager,
			Manager:    ref,
			Tool:       DeploymentToolFlux,
			SyncStatus: syncStatus,
			Sources:    []DeploymentSource{},
		}
	}

	chartName := deployed.ChartName
	rev := deployed.ChartVersion
	if rev == "" {
		rev = deployed.OCIDigest
	}
	syncedAt, _ := formatRFC3339(deployed.LastDeployed)

	lastAttempted, _, _ := unstructured.NestedString(hr.Object, "status", "lastAttemptedRevision")
	lastAttempted = strings.TrimSpace(lastAttempted)
	lastApplied, _, _ := unstructured.NestedString(hr.Object, "status", "lastAppliedRevision")
	lastApplied = strings.TrimSpace(lastApplied)
	var comparedRev string
	if lastAttempted != "" && lastAttempted != rev &&
		(deployed.OCIDigest == "" || lastAttempted != deployed.OCIDigest) &&
		(lastApplied == "" || lastAttempted != lastApplied) {
		comparedRev = lastAttempted
	}

	hrCurrent := fluxHelmReleaseCurrent(hr, deployed)
	repoURL, urlProven := resolveFluxHelmReleaseURL(hr, deployed, lookupSource)
	var targetRev string
	if repoURL != "" {
		targetRev, _, _ = unstructured.NestedString(hr.Object, "spec", "chart", "spec", "version")
	}
	var sourceCurrent *bool
	if !hrCurrent || !urlProven {
		sourceCurrent = fluxBoolPtr(false)
	}

	entry := DeploymentSource{
		RepoURL:          repoURL,
		Chart:            sanitizeDeploymentField(chartName),
		Revision:         sanitizeDeploymentField(rev),
		ComparedRevision: sanitizeDeploymentField(comparedRev),
		TargetRevision:   sanitizeDeploymentField(targetRev),
	}
	sources := []DeploymentSource{}
	if entry != (DeploymentSource{}) {
		sources = append(sources, entry)
	}

	return &Deployment{
		Scope:         DeploymentScopeManager,
		Manager:       ref,
		Tool:          DeploymentToolFlux,
		SyncStatus:    syncStatus,
		Sources:       sources,
		SyncedAt:      syncedAt,
		SourceCurrent: sourceCurrent,
	}
}

func fluxOCIRepositoryMatchesRelease(ociObj *unstructured.Unstructured, deployed *FluxDeployedSnapshot) bool {
	artRev := fluxArtifactRevision(ociObj)
	if artRev == "" {
		return false
	}
	if deployed.OCIDigest != "" {
		if artRev == deployed.OCIDigest || strings.HasSuffix(artRev, "@"+deployed.OCIDigest) {
			return true
		}
		return false
	}
	if deployed.ChartVersion != "" {
		beforeAt, _, _ := strings.Cut(artRev, "@")
		return beforeAt == deployed.ChartVersion
	}
	return true
}

// resolveFluxHelmReleaseURL resolves the backing source URL for a HelmRelease
// and reports whether the source chain provably matches the deployed release.
// When the backing source object is readable, its URL is returned even when
// proven is false (the caller qualifies it with sourceCurrent=false). When the
// source cannot be read (missing, denied, or cross-namespace without access),
// both url and proven are empty/false.
func resolveFluxHelmReleaseURL(hr *unstructured.Unstructured, deployed *FluxDeployedSnapshot, lookupSource FluxSourceLookup) (string, bool) {
	if lookupSource == nil {
		return "", false
	}
	refs := FluxSourceReferences(hr)
	if len(refs) == 0 {
		return "", false
	}
	// Check status.helmChart (or spec.chartRef HelmChart) first when present so
	// artifact/source-revision drift between HelmChart and its backing repo is
	// caught even when spec.chart.spec.sourceRef is listed ahead of it.
	sawUnreadableHelmChart := false
	for _, srcRef := range refs {
		if srcRef.Kind == "HelmChart" && srcRef.Group == "source.toolkit.fluxcd.io" {
			helmChartObj, ok := lookupSource(srcRef.Ref)
			if !ok || helmChartObj == nil {
				sawUnreadableHelmChart = true
				break
			}
			chartCurrent := fluxReadyAndObserved(helmChartObj)
			if artRev := fluxArtifactRevision(helmChartObj); artRev != "" && deployed.ChartVersion != "" && artRev != deployed.ChartVersion {
				chartCurrent = false
			}
			obsSrcRev, _, _ := unstructured.NestedString(helmChartObj.Object, "status", "observedSourceArtifactRevision")
			obsSrcRev = strings.TrimSpace(obsSrcRev)
			for _, upstream := range FluxSourceReferences(helmChartObj) {
				upObj, ok := lookupSource(upstream.Ref)
				if !ok || upObj == nil {
					return "", false
				}
				upCurrent := fluxReadyAndObserved(upObj)
				if obsSrcRev != "" {
					upRev := fluxArtifactRevision(upObj)
					if upRev == "" || upRev != obsSrcRev {
						upCurrent = false
					}
				}
				u := fluxSourceObjectURL(upObj)
				return u, u != "" && chartCurrent && upCurrent
			}
			return "", false
		}
	}

	for _, srcRef := range refs {
		if srcRef.Kind == "HelmChart" && srcRef.Group == "source.toolkit.fluxcd.io" {
			continue
		}
		srcObj, ok := lookupSource(srcRef.Ref)
		if !ok || srcObj == nil {
			return "", false
		}
		current := !sawUnreadableHelmChart && fluxReadyAndObserved(srcObj)
		if srcObj.GetKind() == "OCIRepository" && !fluxOCIRepositoryMatchesRelease(srcObj, deployed) {
			current = false
		}
		u := fluxSourceObjectURL(srcObj)
		return u, u != "" && current
	}
	return "", false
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
		endpoint = strings.TrimSpace(endpoint)
		scheme, hostport, hasScheme := strings.Cut(endpoint, "://")
		if !hasScheme {
			scheme, hostport = "https", endpoint
		}
		// An "@" past the host is a credential with an unescaped delimiter,
		// which can't be told apart from the host.
		if i := strings.IndexAny(hostport, "/?#"); i >= 0 && strings.Contains(hostport[i:], "@") {
			return ""
		}
		if i := strings.IndexAny(hostport, "?#"); i >= 0 {
			hostport = hostport[:i]
		}
		if hostport == "" || bucket == "" {
			return ""
		}
		redacted := redactDeploymentURL(scheme + "://" + strings.TrimRight(hostport, "/") + "/" + bucket)
		if !hasScheme {
			return strings.TrimPrefix(redacted, scheme+"://")
		}
		return redacted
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
	idx := strings.LastIndexByte(raw, '@')
	if idx < 0 {
		return "", raw
	}
	ref = raw[:idx]
	after := raw[idx+1:]
	if sha, ok := strings.CutPrefix(after, "sha1:"); ok {
		return ref, sha
	}
	return ref, after
}

func redactDeploymentURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !utf8.ValidString(raw) || strings.ContainsAny(raw, " \t\r\n\\") {
		return ""
	}
	for _, r := range raw {
		if unicode.IsControl(r) || !unicode.IsPrint(r) {
			return ""
		}
	}

	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Opaque != "" {
			return ""
		}
		scheme := strings.ToLower(u.Scheme)
		switch scheme {
		case "http", "https", "ssh", "git", "oci", "s3", "gs":
		default:
			return ""
		}
		// Ensure the input is strictly hierarchical "<scheme>://..." with no
		// opaque prefix before "://".
		if len(raw) < len(scheme)+3 || !strings.EqualFold(raw[:len(scheme)+3], scheme+"://") {
			return ""
		}
		hostPort, ok := validatedHostPort(u)
		if !ok {
			return ""
		}
		if !isSafeDeploymentPath(u.Path) {
			return ""
		}
		return sanitizeDeploymentField(scheme + "://" + hostPort + u.EscapedPath())
	}

	// Schemeless inputs must never be parsed as opaque URIs with embedded secrets.
	s := raw
	if idx := strings.IndexAny(s, "?#"); idx >= 0 {
		s = s[:idx]
	}
	if s == "" {
		return ""
	}
	if norm, ok := imagesource.NormalizeRepositoryURL(s); ok {
		return sanitizeDeploymentField(norm)
	}
	if strings.Contains(s, "@") {
		// Handle non-standard SCP with user[:pass]@host:path by stripping userinfo
		// and routing through NormalizeRepositoryURL; reject opaque URIs and
		// fail closed otherwise.
		before, after, _ := strings.Cut(s, "@")
		if before == "" || strings.Contains(before, "/") || strings.Contains(after, "@") || strings.Count(before, ":") > 1 {
			return ""
		}
		if prefix, _, hasColon := strings.Cut(before, ":"); hasColon && isDisallowedOpaquePrefix(prefix) {
			return ""
		}
		host, path, hasColon := strings.Cut(after, ":")
		if !hasColon || host == "" || path == "" {
			return ""
		}
		norm, ok := imagesource.NormalizeRepositoryURL("ssh://" + host + "/" + strings.TrimLeft(path, "/"))
		if !ok {
			return ""
		}
		return sanitizeDeploymentField(norm)
	}

	// Schemeless host[:port]/path endpoint (for example a Flux Bucket endpoint
	// like "10.0.0.1:9000/my-bucket" or "s3.amazonaws.com/my-bucket") or a
	// host-only FQDN OCI registry (for example Argo CD Helm OCI repoURLs like
	// "registry-1.docker.io" or "123456789012.dkr.ecr.us-east-1.amazonaws.com").
	u, err := url.Parse("https://" + s)
	if err != nil || u.Opaque != "" || u.User != nil {
		return ""
	}
	// Reject opaque URIs like "http:8080/secret" or "ftp:1234/path".
	if u.Port() != "" && isDisallowedOpaquePrefix(u.Hostname()) {
		return ""
	}
	hostPort, ok := validatedHostPort(u)
	if !ok {
		return ""
	}
	if u.Path == "" || u.Path == "/" {
		if !isValidFQDN(u.Hostname()) {
			return ""
		}
		return sanitizeDeploymentField(hostPort)
	}
	if !isSafeDeploymentPath(u.Path) {
		return ""
	}
	return sanitizeDeploymentField(hostPort + u.EscapedPath())
}

func validatedHostPort(u *url.URL) (string, bool) {
	host := strings.ToLower(u.Hostname())
	if !isValidDeploymentHost(host) {
		return "", false
	}
	hostPart := host
	if strings.Contains(hostPart, ":") {
		hostPart = "[" + hostPart + "]"
	}
	if p := u.Port(); p != "" {
		num, err := strconv.ParseUint(p, 10, 16)
		if err != nil || num == 0 {
			return "", false
		}
		hostPart += ":" + strconv.FormatUint(num, 10)
	}
	return hostPart, true
}

func isValidDeploymentHost(host string) bool {
	if host == "" {
		return false
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Zone() == ""
	}
	if len(host) > 253 || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return false
			}
		}
	}
	return true
}

func isValidFQDN(host string) bool {
	host = strings.ToLower(host)
	if !strings.Contains(host, ".") || !isValidDeploymentHost(host) {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}
	lastDot := strings.LastIndexByte(host, '.')
	tld := host[lastDot+1:]
	for i := 0; i < len(tld); i++ {
		if tld[i] >= 'a' && tld[i] <= 'z' {
			return true
		}
	}
	return false
}

func isSafeDeploymentPath(p string) bool {
	if strings.Contains(p, "\\") {
		return false
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func isDisallowedOpaquePrefix(s string) bool {
	switch strings.ToLower(s) {
	case "http", "https", "ftp", "ftps", "file", "data", "javascript", "mailto", "ssh", "git", "oci", "s3", "gs", "urn", "ldap", "gopher":
		return true
	default:
		return false
	}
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
