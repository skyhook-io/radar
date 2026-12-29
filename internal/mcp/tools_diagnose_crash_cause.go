package mcp

import (
	"encoding/json"
	"sort"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"

	"github.com/skyhook-io/radar/pkg/health"
	radarlogs "github.com/skyhook-io/radar/pkg/logs"
	"github.com/skyhook-io/radar/pkg/redaction"
)

const (
	maxDiagnoseCrashCauses = 10
	maxCrashCauseRunes     = 500
	maxCrashCauseBytes     = 8 * 1024
)

// How the crash-evidence line was chosen — aliases the shared pkg/logs
// confidence tokens so diagnose descriptions and tests stay in lockstep with
// AnalyzeLogs.
const (
	crashLineFatalPattern    = radarlogs.CrashLineFatalPattern
	crashLineHeaderOnly      = radarlogs.CrashLineHeaderOnly
	crashLineLastMatchedLine = radarlogs.CrashLineLastMatchedLine
	crashLineLogTail         = radarlogs.CrashLineLogTail
)

type diagnoseCrashCause struct {
	Pods      []string `json:"pods"`
	Container string   `json:"container"`
	State     string   `json:"state"`
	Reason    string   `json:"reason,omitempty"`
	ExitCode  int32    `json:"exitCode"`
	LogLine   string   `json:"logLine"`
	LogSource string   `json:"logSource"`
	// LineSelection states how LogLine was picked (fatal_pattern,
	// last_matched_line, traceback_header_only, log_tail) — descending
	// confidence.
	LineSelection string `json:"logLineSelection"`
}

type diagnoseLogKey struct {
	pod       string
	container string
}

type diagnoseCrashCauseKey struct {
	container     string
	state         string
	reason        string
	exitCode      int32
	logLine       string
	logSource     string
	lineSelection string
}

func crashCauseForDiagnose(pods []*corev1.Pod, current, previous []podLogEntry, now time.Time) ([]diagnoseCrashCause, bool) {
	currentByContainer := indexDiagnoseLogs(current)
	previousByContainer := indexDiagnoseLogs(previous)
	causes := make([]diagnoseCrashCause, 0)
	causeIndex := make(map[diagnoseCrashCauseKey]int)
	truncated := false
	usedBytes := 2
	orderedPods := append([]*corev1.Pod(nil), pods...)
	sort.SliceStable(orderedPods, func(i, j int) bool {
		if orderedPods[i] == nil {
			return false
		}
		if orderedPods[j] == nil {
			return true
		}
		return orderedPods[i].Name < orderedPods[j].Name
	})

	for _, pod := range orderedPods {
		if pod == nil {
			continue
		}
		for _, status := range health.ActiveCrashLoopContainerStatuses(pod, now) {
			state := "down"
			if health.IsCrashLoopContainerServing(pod, status) {
				state = "recovering"
			}
			term := status.LastTerminationState.Terminated
			logs := previousByContainer[diagnoseLogKey{pod: pod.Name, container: status.Name}]
			logSource := "previous"
			if currentTerm := status.State.Terminated; currentTerm != nil {
				if currentTerm.Reason == "OOMKilled" {
					continue
				}
				if isCrashTermination(currentTerm) {
					term = currentTerm
					logs = currentByContainer[diagnoseLogKey{pod: pod.Name, container: status.Name}]
					logSource = "current"
				}
			}
			if term == nil || logs == nil || logs.Error != "" {
				continue
			}
			line, selection := logs.crashLine, logs.crashLineSelection
			if !logs.analyzed {
				line, selection = selectCrashLogLine(logs.Logs.Lines, logs.Logs.Fallback)
			}
			if line == "" {
				continue
			}
			line = radarlogs.CrashExcerptWithAnchor(line, logs.crashAnchor, maxCrashCauseRunes)
			key := diagnoseCrashCauseKey{
				container:     status.Name,
				state:         state,
				reason:        term.Reason,
				exitCode:      term.ExitCode,
				logLine:       line,
				logSource:     logSource,
				lineSelection: selection,
			}
			if i, ok := causeIndex[key]; ok {
				updated := causes[i]
				updated.Pods = append(append([]string(nil), updated.Pods...), pod.Name)
				delta := diagnoseCrashCauseJSONSize(updated) - diagnoseCrashCauseJSONSize(causes[i])
				if usedBytes+delta > maxCrashCauseBytes {
					truncated = true
					continue
				}
				causes[i] = updated
				usedBytes += delta
				continue
			}
			cause := diagnoseCrashCause{
				Pods:          []string{pod.Name},
				Container:     status.Name,
				State:         state,
				Reason:        term.Reason,
				ExitCode:      term.ExitCode,
				LogLine:       line,
				LogSource:     logSource,
				LineSelection: selection,
			}
			rowBytes := diagnoseCrashCauseJSONSize(cause)
			if len(causes) > 0 {
				rowBytes++
			}
			if len(causes) == maxDiagnoseCrashCauses || usedBytes+rowBytes > maxCrashCauseBytes {
				truncated = true
				continue
			}
			causeIndex[key] = len(causes)
			causes = append(causes, cause)
			usedBytes += rowBytes
		}
	}
	return causes, truncated
}

func diagnoseCrashCauseJSONSize(cause diagnoseCrashCause) int {
	encoded, _ := json.Marshal(cause)
	return len(encoded)
}

func indexDiagnoseLogs(entries []podLogEntry) map[diagnoseLogKey]*podLogEntry {
	indexed := make(map[diagnoseLogKey]*podLogEntry, len(entries))
	for i := range entries {
		entry := &entries[i]
		indexed[diagnoseLogKey{pod: entry.Pod, container: entry.Container}] = entry
	}
	return indexed
}

func isCrashTermination(term *corev1.ContainerStateTerminated) bool {
	if term == nil || term.Reason == "OOMKilled" {
		return false
	}
	return term.ExitCode != 0 || term.Reason == "Error" || term.Reason == "CrashLoopBackOff"
}

func selectCrashLogLine(lines []string, fallbackOnly bool) (string, string) {
	return radarlogs.SelectCrashLogLine(lines, fallbackOnly)
}

func truncateCrashLogLine(line string, maxRunes int) string {
	line = redaction.BeforeCut(line, maxRunes)
	if maxRunes <= 0 {
		return ""
	}
	runes := 0
	cutAt := 0
	for i := 0; i < len(line); {
		if runes == maxRunes-1 {
			cutAt = i
		}
		_, size := utf8.DecodeRuneInString(line[i:])
		i += size
		runes++
		if runes > maxRunes {
			return line[:cutAt] + "…"
		}
	}
	return line
}
