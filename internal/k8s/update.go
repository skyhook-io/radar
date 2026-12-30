package k8s

import (
	"context"
	"log"
	"regexp"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/workloadrestart"
)

// Re-export types from pkg/k8score for backward compatibility.
type WorkloadRevision = k8score.WorkloadRevision
type UpdateResourceOptions = k8score.UpdateResourceOptions
type PreviewUpdateResourceResult = k8score.PreviewUpdateResourceResult
type DeleteResourceOptions = k8score.DeleteResourceOptions
type ApplyResourceOptions = k8score.ApplyResourceOptions
type ApplyResourceResult = k8score.ApplyResourceResult
type WorkloadImageInventory = k8score.WorkloadImageInventory
type WorkloadImageUpdate = k8score.WorkloadImageUpdate
type SetWorkloadImagesResult = k8score.SetWorkloadImagesResult

func getWorkloadManagerWithClient(ctx context.Context, client dynamic.Interface) *k8score.WorkloadManager {
	conn := BoundOrCurrent(ctx)
	if client == nil {
		client = conn.Dynamic()
	}
	var disc *k8score.ResourceDiscovery
	if d := conn.Discovery(); d != nil {
		disc = d.ResourceDiscovery
	} else {
		log.Printf("[k8s] Warning: resource discovery not initialized; workload operations will fail until cluster is ready")
	}
	return k8score.NewWorkloadManager(client, disc)
}

// UpdateResourceWithClient updates a Kubernetes resource using the provided client.
// If client is nil, uses the shared dynamic client.
func UpdateResourceWithClient(ctx context.Context, opts UpdateResourceOptions, client dynamic.Interface) (*unstructured.Unstructured, error) {
	return getWorkloadManagerWithClient(ctx, client).UpdateResource(ctx, opts)
}

func PreviewUpdateResourceWithClient(ctx context.Context, opts UpdateResourceOptions, client dynamic.Interface) (*PreviewUpdateResourceResult, error) {
	return getWorkloadManagerWithClient(ctx, client).PreviewUpdateResource(ctx, opts)
}

// DeleteResourceWithClient deletes a Kubernetes resource using the provided client.
// If client is nil, uses the shared dynamic client.
func DeleteResourceWithClient(ctx context.Context, opts DeleteResourceOptions, client dynamic.Interface) (*k8score.DeleteResourceResult, error) {
	return getWorkloadManagerWithClient(ctx, client).DeleteResourceWithResult(ctx, opts)
}

// ApplyResourceWithClient creates or updates a Kubernetes resource using the provided client.
func ApplyResourceWithClient(ctx context.Context, opts ApplyResourceOptions, client dynamic.Interface) (*ApplyResourceResult, error) {
	return getWorkloadManagerWithClient(ctx, client).ApplyResource(ctx, opts)
}

var yamlDocumentSeparator = regexp.MustCompile(`(?m)^---(?:[ \t]+#.*|[ \t]*)\r?$`)

// SplitYAMLDocuments preserves each manifest exactly apart from surrounding
// whitespace so preview and apply use identical document indices and content.
func SplitYAMLDocuments(content string) []string {
	var docs []string
	for _, doc := range yamlDocumentSeparator.Split(content, -1) {
		doc = strings.TrimSpace(doc)
		if doc != "" {
			docs = append(docs, doc)
		}
	}
	return docs
}

// TriggerCronJobWithClient creates a Job from a CronJob using the provided
// client. An empty jobName lets the API server generate one.
func TriggerCronJobWithClient(ctx context.Context, namespace, name, jobName string, client dynamic.Interface) (*unstructured.Unstructured, error) {
	return getWorkloadManagerWithClient(ctx, client).TriggerCronJobNamed(ctx, namespace, name, jobName)
}

// RerunJobWithClient creates a new Job from a finished one using the provided client.
func RerunJobWithClient(ctx context.Context, namespace, name, uid string, client dynamic.Interface) (*unstructured.Unstructured, error) {
	return getWorkloadManagerWithClient(ctx, client).RerunJob(ctx, namespace, name, uid)
}

// SetCronJobSuspendWithClient sets the suspend field on a CronJob using the provided client.
func SetCronJobSuspendWithClient(ctx context.Context, namespace, name string, suspend bool, client dynamic.Interface) error {
	return getWorkloadManagerWithClient(ctx, client).SetCronJobSuspend(ctx, namespace, name, suspend)
}

// RestartWorkloadWithClient performs a rolling restart using the provided client.
func RestartWorkloadWithClient(ctx context.Context, kind, namespace, name string, client dynamic.Interface) (workloadrestart.Result, error) {
	return getWorkloadManagerWithClient(ctx, client).RestartWorkloadWithResult(ctx, kind, namespace, name)
}

// SetDeploymentPausedWithClient sets spec.paused on a Deployment using the provided client.
func SetDeploymentPausedWithClient(ctx context.Context, namespace, name string, paused bool, client dynamic.Interface) error {
	return getWorkloadManagerWithClient(ctx, client).SetDeploymentPaused(ctx, namespace, name, paused)
}

func GetWorkloadImagesWithClient(ctx context.Context, kind, namespace, name string, client dynamic.Interface) (*WorkloadImageInventory, error) {
	return getWorkloadManagerWithClient(ctx, client).GetWorkloadImages(ctx, kind, namespace, name)
}

func SetWorkloadImagesWithClient(ctx context.Context, kind, namespace, name string, updates []WorkloadImageUpdate, client dynamic.Interface) (*SetWorkloadImagesResult, error) {
	return getWorkloadManagerWithClient(ctx, client).SetWorkloadImages(ctx, kind, namespace, name, updates)
}

// ScaleWorkloadWithClient scales a workload using the provided client.
func ScaleWorkloadWithClient(ctx context.Context, kind, namespace, name string, replicas int32, client dynamic.Interface) (*unstructured.Unstructured, error) {
	return getWorkloadManagerWithClient(ctx, client).ScaleWorkloadWithResult(ctx, kind, namespace, name, replicas)
}

// ListWorkloadRevisionsWithClient returns revision history using the provided client.
// Use this when auth is enabled to ensure K8s RBAC applies to the requesting user.
func ListWorkloadRevisionsWithClient(ctx context.Context, kind, namespace, name string, client dynamic.Interface) ([]WorkloadRevision, error) {
	return getWorkloadManagerWithClient(ctx, client).ListWorkloadRevisions(ctx, kind, namespace, name)
}

// RollbackWorkloadWithClient rolls back a workload using the provided client.
func RollbackWorkloadWithClient(ctx context.Context, kind, namespace, name string, revision int64, client dynamic.Interface) error {
	return getWorkloadManagerWithClient(ctx, client).RollbackWorkload(ctx, kind, namespace, name, revision)
}
