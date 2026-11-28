package gitops

import (
	"net/url"
	"slices"
	"strconv"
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

	DeploymentUnknownNoManager          = "no_manager"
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
	Scope          string             `json:"scope"`
	Manager        resourceid.Ref     `json:"manager"`
	Tool           string             `json:"tool"`
	SyncStatus     string             `json:"syncStatus,omitempty"`
	Sources        []DeploymentSource `json:"sources"`
	SyncedAt       string             `json:"syncedAt,omitempty"`
	LatestRevision string             `json:"latestRevision,omitempty"`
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
// Argo tracking-id annotation whose check is "unreadable" or "unchecked" is
// accepted. Claims marked "withheld" report manager_unreadable; claims whose
// named manager is "missing" report no_manager; "omitted", "remote", and
// "unresolved" claims report manager_ambiguous.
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
		acceptedTrackingID := false
		sawMissing := false
		sawOther := false
		for _, c := range claims {
			if c.Copied {
				continue
			}
			if c.Check == "withheld" {
				return resourceid.Ref{}, &DeploymentUnknown{Reason: DeploymentUnknownManagerUnreadable}
			}
			if c.Source == ClaimArgoTrackingID {
				switch c.Check {
				case "unreadable", "unchecked":
					acceptedTrackingID = true
				case "missing":
					sawMissing = true
				default:
					sawOther = true
				}
				continue
			}
			if c.Check == "missing" {
				sawMissing = true
			} else {
				sawOther = true
			}
		}
		if acceptedTrackingID && lead.Namespace != "" {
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
	comparedTo, _, _ := unstructured.NestedMap(syncMap, "comparedTo")
	comparedRevs := argoSyncRevisions(syncMap)
	comparedSources := argoSyncSources(comparedTo)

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

	// Minimal/older history or syncResult entries may record revision(s) without
	// source(s). Fill sources from a matching succeeded op or a matching non-OutOfSync
	// comparedTo, never from current spec or from a mismatched comparison.
	if hasDeployed && len(deployed.sources) == 0 {
		if hasOp && len(opRec.sources) > 0 && slices.Equal(opRec.revisions, deployed.revisions) {
			deployed.sources = opRec.sources
		} else if len(comparedSources) > 0 && slices.Equal(comparedRevs, deployed.revisions) && syncStatus != "OutOfSync" {
			deployed.sources = comparedSources
		}
	}
	if !hasDeployed && syncStatus == "Synced" && (len(comparedRevs) > 0 || len(comparedSources) > 0) {
		deployed = argoDeployedRecord{
			revisions: comparedRevs,
			sources:   comparedSources,
		}
		hasDeployed = true
	}

	sources := []DeploymentSource{}
	if hasDeployed {
		sources = pairArgoDeploymentSources(deployed.sources, deployed.revisions)
	}

	latestRevision := ""
	if len(comparedRevs) > 0 && !slices.Equal(deployed.revisions, comparedRevs) {
		latestRevision = sanitizeDeploymentField(strings.Join(comparedRevs, ", "))
	}

	return &Deployment{
		Scope:          DeploymentScopeManager,
		Manager:        ref,
		Tool:           DeploymentToolArgoCD,
		SyncStatus:     syncStatus,
		Sources:        sources,
		SyncedAt:       deployed.syncedAt,
		LatestRevision: latestRevision,
	}
}

func pairArgoDeploymentSources(rawSources []any, revisions []string) []DeploymentSource {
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
		if entry, ok := argoDeploymentSource(srcMap, rev); ok {
			sources = append(sources, entry)
		}
	}
	return sources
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

func resolveFluxKustomizationSource(ref resourceid.Ref, ks *unstructured.Unstructured, lookupSource FluxSourceLookup) *Deployment {
	syncStatus := fluxDeploymentSyncStatus(ks)
	lastApplied, _, _ := unstructured.NestedString(ks.Object, "status", "lastAppliedRevision")
	if strings.TrimSpace(lastApplied) == "" {
		return &Deployment{
			Scope:      DeploymentScopeManager,
			Manager:    ref,
			Tool:       DeploymentToolFlux,
			SyncStatus: syncStatus,
			Sources:    []DeploymentSource{},
		}
	}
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
		Scope:      DeploymentScopeManager,
		Manager:    ref,
		Tool:       DeploymentToolFlux,
		SyncStatus: syncStatus,
		Sources:    sources,
		SyncedAt:   fluxKustomizationSyncedAt(ks, lastApplied),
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
		Scope:      DeploymentScopeManager,
		Manager:    ref,
		Tool:       DeploymentToolFlux,
		SyncStatus: syncStatus,
		Sources:    sources,
		SyncedAt:   syncedAt,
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
	if strings.Contains(raw, "://") {
		safe := prom.SafeAddress(raw)
		if safe == "<redacted>" {
			return ""
		}
		return sanitizeDeploymentField(safe)
	}

	// Schemeless inputs must never go to prom.SafeAddress (url.Parse treats
	// "user:pass@host:path" as an opaque URI and leaves credentials intact).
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
		// and routing through NormalizeRepositoryURL; fail closed otherwise.
		before, after, _ := strings.Cut(s, "@")
		if before == "" || strings.Contains(before, "/") || strings.Contains(after, "@") {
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
	// like "10.0.0.1:9000/my-bucket" or "s3.amazonaws.com/my-bucket").
	if strings.ContainsAny(s, " \\") {
		return ""
	}
	u, err := url.Parse("https://" + s)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return ""
	}
	host := u.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if p := u.Port(); p != "" {
		num, err := strconv.ParseUint(p, 10, 16)
		if err != nil || num == 0 {
			return ""
		}
		host += ":" + strconv.FormatUint(num, 10)
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return ""
		}
	}
	return sanitizeDeploymentField(host + u.EscapedPath())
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
