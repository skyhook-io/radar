// Package k8score provides a shared Kubernetes resource caching layer built on
// SharedInformers. It is designed to be imported by both Radar (the Explorer
// desktop app) and skyhook-connector (the in-cluster agent), extracting the
// common informer setup, transform, lister, and change-notification logic.
//
// This package has NO imports of any internal/ package. Application-specific
// behavior (timeline recording, noisy-resource filtering, diff computation)
// is injected via callbacks in CacheConfig.
package k8score

import (
	"log"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

// ResourceType identifies a Kubernetes resource type tracked by the cache.
type ResourceType = string

const (
	Pods                     ResourceType = "pods"
	Services                 ResourceType = "services"
	Nodes                    ResourceType = "nodes"
	Namespaces               ResourceType = "namespaces"
	ConfigMaps               ResourceType = "configmaps"
	Secrets                  ResourceType = "secrets"
	Events                   ResourceType = "events"
	PersistentVolumeClaims   ResourceType = "persistentvolumeclaims"
	PersistentVolumes        ResourceType = "persistentvolumes"
	Deployments              ResourceType = "deployments"
	DaemonSets               ResourceType = "daemonsets"
	StatefulSets             ResourceType = "statefulsets"
	ReplicaSets              ResourceType = "replicasets"
	Ingresses                ResourceType = "ingresses"
	IngressClasses           ResourceType = "ingressclasses"
	Jobs                     ResourceType = "jobs"
	CronJobs                 ResourceType = "cronjobs"
	HorizontalPodAutoscalers ResourceType = "horizontalpodautoscalers"
	StorageClasses           ResourceType = "storageclasses"
	PodDisruptionBudgets     ResourceType = "poddisruptionbudgets"
	NetworkPolicies          ResourceType = "networkpolicies"
	ServiceAccounts          ResourceType = "serviceaccounts"
	Roles                    ResourceType = "roles"
	ClusterRoles             ResourceType = "clusterroles"
	RoleBindings             ResourceType = "rolebindings"
	ClusterRoleBindings      ResourceType = "clusterrolebindings"
	LimitRanges              ResourceType = "limitranges"
	ResourceQuotas           ResourceType = "resourcequotas"
)

// Operation constants for resource change events.
const (
	OpAdd    = "add"
	OpUpdate = "update"
	OpDelete = "delete"
)

// ResourceChange represents a resource change event from an informer callback.
type ResourceChange struct {
	Kind      string // "Service", "Deployment", "Pod", etc.
	Namespace string
	Name      string
	UID       string
	Operation string    // "add", "update", "delete"
	Diff      *DiffInfo // Diff details for updates (optional)

	// Group and Resource carry the GVR coordinates for per-kind RBAC
	// authorization of change frames. Populated by the dynamic cache (which
	// knows the exact GVR, disambiguating CRD kind collisions like
	// EC2NodeClass vs a synthesized NodeClass); left empty by the typed cache,
	// whose kinds are well-known and unambiguously resolvable from Kind alone.
	// Resource is the plural REST name (e.g. "secrets", "deployments").
	Group    string
	Resource string

	// Existing marks an add from a watch's first list: the object was there
	// before that watch started, however recently it was created. Not set for
	// Kubernetes Events.
	Existing bool
}

// DiffInfo contains the diff details for an update operation.
type DiffInfo struct {
	Fields  []FieldChange `json:"fields"`
	Summary string        `json:"summary"`
}

// FieldChange represents a single field that changed.
type FieldChange struct {
	Path     string `json:"path"`
	OldValue any    `json:"oldValue"`
	NewValue any    `json:"newValue"`
}

// OwnerInfo represents the owner/controller of a resource, as its
// ownerReference names it.
type OwnerInfo struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	APIVersion string `json:"apiVersion,omitempty"`
	UID        string `json:"uid,omitempty"`
}

// ResourceScope describes the access scope for a single resource type.
// An empty Namespace means cluster-wide access; a non-empty Namespace means
// the informer is restricted to that namespace.
type ResourceScope struct {
	Enabled   bool   // false = no informer (denied or not requested)
	Namespace string // empty = cluster-wide
}

// CacheConfig holds configuration for creating a ResourceCache.
type CacheConfig struct {
	// Client is the Kubernetes clientset used to create informers.
	Client kubernetes.Interface

	// ResourceTypes lists the resource types to watch. Each key is a
	// ResourceType constant (e.g., Pods, Services). Only types present
	// in this map with a true value will have informers created.
	//
	// Combined with NamespaceScoped+Namespace this gives a single uniform
	// scope for every enabled informer. For mixed scopes (some kinds
	// cluster-wide, some namespace-scoped), use ResourceScopes instead.
	ResourceTypes map[string]bool

	// ResourceScopes optionally specifies per-kind enablement and scope.
	// When non-nil this takes precedence over ResourceTypes,
	// NamespaceScoped, and Namespace — each kind is enabled (or not) and
	// scoped (cluster-wide or to a single namespace) independently.
	//
	// This exists so callers that probe access per kind (e.g. to handle
	// users with cluster-wide permission for a few resources but only
	// namespaced permission for the rest) can wire each informer to the
	// scope it actually has, instead of falling back to all-or-nothing.
	ResourceScopes map[string]ResourceScope

	// ResourceScopeNamespaces optionally expands a namespace-scoped
	// ResourceScopes entry to multiple namespaces. It is keyed by the same
	// resource type strings as ResourceScopes. A kind with cluster-wide scope
	// ignores this field; a namespaced kind with multiple entries starts one
	// informer per namespace and exposes a union lister.
	ResourceScopeNamespaces map[string][]string

	// DeferredTypes lists resource types whose informers sync in the
	// background after critical informers complete. Their listers return
	// nil until sync finishes. If nil, no resources are deferred.
	DeferredTypes map[string]bool

	// OnReceived is called for every non-Event resource change before any
	// filtering (noisy checks, suppress-initial-adds). Used for metrics
	// tracking. May be nil.
	OnReceived func(kind string)

	// OnTransform is called immediately before DropManagedFields strips an
	// informer object (managed fields, heavy annotations, and Helm release
	// Secret values, which become digests). Callers may inspect the object
	// but must not mutate it. May be nil.
	OnTransform func(obj any)

	// OnObservedChange is called for every non-Event resource change after diff
	// computation, including changes excluded by noisy filtering or initial-add
	// suppression. It is intended for internal state reconciliation that must
	// follow every transformed informer version. May be nil.
	OnObservedChange func(change ResourceChange, obj, oldObj any)

	// OnChange is called for each non-Event resource change that survives
	// filtering, before the channel send. It receives the change plus
	// the raw new and old objects for application-specific processing
	// (e.g., timeline recording). May be nil.
	OnChange func(change ResourceChange, obj, oldObj any)

	// OnEventChange is called for K8s Event resource changes. Events use
	// a separate handler path (no noisy filtering, no diff computation).
	// May be nil.
	OnEventChange func(obj any, op string)

	// OnDrop is called when a change is dropped (channel full, noisy filter, etc.).
	// Parameters: kind, namespace, name, reason, operation. May be nil.
	OnDrop func(kind, ns, name, reason, op string)

	// ComputeDiff is called for update operations to compute a diff between
	// old and new objects. Returns nil if no meaningful changes. May be nil.
	ComputeDiff func(kind string, oldObj, newObj any) *DiffInfo

	// IsNoisyResource returns true if this resource change should skip both the
	// OnChange callback and the changes channel. Both noise filters report
	// drops through OnDrop when configured. May be nil to skip this filter.
	IsNoisyResource func(kind, name, op string) bool

	// IsNoisyUpdate optionally filters non-Event updates that pass IsNoisyResource.
	// Both objects are read-only informer values. Returning true skips OnChange
	// and the channel send, but not ComputeDiff or OnObservedChange.
	IsNoisyUpdate func(oldObj, newObj any) bool

	// ChannelSize is the buffer size for the changes channel. Defaults to 10000.
	ChannelSize int

	// NamespaceScoped restricts informers to a single namespace.
	// When true, Namespace must be set.
	NamespaceScoped bool
	Namespace       string

	// SuppressInitialAdds, when true, keeps what the initial sync loads from
	// OnChange, for a consumer that reads the store once IsSyncComplete()
	// returns true. Before that no add reaches OnChange. After it, a first
	// list's objects do only for kinds that were still loading (deferred or
	// slow). Some of a slow kind's may have arrived before it and not been
	// delivered, so read its store too once it has synced.
	// In Radar mode this is false (Radar's callback decides per-add).
	// In connector mode this is true.
	SuppressInitialAdds bool

	// SyncTimeout is a hard cap on the critical-informer wait. When it
	// fires, unsynced critical informers are promoted to deferred and the
	// cache returns. Always applies, including when PatienceWindow is set
	// — in that case it acts as a backstop so a permanently-stuck informer
	// doesn't trap the caller forever. Zero means wait indefinitely.
	SyncTimeout time.Duration

	// PatienceWindow is the soft deadline after which the cache returns as
	// soon as MinimalSet (below) is fully synced. Critical informers not in
	// MinimalSet that are still syncing are promoted to deferred so the
	// caller can render a useful first paint while the rest stream in.
	//
	// When 0 or when MinimalSet is empty, this falls back to the legacy
	// behavior controlled by SyncTimeout.
	PatienceWindow time.Duration

	// MinimalSet is the subset of critical resource types (keyed by
	// ResourceType, e.g. Pods, Services) that the application considers
	// the irreducible minimum for a useful first render. Once these are
	// synced AND the patience window has elapsed, NewResourceCache
	// returns even if other critical informers are still syncing.
	//
	// Keys must reference types also present in ResourceTypes. Members
	// that are deferred or absent are ignored.
	MinimalSet map[string]bool

	// SyncProgress is invoked roughly every second during the critical
	// sync phase, and once more when first paint is ready. `synced` and
	// `total` count critical informers; `minimalReady` is true when the
	// minimal set is satisfied AND the patience window has elapsed (i.e.
	// the cache is about to return on the partial-paint path).
	// Application code uses this to drive a "loading X of Y" indicator.
	SyncProgress func(synced, total int, minimalReady bool)

	// DeferredSyncTimeout caps how long we wait for deferred informers to
	// finish syncing before giving up. When the deadline fires, deferredDone
	// is closed and deferredFailed is set so any still-unsynced types return
	// 403 from HTTP handlers instead of perpetual 503s. Synced types are
	// unaffected. Zero means wait indefinitely.
	DeferredSyncTimeout time.Duration

	// OnInformersStarted is invoked once, after all critical informers have
	// been started and per-informer tracking is registered, but before the
	// blocking Phase-1 sync wait. It hands callers the cache while it is
	// still syncing so they can serve per-kind progressive reads (see
	// KindReadiness). The handle is fully constructed but NOT synced —
	// callers must gate reads on per-kind readiness, never assume complete
	// listers. May be nil. Not called on the no-enabled-resources path
	// (the cache returns already-complete there).
	OnInformersStarted func(*ResourceCache)

	// DebugSyncDelays artificially delays the start of the named informers
	// (keyed by informer key, e.g. "pods") — a development seam for
	// exercising the progressive-readiness window on fast clusters. Never
	// set in production paths.
	DebugSyncDelays map[string]time.Duration

	// Clock dates each informer's InformerWatchedSince boundary. time.Now
	// when nil.
	Clock func() time.Time

	// ListPageSize, when > 0, makes high-cardinality informers fetch their
	// initial LIST in pages of this size via a consistent (resourceVersion="")
	// read instead of one unpaginated response. This mitigates response-read
	// timeouts and memory spikes during initial sync on very large clusters
	// where WatchList streaming isn't available — when it is, client-go streams
	// the initial state and this path is never exercised. 0 (the default)
	// keeps the standard factory behavior. Only kinds flagged in
	// buildInformerSetups (currently Pods, ReplicaSets) paginate.
	ListPageSize int64

	// DebugEvents enables verbose event debug logging.
	DebugEvents bool

	// Logger is used for log output. If nil, the standard logger is used.
	Logger *log.Logger

	// TimingLogger is called to emit startup timing lines. May be nil.
	TimingLogger func(format string, args ...any)
}

// ---------------------------------------------------------------------------
// Dynamic (CRD / unstructured) cache types
// ---------------------------------------------------------------------------

// CRDDiscoveryStatus represents the state of CRD discovery.
type CRDDiscoveryStatus string

const (
	CRDDiscoveryIdle       CRDDiscoveryStatus = "idle"        // Not started
	CRDDiscoveryInProgress CRDDiscoveryStatus = "discovering" // Discovery in progress
	CRDDiscoveryComplete   CRDDiscoveryStatus = "ready"       // Discovery complete
)

type DynamicObservationState string

const (
	DynamicObservationUnwatched   DynamicObservationState = "unwatched"
	DynamicObservationDeferred    DynamicObservationState = "deferred"
	DynamicObservationSyncing     DynamicObservationState = "syncing"
	DynamicObservationSynced      DynamicObservationState = "synced"
	DynamicObservationDenied      DynamicObservationState = "denied"
	DynamicObservationUnsupported DynamicObservationState = "unsupported"
)

type DynamicObservationScope string

const (
	DynamicObservationScopeCluster            DynamicObservationScope = "cluster"
	DynamicObservationScopeExplicitNamespaces DynamicObservationScope = "explicit_namespaces"
)

// DynamicResourceObservation reports initial cache synchronization and its scope,
// not current authorization or continuous watch health. HTTP responses project
// scope to visible namespaces; reasons describe cache evidence, not permissions.
// Watch origin/start time and projection flags are deliberately omitted: they do
// not establish freshness, and explicit namespace scope already bounds coverage.
type DynamicResourceObservation struct {
	State      DynamicObservationState `json:"state"`
	ReasonCode string                  `json:"reasonCode,omitempty"`
	Scope      DynamicObservationScope `json:"scope,omitempty"`
	Namespaces []string                `json:"namespaces,omitempty"`
	Truncated  bool                    `json:"truncated,omitempty"`  // Incomplete namespace probing, beyond intentional scope limits.
	ObservedAt *time.Time              `json:"observedAt,omitempty"` // Age of a retained probe decision, not resource freshness.
	// The two fields below are for Radar's own readers and are not serialized.
	// UnansweredNamespaces are namespaces where Radar's access check (a
	// one-item list it makes before watching a kind there) got no answer:
	// it timed out, or the client-side rate limiter held it back. They are
	// neither watched nor known to be outside Radar's access.
	UnansweredNamespaces []string `json:"-"`
	// ProbeRetrying is true while the cache re-checks unanswered access
	// checks (UnansweredNamespaces, or the whole kind when that is empty)
	// within their retry budget. Once it is false, any UnansweredNamespaces
	// left never got an answer; the slower re-checks after the budget
	// (ProbeRecoveryIntervals) don't make it true again.
	ProbeRetrying bool `json:"-"`
}

// DynamicCacheConfig holds configuration for creating a DynamicResourceCache.
// All application-specific behavior is injected via callbacks — the cache
// itself has no imports of any internal/ package.
type DynamicCacheConfig struct {
	// RequiredWatchKinds are collection dependencies that must be retried even
	// without readers after StartWatchReconciler. They bypass the small-CRD
	// object-count deferral.
	RequiredWatchKinds []schema.GroupKind

	// ExtraWatchKinds, when set, are required kinds that can change while the
	// cache runs, such as the kinds user-declared relationship rules read.
	// Call ReconcileWatches after they change.
	ExtraWatchKinds func() []schema.GroupKind

	// SkipEagerWatch, when set, reports kinds that CRD discovery must not watch
	// however few objects they have, because their count grows with the cluster.
	// A read of the kind still starts its watch.
	SkipEagerWatch func(schema.GroupVersionResource) bool

	// DynamicClient is the dynamic Kubernetes client used to create informers.
	DynamicClient dynamic.Interface

	// DirectClient serves the reads that bypass the informers (ListDirect,
	// ListDirectSelected, ListDirectBounded, GetDirect, CountDirectProbe).
	// Giving it a client with its own rate limiter keeps request-triggered
	// reads from queuing behind informer LIST/WATCH traffic. Nil means
	// DynamicClient.
	DirectClient dynamic.Interface

	// Discovery is used for GVR→Kind resolution and watch-verb checks.
	// May be nil; when nil the cache falls back to heuristic kind names.
	Discovery *ResourceDiscovery

	// Changes is the shared channel for resource change notifications.
	// Pass ResourceCache.ChangesRaw() here so typed and dynamic resource changes
	// are delivered on the same channel (unified fan-in). May be nil if change
	// events are not needed.
	Changes chan ResourceChange

	// OnReceived is called for every dynamic resource change before processing.
	// May be nil.
	OnReceived func(kind string)

	// OnChange is called for each change after it is recorded. It receives
	// the ResourceChange plus the raw new and old objects. May be nil.
	OnChange func(change ResourceChange, obj, oldObj any)

	// OnFirstList is called when an informer's first list is in the store, once
	// per watched namespace when a kind is read through several. That list's
	// objects are not on Changes; when this is nil, some or all of a list that
	// took over 30 seconds are. Not called for a kind watched without an
	// informer because it is empty (WatchEmptyKindsLazily): what its watch then
	// finds arrives on Changes. namespaces are those holding an object ("" for a
	// cluster-scoped kind). May block. May be nil.
	OnFirstList func(kind string, gvr schema.GroupVersionResource, namespaces []string)

	// OnDrop is called when a change cannot be sent to the channel.
	// Parameters: kind, namespace, name, reason, operation. May be nil.
	OnDrop func(kind, ns, name, reason, op string)

	// OnRecorded is called after a change is successfully sent to the channel.
	// May be nil.
	OnRecorded func(kind string)

	// ComputeDiff is called for update operations to diff old/new objects.
	// May be nil.
	ComputeDiff func(kind string, oldObj, newObj any) *DiffInfo

	// SkipValueInterning, when non-nil, reports whether objects of gvr may
	// carry inline credentials or secret material and must therefore bypass
	// string-value interning (map keys are still interned). Evaluated once
	// when starting an informer for gvr, in addition to the built-in secret
	// kind-name check.
	SkipValueInterning func(schema.GroupVersionResource) bool

	// HideAttachmentMetadata applies HideAttachmentMetadata to every object
	// read, for a cache whose one identity serves many readers.
	HideAttachmentMetadata bool

	// NamespaceScoped restricts informers to a single namespace.
	NamespaceScoped bool
	Namespace       string

	// NamespaceFallback is used when informers should prefer cluster-wide
	// access but retry namespace-scoped after a cluster-wide 403/401.
	// Ignored when NamespaceScoped is true.
	// NamespaceFallbacks is the multi-namespace form: after a cluster-wide
	// 403/401 every listed namespace is probed and each granted one gets its
	// own informer, with reads unioning across them. When set it takes
	// precedence over NamespaceFallback.
	NamespaceFallback  string
	NamespaceFallbacks []string
	// NamespaceFallbacksTruncated means the candidate set is incomplete because
	// namespace enumeration was non-authoritative or the configured safety bound
	// omitted candidates. It matters only when a GVR cannot be watched
	// cluster-wide and falls back to per-namespace informers.
	NamespaceFallbacksTruncated bool

	// ProbeRetryBackoff spaces the cache's re-checks of access checks that got
	// no answer. Empty means four attempts, sharing a 30 s budget with the
	// cache's first round of checks for the kind.
	ProbeRetryBackoff []time.Duration

	// ProbeRecoveryIntervals space the slower re-checks of access checks still
	// unanswered once ProbeRetryBackoff's budget runs out; the last interval
	// repeats until they answer. Empty means 1 min, 2 min, then every 5 min.
	ProbeRecoveryIntervals []time.Duration

	// SyncStallAfter is how long an informer may stay unsynced before its
	// observation reports sync_stalled instead of initial_sync. Zero means 30
	// seconds.
	SyncStallAfter time.Duration

	// ObjectReadSyncWait is how long a read of one object waits for an
	// informer that hasn't finished its first list before answering from what
	// has loaded. Zero means 2 seconds.
	ObjectReadSyncWait time.Duration

	// WatchEmptyKindsLazily holds a kind that has no objects cluster-wide with
	// one watch connection instead of an informer, and starts the informer
	// when the first object appears. Reads see the kind as synced and empty
	// meanwhile. Kinds watched per namespace always get an informer.
	WatchEmptyKindsLazily bool

	// DebugEvents enables verbose debug logging.
	DebugEvents bool
}
