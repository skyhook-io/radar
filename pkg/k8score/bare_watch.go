package k8score

import (
	"context"
	"fmt"
	"log"
	"math/rand/v2"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/cache"

	"github.com/skyhook-io/radar/pkg/relations"
)

var (
	bareWatchBaseBackoff = time.Second
	bareWatchMaxBackoff  = 30 * time.Second
	bareWatchMinLifetime = time.Second
	bareWatchListTimeout = 30 * time.Second
	bareWatchMinTimeout  = 5 * time.Minute
	bareWatchWait        = waitFor
)

// bareWatchEntry tracks a lightweight watch for a (gvr, ns) scope that was
// empty when probed. It stays synced and empty until the first non-bookmark
// event promotes it one-way to a full informer, or a terminal error / Stop
// tears it down.
type bareWatchEntry struct {
	cancel       context.CancelFunc
	startedAt    time.Time
	done         chan struct{}
	fromFallback bool
}

func bareWatchTimeoutSeconds() int64 {
	minSec := max(int64(bareWatchMinTimeout/time.Second), 1)
	return minSec + rand.Int64N(minSec+1)
}

func validWatchRV(rv string) bool {
	return rv != "" && rv != "0"
}

func emptyListRV(list *unstructured.UnstructuredList) (string, bool) {
	if list == nil || len(list.Items) > 0 || list.GetContinue() != "" {
		return "", false
	}
	if remaining := list.GetRemainingItemCount(); remaining != nil && *remaining > 0 {
		return "", false
	}
	rv := list.GetResourceVersion()
	if !validWatchRV(rv) {
		return "", false
	}
	return rv, true
}

func (d *DynamicResourceCache) canBareWatch(gvr schema.GroupVersionResource) bool {
	if !d.config.WatchEmptyKindsLazily {
		return false
	}
	// CustomResourceDefinitions drive late-CRD discovery and watch
	// reconciliation through a persistent informer handler; always keep a
	// real informer for them immediately.
	if gvr.Group == crdGVR.Group && gvr.Resource == crdGVR.Resource {
		return false
	}
	return true
}

func gvrHasIndex(gvr schema.GroupVersionResource, index string) bool {
	if index == "" || index == cache.NamespaceIndex {
		return true
	}
	if !isEventResource(gvr) && ownerUIDIndexers[index] != nil {
		return true
	}
	gr := gvr.GroupResource()
	if gitopsMembersIndexers[gr][index] != nil {
		return true
	}
	if kueueQueueIndexers[gr][index] != nil {
		return true
	}
	if relations.ReferrerIndexers[gr][index] != nil {
		return true
	}
	return false
}

func (d *DynamicResourceCache) startScopeWatch(gvr schema.GroupVersionResource, scopeNS string, keepNamespaceWatches bool, emptyRV string, fromFallback bool) error {
	if d.canBareWatch(gvr) && validWatchRV(emptyRV) {
		return d.startBareWatch(gvr, scopeNS, keepNamespaceWatches, emptyRV, fromFallback)
	}
	return d.startWatchingScope(gvr, scopeNS, keepNamespaceWatches)
}

func (d *DynamicResourceCache) startBareWatch(gvr schema.GroupVersionResource, scopeNS string, keepNamespaceWatches bool, rv string, fromFallback bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.stopped {
		return fmt.Errorf("dynamic cache stopped")
	}

	key := informerKey{gvr: gvr, ns: scopeNS}
	// One-way promotion: a scope that already has an informer never goes back
	// to a bare watch.
	if _, exists := d.informers[key]; exists {
		return nil
	}
	if _, exists := d.bareWatches[key]; exists {
		return nil
	}
	if scopeNS != "" {
		if _, exists := d.informers[informerKey{gvr: gvr}]; exists {
			return nil
		}
		if _, exists := d.bareWatches[informerKey{gvr: gvr}]; exists {
			return nil
		}
	} else {
		if keepNamespaceWatches {
			if d.hasNamespaceWatchLocked(gvr) {
				return errNamespaceWatchesKept
			}
		}
		// A bare watch can later terminate on 403/404 or CRD removal; superseding
		// a namespace informer with one would leave a stopped informer cached in
		// d.nsFactories that cannot be restarted. Promote straight to a permanent
		// cluster-wide informer instead.
		if d.hasNamespaceInformerLocked(gvr) {
			_, _, _, err := d.startWatchingScopeLocked(gvr, "", keepNamespaceWatches, false, time.Time{})
			return err
		}
		d.supersedeNamespaceBareWatchesLocked(gvr)
	}

	ctx, cancel := context.WithCancel(d.stopCtx)
	bw := &bareWatchEntry{
		cancel:       cancel,
		startedAt:    time.Now().UTC(),
		done:         make(chan struct{}),
		fromFallback: fromFallback,
	}
	d.bareWatches[key] = bw
	d.informerGeneration++
	delete(d.observations, gvr)
	delete(d.deniedScopes, key)
	if scopeNS == "" || d.config.NamespaceScoped {
		delete(d.deniedScopes, informerKey{gvr: gvr})
	}

	go d.runBareWatch(ctx, key, bw, rv)
	return nil
}

func (d *DynamicResourceCache) hasNamespaceInformerLocked(gvr schema.GroupVersionResource) bool {
	for k := range d.informers {
		if k.gvr == gvr && k.ns != "" {
			return true
		}
	}
	return false
}

func (d *DynamicResourceCache) hasNamespaceWatchLocked(gvr schema.GroupVersionResource) bool {
	if d.hasNamespaceInformerLocked(gvr) {
		return true
	}
	for k := range d.bareWatches {
		if k.gvr == gvr && k.ns != "" {
			return true
		}
	}
	return false
}

func (d *DynamicResourceCache) supersedeNamespaceBareWatchesLocked(gvr schema.GroupVersionResource) {
	for k, bw := range d.bareWatches {
		if k.gvr == gvr && k.ns != "" {
			bw.cancel()
			delete(d.bareWatches, k)
			d.informerGeneration++
		}
	}
}

func (d *DynamicResourceCache) supersedeNamespaceWatchesLocked(gvr schema.GroupVersionResource) {
	for k, e := range d.informers {
		if k.gvr == gvr && k.ns != "" {
			e.cancel()
			delete(d.informers, k)
			d.informerGeneration++
		}
	}
	d.supersedeNamespaceBareWatchesLocked(gvr)
}

func (d *DynamicResourceCache) bareResourceClient(key informerKey) dynamic.ResourceInterface {
	if key.ns != "" {
		return d.config.DynamicClient.Resource(key.gvr).Namespace(key.ns)
	}
	return d.config.DynamicClient.Resource(key.gvr)
}

func isBareWatchTerminalError(err error) bool {
	return apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) || apierrors.IsNotFound(err)
}

func bareWatchJitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	half := d / 2
	if half <= 0 {
		return d
	}
	return half + time.Duration(rand.Int64N(int64(half)+1))
}

func (d *DynamicResourceCache) runBareWatch(ctx context.Context, key informerKey, bw *bareWatchEntry, rv string) {
	defer close(bw.done)

	res := d.bareResourceClient(key)
	backoff := bareWatchBaseBackoff
	consecutive410 := 0

	for {
		if ctx.Err() != nil {
			return
		}

		if !validWatchRV(rv) {
			listCtx, listCancel := context.WithTimeout(ctx, bareWatchListTimeout)
			lst, err := res.List(listCtx, metav1.ListOptions{Limit: 1})
			listCancel()
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				if isBareWatchTerminalError(err) {
					d.terminateBareWatch(key, bw, err)
					return
				}
				if !bareWatchWait(ctx, bareWatchJitter(backoff)) {
					return
				}
				backoff = min(backoff*2, bareWatchMaxBackoff)
				continue
			}
			if len(lst.Items) > 0 {
				d.promoteBareWatch(key, bw, nil)
				return
			}
			nextRV, ok := emptyListRV(lst)
			if !ok {
				// Never watch from "" or "0"; promote so the informer takes over.
				d.promoteBareWatch(key, bw, nil)
				return
			}
			rv = nextRV
		}

		startedAt := time.Now()
		timeoutSeconds := bareWatchTimeoutSeconds()
		w, err := res.Watch(ctx, metav1.ListOptions{
			ResourceVersion:     rv,
			AllowWatchBookmarks: true,
			TimeoutSeconds:      &timeoutSeconds,
		})
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if isBareWatchTerminalError(err) {
				d.terminateBareWatch(key, bw, err)
				return
			}
			if apierrors.IsResourceExpired(err) || apierrors.IsGone(err) {
				rv = ""
				consecutive410++
				if consecutive410 > 1 {
					if !bareWatchWait(ctx, bareWatchJitter(backoff)) {
						return
					}
					backoff = min(backoff*2, bareWatchMaxBackoff)
				}
				continue
			}
			if !bareWatchWait(ctx, bareWatchJitter(backoff)) {
				return
			}
			backoff = min(backoff*2, bareWatchMaxBackoff)
			continue
		}

		ch := w.ResultChan()

	drain:
		for {
			select {
			case <-ctx.Done():
				w.Stop()
				return
			case ev, ok := <-ch:
				if !ok {
					w.Stop()
					if time.Since(startedAt) < bareWatchMinLifetime {
						if !bareWatchWait(ctx, bareWatchJitter(backoff)) {
							return
						}
						backoff = min(backoff*2, bareWatchMaxBackoff)
					} else {
						backoff = bareWatchBaseBackoff
						consecutive410 = 0
					}
					break drain
				}
				switch ev.Type {
				case watch.Bookmark:
					if acc, err := meta.Accessor(ev.Object); err == nil {
						if nextRV := acc.GetResourceVersion(); validWatchRV(nextRV) {
							rv = nextRV
							backoff = bareWatchBaseBackoff
							consecutive410 = 0
						}
					}
				case watch.Added, watch.Modified, watch.Deleted:
					w.Stop()
					d.promoteBareWatch(key, bw, &ev)
					return
				case watch.Error:
					w.Stop()
					statusErr := apierrors.FromObject(ev.Object)
					if isBareWatchTerminalError(statusErr) {
						d.terminateBareWatch(key, bw, statusErr)
						return
					}
					if apierrors.IsResourceExpired(statusErr) || apierrors.IsGone(statusErr) {
						rv = ""
						consecutive410++
						if consecutive410 > 1 {
							if !bareWatchWait(ctx, bareWatchJitter(backoff)) {
								return
							}
							backoff = min(backoff*2, bareWatchMaxBackoff)
						}
						break drain
					}
					if !bareWatchWait(ctx, bareWatchJitter(backoff)) {
						return
					}
					backoff = min(backoff*2, bareWatchMaxBackoff)
					break drain
				}
			}
		}
	}
}

func (d *DynamicResourceCache) terminateBareWatch(key informerKey, bw *bareWatchEntry, err error) {
	d.mu.Lock()
	if d.stopped || d.bareWatches[key] != bw {
		d.mu.Unlock()
		return
	}
	bw.cancel()
	delete(d.bareWatches, key)
	d.informerGeneration++

	hasOtherWatch := d.hasAnyWatchForGVRLocked(key.gvr)
	wasFallback := d.fallbackResolved[key.gvr] || bw.fromFallback
	complete := !d.fanoutIncomplete[key.gvr]
	if !hasOtherWatch {
		delete(d.fallbackResolved, key.gvr)
	}
	if apierrors.IsUnauthorized(err) {
		now := time.Now()
		d.observations[key.gvr] = retainedObservation{state: DynamicObservationDenied, reasonCode: "credentials_rejected", observedAt: now.UTC()}
		d.rememberDenialLocked(key.gvr, key.ns, err, true, now)
		if key.ns != "" && !hasOtherWatch && (d.config.NamespaceScoped || wasFallback) {
			d.rememberDenialLocked(key.gvr, "", err, true, now)
		}
		d.mu.Unlock()
		return
	}
	d.mu.Unlock()

	if apierrors.IsNotFound(err) {
		return
	}
	if apierrors.IsForbidden(err) {
		if key.ns == "" {
			d.retainDeniedObservationWithWatch(key.gvr, "", true, true, err)
			return
		}
		d.rememberDenial(key.gvr, key.ns, err)
		if !hasOtherWatch && (d.config.NamespaceScoped || wasFallback) {
			d.retainDeniedObservation(key.gvr, "", complete, err)
		}
	}
}

func (d *DynamicResourceCache) hasAnyWatchForGVRLocked(gvr schema.GroupVersionResource) bool {
	for k := range d.informers {
		if k.gvr == gvr {
			return true
		}
	}
	for k := range d.bareWatches {
		if k.gvr == gvr {
			return true
		}
	}
	return false
}

func (d *DynamicResourceCache) promoteBareWatch(key informerKey, bw *bareWatchEntry, trigger *watch.Event) {
	d.mu.Lock()
	if d.stopped || d.bareWatches[key] != bw {
		d.mu.Unlock()
		return
	}
	bw.cancel()
	delete(d.bareWatches, key)
	d.informerGeneration++

	kind := d.gvrToKind(key.gvr)
	entry, infCtx, dynReg, err := d.startWatchingScopeLocked(key.gvr, key.ns, false, true, bw.startedAt)
	d.mu.Unlock()

	if err != nil {
		log.Printf("[dynamic cache] Failed to promote bare watch for %s.%s/%s: %v", key.gvr.Resource, key.gvr.Group, key.gvr.Version, err)
		return
	}
	if entry == nil || trigger == nil || trigger.Type != watch.Deleted {
		return
	}
	u, ok := trigger.Object.(*unstructured.Unstructured)
	if !ok || u == nil {
		return
	}
	delObj := u.DeepCopy()
	if transformed, err := DropUnstructuredManagedFields(delObj); err == nil {
		if tu, ok := transformed.(*unstructured.Unstructured); ok {
			delObj = tu
		}
	}
	go d.deliverDeletedTriggerAfterSync(infCtx, key, kind, entry, dynReg, delObj)
}

func (d *DynamicResourceCache) deliverDeletedTriggerAfterSync(
	ctx context.Context,
	key informerKey,
	kind string,
	entry *informerEntry,
	dynReg cache.ResourceEventHandlerRegistration,
	delObj *unstructured.Unstructured,
) {
	syncFns := []cache.InformerSynced{entry.informer.HasSynced}
	if dynReg != nil {
		syncFns = append(syncFns, dynReg.HasSynced)
	}
	if !cache.WaitForCacheSync(ctx.Done(), syncFns...) || ctx.Err() != nil {
		return
	}
	objKey := delObj.GetName()
	if ns := delObj.GetNamespace(); ns != "" {
		objKey = ns + "/" + objKey
	}
	// If the object was recreated before the promoted informer's initial list,
	// its live add already ran; emitting the older delete afterwards would
	// clear timeline's resource-seen marker for the live object.
	if _, exists, err := entry.informer.GetIndexer().GetByKey(objKey); err == nil && exists {
		return
	}
	d.mu.RLock()
	if d.stopped {
		d.mu.RUnlock()
		return
	}
	handlers := slices.Clone(d.gvrHandlers[key.gvr])
	d.mu.RUnlock()

	d.enqueueDynamicChangeWithOptions(kind, key.gvr, delObj, nil, OpDelete, true, true)
	for _, h := range handlers {
		handler := h
		d.safeCallback("GVRChangeHandler.OnDelete", func() {
			handler.OnDelete(delObj)
		})
	}
}

// GetBareWatchCount returns the number of active lightweight bare watches.
func (d *DynamicResourceCache) GetBareWatchCount() int {
	if d == nil {
		return 0
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return len(d.bareWatches)
}
