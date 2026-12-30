package k8s

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"

	"github.com/skyhook-io/radar/pkg/auth"

	"github.com/skyhook-io/radar/pkg/k8score"
)

// DrainOptions is an alias for the reusable DrainOptions type.
type DrainOptions = k8score.DrainOptions

// DrainResult is an alias for the reusable DrainResult type.
type DrainResult = k8score.DrainResult

// DrainPlan is an alias for the reusable DrainPlan type.
type DrainPlan = k8score.DrainPlan

// CordonNodeWithClient marks a node as unschedulable using the caller-supplied client
// (so user impersonation — enforcing K8s RBAC on the caller — can be applied).
func CordonNodeWithClient(ctx context.Context, nodeName string, client kubernetes.Interface) error {
	if client == nil {
		return fmt.Errorf("not connected to cluster")
	}
	return k8score.CordonNode(ctx, client, nodeName)
}

// UncordonNodeWithClient marks a node as schedulable using the caller-supplied client.
func UncordonNodeWithClient(ctx context.Context, nodeName string, client kubernetes.Interface) error {
	if client == nil {
		return fmt.Errorf("not connected to cluster")
	}
	return k8score.UncordonNode(ctx, client, nodeName)
}

// DrainNodeWithClient cordons the node and evicts all eligible pods using the caller-supplied client.
func DrainNodeWithClient(ctx context.Context, nodeName string, opts DrainOptions, client kubernetes.Interface) (*DrainResult, error) {
	if client == nil {
		return nil, fmt.Errorf("not connected to cluster")
	}
	// Direct REST and MCP drains cordon before listing pods. Check the
	// installation first so a known policy refusal leaves the node alone.
	ns := ProtectedNamespace()
	if msg, refused := BlockedRefusal(auth.UserFromContext(ctx), ns, "create", "", "pods", "eviction", ""); refused {
		pods, err := client.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{FieldSelector: "spec.nodeName=" + nodeName})
		if err != nil {
			return nil, fmt.Errorf("check protected pods before drain: %w", err)
		}
		for _, pod := range pods.Items {
			if k8score.ClassifyPodForDrain(pod, opts, nil).Outcome != k8score.DrainOutcomeSkip && k8score.TerminatingPodNeedsEviction(pod, opts) {
				return nil, apierrors.NewForbidden(schema.GroupResource{Resource: "nodes"}, nodeName, fmt.Errorf("cannot drain because it would evict %s/%s. %s", ns, pod.Name, msg))
			}
		}
	}
	return k8score.DrainNode(ctx, client, nodeName, opts)
}

// PlanNodeDrainWithClient computes a read-only drain plan with a caller-supplied client
// (so the plan is evaluated under the caller's RBAC identity). It never mutates the cluster.
func PlanNodeDrainWithClient(ctx context.Context, nodeName string, opts DrainOptions, client kubernetes.Interface) (*DrainPlan, error) {
	if client == nil {
		return nil, fmt.Errorf("not connected to cluster")
	}
	return k8score.PlanNodeDrain(ctx, client, nodeName, opts)
}
