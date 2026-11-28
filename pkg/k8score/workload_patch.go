package k8score

import (
	"context"
	"encoding/json"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
)

// ScalePatchPath returns the canonical field path for workload replica scaling.
func ScalePatchPath() []string { return []string{"spec", "replicas"} }

// DeploymentPausedPatchPath returns the canonical field path for Deployment pause/resume.
func DeploymentPausedPatchPath() []string { return []string{"spec", "paused"} }

// CronJobSuspendPatchPath returns the canonical field path for CronJob suspend/resume.
func CronJobSuspendPatchPath() []string { return []string{"spec", "suspend"} }

// BuildScalarFieldMergePatch constructs a JSON merge patch object setting path
// to value. When uid is non-empty, metadata.uid is pinned so reviewed writes
// fail on object replacement.
func BuildScalarFieldMergePatch(uid string, value any, path ...string) (map[string]any, error) {
	patch := map[string]any{}
	if uid != "" {
		patch["metadata"] = map[string]any{"uid": uid}
	}
	if err := unstructured.SetNestedField(patch, value, path...); err != nil {
		return nil, err
	}
	return patch, nil
}

// ApplyScalarFieldMergePatch applies one unconditional JSON merge patch setting
// path to value on the namespaced resource identified by gvr, namespace, and name.
func ApplyScalarFieldMergePatch(ctx context.Context, client dynamic.Interface, gvr schema.GroupVersionResource, namespace, name string, value any, path ...string) error {
	patch, err := BuildScalarFieldMergePatch("", value, path...)
	if err != nil {
		return err
	}
	body, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	_, err = client.Resource(gvr).Namespace(namespace).Patch(ctx, name, types.MergePatchType, body, metav1.PatchOptions{})
	return err
}
