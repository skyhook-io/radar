package k8score

import (
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

// subscribeRefresh coalesces discovery refresh notifications. The caller must
// unsubscribe when its cache stops; notifications never block discovery.
func (d *ResourceDiscovery) subscribeRefresh() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	d.refreshListenersMu.Lock()
	if d.refreshListeners == nil {
		d.refreshListeners = make(map[chan struct{}]struct{})
	}
	d.refreshListeners[ch] = struct{}{}
	d.refreshListenersMu.Unlock()
	return ch, func() { d.refreshListenersMu.Lock(); delete(d.refreshListeners, ch); d.refreshListenersMu.Unlock() }
}

func (d *ResourceDiscovery) notifyRefresh() {
	if d == nil {
		return
	}
	d.refreshListenersMu.Lock()
	defer d.refreshListenersMu.Unlock()
	for ch := range d.refreshListeners {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// requestWatch schedules a cache-owned activation without waiting for discovery,
// probes or sync. Concurrent requests share one task per GVR; recent denials are
// answered by EnsureWatchingContext's denial memory rather than new API calls.
func (d *DynamicResourceCache) requestWatch(gvr schema.GroupVersionResource) {
	if d == nil || d.hasCoveringInformer(gvr, "") || d.recentDenial(gvr, "") != nil {
		return
	}
	d.mu.Lock()
	if d.stopped || d.watchRequests[gvr] {
		d.mu.Unlock()
		return
	}
	if d.watchRequests == nil {
		d.watchRequests = make(map[schema.GroupVersionResource]bool)
	}
	d.watchRequests[gvr] = true
	d.mu.Unlock()
	go func() {
		defer func() { d.mu.Lock(); delete(d.watchRequests, gvr); d.mu.Unlock() }()
		_ = d.ensureWatchingContext(d.stopCtx, gvr, "", true)
	}()
}

// StartWatchReconciler activates served required kinds now, after discovery
// refreshes, and every 75 seconds (longer than the denial TTL). It belongs to
// this cache instance and stops with it, including across context or scope changes.
func (d *DynamicResourceCache) StartWatchReconciler() {
	d.startWatchReconciler(deniedScopeTTL + 15*time.Second)
}

func (d *DynamicResourceCache) startWatchReconciler(interval time.Duration) {
	if d == nil || d.config.Discovery == nil || len(d.config.RequiredWatchKinds) == 0 && d.config.ExtraWatchKinds == nil {
		return
	}
	d.watchReconcilerOnce.Do(func() {
		d.watchReconcilerStarted.Store(true)
		// The initial CRD informer list must not launch the generic small-CRD
		// scan before the deferred-informer gate opens.
		if resources, err := d.config.Discovery.GetAPIResources(); err == nil {
			var keys []string
			for _, r := range resources {
				if r.IsCRD {
					keys = append(keys, r.Group+"/"+r.Name)
				}
			}
			d.markCRDsSeen(keys)
		}
		_ = d.addGVRChangeHandler(crdGVR, d.crdEventHandler(), true)
		refreshed, unsubscribe := d.config.Discovery.subscribeRefresh()
		d.reconcileWatches()
		go func() {
			defer unsubscribe()
			tick := time.NewTicker(interval)
			defer tick.Stop()
			for {
				select {
				case <-d.stopCtx.Done():
					return
				case <-refreshed:
					d.reconcileWatches()
				case <-tick.C:
					_ = d.config.Discovery.RefreshIfStale()
					d.reconcileWatches()
				}
			}
		}()
	})
}

// requiredKinds are RequiredWatchKinds plus the current ExtraWatchKinds.
func (d *DynamicResourceCache) requiredKinds() []schema.GroupKind {
	if d.config.ExtraWatchKinds == nil {
		return d.config.RequiredWatchKinds
	}
	return append(slices.Clip(d.config.RequiredWatchKinds), d.config.ExtraWatchKinds()...)
}

// ReconcileWatches activates required kinds now, for a caller whose
// ExtraWatchKinds changed. It does nothing before StartWatchReconciler.
func (d *DynamicResourceCache) ReconcileWatches() {
	if d == nil {
		return
	}
	d.reconcileWatches()
}

func (d *DynamicResourceCache) reconcileWatches() {
	if !d.watchReconcilerStarted.Load() || d.config.Discovery == nil || d.isStopped() {
		return
	}
	if d.config.Discovery.SupportsWatchGVR(crdGVR) {
		d.requestWatch(crdGVR)
	}
	for _, k := range d.requiredKinds() {
		if gvr, ok := d.config.Discovery.GetGVRWithGroup(k.Kind, k.Group); ok && d.config.Discovery.SupportsWatchGVR(gvr) {
			d.requestWatch(gvr)
		}
	}
}

func (d *DynamicResourceCache) requiredWatch(gvr schema.GroupVersionResource) bool {
	if d.config.Discovery == nil {
		return false
	}
	kind := d.config.Discovery.GetKindForGVR(gvr)
	for _, k := range d.requiredKinds() {
		if k.Group == gvr.Group && k.Kind == kind {
			return true
		}
	}
	return false
}
