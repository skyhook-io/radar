package insights

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/gitops/diagnose"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

type waveBlockerMeta struct {
	phase           string
	wave            int
	waveKnown       bool
	blockerMessages map[Ref]string
	blockerHooks    map[Ref]bool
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
// in an earlier (syncPhase, declared syncWave) and recorded no sync results for
// declared resources in later waves for the same comparison.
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
	if !gitops.ArgoAppliedCurrentComparison(root) || gitops.ArgoComparisonFailed(root) {
		return nil
	}
	syncResultsRaw, _, _ := unstructured.NestedFieldNoCopy(root.Object, "status", "operationState", "syncResult", "resources")
	syncResults, _ := syncResultsRaw.([]any)
	if len(syncResults) == 0 {
		return nil
	}
	opMsg, _, _ := unstructured.NestedString(root.Object, "status", "operationState", "message")
	if isArgoPreflightFailure(opMsg) || isArgoTerminatedOperation(opMsg) {
		return nil
	}

	declaredField, _, _ := unstructured.NestedFieldNoCopy(root.Object, "status", "resources")
	declaredRaw, _ := declaredField.([]any)
	if len(declaredRaw) == 0 {
		return nil
	}
	declaredByKey := make(map[string]declaredWaveResource, len(declaredRaw))
	// Live hook objects remain in status.resources[] with hook: true and their
	// syncWave persisted by controller/state.go. Track their waves separately so
	// failed Sync-phase hooks resolve their wave without ever counting stale
	// hooks as waiting declared resources.
	hookWaveByKey := make(map[string]int)
	hookKeys := make(map[string]bool)
	for _, item := range declaredRaw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		ref := normalizeWaveRef(Ref{
			Group:     gitops.StringValue(m["group"]),
			Kind:      gitops.StringValue(m["kind"]),
			Namespace: gitops.StringValue(m["namespace"]),
			Name:      gitops.StringValue(m["name"]),
		})
		if ref.Kind == "" || ref.Name == "" {
			continue
		}
		wave, waveExplicit := parseArgoSyncWave(m["syncWave"])
		key := healthRefKey(ref.Group, ref.Kind, ref.Namespace, ref.Name)
		if isHook, _ := m["hook"].(bool); isHook {
			hookKeys[key] = true
			// Argo leaves syncWave omitted on generateName hooks and Argo ≤3.3
			// hooks. Only trust an explicit wave so an unknown Sync hook wave
			// never fabricates declared wave 0, while hookKeys still preserves
			// cluster-scoped hook identity for namespace normalization.
			if waveExplicit {
				hookWaveByKey[key] = wave
			}
			continue
		}
		reqPrune, _ := m["requiresPruning"].(bool)
		declaredByKey[key] = declaredWaveResource{
			ref:             ref,
			wave:            wave,
			syncStatus:      gitops.StringValue(m["status"]),
			requiresPruning: reqPrune,
		}
	}
	if len(declaredByKey) == 0 {
		return nil
	}

	selective := argoOperationSelectiveIndex(root)
	applyOutOfSyncOnly := argoOperationApplyOutOfSyncOnly(root)

	seenSyncPhaseResult := make(map[string]bool, len(syncResults))
	seenAnyPhaseResult := make(map[string]bool, len(syncResults))
	hasPostSyncResult := false
	hasSyncPhaseResult := false
	type failedTask struct {
		ref       Ref
		phase     string
		phaseRank int
		wave      int
		waveKnown bool
		isHook    bool
		message   string
	}
	var failed []failedTask

	for _, item := range syncResults {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		syncPhase := normalizeArgoSyncPhase(gitops.StringValue(m["syncPhase"]))
		if syncPhase == "SyncFail" || syncPhase == "PostDelete" {
			continue
		}
		ref := normalizeWaveRef(Ref{
			Group:     gitops.StringValue(m["group"]),
			Kind:      gitops.StringValue(m["kind"]),
			Namespace: gitops.StringValue(m["namespace"]),
			Name:      gitops.StringValue(m["name"]),
		})
		if ref.Kind == "" || ref.Name == "" {
			continue
		}
		key := healthRefKey(ref.Group, ref.Kind, ref.Namespace, ref.Name)
		// Argo's sync engine assigns the Application's destination namespace even
		// to cluster-scoped CRDs in syncResult, while status.resources[] leaves
		// namespace empty. Align to the cluster-scoped inventory entry when exact
		// namespace lookup misses.
		if ref.Namespace != "" {
			if _, inDecl := declaredByKey[key]; !inDecl {
				if !hookKeys[key] {
					clusterKey := healthRefKey(ref.Group, ref.Kind, "", ref.Name)
					_, declCluster := declaredByKey[clusterKey]
					if declCluster || hookKeys[clusterKey] {
						ref.Namespace = ""
						key = clusterKey
					}
				}
			}
		}
		_, inDeclared := declaredByKey[key]
		seenAnyPhaseResult[key] = true
		switch syncPhase {
		case "Sync":
			seenSyncPhaseResult[key] = true
			if !isArgoCreateNamespaceTask(ref, m, inDeclared, root) {
				hasSyncPhaseResult = true
			}
		case "PostSync":
			hasPostSyncResult = true
		}

		status := gitops.StringValue(m["status"])
		hookPhase := gitops.StringValue(m["hookPhase"])
		if status != "SyncFailed" && hookPhase != "Failed" && hookPhase != "Error" {
			continue
		}
		rawMsg := strings.TrimSpace(gitops.StringValue(m["message"]))
		msgLower := strings.ToLower(rawMsg)
		if strings.Contains(msgLower, "(dry run)") || msgLower == "terminated" {
			continue
		}

		cleanedMsg, _ := diagnose.CleanArgoControllerMessageWithRaw(rawMsg)
		ft := failedTask{
			ref:       ref,
			phase:     syncPhase,
			phaseRank: phaseRank(syncPhase),
			isHook:    syncPhase == "PreSync" || hookKeys[key] || gitops.StringValue(m["hookType"]) != "",
			message:   strings.TrimSpace(cleanedMsg),
		}
		if syncPhase == "Sync" {
			// Prune tasks run in reversed wave order (or last with PruneLast),
			// so their declared syncWave does not establish ascending wave order.
			if decl, found := declaredByKey[key]; found && !decl.requiresPruning {
				ft.wave = decl.wave
				ft.waveKnown = true
			} else if hookWave, found := hookWaveByKey[key]; found {
				ft.wave = hookWave
				ft.waveKnown = true
			}
		}
		failed = append(failed, ft)
	}
	if len(failed) == 0 {
		return nil
	}

	// Argo's gitops-engine promotes Namespace and CRD dependencies ahead of
	// dependent resources, overriding their effective phase/wave. If such a
	// resource failed while lower-declared-wave eligible resources have no
	// sync result, its declared wave does not establish effective execution
	// order — avoid misattributing an effective wave number.
	for i := range failed {
		ft := &failed[i]
		if ft.phaseRank == 1 && ft.waveKnown && isArgoPromotableDependency(ft.ref) {
			for key, decl := range declaredByKey {
				if eligibleInSyncOperation(decl, applyOutOfSyncOnly, selective) && decl.wave < ft.wave && !seenAnyPhaseResult[key] {
					ft.waveKnown = false
					break
				}
			}
		}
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
	blockerMessages := map[Ref]string{}
	blockerHooks := map[Ref]bool{}
	var blockers []Ref
	destNS, _, _ := unstructured.NestedString(root.Object, "spec", "destination", "namespace")
	declaredNamespaces := map[string]bool{}
	for _, decl := range declaredByKey {
		if !decl.requiresPruning && decl.ref.Namespace != "" {
			declaredNamespaces[decl.ref.Namespace] = true
		}
	}
	for _, ft := range candidates {
		if ft.phaseRank != bestPhaseRank {
			continue
		}
		if bestPhaseRank == 1 && ft.wave != bestWave {
			continue
		}
		// If the Application was retargeted to a new destination namespace after
		// a failed sync at the same revision, a namespaced blocker from the old
		// namespace no longer belongs to any declared resource or current destination.
		if ft.ref.Namespace != "" && ft.ref.Namespace != destNS && !declaredNamespaces[ft.ref.Namespace] {
			return nil
		}
		k := healthRefKey(ft.ref.Group, ft.ref.Kind, ft.ref.Namespace, ft.ref.Name)
		if _, dup := blockerSeen[k]; dup {
			if ft.message != "" && blockerMessages[ft.ref] == "" {
				blockerMessages[ft.ref] = ft.message
			}
			if ft.isHook {
				blockerHooks[ft.ref] = true
			}
			continue
		}
		blockerSeen[k] = struct{}{}
		blockers = append(blockers, ft.ref)
		if ft.message != "" {
			blockerMessages[ft.ref] = ft.message
		}
		if ft.isHook {
			blockerHooks[ft.ref] = true
		}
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
	// Promoted Namespace/CRD dependencies can execute ahead of their declared
	// wave, so they do not prove that higher declared waves ran.
	if hasPostSyncResult || (bestPhaseRank == 0 && hasSyncPhaseResult) {
		return nil
	}
	if bestPhaseRank == 1 && bestWaveKnown {
		for key, decl := range declaredByKey {
			if !decl.requiresPruning && !isArgoPromotableDependency(decl.ref) && decl.wave > bestWave && seenSyncPhaseResult[key] {
				return nil
			}
		}
		for key, hookWave := range hookWaveByKey {
			if hookWave > bestWave && seenSyncPhaseResult[key] {
				return nil
			}
		}
	}

	waitingKeys := map[string]bool{}
	for key, decl := range declaredByKey {
		// Only resources currently OutOfSync are waiting on an unapplied change;
		// already-Synced later-wave resources already match Git and must not be
		// flagged as blocked when an earlier wave fails.
		if decl.syncStatus != "OutOfSync" || !eligibleInSyncOperation(decl, applyOutOfSyncOnly, selective) {
			continue
		}
		// Any active sync phase result (including a Namespace or CRD promoted
		// into PreSync) proves this resource already executed in the operation.
		if seenAnyPhaseResult[key] {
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
			phase:           bestPhase,
			wave:            bestWave,
			waveKnown:       bestWaveKnown,
			blockerMessages: blockerMessages,
			blockerHooks:    blockerHooks,
		},
		waitingKeys: waitingKeys,
	}
}

func normalizeWaveRef(ref Ref) Ref {
	if ref.Namespace != "" {
		if b, ok := resourceid.BuiltinForKind(ref.Kind); ok && b.Group == ref.Group && !b.Namespaced {
			ref.Namespace = ""
		}
	}
	return ref
}

type argoDeclaredWave struct {
	wave     int
	explicit bool
	isHook   bool
}

// argoDeclaredWaves indexes declared sync waves and hook identities from
// Application status.resources[] using the same normalized key as
// detectArgoWaveGating so PlanItem.Wave stays consistent for non-hook resources
// while hooks without persisted waves still preserve identity (for cluster-scoped
// syncResult phase normalization) and fall back to live annotations in the plan.
func argoDeclaredWaves(root *unstructured.Unstructured) map[string]argoDeclaredWave {
	if root == nil {
		return nil
	}
	rawField, _, _ := unstructured.NestedFieldNoCopy(root.Object, "status", "resources")
	raw, _ := rawField.([]any)
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]argoDeclaredWave, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		ref := normalizeWaveRef(Ref{
			Group:     gitops.StringValue(m["group"]),
			Kind:      gitops.StringValue(m["kind"]),
			Namespace: gitops.StringValue(m["namespace"]),
			Name:      gitops.StringValue(m["name"]),
		})
		if ref.Kind == "" || ref.Name == "" {
			continue
		}
		wave, explicit := parseArgoSyncWave(m["syncWave"])
		isHook, _ := m["hook"].(bool)
		out[healthRefKey(ref.Group, ref.Kind, ref.Namespace, ref.Name)] = argoDeclaredWave{wave: wave, explicit: explicit, isHook: isHook}
	}
	return out
}

// isArgoCreateNamespaceTask reports whether a Sync-phase result is Argo CD's
// prerequisite destination Namespace creation task (either undeclared via
// CreateNamespace=true or a declared missing destination Namespace created
// before validation/PreSync), which does not prove normal Sync execution began.
func isArgoCreateNamespaceTask(ref Ref, task map[string]any, inDeclared bool, root *unstructured.Unstructured) bool {
	if ref.Group != "" || ref.Kind != "Namespace" {
		return false
	}
	if !inDeclared {
		return true
	}
	destNS, _, _ := unstructured.NestedString(root.Object, "spec", "destination", "namespace")
	if destNS != "" && ref.Name != destNS {
		return false
	}
	msg := strings.ToLower(gitops.StringValue(task["message"]))
	return strings.Contains(msg, "namespace") && strings.Contains(msg, "created")
}

// eligibleInSyncOperation reports whether a declared resource was eligible to
// execute in the failed Sync operation (excluding prune tasks which run in
// reverse wave order / PruneLast, hook:Skip entries with empty sync status,
// Synced entries under ApplyOutOfSyncOnly, and unselected resources).
func eligibleInSyncOperation(decl declaredWaveResource, applyOutOfSyncOnly bool, selective *selectiveSyncIndex) bool {
	if decl.requiresPruning {
		return false
	}
	if decl.syncStatus != "OutOfSync" && decl.syncStatus != "Synced" {
		return false
	}
	if applyOutOfSyncOnly && decl.syncStatus == "Synced" {
		return false
	}
	if selective != nil && !selective.matches(decl.ref) {
		return false
	}
	return true
}

// argoOperationSyncPhases indexes normalized-ref -> syncPhase from the current
// comparison's operation syncResult so hooks without live annotations (such as
// remote-destination Applications) retain their phase in PlanItem.Phase.
func argoOperationSyncPhases(root *unstructured.Unstructured, declaredWaves map[string]argoDeclaredWave) map[string]string {
	if root == nil || !gitops.ArgoAppliedCurrentComparison(root) {
		return nil
	}
	rawField, _, _ := unstructured.NestedFieldNoCopy(root.Object, "status", "operationState", "syncResult", "resources")
	raw, _ := rawField.([]any)
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]string, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		phase := gitops.StringValue(m["syncPhase"])
		if phase == "" {
			continue
		}
		ref := normalizeWaveRef(Ref{
			Group:     gitops.StringValue(m["group"]),
			Kind:      gitops.StringValue(m["kind"]),
			Namespace: gitops.StringValue(m["namespace"]),
			Name:      gitops.StringValue(m["name"]),
		})
		if ref.Kind == "" || ref.Name == "" {
			continue
		}
		key := healthRefKey(ref.Group, ref.Kind, ref.Namespace, ref.Name)
		if ref.Namespace != "" {
			if _, found := declaredWaves[key]; !found {
				clusterKey := healthRefKey(ref.Group, ref.Kind, "", ref.Name)
				if _, foundCluster := declaredWaves[clusterKey]; foundCluster {
					key = clusterKey
				}
			}
		}
		if _, exists := out[key]; !exists {
			out[key] = phase
		}
	}
	return out
}

func isArgoPromotableDependency(ref Ref) bool {
	if ref.Group == "" && ref.Kind == "Namespace" {
		return true
	}
	return ref.Group == "apiextensions.k8s.io" && ref.Kind == "CustomResourceDefinition"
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

func truncateBlockerCauseMessage(msg string, maxRunes int) string {
	msg = strings.Join(strings.Fields(msg), " ")
	runes := []rune(msg)
	if len(runes) <= maxRunes {
		return msg
	}
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

func formatWaveBlockedIssue(blockers []Ref, meta waveBlockerMeta, waiting []PlanItem, syncHazard string) Issue {
	// Order blockers with a failure message first (preserving deterministic tie-breaking)
	// so Refs[0] (opened by "Inspect blocker") and Issue.Cause always describe the same resource.
	ordered := append([]Ref(nil), blockers...)
	sort.SliceStable(ordered, func(i, j int) bool {
		hasI := strings.TrimSpace(meta.blockerMessages[ordered[i]]) != ""
		hasJ := strings.TrimSpace(meta.blockerMessages[ordered[j]]) != ""
		return hasI && !hasJ
	})

	blockerLabel := formatBlockerRefs(ordered)
	var message, action string
	if meta.phase == "PreSync" {
		subject := formatPreSyncWaitingSubject(waiting)
		message = fmt.Sprintf("%s did not run after PreSync %s failed.", subject, blockerLabel)
		if syncHazard != "" {
			action = fmt.Sprintf("Fix PreSync %s first, then resolve the sync warning above before syncing.", blockerLabel)
		} else {
			action = fmt.Sprintf("Fix PreSync %s, then retry the sync to run the remaining resources.", blockerLabel)
		}
	} else {
		waitingSummary := formatWaitingWavesSummary(waiting)
		message = fmt.Sprintf("%s did not run after %s in wave %d failed.", capitalizeFirst(waitingSummary), blockerLabel, meta.wave)
		if syncHazard != "" {
			action = fmt.Sprintf("Fix %s in wave %d first, then resolve the sync warning above before syncing.", blockerLabel, meta.wave)
		} else {
			action = fmt.Sprintf("Fix %s in wave %d, then retry the sync to unblock later waves.", blockerLabel, meta.wave)
		}
	}
	var keptMsgs map[Ref]string
	var keptHooks map[Ref]bool
	var hookRefs []Ref
	var cause string
	for _, b := range ordered {
		if msg := strings.TrimSpace(meta.blockerMessages[b]); msg != "" {
			if keptMsgs == nil {
				keptMsgs = make(map[Ref]string, len(ordered))
			}
			keptMsgs[b] = msg
		}
		if meta.blockerHooks[b] {
			if keptHooks == nil {
				keptHooks = make(map[Ref]bool, len(ordered))
			}
			keptHooks[b] = true
			hookRefs = append(hookRefs, b)
		}
	}
	if len(ordered) > 0 {
		if msg := keptMsgs[ordered[0]]; msg != "" {
			cause = fmt.Sprintf("%s %s: %s", ordered[0].Kind, ordered[0].Name, truncateBlockerCauseMessage(msg, 240))
		}
	}
	return Issue{
		Severity: SeverityWarning,
		Scope:    ScopeOperation,
		Reason:   ReasonSyncWaveBlocked,
		Message:  message,
		Cause:    cause,
		Refs:     ordered,
		HookRefs: hookRefs,
		Action:   action,
		Hazard:   syncHazard,
		waveBlocker: &waveBlockerMeta{
			phase:           meta.phase,
			wave:            meta.wave,
			waveKnown:       meta.waveKnown,
			blockerMessages: keptMsgs,
			blockerHooks:    keptHooks,
		},
	}
}

func formatPreSyncWaitingSubject(waiting []PlanItem) string {
	if len(waiting) == 0 {
		return "Later Sync resources"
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

func clearPlanBlockedBy(plan []PlanItem) {
	for i := range plan {
		plan[i].BlockedBy = nil
	}
}

// ReconcileWaveBlockedIssue re-evaluates a SyncWaveBlocked issue after caller
// RBAC filtering has pruned issue refs and plan items.
//
// Invariants:
//   - Non-SyncWaveBlocked issues are returned unchanged with keep=true.
//   - Only valid for an in-memory SyncWaveBlocked issue produced by Build
//     (carries unexported wave metadata). A SyncWaveBlocked issue missing that
//     metadata (e.g. after JSON round-trip) fails closed: clears BlockedBy on
//     visiblePlan and returns (Issue{}, false).
//   - Every blocker ref in issue.Refs must appear in keptRefs (verified by
//     exact Ref membership, not count alone) and at least one blocked PlanItem
//     must survive in visiblePlan. When dropped, BlockedBy is cleared across
//     visiblePlan so no partial wave-blocker annotations survive.
func ReconcileWaveBlockedIssue(issue Issue, keptRefs []Ref, visiblePlan []PlanItem) (rebuilt Issue, keep bool) {
	if issue.Reason != ReasonSyncWaveBlocked {
		return issue, true
	}
	if issue.waveBlocker == nil || len(issue.Refs) == 0 {
		clearPlanBlockedBy(visiblePlan)
		return Issue{}, false
	}
	keptSet := make(map[Ref]struct{}, len(keptRefs))
	for _, ref := range keptRefs {
		keptSet[ref] = struct{}{}
	}
	verifiedBlockers := make([]Ref, 0, len(issue.Refs))
	for _, orig := range issue.Refs {
		if _, ok := keptSet[orig]; !ok {
			clearPlanBlockedBy(visiblePlan)
			return Issue{}, false
		}
		verifiedBlockers = append(verifiedBlockers, orig)
	}
	waiting := collectBlockedPlanItems(visiblePlan)
	if len(waiting) == 0 {
		clearPlanBlockedBy(visiblePlan)
		return Issue{}, false
	}
	return formatWaveBlockedIssue(verifiedBlockers, *issue.waveBlocker, waiting, issue.Hazard), true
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
		if !math.IsNaN(val) && !math.IsInf(val, 0) && val >= math.MinInt32 && val <= math.MaxInt32 && math.Trunc(val) == val {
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

type selectiveTargetKey struct {
	group, kind, namespace, name string
}

type selectiveAnyNSKey struct {
	group, kind, name string
}

type selectiveSyncIndex struct {
	exact map[selectiveTargetKey]struct{}
	anyNS map[selectiveAnyNSKey]struct{}
}

func argoOperationSelectiveIndex(root *unstructured.Unstructured) *selectiveSyncIndex {
	rawField, _, _ := unstructured.NestedFieldNoCopy(root.Object, "status", "operationState", "operation", "sync", "resources")
	raw, _ := rawField.([]any)
	if len(raw) == 0 {
		return nil
	}
	idx := &selectiveSyncIndex{
		exact: make(map[selectiveTargetKey]struct{}, len(raw)),
		anyNS: make(map[selectiveAnyNSKey]struct{}),
	}
	count := 0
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
		ref := normalizeWaveRef(Ref{
			Group:     gitops.StringValue(m["group"]),
			Kind:      kind,
			Namespace: gitops.StringValue(m["namespace"]),
			Name:      name,
		})
		if ref.Namespace == "" {
			idx.anyNS[selectiveAnyNSKey{group: ref.Group, kind: ref.Kind, name: ref.Name}] = struct{}{}
		} else {
			idx.exact[selectiveTargetKey{group: ref.Group, kind: ref.Kind, namespace: ref.Namespace, name: ref.Name}] = struct{}{}
		}
		count++
	}
	if count == 0 {
		return nil
	}
	return idx
}

// matches follows Argo CD's SyncOperationResource.Compare: an omitted selector
// namespace matches any namespace in O(1).
func (idx *selectiveSyncIndex) matches(ref Ref) bool {
	if _, ok := idx.exact[selectiveTargetKey{group: ref.Group, kind: ref.Kind, namespace: ref.Namespace, name: ref.Name}]; ok {
		return true
	}
	_, ok := idx.anyNS[selectiveAnyNSKey{group: ref.Group, kind: ref.Kind, name: ref.Name}]
	return ok
}

func argoOperationApplyOutOfSyncOnly(root *unstructured.Unstructured) bool {
	// Argo CD (and Radar's SyncArgoApp) copies spec.syncPolicy.syncOptions onto
	// operation.sync.syncOptions when inheriting them, and omits syncOptions
	// via omitempty when a manual sync explicitly passed an empty override [].
	// Therefore fall back to spec.syncPolicy.syncOptions only when operation.sync
	// itself is absent — never when operation.sync exists with omitted syncOptions.
	opSyncField, opSyncFound, _ := unstructured.NestedFieldNoCopy(root.Object, "status", "operationState", "operation", "sync")
	var opts []any
	if opSyncFound {
		if opSync, ok := opSyncField.(map[string]any); ok {
			opts, _ = opSync["syncOptions"].([]any)
		}
	} else {
		specOpts, _, _ := unstructured.NestedFieldNoCopy(root.Object, "spec", "syncPolicy", "syncOptions")
		opts, _ = specOpts.([]any)
	}
	for _, raw := range opts {
		if opt, ok := raw.(string); ok && strings.TrimSpace(opt) == "ApplyOutOfSyncOnly=true" {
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

// isArgoTerminatedOperation detects manually terminated Argo CD operations
// (including "Operation termination had errors" when hook cleanup fails),
// which gitops-engine marks Failed/Error with interrupted hook entries rather
// than causal hook/resource failures.
func isArgoTerminatedOperation(opMessage string) bool {
	lower := strings.ToLower(strings.TrimSpace(opMessage))
	if lower == "" {
		return false
	}
	return lower == "terminated" ||
		strings.Contains(lower, "operation terminated") ||
		strings.Contains(lower, "operation has been terminated") ||
		strings.Contains(lower, "operation termination")
}
