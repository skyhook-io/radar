package capacityapi

import (
	"time"

	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
)

// KueueAdmissionOverview summarizes Kueue Workloads awaiting admission on the
// Capacity Overview, keeping four populations visibly separated so declared
// demand, reserved usage, and current Pod requests are never double-counted:
//
//  1. Awaiting: actively waiting for admission (not admitted, not finished,
//     not deactivated/on-hold, and not AdmissionCheck-rejected). Split into
//     unreserved (DeclaredDemand from spec.podSets / status.resourceRequests)
//     and quota-reserved (ReservedUsage from status.admission.podSetAssignments).
//  2. Rejected: Workloads whose AdmissionCheck is in Rejected state while not
//     yet deactivated — rejection evidence alone is not proof of
//     spec.active=false or controller-acknowledged deactivation.
//  3. Deactivated: Workloads withdrawn from admission (deactivated,
//     deactivated_by_kueue, deactivation_pending, on_hold).
//  4. AdmittedWithPendingPods: Admitted Workloads with observed unscheduled
//     Pending Pods — their Pod requests are already counted in Capacity's
//     Pending pods / aggregateDemand, never added to Awaiting.
type KueueAdmissionOverview struct {
	WorkloadsCoverage    *resourceapi.Coverage  `json:"workloadsCoverage,omitempty"`
	WorkloadsError       *resourceapi.ReadError `json:"workloadsError,omitempty"`
	LocalQueuesError     *resourceapi.ReadError `json:"localQueuesError,omitempty"`
	SubmissionUnresolved *resourceapi.NameSet   `json:"submissionUnresolved,omitempty"`

	Awaiting                *KueueAwaitingSummary            `json:"awaiting,omitempty"`
	Rejected                *KueueSeparatedWorkloadsSummary  `json:"rejected,omitempty"`
	Deactivated             *KueueSeparatedWorkloadsSummary  `json:"deactivated,omitempty"`
	AdmittedWithPendingPods *KueueAdmittedPendingPodsSummary `json:"admittedWithPendingPods,omitempty"`
}

func NewKueueAdmissionOverview() KueueAdmissionOverview {
	return KueueAdmissionOverview{}
}

// KueueAdmissionDemandSummary is the slim count-only Kueue summary attached to
// Capacity Demand so it can surface awaiting Workloads without rebuilding or
// transferring Overview's full Workload/Pod join.
type KueueAdmissionDemandSummary struct {
	WorkloadsCoverage *resourceapi.Coverage  `json:"workloadsCoverage,omitempty"`
	WorkloadsError    *resourceapi.ReadError `json:"workloadsError,omitempty"`
	AwaitingCount     *int                   `json:"awaitingCount,omitempty"`
}

type KueueAwaitingSummary struct {
	Count              int                      `json:"count"`
	PendingCount       int                      `json:"pendingCount"`
	QuotaReservedCount int                      `json:"quotaReservedCount"`
	DeclaredDemand     *QuantityObservation     `json:"declaredDemand,omitempty"`
	ReservedUsage      *QuantityObservation     `json:"reservedUsage,omitempty"`
	ByReason           []KueueReasonBucket      `json:"byReason"`
	Workloads          []KueueAdmissionWorkload `json:"workloads"`
	WorkloadsMeta      BoundedResultMeta        `json:"workloadsMeta"`
}

func NewKueueAwaitingSummary() KueueAwaitingSummary {
	return KueueAwaitingSummary{
		ByReason:  []KueueReasonBucket{},
		Workloads: []KueueAdmissionWorkload{},
	}
}

type KueueSeparatedWorkloadsSummary struct {
	Count         int                      `json:"count"`
	ByReason      []KueueReasonBucket      `json:"byReason"`
	Workloads     []KueueAdmissionWorkload `json:"workloads"`
	WorkloadsMeta BoundedResultMeta        `json:"workloadsMeta"`
}

func NewKueueSeparatedWorkloadsSummary() KueueSeparatedWorkloadsSummary {
	return KueueSeparatedWorkloadsSummary{
		ByReason:  []KueueReasonBucket{},
		Workloads: []KueueAdmissionWorkload{},
	}
}

type KueueReasonBucket struct {
	State          resourcecontext.KueueAdmissionCode `json:"state"`
	Attention      resourcecontext.KueueAttention     `json:"attention"`
	Stale          bool                               `json:"stale,omitempty"`
	Count          int                                `json:"count"`
	SampleMessage  string                             `json:"sampleMessage,omitempty"`
	DeclaredDemand *QuantityObservation               `json:"declaredDemand,omitempty"`
	ReservedUsage  *QuantityObservation               `json:"reservedUsage,omitempty"`
	// Queues lists up to 3 ClusterQueues (or unresolved LocalQueues) affected
	// by this reason, sorted by count descending.
	Queues     []ResourceIdentity `json:"queues"`
	QueuesMeta BoundedResultMeta  `json:"queuesMeta"`
}

type KueueAdmissionWorkload struct {
	Workload               ResourceIdentity                    `json:"workload"`
	Phase                  resourcecontext.KueuePhase          `json:"phase"`
	Admission              resourcecontext.KueueAdmissionState `json:"admission"`
	LocalQueue             *ResourceIdentity                   `json:"localQueue,omitempty"`
	ClusterQueue           *ResourceIdentity                   `json:"clusterQueue,omitempty"`
	ClusterQueueUnresolved bool                                `json:"clusterQueueUnresolved,omitempty"`
	Owner                  *ResourceIdentity                   `json:"owner,omitempty"`
	DeclaredDemand         *QuantityObservation                `json:"declaredDemand,omitempty"`
	ReservedUsage          *QuantityObservation                `json:"reservedUsage,omitempty"`
	CreatedAt              *time.Time                          `json:"createdAt,omitempty"`
}

type KueueAdmittedPendingPodsSummary struct {
	Certainty          Certainty                      `json:"certainty"`
	WorkloadCount      int                            `json:"workloadCount"`
	PendingPodCount    int                            `json:"pendingPodCount"`
	PendingPodRequests *QuantityObservation           `json:"pendingPodRequests,omitempty"`
	ReservedUsage      *QuantityObservation           `json:"reservedUsage,omitempty"`
	Workloads          []KueueAdmittedPendingWorkload `json:"workloads"`
	WorkloadsMeta      BoundedResultMeta              `json:"workloadsMeta"`
}

func NewKueueAdmittedPendingPodsSummary() KueueAdmittedPendingPodsSummary {
	return KueueAdmittedPendingPodsSummary{
		Certainty: CertaintyLowerBound,
		Workloads: []KueueAdmittedPendingWorkload{},
	}
}

type KueueAdmittedPendingWorkload struct {
	Workload           ResourceIdentity     `json:"workload"`
	LocalQueue         *ResourceIdentity    `json:"localQueue,omitempty"`
	ClusterQueue       *ResourceIdentity    `json:"clusterQueue,omitempty"`
	Owner              *ResourceIdentity    `json:"owner,omitempty"`
	PendingPodCount    int                  `json:"pendingPodCount"`
	PendingPodRequests *QuantityObservation `json:"pendingPodRequests,omitempty"`
	ReservedUsage      *QuantityObservation `json:"reservedUsage,omitempty"`
	PodsReadyStatus    string               `json:"podsReadyStatus,omitempty"`
}
