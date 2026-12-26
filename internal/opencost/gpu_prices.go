package opencost

import (
	"context"
	"sync"
	"time"

	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/pkg/gpuadvisory"
	pkgopencost "github.com/skyhook-io/radar/pkg/opencost"
)

const (
	gpuPriceMemoTTL = time.Minute
	// gpuPriceScopeLookback covers both Prometheus's 5m implicit lookback and the
	// oldest DCGM scrape the efficiency advisory still accepts (MaxSampleAge +
	// ExpectedSampleInterval), so a conflicting cluster's DCGM series cannot age
	// out of the joined scope probe while the advisory still fires on it.
	gpuPriceScopeLookback = max(costImplicitLookback, gpuadvisory.MaxSampleAge+gpuadvisory.ExpectedSampleInterval)
)

// GPUPrices is this cluster's per-node GPU prices for pricing compute-quiet
// GPUs. Only the Prometheus cost source is read: on the Kubecost lane every
// price is withheld (cost_source_unsupported), and a failed source withholds
// them as cost_unavailable. Answers are kept a minute per metrics connection,
// backend and cost configuration.
func (m *Manager) GPUPrices(ctx context.Context, currency string) pkgopencost.GPUPriceTable {
	if m == nil {
		return pkgopencost.WithheldGPUPrices(pkgopencost.IdleGPUCostUnavailable, currency)
	}
	// Read before selecting, so a reconfiguration during selection leaves the
	// answer unremembered.
	m.mu.RLock()
	costConfig := m.generation
	m.mu.RUnlock()
	connection, err := m.Selected(ctx)
	if err != nil {
		return pkgopencost.WithheldGPUPrices(pkgopencost.IdleGPUCostUnavailable, currency)
	}
	if connection.Source == SourceKubecost {
		return pkgopencost.WithheldGPUPrices(pkgopencost.IdleGPUCostSourceUnsupported, currency)
	}
	client, err := m.MetricsClient()
	if err != nil {
		return pkgopencost.WithheldGPUPrices(pkgopencost.IdleGPUCostUnavailable, currency)
	}
	if _, _, err := client.EnsureConnected(ctx); err != nil {
		return pkgopencost.WithheldGPUPrices(pkgopencost.IdleGPUCostUnavailable, currency)
	}
	p := NewPromCost(client)
	key := gpuPriceKey{
		client: client, discovery: client.DiscoveryGeneration(), backend: client.BackendEpoch(),
		costConfig: costConfig, currency: currency,
	}
	now := time.Now()
	if table, ok := m.gpuPrices.get(key, now, p.storeCurrent); ok {
		return table
	}
	table := p.GPUPrices(ctx, currency)
	if table.Withheld == pkgopencost.IdleGPUCostUnavailable {
		return table
	}
	m.mu.RLock()
	sameConfig := m.generation == key.costConfig
	m.mu.RUnlock()
	if sameConfig && p.storeCurrent() {
		m.gpuPrices.put(key, table, now)
	}
	return table
}

// GPUPrices reads the prices through one joined scope check that includes
// DCGM's compute metrics, so the prices are proven to describe the same
// cluster as the GPU readings they will price: two clusters with the same
// node names would otherwise join.
func (p PromCost) GPUPrices(ctx context.Context, currency string) pkgopencost.GPUPriceTable {
	unavailable := pkgopencost.WithheldGPUPrices(pkgopencost.IdleGPUCostUnavailable, currency)
	if !p.storeCurrent() {
		return unavailable
	}
	cache := p.Client.ResourceCache()
	req := costScopeRequest("cost_gpu_prices", pkgopencost.GPUPriceMetrics(), costSubject{nodes: prometheuspkg.NodeAnchors(cache)}, gpuPriceScopeLookback)
	req.Metrics = append(req.Metrics, prometheuspkg.GPUComputeViewMetrics(cache)...)
	scope, err := prometheuspkg.ResolveChartScope(ctx, p.resolver(), req)
	if err != nil || !p.storeCurrent() {
		return unavailable
	}
	if scope.Withheld {
		table := pkgopencost.WithheldGPUPrices(pkgopencost.IdleGPUPriceScopeUnprovable, currency)
		table.ClusterScope = wireCostScope(scope)
		return table
	}
	table := pkgopencost.ComputeGPUPrices(ctx, p.Store, pkgopencost.StoreScope{Filter: scope.Filter, Strict: true, ClusterScope: wireCostScope(scope)}, currency)
	if !p.storeCurrent() {
		return unavailable
	}
	return table
}

type gpuPriceKey struct {
	client     *prometheuspkg.Client
	discovery  uint64
	backend    uint64
	costConfig uint64
	currency   string
}

type gpuPriceMemo struct {
	mu      sync.Mutex
	key     gpuPriceKey
	table   pkgopencost.GPUPriceTable
	expires time.Time
}

// get serves a remembered answer for key while it is fresh and current says
// the connection it was read on is still the one in use.
func (c *gpuPriceMemo) get(key gpuPriceKey, now time.Time, current func() bool) (pkgopencost.GPUPriceTable, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.key != key || !now.Before(c.expires) || !current() {
		return pkgopencost.GPUPriceTable{}, false
	}
	return c.table, true
}

func (c *gpuPriceMemo) put(key gpuPriceKey, table pkgopencost.GPUPriceTable, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.key, c.table, c.expires = key, table, now.Add(gpuPriceMemoTTL)
}
