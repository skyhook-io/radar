package opencost

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/pkg/gpuadvisory"
	pkgopencost "github.com/skyhook-io/radar/pkg/opencost"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	fakeclientset "k8s.io/client-go/kubernetes/fake"
)

var dcgmComputeMetrics = []string{
	"DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO", "DCGM_FI_PROF_GR_ENGINE_ACTIVE", "DCGM_FI_DEV_GPU_UTIL_RATIO", "DCGM_FI_DEV_GPU_UTIL",
}

// The price check is one joined view over the three price metrics and DCGM's
// compute metrics, and the price queries carry the scope it decided.
func TestGPUPricesJoinPricesAndDCGMInOneScope(t *testing.T) {
	resolver := useFakeResolver(t, modeLabeled)
	store := &twoClusterCostStore{}
	table := PromCost{Store: store.client(t)}.GPUPrices(context.Background(), "USD")
	if table.Withheld != "" || table.ClusterScope == nil || table.ClusterScope.State != "scoped_verified" {
		t.Fatalf("table = %+v", table)
	}
	if p := table.Nodes["n1"]; p.PerGPUHourly == nil || *p.PerGPUHourly != 1 {
		t.Fatalf("n1 = %+v, want this cluster's value 1", p)
	}
	if len(resolver.requests) != 1 {
		t.Fatalf("scope checks = %d, want 1", len(resolver.requests))
	}
	req := resolver.requests[0]
	wantSpan := gpuadvisory.MaxSampleAge + gpuadvisory.ExpectedSampleInterval
	if !req.Joined || req.Span != wantSpan {
		t.Errorf("request joined=%v span=%v, want joined=true span=%v", req.Joined, req.Span, wantSpan)
	}
	var names []string
	for _, m := range req.Metrics {
		names = append(names, m.Name)
	}
	want := append(pkgopencost.GPUPriceMetrics(), dcgmComputeMetrics...)
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("metrics = %v, want %v", names, want)
	}
	queries := store.take()
	if len(queries) != 3 {
		t.Fatalf("queries = %q", queries)
	}
	for _, q := range queries {
		if !everySelectorCarries(q, clusterA) {
			t.Errorf("query not kept to cluster a: %s", q)
		}
	}
}

func TestGPUPricesWithheldWhenTheScopeIsUnprovable(t *testing.T) {
	useFakeResolver(t, modeWithheld)
	store := &twoClusterCostStore{}
	table := PromCost{Store: store.client(t)}.GPUPrices(context.Background(), "USD")
	if table.Withheld != pkgopencost.IdleGPUPriceScopeUnprovable || table.Nodes != nil || table.ClusterScope == nil || table.ClusterScope.State != "several_clusters" {
		t.Fatalf("table = %+v", table)
	}
	if q := store.take(); len(q) != 0 {
		t.Errorf("withheld prices still queried: %q", q)
	}
}

func isPriceQuery(q string) bool {
	for _, metric := range pkgopencost.GPUPriceMetrics() {
		if strings.HasPrefix(q, metric) {
			return true
		}
	}
	return false
}

var (
	identityProbeTag    = regexp.MustCompile(`"radar_metric", "([^"]+)"`)
	identityProbeWindow = regexp.MustCompile(`\[(\d+)s\]`)
)

// splitClusterStore holds no configured cluster label. Each metric's series
// name one cluster: DCGM's dcgmCluster, OpenCost's costCluster. If
// dcgmMinWindow is set, DCGM series are only visible to probes looking back at
// least that far (simulating a DCGM scrape between 5m and 6m old).
type splitClusterStore struct {
	dcgmCluster, costCluster string
	dcgmMinWindow            time.Duration
	mu                       sync.Mutex
	prices                   []string
}

func (s *splitClusterStore) probeCovers(q string, minWindow time.Duration) bool {
	if minWindow == 0 {
		return true
	}
	m := identityProbeWindow.FindStringSubmatch(q)
	if len(m) < 2 {
		return false
	}
	var sec int
	_, err := fmt.Sscanf(m[1], "%d", &sec)
	return err == nil && time.Duration(sec)*time.Second >= minWindow
}

func (s *splitClusterStore) serve(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		q := r.FormValue("query")
		var rows []string
		switch {
		case q == "up":
			rows = append(rows, `{"metric":{"job":"prometheus"},"value":[1700000000,"1"]}`)
		case identityProbeTag.MatchString(q):
			for _, m := range identityProbeTag.FindAllStringSubmatch(q, -1) {
				cluster := s.costCluster
				if strings.HasPrefix(m[1], "DCGM_") {
					if !s.probeCovers(q, s.dcgmMinWindow) {
						continue
					}
					cluster = s.dcgmCluster
				}
				rows = append(rows, fmt.Sprintf(`{"metric":{"radar_metric":%q,"cluster":%q},"value":[1700000000,"1"]}`, m[1], cluster))
			}
		case isPriceQuery(q):
			s.mu.Lock()
			s.prices = append(s.prices, q)
			s.mu.Unlock()
			rows = append(rows, `{"metric":{"node":"gpu-a"},"value":[1700000000,"2.5"]}`)
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[` + strings.Join(rows, ",") + `]}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Prices from one cluster never price GPU readings from another: with DCGM
// and OpenCost each naming a different cluster, the joined check refuses,
// though each would pass on its own. That holds even when DCGM's latest scrape
// is just past 5m old (still inside the advisory's MaxSampleAge + interval).
func TestGPUPricesRefuseToJoinTwoClusters(t *testing.T) {
	objects := []runtime.Object{
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "coredns-a", UID: "aaaaaaaa-0000-4000-8000-000000000001"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "gpu-a"}},
	}
	if err := k8s.InitTestResourceCache(fakeclientset.NewSimpleClientset(objects...)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	for _, tc := range []struct {
		name          string
		dcgm, cost    string
		dcgmMinWindow time.Duration
		withheld      bool
	}{
		{"different clusters", "a", "b", 0, true},
		{"different clusters with DCGM just past 5m", "a", "b", 5*time.Minute + 30*time.Second, true},
		{"same cluster", "a", "a", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &splitClusterStore{dcgmCluster: tc.dcgm, costCluster: tc.cost, dcgmMinWindow: tc.dcgmMinWindow}
			client := testMetrics(t, store.serve(t).URL)
			if _, _, err := client.EnsureConnected(context.Background()); err != nil {
				t.Fatal(err)
			}
			table := NewPromCost(client).GPUPrices(context.Background(), "USD")
			if tc.withheld {
				if table.Withheld != pkgopencost.IdleGPUPriceScopeUnprovable || table.ClusterScope == nil || table.ClusterScope.State != "several_clusters" {
					t.Fatalf("table = %+v scope = %+v", table, table.ClusterScope)
				}
				if len(store.prices) != 0 {
					t.Errorf("withheld prices still queried: %q", store.prices)
				}
				return
			}
			if table.Withheld != "" || table.Nodes["gpu-a"].PerGPUHourly == nil || len(store.prices) != 3 {
				t.Fatalf("table = %+v, price queries = %q", table, store.prices)
			}
		})
	}
}

// countingPriceStore answers every price query with gpu-a's prices and
// counts the price queries.
type countingPriceStore struct {
	mu      sync.Mutex
	prices  int
	onPrice func()
}

func (s *countingPriceStore) serve(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		q := r.FormValue("query")
		if isPriceQuery(q) {
			s.mu.Lock()
			s.prices++
			hook := s.onPrice
			s.mu.Unlock()
			if hook != nil {
				hook()
			}
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"node":"gpu-a"},"value":[1700000000,"2.5"]}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"job":"prometheus"},"value":[1700000000,"1"]}]}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (s *countingPriceStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.prices
}

// A second read within the minute is served from memory; a new metrics
// configuration or a new cost configuration reads again.
func TestManagerGPUPricesMemo(t *testing.T) {
	useFakeResolver(t, modeUnlabeled)
	store := &countingPriceStore{}
	url := store.serve(t).URL
	client := testMetrics(t, url)
	m := &Manager{metrics: testMetricsSource(client), config: ManagerConfig{Source: SourcePrometheus}}
	ctx := context.Background()

	first := m.GPUPrices(ctx, "USD")
	if first.Withheld != "" || store.count() != 3 {
		t.Fatalf("first read = %+v after %d price queries", first, store.count())
	}
	m.GPUPrices(ctx, "USD")
	if store.count() != 3 {
		t.Fatalf("memoized read queried again: %d", store.count())
	}
	m.GPUPrices(ctx, "EUR")
	if store.count() != 6 {
		t.Fatalf("another currency served from memory: %d", store.count())
	}
	client.Configure(url+"/", nil)
	m.GPUPrices(ctx, "EUR")
	if store.count() != 9 {
		t.Fatalf("new metrics configuration served from memory: %d", store.count())
	}
	m.Reset()
	m.GPUPrices(ctx, "EUR")
	if store.count() != 12 {
		t.Fatalf("new cost configuration served from memory: %d", store.count())
	}
}

// A changed metrics backend, or a connection no longer current, misses even
// within the minute.
func TestGPUPriceMemoKeysOnTheBackendEpoch(t *testing.T) {
	var memo gpuPriceMemo
	now := time.Now()
	key := gpuPriceKey{discovery: 1, backend: 1, costConfig: 1, currency: "USD"}
	table := pkgopencost.GPUPriceTable{Currency: "USD", Nodes: map[string]pkgopencost.GPUNodePrice{}}
	memo.put(key, table, now)
	current := func() bool { return true }
	if _, ok := memo.get(key, now.Add(30*time.Second), current); !ok {
		t.Fatal("fresh entry missed")
	}
	moved := key
	moved.backend = 2
	if _, ok := memo.get(moved, now, current); ok {
		t.Error("entry served after the backend changed")
	}
	if _, ok := memo.get(key, now, func() bool { return false }); ok {
		t.Error("entry served on a connection no longer current")
	}
	if _, ok := memo.get(key, now.Add(gpuPriceMemoTTL), current); ok {
		t.Error("expired entry served")
	}
}

func TestManagerGPUPricesLanes(t *testing.T) {
	ctx := context.Background()
	kubecost := &Manager{
		metrics:  testMetricsSource(nil),
		config:   ManagerConfig{Source: SourceKubecost},
		selected: SourceKubecost,
		address:  "http://localhost:12345",
	}
	if got := kubecost.GPUPrices(ctx, "USD"); got.Withheld != pkgopencost.IdleGPUCostSourceUnsupported || got.Currency != "USD" {
		t.Errorf("Kubecost lane = %+v", got)
	}
	var none *Manager
	if got := none.GPUPrices(ctx, "USD"); got.Withheld != pkgopencost.IdleGPUCostUnavailable {
		t.Errorf("no cost source = %+v", got)
	}
	unreachable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(unreachable.Close)
	failing := &Manager{metrics: testMetricsSource(testMetrics(t, unreachable.URL)), config: ManagerConfig{Source: SourcePrometheus}}
	if got := failing.GPUPrices(ctx, "USD"); got.Withheld != pkgopencost.IdleGPUCostUnavailable {
		t.Errorf("unreachable metrics = %+v", got)
	}
}

// Prices that finish arriving after the metrics connection moved belong to
// a backend no longer in use and are not returned.
func TestGPUPricesFromARetiredConnectionAreWithheld(t *testing.T) {
	useFakeResolver(t, modeUnlabeled)
	store := &countingPriceStore{}
	url := store.serve(t).URL
	client := testMetrics(t, url)
	if _, _, err := client.EnsureConnected(context.Background()); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	store.onPrice = func() { once.Do(func() { client.Configure(url+"/", nil) }) }
	if got := NewPromCost(client).GPUPrices(context.Background(), "USD"); got.Withheld != pkgopencost.IdleGPUCostUnavailable || got.Nodes != nil {
		t.Fatalf("table = %+v, want cost_unavailable", got)
	}
}

// A cost reconfiguration while the source is being selected must not leave
// the answer remembered under the new configuration.
func TestGPUPricesNotRememberedAcrossAReconfigurationDuringSelection(t *testing.T) {
	useFakeResolver(t, modeUnlabeled)
	store := &countingPriceStore{}
	client := testMetrics(t, store.serve(t).URL)
	m := &Manager{config: ManagerConfig{Source: SourcePrometheus}}
	var once sync.Once
	m.metrics = func() (*prometheuspkg.Client, error) {
		once.Do(m.Reset)
		return client, nil
	}
	m.GPUPrices(context.Background(), "USD")
	m.GPUPrices(context.Background(), "USD")
	if store.count() != 6 {
		t.Fatalf("price queries = %d, want the second read to query again", store.count())
	}
}
