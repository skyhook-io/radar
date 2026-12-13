package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/gpus"
	pkgopencost "github.com/skyhook-io/radar/pkg/opencost"
)

func priceOf(v float64) *float64 { return &v }

// gpuPriceFixture prices both quiet GPUs' nodes at 2.5 per GPU, 8 GPUs, node
// total 30, unless a node is left out.
func gpuPriceFixture(nodes ...string) pkgopencost.GPUPriceTable {
	table := pkgopencost.GPUPriceTable{Currency: "USD", Nodes: map[string]pkgopencost.GPUNodePrice{}}
	for _, n := range nodes {
		table.Nodes[n] = pkgopencost.GPUNodePrice{PerGPUHourly: priceOf(2.5), GPUCount: priceOf(8), NodeTotalHourly: priceOf(30)}
	}
	return table
}

func withPrices(s *Server, table pkgopencost.GPUPriceTable) *int {
	calls := new(int)
	s.gpuPrices = func(context.Context) pkgopencost.GPUPriceTable {
		*calls++
		return table
	}
	return calls
}

func getIdlePrices(t *testing.T, s *Server, req *http.Request) (GPUIdlePricesResponse, []byte) {
	t.Helper()
	return getGPUsJSONRaw[GPUIdlePricesResponse](t, s.handleOpenCostGPUIdlePrices, req)
}

func firingRates(resp GPUIdlePricesResponse) map[string]*pkgopencost.IdleGPURate {
	out := map[string]*pkgopencost.IdleGPURate{}
	for _, row := range resp.Rows {
		for _, g := range row.GPUs {
			out[g.UUID] = &g.IdleGPURate
		}
	}
	return out
}

func TestGPUIdleCostPricesEachQuietGPUAtItsNodesPerGPURate(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	s := newTestServer(t)
	withFleet(s, gpuAdvisoryFleetFixture(), nil)
	withPrices(s, gpuPriceFixture("gpu-1", "gpu-2"))
	resp, body := getIdlePrices(t, s, httptest.NewRequest(http.MethodGet, "/api/opencost/gpu-idle-prices", nil))

	// Two quiet GPUs at 2.5 each on 8-GPU nodes: 5.0, never 2.5/8 per GPU.
	idle := resp.IdleGPUs
	if idle.QuietGPUs != 2 || idle.PricedGPUs != 2 || idle.PricedHourlySubtotal == nil || *idle.PricedHourlySubtotal != 5 ||
		len(idle.WithheldByReason) != 0 || idle.Currency != "USD" || idle.Basis != pkgopencost.IdleGPURateBasis {
		t.Fatalf("idleGpus = %s", body)
	}
	if idle.Coverage.Status != "available" || idle.Coverage.Judged != 3 || idle.Coverage.Total == nil || *idle.Coverage.Total != 7 || idle.Coverage.LowerBound {
		t.Fatalf("idleGpus coverage = %+v", idle.Coverage)
	}
	for uuid, rate := range firingRates(resp) {
		if rate == nil || rate.HourlyRate == nil || *rate.HourlyRate != 2.5 || rate.Withheld != "" {
			t.Fatalf("%s rate = %+v", uuid, rate)
		}
	}
	if !strings.Contains(string(body), `"idleGpuHourlyRate":2.5`) {
		t.Fatalf("rows carry no rate: %s", body)
	}
}

func TestGPUIdleCostPartlyPricedIsASubtotalWithReasons(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	s := newTestServer(t)
	withFleet(s, gpuAdvisoryFleetFixture(), nil)
	withPrices(s, gpuPriceFixture("gpu-1"))
	resp, body := getIdlePrices(t, s, httptest.NewRequest(http.MethodGet, "/api/opencost/gpu-idle-prices", nil))
	idle := resp.IdleGPUs
	if idle.QuietGPUs != 2 || idle.PricedGPUs != 1 || *idle.PricedHourlySubtotal != 2.5 || idle.WithheldByReason[pkgopencost.IdleGPUNoPrice] != 1 {
		t.Fatalf("idleGpus = %s", body)
	}
	rates := firingRates(resp)
	if r := rates["GPU-f"]; r == nil || r.HourlyRate != nil || r.Withheld != pkgopencost.IdleGPUNoPrice {
		t.Fatalf("unpriced GPU rate = %+v", r)
	}
	if !strings.Contains(string(body), `"idleGpuHourlyRate":null,"idleGpuHourlyRateWithheld":"no_price"`) {
		t.Fatalf("a withheld rate is not an explicit null with its reason: %s", body)
	}
}

func TestGPUIdleCostCallerWithoutNodeAccessGetsCountsButNoPrices(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	s := newAuthServer(auth.Config{Mode: "proxy"})
	s.seedUserPerms("bob", nil, mlScopedPerms(false))
	withFleet(s, gpuAdvisoryFleetFixture(), nil)
	calls := withPrices(s, gpuPriceFixture("gpu-1", "gpu-2"))
	resp, body := getIdlePrices(t, s, requestWithUser(http.MethodGet, "/api/opencost/gpu-idle-prices", &auth.User{Username: "bob"}))
	idle := resp.IdleGPUs
	if idle.QuietGPUs != 1 || idle.PricedGPUs != 0 || idle.PricedHourlySubtotal != nil || idle.WithheldByReason[pkgopencost.IdleGPUPriceAccessDenied] != 1 {
		t.Fatalf("idleGpus = %s", body)
	}
	if *calls != 0 {
		t.Fatalf("prices were read %d times for a caller who may not see them", *calls)
	}
	if strings.Contains(string(body), "2.5") || strings.Contains(string(body), "hidden-0") {
		t.Fatalf("a price or hidden GPU leaked: %s", body)
	}
	if r := firingRates(resp)["GPU-a"]; r == nil || r.Withheld != pkgopencost.IdleGPUPriceAccessDenied {
		t.Fatalf("row rate = %+v", r)
	}
}

func TestGPUIdleCostNamespaceScopedCallerWithNodeAccessSeesOnlyTheirGPUs(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	s := newAuthServer(auth.Config{Mode: "proxy"})
	s.seedUserPerms("alice", nil, mlScopedPerms(true))
	withFleet(s, gpuAdvisoryFleetFixture(), nil)
	withPrices(s, gpuPriceFixture("gpu-1", "gpu-2"))
	resp, body := getIdlePrices(t, s, requestWithUser(http.MethodGet, "/api/opencost/gpu-idle-prices", &auth.User{Username: "alice"}))
	if idle := resp.IdleGPUs; idle.QuietGPUs != 1 || idle.PricedGPUs != 1 || *idle.PricedHourlySubtotal != 2.5 {
		t.Fatalf("idleGpus = %s", body)
	}
}

func TestGPUIdleCostKubecostLaneWithholdsEveryPrice(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	s := newTestServer(t)
	withFleet(s, gpuAdvisoryFleetFixture(), nil)
	withPrices(s, pkgopencost.WithheldGPUPrices(pkgopencost.IdleGPUCostSourceUnsupported, "USD"))
	resp, body := getIdlePrices(t, s, httptest.NewRequest(http.MethodGet, "/api/opencost/gpu-idle-prices", nil))
	if idle := resp.IdleGPUs; idle.QuietGPUs != 2 || idle.PricedGPUs != 0 || idle.PricedHourlySubtotal != nil || idle.WithheldByReason[pkgopencost.IdleGPUCostSourceUnsupported] != 2 {
		t.Fatalf("idleGpus = %s", body)
	}
}

// Without any cost source the quiet GPUs still count and list; only their
// price is withheld.
func TestGPUIdleCostWithoutACostSourceKeepsTheFigures(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	s := newTestServer(t)
	withFleet(s, gpuAdvisoryFleetFixture(), nil)
	withPrices(s, pkgopencost.WithheldGPUPrices(pkgopencost.IdleGPUCostUnavailable, "USD"))
	resp, body := getIdlePrices(t, s, httptest.NewRequest(http.MethodGet, "/api/opencost/gpu-idle-prices", nil))
	if idle := resp.IdleGPUs; idle.QuietGPUs != 2 || idle.PricedGPUs != 0 || idle.PricedHourlySubtotal != nil || idle.WithheldByReason[pkgopencost.IdleGPUCostUnavailable] != 2 || idle.Coverage.Judged != 3 {
		t.Fatalf("idleGpus = %s", body)
	}
	rates := firingRates(resp)
	if len(rates) != 2 {
		t.Fatalf("firing GPUs = %d: %s", len(rates), body)
	}
	for uuid, r := range rates {
		if r == nil || r.HourlyRate != nil || r.Withheld != pkgopencost.IdleGPUCostUnavailable {
			t.Fatalf("%s rate = %+v", uuid, r)
		}
	}
}

func TestGPUIdleCostReadsNoPricesWithoutAQuietGPU(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	s := newTestServer(t)
	withFleet(s, gpuAdvisoryFleetFixture(), nil)
	calls := withPrices(s, gpuPriceFixture("gpu-1", "gpu-2"))
	resp, body := getIdlePrices(t, s, httptest.NewRequest(http.MethodGet, "/api/opencost/gpu-idle-prices?namespaces=nobody", nil))
	if *calls != 0 || resp.IdleGPUs.QuietGPUs != 0 || resp.IdleGPUs.PricedHourlySubtotal != nil || resp.IdleGPUs.WithheldByReason == nil {
		t.Fatalf("prices read %d times; idleGpus = %s", *calls, body)
	}
}

// A caller who may list Nodes while the Node cache is not ready is not
// denied prices: without the Node, the count check withholds them instead.
func TestGPUIdleCostNodeCacheNotReadyIsNotAccessDenied(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/gpus/advisories", nil)
	snap, coherent, ok := s.loadGPUClusterSnapshot(req, gpuSnapshotOptions{resolveRoots: true, skipIssues: true, skipAttention: true})
	if !ok || !coherent {
		t.Fatal("snapshot")
	}
	snap.nodes, snap.nodesState = nil, gpus.SourceSyncing
	fixture := gpuAdvisoryFleetFixture()
	fleet := gpuFleetRead{status: string(fixture.Status), nodes: fixture.Nodes, settings: fixture.Settings}
	reads := 0
	prices := func() pkgopencost.GPUPriceTable { reads++; return gpuPriceFixture("gpu-1", "gpu-2") }
	resp := projectGPUAdvisories(snap, fleet, nil, false, prices, func() string { return "USD" })
	if reads != 1 || resp.IdleGPUs.WithheldByReason[pkgopencost.IdleGPUPriceAccessDenied] != 0 || resp.IdleGPUs.WithheldByReason[pkgopencost.IdleGPUCountMismatch] != resp.IdleGPUs.QuietGPUs || resp.IdleGPUs.QuietGPUs == 0 {
		t.Fatalf("price reads %d, idleGpus %+v", reads, resp.IdleGPUs)
	}
}

// Prices live on the cost route only, so a host that hides cost also hides
// them: the advisory never reads or carries one.
func TestGPUAdvisoriesCarryNoPrice(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	s := newTestServer(t)
	withFleet(s, gpuAdvisoryFleetFixture(), nil)
	calls := withPrices(s, gpuPriceFixture("gpu-1", "gpu-2"))
	resp, body := getAdvisories(t, s, httptest.NewRequest(http.MethodGet, "/api/gpus/advisories", nil))
	if resp.ComputeQuietGPUs != 2 {
		t.Fatalf("computeQuietGpus = %d: %s", resp.ComputeQuietGPUs, body)
	}
	if *calls != 0 || strings.Contains(string(body), "idleGpu") || strings.Contains(string(body), "2.5") {
		t.Fatalf("prices read %d times; advisory carries a price: %s", *calls, body)
	}
}

func TestGPUIdlePricesOffWithTheAdvisory(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "")
	seedGPUAdvisoryCluster(t)
	s := newTestServer(t)
	calls := withPrices(s, gpuPriceFixture("gpu-1", "gpu-2"))
	rec := httptest.NewRecorder()
	s.handleOpenCostGPUIdlePrices(rec, httptest.NewRequest(http.MethodGet, "/api/opencost/gpu-idle-prices", nil))
	if rec.Code != http.StatusNotFound || *calls != 0 {
		t.Fatalf("status %d, price reads %d: %s", rec.Code, *calls, rec.Body.String())
	}
}

// The price route answers only for GPUs the advisory shows the same caller:
// a namespace-scoped caller never learns of another namespace's quiet GPU.
func TestGPUIdlePricesHideGPUsTheAdvisoryHides(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	s := newAuthServer(auth.Config{Mode: "proxy"})
	s.seedUserPerms("alice", nil, mlScopedPerms(true))
	withFleet(s, gpuAdvisoryFleetFixture(), nil)
	withPrices(s, gpuPriceFixture("gpu-1", "gpu-2"))
	user := &auth.User{Username: "alice"}
	advisory, _ := getAdvisories(t, s, requestWithUser(http.MethodGet, "/api/gpus/advisories", user))
	prices, body := getIdlePrices(t, s, requestWithUser(http.MethodGet, "/api/opencost/gpu-idle-prices", user))
	if int64(prices.IdleGPUs.QuietGPUs) != int64(advisory.ComputeQuietGPUs) || len(prices.Rows) != len(advisory.Rows) {
		t.Fatalf("prices cover %d GPUs in %d rows, advisory %d in %d: %s", prices.IdleGPUs.QuietGPUs, len(prices.Rows), advisory.ComputeQuietGPUs, len(advisory.Rows), body)
	}
	for _, row := range prices.Rows {
		if !strings.Contains(row.WorkloadID, "/ml/") {
			t.Fatalf("row outside the caller's namespaces: %s", body)
		}
	}
	if strings.Contains(string(body), "GPU-f") {
		t.Fatalf("another namespace's GPU leaked: %s", body)
	}
}

// Shared without authentication everyone reads as Radar's identity, as the
// other cost routes do: the same answer as local, prices included.
func TestGPUIdlePricesSharedWithoutAuthReadAsRadar(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	s := newAuthServer(auth.Config{Mode: "none"})
	s.listenAddress = "0.0.0.0:9280"
	if !s.sharedListener() {
		t.Fatal("not a shared listener")
	}
	withFleet(s, gpuAdvisoryFleetFixture(), nil)
	withPrices(s, gpuPriceFixture("gpu-1", "gpu-2"))
	prices, body := getIdlePrices(t, s, httptest.NewRequest(http.MethodGet, "/api/opencost/gpu-idle-prices", nil))
	if prices.IdleGPUs.QuietGPUs != 2 || prices.IdleGPUs.PricedGPUs != 2 || len(firingRates(prices)) != 2 {
		t.Fatalf("idle prices = %s", body)
	}
	if _, advisoryBody := getAdvisories(t, s, httptest.NewRequest(http.MethodGet, "/api/gpus/advisories", nil)); strings.Contains(string(advisoryBody), "idleGpu") {
		t.Fatalf("advisory carries a price: %s", advisoryBody)
	}
}
