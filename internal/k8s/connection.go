package k8s

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/skyhook-io/radar/internal/portforward"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/ownership/cachesource"

	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// Connection owns the clients, config, discovery, permissions, informer
// caches, metrics history, timeline and automatic port-forwards for one cluster context. A switch installs a new
// connection, so a request that captures one keeps the same clients and resource mapping
// even if a switch lands mid-request. A rebuild on the same clients (rescope, recovery)
// also starts from a new one, so state built for the old admission stays there.
type Connection struct {
	config  *rest.Config
	clients *sharedKubernetesClients
	// ownServiceAccount reports whether config is Radar's in-cluster
	// ServiceAccount rather than a kubeconfig (and not --fake-in-cluster).
	ownServiceAccount                        bool
	contextName, contextBinding, clusterName string
	contextNamespace                         string
	forwardOnce                              sync.Once
	forwards                                 *portforward.Manager
	closeOnce                                sync.Once
	// closed stays installed after a failed open or auth demotion so Retry keeps
	// its target; nothing may publish into it or report its permissions then.
	closed            atomic.Bool
	timelineOnce      sync.Once
	timelineBinding   *timeline.StoreBinding
	scopeOverride     string // guarded by clientMu
	perms             atomic.Pointer[permissionState]
	cache             atomic.Pointer[connectionCache]
	dynamicCache      atomic.Pointer[connectionDynamicCache]
	discovery         atomic.Pointer[ResourceDiscovery]
	metricsMu         sync.Mutex
	metricsHistory    atomic.Pointer[MetricsHistoryStore]
	metricsClosed     bool
	ownershipOnce     sync.Once
	ownership         *cachesource.Source
	integrations      atomic.Pointer[integrationSlot]
	serverVersionMemo serverVersionMemo
	nkpAPIMemo        nkpAPIMemo
	// clusterUID is the kube-system namespace UID, read once per connection.
	// A failed read is retried after clusterUIDNegativeTTL.
	clusterUID        atomic.Pointer[string]
	clusterUIDRetryAt atomic.Int64
	// id is the ID of the connection's latest admission, written under
	// connectionStatusMu. Each admission gets a new one, so an ID from before
	// a retirement is refused even if the same build is admitted again.
	id   string
	done chan struct{}
	// apiUnreachableSince is when this admission's API server stopped
	// answering reachability checks; zero while it answers. Written under
	// connectionStatusMu and reset on each admission.
	apiUnreachableSince time.Time

	// dynamicSyncPollInterval is set only by test fixtures.
	dynamicSyncPollInterval time.Duration
}

type integrationSlot struct {
	set io.Closer
}

// Close stops the connection's workers, in dependency order and once. Each step
// runs even if an earlier one panics. Only the timeline waits: a persistent
// store must finish writing before the same database or file is opened again.
func (c *Connection) Close() {
	if c == nil {
		return
	}
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		// Capabilities and probe results describe a cluster this connection no
		// longer serves; in-flight probes publish into the detached state.
		c.ResetPermissions()
		if slot := c.integrations.Swap(nil); slot != nil && slot.set != nil {
			safeReset("integrations", func() { _ = slot.set.Close() })
		}
		safeReset("automatic port-forwards", func() { c.PortForwards().Close() })
		safeReset("metrics history", c.closeMetricsHistory)
		safeReset("dynamic resource cache", c.closeDynamicResourceCache)
		safeReset("resource cache", c.closeResourceCache)
		safeReset("timeline", func() {
			// A build closed before it captures a binding must not claim a later one.
			c.timelineOnce.Do(func() {})
			c.timelineBinding.Close()
		})
	})
}

func (c *Connection) captureTimeline() *timeline.StoreBinding {
	if c == nil {
		return nil
	}
	c.timelineOnce.Do(func() { c.timelineBinding = timeline.CaptureStore() })
	return c.timelineBinding
}

func (c *Connection) InitTimeline(cfg timeline.StoreConfig) error {
	return c.captureTimeline().InitStore(cfg)
}

// TimelineStore returns the timeline store owned by this connection's binding.
// A closed connection returns nil rather than reading a newer connection's
// process-global store.
func (c *Connection) TimelineStore() timeline.EventStore {
	if c == nil || c.closed.Load() {
		return nil
	}
	binding := c.captureTimeline()
	if binding == nil {
		return nil
	}
	if binding.Retired() {
		if c.closed.Load() {
			return nil
		}
		return timeline.GetStore()
	}
	return binding.Store()
}

func (c *Connection) Integrations() io.Closer {
	if c == nil {
		return nil
	}
	if slot := c.integrations.Load(); slot != nil {
		return slot.set
	}
	return nil
}

// IsInstalled reports whether c is the installed connection. Unlike
// StillBound it holds before the first admission, while Radar starts.
func IsInstalled(c *Connection) bool {
	return c != nil && Current() == c
}

// Current returns the installed connection, or nil before the first install.
// A caller that needs more than one of its clients or fields takes it once, so
// they all come from the same install.
func Current() *Connection {
	return installedConn.Load()
}

// BoundOrCurrent returns the request's connection, falling back to the installed
// connection for callers that have not bound one.
func BoundOrCurrent(ctx context.Context) *Connection {
	if ctx != nil {
		if a, bound := ctx.Value(connectionKey{}).(Admission); bound {
			return a.conn
		}
	}
	return Current()
}

func installedConnectionLocked(config *rest.Config, clients *sharedKubernetesClients) *Connection {
	return &Connection{
		config:            config,
		clients:           clients,
		ownServiceAccount: kubeconfigMode == "in-cluster",
		contextName:       contextName,
		contextBinding:    contextBinding,
		clusterName:       clusterName,
		contextNamespace:  contextNamespace,
		scopeOverride:     namespaceScopeOverride,
	}
}

// newCandidateLocked installs a build on prepared clients after the previous
// admission has retired and its resources have closed.
func newCandidateLocked(config *rest.Config, clients *sharedKubernetesClients, scopeOverride string) *Connection {
	namespaceScopeOverride = scopeOverride
	next := installedConnectionLocked(config, clients)
	installedConn.Store(next)
	return next
}

func newCandidateOnCurrentClients(scopeOverride string) *Connection {
	clientMu.Lock()
	defer clientMu.Unlock()
	previous := Current()
	return newCandidateLocked(previous.config, previous.clients, scopeOverride)
}

// fresh returns a new, unadmitted connection on the same clients, with no
// discovery, permissions, informer caches, metrics history or forwards yet.
func (c *Connection) fresh() *Connection {
	if c == nil {
		return &Connection{}
	}
	return &Connection{
		config:            c.config,
		clients:           c.clients,
		ownServiceAccount: c.ownServiceAccount,
		contextName:       c.contextName,
		contextBinding:    c.contextBinding,
		clusterName:       c.clusterName,
		contextNamespace:  c.contextNamespace,
		scopeOverride:     c.scopeOverride,
	}
}

func (c *Connection) Client() *kubernetes.Clientset {
	if c == nil || c.clients == nil {
		return nil
	}
	return c.clients.clientset
}

// ClientInterface returns the clientset as kubernetes.Interface, or an untyped
// nil when there is none. Store this rather than Client() in an interface: a
// nil *Clientset wrapped in one is non-nil, so downstream "client == nil"
// guards never fire and the first API call panics.
func (c *Connection) ClientInterface() kubernetes.Interface {
	if client := c.Client(); client != nil {
		return client
	}
	return nil
}

// Config returns the connection's REST config, shared by every holder: copy it
// (ConfigCopy) before changing anything.
func (c *Connection) Config() *rest.Config {
	if c == nil {
		return nil
	}
	return c.config
}

func (c *Connection) ConfigCopy() *rest.Config {
	if c.Config() == nil {
		return nil
	}
	return rest.CopyConfig(c.config)
}

// Dynamic returns the dynamic client, or an untyped nil (see ClientInterface).
func (c *Connection) Dynamic() dynamic.Interface {
	if c == nil || c.clients == nil {
		return nil
	}
	return c.clients.dynamic
}

func (c *Connection) DiscoveryClient() *discovery.DiscoveryClient {
	if c == nil || c.clients == nil {
		return nil
	}
	return c.clients.discovery
}

// InformerClient returns the clientset the informer cache lists and watches
// through. It shares Client()'s transport (auth observer, request deadlines)
// but has its own rate limiter, so informer LIST/WATCH bursts never queue
// request handlers. Falls back to Client() when there is none (tests that
// install only a request client).
func (c *Connection) InformerClient() kubernetes.Interface {
	if c.Client() != nil && c.clients.informerClientset != nil {
		return c.clients.informerClientset
	}
	return c.ClientInterface()
}

// InformerDynamicClient is InformerClient for the dynamic cache and the
// startup list probes.
func (c *Connection) InformerDynamicClient() dynamic.Interface {
	if c.Dynamic() != nil && c.clients.informerDynamic != nil {
		return c.clients.informerDynamic
	}
	return c.Dynamic()
}

// ClientGeneration identifies the client bundle, which a rebuild on the same
// clients keeps: the auth transport embeds it, and a reconnect under the same
// context name, possibly to another cluster, gets a new one.
func (c *Connection) ClientGeneration() uint64 {
	if c == nil || c.clients == nil {
		return 0
	}
	return c.clients.generation
}

func (c *Connection) ContextName() string {
	if c == nil {
		return ""
	}
	return c.contextName
}

func (c *Connection) ContextBinding() string {
	if c == nil {
		return ""
	}
	return c.contextBinding
}

func (c *Connection) ClusterName() string {
	if c == nil {
		return ""
	}
	return c.clusterName
}

func (c *Connection) ContextNamespace() string {
	if c == nil {
		return ""
	}
	return c.contextNamespace
}

// Discovery returns the API discovery built for this connection, or nil until
// its first build finishes.
func (c *Connection) Discovery() *ResourceDiscovery {
	if c == nil {
		return nil
	}
	return c.discovery.Load()
}

// ID returns the connection ID it was admitted with, or "" if never admitted.
func (c *Connection) ID() string {
	if c == nil {
		return ""
	}
	connectionStatusMu.RLock()
	defer connectionStatusMu.RUnlock()
	return c.id
}

func (c *Connection) PortForwards() *portforward.Manager {
	if c == nil {
		return nil
	}
	c.forwardOnce.Do(func() { c.forwards = portforward.NewManager(c.ClientInterface(), c.Config(), c.ContextName()) })
	return c.forwards
}
