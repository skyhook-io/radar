package insights

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/gitops"
	gitopstree "github.com/skyhook-io/radar/pkg/gitops/tree"
)

func wavedFailedApp(op map[string]any, syncRev string, resources []any, syncResults []any) *unstructured.Unstructured {
	src := map[string]any{"repoURL": "https://example.test/repo", "path": "app", "targetRevision": "main"}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata":   map[string]any{"namespace": "argocd", "name": "shop"},
		"spec": map[string]any{
			"source":      src,
			"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "shop"},
		},
		"status": map[string]any{
			"sync": map[string]any{
				"status":     "OutOfSync",
				"revision":   syncRev,
				"comparedTo": map[string]any{"source": src},
			},
			"resources": resources,
			"operationState": map[string]any{
				"phase":     "Failed",
				"message":   "one or more synchronization tasks completed unsuccessfully",
				"operation": map[string]any{"sync": op},
				"syncResult": map[string]any{
					"revision":  "rev-a",
					"source":    src,
					"resources": syncResults,
				},
			},
		},
	}}
}

func TestWaveGatingDetectsWave0FailureBlockingWave1(t *testing.T) {
	// Real Argo CD omits syncWave on wave-0 entries (json:"syncWave,omitempty").
	resources := []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "OutOfSync"},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync", "syncWave": int64(1)},
		map[string]any{"group": "", "kind": "Service", "namespace": "shop", "name": "api", "status": "OutOfSync", "syncWave": float64(2)},
	}
	syncResults := []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "SyncFailed", "syncPhase": "Sync", "message": "immutable field"},
	}
	app := wavedFailedApp(map[string]any{"prune": false}, "rev-a", resources, syncResults)
	tree := &gitopstree.ResourceTree{
		Nodes: []gitopstree.Node{
			{ID: "root", Role: gitopstree.RoleRoot, Ref: gitopstree.ResourceRef{Group: "argoproj.io", Kind: "Application", Namespace: "argocd", Name: "shop"}},
			{ID: "db", Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "db"}},
			{ID: "api", Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "api"}, Data: map[string]any{"syncWave": "1"}},
			{ID: "svc", Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "", Kind: "Service", Namespace: "shop", Name: "api"}, Data: map[string]any{"syncWave": "2"}},
			// Generated Pod must NOT be marked BlockedBy or counted as waiting.
			{ID: "pod", Role: gitopstree.RoleGenerated, Ref: gitopstree.ResourceRef{Group: "", Kind: "Pod", Namespace: "shop", Name: "api-abc"}},
		},
	}

	got := Build(app, tree, nil)
	var waveIssue *Issue
	for i := range got.Issues {
		if got.Issues[i].Reason == ReasonSyncWaveBlocked {
			waveIssue = &got.Issues[i]
			break
		}
	}
	if waveIssue == nil {
		t.Fatalf("expected SyncWaveBlocked issue, got %+v", got.Issues)
	}
	if !strings.Contains(waveIssue.Message, "Waves 1–2 (2 resources)") || !strings.Contains(waveIssue.Message, "Deployment db in wave 0") {
		t.Fatalf("unexpected message: %q", waveIssue.Message)
	}
	if len(waveIssue.Refs) != 1 || waveIssue.Refs[0].Name != "db" {
		t.Fatalf("Refs must contain only blocker db, got %+v", waveIssue.Refs)
	}

	blockedCount := 0
	for _, p := range got.Plan {
		if p.Ref.Kind == "Pod" && len(p.BlockedBy) > 0 {
			t.Fatalf("generated Pod should never be marked BlockedBy: %+v", p)
		}
		if len(p.BlockedBy) > 0 {
			blockedCount++
			if p.BlockedBy[0].Name != "db" {
				t.Fatalf("unexpected blocker on %+v", p)
			}
		}
	}
	if blockedCount != 2 {
		t.Fatalf("expected 2 blocked declared plan items, got %d", blockedCount)
	}
}

func TestWaveGatingDetectsPreSyncHookFailure(t *testing.T) {
	resources := []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync"},
	}
	syncResults := []any{
		map[string]any{"group": "batch", "kind": "Job", "namespace": "shop", "name": "db-migrate", "status": "Synced", "hookType": "PreSync", "hookPhase": "Failed", "syncPhase": "PreSync"},
	}
	app := wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults)
	tree := &gitopstree.ResourceTree{
		Nodes: []gitopstree.Node{
			{ID: "api", Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "api"}},
		},
	}
	got := Build(app, tree, nil)
	var waveIssue *Issue
	for i := range got.Issues {
		if got.Issues[i].Reason == "SyncWaveBlocked" {
			waveIssue = &got.Issues[i]
		}
	}
	if waveIssue == nil || waveIssue.Message != "1 resource did not run after PreSync Job db-migrate failed." {
		t.Fatalf("expected clean PreSync wave-blocked message without nested parens, got %+v", got.Issues)
	}
}

func TestWaveGatingDetectsFailedSyncPhaseHookWithPersistedWave(t *testing.T) {
	resources := []any{
		map[string]any{"group": "batch", "kind": "Job", "namespace": "shop", "name": "db-migrate", "hook": true, "syncWave": int64(-1)},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync"},
	}
	syncResults := []any{
		map[string]any{"group": "batch", "kind": "Job", "namespace": "shop", "name": "db-migrate", "hookType": "Sync", "hookPhase": "Failed", "syncPhase": "Sync"},
	}
	app := wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults)
	g := detectArgoWaveGating(app)
	if g == nil || len(g.blockers) != 1 || g.blockers[0].Name != "db-migrate" || g.meta.wave != -1 || !g.waitingKeys[healthRefKey("apps", "Deployment", "shop", "api")] {
		t.Fatalf("expected failed Sync-phase hook at wave -1 to gate omitted wave-0 Deployment, got %+v", g)
	}
	if !g.meta.blockerHooks[g.blockers[0]] {
		t.Fatalf("expected failed Sync-phase hook to be tagged in blockerHooks, got %+v", g.meta.blockerHooks)
	}
	plan := []PlanItem{{Ref: Ref{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "api"}, Wave: 0, WaveSet: true, BlockedBy: g.blockers}}
	issue := g.buildIssue(plan, "")
	if len(issue.HookRefs) != 1 || issue.HookRefs[0].Name != "db-migrate" {
		t.Fatalf("expected HookRefs to include failed Sync-phase hook db-migrate, got %+v", issue.HookRefs)
	}
	rebuilt, keep := ReconcileWaveBlockedIssue(issue, issue.Refs, plan)
	if !keep || len(rebuilt.HookRefs) != 1 || rebuilt.HookRefs[0].Name != "db-migrate" {
		t.Fatalf("expected ReconcileWaveBlockedIssue to preserve HookRefs for authorized blocker, got keep=%v %+v", keep, rebuilt.HookRefs)
	}
}

func TestWaveGatingExcludesAlreadySyncedLaterWaveResources(t *testing.T) {
	resources := []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "OutOfSync"},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "Synced", "syncWave": int64(1)},
	}
	syncResults := []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "SyncFailed", "syncPhase": "Sync"},
	}
	// Even without ApplyOutOfSyncOnly=true, an already-Synced later-wave resource
	// already matches Git and must not be reported as blocked.
	app := wavedFailedApp(map[string]any{"prune": false}, "rev-a", resources, syncResults)
	if g := detectArgoWaveGating(app); g != nil {
		t.Fatalf("already-Synced later-wave resource must not trigger SyncWaveBlocked, got %+v", g)
	}
}

func TestWaveGatingSkipsPromotedNamespaceEffectiveWaveAttribution(t *testing.T) {
	resources := []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync"},
		map[string]any{"group": "", "kind": "Namespace", "name": "shop", "status": "OutOfSync", "syncWave": int64(2)},
		map[string]any{"group": "", "kind": "Service", "namespace": "shop", "name": "web", "status": "OutOfSync", "syncWave": int64(3)},
	}
	syncResults := []any{
		map[string]any{"group": "", "kind": "Namespace", "name": "shop", "status": "SyncFailed", "syncPhase": "Sync"},
	}
	app := wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults)
	if g := detectArgoWaveGating(app); g != nil {
		t.Fatalf("promoted Namespace at declared wave 2 ahead of unrun wave 0 should not misattribute wave 2, got %+v", g)
	}
}

func TestWaveGatingDetectsHealthDegradedSyncWaveBlocker(t *testing.T) {
	// In Argo CD multi-step syncs (gitops-engine sync_context.go), a resource
	// that applied (status: Synced) but became Degraded during health wait gets
	// hookPhase: Failed on its syncResult entry and stops later waves.
	resources := []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "Synced", "syncWave": int64(0), "health": map[string]any{"status": "Degraded"}},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync", "syncWave": int64(1)},
	}
	syncResults := []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "Synced", "hookPhase": "Failed", "syncPhase": "Sync", "message": "ProgressDeadlineExceeded"},
	}
	app := wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults)
	g := detectArgoWaveGating(app)
	if g == nil || len(g.blockers) != 1 || g.blockers[0].Name != "db" || !g.waitingKeys[healthRefKey("apps", "Deployment", "shop", "api")] {
		t.Fatalf("expected Synced+hookPhase=Failed wave 0 resource to gate wave 1, got %+v", g)
	}
}

func TestWaveGatingNegativeCases(t *testing.T) {
	resources := []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "OutOfSync", "syncWave": int64(0)},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync", "syncWave": int64(1)},
	}
	syncResults := []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "SyncFailed", "syncPhase": "Sync"},
	}

	t.Run("stale failed attempt for older revision does not attribute wave block", func(t *testing.T) {
		app := wavedFailedApp(map[string]any{}, "rev-b", resources, syncResults)
		if g := detectArgoWaveGating(app); g != nil {
			t.Fatalf("expected nil for stale revision attempt, got %+v", g)
		}
	})

	t.Run("dry-run failure does not attribute wave block", func(t *testing.T) {
		app := wavedFailedApp(map[string]any{"dryRun": true}, "rev-a", resources, syncResults)
		if g := detectArgoWaveGating(app); g != nil {
			t.Fatalf("expected nil for dry-run failure, got %+v", g)
		}
	})

	t.Run("running progressing rollout does not emit wave block", func(t *testing.T) {
		app := wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults)
		_ = unstructured.SetNestedField(app.Object, "Running", "status", "operationState", "phase")
		if g := detectArgoWaveGating(app); g != nil {
			t.Fatalf("expected nil during Running rollout, got %+v", g)
		}
	})

	t.Run("selective sync targeting only wave 0 does not mark wave 1 blocked", func(t *testing.T) {
		op := map[string]any{
			"resources": []any{
				map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db"},
			},
		}
		app := wavedFailedApp(op, "rev-a", resources, syncResults)
		if g := detectArgoWaveGating(app); g != nil {
			t.Fatalf("expected nil when wave 1 was excluded by selective sync, got %+v", g)
		}
	})

	t.Run("selective sync omitting namespace matches namespaced wave 1 waiter", func(t *testing.T) {
		op := map[string]any{
			"resources": []any{
				map[string]any{"group": "apps", "kind": "Deployment", "name": "db"},
				map[string]any{"group": "apps", "kind": "Deployment", "name": "api"},
			},
		}
		app := wavedFailedApp(op, "rev-a", resources, syncResults)
		g := detectArgoWaveGating(app)
		if g == nil || !g.waitingKeys[healthRefKey("apps", "Deployment", "shop", "api")] {
			t.Fatalf("expected omitted-namespace selective sync to match shop/api, got %+v", g)
		}
	})

	t.Run("ApplyOutOfSyncOnly skips already Synced wave 1 resource", func(t *testing.T) {
		syncedWave1 := []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "OutOfSync", "syncWave": int64(0)},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "Synced", "syncWave": int64(1)},
		}
		op := map[string]any{"syncOptions": []any{"ApplyOutOfSyncOnly=true"}}
		app := wavedFailedApp(op, "rev-a", syncedWave1, syncResults)
		if g := detectArgoWaveGating(app); g != nil {
			t.Fatalf("expected nil when wave 1 is Synced with ApplyOutOfSyncOnly, got %+v", g)
		}
	})

	t.Run("requiresPruning skipped when operation prune is false", func(t *testing.T) {
		pruneWave1 := []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "OutOfSync", "syncWave": int64(0)},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "old", "status": "OutOfSync", "syncWave": int64(1), "requiresPruning": true},
		}
		app := wavedFailedApp(map[string]any{"prune": false}, "rev-a", pruneWave1, syncResults)
		if g := detectArgoWaveGating(app); g != nil {
			t.Fatalf("expected nil for requiresPruning resource when prune=false, got %+v", g)
		}
	})

	t.Run("Sync hook not in status.resources does not fabricate wave 0", func(t *testing.T) {
		hookResult := []any{
			map[string]any{"group": "batch", "kind": "Job", "namespace": "shop", "name": "sync-hook", "hookType": "Sync", "hookPhase": "Failed", "syncPhase": "Sync"},
		}
		app := wavedFailedApp(map[string]any{}, "rev-a", resources, hookResult)
		if g := detectArgoWaveGating(app); g != nil {
			t.Fatalf("expected nil for unlisted Sync hook with unknown wave, got %+v", g)
		}
	})

	t.Run("preflight automatic dry-run failure does not attribute wave block", func(t *testing.T) {
		app := wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults)
		_ = unstructured.SetNestedField(app.Object, "one or more objects failed to apply (dry run)", "status", "operationState", "message")
		if g := detectArgoWaveGating(app); g != nil {
			t.Fatalf("expected nil on preflight dry-run failure, got %+v", g)
		}
	})

	t.Run("preflight invalid-tasks validation failure does not attribute wave block", func(t *testing.T) {
		app := wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults)
		_ = unstructured.SetNestedField(app.Object, "one or more synchronization tasks are not valid: cluster unreachable", "status", "operationState", "message")
		if g := detectArgoWaveGating(app); g != nil {
			t.Fatalf("expected nil on preflight invalid-tasks failure, got %+v", g)
		}
	})

	t.Run("requiresPruning resource excluded even when prune is true (reverse/PruneLast order)", func(t *testing.T) {
		pruneResources := []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "OutOfSync", "syncWave": int64(0), "requiresPruning": true},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync", "syncWave": int64(1)},
		}
		app := wavedFailedApp(map[string]any{"prune": true}, "rev-a", pruneResources, syncResults)
		if g := detectArgoWaveGating(app); g != nil {
			t.Fatalf("expected nil when failed task is requiresPruning, got %+v", g)
		}
		pruneWaiter := []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "OutOfSync", "syncWave": int64(0)},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "old", "status": "OutOfSync", "syncWave": int64(1), "requiresPruning": true},
		}
		app2 := wavedFailedApp(map[string]any{"prune": true}, "rev-a", pruneWaiter, syncResults)
		if g := detectArgoWaveGating(app2); g != nil {
			t.Fatalf("expected nil when only unrun later-wave resource is requiresPruning, got %+v", g)
		}
	})

	t.Run("later wave already executed in syncResult proves wave 0 did not halt sync", func(t *testing.T) {
		threeWaves := []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "OutOfSync", "syncWave": int64(0)},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync", "syncWave": int64(1)},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "web", "status": "OutOfSync", "syncWave": int64(2)},
		}
		resultsWithWave2 := []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "SyncFailed", "syncPhase": "Sync"},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "web", "status": "Synced", "syncPhase": "Sync"},
		}
		app := wavedFailedApp(map[string]any{}, "rev-a", threeWaves, resultsWithWave2)
		if g := detectArgoWaveGating(app); g != nil {
			t.Fatalf("expected nil when wave 2 already ran, got %+v", g)
		}
	})

	t.Run("skipped resource with empty sync status (hook: Skip) does not count as waiting", func(t *testing.T) {
		skippedWave1 := []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "OutOfSync", "syncWave": int64(0)},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "skipped-only", "syncWave": int64(1)},
		}
		app := wavedFailedApp(map[string]any{}, "rev-a", skippedWave1, syncResults)
		if g := detectArgoWaveGating(app); g != nil {
			t.Fatalf("expected nil when only later-wave resource has empty sync status (hook: Skip), got %+v", g)
		}
	})

	t.Run("manually terminated operation does not attribute causal wave blocker", func(t *testing.T) {
		preSyncRes := []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync"},
		}
		terminatedHook := []any{
			map[string]any{"group": "batch", "kind": "Job", "namespace": "shop", "name": "db-migrate", "hookType": "PreSync", "hookPhase": "Failed", "syncPhase": "PreSync", "message": "Terminated"},
		}
		app := wavedFailedApp(map[string]any{}, "rev-a", preSyncRes, terminatedHook)
		_ = unstructured.SetNestedField(app.Object, "Operation terminated", "status", "operationState", "message")
		if g := detectArgoWaveGating(app); g != nil {
			t.Fatalf("expected nil for manually terminated operation, got %+v", g)
		}
		// Even with a generic operation message, an interrupted hook with message "Terminated" is not a causal blocker.
		app2 := wavedFailedApp(map[string]any{}, "rev-a", preSyncRes, terminatedHook)
		if g := detectArgoWaveGating(app2); g != nil {
			t.Fatalf("expected nil when only failed task was terminated, got %+v", g)
		}
		// Failed hook cleanup during termination ("Operation termination had errors") is also not a causal blocker.
		cleanupErrHook := []any{
			map[string]any{"group": "batch", "kind": "Job", "namespace": "shop", "name": "db-migrate", "hookType": "PreSync", "hookPhase": "Error", "syncPhase": "PreSync", "message": "failed to delete hook"},
		}
		app3 := wavedFailedApp(map[string]any{}, "rev-a", preSyncRes, cleanupErrHook)
		_ = unstructured.SetNestedField(app3.Object, "Operation termination had errors", "status", "operationState", "message")
		if g := detectArgoWaveGating(app3); g != nil {
			t.Fatalf("expected nil for 'Operation termination had errors', got %+v", g)
		}
	})

	t.Run("Sync hook in status.resources with omitted syncWave (e.g. generateName) does not fabricate wave 0", func(t *testing.T) {
		hookRes := []any{
			map[string]any{"group": "batch", "kind": "Job", "namespace": "shop", "name": "db-migrate-x7k2p", "hook": true},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync", "syncWave": int64(1)},
		}
		hookResult := []any{
			map[string]any{"group": "batch", "kind": "Job", "namespace": "shop", "name": "db-migrate-x7k2p", "hookType": "Sync", "hookPhase": "Failed", "syncPhase": "Sync"},
		}
		app := wavedFailedApp(map[string]any{}, "rev-a", hookRes, hookResult)
		if g := detectArgoWaveGating(app); g != nil {
			t.Fatalf("expected nil for Sync hook with omitted syncWave, got %+v", g)
		}
	})

	t.Run("non-finite and out-of-range syncWave values are rejected consistently", func(t *testing.T) {
		for _, bad := range []any{math.Inf(1), math.NaN(), int64(math.MaxInt32) + 1, "2147483648", "-2147483649"} {
			if _, ok := gitops.ParseArgoSyncWave(bad); ok {
				t.Fatalf("expected %T(%v) syncWave to be rejected", bad, bad)
			}
		}
	})
}

func TestWaveGatingClusterScopedDestinationNamespaceNormalization(t *testing.T) {
	// Built-in cluster-scoped ClusterRole and custom cluster-scoped ClusterIssuer
	// have empty namespace in status.resources[], while Argo's syncResult assigns
	// the Application's destination namespace.
	t.Run("failed ClusterRole in wave -1 carrying destination namespace gates wave 0", func(t *testing.T) {
		resources := []any{
			map[string]any{"group": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "app-role", "status": "OutOfSync", "syncWave": int64(-1)},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync"},
		}
		syncResults := []any{
			map[string]any{"group": "rbac.authorization.k8s.io", "kind": "ClusterRole", "namespace": "shop", "name": "app-role", "status": "SyncFailed", "syncPhase": "Sync"},
		}
		g := detectArgoWaveGating(wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults))
		if g == nil || len(g.blockers) != 1 || g.blockers[0].Name != "app-role" || g.blockers[0].Namespace != "" || g.meta.wave != -1 {
			t.Fatalf("expected normalized cluster-scoped blocker app-role in wave -1, got %+v", g)
		}
		if !g.waitingKeys[healthRefKey("apps", "Deployment", "shop", "api")] {
			t.Fatalf("expected Deployment/api waiting, got %+v", g.waitingKeys)
		}
	})

	t.Run("failed cluster-scoped CRD in wave -1 carrying destination namespace gates wave 0", func(t *testing.T) {
		resources := []any{
			map[string]any{"group": "cert-manager.io", "kind": "ClusterIssuer", "name": "prod-ca", "status": "OutOfSync", "syncWave": int64(-1)},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync"},
		}
		syncResults := []any{
			map[string]any{"group": "cert-manager.io", "kind": "ClusterIssuer", "namespace": "shop", "name": "prod-ca", "status": "SyncFailed", "syncPhase": "Sync"},
		}
		g := detectArgoWaveGating(wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults))
		if g == nil || len(g.blockers) != 1 || g.blockers[0].Name != "prod-ca" || g.blockers[0].Namespace != "" || g.meta.wave != -1 {
			t.Fatalf("expected normalized custom cluster-scoped blocker prod-ca in wave -1, got %+v", g)
		}
	})

	t.Run("executed cluster-scoped resource in later wave carrying destination namespace stops false gating", func(t *testing.T) {
		resources := []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "OutOfSync", "syncWave": int64(0)},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync", "syncWave": int64(1)},
			map[string]any{"group": "cert-manager.io", "kind": "ClusterIssuer", "name": "prod-ca", "status": "Synced", "syncWave": int64(2)},
		}
		syncResults := []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "SyncFailed", "syncPhase": "Sync"},
			map[string]any{"group": "cert-manager.io", "kind": "ClusterIssuer", "namespace": "shop", "name": "prod-ca", "status": "Synced", "syncPhase": "Sync"},
		}
		if g := detectArgoWaveGating(wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults)); g != nil {
			t.Fatalf("executed wave-2 cluster-scoped resource must prove wave 0 did not halt progression, got %+v", g)
		}
	})
}

func TestWaveGatingPromotedDependencyPhases(t *testing.T) {
	t.Run("Namespace promoted into PreSync and already synced is not counted as waiting", func(t *testing.T) {
		resources := []any{
			map[string]any{"group": "", "kind": "Namespace", "name": "shop", "status": "Synced"},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync"},
		}
		syncResults := []any{
			map[string]any{"group": "", "kind": "Namespace", "namespace": "shop", "name": "shop", "status": "Synced", "syncPhase": "PreSync"},
			map[string]any{"group": "batch", "kind": "Job", "namespace": "shop", "name": "db-migrate", "hookType": "PreSync", "hookPhase": "Failed", "syncPhase": "PreSync"},
		}
		g := detectArgoWaveGating(wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults))
		if g == nil {
			t.Fatal("expected PreSync wave gating result")
		}
		if g.waitingKeys[healthRefKey("", "Namespace", "", "shop")] {
			t.Fatalf("already-executed promoted Namespace must not be marked waiting: %+v", g.waitingKeys)
		}
		if !g.waitingKeys[healthRefKey("apps", "Deployment", "shop", "api")] || len(g.waitingKeys) != 1 {
			t.Fatalf("expected only Deployment/api waiting, got %+v", g.waitingKeys)
		}
	})

	t.Run("promoted Namespace failing in PreSync does not mark itself waiting", func(t *testing.T) {
		resources := []any{
			map[string]any{"group": "", "kind": "Namespace", "name": "shop", "status": "OutOfSync"},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync"},
		}
		syncResults := []any{
			map[string]any{"group": "", "kind": "Namespace", "namespace": "shop", "name": "shop", "status": "SyncFailed", "syncPhase": "PreSync"},
		}
		g := detectArgoWaveGating(wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults))
		if g == nil || g.waitingKeys[healthRefKey("", "Namespace", "", "shop")] || !g.waitingKeys[healthRefKey("apps", "Deployment", "shop", "api")] {
			t.Fatalf("expected Namespace/shop to gate api without self-blocking, got %+v", g)
		}
	})

	t.Run("promoted Namespace at declared wave 2 succeeding ahead of wave 0 failure does not hide wave 1 block", func(t *testing.T) {
		resources := []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "OutOfSync", "syncWave": int64(0)},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync", "syncWave": int64(1)},
			map[string]any{"group": "", "kind": "Namespace", "name": "shop", "status": "Synced", "syncWave": int64(2)},
		}
		syncResults := []any{
			map[string]any{"group": "", "kind": "Namespace", "name": "shop", "status": "Synced", "syncPhase": "Sync"},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "SyncFailed", "syncPhase": "Sync"},
		}
		g := detectArgoWaveGating(wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults))
		if g == nil || !g.waitingKeys[healthRefKey("apps", "Deployment", "shop", "api")] {
			t.Fatalf("promoted Namespace at declared wave 2 must not hide wave 0 -> wave 1 block, got %+v", g)
		}
	})
}

func TestWaveGatingExcludesDryRunFailureFromMixedBlockers(t *testing.T) {
	resources := []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "dry-only", "status": "OutOfSync", "syncWave": int64(-1)},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "OutOfSync", "syncWave": int64(0)},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync", "syncWave": int64(1)},
	}
	syncResults := []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "dry-only", "status": "SyncFailed", "syncPhase": "Sync", "message": "failed (dry run)"},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "SyncFailed", "syncPhase": "Sync", "message": "immutable field"},
	}
	g := detectArgoWaveGating(wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults))
	if g == nil || len(g.blockers) != 1 || g.blockers[0].Name != "db" || g.meta.wave != 0 {
		t.Fatalf("expected only real non-dry-run blocker db in wave 0, got %+v", g)
	}
}

func TestWaveGatingPlanUsesDeclaredWaveOverStaleLiveAnnotation(t *testing.T) {
	// Live api still has old annotation sync-wave="2", while Git removed the
	// annotation so status.resources[] omits syncWave (desired wave 0).
	resources := []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "OutOfSync", "syncWave": int64(-1)},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync"},
	}
	syncResults := []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "db", "status": "SyncFailed", "syncPhase": "Sync"},
	}
	tree := &gitopstree.ResourceTree{
		Nodes: []gitopstree.Node{
			{ID: "db", Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "db"}, Data: map[string]any{"syncWave": "-1"}},
			{ID: "api", Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "api"}, Data: map[string]any{"syncWave": "2"}},
		},
	}
	got := Build(wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults), tree, nil)
	for _, p := range got.Plan {
		if p.Ref.Name == "api" {
			if p.Wave != 0 || p.WaveSet {
				t.Fatalf("expected api plan item to use declared wave 0 (not stale live wave 2), got %+v", p)
			}
			if len(p.BlockedBy) != 1 || p.BlockedBy[0].Name != "db" {
				t.Fatalf("expected api blocked by db, got %+v", p)
			}
		}
	}
	for _, issue := range got.Issues {
		if issue.Reason == ReasonSyncWaveBlocked {
			if !strings.Contains(issue.Message, "Wave 0 (1 resource)") || strings.Contains(issue.Message, "Wave 2") {
				t.Fatalf("issue leaked stale live wave 2 instead of declared wave 0: %q", issue.Message)
			}
			return
		}
	}
	t.Fatalf("expected SyncWaveBlocked issue, got %+v", got.Issues)
}

func TestWaveGatingPromotedCheckRespectsSelectiveSyncEligibility(t *testing.T) {
	// Selective sync targets only wave-0 CRD and wave-1 Widget; an unselected
	// wave -1 Deployment must not look like an unrun lower-wave dependency that
	// invalidates the CRD's declared wave 0.
	resources := []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "unselected-neg1", "status": "OutOfSync", "syncWave": int64(-1)},
		map[string]any{"group": "apiextensions.k8s.io", "kind": "CustomResourceDefinition", "name": "widgets.example.io", "status": "OutOfSync", "syncWave": int64(0)},
		map[string]any{"group": "example.io", "kind": "Widget", "namespace": "shop", "name": "w1", "status": "OutOfSync", "syncWave": int64(1)},
	}
	syncResults := []any{
		map[string]any{"group": "apiextensions.k8s.io", "kind": "CustomResourceDefinition", "namespace": "shop", "name": "widgets.example.io", "status": "SyncFailed", "syncPhase": "Sync"},
	}
	op := map[string]any{
		"resources": []any{
			map[string]any{"group": "apiextensions.k8s.io", "kind": "CustomResourceDefinition", "name": "widgets.example.io"},
			map[string]any{"group": "example.io", "kind": "Widget", "namespace": "shop", "name": "w1"},
		},
	}
	g := detectArgoWaveGating(wavedFailedApp(op, "rev-a", resources, syncResults))
	if g == nil || len(g.blockers) != 1 || g.blockers[0].Name != "widgets.example.io" || !g.waitingKeys[healthRefKey("example.io", "Widget", "shop", "w1")] {
		t.Fatalf("expected selective-sync wave-0 CRD to gate wave-1 Widget despite unselected wave -1 Deployment, got %+v", g)
	}
}

func TestWaveGatingPlanPopulatesHookPhaseFromSyncResultWithoutLiveAnnotations(t *testing.T) {
	// Remote or unenriched hooks appear in status.resources[] with boolean hook:true
	// and no syncPhase or live annotations. PlanItem.Phase must inherit syncPhase
	// from the current comparison's syncResult so PreSync hooks stay separate from
	// Sync Wave 0 headers.
	resources := []any{
		map[string]any{"group": "batch", "kind": "Job", "namespace": "shop", "name": "db-migrate", "hook": true},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync"},
	}
	syncResults := []any{
		map[string]any{"group": "batch", "kind": "Job", "namespace": "shop", "name": "db-migrate", "hookType": "PreSync", "hookPhase": "Failed", "syncPhase": "PreSync"},
	}
	tree := &gitopstree.ResourceTree{
		RemoteDestination: true,
		Nodes: []gitopstree.Node{
			{ID: "hook", Role: gitopstree.RoleDeclared, Remote: true, Ref: gitopstree.ResourceRef{Group: "batch", Kind: "Job", Namespace: "shop", Name: "db-migrate"}},
			{ID: "api", Role: gitopstree.RoleDeclared, Remote: true, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "api"}},
		},
	}
	got := Build(wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults), tree, nil)
	for _, p := range got.Plan {
		if p.Ref.Name == "db-migrate" {
			if p.Phase != "PreSync" {
				t.Fatalf("expected remote PreSync hook PlanItem.Phase = PreSync, got %+v", p)
			}
			return
		}
	}
	t.Fatalf("expected db-migrate plan item, got %+v", got.Plan)
}

func TestReconcileWaveBlockedIssueZeroLeak(t *testing.T) {
	blockerA := Ref{Group: "apps", Kind: "Deployment", Namespace: "secret-ns", Name: "secret-db"}
	blockerB := Ref{Group: "apps", Kind: "Deployment", Namespace: "public", Name: "public-db"}
	waiting := []PlanItem{
		{Ref: Ref{Group: "apps", Kind: "Deployment", Namespace: "public", Name: "api"}, Wave: 1, WaveSet: true, BlockedBy: []Ref{blockerB}},
		{Ref: Ref{Group: "apps", Kind: "Deployment", Namespace: "secret-ns", Name: "hidden"}, Wave: 2, WaveSet: true, BlockedBy: []Ref{blockerB}},
	}
	orig := formatWaveBlockedIssue([]Ref{blockerA, blockerB}, waveBlockerMeta{phase: "Sync", wave: 0}, waiting, "")

	// Dropping one blocker drops the entire issue AND clears BlockedBy across visiblePlan.
	planCopy := append([]PlanItem(nil), waiting[:1]...)
	if _, keep := ReconcileWaveBlockedIssue(orig, []Ref{blockerB}, planCopy); keep {
		t.Fatal("expected issue dropped when any blocker ref was filtered by RBAC")
	}
	if len(planCopy[0].BlockedBy) != 0 {
		t.Fatalf("expected ReconcileWaveBlockedIssue to clear Plan.BlockedBy when dropped, got %+v", planCopy[0].BlockedBy)
	}

	// Forged equal-length keptRefs slice with unrelated ref must also fail closed.
	forged := []Ref{blockerB, {Group: "apps", Kind: "Deployment", Namespace: "public", Name: "unrelated"}}
	planCopy2 := append([]PlanItem(nil), waiting[:1]...)
	if _, keep := ReconcileWaveBlockedIssue(orig, forged, planCopy2); keep || len(planCopy2[0].BlockedBy) != 0 {
		t.Fatalf("expected forged keptRefs slice to fail closed, keep=%v blockedBy=%+v", keep, planCopy2[0].BlockedBy)
	}

	// JSON round-trip strips unexported waveBlocker metadata: must fail CLOSED, never open!
	rawJSON, err := json.Marshal(orig)
	if err != nil {
		t.Fatal(err)
	}
	var deserialized Issue
	if err := json.Unmarshal(rawJSON, &deserialized); err != nil {
		t.Fatal(err)
	}
	planCopy3 := append([]PlanItem(nil), waiting[:1]...)
	if _, keep := ReconcileWaveBlockedIssue(deserialized, []Ref{blockerA, blockerB}, planCopy3); keep || len(planCopy3[0].BlockedBy) != 0 {
		t.Fatalf("deserialized SyncWaveBlocked without waveBlocker metadata must fail closed, keep=%v blockedBy=%+v", keep, planCopy3[0].BlockedBy)
	}

	// Single visible blocker, only 1 of 2 waiting items visible: message must report 1 resource in wave 1, never wave 2 or count 2.
	single := formatWaveBlockedIssue([]Ref{blockerB}, waveBlockerMeta{phase: "Sync", wave: 0}, waiting, "Resolve SharedResourceWarning before syncing.")
	rebuilt, keep := ReconcileWaveBlockedIssue(single, []Ref{blockerB}, waiting[:1])
	if !keep {
		t.Fatal("expected issue kept when blocker and one waiter are visible")
	}
	if !strings.Contains(rebuilt.Message, "Wave 1 (1 resource)") || strings.Contains(rebuilt.Message, "2") {
		t.Fatalf("rebuilt message leaked denied waiter count/wave: %q", rebuilt.Message)
	}
	if rebuilt.Hazard != "Resolve SharedResourceWarning before syncing." || !strings.Contains(rebuilt.Action, "resolve the sync warning above before syncing") {
		t.Fatalf("rebuilt issue must preserve syncHazard and defer retry advice without duplicating hazard text: %+v", rebuilt)
	}

	// Zero visible waiting items: issue dropped entirely.
	if _, keep := ReconcileWaveBlockedIssue(single, []Ref{blockerB}, nil); keep {
		t.Fatal("expected issue dropped when zero waiting items survived RBAC")
	}
}

func TestPlanItemMarshalJSONEmitsExplicitWaveZero(t *testing.T) {
	waveZero := PlanItem{Ref: Ref{Kind: "Deployment", Name: "db"}, Wave: 0, WaveSet: true, Order: 1}
	b, err := json.Marshal(waveZero)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"wave":0`) || !strings.Contains(string(b), `"waveSet":true`) {
		t.Fatalf("explicit wave 0 must serialize wave:0 for older UIs, got %s", b)
	}
	defaultWave := PlanItem{Ref: Ref{Kind: "Deployment", Name: "api"}, Wave: 0, WaveSet: false, Order: 2}
	b2, err := json.Marshal(defaultWave)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b2), `"wave"`) {
		t.Fatalf("unset wave must omit wave key, got %s", b2)
	}
}

func TestWaveGatingCapsPerPlanItemBlockedBy(t *testing.T) {
	var resources []any
	var syncResults []any
	var nodes []gitopstree.Node
	for i := range 10 {
		name := "db-" + string(rune('a'+i))
		resources = append(resources, map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": name, "status": "OutOfSync", "syncWave": int64(0)})
		syncResults = append(syncResults, map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": name, "status": "SyncFailed", "syncPhase": "Sync"})
		nodes = append(nodes, gitopstree.Node{ID: name, Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: name}, Data: map[string]any{"syncWave": "0"}})
	}
	resources = append(resources, map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync", "syncWave": int64(1)})
	nodes = append(nodes, gitopstree.Node{ID: "api", Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "api"}, Data: map[string]any{"syncWave": "1"}})

	got := Build(wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults), &gitopstree.ResourceTree{Nodes: nodes}, nil)
	for _, p := range got.Plan {
		if p.Ref.Name == "api" {
			if len(p.BlockedBy) != maxPlanBlockedBy {
				t.Fatalf("PlanItem.BlockedBy len = %d, want capped at %d", len(p.BlockedBy), maxPlanBlockedBy)
			}
			return
		}
	}
	t.Fatal("expected api plan item")
}

func TestWaveGatingDestinationRetargetSuppressed(t *testing.T) {
	resources := []any{
		// Old live resource from shop-v1 awaiting pruning must NOT keep shop-v1
		// active as a declared namespace after retargeting to shop-v2.
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop-v1", "name": "api", "status": "OutOfSync", "requiresPruning": true},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop-v2", "name": "api", "status": "OutOfSync"},
	}
	syncResults := []any{
		map[string]any{"group": "batch", "kind": "Job", "namespace": "shop-v1", "name": "migrate", "status": "SyncFailed", "hookPhase": "Failed", "syncPhase": "PreSync"},
	}
	// After refresh, both spec.destination and status.sync.comparedTo.destination
	// reflect shop-v2 while the stale syncResult still holds the shop-v1 blocker.
	app := wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults)
	_ = unstructured.SetNestedMap(app.Object, map[string]any{"server": "https://kubernetes.default.svc", "namespace": "shop-v2"}, "spec", "destination")
	_ = unstructured.SetNestedMap(app.Object, map[string]any{"server": "https://kubernetes.default.svc", "namespace": "shop-v2"}, "status", "sync", "comparedTo", "destination")
	if g := detectArgoWaveGating(app); g != nil {
		t.Fatalf("stale blocker from retargeted old destination namespace must suppress wave gating, got %+v", g)
	}
}

func TestWaveGatingClusterScopedRemoteHookPreservesPhase(t *testing.T) {
	resources := []any{
		// Cluster-scoped custom hook (namespace empty, syncWave omitted on Argo ≤3.3).
		map[string]any{"group": "example.io", "kind": "ClusterCheck", "name": "pre-flight", "status": "OutOfSync", "hook": true},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync"},
	}
	syncResults := []any{
		// Argo stamps destination namespace onto cluster-scoped CRD results.
		map[string]any{"group": "example.io", "kind": "ClusterCheck", "namespace": "shop", "name": "pre-flight", "status": "SyncFailed", "hookPhase": "Failed", "syncPhase": "PreSync"},
	}
	tree := &gitopstree.ResourceTree{Nodes: []gitopstree.Node{
		{ID: "hook", Role: gitopstree.RoleDeclared, Remote: true, Ref: gitopstree.ResourceRef{Group: "example.io", Kind: "ClusterCheck", Name: "pre-flight"}},
		{ID: "api", Role: gitopstree.RoleDeclared, Remote: true, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "api"}},
	}}
	got := Build(wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults), tree, nil)
	if len(got.Plan) != 2 || got.Plan[0].Ref.Name != "pre-flight" || got.Plan[0].Phase != "PreSync" {
		t.Fatalf("expected cluster-scoped hook pre-flight to retain PreSync phase, got %+v", got.Plan)
	}
	if len(got.Plan[1].BlockedBy) != 1 || got.Plan[1].BlockedBy[0].Namespace != "" {
		t.Fatalf("expected cluster-scoped hook blocker namespace normalized to empty, got %+v", got.Plan[1].BlockedBy)
	}
}

func TestWaveGatingCreateNamespaceDoesNotSuppressPreSyncBlocker(t *testing.T) {
	resources := []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync"},
	}
	syncResults := []any{
		// Argo CD CreateNamespace=true writes a Sync-phase Namespace result before PreSync runs.
		map[string]any{"group": "", "kind": "Namespace", "name": "shop", "status": "Synced", "syncPhase": "Sync", "message": "namespace shop created"},
		map[string]any{"group": "batch", "kind": "Job", "namespace": "shop", "name": "migrate", "status": "SyncFailed", "hookPhase": "Failed", "syncPhase": "PreSync"},
	}
	app := wavedFailedApp(map[string]any{"syncOptions": []any{"CreateNamespace=true"}}, "rev-a", resources, syncResults)
	g := detectArgoWaveGating(app)
	if g == nil || len(g.blockers) != 1 || g.blockers[0].Name != "migrate" || !g.waitingKeys[healthRefKey("apps", "Deployment", "shop", "api")] {
		t.Fatalf("CreateNamespace prerequisite result must not suppress genuine PreSync blocker, got %+v", g)
	}
}

func TestWaveGatingPlanPreservesLiveHookWaveAndMultiPhaseHookOrdering(t *testing.T) {
	resources := []any{
		// Argo CD ≤3.3 omits syncWave on hook:true entries in status.resources[].
		map[string]any{"group": "batch", "kind": "Job", "namespace": "shop", "name": "migrate", "status": "OutOfSync", "hook": true},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync"},
	}
	syncResults := []any{
		map[string]any{"group": "batch", "kind": "Job", "namespace": "shop", "name": "migrate", "status": "SyncFailed", "hookPhase": "Failed", "syncPhase": "PreSync"},
	}
	tree := &gitopstree.ResourceTree{Nodes: []gitopstree.Node{
		{
			ID:   "hook",
			Role: gitopstree.RoleDeclared,
			Ref:  gitopstree.ResourceRef{Group: "batch", Kind: "Job", Namespace: "shop", Name: "migrate"},
			Data: map[string]any{"hook": "PreSync,PostSync", "syncWave": "-5"},
		},
		{
			ID:   "api",
			Role: gitopstree.RoleDeclared,
			Ref:  gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "api"},
		},
	}}
	got := Build(wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults), tree, nil)
	if len(got.Plan) != 2 {
		t.Fatalf("expected 2 plan items, got %+v", got.Plan)
	}
	if got.Plan[0].Ref.Name != "migrate" || got.Plan[0].Phase != "PreSync" || !got.Plan[0].WaveSet || got.Plan[0].Wave != -5 {
		t.Fatalf("expected multi-phase hook migrate first with PreSync phase and live wave -5, got %+v", got.Plan[0])
	}
	if got.Plan[1].Ref.Name != "api" || len(got.Plan[1].BlockedBy) != 1 || got.Plan[1].BlockedBy[0].Name != "migrate" {
		t.Fatalf("expected api second and blocked by migrate, got %+v", got.Plan[1])
	}
}

func TestWaveGatingBlockerCauseAndRBACRedaction(t *testing.T) {
	resources := []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "api", "status": "OutOfSync"},
	}
	syncResults := []any{
		map[string]any{
			"group":     "batch",
			"kind":      "Job",
			"namespace": "shop",
			"name":      "migrate-pre",
			"hookType":  "PreSync",
			"hookPhase": "Failed",
			"syncPhase": "PreSync",
			"message":   "rpc error: code = Unknown desc = Job has reached the specified backoff limit",
		},
	}
	tree := &gitopstree.ResourceTree{Nodes: []gitopstree.Node{
		{ID: "api", Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "api"}},
	}}
	got := Build(wavedFailedApp(map[string]any{}, "rev-a", resources, syncResults), tree, nil)
	var waveIssue *Issue
	for i := range got.Issues {
		if got.Issues[i].Reason == ReasonSyncWaveBlocked {
			waveIssue = &got.Issues[i]
			break
		}
	}
	if waveIssue == nil {
		t.Fatalf("expected SyncWaveBlocked issue, got %+v", got.Issues)
	}
	wantCause := "Job migrate-pre: Job has reached the specified backoff limit"
	if waveIssue.Cause != wantCause {
		t.Fatalf("waveIssue.Cause = %q, want %q", waveIssue.Cause, wantCause)
	}

	// ReconcileWaveBlockedIssue preserves Cause when blocker + waiter survive RBAC...
	rebuilt, keep := ReconcileWaveBlockedIssue(*waveIssue, waveIssue.Refs, got.Plan)
	if !keep || rebuilt.Cause != wantCause {
		t.Fatalf("expected rebuilt SyncWaveBlocked to keep Cause %q, got keep=%v cause=%q", wantCause, keep, rebuilt.Cause)
	}
	// ...and fails closed (drops issue + cause + BlockedBy) when the blocker is filtered by RBAC.
	planCopy := append([]PlanItem(nil), got.Plan...)
	if dropped, keepDropped := ReconcileWaveBlockedIssue(*waveIssue, nil, planCopy); keepDropped || dropped.Cause != "" || len(planCopy[0].BlockedBy) != 0 {
		t.Fatalf("expected filtered blocker to drop issue and Cause, got keep=%v dropped=%+v plan=%+v", keepDropped, dropped, planCopy)
	}
}
