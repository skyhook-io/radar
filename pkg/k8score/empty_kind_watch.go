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
		startedAt: time.Now().UTC(),
	}
	entry.watchingSince = entry.startedAt
	d.informerGeneration++
	d.informers[informerKey{gvr: gvr}] = entry
	delete(d.observations, gvr)
	go d.runEmptyKindWatch(ctx, gvr, entry, rv)
}

// runEmptyKindWatch watches until the first object appears. After a watch
// that failed or ended early it lists again, since the version may have
// expired or the watch may be dropping events; any failure is retried with
// backoff, as an informer would.
func (d *DynamicResourceCache) runEmptyKindWatch(ctx context.Context, gvr schema.GroupVersionResource, entry *informerEntry, rv string) {
	backoff := time.Second
	failing := false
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
		if time.Since(started) > 10*time.Second {
			backoff = time.Second
			if err == nil {
				continue
			}
		}
		// Jittered so the empty kinds' watches, which all fail together when
		// the API server goes away, don't retry in step.
		if !waitFor(ctx, backoff/2+rand.N(backoff)) {
			return
		}
		backoff = min(2*backoff, time.Minute)
		list, err := d.config.DynamicClient.Resource(gvr).List(ctx, metav1.ListOptions{Limit: 1})
		if err != nil {
			if !failing && ctx.Err() == nil {
				log.Printf("[dynamic cache] Listing empty %s.%s failed, retrying: %v", gvr.Resource, gvr.Group, err)
			}
			failing = true
			continue
		}
		failing = false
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

// syncedNow reports whether key's current entry has synced. Unlike a
// captured HasSynced, it follows an emptyKindWatch's replacement by its
// informer. A key with no entry has nothing left to wait for.
func (d *DynamicResourceCache) syncedNow(key informerKey) cache.InformerSynced {
	return func() bool {
		d.mu.RLock()
		e := d.informers[key]
		d.mu.RUnlock()
		return e == nil || e.informer.HasSynced()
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
	log.Printf("[dynamic cache] First %s.%s object appeared; starting its informer", gvr.Resource, gvr.Group)
	d.startInformerLocked(gvr, "", entry)
}
