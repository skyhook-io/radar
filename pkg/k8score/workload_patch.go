package k8score

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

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

// NodeUnschedulablePatchPath returns the canonical field path for Node cordon/uncordon.
func NodeUnschedulablePatchPath() []string { return []string{"spec", "unschedulable"} }

// ScalarPatchPrecondition specifies the atomic API-server guard for a scalar
// field write. A nil pointer builds an unconditional merge patch (used by
// frozen legacy PATCH-only callers).
type ScalarPatchPrecondition struct {
	UID             string
	ResourceVersion string
}

// JSONPointer builds an RFC 6901 JSON Pointer from path segments.
func JSONPointer(path ...string) string {
	if len(path) == 0 {
		return ""
	}
	var b strings.Builder
	for _, seg := range path {
		b.WriteByte('/')
		seg = strings.ReplaceAll(seg, "~", "~0")
		seg = strings.ReplaceAll(seg, "/", "~1")
		b.WriteString(seg)
	}
	return b.String()
}

// BuildScalarFieldPatch constructs the single wire merge patch for both
// unconditional legacy writes (pre == nil) and preconditioned writes carrying
// metadata.uid and metadata.resourceVersion.
func BuildScalarFieldPatch(pre *ScalarPatchPrecondition, value any, path ...string) (types.PatchType, []byte, error) {
	return buildScalarFieldPatch(types.MergePatchType, pre, value, path...)
}

func buildScalarFieldPatch(patchType types.PatchType, pre *ScalarPatchPrecondition, value any, path ...string) (types.PatchType, []byte, error) {
	if len(path) == 0 {
		return "", nil, fmt.Errorf("scalar patch path is required")
	}

	patch := map[string]any{}
	if pre != nil {
		if pre.UID == "" || pre.ResourceVersion == "" {
			return "", nil, fmt.Errorf("uid and resourceVersion preconditions are required")
		}
		patch["metadata"] = map[string]any{
			"uid":             pre.UID,
			"resourceVersion": pre.ResourceVersion,
		}
	}
	if err := unstructured.SetNestedField(patch, value, path...); err != nil {
		return "", nil, err
	}
	body, err := json.Marshal(patch)
	if err != nil {
		return "", nil, err
	}
	return patchType, body, nil
}

// ApplyScalarFieldPatch builds and dispatches one scalar field patch through
// the shared builder. Legacy callers pass pre == nil (PATCH-only, no GET);
// D4 execute passes the verified precondition from preview.
func ApplyScalarFieldPatch(
	ctx context.Context,
	client dynamic.Interface,
	gvr schema.GroupVersionResource,
	namespace, name string,
	pre *ScalarPatchPrecondition,
	value any,
	path ...string,
) (*unstructured.Unstructured, error) {
	if client == nil {
		return nil, fmt.Errorf("dynamic client must not be nil")
	}
	patchType, body, err := BuildScalarFieldPatch(pre, value, path...)
	if err != nil {
		return nil, err
	}
	var ri dynamic.ResourceInterface = client.Resource(gvr)
	if namespace != "" {
		ri = client.Resource(gvr).Namespace(namespace)
	}
	return ri.Patch(ctx, name, patchType, body, metav1.PatchOptions{})
}
