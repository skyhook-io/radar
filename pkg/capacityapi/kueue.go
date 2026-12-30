package capacityapi

import (
	"time"

	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
)

// KueueAdmissionOverview summarizes Kueue Workloads awaiting admission on the
// Capacity Overview, keeping four populations visibly separated so declared
// demand, reserved quota, and current Pod requests are never double-counted:
//
//  1. Awaiting: actively waiting for admission (not admitted, not finished,
//     not deactivated/on-hold, and not AdmissionCheck-rejected). Split into
//     unreserved (DeclaredDemand from spec.podSets) and quota-reserved
//     (ReservedQuota from status.admission.podSetAssignments).
//  2. Rejected: Workloads whose AdmissionCheck is in Rejected state while not
//     yet deactivated — rejection evidence alone is not proof of
//     spec.active=false or controller-acknowledged deactivation.
//  3. Deactivated: Workloads withdrawn from admission (deactivated,
//     deactivated_by_kueue, deactivation_pending, on_hold).
//  4. AdmittedWithPendingPods: Admitted Workloads with observed unscheduled
//     Pending Pods — their Pod requests are already counted in Capacity's
//     Pending pods / aggregateDemand, never added to Awaiting.
//
// Omitted entirely (nil on OverviewResponse) on clusters where Kueue Workloads
// are not discovered (unless Kueue group discovery itself was partial, in which
// case WorkloadsError is populated).
type KueueAdmissionOverview struct {
	// WorkloadsCoverage describes which namespaces were read for Kueue
	// Workloads. Mutually exclusive with WorkloadsError: present whenever the
	// Workload read succeeded (complete or partial), nil when WorkloadsError is
	// set.
	WorkloadsCoverage *resourceapi.Coverage `json:"workloadsCoverage,omitempty"`
	// WorkloadsError is set when Kueue Workloads could not be read at all (for
	// example RBAC denial, sync pending, or partial Kueue group discovery).
	// When non-nil, WorkloadsCoverage and all four population summaries are
	// omitted — absence of data is never zero.
	WorkloadsError *resourceapi.ReadError `json:"workloadsError,omitempty"`
	// LocalQueuesError is set when LocalQueues could not be read at all.
	// Workload counts and demand remain populated; only unreserved Workload ->
	// ClusterQueue attribution is unavailable.
	LocalQueuesError *resourceapi.ReadError `json:"localQueuesError,omitempty"`
	// SubmissionUnresolved names namespaces where Workloads were read but
	// LocalQueues were not read, so unreserved Workloads in those namespaces
	// cannot be mapped to a ClusterQueue. Affects queue attribution only —
	// Workload counts and demand totals are unaffected. Omitted when all read
	// Workload namespaces also had LocalQueues read.
	SubmissionUnresolved *resourceapi.NameSet `json:"submissionUnresolved,omitempty"`

	// Awaiting summarizes actively waiting Workloads. Omitted when
	// WorkloadsError is set.
	Awaiting *KueueAwaitingSummary `json:"awaiting,omitempty"`
	// Rejected summarizes AdmissionCheck-rejected Workloads not yet
	// deactivated. Omitted when WorkloadsError is set.
	Rejected *KueueSeparatedWorkloadsSummary `json:"rejected,omitempty"`
	// Deactivated summarizes deactivated and on-hold Workloads. Omitted when
	// WorkloadsError is set.
	Deactivated *KueueSeparatedWorkloadsSummary `json:"deactivated,omitempty"`
	// AdmittedWithPendingPods summarizes admitted Workloads with unscheduled
	// ungated Pending Pods. Omitted (nil) whenever WorkloadsError is set OR
	// Pods were not observed for the request (for example Pod RBAC denial).
	AdmittedWithPendingPods *KueueAdmittedPendingPodsSummary `json:"admittedWithPendingPods,omitempty"`
}

// KueueAdmissionDemandSummary is the slim count-only Kueue summary attached to
// Capacity Demand so it can surface awaiting Workloads without rebuilding or
// transferring Overview's full Workload/Pod join.
//
// Always cluster-wide (scoped only by the caller's namespace/RBAC visibility):
// independent of Demand's pool, state, owner, and pod query filters, and
// populated even when Karpenter is not detected. The /api/capacity/demand
// endpoint still enforces Capacity's cluster-wide NodePool RBAC gate (403 when
// NodePools exist and the caller is denied). Omitted (nil on DemandResponse) on
// non-Kueue clusters.
type KueueAdmissionDemandSummary struct {
	// Certainty of AwaitingCount: "exact" when all cluster namespaces were read
	// without narrowing, "lower_bound" under partial/narrowed coverage, and
	// "unknown" when WorkloadsError is set.
	Certainty Certainty `json:"certainty"`
	// WorkloadsCoverage describes Workload read coverage. Mutually exclusive
	// with WorkloadsError.
	WorkloadsCoverage *resourceapi.Coverage `json:"workloadsCoverage,omitempty"`
	// WorkloadsError is set when Kueue Workloads could not be read. When
	// non-nil, AwaitingCount and WorkloadsCoverage are omitted and Certainty is
	// "unknown".
	WorkloadsError *resourceapi.ReadError `json:"workloadsError,omitempty"`
	// AwaitingCount is the count of actively awaiting Workloads (same predicate
	// as Overview's Awaiting.Count). Omitted (nil) when WorkloadsError is set.
	AwaitingCount *int `json:"awaitingCount,omitempty"`
}

// KueueAwaitingSummary aggregates Workloads actively awaiting Kueue admission.
type KueueAwaitingSummary struct {
	// Certainty of Count and QuotaReservedCount ("exact" when all cluster
	// namespaces were read without narrowing; "lower_bound" otherwise).
	Certainty Certainty `json:"certainty"`
	// Count is the total number of actively awaiting Workloads (unreserved plus
	// quota-reserved). Unreserved count is derivable as Count - QuotaReservedCount.
	Count int `json:"count"`
	// QuotaReservedCount is the subset of Count that already holds reserved
	// quota (waiting on AdmissionChecks or topology).
	QuotaReservedCount int `json:"quotaReservedCount"`
	// DeclaredDemand sums effective unreserved demand across unreserved awaiting
	// Workloads only, preferring fresh scheduler-evaluated status.resourceRequests
	// (capturing overhead, LimitRange defaults, transformations, DRA logical
	// resources, and reclaimablePods) and falling back to spec.podSets when absent
	// or stale. Omitted (nil) when there are no unreserved awaiting Workloads or
	// none declare requests (with complete parsing).
	DeclaredDemand *QuantityObservation `json:"declaredDemand,omitempty"`
	// ReservedQuota sums effective status.admission.podSetAssignments usage
	// across quota-reserved awaiting Workloads only. Omitted (nil) when
	// QuotaReservedCount is 0 or no quota-reserved Workload reports usage (with
	// complete parsing).
	ReservedQuota *QuantityObservation     `json:"reservedQuota,omitempty"`
	ByReason      []KueueReasonBucket      `json:"byReason"`
	Workloads     []KueueAdmissionWorkload `json:"workloads"`
	WorkloadsMeta BoundedResultMeta        `json:"workloadsMeta"`
}

func NewKueueAwaitingSummary() KueueAwaitingSummary {
	return KueueAwaitingSummary{
		Certainty: CertaintyLowerBound,
		ByReason:  []KueueReasonBucket{},
		Workloads: []KueueAdmissionWorkload{},
	}
}

// KueueSeparatedWorkloadsSummary aggregates a non-waiting Kueue Workload
// population (Rejected or Deactivated) kept separate from Awaiting demand.
type KueueSeparatedWorkloadsSummary struct {
	// Certainty of Count ("exact" when all cluster namespaces were read without
	// narrowing; "lower_bound" otherwise).
	Certainty     Certainty                `json:"certainty"`
	Count         int                      `json:"count"`
	ByReason      []KueueReasonBucket      `json:"byReason"`
	Workloads     []KueueAdmissionWorkload `json:"workloads"`
	WorkloadsMeta BoundedResultMeta        `json:"workloadsMeta"`
}

func NewKueueSeparatedWorkloadsSummary() KueueSeparatedWorkloadsSummary {
	return KueueSeparatedWorkloadsSummary{
		Certainty: CertaintyLowerBound,
		ByReason:  []KueueReasonBucket{},
		Workloads: []KueueAdmissionWorkload{},
	}
}

// KueueReasonBucket groups Workloads sharing the same classified admission
// state, attention level, and staleness flag.
type KueueReasonBucket struct {
	State     resourcecontext.KueueAdmissionCode `json:"state"`
	Attention resourcecontext.KueueAttention     `json:"attention"`
	// Stale is true when the bucket's controller verdict came from an earlier
	// Workload generation than metadata.generation (last observed before a spec
	// edit). Stale unreserved buckets omit newly-edited spec queues from Queues.
	Stale bool `json:"stale,omitempty"`
	Count int  `json:"count"`
	// SampleMessage is a deterministic representative controller message from
	// the bucket. Omitted when no Workload in the bucket reported a message.
	SampleMessage string `json:"sampleMessage,omitempty"`
	// DeclaredDemand sums effective unreserved demand (preferring fresh
	// scheduler-evaluated status.resourceRequests, falling back to spec.podSets)
	// for unreserved Workloads in this bucket. Omitted when no unreserved
	// Workloads contribute demand.
	DeclaredDemand *QuantityObservation `json:"declaredDemand,omitempty"`
	// ReservedQuota sums effective reserved quota for quota-reserved Workloads
	// in this bucket. Omitted when no quota-reserved Workloads contribute quota.
	ReservedQuota *QuantityObservation `json:"reservedQuota,omitempty"`
	// Queues lists up to 3 ClusterQueues (or LocalQueues when ClusterQueue
	// could not be resolved) affected by this reason, sorted by count
	// descending. Empty when no queue can be honestly attributed (for example
	// stale unreserved verdicts).
	Queues     []ResourceIdentity `json:"queues"`
	QueuesMeta BoundedResultMeta  `json:"queuesMeta"`
}

// KueueAdmissionWorkload is a bounded preview row for an awaiting, rejected, or
// deactivated Workload.
type KueueAdmissionWorkload struct {
	Workload  ResourceIdentity                    `json:"workload"`
	Phase     resourcecontext.KueuePhase          `json:"phase"`
	Admission resourcecontext.KueueAdmissionState `json:"admission"`
	// LocalQueue is the spec.queueName reference. UID and APIVersion are
	// populated when the LocalQueue was observed to exist; both are omitted
	// when LocalQueues were unread or the LocalQueue does not exist. Omitted
	// (nil) when spec.queueName is empty.
	LocalQueue *ResourceIdentity `json:"localQueue,omitempty"`
	// ClusterQueue is the reserved ClusterQueue (status.admission.clusterQueue)
	// or the target of LocalQueue.spec.clusterQueue. Omitted (nil) when the
	// LocalQueue was unread or does not exist and no reservation is held.
	ClusterQueue *ResourceIdentity `json:"clusterQueue,omitempty"`
	// ClusterQueueUnresolved is true when ClusterQueue could not be determined
	// because LocalQueues were not read for this Workload's namespace.
	ClusterQueueUnresolved bool `json:"clusterQueueUnresolved,omitempty"`
	// Owner is the Workload's controller OwnerReference, when present.
	Owner *ResourceIdentity `json:"owner,omitempty"`
	// DeclaredDemand is set for unreserved awaiting Workloads from fresh
	// scheduler-evaluated status.resourceRequests when available, otherwise from
	// spec.podSets (including an empty lower_bound observation when parsing was
	// incomplete). Omitted for quota-reserved or separated Workloads.
	DeclaredDemand *QuantityObservation `json:"declaredDemand,omitempty"`
	// ReservedQuota is set for quota-reserved awaiting Workloads from
	// status.admission.podSetAssignments (including an empty lower_bound
	// observation when assignments were incomplete or unparseable). Omitted for
	// unreserved or separated Workloads.
	ReservedQuota *QuantityObservation `json:"reservedQuota,omitempty"`
	// CreatedAt is metadata.creationTimestamp in UTC. Omitted if unset.
	CreatedAt *time.Time `json:"createdAt,omitempty"`
}

// KueueAdmittedPendingPodsSummary summarizes admitted Kueue Workloads that
// currently have unscheduled ungated Pending Pods (already counted in
// Capacity's Pending pods).
type KueueAdmittedPendingPodsSummary struct {
	// Certainty is "exact" only when Workload coverage, Pod coverage, and every
	// Pod-to-Workload ownership check in admitted namespaces completed without
	// ambiguity; otherwise "lower_bound".
	Certainty       Certainty `json:"certainty"`
	WorkloadCount   int       `json:"workloadCount"`
	PendingPodCount int       `json:"pendingPodCount"`
	// PendingPodRequests sums effective requests of the matched Pending Pods (a
	// subset of Capacity's aggregateDemand, never additive). Omitted when
	// WorkloadCount is 0 or matched Pods declare no requests.
	PendingPodRequests *QuantityObservation `json:"pendingPodRequests,omitempty"`
	// ReservedQuota sums effective reserved Kueue quota of the matched admitted
	// Workloads. Omitted when WorkloadCount is 0 or none report usage (with
	// complete parsing).
	ReservedQuota *QuantityObservation           `json:"reservedQuota,omitempty"`
	Workloads     []KueueAdmittedPendingWorkload `json:"workloads"`
	WorkloadsMeta BoundedResultMeta              `json:"workloadsMeta"`
}

func NewKueueAdmittedPendingPodsSummary() KueueAdmittedPendingPodsSummary {
	return KueueAdmittedPendingPodsSummary{
		Certainty: CertaintyLowerBound,
		Workloads: []KueueAdmittedPendingWorkload{},
	}
}

// KueueAdmittedPendingWorkload is a bounded preview row for an admitted
// Workload with one or more matched Pending Pods.
type KueueAdmittedPendingWorkload struct {
	Workload        ResourceIdentity  `json:"workload"`
	LocalQueue      *ResourceIdentity `json:"localQueue,omitempty"`
	ClusterQueue    *ResourceIdentity `json:"clusterQueue,omitempty"`
	Owner           *ResourceIdentity `json:"owner,omitempty"`
	PendingPodCount int               `json:"pendingPodCount"`
	// PendingPodRequests sums effective requests of this Workload's matched
	// Pending Pods. Omitted if matched Pods declare no requests.
	PendingPodRequests *QuantityObservation `json:"pendingPodRequests,omitempty"`
	// ReservedQuota is this Workload's effective reserved Kueue quota
	// (including an empty lower_bound observation when parsing was incomplete).
	// Omitted if no usage is reported and parsing was complete.
	ReservedQuota *QuantityObservation `json:"reservedQuota,omitempty"`
	// PodsReadyStatus is the status of Kueue's PodsReady condition ("True",
	// "False", or "Unknown"). Omitted when the condition is absent.
	PodsReadyStatus string `json:"podsReadyStatus,omitempty"`
}
