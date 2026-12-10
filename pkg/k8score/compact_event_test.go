package k8score

import (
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
