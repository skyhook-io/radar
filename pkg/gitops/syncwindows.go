package gitops

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	_ "time/tzdata"

	"github.com/gobwas/glob"
	"github.com/robfig/cron/v3"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

var argoSyncWindowCronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

const syncWindowCacheLimit = 1024

var (
	syncWindowLocCache    sync.Map
	syncWindowLocCount    atomic.Int64
	syncWindowSchedCache  sync.Map
	syncWindowSchedCount  atomic.Int64
	syncWindowGlobCache   sync.Map
	syncWindowGlobCount   atomic.Int64
)

type cachedGlob struct {
	g   glob.Glob
	err error
}

type cachedSchedule struct {
	s   cron.Schedule
	err error
}

func boundedCacheStore(m *sync.Map, count *atomic.Int64, key string, val any) {
	if count.Load() >= syncWindowCacheLimit {
		return
	}
	if _, loaded := m.LoadOrStore(key, val); !loaded {
		count.Add(1)
	}
}

func cachedSyncWindowLocation(name string) *time.Location {
	if name == "" || name == "UTC" {
		return time.UTC
	}
	if v, ok := syncWindowLocCache.Load(name); ok {
		return v.(*time.Location)
	}
	// Upstream argoproj/argo-cd syncWindowLocation logs a warning and falls back
	// to time.UTC on an unrecognized timeZone, continuing to enforce the window.
	loc, err := time.LoadLocation(name)
	if err != nil {
		loc = time.UTC
	}
	boundedCacheStore(&syncWindowLocCache, &syncWindowLocCount, name, loc)
	return loc
}

func cachedSyncWindowSchedule(spec string) (cron.Schedule, error) {
	if v, ok := syncWindowSchedCache.Load(spec); ok {
		c := v.(cachedSchedule)
		return c.s, c.err
	}
	// robfig/cron/v3 v3.0.1 panics with slice bounds [-1] on "TZ=..." /
	// "CRON_TZ=..." without a following space, and Argo CD uses spec.timeZone
	// rather than inline cron TZ prefixes. Reject them cleanly.
	upper := strings.ToUpper(spec)
	if strings.HasPrefix(upper, "TZ=") || strings.HasPrefix(upper, "CRON_TZ=") {
		err := fmt.Errorf("unsupported inline timezone prefix in schedule %q", spec)
		boundedCacheStore(&syncWindowSchedCache, &syncWindowSchedCount, spec, cachedSchedule{err: err})
		return nil, err
	}
	s, err := argoSyncWindowCronParser.Parse(spec)
	boundedCacheStore(&syncWindowSchedCache, &syncWindowSchedCount, spec, cachedSchedule{s: s, err: err})
	return s, err
}

func cachedArgoGlob(pattern string) (glob.Glob, error) {
	if v, ok := syncWindowGlobCache.Load(pattern); ok {
		c := v.(cachedGlob)
		return c.g, c.err
	}
	g, err := glob.Compile(pattern)
	boundedCacheStore(&syncWindowGlobCache, &syncWindowGlobCount, pattern, cachedGlob{g: g, err: err})
	return g, err
}

// SyncWindowStatus summarizes how an AppProject's spec.syncWindows govern an
// Argo CD Application at a single instant. This is an internal Go evaluation
// result; JSON wire projection belongs to pkg/gitops/insights.SyncWindowSummary.
//
// Four (Evaluated, Indeterminate) states are possible:
//   - Evaluated=false, Indeterminate=false: missing app or project input; no verdict.
//   - Evaluated=false, Indeterminate=true: at least one potentially relevant window
//     had an ambiguous selector (e.g. cluster name vs server URL) and no active full
//     deny settled the result; no verdict.
//   - Evaluated=true, Indeterminate=false: definitive current verdict (including
//     HasMatchingWindows=false when no windows match, or InvalidWindowError!=""
//     when a matching window has an unparseable schedule/duration — which causes
//     upstream Argo CD's CanSync to block all syncs).
//   - Evaluated=true, Indeterminate=true: a known active full deny settles the
//     current verdict (AutoAllowed=false, ManualAllowed=false) despite an
//     indeterminate sibling window; NextChange is zero and RecheckAt gives the
//     earliest useful re-evaluation time.
//
// Callers must read AutoAllowed, ManualAllowed, and HasMatchingWindows only
// when Evaluated is true, and NextAutoAllowed / NextManualAllowed only when
// !NextChange.IsZero().
type SyncWindowStatus struct {
	Evaluated          bool
	Indeterminate      bool
	Project            string
	HasMatchingWindows bool
	AutoAllowed        bool
	ManualAllowed      bool
	// InvalidWindowError is non-empty when a matching window failed schedule,
	// duration, or kind parsing. Upstream Argo CD's CanSync returns false on
	// parse error, blocking both automatic and manual syncs until fixed.
	InvalidWindowError string
	// NextChange is the next verified instant (UTC) at which (AutoAllowed,
	// ManualAllowed) changes — either unlocking a blocked sync, opening manual
	// sync, or entering a stricter restriction. Zero when unknown, unbounded,
	// or unverified due to indeterminate siblings or search-step exhaustion.
	NextChange time.Time
	// NextAutoAllowed and NextManualAllowed carry the verdict immediately after
	// NextChange (valid only when !NextChange.IsZero()).
	NextAutoAllowed   bool
	NextManualAllowed bool
	// NextAutoOpen is the next verified instant (UTC) at which AutoAllowed
	// becomes true when !AutoAllowed and NextChange only changes ManualAllowed
	// (for example, a full-deny window overlapping a longer auto-only deny).
	NextAutoOpen time.Time
	// RecheckAt is set instead of NextChange when no transition can be verified
	// — either because overlapping schedules exhausted the bounded transition
	// search or because an active full deny coexists with an indeterminate
	// sibling window — giving callers a safe wake-up timestamp without
	// advertising an unverified reopening time.
	RecheckAt time.Time
	// Descriptions carry deduplicated operator-authored descriptions from the
	// currently blocking windows (active denies or inactive allows).
	Descriptions []string
}

// ArgoAppProjectLocation returns the controller namespace and AppProject name
// that govern app. It requires status.controllerNamespace (populated by
// Argo CD >= 2.8) so Radar never guesses ownership across namespaces on
// multi-install or app-in-any-namespace clusters. An omitted or blank
// spec.project defaults to "default", matching Argo CD.
func ArgoAppProjectLocation(app *unstructured.Unstructured) (namespace, name string, ok bool) {
	if app == nil || ToolOf(app) != ToolArgoCD || app.GetKind() != "Application" {
		return "", "", false
	}
	controllerNS, _, _ := unstructured.NestedString(app.Object, "status", "controllerNamespace")
	controllerNS = strings.TrimSpace(controllerNS)
	if controllerNS == "" {
		return "", "", false
	}
	project, _, _ := unstructured.NestedString(app.Object, "spec", "project")
	project = strings.TrimSpace(project)
	if project == "" {
		project = "default"
	}
	return controllerNS, project, true
}

type parsedSyncWindow struct {
	kind        string
	schedule    cron.Schedule
	duration    time.Duration
	loc         *time.Location
	manualSync  bool
	description string
}

type windowMatchResult int

const (
	windowNoMatch windowMatchResult = iota
	windowMatch
	windowMatchIndeterminate
)

// EvaluateArgoSyncWindows evaluates project.spec.syncWindows against app at
// now using Argo CD's selector (gobwas/glob, positive-only, optional
// andOperator), 5-field cron schedule, Go duration, and allow/deny/manualSync
// precedence rules.
//
// Callers are responsible for supplying the Application's governing AppProject
// (normally resolved via ArgoAppProjectLocation). Returns zero SyncWindowStatus
// (Evaluated=false) when app or project is nil. Unrecognized timeZone names
// fall back to UTC (matching upstream syncWindowLocation), while unparseable
// schedule/duration/kind on a matching window block both auto and manual syncs
// with InvalidWindowError populated (matching upstream CanSync). Ambiguous
// cluster selectors fail conservatively to Indeterminate unless an active full
// deny already settles the current verdict.
func EvaluateArgoSyncWindows(app, project *unstructured.Unstructured, now time.Time) SyncWindowStatus {
	if app == nil || project == nil {
		return SyncWindowStatus{}
	}
	projectName := project.GetName()
	rawField, _, _ := unstructured.NestedFieldNoCopy(project.Object, "spec", "syncWindows")
	rawWindows, _ := rawField.([]any)
	if len(rawWindows) == 0 {
		return SyncWindowStatus{
			Evaluated:     true,
			Project:       projectName,
			AutoAllowed:   true,
			ManualAllowed: true,
		}
	}

	appName := app.GetName()
	destName, _, _ := unstructured.NestedString(app.Object, "spec", "destination", "name")
	destServer, _, _ := unstructured.NestedString(app.Object, "spec", "destination", "server")
	destNamespace, _, _ := unstructured.NestedString(app.Object, "spec", "destination", "namespace")

	var matched []parsedSyncWindow
	hasIndeterminate := false
	var invalidErr error

	for _, item := range rawWindows {
		m, ok := item.(map[string]any)
		if !ok {
			hasIndeterminate = true
			continue
		}
		match := matchSyncWindow(m, appName, destName, destServer, destNamespace)
		switch match {
		case windowNoMatch:
			continue
		case windowMatchIndeterminate:
			hasIndeterminate = true
			continue
		case windowMatch:
			pw, err := parseSyncWindow(m)
			if err != nil {
				if invalidErr == nil {
					invalidErr = err
				}
				continue
			}
			matched = append(matched, pw)
		}
	}

	// Upstream Argo CD's CanSync returns false + error when any matching window
	// has an invalid schedule, duration, or kind, blocking both auto and manual
	// syncs until the AppProject is fixed.
	if invalidErr != nil {
		return SyncWindowStatus{
			Evaluated:          true,
			Indeterminate:      hasIndeterminate,
			Project:            projectName,
			HasMatchingWindows: true,
			AutoAllowed:        false,
			ManualAllowed:      false,
			InvalidWindowError: invalidErr.Error(),
		}
	}

	nowUTC := now.UTC()
	if len(matched) == 0 {
		if hasIndeterminate {
			return SyncWindowStatus{Indeterminate: true, Project: projectName}
		}
		return SyncWindowStatus{
			Evaluated:     true,
			Project:       projectName,
			AutoAllowed:   true,
			ManualAllowed: true,
		}
	}

	autoAllowed, manualAllowed, activeFullDeny := evaluateWindowVerdictAt(matched, nowUTC)
	descs := collectBlockingDescriptions(matched, nowUTC)

	// An indeterminate window could alter any verdict except a definitive full
	// deny from a known active deny window (an active deny beats any allow
	// window, whereas an inactive allow could be overridden by an indeterminate
	// active allow window). Compute a recheck time from the known windows so
	// the UI refreshes when the known freeze ends without claiming a verified
	// reopening time.
	if hasIndeterminate {
		if activeFullDeny {
			transition := findNextWindowTransition(matched, nowUTC, autoAllowed, manualAllowed)
			recheckAt := transition.at
			if recheckAt.IsZero() {
				recheckAt = transition.recheckAt
			}
			return SyncWindowStatus{
				Evaluated:          true,
				Indeterminate:      true,
				Project:            projectName,
				HasMatchingWindows: true,
				AutoAllowed:        false,
				ManualAllowed:      false,
				RecheckAt:          recheckAt,
				Descriptions:       descs,
			}
		}
		return SyncWindowStatus{Indeterminate: true, Project: projectName}
	}

	transition := findNextWindowTransition(matched, nowUTC, autoAllowed, manualAllowed)
	return SyncWindowStatus{
		Evaluated:          true,
		Project:            projectName,
		HasMatchingWindows: true,
		AutoAllowed:        autoAllowed,
		ManualAllowed:      manualAllowed,
		NextChange:         transition.at,
		NextAutoAllowed:    transition.nextAuto,
		NextManualAllowed:  transition.nextManual,
		NextAutoOpen:       transition.nextAutoOpen,
		RecheckAt:          transition.recheckAt,
		Descriptions:       descs,
	}
}

func parseSyncWindow(m map[string]any) (parsedSyncWindow, error) {
	kind := strings.TrimSpace(StringValue(m["kind"]))
	if kind != "allow" && kind != "deny" {
		return parsedSyncWindow{}, fmt.Errorf("unknown sync window kind %q", kind)
	}
	schedStr := strings.TrimSpace(StringValue(m["schedule"]))
	if schedStr == "" {
		return parsedSyncWindow{}, fmt.Errorf("empty sync window schedule")
	}
	sched, err := cachedSyncWindowSchedule(schedStr)
	if err != nil {
		return parsedSyncWindow{}, fmt.Errorf("parse schedule %q: %w", schedStr, err)
	}
	durStr := strings.TrimSpace(StringValue(m["duration"]))
	dur, err := time.ParseDuration(durStr)
	if err != nil || dur <= 0 {
		return parsedSyncWindow{}, fmt.Errorf("invalid duration %q", durStr)
	}
	loc := cachedSyncWindowLocation(strings.TrimSpace(StringValue(m["timeZone"])))
	manualSync, _ := m["manualSync"].(bool)
	return parsedSyncWindow{
		kind:        kind,
		schedule:    sched,
		duration:    dur,
		loc:         loc,
		manualSync:  manualSync,
		description: strings.TrimSpace(StringValue(m["description"])),
	}, nil
}

// matchSyncWindow mirrors Argo CD's SyncWindows.Matches semantics:
//   - empty selectors match nothing
//   - andOperator=false (default): matches if any non-empty selector list matches
//   - andOperator=true: matches only if every non-empty selector list matches
//
// When a cluster selector cannot be proven to miss because spec.destination
// omits either name or server, the result is windowMatchIndeterminate unless
// another selector already settled the AND/OR expression definitively.
func matchSyncWindow(m map[string]any, appName, destName, destServer, destNamespace string) windowMatchResult {
	apps := stringSliceValue(m["applications"])
	clusters := stringSliceValue(m["clusters"])
	namespaces := stringSliceValue(m["namespaces"])
	andOp, _ := m["andOperator"].(bool)

	if len(apps) == 0 && len(clusters) == 0 && len(namespaces) == 0 {
		return windowNoMatch
	}

	var results [3]windowMatchResult
	n := 0
	if len(apps) > 0 {
		results[n] = matchAnyGlob(apps, appName)
		n++
	}
	if len(clusters) > 0 {
		results[n] = matchClusterPatterns(clusters, destName, destServer)
		n++
	}
	if len(namespaces) > 0 {
		results[n] = matchAnyGlob(namespaces, destNamespace)
		n++
	}

	if andOp {
		indeterminate := false
		for _, r := range results[:n] {
			if r == windowNoMatch {
				return windowNoMatch
			}
			if r == windowMatchIndeterminate {
				indeterminate = true
			}
		}
		if indeterminate {
			return windowMatchIndeterminate
		}
		return windowMatch
	}

	indeterminate := false
	for _, r := range results[:n] {
		if r == windowMatch {
			return windowMatch
		}
		if r == windowMatchIndeterminate {
			indeterminate = true
		}
	}
	if indeterminate {
		return windowMatchIndeterminate
	}
	return windowNoMatch
}

func matchClusterPatterns(patterns []string, destName, destServer string) windowMatchResult {
	indeterminate := false
	for _, pattern := range patterns {
		if destName != "" {
			if matched, ok := matchArgoGlob(pattern, destName); !ok {
				indeterminate = true
			} else if matched {
				return windowMatch
			}
		}
		if destServer != "" {
			if matched, ok := matchArgoGlob(pattern, destServer); !ok {
				indeterminate = true
			} else if matched {
				return windowMatch
			}
		}
		if pattern == "*" && (destName != "" || destServer != "") {
			return windowMatch
		}
		// Valid Argo CD Applications set only one of spec.destination.name or
		// spec.destination.server. Only treat an omitted side as indeterminate
		// when pattern could plausibly match that side:
		//   - omitted destName: patterns containing "://" target a cluster
		//     server URL (e.g. "https://*.prod.example.com"), not a cluster name.
		//   - omitted destServer: patterns starting with a literal prefix that
		//     cannot match an http(s):// scheme (e.g. "prod-*") cannot match a
		//     cluster server URL.
		if destName == "" && !looksLikeClusterURL(pattern) {
			indeterminate = true
		}
		if destServer == "" && couldMatchClusterURL(pattern) {
			indeterminate = true
		}
	}
	if indeterminate {
		return windowMatchIndeterminate
	}
	return windowNoMatch
}

func looksLikeClusterURL(pattern string) bool {
	return strings.Contains(pattern, "://")
}

// couldMatchClusterURL reports whether pattern could plausibly match an
// http:// or https:// cluster server URL when spec.destination.server is
// omitted. Literal cluster-name patterns like "prod-eks" or "prod-*" return
// false so unrelated single-field Applications do not collapse to Indeterminate.
func couldMatchClusterURL(pattern string) bool {
	if pattern == "" {
		return false
	}
	if looksLikeClusterURL(pattern) {
		return true
	}
	// Leading glob metacharacters (*, ?, [, {, \) can match a URL scheme.
	switch pattern[0] {
	case '*', '?', '[', '{', '\\':
		return true
	}
	lower := strings.ToLower(pattern)
	// Extract the literal prefix before the first glob metacharacter.
	litEnd := strings.IndexAny(lower, "*?[{\\")
	if litEnd < 0 {
		// Pure literal without "://" cannot be an http(s):// server URL.
		return false
	}
	prefix := lower[:litEnd]
	return strings.HasPrefix("https://", prefix) || strings.HasPrefix("http://", prefix)
}

func matchAnyGlob(patterns []string, value string) windowMatchResult {
	indeterminate := false
	for _, p := range patterns {
		matched, ok := matchArgoGlob(p, value)
		if !ok {
			indeterminate = true
			continue
		}
		if matched {
			return windowMatch
		}
	}
	if indeterminate {
		return windowMatchIndeterminate
	}
	return windowNoMatch
}

// matchArgoGlob matches value against an Argo CD glob pattern using
// github.com/gobwas/glob with no separator — matching upstream Argo CD's
// util/glob.Match. Returns ok=false on compile error so malformed patterns
// fail conservatively to Indeterminate.
func matchArgoGlob(pattern, value string) (matched, ok bool) {
	if pattern == "*" {
		return true, true
	}
	g, err := cachedArgoGlob(pattern)
	if err != nil {
		return false, false
	}
	return g.Match(value), true
}

func (w parsedSyncWindow) tzOffsetAt(utc time.Time) time.Duration {
	_, offsetSeconds := utc.In(w.loc).Zone()
	return time.Duration(offsetSeconds) * time.Second
}

// activeAt returns whether w is active at utc and, when active, the UTC end
// instant of the active occurrence. Uses half-open [start, end) semantics so
// exact start timestamps have no 1-second gap.
func (w parsedSyncWindow) activeAt(utc time.Time) (active bool, endsAt time.Time) {
	utc = utc.UTC()
	off := w.tzOffsetAt(utc)
	nowShifted := utc.Add(off)
	startShifted := w.schedule.Next(nowShifted.Add(-w.duration))
	if startShifted.IsZero() || startShifted.After(nowShifted) {
		return false, time.Time{}
	}
	return true, startShifted.Add(w.duration).Add(-off).UTC()
}

// nextStartAt returns the next UTC start instant strictly after utc.
func (w parsedSyncWindow) nextStartAt(utc time.Time) time.Time {
	utc = utc.UTC()
	off := w.tzOffsetAt(utc)
	nowShifted := utc.Add(off)
	startShifted := w.schedule.Next(nowShifted)
	if startShifted.IsZero() {
		return time.Time{}
	}
	// Re-evaluate the target zone offset at the approximate start instant so a
	// DST shift between now and the next occurrence doesn't drift the UTC time
	// by an hour.
	approxUTC := startShifted.Add(-off).UTC()
	endOff := w.tzOffsetAt(approxUTC)
	return startShifted.Add(-endOff).UTC()
}

// evaluateWindowVerdictAt computes the (autoAllowed, manualAllowed,
// activeFullDeny) verdict at utc with zero heap allocations so it can run
// inside the bounded transition search loop cheaply.
func evaluateWindowVerdictAt(windows []parsedSyncWindow, utc time.Time) (autoAllowed, manualAllowed, activeFullDeny bool) {
	hasActiveDeny := false
	allActiveDeniesManual := true
	hasActiveAllow := false
	hasInactiveAllow := false
	allInactiveAllowsManual := true

	for i := range windows {
		w := windows[i]
		active, _ := w.activeAt(utc)
		if active {
			switch w.kind {
			case "deny":
				hasActiveDeny = true
				if !w.manualSync {
					allActiveDeniesManual = false
				}
			case "allow":
				hasActiveAllow = true
			}
		} else if w.kind == "allow" {
			hasInactiveAllow = true
			if !w.manualSync {
				allInactiveAllowsManual = false
			}
		}
	}

	if hasActiveDeny {
		return false, allActiveDeniesManual, !allActiveDeniesManual
	}
	if hasActiveAllow {
		return true, true, false
	}
	if hasInactiveAllow {
		return false, allInactiveAllowsManual, false
	}
	return true, true, false
}

// collectBlockingDescriptions returns deduplicated operator-authored
// descriptions from the windows currently blocking syncs at utc.
func collectBlockingDescriptions(windows []parsedSyncWindow, utc time.Time) []string {
	var denyDescs, inactiveAllowDescs []string
	hasActiveDeny := false
	hasActiveAllow := false

	for i := range windows {
		w := windows[i]
		active, _ := w.activeAt(utc)
		if active {
			switch w.kind {
			case "deny":
				hasActiveDeny = true
				if w.description != "" {
					denyDescs = append(denyDescs, w.description)
				}
			case "allow":
				hasActiveAllow = true
			}
		} else if w.kind == "allow" && w.description != "" {
			inactiveAllowDescs = append(inactiveAllowDescs, w.description)
		}
	}
	if hasActiveDeny {
		return dedupeStrings(denyDescs)
	}
	if hasActiveAllow {
		return nil
	}
	return dedupeStrings(inactiveAllowDescs)
}

type windowTransition struct {
	at           time.Time
	nextAuto     bool
	nextManual   bool
	nextAutoOpen time.Time
	recheckAt    time.Time
}

const maxWindowTransitionSteps = 64

// findNextWindowTransition steps across candidate schedule boundaries to find
// the next instant when (autoAllowed, manualAllowed) actually changes. When
// auto-sync is blocked and the first change only toggles manualAllowed, it
// continues within the same bounded step budget to also locate NextAutoOpen.
func findNextWindowTransition(windows []parsedSyncWindow, nowUTC time.Time, autoNow, manualNow bool) windowTransition {
	cursor := nowUTC
	var first windowTransition
	foundFirst := false

	for range maxWindowTransitionSteps {
		candidate := earliestBoundaryAfter(windows, cursor)
		if candidate.IsZero() || !candidate.After(cursor) {
			return first
		}
		// Evaluate at the exact half-open [start, end) boundary so sub-second
		// windows are never skipped and DST transitions re-evaluate cleanly.
		nextAuto, nextManual, _ := evaluateWindowVerdictAt(windows, candidate)
		if !foundFirst && (nextAuto != autoNow || nextManual != manualNow) {
			first = windowTransition{
				at:         candidate,
				nextAuto:   nextAuto,
				nextManual: nextManual,
			}
			if nextAuto {
				first.nextAutoOpen = candidate
				return first
			}
			if autoNow {
				return first
			}
			foundFirst = true
		} else if foundFirst && !autoNow && nextAuto {
			first.nextAutoOpen = candidate
			return first
		}
		cursor = candidate
	}
	if foundFirst {
		return first
	}
	return windowTransition{recheckAt: cursor}
}

func earliestBoundaryAfter(windows []parsedSyncWindow, cursor time.Time) time.Time {
	var best time.Time
	consider := func(t time.Time) {
		if t.IsZero() || !t.After(cursor) {
			return
		}
		if best.IsZero() || t.Before(best) {
			best = t
		}
	}
	for i := range windows {
		w := windows[i]
		if active, endsAt := w.activeAt(cursor); active {
			consider(endsAt)
		}
		consider(w.nextStartAt(cursor))
		// Include zone-offset transitions (normalized to UTC) so DST
		// spring-forward/fall-back jumps recompute activeAt and never skip an
		// early or shifted reopening.
		if _, zoneEnd := cursor.In(w.loc).ZoneBounds(); !zoneEnd.IsZero() {
			consider(zoneEnd.UTC())
		}
	}
	return best
}

func stringSliceValue(v any) []string {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func dedupeStrings(in []string) []string {
	if len(in) < 2 {
		return in
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}
