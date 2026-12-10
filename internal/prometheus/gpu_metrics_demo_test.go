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
	collect := func(t *testing.T, target GPUTarget, opts gpuTelemetryOptions) GPUTelemetryResponse {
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
	pod := func(t *testing.T, name string) GPUTelemetryResponse {
		t.Helper()
		p := podsByName[name]
		if p == nil {
			t.Fatalf("Pod %s is not in pods.yaml", name)
		}
		scope := PodScopeFromPods("Pod", p.Namespace, p.Name, []*corev1.Pod{p}, 1)
		return collect(t, GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Pod", Namespace: p.Namespace, Name: p.Name}, gpuTelemetryOptions{podScope: &scope})
	}
	num := func(p *float64) string {
		if p == nil {
			return "-"
		}
		return strconv.FormatFloat(*p, 'g', 4, 64)
	}
	bytes := func(p *int64) string {
		if p == nil {
			return "-"
		}
		return strconv.FormatInt(*p, 10)
	}
	const w = "radar-gpu-metrics-demo-worker"
	const mib = 1 << 20

	cluster := collect(t, GPUTarget{Scope: GPUTargetScopeCluster}, gpuTelemetryOptions{})
	if cluster.Status != GPUTelemetryAvailable || cluster.Schema != GPUSchemaMixed || len(cluster.Devices) != 6 {
		t.Errorf("cluster: %s %s %d devices, want available mixed 6", cluster.Status, cluster.Schema, len(cluster.Devices))
	}

	// Compute is the preferred family's reading; framebuffer is used/free/total
	// in bytes, legacy MiB converted.
	cases := []struct{ pod, want string }{
		{"train-uid", fmt.Sprintf("openmetrics exclusive uid_verified pod 83 gr_engine_util_ratio fb %d/%d/%d", 64424509440, 21096300544, 64424509440+21096300544)},
		{"infer-name", fmt.Sprintf("openmetrics exclusive pod_label_only pod 42 gr_engine_util_ratio fb %d/%d/%d", 17179869184, 68340940800, 17179869184+68340940800)},
		{"idle-zero", fmt.Sprintf("openmetrics exclusive pod_label_only pod 0 gr_engine_util_ratio fb %d/%d/%d", 524288000, 84996521984, 524288000+84996521984)},
		{"ts-a", fmt.Sprintf("legacy time_sliced device_only device 57 gr_engine_active fb %d/%d/%d", 9216*mib, 13812*mib, (9216+13812)*mib)},
		{"ts-b", fmt.Sprintf("legacy time_sliced device_only device 57 gr_engine_active fb %d/%d/%d", 9216*mib, 13812*mib, (9216+13812)*mib)},
		{"mig-slice", fmt.Sprintf("openmetrics mig pod_label_only pod 35 gr_engine_util_ratio fb %d/%d/%d", 2147483648, 2952790016, 2147483648+2952790016)},
		{"hami-vgpu", fmt.Sprintf("legacy hami device_only device 24 gr_engine_active fb %d/%d/%d", 4000*mib, 19028*mib, (4000+19028)*mib)},
	}
	for _, c := range cases {
		t.Run(c.pod, func(t *testing.T) {
			r := pod(t, c.pod)
			if r.Status != GPUTelemetryAvailable || len(r.Devices) != 1 {
				t.Fatalf("got %s with %d devices, want available with 1", r.Status, len(r.Devices))
			}
			d := r.Devices[0]
			got := fmt.Sprintf("%s %s %s %s %s %s fb %s/%s/%s", r.Schema, d.Sharing, d.Provenance, d.ReadingScope,
				num(d.ComputePercent), d.ComputeMetricFamily, bytes(d.FBUsedBytes), bytes(d.FBFreeBytes), bytes(d.FBTotalBytes))
			if got != c.want {
				t.Errorf("got  %q\nwant %q", got, c.want)
			}
			if !d.Fresh {
				t.Errorf("reading is not fresh (age %vs)", d.SampleAgeSeconds)
			}
			switch c.pod {
			case "train-uid":
				if d.Pod == nil || d.Pod.UID != "uid-train-uid" {
					t.Errorf("pod %+v, want UID uid-train-uid", d.Pod)
				}
			case "ts-a", "ts-b":
				var co []string
				for _, ref := range d.CoResidentPods {
					co = append(co, ref.Name)
				}
				if strings.Join(co, ",") != "ts-a,ts-b" || d.Pod != nil {
					t.Errorf("coResident %v pod %+v, want ts-a,ts-b and no Pod", co, d.Pod)
				}
			case "mig-slice":
				if d.MIGProfile != "1g.5gb" || d.MIGInstanceID != "9" {
					t.Errorf("profile %q instance %q", d.MIGProfile, d.MIGInstanceID)
				}
			}
		})
	}
	if r := pod(t, "no-exporter"); r.Status != GPUTelemetryNoSeriesForTarget || len(r.Devices) != 0 {
		t.Errorf("Pod no-exporter: %s with %d devices, want no_series_for_target with 0", r.Status, len(r.Devices))
	}

	if r := collect(t, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: w + "5"}, gpuTelemetryOptions{}); r.Status != GPUTelemetryNoSeriesForTarget {
		t.Errorf("node %s5 (no exporter): %s", w, r.Status)
	}

	gpus := func(r GPUTelemetryResponse) map[string]GPUDeviceTelemetry {
		out := map[string]GPUDeviceTelemetry{}
		for _, d := range r.Devices {
			out[d.GPU] = d
		}
		return out
	}
	instant := gpus(collect(t, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: w}, gpuTelemetryOptions{}))
	if _, ok := instant["3"]; ok || len(instant) != 3 {
		t.Errorf("node %s instant: want GPUs 0-2 without the stale GPU 3, got %d devices", w, len(instant))
	}
	ranged := gpus(collect(t, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: w}, gpuTelemetryOptions{
		useRange: true, rangeName: "1h", start: now.Add(-time.Hour), end: now, step: time.Minute,
	}))
	if d, ok := ranged["3"]; !ok || d.Fresh || d.Provenance != GPUProvenanceDeviceOnly || d.SampleAgeSeconds < 600 {
		t.Errorf("node %s range=1h: want GPU 3 stale and unassigned, got %+v (present %v)", w, d, ok)
	}
	if d := ranged["0"]; !d.Fresh {
		t.Errorf("node %s range=1h: GPU 0 should be fresh", w)
	}
}
