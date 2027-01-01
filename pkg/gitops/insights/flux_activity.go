package insights

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// BuildFluxActivity lists the manifest sets Flux remembers in status.history and
// the root's notable events. Without history it keeps the condition rows, so
// an older Flux still shows something.
func BuildFluxActivity(root *unstructured.Unstructured, resolver Resolver) []HistoryItem {
	rows, _ := buildFluxActivityWithAccess(root, resolver)
	return rows
}

func buildFluxActivityWithAccess(root *unstructured.Unstructured, resolver Resolver) ([]HistoryItem, RootEventsResult) {
	var rows []HistoryItem
	for _, e := range gitops.FluxKustomizationHistory(root) {
		row := HistoryItem{Kind: "revision", ID: e.Digest, Revision: e.Revision, FirstAt: e.FirstReconciled, DeployedAt: e.LastReconciled, Duration: e.Duration, Runs: e.Runs, Phase: "Applied"}
		if e.Status != "ReconciliationSucceeded" {
			row.Phase, row.Message = "Failed", e.Status
		}
		if e.Revision == "" && root.GetKind() == "ResourceSet" {
			row.Revision = shortDigest(e.Digest)
			if e.Inputs != "" && e.Resources != "" {
				row.Message = strings.TrimPrefix(row.Message+" · "+countOf(e.Inputs, "input")+" · "+countOf(e.Resources, "resource"), " · ")
			}
		}
		rows = append(rows, row)
	}
	for _, e := range gitops.FluxHelmHistory(root) {
		version := strconv.FormatInt(e.Version, 10)
		// Helm's firstDeployed is when the release was first installed, not
		// this revision, so it is left out.
		rows = append(rows, HistoryItem{Kind: "revision", ID: version, Revision: e.ChartVersion + " · release " + version, DeployedAt: e.LastDeployed, Phase: capitalize(e.Status)})
	}
	hasHistory := len(rows) > 0
	if !hasHistory {
		rows = buildHistory(root, gitops.ToolFluxCD)
		for i := range rows {
			rows[i].Kind = "condition"
		}
	}

	var eventsStatus RootEventsResult
	isRoutineFluxNormal := func(reason string) bool {
		return reason == "ReconciliationSucceeded" || reason == "ArtifactUpToDate"
	}
	if rer, ok := resolver.(RootEventsResolver); ok && rer != nil {
		eventsStatus = rer.RootEvents(root, RootEventsFilter{SkipNormal: isRoutineFluxNormal})
		for _, ev := range eventsStatus.Events {
			// Populate both Reason (canonical event reason across Argo and Flux)
			// and ID (compatibility mirror for older UIs; safe because Flux has
			// Capabilities.Rollback=false).
			firstAt := ""
			if ev.FirstTimestamp != "" && ev.FirstTimestamp != ev.LastTimestamp {
				firstAt = ev.FirstTimestamp
			}
			rows = append(rows, HistoryItem{Kind: "event", ID: ev.Reason, Reason: ev.Reason, Phase: ev.Type, Message: ev.Message, FirstAt: firstAt, DeployedAt: ev.LastTimestamp, Runs: int64(ev.Count)})
		}
	} else if resolver != nil {
		group := resourceid.GroupFromAPIVersion(root.GetAPIVersion())
		for _, ev := range resolver.RecentEvents(group, root.GetKind(), root.GetNamespace(), root.GetName()) {
			// Flux emits these every interval; status.history already covers them.
			if ev.Type != "Warning" && isRoutineFluxNormal(ev.Reason) {
				continue
			}
			rows = append(rows, HistoryItem{Kind: "event", ID: ev.Reason, Reason: ev.Reason, Phase: ev.Type, Message: ev.Message, DeployedAt: ev.LastTimestamp, Runs: int64(ev.Count)})
		}
	}
	// Event times carry the server's local offset and history times are UTC,
	// so compare instants, not strings.
	sort.SliceStable(rows, func(i, j int) bool { return activityTime(rows[i].DeployedAt).After(activityTime(rows[j].DeployedAt)) })

	if !hasHistory {
		return rows, eventsStatus
	}
	for _, c := range conditions(root) {
		if (c.typ == "Ready" && c.status == "False") || (c.typ == "Stalled" && c.status == "True") {
			failing := HistoryItem{Kind: "condition", ID: c.typ, Phase: fluxPhaseLabel(c.status, c.reason), Message: c.message, DeployedAt: c.lastTransitionTime}
			return append([]HistoryItem{failing}, rows...), eventsStatus
		}
	}
	return rows, eventsStatus
}

// shortDigest cuts "sha256:<hex>" to the 12 characters people compare; the
// item's ID keeps the whole value.
func shortDigest(digest string) string {
	algorithm, hex, ok := strings.Cut(digest, ":")
	if !ok || len(hex) <= 12 {
		return digest
	}
	return algorithm + ":" + hex[:12]
}

func countOf(n, noun string) string {
	if n == "1" {
		return n + " " + noun
	}
	return n + " " + noun + "s"
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func activityTime(value string) time.Time {
	parsed, _ := time.Parse(time.RFC3339Nano, value)
	return parsed
}
