package opencost

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The summary's CPU, memory, idle, unused-request and unallocated figures are
// pinned byte for byte on two fixtures: one without GPUs, where unallocated
// is measured, and one on GPU nodes, where it stays unknown.
func TestCostSummaryOutputGolden(t *testing.T) {
	usage := []scriptedCase{
		{contains: "container_cpu_allocation", body: vectorBody(map[string]float64{"checkout": 2.0, "payments": 1.0})},
		{contains: "container_memory_allocation_bytes", body: vectorBody(map[string]float64{"checkout": 3.0, "payments": 0.5})},
		{contains: "container_cpu_usage_seconds_total", body: vectorBody(map[string]float64{"checkout": 0.8, "payments": 0.6})},
		{contains: "container_memory_working_set_bytes", body: vectorBody(map[string]float64{"checkout": 1.2, "payments": 0.25})},
		{contains: unsizedPersistentVolumeExpr(nil), body: vectorBody(nil)},
		{contains: "pv_hourly_cost", body: vectorBody(map[string]float64{"checkout": 0.05})},
		{contains: "node_total_hourly_cost", body: scalarBody(8.0)},
	}
	fixtures := []struct {
		name  string
		cases []scriptedCase
	}{
		{"no-gpus", append(append([]scriptedCase{}, usage...), scriptedCase{contains: "node_gpu_count", body: scalarBody(0)})},
		{"gpu-nodes", append(append([]scriptedCase{}, usage...), scriptedCase{contains: "node_gpu_count", body: scalarBody(20)})},
	}
	got := map[string]*CostSummary{}
	for _, f := range fixtures {
		got[f.name] = ComputeCostSummaryFromProm(context.Background(), scriptedProm(t, f.cases), SummaryOptions{Currency: "USD"})
	}
	out, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	out = append(out, '\n')
	path := filepath.Join("testdata", "cost_summary_golden.json")
	if os.Getenv("RADAR_UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, out, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != string(want) {
		t.Fatalf("cost summary output changed\n got:\n%s\nwant:\n%s", out, want)
	}
}
