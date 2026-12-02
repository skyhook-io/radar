package k8score

import (
	"context"
	"log"
	"math/rand/v2"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/tools/cache"
)

// emptyKindWatch stands in for the informer of a kind that had no objects
// when it was listed cluster-wide. An informer costs several goroutines per
// kind, and most installed CRDs never have an object; one watch connection
// is enough to notice the first. Reads see the kind as synced and empty. On
// the first object the watch replaces itself with the kind's informer.
type emptyKindWatch struct {
	indexer cache.Indexer
}

func (w *emptyKindWatch) HasSynced() bool { return true }

func (w *emptyKindWatch) GetIndexer() cache.Indexer { return w.indexer }

// AddEventHandler keeps nothing: AddGVRChangeHandler also records the
// handler in gvrHandlers, which the replacing informer gets.
func (w *emptyKindWatch) AddEventHandler(cache.ResourceEventHandler) (cache.ResourceEventHandlerRegistration, error) {
	return nil, nil
}

// clusterListProbe is the cluster-wide access check. With
// WatchEmptyKindsLazily it also returns the version to watch from when the
// kind has no objects.
func (d *DynamicResourceCache) clusterListProbe(ctx context.Context, gvr schema.GroupVersionResource) (emptyRV string, err error) {
	list, err := d.config.DynamicClient.Resource(gvr).List(ctx, metav1.ListOptions{Limit: 1})
	if err != nil || !d.config.WatchEmptyKindsLazily || gvr == crdGVR {
		return "", err
	}
	return emptyListRV(list), nil
}

// emptyListRV is "" when the list holds objects or has no version a watch
// can start from ("0" means any version, which could replay old objects).
func emptyListRV(list *unstructured.UnstructuredList) string {
	if list == nil || len(list.Items) > 0 || list.GetContinue() != "" || list.GetResourceVersion() == "0" {
		return ""
	}
	return list.GetResourceVersion()
}

// startEmptyKindWatchLocked holds gvr's cluster-wide slot with an
// emptyKindWatch. Caller holds d.mu, and the slot is free.
func (d *DynamicResourceCache) startEmptyKindWatchLocked(gvr schema.GroupVersionResource, rv string) {
	indexers := dynamicIndexers(gvr)
	indexers[cache.NamespaceIndex] = cache.MetaNamespaceIndexFunc
	ctx, cancel := context.WithCancel(d.stopCtx)
	entry := &informerEntry{
		informer:  &emptyKindWatch{indexer: cache.NewIndexer(cache.MetaNamespaceKeyFunc, indexers)},
		cancel:    cancel,
		synced:    true,
		startedAt: time.Now().UTC(),
	}
	d.informerGeneration++
	d.informers[informerKey{gvr: gvr}] = entry
	delete(d.observations, gvr)
	go d.runEmptyKindWatch(ctx, gvr, entry, rv)
}

// runEmptyKindWatch watches until the first object appears. After a failed
// watch it lists again, since the version may have expired or events may
// have been missed; any failure is retried with backoff, as an informer
// would.
func (d *DynamicResourceCache) runEmptyKindWatch(ctx context.Context, gvr schema.GroupVersionResource, entry *informerEntry, rv string) {
	backoff := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		created, lastRV, err := d.watchEmptyKind(ctx, gvr, rv)
		if created {
			d.promoteEmptyKind(gvr, entry)
			return
		}
		if lastRV != "" {
			rv = lastRV
		}
		if err == nil && time.Since(started) > 10*time.Second {
			backoff = time.Second
			continue
		}
		if !waitFor(ctx, backoff) {
			return
		}
		backoff = min(2*backoff, time.Minute)
		if err == nil {
			continue
		}
		list, err := d.config.DynamicClient.Resource(gvr).List(ctx, metav1.ListOptions{Limit: 1})
		if err != nil {
			continue
		}
		if rv = emptyListRV(list); rv == "" {
			d.promoteEmptyKind(gvr, entry)
			return
		}
	}
}

// watchEmptyKind watches gvr from rv until the first object, an error, or
// the end of the watch, and returns the last bookmarked version.
func (d *DynamicResourceCache) watchEmptyKind(ctx context.Context, gvr schema.GroupVersionResource, rv string) (created bool, lastRV string, err error) {
	// The same 5-10 minute bound informers use, so a dead connection is noticed.
	timeout := int64(300 + rand.IntN(300))
	w, err := d.config.DynamicClient.Resource(gvr).Watch(ctx, metav1.ListOptions{
		ResourceVersion:     rv,
		AllowWatchBookmarks: true,
		TimeoutSeconds:      &timeout,
	})
	if err != nil {
		return false, "", err
	}
	defer w.Stop()
	for {
		select {
		case <-ctx.Done():
			return false, lastRV, ctx.Err()
		case ev, ok := <-w.ResultChan():
			if !ok {
				return false, lastRV, nil
			}
			switch ev.Type {
			case watch.Bookmark:
				if m, err := meta.Accessor(ev.Object); err == nil {
					lastRV = m.GetResourceVersion()
				}
			case watch.Error:
				return false, lastRV, apierrors.FromObject(ev.Object)
			default:
				return true, lastRV, nil
			}
		}
	}
}

// promoteEmptyKind replaces the watch with gvr's informer, unless the cache
// stopped or the watch was already replaced.
func (d *DynamicResourceCache) promoteEmptyKind(gvr schema.GroupVersionResource, entry *informerEntry) {
	d.mu.Lock()
	defer d.mu.Unlock()
	key := informerKey{gvr: gvr}
	if d.stopped || d.informers[key] != entry {
		return
	}
	entry.cancel()
	delete(d.informers, key)
	log.Printf("[dynamic cache] First %s.%s object appeared; starting its informer", gvr.Resource, gvr.Group)
	d.startInformerLocked(gvr, "", true)
}
