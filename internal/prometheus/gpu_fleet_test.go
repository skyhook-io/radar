package prometheus

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

func fmtPercent(p *float64) string {
	if p == nil {
		return "-"
	}
	return strconv.FormatFloat(*p, 'f', 1, 64)
}

func fmtBytes(p *int64) string {
	if p == nil {
		return "-"
	}
	return strconv.FormatInt(*p, 10)
}

func fmtInt(p *int) string {
	if p == nil {
		return "-"
	}
	return strconv.Itoa(*p)
}

// The fleet read is the cluster read under Radar's identity; its projections
// over the demo fixture give each case the cell the UI shows.
func TestGPUFleetProjectionsOverDemoFixture(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	st, nodes, pods := loadGPUDemoFixture(t, now)
	objs := make([]runtime.Object, 0, len(nodes)+len(pods))
	for _, n := range nodes {
		objs = append(objs, n)
	}
	for _, p := range pods {
		objs = append(objs, p)
	}
	cache := initGPUCache(t, objs...)
	deps := gpuDeps{q: st.querier(t, now), resolve: singleClusterScopeResolver(), cache: cache}
	opts := gpuTelemetryOptions{now: now, canReadNode: true, canReadPod: podReadableInCache(cache, nil)}
	resp, err := collectGPUTelemetry(context.Background(), deps, GPUTarget{Scope: GPUTargetScopeCluster}, opts)
	if err != nil || resp.Status != GPUTelemetryAvailable {
		t.Fatalf("fleet read: %v %s", err, resp.Status)
	}
	const w = "radar-gpu-metrics-demo-worker"
	const mib = 1 << 20

	got := map[string]string{}
	for _, n := range GPUFleetNodes(resp, nodes) {
		got[n.Node+" "+string(n.Unit)] = fmt.Sprintf("%s %s/%d compute %s over %d fb %s/%s", n.Sharing, fmtInt(n.ExpectedDevices), n.Devices,
			fmtPercent(n.ComputeMeanPercent), n.ComputeDevices, fmtBytes(n.FBUsedBytes), fmtBytes(n.FBTotalBytes))
	}
	want := map[string]string{
		// GPU 3's reading is stale, so the instant read has 3 of the 4 GPUs.
		w + " physical_gpu": fmt.Sprintf("exclusive 4/3 compute 41.7 over 3 fb %d/%d", int64(64424509440+17179869184+524288000),
			int64(64424509440+21096300544+17179869184+68340940800+524288000+84996521984)),
		w + "2 physical_gpu":         fmt.Sprintf("time_sliced 1/1 compute 57.0 over 1 fb %d/%d", 9216*mib, (9216+13812)*mib),
		w + "3 mig_compute_instance": fmt.Sprintf("mig -/1 compute 35.0 over 1 fb %d/%d", 2147483648, 2147483648+2952790016),
		w + "4 physical_gpu":         fmt.Sprintf("hami 1/1 compute 24.0 over 1 fb %d/%d", 4000*mib, (4000+19028)*mib),
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("node %s:\n got  %q\n want %q", k, got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("node entries %v, want exactly %d (worker5 has no exporter, so no entry)", got, len(want))
	}

	// A caller's Node list bounds the node projection.
	if only := GPUFleetNodes(resp, nodes[:1]); len(only) != 1 || only[0].Node != w {
		t.Errorf("projection over one Node: %+v", only)
	}

	view := NewGPUFleetPodView(resp)
	podCell := func(p *corev1.Pod) string {
		attributed, shared := view.For(p.Namespace, p.Name, p.UID, p.CreationTimestamp.Time)
		switch r := SummarizeGPUWorkloadReadings(attributed); {
		case r != nil:
			return fmt.Sprintf("%s %s compute %s", r.Unit, r.Provenance, fmtPercent(r.ComputeMeanPercent))
		case len(shared) > 0:
			d := SummarizeGPUDevices(shared)
			return fmt.Sprintf("shared device compute %s", fmtPercent(d.ComputeMeanPercent))
		}
		return "none"
	}
	wantPods := map[string]string{
		"train-uid":   "physical_gpu uid_verified compute 83.0",
		"infer-name":  "physical_gpu pod_label_only compute 42.0",
		"idle-zero":   "physical_gpu pod_label_only compute 0.0", // measured 0%, not missing
		"ts-a":        "shared device compute 57.0",
		"ts-b":        "shared device compute 57.0",
		"mig-slice":   "mig_compute_instance pod_label_only compute 35.0",
		"hami-vgpu":   "shared device compute 24.0",
		"no-exporter": "none",
	}
	for _, p := range pods {
		if g := podCell(p); g != wantPods[p.Name] {
			t.Errorf("pod %s: got %q, want %q", p.Name, g, wantPods[p.Name])
		}
	}

	// A recreated Pod of the same name does not inherit its predecessor's reading.
	for _, p := range pods {
		if p.Name == "train-uid" {
			if attributed, _ := view.For(p.Namespace, p.Name, "uid-other", p.CreationTimestamp.Time); len(attributed) != 0 {
				t.Errorf("a different UID must not match train-uid's reading: %+v", attributed)
			}
		}
		// Without a UID, a reading taken before the Pod existed is a predecessor's.
		if p.Name == "infer-name" {
			if attributed, _ := view.For(p.Namespace, p.Name, p.UID, now.Add(time.Minute)); len(attributed) != 0 {
				t.Errorf("a name-matched reading older than the Pod must not match: %+v", attributed)
			}
		}
	}

	// An unavailable read projects to nothing, never to zeros.
	empty := GPUTelemetryResponse{Status: GPUTelemetryNoDCGMSeries, Devices: resp.Devices}
	if n := GPUFleetNodes(empty, nodes); len(n) != 0 {
		t.Errorf("no_dcgm_series projected node entries: %+v", n)
	}
	if a, s := NewGPUFleetPodView(empty).For("radar-gpu-demo", "train-uid", "uid-train-uid", time.Time{}); a != nil || s != nil {
		t.Errorf("no_dcgm_series projected pod readings")
	}
}

func TestGPUFleetNodesKeepsMIGProfilesApart(t *testing.T) {
	pct := func(v float64) *float64 { return &v }
	node := &corev1.Node{}
	node.Name = "mig-node"
	resp := GPUTelemetryResponse{Status: GPUTelemetryAvailable, Devices: []GPUDeviceTelemetry{
		{Node: "mig-node", MIGInstanceID: "1", MIGComputeInstanceID: "0", MIGProfile: "1g.5gb", Fresh: true, ComputePercent: pct(10)},
		{Node: "mig-node", MIGInstanceID: "2", MIGComputeInstanceID: "0", MIGProfile: "3g.20gb", Fresh: true, ComputePercent: pct(90)},
		// The partitioned card's parent row kept compute its slices lack.
		{Node: "mig-node", UUID: "GPU-P", Fresh: true, ComputePercent: pct(55)},
		{Node: "mig-node", UUID: "GPU-P", MIGInstanceID: "3", MIGComputeInstanceID: "0", MIGProfile: "1g.5gb", Fresh: true},
	}}
	got := GPUFleetNodes(resp, []*corev1.Node{node})
	for _, n := range got {
		if n.Unit == GPUMeasurementUnitPhysicalGPU {
			t.Errorf("a partitioned card's parent row must not read as an unpartitioned GPU: %+v", n)
		}
	}
	if len(got) != 2 || got[0].MIGProfile != "1g.5gb" || got[0].Devices != 2 || *got[0].ComputeMeanPercent != 10 || got[1].MIGProfile != "3g.20gb" || *got[1].ComputeMeanPercent != 90 {
		t.Errorf("want one entry per MIG profile, got %+v", got)
	}
}

func TestGPUFleetNodesDropsPartitionedParentWithoutUUID(t *testing.T) {
	pct := func(v float64) *float64 { return &v }
	node := &corev1.Node{}
	node.Name = "mixed"
	resp := GPUTelemetryResponse{Status: GPUTelemetryAvailable, Devices: []GPUDeviceTelemetry{
		{Node: "mixed", GPU: "0", Fresh: true, ComputePercent: pct(70)},
		{Node: "mixed", GPU: "1", Fresh: true, ComputePercent: pct(55)},
		{Node: "mixed", GPU: "1", MIGInstanceID: "1", MIGProfile: "1g.5gb", Fresh: true, ComputePercent: pct(20)},
	}}
	for _, n := range GPUFleetNodes(resp, []*corev1.Node{node}) {
		if n.Unit == GPUMeasurementUnitPhysicalGPU && (n.Devices != 1 || *n.ComputeMeanPercent != 70) {
			t.Errorf("want only the unpartitioned GPU in the whole-GPU entry, got %+v", n)
		}
	}
}

func TestSummarizeGPUWorkloadReadingsCountsOtherUnits(t *testing.T) {
	pct := func(v float64) *float64 { return &v }
	r := SummarizeGPUWorkloadReadings([]GPUDeviceTelemetry{
		{Node: "a", UUID: "GPU-A", Fresh: true, ComputePercent: pct(0), Provenance: GPUProvenanceUIDVerified},
		{Node: "b", UUID: "GPU-B", MIGInstanceID: "1", MIGProfile: "1g.5gb", Fresh: true, ComputePercent: pct(90), Provenance: GPUProvenanceUIDVerified},
	})
	if r.Unit != GPUMeasurementUnitPhysicalGPU || r.Devices != 1 || r.OtherUnitDevices != 1 {
		t.Errorf("want the physical GPU summarized and the MIG slice counted as left out, got %+v", r)
	}
}

func TestSummarizeGPUReadingsSkipsStaleAndMissing(t *testing.T) {
	pct := func(v float64) *float64 { return &v }
	b := func(v int64) *int64 { return &v }
	s := summarizeGPUReadings([]GPUDeviceTelemetry{
		{Fresh: true, ComputePercent: pct(40), FBUsedBytes: b(10), FBTotalBytes: b(100)},
		{Fresh: false, ComputePercent: pct(100), FBUsedBytes: b(90), FBTotalBytes: b(100)},
		{Fresh: true, FBUsedBytes: b(5)},
	})
	if s.Devices != 3 || s.ComputeDevices != 1 || *s.ComputeMeanPercent != 40 || s.MemoryDevices != 1 || *s.FBUsedBytes != 10 || *s.FBTotalBytes != 100 {
		t.Errorf("got %+v", s)
	}
	none := summarizeGPUReadings([]GPUDeviceTelemetry{{Fresh: false}})
	if none.ComputeMeanPercent != nil || none.FBUsedBytes != nil {
		t.Errorf("no fresh reading must leave the mean and memory absent, got %+v", none)
	}
}

func TestSummarizeGPUReadingsAveragesOnlyThePreferredComputeFamily(t *testing.T) {
	pct := func(v float64) *float64 { return &v }
	devices := []GPUDeviceTelemetry{
		{Node: "a", UUID: "GPU-A", Fresh: true, ComputePercent: pct(30), ComputeMetricFamily: GPUMetricGREngineActive, Provenance: GPUProvenanceUIDVerified},
		{Node: "b", UUID: "GPU-B", Fresh: true, ComputePercent: pct(100), ComputeMetricFamily: GPUMetricDevGPUUtil, Provenance: GPUProvenanceUIDVerified},
	}
	r := SummarizeGPUWorkloadReadings(devices)
	if r.ComputeDevices != 1 || *r.ComputeMeanPercent != 30 || r.ComputeOtherFamilyDevices != 1 || r.Devices != 2 {
		t.Errorf("want only the graphics-engine reading averaged and the other counted apart, got %+v", r.GPUReadingSummary)
	}
	same := summarizeGPUReadings([]GPUDeviceTelemetry{
		{Fresh: true, ComputePercent: pct(20), ComputeMetricFamily: GPUMetricDevGPUUtil},
		{Fresh: true, ComputePercent: pct(40), ComputeMetricFamily: GPUMetricDevGPUUtil},
	})
	if same.ComputeDevices != 2 || *same.ComputeMeanPercent != 30 || same.ComputeOtherFamilyDevices != 0 {
		t.Errorf("one family: want both averaged, got %+v", same)
	}
}

func TestGPUFleetMemoSharesOneCollection(t *testing.T) {
	var m gpuFleetMemo
	key := gpuFleetKey{generation: 1}
	var calls atomic.Int32
	release := make(chan struct{})
	collect := func(ctx context.Context) (GPUTelemetryResponse, error) {
		calls.Add(1)
		<-release
		if ctx.Err() != nil {
			return GPUTelemetryResponse{}, ctx.Err()
		}
		return GPUTelemetryResponse{Status: GPUTelemetryAvailable}, nil
	}

	// The first caller gives up; the collection it started still serves the others.
	firstCtx, cancelFirst := context.WithCancel(context.Background())
	firstDone := make(chan error, 1)
	go func() {
		_, err := m.get(firstCtx, key, collect)
		firstDone <- err
	}()
	for calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	var wg sync.WaitGroup
	results := make([]GPUTelemetryResponse, 5)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], _ = m.get(context.Background(), key, collect)
		}()
	}
	cancelFirst()
	if err := <-firstDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled caller: %v", err)
	}
	time.Sleep(10 * time.Millisecond)
	close(release)
	wg.Wait()
	for _, r := range results {
		if r.Status != GPUTelemetryAvailable {
			t.Fatalf("waiting caller got %q", r.Status)
		}
	}
	if _, err := m.get(context.Background(), key, collect); err != nil || calls.Load() != 1 {
		t.Fatalf("memo hit: err %v, collections %d, want 1", err, calls.Load())
	}

	// A changed connection key never reuses the previous answer.
	if _, err := m.get(context.Background(), gpuFleetKey{generation: 2}, collect); err != nil || calls.Load() != 2 {
		t.Fatalf("new key: err %v, collections %d, want 2", err, calls.Load())
	}

	// Errors are not memoized.
	failing := func(context.Context) (GPUTelemetryResponse, error) {
		calls.Add(1)
		return GPUTelemetryResponse{}, ErrGPUConnectionChanged
	}
	k3 := gpuFleetKey{generation: 3}
	m.get(context.Background(), k3, failing)
	m.get(context.Background(), k3, failing)
	if calls.Load() != 4 {
		t.Fatalf("errors must not be memoized: collections %d, want 4", calls.Load())
	}
}
