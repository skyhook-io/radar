package k8score

import (
	"context"
	"errors"
	"fmt"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

func testBareWidgetGVR() schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: "example.io", Version: "v1", Resource: "widgets"}
}

func makeBareWidget(ns, name, uid, rv string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "example.io/v1",
			"kind":       "Widget",
			"metadata": map[string]any{
				"name":            name,
				"namespace":       ns,
				"uid":             uid,
				"resourceVersion": rv,
			},
			"spec": map[string]any{"size": "small"},
		},
	}
	return u
}

func bareWidgetDiscovery(gvrs ...schema.GroupVersionResource) *ResourceDiscovery {
	d := &ResourceDiscovery{
		resourceMap: make(map[string]APIResource),
		gvrMap:      make(map[string]schema.GroupVersionResource),
		lastRefresh: time.Now(),
		cacheTTL:    time.Hour,
	}
	for _, gvr := range gvrs {
		kind := "Widget"
		namespaced := true
		if gvr == crdGVR {
			kind = "CustomResourceDefinition"
			namespaced = false
		}
		d.AddAPIResource(APIResource{
			Group:      gvr.Group,
			Version:    gvr.Version,
			Kind:       kind,
			Name:       gvr.Resource,
			Namespaced: namespaced,
			IsCRD:      gvr != crdGVR,
			Verbs:      []string{"get", "list", "watch"},
		})
	}
	return d
}

func stopAndWaitBareWatches(t *testing.T, d *DynamicResourceCache) {
	t.Helper()
	d.mu.RLock()
	dones := make([]<-chan struct{}, 0, len(d.bareWatches))
	for _, bw := range d.bareWatches {
		dones = append(dones, bw.done)
	}
	d.mu.RUnlock()
	d.Stop()
	for _, done := range dones {
		<-done
	}
}

func shrinkBareWatchBackoff(t *testing.T) {
	t.Helper()
	oldBase, oldMax, oldMin := bareWatchBaseBackoff, bareWatchMaxBackoff, bareWatchMinLifetime
	bareWatchBaseBackoff = 5 * time.Millisecond
	bareWatchMaxBackoff = 20 * time.Millisecond
	bareWatchMinLifetime = 5 * time.Millisecond
	t.Cleanup(func() {
		bareWatchBaseBackoff = oldBase
		bareWatchMaxBackoff = oldMax
		bareWatchMinLifetime = oldMin
	})
}

type handlerEvent struct {
	op              string
	obj             *unstructured.Unstructured
	isInInitialList bool
}

type recordedHandler struct {
	mu      sync.Mutex
	events  []handlerEvent
	adds    []*unstructured.Unstructured
	updates []*unstructured.Unstructured
	deletes []*unstructured.Unstructured
	onAdd   func(obj *unstructured.Unstructured, isInInitialList bool)
}

func (h *recordedHandler) OnAdd(obj any, isInInitialList bool) {
	if u, ok := obj.(*unstructured.Unstructured); ok {
		cp := u.DeepCopy()
		h.mu.Lock()
		h.adds = append(h.adds, cp)
		h.events = append(h.events, handlerEvent{op: OpAdd, obj: cp, isInInitialList: isInInitialList})
		cb := h.onAdd
		h.mu.Unlock()
		if cb != nil {
			cb(cp, isInInitialList)
		}
	}
}

func (h *recordedHandler) OnUpdate(_, newObj any) {
	if u, ok := newObj.(*unstructured.Unstructured); ok {
		cp := u.DeepCopy()
		h.mu.Lock()
		h.updates = append(h.updates, cp)
		h.events = append(h.events, handlerEvent{op: OpUpdate, obj: cp})
		h.mu.Unlock()
	}
}

func (h *recordedHandler) OnDelete(obj any) {
	if u, ok := obj.(*unstructured.Unstructured); ok {
		cp := u.DeepCopy()
		h.mu.Lock()
		h.deletes = append(h.deletes, cp)
		h.events = append(h.events, handlerEvent{op: OpDelete, obj: cp})
		h.mu.Unlock()
	}
}

func (h *recordedHandler) snapshot() (adds, updates, deletes []*unstructured.Unstructured) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.adds), slices.Clone(h.updates), slices.Clone(h.deletes)
}

func (h *recordedHandler) eventLog() []handlerEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.events)
}

func drainChanges(ch chan ResourceChange) []ResourceChange {
	var out []ResourceChange
	for {
		select {
		case c := <-ch:
			out = append(out, c)
		default:
			return out
		}
	}
}

func goroutineGroupsWithLabel(t *testing.T, key, val string) []string {
	t.Helper()
	labelLine := fmt.Sprintf("# labels: {%q:%q}", key, val)
	var out strings.Builder
	if err := pprof.Lookup("goroutine").WriteTo(&out, 1); err != nil {
		t.Fatalf("goroutine profile: %v", err)
	}
	var groups []string
	for _, g := range strings.Split(out.String(), "\n\n") {
		if strings.Contains(g, labelLine) {
			groups = append(groups, g)
		}
	}
	return groups
}

func TestBareWatch_EmptyKindUsesBareWatchAndReadsStayEmptyWithoutPromotion(t *testing.T) {
	gvr := testBareWidgetGVR()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			gvr:    "WidgetList",
			crdGVR: "CustomResourceDefinitionList",
		},
	)
	var listCalls atomic.Int32
	dyn.PrependReactor("list", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		listCalls.Add(1)
		lst := &unstructured.UnstructuredList{}
		lst.SetResourceVersion("100")
		return true, lst, nil
	})
	watchStarted := make(chan metav1.ListOptions, 4)
	fw := watch.NewFake()
	t.Cleanup(fw.Stop)
	dyn.PrependWatchReactor("widgets", func(action k8stesting.Action) (bool, watch.Interface, error) {
		wa := action.(k8stesting.WatchAction)
		watchStarted <- metav1.ListOptions{ResourceVersion: wa.GetWatchRestrictions().ResourceVersion}
		return true, fw, nil
	})

	disc := bareWidgetDiscovery(gvr, crdGVR)
	d, err := NewDynamicResourceCache(DynamicCacheConfig{
		DynamicClient:         dyn,
		Discovery:             disc,
		WatchEmptyKindsLazily: true,
	})
	if err != nil {
		t.Fatalf("NewDynamicResourceCache: %v", err)
	}
	t.Cleanup(d.Stop)

	label := pprof.Labels("bare-watch-test", t.Name())
	pprof.SetGoroutineLabels(pprof.WithLabels(context.Background(), label))
	t.Cleanup(func() { pprof.SetGoroutineLabels(context.Background()) })

	if err := d.EnsureWatching(gvr); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	select {
	case opts := <-watchStarted:
		if opts.ResourceVersion != "100" {
			t.Fatalf("bare watch RV = %q, want %q", opts.ResourceVersion, "100")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("bare watch never called Watch")
	}

	if got := d.GetBareWatchCount(); got != 1 {
		t.Fatalf("GetBareWatchCount = %d, want 1", got)
	}
	if got := d.GetInformerCount(); got != 0 {
		t.Fatalf("GetInformerCount = %d, want 0", got)
	}

	// Only the bare-watch loop goroutine runs; no informer reflector goroutines.
	groups := goroutineGroupsWithLabel(t, "bare-watch-test", t.Name())
	hasBareGoroutine := false
	for _, g := range groups {
		if strings.Contains(g, "runBareWatch") {
			hasBareGoroutine = true
		}
		if strings.Contains(g, "Reflector") || strings.Contains(g, "sharedIndexInformer") {
			t.Fatalf("unexpected informer goroutine for empty kind:\n%s", g)
		}
	}
	if !hasBareGoroutine {
		t.Fatalf("expected runBareWatch goroutine, got:\n%s", strings.Join(groups, "\n---\n"))
	}

	// Status & observation surfaces report synced and watched.
	if !d.HasCoveringInformer(gvr, "") || !d.HasCoveringInformer(gvr, "default") {
		t.Fatal("HasCoveringInformer should be true for bare-watched GVR")
	}
	if !d.IsSynced(gvr) || !d.IsClusterWideSynced(gvr) || !d.IsNamespaceSynced(gvr, "default") {
		t.Fatal("sync checks should report true for bare-watched GVR")
	}
	if !d.WaitForSync(gvr, time.Second) || !d.WaitForSyncContext(context.Background(), gvr, "default") {
		t.Fatal("WaitForSync should succeed immediately for bare-watched GVR")
	}
	if !slices.Contains(d.WatchedGVRs(), gvr) || !slices.Contains(d.GetWatchedResources(), gvr) {
		t.Fatal("WatchedGVRs/GetWatchedResources must include bare-watched GVR")
	}
	if since, ok := d.WatchedSince(gvr); !ok || since.IsZero() {
		t.Fatalf("WatchedSince = (%v, %v), want valid time", since, ok)
	}
	if since, ok := d.NamespaceWatchedSince(gvr, "default"); !ok || since.IsZero() {
		t.Fatalf("NamespaceWatchedSince = (%v, %v), want valid time", since, ok)
	}
	obs := d.Observation(gvr)
	if obs.State != DynamicObservationSynced || obs.Scope != DynamicObservationScopeCluster || obs.ReasonCode != "informer_synced" {
		t.Fatalf("Observation = %+v, want synced/cluster/informer_synced", obs)
	}
	nsObs := d.NamespaceObservation(gvr, "default")
	if nsObs.State != DynamicObservationSynced || nsObs.Scope != DynamicObservationScopeCluster {
		t.Fatalf("NamespaceObservation = %+v, want synced/cluster", nsObs)
	}
	view := d.NewObservationView([]schema.GroupVersionResource{gvr})
	if vo := view.NamespaceObservation(gvr, "default"); vo.State != DynamicObservationSynced {
		t.Fatalf("ObservationView = %+v, want synced", vo)
	}

	// Reads report empty and authoritative without promoting or hitting the API.
	listsBefore := listCalls.Load()
	if items, err := d.List(gvr, ""); err != nil || len(items) != 0 {
		t.Fatalf("List = (%d, %v), want (0, nil)", len(items), err)
	}
	if items, err := d.ListReadOnly(gvr, "default"); err != nil || len(items) != 0 {
		t.Fatalf("ListReadOnly = (%d, %v), want (0, nil)", len(items), err)
	}
	if items, err := d.ListBlocking(gvr, "", time.Second); err != nil || len(items) != 0 {
		t.Fatalf("ListBlocking = (%d, %v), want (0, nil)", len(items), err)
	}
	if items, err := d.ListWatched(gvr); err != nil || len(items) != 0 {
		t.Fatalf("ListWatched = (%d, %v), want (0, nil)", len(items), err)
	}
	if items, trunc, err := d.ListWatchedNamespaceReadOnly(gvr, "default", 10); err != nil || trunc || len(items) != 0 {
		t.Fatalf("ListWatchedNamespaceReadOnly = (%d, %v, %v), want (0, false, nil)", len(items), trunc, err)
	}
	getStart := time.Now()
	if _, err := d.Get(gvr, "default", "missing"); !errors.Is(err, ErrResourceNotFound) {
		t.Fatalf("Get = %v, want ErrResourceNotFound", err)
	}
	if time.Since(getStart) > 500*time.Millisecond {
		t.Fatalf("Get waited %v on synced empty bare watch", time.Since(getStart))
	}
	if obj, found, ok := d.ReadableObject(gvr, "default", "missing"); obj != nil || found || !ok {
		t.Fatalf("ReadableObject = (%v, %v, %v), want (nil, false, true)", obj, found, ok)
	}
	if objs, ok := d.ReadableIndexed(gvr, "default", OwnerUIDIndex, "owner-1"); !ok || len(objs) != 0 {
		t.Fatalf("ReadableIndexed(ownerUID) = (%d, %v), want (0, true)", len(objs), ok)
	}
	if d.LacksIndex(gvr, "default", OwnerUIDIndex) {
		t.Fatal("LacksIndex(ownerUID) should be false")
	}
	if !d.LacksIndex(gvr, "default", "nonexistent") {
		t.Fatal("LacksIndex(nonexistent) should be true")
	}
	if _, ok := d.ReadableIndexed(gvr, "default", "nonexistent", "k"); ok {
		t.Fatal("ReadableIndexed(nonexistent) should fail")
	}
	if n, err := d.Count(gvr, nil); err != nil || n != 0 {
		t.Fatalf("Count(nil) = (%d, %v), want (0, nil)", n, err)
	}
	if n, err := d.Count(gvr, []string{"default"}); err != nil || n != 0 {
		t.Fatalf("Count([default]) = (%d, %v), want (0, nil)", n, err)
	}
	if cw := d.CountWatched(nil); cw[gvr] != 0 || len(cw) != 1 {
		t.Fatalf("CountWatched(nil) = %v, want {%v: 0}", cw, gvr)
	}
	if cw := d.CountWatched([]string{"default"}); cw[gvr] != 0 || len(cw) != 1 {
		t.Fatalf("CountWatched([default]) = %v, want {%v: 0}", cw, gvr)
	}
	_, auth, err := ReadWithSourceCheck(d, gvr, "default", func() ([]*unstructured.Unstructured, error) {
		return d.ListWatchedReadOnly(gvr)
	})
	if err != nil || !auth {
		t.Fatalf("ReadWithSourceCheck = (auth=%v, err=%v), want (true, nil)", auth, err)
	}

	if listCalls.Load() != listsBefore {
		t.Fatalf("reads triggered %d unexpected list calls", listCalls.Load()-listsBefore)
	}
	if d.GetInformerCount() != 0 || d.GetBareWatchCount() != 1 {
		t.Fatalf("reads promoted bare watch: informers=%d bare=%d", d.GetInformerCount(), d.GetBareWatchCount())
	}

	// Excluded kind (CustomResourceDefinitions) gets a real informer immediately even when empty.
	if err := d.EnsureWatching(crdGVR); err != nil {
		t.Fatalf("EnsureWatching(crdGVR): %v", err)
	}
	if d.GetInformerCount() != 1 || d.GetBareWatchCount() != 1 {
		t.Fatalf("crdGVR should use informer, not bare watch: informers=%d bare=%d", d.GetInformerCount(), d.GetBareWatchCount())
	}
}

func TestBareWatch_AddPromotesAndDeliversOnceWithTransform(t *testing.T) {
	gvr := testBareWidgetGVR()
	var (
		storeMu sync.Mutex
		objects []*unstructured.Unstructured
	)
	listEntered := make(chan struct{}, 4)
	releaseList := make(chan struct{})
	var listCalls atomic.Int32

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "WidgetList"},
	)
	dyn.PrependReactor("list", "widgets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		n := listCalls.Add(1)
		if n == 2 {
			listEntered <- struct{}{}
			<-releaseList
		}
		storeMu.Lock()
		defer storeMu.Unlock()
		lst := &unstructured.UnstructuredList{}
		lst.SetResourceVersion("100")
		for _, o := range objects {
			lst.Items = append(lst.Items, *o.DeepCopy())
		}
		return true, lst, nil
	})

	bareWatcher := watch.NewFake()
	infWatcher := watch.NewFake()
	t.Cleanup(func() { bareWatcher.Stop(); infWatcher.Stop() })

	var watchCount atomic.Int32
	bareWatchReady := make(chan struct{})
	infWatchReady := make(chan struct{})
	dyn.PrependWatchReactor("widgets", func(action k8stesting.Action) (bool, watch.Interface, error) {
		n := watchCount.Add(1)
		if n == 1 {
			close(bareWatchReady)
			return true, bareWatcher, nil
		}
		if n == 2 {
			close(infWatchReady)
		}
		return true, infWatcher, nil
	})

	var (
		d            *DynamicResourceCache
		onChangeMu   sync.Mutex
		onChangeEvts []ResourceChange
		onChangeObjs []*unstructured.Unstructured
		onChangeRead []bool
	)
	changesCh := make(chan ResourceChange, 64)
	var err error
	d, err = NewDynamicResourceCache(DynamicCacheConfig{
		DynamicClient:         dyn,
		Discovery:             bareWidgetDiscovery(gvr),
		Changes:               changesCh,
		WatchEmptyKindsLazily: true,
		OnChange: func(c ResourceChange, obj, _ any) {
			var foundInStore bool
			if c.Operation == OpAdd {
				if got, err := d.GetWatched(gvr, c.Namespace, c.Name); err == nil && got != nil && string(got.GetUID()) == c.UID {
					foundInStore = true
				}
			}
			onChangeMu.Lock()
			onChangeEvts = append(onChangeEvts, c)
			if u, ok := obj.(*unstructured.Unstructured); ok {
				onChangeObjs = append(onChangeObjs, u.DeepCopy())
			}
			onChangeRead = append(onChangeRead, foundInStore)
			onChangeMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewDynamicResourceCache: %v", err)
	}
	t.Cleanup(d.Stop)

	if err := d.EnsureWatching(gvr); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	<-bareWatchReady

	sinceBefore, ok := d.WatchedSince(gvr)
	if !ok {
		t.Fatal("WatchedSince before promotion failed")
	}

	var handlerReadOK atomic.Bool
	var handlerSawInitialList atomic.Bool
	gvrHandler := &recordedHandler{
		onAdd: func(u *unstructured.Unstructured, isInInitialList bool) {
			if isInInitialList {
				handlerSawInitialList.Store(true)
			}
			items, err := d.ListWatchedReadOnly(gvr)
			if err == nil && len(items) == 1 && items[0].GetUID() == u.GetUID() {
				handlerReadOK.Store(true)
			}
		},
	}
	if err := d.AddGVRChangeHandler(gvr, gvrHandler); err != nil {
		t.Fatalf("AddGVRChangeHandler on bare-watched GVR: %v", err)
	}

	objA := makeBareWidget("default", "w1", "uid-1", "101")
	objA.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "kubectl"}})
	objA.SetAnnotations(map[string]string{
		lastAppliedAnnotation: `{"big":"blob"}`,
		"keep":                "yes",
	})

	storeMu.Lock()
	objects = append(objects, objA.DeepCopy())
	storeMu.Unlock()

	bareWatcher.Add(objA.DeepCopy())

	// Wait until the promoted informer is blocked inside its initial List.
	select {
	case <-listEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("promoted informer never started its initial List")
	}

	// While the promoted informer's List is blocked, NO add event may fire yet.
	time.Sleep(30 * time.Millisecond)
	onChangeMu.Lock()
	earlyOnChange := len(onChangeEvts)
	onChangeMu.Unlock()
	earlyAdds, _, _ := gvrHandler.snapshot()
	if earlyOnChange != 0 || len(earlyAdds) != 0 || len(changesCh) != 0 {
		t.Fatalf("events delivered before promoted informer populated store: onChange=%d handler=%d changes=%d", earlyOnChange, len(earlyAdds), len(changesCh))
	}

	close(releaseList)

	waitUntilTrue(t, "promotion to informer", func() bool {
		return d.GetInformerCount() == 1 && d.GetBareWatchCount() == 0 && d.IsSynced(gvr)
	})
	<-infWatchReady

	waitUntilTrue(t, "add delivered to all surfaces", func() bool {
		adds, _, _ := gvrHandler.snapshot()
		onChangeMu.Lock()
		oc := len(onChangeEvts)
		onChangeMu.Unlock()
		return len(adds) == 1 && oc == 1 && len(changesCh) == 1
	})
	time.Sleep(50 * time.Millisecond)

	// Verify consumer reading the cache upon receiving the event saw the object.
	onChangeMu.Lock()
	evts := slices.Clone(onChangeEvts)
	objs := slices.Clone(onChangeObjs)
	reads := slices.Clone(onChangeRead)
	onChangeMu.Unlock()
	if len(evts) != 1 || evts[0].Operation != OpAdd || evts[0].UID != "uid-1" || !evts[0].Live {
		t.Fatalf("OnChange events = %+v, want single live OpAdd for uid-1", evts)
	}
	if !reads[0] {
		t.Fatal("OnChange consumer did not see object in cache when OpAdd fired")
	}
	if !handlerReadOK.Load() {
		t.Fatal("GVRChangeHandler did not see object in cache when OnAdd fired")
	}
	if handlerSawInitialList.Load() {
		t.Fatal("GVRChangeHandler received isInInitialList=true on promoted-from-empty add, want false")
	}
	if len(objs[0].GetManagedFields()) != 0 {
		t.Fatalf("object still has managedFields: %v", objs[0].GetManagedFields())
	}
	if _, hasLastApplied := objs[0].GetAnnotations()[lastAppliedAnnotation]; hasLastApplied {
		t.Fatal("object still has last-applied annotation")
	}
	if objs[0].GetAnnotations()["keep"] != "yes" {
		t.Fatal("unrelated annotation was lost during transform")
	}

	// Verify Changes channel received exactly one add and cache already holds it.
	chEvts := drainChanges(changesCh)
	if len(chEvts) != 1 || chEvts[0].Operation != OpAdd || chEvts[0].UID != "uid-1" || !chEvts[0].Live {
		t.Fatalf("Changes channel events = %+v, want single live OpAdd for uid-1", chEvts)
	}
	if got, err := d.GetWatched(gvr, "default", "w1"); err != nil || got.GetUID() != types.UID("uid-1") {
		t.Fatalf("GetWatched after Changes OpAdd = (%v, %v), want uid-1", got, err)
	}

	// Verify per-GVR handler received exactly one add (with transform applied).
	adds, _, _ := gvrHandler.snapshot()
	if len(adds) != 1 || string(adds[0].GetUID()) != "uid-1" {
		t.Fatalf("per-GVR handler adds = %d, want 1 for uid-1", len(adds))
	}
	if len(adds[0].GetManagedFields()) != 0 {
		t.Fatal("per-GVR handler received untransformed managedFields")
	}

	// WatchedSince preserved across promotion.
	sinceAfter, ok := d.WatchedSince(gvr)
	if !ok || !sinceAfter.Equal(sinceBefore) {
		t.Fatalf("WatchedSince after promotion = (%v, %v), want %v", sinceAfter, ok, sinceBefore)
	}

	// Subsequent update flows through the promoted informer normally.
	updated := makeBareWidget("default", "w1", "uid-1", "102")
	_ = unstructured.SetNestedField(updated.Object, "large", "spec", "size")
	infWatcher.Modify(updated)

	waitUntilTrue(t, "post-promotion update", func() bool {
		_, updates, _ := gvrHandler.snapshot()
		return len(updates) == 1
	})
	chAfter := drainChanges(changesCh)
	if len(chAfter) != 1 || chAfter[0].Operation != OpUpdate {
		t.Fatalf("post-promotion Changes = %+v, want 1 OpUpdate", chAfter)
	}
}

func TestBareWatch_HandoffObjectAndAddBeforeUpdateOrdering(t *testing.T) {
	gvr := testBareWidgetGVR()
	var (
		storeMu sync.Mutex
		objects []*unstructured.Unstructured
	)
	listEntered := make(chan struct{}, 4)
	releaseList := make(chan struct{})
	var listCalls atomic.Int32

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "WidgetList"},
	)
	dyn.PrependReactor("list", "widgets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if listCalls.Add(1) == 2 {
			listEntered <- struct{}{}
			<-releaseList
		}
		storeMu.Lock()
		defer storeMu.Unlock()
		lst := &unstructured.UnstructuredList{}
		lst.SetResourceVersion("200")
		for _, o := range objects {
			lst.Items = append(lst.Items, *o.DeepCopy())
		}
		return true, lst, nil
	})

	bareWatcher := watch.NewFake()
	infWatcher := watch.NewFake()
	t.Cleanup(func() { bareWatcher.Stop(); infWatcher.Stop() })
	var watchCount atomic.Int32
	bareWatchReady := make(chan struct{})
	infWatchReady := make(chan struct{})
	dyn.PrependWatchReactor("widgets", func(action k8stesting.Action) (bool, watch.Interface, error) {
		n := watchCount.Add(1)
		if n == 1 {
			close(bareWatchReady)
			return true, bareWatcher, nil
		}
		if n == 2 {
			close(infWatchReady)
		}
		return true, infWatcher, nil
	})

	var (
		onChangeMu   sync.Mutex
		onChangeEvts []ResourceChange
	)
	changesCh := make(chan ResourceChange, 64)
	d, err := NewDynamicResourceCache(DynamicCacheConfig{
		DynamicClient:         dyn,
		Discovery:             bareWidgetDiscovery(gvr),
		Changes:               changesCh,
		WatchEmptyKindsLazily: true,
		OnChange: func(c ResourceChange, _, _ any) {
			onChangeMu.Lock()
			onChangeEvts = append(onChangeEvts, c)
			onChangeMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewDynamicResourceCache: %v", err)
	}
	t.Cleanup(d.Stop)

	if err := d.EnsureWatching(gvr); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	<-bareWatchReady

	gvrHandler := &recordedHandler{}
	if err := d.AddGVRChangeHandler(gvr, gvrHandler); err != nil {
		t.Fatalf("AddGVRChangeHandler: %v", err)
	}

	// objA triggers promotion at RV 201; before the promoted informer's List
	// completes, objA is updated to RV 202 and objB is created at RV 203.
	objA := makeBareWidget("default", "w1", "uid-a", "201")
	objAUpdated := makeBareWidget("default", "w1", "uid-a", "202")
	_ = unstructured.SetNestedField(objAUpdated.Object, "medium", "spec", "size")
	objB := makeBareWidget("default", "w2", "uid-b", "203")

	bareWatcher.Add(objA.DeepCopy())

	select {
	case <-listEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("promoted informer never started List")
	}

	storeMu.Lock()
	objects = append(objects, objAUpdated.DeepCopy(), objB.DeepCopy())
	storeMu.Unlock()
	close(releaseList)

	<-infWatchReady
	// Send a follow-up Modify for uid-a right after the informer opens its watch.
	objAFinal := makeBareWidget("default", "w1", "uid-a", "204")
	_ = unstructured.SetNestedField(objAFinal.Object, "large", "spec", "size")
	infWatcher.Modify(objAFinal)

	waitUntilTrue(t, "both objects readable and update delivered", func() bool {
		onChangeMu.Lock()
		n := len(onChangeEvts)
		onChangeMu.Unlock()
		_, upds, _ := gvrHandler.snapshot()
		return n >= 3 && len(upds) >= 1 && len(changesCh) >= 3
	})
	time.Sleep(50 * time.Millisecond)

	// Assert add precedes update for uid-a on OnChange, Changes, and gvrHandler.
	assertAddBeforeUpdate := func(surface string, ops []struct {
		op, uid string
		live    bool
	}) {
		t.Helper()
		addIdxA, updIdxA := -1, -1
		var addUIDs []string
		for i, e := range ops {
			if e.op == OpAdd {
				if !e.live {
					t.Fatalf("%s: expected Live=true on promoted initial-list add: %+v", surface, e)
				}
				addUIDs = append(addUIDs, e.uid)
				if e.uid == "uid-a" && addIdxA == -1 {
					addIdxA = i
				}
			}
			if e.op == OpUpdate && e.uid == "uid-a" && updIdxA == -1 {
				updIdxA = i
			}
		}
		slices.Sort(addUIDs)
		if !slices.Equal(addUIDs, []string{"uid-a", "uid-b"}) {
			t.Fatalf("%s: adds = %v, want [uid-a uid-b]", surface, addUIDs)
		}
		if addIdxA == -1 || updIdxA == -1 || addIdxA >= updIdxA {
			t.Fatalf("%s: expected OpAdd(uid-a) before OpUpdate(uid-a), got addIdx=%d updIdx=%d in %+v", surface, addIdxA, updIdxA, ops)
		}
	}

	onChangeMu.Lock()
	ocSnap := slices.Clone(onChangeEvts)
	onChangeMu.Unlock()
	var ocOps []struct {
		op, uid string
		live    bool
	}
	for _, e := range ocSnap {
		ocOps = append(ocOps, struct {
			op, uid string
			live    bool
		}{e.Operation, e.UID, e.Live})
	}
	assertAddBeforeUpdate("OnChange", ocOps)

	var chOps []struct {
		op, uid string
		live    bool
	}
	for _, e := range drainChanges(changesCh) {
		chOps = append(chOps, struct {
			op, uid string
			live    bool
		}{e.Operation, e.UID, e.Live})
	}
	assertAddBeforeUpdate("Changes", chOps)

	var hOps []struct {
		op, uid string
		live    bool
	}
	for _, e := range gvrHandler.eventLog() {
		if e.op == OpAdd && e.isInInitialList {
			t.Fatalf("gvrHandler: expected isInInitialList=false, got true for %s", e.obj.GetUID())
		}
		hOps = append(hOps, struct {
			op, uid string
			live    bool
		}{e.op, string(e.obj.GetUID()), true})
	}
	assertAddBeforeUpdate("gvrHandler", hOps)
}

func TestBareWatch_ModifiedAndDeletedTriggers(t *testing.T) {
	t.Run("Modified promotes as live add", func(t *testing.T) {
		gvr := testBareWidgetGVR()
		obj := makeBareWidget("default", "w-mod", "uid-mod", "301")
		var objects []*unstructured.Unstructured
		var mu sync.Mutex
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{gvr: "WidgetList"},
		)
		dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
			mu.Lock()
			defer mu.Unlock()
			lst := &unstructured.UnstructuredList{}
			lst.SetResourceVersion("300")
			for _, o := range objects {
				lst.Items = append(lst.Items, *o.DeepCopy())
			}
			return true, lst, nil
		})
		bareW, infW := watch.NewFake(), watch.NewFake()
		t.Cleanup(func() { bareW.Stop(); infW.Stop() })
		var wc atomic.Int32
		ready := make(chan struct{})
		dyn.PrependWatchReactor("widgets", func(k8stesting.Action) (bool, watch.Interface, error) {
			if wc.Add(1) == 1 {
				close(ready)
				return true, bareW, nil
			}
			return true, infW, nil
		})

		changesCh := make(chan ResourceChange, 16)
		d, err := NewDynamicResourceCache(DynamicCacheConfig{
			DynamicClient:         dyn,
			Discovery:             bareWidgetDiscovery(gvr),
			Changes:               changesCh,
			WatchEmptyKindsLazily: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(d.Stop)
		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		<-ready

		mu.Lock()
		objects = append(objects, obj.DeepCopy())
		mu.Unlock()
		bareW.Modify(obj.DeepCopy())

		waitUntilTrue(t, "promoted informer synced", func() bool {
			return d.GetInformerCount() == 1 && d.IsSynced(gvr)
		})
		time.Sleep(50 * time.Millisecond)

		evts := drainChanges(changesCh)
		if len(evts) != 1 || evts[0].Operation != OpAdd || evts[0].UID != "uid-mod" || !evts[0].Live {
			t.Fatalf("Modified trigger Changes = %+v, want single live OpAdd", evts)
		}
	})

	t.Run("Deleted promotes and delivers delete after sync", func(t *testing.T) {
		gvr := testBareWidgetGVR()
		obj := makeBareWidget("default", "w-del", "uid-del", "401")
		obj.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "kubectl"}})
		listEntered := make(chan struct{}, 4)
		releaseList := make(chan struct{})
		var listCalls atomic.Int32
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{gvr: "WidgetList"},
		)
		dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
			if listCalls.Add(1) == 2 {
				listEntered <- struct{}{}
				<-releaseList
			}
			lst := &unstructured.UnstructuredList{}
			lst.SetResourceVersion("400")
			return true, lst, nil
		})
		bareW, infW := watch.NewFake(), watch.NewFake()
		t.Cleanup(func() { bareW.Stop(); infW.Stop() })
		var wc atomic.Int32
		ready := make(chan struct{})
		dyn.PrependWatchReactor("widgets", func(k8stesting.Action) (bool, watch.Interface, error) {
			if wc.Add(1) == 1 {
				close(ready)
				return true, bareW, nil
			}
			return true, infW, nil
		})

		changesCh := make(chan ResourceChange, 16)
		d, err := NewDynamicResourceCache(DynamicCacheConfig{
			DynamicClient:         dyn,
			Discovery:             bareWidgetDiscovery(gvr),
			Changes:               changesCh,
			WatchEmptyKindsLazily: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(d.Stop)
		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		<-ready

		h := &recordedHandler{}
		if err := d.AddGVRChangeHandler(gvr, h); err != nil {
			t.Fatal(err)
		}
		bareW.Delete(obj.DeepCopy())

		select {
		case <-listEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("promoted informer never started List")
		}
		time.Sleep(30 * time.Millisecond)
		if _, _, dels := h.snapshot(); len(dels) != 0 || len(changesCh) != 0 {
			t.Fatalf("delete delivered before promoted informer synced: handler=%d changes=%d", len(dels), len(changesCh))
		}
		close(releaseList)

		waitUntilTrue(t, "promoted informer synced and delete delivered", func() bool {
			_, _, dels := h.snapshot()
			return d.GetInformerCount() == 1 && d.IsSynced(gvr) && len(dels) == 1 && len(changesCh) == 1
		})

		evts := drainChanges(changesCh)
		if len(evts) != 1 || evts[0].Operation != OpDelete || evts[0].UID != "uid-del" {
			t.Fatalf("Deleted trigger Changes = %+v, want single OpDelete", evts)
		}
		_, _, dels := h.snapshot()
		if len(dels) != 1 || string(dels[0].GetUID()) != "uid-del" {
			t.Fatalf("per-GVR handler deletes = %d, want 1", len(dels))
		}
		if len(dels[0].GetManagedFields()) != 0 {
			t.Fatal("deleted trigger object still has managedFields")
		}
	})

	t.Run("Deleted trigger skipped when object recreated before initial list", func(t *testing.T) {
		gvr := testBareWidgetGVR()
		deletedObj := makeBareWidget("default", "w-same", "uid-old", "401")
		recreatedObj := makeBareWidget("default", "w-same", "uid-new", "402")
		var listCalls atomic.Int32
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{gvr: "WidgetList"},
		)
		dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
			lst := &unstructured.UnstructuredList{}
			lst.SetResourceVersion("402")
			if listCalls.Add(1) >= 2 {
				lst.Items = append(lst.Items, *recreatedObj.DeepCopy())
			}
			return true, lst, nil
		})
		bareW, infW := watch.NewFake(), watch.NewFake()
		t.Cleanup(func() { bareW.Stop(); infW.Stop() })
		var wc atomic.Int32
		ready := make(chan struct{})
		dyn.PrependWatchReactor("widgets", func(k8stesting.Action) (bool, watch.Interface, error) {
			if wc.Add(1) == 1 {
				close(ready)
				return true, bareW, nil
			}
			return true, infW, nil
		})

		changesCh := make(chan ResourceChange, 16)
		d, err := NewDynamicResourceCache(DynamicCacheConfig{
			DynamicClient:         dyn,
			Discovery:             bareWidgetDiscovery(gvr),
			Changes:               changesCh,
			WatchEmptyKindsLazily: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(d.Stop)
		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		<-ready

		h := &recordedHandler{}
		if err := d.AddGVRChangeHandler(gvr, h); err != nil {
			t.Fatal(err)
		}
		bareW.Delete(deletedObj.DeepCopy())

		waitUntilTrue(t, "recreated object synced and added", func() bool {
			adds, _, _ := h.snapshot()
			return d.IsSynced(gvr) && len(adds) == 1
		})
		// Allow WaitForCacheSync's 100ms poll to settle so any stale delete would have fired.
		time.Sleep(150 * time.Millisecond)

		evts := drainChanges(changesCh)
		if len(evts) != 1 || evts[0].Operation != OpAdd || evts[0].UID != "uid-new" {
			t.Fatalf("Changes = %+v, want single OpAdd for uid-new (no stale OpDelete)", evts)
		}
		adds, _, dels := h.snapshot()
		if len(adds) != 1 || len(dels) != 0 {
			t.Fatalf("handler got adds=%d deletes=%d, want 1 and 0", len(adds), len(dels))
		}
	})
}

func TestBareWatch_BookmarkServerCloseAnd410RelistResumeOrPromote(t *testing.T) {
	shrinkBareWatchBackoff(t)
	gvr := testBareWidgetGVR()

	var (
		mu       sync.Mutex
		listStep int
		objects  []*unstructured.Unstructured
		watchRVs []string
	)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "WidgetList"},
	)
	dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		listStep++
		lst := &unstructured.UnstructuredList{}
		switch listStep {
		case 1:
			lst.SetResourceVersion("10")
		case 2:
			// Re-list after Watch() 410 Gone: still empty, new RV 20.
			lst.SetResourceVersion("20")
		case 3:
			// Re-list after watch.Error 410 Gone: now has an item -> promote!
			lst.SetResourceVersion("30")
			for _, o := range objects {
				lst.Items = append(lst.Items, *o.DeepCopy())
			}
		default:
			// Promoted informer's initial list.
			lst.SetResourceVersion("30")
			for _, o := range objects {
				lst.Items = append(lst.Items, *o.DeepCopy())
			}
		}
		return true, lst, nil
	})

	w1 := watch.NewFake()
	w2 := watch.NewFake()
	w3 := watch.NewFake()
	infW := watch.NewFake()
	t.Cleanup(func() { w1.Stop(); w2.Stop(); w3.Stop(); infW.Stop() })

	w1Ready := make(chan struct{})
	w2Ready := make(chan struct{})
	w3Ready := make(chan struct{})

	var watchStep atomic.Int32
	dyn.PrependWatchReactor("widgets", func(action k8stesting.Action) (bool, watch.Interface, error) {
		wa := action.(k8stesting.WatchAction)
		rv := wa.GetWatchRestrictions().ResourceVersion
		mu.Lock()
		watchRVs = append(watchRVs, rv)
		mu.Unlock()

		switch watchStep.Add(1) {
		case 1:
			close(w1Ready)
			return true, w1, nil
		case 2:
			// After bookmark + server close on w1, return 410 directly from Watch().
			return true, nil, apierrors.NewResourceExpired("too old resource version")
		case 3:
			close(w2Ready)
			return true, w2, nil
		case 4:
			close(w3Ready)
			return true, w3, nil
		default:
			return true, infW, nil
		}
	})

	changesCh := make(chan ResourceChange, 16)
	d, err := NewDynamicResourceCache(DynamicCacheConfig{
		DynamicClient:         dyn,
		Discovery:             bareWidgetDiscovery(gvr),
		Changes:               changesCh,
		WatchEmptyKindsLazily: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopAndWaitBareWatches(t, d) })

	if err := d.EnsureWatching(gvr); err != nil {
		t.Fatal(err)
	}
	<-w1Ready

	// Send bookmark RV=15 then simulate clean server close; next Watch() must resume from "15",
	// gets 410 Gone, re-lists (RV=20), and opens w2 at RV=20.
	bm := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.io/v1", "kind": "Widget",
		"metadata": map[string]any{"resourceVersion": "15"},
	}}
	w1.Action(watch.Bookmark, bm)
	time.Sleep(10 * time.Millisecond)
	w1.Stop()

	select {
	case <-w2Ready:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for watch reconnect after 410 from Watch()")
	}

	if d.GetInformerCount() != 0 || d.GetBareWatchCount() != 1 {
		t.Fatalf("empty 410 relist should stay bare-watched: informers=%d bare=%d", d.GetInformerCount(), d.GetBareWatchCount())
	}

	// Now create an object and send a 410 watch.Error event on w2 -> re-lists, finds item, promotes!
	obj := makeBareWidget("default", "from-relist", "uid-relist", "30")
	mu.Lock()
	objects = append(objects, obj)
	mu.Unlock()

	w2.Error(&metav1.Status{
		Status:  metav1.StatusFailure,
		Reason:  metav1.StatusReasonExpired,
		Code:    410,
		Message: "too old resource version",
	})

	waitUntilTrue(t, "promotion after 410 watch.Error non-empty relist", func() bool {
		return d.GetInformerCount() == 1 && d.GetBareWatchCount() == 0 && d.IsSynced(gvr)
	})
	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	gotRVs := slices.Clone(watchRVs)
	mu.Unlock()
	if len(gotRVs) < 3 || gotRVs[0] != "10" || gotRVs[1] != "15" || gotRVs[2] != "20" {
		t.Fatalf("bare watch RVs = %v, want prefix [10 15 20]", gotRVs)
	}
	for i := 0; i < 3; i++ {
		if !validWatchRV(gotRVs[i]) {
			t.Fatalf("bare watch used invalid RV %q", gotRVs[i])
		}
	}

	evts := drainChanges(changesCh)
	if len(evts) != 1 || evts[0].Operation != OpAdd || evts[0].UID != "uid-relist" || !evts[0].Live {
		t.Fatalf("410 promotion Changes = %+v, want single live OpAdd for uid-relist", evts)
	}
}

func TestBareWatch_NeverWatchesEmptyOrZeroRV(t *testing.T) {
	for _, rv := range []string{"", "0"} {
		t.Run("rv="+rv, func(t *testing.T) {
			gvr := testBareWidgetGVR()
			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
				runtime.NewScheme(),
				map[schema.GroupVersionResource]string{gvr: "WidgetList"},
			)
			dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
				lst := &unstructured.UnstructuredList{}
				lst.SetResourceVersion(rv)
				return true, lst, nil
			})
			d, err := NewDynamicResourceCache(DynamicCacheConfig{
				DynamicClient:         dyn,
				Discovery:             bareWidgetDiscovery(gvr),
				WatchEmptyKindsLazily: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(d.Stop)

			if err := d.EnsureWatching(gvr); err != nil {
				t.Fatal(err)
			}
			if d.GetBareWatchCount() != 0 || d.GetInformerCount() != 1 {
				t.Fatalf("invalid RV %q must fall back to informer: bare=%d inf=%d", rv, d.GetBareWatchCount(), d.GetInformerCount())
			}
		})
	}
}

func TestBareWatch_TerminalErrorsStopWatchForGood(t *testing.T) {
	shrinkBareWatchBackoff(t)

	cases := []struct {
		name           string
		err            error
		asEvent        bool
		wantState      DynamicObservationState
		wantReasonCode string
	}{
		{
			name:           "Forbidden from Watch",
			err:            apierrors.NewForbidden(testBareWidgetGVR().GroupResource(), "", errors.New("denied")),
			wantState:      DynamicObservationDenied,
			wantReasonCode: "access_denied",
		},
		{
			name:           "Unauthorized from Watch",
			err:            apierrors.NewUnauthorized("token expired"),
			wantState:      DynamicObservationDenied,
			wantReasonCode: "credentials_rejected",
		},
		{
			name:           "NotFound from Watch",
			err:            apierrors.NewNotFound(testBareWidgetGVR().GroupResource(), ""),
			wantState:      DynamicObservationUnwatched,
			wantReasonCode: "not_observed",
		},
		{
			name:           "Forbidden as watch.Error event",
			err:            apierrors.NewForbidden(testBareWidgetGVR().GroupResource(), "", errors.New("revoked")),
			asEvent:        true,
			wantState:      DynamicObservationDenied,
			wantReasonCode: "access_denied",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gvr := testBareWidgetGVR()
			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
				runtime.NewScheme(),
				map[schema.GroupVersionResource]string{gvr: "WidgetList"},
			)
			dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
				lst := &unstructured.UnstructuredList{}
				lst.SetResourceVersion("50")
				return true, lst, nil
			})
			var watchCalls atomic.Int32
			fw := watch.NewFake()
			t.Cleanup(fw.Stop)
			dyn.PrependWatchReactor("widgets", func(k8stesting.Action) (bool, watch.Interface, error) {
				watchCalls.Add(1)
				if tc.asEvent {
					return true, fw, nil
				}
				return true, nil, tc.err
			})

			d, err := NewDynamicResourceCache(DynamicCacheConfig{
				DynamicClient:         dyn,
				Discovery:             bareWidgetDiscovery(gvr),
				WatchEmptyKindsLazily: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { stopAndWaitBareWatches(t, d) })

			if err := d.EnsureWatching(gvr); err != nil {
				t.Fatal(err)
			}
			if tc.asEvent {
				waitUntilTrue(t, "watch started", func() bool { return watchCalls.Load() == 1 })
				status := tc.err.(apierrors.APIStatus).Status()
				fw.Error(&status)
			}

			waitUntilTrue(t, "bare watch terminated", func() bool {
				return d.GetBareWatchCount() == 0
			})
			time.Sleep(30 * time.Millisecond)

			if got := watchCalls.Load(); got != 1 {
				t.Fatalf("Watch called %d times after terminal error, want 1", got)
			}
			obs := d.Observation(gvr)
			if obs.State != tc.wantState || obs.ReasonCode != tc.wantReasonCode {
				t.Fatalf("Observation = %+v, want state=%s reason=%s", obs, tc.wantState, tc.wantReasonCode)
			}
			if apierrors.IsForbidden(tc.err) && d.recentDenial(gvr, "") == nil {
				t.Fatal("Forbidden terminal error was not recorded in deniedScopes")
			}
		})
	}
}

func TestBareWatch_NamespaceFallbackAndClusterWideSupersession(t *testing.T) {
	gvr := testBareWidgetGVR()
	objA := makeBareWidget("ns-a", "w-a", "uid-a", "60")
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "WidgetList"},
	)
	dyn.PrependReactor("list", "widgets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		switch action.GetNamespace() {
		case "":
			return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("denied"))
		case "ns-a":
			lst := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*objA.DeepCopy()}}
			lst.SetResourceVersion("60")
			return true, lst, nil
		case "ns-b":
			lst := &unstructured.UnstructuredList{}
			lst.SetResourceVersion("60")
			return true, lst, nil
		default:
			return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("denied"))
		}
	})

	d, err := NewDynamicResourceCache(DynamicCacheConfig{
		DynamicClient:         dyn,
		Discovery:             bareWidgetDiscovery(gvr),
		NamespaceFallbacks:    []string{"ns-a", "ns-b"},
		WatchEmptyKindsLazily: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Stop)

	if err := d.EnsureWatching(gvr); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	if !d.WaitForSync(gvr, 3*time.Second) {
		t.Fatal("WaitForSync timed out")
	}

	if d.GetInformerCount() != 1 || d.GetBareWatchCount() != 1 {
		t.Fatalf("expected 1 informer (ns-a) and 1 bare watch (ns-b), got inf=%d bare=%d", d.GetInformerCount(), d.GetBareWatchCount())
	}
	if n, err := d.Count(gvr, nil); err != nil || n != 1 {
		t.Fatalf("Count(nil) = (%d, %v), want (1, nil)", n, err)
	}
	if n, err := d.Count(gvr, []string{"ns-b"}); err != nil || n != 0 {
		t.Fatalf("Count([ns-b]) = (%d, %v), want (0, nil)", n, err)
	}
	if cw := d.CountWatched(nil); cw[gvr] != 1 {
		t.Fatalf("CountWatched(nil) = %v, want 1", cw)
	}
	if obs := d.Observation(gvr); obs.State != DynamicObservationSynced || !slices.Equal(obs.Namespaces, []string{"ns-a", "ns-b"}) {
		t.Fatalf("Observation = %+v, want synced with [ns-a ns-b]", obs)
	}
	if !d.IsNamespaceSynced(gvr, "ns-b") {
		t.Fatal("ns-b bare watch should report IsNamespaceSynced=true")
	}

	// Capture ns-b's bare watch done channel before supersession.
	d.mu.RLock()
	bw := d.bareWatches[informerKey{gvr: gvr, ns: "ns-b"}]
	d.mu.RUnlock()
	if bw == nil {
		t.Fatal("expected bare watch for ns-b")
	}

	// A later cluster-wide informer supersedes both ns-a's informer and ns-b's bare watch.
	if err := d.startWatching(gvr, ""); err != nil {
		t.Fatalf("startWatching cluster-wide: %v", err)
	}
	select {
	case <-bw.done:
	case <-time.After(3 * time.Second):
		t.Fatal("ns-b bare watch goroutine did not exit after cluster-wide supersession")
	}
	if d.GetBareWatchCount() != 0 || d.GetInformerCount() != 1 {
		t.Fatalf("after supersession: bare=%d inf=%d, want 0 and 1", d.GetBareWatchCount(), d.GetInformerCount())
	}
}

func TestBareWatch_StopLeavesNoGoroutines(t *testing.T) {
	gvrs := []schema.GroupVersionResource{
		{Group: "example.io", Version: "v1", Resource: "widgets"},
		{Group: "example.io", Version: "v1", Resource: "gadgets"},
		{Group: "example.io", Version: "v1", Resource: "gizmos"},
	}
	lists := make(map[schema.GroupVersionResource]string, len(gvrs))
	for _, g := range gvrs {
		lists[g] = "WidgetList"
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists)
	dyn.PrependReactor("list", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
		lst := &unstructured.UnstructuredList{}
		lst.SetResourceVersion("77")
		return true, lst, nil
	})

	d, err := NewDynamicResourceCache(DynamicCacheConfig{
		DynamicClient:         dyn,
		Discovery:             bareWidgetDiscovery(gvrs...),
		WatchEmptyKindsLazily: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	label := pprof.Labels("bare-stop-test", t.Name())
	pprof.SetGoroutineLabels(pprof.WithLabels(context.Background(), label))
	t.Cleanup(func() { pprof.SetGoroutineLabels(context.Background()) })

	d.WarmupParallel(gvrs, 3*time.Second)
	if got := d.GetBareWatchCount(); got != len(gvrs) {
		t.Fatalf("GetBareWatchCount = %d, want %d", got, len(gvrs))
	}

	d.mu.RLock()
	dones := make([]<-chan struct{}, 0, len(d.bareWatches))
	for _, bw := range d.bareWatches {
		dones = append(dones, bw.done)
	}
	d.mu.RUnlock()

	d.Stop()

	for _, done := range dones {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("bare watch goroutine did not exit after Stop")
		}
	}
	waitUntilTrue(t, "zero bare watch goroutines remain", func() bool {
		for _, g := range goroutineGroupsWithLabel(t, "bare-stop-test", t.Name()) {
			if strings.Contains(g, "runBareWatch") {
				return false
			}
		}
		return true
	})
}

func TestBareWatch_OptionOffUsesInformerAsToday(t *testing.T) {
	gvr := testBareWidgetGVR()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "WidgetList"},
	)
	dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
		lst := &unstructured.UnstructuredList{}
		lst.SetResourceVersion("99")
		return true, lst, nil
	})

	d, err := NewDynamicResourceCache(DynamicCacheConfig{
		DynamicClient:         dyn,
		Discovery:             bareWidgetDiscovery(gvr),
		WatchEmptyKindsLazily: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Stop)

	if err := d.EnsureWatching(gvr); err != nil {
		t.Fatal(err)
	}
	if !d.WaitForSync(gvr, 3*time.Second) {
		t.Fatal("informer did not sync")
	}
	if d.GetInformerCount() != 1 || d.GetBareWatchCount() != 0 {
		t.Fatalf("option off: inf=%d bare=%d, want 1 and 0", d.GetInformerCount(), d.GetBareWatchCount())
	}
}

func TestBareWatch_ConcurrentDoublePromotionIsSafe(t *testing.T) {
	gvr := testBareWidgetGVR()
	obj := makeBareWidget("default", "w1", "uid-race", "101")
	var listCalls atomic.Int32
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "WidgetList"},
	)
	dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
		lst := &unstructured.UnstructuredList{}
		lst.SetResourceVersion("100")
		if listCalls.Add(1) >= 2 {
			lst.Items = append(lst.Items, *obj.DeepCopy())
		}
		return true, lst, nil
	})

	var adds atomic.Int32
	d, err := NewDynamicResourceCache(DynamicCacheConfig{
		DynamicClient:         dyn,
		Discovery:             bareWidgetDiscovery(gvr),
		WatchEmptyKindsLazily: true,
		OnChange: func(c ResourceChange, _, _ any) {
			if c.Operation == OpAdd {
				adds.Add(1)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Stop)

	if err := d.EnsureWatching(gvr); err != nil {
		t.Fatal(err)
	}
	key := informerKey{gvr: gvr}
	d.mu.RLock()
	bw := d.bareWatches[key]
	d.mu.RUnlock()
	if bw == nil {
		t.Fatal("expected bare watch")
	}

	ev := &watch.Event{Type: watch.Added, Object: obj.DeepCopy()}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d.promoteBareWatch(key, bw, ev)
		}()
	}
	wg.Wait()

	waitUntilTrue(t, "promoted informer synced and add delivered", func() bool {
		return d.GetInformerCount() == 1 && d.GetBareWatchCount() == 0 && d.IsSynced(gvr) && adds.Load() == 1
	})
	time.Sleep(50 * time.Millisecond)
	if got := adds.Load(); got != 1 {
		t.Fatalf("concurrent promotion delivered %d adds, want 1", got)
	}
}

func TestBareWatch_DeleteDuringHandoffLeavesNoGhost(t *testing.T) {
	gvr := testBareWidgetGVR()
	listEntered := make(chan struct{}, 4)
	releaseList := make(chan struct{})
	var listCalls atomic.Int32
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "WidgetList"},
	)
	dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
		if listCalls.Add(1) == 2 {
			listEntered <- struct{}{}
			<-releaseList
		}
		// Object is already gone when the promoted informer lists.
		lst := &unstructured.UnstructuredList{}
		lst.SetResourceVersion("105")
		return true, lst, nil
	})
	bareW, infW := watch.NewFake(), watch.NewFake()
	t.Cleanup(func() { bareW.Stop(); infW.Stop() })
	var wc atomic.Int32
	bareReady := make(chan struct{})
	infReady := make(chan struct{})
	dyn.PrependWatchReactor("widgets", func(k8stesting.Action) (bool, watch.Interface, error) {
		switch wc.Add(1) {
		case 1:
			close(bareReady)
			return true, bareW, nil
		case 2:
			close(infReady)
			return true, infW, nil
		default:
			return true, infW, nil
		}
	})

	var (
		ocMu   sync.Mutex
		ocEvts []ResourceChange
	)
	changesCh := make(chan ResourceChange, 16)
	d, err := NewDynamicResourceCache(DynamicCacheConfig{
		DynamicClient:         dyn,
		Discovery:             bareWidgetDiscovery(gvr),
		Changes:               changesCh,
		WatchEmptyKindsLazily: true,
		OnChange: func(c ResourceChange, _, _ any) {
			ocMu.Lock()
			ocEvts = append(ocEvts, c)
			ocMu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Stop)

	if err := d.EnsureWatching(gvr); err != nil {
		t.Fatal(err)
	}
	<-bareReady

	h := &recordedHandler{}
	if err := d.AddGVRChangeHandler(gvr, h); err != nil {
		t.Fatal(err)
	}

	ephemeral := makeBareWidget("default", "w-ephemeral", "uid-ephemeral", "101")
	bareW.Add(ephemeral)

	select {
	case <-listEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("promoted informer never started List")
	}
	close(releaseList)

	waitUntilTrue(t, "promoted informer synced", func() bool {
		return d.GetInformerCount() == 1 && d.IsSynced(gvr)
	})
	<-infReady
	time.Sleep(50 * time.Millisecond)

	ocMu.Lock()
	ocCount := len(ocEvts)
	ocMu.Unlock()
	adds, _, dels := h.snapshot()
	if ocCount != 0 || len(adds) != 0 || len(dels) != 0 || len(changesCh) != 0 {
		t.Fatalf("vanished trigger must not emit ghost events: onChange=%d adds=%d dels=%d changes=%d", ocCount, len(adds), len(dels), len(changesCh))
	}

	// A later object with the same name must be delivered cleanly.
	recreated := makeBareWidget("default", "w-ephemeral", "uid-new", "106")
	infW.Add(recreated)
	waitUntilTrue(t, "recreated object delivered", func() bool {
		a, _, _ := h.snapshot()
		return len(a) == 1 && len(changesCh) == 1
	})
	evts := drainChanges(changesCh)
	if len(evts) != 1 || evts[0].Operation != OpAdd || evts[0].UID != "uid-new" {
		t.Fatalf("recreated Changes = %+v, want single OpAdd uid-new", evts)
	}
}

func interceptBareWatchWaits(t *testing.T, base, maxBackoff, minLifetime time.Duration) (delays func() []time.Duration) {
	t.Helper()
	oldBase, oldMax, oldMin, oldWait := bareWatchBaseBackoff, bareWatchMaxBackoff, bareWatchMinLifetime, bareWatchWait
	bareWatchBaseBackoff = base
	bareWatchMaxBackoff = maxBackoff
	bareWatchMinLifetime = minLifetime

	var (
		mu       sync.Mutex
		recorded []time.Duration
	)
	bareWatchWait = func(ctx context.Context, delay time.Duration) bool {
		if ctx.Err() != nil {
			return false
		}
		mu.Lock()
		recorded = append(recorded, delay)
		mu.Unlock()
		return true
	}
	t.Cleanup(func() {
		bareWatchBaseBackoff = oldBase
		bareWatchMaxBackoff = oldMax
		bareWatchMinLifetime = oldMin
		bareWatchWait = oldWait
	})
	return func() []time.Duration {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(recorded)
	}
}

func assertGrowingBackoff(t *testing.T, got []time.Duration, base time.Duration) {
	t.Helper()
	if len(got) < 4 {
		t.Fatalf("need at least 4 backoff waits, got %d (%v)", len(got), got)
	}
	// bareWatchJitter returns [d/2, d], so step k (base*2^k) lies in [base*2^(k-1), base*2^k].
	for k := range 4 {
		lo := (base << k) / 2
		hi := base << k
		if got[k] < lo || got[k] > hi {
			t.Fatalf("delay[%d] = %v, want in [%v, %v] (all: %v)", k, got[k], lo, hi, got)
		}
	}
	if !(got[2] > got[0] && got[3] > got[1]) {
		t.Fatalf("backoff delays did not grow: %v", got)
	}
}

func TestBareWatch_BackoffGrowsAndResetsOnlyWhenHealthy(t *testing.T) {
	const (
		base        = 100 * time.Millisecond
		maxBackoff  = 1600 * time.Millisecond
		minLifetime = 5 * time.Second
	)

	t.Run("repeated 410 from Watch", func(t *testing.T) {
		getDelays := interceptBareWatchWaits(t, base, maxBackoff, minLifetime)
		gvr := testBareWidgetGVR()
		var listSeq atomic.Int32
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{gvr: "WidgetList"},
		)
		dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
			n := listSeq.Add(1)
			lst := &unstructured.UnstructuredList{}
			lst.SetResourceVersion(fmt.Sprintf("%d", 10+n))
			return true, lst, nil
		})
		done := make(chan struct{})
		var watchCalls atomic.Int32
		dyn.PrependWatchReactor("widgets", func(k8stesting.Action) (bool, watch.Interface, error) {
			if watchCalls.Add(1) <= 5 {
				return true, nil, apierrors.NewResourceExpired("too old resource version")
			}
			select {
			case <-done:
			default:
				close(done)
			}
			fw := watch.NewFake()
			t.Cleanup(fw.Stop)
			return true, fw, nil
		})

		d, err := NewDynamicResourceCache(DynamicCacheConfig{
			DynamicClient:         dyn,
			Discovery:             bareWidgetDiscovery(gvr),
			WatchEmptyKindsLazily: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stopAndWaitBareWatches(t, d) })
		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for 410 retry sequence")
		}
		assertGrowingBackoff(t, getDelays(), base)
	})

	t.Run("repeated watch.Error events", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status metav1.Status
			count  int32
		}{
			{
				name:   "410 Expired",
				status: metav1.Status{Status: metav1.StatusFailure, Reason: metav1.StatusReasonExpired, Code: 410, Message: "expired"},
				count:  5,
			},
			{
				name:   "500 InternalError",
				status: metav1.Status{Status: metav1.StatusFailure, Reason: metav1.StatusReasonInternalError, Code: 500, Message: "boom"},
				count:  4,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				getDelays := interceptBareWatchWaits(t, base, maxBackoff, minLifetime)
				gvr := testBareWidgetGVR()
				var listSeq atomic.Int32
				dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
					runtime.NewScheme(),
					map[schema.GroupVersionResource]string{gvr: "WidgetList"},
				)
				dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
					n := listSeq.Add(1)
					lst := &unstructured.UnstructuredList{}
					lst.SetResourceVersion(fmt.Sprintf("%d", 20+n))
					return true, lst, nil
				})
				done := make(chan struct{})
				var watchCalls atomic.Int32
				dyn.PrependWatchReactor("widgets", func(k8stesting.Action) (bool, watch.Interface, error) {
					fw := watch.NewFake()
					t.Cleanup(fw.Stop)
					if watchCalls.Add(1) <= tc.count {
						s := tc.status
						go fw.Error(&s)
					} else {
						select {
						case <-done:
						default:
							close(done)
						}
					}
					return true, fw, nil
				})

				d, err := NewDynamicResourceCache(DynamicCacheConfig{
					DynamicClient:         dyn,
					Discovery:             bareWidgetDiscovery(gvr),
					WatchEmptyKindsLazily: true,
				})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { stopAndWaitBareWatches(t, d) })
				if err := d.EnsureWatching(gvr); err != nil {
					t.Fatal(err)
				}
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					t.Fatal("timed out waiting for watch.Error sequence")
				}
				assertGrowingBackoff(t, getDelays(), base)
			})
		}
	})

	t.Run("repeated 410 watch.Error after min lifetime", func(t *testing.T) {
		const shortMinLifetime = 5 * time.Millisecond
		getDelays := interceptBareWatchWaits(t, base, maxBackoff, shortMinLifetime)
		gvr := testBareWidgetGVR()
		var listSeq atomic.Int32
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{gvr: "WidgetList"},
		)
		dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
			n := listSeq.Add(1)
			lst := &unstructured.UnstructuredList{}
			lst.SetResourceVersion(fmt.Sprintf("%d", 30+n))
			return true, lst, nil
		})
		done := make(chan struct{})
		var watchCalls atomic.Int32
		dyn.PrependWatchReactor("widgets", func(k8stesting.Action) (bool, watch.Interface, error) {
			fw := watch.NewFake()
			t.Cleanup(fw.Stop)
			if watchCalls.Add(1) <= 5 {
				go func() {
					time.Sleep(15 * time.Millisecond)
					fw.Error(&metav1.Status{
						Status:  metav1.StatusFailure,
						Reason:  metav1.StatusReasonExpired,
						Code:    410,
						Message: "expired",
					})
				}()
			} else {
				select {
				case <-done:
				default:
					close(done)
				}
			}
			return true, fw, nil
		})

		d, err := NewDynamicResourceCache(DynamicCacheConfig{
			DynamicClient:         dyn,
			Discovery:             bareWidgetDiscovery(gvr),
			WatchEmptyKindsLazily: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stopAndWaitBareWatches(t, d) })
		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for delayed 410 watch.Error sequence")
		}
		assertGrowingBackoff(t, getDelays(), base)
	})

	t.Run("repeated immediate closes", func(t *testing.T) {
		getDelays := interceptBareWatchWaits(t, base, maxBackoff, minLifetime)
		gvr := testBareWidgetGVR()
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{gvr: "WidgetList"},
		)
		dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
			lst := &unstructured.UnstructuredList{}
			lst.SetResourceVersion("100")
			return true, lst, nil
		})
		done := make(chan struct{})
		var watchCalls atomic.Int32
		dyn.PrependWatchReactor("widgets", func(k8stesting.Action) (bool, watch.Interface, error) {
			fw := watch.NewFake()
			t.Cleanup(fw.Stop)
			if watchCalls.Add(1) <= 4 {
				fw.Stop()
			} else {
				select {
				case <-done:
				default:
					close(done)
				}
			}
			return true, fw, nil
		})

		d, err := NewDynamicResourceCache(DynamicCacheConfig{
			DynamicClient:         dyn,
			Discovery:             bareWidgetDiscovery(gvr),
			WatchEmptyKindsLazily: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stopAndWaitBareWatches(t, d) })
		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for immediate close sequence")
		}
		assertGrowingBackoff(t, getDelays(), base)
	})

	t.Run("healthy bookmark and lifetime reset backoff and 410 counter", func(t *testing.T) {
		getDelays := interceptBareWatchWaits(t, base, maxBackoff, 25*time.Millisecond)
		gvr := testBareWidgetGVR()
		var listSeq atomic.Int32
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{gvr: "WidgetList"},
		)
		dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
			n := listSeq.Add(1)
			lst := &unstructured.UnstructuredList{}
			lst.SetResourceVersion(fmt.Sprintf("%d", 50+n))
			return true, lst, nil
		})
		done := make(chan struct{})
		var watchCalls atomic.Int32
		dyn.PrependWatchReactor("widgets", func(k8stesting.Action) (bool, watch.Interface, error) {
			fw := watch.NewFake()
			t.Cleanup(fw.Stop)
			switch watchCalls.Add(1) {
			case 1, 2:
				// Grow backoff: delay[0] in [50,100], delay[1] in [100,200], next would be [200,400].
				fw.Stop()
			case 3:
				// Healthy bookmark resets backoff and 410 counter, then immediate close should sleep at base again.
				go func() {
					bm := &unstructured.Unstructured{Object: map[string]any{
						"apiVersion": "example.io/v1", "kind": "Widget",
						"metadata": map[string]any{"resourceVersion": "60"},
					}}
					fw.Action(watch.Bookmark, bm)
					fw.Stop()
				}()
			case 4:
				// Second immediate close grows backoff to 2*base.
				fw.Stop()
			case 5:
				// Stay open >= bareWatchMinLifetime (25ms), then close cleanly: resets backoff & 410 counter.
				go func() {
					time.Sleep(40 * time.Millisecond)
					fw.Stop()
				}()
			case 6:
				// First 410 after healthy stream must relist immediately (no wait added).
				return true, nil, apierrors.NewResourceExpired("expired")
			case 7:
				// Immediate close after reset must be back at base [50,100].
				fw.Stop()
			default:
				select {
				case <-done:
				default:
					close(done)
				}
			}
			return true, fw, nil
		})

		d, err := NewDynamicResourceCache(DynamicCacheConfig{
			DynamicClient:         dyn,
			Discovery:             bareWidgetDiscovery(gvr),
			WatchEmptyKindsLazily: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stopAndWaitBareWatches(t, d) })
		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for healthy reset sequence")
		}
		got := getDelays()
		// Expected 5 waits:
		// [0]: call 1 (base)
		// [1]: call 2 (2*base)
		// [2]: call 3 close after bookmark reset (base)
		// [3]: call 4 (2*base)
		// (call 5 healthy >= minLifetime -> no wait, resets; call 6 first 410 -> no wait)
		// [4]: call 7 close after lifetime reset (base)
		if len(got) != 5 {
			t.Fatalf("expected 5 waits, got %d (%v)", len(got), got)
		}
		if got[2] < base/2 || got[2] > base {
			t.Fatalf("wait after bookmark reset = %v, want in [%v, %v] (all: %v)", got[2], base/2, base, got)
		}
		if got[4] < base/2 || got[4] > base {
			t.Fatalf("wait after lifetime reset = %v, want in [%v, %v] (all: %v)", got[4], base/2, base, got)
		}
	})
}

type recordingDynamicClient struct {
	dynamic.Interface
	onList  func(ctx context.Context, ns string, opts metav1.ListOptions) (*unstructured.UnstructuredList, error, bool)
	onWatch func(ctx context.Context, ns string, opts metav1.ListOptions)
}

func (*recordingDynamicClient) IsWatchListSemanticsUnSupported() bool { return true }

func (c *recordingDynamicClient) Resource(gvr schema.GroupVersionResource) dynamic.NamespaceableResourceInterface {
	return &recordingNamespaceableResource{
		NamespaceableResourceInterface: c.Interface.Resource(gvr),
		parent:                         c,
	}
}

type recordingNamespaceableResource struct {
	dynamic.NamespaceableResourceInterface
	parent *recordingDynamicClient
}

func (r *recordingNamespaceableResource) Namespace(ns string) dynamic.ResourceInterface {
	return &recordingResource{
		ResourceInterface: r.NamespaceableResourceInterface.Namespace(ns),
		parent:            r.parent,
		ns:                ns,
	}
}

func (r *recordingNamespaceableResource) List(ctx context.Context, opts metav1.ListOptions) (*unstructured.UnstructuredList, error) {
	if r.parent.onList != nil {
		if lst, err, handled := r.parent.onList(ctx, "", opts); handled {
			return lst, err
		}
	}
	return r.NamespaceableResourceInterface.List(ctx, opts)
}

func (r *recordingNamespaceableResource) Watch(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error) {
	if r.parent.onWatch != nil {
		r.parent.onWatch(ctx, "", opts)
	}
	return r.NamespaceableResourceInterface.Watch(ctx, opts)
}

type recordingResource struct {
	dynamic.ResourceInterface
	parent *recordingDynamicClient
	ns     string
}

func (r *recordingResource) List(ctx context.Context, opts metav1.ListOptions) (*unstructured.UnstructuredList, error) {
	if r.parent.onList != nil {
		if lst, err, handled := r.parent.onList(ctx, r.ns, opts); handled {
			return lst, err
		}
	}
	return r.ResourceInterface.List(ctx, opts)
}

func (r *recordingResource) Watch(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error) {
	if r.parent.onWatch != nil {
		r.parent.onWatch(ctx, r.ns, opts)
	}
	return r.ResourceInterface.Watch(ctx, opts)
}

func TestBareWatch_WatchTimeoutSecondsAndListTimeout(t *testing.T) {
	shrinkBareWatchBackoff(t)
	oldListTimeout := bareWatchListTimeout
	bareWatchListTimeout = 40 * time.Millisecond
	t.Cleanup(func() { bareWatchListTimeout = oldListTimeout })

	gvr := testBareWidgetGVR()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "WidgetList"},
	)
	dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
		lst := &unstructured.UnstructuredList{}
		lst.SetResourceVersion("10")
		return true, lst, nil
	})

	var (
		mu             sync.Mutex
		watchTimeouts  []int64
		relistDeadline bool
		relistTimedOut bool
	)
	var listCalls atomic.Int32
	var watchCalls atomic.Int32
	recovered := make(chan struct{})

	dyn.PrependWatchReactor("widgets", func(k8stesting.Action) (bool, watch.Interface, error) {
		if watchCalls.Add(1) == 1 {
			return true, nil, apierrors.NewResourceExpired("expired")
		}
		select {
		case <-recovered:
		default:
			close(recovered)
		}
		fw := watch.NewFake()
		t.Cleanup(fw.Stop)
		return true, fw, nil
	})

	wrapped := &recordingDynamicClient{
		Interface: dyn,
		onList: func(ctx context.Context, _ string, opts metav1.ListOptions) (*unstructured.UnstructuredList, error, bool) {
			n := listCalls.Add(1)
			if n == 2 {
				// First relist inside runBareWatch: assert bounded deadline and simulate wedged List.
				dl, ok := ctx.Deadline()
				mu.Lock()
				relistDeadline = ok && time.Until(dl) <= bareWatchListTimeout+50*time.Millisecond
				mu.Unlock()
				<-ctx.Done()
				mu.Lock()
				relistTimedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
				mu.Unlock()
				return nil, ctx.Err(), true
			}
			if n == 3 {
				lst := &unstructured.UnstructuredList{}
				lst.SetResourceVersion("20")
				return lst, nil, true
			}
			return nil, nil, false
		},
		onWatch: func(_ context.Context, _ string, opts metav1.ListOptions) {
			if opts.TimeoutSeconds != nil {
				mu.Lock()
				watchTimeouts = append(watchTimeouts, *opts.TimeoutSeconds)
				mu.Unlock()
			}
		},
	}

	d, err := NewDynamicResourceCache(DynamicCacheConfig{
		DynamicClient:         wrapped,
		Discovery:             bareWidgetDiscovery(gvr),
		WatchEmptyKindsLazily: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopAndWaitBareWatches(t, d) })

	if err := d.EnsureWatching(gvr); err != nil {
		t.Fatal(err)
	}
	select {
	case <-recovered:
	case <-time.After(3 * time.Second):
		t.Fatal("bare watch did not recover after relist timeout")
	}

	mu.Lock()
	defer mu.Unlock()
	if !relistDeadline || !relistTimedOut {
		t.Fatalf("relist timeout check failed: hasBoundedDeadline=%v timedOut=%v", relistDeadline, relistTimedOut)
	}
	if len(watchTimeouts) < 2 {
		t.Fatalf("expected TimeoutSeconds on all Watch calls, got %v", watchTimeouts)
	}
	for _, ts := range watchTimeouts {
		if ts < 300 || ts > 600 {
			t.Fatalf("Watch TimeoutSeconds = %d, want in [300, 600]", ts)
		}
	}
}

func TestBareWatch_NamespaceFallback403RecordsDenialAndDoesNotLoop(t *testing.T) {
	t.Run("only granted fallback namespace returns 403 on watch", func(t *testing.T) {
		gvr := testBareWidgetGVR()
		var listCalls, watchCalls atomic.Int32
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{gvr: "WidgetList"},
		)
		dyn.PrependReactor("list", "widgets", func(action k8stesting.Action) (bool, runtime.Object, error) {
			listCalls.Add(1)
			if action.GetNamespace() == "ns-b" {
				lst := &unstructured.UnstructuredList{}
				lst.SetResourceVersion("50")
				return true, lst, nil
			}
			return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("cannot list"))
		})
		dyn.PrependWatchReactor("widgets", func(action k8stesting.Action) (bool, watch.Interface, error) {
			watchCalls.Add(1)
			return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("cannot watch"))
		})

		d, err := NewDynamicResourceCache(DynamicCacheConfig{
			DynamicClient:         dyn,
			Discovery:             bareWidgetDiscovery(gvr),
			NamespaceScoped:       false,
			NamespaceFallbacks:    []string{"ns-a", "ns-b"},
			WatchEmptyKindsLazily: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(d.Stop)

		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching: %v", err)
		}

		waitUntilTrue(t, "fallback bare watch terminated with denied observation", func() bool {
			return d.GetBareWatchCount() == 0 && d.Observation(gvr).State == DynamicObservationDenied
		})

		obs := d.Observation(gvr)
		if obs.State != DynamicObservationDenied || obs.ReasonCode != "access_denied" {
			t.Fatalf("Observation = %+v, want DynamicObservationDenied/access_denied", obs)
		}
		if d.recentDenial(gvr, "") == nil {
			t.Fatal("expected GVR-level denial in deniedScopes")
		}
		if d.recentDenial(gvr, "ns-b") == nil {
			t.Fatal("expected ns-b denial in deniedScopes")
		}

		listsAfterTerm := listCalls.Load()
		watchesAfterTerm := watchCalls.Load()

		// Subsequent reads and EnsureWatching must return Forbidden without re-probing or looping.
		for range 3 {
			if err := d.EnsureWatching(gvr); !apierrors.IsForbidden(err) {
				t.Fatalf("repeated EnsureWatching = %v, want Forbidden", err)
			}
			if _, err := d.List(gvr, ""); !apierrors.IsForbidden(err) {
				t.Fatalf("repeated List('') = %v, want Forbidden", err)
			}
			if _, err := d.List(gvr, "ns-b"); !apierrors.IsForbidden(err) {
				t.Fatalf("repeated List('ns-b') = %v, want Forbidden", err)
			}
		}
		if listCalls.Load() != listsAfterTerm || watchCalls.Load() != watchesAfterTerm {
			t.Fatalf("repeated reads triggered list/watch loop: lists %d->%d watches %d->%d",
				listsAfterTerm, listCalls.Load(), watchesAfterTerm, watchCalls.Load())
		}

		// Even a direct WarmupParallel walk must respect ns-b's denial and not restart a watch.
		d.WarmupParallel([]schema.GroupVersionResource{gvr}, time.Second)
		if watchCalls.Load() != watchesAfterTerm {
			t.Fatalf("WarmupParallel restarted denied ns-b bare watch: watches %d->%d", watchesAfterTerm, watchCalls.Load())
		}
		if d.GetBareWatchCount() != 0 || d.Observation(gvr).State != DynamicObservationDenied {
			t.Fatalf("after WarmupParallel: bare=%d obs=%+v", d.GetBareWatchCount(), d.Observation(gvr))
		}
	})

	t.Run("one fallback namespace survives while sibling gets 403 on watch", func(t *testing.T) {
		gvr := testBareWidgetGVR()
		var watchB atomic.Int32
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{gvr: "WidgetList"},
		)
		dyn.PrependReactor("list", "widgets", func(action k8stesting.Action) (bool, runtime.Object, error) {
			switch action.GetNamespace() {
			case "ns-a", "ns-b":
				lst := &unstructured.UnstructuredList{}
				lst.SetResourceVersion("50")
				return true, lst, nil
			default:
				return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("cannot list"))
			}
		})
		fwA := watch.NewFake()
		t.Cleanup(fwA.Stop)
		dyn.PrependWatchReactor("widgets", func(action k8stesting.Action) (bool, watch.Interface, error) {
			if action.GetNamespace() == "ns-b" {
				watchB.Add(1)
				return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("cannot watch ns-b"))
			}
			return true, fwA, nil
		})

		d, err := NewDynamicResourceCache(DynamicCacheConfig{
			DynamicClient:         dyn,
			Discovery:             bareWidgetDiscovery(gvr),
			NamespaceScoped:       false,
			NamespaceFallbacks:    []string{"ns-a", "ns-b"},
			WatchEmptyKindsLazily: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(d.Stop)

		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching: %v", err)
		}
		waitUntilTrue(t, "ns-b terminated while ns-a stays watched", func() bool {
			return d.GetBareWatchCount() == 1 && d.recentDenial(gvr, "ns-b") != nil
		})

		if obs := d.Observation(gvr); obs.State != DynamicObservationSynced || !slices.Equal(obs.Namespaces, []string{"ns-a"}) {
			t.Fatalf("Observation = %+v, want Synced [ns-a]", obs)
		}
		if _, err := d.List(gvr, "ns-b"); !apierrors.IsForbidden(err) {
			t.Fatalf("List(ns-b) = %v, want Forbidden", err)
		}
		if watchB.Load() != 1 {
			t.Fatalf("ns-b watch called %d times, want 1", watchB.Load())
		}
	})
}

func TestBareWatch_ClusterWideEmptyNeverSupersedesNamespaceInformer(t *testing.T) {
	gvr := testBareWidgetGVR()
	objA := makeBareWidget("ns-a", "w-a", "uid-a", "60")
	var clusterGranted atomic.Bool
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "WidgetList"},
	)
	dyn.PrependReactor("list", "widgets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		switch action.GetNamespace() {
		case "":
			if !clusterGranted.Load() {
				return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("denied"))
			}
			lst := &unstructured.UnstructuredList{}
			lst.SetResourceVersion("200")
			return true, lst, nil
		case "ns-a":
			lst := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*objA.DeepCopy()}}
			lst.SetResourceVersion("60")
			return true, lst, nil
		default:
			return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("denied"))
		}
	})

	d, err := NewDynamicResourceCache(DynamicCacheConfig{
		DynamicClient:         dyn,
		Discovery:             bareWidgetDiscovery(gvr),
		WatchEmptyKindsLazily: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Stop)

	// Establish a namespace informer in ns-a first.
	if err := d.EnsureWatchingContext(context.Background(), gvr, "ns-a"); err != nil {
		t.Fatalf("EnsureWatching(ns-a): %v", err)
	}
	if !d.WaitForSync(gvr, 3*time.Second) {
		t.Fatal("ns-a informer did not sync")
	}
	if d.GetInformerCount() != 1 || d.GetBareWatchCount() != 0 {
		t.Fatalf("expected 1 ns informer, got inf=%d bare=%d", d.GetInformerCount(), d.GetBareWatchCount())
	}

	// Now cluster-wide access is granted and probes empty with a valid RV.
	clusterGranted.Store(true)
	if err := d.EnsureWatching(gvr); err != nil {
		t.Fatalf("EnsureWatching cluster-wide: %v", err)
	}
	if !d.WaitForSync(gvr, 3*time.Second) {
		t.Fatal("cluster-wide informer did not sync")
	}

	// Must have started a normal cluster-wide informer, NOT a bare watch.
	if d.GetBareWatchCount() != 0 || d.GetInformerCount() != 1 {
		t.Fatalf("cluster-wide empty probe with existing ns informer: bare=%d inf=%d, want 0 and 1",
			d.GetBareWatchCount(), d.GetInformerCount())
	}
	d.mu.RLock()
	_, hasClusterInformer := d.informers[informerKey{gvr: gvr}]
	d.mu.RUnlock()
	if !hasClusterInformer {
		t.Fatal("expected cluster-wide informer in d.informers")
	}
}

func TestBareWatch_ReprobeAndWarmupParallelKeepBareWatch(t *testing.T) {
	gvr := testBareWidgetGVR()
	var (
		mode      atomic.Int32 // 0 = empty, 1 = non-empty, 2 = transient 500 (fail-open)
		listCalls atomic.Int32
	)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "WidgetList"},
	)
	dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
		listCalls.Add(1)
		switch mode.Load() {
		case 1:
			lst := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*makeBareWidget("default", "w1", "uid-1", "101")}}
			lst.SetResourceVersion("101")
			return true, lst, nil
		case 2:
			return true, nil, apierrors.NewInternalError(errors.New("transient"))
		default:
			lst := &unstructured.UnstructuredList{}
			lst.SetResourceVersion("100")
			return true, lst, nil
		}
	})
	fw := watch.NewFake()
	t.Cleanup(fw.Stop)
	dyn.PrependWatchReactor("widgets", func(k8stesting.Action) (bool, watch.Interface, error) {
		return true, fw, nil
	})

	d, err := NewDynamicResourceCache(DynamicCacheConfig{
		DynamicClient:         dyn,
		Discovery:             bareWidgetDiscovery(gvr),
		WatchEmptyKindsLazily: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Stop)

	if err := d.EnsureWatching(gvr); err != nil {
		t.Fatal(err)
	}
	d.mu.RLock()
	origBW := d.bareWatches[informerKey{gvr: gvr}]
	d.mu.RUnlock()
	if origBW == nil {
		t.Fatal("expected bare watch")
	}
	listsBefore := listCalls.Load()

	// WarmupParallel over a bare-watched GVR must skip probing and keep the bare watch.
	mode.Store(1)
	d.WarmupParallel([]schema.GroupVersionResource{gvr}, 2*time.Second)
	mode.Store(2)
	d.WarmupParallel([]schema.GroupVersionResource{gvr}, 2*time.Second)
	if listCalls.Load() != listsBefore {
		t.Fatalf("WarmupParallel re-probed bare-watched GVR: lists %d -> %d", listsBefore, listCalls.Load())
	}

	// Direct startWatchingScope / startScopeWatch (simulating fail-open or non-empty re-probe) must be no-ops.
	if err := d.startWatchingScope(gvr, "", false); err != nil {
		t.Fatalf("startWatchingScope: %v", err)
	}
	if err := d.startScopeWatch(gvr, "", false, "", false); err != nil {
		t.Fatalf("startScopeWatch: %v", err)
	}

	d.mu.RLock()
	curBW := d.bareWatches[informerKey{gvr: gvr}]
	d.mu.RUnlock()
	if curBW != origBW || d.GetBareWatchCount() != 1 || d.GetInformerCount() != 0 {
		t.Fatalf("bare watch was replaced: same=%v bare=%d inf=%d", curBW == origBW, d.GetBareWatchCount(), d.GetInformerCount())
	}
	select {
	case <-origBW.done:
		t.Fatal("existing bare watch goroutine was canceled")
	default:
	}

	// Same invariant holds for a namespace-scoped bare watch.
	gvrNS := schema.GroupVersionResource{Group: "example.io", Version: "v1", Resource: "gadgets"}
	dynNS := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvrNS: "GadgetList"},
	)
	dynNS.PrependReactor("list", "gadgets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetNamespace() == "ns-a" {
			lst := &unstructured.UnstructuredList{}
			lst.SetResourceVersion("100")
			return true, lst, nil
		}
		return true, nil, apierrors.NewForbidden(gvrNS.GroupResource(), "", errors.New("denied"))
	})
	dNS, err := NewDynamicResourceCache(DynamicCacheConfig{
		DynamicClient:         dynNS,
		Discovery:             bareWidgetDiscovery(gvrNS),
		NamespaceFallbacks:    []string{"ns-a"},
		WatchEmptyKindsLazily: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dNS.Stop)
	if err := dNS.EnsureWatching(gvrNS); err != nil {
		t.Fatal(err)
	}
	dNS.mu.RLock()
	origNSBW := dNS.bareWatches[informerKey{gvr: gvrNS, ns: "ns-a"}]
	dNS.mu.RUnlock()
	if origNSBW == nil {
		t.Fatal("expected ns-a bare watch")
	}
	if err := dNS.startWatchingScope(gvrNS, "ns-a", false); err != nil {
		t.Fatal(err)
	}
	if err := dNS.startScopeWatch(gvrNS, "ns-a", false, "", true); err != nil {
		t.Fatal(err)
	}
	dNS.mu.RLock()
	curNSBW := dNS.bareWatches[informerKey{gvr: gvrNS, ns: "ns-a"}]
	dNS.mu.RUnlock()
	if curNSBW != origNSBW || dNS.GetBareWatchCount() != 1 || dNS.GetInformerCount() != 0 {
		t.Fatalf("ns bare watch was replaced: same=%v bare=%d inf=%d", curNSBW == origNSBW, dNS.GetBareWatchCount(), dNS.GetInformerCount())
	}
}

func TestBareWatch_TwoNamespaceScopesPromoteConcurrently(t *testing.T) {
	gvr := testBareWidgetGVR()
	objA := makeBareWidget("ns-a", "w-a", "uid-a", "101")
	objB := makeBareWidget("ns-b", "w-b", "uid-b", "102")

	var (
		listCountA, listCountB atomic.Int32
		enteredA               = make(chan struct{}, 2)
		enteredB               = make(chan struct{}, 2)
		releaseA               = make(chan struct{})
		releaseB               = make(chan struct{})
	)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "WidgetList"},
	)

	// Gate List outside dynamicfake's internal mutex so both namespace informers
	// block concurrently in their initial Lists.
	wrapped := &recordingDynamicClient{
		Interface: dyn,
		onList: func(_ context.Context, ns string, _ metav1.ListOptions) (*unstructured.UnstructuredList, error, bool) {
			switch ns {
			case "":
				return nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("denied")), true
			case "ns-a":
				lst := &unstructured.UnstructuredList{}
				lst.SetResourceVersion("101")
				if listCountA.Add(1) >= 2 {
					enteredA <- struct{}{}
					<-releaseA
					lst.Items = append(lst.Items, *objA.DeepCopy())
				}
				return lst, nil, true
			case "ns-b":
				lst := &unstructured.UnstructuredList{}
				lst.SetResourceVersion("102")
				if listCountB.Add(1) >= 2 {
					enteredB <- struct{}{}
					<-releaseB
					lst.Items = append(lst.Items, *objB.DeepCopy())
				}
				return lst, nil, true
			default:
				return nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("denied")), true
			}
		},
	}

	bareA, bareB := watch.NewFake(), watch.NewFake()
	infA, infB := watch.NewFake(), watch.NewFake()
	t.Cleanup(func() { bareA.Stop(); bareB.Stop(); infA.Stop(); infB.Stop() })
	var wcA, wcB atomic.Int32
	readyA, readyB := make(chan struct{}), make(chan struct{})
	dyn.PrependWatchReactor("widgets", func(action k8stesting.Action) (bool, watch.Interface, error) {
		switch action.GetNamespace() {
		case "ns-a":
			if wcA.Add(1) == 1 {
				close(readyA)
				return true, bareA, nil
			}
			return true, infA, nil
		case "ns-b":
			if wcB.Add(1) == 1 {
				close(readyB)
				return true, bareB, nil
			}
			return true, infB, nil
		default:
			return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("denied"))
		}
	})

	var (
		d        *DynamicResourceCache
		ocMu     sync.Mutex
		ocUIDs   []string
		ocReadOK = true
	)
	changesCh := make(chan ResourceChange, 16)
	var err error
	d, err = NewDynamicResourceCache(DynamicCacheConfig{
		DynamicClient:         wrapped,
		Discovery:             bareWidgetDiscovery(gvr),
		NamespaceFallbacks:    []string{"ns-a", "ns-b"},
		Changes:               changesCh,
		WatchEmptyKindsLazily: true,
		OnChange: func(c ResourceChange, _, _ any) {
			got, gerr := d.GetWatched(gvr, c.Namespace, c.Name)
			ocMu.Lock()
			ocUIDs = append(ocUIDs, c.UID)
			if gerr != nil || got == nil || string(got.GetUID()) != c.UID {
				ocReadOK = false
			}
			ocMu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Stop)

	if err := d.EnsureWatching(gvr); err != nil {
		t.Fatal(err)
	}
	<-readyA
	<-readyB
	if d.GetBareWatchCount() != 2 || d.GetInformerCount() != 0 {
		t.Fatalf("expected 2 bare watches, got bare=%d inf=%d", d.GetBareWatchCount(), d.GetInformerCount())
	}

	h := &recordedHandler{}
	if err := d.AddGVRChangeHandler(gvr, h); err != nil {
		t.Fatal(err)
	}

	// Trigger both namespace scopes concurrently.
	go bareA.Add(objA.DeepCopy())
	go bareB.Add(objB.DeepCopy())

	select {
	case <-enteredA:
	case <-time.After(3 * time.Second):
		t.Fatal("ns-a promoted informer never started List")
	}
	select {
	case <-enteredB:
	case <-time.After(3 * time.Second):
		t.Fatal("ns-b promoted informer never started List")
	}

	// Neither event may fire while both Lists are blocked.
	time.Sleep(30 * time.Millisecond)
	if adds, _, _ := h.snapshot(); len(adds) != 0 || len(changesCh) != 0 {
		t.Fatalf("events delivered before Lists completed: handler=%d changes=%d", len(adds), len(changesCh))
	}

	close(releaseA)
	close(releaseB)

	waitUntilTrue(t, "both namespace informers synced and delivered", func() bool {
		adds, _, _ := h.snapshot()
		return d.GetInformerCount() == 2 && d.GetBareWatchCount() == 0 && d.IsSynced(gvr) && len(adds) == 2 && len(changesCh) == 2
	})

	ocMu.Lock()
	uids := slices.Clone(ocUIDs)
	readOK := ocReadOK
	ocMu.Unlock()
	slices.Sort(uids)
	if !slices.Equal(uids, []string{"uid-a", "uid-b"}) {
		t.Fatalf("OnChange UIDs = %v, want [uid-a uid-b]", uids)
	}
	if !readOK {
		t.Fatal("cache read failed inside OnChange during concurrent namespace promotion")
	}
	chEvts := drainChanges(changesCh)
	var chUIDs []string
	for _, e := range chEvts {
		if e.Operation != OpAdd || !e.Live {
			t.Fatalf("unexpected Changes event: %+v", e)
		}
		chUIDs = append(chUIDs, e.UID)
	}
	slices.Sort(chUIDs)
	if !slices.Equal(chUIDs, []string{"uid-a", "uid-b"}) {
		t.Fatalf("Changes UIDs = %v, want [uid-a uid-b]", chUIDs)
	}
}

type safeFakeWatcher struct {
	mu      sync.Mutex
	stopped bool
	ch      chan watch.Event
}

func newSafeFakeWatcher() *safeFakeWatcher {
	return &safeFakeWatcher{ch: make(chan watch.Event, 4)}
}

func (w *safeFakeWatcher) Stop() {
	w.mu.Lock()
	if !w.stopped {
		w.stopped = true
		close(w.ch)
	}
	w.mu.Unlock()
}

func (w *safeFakeWatcher) ResultChan() <-chan watch.Event { return w.ch }

func (w *safeFakeWatcher) Send(ev watch.Event) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	select {
	case w.ch <- ev:
	default:
	}
}

func TestBareWatch_PromotionRacingStop(t *testing.T) {
	label := pprof.Labels("bare-race-stop", t.Name())
	pprof.SetGoroutineLabels(pprof.WithLabels(context.Background(), label))
	t.Cleanup(func() { pprof.SetGoroutineLabels(context.Background()) })

	for i := range 20 {
		gvr := testBareWidgetGVR()
		obj := makeBareWidget("default", "w-race", fmt.Sprintf("uid-%d", i), "101")
		var listCalls atomic.Int32
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{gvr: "WidgetList"},
		)
		dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
			lst := &unstructured.UnstructuredList{}
			lst.SetResourceVersion("100")
			if listCalls.Add(1) >= 2 && i%2 == 0 {
				lst.Items = append(lst.Items, *obj.DeepCopy())
			}
			return true, lst, nil
		})
		bareW, infW := newSafeFakeWatcher(), newSafeFakeWatcher()
		var wc atomic.Int32
		ready := make(chan struct{})
		dyn.PrependWatchReactor("widgets", func(k8stesting.Action) (bool, watch.Interface, error) {
			if wc.Add(1) == 1 {
				close(ready)
				return true, bareW, nil
			}
			return true, infW, nil
		})

		d, err := NewDynamicResourceCache(DynamicCacheConfig{
			DynamicClient:         dyn,
			Discovery:             bareWidgetDiscovery(gvr),
			Changes:               make(chan ResourceChange, 16),
			WatchEmptyKindsLazily: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		<-ready

		d.mu.RLock()
		bw := d.bareWatches[informerKey{gvr: gvr}]
		d.mu.RUnlock()

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			if i%2 == 0 {
				bareW.Send(watch.Event{Type: watch.Added, Object: obj.DeepCopy()})
			} else {
				bareW.Send(watch.Event{Type: watch.Deleted, Object: obj.DeepCopy()})
			}
		}()
		go func() {
			defer wg.Done()
			d.Stop()
		}()
		wg.Wait()
		bareW.Stop()
		infW.Stop()

		select {
		case <-bw.done:
		case <-time.After(3 * time.Second):
			t.Fatalf("iteration %d: bare watch did not exit after Stop race", i)
		}
	}

	waitUntilTrue(t, "no runBareWatch goroutines leaked after promotion/Stop races", func() bool {
		for _, g := range goroutineGroupsWithLabel(t, "bare-race-stop", t.Name()) {
			if strings.Contains(g, "runBareWatch") {
				return false
			}
		}
		return true
	})
}

func TestBareWatch_ClusterWideWatch403FallsThroughToNamespaceAndWarmup(t *testing.T) {
	t.Run("namespaced reads fall through without cluster-wide re-probe and preserve cluster-wide denial", func(t *testing.T) {
		gvr := testBareWidgetGVR()
		objB := makeBareWidget("ns-b", "w-b", "uid-b", "70")

		var clusterLists, clusterWatches, nsALists, nsAWatches, nsBLists, nsCLists atomic.Int32
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{gvr: "WidgetList"},
		)
		dyn.PrependReactor("list", "widgets", func(action k8stesting.Action) (bool, runtime.Object, error) {
			switch action.GetNamespace() {
			case "":
				clusterLists.Add(1)
				lst := &unstructured.UnstructuredList{}
				lst.SetResourceVersion("50")
				return true, lst, nil
			case "ns-a":
				nsALists.Add(1)
				lst := &unstructured.UnstructuredList{}
				lst.SetResourceVersion("60")
				return true, lst, nil
			case "ns-b":
				nsBLists.Add(1)
				lst := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*objB.DeepCopy()}}
				lst.SetResourceVersion("70")
				return true, lst, nil
			case "ns-c":
				nsCLists.Add(1)
				return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("cannot list ns-c"))
			default:
				return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("denied"))
			}
		})
		fwA, fwB := watch.NewFake(), watch.NewFake()
		t.Cleanup(func() { fwA.Stop(); fwB.Stop() })
		dyn.PrependWatchReactor("widgets", func(action k8stesting.Action) (bool, watch.Interface, error) {
			switch action.GetNamespace() {
			case "":
				clusterWatches.Add(1)
				return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("cannot watch cluster-wide"))
			case "ns-a":
				nsAWatches.Add(1)
				return true, fwA, nil
			case "ns-b":
				return true, fwB, nil
			default:
				return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("denied"))
			}
		})

		d, err := NewDynamicResourceCache(DynamicCacheConfig{
			DynamicClient:         dyn,
			Discovery:             bareWidgetDiscovery(gvr),
			WatchEmptyKindsLazily: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(d.Stop)

		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching: %v", err)
		}
		waitUntilTrue(t, "cluster-wide bare watch terminated with watch denial", func() bool {
			return d.GetBareWatchCount() == 0 && d.recentWatchDenial(gvr, "") != nil
		})
		if clusterLists.Load() != 1 || clusterWatches.Load() != 1 {
			t.Fatalf("initial probe/watch counts = (%d, %d), want (1, 1)", clusterLists.Load(), clusterWatches.Load())
		}

		// Empty namespace read uses the namespace bare watch without re-probing cluster-wide,
		// and leaves the cluster-wide denial in place.
		items, err := d.List(gvr, "ns-a")
		if err != nil || len(items) != 0 {
			t.Fatalf("List(ns-a) = (%d, %v), want (0, nil)", len(items), err)
		}
		waitUntilTrue(t, "ns-a bare watch opened", func() bool { return nsAWatches.Load() == 1 })
		if clusterLists.Load() != 1 || clusterWatches.Load() != 1 {
			t.Fatalf("List(ns-a) re-probed cluster-wide: lists=%d watches=%d", clusterLists.Load(), clusterWatches.Load())
		}
		if nsALists.Load() != 1 {
			t.Fatalf("ns-a lists = %d, want 1", nsALists.Load())
		}
		if d.recentDenial(gvr, "") == nil || d.recentWatchDenial(gvr, "") == nil {
			t.Fatal("starting ns-a bare watch erased cluster-wide denial")
		}

		// Non-empty namespace read starts an informer via startWatchingScopeLocked,
		// also without re-probing cluster-wide and without erasing the cluster-wide denial.
		if _, err := d.ListReadOnly(gvr, "ns-b"); err != nil {
			t.Fatalf("ListReadOnly(ns-b): %v", err)
		}
		waitUntilTrue(t, "ns-b informer synced", func() bool { return d.IsNamespaceSynced(gvr, "ns-b") })
		got, err := d.Get(gvr, "ns-b", "w-b")
		if err != nil || got.GetName() != "w-b" {
			t.Fatalf("Get(ns-b, w-b) = (%v, %v), want w-b", got, err)
		}
		nsItems, err := d.ListNamespaces(gvr, []string{"ns-a", "ns-b"})
		if err != nil || len(nsItems) != 1 || nsItems[0].GetName() != "w-b" {
			t.Fatalf("ListNamespaces([ns-a ns-b]) = (%d, %v), want [w-b]", len(nsItems), err)
		}
		if clusterLists.Load() != 1 || clusterWatches.Load() != 1 {
			t.Fatalf("namespaced reads re-probed cluster-wide: lists=%d watches=%d", clusterLists.Load(), clusterWatches.Load())
		}
		if nsBLists.Load() == 0 {
			t.Fatal("ns-b was never listed")
		}
		if d.recentDenial(gvr, "") == nil || d.recentWatchDenial(gvr, "") == nil {
			t.Fatal("starting ns-b informer erased cluster-wide denial")
		}

		// WarmupParallel must not re-probe cluster-wide or downgrade the watch denial.
		d.WarmupParallel([]schema.GroupVersionResource{gvr}, time.Second)
		if clusterLists.Load() != 1 || clusterWatches.Load() != 1 {
			t.Fatalf("WarmupParallel re-probed cluster-wide: lists=%d watches=%d", clusterLists.Load(), clusterWatches.Load())
		}
		if d.recentWatchDenial(gvr, "") == nil {
			t.Fatal("WarmupParallel erased or downgraded cluster-wide watch denial")
		}

		// Another namespace read after WarmupParallel still skips cluster-wide.
		if _, err := d.List(gvr, "ns-c"); !apierrors.IsForbidden(err) {
			t.Fatalf("List(ns-c) = %v, want Forbidden", err)
		}
		if clusterLists.Load() != 1 || clusterWatches.Load() != 1 || nsCLists.Load() != 1 {
			t.Fatalf("List(ns-c) counts: clusterLists=%d clusterWatches=%d nsCLists=%d, want 1, 1, 1",
				clusterLists.Load(), clusterWatches.Load(), nsCLists.Load())
		}

		// After TTL expiry, cluster-wide is eligible to be probed again.
		expireDenials(d)
		if d.recentWatchDenial(gvr, "") != nil {
			t.Fatal("expired watch denial still reported fresh")
		}
	})

	t.Run("WarmupParallel without fallbacks skips cluster-wide re-probe and keeps watch denial", func(t *testing.T) {
		gvr := testBareWidgetGVR()
		var clusterLists, clusterWatches, defaultLists atomic.Int32
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{gvr: "WidgetList"},
		)
		dyn.PrependReactor("list", "widgets", func(action k8stesting.Action) (bool, runtime.Object, error) {
			switch action.GetNamespace() {
			case "":
				clusterLists.Add(1)
			case "default":
				defaultLists.Add(1)
			}
			lst := &unstructured.UnstructuredList{}
			lst.SetResourceVersion("50")
			return true, lst, nil
		})
		fwDefault := watch.NewFake()
		t.Cleanup(fwDefault.Stop)
		dyn.PrependWatchReactor("widgets", func(action k8stesting.Action) (bool, watch.Interface, error) {
			if action.GetNamespace() == "" {
				clusterWatches.Add(1)
				return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("cannot watch cluster-wide"))
			}
			return true, fwDefault, nil
		})

		d, err := NewDynamicResourceCache(DynamicCacheConfig{
			DynamicClient:         dyn,
			Discovery:             bareWidgetDiscovery(gvr),
			WatchEmptyKindsLazily: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(d.Stop)

		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching: %v", err)
		}
		waitUntilTrue(t, "cluster-wide bare watch terminated", func() bool {
			return d.GetBareWatchCount() == 0 && d.recentWatchDenial(gvr, "") != nil
		})

		// Repeated WarmupParallel calls must neither re-probe cluster-wide nor downgrade watchDenied.
		for range 2 {
			d.WarmupParallel([]schema.GroupVersionResource{gvr}, time.Second)
		}
		if clusterLists.Load() != 1 || clusterWatches.Load() != 1 {
			t.Fatalf("WarmupParallel restarted cluster-wide probe/watch: lists=%d watches=%d", clusterLists.Load(), clusterWatches.Load())
		}
		if d.GetBareWatchCount() != 0 || d.Observation(gvr).State != DynamicObservationDenied {
			t.Fatalf("after WarmupParallel: bare=%d obs=%+v", d.GetBareWatchCount(), d.Observation(gvr))
		}

		// Subsequent namespaced read still skips cluster-wide and uses the namespace path.
		if items, err := d.List(gvr, "default"); err != nil || len(items) != 0 {
			t.Fatalf("List(default) = (%d, %v), want (0, nil)", len(items), err)
		}
		if clusterLists.Load() != 1 || clusterWatches.Load() != 1 || defaultLists.Load() != 1 {
			t.Fatalf("after List(default): clusterLists=%d clusterWatches=%d defaultLists=%d, want 1, 1, 1",
				clusterLists.Load(), clusterWatches.Load(), defaultLists.Load())
		}
		if d.recentWatchDenial(gvr, "") == nil {
			t.Fatal("starting default bare watch erased cluster-wide denial")
		}
	})

	t.Run("WarmupParallel with fallbacks skips cluster-wide and watches allowed fallback namespace", func(t *testing.T) {
		gvr := testBareWidgetGVR()
		var clusterLists, clusterWatches, nsALists atomic.Int32
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{gvr: "WidgetList"},
		)
		dyn.PrependReactor("list", "widgets", func(action k8stesting.Action) (bool, runtime.Object, error) {
			switch action.GetNamespace() {
			case "":
				clusterLists.Add(1)
				lst := &unstructured.UnstructuredList{}
				lst.SetResourceVersion("50")
				return true, lst, nil
			case "ns-a":
				nsALists.Add(1)
				lst := &unstructured.UnstructuredList{}
				lst.SetResourceVersion("60")
				return true, lst, nil
			default:
				return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("denied"))
			}
		})
		fwA := watch.NewFake()
		t.Cleanup(fwA.Stop)
		dyn.PrependWatchReactor("widgets", func(action k8stesting.Action) (bool, watch.Interface, error) {
			if action.GetNamespace() == "" {
				clusterWatches.Add(1)
				return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("cannot watch cluster-wide"))
			}
			return true, fwA, nil
		})

		d, err := NewDynamicResourceCache(DynamicCacheConfig{
			DynamicClient:         dyn,
			Discovery:             bareWidgetDiscovery(gvr),
			NamespaceFallbacks:    []string{"ns-a", "ns-b"},
			WatchEmptyKindsLazily: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(d.Stop)

		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching: %v", err)
		}
		waitUntilTrue(t, "cluster-wide bare watch terminated", func() bool {
			return d.GetBareWatchCount() == 0 && d.recentWatchDenial(gvr, "") != nil
		})

		d.WarmupParallel([]schema.GroupVersionResource{gvr}, 2*time.Second)
		if clusterLists.Load() != 1 || clusterWatches.Load() != 1 {
			t.Fatalf("WarmupParallel re-probed cluster-wide: lists=%d watches=%d", clusterLists.Load(), clusterWatches.Load())
		}
		if nsALists.Load() != 1 || d.GetBareWatchCount() != 1 || !d.HasCoveringInformer(gvr, "ns-a") || !d.HasCoveringInformer(gvr, "") {
			t.Fatalf("WarmupParallel did not fall through to ns-a: nsALists=%d bare=%d coverA=%v coverAll=%v",
				nsALists.Load(), d.GetBareWatchCount(), d.HasCoveringInformer(gvr, "ns-a"), d.HasCoveringInformer(gvr, ""))
		}
		if d.recentWatchDenial(gvr, "") == nil {
			t.Fatal("WarmupParallel starting ns-a watch erased cluster-wide denial")
		}
	})

	t.Run("NamespaceScoped watch start clears cluster-wide denial", func(t *testing.T) {
		gvr := testBareWidgetGVR()
		var allowWatch atomic.Bool
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{gvr: "WidgetList"},
		)
		dyn.PrependReactor("list", "widgets", func(action k8stesting.Action) (bool, runtime.Object, error) {
			lst := &unstructured.UnstructuredList{}
			lst.SetResourceVersion("50")
			return true, lst, nil
		})
		fw := watch.NewFake()
		t.Cleanup(fw.Stop)
		dyn.PrependWatchReactor("widgets", func(action k8stesting.Action) (bool, watch.Interface, error) {
			if !allowWatch.Load() {
				return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("denied"))
			}
			return true, fw, nil
		})

		d, err := NewDynamicResourceCache(DynamicCacheConfig{
			DynamicClient:         dyn,
			Discovery:             bareWidgetDiscovery(gvr),
			NamespaceScoped:       true,
			Namespace:             "ns-a",
			WatchEmptyKindsLazily: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(d.Stop)

		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching: %v", err)
		}
		waitUntilTrue(t, "pinned namespace watch denied", func() bool {
			return d.GetBareWatchCount() == 0 && d.recentDenial(gvr, "") != nil && d.recentDenial(gvr, "ns-a") != nil
		})

		allowWatch.Store(true)
		expireDenials(d)
		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching after grant: %v", err)
		}
		d.mu.RLock()
		_, hasClusterDenial := d.deniedScopes[informerKey{gvr: gvr}]
		_, hasNSDenial := d.deniedScopes[informerKey{gvr: gvr, ns: "ns-a"}]
		d.mu.RUnlock()
		if hasClusterDenial || hasNSDenial {
			t.Fatalf("NamespaceScoped watch start left stale denials: cluster=%v ns=%v", hasClusterDenial, hasNSDenial)
		}
	})
}

func TestBareWatch_IncompleteFallbackWatch403DoesNotMarkDenied(t *testing.T) {
	for _, caller := range []string{"EnsureWatching", "WarmupParallel", "retryOnce"} {
		t.Run(caller, func(t *testing.T) {
			gvr := testBareWidgetGVR()
			var (
				clusterCalls   atomic.Int32
				nsACalls       atomic.Int32
				nsBWatchCalls  atomic.Int32
				nsBProbed      atomic.Bool
				nsAEntered     = make(chan struct{})
				releaseFirstA  = make(chan struct{})
				releaseRetryA  = make(chan struct{})
				closeFirstOnce sync.Once
				closeEnterOnce sync.Once
			)
			t.Cleanup(func() {
				closeFirstOnce.Do(func() { close(releaseFirstA) })
				close(releaseRetryA)
			})

			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
				runtime.NewScheme(),
				map[schema.GroupVersionResource]string{gvr: "WidgetList"},
			)
			wrapped := &recordingDynamicClient{
				Interface: dyn,
				onList: func(ctx context.Context, ns string, _ metav1.ListOptions) (*unstructured.UnstructuredList, error, bool) {
					switch ns {
					case "":
						if caller == "retryOnce" && clusterCalls.Add(1) == 1 {
							return nil, context.DeadlineExceeded, true
						}
						return nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("cluster denied")), true
					case "ns-a":
						if nsACalls.Add(1) == 1 {
							closeEnterOnce.Do(func() { close(nsAEntered) })
							select {
							case <-releaseFirstA:
								return nil, context.DeadlineExceeded, true
							case <-ctx.Done():
								return nil, ctx.Err(), true
							}
						}
						select {
						case <-releaseRetryA:
							return nil, context.DeadlineExceeded, true
						case <-ctx.Done():
							return nil, ctx.Err(), true
						}
					case "ns-b":
						select {
						case <-nsAEntered:
						case <-ctx.Done():
							return nil, ctx.Err(), true
						}
						nsBProbed.Store(true)
						closeFirstOnce.Do(func() { close(releaseFirstA) })
						lst := &unstructured.UnstructuredList{}
						lst.SetResourceVersion("50")
						return lst, nil, true
					default:
						return nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("denied")), true
					}
				},
			}
			dyn.PrependWatchReactor("widgets", func(action k8stesting.Action) (bool, watch.Interface, error) {
				if action.GetNamespace() == "ns-b" {
					nsBWatchCalls.Add(1)
					return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("cannot watch ns-b"))
				}
				return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("denied"))
			})

			backoff := []time.Duration{time.Hour}
			if caller == "retryOnce" {
				backoff = []time.Duration{5 * time.Millisecond, time.Hour}
			}
			d, err := NewDynamicResourceCache(DynamicCacheConfig{
				DynamicClient:         wrapped,
				Discovery:             bareWidgetDiscovery(gvr),
				NamespaceFallbacks:    []string{"ns-a", "ns-b"},
				ProbeRetryBackoff:     backoff,
				WatchEmptyKindsLazily: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(d.Stop)

			noteWalkDone := make(chan struct{}, 2)
			// Deterministically force ns-b's immediate Watch 403 termination to
			// finish before noteWalk acquires d.mu.
			d.beforeNoteWalk = func(target schema.GroupVersionResource) {
				if target != gvr || !nsBProbed.Load() {
					return
				}
				waitUntilTrue(t, "ns-b bare watch terminated before noteWalk", func() bool {
					return nsBWatchCalls.Load() >= 1 &&
						d.GetBareWatchCount() == 0 &&
						d.recentDenial(gvr, "ns-b") != nil &&
						d.Observation(gvr).ObservedAt != nil
				})
				select {
				case noteWalkDone <- struct{}{}:
				default:
				}
			}

			switch caller {
			case "EnsureWatching":
				if err := d.EnsureWatching(gvr); err != nil {
					t.Fatalf("EnsureWatching: %v", err)
				}
			case "WarmupParallel":
				d.WarmupParallel([]schema.GroupVersionResource{gvr}, 2*time.Second)
			case "retryOnce":
				if err := d.EnsureWatching(gvr); err == nil {
					t.Fatal("initial EnsureWatching should fail on cluster-wide timeout")
				}
				select {
				case <-noteWalkDone:
				case <-time.After(3 * time.Second):
					t.Fatal("retryOnce never reached noteWalk")
				}
				waitUntilTrue(t, "retryOnce noteWalk recorded ns-a unanswered", func() bool {
					return slices.Equal(d.Observation(gvr).UnansweredNamespaces, []string{"ns-a"})
				})
			}

			obs := d.Observation(gvr)
			if obs.State != DynamicObservationDeferred || obs.ReasonCode != "scope_probe_incomplete" {
				t.Fatalf("Observation = %+v, want Deferred/scope_probe_incomplete (not Denied)", obs)
			}
			if !slices.Equal(obs.UnansweredNamespaces, []string{"ns-a"}) {
				t.Fatalf("UnansweredNamespaces = %v, want [ns-a]", obs.UnansweredNamespaces)
			}
			if denial := d.recentDenial(gvr, ""); denial != nil {
				t.Fatalf("incomplete fallback walk recorded GVR-wide denial: %v", denial)
			}
			if d.recentDenial(gvr, "ns-b") == nil {
				t.Fatal("expected ns-b's own denial to be recorded")
			}
			if d.GetBareWatchCount() != 0 {
				t.Fatalf("GetBareWatchCount = %d, want 0", d.GetBareWatchCount())
			}
		})
	}
}

func TestBareWatch_Watch401RememberedAcrossReadsAndWalks(t *testing.T) {
	t.Run("cluster-wide watch 401", func(t *testing.T) {
		gvr := testBareWidgetGVR()
		var listCalls, watchCalls atomic.Int32
		var refreshed atomic.Bool
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{gvr: "WidgetList"},
		)
		dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
			listCalls.Add(1)
			lst := &unstructured.UnstructuredList{}
			lst.SetResourceVersion("50")
			return true, lst, nil
		})
		fw := watch.NewFake()
		t.Cleanup(fw.Stop)
		dyn.PrependWatchReactor("widgets", func(k8stesting.Action) (bool, watch.Interface, error) {
			watchCalls.Add(1)
			if !refreshed.Load() {
				return true, nil, apierrors.NewUnauthorized("token expired")
			}
			return true, fw, nil
		})

		d, err := NewDynamicResourceCache(DynamicCacheConfig{
			DynamicClient:         dyn,
			Discovery:             bareWidgetDiscovery(gvr),
			NamespaceFallbacks:    []string{"ns-a"},
			WatchEmptyKindsLazily: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stopAndWaitBareWatches(t, d) })

		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching: %v", err)
		}
		waitUntilTrue(t, "cluster-wide bare watch terminated on 401", func() bool {
			return d.GetBareWatchCount() == 0 && d.recentWatchDenial(gvr, "") != nil
		})
		if listCalls.Load() != 1 || watchCalls.Load() != 1 {
			t.Fatalf("initial counts = (lists=%d, watches=%d), want (1, 1)", listCalls.Load(), watchCalls.Load())
		}
		obs := d.Observation(gvr)
		if obs.State != DynamicObservationDenied || obs.ReasonCode != "credentials_rejected" {
			t.Fatalf("Observation = %+v, want Denied/credentials_rejected", obs)
		}

		d.mu.RLock()
		denialAt := d.deniedScopes[informerKey{gvr: gvr}].at
		d.mu.RUnlock()

		for range 3 {
			if err := d.EnsureWatching(gvr); !apierrors.IsUnauthorized(err) {
				t.Fatalf("EnsureWatching = %v, want Unauthorized", err)
			}
			if _, err := d.List(gvr, ""); !apierrors.IsUnauthorized(err) {
				t.Fatalf("List('') = %v, want Unauthorized", err)
			}
			if _, err := d.List(gvr, "ns-a"); !apierrors.IsUnauthorized(err) {
				t.Fatalf("List('ns-a') = %v, want Unauthorized", err)
			}
		}
		d.WarmupParallel([]schema.GroupVersionResource{gvr}, time.Second)

		if listCalls.Load() != 1 || watchCalls.Load() != 1 {
			t.Fatalf("repeated reads/walks re-probed after watch 401: lists=%d watches=%d", listCalls.Load(), watchCalls.Load())
		}
		d.mu.RLock()
		gotDenial := d.deniedScopes[informerKey{gvr: gvr}]
		d.mu.RUnlock()
		if !gotDenial.watchDenied || !gotDenial.at.Equal(denialAt) {
			t.Fatalf("watch 401 denial changed or extended TTL: got=%+v origAt=%v", gotDenial, denialAt)
		}
		if obs := d.Observation(gvr); obs.State != DynamicObservationDenied || obs.ReasonCode != "credentials_rejected" {
			t.Fatalf("Observation after reads/walks = %+v, want Denied/credentials_rejected", obs)
		}

		refreshed.Store(true)
		expireDenials(d)
		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching after TTL expiry: %v", err)
		}
		waitUntilTrue(t, "bare watch recovered after credentials refresh", func() bool {
			return d.GetBareWatchCount() == 1 && watchCalls.Load() == 2
		})
	})

	t.Run("fallback namespace watch 401", func(t *testing.T) {
		gvr := testBareWidgetGVR()
		var listCalls, watchCalls atomic.Int32
		var refreshed atomic.Bool
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{gvr: "WidgetList"},
		)
		dyn.PrependReactor("list", "widgets", func(action k8stesting.Action) (bool, runtime.Object, error) {
			listCalls.Add(1)
			if action.GetNamespace() == "ns-b" {
				lst := &unstructured.UnstructuredList{}
				lst.SetResourceVersion("50")
				return true, lst, nil
			}
			return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("denied"))
		})
		fw := watch.NewFake()
		t.Cleanup(fw.Stop)
		dyn.PrependWatchReactor("widgets", func(k8stesting.Action) (bool, watch.Interface, error) {
			watchCalls.Add(1)
			if !refreshed.Load() {
				return true, nil, apierrors.NewUnauthorized("token expired")
			}
			return true, fw, nil
		})

		d, err := NewDynamicResourceCache(DynamicCacheConfig{
			DynamicClient:         dyn,
			Discovery:             bareWidgetDiscovery(gvr),
			NamespaceFallbacks:    []string{"ns-a", "ns-b"},
			WatchEmptyKindsLazily: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stopAndWaitBareWatches(t, d) })

		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching: %v", err)
		}
		waitUntilTrue(t, "fallback bare watch terminated on 401", func() bool {
			return d.GetBareWatchCount() == 0 && d.recentDenial(gvr, "ns-b") != nil
		})
		listsAfterTerm := listCalls.Load()
		watchesAfterTerm := watchCalls.Load()

		if err := d.EnsureWatching(gvr); !apierrors.IsUnauthorized(err) {
			t.Fatalf("EnsureWatching = %v, want Unauthorized", err)
		}
		if _, err := d.List(gvr, ""); !apierrors.IsUnauthorized(err) {
			t.Fatalf("List('') = %v, want Unauthorized", err)
		}
		if _, err := d.List(gvr, "ns-b"); !apierrors.IsUnauthorized(err) {
			t.Fatalf("List('ns-b') = %v, want Unauthorized", err)
		}
		d.WarmupParallel([]schema.GroupVersionResource{gvr}, time.Second)

		if listCalls.Load() != listsAfterTerm || watchCalls.Load() != watchesAfterTerm {
			t.Fatalf("reads/walks re-probed after fallback watch 401: lists %d->%d watches %d->%d",
				listsAfterTerm, listCalls.Load(), watchesAfterTerm, watchCalls.Load())
		}
		if obs := d.Observation(gvr); obs.State != DynamicObservationDenied || obs.ReasonCode != "credentials_rejected" {
			t.Fatalf("Observation = %+v, want Denied/credentials_rejected", obs)
		}

		refreshed.Store(true)
		expireDenials(d)
		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching after TTL expiry: %v", err)
		}
		waitUntilTrue(t, "fallback bare watch recovered after credentials refresh", func() bool {
			return d.GetBareWatchCount() == 1 && watchCalls.Load() == watchesAfterTerm+1
		})
	})
}

func TestBareWatch_WaitForSyncHonoursDoneContext(t *testing.T) {
	gvr := testBareWidgetGVR()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "WidgetList"},
	)
	dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
		lst := &unstructured.UnstructuredList{}
		lst.SetResourceVersion("100")
		return true, lst, nil
	})
	fw := watch.NewFake()
	t.Cleanup(fw.Stop)
	dyn.PrependWatchReactor("widgets", func(k8stesting.Action) (bool, watch.Interface, error) {
		return true, fw, nil
	})

	d, err := NewDynamicResourceCache(DynamicCacheConfig{
		DynamicClient:         dyn,
		Discovery:             bareWidgetDiscovery(gvr),
		WatchEmptyKindsLazily: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopAndWaitBareWatches(t, d) })

	if err := d.EnsureWatching(gvr); err != nil {
		t.Fatal(err)
	}
	if d.GetBareWatchCount() != 1 || d.GetInformerCount() != 0 {
		t.Fatalf("expected bare-only scope, got bare=%d inf=%d", d.GetBareWatchCount(), d.GetInformerCount())
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if d.WaitForSyncContext(canceledCtx, gvr, "") {
		t.Fatal("WaitForSyncContext returned true for already-canceled context on cluster-wide bare watch")
	}
	if d.WaitForSyncContext(canceledCtx, gvr, "default") {
		t.Fatal("WaitForSyncContext returned true for already-canceled context on namespace scope")
	}

	expiredCtx, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	if d.WaitForSyncContext(expiredCtx, gvr, "") {
		t.Fatal("WaitForSyncContext returned true for already-expired context")
	}

	if d.WaitForSync(gvr, 0) {
		t.Fatal("WaitForSync returned true with zero timeout")
	}
	if d.WaitForSync(gvr, -time.Second) {
		t.Fatal("WaitForSync returned true with negative timeout")
	}

	if !d.WaitForSyncContext(context.Background(), gvr, "") || !d.WaitForSync(gvr, time.Second) {
		t.Fatal("WaitForSync/WaitForSyncContext should still return true with a live context")
	}
}

func TestBareWatch_WarmupParallelRewalksResolvedFanout(t *testing.T) {
	for _, lazy := range []bool{false, true} {
		name := "WatchEmptyKindsLazily=false"
		if lazy {
			name = "WatchEmptyKindsLazily=true"
		}
		t.Run(name, func(t *testing.T) {
			gvr := testBareWidgetGVR()
			objA := makeBareWidget("ns-a", "w-a", "uid-a", "10")
			objB := makeBareWidget("ns-b", "w-b", "uid-b", "20")
			var grantB atomic.Bool

			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
				runtime.NewScheme(),
				map[schema.GroupVersionResource]string{gvr: "WidgetList"},
			)
			dyn.PrependReactor("list", "widgets", func(action k8stesting.Action) (bool, runtime.Object, error) {
				switch action.GetNamespace() {
				case "ns-a":
					lst := &unstructured.UnstructuredList{}
					lst.SetResourceVersion("10")
					if !lazy {
						lst.Items = append(lst.Items, *objA.DeepCopy())
					}
					return true, lst, nil
				case "ns-b":
					if !grantB.Load() {
						return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("denied"))
					}
					lst := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*objB.DeepCopy()}}
					lst.SetResourceVersion("20")
					return true, lst, nil
				default:
					return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", errors.New("denied"))
				}
			})

			d, err := NewDynamicResourceCache(DynamicCacheConfig{
				DynamicClient:         dyn,
				Discovery:             bareWidgetDiscovery(gvr),
				NamespaceFallbacks:    []string{"ns-a", "ns-b"},
				WatchEmptyKindsLazily: lazy,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { stopAndWaitBareWatches(t, d) })

			if err := d.EnsureWatching(gvr); err != nil {
				t.Fatalf("EnsureWatching: %v", err)
			}
			if !d.WaitForSync(gvr, 3*time.Second) {
				t.Fatal("initial fan-out did not sync")
			}
			if !d.HasCoveringInformer(gvr, "") || !d.HasCoveringInformer(gvr, "ns-a") || d.HasCoveringInformer(gvr, "ns-b") {
				t.Fatalf("unexpected initial coverage: all=%v ns-a=%v ns-b=%v",
					d.HasCoveringInformer(gvr, ""), d.HasCoveringInformer(gvr, "ns-a"), d.HasCoveringInformer(gvr, "ns-b"))
			}

			var origNSABare *bareWatchEntry
			if lazy {
				d.mu.RLock()
				origNSABare = d.bareWatches[informerKey{gvr: gvr, ns: "ns-a"}]
				d.mu.RUnlock()
				if origNSABare == nil {
					t.Fatal("expected bare watch for empty ns-a")
				}
			}

			grantB.Store(true)
			d.WarmupParallel([]schema.GroupVersionResource{gvr}, 3*time.Second)

			if !d.HasCoveringInformer(gvr, "ns-b") {
				t.Fatal("WarmupParallel did not re-walk resolved fan-out to pick up newly granted ns-b")
			}
			items, err := d.List(gvr, "")
			if err != nil {
				t.Fatalf("List after WarmupParallel: %v", err)
			}
			var names []string
			for _, it := range items {
				names = append(names, it.GetName())
			}
			slices.Sort(names)
			wantNames := []string{"w-a", "w-b"}
			if lazy {
				wantNames = []string{"w-b"}
			}
			if !slices.Equal(names, wantNames) {
				t.Fatalf("List items = %v, want %v", names, wantNames)
			}
			if lazy {
				d.mu.RLock()
				curNSABare := d.bareWatches[informerKey{gvr: gvr, ns: "ns-a"}]
				d.mu.RUnlock()
				if curNSABare != origNSABare {
					t.Fatal("WarmupParallel replaced existing ns-a bare watch")
				}
			}
		})
	}
}
