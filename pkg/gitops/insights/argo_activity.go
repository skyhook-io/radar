package insights

import (
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/gitops"
)

// isRoutineArgoNormalEvent reports whether a Normal Kubernetes event reason on
// an Argo CD Application or ApplicationSet is routine per-reconcile noise.
//
// Deliberately keeps "ResourceUpdated" on Applications because Argo CD's
// application controller emits Normal/ResourceUpdated for real health transitions
// ("Updated health status: Healthy -> Degraded"), sync-status transitions
// ("Updated sync status: Synced -> OutOfSync"), and operation terminations.
// On ApplicationSets, upstream applicationset-controller emits Normal events
// with controllerutil.OperationResult reasons ("created", "updated") on every
// child sync; filter those so Warning events (e.g. ErrorOccurred) stay visible.
func isRoutineArgoNormalEvent(kind, reason string) bool {
	if kind == "ApplicationSet" {
		switch strings.ToLower(reason) {
		case "created", "updated":
			return true
		}
	}
	switch reason {
	case "StatusRefreshed", "OperationStarted", "OperationCompleted", "ResourceCreated":
		return true
	}
	return false
}

// buildArgoActivity builds the Activity timeline for an Argo CD Application or
// ApplicationSet: recorded sync history plus notable Kubernetes events on the
// root object itself when the resolver implements RootEventsResolver (which
// guarantees explicit `list events` RBAC, strict API group + UID matching,
// Warning-preserving capping, and pre-cap filtering of routine Normal events).
// Resolvers implementing only Resolver return recorded history alone.
//
// Argo event items leave ID empty and place the Kubernetes event reason in
// Reason so older UIs — which gate Rollback on `!!item.id` — never offer
// Rollback on an event row.
func buildArgoActivity(root *unstructured.Unstructured, resolver Resolver) (rows []HistoryItem, eventsStatus RootEventsResult) {
	if root == nil {
		return nil, RootEventsResult{}
	}
	rows = buildHistory(root, gitops.ToolArgoCD)
	rer, ok := resolver.(RootEventsResolver)
	if !ok || rer == nil {
		sortArgoActivity(rows)
		return rows, RootEventsResult{}
	}

	rootKind := root.GetKind()
	opPhase, _, _ := unstructured.NestedString(root.Object, "status", "operationState", "phase")
	opMessage, _, _ := unstructured.NestedString(root.Object, "status", "operationState", "message")
	opRevision, _, _ := unstructured.NestedString(root.Object, "status", "operationState", "syncResult", "revision")
	if opRevision == "" {
		opRevision, _, _ = unstructured.NestedString(root.Object, "status", "operationState", "operation", "sync", "revision")
	}
	opFinishedAt, _, _ := unstructured.NestedString(root.Object, "status", "operationState", "finishedAt")
	opFinishedTime := activityTime(opFinishedAt)
	isDuplicate := func(ev EventSummary) bool {
		return isDuplicateOperationCompletedEvent(ev, opPhase, opMessage, opRevision, opFinishedTime)
	}

	eventsStatus = rer.RootEvents(root, RootEventsFilter{
		SkipNormal: func(reason string) bool {
			return isRoutineArgoNormalEvent(rootKind, reason)
		},
		SkipDuplicate: isDuplicate,
	})
	if len(eventsStatus.Events) == 0 {
		sortArgoActivity(rows)
		return rows, eventsStatus
	}

	out := make([]HistoryItem, 0, len(rows)+len(eventsStatus.Events))
	out = append(out, rows...)
	deduped := false
	for _, ev := range eventsStatus.Events {
		// Upstream Argo CD's recordOperationCompletion emits a Warning
		// OperationCompleted event at the exact moment a failed operation
		// finishes, duplicating the status.operationState row already in rows.
		// Suppress at most one matching event so distinct failures are kept.
		if !deduped && isDuplicate(ev) {
			deduped = true
			continue
		}
		out = append(out, HistoryItem{
			Kind:       "event",
			Reason:     ev.Reason,
			Phase:      ev.Type,
			Message:    ev.Message,
			DeployedAt: ev.LastTimestamp,
			Runs:       int64(ev.Count),
		})
	}
	sortArgoActivity(out)
	return out, eventsStatus
}

func sortArgoActivity(rows []HistoryItem) {
	sort.SliceStable(rows, func(i, j int) bool {
		ri, rj := isInProgressArgoOperation(rows[i]), isInProgressArgoOperation(rows[j])
		if ri != rj {
			return ri
		}
		ti, tj := activityTime(rows[i].DeployedAt), activityTime(rows[j].DeployedAt)
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		if ti.IsZero() && tj.IsZero() {
			return rows[i].DeployedAt > rows[j].DeployedAt
		}
		return false
	})
}

func isDuplicateOperationCompletedEvent(ev EventSummary, opPhase, opMessage, opRevision string, opFinishedTime time.Time) bool {
	if ev.Type != "Warning" || ev.Reason != "OperationCompleted" || (opPhase != "Failed" && opPhase != "Error") {
		return false
	}
	// Aggregated events (Count > 1) represent multiple failed attempts; retain
	// them so the occurrence count stays visible alongside the latest op row.
	if ev.Count > 1 {
		return false
	}
	if opFinishedTime.IsZero() {
		return false
	}
	evTime := activityTime(ev.LastTimestamp)
	if evTime.IsZero() {
		return false
	}
	diff := evTime.Sub(opFinishedTime)
	if diff < 0 {
		diff = -diff
	}
	if diff > 10*time.Second {
		return false
	}
	if ev.Message == "" {
		return false
	}
	prefix := strings.TrimSpace(strings.SplitN(opMessage, "\n", 2)[0])
	if runes := []rune(prefix); len(runes) > 64 {
		prefix = string(runes[:64])
	}
	opRevision = strings.TrimSpace(opRevision)
	// Require affirmative evidence tying the event to this operation; preserve
	// ambiguous matches rather than silently dropping a distinct failure.
	if prefix == "" && opRevision == "" {
		return false
	}
	if prefix != "" && !strings.Contains(ev.Message, prefix) {
		return false
	}
	if opRevision != "" && !strings.Contains(ev.Message, opRevision) {
		return false
	}
	return true
}

func isInProgressArgoOperation(item HistoryItem) bool {
	return item.Kind == "" && item.ID == "" && (item.Phase == "Running" || item.Phase == "Terminating")
}
