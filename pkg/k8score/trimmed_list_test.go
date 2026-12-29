package k8score

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
)

var workflowsGVR = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "workflows"}

// workflowAPI is an API server that can't stream the initial list. Every list
// has total finished Workflows. It expires the first page token it gets back,
// and lists that start after that read a newer snapshot: other names at
// another resourceVersion.
type workflowAPI struct {
	total int
	// onPage runs before a page is written, with the index the page starts at.
	onPage func(r *http.Request, start int)
	// namespacedOnly refuses the lists and watches that cover all namespaces.
	namespacedOnly bool

	expired     atomic.Bool
	watchedFrom atomic.Value // resourceVersion of the last watch
}

func (a *workflowAPI) client(t *testing.T) dynamic.Interface {
	fail := func(w http.ResponseWriter, code int, reason string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		fmt.Fprintf(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":%q,"code":%d}`, reason, code)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		_, namespace, namespaced := strings.Cut(r.URL.Path, "/namespaces/")
		namespace, _, _ = strings.Cut(namespace, "/")
		if a.namespacedOnly && !namespaced {
			fail(w, http.StatusForbidden, "Forbidden")
			return
		}
		if q.Get("watch") != "" {
			if q.Get("sendInitialEvents") != "" {
				fail(w, http.StatusUnprocessableEntity, "Invalid")
				return
			}
			a.watchedFrom.Store(q.Get("resourceVersion"))
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		if q.Get("limit") == "1" { // the cache checks access before it watches
			fmt.Fprint(w, `{"apiVersion":"argoproj.io/v1alpha1","kind":"WorkflowList","metadata":{"resourceVersion":"10"},"items":[]}`)
			return
		}
		if q.Get("limit") != fmt.Sprint(trimmedListPageSize) || q.Get("resourceVersion") != "" {
			t.Errorf("list query = %q, want a page of %d", r.URL.RawQuery, trimmedListPageSize)
		}
		snapshot, start := "10", 0
		if token := q.Get("continue"); token != "" {
			if a.expired.CompareAndSwap(false, true) {
				fail(w, http.StatusGone, "Expired")
				return
			}
			fmt.Sscanf(token, "%s %d", &snapshot, &start)
		} else if a.expired.Load() {
			snapshot = "20"
		}
		if a.onPage != nil {
			a.onPage(r, start)
		}
		end := min(start+trimmedListPageSize, a.total)
		items := make([]any, 0, trimmedListPageSize)
		for i := start; i < end; i++ {
			u := finishedWorkflow()
			u.SetName(fmt.Sprintf("wf-%s-%03d", snapshot, i))
			u.SetNamespace(namespace)
			items = append(items, u.Object)
		}
		meta := map[string]any{"resourceVersion": snapshot}
		if end < a.total {
			meta["continue"] = fmt.Sprintf("%s %d", snapshot, end)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "WorkflowList", "metadata": meta, "items": items})
	}))
	t.Cleanup(srv.Close)
	client, err := dynamic.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// Informers that share a slot have one page at full size between them: a page
// is fetched only once every object fetched before it has been trimmed.
func TestTrimmedListInformers_TrimEachPageBeforeAnyFetchesTheNext(t *testing.T) {
	var fetched, trimmed atomic.Int32
	api := &workflowAPI{total: 2*trimmedListPageSize + 5}
	api.onPage = func(_ *http.Request, start int) {
		if got, want := trimmed.Load(), fetched.Load(); got != want {
			t.Errorf("page at %d fetched with %d of %d objects trimmed", start, got, want)
		}
		fetched.Add(int32(min(trimmedListPageSize, api.total-start)))
	}
	client, slot := api.client(t), make(chan struct{}, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var synced []cache.InformerSynced
	for _, namespace := range []string{"team-a", "team-b", "team-c"} {
		informer := newTrimmedListInformer(client, workflowsGVR, namespace, func(obj any) (any, error) {
			time.Sleep(time.Millisecond) // longer than a fetch, so one that starts early is seen
			trimmed.Add(1)
			return obj, nil
		}, slot)
		go informer.RunWithContext(ctx)
		synced = append(synced, informer.HasSynced)
	}
	if !cache.WaitForCacheSync(ctx.Done(), synced...) {
		t.Fatal("informers did not sync")
	}
}

func TestDynamicCacheReadsWorkflowsInPages(t *testing.T) {
	var starts []int
	api := &workflowAPI{total: 2*trimmedListPageSize + 5, onPage: func(_ *http.Request, start int) { starts = append(starts, start) }}
	d, err := NewDynamicResourceCache(DynamicCacheConfig{DynamicClient: api.client(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Stop()
	if err := d.EnsureWatching(workflowsGVR); err != nil {
		t.Fatal(err)
	}
	if !d.WaitForSync(workflowsGVR, 10*time.Second) {
		t.Fatal("workflows did not sync")
	}
	workflows, err := d.ListWatchedReadOnly(workflowsGVR)
	if err != nil || len(workflows) != api.total {
		t.Fatalf("cached %d objects (%v), want %d", len(workflows), err, api.total)
	}
	for _, u := range workflows {
		if _, found, _ := unstructured.NestedMap(u.Object, "status", "storedTemplates"); found {
			t.Fatalf("%s was cached untrimmed", u.GetName())
		}
		// The first attempt read one page of the older snapshot before its token expired.
		if !strings.HasPrefix(u.GetName(), "wf-20-") {
			t.Fatalf("%s was cached from a list that did not finish", u.GetName())
		}
	}
	// The first attempt's page, then every page again after its token expires.
	if want := []int{0, 0, trimmedListPageSize, 2 * trimmedListPageSize}; !slices.Equal(starts, want) {
		t.Errorf("pages started at %v, want %v", starts, want)
	}
	watching := func() bool { return api.watchedFrom.Load() != nil }
	for deadline := time.Now().Add(5 * time.Second); !watching() && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if got := api.watchedFrom.Load(); got != "20" {
		t.Errorf("watch started at resourceVersion %v, want 20, the list that finished", got)
	}
}

func TestDynamicCacheLoadsOneWorkflowPageAtATime(t *testing.T) {
	var loading, most atomic.Int32
	api := &workflowAPI{total: 2 * trimmedListPageSize, namespacedOnly: true, onPage: func(*http.Request, int) {
		most.Store(max(most.Load(), loading.Add(1)))
		time.Sleep(20 * time.Millisecond)
		loading.Add(-1)
	}}
	namespaces := []string{"team-a", "team-b", "team-c"}
	d, err := NewDynamicResourceCache(DynamicCacheConfig{DynamicClient: api.client(t), NamespaceFallbacks: namespaces})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Stop()
	workflows, err := d.ListBlocking(workflowsGVR, "", 10*time.Second)
	if err != nil || len(workflows) != len(namespaces)*api.total {
		t.Fatalf("cached %d objects (%v), want %d", len(workflows), err, len(namespaces)*api.total)
	}
	if got := most.Load(); got != 1 {
		t.Errorf("%d pages were loading at once, want 1", got)
	}
}
