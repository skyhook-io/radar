package k8s

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// typedKinds are the kinds the typed cache holds.
var typedKinds = func() map[resourceid.GroupKind]bool {
	typed := map[resourceid.GroupKind]bool{}
	for _, k := range k8score.AllKindListers() {
		typed[resourceid.GroupKind{Group: k.Group(), Kind: k.Kind()}] = true
	}
	return typed
}()

func isTypedKind(gk resourceid.GroupKind) bool { return typedKinds[gk] }

func relationshipWatchKinds() []schema.GroupKind {
	var kinds []schema.GroupKind
	for _, k := range relations.Kinds() {
		if !isTypedKind(k) {
			kinds = append(kinds, schema.GroupKind{Group: k.Group, Kind: k.Kind})
		}
	}
	return kinds
}

// customRelationWatchKinds are the kinds user-declared relationship rules
// read that no typed informer holds. They change while Radar runs, so the
// dynamic cache asks for them on every reconcile.
func customRelationWatchKinds() []schema.GroupKind {
	var kinds []schema.GroupKind
	seen := map[resourceid.GroupKind]bool{}
	add := func(gk resourceid.GroupKind) {
		if seen[gk] || isTypedKind(gk) {
			return
		}
		seen[gk] = true
		kinds = append(kinds, schema.GroupKind{Group: gk.Group, Kind: gk.Kind})
	}
	for _, f := range relations.CustomFamilies() {
		for _, s := range f.Sources {
			add(s.Kind)
		}
		for _, t := range f.Targets {
			add(t)
		}
	}
	return kinds
}

// ReconcileCustomRelationWatches starts watches for kinds the relationship
// rules now read, without waiting for the next periodic reconcile, and calls
// synced each time one of those watches has listed its objects, so a
// topology drawn before then can be drawn again. synced may run concurrently.
func ReconcileCustomRelationWatches(synced func()) {
	c := GetDynamicResourceCache()
	if c == nil {
		synced()
		return
	}
	c.ReconcileWatches()
	var gvrs []schema.GroupVersionResource
	if d := GetResourceDiscovery(); d != nil {
		for _, k := range customRelationWatchKinds() {
			if gvr, ok := d.GetGVRWithGroup(k.Kind, k.Group); ok && d.SupportsWatchGVR(gvr) {
				gvrs = append(gvrs, gvr)
			}
		}
	}
	if len(gvrs) == 0 {
		return
	}
	go func() {
		// Watches start asynchronously: wait for each to exist, then to list
		// its objects, within one bound. Each kind waits on its own and asks
		// for a redraw once synced, so a kind Radar may not list delays none
		// of the others. Redraw requests coalesce.
		ctx, cancel := context.WithTimeout(context.Background(), customRelationSyncWait)
		defer cancel()
		var wg sync.WaitGroup
		for _, gvr := range gvrs {
			wg.Go(func() {
				for !slices.Contains(c.WatchedGVRs(), gvr) {
					select {
					case <-ctx.Done():
						return
					case <-time.After(250 * time.Millisecond):
					}
				}
				if c.WaitForSyncContext(ctx, gvr, "") {
					synced()
				}
			})
		}
		wg.Wait()
	}()
}

const customRelationSyncWait = 30 * time.Second

// CustomRelationKindState says whether Radar holds the objects of one kind
// the relationship rules read: "built_in" (a typed informer holds it),
// "ready", "syncing", "not_watched" (served, but Radar could not watch it,
// usually because its ServiceAccount may not list it), "not_installed" (the
// cluster doesn't serve it), or "unknown" while disconnected.
type CustomRelationKindState struct {
	Group string `json:"group"`
	Kind  string `json:"kind"`
	State string `json:"state"`
}

// CustomRelationKindStates reports every kind the rules in effect read.
func CustomRelationKindStates() []CustomRelationKindState {
	out := []CustomRelationKindState{}
	seen := map[resourceid.GroupKind]bool{}
	discovery, cache := GetResourceDiscovery(), GetDynamicResourceCache()
	var watched map[schema.GroupVersionResource]bool
	if cache != nil {
		watched = map[schema.GroupVersionResource]bool{}
		for _, gvr := range cache.WatchedGVRs() {
			watched[gvr] = true
		}
	}
	add := func(gk resourceid.GroupKind) {
		if seen[gk] {
			return
		}
		seen[gk] = true
		state := "unknown"
		switch {
		case isTypedKind(gk):
			// A built-in kind links only while Radar's informer for it holds
			// its objects: Secrets, say, aren't collected in a default
			// in-cluster install.
			state = typedKindState(GetResourceCache(), gk.Kind)
		case discovery == nil || cache == nil:
		default:
			gvr, ok := discovery.GetGVRWithGroup(gk.Kind, gk.Group)
			switch {
			case !ok:
				state = "not_installed"
			case !watched[gvr]:
				state = "not_watched"
			case cache.IsSynced(gvr):
				state = "ready"
			default:
				state = "syncing"
			}
		}
		out = append(out, CustomRelationKindState{Group: gk.Group, Kind: gk.Kind, State: state})
	}
	for _, f := range relations.CustomFamilies() {
		for _, s := range f.Sources {
			add(s.Kind)
		}
		for _, t := range f.Targets {
			add(t)
		}
	}
	return out
}

func typedKindState(typed *ResourceCache, kind string) string {
	if typed == nil {
		return "unknown"
	}
	switch typed.KindReadinessForKindName(kind) {
	case k8score.KindReady:
		return "built_in"
	case k8score.KindPending, k8score.KindFailed:
		return "syncing"
	default:
		return "not_watched"
	}
}
