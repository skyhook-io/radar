package k8score

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/cache"
)

// trimmedListPageSize bounds how many full-size objects are in memory at once
// while a kind is listed through newTrimmedListInformer.
const trimmedListPageSize = 25

// newTrimmedListInformer builds an informer that transforms each page of its
// initial list as the page arrives. An informer's own transform runs only
// after the whole list is decoded, so on API servers that don't stream the
// initial list, startup needs memory for every object at full size. Workflows
// use this one: a cluster keeps thousands of finished ones, and the transform
// drops most of each. A page token that expires restarts the pages instead of
// falling back to one full list.
//
// slot holds one page at a time, across every informer it is given to. A cache
// limited to some namespaces runs an informer per namespace, and without it
// each would have a page in memory. A list that hangs holds the slot, so two
// kinds must not share one.
func newTrimmedListInformer(client dynamic.Interface, gvr schema.GroupVersionResource, namespace string, transform cache.TransformFunc, slot chan struct{}) cache.SharedIndexInformer {
	resource := client.Resource(gvr).Namespace(namespace)
	return newPagedInformer(client, &unstructured.Unstructured{}, gvr.String(), trimmedListPageSize, false,
		func(ctx context.Context, opts metav1.ListOptions) (runtime.Object, error) {
			select {
			case slot <- struct{}{}:
				defer func() { <-slot }()
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			list, err := resource.List(ctx, opts)
			if err != nil {
				return nil, err
			}
			for i := range list.Items {
				if _, err := transform(&list.Items[i]); err != nil {
					return nil, err
				}
			}
			return list, nil
		},
		resource.Watch,
	)
}
