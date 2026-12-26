package gitops

import (
	"fmt"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/robfig/cron/v3"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

var argoSyncWindowCronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// SyncWindowStatus summarizes how an AppProject's spec.syncWindows govern an
// Argo CD Application at a single instant.
//
// Evaluated is false when the project was absent or no definitive reading
// could be established (Indeterminate=true: malformed window, unsupported glob
// syntax, or a cluster selector that cannot be matched against spec.destination
// alone). Callers must treat Evaluated=false as unknown — never as allowed or
// blocked.
type SyncWindowStatus struct {
	Evaluated          bool   `json:"-"`
	Indeterminate      bool   `json:"-"`
	Project            string `json:"project,omitempty"`
	HasMatchingWindows bool   `json:"-"`
	AutoAllowed        bool   `json:"-"`
	ManualAllowed      bool   `json:"-"`
	// NextChange is the next instant (UTC) at which the window verdict changes
	// — either when a blocked sync next becomes allowed, or when an allowed
	// app with matching windows next becomes restricted. Zero when unknown or
	// unbounded.
	NextChange time.Time `json:"-"`
	// NextAutoAllowed and NextManualAllowed carry the verdict immediately after
	// NextChange (valid when !NextChange.IsZero()), so callers can distinguish
	// full reopening from manual-only opening or a stricter window starting.
	NextAutoAllowed   bool `json:"-"`
	NextManualAllowed bool `json:"-"`
	// RecheckAt is set when overlapping schedules exhausted the bounded
	// transition search without a verified change, giving the UI a safe wake-up
	// timestamp without advertising an unverified reopening time.
	RecheckAt time.Time `json:"-"`
	// Descriptions carry operator-authored blocking window descriptions when
	// present, for diagnostic context.
	Descriptions []string `json:"-"`
}

// ArgoAppProjectLocation returns the namespace and name of the AppProject that
// governs app. It requires status.controllerNamespace to be populated so Radar
// never guesses ownership across namespaces when multiple Argo CD installations
// exist or an Application lives outside the control plane.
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
	syncOverrun bool
	description string
}

type windowMatchResult int

const (
	windowNoMatch windowMatchResult = iota
	windowMatch
	windowMatchIndeterminate
)

// EvaluateArgoSyncWindows evaluates project.spec.syncWindows against app at
// now, following upstream Argo CD's SyncWindows.Matches and CanSync semantics.
func EvaluateArgoSyncWindows(app, project *unstructured.Unstructured, now time.Time) SyncWindowStatus {
	if app == nil || project == nil {
		return SyncWindowStatus{}
	}
	projectName := project.GetName()
	rawWindows, _, _ := unstructured.NestedSlice(project.Object, "spec", "syncWindows")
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
				hasIndeterminate = true
				continue
			}
			matched = append(matched, pw)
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

	autoAllowed, manualAllowed, activeFullDeny, descs := evaluateWindowsAt(matched, nowUTC)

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
	// robfig/cron/v3 v3.0.1 panics with slice bounds [-1] on "TZ=..." /
	// "CRON_TZ=..." without a following space, and Argo CD uses spec.timeZone
	// rather than inline cron TZ prefixes. Reject them so malformed schedules
	// fail indeterminate cleanly.
	upperSched := strings.ToUpper(schedStr)
	if strings.HasPrefix(upperSched, "TZ=") || strings.HasPrefix(upperSched, "CRON_TZ=") {
		return parsedSyncWindow{}, fmt.Errorf("unsupported inline timezone prefix in schedule %q", schedStr)
	}
	sched, err := argoSyncWindowCronParser.Parse(schedStr)
	if err != nil {
		return parsedSyncWindow{}, fmt.Errorf("parse schedule %q: %w", schedStr, err)
	}
	durStr := strings.TrimSpace(StringValue(m["duration"]))
	dur, err := time.ParseDuration(durStr)
	if err != nil || dur <= 0 {
		return parsedSyncWindow{}, fmt.Errorf("invalid duration %q", durStr)
	}
	tzName := strings.TrimSpace(StringValue(m["timeZone"]))
	loc := time.UTC
	if tzName != "" && tzName != "UTC" {
		loaded, err := time.LoadLocation(tzName)
		if err != nil {
			return parsedSyncWindow{}, fmt.Errorf("unknown timeZone %q: %w", tzName, err)
		}
		loc = loaded
	}
	manualSync, _ := m["manualSync"].(bool)
	syncOverrun, _ := m["syncOverrun"].(bool)
	return parsedSyncWindow{
		kind:        kind,
		schedule:    sched,
		duration:    dur,
		loc:         loc,
		manualSync:  manualSync,
		syncOverrun: syncOverrun,
		description: strings.TrimSpace(StringValue(m["description"])),
	}, nil
}

// matchSyncWindow mirrors Argo CD's SyncWindows.Matches semantics:
//   - empty selectors match nothing
//   - useAndOperator=false (default): matches if any non-empty selector list matches
//   - useAndOperator=true: matches only if every non-empty selector list matches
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

	var results []windowMatchResult
	if len(apps) > 0 {
		results = append(results, matchAnyGlob(apps, appName))
	}
	if len(clusters) > 0 {
		results = append(results, matchClusterPatterns(clusters, destName, destServer))
	}
	if len(namespaces) > 0 {
		results = append(results, matchAnyGlob(namespaces, destNamespace))
	}

	if andOp {
		indeterminate := false
		for _, r := range results {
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
	for _, r := range results {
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
		// Argo resolves cluster name <-> server through its cluster Secrets
		// before matching. If spec.destination only sets one of them and the
		// pattern could target the omitted form (including wildcard patterns
		// such as "*example.com" that lack "://"), we cannot prove a non-match.
		hasWildcard := strings.ContainsAny(pattern, "*?[")
		if destName == "" && (!looksLikeClusterURL(pattern) || hasWildcard) {
			indeterminate = true
		}
		if destServer == "" && (looksLikeClusterURL(pattern) || hasWildcard) {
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

// matchArgoGlob matches value against an Argo CD glob pattern (gobwas/glob
// with no path separator: `*`, `?`, `[class]`). Returns ok=false for syntax we
// do not evaluate (such as `{a,b}` brace alternation or malformed `[` brackets)
// so callers fail indeterminate rather than guessing.
func matchArgoGlob(pattern, value string) (matched, ok bool) {
	if pattern == "*" {
		return true, true
	}
	if strings.ContainsAny(pattern, "{}") {
		return false, false
	}
	return matchGlobRunes([]rune(pattern), []rune(value))
}

func matchGlobRunes(pat, val []rune) (bool, bool) {
	// Validate bracket expressions up front so malformed syntax is never
	// masked by an early mismatch.
	for i := 0; i < len(pat); i++ {
		switch pat[i] {
		case '\\':
			if i+1 < len(pat) {
				i++
			}
		case '[':
			end, ok := findClassEnd(pat, i)
			if !ok {
				return false, false
			}
			i = end
		}
	}

	pi, vi := 0, 0
	starP, starV := -1, -1
	for vi < len(val) {
		if pi < len(pat) {
			switch pat[pi] {
			case '*':
				starP = pi
				starV = vi
				pi++
				continue
			case '?':
				pi++
				vi++
				continue
			case '\\':
				if pi+1 < len(pat) && pat[pi+1] == val[vi] {
					pi += 2
					vi++
					continue
				}
			case '[':
				end, _ := findClassEnd(pat, pi)
				if matchCharClass(pat[pi+1:end], val[vi]) {
					pi = end + 1
					vi++
					continue
				}
			default:
				if pat[pi] == val[vi] {
					pi++
					vi++
					continue
				}
			}
		}
		if starP >= 0 {
			starV++
			vi = starV
			pi = starP + 1
			continue
		}
		return false, true
	}
	for pi < len(pat) && pat[pi] == '*' {
		pi++
	}
	return pi == len(pat), true
}

func findClassEnd(pat []rune, start int) (int, bool) {
	i := start + 1
	if i < len(pat) && (pat[i] == '!' || pat[i] == '^') {
		i++
	}
	if i >= len(pat) {
		return 0, false
	}
	// A leading ']' is part of the class in POSIX/gobwas globs.
	if pat[i] == ']' {
		i++
	}
	for ; i < len(pat); i++ {
		if pat[i] == ']' {
			return i, true
		}
	}
	return 0, false
}

func matchCharClass(class []rune, r rune) bool {
	negated := false
	if len(class) > 0 && (class[0] == '!' || class[0] == '^') {
		negated = true
		class = class[1:]
	}
	found := false
	for i := 0; i < len(class); i++ {
		if i+2 < len(class) && class[i+1] == '-' {
			lo, hi := class[i], class[i+2]
			if r >= lo && r <= hi {
				found = true
				break
			}
			i += 2
			continue
		}
		if class[i] == r {
			found = true
			break
		}
	}
	if negated {
		return !found
	}
	return found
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

func evaluateWindowsAt(windows []parsedSyncWindow, utc time.Time) (autoAllowed, manualAllowed, activeFullDeny bool, blockingDescriptions []string) {
	var activeDenies, inactiveAllows []parsedSyncWindow
	hasActiveAllow := false

	for _, w := range windows {
		active, _ := w.activeAt(utc)
		if active {
			switch w.kind {
			case "deny":
				activeDenies = append(activeDenies, w)
			case "allow":
				hasActiveAllow = true
			}
		} else if w.kind == "allow" {
			inactiveAllows = append(inactiveAllows, w)
		}
	}

	if len(activeDenies) > 0 {
		allManual := true
		for _, w := range activeDenies {
			if !w.manualSync {
				allManual = false
			}
			if w.description != "" {
				blockingDescriptions = append(blockingDescriptions, w.description)
			}
		}
		return false, allManual, !allManual, dedupeStrings(blockingDescriptions)
	}

	if hasActiveAllow {
		return true, true, false, nil
	}

	if len(inactiveAllows) > 0 {
		allManual := true
		for _, w := range inactiveAllows {
			if !w.manualSync {
				allManual = false
			}
			if w.description != "" {
				blockingDescriptions = append(blockingDescriptions, w.description)
			}
		}
		return false, allManual, false, dedupeStrings(blockingDescriptions)
	}

	return true, true, false, nil
}

type windowTransition struct {
	at         time.Time
	nextAuto   bool
	nextManual bool
	recheckAt  time.Time
}

const maxWindowTransitionSteps = 64

// findNextWindowTransition steps across candidate schedule boundaries to find
// the next instant when the (autoAllowed, manualAllowed) verdict actually
// changes. Bounded to maxWindowTransitionSteps so overlapping schedules never
// loop indefinitely; when exhausted, sets recheckAt so the UI still wakes up to
// re-evaluate without claiming an unverified reopening time.
func findNextWindowTransition(windows []parsedSyncWindow, nowUTC time.Time, autoNow, manualNow bool) windowTransition {
	cursor := nowUTC
	for range maxWindowTransitionSteps {
		candidate := earliestBoundaryAfter(windows, cursor)
		if candidate.IsZero() || !candidate.After(cursor) {
			return windowTransition{}
		}
		// Evaluate at the exact half-open [start, end) boundary so sub-second
		// windows are never skipped and DST transitions re-evaluate cleanly.
		nextAuto, nextManual, _, _ := evaluateWindowsAt(windows, candidate)
		if nextAuto != autoNow || nextManual != manualNow {
			return windowTransition{
				at:         candidate,
				nextAuto:   nextAuto,
				nextManual: nextManual,
			}
		}
		cursor = candidate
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
	for _, w := range windows {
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
