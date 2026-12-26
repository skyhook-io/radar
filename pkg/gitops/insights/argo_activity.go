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
func buildArgoActivity(root *unstructured.Unstructured, resolver Resolver) (rows []HistoryItem, eventsDenied bool) {
	rows = buildHistory(root, gitops.ToolArgoCD)
	rer, ok := resolver.(RootEventsResolver)
	if !ok || rer == nil {
		return rows, false
	}

	rootKind := ""
	if root != nil {
		rootKind = root.GetKind()
	}
	events, denied := rer.RootEvents(root, func(reason string) bool {
		return isRoutineArgoNormalEvent(rootKind, reason)
	})
	if len(events) == 0 {
		return rows, denied
	}

	opPhase, _, _ := unstructured.NestedString(root.Object, "status", "operationState", "phase")
	opFinishedAt, _, _ := unstructured.NestedString(root.Object, "status", "operationState", "finishedAt")
	opFinishedTime := activityTime(opFinishedAt)

	out := make([]HistoryItem, 0, len(rows)+len(events))
	out = append(out, rows...)
	for _, ev := range events {
		// Upstream Argo CD's recordOperationCompletion emits a Warning
		// OperationCompleted event at the exact moment a failed operation
		// finishes, duplicating the status.operationState row already in rows.
		if isDuplicateOperationCompletedEvent(ev, opPhase, opFinishedTime) {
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
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := isInProgressArgoOperation(out[i]), isInProgressArgoOperation(out[j])
		if ri != rj {
			return ri
		}
		return activityTime(out[i].DeployedAt).After(activityTime(out[j].DeployedAt))
	})
	return out, denied
}

func isDuplicateOperationCompletedEvent(ev EventSummary, opPhase string, opFinishedTime time.Time) bool {
	if ev.Reason != "OperationCompleted" || (opPhase != "Failed" && opPhase != "Error") {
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
	return diff <= 10*time.Second
}

func isInProgressArgoOperation(item HistoryItem) bool {
	return item.Kind == "" && item.ID == "" && (item.Phase == "Running" || item.Phase == "Terminating")
}
