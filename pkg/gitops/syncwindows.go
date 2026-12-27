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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/yaml"
)

var argoSyncWindowCronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

const syncWindowCacheLimit = 1024

var (
	syncWindowLocCache   sync.Map
	syncWindowLocCount   atomic.Int64
	syncWindowSchedCache sync.Map
	syncWindowSchedCount atomic.Int64
	syncWindowGlobCache  sync.Map
	syncWindowGlobCount  atomic.Int64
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
	// robfig/cron/v3 v3.0.1 panics with slice bounds [-1] on "TZ=..." or
	// "CRON_TZ=..." without a separating space. Guard that malformed prefix
	// while still parsing valid inline timezone-prefixed schedules matching
	// upstream Argo CD's syncWindowScheduleParser.
	if (strings.HasPrefix(spec, "TZ=") || strings.HasPrefix(spec, "CRON_TZ=")) && !strings.Contains(spec, " ") {
		err := fmt.Errorf("malformed inline timezone prefix in schedule %q", spec)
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
	// InvalidWindowProject names the AppProject (either Project or an inherited
	// global AppProject) that owns the malformed window reported in
	// InvalidWindowError.
	InvalidWindowProject string
	// BlockingProjects lists the deduplicated AppProject names (local or
	// inherited global) that own the windows currently restricting syncs.
	BlockingProjects []string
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
	sourceProject string
	kind          string
	schedule      cron.Schedule
	duration      time.Duration
	loc           *time.Location
	manualSync    bool
	description   string
}

type windowMatchResult int

const (
	windowNoMatch windowMatchResult = iota
	windowMatch
	windowMatchIndeterminate
)

// ArgoGlobalProjectRule mirrors Argo CD's GlobalProjectSettings in argocd-cm's
// `globalProjects` YAML list. LabelSelector is a value type matching upstream
// util/settings/settings.go so an omitted labelSelector matches every project
// except the global project itself.
type ArgoGlobalProjectRule struct {
	LabelSelector metav1.LabelSelector `json:"labelSelector,omitempty"`
	ProjectName   string               `json:"projectName,omitempty"`
}

// ParseArgoGlobalProjects parses argocd-cm's `globalProjects` YAML field.
// Returns (nil, nil) when the field is absent or blank.
func ParseArgoGlobalProjects(argocdCMData map[string]string) ([]ArgoGlobalProjectRule, error) {
	if len(argocdCMData) == 0 {
		return nil, nil
	}
	raw := strings.TrimSpace(argocdCMData["globalProjects"])
	if raw == "" {
		return nil, nil
	}
	var rules []ArgoGlobalProjectRule
	if err := yaml.Unmarshal([]byte(raw), &rules); err != nil {
		return nil, fmt.Errorf("parse argocd-cm globalProjects: %w", err)
	}
	return rules, nil
}

// ArgoStuckDriftMinDuration is how long an auto-synced Application must sit
// continuously OutOfSync after a successful apply before Radar classifies it as
// a sustained StuckDriftLoop rather than transient post-apply convergence.
const ArgoStuckDriftMinDuration = 5 * time.Minute

// ResolveArgoGlobalProjects resolves matching global AppProjects for project
// in declaration order according to argocd-cm's rules. Upstream Argo CD's
// GetGlobalProjects iterates rules in order and breaks out of the loop on the
// first invalid selector or missing project, retaining the prefix of global
// projects already collected. Returning (inherited, true) on break lets any
// active full deny in the resolved prefix (or project itself) settle the
// verdict while keeping non-full-deny cases conservatively indeterminate.
func ResolveArgoGlobalProjects(project *unstructured.Unstructured, rules []ArgoGlobalProjectRule, getProject func(name string) *unstructured.Unstructured) ([]*unstructured.Unstructured, bool) {
	if project == nil || len(rules) == 0 {
		return nil, false
	}
	projLabels := labels.Set(project.GetLabels())
	projName := project.GetName()
	seen := make(map[string]struct{}, len(rules))
	var inherited []*unstructured.Unstructured
	for _, rule := range rules {
		if rule.ProjectName == projName {
			continue
		}
		sel, err := metav1.LabelSelectorAsSelector(&rule.LabelSelector)
		if err != nil {
			return inherited, true
		}
		if !sel.Matches(projLabels) {
			continue
		}
		if rule.ProjectName == "" {
			return inherited, true
		}
		if _, dup := seen[rule.ProjectName]; dup {
			continue
		}
		seen[rule.ProjectName] = struct{}{}
		if getProject == nil {
			return inherited, true
		}
		gp := getProject(rule.ProjectName)
		if gp == nil {
			return inherited, true
		}
		inherited = append(inherited, gp)
	}
	return inherited, false
}

// ArgoStuckLoopEstablishedBeforeWindow reports whether a StuckDriftLoop was
// already established while auto-sync was permitted — either previously
// confirmed during this continuous OutOfSync episode, or with an uninterrupted
// stretch of at least minDur inside [outOfSyncAt, now] during which evalAt
// permitted auto-sync.
func ArgoStuckLoopEstablishedBeforeWindow(confirmed bool, outOfSyncAt, now time.Time, minDur time.Duration, evalAt func(time.Time) SyncWindowStatus) bool {
	if confirmed {
		return true
	}
	if outOfSyncAt.IsZero() || now.IsZero() || evalAt == nil || now.Before(outOfSyncAt.Add(minDur)) {
		return false
	}
	// Fast path: if the most recent [now-minDur, now] interval was uninterruptedly
	// eligible for auto-sync, the loop is established even if many earlier short
	// freezes would exhaust the forward walk from outOfSyncAt.
	if recentStart := now.Add(-minDur); !recentStart.Before(outOfSyncAt) {
		if st := evalAt(recentStart); st.Evaluated && st.AutoAllowed &&
			(st.NextChange.IsZero() || !st.NextChange.Before(now)) &&
			(st.RecheckAt.IsZero() || !st.RecheckAt.Before(now)) {
			return true
		}
	}
	cursor := outOfSyncAt
	var eligibleStart time.Time
	for range 16 {
		if !cursor.Before(now) {
			return false
		}
		st := evalAt(cursor)
		if !st.Evaluated {
			return false
		}
		if st.AutoAllowed {
			if eligibleStart.IsZero() {
				eligibleStart = cursor
			}
			if !st.NextChange.IsZero() && st.NextChange.Before(now) {
				if !st.NextChange.Before(eligibleStart.Add(minDur)) {
					return true
				}
				cursor = st.NextChange
				eligibleStart = time.Time{}
				continue
			}
			if st.NextChange.IsZero() && !st.RecheckAt.IsZero() && st.RecheckAt.After(cursor) && st.RecheckAt.Before(now) {
				if !st.RecheckAt.Before(eligibleStart.Add(minDur)) {
					return true
				}
				cursor = st.RecheckAt
				continue
			}
			return !now.Before(eligibleStart.Add(minDur))
		}
		eligibleStart = time.Time{}
		nextOpen := st.NextAutoOpen
		if nextOpen.IsZero() && st.NextAutoAllowed {
			nextOpen = st.NextChange
		}
		if nextOpen.IsZero() || !nextOpen.After(cursor) || !nextOpen.Before(now) {
			return false
		}
		cursor = nextOpen
		eligibleStart = nextOpen
	}
	return false
}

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
	return EvaluateArgoSyncWindowsWithInherited(app, project, nil, false, now)
}

// EvaluateArgoSyncWindowsWithInherited evaluates project.spec.syncWindows
// combined with any inherited global AppProjects' spec.syncWindows (as Argo CD
// merges globalProjects from argocd-cm). When hasUnknownInherited is true
// (e.g. argocd-cm or a matching global AppProject could not be read or parsed),
// any known active full deny still settles the current verdict with RecheckAt
// set to when that full deny ceases to hold; all other verdicts fail
// conservatively to Indeterminate rather than ignoring unknown inherited rules.
func EvaluateArgoSyncWindowsWithInherited(app, project *unstructured.Unstructured, inherited []*unstructured.Unstructured, hasUnknownInherited bool, now time.Time) SyncWindowStatus {
	if app == nil || project == nil {
		return SyncWindowStatus{}
	}
	projectName := project.GetName()
	type rawSyncWindow struct {
		sourceProject string
		item          any
	}
	var rawWindows []rawSyncWindow
	appendProjectWindows := func(p *unstructured.Unstructured) {
		if p == nil {
			return
		}
		src := p.GetName()
		rawField, _, _ := unstructured.NestedFieldNoCopy(p.Object, "spec", "syncWindows")
		if items, ok := rawField.([]any); ok && len(items) > 0 {
			for _, it := range items {
				rawWindows = append(rawWindows, rawSyncWindow{sourceProject: src, item: it})
			}
		}
	}
	appendProjectWindows(project)
	for _, gp := range inherited {
		appendProjectWindows(gp)
	}
	if len(rawWindows) == 0 {
		if hasUnknownInherited {
			return SyncWindowStatus{Indeterminate: true, Project: projectName}
		}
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

	nowUTC := now.UTC()
	var matched []parsedSyncWindow
	hasIndeterminate := hasUnknownInherited
	var invalidErr error
	var invalidProject string

	for _, rw := range rawWindows {
		m, ok := rw.item.(map[string]any)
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
			pw, outcome, err := parseSyncWindow(m)
			if err != nil {
				if invalidErr == nil {
					invalidErr = err
					invalidProject = rw.sourceProject
				}
				continue
			}
			switch outcome {
			case parsedWindowIgnore:
				continue
			case parsedWindowIndeterminate:
				hasIndeterminate = true
				continue
			}
			pw.sourceProject = rw.sourceProject
			// Schedules with no occurrence in robfig/cron's 5-year horizon (e.g.
			// "0 0 31 2 *") return zero time from Next, which Argo CD evaluates
			// differently from a normal inactive window. Fail conservatively to
			// indeterminate rather than predicting an opposite verdict.
			if pw.duration > 0 {
				off := pw.tzOffsetAt(nowUTC)
				if pw.schedule.Next(nowUTC.Add(off).Add(-pw.duration)).IsZero() {
					hasIndeterminate = true
					continue
				}
			}
			matched = append(matched, pw)
		}
	}

	// Upstream Argo CD's CanSync returns false + error when any matching window
	// has an invalid schedule or duration, blocking both auto and manual syncs
	// until the AppProject is fixed.
	if invalidErr != nil {
		owner := invalidProject
		if owner == "" {
			owner = projectName
		}
		var blocking []string
		if owner != "" {
			blocking = []string{owner}
		}
		return SyncWindowStatus{
			Evaluated:            true,
			Indeterminate:        hasIndeterminate,
			Project:              projectName,
			HasMatchingWindows:   true,
			AutoAllowed:          false,
			ManualAllowed:        false,
			InvalidWindowError:   invalidErr.Error(),
			InvalidWindowProject: invalidProject,
			BlockingProjects:     blocking,
		}
	}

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
	descs, blockingProjects := collectBlockingDetails(matched, nowUTC)

	// An indeterminate window could alter any verdict except a definitive full
	// deny from a known active deny window (an active deny beats any allow
	// window, whereas an inactive allow could be overridden by an indeterminate
	// active allow window). Recheck at the earliest boundary where the known
	// active full deny ceases to hold — not a later inactive-allow transition,
	// since an indeterminate sibling can alter the verdict as soon as the full
	// deny ends.
	if hasIndeterminate {
		if activeFullDeny {
			recheckAt := findActiveFullDenyEnd(matched, nowUTC)
			return SyncWindowStatus{
				Evaluated:          true,
				Indeterminate:      true,
				Project:            projectName,
				HasMatchingWindows: true,
				AutoAllowed:        false,
				ManualAllowed:      false,
				RecheckAt:          recheckAt,
				Descriptions:       descs,
				BlockingProjects:   blockingProjects,
			}
		}
		return SyncWindowStatus{
			Indeterminate: true,
			Project:       projectName,
			RecheckAt:     findNextFullDenyStart(matched, nowUTC),
		}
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
		BlockingProjects:   blockingProjects,
	}
}

type parsedWindowOutcome int

const (
	parsedWindowOK parsedWindowOutcome = iota
	parsedWindowIgnore
	parsedWindowIndeterminate
)

func isHostLocalTimezone(tz string) bool {
	return tz == "Local"
}

func inlineScheduleHasLocalTZ(schedStr string) bool {
	for _, prefix := range []string{"TZ=", "CRON_TZ="} {
		if strings.HasPrefix(schedStr, prefix) {
			rest := schedStr[len(prefix):]
			if sp := strings.IndexByte(rest, ' '); sp > 0 {
				return isHostLocalTimezone(rest[:sp])
			}
		}
	}
	return false
}

// parseSyncWindow parses a matching sync window according to upstream Argo CD's
// CanSync / Active semantics:
//   - schedule and duration parse errors block all syncs (returned as err).
//   - timeZone: "Local" (or inline TZ=Local) resolves against the Argo CD
//     controller's container timezone, which Radar cannot infer from its own
//     host timezone -> returns parsedWindowIndeterminate.
//   - unknown kind (neither "allow" nor "deny") is ignored by Argo CD's CanSync
//     after schedule/duration parsing -> returns parsedWindowIgnore.
//   - duration <= 0 parses cleanly in Go and is never active (never blocks).
func parseSyncWindow(m map[string]any) (parsedSyncWindow, parsedWindowOutcome, error) {
	schedStr := StringValue(m["schedule"])
	if strings.TrimSpace(schedStr) == "" {
		return parsedSyncWindow{}, parsedWindowOK, fmt.Errorf("empty sync window schedule")
	}
	sched, err := cachedSyncWindowSchedule(schedStr)
	if err != nil {
		return parsedSyncWindow{}, parsedWindowOK, fmt.Errorf("parse schedule %q: %w", schedStr, err)
	}
	// Pass raw duration string without trimming, matching upstream Argo CD's
	// time.ParseDuration(w.Duration) (so "1h " is a blocking parse error).
	durStr := StringValue(m["duration"])
	dur, err := time.ParseDuration(durStr)
	if err != nil {
		return parsedSyncWindow{}, parsedWindowOK, fmt.Errorf("invalid duration %q", durStr)
	}
	// Compare kind and load timeZone raw (without trimming), matching upstream
	// Argo CD's exact kind checks and time.LoadLocation(w.TimeZone) semantics.
	kind := StringValue(m["kind"])
	if kind != "allow" && kind != "deny" {
		return parsedSyncWindow{}, parsedWindowIgnore, nil
	}
	tzStr := StringValue(m["timeZone"])
	if isHostLocalTimezone(tzStr) || inlineScheduleHasLocalTZ(schedStr) {
		return parsedSyncWindow{}, parsedWindowIndeterminate, nil
	}
	loc := cachedSyncWindowLocation(tzStr)
	manualSync, _ := m["manualSync"].(bool)
	return parsedSyncWindow{
		kind:        kind,
		schedule:    sched,
		duration:    dur,
		loc:         loc,
		manualSync:  manualSync,
		description: strings.TrimSpace(StringValue(m["description"])),
	}, parsedWindowOK, nil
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
	if w.duration <= 0 {
		return false, time.Time{}
	}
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
	if w.duration <= 0 {
		return time.Time{}
	}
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

// collectBlockingDetails returns deduplicated operator-authored descriptions
// and owning AppProject names from the windows currently blocking syncs at utc.
func collectBlockingDetails(windows []parsedSyncWindow, utc time.Time) (descriptions, blockingProjects []string) {
	var denyDescs, denyProjs, inactiveAllowDescs, inactiveAllowProjs []string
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
				if w.sourceProject != "" {
					denyProjs = append(denyProjs, w.sourceProject)
				}
			case "allow":
				hasActiveAllow = true
			}
		} else if w.kind == "allow" {
			if w.description != "" {
				inactiveAllowDescs = append(inactiveAllowDescs, w.description)
			}
			if w.sourceProject != "" {
				inactiveAllowProjs = append(inactiveAllowProjs, w.sourceProject)
			}
		}
	}
	if hasActiveDeny {
		return dedupeStrings(denyDescs), dedupeStrings(denyProjs)
	}
	if hasActiveAllow {
		return nil, nil
	}
	return dedupeStrings(inactiveAllowDescs), dedupeStrings(inactiveAllowProjs)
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

// findActiveFullDenyEnd returns the earliest boundary after nowUTC at which no
// known full-deny (kind=deny, manualSync=false) window remains active, bounded
// by maxWindowTransitionSteps. Used when an active full deny coexists with an
// indeterminate sibling or unknown inherited global project.
func findActiveFullDenyEnd(windows []parsedSyncWindow, nowUTC time.Time) time.Time {
	cursor := nowUTC
	for range maxWindowTransitionSteps {
		candidate := earliestBoundaryAfter(windows, cursor)
		if candidate.IsZero() || !candidate.After(cursor) {
			return time.Time{}
		}
		_, _, stillFullDeny := evaluateWindowVerdictAt(windows, candidate)
		if !stillFullDeny {
			return candidate
		}
		cursor = candidate
	}
	return cursor
}

// findNextFullDenyStart returns the earliest start instant strictly after
// nowUTC among known full-deny (kind=deny, manualSync=false) windows, or zero
// if none exist. Used as an independent refresh hint while overall policy is
// indeterminate so idle views wake up when a known local full deny begins.
func findNextFullDenyStart(windows []parsedSyncWindow, nowUTC time.Time) time.Time {
	var best time.Time
	consider := func(t time.Time) {
		if t.IsZero() || !t.After(nowUTC) {
			return
		}
		if best.IsZero() || t.Before(best) {
			best = t
		}
	}
	for i := range windows {
		w := windows[i]
		if w.kind != "deny" || w.manualSync {
			continue
		}
		consider(w.nextStartAt(nowUTC))
		// Include zone-offset transitions so DST fall-back repeated local hours
		// trigger a recheck at the zone boundary rather than skipping to next day.
		if _, zoneEnd := nowUTC.In(w.loc).ZoneBounds(); !zoneEnd.IsZero() {
			consider(zoneEnd.UTC())
		}
	}
	return best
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
