package opencost

import (
	"context"
	"log"
	"math"
	"time"

	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/prom"
)

// IdleGPURateReason says why a compute-quiet GPU has no hourly price.
type IdleGPURateReason string

const (
	IdleGPUNotFiring             IdleGPURateReason = "not_firing"
	IdleGPUShared                IdleGPURateReason = "shared"
	IdleGPUAttributionIncomplete IdleGPURateReason = "attribution_incomplete"
	IdleGPUNoPrice               IdleGPURateReason = "no_price"
	IdleGPUNoGPUCount            IdleGPURateReason = "no_gpu_count"
	IdleGPUCountMismatch         IdleGPURateReason = "count_mismatch"
	IdleGPUNoNodeTotal           IdleGPURateReason = "no_node_total"
	IdleGPUPriceExceedsNode      IdleGPURateReason = "price_exceeds_node"
	IdleGPUPriceScopeUnprovable  IdleGPURateReason = "price_scope_unprovable"
	IdleGPUCostSourceUnsupported IdleGPURateReason = "cost_source_unsupported"
	IdleGPUCostUnavailable       IdleGPURateReason = "cost_unavailable"
	IdleGPUPriceAccessDenied     IdleGPURateReason = "price_access_denied"
)

// IdleGPURateReasons lists every reason a rate can be withheld.
var IdleGPURateReasons = []IdleGPURateReason{
	IdleGPUNotFiring, IdleGPUShared, IdleGPUAttributionIncomplete, IdleGPUNoPrice, IdleGPUNoGPUCount,
	IdleGPUCountMismatch, IdleGPUNoNodeTotal, IdleGPUPriceExceedsNode, IdleGPUPriceScopeUnprovable,
	IdleGPUCostSourceUnsupported, IdleGPUCostUnavailable, IdleGPUPriceAccessDenied,
}

// IdleGPURateBasis names where a rate comes from: OpenCost's
// node_gpu_hourly_cost, which is already the price of one GPU on that node
// (OpenCost multiplies it by node_gpu_count for the node's GPU spend).
const IdleGPURateBasis = "opencost_node_gpu_hourly_cost"

// The node total and the GPUs' price come from separately rounded gauges.
const gpuPriceBoundEpsilon = 1e-6

// GPUNodePrice is what OpenCost reports for one node; nil means no sample.
type GPUNodePrice struct {
	PerGPUHourly    *float64
	GPUCount        *float64
	NodeTotalHourly *float64
}

// GPUPriceTable is one cluster's per-node GPU prices. Withheld, when set,
// applies to every node and Nodes is empty. Tables are shared between
// callers, so Nodes is read-only.
type GPUPriceTable struct {
	Withheld     IdleGPURateReason
	Currency     string
	Nodes        map[string]GPUNodePrice
	ClusterScope *ClusterScope
}

// WithheldGPUPrices is a table with no prices for reason.
func WithheldGPUPrices(reason IdleGPURateReason, currency string) GPUPriceTable {
	return GPUPriceTable{Withheld: reason, Currency: currency}
}

// ForCaller drops the prices for a caller who can't list Nodes: with one
// quiet GPU in a namespace, its rate would reveal the node's unit price.
func (t GPUPriceTable) ForCaller(canListNodes bool) GPUPriceTable {
	if canListNodes || t.Withheld != "" {
		return t
	}
	return GPUPriceTable{Withheld: IdleGPUPriceAccessDenied, Currency: t.Currency, ClusterScope: t.ClusterScope}
}

// IdleGPU is one GPU the efficiency advisory judged. NodePhysicalGPUs is the
// Node's exact, provable physical GPU count (accelerators.NodePhysicalGPUCount
// with exact and provable both true), 0 when it isn't.
type IdleGPU struct {
	Node             string
	Fired            bool
	Sharing          accelerators.SharingMode
	UIDVerified      bool
	NodePhysicalGPUs int64
}

// IdleGPURate is one GPU's hourly price, or why there is none.
type IdleGPURate struct {
	HourlyRate *float64          `json:"idleGpuHourlyRate"`
	Withheld   IdleGPURateReason `json:"idleGpuHourlyRateWithheld,omitempty"`
	Basis      string            `json:"basis"`
	Currency   string            `json:"currency"`
}

// PriceIdleGPU prices one GPU the advisory found compute-quiet at its node's
// per-GPU rate, applied once and never divided by the node's GPU count. A
// price is given only when the GPU is a whole physical GPU held by one
// verified Pod, OpenCost's GPU count matches the Node's, and the node's GPUs
// at that rate fit within the node's total price.
func PriceIdleGPU(gpu IdleGPU, prices GPUPriceTable) IdleGPURate {
	rate, reason := priceIdleGPU(gpu, prices)
	out := IdleGPURate{Withheld: reason, Basis: IdleGPURateBasis, Currency: prices.Currency}
	if reason == "" {
		out.HourlyRate = &rate
	}
	return out
}

func priceIdleGPU(gpu IdleGPU, prices GPUPriceTable) (float64, IdleGPURateReason) {
	switch {
	case !gpu.Fired:
		return 0, IdleGPUNotFiring
	case gpu.Sharing != accelerators.SharingExclusive:
		return 0, IdleGPUShared
	case !gpu.UIDVerified:
		return 0, IdleGPUAttributionIncomplete
	case prices.Withheld != "":
		return 0, prices.Withheld
	}
	p := prices.Nodes[gpu.Node]
	rate, ok := positive(p.PerGPUHourly)
	if !ok {
		return 0, IdleGPUNoPrice
	}
	count, ok := positive(p.GPUCount)
	if !ok {
		return 0, IdleGPUNoGPUCount
	}
	if gpu.NodePhysicalGPUs <= 0 || count != float64(gpu.NodePhysicalGPUs) {
		return 0, IdleGPUCountMismatch
	}
	total := finite(p.NodeTotalHourly)
	if total == nil {
		return 0, IdleGPUNoNodeTotal
	}
	if rate*count > *total+gpuPriceBoundEpsilon {
		return 0, IdleGPUPriceExceedsNode
	}
	return rate, ""
}

func finite(v *float64) *float64 {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
		return nil
	}
	return v
}

func positive(v *float64) (float64, bool) {
	if v = finite(v); v == nil || *v <= 0 {
		return 0, false
	}
	return *v, true
}

// IdleGPUSummary totals the compute-quiet GPUs' prices. The subtotal covers
// PricedGPUs of QuietGPUs only, so it is never a complete total while any is
// withheld; it is null when none is priced.
type IdleGPUSummary struct {
	QuietGPUs            int                       `json:"quietGpus"`
	PricedGPUs           int                       `json:"pricedGpus"`
	PricedHourlySubtotal *float64                  `json:"pricedHourlySubtotal"`
	Currency             string                    `json:"currency"`
	WithheldByReason     map[IdleGPURateReason]int `json:"withheldByReason"`
	Basis                string                    `json:"basis"`
}

// PriceIdleGPUs prices each GPU (distinct GPUs, one entry each) and sums
// them. GPUs whose advisory did not fire are not compute-quiet and stay out
// of the summary.
func PriceIdleGPUs(gpus []IdleGPU, prices GPUPriceTable) ([]IdleGPURate, IdleGPUSummary) {
	rates := make([]IdleGPURate, len(gpus))
	pricedPerNode := map[string]int{}
	for i, gpu := range gpus {
		rates[i] = PriceIdleGPU(gpu, prices)
		if rates[i].HourlyRate != nil {
			pricedPerNode[gpu.Node]++
		}
	}
	summary := IdleGPUSummary{Currency: prices.Currency, Basis: IdleGPURateBasis, WithheldByReason: map[IdleGPURateReason]int{}}
	var subtotal float64
	for i, gpu := range gpus {
		r := &rates[i]
		if r.Withheld == IdleGPUNotFiring {
			continue
		}
		summary.QuietGPUs++
		// Priced GPUs here are distinct physical GPUs on the node, so more of
		// them than OpenCost counts means the inputs disagree with the count.
		if r.HourlyRate != nil && float64(pricedPerNode[gpu.Node]) > *prices.Nodes[gpu.Node].GPUCount {
			r.HourlyRate, r.Withheld = nil, IdleGPUCountMismatch
		}
		if r.HourlyRate == nil {
			summary.WithheldByReason[r.Withheld]++
			continue
		}
		summary.PricedGPUs++
		subtotal += *r.HourlyRate
	}
	if summary.PricedGPUs > 0 {
		summary.PricedHourlySubtotal = &subtotal
	}
	return rates, summary
}

// ComputeGPUPrices reads each node's per-GPU price, GPU count and total price
// from OpenCost's metrics, kept to this cluster by scope. A failed or partial
// answer withholds every price (cost_unavailable), strict scope or not: a
// missing series could hide the one that disagrees.
// All reads evaluate at one instant. Each gauge is read as its maximum and
// minimum per node: series that disagree leave that figure unknown, so
// figures from different records never combine into a row no exporter
// reported.
func ComputeGPUPrices(ctx context.Context, client *prom.Client, scope StoreScope, currency string) GPUPriceTable {
	if client == nil {
		return WithheldGPUPrices(IdleGPUCostUnavailable, currency)
	}
	q := &costQuerier{client: client}
	at := time.Now()
	nodes := map[string]GPUNodePrice{}
	for _, read := range []struct {
		metric string
		field  func(*GPUNodePrice) **float64
	}{
		{MetricNodeGPUHourlyCost, func(p *GPUNodePrice) **float64 { return &p.PerGPUHourly }},
		{MetricNodeGPUCount, func(p *GPUNodePrice) **float64 { return &p.GPUCount }},
		{MetricNodeTotalHourlyCost, func(p *GPUNodePrice) **float64 { return &p.NodeTotalHourly }},
	} {
		var bounds [2]map[string]float64
		for i, agg := range []string{"max", "min"} {
			result, err := q.QueryAt(ctx, nodeGaugeExpr(scope.Filter, agg, read.metric), at)
			if err != nil {
				log.Printf("[opencost] GPU price query failed: %v", err)
				return GPUPriceTable{Withheld: IdleGPUCostUnavailable, Currency: currency, ClusterScope: scope.ClusterScope}
			}
			bounds[i] = lastValuePerLabel(result, nil, "node")
		}
		for node, high := range bounds[0] {
			p := nodes[node]
			if low, ok := bounds[1][node]; ok && low == high {
				*read.field(&p) = &high
			}
			nodes[node] = p
		}
	}
	if q.incomplete {
		return GPUPriceTable{Withheld: IdleGPUCostUnavailable, Currency: currency, ClusterScope: scope.ClusterScope}
	}
	return GPUPriceTable{Currency: currency, Nodes: nodes, ClusterScope: scope.ClusterScope}
}
