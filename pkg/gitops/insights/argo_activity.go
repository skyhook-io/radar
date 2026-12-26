package insights

import (
	"sort"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/gitops"
)

// argoRoutineNormalEventReasons are Normal Kubernetes events emitted on every
// routine Application sync or reconciliation. Filtering them out before
// capping keeps Warning events and notable actions visible in Activity.
var argoRoutineNormalEventReasons = map[string]bool{
	"ResourceUpdated":    true,
	"StatusRefreshed":    true,
	"OperationStarted":   true,
	"OperationCompleted": true,
	"ResourceCreated":    true,
}

// buildArgoActivity builds the Activity timeline for an Argo CD Application or
// ApplicationSet: recorded sync history plus notable Kubernetes events on the
// root object itself when the resolver opts into RootEventsResolver (which
// guarantees explicit `list events` RBAC, strict API group + UID matching, and
// pre-cap filtering of routine Normal events). Resolvers implementing only the
// older Resolver interface return recorded history alone.
//
// Argo event items deliberately leave ID empty and place the Kubernetes event
// reason in Reason so older UIs — which gate the Rollback button on `!!item.id`
// — never offer Rollback on an event row.
func buildArgoActivity(root *unstructured.Unstructured, resolver Resolver) []HistoryItem {
	rows := buildHistory(root, gitops.ToolArgoCD)
	rer, ok := resolver.(RootEventsResolver)
	if !ok || rer == nil {
		return rows
	}

	events := rer.RootEvents(root, argoRoutineNormalEventReasons)
	if len(events) == 0 {
		return rows
	}

	out := make([]HistoryItem, 0, len(rows)+len(events))
	out = append(out, rows...)
	for _, ev := range events {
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
		ri, rj := isRunningArgoOperation(out[i]), isRunningArgoOperation(out[j])
		if ri != rj {
			return ri
		}
		return activityTime(out[i].DeployedAt).After(activityTime(out[j].DeployedAt))
	})
	return out
}

func isRunningArgoOperation(item HistoryItem) bool {
	return item.Kind == "" && item.ID == "" && item.Phase == "Running"
}
