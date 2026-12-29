package gitops

import (
	"encoding/json"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func syncWindowApp(name, project, controllerNS, destServer, destName, destNS string) *unstructured.Unstructured {
	dest := map[string]any{"namespace": destNS}
	if destServer != "" {
		dest["server"] = destServer
	}
	if destName != "" {
		dest["name"] = destName
	}
	status := map[string]any{}
	if controllerNS != "" {
		status["controllerNamespace"] = controllerNS
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata":   map[string]any{"namespace": "argocd", "name": name},
		"spec":       map[string]any{"project": project, "destination": dest},
		"status":     status,
	}}
}

func syncWindowProject(name string, windows ...map[string]any) *unstructured.Unstructured {
	raw := make([]any, 0, len(windows))
	for _, w := range windows {
		raw = append(raw, w)
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "AppProject",
		"metadata":   map[string]any{"namespace": "argocd", "name": name},
		"spec":       map[string]any{"syncWindows": raw},
	}}
}

func TestArgoAppProjectLocationRequiresControllerNamespace(t *testing.T) {
	app := syncWindowApp("web", "prod", "argocd-ctrl", "https://kubernetes.default.svc", "", "apps")
	ns, name, ok := ArgoAppProjectLocation(app)
	if !ok || ns != "argocd-ctrl" || name != "prod" {
		t.Fatalf("got (%q, %q, %v), want (argocd-ctrl, prod, true)", ns, name, ok)
	}
	defaultProj := syncWindowApp("web", "", "argocd", "https://kubernetes.default.svc", "", "apps")
	ns, name, ok = ArgoAppProjectLocation(defaultProj)
	if !ok || ns != "argocd" || name != "default" {
		t.Fatalf("empty spec.project got (%q, %q, %v), want (argocd, default, true)", ns, name, ok)
	}
	noCtrl := syncWindowApp("web", "prod", "", "https://kubernetes.default.svc", "", "apps")
	if _, _, ok := ArgoAppProjectLocation(noCtrl); ok {
		t.Fatal("expected ok=false when status.controllerNamespace is absent")
	}
}

func TestEvaluateArgoSyncWindowsDenyAndManualSync(t *testing.T) {
	// Valid Argo CD Application specifies server OR name, never both.
	app := syncWindowApp("billing-prod", "prod", "argocd", "https://kubernetes.default.svc", "", "production")
	proj := syncWindowProject("prod", map[string]any{
		"kind":         "deny",
		"schedule":     "0 9 * * 1-5",
		"duration":     "8h",
		"applications": []any{"*-prod"},
		"manualSync":   false,
		"description":  "Weekday business hours freeze",
	})

	// Monday 2026-06-01 11:30 UTC → inside 09:00–17:00 UTC deny window.
	now := time.Date(2026, 6, 1, 11, 30, 0, 0, time.UTC)
	got := EvaluateArgoSyncWindows(app, proj, now)
	if !got.Evaluated || got.AutoAllowed || got.ManualAllowed {
		t.Fatalf("during full deny: %+v", got)
	}
	wantEnd := time.Date(2026, 6, 1, 17, 0, 0, 0, time.UTC)
	if !got.NextChange.Equal(wantEnd) {
		t.Fatalf("NextChange = %v, want %v", got.NextChange, wantEnd)
	}
	if len(got.Descriptions) != 1 || got.Descriptions[0] != "Weekday business hours freeze" {
		t.Fatalf("Descriptions = %v", got.Descriptions)
	}

	// Same window with manualSync: true → auto blocked, manual allowed.
	projManual := syncWindowProject("prod", map[string]any{
		"kind":         "deny",
		"schedule":     "0 9 * * 1-5",
		"duration":     "8h",
		"applications": []any{"*-prod"},
		"manualSync":   true,
	})
	got = EvaluateArgoSyncWindows(app, projManual, now)
	if !got.Evaluated || got.AutoAllowed || !got.ManualAllowed {
		t.Fatalf("manualSync=true deny: %+v", got)
	}

	// Two overlapping active denies: one allows manual, one forbids it → manual forbidden.
	projMixed := syncWindowProject("prod",
		map[string]any{"kind": "deny", "schedule": "0 9 * * 1-5", "duration": "8h", "applications": []any{"*-prod"}, "manualSync": true},
		map[string]any{"kind": "deny", "schedule": "0 10 * * 1-5", "duration": "2h", "namespaces": []any{"production"}, "manualSync": false},
	)
	got = EvaluateArgoSyncWindows(app, projMixed, now)
	if !got.Evaluated || got.AutoAllowed || got.ManualAllowed {
		t.Fatalf("mixed overlapping denies should forbid manual: %+v", got)
	}
	// At 12:00 UTC the manualSync=false deny ends, flipping (false, false) → (false, true).
	wantFlip := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	if !got.NextChange.Equal(wantFlip) {
		t.Fatalf("NextChange = %v, want %v", got.NextChange, wantFlip)
	}

	// Outside the deny window (Monday 08:00 UTC) → allowed, NextChange = 09:00 UTC (deny starts).
	before := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	got = EvaluateArgoSyncWindows(app, proj, before)
	if !got.Evaluated || !got.AutoAllowed || !got.ManualAllowed || !got.HasMatchingWindows {
		t.Fatalf("before deny: %+v", got)
	}
	wantStart := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	if !got.NextChange.Equal(wantStart) {
		t.Fatalf("NextChange before deny = %v, want %v", got.NextChange, wantStart)
	}
}

func TestEvaluateArgoSyncWindowsAllowDenyPrecedenceAndChainedTransition(t *testing.T) {
	app := syncWindowApp("web", "prod", "argocd", "https://kubernetes.default.svc", "", "prod")
	// Allow window: 02:00-04:00 daily; Deny window: 02:00-03:00 daily.
	proj := syncWindowProject("prod",
		map[string]any{"kind": "allow", "schedule": "0 2 * * *", "duration": "2h", "applications": []any{"web"}},
		map[string]any{"kind": "deny", "schedule": "0 2 * * *", "duration": "1h", "applications": []any{"web"}},
	)

	// At 01:30 UTC: inactive allow blocks; next open is 03:00 UTC (NOT 02:00, because deny covers 02:00-03:00!).
	t1 := time.Date(2026, 6, 1, 1, 30, 0, 0, time.UTC)
	got := EvaluateArgoSyncWindows(app, proj, t1)
	if !got.Evaluated || got.AutoAllowed || got.ManualAllowed {
		t.Fatalf("at 01:30: %+v", got)
	}
	want := time.Date(2026, 6, 1, 3, 0, 0, 0, time.UTC)
	if !got.NextChange.Equal(want) {
		t.Fatalf("NextChange at 01:30 = %v, want %v (must skip overlapped deny)", got.NextChange, want)
	}

	// At 02:30 UTC: deny overrides active allow; opens at 03:00 UTC.
	t2 := time.Date(2026, 6, 1, 2, 30, 0, 0, time.UTC)
	got = EvaluateArgoSyncWindows(app, proj, t2)
	if !got.Evaluated || got.AutoAllowed || got.ManualAllowed || !got.NextChange.Equal(want) {
		t.Fatalf("at 02:30: %+v", got)
	}

	// At 03:30 UTC: allow active, deny over → allowed; closes at 04:00 UTC.
	t3 := time.Date(2026, 6, 1, 3, 30, 0, 0, time.UTC)
	got = EvaluateArgoSyncWindows(app, proj, t3)
	if !got.Evaluated || !got.AutoAllowed || !got.ManualAllowed {
		t.Fatalf("at 03:30: %+v", got)
	}
	wantClose := time.Date(2026, 6, 1, 4, 0, 0, 0, time.UTC)
	if !got.NextChange.Equal(wantClose) {
		t.Fatalf("NextChange at 03:30 = %v, want %v", got.NextChange, wantClose)
	}
}

func TestEvaluateArgoSyncWindowsTimeZoneAndAndOperator(t *testing.T) {
	app := syncWindowApp("web", "prod", "argocd", "https://kubernetes.default.svc", "", "staging")
	// In summer (EDT = UTC-4), 09:00 America/New_York is 13:00 UTC.
	proj := syncWindowProject("prod", map[string]any{
		"kind":         "deny",
		"schedule":     "0 9 * * *",
		"duration":     "2h",
		"timeZone":     "America/New_York",
		"applications": []any{"web"},
		"namespaces":   []any{"prod"},
		"andOperator":  true,
	})
	now := time.Date(2026, 6, 1, 14, 0, 0, 0, time.UTC) // 10:00 EDT
	// andOperator=true: namespace is staging != prod → does NOT match.
	got := EvaluateArgoSyncWindows(app, proj, now)
	if !got.Evaluated || !got.AutoAllowed || got.HasMatchingWindows {
		t.Fatalf("andOperator mismatch should allow: %+v", got)
	}

	prodApp := syncWindowApp("web", "prod", "argocd", "https://kubernetes.default.svc", "", "prod")
	got = EvaluateArgoSyncWindows(prodApp, proj, now)
	if !got.Evaluated || got.AutoAllowed || got.ManualAllowed {
		t.Fatalf("EDT deny window should block at 14:00 UTC: %+v", got)
	}
	wantEnd := time.Date(2026, 6, 1, 15, 0, 0, 0, time.UTC) // 11:00 EDT
	if !got.NextChange.Equal(wantEnd) {
		t.Fatalf("NextChange = %v, want %v", got.NextChange, wantEnd)
	}
}

func TestEvaluateArgoSyncWindowsAmbiguousClusterAndInvalidFieldsFailIndeterminate(t *testing.T) {
	// Application specifies only server URL, while window selects cluster by name.
	appServerOnly := syncWindowApp("web", "prod", "argocd", "https://prod.example.com", "", "prod")
	projByName := syncWindowProject("prod", map[string]any{
		"kind":     "deny",
		"schedule": "* * * * *",
		"duration": "1h",
		"clusters": []any{"prod-eks"},
	})
	now := time.Date(2026, 6, 1, 12, 0, 30, 0, time.UTC)
	got := EvaluateArgoSyncWindows(appServerOnly, projByName, now)
	if got.Evaluated || !got.Indeterminate {
		t.Fatalf("ambiguous cluster name selector must be indeterminate, got %+v", got)
	}

	// Application specifies only cluster name, while window uses a glob suffix
	// like "*example.com" that lacks "://" yet could match the omitted server URL.
	appNameOnly := syncWindowApp("web", "prod", "argocd", "", "prod", "prod")
	projWildcardServer := syncWindowProject("prod", map[string]any{
		"kind":     "deny",
		"schedule": "* * * * *",
		"duration": "1h",
		"clusters": []any{"*example.com"},
	})
	got = EvaluateArgoSyncWindows(appNameOnly, projWildcardServer, now)
	if got.Evaluated || !got.Indeterminate {
		t.Fatalf("wildcard cluster pattern with omitted server must be indeterminate, got %+v", got)
	}

	// Same app, but with andOperator=true and a non-matching application selector:
	// definitely does NOT match, so not indeterminate.
	projAndMiss := syncWindowProject("prod", map[string]any{
		"kind":         "deny",
		"schedule":     "* * * * *",
		"duration":     "1h",
		"applications": []any{"other-*"},
		"clusters":     []any{"prod-eks"},
		"andOperator":  true,
	})
	got = EvaluateArgoSyncWindows(appServerOnly, projAndMiss, now)
	if !got.Evaluated || got.Indeterminate || !got.AutoAllowed {
		t.Fatalf("andOperator with definite miss should evaluate cleanly, got %+v", got)
	}

	// Single-field server-only app with an unrelated wildcard URL window
	// ("https://*.staging.example.com") must NOT collapse to Indeterminate.
	projWildcardURL := syncWindowProject("prod",
		map[string]any{"kind": "deny", "schedule": "* * * * *", "duration": "1h", "clusters": []any{"https://*.staging.example.com"}},
		map[string]any{"kind": "allow", "schedule": "0 2 * * *", "duration": "1h", "applications": []any{"web"}},
	)
	got = EvaluateArgoSyncWindows(appServerOnly, projWildcardURL, now)
	if !got.Evaluated || got.Indeterminate || got.AutoAllowed {
		t.Fatalf("unrelated wildcard cluster URL must not blind server-only app to inactive allow: %+v", got)
	}

	// Single-field name-only app with a non-matching cluster-name glob
	// ("prod-*") must NOT collapse to Indeterminate (cannot match http(s)://).
	stagingNameOnly := syncWindowApp("web", "prod", "argocd", "", "staging", "staging")
	projNameGlob := syncWindowProject("prod",
		map[string]any{"kind": "deny", "schedule": "* * * * *", "duration": "1h", "clusters": []any{"prod-*"}},
	)
	got = EvaluateArgoSyncWindows(stagingNameOnly, projNameGlob, now)
	if !got.Evaluated || got.Indeterminate || !got.AutoAllowed || got.HasMatchingWindows {
		t.Fatalf("unrelated cluster-name glob prod-* must not blind name-only staging app: %+v", got)
	}

	// Unknown timeZone on matching window falls back to UTC (matching upstream
	// syncWindowLocation) and continues enforcing the window.
	projBadTZ := syncWindowProject("prod", map[string]any{
		"kind":         "deny",
		"schedule":     "0 9 * * *",
		"duration":     "4h",
		"timeZone":     "Mars/Olympus",
		"applications": []any{"web"},
	})
	got = EvaluateArgoSyncWindows(appServerOnly, projBadTZ, now)
	if !got.Evaluated || got.Indeterminate || got.AutoAllowed || got.ManualAllowed {
		t.Fatalf("unknown timezone must fall back to UTC and enforce active 09:00-13:00 UTC deny, got %+v", got)
	}

	// Malformed inline TZ=/CRON_TZ= schedule prefixes without a separating space
	// must block all syncs with InvalidWindowError without panicking, while valid
	// inline timezone-prefixed schedules parse and evaluate matching Argo CD.
	for _, badSched := range []string{"TZ=UTC", "CRON_TZ=UTC"} {
		projBadSched := syncWindowProject("prod", map[string]any{
			"kind":         "deny",
			"schedule":     badSched,
			"duration":     "1h",
			"applications": []any{"web"},
		})
		got = EvaluateArgoSyncWindows(appServerOnly, projBadSched, now)
		if !got.Evaluated || got.AutoAllowed || got.ManualAllowed || got.InvalidWindowError == "" {
			t.Fatalf("malformed schedule %q must block syncs with InvalidWindowError without panic, got %+v", badSched, got)
		}
	}
	for _, validInlineTZ := range []string{"TZ=America/New_York 0 9 * * *", "CRON_TZ=America/New_York 0 9 * * *"} {
		projInlineTZ := syncWindowProject("prod", map[string]any{
			"kind":         "deny",
			"schedule":     validInlineTZ,
			"duration":     "2h",
			"applications": []any{"web"},
		})
		// 14:00 UTC in June is 10:00 EDT (inside 09:00-11:00 EDT); 12:00 UTC is 08:00 EDT (outside).
		active := EvaluateArgoSyncWindows(appServerOnly, projInlineTZ, time.Date(2026, 6, 1, 14, 0, 0, 0, time.UTC))
		if !active.Evaluated || active.AutoAllowed || active.ManualAllowed || active.InvalidWindowError != "" {
			t.Fatalf("valid inline TZ schedule %q should be active at 14:00 UTC, got %+v", validInlineTZ, active)
		}
		wantEnd := time.Date(2026, 6, 1, 15, 0, 0, 0, time.UTC)
		if !active.NextChange.Equal(wantEnd) {
			t.Fatalf("valid inline TZ schedule %q NextChange = %v, want %v", validInlineTZ, active.NextChange, wantEnd)
		}
		before := EvaluateArgoSyncWindows(appServerOnly, projInlineTZ, time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
		wantStart := time.Date(2026, 6, 1, 13, 0, 0, 0, time.UTC)
		if !before.Evaluated || !before.AutoAllowed || !before.NextChange.Equal(wantStart) {
			t.Fatalf("valid inline TZ schedule %q before window = %+v, want NextChange=%v", validInlineTZ, before, wantStart)
		}
	}

	// Brace alternation `{web,api}` is supported by gobwas/glob (matching upstream Argo CD).
	projBrace := syncWindowProject("prod", map[string]any{
		"kind":         "deny",
		"schedule":     "0 9 * * *",
		"duration":     "4h",
		"applications": []any{"{web,api}"},
	})
	got = EvaluateArgoSyncWindows(appServerOnly, projBrace, now)
	if !got.Evaluated || got.Indeterminate || got.AutoAllowed || got.ManualAllowed {
		t.Fatalf("brace glob {web,api} must match web and enforce active deny, got %+v", got)
	}

	// Empty selectors match nothing.
	projEmptySel := syncWindowProject("prod", map[string]any{
		"kind":     "deny",
		"schedule": "* * * * *",
		"duration": "1h",
	})
	got = EvaluateArgoSyncWindows(appServerOnly, projEmptySel, now)
	if !got.Evaluated || !got.AutoAllowed || got.HasMatchingWindows {
		t.Fatalf("empty selectors must match nothing, got %+v", got)
	}
}

func TestMatchArgoGlob(t *testing.T) {
	cases := []struct {
		pat, val string
		want, ok bool
	}{
		{"*", "anything/at/all", true, true},
		{"*-prod", "billing-prod", true, true},
		{"*-prod", "billing-dev", false, true},
		{"app-?", "app-1", true, true},
		{"app-?", "app-12", false, true},
		{"app-[0-9]", "app-7", true, true},
		{"app-[!0-9]", "app-a", true, true},
		{"app-[!0-9]", "app-7", false, true},
		// gobwas/glob treats '^' as a literal character inside [...], never negation!
		{"billing-[^a]", "billing-b", false, true},
		{"billing-[^a]", "billing-^", true, true},
		{"billing-[^a]", "billing-a", true, true},
		{"https://*.example.com", "https://prod.example.com", true, true},
		{"{a,b}", "a", true, true},
		{"{a,b}", "c", false, true},
		{"app-[unterminated", "app-a", false, false},
	}
	for _, tc := range cases {
		got, ok := matchArgoGlob(tc.pat, tc.val)
		if got != tc.want || ok != tc.ok {
			t.Errorf("matchArgoGlob(%q, %q) = (%v, %v), want (%v, %v)", tc.pat, tc.val, got, ok, tc.want, tc.ok)
		}
	}
}

func TestEvaluateArgoSyncWindowsAcrossDSTFallback(t *testing.T) {
	// 2026-11-01 is US DST fall-back day (02:00 EDT → 01:00 EST).
	// A 4-hour deny window starting 00:00 America/New_York starts at 04:00 UTC
	// (EDT, UTC-4). After 06:00 UTC the zone offset becomes EST (UTC-5), so in
	// local wall clock Argo's isActiveAt keeps it active until 09:00 UTC (04:00 EST).
	app := syncWindowApp("web", "prod", "argocd", "https://kubernetes.default.svc", "", "prod")
	proj := syncWindowProject("prod", map[string]any{
		"kind":         "deny",
		"schedule":     "0 0 * * *",
		"duration":     "4h",
		"timeZone":     "America/New_York",
		"applications": []any{"web"},
	})
	now := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC) // 01:30 EDT (before fall-back)
	got := EvaluateArgoSyncWindows(app, proj, now)
	if !got.Evaluated || got.AutoAllowed || got.ManualAllowed {
		t.Fatalf("expected active deny across DST fall-back: %+v", got)
	}
	wantEnd := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	if !got.NextChange.Equal(wantEnd) {
		t.Fatalf("NextChange across DST fall-back = %v, want %v", got.NextChange, wantEnd)
	}

	// Fall-back 00:30 / 2h: at 05:30 UTC (01:30 EDT), estimated end is 06:30 UTC,
	// where local time is 01:30 EST (still active), so true reopening is 07:30 UTC.
	projFallShort := syncWindowProject("prod", map[string]any{
		"kind":         "deny",
		"schedule":     "30 0 * * *",
		"duration":     "2h",
		"timeZone":     "America/New_York",
		"applications": []any{"web"},
	})
	gotShort := EvaluateArgoSyncWindows(app, projFallShort, now)
	wantShortEnd := time.Date(2026, 11, 1, 7, 30, 0, 0, time.UTC)
	if !gotShort.NextChange.Equal(wantShortEnd) || !gotShort.NextAutoAllowed {
		t.Fatalf("fall-back 00:30/2h NextChange = %v (auto=%v), want %v", gotShort.NextChange, gotShort.NextAutoAllowed, wantShortEnd)
	}

	// Spring-forward 2026-03-08 (02:00 EST → 03:00 EDT at 07:00 UTC):
	// 01:00 / 2h at 06:30 UTC (01:30 EST) actually becomes inactive at 07:00 UTC
	// (03:00 EDT), an hour earlier than the naive pre-jump estimate of 08:00 UTC.
	projSpring := syncWindowProject("prod", map[string]any{
		"kind":         "deny",
		"schedule":     "0 1 * * *",
		"duration":     "2h",
		"timeZone":     "America/New_York",
		"applications": []any{"web"},
	})
	springNow := time.Date(2026, 3, 8, 6, 30, 0, 0, time.UTC)
	gotSpring := EvaluateArgoSyncWindows(app, projSpring, springNow)
	wantSpringEnd := time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC)
	if !gotSpring.Evaluated || gotSpring.AutoAllowed || !gotSpring.NextChange.Equal(wantSpringEnd) || !gotSpring.NextAutoAllowed {
		t.Fatalf("spring-forward 01:00/2h = %+v, want NextChange=%v", gotSpring, wantSpringEnd)
	}
}

func TestEvaluateArgoSyncWindowsIndeterminateAllowVsActiveFullDeny(t *testing.T) {
	app := syncWindowApp("web", "prod", "argocd", "https://prod.example.com", "", "prod")
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	// Inactive known allow + indeterminate allow (ambiguous cluster name):
	// the unknown allow might be active, so we MUST return unknown, not blocked.
	projTwoAllows := syncWindowProject("prod",
		map[string]any{
			"kind":         "allow",
			"schedule":     "0 2 * * *",
			"duration":     "1h",
			"applications": []any{"web"},
		},
		map[string]any{
			"kind":     "allow",
			"schedule": "0 11 * * *",
			"duration": "2h",
			"clusters": []any{"prod-eks"},
		},
	)
	got := EvaluateArgoSyncWindows(app, projTwoAllows, now)
	if got.Evaluated || !got.Indeterminate {
		t.Fatalf("inactive allow + indeterminate allow must fail unknown, got %+v", got)
	}

	// Active known full-deny + indeterminate allow: active deny beats any allow,
	// so definitive full deny still holds.
	projFullDenyPlusUnknown := syncWindowProject("prod",
		map[string]any{
			"kind":         "deny",
			"schedule":     "0 11 * * *",
			"duration":     "2h",
			"applications": []any{"web"},
			"manualSync":   false,
		},
		map[string]any{
			"kind":     "allow",
			"schedule": "0 11 * * *",
			"duration": "2h",
			"clusters": []any{"prod-eks"},
		},
	)
	got = EvaluateArgoSyncWindows(app, projFullDenyPlusUnknown, now)
	if !got.Evaluated || !got.Indeterminate || got.AutoAllowed || got.ManualAllowed {
		t.Fatalf("active full deny must stay definitively blocked despite indeterminate allow, got %+v", got)
	}
	wantRecheck := time.Date(2026, 6, 1, 13, 0, 0, 0, time.UTC)
	if !got.NextChange.IsZero() || !got.RecheckAt.Equal(wantRecheck) {
		t.Fatalf("active full deny with indeterminate sibling must set RecheckAt=%v and zero NextChange, got %+v", wantRecheck, got)
	}

	// Active known full deny ending at 12:00 + known inactive allow opening at
	// 17:00 + indeterminate sibling allow: certainty disappears as soon as the
	// full deny ends at 12:00 (not 17:00), so RecheckAt must be 12:00.
	projFullDenyPlusInactiveAllow := syncWindowProject("prod",
		map[string]any{
			"kind":         "deny",
			"schedule":     "0 10 * * *",
			"duration":     "2h", // ends 12:00
			"applications": []any{"web"},
			"manualSync":   false,
		},
		map[string]any{
			"kind":         "allow",
			"schedule":     "0 17 * * *",
			"duration":     "1h",
			"applications": []any{"web"},
		},
		map[string]any{
			"kind":     "allow",
			"schedule": "0 11 * * *",
			"duration": "3h",
			"clusters": []any{"prod-eks"},
		},
	)
	gotAt1130 := EvaluateArgoSyncWindows(app, projFullDenyPlusInactiveAllow, time.Date(2026, 6, 1, 11, 30, 0, 0, time.UTC))
	wantDenyEnd := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	if !gotAt1130.Evaluated || !gotAt1130.Indeterminate || gotAt1130.AutoAllowed || gotAt1130.ManualAllowed {
		t.Fatalf("expected active full deny with indeterminate sibling, got %+v", gotAt1130)
	}
	if !gotAt1130.NextChange.IsZero() || !gotAt1130.RecheckAt.Equal(wantDenyEnd) {
		t.Fatalf("RecheckAt must be full-deny end %v (not later allow 17:00), got %+v", wantDenyEnd, gotAt1130)
	}
}

func TestArgoGlobalProjectsParsingAndInheritance(t *testing.T) {
	now := time.Date(2026, 6, 1, 11, 30, 0, 0, time.UTC)
	app := syncWindowApp("web", "team-a", "argocd", "https://kubernetes.default.svc", "", "prod")
	child := syncWindowProject("team-a")
	child.SetLabels(map[string]string{"env": "prod"})
	globalDeny := syncWindowProject("global-freeze", map[string]any{
		"kind":         "deny",
		"schedule":     "0 9 * * 1-5",
		"duration":     "8h",
		"applications": []any{"*"},
		"manualSync":   false,
		"description":  "Global freeze",
	})

	rules, err := ParseArgoGlobalProjects(map[string]string{
		"globalProjects": "- projectName: global-freeze\n  labelSelector:\n    matchLabels:\n      env: prod\n- projectName: team-a\n  labelSelector:\n    matchLabels:\n      env: prod\n",
	})
	if err != nil {
		t.Fatalf("ParseArgoGlobalProjects failed: %v", err)
	}
	projects := map[string]*unstructured.Unstructured{"global-freeze": globalDeny, "team-a": child}
	inherited, hasUnknown := ResolveArgoGlobalProjects(child, rules, func(name string) *unstructured.Unstructured {
		return projects[name]
	})
	if hasUnknown || len(inherited) != 1 || inherited[0].GetName() != "global-freeze" {
		t.Fatalf("matched global projects = %v (unknown=%v), want [global-freeze] (self skipped)", inherited, hasUnknown)
	}

	// An omitted labelSelector matches every project except itself (matching
	// upstream Argo CD GlobalProjectSettings value-type metav1.LabelSelector).
	unlabeledChild := syncWindowProject("unlabeled")
	omitRules, err := ParseArgoGlobalProjects(map[string]string{
		"globalProjects": "- projectName: global-freeze\n",
	})
	if err != nil {
		t.Fatalf("ParseArgoGlobalProjects(omitted selector) failed: %v", err)
	}
	omitInherited, omitUnknown := ResolveArgoGlobalProjects(unlabeledChild, omitRules, func(name string) *unstructured.Unstructured {
		return projects[name]
	})
	if omitUnknown || len(omitInherited) != 1 || omitInherited[0].GetName() != "global-freeze" {
		t.Fatalf("omitted labelSelector must match unlabeled project, got (%v, %v)", omitInherited, omitUnknown)
	}
	selfInherited, selfUnknown := ResolveArgoGlobalProjects(globalDeny, omitRules, func(name string) *unstructured.Unstructured {
		return projects[name]
	})
	if selfUnknown || len(selfInherited) != 0 {
		t.Fatalf("omitted labelSelector must still skip self-inheritance, got (%v, %v)", selfInherited, selfUnknown)
	}

	got := EvaluateArgoSyncWindowsWithInherited(app, child, []*unstructured.Unstructured{globalDeny}, false, now)
	if !got.Evaluated || got.AutoAllowed || got.ManualAllowed || got.Project != "team-a" {
		t.Fatalf("inherited global full deny should block child project: %+v", got)
	}

	// Unknown global inheritance with no local full deny must fail indeterminate
	// rather than asserting syncs are allowed.
	unknown := EvaluateArgoSyncWindowsWithInherited(app, child, nil, true, now)
	if unknown.Evaluated || !unknown.Indeterminate {
		t.Fatalf("unknown global inheritance without local full deny must be indeterminate: %+v", unknown)
	}

	// Unknown global inheritance with an active local full deny still settles
	// the current full deny and sets RecheckAt to when the local deny ends.
	childWithDeny := syncWindowProject("team-a", map[string]any{
		"kind": "deny", "schedule": "0 10 * * *", "duration": "2h", "applications": []any{"web"}, "manualSync": false,
	})
	settled := EvaluateArgoSyncWindowsWithInherited(app, childWithDeny, nil, true, now)
	wantEnd := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	if !settled.Evaluated || !settled.Indeterminate || settled.AutoAllowed || settled.ManualAllowed || !settled.NextChange.IsZero() || !settled.RecheckAt.Equal(wantEnd) {
		t.Fatalf("local active full deny with unknown global inheritance = %+v, want RecheckAt=%v", settled, wantEnd)
	}
}

func TestEvaluateArgoSyncWindowsSubSecondDuration(t *testing.T) {
	app := syncWindowApp("web", "prod", "argocd", "https://kubernetes.default.svc", "", "prod")
	proj := syncWindowProject("prod", map[string]any{
		"kind":         "deny",
		"schedule":     "0 9 * * *",
		"duration":     "500ms",
		"applications": []any{"web"},
	})
	before := time.Date(2026, 6, 1, 8, 59, 59, 0, time.UTC)
	gotBefore := EvaluateArgoSyncWindows(app, proj, before)
	wantOpen := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	if !gotBefore.Evaluated || !gotBefore.AutoAllowed || !gotBefore.NextChange.Equal(wantOpen) {
		t.Fatalf("before 500ms window = %+v, want NextChange=%v", gotBefore, wantOpen)
	}
	during := time.Date(2026, 6, 1, 9, 0, 0, 250_000_000, time.UTC)
	gotDuring := EvaluateArgoSyncWindows(app, proj, during)
	wantClose := time.Date(2026, 6, 1, 9, 0, 0, 500_000_000, time.UTC)
	if !gotDuring.Evaluated || gotDuring.AutoAllowed || !gotDuring.NextChange.Equal(wantClose) {
		t.Fatalf("during 500ms window = %+v, want NextChange=%v", gotDuring, wantClose)
	}
}

func TestEvaluateArgoSyncWindowsManualOnlyUnlockAndExactStartBoundary(t *testing.T) {
	app := syncWindowApp("web", "prod", "argocd", "https://kubernetes.default.svc", "", "prod")
	proj := syncWindowProject("prod",
		map[string]any{
			"kind":         "deny",
			"schedule":     "0 10 * * *",
			"duration":     "2h", // 10:00–12:00 full deny
			"applications": []any{"web"},
			"manualSync":   false,
		},
		map[string]any{
			"kind":         "deny",
			"schedule":     "0 10 * * *",
			"duration":     "7h", // 10:00–17:00 auto-only deny
			"applications": []any{"web"},
			"manualSync":   true,
		},
	)
	// Exact start second 10:00:00 must be active (half-open [10:00, 12:00)).
	atStart := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	got := EvaluateArgoSyncWindows(app, proj, atStart)
	if !got.Evaluated || got.AutoAllowed || got.ManualAllowed {
		t.Fatalf("exact start second must be active full deny, got %+v", got)
	}
	wantManualOpen := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	wantAutoOpen := time.Date(2026, 6, 1, 17, 0, 0, 0, time.UTC)
	if !got.NextChange.Equal(wantManualOpen) || got.NextAutoAllowed || !got.NextManualAllowed || !got.NextAutoOpen.Equal(wantAutoOpen) {
		t.Fatalf("expected NextChange=%v (manual open) and NextAutoOpen=%v, got %+v", wantManualOpen, wantAutoOpen, got)
	}

	// Exact end second 17:00:00 must be inactive (allowed).
	atEnd := time.Date(2026, 6, 1, 17, 0, 0, 0, time.UTC)
	gotEnd := EvaluateArgoSyncWindows(app, proj, atEnd)
	if !gotEnd.Evaluated || !gotEnd.AutoAllowed || !gotEnd.ManualAllowed {
		t.Fatalf("exact end second must be inactive, got %+v", gotEnd)
	}
}

func TestEvaluateArgoSyncWindowsStricterTransitionAndOverlappingRecheck(t *testing.T) {
	app := syncWindowApp("web", "prod", "argocd", "https://kubernetes.default.svc", "", "prod")

	// Auto-only deny 10:00-17:00 overlapped by a stricter full deny starting at 12:00.
	// At 11:00, manual sync is allowed now, and the next change at 12:00 CLOSES manual sync
	// while auto-sync stays blocked.
	projStricter := syncWindowProject("prod",
		map[string]any{"kind": "deny", "schedule": "0 10 * * *", "duration": "7h", "applications": []any{"web"}, "manualSync": true},
		map[string]any{"kind": "deny", "schedule": "0 12 * * *", "duration": "2h", "applications": []any{"web"}, "manualSync": false},
	)
	got := EvaluateArgoSyncWindows(app, projStricter, time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC))
	wantStrictAt := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	if !got.Evaluated || got.AutoAllowed || !got.ManualAllowed || !got.NextChange.Equal(wantStrictAt) || got.NextAutoAllowed || got.NextManualAllowed {
		t.Fatalf("expected auto-only block transitioning to full block at 12:00, got %+v", got)
	}

	// Day-long deny (24h) overlapping an hourly 10-minute deny: 64-step budget
	// still finds the true unlock 24h later (24*2 = 48 inner boundaries < 64).
	projHourly := syncWindowProject("prod",
		map[string]any{"kind": "deny", "schedule": "0 0 1 6 *", "duration": "24h", "applications": []any{"web"}},
		map[string]any{"kind": "deny", "schedule": "0 * * * *", "duration": "10m", "applications": []any{"web"}},
	)
	gotHourly := EvaluateArgoSyncWindows(app, projHourly, time.Date(2026, 6, 1, 0, 5, 0, 0, time.UTC))
	wantUnlock := time.Date(2026, 6, 2, 0, 10, 0, 0, time.UTC)
	if !gotHourly.NextChange.Equal(wantUnlock) || !gotHourly.NextAutoAllowed {
		t.Fatalf("expected hourly overlap to find unlock at %v, got %+v", wantUnlock, gotHourly)
	}

	// Every-minute deny overlapping a 24h deny exhausts the 64-step budget:
	// NextChange stays zero (no unverified claim), while RecheckAt is populated.
	projEveryMin := syncWindowProject("prod",
		map[string]any{"kind": "deny", "schedule": "0 0 1 6 *", "duration": "24h", "applications": []any{"web"}},
		map[string]any{"kind": "deny", "schedule": "* * * * *", "duration": "30s", "applications": []any{"web"}},
	)
	gotExhausted := EvaluateArgoSyncWindows(app, projEveryMin, time.Date(2026, 6, 1, 0, 5, 0, 0, time.UTC))
	// SyncWindowStatus is an internal evaluation struct — marshaling it must not
	// drop all verdict fields while keeping only "project".
	raw, err := json.Marshal(gotExhausted)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, ok := decoded["Evaluated"]; !ok {
		t.Fatalf("SyncWindowStatus should have no asymmetric json:\"-\" tags, got %s", raw)
	}
}

func TestResolveArgoGlobalProjectsStopsOnMissingProjectAndRetainsSourceProject(t *testing.T) {
	child := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "AppProject",
		"metadata":   map[string]any{"namespace": "argocd", "name": "team-a", "labels": map[string]any{"env": "prod"}},
		"spec":       map[string]any{},
	}}
	laterDeny := syncWindowProject("global-freeze",
		map[string]any{"kind": "deny", "schedule": "0 9 * * *", "duration": "8h", "applications": []any{"web"}, "manualSync": false},
	)
	rules, err := ParseArgoGlobalProjects(map[string]string{
		"globalProjects": "- projectName: missing-global\n  labelSelector:\n    matchLabels:\n      env: prod\n- projectName: global-freeze\n  labelSelector:\n    matchLabels:\n      env: prod\n",
	})
	if err != nil {
		t.Fatalf("ParseArgoGlobalProjects failed: %v", err)
	}
	projects := map[string]*unstructured.Unstructured{"global-freeze": laterDeny}
	inherited, unknown := ResolveArgoGlobalProjects(child, rules, func(name string) *unstructured.Unstructured {
		return projects[name]
	})
	if !unknown || len(inherited) != 0 {
		t.Fatalf("missing global project must abort inheritance without enforcing later global freezes: inherited=%v unknown=%v", inherited, unknown)
	}
	app := syncWindowApp("web", "prod", "argocd", "https://kubernetes.default.svc", "", "team-a")
	now := time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC)
	gotMissing := EvaluateArgoSyncWindowsWithInherited(app, child, inherited, unknown, now)
	if gotMissing.Evaluated || !gotMissing.Indeterminate {
		t.Fatalf("expected Indeterminate when earlier global project is missing, got %+v", gotMissing)
	}

	// Malformed window on an inherited global project attributes InvalidWindowProject
	// and BlockingProjects to the global project, not the child AppProject.
	brokenGlobal := syncWindowProject("global-broken",
		map[string]any{"kind": "deny", "schedule": "not a cron", "duration": "2h", "applications": []any{"web"}},
	)
	gotBroken := EvaluateArgoSyncWindowsWithInherited(app, child, []*unstructured.Unstructured{brokenGlobal}, false, now)
	if !gotBroken.Evaluated || gotBroken.InvalidWindowError == "" || gotBroken.InvalidWindowProject != "global-broken" || gotBroken.Project != "team-a" || len(gotBroken.BlockingProjects) != 1 || gotBroken.BlockingProjects[0] != "global-broken" {
		t.Fatalf("expected InvalidWindowProject=global-broken and BlockingProjects=[global-broken] on child team-a, got %+v", gotBroken)
	}

	// Active blocking global project is recorded in BlockingProjects.
	gotGlobalDeny := EvaluateArgoSyncWindowsWithInherited(app, child, []*unstructured.Unstructured{laterDeny}, false, now)
	if !gotGlobalDeny.Evaluated || gotGlobalDeny.ManualAllowed || len(gotGlobalDeny.BlockingProjects) != 1 || gotGlobalDeny.BlockingProjects[0] != "global-freeze" {
		t.Fatalf("expected BlockingProjects=[global-freeze], got %+v", gotGlobalDeny)
	}

	// Prefix before a missing global project IS retained (matching Argo's loop
	// which appends matched global projects in order before stopping on error),
	// so an earlier global full deny still blocks with RecheckAt + Indeterminate.
	prefixRules, err := ParseArgoGlobalProjects(map[string]string{
		"globalProjects": "- projectName: global-freeze\n  labelSelector:\n    matchLabels:\n      env: prod\n- projectName: missing-global\n  labelSelector:\n    matchLabels:\n      env: prod\n",
	})
	if err != nil {
		t.Fatalf("ParseArgoGlobalProjects(prefix) failed: %v", err)
	}
	prefixInherited, prefixUnknown := ResolveArgoGlobalProjects(child, prefixRules, func(name string) *unstructured.Unstructured {
		return projects[name]
	})
	if !prefixUnknown || len(prefixInherited) != 1 || prefixInherited[0].GetName() != "global-freeze" {
		t.Fatalf("expected prefix [global-freeze] with unknown=true, got inherited=%v unknown=%v", prefixInherited, prefixUnknown)
	}
	gotPrefix := EvaluateArgoSyncWindowsWithInherited(app, child, prefixInherited, prefixUnknown, now)
	if !gotPrefix.Evaluated || !gotPrefix.Indeterminate || gotPrefix.AutoAllowed || gotPrefix.ManualAllowed || len(gotPrefix.BlockingProjects) != 1 || gotPrefix.BlockingProjects[0] != "global-freeze" {
		t.Fatalf("prefix global full deny must still block alongside unknown tail: %+v", gotPrefix)
	}
}

func TestEvaluateArgoSyncWindowsZeroDurationUnknownKindAndLocalTimeZone(t *testing.T) {
	app := syncWindowApp("web", "prod", "argocd", "https://kubernetes.default.svc", "", "prod")
	now := time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC)

	// Zero or negative duration is valid in Argo CD and simply never active
	// (an inactive deny permits syncs; an inactive allow blocks syncs).
	for _, dur := range []string{"0s", "-5m"} {
		projZeroDeny := syncWindowProject("prod", map[string]any{
			"kind": "deny", "schedule": "* * * * *", "duration": dur, "applications": []any{"web"},
		})
		got := EvaluateArgoSyncWindows(app, projZeroDeny, now)
		if !got.Evaluated || got.InvalidWindowError != "" || !got.AutoAllowed || !got.ManualAllowed {
			t.Fatalf("deny with duration %q must be valid & inactive (allowed), got %+v", dur, got)
		}
		projZeroAllow := syncWindowProject("prod", map[string]any{
			"kind": "allow", "schedule": "* * * * *", "duration": dur, "applications": []any{"web"},
		})
		gotAllow := EvaluateArgoSyncWindows(app, projZeroAllow, now)
		if !gotAllow.Evaluated || gotAllow.InvalidWindowError != "" || gotAllow.AutoAllowed || gotAllow.ManualAllowed {
			t.Fatalf("allow with duration %q must be valid & inactive (blocked), got %+v", dur, gotAllow)
		}
	}

	// Unknown kind with valid schedule/duration is ignored by Argo (not an error);
	// unknown kind with invalid schedule still errors during schedule parsing.
	projUnknownKind := syncWindowProject("prod", map[string]any{
		"kind": "pause", "schedule": "0 9 * * *", "duration": "8h", "applications": []any{"web"},
	})
	gotUnknownKind := EvaluateArgoSyncWindows(app, projUnknownKind, now)
	if !gotUnknownKind.Evaluated || gotUnknownKind.InvalidWindowError != "" || !gotUnknownKind.AutoAllowed {
		t.Fatalf("unknown kind with valid schedule/duration should be ignored, got %+v", gotUnknownKind)
	}
	projUnknownKindBadSched := syncWindowProject("prod", map[string]any{
		"kind": "pause", "schedule": "not a cron", "duration": "8h", "applications": []any{"web"},
	})
	gotUnknownBad := EvaluateArgoSyncWindows(app, projUnknownKindBadSched, now)
	if !gotUnknownBad.Evaluated || gotUnknownBad.InvalidWindowError == "" || gotUnknownBad.AutoAllowed {
		t.Fatalf("unknown kind with malformed schedule must still fail parse as InvalidWindowError, got %+v", gotUnknownBad)
	}

	// timeZone: "Local" or inline TZ=Local depends on the controller's TZ, which
	// Radar cannot assume matches its own host — must return Indeterminate.
	for _, tc := range []struct {
		name string
		win  map[string]any
	}{
		{"field Local", map[string]any{"kind": "deny", "schedule": "0 9 * * *", "duration": "8h", "timeZone": "Local", "applications": []any{"web"}}},
		{"inline TZ=Local", map[string]any{"kind": "deny", "schedule": "TZ=Local 0 9 * * *", "duration": "8h", "applications": []any{"web"}}},
		{"inline CRON_TZ=Local", map[string]any{"kind": "deny", "schedule": "CRON_TZ=Local 0 9 * * *", "duration": "8h", "applications": []any{"web"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			projLocal := syncWindowProject("prod", tc.win)
			got := EvaluateArgoSyncWindows(app, projLocal, now)
			if got.Evaluated || !got.Indeterminate {
				t.Fatalf("%s must return Indeterminate, got %+v", tc.name, got)
			}
		})
	}

	// Impossible schedule ("0 0 31 2 *") returns zero time from robfig/cron;
	// must fail conservatively to Indeterminate for both allow and deny windows.
	for _, kind := range []string{"allow", "deny"} {
		projImpossible := syncWindowProject("prod", map[string]any{
			"kind": kind, "schedule": "0 0 31 2 *", "duration": "1h", "applications": []any{"web"},
		})
		got := EvaluateArgoSyncWindows(app, projImpossible, now)
		if got.Evaluated || !got.Indeterminate {
			t.Fatalf("impossible schedule kind=%s must return Indeterminate, got %+v", kind, got)
		}
	}

	// Untrimmed duration string ("1h ") is a blocking parse error in Argo CD
	// (time.ParseDuration does not trim whitespace).
	projWhitespaceDur := syncWindowProject("prod", map[string]any{
		"kind": "deny", "schedule": "0 9 * * *", "duration": "1h ", "applications": []any{"web"},
	})
	gotWS := EvaluateArgoSyncWindows(app, projWhitespaceDur, now)
	if !gotWS.Evaluated || gotWS.InvalidWindowError == "" || gotWS.AutoAllowed || gotWS.ManualAllowed {
		t.Fatalf("untrimmed duration '1h ' must fail parse with InvalidWindowError, got %+v", gotWS)
	}

	// Untrimmed kind ("deny ") is ignored by Argo CD (literal kind check).
	projWhitespaceKind := syncWindowProject("prod", map[string]any{
		"kind": "deny ", "schedule": "0 9 * * *", "duration": "8h", "applications": []any{"web"},
	})
	gotWSKind := EvaluateArgoSyncWindows(app, projWhitespaceKind, now)
	if !gotWSKind.Evaluated || gotWSKind.InvalidWindowError != "" || !gotWSKind.AutoAllowed {
		t.Fatalf("untrimmed kind 'deny ' must be ignored matching Argo CD, got %+v", gotWSKind)
	}

	// Untrimmed timeZone ("America/New_York ") fails time.LoadLocation and falls
	// back to UTC (so 09:00-12:00 applies at 11:00 UTC instead of 11:00 EDT).
	projWhitespaceTZ := syncWindowProject("prod", map[string]any{
		"kind": "deny", "schedule": "0 9 * * *", "duration": "3h", "timeZone": "America/New_York ", "applications": []any{"web"},
	})
	gotWSTZ := EvaluateArgoSyncWindows(app, projWhitespaceTZ, now)
	if !gotWSTZ.Evaluated || gotWSTZ.AutoAllowed || gotWSTZ.ManualAllowed {
		t.Fatalf("untrimmed timeZone must fall back to UTC and block at 11:00 UTC, got %+v", gotWSTZ)
	}

	// Unknown inherited global config + future local full deny keeps Evaluated=false
	// while populating RecheckAt at the upcoming full-deny start.
	projFutureLocalDeny := syncWindowProject("prod", map[string]any{
		"kind": "deny", "schedule": "0 17 * * *", "duration": "2h", "applications": []any{"web"}, "manualSync": false,
	})
	gotFuture := EvaluateArgoSyncWindowsWithInherited(app, projFutureLocalDeny, nil, true, now)
	wantStart := time.Date(2026, 6, 1, 17, 0, 0, 0, time.UTC)
	if gotFuture.Evaluated || !gotFuture.Indeterminate || !gotFuture.RecheckAt.Equal(wantStart) {
		t.Fatalf("unknown inheritance with future local full deny = %+v, want Indeterminate with RecheckAt=%v", gotFuture, wantStart)
	}

	// DST fall-back: daily 01:10-01:20 America/New_York deny evaluated at 01:30 EDT
	// (05:30 UTC on 2026-11-01) with unknown inheritance must schedule RecheckAt
	// at the 06:00 UTC zone transition rather than skipping the repeated 01:10 EST freeze.
	projDSTFall := syncWindowProject("prod", map[string]any{
		"kind": "deny", "schedule": "10 1 * * *", "duration": "10m", "timeZone": "America/New_York", "applications": []any{"web"}, "manualSync": false,
	})
	dstNow := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)
	gotDST := EvaluateArgoSyncWindowsWithInherited(app, projDSTFall, nil, true, dstNow)
	wantZoneEnd := time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC)
	if gotDST.Evaluated || !gotDST.Indeterminate || !gotDST.RecheckAt.Equal(wantZoneEnd) {
		t.Fatalf("DST fall-back future deny RecheckAt = %+v, want zone boundary %v", gotDST, wantZoneEnd)
	}
}

func TestArgoStuckLoopEstablishedBeforeWindowRejectsFutureAndInterveningFreeze(t *testing.T) {
	app := syncWindowApp("web", "prod", "argocd", "https://kubernetes.default.svc", "", "prod")
	// Short 3-minute deny 09:00-09:03 UTC, plus another deny 09:05-10:00 UTC.
	proj := syncWindowProject("prod",
		map[string]any{"kind": "deny", "schedule": "0 9 * * *", "duration": "3m", "applications": []any{"web"}},
		map[string]any{"kind": "deny", "schedule": "5 9 * * *", "duration": "55m", "applications": []any{"web"}},
	)
	evalAt := func(ts time.Time) SyncWindowStatus {
		return EvaluateArgoSyncWindows(app, proj, ts)
	}

	// Drift observed at 08:59, evaluated at 09:01 (only 2m elapsed; 09:04 is in the future!).
	onset := time.Date(2026, 6, 1, 8, 59, 0, 0, time.UTC)
	if ArgoStuckLoopEstablishedBeforeWindow(false, onset, time.Date(2026, 6, 1, 9, 1, 0, 0, time.UTC), ArgoStuckDriftMinDuration, evalAt) {
		t.Fatal("must not treat future threshold (09:04 > now 09:01) as established")
	}

	// Same onset 08:59 evaluated at 09:06: 5m has elapsed by now, and both 08:59 and
	// 09:04 were auto-allowed, BUT the 09:00-09:03 deny intervened in between!
	if ArgoStuckLoopEstablishedBeforeWindow(false, onset, time.Date(2026, 6, 1, 9, 6, 0, 0, time.UTC), ArgoStuckDriftMinDuration, evalAt) {
		t.Fatal("must reject intervening 09:00-09:03 deny window within [08:59, 09:04]")
	}

	// Genuine uninterrupted 5m before 09:00 freeze: onset 08:50, evaluated at 09:01.
	earlyOnset := time.Date(2026, 6, 1, 8, 50, 0, 0, time.UTC)
	if !ArgoStuckLoopEstablishedBeforeWindow(false, earlyOnset, time.Date(2026, 6, 1, 9, 1, 0, 0, time.UTC), ArgoStuckDriftMinDuration, evalAt) {
		t.Fatal("expected uninterrupted [08:50, 08:55] before 09:00 deny to qualify as established")
	}

	// Many earlier short freezes (2m every 5m during 09:00-10:00) followed by an
	// uninterrupted open interval at 10:20 must still confirm via the recent-window fast path.
	projFrequent := syncWindowProject("prod",
		map[string]any{"kind": "deny", "schedule": "*/5 9 * * *", "duration": "2m", "applications": []any{"web"}},
	)
	evalFrequent := func(ts time.Time) SyncWindowStatus {
		return EvaluateArgoSyncWindows(app, projFrequent, ts)
	}
	if !ArgoStuckLoopEstablishedBeforeWindow(false, time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC), time.Date(2026, 6, 1, 10, 20, 0, 0, time.UTC), ArgoStuckDriftMinDuration, evalFrequent) {
		t.Fatal("expected uninterrupted [10:15, 10:20] to qualify despite >16 earlier short freezes")
	}
}

func TestResolveArgoGlobalProjectsEmptyAndUntrimmedNames(t *testing.T) {
	child := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "AppProject",
		"metadata":   map[string]any{"namespace": "argocd", "name": "team-a", "labels": map[string]any{"env": "prod"}},
		"spec":       map[string]any{},
	}}
	laterDeny := syncWindowProject("global-freeze",
		map[string]any{"kind": "deny", "schedule": "0 9 * * *", "duration": "8h", "applications": []any{"web"}},
	)
	projects := map[string]*unstructured.Unstructured{"global-freeze": laterDeny}

	// Matching entry with empty projectName must stop inheritance rather than skipping to laterDeny.
	emptyRules, err := ParseArgoGlobalProjects(map[string]string{
		"globalProjects": "- projectName: \"\"\n  labelSelector:\n    matchLabels:\n      env: prod\n- projectName: global-freeze\n  labelSelector:\n    matchLabels:\n      env: prod\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	inherited, unknown := ResolveArgoGlobalProjects(child, emptyRules, func(name string) *unstructured.Unstructured {
		return projects[name]
	})
	if !unknown || len(inherited) != 0 {
		t.Fatalf("matching rule with empty projectName must stop inheritance, got inherited=%v unknown=%v", inherited, unknown)
	}

	// Whitespace-padded projectName must not be trimmed into matching "global-freeze".
	paddedRules, err := ParseArgoGlobalProjects(map[string]string{
		"globalProjects": "- projectName: \" global-freeze \"\n  labelSelector:\n    matchLabels:\n      env: prod\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	inherited, unknown = ResolveArgoGlobalProjects(child, paddedRules, func(name string) *unstructured.Unstructured {
		return projects[name]
	})
	if !unknown || len(inherited) != 0 {
		t.Fatalf("whitespace-padded projectName must fail lookup without trimming, got inherited=%v unknown=%v", inherited, unknown)
	}
}
