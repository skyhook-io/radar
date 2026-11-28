package k8s

import (
	"context"
	"fmt"

	"github.com/skyhook-io/radar/pkg/k8score"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Re-export types from pkg/k8score for backward compatibility with existing callers.
type PodMetrics = k8score.PodMetrics
type NodeMetrics = k8score.NodeMetrics
type MetricsMeta = k8score.MetricsMeta
type ContainerMetrics = k8score.ContainerMetrics
type ResourceUsage = k8score.ResourceUsage

func ResolveMetricsGVR(resource string) (schema.GroupVersionResource, bool) {
	return Current().resolveMetricsGVR(resource)
}

func (c *Connection) resolveMetricsGVR(resource string) (schema.GroupVersionResource, bool) {
	discovery := c.Discovery()
	if discovery == nil {
		return schema.GroupVersionResource{}, false
	}
	_ = discovery.RefreshIfStale()
	return discovery.LookupRefreshingOnMiss(func(d *ResourceDiscovery) (schema.GroupVersionResource, bool) {
		return d.GetGVRWithGroup(resource, k8score.MetricsAPIGroup)
	})
}

func MetricsAPIPath(resource string) (string, bool) {
	return Current().MetricsAPIPath(resource)
}

func (c *Connection) MetricsAPIPath(resource string) (string, bool) {
	gvr, ok := c.resolveMetricsGVR(resource)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("/apis/%s/%s/%s", gvr.Group, gvr.Version, gvr.Resource), true
}

// GetPodMetrics fetches metrics for a specific pod from the metrics.k8s.io API.
func GetPodMetrics(ctx context.Context, namespace, name string) (*PodMetrics, error) {
	return BoundOrCurrent(ctx).GetPodMetrics(ctx, namespace, name)
}

// GetPodMetrics fetches metrics for a specific pod from the metrics.k8s.io API on this connection.
func (c *Connection) GetPodMetrics(ctx context.Context, namespace, name string) (*PodMetrics, error) {
	client := c.Dynamic()
	if client == nil {
		return nil, fmt.Errorf("dynamic client not initialized")
	}
	gvr, ok := c.resolveMetricsGVR("pods")
	if !ok {
		return nil, k8score.ErrMetricsAPINotDiscovered
	}
	return k8score.GetPodMetricsWithGVR(ctx, client, gvr, namespace, name)
}

// GetNodeMetrics fetches metrics for a specific node from the metrics.k8s.io API.
func GetNodeMetrics(ctx context.Context, name string) (*NodeMetrics, error) {
	return BoundOrCurrent(ctx).GetNodeMetrics(ctx, name)
}

// GetNodeMetrics fetches metrics for a specific node from the metrics.k8s.io API on this connection.
func (c *Connection) GetNodeMetrics(ctx context.Context, name string) (*NodeMetrics, error) {
	client := c.Dynamic()
	if client == nil {
		return nil, fmt.Errorf("dynamic client not initialized")
	}
	gvr, ok := c.resolveMetricsGVR("nodes")
	if !ok {
		return nil, k8score.ErrMetricsAPINotDiscovered
	}
	return k8score.GetNodeMetricsWithGVR(ctx, client, gvr, name)
}
