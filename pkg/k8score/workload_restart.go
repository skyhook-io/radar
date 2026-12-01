package k8score

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/rollouts"
	"github.com/skyhook-io/radar/pkg/workloadrestart"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const RestartedAtAnnotation = "kubectl.kubernetes.io/restartedAt"

var (
	ErrRestartNotApplicable   = errors.New("the update strategy would not restart all pods")
	ErrUnsupportedRestartKind = errors.New("only Deployments, StatefulSets, DaemonSets, and Rollouts can be restarted")
)

var restartableWorkloadKinds = []string{"deployments", "statefulsets", "daemonsets", "rollouts"}

// RestartableWorkloadKinds lists the normalized kinds supported by Radar's restart control.
func RestartableWorkloadKinds() []string { return slices.Clone(restartableWorkloadKinds) }

// SupportsWorkloadRestart reports whether the restart control accepts the normalized kind.
func SupportsWorkloadRestart(kind string) bool {
	return slices.Contains(restartableWorkloadKinds, kind)
}

// CheckReviewedRestart reports whether changing the restart marker can restart the workload's pods.
func CheckReviewedRestart(obj *unstructured.Unstructured) error {
	if !obj.GetDeletionTimestamp().IsZero() {
		return fmt.Errorf("%s %s/%s: %w", obj.GetKind(), obj.GetNamespace(), obj.GetName(), ErrWorkloadTerminating)
	}
	// An Argo Rollout uses spec.restartAt to evict old pods independently of a
	// paused promotion; termination is its only static applicability check.
	if obj.GetKind() == "Rollout" {
		return nil
	}
	behavior := classifyWorkloadUpdateBehavior(NormalizeWorkloadKind(obj.GetKind()), obj)
	switch behavior.Type {
	case "paused":
		return fmt.Errorf("Deployment %s/%s: %w", obj.GetNamespace(), obj.GetName(), ErrRestartPaused)
	case "onDelete":
		return fmt.Errorf("%w: OnDelete requires manual pod deletion", ErrRestartNotApplicable)
	case "partitioned":
		return fmt.Errorf("%w: the StatefulSet rolling update partition is %d", ErrRestartNotApplicable, *behavior.Partition)
	}
	return nil
}

// BuildNativeRestartMergePatch builds the JSON merge patch that sets
// spec.template.metadata.annotations[kubectl.kubernetes.io/restartedAt] and any
// optional extra pod-template annotations. When uid and resourceVersion are set,
// metadata preconditions are included on the patch.
func BuildNativeRestartMergePatch(uid, resourceVersion, restartedAt string, extraAnnotations map[string]string) ([]byte, error) {
	annotations := map[string]any{
		RestartedAtAnnotation: restartedAt,
	}
	for k, v := range extraAnnotations {
		annotations[k] = v
	}
	patch := map[string]any{
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{
					"annotations": annotations,
				},
			},
		},
	}
	if uid != "" || resourceVersion != "" {
		meta := map[string]any{}
		if uid != "" {
			meta["uid"] = uid
		}
		if resourceVersion != "" {
			meta["resourceVersion"] = resourceVersion
		}
		patch["metadata"] = meta
	}
	return json.Marshal(patch)
}

// RestartReviewedWorkload uses the exact API group for each supported kind,
// even when discovery also serves a CRD with the same name.
func (m *WorkloadManager) RestartReviewedWorkload(ctx context.Context, kind, namespace, name string, review workloadrestart.Preconditions) (workloadrestart.Result, error) {
	if m.dynClient == nil {
		return workloadrestart.Result{}, errors.New("dynamic client not initialized")
	}
	kind = NormalizeWorkloadKind(strings.ToLower(kind))
	if !SupportsWorkloadRestart(kind) {
		return workloadrestart.Result{}, ErrUnsupportedRestartKind
	}
	if kind == "rollouts" {
		return rollouts.RestartReviewed(ctx, m.dynClient, namespace, name, review)
	}
	builtin, _ := resourceid.BuiltinForName(kind)
	gvr := schema.GroupVersionResource{Group: builtin.Group, Version: builtin.Version, Resource: builtin.Resource}
	return workloadrestart.Apply(ctx, m.dynClient.Resource(gvr).Namespace(namespace), name, review, CheckReviewedRestart,
		time.Now(), time.RFC3339Nano, "spec", "template", "metadata", "annotations", RestartedAtAnnotation)
}
