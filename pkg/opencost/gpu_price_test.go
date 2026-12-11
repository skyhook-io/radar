package opencost

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/prom"
)

func f64(v float64) *float64 { return &v }

// gpuNode is an 8-GPU node OpenCost prices at 2.5 per GPU-hour, with a node
// total that covers its GPUs.
func gpuNode() GPUNodePrice {
	return GPUNodePrice{PerGPUHourly: f64(2.5), GPUCount: f64(8), NodeTotalHourly: f64(24)}
}

func pricedTable(nodes map[string]GPUNodePrice) GPUPriceTable {
	return GPUPriceTable{Currency: "USD", Nodes: nodes}
}

func quietGPU(node string) IdleGPU {
	return IdleGPU{Node: node, Fired: true, Sharing: accelerators.SharingExclusive, UIDVerified: true, NodePhysicalGPUs: 8}
}

// OpenCost's node_gpu_hourly_cost is already the price of one GPU: two quiet
// GPUs on an 8-GPU node at 2.5 each are 2.5 per row and 5.0 together, never
// 2.5 / 8 per row.
func TestIdleGPURateIsPerGPUAndNeverDividedByCount(t *testing.T) {
	table := pricedTable(map[string]GPUNodePrice{"gpu-a": gpuNode()})
	rates, summary := PriceIdleGPUs([]IdleGPU{quietGPU("gpu-a"), quietGPU("gpu-a")}, table)
	for i, r := range rates {
		if r.HourlyRate == nil || *r.HourlyRate != 2.5 || r.Withheld != "" {
			t.Fatalf("row %d = %+v, want 2.5 per GPU", i, r)
		}
		if r.Basis != IdleGPURateBasis || r.Currency != "USD" {
			t.Errorf("row %d basis/currency = %q/%q", i, r.Basis, r.Currency)
		}
	}
	if summary.QuietGPUs != 2 || summary.PricedGPUs != 2 || summary.PricedHourlySubtotal == nil || *summary.PricedHourlySubtotal != 5.0 {
		t.Fatalf("summary = %+v, want 2 of 2 priced, subtotal 5.0", summary)
	}
	if len(summary.WithheldByReason) != 0 {
		t.Errorf("withheld = %v, want none", summary.WithheldByReason)
	}
}

// Each withheld reason is its own state; none produces a price.
func TestIdleGPURateWithheldReasons(t *testing.T) {
	base := quietGPU("gpu-a")
	node := gpuNode()
	with := func(edit func(*GPUNodePrice)) GPUPriceTable {
		n := node
		edit(&n)
		return pricedTable(map[string]GPUNodePrice{"gpu-a": n})
	}
	priced := pricedTable(map[string]GPUNodePrice{"gpu-a": node})
	cases := []struct {
		name  string
		gpu   IdleGPU
		table GPUPriceTable
		want  IdleGPURateReason
	}{
		{"advisory did not fire", IdleGPU{Node: "gpu-a", Sharing: accelerators.SharingExclusive, UIDVerified: true, NodePhysicalGPUs: 8}, priced, IdleGPUNotFiring},
		{"time-sliced GPU", IdleGPU{Node: "gpu-a", Fired: true, Sharing: accelerators.SharingTimeSliced, UIDVerified: true, NodePhysicalGPUs: 8}, priced, IdleGPUShared},
		{"MIG slice", IdleGPU{Node: "gpu-a", Fired: true, Sharing: accelerators.SharingMIG, UIDVerified: true, NodePhysicalGPUs: 8}, priced, IdleGPUShared},
		{"sharing unknown", IdleGPU{Node: "gpu-a", Fired: true, Sharing: accelerators.SharingUnknown, UIDVerified: true, NodePhysicalGPUs: 8}, priced, IdleGPUShared},
		{"Pod not verified by UID", IdleGPU{Node: "gpu-a", Fired: true, Sharing: accelerators.SharingExclusive, NodePhysicalGPUs: 8}, priced, IdleGPUAttributionIncomplete},
		{"caller may not list Nodes", base, priced.ForCaller(false), IdleGPUPriceAccessDenied},
		{"Kubecost lane", base, WithheldGPUPrices(IdleGPUCostSourceUnsupported, "USD"), IdleGPUCostSourceUnsupported},
		{"cost source failed", base, WithheldGPUPrices(IdleGPUCostUnavailable, "USD"), IdleGPUCostUnavailable},
		{"prices not provably this cluster's", base, WithheldGPUPrices(IdleGPUPriceScopeUnprovable, "USD"), IdleGPUPriceScopeUnprovable},
		{"node has no price series", base, pricedTable(map[string]GPUNodePrice{"other": node}), IdleGPUNoPrice},
		{"price missing", base, with(func(n *GPUNodePrice) { n.PerGPUHourly = nil }), IdleGPUNoPrice},
		{"price zero", base, with(func(n *GPUNodePrice) { n.PerGPUHourly = f64(0) }), IdleGPUNoPrice},
		{"price negative", base, with(func(n *GPUNodePrice) { n.PerGPUHourly = f64(-1) }), IdleGPUNoPrice},
		{"price NaN", base, with(func(n *GPUNodePrice) { n.PerGPUHourly = f64(math.NaN()) }), IdleGPUNoPrice},
		{"price infinite", base, with(func(n *GPUNodePrice) { n.PerGPUHourly = f64(math.Inf(1)) }), IdleGPUNoPrice},
		{"GPU count missing", base, with(func(n *GPUNodePrice) { n.GPUCount = nil }), IdleGPUNoGPUCount},
		{"GPU count zero", base, with(func(n *GPUNodePrice) { n.GPUCount = f64(0) }), IdleGPUNoGPUCount},
		{"OpenCost counts fewer GPUs than the Node", base, with(func(n *GPUNodePrice) { n.GPUCount = f64(4) }), IdleGPUCountMismatch},
		{"OpenCost counts more GPUs than the Node", base, with(func(n *GPUNodePrice) { n.GPUCount = f64(16) }), IdleGPUCountMismatch},
		{"fractional OpenCost count", base, with(func(n *GPUNodePrice) { n.GPUCount = f64(8.5) }), IdleGPUCountMismatch},
		{"Node count not provable", IdleGPU{Node: "gpu-a", Fired: true, Sharing: accelerators.SharingExclusive, UIDVerified: true}, priced, IdleGPUCountMismatch},
		{"node total missing", base, with(func(n *GPUNodePrice) { n.NodeTotalHourly = nil }), IdleGPUNoNodeTotal},
		{"node total NaN", base, with(func(n *GPUNodePrice) { n.NodeTotalHourly = f64(math.NaN()) }), IdleGPUNoNodeTotal},
		{"GPUs priced above the node total", base, with(func(n *GPUNodePrice) { n.NodeTotalHourly = f64(19.99) }), IdleGPUPriceExceedsNode},
	}
	seen := map[IdleGPURateReason]bool{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := PriceIdleGPU(tc.gpu, tc.table)
			if got.HourlyRate != nil || got.Withheld != tc.want {
				t.Fatalf("got %+v, want withheld %q", got, tc.want)
			}
			if got.Basis != IdleGPURateBasis || got.Currency != "USD" {
				t.Errorf("basis/currency = %q/%q", got.Basis, got.Currency)
			}
		})
		seen[tc.want] = true
	}
	for _, reason := range IdleGPURateReasons {
		if !seen[reason] {
			t.Errorf("reason %q has no case", reason)
		}
	}
}

// The node total bounds the GPUs' price: exactly equal still prices.
func TestIdleGPURateAtTheNodeTotalBound(t *testing.T) {
	table := pricedTable(map[string]GPUNodePrice{"gpu-a": {PerGPUHourly: f64(2.5), GPUCount: f64(8), NodeTotalHourly: f64(20)}})
	if got := PriceIdleGPU(quietGPU("gpu-a"), table); got.HourlyRate == nil || *got.HourlyRate != 2.5 {
		t.Fatalf("got %+v, want 2.5 at the bound", got)
	}
}

// A partly priced set reads as a subtotal of the priced GPUs, with the rest
// counted by reason; not-firing GPUs are not quiet at all.
func TestIdleGPUSummaryPartlyPriced(t *testing.T) {
	mismatch := gpuNode()
	mismatch.GPUCount = f64(4)
	table := pricedTable(map[string]GPUNodePrice{"gpu-a": gpuNode(), "gpu-b": mismatch})
	notFiring := quietGPU("gpu-a")
	notFiring.Fired = false
	rates, summary := PriceIdleGPUs([]IdleGPU{quietGPU("gpu-a"), quietGPU("gpu-b"), quietGPU("gpu-c"), notFiring}, table)
	if len(rates) != 4 {
		t.Fatalf("rates = %d, want one per input", len(rates))
	}
	want := IdleGPUSummary{
		QuietGPUs: 3, PricedGPUs: 1, PricedHourlySubtotal: f64(2.5), Currency: "USD", Basis: IdleGPURateBasis,
		WithheldByReason: map[IdleGPURateReason]int{IdleGPUCountMismatch: 1, IdleGPUNoPrice: 1},
	}
	if !reflect.DeepEqual(summary, want) {
		t.Fatalf("summary = %+v, want %+v", summary, want)
	}
}

// With nothing priced the subtotal is null, never zero.
func TestIdleGPUSummaryNothingPriced(t *testing.T) {
	rates, summary := PriceIdleGPUs([]IdleGPU{quietGPU("gpu-a")}, WithheldGPUPrices(IdleGPUCostSourceUnsupported, "EUR"))
	if rates[0].HourlyRate != nil || summary.PricedHourlySubtotal != nil || summary.PricedGPUs != 0 || summary.QuietGPUs != 1 {
		t.Fatalf("rates=%+v summary=%+v", rates, summary)
	}
	if summary.Currency != "EUR" || summary.WithheldByReason[IdleGPUCostSourceUnsupported] != 1 {
		t.Errorf("summary = %+v", summary)
	}
	out, err := json.Marshal(summary)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"quietGpus":1,"pricedGpus":0,"pricedHourlySubtotal":null,"currency":"EUR","withheldByReason":{"cost_source_unsupported":1},"basis":"opencost_node_gpu_hourly_cost"}`
	if string(out) != want {
		t.Errorf("json = %s\nwant %s", out, want)
	}
}

// More quiet GPUs on one node than OpenCost counts there can't all be that
// node's GPUs, so none of them is priced.
func TestIdleGPUsBeyondTheNodeCountAreWithheld(t *testing.T) {
	small := GPUNodePrice{PerGPUHourly: f64(2.5), GPUCount: f64(1), NodeTotalHourly: f64(10)}
	gpu := quietGPU("gpu-a")
	gpu.NodePhysicalGPUs = 1
	rates, summary := PriceIdleGPUs([]IdleGPU{gpu, gpu}, pricedTable(map[string]GPUNodePrice{"gpu-a": small}))
	for i, r := range rates {
		if r.HourlyRate != nil || r.Withheld != IdleGPUCountMismatch {
			t.Fatalf("row %d = %+v, want count_mismatch", i, r)
		}
	}
	if summary.PricedGPUs != 0 || summary.PricedHourlySubtotal != nil || summary.WithheldByReason[IdleGPUCountMismatch] != 2 {
		t.Fatalf("summary = %+v", summary)
	}
}

func TestPriceTableForCaller(t *testing.T) {
	table := pricedTable(map[string]GPUNodePrice{"gpu-a": gpuNode()})
	if got := table.ForCaller(true); !reflect.DeepEqual(got, table) {
		t.Errorf("ForCaller(true) = %+v, want unchanged", got)
	}
	denied := table.ForCaller(false)
	if denied.Withheld != IdleGPUPriceAccessDenied || denied.Nodes != nil || denied.Currency != "USD" {
		t.Errorf("ForCaller(false) = %+v", denied)
	}
	// A table already withheld keeps its reason.
	if got := WithheldGPUPrices(IdleGPUCostUnavailable, "USD").ForCaller(false); got.Withheld != IdleGPUCostUnavailable {
		t.Errorf("withheld table ForCaller(false) = %+v", got)
	}
}

func perNode(values map[string]float64) string {
	var samples []nodeSample
	for node, v := range values {
		samples = append(samples, nodeSample{labels: map[string]string{"node": node}, value: v})
	}
	return nodeVectorBody(samples)
}

// The read keeps OpenCost's per-GPU gauge as it is: 2.5 on an 8-GPU node
// reads 2.5, not 2.5 / 8 and not 2.5 x 8.
func TestComputeGPUPricesReadsThePerGPUGaugeAsIs(t *testing.T) {
	client := scriptedProm(t, []scriptedCase{
		{contains: "node_gpu_hourly_cost", body: perNode(map[string]float64{"gpu-a": 2.5, "cpu-a": 0.95})},
		{contains: "node_gpu_count", body: perNode(map[string]float64{"gpu-a": 8})},
		{contains: "node_total_hourly_cost", body: perNode(map[string]float64{"gpu-a": 24, "cpu-a": 0.4})},
	})
	got := ComputeGPUPrices(context.Background(), client, StoreScope{}, "USD")
	want := GPUPriceTable{Currency: "USD", Nodes: map[string]GPUNodePrice{
		"gpu-a": {PerGPUHourly: f64(2.5), GPUCount: f64(8), NodeTotalHourly: f64(24)},
		// A GPU-less node still carries OpenCost's default GPU price; with no
		// count it is never priced.
		"cpu-a": {PerGPUHourly: f64(0.95), NodeTotalHourly: f64(0.4)},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if r := PriceIdleGPU(IdleGPU{Node: "cpu-a", Fired: true, Sharing: accelerators.SharingExclusive, UIDVerified: true, NodePhysicalGPUs: 1}, got); r.Withheld != IdleGPUNoGPUCount {
		t.Errorf("GPU-less node priced: %+v", r)
	}
}

func TestComputeGPUPricesWithholdsOnFailedOrPartialAnswers(t *testing.T) {
	failing := scriptedProm(t, []scriptedCase{
		{contains: "node_gpu_count", body: `{"status":"error","errorType":"execution","error":"boom"}`},
	})
	if got := ComputeGPUPrices(context.Background(), failing, StoreScope{}, "USD"); got.Withheld != IdleGPUCostUnavailable || got.Nodes != nil {
		t.Errorf("failed query: %+v", got)
	}
	partial := scriptedProm(t, []scriptedCase{
		{contains: "node_gpu_hourly_cost", body: `{"status":"success","isPartial":true,"data":{"resultType":"vector","result":[]}}`},
	})
	for name, scope := range map[string]StoreScope{"strict": {Strict: true}, "zero": {}} {
		if got := ComputeGPUPrices(context.Background(), partial, scope, "USD"); got.Withheld != IdleGPUCostUnavailable {
			t.Errorf("partial answer under a %s scope: %+v", name, got)
		}
	}
	if got := ComputeGPUPrices(context.Background(), nil, StoreScope{}, "USD"); got.Withheld != IdleGPUCostUnavailable {
		t.Errorf("no client: %+v", got)
	}
}

// Two exporters that disagree on a figure leave it unknown, so a price,
// count and total from different records never combine into one row nobody
// reported. Identical replicas still read.
func TestComputeGPUPricesLeavesConflictingSeriesUnknown(t *testing.T) {
	conflicting := func(x, y float64) []scriptedCase {
		return []scriptedCase{
			{contains: "node_gpu_hourly_cost", body: exporterSeries(map[string]float64{"opencost-x": x, "opencost-y": y})},
			{contains: "node_gpu_count", body: exporterSeries(map[string]float64{"opencost-x": 8, "opencost-y": 8})},
			{contains: "node_total_hourly_cost", body: exporterSeries(map[string]float64{"opencost-x": 20, "opencost-y": 20})},
		}
	}
	got := ComputeGPUPrices(context.Background(), scriptedProm(t, conflicting(1, 2)), StoreScope{}, "USD")
	if p := got.Nodes["gpu-a"]; p.PerGPUHourly != nil || p.GPUCount == nil || p.NodeTotalHourly == nil {
		t.Fatalf("conflicting rates read %+v, want the rate unknown", p)
	}
	if r := PriceIdleGPU(quietGPU("gpu-a"), got); r.Withheld != IdleGPUNoPrice {
		t.Errorf("conflicting rates priced: %+v", r)
	}
	got = ComputeGPUPrices(context.Background(), scriptedProm(t, conflicting(2, 2)), StoreScope{}, "USD")
	if p := got.Nodes["gpu-a"]; p.PerGPUHourly == nil || *p.PerGPUHourly != 2 {
		t.Fatalf("identical replicas read %+v, want 2", p)
	}
}

// All three reads evaluate at one instant, so the figures they compare
// describe one snapshot even while prices roll out.
func TestComputeGPUPricesReadsOneInstant(t *testing.T) {
	var mu sync.Mutex
	times := map[string]bool{}
	reads := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		times[r.FormValue("time")] = true
		reads++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(perNode(map[string]float64{"gpu-a": 1})))
	}))
	t.Cleanup(srv.Close)
	ComputeGPUPrices(context.Background(), prom.NewClient(prom.NewHTTPTransport(srv.URL, "", nil)), StoreScope{}, "USD")
	if reads != 3 || len(times) != 1 || times[""] {
		t.Fatalf("reads = %d at times %v, want 3 at one explicit time", reads, times)
	}
}

// exporterSeries is one gauge's answer: per exporter pod, its value on gpu-a.
func exporterSeries(values map[string]float64) string {
	var samples []nodeSample
	for pod, v := range values {
		samples = append(samples, nodeSample{labels: map[string]string{"__name__": "g", "node": "gpu-a", "job": "opencost", "pod": pod}, value: v})
	}
	return nodeVectorBody(samples)
}

// A rate from one exporter and a count and total from another are a row no
// exporter reported, so the node is not priced even though no figure
// disagrees with itself.
func TestComputeGPUPricesNeverJoinsFiguresAcrossExporters(t *testing.T) {
	got := ComputeGPUPrices(context.Background(), scriptedProm(t, []scriptedCase{
		{contains: "node_gpu_hourly_cost", body: exporterSeries(map[string]float64{"opencost-x": 2.5})},
		{contains: "node_gpu_count", body: exporterSeries(map[string]float64{"opencost-y": 8})},
		{contains: "node_total_hourly_cost", body: exporterSeries(map[string]float64{"opencost-y": 24})},
	}), StoreScope{}, "USD")
	if r := PriceIdleGPU(quietGPU("gpu-a"), got); r.HourlyRate != nil || r.Withheld != IdleGPUNoPrice {
		t.Fatalf("split exporters priced: %+v from %+v", r, got.Nodes["gpu-a"])
	}
}

// One exporter, or replicas that each report the same full row, still price.
func TestComputeGPUPricesFromOneExporterOrAgreeingReplicas(t *testing.T) {
	for name, pods := range map[string][]string{"one": {"opencost-x"}, "replicas": {"opencost-x", "opencost-y"}} {
		each := func(v float64) string {
			values := map[string]float64{}
			for _, pod := range pods {
				values[pod] = v
			}
			return exporterSeries(values)
		}
		got := ComputeGPUPrices(context.Background(), scriptedProm(t, []scriptedCase{
			{contains: "node_gpu_hourly_cost", body: each(2.5)},
			{contains: "node_gpu_count", body: each(8)},
			{contains: "node_total_hourly_cost", body: each(24)},
		}), StoreScope{}, "USD")
		if r := PriceIdleGPU(quietGPU("gpu-a"), got); r.HourlyRate == nil || *r.HourlyRate != 2.5 {
			t.Errorf("%s: %+v from %+v", name, r, got.Nodes["gpu-a"])
		}
	}
}
