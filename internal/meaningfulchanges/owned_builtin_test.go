package meaningfulchanges

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

func TestRecentOwnedBuiltinHistory(t *testing.T) {
	for _, backend := range []string{"memory", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			timeline.ResetStore()
			t.Cleanup(timeline.ResetStore)
			config := timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 20}
			if backend == "sqlite" {
				config.Type, config.Path = timeline.StoreTypeSQLite, filepath.Join(t.TempDir(), "history.db")
			}
			if err := timeline.InitStore(config); err != nil {
				t.Fatal(err)
			}
			store := timeline.GetStore()
			if _, ok := store.(*timeline.SQLiteStore); backend == "sqlite" && !ok {
				t.Fatalf("SQLite store unavailable, got %T", store)
			}
			now := time.Now()
			for i, row := range []struct {
				op                     timeline.EventType
				reason, version, field string
			}{
				{timeline.EventTypeAdd, "", "v1", ""},
				{timeline.EventTypeUpdate, "", "v1", "spec.selector"},
				{timeline.EventTypeDelete, "", "v1", ""},
				{timeline.EventTypeAdd, timeline.ReasonRecreated, "v1", "spec.ports"},
				{timeline.EventTypeDelete, "", "v1", ""},
				{timeline.EventTypeUpdate, "", "serving.knative.dev/v1", "spec.template"},
				{timeline.EventTypeUpdate, "", "v1", "status.loadBalancer"},
				{timeline.EventTypeUpdate, "", "", "spec.ports"},
				{timeline.EventTypeUpdate, "", "apps/v1", "spec.ports"},
			} {
				e := timeline.TimelineEvent{
					ID: fmt.Sprint(i), Timestamp: now.Add(time.Duration(i-10) * time.Minute), Kind: "Service", Name: "web",
					APIVersion: row.version, EventType: row.op, Reason: row.reason, Owner: &timeline.OwnerInfo{Kind: "RayService", Name: "parent"},
				}
				if row.field != "" {
					e.Diff = &timeline.DiffInfo{Fields: []timeline.FieldChange{{Path: row.field}}}
				}
				appendEvent(t, store, e)
			}
			q := Query{Kinds: []string{"Service"}, Namespaces: []string{"shop"}, Name: "web", IncludeOwnedChanges: true, EventIDs: true}
			got, err := Recent(t.Context(), q)
			if err != nil || len(got.Changes) != 5 || got.FetchSaturated || got.OutputCapped {
				t.Fatalf("got %+v, err %v", got, err)
			}
			for i, id := range []string{"5", "3", "1", "4", "0"} {
				if got.Changes[i].EventID != id {
					t.Fatalf("want event %s at %d, got %+v", id, i, got.Changes)
				}
			}
		})
	}
}

func TestRecentOwnedConfigMapCreateNeedsExactScope(t *testing.T) {
	store := initFetchBoundStore(t, 10)
	appendEvent(t, store, timeline.TimelineEvent{
		ID: "created", Timestamp: time.Now(), Kind: "ConfigMap", APIVersion: "v1", Name: "settings",
		EventType: timeline.EventTypeAdd, Owner: &timeline.OwnerInfo{Kind: "Controller", Name: "parent"},
	})
	q := Query{Kinds: []string{"ConfigMap"}, Name: "settings", IncludeOwnedChanges: true}
	if got, err := Recent(t.Context(), q); err != nil || len(got.Changes) != 0 {
		t.Fatalf("unexpected owned create without namespace: %+v, err %v", got, err)
	}
	q.Namespaces = []string{"shop"}
	if got, err := Recent(t.Context(), q); err != nil || len(got.Changes) != 1 || got.Changes[0].ChangeType != "add" {
		t.Fatalf("missing owned create: %+v, err %v", got, err)
	}
}

func TestRecentOwnedBuiltinExclusions(t *testing.T) {
	store := initFetchBoundStore(t, 20)
	for _, row := range []struct{ kind, version, path string }{
		{"Pod", "v1", "spec.containers"},
		{"ReplicaSet", "apps/v1", "spec.replicas"},
		{"Endpoints", "v1", "spec.addresses"},
		{"Job", "batch/v1", "spec.parallelism"},
		{"Secret", "v1", "data (modified keys)"},
		{"RoleBinding", "rbac.authorization.k8s.io/v1", "subjects"},
	} {
		appendEvent(t, store, timeline.TimelineEvent{ID: row.kind, Timestamp: time.Now(), Kind: row.kind, APIVersion: row.version, Name: "web",
			EventType: timeline.EventTypeUpdate, Owner: &timeline.OwnerInfo{Kind: "Controller", Name: "parent"},
			Diff: &timeline.DiffInfo{Fields: []timeline.FieldChange{{Path: row.path}}},
		})
		q := Query{Kinds: []string{row.kind}, Namespaces: []string{"shop"}, Name: "web", IncludeOwnedChanges: true}
		if got, err := Recent(t.Context(), q); err != nil || len(got.Changes) != 0 {
			t.Fatalf("%s: got %+v, err %v", row.kind, got, err)
		}
	}
}

func TestRecentOwnedScaleBurstKeepsImagesBeforeAndAfterAdoption(t *testing.T) {
	store := initFetchBoundStore(t, 2*NamedFetchBound)
	now := time.Now()
	for i := range NamedFetchBound + 3 {
		e := timeline.TimelineEvent{ID: fmt.Sprint(i), Timestamp: now.Add(time.Duration(i-NamedFetchBound-3) * time.Second), Kind: "Deployment", APIVersion: "apps/v1", Name: "web", EventType: timeline.EventTypeUpdate}
		if i != 0 {
			e.Owner = &timeline.OwnerInfo{Kind: "Controller", Name: "parent"}
		}
		path := "spec.replicas"
		if i < 2 {
			path = "spec.template.spec.containers[web].image"
		}
		e.Diff = &timeline.DiffInfo{Fields: []timeline.FieldChange{{Path: path}}}
		appendEvent(t, store, e)
	}
	q := Query{Kinds: []string{"Deployment"}, Namespaces: []string{"shop"}, Name: "web", IncludeOwnedChanges: true, Limit: 2, EventIDs: true}
	got, err := Recent(t.Context(), q)
	if err != nil || len(got.Changes) != 2 || got.Changes[0].EventID != "1" || got.Changes[1].EventID != "0" || got.FetchSaturated || !got.OutputCapped {
		t.Fatalf("want both image edits ahead of scale churn, got %+v, err %v", got, err)
	}
	q.Allow = func(issuesapi.RecentChange) bool { return false }
	if got, err := Recent(t.Context(), q); err != nil || len(got.Changes) != 0 || got.FetchSaturated || got.OutputCapped {
		t.Fatalf("denied edits influenced results: %+v, err %v", got, err)
	}
}

func TestRecentOwnedPodImageEditOnlyForExactSubject(t *testing.T) {
	store := initFetchBoundStore(t, 20)
	event := timeline.TimelineEvent{
		Timestamp: time.Now(), Kind: "Pod", APIVersion: "v1", Name: "web",
		EventType: timeline.EventTypeUpdate, Owner: &timeline.OwnerInfo{Kind: "ReplicaSet", Name: "parent"},
	}
	for _, path := range []string{
		"spec.containers[app].image", "spec.initContainers[setup].image",
		"status.phase", "spec.nodeName", "spec.ephemeralContainers[debug].image",
		"status.containerStatuses[app].image", "spec.containers[app].imagePullPolicy",
		"spec.containers[app].other[sub].image",
	} {
		event.ID = path
		event.Diff = &timeline.DiffInfo{Fields: []timeline.FieldChange{{Path: path}}}
		appendEvent(t, store, event)
	}
	event.ID = "replacement"
	event.EventType = timeline.EventTypeAdd
	event.Diff = &timeline.DiffInfo{Fields: []timeline.FieldChange{{Path: "spec.containers[app].image"}}}
	appendEvent(t, store, event)
	event.EventType = timeline.EventTypeUpdate
	event.APIVersion = "example.org/v1"
	if ownedBuiltinChange(event) {
		t.Fatal("treated a custom kind as a core Pod")
	}
	q := Query{Kinds: []string{"Pod"}, Name: "web", Namespaces: []string{"shop"}, IncludeOwnedChanges: true, EventIDs: true}
	got, err := Recent(t.Context(), q)
	if err != nil || len(got.Changes) != 2 {
		t.Fatalf("exact Pod: %+v err=%v", got, err)
	}
	for _, c := range got.Changes {
		if c.EventID != "spec.containers[app].image" && c.EventID != "spec.initContainers[setup].image" {
			t.Errorf("unexpected row: %+v", c)
		}
	}
	denied := q
	denied.Allow = func(issuesapi.RecentChange) bool { return false }
	for _, other := range []Query{
		denied, {},
		{Kinds: q.Kinds, Name: q.Name, Namespaces: q.Namespaces},
		{Kinds: q.Kinds, Namespaces: q.Namespaces, IncludeOwnedChanges: true},
		{Kinds: q.Kinds, Name: q.Name, IncludeOwnedChanges: true},
		{Kinds: q.Kinds, Name: q.Name, Namespaces: []string{"shop", "other"}, IncludeOwnedChanges: true},
		{Kinds: []string{"Pod", "Service"}, Name: q.Name, Namespaces: q.Namespaces, IncludeOwnedChanges: true},
	} {
		if got, err := Recent(t.Context(), other); err != nil || len(got.Changes) != 0 {
			t.Errorf("unexpected Pod changes: %+v err=%v", got, err)
		}
	}
}
