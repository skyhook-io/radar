package k8s

import (
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/skyhook-io/radar/pkg/conditions"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/gitops/diagnose"
	gitopsinsights "github.com/skyhook-io/radar/pkg/gitops/insights"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/timeutil"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

// listScoped reads gvr at the right scope for a curated detector: an explicit
// namespace lists just that namespace; "" (the cluster-wide "all visible scope"
// intent) uses ListWatched, which UNIONS cluster-wide AND per-namespace caches —
// unlike List(gvr,"") which is cluster-wide-only and silently drops namespace-
// scoped contents in a namespace-restricted install.
func listScoped(dc *DynamicResourceCache, gvr schema.GroupVersionResource, namespace string) ([]*unstructured.Unstructured, error) {
	if namespace == "" {
		return dc.ListWatched(gvr)
	}
	return dc.List(gvr, namespace)
}

const (
	argoGroup   = "argoproj.io"
	fluxKustGrp = "kustomize.toolkit.fluxcd.io"
	fluxHelmGrp = "helm.toolkit.fluxcd.io"
)

const (
	// manualDriftGate is how long a manual-sync Application must sit
	// continuously OutOfSync before we warn: short enough to catch a forgotten
	// change, long enough not to nag about an in-progress one an operator is
	// about to sync.
	manualDriftGate = 24 * time.Hour
	// argoDriftRetain drops drift entries for apps we stop seeing (deleted
	// without a final in-sync observation); it must exceed the compose cadence
	// by a wide margin so a live app is never purged mid-drift.
	argoDriftRetain = time.Hour

	// argoStaleFloor is the minimum "sync verdict is stale" threshold, used when
	// argocd-cm's timeout.reconciliation is unreadable or small.
	argoStaleFloor = 30 * time.Minute

	// argoStuckDriftMinDuration mirrors gitops.ArgoStuckDriftMinDuration so
	// cluster Issues and the GitOps detail page use the exact same threshold.
	argoStuckDriftMinDuration = gitops.ArgoStuckDriftMinDuration

	argoControllerLabelKey = "app.kubernetes.io/name"
	argoControllerLabelVal = "argocd-application-controller"
)

type argoDriftEntry struct {
	firstSeen          time.Time
	lastObserved       time.Time
	stuckLoopConfirmed bool
}

// argoDriftTracker records how long each manual-sync Application has been
// continuously OutOfSync. It hangs off the per-cluster ResourceCache, so a
// kubeconfig context switch drops it naturally; a Radar restart resets every
// clock, which is why the gated warning is deliberately conservative (we would
// rather under-warn than invent a drift-onset time we never observed).
type argoDriftTracker struct {
	mu      sync.Mutex
	entries map[types.UID]argoDriftEntry
}

func newArgoDriftTracker() *argoDriftTracker {
	return &argoDriftTracker{entries: map[types.UID]argoDriftEntry{}}
}

// observe records the app's current sync state and returns the exact first
// OutOfSync observation. An in-sync observation clears the entry.
func (t *argoDriftTracker) observe(uid types.UID, outOfSync bool, now time.Time) time.Time {
	if t == nil || uid == "" {
		return time.Time{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !outOfSync {
		delete(t.entries, uid)
		return time.Time{}
	}
	e, ok := t.entries[uid]
	if !ok {
		e.firstSeen = now
	}
	e.lastObserved = now
	t.entries[uid] = e
	return e.firstSeen
}

// confirmStuckLoop records that Radar observed a sustained StuckDriftLoop while
// no sync window blocked auto-sync, so a subsequently started or newly edited
// freeze window does not erase an already-established critical incident.
func (t *argoDriftTracker) confirmStuckLoop(uid types.UID) {
	if t == nil || uid == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if e, ok := t.entries[uid]; ok {
		e.stuckLoopConfirmed = true
		t.entries[uid] = e
	}
}

func (t *argoDriftTracker) driftState(uid types.UID) (time.Time, bool) {
	if t == nil || uid == "" {
		return time.Time{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entries[uid]
	return e.firstSeen, e.stuckLoopConfirmed
}

// ArgoDriftState reports when Radar first observed this Application's current
// continuous OutOfSync episode and whether a sustained StuckDriftLoop was
// already confirmed while auto-sync was permitted.
func (c *ResourceCache) ArgoDriftState(uid string) (time.Time, bool) {
	if c == nil || uid == "" {
		return time.Time{}, false
	}
	return driftTracker(c).driftState(types.UID(uid))
}

// purge drops entries not observed within retain, covering apps deleted without
// a final in-sync observation.
func (t *argoDriftTracker) purge(now time.Time, retain time.Duration) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for uid, e := range t.entries {
		if now.Sub(e.lastObserved) > retain {
			delete(t.entries, uid)
		}
	}
}

func driftTracker(cache *ResourceCache) *argoDriftTracker {
	if cache == nil {
		return nil
	}
	return cache.argoDrift
}

// DetectGitOpsProblems surfaces failing GitOps reconcilers — ArgoCD Applications
// and Flux Kustomizations/HelmReleases — that the generic CRD-condition fallback
// structurally misses. Argo encodes health and sync in dedicated status
// sub-objects (status.health.status, status.sync.status) rather than as
// status.conditions[type=Ready] entries, so FindFalseCondition never sees a
// Degraded/Missing/OutOfSync app; and Argo "ComparisonError" lives only in
// status.conditions[].type (no status=False). This detector reads each
// controller's real shape. Wired like DetectCAPIProblems; detectGenericCRDIssues
// skips exactly the kinds handled here (isCuratedCRDKind) so there is no
// double-report, while leaving sibling kinds (e.g. Argo Rollout) to the generic
// path.
func DetectGitOpsProblems(cache *ResourceCache, dynamicCache *DynamicResourceCache, discovery *ResourceDiscovery, namespace string) []Detection {
	if dynamicCache == nil || discovery == nil {
		return nil
	}
	now := time.Now()
	list := func(kind, group string) []*unstructured.Unstructured {
		gvr, ok := discovery.GetGVRWithGroup(kind, group)
		if !ok {
			return nil // controller not installed — expected
		}
		items, err := listScoped(dynamicCache, gvr, namespace)
		if err != nil {
			log.Printf("[gitops-problems] Failed to list %s.%s: %v", kind, group, err)
			return nil
		}
		return items
	}

	// The typed cache carries Radar-tracked state (manual-drift continuity) and
	// the typed listers (controller pods, argocd-cm) the stale detector needs.
	// nil in unit tests that only stand up the dynamic cache — every consumer
	// here degrades gracefully.
	argoApps := list("Application", argoGroup)

	// Load already-watched AppProjects (read-only) and optional argocd-cm
	// globalProjects rules so sync-window awareness in cluster Issues agrees
	// with the GitOps detail page. Any detection derived from an AppProject
	// (or argocd-cm globalProjects) carries RequiredReads on exact RBAC so
	// restricted callers never learn about hidden project rules.
	var appProjects map[string]*unstructured.Unstructured
	var globalProjectsByNS map[string]argoGlobalProjectsEntry
	if len(argoApps) > 0 {
		if projGVR, ok := discovery.GetGVRWithGroup("AppProject", argoGroup); ok {
			if items, err := dynamicCache.ListWatchedReadOnly(projGVR); err == nil && len(items) > 0 {
				appProjects = make(map[string]*unstructured.Unstructured, len(items))
				for _, p := range items {
					appProjects[p.GetNamespace()+"/"+p.GetName()] = p
				}
			}
		}
		if len(appProjects) > 0 && cache != nil {
			globalProjectsByNS = loadArgoGlobalProjectsByNamespace(cache, argoApps)
		}
	}

	var problems []Detection
	problems = append(problems, detectArgoAppProblemsWithProjectsAndGlobals(argoApps, appProjects, globalProjectsByNS, driftTracker(cache), now)...)
	// Controller-staleness is a cluster-wide signal: it needs global Application
	// counts plus cross-namespace controller-pod health, and a namespace-scoped
	// viewer can't see the controller pods anyway. Compute it only on the
	// cluster-wide pass (namespace == ""), where argoApps is the full fleet.
	// The drift tracker is purged here too, and ONLY here: a namespace-scoped
	// pass observes just its slice of the fleet, so purging on it would drop
	// other namespaces' drift clocks and restart their 24h gate.
	if namespace == "" {
		driftTracker(cache).purge(now, argoDriftRetain)
		problems = append(problems, detectArgoStaleFromCache(cache, argoApps, now)...)
	}
	problems = append(problems, detectFluxProblems(list("Kustomization", fluxKustGrp), "Kustomization", fluxKustGrp, now)...)
	problems = append(problems, detectFluxProblems(list("HelmRelease", fluxHelmGrp), "HelmRelease", fluxHelmGrp, now)...)
	return problems
}

func gitopsProblem(now time.Time, kind, group, ns, name, severity, reason, message string, createdAt time.Time) Detection {
	var age time.Duration
	if !createdAt.IsZero() && !createdAt.After(now) {
		age = now.Sub(createdAt)
	}
	return Detection{
		Kind:              kind,
		Group:             group,
		Namespace:         ns,
		Name:              name,
		Severity:          severity,
		Reason:            reason,
		Message:           message,
		Age:               timeutil.FormatAgeShort(age),
		AgeSeconds:        int64(age.Seconds()),
		ResourceCreatedAt: createdAt,
		OnsetUnknown:      true,
	}
}

type argoGlobalProjectsEntry struct {
	rules   []gitops.ArgoGlobalProjectRule
	unknown bool
}

func loadArgoGlobalProjectsByNamespace(cache *ResourceCache, apps []*unstructured.Unstructured) map[string]argoGlobalProjectsEntry {
	if cache == nil {
		return nil
	}
	seenNS := map[string]struct{}{}
	out := map[string]argoGlobalProjectsEntry{}
	cmLister := cache.ConfigMaps()
	for _, app := range apps {
		ctrlNS, _, ok := gitops.ArgoAppProjectLocation(app)
		if !ok {
			continue
		}
		if _, done := seenNS[ctrlNS]; done {
			continue
		}
		seenNS[ctrlNS] = struct{}{}
		if cmLister == nil || !cache.IsKindReady("configmaps") || !cache.KindCoversNamespace("configmaps", ctrlNS) {
			out[ctrlNS] = argoGlobalProjectsEntry{unknown: true}
			continue
		}
		cm, err := cmLister.ConfigMaps(ctrlNS).Get("argocd-cm")
		if err != nil {
			if apierrors.IsNotFound(err) {
				out[ctrlNS] = argoGlobalProjectsEntry{}
			} else {
				out[ctrlNS] = argoGlobalProjectsEntry{unknown: true}
			}
			continue
		}
		if cm == nil || strings.TrimSpace(cm.Data["globalProjects"]) == "" {
			out[ctrlNS] = argoGlobalProjectsEntry{}
			continue
		}
		rules, parseErr := gitops.ParseArgoGlobalProjects(cm.Data)
		if parseErr != nil {
			out[ctrlNS] = argoGlobalProjectsEntry{unknown: true}
			continue
		}
		out[ctrlNS] = argoGlobalProjectsEntry{rules: rules}
	}
	return out
}

// detectArgoAppProblems skips running operations (health is still converging)
// and non-failed suspended apps (intentionally paused). Manual apps legitimately
// sit OutOfSync until an operator syncs them, so drift alone has a 24-hour gate.
// Failed operations with a message suppress only their parallel failed-attempt
// condition. Independent errors and resource warnings retain their own rows;
// Degraded health retains Argo's health message alongside error conditions.
// The latest rollback outcome is independent of the current health/drift row.
func detectArgoAppProblems(apps []*unstructured.Unstructured, tracker *argoDriftTracker, now time.Time) []Detection {
	return detectArgoAppProblemsWithProjectsAndGlobals(apps, nil, nil, tracker, now)
}

func detectArgoAppProblemsWithProjectsAndGlobals(apps []*unstructured.Unstructured, appProjects map[string]*unstructured.Unstructured, globalProjectsByNS map[string]argoGlobalProjectsEntry, tracker *argoDriftTracker, now time.Time) []Detection {
	var out []Detection
	for _, app := range apps {
		ns, name := app.GetNamespace(), app.GetName()
		createdAt := app.GetCreationTimestamp().Time
		health, _, _ := unstructured.NestedString(app.Object, "status", "health", "status")
		healthMsg, _, _ := unstructured.NestedString(app.Object, "status", "health", "message")
		sync, _, _ := unstructured.NestedString(app.Object, "status", "sync", "status")
		phase, _, _ := unstructured.NestedString(app.Object, "status", "operationState", "phase")
		opMsg, _, _ := unstructured.NestedString(app.Object, "status", "operationState", "message")
		// Argo's own per-app health message ("Deployment X has 0/3 replicas…")
		// is far more decisive than a generic string; fall back when empty.
		orMsg := func(fallback string) string {
			if strings.TrimSpace(healthMsg) != "" {
				return healthMsg
			}
			return fallback
		}

		// An automated app is expected to self-heal, so OutOfSync/Missing is a
		// real failure rather than an operator who hasn't synced a manual app yet.
		automated := gitops.ArgoAutoSyncEnabled(app)
		outOfSync := strings.EqualFold(sync, "OutOfSync")
		// Track drift continuity for every app before any gate short-circuits the
		// loop, so a suspended-then-resumed or mid-degraded app that stays
		// OutOfSync keeps one clock. Manual apps use it for the 24h stale-drift
		// warning; auto-synced apps use it to require SUSTAINED OutOfSync before a
		// stuck-drift-loop verdict, so a transient post-sync snapshot doesn't trip
		// a false critical.
		outOfSyncAt := tracker.observe(app.GetUID(), outOfSync, now)
		var outOfSyncFor time.Duration
		if !outOfSyncAt.IsZero() {
			outOfSyncFor = now.Sub(outOfSyncAt)
		}
		var manualDriftFor time.Duration
		if !automated {
			manualDriftFor = outOfSyncFor
		}

		// Running or Suspended does not resolve shared or orphaned resources.
		out = append(out, argoResourceWarningProblems(app, now)...)

		if strings.EqualFold(phase, "Running") {
			continue
		}

		operationFailed := strings.EqualFold(phase, "Failed") || strings.EqualFold(phase, "Error")
		ct, cmsg, rawCondition, transitionAt, hasTransition, hasCondition := argoErrorCondition(app, now)
		if operationFailed && (strings.TrimSpace(opMsg) != "" || !hasCondition) {
			msg, rawMsg := diagnose.CleanArgoControllerMessageWithRaw(opMsg)
			if strings.TrimSpace(msg) == "" {
				msg = "Last sync operation failed"
			}
			d := gitopsProblem(now, "Application", argoGroup, ns, name, "critical", "OperationFailed", msg, createdAt)
			if transitionAt, ok := argoOperationIssueTime(app, now); ok {
				setDetectionOnset(&d, now, transitionAt)
			}
			d.RawMessage = rawMsg
			applyArgoOperationDiagnosis(&d, app, msg)
			// The suggested fix retries the sync, which would now prune
			// everything or take over shared resources.
			hazard := argoSyncHazardAction(app)
			if hazard != "" {
				d.RemediationKind, d.RemediationTarget = "", ""
			}
			// When there's a structured remediation, that one-click fix IS the
			// next step. Otherwise (RBAC / webhook / immutable field, or an
			// unrecognized message) point the operator at the operation details
			// so every failure has a next step, not just a diagnosis.
			if d.RemediationKind == "" && d.Action == "" {
				d.Action = "Open the application's sync operation details for the full error and history."
			}
			if hazard != "" {
				d.Action += " " + hazard
				d.Hazard = hazard
			}
			out = append(out, d)
		}
		if mismatch := gitopsinsights.DetectArgoRollbackRevisionMismatch(app); mismatch != nil {
			d := gitopsProblem(now, "Application", argoGroup, ns, name, "warning", mismatch.Reason, mismatch.Message, createdAt)
			d.Fingerprint = "argo:rollback-revision-mismatch"
			d.Cause, d.Action = mismatch.Cause, mismatch.Action
			if transitionAt, ok := argoOperationIssueTime(app, now); ok {
				setDetectionOnset(&d, now, transitionAt)
			}
			out = append(out, d)
		}
		if strings.EqualFold(health, "Suspended") && !operationFailed {
			continue
		}

		if hasCondition {
			d := gitopsProblem(now, "Application", argoGroup, ns, name, "critical", ct, cmsg, createdAt)
			if hasTransition {
				setDetectionOnset(&d, now, transitionAt)
			}
			d.RawMessage = rawCondition
			d.Fingerprint = "argo-condition:" + ct
			if ct == "SyncError" {
				applyArgoOperationDiagnosis(&d, app, cmsg)
				d.Hazard = argoSyncHazardAction(app)
				if d.Hazard != "" && d.Reason == diagnose.ReasonAutoSyncBlockedEmpty && !strings.Contains(d.Action, d.Hazard) {
					d.Action += " " + d.Hazard
				}
				// A failed sync's advice is to retry, and its one-click fix syncs.
				if d.Hazard != "" && d.Reason != diagnose.ReasonAutoSyncBlockedEmpty {
					d.Action = d.Hazard
					d.RemediationKind, d.RemediationTarget = "", ""
				}
			}
			if d.RemediationKind == "" && d.Action == "" {
				d.Action = diagnose.ActionForCondition(ct)
			}
			out = append(out, d)
		}
		// Evaluate governing AppProject sync windows (including any inherited
		// argocd-cm globalProjects) before failed-operation exits so cluster
		// Issues agrees with the detail page on failed operations, manual apps,
		// and malformed windows while still deferring during Running/Terminating.
		var syncWin *gitops.SyncWindowStatus
		var localSyncWin *gitops.SyncWindowStatus
		var syncWinReads []issuesapi.EvidenceRead
		var syncWinBaseReads []issuesapi.EvidenceRead
		var syncWinStuckReads []issuesapi.EvidenceRead
		var evalSyncWinAt func(time.Time) gitops.SyncWindowStatus
		syncWinConfirmedAllowed := false
		if !strings.EqualFold(phase, "Terminating") && len(appProjects) > 0 {
			if ctrlNS, projName, ok := gitops.ArgoAppProjectLocation(app); ok {
				if proj := appProjects[ctrlNS+"/"+projName]; proj != nil {
					var inherited []*unstructured.Unstructured
					hasUnknownInherited := false
					appProjRead := issuesapi.EvidenceRead{
						Group:     argoGroup,
						Resource:  "appprojects",
						Namespace: ctrlNS,
						Verb:      "get",
						Exact:     true,
					}
					configMapRead := issuesapi.EvidenceRead{
						Group:     "",
						Resource:  "configmaps",
						Namespace: ctrlNS,
						Verb:      "get",
						Exact:     true,
					}
					reads := []issuesapi.EvidenceRead{appProjRead}
					stuckReads := []issuesapi.EvidenceRead{appProjRead}
					if entry, hasEntry := globalProjectsByNS[ctrlNS]; hasEntry {
						// Always gate historical StuckDriftLoop suppression on
						// argocd-cm read access even when entry.unknown is true
						// (e.g. malformed globalProjects YAML), so ConfigMap-denied
						// callers cannot distinguish malformed global config and
						// always match the detail page's baseline behavior.
						stuckReads = append(stuckReads, configMapRead)
						if !entry.unknown {
							reads = append(reads, configMapRead)
						}
						if entry.unknown {
							hasUnknownInherited = true
						} else if len(entry.rules) > 0 {
							inherited, hasUnknownInherited = gitops.ResolveArgoGlobalProjects(proj, entry.rules, func(gName string) *unstructured.Unstructured {
								return appProjects[ctrlNS+"/"+gName]
							})
						}
					}
					evalSyncWinAt = func(t time.Time) gitops.SyncWindowStatus {
						return gitops.EvaluateArgoSyncWindowsWithInherited(app, proj, inherited, hasUnknownInherited, t)
					}
					eval := evalSyncWinAt(now)
					if eval.Evaluated && eval.AutoAllowed && eval.InvalidWindowError == "" {
						syncWinConfirmedAllowed = true
					} else if eval.Evaluated && (!eval.AutoAllowed || eval.InvalidWindowError != "") {
						syncWin = &eval
						syncWinReads = reads
						syncWinBaseReads = reads
						syncWinStuckReads = stuckReads
						// When the local AppProject alone settles a definitive full
						// deny or invalid window without needing argocd-cm, callers
						// who can read AppProjects (but not ConfigMaps) still get
						// the local-only degraded verdict — matching the detail page
						// without leaking argocd-cm or reopening predictions.
						if len(reads) > 1 {
							local := gitops.EvaluateArgoSyncWindowsWithInherited(app, proj, nil, true, now)
							if local.Evaluated && (!local.ManualAllowed || local.InvalidWindowError != "") {
								localSyncWin = &local
								syncWinBaseReads = []issuesapi.EvidenceRead{appProjRead}
							}
						}
					}
				}
			}
		}

		// Emit SyncWindowBlocked with a local-only degraded form ONLY when the
		// local AppProject verdict independently qualifies for the same rule —
		// preventing hidden global-project errors (e.g. a malformed inherited
		// window on a Synced app) from surfacing a phantom degraded warning to
		// callers denied argocd-cm access.
		emitSyncWin := func(eligible func(*gitops.SyncWindowStatus) bool) {
			if syncWin == nil || !eligible(syncWin) {
				return
			}
			var localForDegraded *gitops.SyncWindowStatus
			if localSyncWin != nil && eligible(localSyncWin) {
				localForDegraded = localSyncWin
			}
			out = append(out, argoSyncWindowDetection(now, app, syncWin, localForDegraded, syncWinReads, false))
		}
		opFailedEligible := func(w *gitops.SyncWindowStatus) bool {
			return w.InvalidWindowError != "" || !w.ManualAllowed || automated
		}
		healthBranchEligible := func(w *gitops.SyncWindowStatus) bool {
			return w.InvalidWindowError != "" || (outOfSync && (!w.ManualAllowed || automated))
		}
		idleBranchEligible := func(w *gitops.SyncWindowStatus) bool {
			return w.InvalidWindowError != "" || (!automated && outOfSync && !w.ManualAllowed)
		}

		// A failed sync is the root cause; Degraded health after it is a
		// downstream symptom the managed resources already report. Surface an
		// active blocking sync window alongside OperationFailed (gated on
		// AppProject RBAC) so cluster Issues agrees with the detail page.
		if operationFailed {
			emitSyncWin(opFailedEligible)
			continue
		}
		if strings.EqualFold(health, "Progressing") {
			emitSyncWin(healthBranchEligible)
			continue
		}
		if strings.EqualFold(health, "Degraded") {
			dd := gitopsProblem(now, "Application", argoGroup, ns, name, "critical",
				"HealthDegraded", orMsg("Application health is Degraded (managed resources are unhealthy)"), createdAt)
			dd.Action = "Open the resource tree and inspect the unhealthy managed resource(s)."
			out = append(out, dd)
			emitSyncWin(healthBranchEligible)
			continue
		}

		if hasCondition {
			emitSyncWin(healthBranchEligible)
			continue
		}

		if strings.EqualFold(health, "Missing") && automated {
			// Auto-synced app whose managed resources are GONE is critical — the
			// declared state isn't running at all.
			dd := gitopsProblem(now, "Application", argoGroup, ns, name, "critical",
				"HealthMissing", orMsg("auto-synced Application's managed resources are missing from the cluster"), createdAt)
			baselineAction := "Sync the Application to recreate its managed resources."
			dd.Action = baselineAction
			if hazard := argoSyncHazardAction(app); hazard != "" {
				dd.Action = hazard
				dd.Hazard = hazard
			} else if syncWin != nil && healthBranchEligible(syncWin) {
				dd.Action = argoHealthMissingWindowAction(app, syncWin)
				dd.RequiredReads = syncWinReads
				baselineDegraded := &issuesapi.DegradedFinding{
					Message:          dd.Message,
					Cause:            dd.Cause,
					Action:           baselineAction,
					KeepSubjectOnset: true,
				}
				if localSyncWin != nil && healthBranchEligible(localSyncWin) && len(syncWinReads) > 1 {
					dd.Degraded = &issuesapi.DegradedFinding{
						Message:          dd.Message,
						Cause:            dd.Cause,
						Action:           argoHealthMissingWindowAction(app, localSyncWin),
						RequiredReads:    []issuesapi.EvidenceRead{syncWinReads[0]},
						KeepSubjectOnset: true,
						Degraded:         baselineDegraded,
					}
				} else {
					dd.Degraded = baselineDegraded
				}
			}
			out = append(out, dd)
			emitSyncWin(healthBranchEligible)
			continue
		}

		if outOfSync && automated {
			// Stuck-drift loop: the last sync Succeeded yet the app is still
			// OutOfSync and reconciled recently — something is mutating resources
			// after each apply (mutating webhook, sibling controller, conversion
			// webhook). Critical and distinct from ordinary drift, where the apply
			// simply hasn't run.
			postApplyDrift := isArgoStuckDriftLoop(app, now)
			var base Detection
			isStuckLoop := postApplyDrift && outOfSyncFor >= argoStuckDriftMinDuration
			if isStuckLoop {
				base = gitopsProblem(now, "Application", argoGroup, ns, name, "critical",
					"StuckDriftLoop", "Sync succeeded but the application is still OutOfSync — a controller or admission webhook is likely mutating resources after each apply.", createdAt)
				setDetectionOnset(&base, now, outOfSyncAt)
				base.Stuck = true
				base.Cause = "Auto-sync applied cleanly and reconciled recently, yet live state keeps diverging from Git. Common causes: a mutating admission webhook adds defaults Argo isn't told to ignore; a sibling controller (Karpenter, Istio, cert-manager) writes back into spec; or a conversion webhook rewrites a deprecated API schema."
				base.Action = "Open Resources to see the per-resource drift, then match it against your Git manifest, the resource's controller, and any mutating webhooks."
			} else {
				base = gitopsProblem(now, "Application", argoGroup, ns, name, "high",
					"OutOfSync", "auto-synced Application has drifted from the desired manifests", createdAt)
				if outOfSyncFor > 0 {
					setDetectionOnset(&base, now, outOfSyncAt)
				}
				base.Action = "Review the diff, then fix Git (or ignoreDifferences / the mutating controller) and refresh; check Argo events if it keeps drifting."
			}

			if syncWin != nil {
				// Only suppress StuckDriftLoop when the window plausibly explains
				// why auto-sync hasn't healed it: if Radar already observed this
				// StuckDriftLoop while auto-sync was permitted (even before a
				// newly added/edited freeze), or continuously observed OutOfSync
				// for >= argoStuckDriftMinDuration before the scheduled freeze
				// began, preserve the critical StuckDriftLoop and emit
				// SyncWindowBlocked alongside as context.
				_, confirmed := tracker.driftState(app.GetUID())
				establishedBeforeWindow := isStuckLoop && gitops.ArgoStuckLoopEstablishedBeforeWindow(
					confirmed,
					outOfSyncAt,
					now,
					argoStuckDriftMinDuration,
					evalSyncWinAt,
				)
				if !establishedBeforeWindow {
					// Authorized callers (who can read the governing AppProject) do not
					// get a false-alarm StuckDriftLoop / "fix Git" OutOfSync row — they
					// see the SyncWindowBlocked warning below instead. Callers without
					// required RBAC see the unchanged baseline row with zero leak.
					// Keep full syncWinReads on StuckDriftLoop so historical
					// evalSyncWinAt checks never leak argocd-cm to AppProject-only callers.
					base.ExpectedWhenVerified = true
					if isStuckLoop {
						base.RequiredReads = syncWinStuckReads
					} else {
						base.RequiredReads = syncWinBaseReads
					}
					base.Degraded = &issuesapi.DegradedFinding{
						Message:          base.Message,
						Cause:            base.Cause,
						Action:           base.Action,
						KeepSubjectOnset: true,
					}
				}
				out = append(out, base)
				d := argoSyncWindowDetection(now, app, syncWin, localSyncWin, syncWinReads, postApplyDrift)
				out = append(out, d)
			} else {
				// Record confirmation only after a definitive Evaluated && AutoAllowed
				// verdict AND an uninterrupted qualifying stretch of auto-sync
				// eligibility so a scan between two freezes cannot prematurely lock in
				// stuckLoopConfirmed.
				if isStuckLoop && syncWinConfirmedAllowed && gitops.ArgoStuckLoopEstablishedBeforeWindow(false, outOfSyncAt, now, argoStuckDriftMinDuration, evalSyncWinAt) {
					tracker.confirmStuckLoop(app.GetUID())
				}
				out = append(out, base)
			}
		} else {
			// Emit SyncWindowBlocked for malformed matching windows (even on Synced
			// or manual apps) and for OutOfSync manual apps blocked by a full deny.
			emitSyncWin(idleBranchEligible)
		}
		// Drift with auto-sync off can be intentional, so warn only after the
		// existing grace period rather than during review or orchestration.
		if !automated && outOfSync && manualDriftFor >= manualDriftGate {
			dd := gitopsProblem(now, "Application", argoGroup, ns, name, "warning", "OutOfSyncManual",
				fmt.Sprintf("Application has been out of sync for %s and auto-sync is not enabled", timeutil.FormatAgeShort(manualDriftFor)), createdAt)
			setDetectionOnset(&dd, now, outOfSyncAt)
			dd.Action = "Review the desired changes and sync policy before deciding whether to sync."
			isRollback := false
			if revision, _ := gitops.ArgoSuccessfulRollback(app); revision != "" {
				isRollback = true
				dd.Message = "Last rollback deployed " + revision + "; the live state differs from the desired state and auto-sync is off."
				dd.Action = "Syncing or enabling auto-sync applies the current source and can undo the rollback. Fix or revert the source before syncing again. Review Resources for later edits."
			}
			hasHazard := false
			if hazard := argoSyncHazardAction(app); hazard != "" {
				hasHazard = true
				dd.Action = hazard
				dd.Hazard = hazard
			}
			if syncWin != nil && !syncWin.ManualAllowed && !isRollback && !hasHazard {
				dd.ExpectedWhenVerified = true
				dd.RequiredReads = syncWinBaseReads
				dd.Degraded = &issuesapi.DegradedFinding{
					Message:          dd.Message,
					Cause:            dd.Cause,
					Action:           dd.Action,
					KeepSubjectOnset: true,
				}
			}
			out = append(out, dd)
		}
	}
	return out
}

func argoHealthMissingWindowAction(app *unstructured.Unstructured, win *gitops.SyncWindowStatus) string {
	if win.InvalidWindowError != "" {
		return "Fix the invalid AppProject sync window first so Argo CD can recreate the missing resources."
	}
	selfHeal, _, _ := unstructured.NestedBool(app.Object, "spec", "syncPolicy", "automated", "selfHeal")
	dryRunOp, _, _ := unstructured.NestedBool(app.Object, "status", "operationState", "operation", "sync", "dryRun")
	needsManualRecreate := !selfHeal && !dryRunOp && gitops.ArgoAppliedCurrentComparison(app)
	if !win.ManualAllowed {
		if needsManualRecreate {
			return "Syncing is blocked by an active sync window, and self-heal is off. Wait for the window to open (or ask a project admin to allow syncing), then trigger a manual sync to recreate the missing resources."
		}
		return "Syncing is blocked by an active sync window. Wait for the window to open, or ask a project admin to allow syncing so the missing resources can be recreated."
	}
	if needsManualRecreate {
		return "Self-heal is off, so Argo CD won't recreate these resources automatically when the window opens. Trigger a manual sync to recreate them."
	}
	return "Auto-sync is paused by an active sync window. Trigger a manual sync to recreate the missing resources now, or wait for the window to open."
}

func formatArgoSyncWindowDetectionCopy(app *unstructured.Unstructured, win *gitops.SyncWindowStatus, postApplyDrift bool) (msg, cause, action string) {
	proj := strings.TrimSpace(win.Project)
	if proj == "" {
		proj = "default"
	}
	if win.InvalidWindowError != "" {
		errProj := strings.TrimSpace(win.InvalidWindowProject)
		if errProj == "" {
			errProj = proj
		}
		if errProj != proj {
			msg = fmt.Sprintf("Global AppProject %q (inherited by %q) has an invalid sync window that blocks all syncs.", errProj, proj)
		} else {
			msg = fmt.Sprintf("AppProject %q has an invalid sync window that blocks all syncs.", errProj)
		}
		cause = win.InvalidWindowError
		action = fmt.Sprintf("Fix the malformed spec.syncWindows entry on AppProject %q so Argo CD can resume syncing.", errProj)
		return msg, cause, action
	}
	ownerLabel := gitopsinsights.FormatArgoSyncWindowOwnerLabel(*win)
	msg = gitopsinsights.FormatArgoSyncWindowHeadline(*win)
	if !win.ManualAllowed {
		target := "AppProject spec.syncWindows"
		if len(win.BlockingProjects) == 1 && win.BlockingProjects[0] != proj {
			target = fmt.Sprintf("global AppProject %q spec.syncWindows", win.BlockingProjects[0])
		} else if len(win.BlockingProjects) > 1 {
			target = fmt.Sprintf("AppProjects (%s) spec.syncWindows", strings.Join(win.BlockingProjects, ", "))
		}
		action = fmt.Sprintf("Wait for the sync window to open, or ask a project admin to update %s.", target)
	} else {
		action = "Wait for the sync window to open, or trigger a manual sync if an immediate rollout is needed."
	}
	if len(win.Descriptions) > 0 {
		cause = "Window note: " + strings.Join(win.Descriptions, "; ")
	} else {
		cause = fmt.Sprintf("Sync windows on %s currently restrict this Application.", ownerLabel)
	}
	if postApplyDrift {
		cause += " Live state also drifted again after the last successful sync — inspect Resources for a mutating webhook or sibling controller."
	}
	if hazard := argoSyncHazardAction(app); hazard != "" {
		action = hazard
	}
	return msg, cause, action
}

func argoSyncWindowDetection(now time.Time, app *unstructured.Unstructured, win, localWin *gitops.SyncWindowStatus, reads []issuesapi.EvidenceRead, postApplyDrift bool) Detection {
	ns, name := app.GetNamespace(), app.GetName()
	createdAt := app.GetCreationTimestamp().Time
	msg, cause, action := formatArgoSyncWindowDetectionCopy(app, win, postApplyDrift)

	// Keep OnsetUnknown=true: the Application's drift onset can predate the
	// current sync window by days, so attributing drift age to the window would
	// misreport how long the freeze has been active.
	d := gitopsProblem(now, "Application", argoGroup, ns, name, "warning", gitopsinsights.ReasonSyncWindowBlocked, msg, createdAt)
	d.Fingerprint = "argo:sync-window-blocked"
	d.Cause = cause
	d.Action = action
	d.RequiredReads = reads
	if localWin != nil && len(reads) > 1 {
		localMsg, localCause, localAction := formatArgoSyncWindowDetectionCopy(app, localWin, postApplyDrift)
		d.Degraded = &issuesapi.DegradedFinding{
			Message:       localMsg,
			Cause:         localCause,
			Action:        localAction,
			RequiredReads: []issuesapi.EvidenceRead{reads[0]},
		}
	}
	if hazard := argoSyncHazardAction(app); hazard != "" {
		d.Hazard = hazard
	}
	return d
}

func argoResourceWarningProblems(app *unstructured.Unstructured, now time.Time) []Detection {
	conditions, _, _ := unstructured.NestedSlice(app.Object, "status", "conditions")
	type warning struct {
		messages    map[string]bool
		rawMessages map[string]bool
		onset       time.Time
	}
	warnings := map[string]*warning{}
	for _, condition := range conditions {
		c, ok := condition.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := c["type"].(string)
		switch typ {
		case "SharedResourceWarning", "RepeatedResourceWarning", "OrphanedResourceWarning":
		default:
			continue
		}
		w := warnings[typ]
		if w == nil {
			w = &warning{messages: map[string]bool{}, rawMessages: map[string]bool{}}
			warnings[typ] = w
		}
		message, _ := c["message"].(string)
		message, rawMessage := diagnose.CleanArgoControllerMessageWithRaw(message)
		if message != "" {
			w.messages[message] = true
		}
		if rawMessage != "" {
			w.rawMessages[rawMessage] = true
		}
		timestamp, _ := c["lastTransitionTime"].(string)
		if at, ok := timestampAtOrBefore(now, timestamp); ok && (w.onset.IsZero() || at.Before(w.onset)) {
			w.onset = at
		}
	}
	var out []Detection
	for _, typ := range []string{"SharedResourceWarning", "RepeatedResourceWarning", "OrphanedResourceWarning"} {
		w := warnings[typ]
		if w == nil {
			continue
		}
		messages := make([]string, 0, len(w.messages))
		for message := range w.messages {
			messages = append(messages, message)
		}
		sort.Strings(messages)
		count := len(messages)
		shown := make([]string, 0, min(count, 3))
		for _, m := range messages[:min(count, 3)] {
			// Argo ends some warning messages with a period; joined as-is they read ".;".
			shown = append(shown, strings.TrimRight(m, ". "))
		}
		message := strings.Join(shown, "; ")
		switch typ {
		case "SharedResourceWarning":
			if count == 1 {
				message = "1 resource is also tracked by another Application: " + message
			} else {
				message = fmt.Sprintf("%d resources are also tracked by other Applications: %s", count, message)
			}
		case "RepeatedResourceWarning":
			if count == 1 {
				message = "1 resource is rendered more than once: " + message
			} else {
				message = fmt.Sprintf("%d resources are rendered more than once: %s", count, message)
			}
		}
		if count > len(shown) {
			message += fmt.Sprintf(" (+%d more)", count-len(shown))
		}
		if count == 0 {
			message = typ
		}
		severity, _ := diagnose.SeverityForConditionType(typ)
		d := gitopsProblem(now, "Application", argoGroup, app.GetNamespace(), app.GetName(), severity, typ, message, app.GetCreationTimestamp().Time)
		rawMessages := make([]string, 0, len(w.rawMessages))
		for raw := range w.rawMessages {
			rawMessages = append(rawMessages, raw)
		}
		sort.Strings(rawMessages)
		if len(rawMessages) > 3 {
			rawMessages = rawMessages[:3]
		}
		d.RawMessage = strings.Join(rawMessages, "; ")
		// Counts and resource messages change each comparison; the warning episode does not.
		d.Fingerprint = typ
		guidance := diagnose.ArgoConditionGuidance(typ, gitops.ArgoCLIName(app), messages)
		d.Action = guidance.Action
		d.ActionPrimary, d.ActionSecondaryTitle, d.ActionSecondary = guidance.ActionPrimary, guidance.ActionSecondaryTitle, guidance.ActionSecondary
		if typ == "SharedResourceWarning" {
			d.Hazard = argoSyncHazardAction(app)
			d.Action += " " + d.Hazard
		}
		if !w.onset.IsZero() {
			setDetectionOnset(&d, now, w.onset)
		}
		out = append(out, d)
	}
	return out
}

// argoSyncHazardAction is the guidance that replaces sync or retry advice when
// a sync would prune every managed resource or take resources over from
// another Application; empty when a sync is a plain reconcile.
func argoSyncHazardAction(app *unstructured.Unstructured) string {
	return diagnose.ArgoSyncHazardAction(gitops.ArgoSyncPrunesEverything(app), gitops.ArgoComparisonFailed(app), gitops.ArgoConditionMessages(app, "SharedResourceWarning"))
}

func applyArgoOperationDiagnosis(d *Detection, app *unstructured.Unstructured, msg string) {
	parsed := diagnose.ParseArgoOperationError(msg)
	createNamespaceSet := gitops.ArgoCreateNamespaceEnabled(app)
	parsed = diagnose.WithCreateNamespaceState(parsed, createNamespaceSet)
	if parsed.Reason != "" {
		d.Reason = parsed.Reason
	}
	if parsed.Summary != "" {
		if d.RawMessage == "" {
			d.RawMessage = d.Message
		}
		d.Message = parsed.Summary
	}
	d.Action = parsed.Action
	d.ActionPrimary = parsed.ActionPrimary
	d.ActionSecondaryTitle = parsed.ActionSecondaryTitle
	d.ActionSecondary = parsed.ActionSecondary
	if !gitops.IsInClusterDestination(app) {
		var remoteAction string
		parsed, remoteAction = diagnose.WithoutLocalRemediation(parsed, createNamespaceSet)
		if remoteAction != "" {
			d.Action = remoteAction
		}
	}
	d.Cause = parsed.Cause
	d.RemediationKind = parsed.RemediationKind
	d.RemediationTarget = parsed.RemediationTarget
	d.OperationRetryCount = parsed.RetryCount
	d.Stuck = parsed.Stuck
}

func argoOperationIssueTime(app *unstructured.Unstructured, now time.Time) (time.Time, bool) {
	if finishedAt, _, _ := unstructured.NestedString(app.Object, "status", "operationState", "finishedAt"); finishedAt != "" {
		if t, ok := timestampAtOrBefore(now, finishedAt); ok {
			return t, true
		}
	}
	if startedAt, _, _ := unstructured.NestedString(app.Object, "status", "operationState", "startedAt"); startedAt != "" {
		if t, ok := timestampAtOrBefore(now, startedAt); ok {
			return t, true
		}
	}
	return time.Time{}, false
}

func timestampAtOrBefore(now time.Time, ts string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil || t.After(now) {
		return time.Time{}, false
	}
	return t, true
}

func durationFromTimestamp(now time.Time, ts string) (time.Duration, bool) {
	t, ok := timestampAtOrBefore(now, ts)
	if !ok {
		return 0, false
	}
	return now.Sub(t), true
}

// isArgoStuckDriftLoop reports the "applied but still drifting" case: the last
// sync operation Succeeded, yet the app is still OutOfSync and reconciled
// recently. Caller has already gated on sync=OutOfSync + auto-sync on. Uses the
// same 30-minute reconciledAt window as the GitOps detail-page detector so the
// two surfaces agree on severity. An unparseable reconciledAt yields false (the
// app stays an ordinary OutOfSync row) — Argo writes RFC3339, so this is a
// shouldn't-happen guard, not a swallowed error.
func isArgoStuckDriftLoop(app *unstructured.Unstructured, now time.Time) bool {
	if dryRun, _, _ := unstructured.NestedBool(app.Object, "status", "operationState", "operation", "sync", "dryRun"); dryRun {
		return false
	}
	phase, _, _ := unstructured.NestedString(app.Object, "status", "operationState", "phase")
	if !strings.EqualFold(phase, "Succeeded") || !gitops.ArgoAppliedCurrentComparison(app) {
		return false
	}
	reconciledAt, _, _ := unstructured.NestedString(app.Object, "status", "reconciledAt")
	if reconciledAt == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, reconciledAt)
	if err != nil {
		return false
	}
	// 30-minute window mirrors the detail-page detector: long enough for a
	// slow-converging resource to settle, short enough that "stale for an hour"
	// (a different problem — controller down) doesn't trip the stuck signal.
	return now.Sub(t) <= 30*time.Minute
}

// argoErrorCondition returns the first status.conditions entry whose type names
// an error (ComparisonError / InvalidSpecError / SyncError). Argo writes these
// as {type, message} without a status field, so FindFalseCondition can't match
// them.
func argoErrorCondition(app *unstructured.Unstructured, now time.Time) (condType, message, rawMessage string, transitionAt time.Time, hasTransition bool, found bool) {
	conds, ok, _ := unstructured.NestedSlice(app.Object, "status", "conditions")
	if !ok {
		return "", "", "", time.Time{}, false, false
	}
	for _, c := range conds {
		cm, ok := c.(map[string]any)
		if !ok {
			continue
		}
		ct, _ := cm["type"].(string)
		switch ct {
		case "ComparisonError", "InvalidSpecError", "SyncError":
			msg, _ := cm["message"].(string)
			msg, rawMsg := diagnose.CleanArgoControllerMessageWithRaw(msg)
			if ct == "SyncError" {
				phase, _, _ := unstructured.NestedString(app.Object, "status", "operationState", "phase")
				opMsg, _, _ := unstructured.NestedString(app.Object, "status", "operationState", "message")
				if (strings.EqualFold(phase, "Failed") || strings.EqualFold(phase, "Error")) && diagnose.IsArgoFailedAttemptCondition(msg, opMsg) {
					continue
				}
				if diagnose.ParseArgoOperationError(msg).Reason == diagnose.ReasonAutoSyncBlockedEmpty && !gitops.ArgoEmptyRenderGuardHolds(app) {
					continue
				}
			}
			ts, _ := cm["lastTransitionTime"].(string)
			transitionAt, hasTransition := timestampAtOrBefore(now, ts)
			return ct, msg, rawMsg, transitionAt, hasTransition, true
		}
	}
	return "", "", "", time.Time{}, false, false
}

// detectFluxProblems flags Flux Kustomizations/HelmReleases whose Ready condition
// is False for a genuine (non-in-progress) reason. Unlike the broad
// conditions.IsTransientConditionReason set used for health display, this uses a
// NARROW in-progress set (conditions.IsInProgressForIssues) so genuinely-stuck
// states the health path treats as transient (ArtifactFailed, ChartNotReady) DO
// surface as issues. Skips suspended objects and stale-generation conditions
// (controller hasn't observed the current spec).
func detectFluxProblems(items []*unstructured.Unstructured, kind, group string, now time.Time) []Detection {
	var out []Detection
	for _, obj := range items {
		if suspend, ok, _ := unstructured.NestedBool(obj.Object, "spec", "suspend"); ok && suspend {
			continue
		}
		condition, ok := conditions.FindFalseConditionWithTime(obj, "Ready")
		if !ok || conditions.IsInProgressForIssues(condition.Reason) {
			continue
		}
		reason, msg := condition.Reason, condition.Message
		// status.conditions stale relative to spec → mid-reconcile, not failed.
		if gen := obj.GetGeneration(); gen > 0 {
			if observed, ok, _ := unstructured.NestedInt64(obj.Object, "status", "observedGeneration"); ok && observed > 0 && observed < gen {
				continue
			}
		}
		displayReason := reason
		if displayReason == "" {
			displayReason = "Ready=False"
		}
		// A Flux Ready=False for a genuine (non-in-progress) reason is a real
		// reconciliation failure — critical, aligning Issues with the GitOps
		// detail view instead of under-ranking it as a warning.
		p := gitopsProblem(now, kind, group, obj.GetNamespace(), obj.GetName(), "critical", displayReason, msg, obj.GetCreationTimestamp().Time)
		if condition.HasLastTransitionTime {
			setDetectionOnset(&p, now, condition.LastTransitionTime)
			timingR := IssueTimingFromConditionLTT(condition.LastTransitionTime, obj.GetCreationTimestamp().Time, "condition")
			p.IssueTiming, p.IssueTimingBasis = timingR.IssueTiming, timingR.Basis
		}
		p.Action = diagnose.ActionForFluxReason(reason)
		out = append(out, p)
	}
	return out
}

// argoControllerHealth summarizes the application-controller's pod health for
// the stale-comparison detector. visible reports whether Radar can see the
// controller pods at all — RBAC may hide them — in which case we cannot pin
// staleness on the controller and fall back to per-app rows. subject* name the
// controller workload the pods roll up to, used as the rollup issue's subject.
type argoControllerHealth struct {
	visible          bool
	ready            int
	subjectKind      string
	subjectName      string
	subjectNamespace string
	subjectCreatedAt time.Time
}

func (h argoControllerHealth) healthy() bool { return h.ready >= 1 }

// detectArgoStaleFromCache reads controller health + the reconciliation timeout
// from the typed caches, then runs the pure staleness detector over the app
// fleet. Argo only re-compares sync/drift on refresh, so a down or wedged
// application-controller silently freezes every verdict; this surfaces that.
func detectArgoStaleFromCache(cache *ResourceCache, apps []*unstructured.Unstructured, now time.Time) []Detection {
	if len(apps) == 0 {
		return nil
	}
	ctrl := argoControllerHealthFromCache(cache)
	threshold := argoStaleThreshold(cache, ctrl.subjectNamespace)
	return detectArgoStale(apps, ctrl, threshold, now)
}

// staleMajorityOnset returns when enough Applications had crossed the
// staleness threshold for the fleet-majority condition to become true.
func staleMajorityOnset(now time.Time, apps []*unstructured.Unstructured, eligibleCount int, threshold time.Duration) time.Time {
	onsets := make([]time.Time, 0, len(apps))
	for _, app := range apps {
		if reconciledAt, ok := timestampAtOrBefore(now, argoReconciledAt(app)); ok {
			onset := reconciledAt.Add(threshold)
			if !onset.After(now) {
				onsets = append(onsets, onset)
			}
		}
	}
	majorityIndex := eligibleCount / 2
	if majorityIndex >= len(onsets) {
		return time.Time{}
	}
	sort.Slice(onsets, func(i, j int) bool { return onsets[i].Before(onsets[j]) })
	return onsets[majorityIndex]
}

// detectArgoStale applies the two-level staleness verdict. Level one: if the
// controller is visible but has no Ready replica, every Application's verdict is
// frozen — one critical rollup on the controller, the individual stale apps
// being the symptom. Level two (controller healthy or hidden): a majority of a
// non-trivial fleet stale rolls up to one warning; otherwise each stale app
// gets its own warning. Pure over its inputs so the rules are unit-testable.
func detectArgoStale(apps []*unstructured.Unstructured, ctrl argoControllerHealth, threshold time.Duration, now time.Time) []Detection {
	if len(apps) == 0 {
		return nil
	}
	if ctrl.visible && !ctrl.healthy() {
		d := gitopsProblem(now, ctrl.subjectKind, argoControllerGroup(ctrl.subjectKind), ctrl.subjectNamespace, ctrl.subjectName,
			"critical", "GitOpsControllerStalled",
			fmt.Sprintf("Argo CD application-controller is not running — sync status and drift detection are frozen for %s", countApps(len(apps))), ctrl.subjectCreatedAt)
		d.Stuck = true
		d.Action = "Inspect the application-controller pods (logs, restarts, resource limits) — no Application will sync or re-compare until it is running again."
		return []Detection{d}
	}

	var eligible, stale []*unstructured.Unstructured
	for _, app := range apps {
		if !argoAppEligibleForStale(app) {
			continue
		}
		eligible = append(eligible, app)
		if since, ok := durationFromTimestamp(now, argoReconciledAt(app)); ok && since > threshold {
			stale = append(stale, app)
		}
	}
	if len(stale) == 0 {
		return nil
	}
	// A majority of a non-trivial fleet stale points at the controller, not the
	// apps — one rollup instead of a row per app (noise-storm suppression). The
	// >=3 floor keeps a tiny fleet (where one stale app is not a fleet signal)
	// on the per-app path.
	if ctrl.healthy() && len(eligible) >= 3 && len(stale)*2 > len(eligible) {
		d := gitopsProblem(now, ctrl.subjectKind, argoControllerGroup(ctrl.subjectKind), ctrl.subjectNamespace, ctrl.subjectName,
			"warning", "GitOpsComparisonsStale",
			fmt.Sprintf("%d of %d Applications have stale sync/drift comparisons — the application-controller may be overloaded or wedged", len(stale), len(eligible)), ctrl.subjectCreatedAt)
		setDetectionOnset(&d, now, staleMajorityOnset(now, stale, len(eligible), threshold))
		d.Action = "Check the application-controller for reconcile backlog or throttling; individual Applications' verdicts are older than expected."
		return []Detection{d}
	}
	out := make([]Detection, 0, len(stale))
	for _, app := range stale {
		since, _ := durationFromTimestamp(now, argoReconciledAt(app))
		d := gitopsProblem(now, "Application", argoGroup, app.GetNamespace(), app.GetName(),
			"warning", "ComparisonStale",
			fmt.Sprintf("Sync and drift status may be stale — last re-compared %s ago (the application-controller has not re-evaluated this Application recently)", timeutil.FormatAgeShort(since)), app.GetCreationTimestamp().Time)
		if reconciledAt, ok := timestampAtOrBefore(now, argoReconciledAt(app)); ok {
			setDetectionOnset(&d, now, reconciledAt.Add(threshold))
		}
		d.Action = "Refresh the Application to force a re-comparison; if it stays stale, check the application-controller health."
		out = append(out, d)
	}
	return out
}

// argoAppEligibleForStale filters to apps whose comparison age is meaningful: a
// never-reconciled app has no verdict to be stale, a terminating app is being
// torn down, and a mid-operation app is expected to lag.
func argoAppEligibleForStale(app *unstructured.Unstructured) bool {
	if app.GetDeletionTimestamp() != nil {
		return false
	}
	if strings.TrimSpace(argoReconciledAt(app)) == "" {
		return false
	}
	phase, _, _ := unstructured.NestedString(app.Object, "status", "operationState", "phase")
	return !strings.EqualFold(phase, "Running")
}

func argoReconciledAt(app *unstructured.Unstructured) string {
	v, _, _ := unstructured.NestedString(app.Object, "status", "reconciledAt")
	return v
}

func argoControllerGroup(kind string) string {
	switch kind {
	case "StatefulSet", "Deployment":
		return "apps"
	default:
		return ""
	}
}

func countApps(n int) string {
	if n == 1 {
		return "1 Application"
	}
	return fmt.Sprintf("%d Applications", n)
}

// argoControllerHealthFromCache finds the application-controller pods across ALL
// cached namespaces (the controller is not always in "argocd"), counts Ready
// replicas, and resolves the workload subject the pods belong to.
func argoControllerHealthFromCache(cache *ResourceCache) argoControllerHealth {
	if cache == nil || cache.Pods() == nil {
		return argoControllerHealth{}
	}
	pods, err := cache.Pods().List(labels.SelectorFromSet(labels.Set{argoControllerLabelKey: argoControllerLabelVal}))
	if err != nil || len(pods) == 0 {
		return argoControllerHealth{}
	}
	h := argoControllerHealth{visible: true}
	for _, p := range pods {
		if isPodReadyForProblem(p) {
			h.ready++
		}
	}
	h.subjectKind, h.subjectName, h.subjectNamespace, h.subjectCreatedAt = argoControllerSubject(cache, pods)
	return h
}

// argoControllerSubject resolves the controller workload the pods roll up to
// (StatefulSet in the standard install, Deployment via ReplicaSet in some),
// falling back to a concrete pod so the rollup issue always has a subject.
func argoControllerSubject(cache *ResourceCache, pods []*corev1.Pod) (kind, name, namespace string, createdAt time.Time) {
	for _, p := range pods {
		ref := metav1.GetControllerOf(p)
		if ref == nil {
			continue
		}
		switch ref.Kind {
		case "StatefulSet":
			if lister := cache.StatefulSets(); lister != nil {
				if sts, err := lister.StatefulSets(p.Namespace).Get(ref.Name); err == nil {
					return ref.Kind, ref.Name, p.Namespace, sts.CreationTimestamp.Time
				}
			}
			return ref.Kind, ref.Name, p.Namespace, p.CreationTimestamp.Time
		case "Deployment":
			if lister := cache.Deployments(); lister != nil {
				if dep, err := lister.Deployments(p.Namespace).Get(ref.Name); err == nil {
					return ref.Kind, ref.Name, p.Namespace, dep.CreationTimestamp.Time
				}
			}
			return ref.Kind, ref.Name, p.Namespace, p.CreationTimestamp.Time
		case "ReplicaSet":
			if dName, ok := deploymentForReplicaSet(cache, p.Namespace, ref.Name); ok {
				if lister := cache.Deployments(); lister != nil {
					if dep, err := lister.Deployments(p.Namespace).Get(dName); err == nil {
						return "Deployment", dName, p.Namespace, dep.CreationTimestamp.Time
					}
				}
				return "Deployment", dName, p.Namespace, p.CreationTimestamp.Time
			}
		}
	}
	return "Pod", pods[0].Name, pods[0].Namespace, pods[0].CreationTimestamp.Time
}

func deploymentForReplicaSet(cache *ResourceCache, namespace, rsName string) (string, bool) {
	if cache == nil || cache.ReplicaSets() == nil {
		return "", false
	}
	rs, err := cache.ReplicaSets().ReplicaSets(namespace).Get(rsName)
	if err != nil || rs == nil {
		return "", false
	}
	if ref := metav1.GetControllerOf(rs); ref != nil && ref.Kind == "Deployment" {
		return ref.Name, true
	}
	return "", false
}

// argoStaleThreshold is max(argoStaleFloor, 10× argocd-cm's
// timeout.reconciliation) — 10× the re-compare period tolerates a few missed
// cycles before calling a verdict stale. Unreadable/absent config → the floor.
func argoStaleThreshold(cache *ResourceCache, controllerNamespace string) time.Duration {
	if cache == nil || controllerNamespace == "" || cache.ConfigMaps() == nil {
		return argoStaleFloor
	}
	cm, err := cache.ConfigMaps().ConfigMaps(controllerNamespace).Get("argocd-cm")
	if err != nil || cm == nil {
		return argoStaleFloor
	}
	return argoStaleThresholdFromValue(cm.Data["timeout.reconciliation"])
}

func argoStaleThresholdFromValue(raw string) time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || d <= 0 {
		return argoStaleFloor
	}
	if scaled := 10 * d; scaled > argoStaleFloor {
		return scaled
	}
	return argoStaleFloor
}
