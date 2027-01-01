package k8s

import (
	"context"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"

	capacitymodel "github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

const (
	TopMetricsKindPods      = "pods"
	TopMetricsKindNodes     = "nodes"
	TopMetricsKindWorkloads = "workloads"
	TopMetricsSortCPU       = "cpu"
	TopMetricsSortMemory    = "memory"
	DefaultTopMetricsLimit  = 20
	MaxTopMetricsLimit      = 100
)

type TopMetricsOptions struct {
	Kind      string
	Namespace string
	Sort      string
	Limit     int
	// AllPodsVisible says the caller may read every Pod. Without it, or while
	// Radar's own Pod store is loading or covers only some namespaces, node rows
	// omit podCount rather than report other people's Pods or an undercount.
	AllPodsVisible bool
	PodScope       *TopPodScope
}

// A non-nil scope with no Pods must never fall back to the namespace ranking.
type TopPodScope struct {
	Owner TopOwnerInfo
	Pods  []*corev1.Pod
}

func TopPodsForWorkload(ctx context.Context, cache *ResourceCache, namespace string, owner TopOwnerInfo) (*TopPodScope, error) {
	pods, err := WorkloadPods(ctx, cache, owner.Kind, namespace, owner.Name)
	if err != nil {
		return nil, err
	}
	return &TopPodScope{Owner: owner, Pods: slices.DeleteFunc(pods, isTerminalPod)}, nil
}

type TopMetricsResponse struct {
	Kind             string               `json:"kind"`
	Sort             string               `json:"sort"`
	Namespace        string               `json:"namespace,omitempty"`
	MetricsAvailable bool                 `json:"metricsAvailable"`
	UsageFreshness   *UsageFreshness      `json:"usageFreshness,omitempty"`
	Reason           string               `json:"reason,omitempty"`
	Items            []TopMetricsItem     `json:"items,omitempty"`
	Workloads        []TopWorkloadMetrics `json:"workloads,omitempty"`
	// WorkloadCoverage qualifies the ranking before the limit is applied.
	WorkloadCoverage string `json:"workloadCoverage,omitempty"`
	// SkippedNoMetrics counts whole resources (including workloads) omitted because
	// metrics-server has no sample for them yet (new pods, Pending pods,
	// scrape gap). Distinguishes "no top consumers" from "we have no
	// metrics data" so callers can surface a useful hint instead of
	// listing inventory pods with zero usage.
	SkippedNoMetrics int `json:"skippedNoMetrics,omitempty"`
	OmittedByLimit   int `json:"-"`
}

type TopMetricsItem struct {
	Kind                string        `json:"kind"`
	Namespace           string        `json:"namespace,omitempty"`
	Name                string        `json:"name"`
	CPU                 int64         `json:"cpu"`
	CPUMilli            int64         `json:"cpuMilli"`
	Memory              int64         `json:"memory"`
	MemoryMi            int64         `json:"memoryMi"`
	CPURequest          int64         `json:"cpuRequest,omitempty"`
	CPURequestMilli     int64         `json:"cpuRequestMilli,omitempty"`
	CPULimit            int64         `json:"cpuLimit,omitempty"`
	CPULimitMilli       int64         `json:"cpuLimitMilli,omitempty"`
	MemoryRequest       int64         `json:"memoryRequest,omitempty"`
	MemoryRequestMi     int64         `json:"memoryRequestMi,omitempty"`
	MemoryLimit         int64         `json:"memoryLimit,omitempty"`
	MemoryLimitMi       int64         `json:"memoryLimitMi,omitempty"`
	CPUAllocatable      int64         `json:"cpuAllocatable,omitempty"`
	CPUAllocatableMilli int64         `json:"cpuAllocatableMilli,omitempty"`
	MemoryAllocatable   int64         `json:"memoryAllocatable,omitempty"`
	MemoryAllocatableMi int64         `json:"memoryAllocatableMi,omitempty"`
	PodCount            *int          `json:"podCount,omitempty"` // nil: not every Pod is readable
	Ready               string        `json:"ready,omitempty"`
	Status              string        `json:"status,omitempty"`
	Restarts            int32         `json:"restarts,omitempty"`
	Node                string        `json:"node,omitempty"`
	Owner               *TopOwnerInfo `json:"owner,omitempty"`

	timing k8score.MetricsTiming
}

type TopWorkloadMetrics struct {
	// Group is omitted for built-in controllers.
	Group     string `json:"group,omitempty"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// Pods, ReadyPods and the totals below cover sampled Pods only.
	Pods int `json:"pods"`
	// VisiblePods counts nonterminal members when some lack a sample.
	VisiblePods     int   `json:"visiblePods,omitempty"`
	ReadyPods       int   `json:"readyPods"`
	CPU             int64 `json:"cpu"`
	CPUMilli        int64 `json:"cpuMilli"`
	Memory          int64 `json:"memory"`
	MemoryMi        int64 `json:"memoryMi"`
	CPURequest      int64 `json:"cpuRequest,omitempty"`
	CPURequestMilli int64 `json:"cpuRequestMilli,omitempty"`
	CPULimit        int64 `json:"cpuLimit,omitempty"`
	CPULimitMilli   int64 `json:"cpuLimitMilli,omitempty"`
	MemoryRequest   int64 `json:"memoryRequest,omitempty"`
	MemoryRequestMi int64 `json:"memoryRequestMi,omitempty"`
	MemoryLimit     int64 `json:"memoryLimit,omitempty"`
	MemoryLimitMi   int64 `json:"memoryLimitMi,omitempty"`
	Restarts        int32 `json:"restarts,omitempty"`

	timing k8score.MetricsTiming
}

type TopOwnerInfo struct {
	Group string `json:"group,omitempty"`
	Kind  string `json:"kind"`
	Name  string `json:"name"`
}

func NormalizeTopMetricsOptions(opts TopMetricsOptions) TopMetricsOptions {
	opts.Kind = strings.ToLower(strings.TrimSpace(opts.Kind))
	switch opts.Kind {
	case "", "pod", TopMetricsKindPods:
		opts.Kind = TopMetricsKindPods
	case "node", TopMetricsKindNodes:
		opts.Kind = TopMetricsKindNodes
	case "workload", TopMetricsKindWorkloads:
		opts.Kind = TopMetricsKindWorkloads
	}
	opts.Sort = strings.ToLower(strings.TrimSpace(opts.Sort))
	if opts.Sort != TopMetricsSortMemory {
		opts.Sort = TopMetricsSortCPU
	}
	if opts.Limit <= 0 {
		opts.Limit = DefaultTopMetricsLimit
	}
	if opts.Limit > MaxTopMetricsLimit {
		opts.Limit = MaxTopMetricsLimit
	}
	return opts
}

func BuildTopMetrics(conn *Connection, opts TopMetricsOptions) TopMetricsResponse {
	opts = NormalizeTopMetricsOptions(opts)
	resp := TopMetricsResponse{
		Kind:      opts.Kind,
		Sort:      opts.Sort,
		Namespace: opts.Namespace,
	}
	if opts.PodScope != nil && len(opts.PodScope.Pods) == 0 {
		resp.Reason = "no nonterminal Pods with confirmed workload ownership"
		return resp
	}
	store := conn.MetricsHistory()
	if store == nil {
		resp.Reason = "metrics history is not initialized"
		return resp
	}
	cache := conn.ResourceCache()

	var poll k8score.MetricsPollStatus
	switch opts.Kind {
	case TopMetricsKindNodes:
		metrics, status := store.NodeMetricsSnapshot()
		poll = status
		resp.Items, resp.SkippedNoMetrics = buildTopNodeItems(metrics, cache, opts.AllPodsVisible && cache != nil && cache.IsKindReady(k8score.Pods) && cache.KindNamespaces(k8score.Pods) == nil)
	case TopMetricsKindWorkloads, TopMetricsKindPods:
		metricsMap, status := podMetricsMap(store, opts.Namespace)
		poll = status
		if opts.Kind == TopMetricsKindWorkloads {
			buildTopWorkloadItems(metricsMap, cache, &resp)
		} else if opts.PodScope != nil {
			resp.Items, resp.SkippedNoMetrics = sampledPodItems(metricsMap, cache, opts.PodScope.Pods, &opts.PodScope.Owner)
		} else {
			resp.Items, resp.SkippedNoMetrics = buildTopPodItems(metricsMap, cache, opts.Namespace)
		}
	default:
		resp.Reason = "unsupported kind"
		return resp
	}
	resp.MetricsAvailable = hasTopMetrics(resp)
	if !resp.MetricsAvailable && resp.Reason == "" {
		resp.Reason = "no metrics samples available"
	}
	sortAndLimitTopMetrics(&resp, opts.Sort, opts.Limit)
	var timing k8score.MetricsTiming
	for _, item := range resp.Items {
		timing.Include(item.timing)
	}
	for _, item := range resp.Workloads {
		timing.Include(item.timing)
	}
	resp.UsageFreshness = SummarizeUsageTiming(poll, timing, time.Now())
	return resp
}

func hasTopMetrics(resp TopMetricsResponse) bool {
	// buildTopPodItems / buildTopNodeItems now filter out resources
	// without a metrics-server sample (rows with no metricsMap entry are
	// reported via SkippedNoMetrics rather than included as zero-usage
	// inventory). After that filter, presence in Items/Workloads itself
	// is the signal that metrics-server delivered data — zero CPU+memory
	// rows now mean "real measurement of an idle workload," not "no data."
	// Checking CPU/Memory>0 here would incorrectly mark idle-but-scraped
	// clusters as having no metrics.
	return len(resp.Items) > 0 || len(resp.Workloads) > 0
}

func podMetricsMap(store *MetricsHistoryStore, namespace string) (map[string]TopPodMetrics, k8score.MetricsPollStatus) {
	metrics, poll := store.PodMetricsSnapshot(namespace)
	metricsMap := make(map[string]TopPodMetrics, len(metrics))
	for _, m := range metrics {
		metricsMap[m.Namespace+"/"+m.Name] = m
	}
	return metricsMap, poll
}

func buildTopPodItems(metricsMap map[string]TopPodMetrics, cache *ResourceCache, namespace string) (items []TopMetricsItem, skippedNoMetrics int) {
	if cache == nil || cache.Pods() == nil {
		// Metrics-only path: every emitted row came from a metricsMap entry,
		// so nothing was skipped by definition.
		out := make([]TopMetricsItem, 0, len(metricsMap))
		for _, m := range metricsMap {
			out = append(out, topPodMetricsOnly(m))
		}
		return out, 0
	}

	var pods []*corev1.Pod
	var err error
	if namespace != "" {
		pods, err = cache.Pods().Pods(namespace).List(labels.Everything())
	} else {
		pods, err = cache.Pods().List(labels.Everything())
	}
	if err != nil {
		// Fall back to metrics-only rows on transient list errors —
		// mirrors the cache.Pods()==nil branch above so a brief apiserver
		// hiccup doesn't blank top_resources when usage samples are present.
		out := make([]TopMetricsItem, 0, len(metricsMap))
		for _, m := range metricsMap {
			out = append(out, topPodMetricsOnly(m))
		}
		return out, 0
	}

	return sampledPodItems(metricsMap, cache, pods, nil)
}

func sampledPodItems(metricsMap map[string]TopPodMetrics, cache *ResourceCache, pods []*corev1.Pod, workload *TopOwnerInfo) (items []TopMetricsItem, skippedNoMetrics int) {
	// Only emit pods that have a metricsMap entry — "no entry" means
	// metrics-server hasn't scraped this pod (new pod, Pending/Failed,
	// scrape gap) and is distinct from "has entry, usage is 0" (rare
	// genuinely-idle pod, real data). Filling slots with no-data pods
	// would make agents read inventory as top consumers.
	items = make([]TopMetricsItem, 0, len(pods))
	for _, pod := range pods {
		m, ok := metricsMap[pod.Namespace+"/"+pod.Name]
		if !ok {
			skippedNoMetrics++
			continue
		}
		owner := workload
		if owner == nil {
			owner = topOwnerForPodResolved(cache, pod)
		}
		entry := topPodFromObject(pod, owner)
		applyPodUsage(&entry, m)
		items = append(items, entry)
	}
	return items, skippedNoMetrics
}

func buildTopNodeItems(metrics []TopNodeMetrics, cache *ResourceCache, allPods bool) (items []TopMetricsItem, skippedNoMetrics int) {
	metricsMap := map[string]TopNodeMetrics{}
	for _, m := range metrics {
		metricsMap[m.Name] = m
	}
	podCounts := map[string]int{}
	if allPods {
		podCounts = nodePodCounts(cache)
	}

	if cache == nil || cache.Nodes() == nil {
		out := make([]TopMetricsItem, 0, len(metricsMap))
		for _, m := range metricsMap {
			out = append(out, topNodeMetricsOnly(m))
		}
		return out, 0
	}

	nodes, err := cache.Nodes().List(labels.Everything())
	if err != nil {
		// Mirror cache.Nodes()==nil above — fall back to metrics-only rows
		// so a transient list error doesn't blank the response when usage
		// samples are available from metrics-server.
		out := make([]TopMetricsItem, 0, len(metricsMap))
		for _, m := range metricsMap {
			out = append(out, topNodeMetricsOnly(m))
		}
		return out, 0
	}
	// Same rule as buildTopPodItems: only emit nodes with a metricsMap
	// entry. Node metrics are normally more reliably present than pods,
	// but the same "no data ≠ idle" semantics apply.
	items = make([]TopMetricsItem, 0, len(nodes))
	for _, node := range nodes {
		m, ok := metricsMap[node.Name]
		if !ok {
			skippedNoMetrics++
			continue
		}
		entry := TopMetricsItem{
			Kind:   "Node",
			Name:   node.Name,
			Status: nodeReadyStatus(node),
		}
		if allPods {
			count := podCounts[node.Name]
			entry.PodCount = &count
		}
		entry.timing = m.Timing
		entry.CPU = m.CPU
		entry.CPUMilli = nanoToMilli(m.CPU)
		entry.Memory = m.Memory
		entry.MemoryMi = bytesToMi(m.Memory)
		if cpu := node.Status.Allocatable[corev1.ResourceCPU]; !cpu.IsZero() {
			entry.CPUAllocatable = cpu.MilliValue() * 1000000
			entry.CPUAllocatableMilli = cpu.MilliValue()
		}
		if mem := node.Status.Allocatable[corev1.ResourceMemory]; !mem.IsZero() {
			entry.MemoryAllocatable = mem.Value()
			entry.MemoryAllocatableMi = bytesToMi(mem.Value())
		}
		items = append(items, entry)
	}
	return items, skippedNoMetrics
}

func buildTopWorkloadItems(metricsMap map[string]TopPodMetrics, cache *ResourceCache, resp *TopMetricsResponse) {
	var namespaces []string
	if resp.Namespace != "" {
		namespaces = []string{resp.Namespace}
	}
	var pods []*corev1.Pod
	var ok bool
	if cache != nil && cache.ResourceCache != nil {
		pods, ok = ReadablePods(cache, namespaces)
	}
	if !ok {
		resp.Reason = "Pod inventory unavailable for workload ranking"
		return
	}
	var split bool
	workloads := map[resourceid.Ref]*TopWorkloadMetrics{}
	for _, pod := range pods {
		if isTerminalPod(pod) {
			continue
		}
		key, resolved := metricsWorkloadOwner(cache, pod)
		if key.Kind == "" {
			continue
		}
		split = split || !resolved
		wl := workloads[key]
		if wl == nil {
			wl = &TopWorkloadMetrics{Kind: key.Kind, Namespace: key.Namespace, Name: key.Name}
			if key.Group != resourceid.GroupForBuiltinKind(key.Kind) {
				wl.Group = key.Group
			}
			workloads[key] = wl
		}
		wl.VisiblePods++
		m, sampled := metricsMap[pod.Namespace+"/"+pod.Name]
		if !sampled {
			continue
		}
		wl.timing.Include(m.Timing)
		wl.Pods++
		if isPodReadyForProblem(pod) {
			wl.ReadyPods++
		}
		wl.CPU += m.CPU
		wl.Memory += m.Memory
		totals := SumRunningContainerResources(pod)
		wl.CPURequest += totals.CPURequest
		wl.CPULimit += totals.CPULimit
		wl.MemoryRequest += totals.MemoryRequest
		wl.MemoryLimit += totals.MemoryLimit
		wl.Restarts += podRestartCount(pod)
	}
	for _, wl := range workloads {
		if wl.Pods == 0 {
			resp.SkippedNoMetrics++
			continue
		}
		if wl.VisiblePods == wl.Pods {
			wl.VisiblePods = 0
		} else {
			resp.WorkloadCoverage = "Some workloads have partial samples. Only sampled Pods count toward readiness, restarts, totals and ranking."
		}
		wl.CPUMilli = nanoToMilli(wl.CPU)
		wl.MemoryMi = bytesToMi(wl.Memory)
		wl.CPURequestMilli = nanoToMilli(wl.CPURequest)
		wl.CPULimitMilli = nanoToMilli(wl.CPULimit)
		wl.MemoryRequestMi = bytesToMi(wl.MemoryRequest)
		wl.MemoryLimitMi = bytesToMi(wl.MemoryLimit)
		resp.Workloads = append(resp.Workloads, *wl)
	}
	if split {
		resp.WorkloadCoverage = strings.TrimSpace(resp.WorkloadCoverage + " Some Jobs or ReplicaSets could not be resolved. A workload may span several rows.")
	}
	if len(workloads) == 0 {
		resp.Reason = "no visible nonterminal Pods with a controller"
	}
}

// Keep the observed controller if its parent can't be established.
// Guessing a Deployment from a ReplicaSet name can invent missing members.
func metricsWorkloadOwner(cache *ResourceCache, pod *corev1.Pod) (ref resourceid.Ref, resolved bool) {
	owner := controllerOwnerRef(pod.OwnerReferences)
	if owner == nil {
		return resourceid.Ref{}, true
	}
	ref = resourceid.NewRef(resourceid.GroupFromAPIVersion(owner.APIVersion), owner.Kind, pod.Namespace, owner.Name)
	var resource string
	switch {
	case ref.Group == "apps" && ref.Kind == "ReplicaSet":
		resource = k8score.ReplicaSets
	case ref.Group == "batch" && ref.Kind == "Job":
		resource = k8score.Jobs
	default:
		return ref, true
	}
	obj, found, readable := cache.ReadableObject(resource, ref.Namespace, ref.Name)
	parent, ok := obj.(metav1.Object)
	if !readable || !found || !ok || !ControllerMatchesIdentity(owner, ref.Kind, parent.GetName(), ref.Group, parent.GetUID()) {
		return ref, false
	}
	if group, kind, name := controllerTopOwner(parent.GetOwnerReferences()); kind != "" {
		return resourceid.NewRef(group, kind, ref.Namespace, name), true
	}
	return ref, true
}

func sortAndLimitTopMetrics(resp *TopMetricsResponse, sortBy string, limit int) {
	sort.SliceStable(resp.Items, func(i, j int) bool {
		if sortBy == TopMetricsSortMemory {
			if resp.Items[i].Memory != resp.Items[j].Memory {
				return resp.Items[i].Memory > resp.Items[j].Memory
			}
		} else if resp.Items[i].CPU != resp.Items[j].CPU {
			return resp.Items[i].CPU > resp.Items[j].CPU
		}
		return resp.Items[i].Namespace+"/"+resp.Items[i].Name < resp.Items[j].Namespace+"/"+resp.Items[j].Name
	})
	sort.SliceStable(resp.Workloads, func(i, j int) bool {
		if sortBy == TopMetricsSortMemory {
			if resp.Workloads[i].Memory != resp.Workloads[j].Memory {
				return resp.Workloads[i].Memory > resp.Workloads[j].Memory
			}
		} else if resp.Workloads[i].CPU != resp.Workloads[j].CPU {
			return resp.Workloads[i].CPU > resp.Workloads[j].CPU
		}
		a := resp.Workloads[i].Namespace + "/" + resp.Workloads[i].Kind + "/" + resp.Workloads[i].Name
		b := resp.Workloads[j].Namespace + "/" + resp.Workloads[j].Kind + "/" + resp.Workloads[j].Name
		if a == b {
			return resp.Workloads[i].Group < resp.Workloads[j].Group
		}
		return a < b
	})
	ranked := len(resp.Items) + len(resp.Workloads)
	if limit > 0 {
		if len(resp.Items) > limit {
			resp.Items = resp.Items[:limit]
		}
		if len(resp.Workloads) > limit {
			resp.Workloads = resp.Workloads[:limit]
		}
	}
	resp.OmittedByLimit = ranked - len(resp.Items) - len(resp.Workloads)
}

func topPodMetricsOnly(m TopPodMetrics) TopMetricsItem {
	item := TopMetricsItem{
		Kind:      "Pod",
		Namespace: m.Namespace,
		Name:      m.Name,
	}
	applyPodUsage(&item, m)
	return item
}

func topNodeMetricsOnly(m TopNodeMetrics) TopMetricsItem {
	return TopMetricsItem{
		timing:   m.Timing,
		Kind:     "Node",
		Name:     m.Name,
		CPU:      m.CPU,
		CPUMilli: nanoToMilli(m.CPU),
		Memory:   m.Memory,
		MemoryMi: bytesToMi(m.Memory),
		Status:   "Unknown",
	}
}

func topPodFromObject(pod *corev1.Pod, owner *TopOwnerInfo) TopMetricsItem {
	item := TopMetricsItem{
		Kind:      "Pod",
		Namespace: pod.Namespace,
		Name:      pod.Name,
		Ready:     podReadyString(pod),
		Status:    string(pod.Status.Phase),
		Restarts:  podRestartCount(pod),
		Node:      pod.Spec.NodeName,
		Owner:     owner,
	}
	totals := SumRunningContainerResources(pod)
	item.CPURequest = totals.CPURequest
	item.CPULimit = totals.CPULimit
	item.MemoryRequest = totals.MemoryRequest
	item.MemoryLimit = totals.MemoryLimit
	item.CPURequestMilli = nanoToMilli(item.CPURequest)
	item.CPULimitMilli = nanoToMilli(item.CPULimit)
	item.MemoryRequestMi = bytesToMi(item.MemoryRequest)
	item.MemoryLimitMi = bytesToMi(item.MemoryLimit)
	return item
}

// PodResourceTotals holds request/limit sums over a pod's running containers.
// CPU values are nanocores, memory values are bytes.
type PodResourceTotals struct {
	CPURequest    int64
	CPULimit      int64
	MemoryRequest int64
	MemoryLimit   int64
}

// isNativeSidecar reports whether an init container is a native sidecar — one
// whose restartPolicy is Always, so it runs for the pod's whole lifetime and
// holds its resource reservation the same way a regular container does.
func isNativeSidecar(c *corev1.Container) bool {
	return c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways
}

func addContainerResources(t *PodResourceTotals, c *corev1.Container) {
	if req, ok := c.Resources.Requests[corev1.ResourceCPU]; ok {
		t.CPURequest += req.MilliValue() * 1000000
	}
	if lim, ok := c.Resources.Limits[corev1.ResourceCPU]; ok {
		t.CPULimit += lim.MilliValue() * 1000000
	}
	if req, ok := c.Resources.Requests[corev1.ResourceMemory]; ok {
		t.MemoryRequest += req.Value()
	}
	if lim, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
		t.MemoryLimit += lim.Value()
	}
}

// SumRunningContainerResources sums resource requests and limits over the union
// of a pod's regular containers and native sidecars. Regular init containers
// are excluded — they don't hold a reservation for the pod's whole lifetime.
// Pod usage can also include temporary containers while they are measured.
//
// A pod-level budget (spec.resources, PodLevelResources) replaces the container
// sum for each CPU/memory value it sets. It is overlaid per value rather than
// taken from resourcehelper.PodRequests, which also folds in max(init
// containers) and would shift the steady-state totals of every pod.
func SumRunningContainerResources(pod *corev1.Pod) PodResourceTotals {
	var t PodResourceTotals
	for i := range pod.Spec.Containers {
		addContainerResources(&t, &pod.Spec.Containers[i])
	}
	for i := range pod.Spec.InitContainers {
		if isNativeSidecar(&pod.Spec.InitContainers[i]) {
			addContainerResources(&t, &pod.Spec.InitContainers[i])
		}
	}
	if pr := pod.Spec.Resources; pr != nil {
		if q, ok := pr.Requests[corev1.ResourceCPU]; ok {
			t.CPURequest = q.MilliValue() * 1000000
		}
		if q, ok := pr.Limits[corev1.ResourceCPU]; ok {
			t.CPULimit = q.MilliValue() * 1000000
		}
		if q, ok := pr.Requests[corev1.ResourceMemory]; ok {
			t.MemoryRequest = q.Value()
		}
		if q, ok := pr.Limits[corev1.ResourceMemory]; ok {
			t.MemoryLimit = q.Value()
		}
	}
	return t
}

// BuildPodContainerMetrics builds per-container resource metrics for a pod's
// running containers (regular + native sidecars), merging spec requests/limits
// with observed usage keyed by name. Temporary containers can contribute
// to the Pod total but have no row in this breakdown of long-running containers.
// Returns nil when the pod has a single running container
// and no pod-level budget — callers fall back to the pod-level sums. With a
// budget those sums are the pod's, not the container's, so the row is kept.
func BuildPodContainerMetrics(pod *corev1.Pod, usage map[string]ContainerResourceMetrics) []ContainerResourceMetrics {
	specs := make(map[string]corev1.ResourceRequirements, len(pod.Spec.Containers)+len(pod.Spec.InitContainers))
	order := make([]string, 0, len(pod.Spec.Containers)+len(pod.Spec.InitContainers))
	runningCount := 0
	add := func(name string, res corev1.ResourceRequirements) {
		if _, seen := specs[name]; !seen {
			order = append(order, name)
		}
		specs[name] = res
		runningCount++
	}
	for i := range pod.Spec.Containers {
		add(pod.Spec.Containers[i].Name, pod.Spec.Containers[i].Resources)
	}
	for i := range pod.Spec.InitContainers {
		if isNativeSidecar(&pod.Spec.InitContainers[i]) {
			add(pod.Spec.InitContainers[i].Name, pod.Spec.InitContainers[i].Resources)
		}
	}
	if runningCount <= 1 && pod.Spec.Resources == nil {
		return nil
	}

	result := make([]ContainerResourceMetrics, 0, len(order))
	for _, name := range order {
		cm := ContainerResourceMetrics{Name: name}
		if u, ok := usage[name]; ok {
			cm.CPU = u.CPU
			cm.Memory = u.Memory
		}
		res := specs[name]
		if req, ok := res.Requests[corev1.ResourceCPU]; ok {
			cm.CPURequest = req.MilliValue() * 1000000
		}
		if lim, ok := res.Limits[corev1.ResourceCPU]; ok {
			cm.CPULimit = lim.MilliValue() * 1000000
		}
		if req, ok := res.Requests[corev1.ResourceMemory]; ok {
			cm.MemoryRequest = req.Value()
		}
		if lim, ok := res.Limits[corev1.ResourceMemory]; ok {
			cm.MemoryLimit = lim.Value()
		}
		result = append(result, cm)
	}
	return result
}

func applyPodUsage(item *TopMetricsItem, m TopPodMetrics) {
	item.timing = m.Timing
	item.CPU = m.CPU
	item.CPUMilli = nanoToMilli(m.CPU)
	item.Memory = m.Memory
	item.MemoryMi = bytesToMi(m.Memory)
}

func nodePodCounts(cache *ResourceCache) map[string]int {
	counts := map[string]int{}
	if cache == nil || cache.Pods() == nil {
		return counts
	}
	pods, err := cache.Pods().List(labels.Everything())
	if err != nil {
		return counts
	}
	for name, node := range capacitymodel.CountScheduledByNode(pods) {
		counts[name] = node.Pods
	}
	return counts
}

func nodeReadyStatus(node *corev1.Node) string {
	for _, cond := range node.Status.Conditions {
		if cond.Type == corev1.NodeReady {
			return string(cond.Status)
		}
	}
	return "Unknown"
}

// topOwnerForPodResolved is the cache-aware owner walk. A pod's controlling
// ReplicaSet is not necessarily owned by a Deployment — Argo Rollouts and other
// CRD controllers create ReplicaSets directly. The pod-only topOwnerForPod
// assumes Deployment for any ReplicaSet, which mislabels those pods as phantom
// Deployments (broken grouping subject + dead deep-link). This resolves the
// ReplicaSet to its OWN controller via cache and reports the real owner
// (Deployment with its true name, an Argo Rollout, a standalone ReplicaSet, …).
// Falls back to the pod-only heuristic when the ReplicaSet isn't cached.
func topOwnerForPodResolved(cache *ResourceCache, pod *corev1.Pod) *TopOwnerInfo {
	ref := controllerOwnerRef(pod.OwnerReferences)
	if ref == nil {
		return nil
	}
	if ref.Kind == "ReplicaSet" && cache != nil {
		if rsl := cache.ReplicaSets(); rsl != nil {
			if rs, err := rsl.ReplicaSets(pod.Namespace).Get(ref.Name); err == nil && rs != nil {
				if owner := controllerOwnerRef(rs.OwnerReferences); owner != nil {
					return &TopOwnerInfo{
						Group: schema.FromAPIVersionAndKind(owner.APIVersion, owner.Kind).Group,
						Kind:  owner.Kind,
						Name:  owner.Name,
					}
				}
				// A ReplicaSet with no controller owner is its own top owner.
				return &TopOwnerInfo{Group: "apps", Kind: "ReplicaSet", Name: ref.Name}
			}
		}
	}
	if ref.Kind == "Job" && cache != nil {
		if jl := cache.Jobs(); jl != nil {
			if job, err := jl.Jobs(pod.Namespace).Get(ref.Name); err == nil && job != nil {
				if owner := controllerOwnerRef(job.OwnerReferences); owner != nil {
					return &TopOwnerInfo{
						Group: schema.FromAPIVersionAndKind(owner.APIVersion, owner.Kind).Group,
						Kind:  owner.Kind,
						Name:  owner.Name,
					}
				}
				return &TopOwnerInfo{Group: "batch", Kind: "Job", Name: ref.Name}
			}
		}
	}
	return topOwnerForPod(pod)
}

func TopOwnerForPod(cache *ResourceCache, pod *corev1.Pod) *TopOwnerInfo {
	if pod == nil {
		return nil
	}
	return topOwnerForPodResolved(cache, pod)
}

// controllerOwnerRef returns the controller=true ownerReference. Non-controller
// ownerRefs are descriptive, not identity, and must not group issues.
func controllerOwnerRef(refs []metav1.OwnerReference) *metav1.OwnerReference {
	for i := range refs {
		if refs[i].Controller != nil && *refs[i].Controller {
			return &refs[i]
		}
	}
	return nil
}

// controllerTopOwner returns the (group, kind, name) of a resource's controller
// owner, or empty strings when it has none (it is its own top owner). Used to
// stamp the owning controller onto workload-level Detections — a failed Job's
// CronJob, a ReplicaSet's Deployment — so their issues roll up to the same
// subject their pods do.
func controllerTopOwner(refs []metav1.OwnerReference) (group, kind, name string) {
	if o := controllerOwnerRef(refs); o != nil {
		return schema.FromAPIVersionAndKind(o.APIVersion, o.Kind).Group, o.Kind, o.Name
	}
	return "", "", ""
}

// workloadControllerOwner resolves a workload object's controller owner from the
// cache by kind+namespace+name (ReplicaSet→Deployment, Job→CronJob). For callers
// that only hold an object reference (e.g. an Event's InvolvedObject) rather than
// the object itself. Returns empty strings when there is no controller owner or
// the object can't be resolved.
func workloadControllerOwner(cache *ResourceCache, kind, namespace, name string) (group, ownerKind, ownerName string) {
	if kind != "ReplicaSet" && kind != "Job" {
		return "", "", ""
	}
	refs, _ := cachedOwnerRefs(cache, kind, namespace, name)
	return controllerTopOwner(refs)
}

// CachedWorkloadTopOwner resolves a ReplicaSet, StatefulSet, DaemonSet or Job
// held in the cache to the workload its pods belong to, the way TopOwnerForPod
// does for a pod: a ReplicaSet or Job to its controller (a Deployment, a
// CronJob) when it has one, anything else to itself. ok is false when the
// object is not in the cache.
func CachedWorkloadTopOwner(cache *ResourceCache, kind, namespace, name string) (*TopOwnerInfo, bool) {
	refs, ok := cachedOwnerRefs(cache, kind, namespace, name)
	if !ok {
		return nil, false
	}
	if kind == "ReplicaSet" || kind == "Job" {
		if group, ownerKind, ownerName := controllerTopOwner(refs); ownerKind != "" {
			return &TopOwnerInfo{Group: group, Kind: ownerKind, Name: ownerName}, true
		}
	}
	group := "apps"
	if kind == "Job" {
		group = "batch"
	}
	return &TopOwnerInfo{Group: group, Kind: kind, Name: name}, true
}

// cachedOwnerRefs returns the owner references of a cached workload object,
// and whether the cache holds it.
func cachedOwnerRefs(cache *ResourceCache, kind, namespace, name string) ([]metav1.OwnerReference, bool) {
	if cache == nil {
		return nil, false
	}
	switch kind {
	case "ReplicaSet":
		if l := cache.ReplicaSets(); l != nil {
			if rs, err := l.ReplicaSets(namespace).Get(name); err == nil && rs != nil {
				return rs.OwnerReferences, true
			}
		}
	case "StatefulSet":
		if l := cache.StatefulSets(); l != nil {
			if ss, err := l.StatefulSets(namespace).Get(name); err == nil && ss != nil {
				return ss.OwnerReferences, true
			}
		}
	case "DaemonSet":
		if l := cache.DaemonSets(); l != nil {
			if ds, err := l.DaemonSets(namespace).Get(name); err == nil && ds != nil {
				return ds.OwnerReferences, true
			}
		}
	case "Job":
		if l := cache.Jobs(); l != nil {
			if job, err := l.Jobs(namespace).Get(name); err == nil && job != nil {
				return job.OwnerReferences, true
			}
		}
	}
	return nil, false
}

func topOwnerForPod(pod *corev1.Pod) *TopOwnerInfo {
	for _, ref := range pod.OwnerReferences {
		if ref.Controller != nil && *ref.Controller {
			if ref.Kind == "ReplicaSet" {
				return &TopOwnerInfo{Group: "apps", Kind: "Deployment", Name: stripReplicaSetHash(ref.Name)}
			}
			return &TopOwnerInfo{Group: schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind).Group, Kind: ref.Kind, Name: ref.Name}
		}
	}
	return nil
}

func stripReplicaSetHash(name string) string {
	idx := strings.LastIndex(name, "-")
	if idx <= 0 {
		return name
	}
	return name[:idx]
}

func podRestartCount(pod *corev1.Pod) int32 {
	var total int32
	for _, c := range pod.Status.ContainerStatuses {
		total += c.RestartCount
	}
	// Init container restarts matter — Init:CrashLoopBackOff pods are
	// exactly the ones an operator wants to see at the top of top_resources,
	// and they have zero restart counts on the main containers. Mirror
	// podTotalRestarts in internal/mcp/tools_diagnose.go.
	for _, c := range pod.Status.InitContainerStatuses {
		total += c.RestartCount
	}
	return total
}

func podReadyString(pod *corev1.Pod) string {
	// Match status entries to spec.Containers by name so that any entries
	// kubelet may surface outside the main-container set (sidecars in
	// initContainerStatuses, ephemerals, etc.) can't push `ready` above
	// `total` and produce nonsense readouts like "2/1".
	specNames := make(map[string]bool, len(pod.Spec.Containers))
	for _, c := range pod.Spec.Containers {
		specNames[c.Name] = true
	}
	total := len(pod.Spec.Containers)
	ready := 0
	for _, c := range pod.Status.ContainerStatuses {
		if specNames[c.Name] && c.Ready {
			ready++
		}
	}
	return strings.Join([]string{strconv.Itoa(ready), strconv.Itoa(total)}, "/")
}

func nanoToMilli(v int64) int64 {
	return v / 1000000
}

func bytesToMi(v int64) int64 {
	return v / (1024 * 1024)
}
