package k8score

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

const (
	// MetricsHistorySize is the number of data points to keep (1 hour at 30s intervals).
	MetricsHistorySize = 120
	// MetricsPollInterval is how often to poll the metrics API.
	MetricsPollInterval = 30 * time.Second
)

// MetricsDataPoint represents a single metrics sample.
type MetricsDataPoint struct {
	Timestamp time.Time `json:"timestamp"`
	CPU       int64     `json:"cpu"`    // nanocores
	Memory    int64     `json:"memory"` // bytes
}

// ContainerMetricsHistory holds historical metrics for a container.
type ContainerMetricsHistory struct {
	Name       string             `json:"name"`
	DataPoints []MetricsDataPoint `json:"dataPoints"`
}

// PodMetricsHistory holds historical metrics for a pod.
type PodMetricsHistory struct {
	Namespace                   string                    `json:"namespace"`
	Name                        string                    `json:"name"`
	Containers                  []ContainerMetricsHistory `json:"containers"`
	CollectionError             string                    `json:"collectionError,omitempty"`
	RawCollectionError          string                    `json:"rawCollectionError,omitempty"`
	MetricsUnavailableDiagnosis string                    `json:"metricsUnavailableDiagnosis,omitempty"`
	MetricsUnavailable          bool                      `json:"metricsUnavailable,omitempty"`
}

// NodeMetricsHistory holds historical metrics for a node.
type NodeMetricsHistory struct {
	Name                        string             `json:"name"`
	DataPoints                  []MetricsDataPoint `json:"dataPoints"`
	CollectionError             string             `json:"collectionError,omitempty"`
	RawCollectionError          string             `json:"rawCollectionError,omitempty"`
	MetricsUnavailableDiagnosis string             `json:"metricsUnavailableDiagnosis,omitempty"`
	MetricsUnavailable          bool               `json:"metricsUnavailable,omitempty"`
}

// ContainerResourceMetrics holds latest usage plus request/limit for a single
// container. Usage comes from the metrics API; request/limit from the pod spec.
type ContainerResourceMetrics struct {
	Name          string `json:"name"`
	CPU           int64  `json:"cpu"`
	CPURequest    int64  `json:"cpuRequest"`
	CPULimit      int64  `json:"cpuLimit"`
	Memory        int64  `json:"memory"`
	MemoryRequest int64  `json:"memoryRequest"`
	MemoryLimit   int64  `json:"memoryLimit"`
}

// TopPodMetrics holds the latest metrics snapshot for a single pod.
type TopPodMetrics struct {
	Namespace     string `json:"namespace"`
	Name          string `json:"name"`
	CPU           int64  `json:"cpu"`
	Memory        int64  `json:"memory"`
	CPURequest    int64  `json:"cpuRequest"`
	CPULimit      int64  `json:"cpuLimit"`
	MemoryRequest int64  `json:"memoryRequest"`
	MemoryLimit   int64  `json:"memoryLimit"`
	// Containers carries per-container usage and request/limit for pods with
	// more than one running container (regular + native sidecars). Omitted for
	// single-container pods, where the pod-level fields above already suffice.
	Containers []ContainerResourceMetrics `json:"containers,omitempty"`

	Timing MetricsTiming `json:"-"`
}

// TopNodeMetrics holds the latest metrics snapshot for a single node.
type TopNodeMetrics struct {
	Name              string    `json:"name"`
	CPU               int64     `json:"cpu"`
	Memory            int64     `json:"memory"`
	ObservedAt        time.Time `json:"observedAt,omitzero"`
	CPUAllocatable    int64     `json:"cpuAllocatable"`
	MemoryAllocatable int64     `json:"memoryAllocatable"`

	Timing MetricsTiming `json:"-"`
}

// MetricsCollectionHealth reports the health of the metrics collection loop.
type MetricsCollectionHealth struct {
	PodMetrics       MetricsSourceHealth `json:"podMetrics"`
	NodeMetrics      MetricsSourceHealth `json:"nodeMetrics"`
	LastAttempt      string              `json:"lastAttempt,omitempty"`
	TotalCollections int64               `json:"totalCollections"`
	BufferSize       int                 `json:"bufferSize"`
	PollIntervalSec  int                 `json:"pollIntervalSec"`
}

// MetricsSourceHealth reports health for a single metrics source.
type MetricsSourceHealth struct {
	Collecting        bool   `json:"collecting"`
	LastSuccess       string `json:"lastSuccess,omitempty"`
	ConsecutiveErrors int    `json:"consecutiveErrors"`
	LastError         string `json:"lastError,omitempty"`
	TrackedCount      int    `json:"trackedCount"`
	TotalDataPoints   int    `json:"totalDataPoints"`
}

// MetricsHistoryStore stores historical metrics data polled from the metrics.k8s.io API.
type MetricsHistoryStore struct {
	mu         sync.RWMutex
	dynClient  dynamic.Interface
	resolveGVR MetricsGVRResolver

	// Namespaces, when it returns a non-empty list, limits pod metrics
	// collection to those namespaces, one LIST each. An install whose RBAC is
	// granted per namespace cannot list pod metrics cluster-wide.
	Namespaces func() []string

	podMetrics  map[string]*podMetricsBuffer
	nodeMetrics map[string]*nodeMetricsBuffer

	podLists                     map[string]bool // namespace LIST outcomes for the last completed poll, nil for cluster-wide
	lastSuccessfulPodCollection  time.Time
	lastSuccessfulNodeCollection time.Time
	lastCollectionAttempt        time.Time
	totalCollections             int64
	consecutivePodErrors         int
	partialPodErrors             int // collections where some, not all, namespaces failed
	consecutiveNodeErrors        int
	lastPodError                 string
	lastNodeError                string

	// OnError is called when a metrics collection error is logged.
	// It allows callers to record errors in an external error log.
	OnError func(subsystem, level, format string, args ...any)

	// publishMu orders Stop with local writes and OnError callbacks. Discovery and LIST run outside it.
	publishMu sync.Mutex
	stopCtx   context.Context
	cancel    context.CancelFunc
	startOnce sync.Once
	wg        sync.WaitGroup
}

type podMetricsBuffer struct {
	sampleTime time.Time
	namespace  string
	name       string
	containers map[string]*containerMetricsBuffer
	lastSeen   time.Time
}

type containerMetricsBuffer struct {
	ringBuffer
	sampled bool
}

func (b *containerMetricsBuffer) current() (MetricsDataPoint, bool) {
	if !b.sampled {
		return MetricsDataPoint{}, false
	}
	return b.Latest()
}

type nodeMetricsBuffer struct {
	sampleTime time.Time
	name       string
	buffer     *ringBuffer
	lastSeen   time.Time
}

// metricsPoint is the pointer-free internal representation stored in ringBuffer
// (24 bytes vs 40 bytes for MetricsDataPoint with time.Time's *Location pointer).
type metricsPoint struct {
	tsUnixNano int64
	cpu        int64
	memory     int64
}

// toDataPoint reconstructs a MetricsDataPoint in local time, matching time.Now()
// timestamps recorded during metrics collection.
func (p metricsPoint) toDataPoint() MetricsDataPoint {
	return MetricsDataPoint{
		Timestamp: time.Unix(0, p.tsUnixNano),
		CPU:       p.cpu,
		Memory:    p.memory,
	}
}

type ringBuffer struct {
	data []metricsPoint
	head int
	size int
}

func newRingBuffer(size int) *ringBuffer {
	return &ringBuffer{size: size}
}

func (rb *ringBuffer) Add(point MetricsDataPoint) {
	mp := metricsPoint{
		tsUnixNano: point.Timestamp.UnixNano(),
		cpu:        point.CPU,
		memory:     point.Memory,
	}
	if len(rb.data) < rb.size {
		rb.data = append(rb.data, mp)
		rb.head = len(rb.data) % rb.size
		return
	}
	rb.data[rb.head] = mp
	rb.head = (rb.head + 1) % rb.size
}

func (rb *ringBuffer) Latest() (MetricsDataPoint, bool) {
	ringLen := len(rb.data)
	if ringLen == 0 {
		return MetricsDataPoint{}, false
	}
	idx := (rb.head - 1 + ringLen) % ringLen
	return rb.data[idx].toDataPoint(), true
}

func (rb *ringBuffer) GetAll() []MetricsDataPoint {
	n := len(rb.data)
	if n == 0 {
		return nil
	}
	result := make([]MetricsDataPoint, n)
	if n < rb.size {
		for i := 0; i < n; i++ {
			result[i] = rb.data[i].toDataPoint()
		}
	} else {
		start := rb.head
		for i := 0; i < n; i++ {
			result[i] = rb.data[(start+i)%rb.size].toDataPoint()
		}
	}
	return result
}

func metricsCollectionErrorLevel(err error) string {
	if MetricsAPIUnavailable(err) {
		return "warning"
	}
	return "error"
}

func MetricsAPIUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrMetricsAPINotDiscovered) {
		return true
	}
	if nf, ok := err.(namespacesFailedError); ok {
		return nf.metricsUnavailable()
	}
	if apierrors.IsNotFound(err) {
		return true
	}
	msg := strings.ToLower(err.Error())
	if !strings.Contains(msg, "metrics") {
		return false
	}
	if apierrors.IsServiceUnavailable(err) {
		return true
	}
	return strings.Contains(msg, "not found") ||
		strings.Contains(msg, "could not find the requested resource") ||
		strings.Contains(msg, "no matches for kind") ||
		strings.Contains(msg, "no resource matches") ||
		strings.Contains(msg, "no metrics known") ||
		strings.Contains(msg, "not available") ||
		strings.Contains(msg, "unable to fetch metrics") ||
		strings.Contains(msg, "currently unable to handle the request")
}

// NewMetricsHistoryStore creates a MetricsHistoryStore. Call Start() to begin polling.
func NewMetricsHistoryStore(client dynamic.Interface) *MetricsHistoryStore {
	return NewMetricsHistoryStoreWithResolver(client, func(resource string) (schema.GroupVersionResource, bool) {
		switch resource {
		case "pods":
			return PodMetricsGVR, true
		case "nodes":
			return NodeMetricsGVR, true
		default:
			return schema.GroupVersionResource{}, false
		}
	})
}

// NewMetricsHistoryStoreWithResolver creates a store that follows discovered metrics API versions.
func NewMetricsHistoryStoreWithResolver(client dynamic.Interface, resolveGVR MetricsGVRResolver) *MetricsHistoryStore {
	ctx, cancel := context.WithCancel(context.Background())
	return &MetricsHistoryStore{
		dynClient:   client,
		resolveGVR:  resolveGVR,
		podMetrics:  make(map[string]*podMetricsBuffer),
		nodeMetrics: make(map[string]*nodeMetricsBuffer),
		stopCtx:     ctx,
		cancel:      cancel,
	}
}

// Start begins background polling. Idempotent: subsequent calls are no-ops.
func (s *MetricsHistoryStore) Start() {
	s.startOnce.Do(func() {
		s.wg.Add(1)
		go s.pollLoop()
		log.Println("Metrics history collection started")
	})
}

// Stop cancels polling. An in-flight discovery refresh can finish after Stop returns.
func (s *MetricsHistoryStore) Stop() {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	s.cancel()
}

func (s *MetricsHistoryStore) pollLoop() {
	defer s.wg.Done()
	defer log.Println("Metrics history collection stopped")
	s.collectMetrics()
	ticker := time.NewTicker(MetricsPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCtx.Done():
			return
		case <-ticker.C:
			s.collectMetrics()
		}
	}
}

func (s *MetricsHistoryStore) collectMetrics() {
	s.publishMu.Lock()
	if s.stopCtx.Err() != nil {
		s.publishMu.Unlock()
		return
	}
	now := time.Now()
	s.mu.Lock()
	s.lastCollectionAttempt = now
	s.totalCollections++
	s.mu.Unlock()
	s.publishMu.Unlock()
	podCtx, cancelPods := context.WithTimeout(s.stopCtx, 10*time.Second)
	s.collectPodMetrics(podCtx, now)
	cancelPods()
	if s.stopCtx.Err() != nil {
		return
	}
	nodeCtx, cancelNodes := context.WithTimeout(s.stopCtx, 10*time.Second)
	defer cancelNodes()
	s.collectNodeMetrics(nodeCtx, now)
}

func (s *MetricsHistoryStore) metricsGVR(resource string) (schema.GroupVersionResource, bool) {
	if s.resolveGVR == nil {
		return schema.GroupVersionResource{}, false
	}
	gvr, ok := s.resolveGVR(resource)
	if !ok || gvr.Group != MetricsAPIGroup || gvr.Version == "" || gvr.Resource != resource {
		return schema.GroupVersionResource{}, false
	}
	return gvr, true
}

func (s *MetricsHistoryStore) recordPodCollectionError(err error, lists map[string]bool) {
	errMsg := err.Error()
	s.mu.Lock()
	s.podLists = lists
	s.consecutivePodErrors++
	s.lastPodError = errMsg
	shouldReport := s.consecutivePodErrors == 1 || s.consecutivePodErrors%20 == 0
	count := s.consecutivePodErrors
	s.mu.Unlock()
	if shouldReport {
		log.Printf("[metrics] Pod metrics collection failed (count=%d): %v", count, err)
		if s.OnError != nil {
			s.OnError("metrics", metricsCollectionErrorLevel(err), "pod metrics collection failed (count=%d): %v", count, err)
		}
	}
}

func (s *MetricsHistoryStore) recordPartialPodCollectionError(err error) {
	s.mu.Lock()
	s.partialPodErrors++
	count := s.partialPodErrors
	s.mu.Unlock()
	if count == 1 || count%20 == 0 {
		log.Printf("[metrics] Pod metrics collection failed in some namespaces (count=%d): %v", count, err)
		// Diagnostics are readable by every signed-in user, so they get no
		// namespace names; the server log above has the detail.
		if s.OnError != nil {
			s.OnError("metrics", metricsCollectionErrorLevel(err), "pod metrics collection failed in some namespaces (count=%d); see the Radar log", count)
		}
	}
}

func (s *MetricsHistoryStore) recordNodeCollectionError(err error) {
	errMsg := err.Error()
	s.mu.Lock()
	s.consecutiveNodeErrors++
	s.lastNodeError = errMsg
	shouldReport := s.consecutiveNodeErrors == 1 || s.consecutiveNodeErrors%20 == 0
	count := s.consecutiveNodeErrors
	s.mu.Unlock()
	if shouldReport {
		log.Printf("[metrics] Node metrics collection failed (count=%d): %v", count, err)
		if s.OnError != nil {
			s.OnError("metrics", metricsCollectionErrorLevel(err), "node metrics collection failed (count=%d): %v", count, err)
		}
	}
}

func (s *MetricsHistoryStore) collectPodMetrics(ctx context.Context, now time.Time) {
	items, listed, lists, err := s.listPodMetrics(ctx)
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	if s.stopCtx.Err() != nil {
		return
	}
	if !listed {
		s.recordPodCollectionError(err, lists)
		return
	}
	if err != nil {
		// Some namespaces failed. The ones that answered are still recorded,
		// and the failure goes to the Radar log only: the collection error is
		// shown with any pod's history, and must not name another namespace
		// to someone who can read only theirs.
		s.recordPartialPodCollectionError(err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.consecutivePodErrors > 0 {
		log.Printf("[metrics] Pod metrics collection recovered after %d failures", s.consecutivePodErrors)
	}
	s.consecutivePodErrors = 0
	s.lastPodError = ""
	s.lastSuccessfulPodCollection = now
	s.podLists = lists
	received := time.Now()

	for _, item := range items {
		namespace := item.GetNamespace()
		name := item.GetName()
		key := namespace + "/" + name

		podBuf, exists := s.podMetrics[key]
		if !exists {
			podBuf = &podMetricsBuffer{
				namespace:  namespace,
				name:       name,
				containers: make(map[string]*containerMetricsBuffer),
			}
			s.podMetrics[key] = podBuf
		}
		podBuf.lastSeen = now
		podBuf.sampleTime = metricsSampleTime(item.Object, received)
		// A container can disappear from PodMetrics while its history still
		// belongs in the chart. Only this observation contributes to usage.
		for _, buf := range podBuf.containers {
			buf.sampled = false
		}

		containers, ok := item.Object["containers"].([]any)
		if !ok {
			continue
		}

		for _, c := range containers {
			container, ok := c.(map[string]any)
			if !ok {
				continue
			}
			containerName, _ := container["name"].(string)
			if containerName == "" {
				continue
			}
			usage, ok := container["usage"].(map[string]any)
			if !ok {
				continue
			}

			containerBuf, exists := podBuf.containers[containerName]
			if !exists {
				containerBuf = &containerMetricsBuffer{ringBuffer: ringBuffer{size: MetricsHistorySize}}
				podBuf.containers[containerName] = containerBuf
			}
			cpuStr, _ := usage["cpu"].(string)
			memStr, _ := usage["memory"].(string)
			containerBuf.sampled = true
			containerBuf.Add(MetricsDataPoint{
				Timestamp: now,
				CPU:       parseCPU(cpuStr),
				Memory:    parseMemory(memStr),
			})
		}
	}

	staleThreshold := now.Add(-5 * time.Minute)
	for key, podBuf := range s.podMetrics {
		if podBuf.lastSeen.Before(staleThreshold) {
			delete(s.podMetrics, key)
		}
	}
}

// listPodMetrics lists pod metrics cluster-wide, or per namespace when
// Namespaces is set. listed reports whether any LIST succeeded; err joins the
// failures.
func (s *MetricsHistoryStore) listPodMetrics(ctx context.Context) (items []unstructured.Unstructured, listed bool, lists map[string]bool, err error) {
	var namespaces []string
	if s.Namespaces != nil {
		namespaces = s.Namespaces()
	}
	gvr, err := s.resolvePollGVR("pods")
	if err != nil {
		// Discovery can fail before any LIST. Keep that failure scoped to the
		// namespaces Radar would have polled.
		if len(namespaces) > 0 {
			lists = make(map[string]bool, len(namespaces))
			for _, ns := range namespaces {
				lists[ns] = false
			}
		}
		return nil, false, lists, err
	}
	if len(namespaces) == 0 {
		result, err := s.dynClient.Resource(gvr).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, false, nil, err
		}
		return result.Items, true, nil, nil
	}
	results := make([]*unstructured.UnstructuredList, len(namespaces))
	errs := make([]error, len(namespaces))
	var group errgroup.Group
	group.SetLimit(8)
	for i, namespace := range namespaces {
		group.Go(func() error {
			results[i], errs[i] = s.dynClient.Resource(gvr).Namespace(namespace).List(ctx, metav1.ListOptions{})
			if errs[i] != nil {
				errs[i] = fmt.Errorf("namespace %s: %w", namespace, errs[i])
			}
			return nil
		})
	}
	_ = group.Wait()
	lists = make(map[string]bool, len(namespaces))
	for i, result := range results {
		lists[namespaces[i]] = errs[i] == nil && result != nil
		if result != nil {
			listed = true
			items = append(items, result.Items...)
		}
	}
	err = errors.Join(errs...)
	if !listed && err != nil && s.stopCtx.Err() == nil {
		// The collection error is shown with any pod's history, so it must
		// not name namespaces the reader may not see. The detail goes to the
		// Radar log; the cause is kept for classification.
		log.Printf("[metrics] Pod metrics could not be listed in any namespace: %v", err)
		return nil, false, lists, namespacesFailedError{cause: firstError(errs)}
	}
	return items, listed, lists, err
}

// namespacesFailedError reports that pod metrics failed in every listed
// namespace without naming them.
type namespacesFailedError struct{ cause error }

func (e namespacesFailedError) Error() string {
	// Callers classify the stored text, so a metrics API that is down keeps
	// words they recognise as unavailable.
	if e.metricsUnavailable() {
		return "pod metrics API not available in any namespace; see the Radar log"
	}
	return "pod metrics could not be listed in any namespace; see the Radar log"
}

// metricsUnavailable classifies the cause as a pod metrics error, the way it
// was classified when the joined per-namespace errors were the message.
func (e namespacesFailedError) metricsUnavailable() bool {
	return e.cause != nil && MetricsAPIUnavailable(fmt.Errorf("pod metrics: %w", e.cause))
}

func (e namespacesFailedError) Unwrap() error { return e.cause }

func firstError(errs []error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *MetricsHistoryStore) resolvePollGVR(resource string) (schema.GroupVersionResource, error) {
	if s.dynClient == nil {
		return schema.GroupVersionResource{}, errors.New("dynamic client not initialized")
	}
	gvr, ok := s.metricsGVR(resource)
	if err := s.stopCtx.Err(); err != nil {
		return schema.GroupVersionResource{}, err
	}
	if !ok {
		return schema.GroupVersionResource{}, ErrMetricsAPINotDiscovered
	}
	return gvr, nil
}

func (s *MetricsHistoryStore) collectNodeMetrics(ctx context.Context, now time.Time) {
	gvr, err := s.resolvePollGVR("nodes")
	var result *unstructured.UnstructuredList
	if err == nil {
		result, err = s.dynClient.Resource(gvr).List(ctx, metav1.ListOptions{})
	}
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	if s.stopCtx.Err() != nil {
		return
	}
	if err != nil {
		s.recordNodeCollectionError(err)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.consecutiveNodeErrors > 0 {
		log.Printf("[metrics] Node metrics collection recovered after %d failures", s.consecutiveNodeErrors)
	}
	s.consecutiveNodeErrors = 0
	s.lastNodeError = ""
	s.lastSuccessfulNodeCollection = now
	received := time.Now()

	for _, item := range result.Items {
		name := item.GetName()
		nodeBuf, exists := s.nodeMetrics[name]
		if !exists {
			nodeBuf = &nodeMetricsBuffer{name: name, buffer: newRingBuffer(MetricsHistorySize)}
			s.nodeMetrics[name] = nodeBuf
		}
		nodeBuf.lastSeen = now

		usage, ok := item.Object["usage"].(map[string]any)
		if !ok {
			continue
		}
		cpuStr, _ := usage["cpu"].(string)
		memStr, _ := usage["memory"].(string)
		nodeBuf.sampleTime = metricsSampleTime(item.Object, received)
		nodeBuf.buffer.Add(MetricsDataPoint{
			Timestamp: now,
			CPU:       parseCPU(cpuStr),
			Memory:    parseMemory(memStr),
		})
	}

	staleThreshold := now.Add(-5 * time.Minute)
	for name, nodeBuf := range s.nodeMetrics {
		if nodeBuf.lastSeen.Before(staleThreshold) {
			delete(s.nodeMetrics, name)
		}
	}
}

// GetPodMetricsHistory returns historical metrics for a specific pod.
func (s *MetricsHistoryStore) GetPodMetricsHistory(namespace, name string) *PodMetricsHistory {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	podBuf, exists := s.podMetrics[namespace+"/"+name]
	if !exists {
		return nil
	}

	history := &PodMetricsHistory{
		Namespace:  namespace,
		Name:       name,
		Containers: make([]ContainerMetricsHistory, 0, len(podBuf.containers)),
	}
	for containerName, buf := range podBuf.containers {
		history.Containers = append(history.Containers, ContainerMetricsHistory{
			Name:       containerName,
			DataPoints: buf.GetAll(),
		})
	}
	return history
}

// GetNodeMetricsHistory returns historical metrics for a specific node.
func (s *MetricsHistoryStore) GetNodeMetricsHistory(name string) *NodeMetricsHistory {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	nodeBuf, exists := s.nodeMetrics[name]
	if !exists {
		return nil
	}
	return &NodeMetricsHistory{Name: name, DataPoints: nodeBuf.buffer.GetAll()}
}

// GetAllPodMetricsLatest sums the containers in each Pod's last observation.
// Pods with no container readings in that observation are omitted.
func (s *MetricsHistoryStore) GetAllPodMetricsLatest() []TopPodMetrics {
	rows, _ := s.PodMetricsSnapshot("")
	return rows
}

// PodMetricsSnapshot returns usage and poll status from the same read.
// An empty namespace selects all collected namespaces.
func (s *MetricsHistoryStore) PodMetricsSnapshot(namespace string) ([]TopPodMetrics, MetricsPollStatus) {
	if s == nil {
		return nil, MetricsPollUnknown
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	var result []TopPodMetrics
	if namespace == "" {
		result = make([]TopPodMetrics, 0, len(s.podMetrics))
	}
	for _, podBuf := range s.podMetrics {
		if namespace != "" && podBuf.namespace != namespace {
			continue
		}
		pod := TopPodMetrics{Namespace: podBuf.namespace, Name: podBuf.name}
		sampled := false
		for _, buf := range podBuf.containers {
			if last, ok := buf.current(); ok {
				pod.CPU += last.CPU
				pod.Memory += last.Memory
				sampled = true
			}
		}
		if sampled {
			pod.Timing = metricsTiming(podBuf.lastSeen, podBuf.sampleTime)
			result = append(result, pod)
		}
	}
	return result, s.podPollStatus(namespace)
}

// GetAllPodContainerMetricsLatest returns the readings behind GetAllPodMetricsLatest,
// keyed by "namespace/name" then container name. Callers fill in requests and limits.
func (s *MetricsHistoryStore) GetAllPodContainerMetricsLatest() map[string]map[string]ContainerResourceMetrics {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make(map[string]map[string]ContainerResourceMetrics, len(s.podMetrics))
	for key, podBuf := range s.podMetrics {
		containers := make(map[string]ContainerResourceMetrics, len(podBuf.containers))
		for name, buf := range podBuf.containers {
			if last, ok := buf.current(); ok {
				containers[name] = ContainerResourceMetrics{
					Name:   name,
					CPU:    last.CPU,
					Memory: last.Memory,
				}
			}
		}
		if len(containers) > 0 {
			result[key] = containers
		}
	}
	return result
}

// GetAllNodeMetricsLatest returns the latest metrics for all tracked nodes.
func (s *MetricsHistoryStore) GetAllNodeMetricsLatest() []TopNodeMetrics {
	rows, _ := s.NodeMetricsSnapshot()
	return rows
}

// NodeMetricsSnapshot returns usage and poll status from the same read.
func (s *MetricsHistoryStore) NodeMetricsSnapshot() ([]TopNodeMetrics, MetricsPollStatus) {
	if s == nil {
		return nil, MetricsPollUnknown
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make([]TopNodeMetrics, 0, len(s.nodeMetrics))
	for _, nodeBuf := range s.nodeMetrics {
		if last, ok := nodeBuf.buffer.Latest(); ok {
			result = append(result, TopNodeMetrics{
				Name: nodeBuf.name, CPU: last.CPU, Memory: last.Memory, ObservedAt: last.Timestamp,
				Timing: metricsTiming(last.Timestamp, nodeBuf.sampleTime),
			})
		}
	}
	return result, pollStatus(s.consecutiveNodeErrors, s.lastSuccessfulNodeCollection)
}

// CollectionHealth returns the current health of metrics collection.
func (s *MetricsHistoryStore) CollectionHealth() MetricsCollectionHealth {
	if s == nil {
		return MetricsCollectionHealth{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	podDataPoints := 0
	for _, podBuf := range s.podMetrics {
		for _, containerBuf := range podBuf.containers {
			podDataPoints += len(containerBuf.data)
		}
	}
	nodeDataPoints := 0
	for _, nodeBuf := range s.nodeMetrics {
		nodeDataPoints += len(nodeBuf.buffer.data)
	}

	health := MetricsCollectionHealth{
		PodMetrics: MetricsSourceHealth{
			Collecting:        s.consecutivePodErrors == 0 && !s.lastSuccessfulPodCollection.IsZero(),
			ConsecutiveErrors: s.consecutivePodErrors,
			LastError:         s.lastPodError,
			TrackedCount:      len(s.podMetrics),
			TotalDataPoints:   podDataPoints,
		},
		NodeMetrics: MetricsSourceHealth{
			Collecting:        s.consecutiveNodeErrors == 0 && !s.lastSuccessfulNodeCollection.IsZero(),
			ConsecutiveErrors: s.consecutiveNodeErrors,
			LastError:         s.lastNodeError,
			TrackedCount:      len(s.nodeMetrics),
			TotalDataPoints:   nodeDataPoints,
		},
		TotalCollections: s.totalCollections,
		BufferSize:       MetricsHistorySize,
		PollIntervalSec:  int(MetricsPollInterval.Seconds()),
	}

	if !s.lastSuccessfulPodCollection.IsZero() {
		health.PodMetrics.LastSuccess = s.lastSuccessfulPodCollection.Format(time.RFC3339)
	}
	if !s.lastSuccessfulNodeCollection.IsZero() {
		health.NodeMetrics.LastSuccess = s.lastSuccessfulNodeCollection.Format(time.RFC3339)
	}
	if !s.lastCollectionAttempt.IsZero() {
		health.LastAttempt = s.lastCollectionAttempt.Format(time.RFC3339)
	}
	return health
}

// parseCPU converts a Kubernetes CPU quantity to nanocores, rounding up.
// Unparseable input reads as 0.
func parseCPU(s string) int64 {
	q, err := resource.ParseQuantity(s)
	if err != nil {
		return 0
	}
	return q.ScaledValue(resource.Nano)
}

// parseMemory converts a Kubernetes memory quantity to bytes, rounding up.
// Unparseable input reads as 0.
func parseMemory(s string) int64 {
	q, err := resource.ParseQuantity(s)
	if err != nil {
		return 0
	}
	return q.Value()
}
