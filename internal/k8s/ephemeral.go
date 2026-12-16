package k8s

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/skyhook-io/radar/pkg/k8score"
)

// Re-export types from pkg/k8score for backward compatibility.
type EphemeralContainerOptions = k8score.EphemeralContainerOptions

const DefaultDebugImage = k8score.DefaultDebugImage

// CreateEphemeralContainerWithClient adds an ephemeral debug container using the given client.
// If client is nil, uses the shared client.
func CreateEphemeralContainerWithClient(ctx context.Context, opts EphemeralContainerOptions, client kubernetes.Interface) (*corev1.EphemeralContainer, error) {
	if client == nil {
		client = GetClient()
	}
	return k8score.CreateEphemeralContainer(ctx, client, opts)
}
