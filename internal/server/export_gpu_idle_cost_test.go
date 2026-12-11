package server

import (
	"testing"

	pkgopencost "github.com/skyhook-io/radar/pkg/opencost"
)

// SeedGPUIdleCostCluster seeds the fleet advisory fixture cluster for tests
// outside the package.
func SeedGPUIdleCostCluster(t *testing.T) { seedGPUAdvisoryCluster(t) }

// SetGPUIdleCostInputs replaces the fleet read and the price read with the
// advisory fixture and prices.
func (s *Server) SetGPUIdleCostInputs(prices pkgopencost.GPUPriceTable) {
	withFleet(s, gpuAdvisoryFleetFixture(), nil)
	withPrices(s, prices)
}

// GPUPriceFixture prices the named nodes at 2.5 per GPU.
func GPUPriceFixture(nodes ...string) pkgopencost.GPUPriceTable { return gpuPriceFixture(nodes...) }
