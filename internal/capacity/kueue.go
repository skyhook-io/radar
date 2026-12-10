package capacity

import (
	"cmp"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/skyhook-io/radar/internal/kueuequeues"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/schedulinginsight"
	"github.com/skyhook-io/radar/pkg/subject"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	resourcehelper "k8s.io/component-helpers/resource"
)

const (
	kueueGroup = "kueue.x-k8s.io"

	defaultKueueAwaitingWorkloadLimit  = 25
	defaultKueueSeparatedWorkloadLimit = 15
	defaultKueueAdmittedWorkloadLimit  = 15
	defaultKueueReasonQueueLimit       = 3
)

// KueuePodOwner is a UID-verified controller owner resolved from a Pod's
// ownership chain (e.g. Pod -> ReplicaSet -> Deployment or Pod -> Job -> JobSet).
type KueuePodOwner struct {
	Group     string
	Kind      string
	Namespace string
	Name      string
	UID       types.UID
}

type KueueAdmissionInput struct {
	GeneratedAt          time.Time
	Workloads            []*unstructured.Unstructured
	WorkloadsCoverage    *resourceapi.Coverage
	WorkloadsError       *resourceapi.ReadError
	LocalQueues          kueuequeues.LocalQueues
	LocalQueuesError     *resourceapi.ReadError
	SubmissionUnresolved *resourceapi.NameSet

	Pods         []*corev1.Pod
	PodsObserved bool
	PodsExact    bool
	// ResolvePodOwners lazily walks an unmatched Pending Pod's controller
	// ownership chain (only called for Pods in namespaces with admitted
	// Workloads that did not match directly). Returns UID-verified ancestors
	// above the Pod's immediate controller, plus chainComplete=true only when
	// traversal proved the final controller has no further owner.
	ResolvePodOwners func(*corev1.Pod) (ancestors []KueuePodOwner, chainComplete bool)
}

type reasonKey struct {
	state     resourcecontext.KueueAdmissionCode
	attention resourcecontext.KueueAttention
	stale     bool
}

type reasonQueueCount struct {
	identity capacityapi.ResourceIdentity
	count    int
}

type reasonAccumulator struct {
	state              resourcecontext.KueueAdmissionCode
	attention          resourcecontext.KueueAttention
	stale              bool
	count              int
	sampleMessage      string
	declared           corev1.ResourceList
	declaredCount      int
	declaredComplete   bool
	declaredFromStatus bool
	declaredFromSpec   bool
	reserved           corev1.ResourceList
	reservedCount      int
	reservedComplete   bool
	queues             map[string]*reasonQueueCount
}

type admittedWorkloadEntry struct {
	workload        *unstructured.Unstructured
	identity        capacityapi.ResourceIdentity
	localQueue      *capacityapi.ResourceIdentity
	clusterQueue    *capacityapi.ResourceIdentity
	owner           *capacityapi.ResourceIdentity
	reserved        corev1.ResourceList
	reservedKnown   bool
	podsReadyStatus string
	pendingPods     []*corev1.Pod
}

// isCapacityPendingPod is the single predicate shared across Capacity's
// PendingPodCount, AccountResources.PendingRequests, and Kueue's
// AdmittedWithPendingPods join so all three count the exact same Pod population.
func isCapacityPendingPod(pod *corev1.Pod) bool {
	return pod != nil &&
		pod.Spec.NodeName == "" &&
		!isTerminal(pod) &&
		pod.DeletionTimestamp == nil &&
		!isDaemonSetPod(pod) &&
		!isSchedulingGatedPod(pod)
}

// BuildKueueAdmissionDemandSummary builds the lightweight count-only Kueue
// summary used by Capacity Demand, reusing the exact same classification rules
// as BuildKueueAdmissionOverview without reading LocalQueues or joining Pods.
func BuildKueueAdmissionDemandSummary(input KueueAdmissionInput) capacityapi.KueueAdmissionDemandSummary {
	out := capacityapi.KueueAdmissionDemandSummary{
		Certainty:         capacityapi.CertaintyUnknown,
		WorkloadsCoverage: input.WorkloadsCoverage,
		WorkloadsError:    input.WorkloadsError,
	}
	if input.WorkloadsError != nil || input.WorkloadsCoverage == nil {
		return out
	}
	if isResourceCoverageClusterExact(input.WorkloadsCoverage) {
		out.Certainty = capacityapi.CertaintyExact
	} else {
		out.Certainty = capacityapi.CertaintyLowerBound
	}
	seen := make(map[string]bool, len(input.Workloads))
	count := 0
	for _, w := range input.Workloads {
		if w == nil {
			continue
		}
		idKey := kueueWorkloadIdentityKey(w)
		if seen[idKey] {
			continue
		}
		seen[idKey] = true

		classified, ok := schedulinginsight.ClassifyKueueWorkload(w)
		if !ok || classified.Variant || classified.Deleting || classified.Phase == resourcecontext.KueuePhaseFinished {
			continue
		}
		if classified.ActivelyAwaitingAdmission() {
			count++
		}
	}
	out.AwaitingCount = &count
	return out
}

// BuildKueueAdmissionOverview projects Kueue Workloads into Capacity's
// admission summary using the shared schedulinginsight classifier.
func BuildKueueAdmissionOverview(input KueueAdmissionInput) capacityapi.KueueAdmissionOverview {
	if input.GeneratedAt.IsZero() {
		input.GeneratedAt = time.Now().UTC()
	}
	out := capacityapi.KueueAdmissionOverview{
		WorkloadsCoverage:    input.WorkloadsCoverage,
		WorkloadsError:       input.WorkloadsError,
		LocalQueuesError:     input.LocalQueuesError,
		SubmissionUnresolved: input.SubmissionUnresolved,
	}

	if input.WorkloadsError != nil || input.WorkloadsCoverage == nil {
		return out
	}

	workloadsExact := isResourceCoverageClusterExact(input.WorkloadsCoverage)
	baseCertainty := capacityapi.CertaintyLowerBound
	if workloadsExact {
		baseCertainty = capacityapi.CertaintyExact
	}

	awaiting := capacityapi.NewKueueAwaitingSummary()
	awaiting.Certainty = baseCertainty
	rejected := capacityapi.NewKueueSeparatedWorkloadsSummary()
	rejected.Certainty = baseCertainty
	deactivated := capacityapi.NewKueueSeparatedWorkloadsSummary()
	deactivated.Certainty = baseCertainty

	awaitingReasons := map[reasonKey]*reasonAccumulator{}
	rejectedReasons := map[reasonKey]*reasonAccumulator{}
	deactivatedReasons := map[reasonKey]*reasonAccumulator{}

	unreservedAwaitingCount := 0
	awaitingDeclared := corev1.ResourceList{}
	awaitingDeclaredComplete := true
	awaitingDeclaredFromStatus := false
	awaitingDeclaredFromSpec := false
	awaitingReserved := corev1.ResourceList{}
	awaitingReservedComplete := true

	var awaitingRows []capacityapi.KueueAdmissionWorkload
	var rejectedRows []capacityapi.KueueAdmissionWorkload
	var deactivatedRows []capacityapi.KueueAdmissionWorkload
	var admittedEntries []*admittedWorkloadEntry

	// Sort deterministically before classifying so sampleMessage and tie-breaking
	// stay stable across polls regardless of informer map iteration order.
	orderedWorkloads := sortedNonNilWorkloads(input.Workloads)
	seen := make(map[string]bool, len(orderedWorkloads))

	for _, w := range orderedWorkloads {
		idKey := kueueWorkloadIdentityKey(w)
		if seen[idKey] {
			continue
		}
		seen[idKey] = true

		classified, ok := schedulinginsight.ClassifyKueueWorkload(w)
		if !ok || classified.Variant || classified.Deleting || classified.Phase == resourcecontext.KueuePhaseFinished {
			continue
		}

		admission := classified.Admission.Clone()
		localQueueRef, clusterQueueRef, cqUnresolved := resolveKueueQueueRefs(w, classified.QueueName, input.LocalQueues)
		ownerRef := workloadControllerOwnerIdentity(w)
		wlIdentity := workloadResourceIdentity(w)
		createdAt := workloadCreatedAt(w)

		switch {
		case admission.Inactive != nil:
			deactivated.Count++
			fact := admission.Inactive
			accumulateReason(deactivatedReasons, admission.State, admission.Attention, admission.Stale, fact, false, nil, false, false, false, nil, false, reasonQueueForAdmission(w, admission.Stale, clusterQueueRef, localQueueRef))
			deactivatedRows = append(deactivatedRows, capacityapi.KueueAdmissionWorkload{
				Workload:               wlIdentity,
				Phase:                  classified.Phase,
				Admission:              admission,
				LocalQueue:             localQueueRef,
				ClusterQueue:           clusterQueueRef,
				ClusterQueueUnresolved: cqUnresolved,
				Owner:                  ownerRef,
				CreatedAt:              createdAt,
			})

		case classified.Phase == resourcecontext.KueuePhaseAdmitted:
			reserved, reservedKnown := workloadReservedQuota(w)
			prStatus := workloadPodsReadyStatus(w)
			admittedEntries = append(admittedEntries, &admittedWorkloadEntry{
				workload:        w,
				identity:        wlIdentity,
				localQueue:      localQueueRef,
				clusterQueue:    clusterQueueRef,
				owner:           ownerRef,
				reserved:        reserved,
				reservedKnown:   reservedKnown,
				podsReadyStatus: prStatus,
			})

		case classified.AwaitingAdmission() && classified.AdmissionCheckRejected():
			rejected.Count++
			// When QuotaReserved=True and Evicted=True overlap with a rejected
			// AdmissionCheck, the classifier keeps the rejected check in Blocker
			// while selecting eviction as State. Normalize the rejected bucket's
			// state and evidence to the rejected check so it is never counted as
			// active awaiting demand.
			fact := primaryAdmissionFact(admission)
			if admission.Blocker != nil && admission.Blocker.Code == resourcecontext.KueueAdmissionCheckRejected {
				fact = admission.Blocker
				admission.State = resourcecontext.KueueAdmissionCheckRejected
				admission.Attention = resourcecontext.KueueAttentionActionNeeded
				admission.Stale = admission.Blocker.Stale
			}
			accumulateReason(rejectedReasons, admission.State, admission.Attention, admission.Stale, fact, false, nil, false, false, false, nil, false, reasonQueueForAdmission(w, admission.Stale, clusterQueueRef, localQueueRef))
			rejectedRows = append(rejectedRows, capacityapi.KueueAdmissionWorkload{
				Workload:               wlIdentity,
				Phase:                  classified.Phase,
				Admission:              admission,
				LocalQueue:             localQueueRef,
				ClusterQueue:           clusterQueueRef,
				ClusterQueueUnresolved: cqUnresolved,
				Owner:                  ownerRef,
				CreatedAt:              createdAt,
			})

		case classified.AwaitingAdmission():
			awaiting.Count++
			fact := primaryAdmissionFact(admission)
			reasonQueue := reasonQueueForAdmission(w, admission.Stale, clusterQueueRef, localQueueRef)
			row := capacityapi.KueueAdmissionWorkload{
				Workload:               wlIdentity,
				Phase:                  classified.Phase,
				Admission:              admission,
				LocalQueue:             localQueueRef,
				ClusterQueue:           clusterQueueRef,
				ClusterQueueUnresolved: cqUnresolved,
				Owner:                  ownerRef,
				CreatedAt:              createdAt,
			}

			if classified.Phase == resourcecontext.KueuePhaseQuotaReserved {
				awaiting.QuotaReservedCount++
				reserved, reservedKnown := workloadReservedQuota(w)
				if !reservedKnown {
					awaitingReservedComplete = false
				}
				if len(reserved) > 0 {
					addResources(awaitingReserved, reserved)
				}
				if len(reserved) > 0 || !reservedKnown {
					rowCertainty := capacityapi.CertaintyExact
					if !reservedKnown {
						rowCertainty = capacityapi.CertaintyLowerBound
					}
					obs := QuantityObservation(reserved, rowCertainty, capacityapi.GranularityAggregate, input.GeneratedAt, "kueue.workloads.status.admission.podSetAssignments")
					row.ReservedQuota = &obs
				}
				accumulateReason(awaitingReasons, admission.State, admission.Attention, admission.Stale, fact, false, nil, false, false, true, reserved, reservedKnown, reasonQueue)
			} else {
				unreservedAwaitingCount++
				// Only trust status.resourceRequests when a fresh Kueue
				// scheduler cycle evaluated the Workload; controller-reconciled
				// verdicts (stopped/missing queues, gates) update QuotaReserved
				// without recalculating status.resourceRequests.
				useStatus := !admission.Stale && !workloadQuotaReservedStale(w) &&
					schedulinginsight.KueueStateFromSchedulerEvaluation(admission.State)
				declared, declaredKnown, declaredFromStatus := workloadEffectiveDeclaredRequests(w, useStatus)
				if declaredFromStatus {
					awaitingDeclaredFromStatus = true
				} else {
					awaitingDeclaredFromSpec = true
				}
				if !declaredKnown {
					awaitingDeclaredComplete = false
				}
				if len(declared) > 0 {
					addResources(awaitingDeclared, declared)
				}
				if len(declared) > 0 || !declaredKnown {
					rowCertainty := capacityapi.CertaintyExact
					if !declaredKnown {
						rowCertainty = capacityapi.CertaintyLowerBound
					}
					rowSource := "kueue.workloads.spec.podSets"
					if declaredFromStatus {
						rowSource = "kueue.workloads.status.resourceRequests"
					}
					obs := QuantityObservation(declared, rowCertainty, capacityapi.GranularityAggregate, input.GeneratedAt, rowSource)
					row.DeclaredDemand = &obs
				}
				accumulateReason(awaitingReasons, admission.State, admission.Attention, admission.Stale, fact, true, declared, declaredKnown, declaredFromStatus, false, nil, false, reasonQueue)
			}
			awaitingRows = append(awaitingRows, row)
		}
	}

	if unreservedAwaitingCount > 0 && (len(awaitingDeclared) > 0 || !awaitingDeclaredComplete) {
		certainty := baseCertainty
		if !awaitingDeclaredComplete {
			certainty = capacityapi.CertaintyLowerBound
		}
		obs := QuantityObservation(awaitingDeclared, certainty, capacityapi.GranularityAggregateNotBinpacked, input.GeneratedAt, declaredDemandSources(awaitingDeclaredFromStatus, awaitingDeclaredFromSpec)...)
		awaiting.DeclaredDemand = &obs
	}
	if awaiting.QuotaReservedCount > 0 && (len(awaitingReserved) > 0 || !awaitingReservedComplete) {
		certainty := baseCertainty
		if !awaitingReservedComplete {
			certainty = capacityapi.CertaintyLowerBound
		}
		obs := QuantityObservation(awaitingReserved, certainty, capacityapi.GranularityAggregate, input.GeneratedAt, "kueue.workloads.status.admission.podSetAssignments")
		awaiting.ReservedQuota = &obs
	}

	awaiting.ByReason = finalizeReasonBuckets(awaitingReasons, baseCertainty, input.GeneratedAt)
	awaiting.Workloads, awaiting.WorkloadsMeta = sortAndBoundWorkloads(awaitingRows, defaultKueueAwaitingWorkloadLimit)
	out.Awaiting = &awaiting

	rejected.ByReason = finalizeReasonBuckets(rejectedReasons, baseCertainty, input.GeneratedAt)
	rejected.Workloads, rejected.WorkloadsMeta = sortAndBoundWorkloads(rejectedRows, defaultKueueSeparatedWorkloadLimit)
	out.Rejected = &rejected

	deactivated.ByReason = finalizeReasonBuckets(deactivatedReasons, baseCertainty, input.GeneratedAt)
	deactivated.Workloads, deactivated.WorkloadsMeta = sortAndBoundWorkloads(deactivatedRows, defaultKueueSeparatedWorkloadLimit)
	out.Deactivated = &deactivated

	if input.PodsObserved {
		admittedSummary := buildAdmittedPendingPodsSummary(admittedEntries, input, workloadsExact, defaultKueueAdmittedWorkloadLimit)
		out.AdmittedWithPendingPods = &admittedSummary
	}

	return out
}

func sortedNonNilWorkloads(workloads []*unstructured.Unstructured) []*unstructured.Unstructured {
	ordered := make([]*unstructured.Unstructured, 0, len(workloads))
	for _, w := range workloads {
		if w != nil {
			ordered = append(ordered, w)
		}
	}
	slices.SortFunc(ordered, func(a, b *unstructured.Unstructured) int {
		return cmp.Or(
			strings.Compare(a.GetNamespace(), b.GetNamespace()),
			strings.Compare(a.GetName(), b.GetName()),
			strings.Compare(string(a.GetUID()), string(b.GetUID())),
		)
	})
	return ordered
}

func isResourceCoverageClusterExact(cov *resourceapi.Coverage) bool {
	if cov == nil {
		return false
	}
	return cov.Status == resourceapi.CoverageComplete &&
		len(cov.NarrowedBy) == 0 &&
		cov.Scope.Type == resourceapi.ScopeAllNamespaces
}

func kueueWorkloadIdentityKey(w *unstructured.Unstructured) string {
	if uid := string(w.GetUID()); uid != "" {
		return uid
	}
	return w.GetNamespace() + "/" + w.GetName()
}

func workloadResourceIdentity(w *unstructured.Unstructured) capacityapi.ResourceIdentity {
	return capacityapi.ResourceIdentity{
		Ref: subject.Ref{
			Group:     kueueGroup,
			Kind:      "Workload",
			Namespace: w.GetNamespace(),
			Name:      w.GetName(),
		},
		APIVersion: w.GetAPIVersion(),
		UID:        string(w.GetUID()),
	}
}

func workloadControllerOwnerIdentity(w *unstructured.Unstructured) *capacityapi.ResourceIdentity {
	for _, ref := range w.GetOwnerReferences() {
		if ref.Controller == nil || !*ref.Controller {
			continue
		}
		return &capacityapi.ResourceIdentity{
			Ref: subject.Ref{
				Group:     resourceid.GroupFromAPIVersion(ref.APIVersion),
				Kind:      ref.Kind,
				Namespace: w.GetNamespace(),
				Name:      ref.Name,
			},
			APIVersion: ref.APIVersion,
			UID:        string(ref.UID),
		}
	}
	return nil
}

func workloadCreatedAt(w *unstructured.Unstructured) *time.Time {
	ts := w.GetCreationTimestamp()
	if ts.IsZero() {
		return nil
	}
	t := ts.UTC()
	return &t
}

func resolveKueueQueueRefs(w *unstructured.Unstructured, queueName string, localQueues kueuequeues.LocalQueues) (localQueueRef, clusterQueueRef *capacityapi.ResourceIdentity, clusterQueueUnresolved bool) {
	if queueName != "" {
		localQueueRef = &capacityapi.ResourceIdentity{
			Ref: subject.Ref{
				Group:     kueueGroup,
				Kind:      "LocalQueue",
				Namespace: w.GetNamespace(),
				Name:      queueName,
			},
		}
	}
	clusterQueueName := kueuequeues.ReservedIn(w)
	if clusterQueueName == "" && queueName != "" {
		if localQueues == nil {
			clusterQueueUnresolved = true
		} else {
			lq, read := localQueues.Get(w.GetNamespace(), queueName)
			if !read {
				clusterQueueUnresolved = true
			} else if lq != nil {
				clusterQueueName = kueuequeues.LocalQueueTarget(lq)
				localQueueRef.APIVersion = lq.GetAPIVersion()
				localQueueRef.UID = string(lq.GetUID())
			}
		}
	} else if queueName != "" && localQueues != nil {
		if lq, read := localQueues.Get(w.GetNamespace(), queueName); read && lq != nil {
			localQueueRef.APIVersion = lq.GetAPIVersion()
			localQueueRef.UID = string(lq.GetUID())
		}
	}
	if clusterQueueName != "" {
		clusterQueueRef = &capacityapi.ResourceIdentity{
			Ref: subject.Ref{
				Group: kueueGroup,
				Kind:  "ClusterQueue",
				Name:  clusterQueueName,
			},
		}
	}
	return localQueueRef, clusterQueueRef, clusterQueueUnresolved
}

func primaryAdmissionFact(admission resourcecontext.KueueAdmissionState) *resourcecontext.KueueAdmissionFact {
	if admission.Inactive != nil && admission.Inactive.Code == admission.State {
		return admission.Inactive
	}
	if admission.Blocker != nil && admission.Blocker.Code == admission.State {
		return admission.Blocker
	}
	if admission.Disruption != nil && admission.Disruption.Code == admission.State {
		return admission.Disruption
	}
	if admission.Blocker != nil {
		return admission.Blocker
	}
	if admission.Inactive != nil {
		return admission.Inactive
	}
	return admission.Disruption
}

// reasonQueueForAdmission avoids attributing a stale controller verdict (whose
// observedGeneration predates a spec edit such as moving spec.queueName) to a
// ClusterQueue resolved from the newly edited spec. Only an active reservation
// in status.admission.clusterQueue was genuinely evaluated by that queue.
func reasonQueueForAdmission(w *unstructured.Unstructured, stale bool, clusterQueue, localQueue *capacityapi.ResourceIdentity) *capacityapi.ResourceIdentity {
	if stale && kueuequeues.ReservedIn(w) == "" {
		return nil
	}
	if clusterQueue != nil {
		return clusterQueue
	}
	return localQueue
}

func accumulateReason(
	buckets map[reasonKey]*reasonAccumulator,
	state resourcecontext.KueueAdmissionCode,
	attention resourcecontext.KueueAttention,
	stale bool,
	fact *resourcecontext.KueueAdmissionFact,
	declaredApplies bool,
	declared corev1.ResourceList,
	declaredKnown bool,
	declaredFromStatus bool,
	reservedApplies bool,
	reserved corev1.ResourceList,
	reservedKnown bool,
	queue *capacityapi.ResourceIdentity,
) {
	key := reasonKey{state: state, attention: attention, stale: stale}
	acc := buckets[key]
	if acc == nil {
		acc = &reasonAccumulator{
			state:            state,
			attention:        attention,
			stale:            stale,
			declared:         corev1.ResourceList{},
			declaredComplete: true,
			reserved:         corev1.ResourceList{},
			reservedComplete: true,
			queues:           map[string]*reasonQueueCount{},
		}
		buckets[key] = acc
	}
	acc.count++
	if fact != nil && acc.sampleMessage == "" && fact.Message != "" {
		acc.sampleMessage = fact.Message
	}
	if queue != nil {
		qKey := queue.Ref.Kind + "/" + queue.Ref.Namespace + "/" + queue.Ref.Name
		qc := acc.queues[qKey]
		if qc == nil {
			qc = &reasonQueueCount{identity: *queue}
			acc.queues[qKey] = qc
		}
		qc.count++
	}
	if declaredApplies {
		acc.declaredCount++
		if declaredFromStatus {
			acc.declaredFromStatus = true
		} else {
			acc.declaredFromSpec = true
		}
		if !declaredKnown {
			acc.declaredComplete = false
		}
		if len(declared) > 0 {
			addResources(acc.declared, declared)
		}
	}
	if reservedApplies {
		acc.reservedCount++
		if !reservedKnown {
			acc.reservedComplete = false
		}
		if len(reserved) > 0 {
			addResources(acc.reserved, reserved)
		}
	}
}

func finalizeReasonBuckets(buckets map[reasonKey]*reasonAccumulator, baseCertainty capacityapi.Certainty, generatedAt time.Time) []capacityapi.KueueReasonBucket {
	out := make([]capacityapi.KueueReasonBucket, 0, len(buckets))
	for _, acc := range buckets {
		bucket := capacityapi.KueueReasonBucket{
			State:         acc.state,
			Attention:     acc.attention,
			Stale:         acc.stale,
			Count:         acc.count,
			SampleMessage: acc.sampleMessage,
			Queues:        []capacityapi.ResourceIdentity{},
		}
		if len(acc.queues) > 0 {
			qList := make([]*reasonQueueCount, 0, len(acc.queues))
			for _, qc := range acc.queues {
				qList = append(qList, qc)
			}
			slices.SortFunc(qList, func(a, b *reasonQueueCount) int {
				return cmp.Or(
					cmp.Compare(b.count, a.count),
					strings.Compare(a.identity.Ref.Kind, b.identity.Ref.Kind),
					strings.Compare(a.identity.Ref.Namespace, b.identity.Ref.Namespace),
					strings.Compare(a.identity.Ref.Name, b.identity.Ref.Name),
				)
			})
			bucket.QueuesMeta.Total = len(qList)
			if len(qList) > defaultKueueReasonQueueLimit {
				bucket.QueuesMeta.Truncated = true
				qList = qList[:defaultKueueReasonQueueLimit]
			}
			bucket.QueuesMeta.Returned = len(qList)
			for _, qc := range qList {
				bucket.Queues = append(bucket.Queues, qc.identity)
			}
		}
		if acc.declaredCount > 0 && (len(acc.declared) > 0 || !acc.declaredComplete) {
			certainty := baseCertainty
			if !acc.declaredComplete {
				certainty = capacityapi.CertaintyLowerBound
			}
			obs := QuantityObservation(acc.declared, certainty, capacityapi.GranularityAggregateNotBinpacked, generatedAt, declaredDemandSources(acc.declaredFromStatus, acc.declaredFromSpec)...)
			bucket.DeclaredDemand = &obs
		}
		if acc.reservedCount > 0 && (len(acc.reserved) > 0 || !acc.reservedComplete) {
			certainty := baseCertainty
			if !acc.reservedComplete {
				certainty = capacityapi.CertaintyLowerBound
			}
			obs := QuantityObservation(acc.reserved, certainty, capacityapi.GranularityAggregate, generatedAt, "kueue.workloads.status.admission.podSetAssignments")
			bucket.ReservedQuota = &obs
		}
		out = append(out, bucket)
	}
	slices.SortFunc(out, func(a, b capacityapi.KueueReasonBucket) int {
		staleOrder := 0
		if a.Stale != b.Stale {
			if a.Stale {
				staleOrder = 1
			} else {
				staleOrder = -1
			}
		}
		return cmp.Or(
			cmp.Compare(b.Count, a.Count),
			staleOrder,
			strings.Compare(string(a.State), string(b.State)),
			strings.Compare(string(a.Attention), string(b.Attention)),
		)
	})
	return out
}

func sortAndBoundWorkloads(rows []capacityapi.KueueAdmissionWorkload, limit int) ([]capacityapi.KueueAdmissionWorkload, capacityapi.BoundedResultMeta) {
	slices.SortFunc(rows, func(a, b capacityapi.KueueAdmissionWorkload) int {
		return cmp.Or(
			strings.Compare(a.Workload.Ref.Namespace, b.Workload.Ref.Namespace),
			strings.Compare(a.Workload.Ref.Name, b.Workload.Ref.Name),
			strings.Compare(a.Workload.UID, b.Workload.UID),
		)
	})
	meta := capacityapi.BoundedResultMeta{Total: len(rows)}
	if len(rows) > limit {
		meta.Truncated = true
		rows = rows[:limit]
	}
	meta.Returned = len(rows)
	if rows == nil {
		rows = []capacityapi.KueueAdmissionWorkload{}
	}
	return rows, meta
}

type identityClaim struct {
	entry     *admittedWorkloadEntry
	uid       types.UID
	ambiguous bool
}

func addIdentityClaim(table map[string]*identityClaim, key string, entry *admittedWorkloadEntry, uid types.UID) {
	existing, ok := table[key]
	if !ok {
		table[key] = &identityClaim{entry: entry, uid: uid}
		return
	}
	if existing.entry == entry {
		if existing.uid == "" && uid != "" {
			existing.uid = uid
		}
		return
	}
	existing.ambiguous = true
	existing.entry = nil
}

func resolveIdentityClaim(table map[string]*identityClaim, key string, candidateUID types.UID) (*admittedWorkloadEntry, bool) {
	claim := table[key]
	if claim == nil {
		return nil, false
	}
	if claim.ambiguous {
		return nil, true
	}
	// Never match when both sides carry a UID and the UIDs disagree (e.g. a
	// recreated Pod or Job reusing the same name as an older admitted Workload).
	if claim.uid != "" && candidateUID != "" && claim.uid != candidateUID {
		return nil, false
	}
	return claim.entry, false
}

func buildAdmittedPendingPodsSummary(
	entries []*admittedWorkloadEntry,
	input KueueAdmissionInput,
	workloadsExact bool,
	limit int,
) capacityapi.KueueAdmittedPendingPodsSummary {
	summary := capacityapi.NewKueueAdmittedPendingPodsSummary()
	certainty := capacityapi.CertaintyLowerBound
	if input.PodsExact && workloadsExact {
		certainty = capacityapi.CertaintyExact
	}
	summary.Certainty = certainty

	if len(entries) == 0 || len(input.Pods) == 0 {
		return summary
	}

	slices.SortFunc(entries, func(a, b *admittedWorkloadEntry) int {
		return cmp.Or(
			strings.Compare(a.identity.Ref.Namespace, b.identity.Ref.Namespace),
			strings.Compare(a.identity.Ref.Name, b.identity.Ref.Name),
			strings.Compare(a.identity.UID, b.identity.UID),
		)
	})

	byPodUID := map[string]*identityClaim{}
	byPodName := map[string]*identityClaim{}
	byOwnerUID := map[string]*identityClaim{}
	byOwnerRef := map[string]*identityClaim{}
	admittedNamespaces := map[string]bool{}

	for _, entry := range entries {
		ns := entry.workload.GetNamespace()
		admittedNamespaces[ns] = true
		var controllerUID types.UID
		for _, ref := range entry.workload.GetOwnerReferences() {
			group := resourceid.GroupFromAPIVersion(ref.APIVersion)
			if group == "" && ref.Kind == "Pod" {
				if ref.UID != "" {
					addIdentityClaim(byPodUID, ns+"\x00"+string(ref.UID), entry, ref.UID)
				}
				addIdentityClaim(byPodName, ns+"\x00"+ref.Name, entry, ref.UID)
			}
			if ref.Controller != nil && *ref.Controller {
				if ref.UID != "" {
					controllerUID = ref.UID
					addIdentityClaim(byOwnerUID, ns+"\x00"+string(ref.UID), entry, ref.UID)
				}
				addIdentityClaim(byOwnerRef, ownerRefLookupKey(ns, group, ref.Kind, ref.Name), entry, ref.UID)
			}
		}
		// Only index kueue.x-k8s.io/job-uid when it does not conflict with the
		// Workload's authoritative controller OwnerReference UID.
		if jobUID := entry.workload.GetLabels()["kueue.x-k8s.io/job-uid"]; jobUID != "" {
			if controllerUID == "" || string(controllerUID) == jobUID {
				addIdentityClaim(byOwnerUID, ns+"\x00"+jobUID, entry, types.UID(jobUID))
			}
		}
	}

	seenPods := make(map[string]bool, len(input.Pods))
	incompleteJoin := false
	for _, pod := range input.Pods {
		if !isCapacityPendingPod(pod) {
			continue
		}
		// Kueue Workloads and their Pods always live in the same namespace, so
		// Pods in namespaces with no admitted Workloads never need owner lookups.
		if !admittedNamespaces[pod.Namespace] {
			continue
		}
		podKey := string(pod.UID)
		if podKey == "" {
			podKey = pod.Namespace + "\x00" + pod.Name
		}
		if seenPods[podKey] {
			continue
		}
		seenPods[podKey] = true

		matched, isAmbiguous, chainComplete := matchPodToAdmittedWorkload(pod, byPodUID, byPodName, byOwnerUID, byOwnerRef, input.ResolvePodOwners)
		if isAmbiguous {
			incompleteJoin = true
			continue
		}
		if matched == nil {
			// If an unmatched Pending Pod shares a namespace with an admitted
			// Workload and its controller chain was not followed to a proven
			// terminal owner (e.g. Pod -> RS -> Deploy -> AppWrapper,
			// Pod -> RayCluster -> RayJob, RBAC denial, or SAR budget exhaustion),
			// we cannot assert exact zero/exact count for AdmittedWithPendingPods.
			if !chainComplete {
				incompleteJoin = true
			}
			continue
		}
		matched.pendingPods = append(matched.pendingPods, pod)
	}

	if incompleteJoin {
		certainty = capacityapi.CertaintyLowerBound
		summary.Certainty = certainty
	}

	totalPendingRequests := corev1.ResourceList{}
	totalReserved := corev1.ResourceList{}
	allReservedKnown := true
	var rows []capacityapi.KueueAdmittedPendingWorkload

	for _, entry := range entries {
		if len(entry.pendingPods) == 0 {
			continue
		}
		summary.WorkloadCount++
		summary.PendingPodCount += len(entry.pendingPods)

		podRequests := corev1.ResourceList{}
		for _, pod := range entry.pendingPods {
			req := EffectivePodRequests(pod)
			delete(req, corev1.ResourcePods)
			addResources(podRequests, req)
		}
		addResources(totalPendingRequests, podRequests)

		row := capacityapi.KueueAdmittedPendingWorkload{
			Workload:        entry.identity,
			LocalQueue:      entry.localQueue,
			ClusterQueue:    entry.clusterQueue,
			Owner:           entry.owner,
			PendingPodCount: len(entry.pendingPods),
			PodsReadyStatus: entry.podsReadyStatus,
		}
		if len(podRequests) > 0 {
			obs := QuantityObservation(podRequests, certainty, capacityapi.GranularityAggregateNotBinpacked, input.GeneratedAt, "pods.spec.resources")
			row.PendingPodRequests = &obs
		}
		if len(entry.reserved) > 0 {
			addResources(totalReserved, entry.reserved)
		}
		if len(entry.reserved) > 0 || !entry.reservedKnown {
			rowResCertainty := capacityapi.CertaintyExact
			if !entry.reservedKnown {
				rowResCertainty = capacityapi.CertaintyLowerBound
			}
			obs := QuantityObservation(entry.reserved, rowResCertainty, capacityapi.GranularityAggregate, input.GeneratedAt, "kueue.workloads.status.admission.podSetAssignments")
			row.ReservedQuota = &obs
		}
		if !entry.reservedKnown {
			allReservedKnown = false
		}
		rows = append(rows, row)
	}

	if summary.WorkloadCount > 0 {
		if len(totalPendingRequests) > 0 {
			obs := QuantityObservation(totalPendingRequests, certainty, capacityapi.GranularityAggregateNotBinpacked, input.GeneratedAt, "pods.spec.resources")
			summary.PendingPodRequests = &obs
		}
		if len(totalReserved) > 0 || !allReservedKnown {
			resCertainty := certainty
			if !allReservedKnown {
				resCertainty = capacityapi.CertaintyLowerBound
			}
			obs := QuantityObservation(totalReserved, resCertainty, capacityapi.GranularityAggregate, input.GeneratedAt, "kueue.workloads.status.admission.podSetAssignments")
			summary.ReservedQuota = &obs
		}
	}

	summary.WorkloadsMeta.Total = len(rows)
	if len(rows) > limit {
		summary.WorkloadsMeta.Truncated = true
		rows = rows[:limit]
	}
	summary.WorkloadsMeta.Returned = len(rows)
	if rows == nil {
		rows = []capacityapi.KueueAdmittedPendingWorkload{}
	}
	summary.Workloads = rows
	return summary
}

func ownerRefLookupKey(namespace, group, kind, name string) string {
	return namespace + "\x00" + group + "\x00" + kind + "\x00" + name
}

func matchPodToAdmittedWorkload(
	pod *corev1.Pod,
	byPodUID map[string]*identityClaim,
	byPodName map[string]*identityClaim,
	byOwnerUID map[string]*identityClaim,
	byOwnerRef map[string]*identityClaim,
	resolvePodOwners func(*corev1.Pod) ([]KueuePodOwner, bool),
) (*admittedWorkloadEntry, bool, bool) {
	// 1. Direct Pod match (plain-Pod / Pod-group Kueue Workloads).
	if pod.UID != "" {
		if entry, amb := resolveIdentityClaim(byPodUID, pod.Namespace+"\x00"+string(pod.UID), pod.UID); entry != nil || amb {
			return entry, amb, true
		}
	}
	if entry, amb := resolveIdentityClaim(byPodName, pod.Namespace+"\x00"+pod.Name, pod.UID); entry != nil || amb {
		return entry, amb, true
	}

	// 2. Direct controller OwnerReference match (e.g. Pod -> Job).
	hasController := false
	for _, ref := range pod.OwnerReferences {
		if ref.Controller == nil || !*ref.Controller {
			continue
		}
		hasController = true
		if ref.UID != "" {
			if entry, amb := resolveIdentityClaim(byOwnerUID, pod.Namespace+"\x00"+string(ref.UID), ref.UID); entry != nil || amb {
				return entry, amb, true
			}
		}
		group := resourceid.GroupFromAPIVersion(ref.APIVersion)
		if entry, amb := resolveIdentityClaim(byOwnerRef, ownerRefLookupKey(pod.Namespace, group, ref.Kind, ref.Name), ref.UID); entry != nil || amb {
			return entry, amb, true
		}
		break
	}
	if !hasController {
		return nil, false, true
	}

	// 3. Verified multi-hop ancestor match (e.g. Pod -> Job -> JobSet,
	// Pod -> ReplicaSet -> Deployment -> AppWrapper). Every intermediate hop
	// must have been UID-verified by the resolver.
	if resolvePodOwners != nil {
		ancestors, chainComplete := resolvePodOwners(pod)
		for _, anc := range ancestors {
			if anc.Namespace != pod.Namespace {
				continue
			}
			if anc.UID != "" {
				if entry, amb := resolveIdentityClaim(byOwnerUID, pod.Namespace+"\x00"+string(anc.UID), anc.UID); entry != nil || amb {
					return entry, amb, true
				}
			}
			if entry, amb := resolveIdentityClaim(byOwnerRef, ownerRefLookupKey(pod.Namespace, anc.Group, anc.Kind, anc.Name), anc.UID); entry != nil || amb {
				return entry, amb, true
			}
		}
		return nil, false, chainComplete
	}
	return nil, false, true
}

func declaredDemandSources(fromStatus, fromSpec bool) []string {
	switch {
	case fromStatus && fromSpec:
		return []string{"kueue.workloads.status.resourceRequests", "kueue.workloads.spec.podSets"}
	case fromStatus:
		return []string{"kueue.workloads.status.resourceRequests"}
	default:
		return []string{"kueue.workloads.spec.podSets"}
	}
}

// workloadQuotaReservedStale reports whether the Workload's QuotaReserved
// condition carries an observedGeneration older than metadata.generation, which
// indicates status.resourceRequests was written before the latest spec edit.
func workloadQuotaReservedStale(w *unstructured.Unstructured) bool {
	gen := w.GetGeneration()
	if gen <= 0 {
		return false
	}
	items, _, _ := unstructured.NestedSlice(w.Object, "status", "conditions")
	for _, item := range items {
		cond, ok := item.(map[string]any)
		if !ok || cond["type"] != "QuotaReserved" {
			continue
		}
		obs, ok := parseUnstructuredInt64(cond["observedGeneration"])
		return ok && obs > 0 && obs < gen
	}
	return false
}

// workloadEffectiveDeclaredRequests prefers Kueue's scheduler-propagated
// status.resourceRequests when present and fresh (capturing RuntimeClass
// overhead, LimitRange defaults, resourceTransformations, DRA logical
// resources, and reclaimablePods), falling back to spec.podSets when absent or
// stale.
func workloadEffectiveDeclaredRequests(w *unstructured.Unstructured, allowStatus bool) (corev1.ResourceList, bool, bool) {
	if allowStatus {
		if res, present, complete := workloadStatusResourceRequests(w); present {
			return res, complete, true
		}
	}
	res, complete := workloadDeclaredRequests(w)
	return res, complete, false
}

// workloadStatusResourceRequests sums Kueue's status.resourceRequests[].resources
// (each PodSetRequest entry already carries the PodSet's total effective request
// after count multiplication, reclaimablePods, overhead, LimitRange defaults,
// resourceTransformations, and DRA logical resources).
func workloadStatusResourceRequests(w *unstructured.Unstructured) (corev1.ResourceList, bool, bool) {
	rawReqs, found, _ := unstructured.NestedSlice(w.Object, "status", "resourceRequests")
	if !found || len(rawReqs) == 0 {
		return nil, false, false
	}
	total := corev1.ResourceList{}
	complete := true
	for _, item := range rawReqs {
		entry, ok := item.(map[string]any)
		if !ok {
			complete = false
			continue
		}
		rawResources, present := entry["resources"]
		if !present || rawResources == nil {
			continue
		}
		resMap, ok := rawResources.(map[string]any)
		if !ok {
			complete = false
			continue
		}
		if !addUnstructuredResourceMap(total, resMap) {
			complete = false
		}
	}
	return total, true, complete
}

// workloadDeclaredRequests computes the total declared resource requests of a
// Kueue Workload consistently from spec.podSets using the same
// component-helpers/resource.PodRequests helper Capacity uses for Pods,
// matching Kueue's KEP-2837 pod-level limit->request defaulting and
// max(PodRequests, AggregateContainerRequests) + Overhead guard.
func workloadDeclaredRequests(w *unstructured.Unstructured) (corev1.ResourceList, bool) {
	rawPodSets, found, _ := unstructured.NestedSlice(w.Object, "spec", "podSets")
	if !found || len(rawPodSets) == 0 {
		return nil, false
	}
	total := corev1.ResourceList{}
	complete := true
	for _, item := range rawPodSets {
		ps, ok := item.(map[string]any)
		if !ok {
			complete = false
			continue
		}
		count := int64(1)
		if rawCount, hasCount := ps["count"]; hasCount && rawCount != nil {
			switch typed := rawCount.(type) {
			case int64:
				count = typed
			case float64:
				count = int64(typed)
			case int:
				count = int64(typed)
			default:
				complete = false
				continue
			}
		}
		if count <= 0 {
			continue
		}
		templateSpec, hasSpec, _ := unstructured.NestedMap(ps, "template", "spec")
		if !hasSpec {
			complete = false
			continue
		}
		var podSpec corev1.PodSpec
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(templateSpec, &podSpec); err != nil {
			complete = false
			continue
		}
		applyContainerLimitRequestDefaults(&podSpec)
		pod := &corev1.Pod{Spec: podSpec}
		opts := resourcehelper.PodResourcesOptions{
			UseStatusResources: false,
			InPlacePodLevelResourcesVerticalScalingEnabled: true,
		}
		exclOpts := opts
		exclOpts.ExcludeOverhead = true
		perPod := resourcehelper.PodRequests(pod, exclOpts)
		containerReqs := resourcehelper.AggregateContainerRequests(pod, opts)
		for name, qty := range containerReqs {
			if cur, ok := perPod[name]; !ok || qty.Cmp(cur) > 0 {
				perPod[name] = qty.DeepCopy()
			}
		}
		if len(podSpec.Overhead) > 0 {
			addResources(perPod, podSpec.Overhead)
		}
		delete(perPod, corev1.ResourcePods)
		addResources(total, multiplyResourceList(perPod, count))
	}
	return total, complete
}

// applyContainerLimitRequestDefaults mirrors Kubernetes Pod defaulting for
// pod templates: when a container or pod-level Resources (KEP-2837) specifies
// a limit without a matching request (standard for GPU extended resources),
// Kubernetes defaults request = limit.
func applyContainerLimitRequestDefaults(spec *corev1.PodSpec) {
	fillRes := func(res *corev1.ResourceRequirements) {
		if res == nil || len(res.Limits) == 0 {
			return
		}
		if res.Requests == nil {
			res.Requests = corev1.ResourceList{}
		}
		for name, limit := range res.Limits {
			if _, exists := res.Requests[name]; !exists {
				res.Requests[name] = limit.DeepCopy()
			}
		}
	}
	for i := range spec.Containers {
		fillRes(&spec.Containers[i].Resources)
	}
	for i := range spec.InitContainers {
		fillRes(&spec.InitContainers[i].Resources)
	}
	fillRes(spec.Resources)
}

// workloadReservedQuota sums Kueue's status.admission.podSetAssignments[].resourceUsage
// (each entry carries the podSet total for its admitted count), accounting for
// partial admission + status.reclaimablePods (effective count is
// min(admittedCount, specCount - reclaimable), with omitted assignment count
// defaulting to spec.podSets[].count per Kueue's API contract) and treating
// omitted resourceUsage on a flavor-free podSet assignment as zero.
func workloadReservedQuota(w *unstructured.Unstructured) (corev1.ResourceList, bool) {
	rawAssignments, found, _ := unstructured.NestedSlice(w.Object, "status", "admission", "podSetAssignments")
	if !found || len(rawAssignments) == 0 {
		return nil, false
	}
	reclaimable := workloadReclaimablePods(w)
	specCounts := workloadSpecPodSetCounts(w)
	total := corev1.ResourceList{}
	complete := true
	for _, item := range rawAssignments {
		entry, ok := item.(map[string]any)
		if !ok {
			complete = false
			continue
		}
		rawUsage, present := entry["resourceUsage"]
		if !present || rawUsage == nil {
			// Kueue omits resourceUsage when a PodSet consumes no flavored
			// resources (flavorassigner omitempty); that is 0 usage, not an error.
			continue
		}
		usageMap, ok := rawUsage.(map[string]any)
		if !ok {
			complete = false
			continue
		}
		podSetName, _ := entry["name"].(string)
		reclaimed := reclaimable[podSetName]
		if reclaimed > 0 {
			specCount, hasSpecCount := specCounts[podSetName]
			admittedCount, hasAdmittedCount := parseUnstructuredInt64(entry["count"])
			if !hasAdmittedCount && hasSpecCount {
				// Kueue defines PodSetAssignment.Count default as spec.podSets[].count.
				admittedCount = specCount
				hasAdmittedCount = true
			}
			if !hasAdmittedCount || admittedCount <= 0 || !hasSpecCount || specCount <= 0 {
				complete = false
				continue
			}
			postReclaimSpec := specCount - reclaimed
			if postReclaimSpec >= admittedCount {
				// Partial admission: reclaiming pods above the admitted count
				// leaves all admittedCount pods charged in quota.
				if !addUnstructuredResourceMap(total, usageMap) {
					complete = false
				}
				continue
			}
			if postReclaimSpec <= 0 {
				continue
			}
			parsed := corev1.ResourceList{}
			if !addUnstructuredResourceMap(parsed, usageMap) {
				complete = false
			}
			scaled, exact := scaleResourceListExact(parsed, postReclaimSpec, admittedCount)
			if !exact {
				complete = false
			}
			addResources(total, scaled)
			continue
		}
		if !addUnstructuredResourceMap(total, usageMap) {
			complete = false
		}
	}
	return total, complete
}

func workloadSpecPodSetCounts(w *unstructured.Unstructured) map[string]int64 {
	rawPodSets, found, _ := unstructured.NestedSlice(w.Object, "spec", "podSets")
	if !found || len(rawPodSets) == 0 {
		return nil
	}
	out := make(map[string]int64, len(rawPodSets))
	for _, item := range rawPodSets {
		ps, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := ps["name"].(string)
		if name == "" {
			continue
		}
		count := int64(1)
		if rawCount, hasCount := ps["count"]; hasCount && rawCount != nil {
			parsed, ok := parseUnstructuredInt64(rawCount)
			if !ok {
				continue
			}
			count = parsed
		}
		out[name] = count
	}
	return out
}

func workloadReclaimablePods(w *unstructured.Unstructured) map[string]int64 {
	raw, found, _ := unstructured.NestedSlice(w.Object, "status", "reclaimablePods")
	if !found || len(raw) == 0 {
		return nil
	}
	out := make(map[string]int64, len(raw))
	for _, item := range raw {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := entry["name"].(string)
		count, ok := parseUnstructuredInt64(entry["count"])
		if name != "" && ok && count > 0 {
			out[name] = count
		}
	}
	return out
}

func parseUnstructuredInt64(raw any) (int64, bool) {
	switch typed := raw.(type) {
	case int64:
		return typed, true
	case int:
		return int64(typed), true
	case float64:
		if typed == float64(int64(typed)) {
			return int64(typed), true
		}
	}
	return 0, false
}

// scaleResourceListExact scales each resource quantity by num/den using
// arbitrary-precision arithmetic (avoiding int64 overflow on large memory
// values) and milli-precision for CPU or already-fractional quantities so e.g.
// reclaiming 1 of 2 Pods from a 3-CPU reservation yields 1500m (1.5 CPU) exact.
// If any quantity is not evenly divisible at its precision, it stores the floor
// and reports exact=false so certainty drops to lower_bound.
func scaleResourceListExact(src corev1.ResourceList, num, den int64) (corev1.ResourceList, bool) {
	out := corev1.ResourceList{}
	exact := true
	bigNum := big.NewInt(num)
	bigDen := big.NewInt(den)
	bigThousand := big.NewInt(1000)

	for name, q := range src {
		wholeVal := q.Value()
		isWhole := q.Cmp(*resource.NewQuantity(wholeVal, q.Format)) == 0
		if isWhole {
			prod := new(big.Int).Mul(big.NewInt(wholeVal), bigNum)
			quo, rem := new(big.Int).QuoRem(prod, bigDen, new(big.Int))
			if rem.Sign() == 0 && quo.IsInt64() {
				out[name] = *resource.NewQuantity(quo.Int64(), q.Format)
				continue
			}
			if name == corev1.ResourceCPU {
				prodMilli := new(big.Int).Mul(prod, bigThousand)
				quoM, remM := new(big.Int).QuoRem(prodMilli, bigDen, new(big.Int))
				if remM.Sign() != 0 || !quoM.IsInt64() {
					exact = false
				}
				if quoM.IsInt64() {
					out[name] = *resource.NewMilliQuantity(quoM.Int64(), q.Format)
				}
				continue
			}
			exact = false
			if quo.IsInt64() {
				out[name] = *resource.NewQuantity(quo.Int64(), q.Format)
			}
			continue
		}

		mv := q.MilliValue()
		prod := new(big.Int).Mul(big.NewInt(mv), bigNum)
		quo, rem := new(big.Int).QuoRem(prod, bigDen, new(big.Int))
		if rem.Sign() != 0 || !quo.IsInt64() {
			exact = false
		}
		if quo.IsInt64() {
			out[name] = *resource.NewMilliQuantity(quo.Int64(), q.Format)
		}
	}
	return out, exact
}

func addUnstructuredResourceMap(dst corev1.ResourceList, src map[string]any) bool {
	complete := true
	for name, raw := range src {
		if name == string(corev1.ResourcePods) {
			continue
		}
		var text string
		switch typed := raw.(type) {
		case string:
			text = typed
		case int64:
			text = resource.NewQuantity(typed, resource.DecimalSI).String()
		case float64:
			if typed == float64(int64(typed)) {
				text = resource.NewQuantity(int64(typed), resource.DecimalSI).String()
			} else {
				complete = false
				continue
			}
		default:
			complete = false
			continue
		}
		q, err := resource.ParseQuantity(text)
		if err != nil {
			complete = false
			continue
		}
		resName := corev1.ResourceName(name)
		current := dst[resName]
		current.Add(q)
		dst[resName] = current
	}
	return complete
}

func workloadPodsReadyStatus(w *unstructured.Unstructured) string {
	items, _, _ := unstructured.NestedSlice(w.Object, "status", "conditions")
	for _, item := range items {
		cond, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if cond["type"] == "PodsReady" {
			status, _ := cond["status"].(string)
			return status
		}
	}
	return ""
}
