package prometheus

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"github.com/skyhook-io/radar/pkg/prom"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
)

// The fixture is the one scripts/gpu-metrics-demo.sh serves to Prometheus on
// kind; this test runs the engine over the same text and cluster shape.
const gpuDemoDir = "testdata/gpu_metrics_demo"

type gpuDemoSample struct {
	labels map[string]string
	value  float64
	ts     int64 // 0: scraped continuously
}

type gpuDemoStore struct {
	samples []gpuDemoSample
}

var (
	gpuDemoSelectorRE = regexp.MustCompile(`^([A-Za-z_:][A-Za-z0-9_:]*)\{(.*)\}$`)
	gpuDemoMatcherRE  = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)(=~|!~|!=|=)"((?:[^"\\]|\\.)*)"`)
)

const gpuDemoPromLookback = 5 * time.Minute

// visibleAt mirrors Prometheus' default lookback: a continuously scraped
// series is always visible, an explicitly timestamped one only for five
// minutes after its sample.
func (s gpuDemoSample) visibleAt(t int64) bool {
	return s.ts == 0 || (s.ts <= t && t <= s.ts+int64(gpuDemoPromLookback.Seconds()))
}

func (st gpuDemoStore) selectSeries(t *testing.T, query string) []gpuDemoSample {
	t.Helper()
	query = strings.TrimSuffix(strings.TrimPrefix(query, "("), ")")
	seen := map[string]bool{}
	var out []gpuDemoSample
	for _, part := range strings.Split(query, " or ") {
		m := gpuDemoSelectorRE.FindStringSubmatch(strings.TrimSpace(part))
		if m == nil {
			t.Fatalf("unsupported query part %q", part)
		}
		type matcher struct {
			label, op, value string
			re               *regexp.Regexp
		}
		var matchers []matcher
		for _, mm := range gpuDemoMatcherRE.FindAllStringSubmatch(m[2], -1) {
			v, err := strconv.Unquote(`"` + mm[3] + `"`)
			if err != nil {
				t.Fatalf("unquote %q: %v", mm[3], err)
			}
			mt := matcher{label: mm[1], op: mm[2], value: v}
			if mt.op == "=~" || mt.op == "!~" {
				mt.re = regexp.MustCompile("^(?:" + v + ")$")
			}
			matchers = append(matchers, mt)
		}
	sample:
		for _, s := range st.samples {
			if s.labels["__name__"] != m[1] {
				continue
			}
			for _, mt := range matchers {
				got := s.labels[mt.label]
				ok := map[string]bool{"=": got == mt.value, "!=": got != mt.value}[mt.op]
				if mt.re != nil {
					ok = mt.re.MatchString(got) == (mt.op == "=~")
				}
				if !ok {
					continue sample
				}
			}
			key := fmt.Sprint(s.labels)
			if !seen[key] {
				seen[key] = true
				out = append(out, s)
			}
		}
	}
	return out
}

func gpuDemoSeries(s gpuDemoSample, points []prom.DataPoint) prom.Series {
	lbls := make(map[string]string, len(s.labels))
	for k, v := range s.labels {
		if k != "__name__" {
			lbls[k] = v
		}
	}
	return prom.Series{Labels: lbls, DataPoints: points}
}

func (st gpuDemoStore) querier(t *testing.T, now time.Time) *fakeGPUQuerier {
	return &fakeGPUQuerier{
		onInstant: func(query string) (*prom.QueryResult, error) {
			if strings.Contains(query, dcgmPresenceTagLabel) {
				var present []string
				for _, spec := range dcgmMetrics {
					for _, s := range st.selectSeries(t, spec.name+"{}") {
						if s.visibleAt(now.Unix()) {
							present = append(present, spec.name)
							break
						}
					}
				}
				return gpuPresenceResult(present...), nil
			}
			res := &prom.QueryResult{ResultType: "vector"}
			for _, s := range st.selectSeries(t, query) {
				if s.visibleAt(now.Unix()) {
					res.Series = append(res.Series, gpuDemoSeries(s, []prom.DataPoint{{Timestamp: now.Unix(), Value: s.value}}))
				}
			}
			return res, nil
		},
		onRange: func(query string, start, end time.Time, step time.Duration) (*prom.QueryResult, error) {
			res := &prom.QueryResult{ResultType: "matrix"}
			for _, s := range st.selectSeries(t, query) {
				var pts []prom.DataPoint
				for ts := start; !ts.After(end); ts = ts.Add(step) {
					if s.visibleAt(ts.Unix()) {
						pts = append(pts, prom.DataPoint{Timestamp: ts.Unix(), Value: s.value})
					}
				}
				if len(pts) > 0 {
					res.Series = append(res.Series, gpuDemoSeries(s, pts))
				}
			}
			return res, nil
		},
	}
}

func loadGPUDemoFixture(t *testing.T, now time.Time) (gpuDemoStore, []*corev1.Node, []*corev1.Pod) {
	t.Helper()
	var shapes []struct {
		Node        string            `json:"node"`
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
		Capacity    map[string]string `json:"capacity"`
	}
	raw, err := os.ReadFile(filepath.Join(gpuDemoDir, "nodes.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &shapes); err != nil {
		t.Fatal(err)
	}
	var nodes []*corev1.Node
	for _, sh := range shapes {
		capList := corev1.ResourceList{}
		for k, v := range sh.Capacity {
			capList[corev1.ResourceName(k)] = resource.MustParse(v)
		}
		nodes = append(nodes, &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: sh.Node, Labels: sh.Labels, Annotations: sh.Annotations},
			Status:     corev1.NodeStatus{Capacity: capList, Allocatable: capList},
		})
	}

	raw, err = os.ReadFile(filepath.Join(gpuDemoDir, "pods.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var pods []*corev1.Pod
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		obj, _, err := scheme.Codecs.UniversalDeserializer().Decode([]byte(doc), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		pod, ok := obj.(*corev1.Pod)
		if !ok {
			continue
		}
		pod.UID = types.UID("uid-" + pod.Name)
		pod.Spec.NodeName = pod.Spec.NodeSelector["kubernetes.io/hostname"]
		pod.CreationTimestamp = metav1.NewTime(now.Add(-time.Hour))
		pod.Status.Phase = corev1.PodRunning
		pods = append(pods, pod)
	}

	var st gpuDemoStore
	staleMS := now.Add(-20 * time.Minute).UnixMilli()
	for _, job := range []string{"dcgm-v4", "dcgm-legacy"} {
		raw, err := os.ReadFile(filepath.Join(gpuDemoDir, job+".prom"))
		if err != nil {
			t.Fatal(err)
		}
		text := strings.ReplaceAll(string(raw), "__STALE_TS_MS__", strconv.FormatInt(staleMS, 10))
		text = regexp.MustCompile(`__UID_([a-z0-9-]+)__`).ReplaceAllString(text, "uid-$1")
		parser := expfmt.NewTextParser(model.LegacyValidation)
		families, err := parser.TextToMetricFamilies(strings.NewReader(text))
		if err != nil {
			t.Fatalf("%s: %v", job, err)
		}
		for name, fam := range families {
			for _, m := range fam.GetMetric() {
				lbls := map[string]string{"__name__": name, "job": job, "instance": "dcgm-fixture.monitoring.svc:9400"}
				for _, lp := range m.GetLabel() {
					lbls[lp.GetName()] = lp.GetValue()
				}
				st.samples = append(st.samples, gpuDemoSample{labels: lbls, value: m.GetGauge().GetValue(), ts: m.GetTimestampMs() / 1000})
			}
		}
	}
	return st, nodes, pods
}

func TestGPUMetricsDemoFixture(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	st, nodes, pods := loadGPUDemoFixture(t, now)
	objs := make([]runtime.Object, 0, len(nodes)+len(pods))
	podsByName := map[string]*corev1.Pod{}
	for _, n := range nodes {
		objs = append(objs, n)
	}
	for _, p := range pods {
		objs = append(objs, p)
		podsByName[p.Name] = p
	}
	cache := initGPUCache(t, objs...)
	deps := gpuDeps{q: st.querier(t, now), resolve: singleClusterScopeResolver(), cache: cache}
	allow := func(string) bool { return true }
	collect := func(target GPUTarget, opts gpuTelemetryOptions) GPUTelemetryResponse {
		t.Helper()
		opts.now = now
		opts.canReadNode = true
		opts.canReadPod = allow
		resp, err := collectGPUTelemetry(context.Background(), deps, target, opts)
		if err != nil {
			t.Fatalf("%+v: %v", target, err)
		}
		return resp
	}
	pod := func(name string) GPUTelemetryResponse {
		t.Helper()
		p := podsByName[name]
		scope := PodScopeFromPods("Pod", p.Namespace, p.Name, []*corev1.Pod{p}, 1)
		return collect(GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Pod", Namespace: p.Namespace, Name: p.Name}, gpuTelemetryOptions{podScope: &scope})
	}
	summary := func(r GPUTelemetryResponse) string {
		if r.Status != GPUTelemetryAvailable || len(r.Devices) != 1 {
			return fmt.Sprintf("%s with %d devices", r.Status, len(r.Devices))
		}
		d := r.Devices[0]
		return fmt.Sprintf("%s %s %s %s", r.Status, d.SharingMode, d.Provenance, d.ReadingScope)
	}
	const w = "radar-gpu-metrics-demo-worker"

	cluster := collect(GPUTarget{Scope: GPUTargetScopeCluster}, gpuTelemetryOptions{})
	if cluster.Status != GPUTelemetryAvailable || cluster.Schema != GPUSchemaMixed || cluster.LogicalDeviceCount != 6 {
		t.Errorf("cluster: %s %s %d devices, want available mixed 6", cluster.Status, cluster.Schema, cluster.LogicalDeviceCount)
	}

	cases := []struct{ pod, want string }{
		{"train-uid", "available exclusive uid_verified pod"},
		{"infer-name", "available exclusive name_matched pod"},
		{"idle-zero", "available exclusive name_matched pod"},
		{"ts-a", "available time_sliced device_only device"},
		{"ts-b", "available time_sliced device_only device"},
		{"mig-slice", "available mig name_matched pod"},
		{"hami-vgpu", "available hami device_only device"},
		{"no-exporter", "no_series_for_target with 0 devices"},
	}
	responses := map[string]GPUTelemetryResponse{}
	for _, c := range cases {
		responses[c.pod] = pod(c.pod)
		if got := summary(responses[c.pod]); got != c.want {
			t.Errorf("Pod %s: got %q, want %q", c.pod, got, c.want)
		}
	}
	if r := responses["train-uid"]; r.Schema != GPUSchemaV410 || r.Devices[0].Pod == nil || r.Devices[0].Pod.UID != "uid-train-uid" {
		t.Errorf("train-uid: schema %s, pod %+v", r.Schema, r.Devices[0].Pod)
	}
	if d := responses["idle-zero"].Devices[0]; d.ComputePercent == nil || *d.ComputePercent != 0 || !d.Fresh {
		t.Errorf("idle-zero: want a fresh measured 0%%, got compute %v fresh %v", d.ComputePercent, d.Fresh)
	}
	for _, name := range []string{"ts-a", "ts-b"} {
		r := responses[name]
		d := r.Devices[0]
		var co []string
		for _, ref := range d.CoResidentPods {
			co = append(co, ref.Name)
		}
		if r.Schema != GPUSchemaLegacy || d.ComputePercent == nil || *d.ComputePercent != 57 || strings.Join(co, ",") != "ts-a,ts-b" || d.Pod != nil {
			t.Errorf("%s: schema %s compute %v coResident %v pod %+v", name, r.Schema, d.ComputePercent, co, d.Pod)
		}
	}
	if d := responses["mig-slice"].Devices[0]; d.MIGProfile != "1g.5gb" || d.MIGInstanceID != "9" {
		t.Errorf("mig-slice: profile %q instance %q", d.MIGProfile, d.MIGInstanceID)
	}

	if r := collect(GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: w + "5"}, gpuTelemetryOptions{}); r.Status != GPUTelemetryNoSeriesForTarget {
		t.Errorf("node %s5 (no exporter): %s", w, r.Status)
	}

	gpus := func(r GPUTelemetryResponse) map[string]GPUDeviceTelemetry {
		out := map[string]GPUDeviceTelemetry{}
		for _, d := range r.Devices {
			out[d.GPU] = d
		}
		return out
	}
	instant := gpus(collect(GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: w}, gpuTelemetryOptions{}))
	if _, ok := instant["3"]; ok || len(instant) != 3 {
		t.Errorf("node %s instant: want GPUs 0-2 without the stale GPU 3, got %d devices", w, len(instant))
	}
	ranged := gpus(collect(GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: w}, gpuTelemetryOptions{
		useRange: true, rangeName: "1h", start: now.Add(-time.Hour), end: now, step: time.Minute,
	}))
	if d, ok := ranged["3"]; !ok || d.Fresh || d.Provenance != GPUProvenanceDeviceOnly || d.SampleAgeSeconds < 600 {
		t.Errorf("node %s range=1h: want GPU 3 stale and unassigned, got %+v (present %v)", w, d, ok)
	}
	if d := ranged["0"]; !d.Fresh {
		t.Errorf("node %s range=1h: GPU 0 should be fresh", w)
	}
}
