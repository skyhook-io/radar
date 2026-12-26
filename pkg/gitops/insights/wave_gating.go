package insights

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/gitops"
)

type waveBlockerMeta struct {
	phase     string
	wave      int
	waveKnown bool
}

type waveGatingResult struct {
	blockers    []Ref
	meta        waveBlockerMeta
	waitingKeys map[string]bool
}

type declaredWaveResource struct {
	ref             Ref
	wave            int
	syncStatus      string
	requiresPruning bool
}

// detectArgoWaveGating checks whether a failed Argo CD sync operation stopped
// in an earlier (syncPhase, syncWave) and never reached declared resources in
// later waves for the same comparison.
//
// Operates strictly on Application CR status/spec fields (no live objects or
// generated children) and requires:
//   - operationState.phase is Failed or Error (never fires on normal Running waits)
//   - operation was not a dry run
//   - operation's syncResult matches the current comparison (ArgoAppliedCurrentComparison)
//   - syncResult.resources is non-empty
func detectArgoWaveGating(root *unstructured.Unstructured) *waveGatingResult {
	if root == nil || gitops.ToolOf(root) != gitops.ToolArgoCD || root.GetKind() != "Application" {
		return nil
	}
	phase, _, _ := unstructured.NestedString(root.Object, "status", "operationState", "phase")
	if phase != "Failed" && phase != "Error" {
		return nil
	}
	if dryRun, _, _ := unstructured.NestedBool(root.Object, "status", "operationState", "operation", "sync", "dryRun"); dryRun {
		return nil
	}
	if !gitops.ArgoAppliedCurrentComparison(root) {
		return nil
	}
	syncResults, _, _ := unstructured.NestedSlice(root.Object, "status", "operationState", "syncResult", "resources")
	if len(syncResults) == 0 {
		return nil
	}
	opMsg, _, _ := unstructured.NestedString(root.Object, "status", "operationState", "message")
	if isArgoPreflightFailure(opMsg) {
		return nil
	}

	declaredRaw, _, _ := unstructured.NestedSlice(root.Object, "status", "resources")
	if len(declaredRaw) == 0 {
		return nil
	}
	declaredByKey := make(map[string]declaredWaveResource, len(declaredRaw))
	for _, item := range declaredRaw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if isHook, _ := m["hook"].(bool); isHook {
			continue
		}
		ref := Ref{
			Group:     gitops.StringValue(m["group"]),
			Kind:      gitops.StringValue(m["kind"]),
			Namespace: gitops.StringValue(m["namespace"]),
			Name:      gitops.StringValue(m["name"]),
		}
		if ref.Kind == "" || ref.Name == "" {
			continue
		}
		wave, _ := parseArgoSyncWave(m["syncWave"])
		reqPrune, _ := m["requiresPruning"].(bool)
		declaredByKey[healthRefKey(ref.Group, ref.Kind, ref.Namespace, ref.Name)] = declaredWaveResource{
			ref:             ref,
			wave:            wave,
			syncStatus:      gitops.StringValue(m["status"]),
			requiresPruning: reqPrune,
		}
	}
	if len(declaredByKey) == 0 {
		return nil
	}

	selective := argoOperationSelectiveTargets(root)
	applyOutOfSyncOnly := argoOperationApplyOutOfSyncOnly(root)

	seenPhaseResult := make(map[string]bool, len(syncResults))
	hasPostSyncResult := false
	hasSyncPhaseResult := false
	type failedTask struct {
		ref       Ref
		phase     string
		phaseRank int
		wave      int
		waveKnown bool
	}
	var failed []failedTask
	anyNonDryRunFailure := false

	for _, item := range syncResults {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		syncPhase := normalizeArgoSyncPhase(gitops.StringValue(m["syncPhase"]))
		if syncPhase == "SyncFail" || syncPhase == "PostDelete" {
			continue
		}
		ref := Ref{
			Group:     gitops.StringValue(m["group"]),
			Kind:      gitops.StringValue(m["kind"]),
			Namespace: gitops.StringValue(m["namespace"]),
			Name:      gitops.StringValue(m["name"]),
		}
		if ref.Kind == "" || ref.Name == "" {
			continue
		}
		key := healthRefKey(ref.Group, ref.Kind, ref.Namespace, ref.Name)
		seenPhaseResult[key+"|"+syncPhase] = true
		switch syncPhase {
		case "Sync":
			hasSyncPhaseResult = true
		case "PostSync":
			hasPostSyncResult = true
		}

		status := gitops.StringValue(m["status"])
		hookPhase := gitops.StringValue(m["hookPhase"])
		if status != "SyncFailed" && hookPhase != "Failed" && hookPhase != "Error" {
			continue
		}
		if !strings.Contains(strings.ToLower(gitops.StringValue(m["message"])), "(dry run)") {
			anyNonDryRunFailure = true
		}

		ft := failedTask{
			ref:       ref,
			phase:     syncPhase,
			phaseRank: phaseRank(syncPhase),
		}
		if syncPhase == "Sync" {
			// Prune tasks run in reversed wave order (or last with PruneLast),
			// so their declared syncWave does not establish ascending wave order.
			if decl, found := declaredByKey[key]; found && !decl.requiresPruning {
				ft.wave = decl.wave
				ft.waveKnown = true
			}
		}
		failed = append(failed, ft)
	}
	if len(failed) == 0 || !anyNonDryRunFailure {
		return nil
	}

	// Pick the earliest blocking (phaseRank, wave) that can actually gate a
	// later Sync-phase resource: PreSync (rank 0) gates all Sync resources;
	// Sync (rank 1) with a known wave gates Sync resources at wave > blockerWave.
	var bestPhaseRank = math.MaxInt
	var bestWave = math.MaxInt
	var bestPhase string
	var bestWaveKnown bool
	var candidates []failedTask
	for _, ft := range failed {
		if ft.phaseRank > 1 {
			continue
		}
		if ft.phaseRank == 1 && !ft.waveKnown {
			continue
		}
		candidates = append(candidates, ft)
		if ft.phaseRank < bestPhaseRank || (ft.phaseRank == bestPhaseRank && ft.wave < bestWave) {
			bestPhaseRank = ft.phaseRank
			bestWave = ft.wave
			bestPhase = ft.phase
			bestWaveKnown = ft.waveKnown
		}
	}
	if len(candidates) == 0 {
		return nil
	}

	blockerSeen := map[string]struct{}{}
	var blockers []Ref
	for _, ft := range candidates {
		if ft.phaseRank != bestPhaseRank {
			continue
		}
		if bestPhaseRank == 1 && ft.wave != bestWave {
			continue
		}
		k := healthRefKey(ft.ref.Group, ft.ref.Kind, ft.ref.Namespace, ft.ref.Name)
		if _, dup := blockerSeen[k]; dup {
			continue
		}
		blockerSeen[k] = struct{}{}
		blockers = append(blockers, ft.ref)
	}
	sort.Slice(blockers, func(i, j int) bool {
		if blockers[i].Kind != blockers[j].Kind {
			return blockers[i].Kind < blockers[j].Kind
		}
		if blockers[i].Namespace != blockers[j].Namespace {
			return blockers[i].Namespace < blockers[j].Namespace
		}
		return blockers[i].Name < blockers[j].Name
	})

	// If a strictly later phase or higher non-prune Sync wave already executed
	// in this operation, the earlier failure did not halt wave progression.
	if hasPostSyncResult || (bestPhaseRank == 0 && hasSyncPhaseResult) {
		return nil
	}
	if bestPhaseRank == 1 && bestWaveKnown {
		for key, decl := range declaredByKey {
			if !decl.requiresPruning && decl.wave > bestWave && seenPhaseResult[key+"|Sync"] {
				return nil
			}
		}
	}

	waitingKeys := map[string]bool{}
	for key, decl := range declaredByKey {
		// Prune tasks run in reversed wave order or after all applies (PruneLast),
		// so omit them from ascending-wave gating claims.
		if decl.requiresPruning {
			continue
		}
		// Require an affirmative compared sync status; Argo CD leaves status
		// empty for resources marked argocd.argoproj.io/hook: Skip (never synced).
		if decl.syncStatus != "OutOfSync" && decl.syncStatus != "Synced" {
			continue
		}
		if applyOutOfSyncOnly && decl.syncStatus == "Synced" {
			continue
		}
		if len(selective) > 0 && !argoSelectiveMatches(selective, decl.ref) {
			continue
		}
		if seenPhaseResult[key+"|Sync"] {
			continue
		}
		if bestPhaseRank < 1 || (bestPhaseRank == 1 && bestWaveKnown && decl.wave > bestWave) {
			waitingKeys[key] = true
		}
	}
	if len(waitingKeys) == 0 {
		return nil
	}

	return &waveGatingResult{
		blockers: blockers,
		meta: waveBlockerMeta{
			phase:     bestPhase,
			wave:      bestWave,
			waveKnown: bestWaveKnown,
		},
		waitingKeys: waitingKeys,
	}
}

func (g *waveGatingResult) buildIssue(plan []PlanItem, syncHazard string) Issue {
	return formatWaveBlockedIssue(g.blockers, g.meta, collectBlockedPlanItems(plan), syncHazard)
}

func collectBlockedPlanItems(plan []PlanItem) []PlanItem {
	var out []PlanItem
	for _, item := range plan {
		if len(item.BlockedBy) > 0 {
			out = append(out, item)
		}
	}
	return out
}

func formatWaveBlockedIssue(blockers []Ref, meta waveBlockerMeta, waiting []PlanItem, syncHazard string) Issue {
	blockerLabel := formatBlockerRefs(blockers)
	var message, action string
	if meta.phase == "PreSync" {
		subject := formatPreSyncWaitingSubject(waiting)
		message = fmt.Sprintf("%s did not run because PreSync %s failed.", subject, blockerLabel)
		action = fmt.Sprintf("Fix PreSync %s, then retry the sync to run the remaining resources.", blockerLabel)
	} else {
		waitingSummary := formatWaitingWavesSummary(waiting)
		message = fmt.Sprintf("%s did not run because %s in wave %d failed.", capitalizeFirst(waitingSummary), blockerLabel, meta.wave)
		action = fmt.Sprintf("Fix %s in wave %d, then retry the sync to unblock later waves.", blockerLabel, meta.wave)
	}
	if syncHazard != "" {
		action = syncHazard
	}
	return Issue{
		Severity:    SeverityWarning,
		Scope:       ScopeOperation,
		Reason:      "SyncWaveBlocked",
		Message:     message,
		Refs:        append([]Ref(nil), blockers...),
		Action:      action,
		Hazard:      syncHazard,
		waveBlocker: &waveBlockerMeta{phase: meta.phase, wave: meta.wave, waveKnown: meta.waveKnown},
	}
}

func formatPreSyncWaitingSubject(waiting []PlanItem) string {
	if len(waiting) == 0 {
		return "Sync"
	}
	resWord := "resources"
	if len(waiting) == 1 {
		resWord = "resource"
	}
	anyWaveSet := false
	minWave := waiting[0].Wave
	maxWave := waiting[0].Wave
	for _, w := range waiting {
		if w.WaveSet {
			anyWaveSet = true
		}
		if w.Wave < minWave {
			minWave = w.Wave
		}
		if w.Wave > maxWave {
			maxWave = w.Wave
		}
	}
	if !anyWaveSet {
		return fmt.Sprintf("%d %s", len(waiting), resWord)
	}
	if minWave == maxWave {
		return fmt.Sprintf("%d %s in wave %d", len(waiting), resWord, minWave)
	}
	return fmt.Sprintf("%d %s in waves %d–%d", len(waiting), resWord, minWave, maxWave)
}

// ReconcileWaveBlockedIssue re-evaluates a SyncWaveBlocked issue after RBAC
// filtering has pruned issue refs and plan items. It returns (updated, true)
// only when every blocker ref survived RBAC and at least one blocked PlanItem
// remains visible — recomputing waiting wave labels and counts strictly from
// the visible plan items so denied blockers or denied waiters never leak.
func ReconcileWaveBlockedIssue(issue Issue, keptRefs []Ref, visiblePlan []PlanItem) (Issue, bool) {
	if issue.Reason != "SyncWaveBlocked" || issue.waveBlocker == nil {
		return issue, true
	}
	if len(keptRefs) == 0 || len(keptRefs) < len(issue.Refs) {
		return Issue{}, false
	}
	waiting := collectBlockedPlanItems(visiblePlan)
	if len(waiting) == 0 {
		return Issue{}, false
	}
	rebuilt := formatWaveBlockedIssue(keptRefs, *issue.waveBlocker, waiting, issue.Hazard)
	return rebuilt, true
}

func formatBlockerRefs(refs []Ref) string {
	if len(refs) == 0 {
		return "an earlier resource"
	}
	first := refs[0].Kind + " " + refs[0].Name
	if len(refs) == 1 {
		return first
	}
	if len(refs) == 2 {
		return first + " and " + refs[1].Kind + " " + refs[1].Name
	}
	return fmt.Sprintf("%s and %d other resources", first, len(refs)-1)
}

func formatWaitingWavesSummary(waiting []PlanItem) string {
	if len(waiting) == 0 {
		return "later waves"
	}
	minWave := waiting[0].Wave
	maxWave := waiting[0].Wave
	for _, w := range waiting[1:] {
		if w.Wave < minWave {
			minWave = w.Wave
		}
		if w.Wave > maxWave {
			maxWave = w.Wave
		}
	}
	resWord := "resources"
	if len(waiting) == 1 {
		resWord = "resource"
	}
	if minWave == maxWave {
		return fmt.Sprintf("wave %d (%d %s)", minWave, len(waiting), resWord)
	}
	return fmt.Sprintf("waves %d–%d (%d %s)", minWave, maxWave, len(waiting), resWord)
}

func capitalizeFirst(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func parseArgoSyncWave(v any) (int, bool) {
	switch val := v.(type) {
	case int64:
		return int(val), true
	case int:
		return val, true
	case float64:
		if math.Trunc(val) == val {
			return int(val), true
		}
		return 0, false
	case string:
		return parseWave(strings.TrimSpace(val))
	default:
		return 0, false
	}
}

func normalizeArgoSyncPhase(phase string) string {
	if phase == "" {
		return "Sync"
	}
	return phase
}

type selectiveSyncTarget struct {
	group     string
	kind      string
	namespace string
	name      string
}

func argoOperationSelectiveTargets(root *unstructured.Unstructured) []selectiveSyncTarget {
	raw, _, _ := unstructured.NestedSlice(root.Object, "status", "operationState", "operation", "sync", "resources")
	if len(raw) == 0 {
		return nil
	}
	out := make([]selectiveSyncTarget, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		kind := gitops.StringValue(m["kind"])
		name := gitops.StringValue(m["name"])
		if kind == "" || name == "" {
			continue
		}
		out = append(out, selectiveSyncTarget{
			group:     gitops.StringValue(m["group"]),
			kind:      kind,
			namespace: gitops.StringValue(m["namespace"]),
			name:      name,
		})
	}
	return out
}

// argoSelectiveMatches follows Argo CD's SyncOperationResource.Compare: an
// omitted selector namespace matches any namespace.
func argoSelectiveMatches(targets []selectiveSyncTarget, ref Ref) bool {
	for _, t := range targets {
		if t.group == ref.Group && t.kind == ref.Kind && t.name == ref.Name && (t.namespace == "" || t.namespace == ref.Namespace) {
			return true
		}
	}
	return false
}

func argoOperationApplyOutOfSyncOnly(root *unstructured.Unstructured) bool {
	opts, found, _ := unstructured.NestedStringSlice(root.Object, "status", "operationState", "operation", "sync", "syncOptions")
	if !found {
		opts, _, _ = unstructured.NestedStringSlice(root.Object, "spec", "syncPolicy", "syncOptions")
	}
	for _, opt := range opts {
		if strings.TrimSpace(opt) == "ApplyOutOfSyncOnly=true" {
			return true
		}
	}
	return false
}

// isArgoPreflightFailure detects Argo CD gitops-engine operation failures that
// abort before wave execution begins (automatic pre-apply dry-run validation,
// discovery/permission preflight, or initial namespace creation).
func isArgoPreflightFailure(opMessage string) bool {
	lower := strings.ToLower(strings.TrimSpace(opMessage))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "failed to apply (dry run)") ||
		strings.Contains(lower, "one or more synchronization tasks are not valid") ||
		strings.Contains(lower, "the namespace failed to apply")
}
