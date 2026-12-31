package k8s

import (
	"context"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/version"

	"github.com/skyhook-io/radar/pkg/k8score"
)

var nkpLookupTimeout = 2 * time.Second

type nkpAPIMemo struct {
	mu         sync.Mutex
	checked    bool
	answer     bool
	generation uint64
}

type serverVersionMemo struct {
	mu              sync.Mutex
	cached          string
	cachedEmulation string
	inFlight        *serverVersionRead
	failedAt        time.Time
}

// serverVersionRetryAfter answers "" without a new read for a while after a
// failure, so callers during an outage don't each wait out the client timeout.
const serverVersionRetryAfter = 5 * time.Second

type serverVersionRead struct {
	done             chan struct{}
	version          string
	emulationVersion string
	invalidated      bool // guarded by serverVersionMemo.mu
}

// GetServerVersion returns the installed connection's Kubernetes server
// version, read once per connection. If a context switch replaces the installed
// connection while the read is in flight, it asks the new connection instead of
// returning the previous cluster's version.
func GetServerVersion() string {
	for {
		conn := Current()
		if conn == nil {
			return ""
		}
		v := conn.serverVersion()
		if Current() == conn {
			return v
		}
	}
}

func (c *Connection) serverVersion() string {
	v, _ := c.serverVersions()
	return v
}

func (c *Connection) effectiveAPIVersion() string {
	v, emulation := c.serverVersions()
	if emulation != "" {
		return emulation
	}
	return v
}

func (c *Connection) serverVersions() (string, string) {
	if c == nil {
		return "", ""
	}
	m := &c.serverVersionMemo
	m.mu.Lock()
	if m.cached != "" {
		v, emu := m.cached, m.cachedEmulation
		m.mu.Unlock()
		return v, emu
	}
	if time.Since(m.failedAt) < serverVersionRetryAfter {
		m.mu.Unlock()
		return "", ""
	}
	if read := m.inFlight; read != nil {
		m.mu.Unlock()
		<-read.done
		return c.serverVersionOrRetry(read)
	}
	if info := c.clients.lastCheckedVersion(); info != nil {
		m.cached, m.cachedEmulation = versionStrings(info)
		v, emu := m.cached, m.cachedEmulation
		m.mu.Unlock()
		return v, emu
	}
	read := &serverVersionRead{done: make(chan struct{})}
	m.inFlight = read
	m.mu.Unlock()

	if client := c.Client(); client != nil && client.DiscoveryClient != nil {
		if v, err := client.Discovery().ServerVersion(); err == nil {
			read.version, read.emulationVersion = versionStrings(v)
		}
	}

	m.mu.Lock()
	// An invalidation during the read retired it; don't cache the stale version.
	if m.inFlight == read {
		m.inFlight = nil
		m.cached = read.version
		m.cachedEmulation = read.emulationVersion
		if read.version == "" {
			m.failedAt = time.Now()
		}
	}
	m.mu.Unlock()
	close(read.done)
	return c.serverVersionOrRetry(read)
}

func versionStrings(info *version.Info) (gitVersion, emulationVersion string) {
	if maj, min := strings.TrimSpace(info.EmulationMajor), strings.TrimRight(strings.TrimSpace(info.EmulationMinor), "+"); maj != "" && min != "" {
		emulationVersion = "v" + maj + "." + min + ".0"
	}
	return info.GitVersion, emulationVersion
}

// keepCheckedVersion saves a connectivity check's answer, so connections on
// these clients don't ask for the version again.
func (c *sharedKubernetesClients) keepCheckedVersion(info *version.Info) {
	if c != nil && c.checkedVersion != nil && info != nil {
		c.checkedVersion.Store(info)
	}
}

func (c *sharedKubernetesClients) lastCheckedVersion() *version.Info {
	if c == nil || c.checkedVersion == nil {
		return nil
	}
	return c.checkedVersion.Load()
}

// serverVersionOrRetry asks again on the same connection when an invalidation
// retired the read (e.g. Retry/rescope re-admitting the connection).
func (c *Connection) serverVersionOrRetry(read *serverVersionRead) (string, string) {
	c.serverVersionMemo.mu.Lock()
	invalidated := read.invalidated
	c.serverVersionMemo.mu.Unlock()
	if invalidated {
		return c.serverVersions()
	}
	return read.version, read.emulationVersion
}

func (c *Connection) invalidateServerVersion() {
	if c == nil {
		return
	}
	if c.clients != nil && c.clients.checkedVersion != nil {
		c.clients.checkedVersion.Store(nil)
	}
	m := &c.serverVersionMemo
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cached = ""
	m.cachedEmulation = ""
	if m.inFlight != nil {
		m.inFlight.invalidated = true
	}
	m.inFlight = nil
	m.failedAt = time.Time{}
}

// InvalidateServerVersionCache resets the installed connection's cached server
// version so the next call re-fetches.
func InvalidateServerVersionCache() {
	Current().invalidateServerVersion()
}

// ClusterInfo contains detected cluster information
type ClusterInfo struct {
	Context            string `json:"context"`  // kubeconfig context name
	Cluster            string `json:"cluster"`  // cluster name from kubeconfig
	Platform           string `json:"platform"` // nkp, rke2, k3s, gke, gke-autopilot, eks, aks, nutanix, minikube, kind, docker-desktop, openshift, rancher, generic
	KubernetesVersion  string `json:"kubernetesVersion"`
	NodeCount          int    `json:"nodeCount"`
	PodCount           int    `json:"podCount"`
	NamespaceCount     int    `json:"namespaceCount"`
	InCluster          bool   `json:"inCluster"`                    // true when running inside a K8s cluster
	CRDDiscoveryStatus string `json:"crdDiscoveryStatus,omitempty"` // idle, discovering, ready
}

// DisplayName is the kubeconfig context, which names the cluster the way the
// user picked it: several contexts can share one cluster entry (GitLab agents,
// Teleport). In-cluster mode, and a context-less kubeconfig, fall back to Cluster.
func (i *ClusterInfo) DisplayName() string {
	if i.InCluster || i.Context == "" {
		return i.Cluster
	}
	return i.Context
}

// KubeconfigCluster is the kubeconfig cluster entry the context points at, or
// "" in in-cluster mode, where Cluster holds only the "in-cluster" sentinel.
func (i *ClusterInfo) KubeconfigCluster() string {
	if i.InCluster {
		return ""
	}
	return i.Cluster
}

type clusterInfoObservation struct {
	info ClusterInfo
	at   time.Time
}

// LastClusterInfo returns the last completed read with a known version for this cache generation.
// Diagnostics must not start or wait for an API request when the cluster is unreachable.
func (cache *ResourceCache) LastClusterInfo() (ClusterInfo, time.Time) {
	if observed := cache.lastClusterInfo.Load(); observed != nil {
		return observed.info, observed.at
	}
	return ClusterInfo{}, time.Time{}
}

// ServerVersionFor returns the Kubernetes server version for conn, read once
// per connection. A failed read is not kept: a call after
// serverVersionRetryAfter asks again, while callers that arrive during a read
// wait for it instead of starting their own.
func ServerVersionFor(conn *Connection) string {
	return conn.serverVersion()
}

// EffectiveAPIVersionFor returns the API server's emulated Kubernetes version
// when /version reports emulationMajor/emulationMinor (e.g. a 1.38 binary
// emulating 1.37), falling back to ServerVersionFor otherwise.
func EffectiveAPIVersionFor(conn *Connection) string {
	return conn.effectiveAPIVersion()
}

// GetClusterInfo returns detected cluster information
func GetClusterInfo(ctx context.Context) (*ClusterInfo, error) {
	conn := BoundOrCurrent(ctx)
	initialCache := conn.ResourceCache()
	platform, err := getClusterPlatform(ctx, conn)
	if err != nil {
		return nil, err
	}

	info := &ClusterInfo{
		Context:   conn.ContextName(),
		Cluster:   conn.ClusterName(),
		Platform:  platform,
		InCluster: IsInCluster(),
	}

	// Get version info (cached — only fetched once per context)
	info.KubernetesVersion = ServerVersionFor(conn)

	// Get counts from cache (listers may be nil when RBAC restricts access)
	cache := initialCache
	if cache != nil {
		if nodeLister := cache.Nodes(); nodeLister != nil {
			if nodes, err := nodeLister.List(labels.Everything()); err == nil {
				info.NodeCount = len(nodes)
			}
		}
		if podLister := cache.Pods(); podLister != nil {
			if pods, err := podLister.List(labels.Everything()); err == nil {
				info.PodCount = len(pods)
			}
		}
		if nsLister := cache.Namespaces(); nsLister != nil {
			if namespaces, err := nsLister.List(labels.Everything()); err == nil {
				info.NamespaceCount = len(namespaces)
			}
		}
	}

	// Get CRD discovery status
	dynamicCache := conn.DynamicResourceCache()
	if dynamicCache != nil {
		info.CRDDiscoveryStatus = string(dynamicCache.GetDiscoveryStatus())
	} else if cache.customResourcesPending(dynamicCache) {
		info.CRDDiscoveryStatus = string(k8score.CRDDiscoveryInProgress)
	}

	// The version is cached and the counts come from informers, so a read
	// during an outage succeeds on stale data: it must not move the
	// observation (and its time) forward.
	if initialCache != nil && conn.cacheIsCurrent() && ctx.Err() == nil && info.KubernetesVersion != "" &&
		GetConnectionStatus().State != StateDisconnected {
		initialCache.lastClusterInfo.Store(&clusterInfoObservation{info: *info, at: time.Now()})
	}
	return info, nil
}

// GetClusterPlatform attempts to detect the Kubernetes platform/provider
func GetClusterPlatform(ctx context.Context) (string, error) {
	return getClusterPlatform(ctx, BoundOrCurrent(ctx))
}

func getClusterPlatform(ctx context.Context, conn *Connection) (string, error) {
	if err := ctx.Err(); err != nil {
		return "unknown", err
	}
	if isNKP(ctx, conn) {
		return "nkp", nil
	}

	version := serverVersionWithin(ctx, conn)
	if err := ctx.Err(); err != nil {
		return "unknown", err
	}
	if platform := detectPlatformFromServerVersion(version); platform != "unknown" {
		if platform == "gke" {
			if isAutopilot, _ := isGKEAutopilot(ctx, conn, true); isAutopilot {
				return "gke-autopilot", nil
			}
		}
		return platform, nil
	}

	var node *corev1.Node
	cache := conn.ResourceCache()
	if cache != nil {
		if nodeLister := cache.Nodes(); nodeLister != nil {
			nodeList, err := nodeLister.List(labels.Everything())
			if err == nil && len(nodeList) > 0 {
				node = nodeList[0]
				for _, n := range nodeList {
					if k8score.DetectNodePlatform(*n) != "unknown" {
						node = n
						break
					}
				}
			}
		}
	}

	// Fallback to direct API if cache unavailable
	if client := conn.Client(); node == nil && client != nil {
		nodeList, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{Limit: 1})
		if err != nil || len(nodeList.Items) == 0 {
			return detectPlatformFallback(ctx, conn)
		}
		node = &nodeList.Items[0]
	}

	if node == nil {
		return detectPlatformFallback(ctx, conn)
	}

	platform := k8score.DetectNodePlatform(*node)
	if platform != "unknown" {
		if platform == "gke" {
			if isAutopilot, _ := isGKEAutopilot(ctx, conn, false); isAutopilot {
				return "gke-autopilot", nil
			}
		}
		return platform, nil
	}

	return "generic", nil
}

// serverVersionWithin returns conn's server version, or "" once ctx is done.
// The connection's shared read keeps going and caches its answer for the next
// caller.
func serverVersionWithin(ctx context.Context, conn *Connection) string {
	return versionWithin(ctx, conn.serverVersion)
}

// effectiveAPIVersionWithin is serverVersionWithin for EffectiveAPIVersionFor.
func effectiveAPIVersionWithin(ctx context.Context, conn *Connection) string {
	return versionWithin(ctx, conn.effectiveAPIVersion)
}

func versionWithin(ctx context.Context, read func() string) string {
	if ctx.Err() != nil {
		return ""
	}
	got := make(chan string, 1)
	go func() { got <- read() }()
	select {
	case v := <-got:
		return v
	case <-ctx.Done():
		return ""
	}
}

// detectPlatformFromServerVersion names the distribution its API server build
// reports. These markers identify build families, not node evidence, so they
// win over a worker built from upstream Kubernetes.
func detectPlatformFromServerVersion(version string) string {
	switch {
	case strings.Contains(version, "+rke2r"):
		return "rke2"
	case strings.Contains(version, "-eks-"):
		return "eks"
	case strings.Contains(version, "-gke."):
		return "gke"
	case strings.Contains(version, "+k3s"):
		return "k3s"
	default:
		return "unknown"
	}
}

// IsNKP reports whether the cluster has the NKP namespace, as Radar's own
// ServiceAccount sees it, whatever the signed-in user may read. A denied read
// counts as no. It trusts the namespace cache only once it holds namespaces:
// an empty list may just be unsynced. Otherwise it asks the API once per
// cluster, with a short limit so cluster info never waits on a slow
// namespace read.
func IsNKP(ctx context.Context) bool {
	return isNKP(ctx, BoundOrCurrent(ctx))
}

func isNKP(ctx context.Context, conn *Connection) bool {
	if conn == nil {
		return false
	}
	if cache := conn.ResourceCache(); cache != nil {
		if nsLister := cache.Namespaces(); nsLister != nil {
			if nsList, err := nsLister.List(labels.Everything()); err == nil && len(nsList) > 0 {
				for _, ns := range nsList {
					if ns.Name == k8score.NKPNamespace {
						return true
					}
				}
				return false
			}
		}
	}
	m := &conn.nkpAPIMemo
	m.mu.Lock()
	if m.checked {
		answer := m.answer
		m.mu.Unlock()
		return answer
	}
	generation := m.generation
	m.mu.Unlock()

	client := conn.Client()
	if client == nil {
		return false
	}
	lookupCtx, cancel := context.WithTimeout(ctx, nkpLookupTimeout)
	defer cancel()
	_, err := client.CoreV1().Namespaces().Get(lookupCtx, k8score.NKPNamespace, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsForbidden(err) {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.generation != generation {
		return false
	}
	m.checked, m.answer = true, err == nil
	return m.answer
}

func (c *Connection) invalidatePlatformCache() {
	if c == nil {
		return
	}
	m := &c.nkpAPIMemo
	m.mu.Lock()
	defer m.mu.Unlock()
	m.generation++
	m.checked, m.answer = false, false
}

// InvalidatePlatformCache forgets the installed connection's NKP answer read
// from the API so the next call asks the cluster again.
func InvalidatePlatformCache() {
	Current().invalidatePlatformCache()
}

// IsGKEAutopilot detects if the cluster is GKE Autopilot
func IsGKEAutopilot(ctx context.Context) (bool, error) {
	return isGKEAutopilot(ctx, BoundOrCurrent(ctx), false)
}

// isGKEAutopilot checks node labels, then Autopilot pod annotations.
// controlPlaneGKE means the API server is a GKE build, so a worker without
// GKE node markers doesn't rule Autopilot out.
func isGKEAutopilot(ctx context.Context, conn *Connection, controlPlaneGKE bool) (bool, error) {
	var nodes []corev1.Node
	cache := conn.ResourceCache()
	if cache != nil {
		if nodeLister := cache.Nodes(); nodeLister != nil {
			nodeList, err := nodeLister.List(labels.Everything())
			if err == nil && len(nodeList) > 0 {
				for _, n := range nodeList {
					nodes = append(nodes, *n)
				}
			}
		}
	}

	if client := conn.Client(); len(nodes) == 0 && client != nil {
		nodeList, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{Limit: 1})
		if err == nil && len(nodeList.Items) > 0 {
			nodes = nodeList.Items
		}
	}

	if len(nodes) > 0 {
		node := nodes[0]
		if val, exists := node.Labels["cloud.google.com/gke-autopilot"]; exists && val == "true" {
			return true, nil
		}
		if !controlPlaneGKE && !k8score.IsNodeGKE(node) {
			return false, nil
		}
	}

	// Check pod annotations for Autopilot
	isAutopilot, found := checkAutopilotViaAnnotations(ctx, conn)
	if found {
		return isAutopilot, nil
	}

	return false, nil
}

func checkAutopilotViaAnnotations(ctx context.Context, conn *Connection) (bool, bool) {
	var pods []corev1.Pod
	cache := conn.ResourceCache()
	if cache != nil {
		if podLister := cache.Pods(); podLister != nil {
			podList, err := podLister.Pods("kube-system").List(labels.Everything())
			if err == nil && len(podList) > 0 {
				for i, pod := range podList {
					pods = append(pods, *pod)
					if i >= 9 {
						break
					}
				}
			}
		}
	}

	if client := conn.Client(); len(pods) == 0 && client != nil {
		podList, err := client.CoreV1().Pods("kube-system").List(ctx, metav1.ListOptions{Limit: 10})
		if err == nil {
			pods = podList.Items
		}
	}

	for _, pod := range pods {
		for key := range pod.Annotations {
			if strings.HasPrefix(key, "autopilot.gke.io/") {
				return true, true
			}
		}
	}

	return false, len(pods) > 0
}

func detectPlatformFallback(ctx context.Context, conn *Connection) (string, error) {
	if err := ctx.Err(); err != nil {
		return "unknown", err
	}
	isAutopilot, found := checkAutopilotViaAnnotations(ctx, conn)
	if found && isAutopilot {
		return "gke-autopilot", nil
	}
	return "unknown", nil
}
