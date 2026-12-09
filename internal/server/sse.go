package server

import (
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/perfstats"
	"github.com/skyhook-io/radar/pkg/sveltos"
	topology "github.com/skyhook-io/radar/pkg/topology"
)

// MaxSSEClients limits the number of concurrent SSE connections to prevent resource exhaustion
const MaxSSEClients = 100

const (
	maxColdReportAuthWorkers      = 32
	maxColdReportPending          = 64
	maxColdReportQueuedPerViewer  = 8
	maxColdReportQueuedIdentities = MaxSSEClients
)

type coldReportKey struct {
	admissionID string
	identityKey string
	namespace   string
	exactOnly   bool
}

type coldReportDelivery struct {
	ch    chan SSEEvent
	event SSEEvent
}

type coldReportFlight struct {
	pending []coldReportDelivery
}

type coldReportTask struct {
	key               coldReportKey
	info              ClientInfo
	namespace         string
	group             string
	resource          string
	kind              string
	sourceAdmissionID string
	reportMessageOnly bool
}

type sseClientAuthorizer struct {
	IdentityKey           string
	Authorize             func(group, resource, namespace, verb string) bool
	AuthorizeCached       func(group, resource, namespace, verb string) (allowed, ok bool)
	AuthorizeReport       func(namespace string, exactOnly bool) bool
	AuthorizeReportCached func(namespace string, exactOnly bool) (allowed, ok bool)
}

// SSEBroadcaster manages Server-Sent Events connections
type SSEBroadcaster struct {
	clients    map[chan SSEEvent]ClientInfo
	register   chan clientRegistration
	unregister chan chan SSEEvent
	mu         sync.RWMutex
	stopCh     chan struct{}

	// lastBroadcastMaxEstimated holds the max EstimatedNodes across all
	// per-group topology builds in the most recent broadcast cycle. Drives
	// the debounce ladder (see topologyDebounceFor). It reflects only the
	// currently-active client groups: a sample window over recent builds
	// would let a brief visit to a big namespace keep the debounce
	// sticky-high long after the user filtered to a small one, whereas this
	// settles within one cycle of a namespace switch.
	lastBroadcastMaxEstimated atomic.Int64

	admissionMu     sync.Mutex
	lastAdmissionID string

	// topoTrigger carries broadcast requests to the topology worker. One slot:
	// a request already waiting subsumes any later one, so a full slot means
	// coalesce, not queue.
	//
	// Keeping the build off the caller is load-bearing. It takes seconds on a
	// large cluster, and it used to run on the sole reader of the resource-change
	// channel — the same goroutine that fans k8s_event frames out to clients. For
	// as long as it built, no change was drained and no live update was
	// delivered; past a few seconds per cycle the channel overflows on top of
	// that and changes are lost outright.
	topoTrigger chan struct{}

	// topoBuild is the cycle the worker runs per trigger. A seam for the same
	// reason: the worker's scheduling (what a trigger arriving mid-build does)
	// is otherwise only observable by running real multi-second builds.
	topoBuild func() bool

	// coldReportSem bounds off-loop authorization goroutines for Sveltos
	// ClusterReport frames so a slow SAR never blocks the shared broadcast loop.
	coldReportSem           chan struct{}
	coldReportMu            sync.Mutex
	coldReportInflight      map[coldReportKey]*coldReportFlight
	coldReportQueued        map[coldReportKey]*coldReportFlight
	coldReportQueueByViewer map[string][]*coldReportTask
	coldReportViewerOrder   []string
}

// ClientInfo stores information about a connected client
type ClientInfo struct {
	Namespaces       []string // Filter to specific namespaces (empty = all)
	ViewMode         string   // "full" or "traffic"
	ShowPolicyEffect bool     // Evaluate NetworkPolicies on edges
	// Topology is set for a tab that draws the graph (?topology=1). Only those
	// clients get topology frames and cost a build; every other client gets a
	// topology_status frame in the same cycle instead.
	Topology bool
	// DeniedKinds are cluster-scoped topology kinds (Nodes, PV, StorageClass,
	// NodePool, …) this user can't list, stripped from every topology frame.
	// Resolved once at subscribe time (the request is available there) so the
	// broadcast loop never runs a SAR. nil/empty for users with full access.
	DeniedKinds map[topology.NodeKind]bool
	// Authorize authorizes a per-resource change frame for this client's user
	// via SubjectAccessReview, memoized in a connection-lived TTL cache
	// (keyed by admission ID, independent of the shared permission cache) so a
	// long-lived stream doesn't re-SAR every frame. Bound at subscribe time to
	// the request's user + a connection-lived context, so the broadcast
	// goroutine can gate diff-bearing k8s_event frames per kind without holding a
	// request. nil when no authorizer was wired (defensive / tests) —
	// clientCanSeeChange then falls back to the namespace + denied-kind gate.
	// When auth is disabled the closure is still set and returns true.
	Authorize             func(group, resource, namespace, verb string) bool
	AuthorizeCached       func(group, resource, namespace, verb string) (allowed, ok bool)
	AuthorizeReport       func(namespace string, exactOnly bool) bool
	AuthorizeReportCached func(namespace string, exactOnly bool) (allowed, ok bool)
	AuthIdentityKey       string
}

type clientRegistration struct {
	ch                    chan SSEEvent
	namespaces            []string
	viewMode              string
	showPolicyEffect      bool
	topology              bool
	deniedKinds           map[topology.NodeKind]bool
	authorize             func(group, resource, namespace, verb string) bool
	authorizeCached       func(group, resource, namespace, verb string) (allowed, ok bool)
	authorizeReport       func(namespace string, exactOnly bool) bool
	authorizeReportCached func(namespace string, exactOnly bool) (allowed, ok bool)
	authIdentityKey       string
}

// SSEEvent represents an event to send to clients
type SSEEvent struct {
	Event string `json:"event"` // "topology", "k8s_event", "heartbeat"
	Data  any    `json:"data"`
}

// topologyDebounceFor returns the topology-broadcast debounce duration based
// on the max estimated topology node count across the most recent broadcast
// cycle's per-group builds. Falls back to a crude derivation from total
// resource count before the first broadcast (or when all clients have been
// disconnected for an entire cycle).
//
// Ladder: ≤500 → 1s, ≤2000 → 2s, ≤5000 → 5s, >5000 → 15s. Minimum is 1s by
// design — even at the smallest cluster scale we don't need faster topology
// refreshes than that, and SSE k8s_event frames (which fire immediately, not
// on this debounce) cover the case where the user wants to see individual
// resource state changes in real time.
//
// The lastBroadcastMaxEstimated input reflects only currently-active client
// groups, which means a namespace switch settles within one debounce cycle
// (the next broadcast updates the value, and the cycle after that uses the
// fresh value). A max taken over a sample window of recent builds would
// instead keep a brief stint on a big namespace visible for many cycles
// after the user switched away.
func topologyDebounceFor(lastBroadcastMaxEstimated int64, cache interface{ GetResourceCount() int }) time.Duration {
	estimated := lastBroadcastMaxEstimated
	if estimated == 0 && cache != nil {
		// No broadcasts recorded yet, or no clients connected during the
		// last cycle. Use raw resource count divided by 5 as a crude proxy —
		// most resources don't become topology nodes (events, secrets,
		// configmaps).
		estimated = int64(cache.GetResourceCount()) / 5
	}
	switch {
	case estimated > 5000:
		return 15 * time.Second
	case estimated > 2000:
		return 5 * time.Second
	case estimated > 500:
		return 2 * time.Second
	default:
		return 1 * time.Second
	}
}

// safeSend sends an event to a channel, recovering from panic if the channel is closed
func safeSend(ch chan SSEEvent, event SSEEvent) {
	defer func() {
		recover() // Ignore panic from send on closed channel
	}()
	select {
	case ch <- event:
	default:
		// Channel full, skip. Counted in perfstats so users can see drops
		// in /api/diagnostics without enabling any flag.
		perfstats.IncSSEDrop()
	}
}

// NewSSEBroadcaster creates a new SSE broadcaster
func NewSSEBroadcaster() *SSEBroadcaster {
	b := &SSEBroadcaster{
		clients:       make(map[chan SSEEvent]ClientInfo),
		register:      make(chan clientRegistration),
		unregister:    make(chan chan SSEEvent),
		stopCh:        make(chan struct{}),
		topoTrigger:   make(chan struct{}, 1),
		coldReportSem: make(chan struct{}, maxColdReportAuthWorkers),
	}
	b.topoBuild = func() bool {
		return b.broadcastTopologyUpdate((*topology.Builder).Build)
	}
	return b
}

// Start begins the broadcaster's main loop
func (b *SSEBroadcaster) Start() {
	b.registerContextSwitchProgressCallback()

	// Register for connection state changes (for graceful startup)
	b.registerConnectionStateCallback()

	// Register for CRD discovery completion
	b.registerCRDDiscoveryCallback()

	go b.run()
	go b.topologyWorker(topologyRetryDelay)
	b.startAdmissionWorkers()
	go b.heartbeat()
}

// requestTopologyBroadcast asks the topology worker to run a broadcast cycle.
// Never blocks and never runs the build on the caller's goroutine.
func (b *SSEBroadcaster) requestTopologyBroadcast() {
	select {
	case b.topoTrigger <- struct{}{}:
	default:
		// A request is already queued; it will pick up the current state.
	}
}

// topologyRetryDelay is how long the worker waits before re-arming a trigger it
// consumed while the cluster view was torn down. Reconnect and context switch
// both queue their own trigger, so this only covers the window where neither
// fires — but the token it consumed stood for every request that coalesced into
// it, so dropping it silently strands the graph until the next cluster change.
var topologyRetryDelay = 2 * time.Second

// topologyWorker owns every broadcast build, so concurrent triggers (debounce
// fire, context switch, CRD discovery) coalesce into a single build instead of
// racing several multi-second ones.
func (b *SSEBroadcaster) topologyWorker(retryDelay time.Duration) {
	for {
		select {
		case <-b.stopCh:
			return
		case <-b.topoTrigger:
			if b.topoBuild() || b.ClientCount() == 0 {
				continue
			}
			select {
			case <-b.stopCh:
				return
			case <-time.After(retryDelay):
				b.requestTopologyBroadcast()
			}
		}
	}
}

// registerCRDDiscoveryCallback registers for CRD discovery completion
// When discovery completes, broadcast topology to update the discovery status in UI
func (b *SSEBroadcaster) registerCRDDiscoveryCallback() {
	k8s.OnCRDDiscoveryComplete(func() {
		log.Printf("SSE broadcaster: CRD discovery complete, broadcasting topology update")
		b.requestTopologyBroadcast()
	})
}

func (b *SSEBroadcaster) startAdmissionWorkers() {
	b.admissionMu.Lock()
	defer b.admissionMu.Unlock()

	// The connection observer outlives Stop. A reader started after Stop
	// would race the live broadcaster's reader for the same change channel.
	select {
	case <-b.stopCh:
		return
	default:
	}
	adm, ok := k8s.ServingAdmission()
	if !ok || adm.ID() == b.lastAdmissionID {
		return
	}
	b.lastAdmissionID = adm.ID()
	warmupDone := b.watchDeferredSync(adm)
	go b.watchResourceChanges(adm, warmupDone)
}

// watchDeferredSync waits for deferred informers (secrets, events, etc.) to
// finish syncing and then broadcasts a topology update + deferred_ready event
// so the UI can fill in the missing data (config edges, event counts, etc.).
func (b *SSEBroadcaster) watchDeferredSync(adm k8s.Admission) <-chan struct{} {
	warmupDone := make(chan struct{})
	var deferredDone <-chan struct{}
	if cache := adm.Connection().ResourceCache(); cache != nil {
		deferredDone = cache.DeferredDone()
	}
	if deferredDone == nil {
		close(warmupDone)
		return warmupDone
	}

	go func() {
		select {
		case <-deferredDone:
			// Stopping a retired connection's cache also closes deferredDone, and
			// select picks between ready cases at random.
			if admissionRetired(adm) {
				return
			}
			log.Printf("SSE broadcaster: deferred informers synced, broadcasting topology update")
			b.Broadcast(SSEEvent{
				Event: "deferred_ready",
				Data:  map[string]any{},
			})
			b.requestTopologyBroadcast()
			close(warmupDone)
		case <-b.stopCh:
		case <-adm.Done():
		}
	}()
	return warmupDone
}

// registerConnectionStateCallback registers for connection state changes
// This broadcasts connection_state events to all clients for graceful startup UI
func (b *SSEBroadcaster) registerConnectionStateCallback() {
	k8s.OnConnectionChange(func(status k8s.ConnectionStatus) {
		log.Printf("SSE broadcaster: connection state changed to %q (context=%s, progress=%q)",
			status.State, status.Context, status.ProgressMsg)

		b.Broadcast(SSEEvent{
			Event: "connection_state",
			Data: connectionIdentityFields(status, map[string]any{
				"state":           status.State,
				"context":         status.Context,
				"clusterName":     status.ClusterName,
				"error":           status.Error,
				"errorType":       status.ErrorType,
				"progressMessage": status.ProgressMsg,
				"disconnectedAt":  status.DisconnectedAt,
			}),
		})

		// When we become connected, build and broadcast topology to all clients
		if status.State == k8s.StateConnected {
			b.startAdmissionWorkers()
			log.Printf("SSE broadcaster: connection became connected, scheduling topology broadcast")
			b.requestTopologyBroadcast()
		}
	})
}

func (b *SSEBroadcaster) registerContextSwitchProgressCallback() {
	k8s.OnContextSwitchProgress(func(message string) {
		b.Broadcast(SSEEvent{
			Event: "context_switch_progress",
			Data: map[string]any{
				"message": message,
			},
		})
	})
}

func (b *SSEBroadcaster) broadcastContextChanged(newContext, switchID string) {
	b.mu.RLock()
	clientCount := len(b.clients)
	b.mu.RUnlock()
	log.Printf("SSE broadcaster: broadcasting context_changed to %d clients", clientCount)

	data := map[string]any{"context": newContext}
	if switchID != "" {
		data["switchId"] = switchID
	}
	b.Broadcast(SSEEvent{Event: "context_changed", Data: data})
}

// Stop gracefully shuts down the broadcaster
func (b *SSEBroadcaster) Stop() {
	close(b.stopCh)
}

func (b *SSEBroadcaster) run() {
	for {
		select {
		case <-b.stopCh:
			// Close all client channels
			b.mu.Lock()
			for ch := range b.clients {
				close(ch)
			}
			b.clients = make(map[chan SSEEvent]ClientInfo)
			b.mu.Unlock()
			return

		case reg := <-b.register:
			b.mu.Lock()
			if len(b.clients) >= MaxSSEClients {
				b.mu.Unlock()
				log.Printf("SSE client rejected: max clients (%d) reached", MaxSSEClients)
				close(reg.ch) // Signal rejection by closing the channel
				continue
			}
			b.clients[reg.ch] = ClientInfo{
				Namespaces:            reg.namespaces,
				ViewMode:              reg.viewMode,
				ShowPolicyEffect:      reg.showPolicyEffect,
				Topology:              reg.topology,
				DeniedKinds:           reg.deniedKinds,
				Authorize:             reg.authorize,
				AuthorizeCached:       reg.authorizeCached,
				AuthorizeReport:       reg.authorizeReport,
				AuthorizeReportCached: reg.authorizeReportCached,
				AuthIdentityKey:       reg.authIdentityKey,
			}
			b.mu.Unlock()
			log.Printf("SSE client connected (namespaces=%v, view=%s, topology=%t), total clients: %d", reg.namespaces, reg.viewMode, reg.topology, len(b.clients))

		case ch := <-b.unregister:
			b.mu.Lock()
			if _, ok := b.clients[ch]; ok {
				delete(b.clients, ch)
				close(ch)
			}
			b.mu.Unlock()
			log.Printf("SSE client disconnected, total clients: %d", len(b.clients))
		}
	}
}

// watchResourceChanges listens for K8s resource changes and broadcasts topology updates.
func (b *SSEBroadcaster) watchResourceChanges(adm k8s.Admission, warmupDone <-chan struct{}) {
	conn := adm.Connection()
	cache := conn.ResourceCache()
	if cache == nil {
		return
	}
	changes := cache.Changes()
	if changes == nil {
		return
	}

	// Debounce strategy:
	// - During warmup: critical informers that didn't make the patience
	//   window (e.g. ingresses, jobs, replicasets) plus deferred informers
	//   plus dynamic CRD informers all stream in over the next 10–60s. We
	//   want the topology graph to settle in a few coherent paints, not
	//   jump on every arrival, so we coalesce into 5s windows. The UI is
	//   already on the home view by this point with a "loading more" hint;
	//   the slight delay is preferable to a fidgety graph.
	// - After warmup: scale debounce by the estimated topology node count
	//   from the most recent builds (the same signal driving the in-builder
	//   large-cluster optimizations). Minimum 1s — even at small scale we
	//   don't need faster topology refreshes than that.
	const warmupDebounce = 5 * time.Second
	debounceTimer := time.NewTimer(0)
	defer debounceTimer.Stop()
	<-debounceTimer.C // drain initial timer
	pendingUpdate := false

	for {
		select {
		case <-b.stopCh:
			return

		case <-adm.Done():
			return

		case change, ok := <-changes:
			if !ok {
				return
			}

			if streamsChangeFrame(change) {
				// Resolve the GVR for per-kind authorization. The dynamic cache
				// stamps the exact GVR on the change (disambiguates CRD kind
				// collisions); the typed cache leaves it empty, so resolve from
				// Kind — unambiguous for the well-known typed kinds.
				group, resource := change.Group, change.Resource
				namespace := change.Namespace
				if resource == "" {
					if g, r, clusterScoped, ok := conn.Discovery().ResolveChangeGVR(change.Kind, change.Group); ok {
						group, resource = g, r
						if clusterScoped {
							namespace = ""
						}
					}
				}
				eventData := resourceChangeEventData(change, group)
				reportMessageOnly := group == sveltos.ConfigGroup && resource == "clusterreports" &&
					change.Operation == "update" && k8s.SveltosReportDiffIsMessageOnly(change.Diff)
				b.broadcastResourceChangeWithAdmission(SSEEvent{
					Event: "k8s_event",
					Data:  eventData,
				}, namespace, group, resource, change.Kind, adm.ID(), reportMessageOnly)
			}

			// Schedule debounced topology update. Re-evaluate debounce on
			// every reset so a cluster that grows past a ladder threshold
			// starts coalescing more aggressively without restart, and so
			// a namespace switch (which changes the active client groups
			// and therefore the next broadcast's max estimate) settles
			// within one debounce cycle.
			if !pendingUpdate {
				dur := warmupDebounce
				select {
				case <-warmupDone:
					dur = topologyDebounceFor(b.lastBroadcastMaxEstimated.Load(), cache)
				default:
				}
				debounceTimer.Reset(dur)
				pendingUpdate = true
			}

		case <-debounceTimer.C:
			if pendingUpdate {
				pendingUpdate = false
				b.requestTopologyBroadcast()
			}
		}
	}
}

// gitopsChangeGroups are the API groups whose adds refresh the GitOps table's
// rows and totals. An add carries no diff, so without this a new Application or
// Kustomization would wait for the table's poll.
var gitopsChangeGroups = map[string]bool{
	"argoproj.io":                    true,
	"source.toolkit.fluxcd.io":       true,
	"kustomize.toolkit.fluxcd.io":    true,
	"helm.toolkit.fluxcd.io":         true,
	"notification.toolkit.fluxcd.io": true,
}

func isSveltosDeliveryChange(change k8s.ResourceChange) bool {
	switch change.Group {
	case sveltos.ConfigGroup:
		switch change.Kind {
		case "ClusterProfile", "Profile", "ClusterSummary", "ClusterConfiguration", "ClusterReport":
			return true
		}
	case sveltos.ClusterGroup:
		return change.Kind == "SveltosCluster"
	case sveltos.CAPIGroup:
		return change.Kind == "Cluster"
	}
	return false
}

// streamsChangeFrame reports whether a change is sent as a k8s_event frame.
// Every frame is still gated per client by clientCanSeeChange.
func streamsChangeFrame(change k8s.ResourceChange) bool {
	switch {
	case change.Kind == "Event", change.Operation == "delete", change.Diff != nil, change.NotifySSE:
		return true
	case change.Operation == "add":
		return change.Kind == "Pod" || gitopsChangeGroups[change.Group] || isSveltosDeliveryChange(change)
	}
	return false
}

func resourceChangeEventData(change k8s.ResourceChange, group string) map[string]any {
	eventData := map[string]any{
		"kind":      change.Kind,
		"group":     group,
		"namespace": change.Namespace,
		"name":      change.Name,
		"operation": change.Operation,
	}
	if change.Diff != nil && !(group == sveltos.ConfigGroup && change.Kind == "ClusterReport") {
		eventData["diff"] = map[string]any{
			"fields":  change.Diff.Fields,
			"summary": change.Diff.Summary,
		}
	}
	if change.NotifySSE {
		eventData["notifySSE"] = true
	}
	return eventData
}

// broadcastTopologyUpdate sends the current topology to all clients. Reports
// false when the cluster view was torn down and nothing could be built, so the
// worker can re-arm the trigger it consumed instead of dropping it.
func (b *SSEBroadcaster) broadcastTopologyUpdate(build func(*topology.Builder, topology.BuildOptions) (*topology.Topology, error)) bool {
	adm, ok := k8s.ServingAdmission()
	if !ok {
		return false
	}
	conn := adm.Connection()
	cache := conn.ResourceCache()
	if cache == nil {
		return false
	}

	b.mu.RLock()
	clients := make(map[chan SSEEvent]ClientInfo, len(b.clients))
	maps.Copy(clients, b.clients)
	b.mu.RUnlock()

	if len(clients) == 0 {
		// Forget the last cycle's estimate so a future session doesn't inherit
		// a disconnected session's debounce (a small namespace shouldn't keep a
		// big one's 15s cadence). topologyDebounceFor falls back to the resource-
		// count proxy until the next broadcast records a real estimate.
		b.lastBroadcastMaxEstimated.Store(0)
		return true
	}

	if admissionRetired(adm) {
		return true
	}

	builder := topology.NewBuilder(k8s.NewTopologyResourceProvider(cache)).WithDynamic(k8s.NewTopologyDynamicProvider(conn.DynamicResourceCache(), conn.Discovery()))

	graphClients := make(map[chan SSEEvent]ClientInfo, len(clients))
	statusClients := make(map[chan SSEEvent]ClientInfo, len(clients))
	for ch, info := range clients {
		if info.Topology {
			graphClients[ch] = info
		} else {
			statusClients[ch] = info
		}
	}
	statusEstimated, statusSent := b.publishTopologyStatus(adm, builder, statusClients)
	if len(graphClients) == 0 {
		if statusSent {
			perfstats.IncSSEBroadcast()
		}
		// 0 when every tab filters: the ladder falls back to the resource-count
		// proxy, a pace no faster than those tabs' graphs had.
		b.lastBroadcastMaxEstimated.Store(statusEstimated)
		return true
	}
	clients = graphClients

	// Group clients by namespace filter + viewMode
	// Use comma-separated namespaces string as map key since slices aren't comparable
	// Note: namespaces are pre-sorted at subscription time for consistent grouping
	type clientKey struct {
		namespacesKey    string // comma-separated sorted namespaces
		deniedKindsKey   string // comma-separated sorted denied cluster-scoped kinds
		viewMode         string
		showPolicyEffect bool
	}
	type clientGroup struct {
		namespaces       []string
		showPolicyEffect bool
		deniedKinds      map[topology.NodeKind]bool
		clients          map[chan SSEEvent]ClientInfo
	}
	clientGroups := make(map[clientKey]*clientGroup)
	for ch, info := range clients {
		nsKey := strings.Join(info.Namespaces, ",") // namespaces already sorted at subscribe time
		// Users with identical namespace + cluster-scoped RBAC share one frame;
		// a user denied cluster-scoped kinds gets a distinct, stripped frame
		// rather than the unfiltered bytes of a more-privileged peer.
		key := clientKey{namespacesKey: nsKey, deniedKindsKey: deniedKindsKey(info.DeniedKinds), viewMode: info.ViewMode, showPolicyEffect: info.ShowPolicyEffect}
		if clientGroups[key] == nil {
			clientGroups[key] = &clientGroup{namespaces: info.Namespaces, showPolicyEffect: info.ShowPolicyEffect, deniedKinds: info.DeniedKinds, clients: make(map[chan SSEEvent]ClientInfo)}
		}
		clientGroups[key].clients[ch] = info
	}

	// Build topology for each group and send. Pre-marshal once per group so
	// the same bytes go out to every client in the group (the per-client SSE
	// writer would otherwise re-marshal the same large topology N times).
	// Also gives us a single point to record payload bytes and the max
	// estimated node count across active groups — the latter drives the
	// next cycle's debounce ladder.
	// Status tabs count too: the debounce paces the whole cycle by graph size,
	// so a cycle keeps its pace whichever tabs draw the graph.
	maxEstimated := statusEstimated
	published := false
	for key, group := range clientGroups {
		// Re-checked per group, not just once: a cycle with many groups is
		// many builds long, and every one after the switch is both wrong and
		// time the new cluster's build spends waiting for this one to finish.
		if admissionRetired(adm) {
			return true
		}

		opts := topology.DefaultBuildOptions()
		opts.Namespaces = group.namespaces
		if key.viewMode == "traffic" {
			opts.ViewMode = topology.ViewModeTraffic
		}
		opts.ShowPolicyEffect = group.showPolicyEffect

		topo, err := build(builder, opts)
		if err != nil {
			log.Printf("Error building topology for broadcast: %v", err)
			continue
		}
		if admissionRetired(adm) {
			return true
		}
		topo.StripNodeKinds(group.deniedKinds)

		if int64(topo.EstimatedNodes) > maxEstimated {
			maxEstimated = int64(topo.EstimatedNodes)
		}

		// A synthesized NodeClass kind, cluster-scoped Crossplane XR/MR nodes,
		// and Calico policy nodes each contain independently authorized provider
		// APIs. Regroup against the exact tuples present in this build, then
		// marshal once per effective provider permission set.
		type nodeClassGroup struct {
			allowed        map[topology.SARTuple]bool
			allowedDynamic map[topology.SARTuple]bool
			allowedCalico  map[topology.SARTuple]bool
			allowedSecrets map[topology.SARTuple]bool
			channels       []chan SSEEvent
		}
		nodeClassGroups := make(map[string]*nodeClassGroup)
		for ch, info := range group.clients {
			authorize := nodeClassAuthorizer(info.Authorize)
			allowed := authorizedNodeClassTuples(topo, authorize)
			allowedDynamic := authorizedClusterScopedDynamicTuples(topo, authorize)
			allowedCalico := authorizedCalicoPolicyTuples(topo, info.Authorize)
			allowedSecrets := authorizedSecretTuples(topo, info.Authorize)
			authKey := nodeClassTuplesKey(allowed) + "\x02" + nodeClassTuplesKey(allowedDynamic) + "\x03" + sarTuplesKey(allowedCalico) + "\x04" + sarTuplesKey(allowedSecrets)
			if nodeClassGroups[authKey] == nil {
				nodeClassGroups[authKey] = &nodeClassGroup{allowed: allowed, allowedDynamic: allowedDynamic, allowedCalico: allowedCalico, allowedSecrets: allowedSecrets}
			}
			nodeClassGroups[authKey].channels = append(nodeClassGroups[authKey].channels, ch)
		}
		for _, authGroup := range nodeClassGroups {
			filtered := cloneTopology(topo)
			filtered.StripNodeClassesExcept(authGroup.allowed)
			filtered.StripClusterScopedDynamicExcept(authGroup.allowedDynamic)
			filtered.StripCalicoPoliciesExcept(authGroup.allowedCalico)
			filtered.StripSecretsExcept(authGroup.allowedSecrets)
			data, marshalErr := json.Marshal(filtered)
			if marshalErr != nil {
				log.Printf("Error marshaling topology for broadcast: %v", marshalErr)
				continue
			}
			perfstats.RecordTopologyPayload(len(data))
			event := SSEEvent{Event: "topology", Data: json.RawMessage(data)}
			for _, ch := range authGroup.channels {
				safeSend(ch, event)
			}
			published = true
		}
	}

	// One broadcast cycle = one debounce fire that reached clients. Counted on
	// the way out rather than on entry so a cycle abandoned for the previous
	// cluster, or one where every group's build errored, isn't reported as a
	// broadcast that happened.
	if published || statusSent {
		perfstats.IncSSEBroadcast()
	}

	// Store the max for the next cycle's debounce decision. Stored even
	// when maxEstimated stayed 0 (eg. every build errored) — that just
	// falls through to the bootstrap proxy in topologyDebounceFor.
	b.lastBroadcastMaxEstimated.Store(maxEstimated)
	return true
}

// publishTopologyStatus sends topology_status to the clients that don't draw
// the graph, in the cycle that would otherwise have built theirs. Those tabs
// read it for the large-cluster prompt and CRD discovery state, and treat its
// arrival after context_changed as the new cluster being ready, as a topology
// frame was. Only an all-namespace scope can require a namespace filter, so
// all filtered tabs share one frame and cost no size scan. Returns the
// all-namespace size estimate, 0 when every such tab filters, and whether any
// frame was sent.
func (b *SSEBroadcaster) publishTopologyStatus(adm k8s.Admission, builder *topology.Builder, clients map[chan SSEEvent]ClientInfo) (int64, bool) {
	var frames [2]*SSEEvent
	var estimated int64
	sent := false
	for ch, info := range clients {
		i := 0
		if len(info.Namespaces) > 0 {
			i = 1
		}
		if frames[i] == nil {
			frame, n, err := topologyStatusFrame(builder, info.Namespaces)
			if err != nil {
				log.Printf("Error computing topology status for broadcast: %v", err)
				return estimated, sent
			}
			frames[i] = &SSEEvent{Event: "topology_status", Data: frame}
			estimated = max(estimated, int64(n))
		}
		if admissionRetired(adm) {
			return estimated, sent
		}
		safeSend(ch, *frames[i])
		sent = true
	}
	return estimated, sent
}

func topologyStatusFrame(builder *topology.Builder, namespaces []string) (json.RawMessage, int, error) {
	opts := topology.DefaultBuildOptions()
	opts.Namespaces = namespaces
	status, err := builder.Status(opts)
	if err != nil {
		return nil, 0, err
	}
	frame, err := json.Marshal(status)
	return frame, status.EstimatedNodes, err
}

func admissionRetired(adm k8s.Admission) bool {
	select {
	case <-adm.Done():
		return true
	default:
		return false
	}
}

// deniedKindsKey builds a stable grouping key from a denied-kinds set so that
// clients with the same effective cluster-scoped RBAC share a pre-marshaled
// frame. Empty (full access) collapses to "" — the common case.
func deniedKindsKey(deny map[topology.NodeKind]bool) string {
	if len(deny) == 0 {
		return ""
	}
	kinds := make([]string, 0, len(deny))
	for k := range deny {
		kinds = append(kinds, string(k))
	}
	sort.Strings(kinds)
	return strings.Join(kinds, ",")
}

// nodeClassAuthorizer narrows the per-kind change authorizer to the exact
// provider resource carried by a NodeClass topology node. NodeClass kinds are
// cluster-scoped and unbounded (one CRD per provider), so the gate must ask
// about the node's own group/resource rather than a finite kind table. A nil
// authorizer fails closed: an unwired caller must not widen NodeClass
// visibility.
func nodeClassAuthorizer(authorize func(group, resource, namespace, verb string) bool) func(topology.SARTuple) bool {
	return func(tuple topology.SARTuple) bool {
		if authorize == nil {
			return false
		}
		return authorize(tuple.Group, tuple.Resource, "", "list")
	}
}

func authorizedNodeClassTuples(topo *topology.Topology, authorize func(topology.SARTuple) bool) map[topology.SARTuple]bool {
	allowed := make(map[topology.SARTuple]bool)
	if authorize == nil {
		return allowed
	}
	for _, tuple := range topo.NodeClassRBACTuples() {
		if authorize(tuple) {
			allowed[tuple] = true
		}
	}
	return allowed
}

func authorizedClusterScopedDynamicTuples(topo *topology.Topology, authorize func(topology.SARTuple) bool) map[topology.SARTuple]bool {
	allowed := make(map[topology.SARTuple]bool)
	if authorize == nil {
		return allowed
	}
	for _, tuple := range topo.ClusterScopedDynamicRBACTuples() {
		if authorize(tuple) {
			allowed[tuple] = true
		}
	}
	return allowed
}

// authorizedCalicoPolicyTuples applies the client's exact API-group and
// namespace authorization to the Calico policy identities present in a
// topology. A missing authorizer authorizes nothing, matching how the NodeClass
// and cluster-scoped dynamic filters treat it.
func authorizedCalicoPolicyTuples(topo *topology.Topology, authorize func(group, resource, namespace, verb string) bool) map[topology.SARTuple]bool {
	allowed := make(map[topology.SARTuple]bool)
	if topo == nil || authorize == nil {
		return allowed
	}
	for _, tuple := range topo.CalicoPolicyRBACTuples() {
		if authorize(tuple.Group, tuple.Resource, tuple.Namespace, "list") {
			allowed[tuple] = true
		}
	}
	return allowed
}

func sarTuplesKey(tuples map[topology.SARTuple]bool) string {
	if len(tuples) == 0 {
		return ""
	}
	keys := make([]string, 0, len(tuples))
	for tuple := range tuples {
		keys = append(keys, tuple.Group+"\x00"+tuple.Resource+"\x00"+tuple.Namespace)
	}
	sort.Strings(keys)
	return strings.Join(keys, "\x01")
}

func nodeClassTuplesKey(tuples map[topology.SARTuple]bool) string {
	if len(tuples) == 0 {
		return ""
	}
	keys := make([]string, 0, len(tuples))
	for tuple := range tuples {
		keys = append(keys, tuple.Group+"\x00"+tuple.Resource)
	}
	sort.Strings(keys)
	return strings.Join(keys, "\x01")
}

func cloneTopology(topo *topology.Topology) *topology.Topology {
	if topo == nil {
		return nil
	}
	clone := *topo
	clone.Nodes = append([]topology.Node(nil), topo.Nodes...)
	clone.Edges = append([]topology.Edge(nil), topo.Edges...)
	return &clone
}

// heartbeat sends periodic heartbeats to keep connections alive
func (b *SSEBroadcaster) heartbeat() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-b.stopCh:
			return
		case <-ticker.C:
			b.Broadcast(SSEEvent{
				Event: "heartbeat",
				Data: map[string]any{
					"time": time.Now().Unix(),
				},
			})
		}
	}
}

// premarshalEventData serializes event.Data to json.RawMessage once, before
// fan-out, so the per-client SSE writer emits the same bytes to every connected
// client instead of reflection-marshaling the identical payload N times (once
// per tab). Frames whose Data is already json.RawMessage (the topology path)
// pass through untouched. A marshal error leaves Data as-is — the per-client
// writer then surfaces it via its existing error path.
func premarshalEventData(event SSEEvent) SSEEvent {
	if _, ok := event.Data.(json.RawMessage); ok {
		return event
	}
	data, err := json.Marshal(event.Data)
	if err != nil {
		return event
	}
	event.Data = json.RawMessage(data)
	return event
}

// Broadcast sends an event to all connected clients
func (b *SSEBroadcaster) Broadcast(event SSEEvent) {
	event = premarshalEventData(event)
	b.mu.RLock()
	defer b.mu.RUnlock()

	for ch := range b.clients {
		safeSend(ch, event)
	}
}

// broadcastResourceChange sends a per-resource change frame (k8s_event, which
// can carry a spec/data diff) only to clients whose RBAC permits the resource.
// clientCanSeeChange requires the client's filtered namespace set to include a
// namespaced change, then SAR-checks list on the exact (group, resource) — in
// that namespace, or cluster-wide for a cluster-scoped change — so a viewer who
// can list pods but not Secrets in a namespace never receives a Secret diff.
//
// The group/resource come from the change's GVR (dynamic cache) or are resolved
// from its Kind (typed cache); an empty resource means the kind couldn't be
// resolved and the frame fails closed for authenticated clients. Only a client
// subscribed without an authorizer falls back to the coarser namespace +
// denied-kind check.
//
// Clients are snapshotted under the lock, then authorized + sent WITHOUT it: an
// authorization can miss the per-user memo and do a SAR round-trip, and holding
// b.mu across that would stall registrations and other broadcasts. safeSend
// tolerates a channel closed by a concurrent Unsubscribe after the snapshot.
func (b *SSEBroadcaster) broadcastResourceChange(event SSEEvent, namespace, group, resource, kind string) {
	b.broadcastResourceChangeWithAdmission(event, namespace, group, resource, kind, k8s.ServingConnectionID(), false)
}

func (b *SSEBroadcaster) broadcastResourceChangeWithAdmission(event SSEEvent, namespace, group, resource, kind, sourceAdmissionID string, reportMessageOnly bool) {
	event = premarshalEventData(event)

	type target struct {
		ch   chan SSEEvent
		info ClientInfo
	}
	b.mu.RLock()
	targets := make([]target, 0, len(b.clients))
	for ch, info := range b.clients {
		targets = append(targets, target{ch: ch, info: info})
	}
	b.mu.RUnlock()

	isSveltosReport := group == sveltos.ConfigGroup && resource == "clusterreports"
	for _, t := range targets {
		if !isSveltosReport || (t.info.Authorize == nil && t.info.AuthorizeReport == nil && t.info.AuthorizeReportCached == nil) {
			if clientCanSeeChange(t.info, namespace, group, resource, kind) {
				safeSend(t.ch, event)
			}
			continue
		}
		if namespace != "" && t.info.Namespaces != nil && !slices.Contains(t.info.Namespaces, namespace) {
			continue
		}
		// Fast path: cached allow/deny decisions deliver or drop inline without
		// consuming a cold report authorization worker slot.
		if t.info.AuthorizeReportCached != nil {
			if allowed, ok := t.info.AuthorizeReportCached(namespace, reportMessageOnly); ok {
				if allowed {
					safeSend(t.ch, event)
				}
				continue
			}
		} else if t.info.AuthorizeCached != nil && !reportMessageOnly {
			if allowed, ok := t.info.AuthorizeCached(group, resource, namespace, "list"); ok {
				if allowed {
					safeSend(t.ch, event)
				}
				continue
			}
		}
		b.dispatchReportChange(t.ch, t.info, event, namespace, group, resource, kind, sourceAdmissionID, reportMessageOnly)
	}
}

func (b *SSEBroadcaster) dispatchReportChange(ch chan SSEEvent, info ClientInfo, event SSEEvent, namespace, group, resource, kind, sourceAdmissionID string, reportMessageOnly bool) {
	idKey := info.AuthIdentityKey
	if idKey == "" {
		idKey = fmt.Sprintf("ch:%p", ch)
	}
	key := coldReportKey{
		admissionID: sourceAdmissionID,
		identityKey: idKey,
		namespace:   namespace,
		exactOnly:   reportMessageOnly,
	}

	task := &coldReportTask{
		key:               key,
		info:              info,
		namespace:         namespace,
		group:             group,
		resource:          resource,
		kind:              kind,
		sourceAdmissionID: sourceAdmissionID,
		reportMessageOnly: reportMessageOnly,
	}

	b.coldReportMu.Lock()
	if b.coldReportInflight == nil {
		b.coldReportInflight = make(map[coldReportKey]*coldReportFlight)
	}
	if flight, exists := b.coldReportInflight[key]; exists {
		if len(flight.pending) < maxColdReportPending {
			flight.pending = append(flight.pending, coldReportDelivery{ch: ch, event: event})
		} else {
			perfstats.IncSSEDrop()
		}
		b.coldReportMu.Unlock()
		return
	}
	if flight, exists := b.coldReportQueued[key]; exists {
		if len(flight.pending) < maxColdReportPending {
			flight.pending = append(flight.pending, coldReportDelivery{ch: ch, event: event})
		} else {
			perfstats.IncSSEDrop()
		}
		b.coldReportMu.Unlock()
		return
	}
	sem := b.coldReportSem
	if sem != nil {
		select {
		case sem <- struct{}{}:
		default:
			if b.coldReportQueued == nil {
				b.coldReportQueued = make(map[coldReportKey]*coldReportFlight)
			}
			if b.coldReportQueueByViewer == nil {
				b.coldReportQueueByViewer = make(map[string][]*coldReportTask)
			}
			q, viewerQueued := b.coldReportQueueByViewer[idKey]
			if (!viewerQueued && len(b.coldReportQueueByViewer) >= maxColdReportQueuedIdentities) || len(q) >= maxColdReportQueuedPerViewer {
				b.coldReportMu.Unlock()
				perfstats.IncSSEDrop()
				return
			}
			b.coldReportQueued[key] = &coldReportFlight{
				pending: []coldReportDelivery{{ch: ch, event: event}},
			}
			b.coldReportQueueByViewer[idKey] = append(q, task)
			if !viewerQueued {
				b.coldReportViewerOrder = append(b.coldReportViewerOrder, idKey)
			}
			b.coldReportMu.Unlock()
			return
		}
	}
	flight := &coldReportFlight{
		pending: []coldReportDelivery{{ch: ch, event: event}},
	}
	b.coldReportInflight[key] = flight
	b.coldReportMu.Unlock()

	go b.runColdReportWorker(sem, task, flight)
}

func (b *SSEBroadcaster) runColdReportWorker(sem chan struct{}, task *coldReportTask, flight *coldReportFlight) {
	if sem != nil {
		defer func() { <-sem }()
	}
	for task != nil && flight != nil {
		b.executeColdReportTask(task, flight)
		task, flight = b.dequeueNextColdReportTask()
	}
}

func (b *SSEBroadcaster) executeColdReportTask(task *coldReportTask, flight *coldReportFlight) {
	if b.stopCh != nil {
		select {
		case <-b.stopCh:
			b.coldReportMu.Lock()
			delete(b.coldReportInflight, task.key)
			b.coldReportMu.Unlock()
			return
		default:
		}
	}
	if task.sourceAdmissionID != "" && k8s.ServingConnectionID() != task.sourceAdmissionID {
		b.coldReportMu.Lock()
		delete(b.coldReportInflight, task.key)
		b.coldReportMu.Unlock()
		return
	}
	b.coldReportMu.Lock()
	hasActive := false
	b.mu.RLock()
	for _, item := range flight.pending {
		if _, ok := b.clients[item.ch]; ok {
			hasActive = true
			break
		}
	}
	b.mu.RUnlock()
	if !hasActive {
		delete(b.coldReportInflight, task.key)
		b.coldReportMu.Unlock()
		return
	}
	b.coldReportMu.Unlock()
	var allowed bool
	switch {
	case task.info.AuthorizeReport != nil:
		allowed = task.info.AuthorizeReport(task.namespace, task.reportMessageOnly)
	case task.reportMessageOnly:
		allowed = false
	default:
		allowed = clientCanSeeChange(task.info, task.namespace, task.group, task.resource, task.kind)
	}

	b.coldReportMu.Lock()
	pending := flight.pending
	delete(b.coldReportInflight, task.key)
	b.coldReportMu.Unlock()

	if !allowed {
		return
	}
	if b.stopCh != nil {
		select {
		case <-b.stopCh:
			return
		default:
		}
	}
	if task.sourceAdmissionID != "" && k8s.ServingConnectionID() != task.sourceAdmissionID {
		return
	}
	for _, item := range pending {
		b.mu.RLock()
		_, active := b.clients[item.ch]
		b.mu.RUnlock()
		if active {
			safeSend(item.ch, item.event)
		}
	}
}

func (b *SSEBroadcaster) dequeueNextColdReportTask() (*coldReportTask, *coldReportFlight) {
	if b.stopCh != nil {
		select {
		case <-b.stopCh:
			return nil, nil
		default:
		}
	}
	b.coldReportMu.Lock()
	defer b.coldReportMu.Unlock()
	for len(b.coldReportViewerOrder) > 0 {
		idKey := b.coldReportViewerOrder[0]
		b.coldReportViewerOrder = b.coldReportViewerOrder[1:]
		q := b.coldReportQueueByViewer[idKey]
		if len(q) == 0 {
			delete(b.coldReportQueueByViewer, idKey)
			continue
		}
		task := q[0]
		q = q[1:]
		if len(q) > 0 {
			b.coldReportQueueByViewer[idKey] = q
			b.coldReportViewerOrder = append(b.coldReportViewerOrder, idKey)
		} else {
			delete(b.coldReportQueueByViewer, idKey)
		}
		flight := b.coldReportQueued[task.key]
		delete(b.coldReportQueued, task.key)
		if flight == nil {
			continue
		}
		b.coldReportInflight[task.key] = flight
		return task, flight
	}
	return nil, nil
}

// clientCanSeeChange reports whether a client's RBAC allows a change frame for
// the given (namespace, group, resource, kind).
func clientCanSeeChange(info ClientInfo, namespace, group, resource, kind string) bool {
	if info.Authorize == nil {
		// No authorizer wired (tests / defensive): fall back to the namespace +
		// topology-denied-kind gate.
		if namespace != "" {
			return info.Namespaces == nil || slices.Contains(info.Namespaces, namespace)
		}
		return !info.DeniedKinds[topology.NodeKind(kind)]
	}

	if namespace != "" {
		// Namespaced change: must see the namespace (nil = all) AND hold read on
		// this kind within it.
		if info.Namespaces != nil && !slices.Contains(info.Namespaces, namespace) {
			return false
		}
		if resource == "" {
			return false // unresolved kind under auth — fail closed
		}
		return info.Authorize(group, resource, namespace, "list")
	}

	// Cluster-scoped change (no namespace): require the cluster-scoped read.
	if resource == "" {
		return false
	}
	return info.Authorize(group, resource, "", "list")
}

// Subscribe adds a new SSE client. Returns nil if max clients reached.
// authorize gates per-kind change frames for the client's user (may be nil in
// tests / when no authorizer is wired).
func (b *SSEBroadcaster) Subscribe(namespaces []string, viewMode string, deniedKinds map[topology.NodeKind]bool, authorize func(group, resource, namespace, verb string) bool, showPolicyEffect, wantsTopology bool) chan SSEEvent {
	return b.subscribeWithAuthorizer(namespaces, viewMode, deniedKinds, sseClientAuthorizer{Authorize: authorize}, showPolicyEffect, wantsTopology)
}

func (b *SSEBroadcaster) subscribeWithAuthorizer(namespaces []string, viewMode string, deniedKinds map[topology.NodeKind]bool, authz sseClientAuthorizer, showPolicyEffect, wantsTopology bool) chan SSEEvent {
	// Check client count before creating the channel to fail fast
	b.mu.RLock()
	clientCount := len(b.clients)
	b.mu.RUnlock()

	if clientCount >= MaxSSEClients {
		log.Printf("SSE subscription rejected: max clients (%d) reached", MaxSSEClients)
		return nil
	}

	// Sort namespaces once at subscription time for consistent grouping during broadcasts.
	// Preserve nil (all namespaces) vs empty slice (no access) — they have different semantics.
	var sortedNs []string
	if namespaces != nil {
		sortedNs = make([]string, len(namespaces))
		copy(sortedNs, namespaces)
		sort.Strings(sortedNs)
	}

	ch := make(chan SSEEvent, 10)
	b.register <- clientRegistration{
		ch:                    ch,
		namespaces:            sortedNs,
		viewMode:              viewMode,
		showPolicyEffect:      showPolicyEffect,
		topology:              wantsTopology,
		deniedKinds:           deniedKinds,
		authorize:             authz.Authorize,
		authorizeCached:       authz.AuthorizeCached,
		authorizeReport:       authz.AuthorizeReport,
		authorizeReportCached: authz.AuthorizeReportCached,
		authIdentityKey:       authz.IdentityKey,
	}
	return ch
}

// Unsubscribe removes an SSE client
func (b *SSEBroadcaster) Unsubscribe(ch chan SSEEvent) {
	b.unregister <- ch
}

// ClientCount returns the number of connected SSE clients.
func (b *SSEBroadcaster) ClientCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.clients)
}

// HandleSSE is the HTTP handler for the SSE endpoint
func (b *SSEBroadcaster) HandleSSE(w http.ResponseWriter, r *http.Request, deniedKinds map[topology.NodeKind]bool, authorize func(group, resource, namespace, verb string) bool) {
	b.handleSSEWithAuthorizer(w, r, deniedKinds, sseClientAuthorizer{Authorize: authorize})
}

func (b *SSEBroadcaster) handleSSEWithAuthorizer(w http.ResponseWriter, r *http.Request, deniedKinds map[topology.NodeKind]bool, authz sseClientAuthorizer) {
	// Set SSE headers
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // Disable nginx buffering

	// Get filters from query
	namespaces := parseNamespaces(r.URL.Query())
	viewMode := r.URL.Query().Get("view")
	if viewMode == "" {
		viewMode = "full"
	}
	policyEffect := r.URL.Query().Get("policyEffect") == "true"
	// Only a tab that draws the graph asks for topology frames; the rest get
	// topology_status. An older UI never talks to this server (the UI ships
	// with it, and Radar Hub embeds the newest UI), so absent means no frames.
	wantsTopology := r.URL.Query().Get("topology") == "1"

	// Ensure we can flush
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming not supported", http.StatusInternalServerError)
		return
	}

	// Subscribe to events
	eventCh := b.subscribeWithAuthorizer(namespaces, viewMode, deniedKinds, authz, policyEffect, wantsTopology)
	if eventCh == nil {
		http.Error(w, "Too many SSE connections", http.StatusServiceUnavailable)
		return
	}
	defer b.Unsubscribe(eventCh)

	// Send current connection state immediately so client knows current status
	status := k8s.GetConnectionStatus()
	connData, err := json.Marshal(connectionIdentityFields(status, map[string]any{
		"state":           status.State,
		"context":         status.Context,
		"clusterName":     status.ClusterName,
		"error":           status.Error,
		"errorType":       status.ErrorType,
		"progressMessage": status.ProgressMsg,
		"disconnectedAt":  status.DisconnectedAt,
	}))
	if err == nil {
		fmt.Fprintf(w, "event: connection_state\ndata: %s\n\n", connData)
		flusher.Flush()
	}

	// Send the initial topology, or for a tab that doesn't draw the graph its
	// status, immediately (only if connected)
	if adm, ok := k8s.ServingAdmission(); status.State == k8s.StateConnected && ok {
		conn := adm.Connection()
		builder := topology.NewBuilder(k8s.NewTopologyResourceProvider(conn.ResourceCache())).WithDynamic(k8s.NewTopologyDynamicProvider(conn.DynamicResourceCache(), conn.Discovery()))
		if !wantsTopology {
			if frame, _, err := topologyStatusFrame(builder, namespaces); err != nil {
				log.Printf("SSE: failed to compute initial topology status: %v", err)
			} else if !admissionRetired(adm) {
				fmt.Fprintf(w, "event: topology_status\ndata: %s\n\n", frame)
				flusher.Flush()
			}
		} else {
			opts := topology.DefaultBuildOptions()
			opts.Namespaces = namespaces
			if viewMode == "traffic" {
				opts.ViewMode = topology.ViewModeTraffic
			}
			opts.ShowPolicyEffect = policyEffect
			if topo, err := builder.Build(opts); err == nil && !admissionRetired(adm) {
				topo.StripNodeKinds(deniedKinds)
				topo.StripNodeClassesExcept(authorizedNodeClassTuples(topo, nodeClassAuthorizer(authz.Authorize)))
				topo.StripClusterScopedDynamicExcept(authorizedClusterScopedDynamicTuples(topo, nodeClassAuthorizer(authz.Authorize)))
				topo.StripCalicoPoliciesExcept(authorizedCalicoPolicyTuples(topo, authz.Authorize))
				topo.StripSecretsExcept(authorizedSecretTuples(topo, authz.Authorize))
				data, marshalErr := json.Marshal(topo)
				if marshalErr != nil {
					log.Printf("SSE: failed to marshal initial topology: %v", marshalErr)
				} else {
					fmt.Fprintf(w, "event: topology\ndata: %s\n\n", data)
					flusher.Flush()
				}
			}
		}
	}

	// Stream events
	for {
		select {
		case <-r.Context().Done():
			return
		case event, ok := <-eventCh:
			if !ok {
				return
			}
			// Frames are pre-marshaled to json.RawMessage once before fan-out
			// (premarshalEventData), so for the common case write the shared
			// bytes directly — re-marshaling here would re-serialize the same
			// payload for every connected client. Fall back to marshaling for
			// any frame that wasn't pre-marshaled.
			var data []byte
			var err error
			if raw, ok := event.Data.(json.RawMessage); ok {
				data = raw
			} else {
				data, err = json.Marshal(event.Data)
			}
			if err != nil {
				// Log the error and notify client instead of silently dropping
				log.Printf("SSE: failed to marshal event %q: %v", event.Event, err)
				errorData, _ := json.Marshal(map[string]string{
					"error":      "Failed to serialize event data",
					"event_type": event.Event,
				})
				fmt.Fprintf(w, "event: error\ndata: %s\n\n", errorData)
				flusher.Flush()
				continue
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event.Event, data)
			flusher.Flush()
		}
	}
}

func authorizedSecretTuples(topo *topology.Topology, authorize func(group, resource, namespace, verb string) bool) map[topology.SARTuple]bool {
	allowed := map[topology.SARTuple]bool{}
	if authorize == nil {
		return allowed
	}
	tuples := topo.SecretRBACTuples()
	clusterWide := len(tuples) > 0 && authorize("", "secrets", "", "list")
	for _, tuple := range tuples {
		if clusterWide || authorize("", "secrets", tuple.Namespace, "list") {
			allowed[tuple] = true
		}
	}
	return allowed
}
