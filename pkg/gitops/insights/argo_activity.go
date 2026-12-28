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
	// Read strictly from syncResult (not operation.sync.revision): Argo's
	// OperationCompleted event prints syncResult.revision for single-source apps;
	// for multi-source apps, newer Argo CD (3.4.14+/3.5.8+/3.6+) prints
	// comma-joined syncResult.revisions while older Argo CD (2.14–3.5.4) prints
	// an empty revision ("Sync operation to  failed: ..."). When syncResult is
	// absent, Argo omits "to <rev>".
	syncResult, hasSyncResult, _ := unstructured.NestedMap(root.Object, "status", "operationState", "syncResult")
	opRevision := ""
	multiSourceRevisions := ""
	if hasSyncResult {
		opRevision, _, _ = unstructured.NestedString(syncResult, "revision")
		if opRevision == "" {
			if revs, ok, _ := unstructured.NestedStringSlice(syncResult, "revisions"); ok && len(revs) > 0 {
				multiSourceRevisions = strings.Join(revs, ",")
			}
		}
	}
	opFinishedAt, _, _ := unstructured.NestedString(root.Object, "status", "operationState", "finishedAt")
	opFinishedTime := activityTime(opFinishedAt)
	isDuplicate := func(ev EventSummary) bool {
		return isDuplicateOperationCompletedEvent(ev, opPhase, opMessage, opRevision, multiSourceRevisions, hasSyncResult, opFinishedTime)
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
	for _, ev := range eventsStatus.Events {
		firstAt := ""
		if ev.FirstTimestamp != "" && ev.FirstTimestamp != ev.LastTimestamp {
			firstAt = ev.FirstTimestamp
		}
		out = append(out, HistoryItem{
			Kind:       "event",
			Reason:     ev.Reason,
			Phase:      ev.Type,
			Message:    ev.Message,
			FirstAt:    firstAt,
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

func isDuplicateOperationCompletedEvent(ev EventSummary, opPhase, opMessage, opRevision, multiSourceRevisions string, hasSyncResult bool, opFinishedTime time.Time) bool {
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
	evRev, evErrBody, hasTo, ok := parseArgoFailedOpEventMessage(ev.Message)
	if !ok {
		return false
	}
	// "Sync operation failed: ..." (without "to <rev>") is only emitted by Argo
	// when operationState.syncResult is absent.
	if !hasTo && hasSyncResult {
		return false
	}
	opRevision = strings.TrimSpace(opRevision)
	multiSourceRevisions = strings.TrimSpace(multiSourceRevisions)
	opMsg := strings.TrimSpace(opMessage)
	if opMsg == "" {
		return false
	}
	// Require exact revision match: for multi-source ops (syncResult.revision == ""
	// and syncResult.revisions non-empty), accept either the comma-joined list
	// (Argo 3.4.14+/3.5.8+/3.6+) or an empty event revision with "to" present
	// (Argo 2.14–3.5.4), while still rejecting a different concrete revision.
	if multiSourceRevisions != "" {
		if evRev != multiSourceRevisions && !(evRev == "" && hasTo) {
			return false
		}
	} else if evRev != opRevision {
		return false
	}
	if evErrBody == opMsg {
		return true
	}
	return len(ev.Message) >= 1000 && len(evErrBody) >= 64 && strings.HasPrefix(opMsg, evErrBody)
}

// parseArgoFailedOpEventMessage parses Argo CD's OperationCompleted failure
// envelope: "(Partial )?[Ss]ync operation to <rev> failed: <msg>" (hasTo=true)
// or "(Partial )?[Ss]ync operation failed: <msg>" when syncResult is nil (hasTo=false).
func parseArgoFailedOpEventMessage(msg string) (rev, body string, hasTo, ok bool) {
	for _, prefix := range []string{"Sync operation failed: ", "Partial sync operation failed: "} {
		if strings.HasPrefix(msg, prefix) {
			return "", strings.TrimSpace(msg[len(prefix):]), false, true
		}
	}
	var rest string
	switch {
	case strings.HasPrefix(msg, "Sync operation to "):
		rest = msg[len("Sync operation to "):]
	case strings.HasPrefix(msg, "Partial sync operation to "):
		rest = msg[len("Partial sync operation to "):]
	default:
		return "", "", false, false
	}
	idx := strings.Index(rest, " failed: ")
	if idx < 0 {
		return "", "", false, false
	}
	return strings.TrimSpace(rest[:idx]), strings.TrimSpace(rest[idx+len(" failed: "):]), true, true
}

func isInProgressArgoOperation(item HistoryItem) bool {
	return item.Kind == "" && item.ID == "" && (item.Phase == "Running" || item.Phase == "Terminating")
}
