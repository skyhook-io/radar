package k8s

import (
	"context"
	"fmt"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/topology"
)

// DeletionPreview shares the caller-scoped deletion projection between REST
// and MCP. It refuses an answer across cache replacement or discovery startup.
func DeletionPreview(ctx context.Context, obj *unstructured.Unstructured, operation context.Context, access func(*ownership.Catalog) ownership.Access) *topology.CascadeDeletePreview {
	return DeletionPreviewWithPropagation(ctx, obj, "", operation, access)
}

// DeletionPreviewWithPropagation projects deletion with an explicit requested
// propagation policy (for example MCP's foreground or orphan preview).
func DeletionPreviewWithPropagation(ctx context.Context, obj *unstructured.Unstructured, propagation metav1.DeletionPropagation, operation context.Context, access func(*ownership.Catalog) ownership.Access) *topology.CascadeDeletePreview {
	p := &topology.CascadeDeletePreview{Root: topology.ResourceRef{Group: obj.GroupVersionKind().Group, Kind: obj.GetKind(), Namespace: obj.GetNamespace(), Name: obj.GetName()}, Dependents: []topology.ResourceRef{}, UnavailableReason: string(readreason.ClusterConnecting)}
	if operation.Err() != nil {
		p.UnavailableReason = string(readreason.ConnectionChanged)
		return p
	}
	s, err := ownershipSourceFor(BoundOrCurrent(ctx)).Begin()
	if err != nil {
		return p
	}
	if len(s.Catalog().DependentKinds()) == 0 {
		if s.Catalog().Complete() {
			p.UnavailableReason = string(readreason.ReadError)
		}
		return p
	}
	result := topology.PreviewDeletionWithPropagation(ctx, ownership.NewView(s, access(s.Catalog())), obj, propagation)
	if s.ValidateCaches() != nil || operation.Err() != nil {
		p.UnavailableReason = string(readreason.ConnectionChanged)
		return p
	}
	return result
}

// DeletionClientSnapshot captures the caller client and the operation lifecycle
// together. Client construction runs outside the brief dependency capture.
func DeletionClientSnapshot(ctx context.Context) (dynamic.Interface, string, context.Context, error) {
	var operation context.Context
	var name string
	var client dynamic.Interface
	var config *rest.Config
	stillBound := true
	if !CaptureClusterReads(func() {
		if stillBound = StillBound(ctx); !stillBound {
			return
		}
		operation = OperationContext()
		conn := BoundOrCurrent(ctx)
		client, name = conn.Dynamic(), TimelineClusterContext(conn.ContextName())
		config = conn.Config()
	}) {
		return nil, "", nil, ErrContextConfigurationBusy
	}
	if !stillBound {
		return nil, "", nil, fmt.Errorf("cluster connection changed while preparing deletion: %w", context.Canceled)
	}
	if user := pkgauth.UserFromContext(ctx); user != nil {
		if config == nil {
			return nil, name, operation, fmt.Errorf("K8s config not initialized")
		}
		var err error
		client, err = dynamic.NewForConfig(UserRESTConfig(config, user))
		if err != nil {
			return nil, name, operation, err
		}
	}
	if err := operation.Err(); err != nil {
		return nil, name, operation, fmt.Errorf("cluster connection changed while preparing deletion: %w", err)
	}
	return client, name, operation, nil
}
