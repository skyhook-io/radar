package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/gpus"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/pkg/accelerators"
)

// The web cells (telemetryCells.test.tsx) run the same vectors.
func TestGPUCellValuesMatchSharedVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/gpu_cell_values.json")
	if err != nil {
		t.Fatal(err)
	}
	type vector[T any] struct {
		Name            string
		Row             T
		Telemetry       json.RawMessage
		Compute, Memory *float64
	}
	var fixture struct {
		Telemetry json.RawMessage
		Devices   []vector[gpus.DeviceRow]
		Workloads []vector[GPUWorkloadRow]
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Devices) == 0 || len(fixture.Workloads) == 0 {
		t.Fatal("no vectors")
	}
	readings := func(override json.RawMessage) *gpuReadingIndex {
		var resp GPUFleetTelemetryResponse
		for _, part := range []json.RawMessage{fixture.Telemetry, override} {
			if len(part) > 0 {
				if err := json.Unmarshal(part, &resp); err != nil {
					t.Fatal(err)
				}
			}
		}
		return newGPUReadingIndex(resp)
	}
	check := func(name, key string, got, want *float64) {
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %s = %s, want %s", name, key, fmtPtr(got), fmtPtr(want))
		}
	}
	for _, v := range fixture.Devices {
		ix := readings(v.Telemetry)
		check(v.Name, gpuSortCompute, ix.device(v.Row, gpuSortCompute), v.Compute)
		check(v.Name, gpuSortMemory, ix.device(v.Row, gpuSortMemory), v.Memory)
	}
	for _, v := range fixture.Workloads {
		ix := readings(v.Telemetry)
		check(v.Name, gpuSortCompute, ix.workload(v.Row, gpuSortCompute), v.Compute)
		check(v.Name, gpuSortMemory, ix.workload(v.Row, gpuSortMemory), v.Memory)
	}
}

func fmtPtr(v *float64) string {
	if v == nil {
		return "none"
	}
	return fmt.Sprint(*v)
}

func valuePtr[T any](v T) *T { return &v }

func podReading(node, ns, pod string, compute *float64, used int64) prometheuspkg.GPUDeviceTelemetry {
	return prometheuspkg.GPUDeviceTelemetry{
		Node: node, GPU: "0", UUID: "GPU-" + node + pod, Sharing: accelerators.SharingExclusive, Fresh: true,
		ReadingScope: prometheuspkg.GPUReadingScopePod, Provenance: prometheuspkg.GPUProvenanceUIDVerified,
		Pod:            &prometheuspkg.GPUPodRef{Namespace: ns, Name: pod, UID: "uid-" + ns + "-" + pod},
		ComputePercent: compute, FBUsedBytes: &used, FBTotalBytes: valuePtr(int64(1000)),
	}
}

// seedGPUSortCluster: two classes of three single-GPU Nodes, one Pod each.
// The default order interleaves the classes, and each class's extreme
// readings are not on the first page of two.
func seedGPUSortCluster(t *testing.T) prometheuspkg.GPUTelemetryResponse {
	t.Helper()
	objs := []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "research"}},
	}
	fleet := prometheuspkg.GPUTelemetryResponse{Status: prometheuspkg.GPUTelemetryAvailable, EvaluatedAt: 1234}
	for _, n := range []struct {
		node, product, ns string
		compute           *float64
		used              int64
	}{
		{"n1", "NVIDIA-L4", "ml", valuePtr(10.0), 500},
		{"n2", "NVIDIA-H100", "ml", valuePtr(0.0), 900},
		{"n3", "NVIDIA-L4", "research", nil, 0},
		{"n4", "NVIDIA-H100", "ml", valuePtr(70.0), 100},
		{"n5", "NVIDIA-L4", "research", valuePtr(95.0), 50},
		{"n6", "NVIDIA-H100", "ml", valuePtr(30.0), 200},
	} {
		node := gpuTestNode(n.node, map[string]string{"nvidia.com/gpu.product": n.product, "nvidia.com/gpu.count": "1", "nvidia.com/gpu.replicas": "1"}, map[string]string{"nvidia.com/gpu": "1"}, true)
		node.Status.Capacity = node.Status.Allocatable
		objs = append(objs, node, gpuTestPod(n.ns, "p-"+n.node, n.node, corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"}, nil))
		if n.compute != nil {
			fleet.Devices = append(fleet.Devices, podReading(n.node, n.ns, "p-"+n.node, n.compute, n.used))
		}
	}
	seedGPUsTestCluster(t, objs, nil)
	return fleet
}

// pagedNames walks every page of two rows as the UI does.
func pagedDevices(t *testing.T, s *Server, query string) []string {
	t.Helper()
	var out []string
	for offset := 0; ; offset += 2 {
		resp := getGPUsJSON[GPUDevicesResponse](t, s.handleGPUsDevices, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/gpus/devices?limit=2&offset=%d%s", offset, query), nil))
		for _, d := range resp.Items {
			out = append(out, d.NodeName)
		}
		if !resp.HasMore {
			if len(out) != resp.Total {
				t.Errorf("%s: %d rows over all pages, total %d", query, len(out), resp.Total)
			}
			return out
		}
	}
}

func pagedWorkloads(t *testing.T, s *Server, query string) []string {
	t.Helper()
	var out []string
	for offset := 0; ; offset += 2 {
		resp := getGPUsJSON[GPUWorkloadsResponse](t, s.handleGPUsWorkloads, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/gpus/workloads?limit=2&offset=%d%s", offset, query), nil))
		for _, w := range resp.Items {
			out = append(out, w.Ref.Name)
		}
		if !resp.HasMore {
			if len(out) != resp.Total {
				t.Errorf("%s: %d rows over all pages, total %d", query, len(out), resp.Total)
			}
			return out
		}
	}
}

func TestGPUsListsSortEveryPageByReading(t *testing.T) {
	stubGPUFleetRead(t, seedGPUSortCluster(t))
	s := newTestServer(t)

	for query, want := range map[string]string{
		"":                             "n1 n2 n3 n4 n5 n6",
		"&sort=compute":                "n5 n1 n3 n4 n6 n2",
		"&sort=compute&dir=desc":       "n5 n1 n3 n4 n6 n2",
		"&sort=compute&dir=asc":        "n1 n5 n3 n2 n6 n4",
		"&sort=memory&dir=desc":        "n1 n5 n3 n2 n6 n4",
		"&sort=memory&dir=asc":         "n5 n1 n3 n4 n6 n2",
		"&sort=compute&dir=desc&q=h10": "n4 n6 n2",
	} {
		if got := strings.Join(pagedDevices(t, s, query), " "); got != want {
			t.Errorf("devices %q: %s, want %s", query, got, want)
		}
	}
	for query, want := range map[string]string{
		"":                                     "p-n1 p-n2 p-n4 p-n6 p-n3 p-n5",
		"&sort=compute&dir=desc":               "p-n5 p-n4 p-n6 p-n1 p-n2 p-n3",
		"&sort=compute&dir=asc":                "p-n2 p-n1 p-n6 p-n4 p-n5 p-n3",
		"&sort=memory&dir=desc":                "p-n2 p-n1 p-n6 p-n4 p-n5 p-n3",
		"&sort=compute&dir=desc&namespaces=ml": "p-n4 p-n6 p-n1 p-n2",
	} {
		if got := strings.Join(pagedWorkloads(t, s, query), " "); got != want {
			t.Errorf("workloads %q: %s, want %s", query, got, want)
		}
	}

	resp := getGPUsJSON[GPUDevicesResponse](t, s.handleGPUsDevices, httptest.NewRequest(http.MethodGet, "/api/gpus/devices?sort=memory&dir=asc", nil))
	if resp.Sort == nil || *resp.Sort != (GPUListSort{Key: "memory", Dir: "asc", EvaluatedAt: 1234}) {
		t.Errorf("applied sort = %+v", resp.Sort)
	}
}

func TestGPUsListsRejectUnknownSort(t *testing.T) {
	stubGPUFleetRead(t, seedGPUSortCluster(t))
	s := newTestServer(t)
	for _, query := range []string{"sort=name", "sort=compute&dir=down"} {
		for path, handler := range map[string]http.HandlerFunc{"devices": s.handleGPUsDevices, "workloads": s.handleGPUsWorkloads} {
			rec := httptest.NewRecorder()
			handler(rec, httptest.NewRequest(http.MethodGet, "/api/gpus/"+path+"?"+query, nil))
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s?%s: status %d, want 400", path, query, rec.Code)
			}
		}
	}
}

func TestGPUsListsKeepDefaultOrderWithoutReadings(t *testing.T) {
	fleet := seedGPUSortCluster(t)
	s := newTestServer(t)
	prevRead, prevWait := gpuFleetTelemetryRead, gpuSortReadWait
	t.Cleanup(func() { gpuFleetTelemetryRead, gpuSortReadWait = prevRead, prevWait })
	gpuSortReadWait = 20 * time.Millisecond

	reads := 0
	for name, read := range map[string]func(context.Context) (prometheuspkg.GPUTelemetryResponse, error){
		"no Prometheus": func(context.Context) (prometheuspkg.GPUTelemetryResponse, error) {
			return prometheuspkg.GPUTelemetryResponse{Status: prometheuspkg.GPUTelemetryPrometheusUnavailable, Devices: fleet.Devices}, nil
		},
		"connection changed": func(context.Context) (prometheuspkg.GPUTelemetryResponse, error) {
			return prometheuspkg.GPUTelemetryResponse{}, prometheuspkg.ErrGPUConnectionChanged
		},
		"closed": func(context.Context) (prometheuspkg.GPUTelemetryResponse, error) {
			return prometheuspkg.GPUTelemetryResponse{}, errors.New("closed")
		},
		"slow": func(ctx context.Context) (prometheuspkg.GPUTelemetryResponse, error) {
			<-ctx.Done()
			return prometheuspkg.GPUTelemetryResponse{}, ctx.Err()
		},
	} {
		gpuFleetTelemetryRead = func(ctx context.Context) (prometheuspkg.GPUTelemetryResponse, error) { reads++; return read(ctx) }
		devices := getGPUsJSON[GPUDevicesResponse](t, s.handleGPUsDevices, httptest.NewRequest(http.MethodGet, "/api/gpus/devices?sort=compute", nil))
		if devices.Sort != nil || devices.Total != 6 || devices.Items[0].NodeName != "n1" || devices.Items[5].NodeName != "n6" {
			t.Errorf("%s: devices sort %+v, %d rows, first %s", name, devices.Sort, devices.Total, devices.Items[0].NodeName)
		}
		workloads := getGPUsJSON[GPUWorkloadsResponse](t, s.handleGPUsWorkloads, httptest.NewRequest(http.MethodGet, "/api/gpus/workloads?sort=compute", nil))
		if workloads.Sort != nil || workloads.Total != 6 || workloads.Items[0].Ref.Name != "p-n1" {
			t.Errorf("%s: workloads sort %+v, %d rows, first %s", name, workloads.Sort, workloads.Total, workloads.Items[0].Ref.Name)
		}
	}
	reads = 0
	getGPUsJSON[GPUDevicesResponse](t, s.handleGPUsDevices, httptest.NewRequest(http.MethodGet, "/api/gpus/devices", nil))
	getGPUsJSON[GPUWorkloadsResponse](t, s.handleGPUsWorkloads, httptest.NewRequest(http.MethodGet, "/api/gpus/workloads", nil))
	if reads != 0 {
		t.Errorf("an unsorted list read telemetry %d times", reads)
	}
}

// Whatever the hidden readings are, a restricted caller gets the same bytes.
func TestGPUsListSortNeverRevealsWithheldReadings(t *testing.T) {
	base := seedGPUSortCluster(t)
	gpu := map[string]string{"nvidia.com/gpu": "1"}
	shared := gpuTestNode("ts", map[string]string{
		"nvidia.com/gpu.product": "NVIDIA-L4-SHARED", "nvidia.com/gpu.count": "1", "nvidia.com/gpu.replicas": "4", "nvidia.com/gpu.sharing-strategy": "time-slicing",
	}, map[string]string{"nvidia.com/gpu": "4"}, true)
	shared.Status.Capacity = shared.Status.Allocatable
	exclusive := func(name string) *corev1.Node {
		n := gpuTestNode(name, map[string]string{"nvidia.com/gpu.product": "NVIDIA-L4", "nvidia.com/gpu.count": "1", "nvidia.com/gpu.replicas": "1"}, gpu, true)
		n.Status.Capacity = n.Status.Allocatable
		return n
	}
	seedGPUsTestCluster(t, []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}}, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "research"}},
		shared, exclusive("n1"), exclusive("n2"), exclusive("n3"),
		gpuTestPod("ml", "a", "n1", corev1.PodRunning, gpu, nil),
		gpuTestPod("ml", "b", "n2", corev1.PodRunning, gpu, nil),
		gpuTestPod("ml", "ts-a", "ts", corev1.PodRunning, gpu, nil),
		gpuTestPod("research", "secret", "n3", corev1.PodRunning, gpu, nil),
		gpuTestPod("research", "ts-b", "ts", corev1.PodRunning, gpu, nil),
	}, nil)
	fleet := func(hidden float64) prometheuspkg.GPUTelemetryResponse {
		sharedReading := prometheuspkg.GPUDeviceTelemetry{
			Node: "ts", GPU: "0", UUID: "GPU-TS", Sharing: accelerators.SharingTimeSliced, Fresh: true,
			ReadingScope: prometheuspkg.GPUReadingScopeDevice, Provenance: prometheuspkg.GPUProvenanceDeviceOnly,
			CoResidentPods: []prometheuspkg.GPUPodRef{{Namespace: "ml", Name: "ts-a", UID: "uid-ml-ts-a"}, {Namespace: "research", Name: "ts-b", UID: "uid-research-ts-b"}},
			ComputePercent: &hidden, FBUsedBytes: valuePtr(int64(hidden)), FBTotalBytes: valuePtr(int64(1000)),
		}
		return prometheuspkg.GPUTelemetryResponse{Status: base.Status, EvaluatedAt: 1, Devices: []prometheuspkg.GPUDeviceTelemetry{
			podReading("n1", "ml", "a", valuePtr(20.0), 20), podReading("n2", "ml", "b", valuePtr(60.0), 60),
			podReading("n3", "research", "secret", &hidden, int64(hidden)), sharedReading,
		}}
	}

	s := newAuthServer(auth.Config{Mode: "proxy"})
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	perms.SetCanI("list", "", "nodes", "", false)
	perms.SetCanI("list", "", "pods", "", false)
	perms.SetCanI("list", "", "pods", "ml", true)
	perms.SetCanI("list", "", "pods", "research", false)
	perms.SetCanI("get", "", "pods", "ml", true)
	s.seedUserPerms("alice", nil, perms)
	none := &auth.UserPermissions{}
	none.SetCanI("list", "", "nodes", "", false)
	for _, ns := range []string{"", "ml", "research"} {
		none.SetCanI("list", "", "pods", ns, false)
	}
	s.seedUserPerms("mallory", nil, none)

	// Everything but the clock: a changed order, name or count would differ.
	devices := func(user, query string) (GPUDevicesResponse, string) {
		resp, body := getGPUsJSONRaw[GPUDevicesResponse](t, s.handleGPUsDevices, requestWithUser(http.MethodGet, "/api/gpus/devices"+query, &auth.User{Username: user}))
		return resp, strings.Replace(string(body), resp.GeneratedAt.Format(time.RFC3339Nano), "", 1)
	}
	workloads := func(user, query string) (GPUWorkloadsResponse, string) {
		resp, body := getGPUsJSONRaw[GPUWorkloadsResponse](t, s.handleGPUsWorkloads, requestWithUser(http.MethodGet, "/api/gpus/workloads"+query, &auth.User{Username: user}))
		return resp, strings.Replace(string(body), resp.GeneratedAt.Format(time.RFC3339Nano), "", 1)
	}
	for _, query := range []string{"?sort=compute", "?sort=compute&dir=asc", "?sort=memory", "?sort=memory&dir=asc"} {
		stubGPUFleetRead(t, fleet(0))
		_, lowDevices := devices("alice", query)
		_, lowWorkloads := workloads("alice", query)
		stubGPUFleetRead(t, fleet(99))
		highDevicesResp, highDevices := devices("alice", query)
		highWorkloadsResp, highWorkloads := workloads("alice", query)
		if lowDevices != highDevices {
			t.Errorf("devices%s depends on a withheld reading:\n%s\n%s", query, lowDevices, highDevices)
		}
		if lowWorkloads != highWorkloads {
			t.Errorf("workloads%s depends on a withheld reading:\n%s\n%s", query, lowWorkloads, highWorkloads)
		}
		if highDevicesResp.Sort != nil {
			t.Errorf("devices%s claims a sort by Node readings the caller cannot see", query)
		}
		names := []string{}
		for _, w := range highWorkloadsResp.Items {
			names = append(names, w.Ref.Name)
		}
		want := []string{"b", "a", "ts-a"}
		if strings.HasSuffix(query, "asc") {
			want = []string{"a", "b", "ts-a"}
		}
		if !slices.Equal(names, want) {
			t.Errorf("workloads%s = %v, want %v", query, names, want)
		}
		for _, hidden := range []string{"secret", "ts-b", "research"} {
			if strings.Contains(highWorkloads+highDevices, hidden) {
				t.Errorf("%s names %q, outside alice's access", query, hidden)
			}
		}
	}

	reads := 0
	gpuFleetTelemetryRead = func(context.Context) (prometheuspkg.GPUTelemetryResponse, error) { reads++; return fleet(50), nil }
	if resp, body := devices("mallory", "?sort=compute"); resp.Sort != nil || resp.Total != 0 {
		t.Errorf("mallory devices: %s", body)
	}
	if resp, body := workloads("mallory", "?sort=compute"); resp.Sort != nil || resp.Total != 0 {
		t.Errorf("mallory workloads: %s", body)
	}
	if reads != 0 {
		t.Errorf("a caller who can list neither Nodes nor Pods triggered %d reads", reads)
	}
}
