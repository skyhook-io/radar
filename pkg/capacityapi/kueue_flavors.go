package capacityapi

import (
	"github.com/skyhook-io/radar/pkg/resourceapi"
)

// KueueFlavorStatus describes whether a referenced ResourceFlavor object was
// observed, confirmed missing, or could not be read.
type KueueFlavorStatus string

const (
	KueueFlavorObserved   KueueFlavorStatus = "observed"
	KueueFlavorMissing    KueueFlavorStatus = "missing"
	KueueFlavorUnreadable KueueFlavorStatus = "unreadable"
)

// KueueFlavorAllocatableState describes how a resource's node allocatable
// figure was established for a flavor row.
type KueueFlavorAllocatableState string

const (
	// KueueAllocatableObserved means nodes and the ResourceFlavor were readable
	// and at least one label-matched node for this flavor advertises this
	// resource key in status.allocatable (including an explicit zero quantity).
	KueueAllocatableObserved KueueFlavorAllocatableState = "observed"
	// KueueAllocatableNotAdvertised means nodes and the ResourceFlavor were
	// readable, but no label-matched node for this flavor advertises this
	// resource key in status.allocatable (e.g. scaled-to-zero GPU pool, absent
	// device plugin, or logical/DRA Kueue resource).
	KueueAllocatableNotAdvertised KueueFlavorAllocatableState = "not_advertised"
	// KueueAllocatableUnavailable means node matching could not run because
	// Nodes or ResourceFlavors were not readable, or the flavor was not found.
	KueueAllocatableUnavailable KueueFlavorAllocatableState = "unavailable"
)

// KueueFlavorCapacityOverview compares each Kueue ResourceFlavor's configured
// nominal quota (across ClusterQueues referencing that flavor) against the
// observed allocatable capacity of the cluster's matching nodes.
//
// Strictly descriptive evidence, never a causal verdict: quota above
// allocatable can be normal on autoscaled or borrowing clusters, and quota
// below allocatable can reflect non-Kueue consumers or intentional headroom.
//
// Omitted (nil on OverviewResponse) on non-Kueue clusters unless Kueue group
// discovery was partial, in which case ClusterQueuesError is populated.
type KueueFlavorCapacityOverview struct {
	// ClusterQueuesCoverage describes cluster-scoped ClusterQueue read coverage.
	// Mutually exclusive with ClusterQueuesError.
	ClusterQueuesCoverage *resourceapi.Coverage `json:"clusterQueuesCoverage,omitempty"`
	// ClusterQueuesError is set when ClusterQueues could not be read (RBAC
	// denial, sync pending, partial discovery). When non-nil, Flavors is omitted
	// — absence of data is never zero.
	ClusterQueuesError *resourceapi.ReadError `json:"clusterQueuesError,omitempty"`

	// ResourceFlavorsCoverage describes cluster-scoped ResourceFlavor read
	// coverage. Mutually exclusive with ResourceFlavorsError.
	ResourceFlavorsCoverage *resourceapi.Coverage `json:"resourceFlavorsCoverage,omitempty"`
	// ResourceFlavorsError is set when ResourceFlavors could not be read.
	// ClusterQueue configured quotas are still surfaced per referenced flavor
	// name with Status="unreadable", while node-selector matching is unavailable.
	ResourceFlavorsError *resourceapi.ReadError `json:"resourceFlavorsError,omitempty"`

	// NodesCertainty reflects Capacity's node snapshot certainty ("exact",
	// "lower_bound", or "unknown"). When "unknown", node counts and allocatable
	// figures are omitted and resources report AllocatableState="unavailable".
	NodesCertainty Certainty `json:"nodesCertainty"`

	// Flavors holds one comparison row per observed ResourceFlavor (including
	// standalone flavors), plus rows for flavor names referenced by ClusterQueues
	// that are confirmed missing (Status="missing") or unreadable
	// (Status="unreadable") so configured quotas and queue links stay actionable.
	// Sorted deterministically by name.
	Flavors []KueueFlavorComparison `json:"flavors,omitempty"`
}

// KueueFlavorComparison pairs one ResourceFlavor's node selection with the
// configured nominal quotas across ClusterQueues that reference it.
type KueueFlavorComparison struct {
	Name string `json:"name"`
	// Status indicates whether the ResourceFlavor object was observed, confirmed
	// missing, or unreadable.
	Status KueueFlavorStatus `json:"status"`
	// Flavor identity for drawer deep-linking when Status=="observed".
	Flavor *ResourceIdentity `json:"flavor,omitempty"`

	// NodeLabels copied from spec.nodeLabels. Empty on an observed flavor means
	// the flavor has no node label constraints and selects all non-excluded nodes.
	NodeLabels map[string]string `json:"nodeLabels,omitempty"`
	// TopologyName is spec.topologyName when Topology-Aware Scheduling is set.
	TopologyName string `json:"topologyName,omitempty"`

	// Nodes summarizes label-matched non-control-plane nodes (omitted when
	// NodesCertainty=="unknown" or Status!="observed").
	Nodes *KueueFlavorNodeSummary `json:"nodes,omitempty"`
	// OverlapsWith lists other ResourceFlavor names that share at least one
	// label-matched node with this flavor. Flavors that overlap must never have
	// their allocatable capacities summed together.
	OverlapsWith []string `json:"overlapsWith,omitempty"`

	// Resources lists each resource key configured in ClusterQueues for this
	// flavor (GPU/accelerator keys first, then CPU/memory, then alphabetical),
	// pairing total configured nominal quota with observed allocatable on
	// matching nodes.
	Resources []KueueFlavorResourceComparison `json:"resources,omitempty"`
	// ClusterQueues lists each ClusterQueue referencing this flavor with its
	// per-resource nominal quota, optional borrowing/lending limits, cohort,
	// and stopPolicy.
	ClusterQueues []KueueFlavorQueueEntry `json:"clusterQueues,omitempty"`
}

// KueueFlavorNodeSummary partitions label-matched non-control-plane nodes
// across Radar's four node-lifecycle buckets plus undeclared-taint caveats.
// Total excludes control-plane nodes counted in ControlPlaneExcluded.
type KueueFlavorNodeSummary struct {
	// Total counts label-matched nodes excluding untolerated control-plane nodes.
	Total    int `json:"total"`
	Ready    int `json:"ready"`
	NotReady int `json:"notReady,omitempty"`
	Cordoned int `json:"cordoned,omitempty"`
	Removing int `json:"removing,omitempty"`
	// ControlPlaneExcluded counts label-matched nodes carrying a control-plane
	// taint (node-role.kubernetes.io/control-plane or master) not tolerated by
	// the flavor's spec.tolerations; excluded from Total and allocatable sums.
	ControlPlaneExcluded int `json:"controlPlaneExcluded,omitempty"`
	// NodesWithUndeclaredTaints counts label-matched non-control-plane nodes
	// carrying permanent NoSchedule/NoExecute taints (excluding node lifecycle
	// and removal taints) not covered by the flavor's spec.nodeTaints or
	// spec.tolerations. Kept in Total and allocatable sums because providers
	// such as GKE auto-inject GPU tolerations onto Pods.
	NodesWithUndeclaredTaints int `json:"nodesWithUndeclaredTaints,omitempty"`
	// UndeclaredTaintKeys lists up to 5 distinct undeclared permanent taint keys
	// seen on matching nodes, for transparent operator review.
	UndeclaredTaintKeys []string `json:"undeclaredTaintKeys,omitempty"`
	// UndeclaredTaintKeysTruncated is true when more than 5 distinct undeclared
	// taint keys were observed on matching nodes.
	UndeclaredTaintKeysTruncated bool `json:"undeclaredTaintKeysTruncated,omitempty"`
}

// KueueFlavorResourceComparison pairs one resource key's configured nominal
// quota sum (across referencing ClusterQueues) with the matching nodes'
// observed allocatable capacity. Strictly descriptive — no verdict or ratio.
type KueueFlavorResourceComparison struct {
	Resource string `json:"resource"`
	// NominalQuotaTotal is the sum of nominalQuota across ClusterQueues
	// referencing this flavor (ClusterQueues only; excludes Cohort-level quota).
	NominalQuotaTotal string `json:"nominalQuotaTotal"`
	// AllocatableState reports whether Allocatable / ReadyAllocatable were
	// observed, not advertised by any observed node, or unavailable.
	AllocatableState KueueFlavorAllocatableState `json:"allocatableState"`
	// Allocatable is the sum of node.Status.Allocatable[Resource] across all
	// label-matched non-control-plane nodes (including cordoned, NotReady, and
	// removing nodes). Present only when AllocatableState=="observed".
	Allocatable string `json:"allocatable,omitempty"`
	// ReadyAllocatable is the sum of node.Status.Allocatable[Resource] across
	// label-matched nodes in Radar's Ready (ready & schedulable) lifecycle bucket.
	// Present only when AllocatableState=="observed".
	ReadyAllocatable string `json:"readyAllocatable,omitempty"`
}

// KueueFlavorQueueEntry holds one ClusterQueue's configured entitlement for a
// given ResourceFlavor.
type KueueFlavorQueueEntry struct {
	ClusterQueue ResourceIdentity `json:"clusterQueue"`
	Cohort       string           `json:"cohort,omitempty"`
	// StopPolicy is "Hold" or "HoldAndDrain" when stopped; Kueue's default
	// "None" is omitted.
	StopPolicy string                     `json:"stopPolicy,omitempty"`
	Resources  []KueueFlavorQueueResource `json:"resources"`
}

// KueueFlavorQueueResource is one resource's configured nominal/borrowing/lending
// quantities on a ClusterQueue × ResourceFlavor pair.
type KueueFlavorQueueResource struct {
	Resource     string `json:"resource"`
	NominalQuota string `json:"nominalQuota"`
	// BorrowingLimit is nil when unset (uncapped borrowing within cohort),
	// "0" when borrowing is explicitly disabled, or the configured quantity.
	BorrowingLimit *string `json:"borrowingLimit,omitempty"`
	// LendingLimit is nil when unset (all nominal quota lendable within cohort),
	// "0" when lending is explicitly disabled, or the configured quantity.
	LendingLimit *string `json:"lendingLimit,omitempty"`
}
