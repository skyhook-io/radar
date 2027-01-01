package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/watchlist"
)

func TestInitialLoadForServerVersion(t *testing.T) {
	cases := []struct {
		version  string
		pageSize int64
		want     initialLoad
	}{
		{version: "v1.37.0", want: initialLoad{}},
		{version: "v1.38.2-gke.1000", want: initialLoad{}},
		{version: "v1.36.1", want: initialLoad{lists: true, pageSize: 2000}},
		{version: "v1.35.4-eks-a1b2c3d", want: initialLoad{lists: true, pageSize: 2000}},
		{version: "v1.34.0+k3s1", want: initialLoad{lists: true, pageSize: 2000}},
		{version: "v1.33.5", want: initialLoad{lists: true}},
		{version: "v1.32.0", want: initialLoad{lists: true}},
		{version: "", want: initialLoad{}},
		{version: "unknown", want: initialLoad{}},
		{version: "v1.36.1", pageSize: 500, want: initialLoad{lists: true, pageSize: 500}},
		{version: "v1.30.1", pageSize: 500, want: initialLoad{lists: true, pageSize: 500}},
		{version: "v1.37.0", pageSize: 500, want: initialLoad{pageSize: 500}},
	}
	for _, tc := range cases {
		if got := initialLoadFor(tc.version, tc.pageSize); got != tc.want {
			t.Errorf("initialLoadFor(%q, %d) = %+v, want %+v", tc.version, tc.pageSize, got, tc.want)
		}
	}
}

// loadRecorder is an API server that serves only Pods and Services, both
// empty, and reports how each was first loaded.
type loadRecorder struct {
	version version.Info
	loads   chan string
}

func (a *loadRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/version" {
		_ = json.NewEncoder(w).Encode(a.version)
		return
	}
	kinds := map[string]string{"/api/v1/pods": "Pod", "/api/v1/services": "Service"}
	kind, served := kinds[r.URL.Path]
	if !served {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`))
		return
	}
	query := r.URL.Query()
	switch {
	case query.Get("sendInitialEvents") == "true":
		a.loads <- kind + " streamed"
		_, _ = fmt.Fprintf(w, `{"type":"BOOKMARK","object":{"kind":%q,"apiVersion":"v1","metadata":{"resourceVersion":"1","annotations":{"k8s.io/initial-events-end":"true"}}}}`+"\n", kind)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	case query.Get("watch") == "true":
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	default:
		if query.Get("limit") != "1" { // access probes ask for one object
			a.loads <- kind + " " + describeList(query)
		}
		_, _ = fmt.Fprintf(w, `{"kind":"%sList","apiVersion":"v1","metadata":{"resourceVersion":"1"},"items":[]}`, kind)
	}
}

func describeList(query url.Values) string {
	if query.Get("resourceVersion") == "0" { // served whole, whatever the limit
		return "listed"
	}
	return "listed in pages of " + query.Get("limit")
}

func TestResourceCacheFirstLoadFollowsServerVersion(t *testing.T) {
	inCluster := func() func() {
		previous := ForceInCluster
		ForceInCluster = true
		return func() { ForceInCluster = previous }
	}
	cases := []struct {
		name    string
		version version.Info
		mode    func() func()
		env     string
		want    []string
	}{
		{name: "uncompressed streams", version: version.Info{GitVersion: "v1.36.1"}, mode: SetTestLocalMode,
			want: []string{"Pod listed in pages of 2000", "Service listed"}},
		{name: "reading another cluster from a pod", version: version.Info{GitVersion: "v1.36.1"}, mode: SetTestRemoteMode,
			want: []string{"Pod listed in pages of 2000", "Service listed"}},
		{name: "pages would come from etcd", version: version.Info{GitVersion: "v1.32.4"}, mode: SetTestLocalMode,
			want: []string{"Pod listed", "Service listed"}},
		{name: "compressed streams", version: version.Info{GitVersion: "v1.37.4"}, mode: SetTestLocalMode,
			want: []string{"Pod streamed", "Service streamed"}},
		{name: "newer server emulating an older one", version: version.Info{GitVersion: "v1.37.4", EmulationMajor: "1", EmulationMinor: "36"}, mode: SetTestLocalMode,
			want: []string{"Pod listed in pages of 2000", "Service listed"}},
		{name: "in the cluster", version: version.Info{GitVersion: "v1.36.1"}, mode: inCluster,
			want: []string{"Pod streamed", "Service streamed"}},
		{name: "streaming asked for", version: version.Info{GitVersion: "v1.36.1"}, mode: SetTestLocalMode, env: "true",
			want: []string{"Pod streamed", "Service streamed"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ResetTestState()
			t.Cleanup(ResetTestState)
			t.Cleanup(tc.mode())
			if tc.env != "" {
				t.Setenv("KUBE_FEATURE_WatchListClient", tc.env)
			}
			api := &loadRecorder{version: tc.version, loads: make(chan string, 10)}
			srv := httptest.NewServer(api)
			t.Cleanup(srv.Close)
			t.Cleanup(srv.CloseClientConnections)

			clients, err := newSharedKubernetesClients(&rest.Config{Host: srv.URL, QPS: 1000, Burst: 1000})
			if err != nil {
				t.Fatal(err)
			}
			clientMu.Lock()
			installedConn.Store(installedConnectionLocked(nil, clients))
			clientMu.Unlock()

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := InitResourceCache(ctx); err != nil {
				t.Fatalf("InitResourceCache: %v", err)
			}
			got := map[string]bool{}
			for range tc.want {
				select {
				case load := <-api.loads:
					got[load] = true
				case <-ctx.Done():
					t.Fatalf("first loads = %v, want %v", got, tc.want)
				}
			}
			for _, want := range tc.want {
				if !got[want] {
					t.Errorf("first loads = %v, want %v", got, tc.want)
				}
			}
			if streams := strings.HasPrefix(GetResourceCache().InitialLoad(), "streams"); streams != got["Pod streamed"] {
				t.Errorf("InitialLoad() = %q after %v", GetResourceCache().InitialLoad(), got)
			}
		})
	}
}

func TestInitialLoadListsCustomResources(t *testing.T) {
	// client-go's fake dynamic client always asks for lists, so use a real one.
	client, err := dynamic.NewForConfig(&rest.Config{Host: "http://127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	if watchlist.DoesClientNotSupportWatchListSemantics((initialLoad{}).dynamicClient(client)) {
		t.Error("reflectors built from a streaming load's dynamic client would list")
	}
	if !watchlist.DoesClientNotSupportWatchListSemantics(initialLoad{lists: true}.dynamicClient(client)) {
		t.Error("reflectors built from a listing load's dynamic client would stream")
	}
}
