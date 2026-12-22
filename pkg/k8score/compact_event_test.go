package k8score

import (
	"fmt"
	"reflect"
	"sort"
	"testing"
	"time"
	"unsafe"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	listerscorev1 "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
)

func TestCompactEventRoundTripMatchesDropManagedFields(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 123456789, time.Local)
	cases := []struct {
		name string
		ev   *corev1.Event
	}{
		{
			name: "warning_with_diff_ns_related_and_series",
			ev: &corev1.Event{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "pod-1.abc",
					Namespace:         "prod",
					UID:               types.UID("uid-1"),
					ResourceVersion:   "42",
					CreationTimestamp: metav1.NewTime(now.Add(-time.Minute)),
				},
				InvolvedObject: corev1.ObjectReference{
					Kind:            "Node",
					Namespace:       "",
					Name:            "node-1",
					UID:             types.UID("node-uid"),
					APIVersion:      "v1",
					ResourceVersion: "11",
					FieldPath:       "spec.containers{app}",
				},
				Related: &corev1.ObjectReference{
					Kind:      "Pod",
					Namespace: "prod",
					Name:      "pod-1",
				},
				Reason:         "BackOff",
				Message:        "Back-off restarting failed container",
				Type:           corev1.EventTypeWarning,
				Count:          7,
				FirstTimestamp: metav1.NewTime(now.Add(-2 * time.Minute)),
				LastTimestamp:  metav1.NewTime(now),
				EventTime:      metav1.NewMicroTime(now),
				Series: &corev1.EventSeries{
					Count:            7,
					LastObservedTime: metav1.NewMicroTime(now),
				},
			},
		},
		{
			name: "normal_same_namespace_common_path",
			ev: &corev1.Event{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "pod-2.def",
					Namespace:         "default",
					UID:               types.UID("uid-2"),
					ResourceVersion:   "43",
					CreationTimestamp: metav1.NewTime(now),
				},
				InvolvedObject: corev1.ObjectReference{
					Kind:       "Pod",
					Namespace:  "default",
					Name:       "pod-2",
					UID:        types.UID("pod-uid-2"),
					APIVersion: "v1",
				},
				Reason:        "Scheduled",
				Message:       "Successfully assigned default/pod-2",
				Type:          corev1.EventTypeNormal,
				Count:         1,
				LastTimestamp: metav1.NewTime(now),
			},
		},
		{
			name: "empty_type",
			ev: &corev1.Event{
				ObjectMeta: metav1.ObjectMeta{Name: "e-empty", Namespace: "default", UID: types.UID("u3")},
				InvolvedObject: corev1.ObjectReference{
					Kind: "Pod", Namespace: "default", Name: "p3", APIVersion: "v1",
				},
				Type: "",
			},
		},
		{
			name: "custom_type",
			ev: &corev1.Event{
				ObjectMeta: metav1.ObjectMeta{Name: "e-custom", Namespace: "default", UID: types.UID("u4")},
				InvolvedObject: corev1.ObjectReference{
					Kind: "Pod", Namespace: "default", Name: "p4", APIVersion: "v1",
				},
				Type: "CustomSeverity",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dropped, err := DropManagedFields(tc.ev.DeepCopy())
			if err != nil {
				t.Fatalf("DropManagedFields: %v", err)
			}
			want := dropped.(*corev1.Event)
			ce := newCompactEvent(tc.ev.DeepCopy())
			got := ce.toCoreEvent()
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("compactEvent round-trip diverged from DropManagedFields:\ngot:  %#v\nwant: %#v", got, want)
			}
			if tc.name == "normal_same_namespace_common_path" && ce.extra != nil {
				t.Fatalf("common-case normal event allocated extra struct: %+v", ce.extra)
			}
		})
	}

	if gotSize, coreSize := unsafe.Sizeof(compactEvent{}), unsafe.Sizeof(corev1.Event{}); gotSize >= coreSize/2 {
		t.Fatalf("compactEvent size %d not materially smaller than corev1.Event size %d", gotSize, coreSize)
	}
}

func TestCompactEventListerParityWithGeneratedLister(t *testing.T) {
	evA := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "ev-a", Namespace: "ns-a", UID: "u-a"},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "ns-a", Name: "pod-a", APIVersion: "v1"},
		Type:           corev1.EventTypeNormal,
		Reason:         "Started",
	}
	evB := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "ev-b", Namespace: "ns-b", UID: "u-b"},
		InvolvedObject: corev1.ObjectReference{Kind: "Node", Name: "node-1", APIVersion: "v1"},
		Type:           corev1.EventTypeWarning,
		Reason:         "NodeNotReady",
	}

	compactIdx := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	genIdx := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	for _, ev := range []*corev1.Event{evA, evB} {
		_ = compactIdx.Add(newCompactEvent(ev.DeepCopy()))
		dropped, _ := DropManagedFields(ev.DeepCopy())
		_ = genIdx.Add(dropped)
	}

	compactLister := newCompactEventLister(compactIdx)
	genLister := listerscorev1.NewEventLister(genIdx)

	sortNames := func(evs []*corev1.Event) []string {
		names := make([]string, len(evs))
		for i, e := range evs {
			names[i] = e.Namespace + "/" + e.Name
		}
		sort.Strings(names)
		return names
	}

	// List all, empty namespace (must match client-go ListAllByNamespace), and specific namespaces.
	for _, ns := range []string{"", "ns-a", "ns-b", "ns-missing"} {
		got, err := compactLister.Events(ns).List(labels.Everything())
		if err != nil {
			t.Fatalf("compact Events(%q).List: %v", ns, err)
		}
		want, err := genLister.Events(ns).List(labels.Everything())
		if err != nil {
			t.Fatalf("generated Events(%q).List: %v", ns, err)
		}
		if !reflect.DeepEqual(sortNames(got), sortNames(want)) {
			t.Fatalf("Events(%q).List = %v, want %v", ns, sortNames(got), sortNames(want))
		}
	}

	// Get hit and NotFound parity.
	gotA, err := compactLister.Events("ns-a").Get("ev-a")
	if err != nil || gotA.Name != "ev-a" {
		t.Fatalf("Get(ev-a) = %+v, err=%v", gotA, err)
	}
	_, gotErr := compactLister.Events("ns-a").Get("missing")
	_, wantErr := genLister.Events("ns-a").Get("missing")
	if !apierrors.IsNotFound(gotErr) || gotErr.Error() != wantErr.Error() {
		t.Fatalf("NotFound error = %v, want %v", gotErr, wantErr)
	}
}

func TestCompactEventOnEventChangeReceivesCoreEvent(t *testing.T) {
	client := fake.NewClientset(&corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "ev-1", Namespace: "default", UID: "uid-1"},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "default", Name: "web", APIVersion: "v1"},
		Type:           corev1.EventTypeWarning,
		Reason:         "BackOff",
	})
	seenCoreEvent := make(chan bool, 1)
	rc, err := NewResourceCache(CacheConfig{
		Client:        client,
		ResourceTypes: map[string]bool{Events: true},
		OnEventChange: func(obj any, op string) {
			if _, ok := obj.(*corev1.Event); ok {
				select {
				case seenCoreEvent <- true:
				default:
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("NewResourceCache: %v", err)
	}
	defer rc.Stop()

	// Verify informer store holds *compactEvent while lister returns *corev1.Event.
	evs, err := rc.Events().List(labels.Everything())
	if err != nil || len(evs) != 1 || evs[0].Name != "ev-1" {
		t.Fatalf("Events().List() = %+v, err=%v", evs, err)
	}
	if items := rc.factoryFor(Events).Core().V1().Events().Informer().GetIndexer().List(); len(items) != 1 {
		t.Fatalf("expected 1 stored item, got %d", len(items))
	} else if _, ok := items[0].(*compactEvent); !ok {
		t.Fatalf("expected *compactEvent in indexer, got %T", items[0])
	}
	// Fire a live add so OnEventChange runs after initial sync.
	_, err = client.CoreV1().Events("default").Create(t.Context(), &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "ev-2", Namespace: "default", UID: "uid-2"},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "default", Name: "web", APIVersion: "v1"},
		Type:           corev1.EventTypeNormal,
		Reason:         "Started",
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Create event: %v", err)
	}
	select {
	case <-seenCoreEvent:
	case <-time.After(3 * time.Second):
		t.Fatal("OnEventChange did not receive *corev1.Event")
	}
}

func TestResourceCacheForEachAndFilterEvents(t *testing.T) {
	client := fake.NewClientset(
		&corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: "ev-warn", Namespace: "ns-a", UID: "u1"},
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "ns-a", Name: "web-1", UID: "p1", APIVersion: "v1"},
			Type:           corev1.EventTypeWarning,
			Reason:         "BackOff",
			Message:        "restarting",
		},
		&corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: "ev-norm", Namespace: "ns-a", UID: "u2"},
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "ns-a", Name: "web-1", UID: "p1", APIVersion: "v1"},
			Type:           corev1.EventTypeNormal,
			Reason:         "Started",
		},
		&corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: "ev-other", Namespace: "ns-b", UID: "u3"},
			InvolvedObject: corev1.ObjectReference{Kind: "Node", Name: "node-1", APIVersion: "v1"},
			Type:           corev1.EventTypeWarning,
			Reason:         "NodeNotReady",
		},
		&corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: "ev-custom", Namespace: "ns-b", UID: "u4"},
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "other-ns", Name: "pod-x", APIVersion: "v1"},
			Type:           "CustomType",
			Reason:         "CustomReason",
		},
	)
	rc, err := NewResourceCache(CacheConfig{
		Client:        client,
		ResourceTypes: map[string]bool{Events: true},
	})
	if err != nil {
		t.Fatalf("NewResourceCache: %v", err)
	}
	defer rc.Stop()

	// Parity: FilterEvents(ns, pred) matches filtering Events().Events(ns).List() for all namespaces and edge cases.
	for _, tc := range []struct {
		name string
		ns   string
		view func(EventView) bool
		core func(*corev1.Event) bool
	}{
		{
			name: "all_warning_pods",
			ns:   "",
			view: func(ev EventView) bool { return ev.Type() == corev1.EventTypeWarning && ev.InvolvedKind() == "Pod" },
			core: func(ev *corev1.Event) bool {
				return ev.Type == corev1.EventTypeWarning && ev.InvolvedObject.Kind == "Pod"
			},
		},
		{
			name: "diff_involved_namespace_and_custom_type",
			ns:   "ns-b",
			view: func(ev EventView) bool { return ev.Type() == "CustomType" && ev.InvolvedNamespace() == "other-ns" },
			core: func(ev *corev1.Event) bool {
				return ev.Type == "CustomType" && ev.InvolvedObject.Namespace == "other-ns"
			},
		},
		{
			name: "cluster_scoped_involved_object",
			ns:   "ns-b",
			view: func(ev EventView) bool { return ev.InvolvedKind() == "Node" && ev.InvolvedNamespace() == "" },
			core: func(ev *corev1.Event) bool {
				return ev.InvolvedObject.Kind == "Node" && ev.InvolvedObject.Namespace == ""
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := rc.FilterEvents(tc.ns, tc.view)
			if err != nil {
				t.Fatalf("FilterEvents: %v", err)
			}
			all, err := rc.Events().Events(tc.ns).List(labels.Everything())
			if err != nil {
				t.Fatalf("Events().List: %v", err)
			}
			var want []*corev1.Event
			for _, ev := range all {
				if tc.core(ev) {
					want = append(want, ev)
				}
			}
			names := func(evs []*corev1.Event) []string {
				out := make([]string, len(evs))
				for i, e := range evs {
					out[i] = e.Namespace + "/" + e.Name
				}
				sort.Strings(out)
				return out
			}
			if !reflect.DeepEqual(names(got), names(want)) {
				t.Fatalf("FilterEvents = %v, want %v", names(got), names(want))
			}
		})
	}

	// Early stop in ForEachEvent.
	visited := 0
	if err := rc.ForEachEvent("", func(EventView) bool {
		visited++
		return false
	}); err != nil {
		t.Fatalf("ForEachEvent: %v", err)
	}
	if visited != 1 {
		t.Fatalf("early stop visited %d events, want 1", visited)
	}

	// Zero-value EventView must not panic.
	var zero EventView
	if zero.Name() != "" || zero.Namespace() != "" || zero.Type() != "" || zero.Reason() != "" || zero.Message() != "" ||
		zero.InvolvedKind() != "" || zero.InvolvedNamespace() != "" || zero.InvolvedName() != "" ||
		zero.InvolvedUID() != "" || zero.InvolvedAPIVersion() != "" ||
		!zero.LastTimestamp().IsZero() || zero.OccurrenceCount() != 0 || zero.ToCoreEvent() != nil {
		t.Fatal("zero EventView returned non-zero field")
	}

	// EventView LastTimestamp and OccurrenceCount cover legacy and series Events.
	tsLegacy := time.Date(2026, 6, 1, 12, 0, 0, 0, time.Local)
	tsSeries := tsLegacy.Add(5 * time.Minute)
	legacyView := NewEventView(&corev1.Event{
		ObjectMeta:    metav1.ObjectMeta{Name: "legacy", Namespace: "ns-a", CreationTimestamp: metav1.NewTime(tsLegacy.Add(-time.Minute))},
		LastTimestamp: metav1.NewTime(tsLegacy),
		Count:         7,
	})
	compactLegacy := EventView{compact: newCompactEvent(legacyView.ToCoreEvent())}
	if !compactLegacy.LastTimestamp().Equal(tsLegacy) || compactLegacy.OccurrenceCount() != 7 {
		t.Fatalf("legacy EventView = (%v, %d), want (%v, 7)", compactLegacy.LastTimestamp(), compactLegacy.OccurrenceCount(), tsLegacy)
	}
	seriesView := NewEventView(&corev1.Event{
		ObjectMeta: metav1.ObjectMeta{Name: "series", Namespace: "ns-a"},
		EventTime:  metav1.NewMicroTime(tsLegacy),
		Series:     &corev1.EventSeries{Count: 12, LastObservedTime: metav1.NewMicroTime(tsSeries)},
	})
	compactSeries := EventView{compact: newCompactEvent(seriesView.ToCoreEvent())}
	if !compactSeries.LastTimestamp().Equal(tsSeries) || compactSeries.OccurrenceCount() != 12 {
		t.Fatalf("series EventView = (%v, %d), want (%v, 12)", compactSeries.LastTimestamp(), compactSeries.OccurrenceCount(), tsSeries)
	}

	// Unavailable Events informer returns nil cleanly.
	noEventsRC, err := NewResourceCache(CacheConfig{
		Client:        fake.NewClientset(),
		ResourceTypes: map[string]bool{Pods: true},
	})
	if err != nil {
		t.Fatalf("NewResourceCache(no events): %v", err)
	}
	defer noEventsRC.Stop()
	if got, err := noEventsRC.FilterEvents("", func(EventView) bool { return true }); err != nil || len(got) != 0 {
		t.Fatalf("FilterEvents with no events informer = (%v, %v), want (nil, nil)", got, err)
	}
}

func TestCompactEventListCountDoesNotMaterializeEvents(t *testing.T) {
	idx := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{
		cache.NamespaceIndex: cache.MetaNamespaceIndexFunc,
	})
	const total = 500
	for i := range total {
		ns := fmt.Sprintf("ns-%d", i%2)
		ev := &corev1.Event{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("ev-%d", i), Namespace: ns},
			Type:       corev1.EventTypeNormal,
			Reason:     "Started",
		}
		if err := idx.Add(newCompactEvent(ev)); err != nil {
			t.Fatalf("idx.Add: %v", err)
		}
	}
	lister := newCompactEventLister(idx)

	if got := ListCountNamespaced(lister, nil); got != total {
		t.Fatalf("ListCountNamespaced(nil) = %d, want %d", got, total)
	}
	if got := ListCountNamespaced(lister, []string{""}); got != total {
		t.Fatalf("ListCountNamespaced([\"\"]) = %d, want %d", got, total)
	}
	if got := ListCountNamespaced(lister, []string{"ns-0"}); got != total/2 {
		t.Fatalf("ListCountNamespaced([ns-0]) = %d, want %d", got, total/2)
	}
	if got := ListCountNamespaced(lister, []string{"ns-0", "ns-1"}); got != total {
		t.Fatalf("ListCountNamespaced([ns-0, ns-1]) = %d, want %d", got, total)
	}

	allAllocs := testing.AllocsPerRun(20, func() {
		if n := ListCountNamespaced(lister, nil); n != total {
			t.Fatalf("count = %d, want %d", n, total)
		}
	})
	nsAllocs := testing.AllocsPerRun(20, func() {
		if n := ListCountNamespaced(lister, []string{"ns-0"}); n != total/2 {
			t.Fatalf("ns count = %d, want %d", n, total/2)
		}
	})
	if allAllocs >= 20 {
		t.Fatalf("ListCountNamespaced(nil) allocated %.1f times for %d events (expected O(1) without materializing Events)", allAllocs, total)
	}
	if nsAllocs >= 20 {
		t.Fatalf("ListCountNamespaced([ns-0]) allocated %.1f times for %d events (expected O(1) without materializing Events)", nsAllocs, total/2)
	}
}

func TestCompactEventPreservesLabelsAndSelectors(t *testing.T) {
	labeled := &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "ev-labeled",
			Namespace: "alpha",
			Labels:    map[string]string{"app": "api", "env": "prod"},
		},
		Type:   corev1.EventTypeWarning,
		Reason: "BackOff",
	}
	unlabeled := &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "ev-plain",
			Namespace: "alpha",
		},
		InvolvedObject: corev1.ObjectReference{Namespace: "alpha"},
		Type:           corev1.EventTypeNormal,
		Reason:         "Started",
	}

	// Round-trip matches DropManagedFields and clones the map.
	dropped, err := DropManagedFields(labeled.DeepCopy())
	if err != nil {
		t.Fatalf("DropManagedFields: %v", err)
	}
	ceLabeled := newCompactEvent(labeled.DeepCopy())
	gotLabeled := ceLabeled.toCoreEvent()
	if !reflect.DeepEqual(gotLabeled, dropped) {
		t.Fatalf("labeled compactEvent diverged from DropManagedFields:\ngot:  %#v\nwant: %#v", gotLabeled, dropped)
	}
	gotLabeled.Labels["app"] = "mutated"
	if ceLabeled.GetLabels()["app"] != "api" {
		t.Fatalf("mutating materialized Event mutated compactEvent labels")
	}

	// Unlabeled Event keeps extra == nil (zero per-event overhead on common path).
	if cePlain := newCompactEvent(unlabeled); cePlain.extra != nil {
		t.Fatalf("unlabeled Event allocated compactEventExtra: %+v", cePlain.extra)
	}

	// Compact event lister handles both equality and negated existence selectors.
	idx := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{
		cache.NamespaceIndex: cache.MetaNamespaceIndexFunc,
	})
	_ = idx.Add(ceLabeled)
	_ = idx.Add(newCompactEvent(unlabeled))
	lister := newCompactEventLister(idx)

	eqSel, _ := labels.Parse("app=api")
	gotEq, err := lister.Events("alpha").List(eqSel)
	if err != nil || len(gotEq) != 1 || gotEq[0].Name != "ev-labeled" {
		t.Fatalf("List(app=api) = %v, %v; want [ev-labeled]", gotEq, err)
	}

	notSel, _ := labels.Parse("!app")
	gotNot, err := lister.Events("alpha").List(notSel)
	if err != nil || len(gotNot) != 1 || gotNot[0].Name != "ev-plain" {
		t.Fatalf("List(!app) = %v, %v; want [ev-plain]", gotNot, err)
	}
}
