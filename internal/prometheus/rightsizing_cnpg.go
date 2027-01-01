package prometheus

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

// RightsizingForCNPGCluster sizes the postgres container of a CloudNativePG
// Cluster, whose requests are the Cluster's own spec.resources. Callers own the
// per-user gate and pass the Cluster's instance Pods, or why they weren't read.
func (client *Client) RightsizingForCNPGCluster(ctx context.Context, cluster *unstructured.Unstructured, pods []*corev1.Pod, podsErr error) (RightsizingResponse, error) {
	workload, err := cnpgRightsizingWorkload(cluster)
	if err != nil {
		return RightsizingResponse{}, err
	}
	namespace, name := cluster.GetNamespace(), cluster.GetName()
	if client.cache == nil {
		return RightsizingResponse{}, errCacheNotReady
	}
	workload.hpaManaged, workload.hpaAvailable = loadHPAManagedResources(ctx, client.cache, "Cluster", namespace, name)
	workload.liveInventoryUnavailable = podsErr != nil
	workload.observePods(pods)
	return client.rightsizeLoaded(ctx, "Cluster", namespace, name, workload)
}

func cnpgRightsizingWorkload(cluster *unstructured.Unstructured) (rightsizingWorkload, error) {
	container := corev1.Container{Name: "postgres"}
	if declared, found, err := unstructured.NestedMap(cluster.Object, "spec", "resources"); err != nil {
		return rightsizingWorkload{}, fmt.Errorf("read spec.resources: %w", err)
	} else if found {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(declared, &container.Resources); err != nil {
			return rightsizingWorkload{}, fmt.Errorf("read spec.resources: %w", err)
		}
	}
	instances, found, _ := unstructured.NestedInt64(cluster.Object, "spec", "instances")
	if !found {
		instances = 1
	}
	hibernated := cluster.GetAnnotations()["cnpg.io/hibernation"] == "on"
	if hibernated {
		instances = 0
	}
	// A recreated Cluster reuses its Pod names. The first rate window is left
	// out too, since it can still reach a predecessor's samples.
	var measuredSince time.Time
	if created := cluster.GetCreationTimestamp(); time.Since(created.Time) < rightsizingWindow+rightsizingStep {
		measuredSince = created.Add(rightsizingStep)
	}
	podSpec := &corev1.PodSpec{Containers: []corev1.Container{container}}
	return rightsizingWorkload{
		podSpec:    podSpec,
		containers: extractRuntimeContainers(podSpec),
		// The Cluster records no Pod template to verify its Pods against.
		podIdentityIncomplete:          true,
		podIdentityNonResizeIncomplete: true,
		currentPodOOM:                  map[string]bool{},
		replicas:                       int(instances),
		scaledToZero:                   hibernated,
		managedBy:                      DetectWorkloadManager(cluster),
		sharedBuffers:                  cnpgSharedBuffers(cluster, container.Resources),
		measuredSince:                  measuredSince,
	}, nil
}

// cnpgSharedBuffers is the shared_buffers CloudNativePG holds the memory request
// against, or nil when it doesn't: unset, unreadable, or covered by huge pages.
func cnpgSharedBuffers(cluster *unstructured.Unstructured, resources corev1.ResourceRequirements) *resource.Quantity {
	raw, _, _ := unstructured.NestedString(cluster.Object, "spec", "postgresql", "parameters", "shared_buffers")
	value := strings.ReplaceAll(raw, " ", "")
	// Without a unit CloudNativePG reads megabytes, not PostgreSQL's 8 kB pages.
	if _, err := strconv.Atoi(value); err == nil {
		value += "MB"
	}
	number, isBytes := strings.CutSuffix(value, "B")
	if !isBytes {
		return nil
	}
	if _, err := strconv.Atoi(number); err != nil {
		number = strings.Replace(number, "k", "K", 1) + "i"
	}
	sharedBuffers, err := resource.ParseQuantity(number)
	if err != nil {
		return nil
	}
	for _, list := range []corev1.ResourceList{resources.Limits, resources.Requests} {
		for name, quantity := range list {
			if strings.HasPrefix(string(name), corev1.ResourceHugePagesPrefix) && sharedBuffers.Cmp(quantity) <= 0 {
				return nil
			}
		}
	}
	return &sharedBuffers
}
