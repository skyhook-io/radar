package mcp

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
)

func TestCapMultiPodLogBundles_UnderBudgetUnchanged(t *testing.T) {
	current := []podLogEntry{{
		Pod:       "api-0",
		Container: "api",
		Logs:      aicontext.FilteredLogs{Lines: []string{"ERROR small failure"}, TotalLines: 1, MatchedLines: 1},
	}}
	previous := []podLogEntry{{Pod: "api-0", Container: "api", Error: "previous terminated container not found"}}

	got, stats := capMultiPodLogBundles(current, previous)
	if stats.Truncated {
		t.Fatal("small bundles must not be marked truncated")
	}
	if !reflect.DeepEqual(got, [][]podLogEntry{current, previous}) {
		t.Fatalf("small bundles changed: %#v", got)
	}
}

func TestCapMultiPodLogBundles_BreadthFirstAcrossDiagnoseStreams(t *testing.T) {
	line := strings.Repeat("x", 4095)
	entry := func(pod string) podLogEntry {
		return podLogEntry{
			Pod:       pod,
			Container: "app",
			Logs:      aicontext.FilteredLogs{Lines: []string{line, line, line, line}, TotalLines: 4, MatchedLines: 4},
		}
	}

	got, stats := capMultiPodLogBundles(
		[]podLogEntry{entry("api-0"), entry("api-1")},
		[]podLogEntry{entry("api-2")},
	)
	if !stats.Truncated {
		t.Fatal("oversized diagnose current+previous bundle must be truncated")
	}
	if stats.TotalPods != 3 || stats.ShownPods != 3 {
		t.Fatalf("breadth lost: shown %d of %d pods", stats.ShownPods, stats.TotalPods)
	}
	if stats.ShownLines != 8 || stats.TotalLines != 12 {
		t.Fatalf("lines = %d of %d, want 8 of 12", stats.ShownLines, stats.TotalLines)
	}
	for bundleIndex, bundle := range got {
		for _, logEntry := range bundle {
			if len(logEntry.Logs.Lines) < 2 {
				t.Fatalf("bundle %d pod %s received only %d lines", bundleIndex, logEntry.Pod, len(logEntry.Logs.Lines))
			}
		}
	}
	if got[0][0].Logs.Lines[0] != line || got[1][0].Logs.Lines[0] != line {
		t.Fatal("returned log content changed")
	}

	shownBytes := 0
	for _, bundle := range got {
		for _, logEntry := range bundle {
			for _, returnedLine := range logEntry.Logs.Lines {
				shownBytes += len(returnedLine) + 1
			}
		}
	}
	if shownBytes > maxMultiPodLogBundleBytes {
		t.Fatalf("returned line payload is %d bytes, cap is %d", shownBytes, maxMultiPodLogBundleBytes)
	}

	hint := multiPodLogBundleNarrowHint("prod", stats, stats.FirstOmittedBundle == 1)
	for _, want := range []string{"truncated", "showing 8 of 12 lines across 3 pods", "32 KiB", "aggregate log-content cap", "get_pod_logs", `namespace="prod"`, `name="api-2"`, `container="app"`, "previous=true", "inspect the omitted stream", "since=", "grep="} {
		if !strings.Contains(hint, want) {
			t.Errorf("hint %q missing %q", hint, want)
		}
	}
}

func TestCapMultiPodLogBundles_LongLineDoesNotStarveOtherPods(t *testing.T) {
	logs := []podLogEntry{
		{Pod: "oversized", Container: "app", Logs: aicontext.FilteredLogs{Lines: []string{strings.Repeat("x", maxMultiPodLogBundleBytes+1)}}},
		{Pod: "useful", Container: "app", Logs: aicontext.FilteredLogs{Lines: []string{"ERROR connection refused", "WARN retrying"}}},
	}

	got, stats := capMultiPodLogBundles(logs)
	if !stats.Truncated || stats.FirstOmittedPod != "oversized" {
		t.Fatalf("stats = %+v, want oversized pod reported as omitted", stats)
	}
	if len(got[0][0].Logs.Lines) != 0 {
		t.Fatalf("over-cap line must be omitted whole, got %d lines", len(got[0][0].Logs.Lines))
	}
	if !reflect.DeepEqual(got[0][1].Logs.Lines, logs[1].Logs.Lines) {
		t.Fatalf("shorter pod lines were starved: %#v", got[0][1].Logs.Lines)
	}
	hint := multiPodLogBundleNarrowHint("prod", stats, false)
	for _, want := range []string{"showing logs from 1 of 2 pods", `container="app"`, "previous=false"} {
		if !strings.Contains(hint, want) {
			t.Errorf("hint %q missing %q", hint, want)
		}
	}
}

func TestTruncateLargeConfigMapData(t *testing.T) {
	small := map[string]any{"data": map[string]any{"k": "v"}}
	if _, note := truncateLargeConfigMapData(small); note != "" {
		t.Fatalf("small ConfigMap must pass untouched, got note %q", note)
	}

	big := strings.Repeat("x", 20*1024)
	payload := map[string]any{"data": map[string]any{"init.sql": big, "small": "v"}}
	out, note := truncateLargeConfigMapData(payload)
	if note == "" {
		t.Fatal("large ConfigMap must produce a truncation note")
	}
	data := out.(map[string]any)["data"].(map[string]any)
	v := data["init.sql"].(string)
	if len(v) >= len(big) {
		t.Fatalf("value not truncated: %d bytes", len(v))
	}
	if !strings.Contains(v, "[truncated by radar:") {
		t.Fatalf("truncated value lacks the explicit marker: %q", v[len(v)-100:])
	}
	if data["small"] != "v" {
		t.Fatalf("small value must be untouched, got %v", data["small"])
	}
	if !strings.Contains(note, "init.sql") {
		t.Fatalf("note must name truncated keys: %q", note)
	}

	// Non-map payloads pass through.
	if _, note := truncateLargeConfigMapData("raw"); note != "" {
		t.Fatal("non-map payload must pass through")
	}
}

// Many medium values can blow the total budget without any single value
// crossing the 8KB per-value cap — the guard must tighten the cap so the
// payload still shrinks toward the budget instead of passing through whole.
func TestTruncateLargeConfigMapData_ManyMediumValues(t *testing.T) {
	data := map[string]any{}
	for i := 0; i < 10; i++ {
		data[fmt.Sprintf("part-%d", i)] = strings.Repeat("x", 3*1024)
	}
	out, note := truncateLargeConfigMapData(map[string]any{"data": data})
	if note == "" {
		t.Fatal("30KB of medium values must trigger the guard")
	}
	got := out.(map[string]any)["data"].(map[string]any)
	totalAfter := 0
	for k, v := range got {
		s := v.(string)
		totalAfter += len(s)
		if !strings.Contains(s, "[truncated by radar:") {
			t.Fatalf("value %s not truncated: %d bytes", k, len(s))
		}
	}
	// 10 values capped near totalBudget/10 plus markers — far below the raw 30KB.
	if totalAfter > configMapGuardTotalBytes+10*200 {
		t.Fatalf("payload still %d bytes after truncation", totalAfter)
	}
}

// When every value sits under the truncation floor but the total is still
// over budget (many tiny keys), the guard can't shrink anything — it must
// still warn rather than stay silent about a large payload.
func TestTruncateLargeConfigMapData_ManyTinyValuesWarnOnly(t *testing.T) {
	data := map[string]any{}
	for i := 0; i < 40; i++ {
		data[fmt.Sprintf("tiny-%d", i)] = strings.Repeat("x", 500)
	}
	out, note := truncateLargeConfigMapData(map[string]any{"data": data})
	if note == "" {
		t.Fatal("20KB of tiny values must still produce a size warning")
	}
	if strings.Contains(note, "truncated to") {
		t.Fatalf("note claims truncation but nothing should shrink: %q", note)
	}
	for k, v := range out.(map[string]any)["data"].(map[string]any) {
		if len(v.(string)) != 500 {
			t.Fatalf("value %s modified: %d bytes", k, len(v.(string)))
		}
	}
}

// Values just above the truncation floor must never grow: keeping valueCap
// bytes plus the ~60B marker can exceed a 540B original. The guard must leave
// them intact and warn rather than enlarge the payload while claiming to cut.
func TestTruncateLargeConfigMapData_NeverEnlarges(t *testing.T) {
	data := map[string]any{}
	for i := 0; i < 40; i++ {
		data[fmt.Sprintf("near-floor-%d", i)] = strings.Repeat("x", 540) // > 512 cap, < cap+marker
	}
	in := map[string]any{"data": data}
	before := 0
	for _, v := range data {
		before += len(v.(string))
	}
	out, note := truncateLargeConfigMapData(in)
	if note == "" {
		t.Fatal("over-budget payload must still warn")
	}
	after := 0
	for k, v := range out.(map[string]any)["data"].(map[string]any) {
		s := v.(string)
		after += len(s)
		if len(s) != 540 {
			t.Fatalf("value %s changed to %d bytes — truncation enlarged or altered a near-floor value", k, len(s))
		}
	}
	if after > before {
		t.Fatalf("payload grew from %d to %d bytes", before, after)
	}
}

// binaryData counts toward the size guard too — base64 blobs (cert bundles,
// jars) are routinely the largest ConfigMap payloads.
func TestTruncateLargeConfigMapData_BinaryData(t *testing.T) {
	blob := strings.Repeat("A", 20*1024)
	payload := map[string]any{
		"data":       map[string]any{"small": "v"},
		"binaryData": map[string]any{"bundle.jks": blob},
	}
	out, note := truncateLargeConfigMapData(payload)
	if note == "" {
		t.Fatal("large binaryData must produce a truncation note")
	}
	bin := out.(map[string]any)["binaryData"].(map[string]any)
	v := bin["bundle.jks"].(string)
	if len(v) >= len(blob) {
		t.Fatalf("binaryData value not truncated: %d bytes", len(v))
	}
	if !strings.Contains(v, "[truncated by radar:") {
		t.Fatal("truncated binaryData value lacks the explicit marker")
	}
	if !strings.Contains(note, "bundle.jks") {
		t.Fatalf("note must name the truncated key: %q", note)
	}
	if data := out.(map[string]any)["data"].(map[string]any); data["small"] != "v" {
		t.Fatalf("small data value must be untouched, got %v", data["small"])
	}
}

func TestKindMatchesProbe(t *testing.T) {
	cases := []struct {
		requested string
		probe     string
		want      bool
	}{
		{"deployment", "Deployment", true},
		{"deployments", "Deployment", true},
		{"Deployment", "Deployment", true},
		{"statefulset", "Deployment", false},
		{"services", "Service", true},
	}
	for _, tt := range cases {
		if got := kindMatchesProbe(tt.requested, tt.probe); got != tt.want {
			t.Errorf("kindMatchesProbe(%q,%q) = %v, want %v", tt.requested, tt.probe, got, tt.want)
		}
	}
}

// A wrong-kind guess must come back with the corrected retry call.
func TestNotFoundSuggestion_WrongKind(t *testing.T) {
	client := k8sfake.NewSimpleClientset(&appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "postgresql", Namespace: "shop"},
	})
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)

	s := notFoundSuggestion(context.Background(), "statefulset", "shop", "postgresql")
	if !strings.Contains(s, "found Deployment shop/postgresql") || !strings.Contains(s, "kind=deployment") {
		t.Fatalf("suggestion = %q, want Deployment kind correction", s)
	}

	// Same kind, wrong namespace → namespace correction.
	s = notFoundSuggestion(context.Background(), "deployment", "prod", "postgresql")
	if !strings.Contains(s, "namespace=shop") {
		t.Fatalf("suggestion = %q, want namespace correction", s)
	}

	// Nothing similar → no suggestion.
	if s := notFoundSuggestion(context.Background(), "deployment", "shop", "nonexistent"); s != "" {
		t.Fatalf("expected empty suggestion, got %q", s)
	}
}

// Cross-namespace suggestions must never reveal a resource in a namespace the
// caller can't read — a not-found error would otherwise become an existence
// oracle across RBAC boundaries.
func TestNotFoundSuggestion_CrossNamespaceRBACGated(t *testing.T) {
	client := k8sfake.NewSimpleClientset(&appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "postgresql", Namespace: "secret-ns"},
	})
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)

	restricted := withTestUserPerms(t, "intruder", nil, []string{"shop"})
	if s := notFoundSuggestion(restricted, "deployment", "shop", "postgresql"); s != "" {
		t.Fatalf("suggestion leaked a resource in an inaccessible namespace: %q", s)
	}

	// The same lookup by a user who CAN read secret-ns gets the correction.
	permitted := withTestUserPerms(t, "operator", nil, []string{"shop", "secret-ns"})
	s := notFoundSuggestion(permitted, "deployment", "shop", "postgresql")
	if !strings.Contains(s, "namespace=secret-ns") {
		t.Fatalf("suggestion = %q, want namespace correction for permitted user", s)
	}
}

func TestCapMultiPodLogBundles_ProtectsPinnedFatalAndSkipsOversizedTail(t *testing.T) {
	// 10 noisy pods each with long WARN lines and 10 raw Tail lines, plus 1 pod
	// with an early pinned FATAL line — the FATAL must survive the 32 KiB cap
	// and raw Tail lines must never evict it.
	pad := strings.Repeat("word ", 80)
	noisy := make([]podLogEntry, 0, 10)
	for i := 0; i < 10; i++ {
		var raw strings.Builder
		for j := 0; j < 10; j++ {
			fmt.Fprintf(&raw, "2026-09-29T05:00:%02dZ WARN noisy %d-%d %s\n", j, i, j, pad)
		}
		for j := 0; j < 10; j++ {
			fmt.Fprintf(&raw, "2026-09-29T05:01:%02dZ INFO tail %d-%d %s\n", j, i, j, pad)
		}
		e := podLogEntry{Pod: fmt.Sprintf("noisy-%02d", i), Container: "app"}
		populatePodLogEntry(&e, raw.String(), "")
		noisy = append(noisy, e)
	}
	var fatalRaw strings.Builder
	fatalRaw.WriteString("2026-09-29T05:00:00Z RuntimeError: NCCL error: unhandled cuda error\n")
	for j := 0; j < 15; j++ {
		fmt.Fprintf(&fatalRaw, "2026-09-29T05:01:%02dZ WARN later warning %d %s\n", j, j, pad)
	}
	fatalEntry := podLogEntry{Pod: "vllm-0", Container: "server"}
	populatePodLogEntry(&fatalEntry, fatalRaw.String(), "")

	got, stats := capMultiPodLogBundles(noisy, []podLogEntry{fatalEntry})
	if !stats.Truncated {
		t.Fatal("expected bundle over 32 KiB to be truncated")
	}
	if !strings.Contains(strings.Join(got[1][0].Logs.Lines, "\n"), "NCCL error") {
		t.Fatalf("pinned fatal line was evicted under 32 KiB cap: %#v", got[1][0].Logs.Lines)
	}

	// An oversized final line in a stream must be skipped without blocking
	// earlier shorter lines in the same stream.
	hugeFinal := podLogEntry{
		Pod:       "mixed",
		Container: "app",
		Logs: aicontext.FilteredLogs{
			Lines: []string{
				"ERROR earlier short line",
				strings.Repeat("z", maxMultiPodLogBundleBytes+10),
			},
		},
	}
	gotMixed, statsMixed := capMultiPodLogBundles([]podLogEntry{hugeFinal})
	if !statsMixed.Truncated {
		t.Fatal("expected oversized line to mark bundle truncated")
	}
	if !reflect.DeepEqual(gotMixed[0][0].Logs.Lines, []string{"ERROR earlier short line"}) {
		t.Fatalf("oversized final line blocked earlier useful line: %#v", gotMixed[0][0].Logs.Lines)
	}

	// Omission sentinels must never appear as orphans after aggregate capping.
	withSentinel := podLogEntry{
		Pod:       "sentinel-pod",
		Container: "app",
		Logs: aicontext.FilteredLogs{
			Lines: []string{
				"ERROR head " + strings.Repeat("a", 20000),
				"... (10 lines omitted) ...",
				"ERROR tail " + strings.Repeat("b", 20000),
			},
		},
	}
	gotSentinel, _ := capMultiPodLogBundles([]podLogEntry{withSentinel})
	for _, line := range gotSentinel[0][0].Logs.Lines {
		if aicontext.IsOmittedLogSentinel(line) {
			t.Fatalf("orphan omission sentinel survived aggregate cap: %#v", gotSentinel[0][0].Logs.Lines)
		}
	}

	// Healthy current streams with large INFO fallback lines exceeding 32 KiB
	// must never evict a FATAL crash line from logsPrevious.
	bigInfo := "2026-09-29T05:00:00Z INFO healthy request " + strings.Repeat("payload ", 520)
	healthyCurrent := make([]podLogEntry, 0, 10)
	for i := 0; i < 10; i++ {
		e := podLogEntry{Pod: fmt.Sprintf("a-healthy-%02d", i), Container: "app"}
		populatePodLogEntry(&e, bigInfo+"\n", "")
		healthyCurrent = append(healthyCurrent, e)
	}
	prevCrash := podLogEntry{Pod: "z-crashing-0", Container: "server"}
	populatePodLogEntry(&prevCrash, "2026-09-29T05:00:00Z FATAL out of GPU memory\n", "")
	gotCompeting, statsCompeting := capMultiPodLogBundles(healthyCurrent, []podLogEntry{prevCrash})
	if !statsCompeting.Truncated {
		t.Fatal("expected competing >32 KiB healthy INFO fallback bundle to be truncated")
	}
	if !strings.Contains(strings.Join(gotCompeting[1][0].Logs.Lines, "\n"), "FATAL out of GPU memory") {
		t.Fatalf("healthy INFO fallback lines evicted logsPrevious FATAL: %#v", gotCompeting[1][0].Logs.Lines)
	}

	// Non-adjacent kept lines mark the gap while staying strictly within 32 KiB
	// (including sentinel bytes).
	discontiguous := podLogEntry{Pod: "gap-0", Container: "app"}
	var gapRaw strings.Builder
	gapRaw.WriteString("2026-09-29T05:00:00Z FATAL root cause crash\n")
	for i := 0; i < 20; i++ {
		fmt.Fprintf(&gapRaw, "2026-09-29T05:00:%02dZ WARN filler %d %s\n", i+1, i, strings.Repeat("filler ", 300))
	}
	gapRaw.WriteString("2026-09-29T05:01:00Z ERROR final teardown error\n")
	populatePodLogEntry(&discontiguous, gapRaw.String(), "")
	gotGap, statsGap := capMultiPodLogBundles([]podLogEntry{discontiguous})
	if !statsGap.Truncated {
		t.Fatal("expected discontiguous entry to be truncated")
	}
	gapLines := gotGap[0][0].Logs.Lines
	if len(gapLines) < 3 || !strings.Contains(gapLines[0], "FATAL root cause crash") || !strings.Contains(gapLines[len(gapLines)-1], "final teardown error") {
		t.Fatalf("expected pinned FATAL and final ERROR kept, got %#v", gapLines)
	}
	hasGapSentinel := false
	gapBytes := 0
	for _, line := range gapLines {
		gapBytes += len(line) + 1
		if aicontext.IsOmittedLogSentinel(line) {
			hasGapSentinel = true
		}
	}
	if !hasGapSentinel {
		t.Fatalf("expected omission sentinel between non-adjacent kept lines, got %#v", gapLines)
	}
	if gapBytes > maxMultiPodLogBundleBytes {
		t.Fatalf("capped lines including sentinels exceeded 32 KiB: %d > %d", gapBytes, maxMultiPodLogBundleBytes)
	}

	// Sentinel-heavy bundle whose real lines alone fit under 32 KiB but whose
	// sentinel bytes push the total over 32 KiB must still be capped <= 32 KiB.
	sentinelHeavy := make([]podLogEntry, 0, 20)
	for i := 0; i < 20; i++ {
		lines := make([]string, 0, 25)
		lines = append(lines, "ERROR "+strings.Repeat("word ", 320))
		for j := 0; j < 20; j++ {
			lines = append(lines, "... (5 lines omitted) ...")
		}
		sentinelHeavy = append(sentinelHeavy, podLogEntry{
			Pod:       fmt.Sprintf("sh-%02d", i),
			Container: "app",
			Logs:      aicontext.FilteredLogs{Lines: lines, TotalLines: 1, MatchedLines: 1},
		})
	}
	gotHeavy, _ := capMultiPodLogBundles(sentinelHeavy)
	heavyBytes := 0
	for _, e := range gotHeavy[0] {
		for _, line := range e.Logs.Lines {
			heavyBytes += len(line) + 1
		}
	}
	if heavyBytes > maxMultiPodLogBundleBytes {
		t.Fatalf("sentinel-heavy bundle exceeded 32 KiB: %d > %d", heavyBytes, maxMultiPodLogBundleBytes)
	}

	// Noisy sidecar with 51 ERROR lines (~640B each) must not starve a main
	// container whose only crash line is an unpatterned fallback ("Killed").
	var sidecarRaw strings.Builder
	for i := 0; i < 51; i++ {
		fmt.Fprintf(&sidecarRaw, "2026-09-29T05:00:%02dZ ERROR proxy upstream reset %d %s\n", i%60, i, strings.Repeat("sidecar ", 100))
	}
	sidecar := podLogEntry{Pod: "app-0", Container: "envoy"}
	populatePodLogEntry(&sidecar, sidecarRaw.String(), "")
	mainCrash := podLogEntry{Pod: "app-0", Container: "main"}
	populatePodLogEntry(&mainCrash, "booting model\nloading weights\nKilled\n", "")
	gotFair, statsFair := capMultiPodLogBundles([]podLogEntry{sidecar}, []podLogEntry{mainCrash})
	if !statsFair.Truncated {
		t.Fatal("expected sidecar+main bundle to be truncated")
	}
	if !strings.Contains(strings.Join(gotFair[1][0].Logs.Lines, "\n"), "Killed") {
		t.Fatalf("noisy sidecar ERROR burst starved main container fallback crash line: %#v", gotFair[1][0].Logs.Lines)
	}

	// WARN-only pods must not evict an actionable ERROR from a pod that ends
	// in a trailing cleanup WARN.
	warnPods := make([]podLogEntry, 0, 20)
	for i := 0; i < 20; i++ {
		e := podLogEntry{Pod: fmt.Sprintf("a-warn-%02d", i), Container: "app"}
		populatePodLogEntry(&e, fmt.Sprintf("2026-09-29T05:00:00Z WARN noisy %d %s\n", i, strings.Repeat("warn ", 420)), "")
		warnPods = append(warnPods, e)
	}
	errThenWarn := podLogEntry{Pod: "z-err-0", Container: "app"}
	populatePodLogEntry(&errThenWarn, "2026-09-29T05:00:00Z ERROR database write failed\n2026-09-29T05:00:01Z WARN closing pool\n", "")
	gotErrTier, _ := capMultiPodLogBundles(append(warnPods, errThenWarn))
	if !strings.Contains(strings.Join(gotErrTier[0][20].Logs.Lines, "\n"), "ERROR database write failed") {
		t.Fatalf("WARN-only streams evicted actionable ERROR: %#v", gotErrTier[0][20].Logs.Lines)
	}

	// Skipped deduplicated runs report their full occurrence count in gap markers.
	dedupEntry := podLogEntry{
		Pod:       "dedup-0",
		Container: "app",
		Logs: aicontext.FilteredLogs{
			Lines: []string{
				"FATAL root crash",
				"WARN noisy " + strings.Repeat("pad ", 9000) + " (repeated ×15, 05:00:01→05:00:15)",
				"ERROR terminal failure",
			},
		},
		lineTiers:    []aicontext.LogLineTier{aicontext.LogTierFatal, aicontext.LogTierWarn, aicontext.LogTierError},
		hasCrashLine: true,
		crashLineIdx: 0,
	}
	gotDedup, _ := capMultiPodLogBundles([]podLogEntry{dedupEntry})
	if !strings.Contains(strings.Join(gotDedup[0][0].Logs.Lines, "\n"), "... (15 lines omitted) ...") {
		t.Fatalf("expected 15 omitted raw lines for skipped repeated run, got %#v", gotDedup[0][0].Logs.Lines)
	}

	// When capping leaves a stream with zero lines, FirstOmitted* prefers that
	// starved stream over a noisy stream that already received lines.
	starved := podLogEntry{Pod: "z-starved-0", Container: "worker"}
	populatePodLogEntry(&starved, "INFO "+strings.Repeat("huge ", 400)+"\n", "")
	gotStarved, statsStarved := capMultiPodLogBundles([]podLogEntry{sidecar, starved})
	if len(gotStarved[0][1].Logs.Lines) != 0 {
		t.Fatalf("expected oversized fallback stream to be starved, got %#v", gotStarved[0][1].Logs.Lines)
	}
	if statsStarved.FirstOmittedPod != "z-starved-0" || statsStarved.FirstOmittedContainer != "worker" {
		t.Fatalf("expected FirstOmitted* to name starved stream, got pod=%q container=%q", statsStarved.FirstOmittedPod, statsStarved.FirstOmittedContainer)
	}

	// An oversized ERROR candidate must fall through to a shorter ERROR in the
	// same stream before WARN-only streams consume the remaining budget.
	oversizedErr := podLogEntry{
		Pod:       "a-err-0",
		Container: "app",
		Logs: aicontext.FilteredLogs{
			Lines: []string{
				"ERROR short actionable failure",
				"ERROR " + strings.Repeat("huge ", 7000),
			},
		},
		lineTiers:    []aicontext.LogLineTier{aicontext.LogTierError, aicontext.LogTierError},
		hasCrashLine: true,
		crashLineIdx: 1,
	}
	gotShortErr, _ := capMultiPodLogBundles(append([]podLogEntry{oversizedErr}, warnPods...))
	if !strings.Contains(strings.Join(gotShortErr[0][0].Logs.Lines, "\n"), "ERROR short actionable failure") {
		t.Fatalf("oversized ERROR let WARN pods starve shorter ERROR in same stream: %#v", gotShortErr[0][0].Logs.Lines)
	}

	// WARN + Tail ("Killed") must survive noisy sidecar ERRORs and healthy INFO fallback pods.
	warnKilled := podLogEntry{Pod: "z-killed-0", Container: "main"}
	populatePodLogEntry(&warnKilled, "WARN deprecated flag\nINFO running\nKilled\n", "")
	gotWarnKilled, _ := capMultiPodLogBundles([]podLogEntry{sidecar}, []podLogEntry{warnKilled})
	if !strings.Contains(strings.Join(gotWarnKilled[1][0].Logs.Tail, "\n"), "Killed") {
		t.Fatalf("WARN + Killed tail was dropped under sidecar ERROR pressure: lines=%#v tail=%#v", gotWarnKilled[1][0].Logs.Lines, gotWarnKilled[1][0].Logs.Tail)
	}

	// One giant ~32 KiB FATAL in the first-sorted pod must not starve a short
	// FATAL crash in a second pod.
	giantFatal := podLogEntry{Pod: "a-giant-0", Container: "app"}
	populatePodLogEntry(&giantFatal, "FATAL "+strings.Repeat("word ", 6400)+"\n", "")
	shortFatal := podLogEntry{Pod: "z-short-0", Container: "app"}
	populatePodLogEntry(&shortFatal, "FATAL out of memory\n", "")
	gotGiant, _ := capMultiPodLogBundles([]podLogEntry{giantFatal, shortFatal})
	if !strings.Contains(strings.Join(gotGiant[0][1].Logs.Lines, "\n"), "FATAL out of memory") {
		t.Fatalf("first pod's giant FATAL starved second pod's short FATAL: %#v", gotGiant[0][1].Logs.Lines)
	}

	// Existing terminal omission marker in Tail must survive aggregate capping
	// so trailing truncation is never silently erased.
	withTerminalTailOmission := podLogEntry{Pod: "z-omitted-tail", Container: "app"}
	populatePodLogEntry(&withTerminalTailOmission, "WARN start\nINFO last short line\nINFO "+strings.Repeat("blob ", 2000)+"\n", "")
	gotTermTail, _ := capMultiPodLogBundles([]podLogEntry{sidecar}, []podLogEntry{withTerminalTailOmission})
	tailOut := gotTermTail[1][0].Logs.Tail
	if len(tailOut) < 2 || !aicontext.IsOmittedLogSentinel(tailOut[len(tailOut)-1]) {
		t.Fatalf("terminal omission marker in Tail was erased by aggregate capping: %#v", tailOut)
	}

	// Nine 3200-byte WARN streams must not evict a 4096-byte FATAL in the 10th
	// stream (within-tier overflow redistribution runs before lower tiers).
	nineWarns := make([]podLogEntry, 0, 10)
	for i := 0; i < 9; i++ {
		e := podLogEntry{Pod: fmt.Sprintf("a-warn-%02d", i), Container: "app"}
		populatePodLogEntry(&e, fmt.Sprintf("2026-09-29T05:00:00Z WARN big %d %s\n", i, strings.Repeat("warn ", 635)), "")
		nineWarns = append(nineWarns, e)
	}
	bigFatal := podLogEntry{Pod: "z-fatal-0", Container: "app"}
	populatePodLogEntry(&bigFatal, "2026-09-29T05:00:00Z FATAL gpu crash "+strings.Repeat("data ", 820)+"\n", "")
	gotFatalVsWarns, _ := capMultiPodLogBundles(append(nineWarns, bigFatal))
	if !strings.Contains(strings.Join(gotFatalVsWarns[0][9].Logs.Lines, "\n"), "FATAL gpu crash") {
		t.Fatalf("WARN streams evicted 4 KiB FATAL line: %#v", gotFatalVsWarns[0][9].Logs.Lines)
	}

	// A 17 KiB initiating FATAL followed by a short secondary FATAL must still
	// keep the initiating crashLineIdx ahead of a competing 16 KiB WARN stream.
	twoFatals := podLogEntry{Pod: "a-fatal-0", Container: "app"}
	populatePodLogEntry(&twoFatals, "FATAL initiating root "+strings.Repeat("data ", 3400)+"\nFATAL secondary cleanup\n", "")
	bigWarn := podLogEntry{Pod: "b-warn-0", Container: "app"}
	populatePodLogEntry(&bigWarn, "WARN large warning "+strings.Repeat("warn ", 3200)+"\n", "")
	gotTwoFatals, _ := capMultiPodLogBundles([]podLogEntry{twoFatals, bigWarn})
	if !strings.Contains(strings.Join(gotTwoFatals[0][0].Logs.Lines, "\n"), "FATAL initiating root") {
		t.Fatalf("secondary FATAL + competing WARN evicted initiating 17 KiB FATAL: %#v", gotTwoFatals[0][0].Logs.Lines)
	}

	// Bonus live INFO Tail trimming on a healthy multi-replica Deployment must
	// NOT set stats.Truncated when 100% of matched Lines survive (so Diagnose UI
	// crash retirement is not blocked by healthy trailing INFO traffic).
	tenHealthyWithWarn := make([]podLogEntry, 0, 10)
	for i := 0; i < 10; i++ {
		var sb strings.Builder
		sb.WriteString("2026-09-29T05:00:00Z WARN deprecated flag --foo\n")
		for j := 0; j < 20; j++ {
			fmt.Fprintf(&sb, "2026-09-29T05:01:%02dZ INFO request %d %s\n", j, j, strings.Repeat("ok ", 60))
		}
		e := podLogEntry{Pod: fmt.Sprintf("web-%02d", i), Container: "app"}
		populatePodLogEntry(&e, sb.String(), "")
		tenHealthyWithWarn = append(tenHealthyWithWarn, e)
	}
	gotHealthyTen, statsHealthyTen := capMultiPodLogBundles(tenHealthyWithWarn)
	if statsHealthyTen.Truncated {
		t.Fatalf("trimming only bonus INFO Tail set Truncated=true (shown=%d total=%d)", statsHealthyTen.ShownLines, statsHealthyTen.TotalLines)
	}
	if statsHealthyTen.ShownLines != 10 || statsHealthyTen.TotalLines != 10 {
		t.Fatalf("expected all 10 matched WARN lines kept without truncation, got shown=%d total=%d", statsHealthyTen.ShownLines, statsHealthyTen.TotalLines)
	}
	healthyTenBytes := 0
	for _, e := range gotHealthyTen[0] {
		for _, l := range e.Logs.Lines {
			healthyTenBytes += len(l) + 1
		}
		for _, l := range e.Logs.Tail {
			healthyTenBytes += len(l) + 1
		}
	}
	if healthyTenBytes > maxMultiPodLogBundleBytes {
		t.Fatalf("trimmed healthy 10-pod bundle exceeded 32 KiB: %d > %d", healthyTenBytes, maxMultiPodLogBundleBytes)
	}

	// 40 active streams (10 pods x 2 containers x 2 bundles): first 32 streams
	// emitting 1024 B FATALs must not starve a short FATAL in stream 39.
	cur20 := make([]podLogEntry, 0, 20)
	prev20 := make([]podLogEntry, 0, 20)
	pad1000 := strings.Repeat("x", 990)
	for i := 0; i < 20; i++ {
		c := podLogEntry{Pod: fmt.Sprintf("p-%02d", i/2), Container: fmt.Sprintf("c-%d", i%2)}
		populatePodLogEntry(&c, "FATAL "+pad1000+"\n", "")
		cur20 = append(cur20, c)
		p := podLogEntry{Pod: fmt.Sprintf("p-%02d", i/2), Container: fmt.Sprintf("c-%d", i%2)}
		if i == 19 {
			populatePodLogEntry(&p, "FATAL short oom crash\n", "")
		} else {
			populatePodLogEntry(&p, "FATAL "+pad1000+"\n", "")
		}
		prev20 = append(prev20, p)
	}
	got40, _ := capMultiPodLogBundles(cur20, prev20)
	if !strings.Contains(strings.Join(got40[1][19].Logs.Lines, "\n"), "FATAL short oom crash") {
		t.Fatalf("40-stream bundle starved short logsPrevious FATAL: %#v", got40[1][19].Logs.Lines)
	}

	// Four 8 KiB WARN pods must not starve a 5th pod whose only exit line is unpatterned "Killed".
	fourBigWarns := make([]podLogEntry, 0, 4)
	for i := 0; i < 4; i++ {
		e := podLogEntry{Pod: fmt.Sprintf("b-sidecar-%d", i), Container: "envoy"}
		populatePodLogEntry(&e, "2026-09-29T05:00:00Z WARN "+strings.Repeat("x ", 4082)+"x\n", "")
		fourBigWarns = append(fourBigWarns, e)
	}
	unpatternedKilled := podLogEntry{Pod: "a-main", Container: "app"}
	populatePodLogEntry(&unpatternedKilled, "2026-09-29T05:00:00Z Killed\n", "")
	gotFive, _ := capMultiPodLogBundles(append([]podLogEntry{unpatternedKilled}, fourBigWarns...))
	if !strings.Contains(strings.Join(gotFive[0][0].Logs.Lines, "\n"), "Killed") {
		t.Fatalf("oversized WARN streams starved unpatterned Killed stream: %#v", gotFive[0][0].Logs.Lines)
	}

	// Go panic stream with preserveTailHead must retain goroutine 1 head frame
	// ahead of competing pods' secondary WARN lines.
	var goPanicRaw strings.Builder
	goPanicRaw.WriteString("panic: runtime error: nil pointer dereference\n")
	goPanicRaw.WriteString("goroutine 1 [running]:\n")
	goPanicRaw.WriteString("\t/app/handler.go:42 +0x20\n")
	for i := 2; i <= 30; i++ {
		fmt.Fprintf(&goPanicRaw, "goroutine %d [chan receive]:\n\t/usr/local/go/src/runtime/proc.go:402\n", i)
	}
	goPanicEntry := podLogEntry{Pod: "a-panic-0", Container: "app"}
	populatePodLogEntry(&goPanicEntry, goPanicRaw.String(), "")
	noisyWarns := make([]podLogEntry, 0, 4)
	for i := 0; i < 4; i++ {
		var wb strings.Builder
		for j := 0; j < 20; j++ {
			fmt.Fprintf(&wb, "2026-09-29T05:00:%02dZ WARN noisy %d %s\n", j, j, strings.Repeat("w", 550))
		}
		e := podLogEntry{Pod: fmt.Sprintf("b-warn-%d", i), Container: "app"}
		populatePodLogEntry(&e, wb.String(), "")
		noisyWarns = append(noisyWarns, e)
	}
	gotPanicCap, _ := capMultiPodLogBundles(noisyWarns, []podLogEntry{goPanicEntry})
	if !strings.Contains(strings.Join(gotPanicCap[1][0].Logs.Tail, "\n"), "goroutine 1 [running]:") {
		t.Fatalf("capMultiPodLogBundles evicted Go panic goroutine 1 head frame: %#v", gotPanicCap[1][0].Logs.Tail)
	}

	// Dropping a sentinel-only bonus Tail on a stream whose Lines all fit must
	// NOT set stats.Truncated (and never emit empty FirstOmittedPod).
	bigWarnFit := podLogEntry{
		Pod:       "p-0",
		Container: "app",
		Logs:      aicontext.FilteredLogs{Lines: []string{"WARN " + strings.Repeat("x", 32745)}},
		lineTiers: []aicontext.LogLineTier{aicontext.LogTierWarn},
	}
	smallWarnOmittedTail := podLogEntry{
		Pod:       "p-1",
		Container: "app",
		Logs:      aicontext.FilteredLogs{Lines: []string{"WARN ok"}, Tail: []string{"... (1 lines omitted) ..."}},
		lineTiers: []aicontext.LogLineTier{aicontext.LogTierWarn},
	}
	_, statsBonusMarker := capMultiPodLogBundles([]podLogEntry{bigWarnFit, smallWarnOmittedTail})
	if statsBonusMarker.Truncated {
		t.Fatalf("dropping sentinel-only bonus Tail set Truncated=true (pod=%q)", statsBonusMarker.FirstOmittedPod)
	}

	// Pass 1d must NOT pin bonus INFO Tail on streams with deferred oversized Lines ahead of Pass 2a secondary FATALs.
	deferredWarnWithTail := make([]podLogEntry, 0, 10)
	for i := 0; i < 10; i++ {
		e := podLogEntry{
			Pod:       fmt.Sprintf("b-%d", i),
			Container: "app",
			Logs: aicontext.FilteredLogs{
				Lines: []string{"WARN " + strings.Repeat("w", 4090)},
				Tail:  []string{"INFO " + strings.Repeat("t", 990)},
			},
			lineTiers: []aicontext.LogLineTier{aicontext.LogTierWarn},
		}
		deferredWarnWithTail = append(deferredWarnWithTail, e)
	}
	twoFatalCrash := podLogEntry{
		Pod:       "a-crash",
		Container: "app",
		Logs: aicontext.FilteredLogs{
			Lines: []string{
				"FATAL primary crash " + strings.Repeat("p", 80),
				"FATAL secondary root cause " + strings.Repeat("s", 24000),
			},
		},
		lineTiers:    []aicontext.LogLineTier{aicontext.LogTierFatal, aicontext.LogTierFatal},
		hasCrashLine: true,
		crashLineIdx: 0,
	}
	gotDefWarn, _ := capMultiPodLogBundles(append([]podLogEntry{twoFatalCrash}, deferredWarnWithTail...))
	if !strings.Contains(strings.Join(gotDefWarn[0][0].Logs.Lines, "\n"), "FATAL secondary root cause") {
		t.Fatalf("Pass 1d pinned bonus INFO Tail on deferred WARN streams and evicted secondary FATAL: %#v", gotDefWarn[0][0].Logs.Lines)
	}

	// A crashing container whose sole ERROR line exceeds pass1PerStreamCap must
	// still receive its ERROR representative ahead of secondary FATALs on other pods.
	manyFatalStreams := make([]podLogEntry, 0, 12)
	for i := 0; i < 11; i++ {
		lines := make([]string, 0, 20)
		tiers := make([]aicontext.LogLineTier, 0, 20)
		for j := 0; j < 20; j++ {
			lines = append(lines, fmt.Sprintf("FATAL pod %d err %d %s", i, j, strings.Repeat("f", 260)))
			tiers = append(tiers, aicontext.LogTierFatal)
		}
		manyFatalStreams = append(manyFatalStreams, podLogEntry{
			Pod:       fmt.Sprintf("f-%d", i),
			Container: "app",
			Logs:      aicontext.FilteredLogs{Lines: lines},
			lineTiers: tiers,
		})
	}
	soleOversizedErr := podLogEntry{
		Pod:       "z-oversized-err",
		Container: "app",
		Logs:      aicontext.FilteredLogs{Lines: []string{"ERROR sole JSON error " + strings.Repeat("e", 4000)}},
		lineTiers: []aicontext.LogLineTier{aicontext.LogTierError},
	}
	gotOversizedErr, _ := capMultiPodLogBundles(append(manyFatalStreams, soleOversizedErr))
	if len(gotOversizedErr[0][len(manyFatalStreams)].Logs.Lines) == 0 {
		t.Fatalf("sole oversized ERROR stream was starved by secondary FATALs on other pods")
	}

	// Leading omission marker in Tail must survive aggregate capping reassembly.
	withLeadingTailOmission := podLogEntry{Pod: "z-lead-tail", Container: "app"}
	populatePodLogEntry(&withLeadingTailOmission, "WARN start\nINFO before gap\nINFO "+strings.Repeat("blob ", 2000)+"\nINFO after gap\n", "")
	gotLeadTail, _ := capMultiPodLogBundles([]podLogEntry{sidecar}, []podLogEntry{withLeadingTailOmission})
	leadTailOut := gotLeadTail[1][0].Logs.Tail
	if len(leadTailOut) != 2 || !aicontext.IsOmittedLogSentinel(leadTailOut[0]) || leadTailOut[1] != "INFO after gap" {
		t.Fatalf("leading omission marker in Tail was dropped by aggregate capping: %#v", leadTailOut)
	}

	// Bonus Tail must NEVER evict fallback Lines when all Lines fit under 32 KiB,
	// and trimmed Tail regions must emit explicit omission markers.
	mixedApps := make([]podLogEntry, 0, 6)
	for i := 0; i < 3; i++ {
		var appRaw, sidecarRaw strings.Builder
		appRaw.WriteString("2026-09-29T05:00:00Z WARN deprecated flag\n")
		for j := 0; j < 20; j++ {
			fmt.Fprintf(&appRaw, "2026-09-29T05:01:%02dZ INFO request %d %s\n", j, j, strings.Repeat("req ", 90))
			fmt.Fprintf(&sidecarRaw, "2026-09-29T05:01:%02dZ sidecar healthy %d %s\n", j, j, strings.Repeat("log ", 90))
		}
		app := podLogEntry{Pod: fmt.Sprintf("web-%d", i), Container: "app"}
		populatePodLogEntry(&app, appRaw.String(), "")
		sc := podLogEntry{Pod: fmt.Sprintf("web-%d", i), Container: "sidecar"}
		populatePodLogEntry(&sc, sidecarRaw.String(), "")
		mixedApps = append(mixedApps, app, sc)
	}
	gotMixedTail, statsMixedTail := capMultiPodLogBundles(mixedApps)
	if statsMixedTail.Truncated {
		t.Fatalf("bonus Tail evicted fallback Lines when all Lines fit in 32 KiB: shown=%d total=%d", statsMixedTail.ShownLines, statsMixedTail.TotalLines)
	}
	if statsMixedTail.ShownLines != 63 || statsMixedTail.TotalLines != 63 {
		t.Fatalf("expected all 63 Lines preserved untouched, got shown=%d total=%d", statsMixedTail.ShownLines, statsMixedTail.TotalLines)
	}
	mixedBytes := 0
	sawTailMarker := false
	for _, e := range gotMixedTail[0] {
		for _, l := range e.Logs.Lines {
			mixedBytes += len(l) + 1
		}
		for _, l := range e.Logs.Tail {
			mixedBytes += len(l) + 1
			if aicontext.IsOmittedLogSentinel(l) {
				sawTailMarker = true
			}
		}
	}
	if mixedBytes > maxMultiPodLogBundleBytes {
		t.Fatalf("mixed Lines+Tail bundle exceeded 32 KiB: %d", mixedBytes)
	}
	if !sawTailMarker {
		t.Fatalf("trimmed Tail must emit explicit omission marker")
	}

	// Nine 3.2 KiB WARN streams must not starve a 3.5 KiB ERROR stream.
	bigErr := podLogEntry{Pod: "z-err-0", Container: "app"}
	populatePodLogEntry(&bigErr, "2026-09-29T05:00:00Z ERROR db down "+strings.Repeat("err ", 880)+"\n", "")
	gotErrVsWarns, _ := capMultiPodLogBundles(append(nineWarns, bigErr))
	if !strings.Contains(strings.Join(gotErrVsWarns[0][9].Logs.Lines, "\n"), "ERROR db down") {
		t.Fatalf("nine 3.2 KiB WARN streams starved 3.5 KiB ERROR stream: %#v", gotErrVsWarns[0][9].Logs.Lines)
	}

	// Bare Python traceback_header_only Tail keeps the closing exception line
	// under 32 KiB pressure instead of keeping only top File frames.
	var pyRaw strings.Builder
	pyRaw.WriteString("Traceback (most recent call last):\n")
	for i := 0; i < 24; i++ {
		fmt.Fprintf(&pyRaw, "  File \"/app/mod%d.py\", line %d, in run\n", i, i+1)
	}
	pyRaw.WriteString("pkg_resources.DistributionNotFound: The 'foo' distribution was not found\n")
	pyEntry := podLogEntry{Pod: "z-py-0", Container: "app"}
	populatePodLogEntry(&pyEntry, pyRaw.String(), "")
	gotPyCap, _ := capMultiPodLogBundles([]podLogEntry{sidecar}, []podLogEntry{pyEntry})
	if !strings.Contains(strings.Join(gotPyCap[1][0].Logs.Tail, "\n"), "DistributionNotFound") {
		t.Fatalf("traceback_header_only Tail dropped closing Python exception: %#v", gotPyCap[1][0].Logs.Tail)
	}

	// Thirty 1 KiB WARN streams must not starve a 3.5 KiB ERROR stream.
	thirtyWarns := make([]podLogEntry, 0, 30)
	for i := 0; i < 30; i++ {
		e := podLogEntry{Pod: fmt.Sprintf("w-%02d", i), Container: "app"}
		populatePodLogEntry(&e, fmt.Sprintf("2026-09-29T05:00:00Z WARN compact %d %s\n", i, strings.Repeat("warn ", 190)), "")
		thirtyWarns = append(thirtyWarns, e)
	}
	gotErrVs30Warns, _ := capMultiPodLogBundles(append(thirtyWarns, bigErr))
	if !strings.Contains(strings.Join(gotErrVs30Warns[0][30].Logs.Lines, "\n"), "ERROR db down") {
		t.Fatalf("thirty 1 KiB WARN streams starved 3.5 KiB ERROR stream: %#v", gotErrVs30Warns[0][30].Logs.Lines)
	}

	// ShownPods must never exceed ShownLines, and a stream with 0 kept Lines
	// must not receive healthy Tail lines or standalone Tail markers.
	podAFatal := podLogEntry{
		Pod:          "a-pod",
		Container:    "app",
		Logs:         aicontext.FilteredLogs{Lines: []string{"WARN setup", "FATAL " + strings.Repeat("f ", 16300)}},
		lineTiers:    []aicontext.LogLineTier{aicontext.LogTierWarn, aicontext.LogTierFatal},
		hasCrashLine: true,
		crashLineIdx: 1,
	}
	podBStarved := podLogEntry{
		Pod:       "b-pod",
		Container: "app",
		Logs:      aicontext.FilteredLogs{Lines: []string{"ERROR " + strings.Repeat("e ", 1000)}, Tail: []string{"INFO closing"}},
		lineTiers: []aicontext.LogLineTier{aicontext.LogTierError},
	}
	gotPodCov, statsPodCov := capMultiPodLogBundles([]podLogEntry{podAFatal, podBStarved})
	if statsPodCov.ShownPods > statsPodCov.ShownLines {
		t.Fatalf("contradictory coverage: ShownPods=%d > ShownLines=%d", statsPodCov.ShownPods, statsPodCov.ShownLines)
	}
	if !strings.Contains(strings.Join(gotPodCov[0][0].Logs.Lines, "\n"), "FATAL ") {
		t.Fatalf("expected podAFatal to keep its 32.6 KiB FATAL, got %#v", gotPodCov[0][0].Logs.Lines)
	}
	if len(gotPodCov[0][1].Logs.Lines) != 0 {
		t.Fatalf("expected podBStarved to have 0 kept Lines, got %#v", gotPodCov[0][1].Logs.Lines)
	}
	if len(gotPodCov[0][1].Logs.Tail) != 0 {
		t.Fatalf("stream with zero kept Lines retained Tail: %#v", gotPodCov[0][1].Logs.Tail)
	}
}
