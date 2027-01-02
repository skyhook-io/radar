package server

import (
	"crypto/sha256"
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
	"github.com/skyhook-io/radar/internal/readscope"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/perfstats"
	"github.com/skyhook-io/radar/pkg/sveltos"
	topology "github.com/skyhook-io/radar/pkg/topology"
)

// MaxSSEClients limits the number of concurrent SSE connections to prevent resource exhaustion
const MaxSSEClients = 100

// SSEBroadcaster manages Server-Sent Events connections
type SSEBroadcaster struct {
	clients    map[chan SSEEvent]ClientInfo
	register   chan clientRegistration
	unregister chan chan SSEEvent
	mu         sync.RWMutex
	stopCh     chan struct{}

	// fanoutMu orders a handover barrier after every fan-out that may
	// have selected the old stream before its successor registered.
	// Fan-outs hold it for reading across snapshot and send; a drain
	// waiter takes it for writing before queueing its barrier.
	fanoutMu sync.RWMutex
	// handoverDrains is guarded by mu. There is at most one waiter per
	// replaced stream; a newer replacement updates the waiter's target
	// instead of starting another goroutine.
	handoverDrains map[chan SSEEvent]*handoverDrain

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
}

// ClientInfo stores information about a connected client
type ClientInfo struct {
	Namespaces       []string // Filter to specific namespaces (empty = all)
	ViewMode         string   // Deprecated; kept for subscription request compatibility (legacy ?view=traffic uses resources)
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
	Authorize func(group, resource, namespace, verb string) bool
	// streamID identifies this subscription to a replacement. owner is
	// the authenticated username (empty when auth is off), so one user
	// cannot queue a drain barrier on another user's stream.
	streamID string
	owner    string
}

// sseSubscription is the request to register one SSE stream.
type sseSubscription struct {
	namespaces       []string
	viewMode         string
	showPolicyEffect bool
	topology         bool
	deniedKinds      map[topology.NodeKind]bool
	authorize        func(group, resource, namespace, verb string) bool
	streamID         string
	handoverFrom     string
	owner            string
}

type clientRegistration struct {
	sseSubscription
	ch chan SSEEvent
}

// handoverDrain is the one outstanding barrier waiter for an old
// stream. A newer handover replaces successorID and wakes it.
type handoverDrain struct {
	successorID string
	wake        chan struct{}
}

// handoverDrained tells the browser which replacement reached the end
// of the old stream's queue. Stale barriers for abandoned successors
// are ignored by the client.
type handoverDrained struct {
	For string `json:"for"`
}

// SSEEvent represents an event to send to clients
type SSEEvent struct {
	Event        string `json:"event"` // "topology", "k8s_event", "heartbeat"
	Data         any    `json:"data"`
	topologyHash [sha256.Size]byte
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
		clients:        make(map[chan SSEEvent]ClientInfo),
		register:       make(chan clientRegistration),
		unregister:     make(chan chan SSEEvent),
		stopCh:         make(chan struct{}),
		topoTrigger:    make(chan struct{}, 1),
		handoverDrains: make(map[chan SSEEvent]*handoverDrain),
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
				"state":            status.State,
				"context":          status.Context,
				"clusterName":      status.ClusterName,
				"error":            status.Error,
				"errorType":        status.ErrorType,
				"progressMessage":  status.ProgressMsg,
				"disconnectedAt":   status.DisconnectedAt,
				"autoRetryStopped": status.AutoRetryStopped,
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
			b.handoverDrains = make(map[chan SSEEvent]*handoverDrain)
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
			b.clients[reg.ch] = ClientInfo{Namespaces: reg.namespaces, ViewMode: reg.viewMode, ShowPolicyEffect: reg.showPolicyEffect, Topology: reg.topology, DeniedKinds: reg.deniedKinds, Authorize: reg.authorize, streamID: reg.streamID, owner: reg.owner}
			b.mu.Unlock()
			log.Printf("SSE client connected (namespaces=%v, view=%s, topology=%t), total clients: %d", reg.namespaces, reg.viewMode, reg.topology, len(b.clients))
			if reg.handoverFrom != "" {
				b.requestHandoverDrain(reg.handoverFrom, reg.streamID, reg.owner)
			}

		case ch := <-b.unregister:
			b.mu.Lock()
			if _, ok := b.clients[ch]; ok {
				delete(b.clients, ch)
				close(ch)
				if pending := b.handoverDrains[ch]; pending != nil {
					delete(b.handoverDrains, ch)
					select {
					case pending.wake <- struct{}{}:
					default:
					}
				}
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
				b.broadcastResourceChange(SSEEvent{
					Event: "k8s_event",
					Data:  eventData,
				}, namespace, group, resource, change.Kind)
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

// streamsChangeFrame reports whether a change is sent as a k8s_event frame.
// Every frame is still gated per client by clientCanSeeChange.
func streamsChangeFrame(change k8s.ResourceChange) bool {
	switch {
	case change.Kind == "Event", change.Operation == "delete", change.Diff != nil:
		return true
	case change.Operation == "add":
		return change.Kind == "Pod" ||
			(change.Kind == "VerticalPodAutoscaler" && change.Group == "autoscaling.k8s.io") ||
			gitopsChangeGroups[change.Group] ||
			sveltos.IsWatchedResource(change.Group, change.Resource)
	case change.Operation == "update":
		// Their open pages show resize steps and error messages that no diff
		// covers. Adding those to the claim diff would put a timeline row on
		// every retry.
		return change.Kind == "PersistentVolumeClaim" || change.Kind == "PersistentVolume"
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
	if change.Diff != nil {
		eventData["diff"] = map[string]any{
			"fields":  change.Diff.Fields,
			"summary": change.Diff.Summary,
		}
	}
	return eventData
}

// broadcastTopologyUpdate sends the current topology to all clients. Reports
// false when the cluster view was torn down and nothing could be built, so the
// worker can re-arm the trigger it consumed instead of dropping it.
func (b *SSEBroadcaster) broadcastTopologyUpdate(build func(*topology.Builder, topology.BuildOptions) (*topology.Topology, error)) bool {
	b.fanoutMu.RLock()
	defer b.fanoutMu.RUnlock()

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

	// Group clients by namespace filter + RBAC + policyEffect
	// Use comma-separated namespaces string as map key since slices aren't comparable
	// Note: namespaces are pre-sorted at subscription time for consistent grouping
	type clientKey struct {
		namespacesKey    string // comma-separated sorted namespaces
		deniedKindsKey   string // comma-separated sorted denied cluster-scoped kinds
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
		key := clientKey{namespacesKey: nsKey, deniedKindsKey: deniedKindsKey(info.DeniedKinds), showPolicyEffect: info.ShowPolicyEffect}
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
	for _, group := range clientGroups {
		// Re-checked per group, not just once: a cycle with many groups is
		// many builds long, and every one after the switch is both wrong and
		// time the new cluster's build spends waiting for this one to finish.
		if admissionRetired(adm) {
			return true
		}

		opts := topology.DefaultBuildOptions()
		opts.Namespaces = group.namespaces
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
			allowed               map[topology.SARTuple]bool
			allowedDynamic        map[topology.SARTuple]bool
			allowedCalico         map[topology.SARTuple]bool
			allowedSecrets        map[topology.SARTuple]bool
			allowedKueueWorkloads map[topology.SARTuple]bool
			channels              []chan SSEEvent
		}
		nodeClassGroups := make(map[string]*nodeClassGroup)
		secretTuples := topo.SecretRBACTuples()
		kueueTuples := topo.KueueWorkloadRBACTuples()
		for ch, info := range group.clients {
			authorize := nodeClassAuthorizer(info.Authorize)
			allowed := authorizedNodeClassTuples(topo, authorize)
			allowedDynamic := authorizedClusterScopedDynamicTuples(topo, authorize)
			allowedCalico := authorizedCalicoPolicyTuples(topo, info.Authorize)
			allowedSecrets := authorizedNamespacedSSETuples(secretTuples, "", "secrets", info.Authorize)
			allowedKueueWorkloads := authorizedNamespacedSSETuples(kueueTuples, kueueGroup, "workloads", info.Authorize)
			authKey := nodeClassTuplesKey(allowed) + "\x02" + nodeClassTuplesKey(allowedDynamic) + "\x03" + sarTuplesKey(allowedCalico) + "\x04" + sarTuplesKey(allowedSecrets) + "\x05" + sarTuplesKey(allowedKueueWorkloads)
			if nodeClassGroups[authKey] == nil {
				nodeClassGroups[authKey] = &nodeClassGroup{allowed: allowed, allowedDynamic: allowedDynamic, allowedCalico: allowedCalico, allowedSecrets: allowedSecrets, allowedKueueWorkloads: allowedKueueWorkloads}
			}
			nodeClassGroups[authKey].channels = append(nodeClassGroups[authKey].channels, ch)
		}
		for _, authGroup := range nodeClassGroups {
			filtered := cloneTopology(topo)
			filtered.StripNodeClassesExcept(authGroup.allowed)
			filtered.StripClusterScopedDynamicExcept(authGroup.allowedDynamic)
			filtered.StripCalicoPoliciesExcept(authGroup.allowedCalico)
			filtered.StripSecretsExcept(authGroup.allowedSecrets)
			filtered.StripKueueWorkloadsExcept(authGroup.allowedKueueWorkloads)
			data, fingerprint, marshalErr := topologyFrame(filtered)
			if marshalErr != nil {
				log.Printf("Error marshaling topology for broadcast: %v", marshalErr)
				continue
			}
			perfstats.RecordTopologyPayload(len(data))
			event := SSEEvent{Event: "topology", Data: data, topologyHash: fingerprint}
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
	b.fanoutMu.RLock()
	defer b.fanoutMu.RUnlock()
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
	event = premarshalEventData(event)
	b.fanoutMu.RLock()
	defer b.fanoutMu.RUnlock()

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

	for _, t := range targets {
		if clientCanSeeChange(t.info, namespace, group, resource, kind) {
			safeSend(t.ch, event)
		}
	}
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

// subscribe adds a new SSE client. Returns nil if max clients reached.
// The request's authorize callback gates per-kind change frames (it may be nil
// in tests / when no authorizer is wired). run starts a replacement's drain
// waiter only after inserting the successor into b.clients.
func (b *SSEBroadcaster) subscribe(req sseSubscription) chan SSEEvent {
	// Check client count before creating the channel to fail fast.
	b.mu.RLock()
	clientCount := len(b.clients)
	b.mu.RUnlock()

	if clientCount >= MaxSSEClients {
		log.Printf("SSE subscription rejected: max clients (%d) reached", MaxSSEClients)
		return nil
	}

	// Sort namespaces once at subscription time for consistent grouping during broadcasts.
	// Preserve nil (all namespaces) vs empty slice (no access) — they have different semantics.
	if req.namespaces != nil {
		sorted := make([]string, len(req.namespaces))
		copy(sorted, req.namespaces)
		sort.Strings(sorted)
		req.namespaces = sorted
	}

	ch := make(chan SSEEvent, 10)
	b.register <- clientRegistration{ch: ch, sseSubscription: req}
	return ch
}

const sseHandoverDrainWait = 30 * time.Second

// requestHandoverDrain coalesces replacement requests for one old stream. It
// is called by run after the successor is registered. Ownership is part of the
// lookup: a stream id alone is not permission to drain another user's stream.
func (b *SSEBroadcaster) requestHandoverDrain(from, successorID, owner string) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.handoverDrains == nil {
		b.handoverDrains = make(map[chan SSEEvent]*handoverDrain)
	}
	var target chan SSEEvent
	for ch, info := range b.clients {
		if info.streamID == from && info.owner == owner {
			target = ch
			break
		}
	}
	if target == nil {
		return
	}

	if pending := b.handoverDrains[target]; pending != nil {
		pending.successorID = successorID
		select {
		case pending.wake <- struct{}{}:
		default:
		}
		return
	}
	pending := &handoverDrain{successorID: successorID, wake: make(chan struct{}, 1)}
	b.handoverDrains[target] = pending
	go b.deliverHandoverDrain(target, pending)
}

// deliverHandoverDrain queues a barrier behind every frame already in the old
// stream's channel. The old handler flushes frames in order, so receiving the
// barrier proves those queued frames reached the browser. Before queueing, the
// fanout writer lock waits for every broadcast that may have snapshotted the
// old stream before its replacement registered. After that boundary, every
// broadcast includes the successor. A newer replacement wakes this waiter to
// send one barrier for the latest successor instead of leaving another
// goroutine behind.
func (b *SSEBroadcaster) deliverHandoverDrain(target chan SSEEvent, pending *handoverDrain) {
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
		_ = recover()
		b.mu.Lock()
		if b.handoverDrains[target] == pending {
			delete(b.handoverDrains, target)
		}
		b.mu.Unlock()
	}()

	for {
		b.fanoutMu.Lock()
		b.fanoutMu.Unlock()

		b.mu.RLock()
		expected := pending.successorID
		current := b.handoverDrains[target] == pending
		b.mu.RUnlock()
		if !current {
			return
		}
		select {
		case <-b.stopCh:
			return
		default:
		}

		timer = time.NewTimer(sseHandoverDrainWait)
		select {
		case target <- SSEEvent{Event: "handover_drained", Data: handoverDrained{For: expected}}:
			timer.Stop()
			timer = nil
			b.mu.Lock()
			current = b.handoverDrains[target] == pending
			if current && pending.successorID == expected {
				delete(b.handoverDrains, target)
				b.mu.Unlock()
				return
			}
			b.mu.Unlock()
			if !current {
				return
			}
		case <-pending.wake:
			timer.Stop()
			timer = nil
		case <-timer.C:
			timer = nil
			b.mu.Lock()
			current = b.handoverDrains[target] == pending
			if !current {
				b.mu.Unlock()
				return
			}
			if pending.successorID == expected {
				delete(b.handoverDrains, target)
				b.mu.Unlock()
				return
			}
			b.mu.Unlock()
		case <-b.stopCh:
			return
		}
	}
}

// validSSEStreamID keeps client-supplied subscription ids bounded and
// comparable as plain opaque tokens.
func validSSEStreamID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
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
	streamID := r.URL.Query().Get("stream_id")
	if !validSSEStreamID(streamID) {
		streamID = ""
	}
	handoverFrom := r.URL.Query().Get("handover_from")
	if !validSSEStreamID(handoverFrom) {
		handoverFrom = ""
	}
	owner := ""
	if user := pkgauth.UserFromContext(r.Context()); user != nil {
		owner = user.Username
	}

	// Ensure we can flush
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming not supported", http.StatusInternalServerError)
		return
	}

	// Subscribe to events
	eventCh := b.subscribe(sseSubscription{
		namespaces:       namespaces,
		viewMode:         viewMode,
		showPolicyEffect: policyEffect,
		topology:         wantsTopology,
		deniedKinds:      deniedKinds,
		authorize:        authorize,
		streamID:         streamID,
		handoverFrom:     handoverFrom,
		owner:            owner,
	})
	if eventCh == nil {
		http.Error(w, "Too many SSE connections", http.StatusServiceUnavailable)
		return
	}
	defer b.Unsubscribe(eventCh)

	// Send current connection state immediately so client knows current status
	status := k8s.GetConnectionStatus()
	connFields := map[string]any{
		"state":            status.State,
		"context":          status.Context,
		"clusterName":      status.ClusterName,
		"error":            status.Error,
		"errorType":        status.ErrorType,
		"progressMessage":  status.ProgressMsg,
		"disconnectedAt":   status.DisconnectedAt,
		"autoRetryStopped": status.AutoRetryStopped,
	}
	if handoverFrom != "" {
		connFields["handoverDrain"] = true
	}
	connData, err := json.Marshal(connectionIdentityFields(status, connFields))
	if err == nil {
		fmt.Fprintf(w, "event: connection_state\ndata: %s\n\n", connData)
		flusher.Flush()
	}

	var lastTopology [sha256.Size]byte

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
			opts.ShowPolicyEffect = policyEffect
			if topo, err := builder.Build(opts); err == nil && !admissionRetired(adm) {
				topo.StripNodeKinds(deniedKinds)
				topo.StripNodeClassesExcept(authorizedNodeClassTuples(topo, nodeClassAuthorizer(authorize)))
				topo.StripClusterScopedDynamicExcept(authorizedClusterScopedDynamicTuples(topo, nodeClassAuthorizer(authorize)))
				topo.StripCalicoPoliciesExcept(authorizedCalicoPolicyTuples(topo, authorize))
				topo.StripSecretsExcept(authorizedSecretTuples(topo, authorize))
				topo.StripKueueWorkloadsExcept(authorizedKueueWorkloadTuples(topo, authorize))
				data, fingerprint, marshalErr := topologyFrame(topo)
				if marshalErr != nil {
					log.Printf("SSE: failed to marshal initial topology: %v", marshalErr)
				} else {
					lastTopology = fingerprint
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
			// A slow subscriber may miss a queued frame. Compare only with
			// the last graph this stream wrote, never the last one built.
			switch event.Event {
			case "context_changed":
				lastTopology = [sha256.Size]byte{}
			case "topology":
				if event.topologyHash != ([sha256.Size]byte{}) && event.topologyHash == lastTopology {
					continue
				}
				lastTopology = event.topologyHash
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
	return authorizedNamespacedSSETuples(topo.SecretRBACTuples(), "", "secrets", authorize)
}

func authorizedKueueWorkloadTuples(topo *topology.Topology, authorize func(group, resource, namespace, verb string) bool) map[topology.SARTuple]bool {
	return authorizedNamespacedSSETuples(topo.KueueWorkloadRBACTuples(), kueueGroup, "workloads", authorize)
}

func authorizedNamespacedSSETuples(tuples []topology.SARTuple, group, resource string, authorize func(group, resource, namespace, verb string) bool) map[topology.SARTuple]bool {
	allowed := map[topology.SARTuple]bool{}
	if authorize == nil || len(tuples) == 0 {
		return allowed
	}
	if authorize(group, resource, "", "list") {
		// A cluster-wide grant doesn't reach protected namespaces; the
		// per-namespace check there refuses people who are blocked.
		var protected string
		if group == "" && resource == "secrets" {
			protected = k8s.ProtectedNamespace()
		}
		for _, tuple := range tuples {
			if protected == "" || protected != tuple.Namespace || authorize(group, resource, tuple.Namespace, "list") {
				allowed[tuple] = true
			}
		}
		return allowed
	}
	namespaces := make([]string, 0, len(tuples))
	for _, tuple := range tuples {
		namespaces = append(namespaces, tuple.Namespace)
	}
	permitted, _, _ := readscope.PartitionAccess(namespaces, func(ns string) (bool, bool) {
		return authorize(group, resource, ns, "list"), true
	})
	for _, ns := range permitted {
		allowed[topology.SARTuple{Group: group, Resource: resource, Namespace: ns}] = true
	}
	return allowed
}
