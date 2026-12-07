package capacity

import (
	"cmp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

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
	defaultKueueQueueLimit             = 25
	defaultKueueQueueLocalQueueLimit   = 10
	defaultKueueQueueTopReasonLimit    = 5
	defaultKueueReasonQueueLimit       = 3
	maxKueuePodsReadyMessageBytes      = 256
)

type KueueAdmissionInput struct {
	GeneratedAt          time.Time
	Workloads            []*unstructured.Unstructured
	WorkloadsCoverage    *resourceapi.Coverage
	WorkloadsError       *resourceapi.ReadError
	LocalQueues          kueuequeues.LocalQueues
	LocalQueuesCoverage  *resourceapi.Coverage
	LocalQueuesError     *resourceapi.ReadError
	SubmissionUnresolved *resourceapi.NameSet

	Pods            []*corev1.Pod
	PodsObserved    bool
	PodsExact       bool
	ResolvePodOwner func(*corev1.Pod) *subject.Ref

	MaxAwaitingWorkloads        int
	MaxSeparatedWorkloads       int
	MaxAdmittedPendingWorkloads int
	MaxQueues                   int
	MaxQueueLocalQueues         int
	MaxQueueTopReasons          int
}

type reasonKey struct {
	state     resourcecontext.KueueAdmissionCode
	attention resourcecontext.KueueAttention
}

type reasonQueueCount struct {
	identity capacityapi.ResourceIdentity
	count    int
}

type reasonAccumulator struct {
	state            resourcecontext.KueueAdmissionCode
	attention        resourcecontext.KueueAttention
	count            int
	nativeReason     string
	sampleMessage    string
	declared         corev1.ResourceList
	declaredCount    int
	declaredComplete bool
	reserved         corev1.ResourceList
	reservedCount    int
	reservedComplete bool
	queues           map[string]*reasonQueueCount
}

type queueAccumulator struct {
	key                     string
	clusterQueue            *capacityapi.ResourceIdentity
	localQueuesByKey        map[string]capacityapi.ResourceIdentity
	clusterQueueUnresolved  bool
	awaitingCount           int
	pendingCount            int
	quotaReservedCount      int
	rejectedCount           int
	deactivatedCount        int
	admittedPendingPodCount int
	declared                corev1.ResourceList
	declaredCount           int
	declaredComplete        bool
	reserved                corev1.ResourceList
	reservedCount           int
	reservedComplete        bool
	awaitingReasons         map[reasonKey]*reasonAccumulator
}

type admittedWorkloadEntry struct {
	workload         *unstructured.Unstructured
	identity         capacityapi.ResourceIdentity
	localQueue       *capacityapi.ResourceIdentity
	clusterQueue     *capacityapi.ResourceIdentity
	owner            *capacityapi.ResourceIdentity
	queueKey         string
	reserved         corev1.ResourceList
	reservedKnown    bool
	podsReadyStatus  string
	podsReadyMessage string
	createdAt        *time.Time
	pendingPods      []*corev1.Pod
}

// BuildKueueAdmissionOverview projects Kueue Workloads into Capacity's
// admission summary using the shared schedulinginsight classifier.
func BuildKueueAdmissionOverview(input KueueAdmissionInput) capacityapi.KueueAdmissionOverview {
	if input.GeneratedAt.IsZero() {
		input.GeneratedAt = time.Now().UTC()
	}
	limits := normalizeKueueLimits(input)
	out := capacityapi.NewKueueAdmissionOverview()
	out.WorkloadsCoverage = input.WorkloadsCoverage
	out.WorkloadsError = input.WorkloadsError
	out.LocalQueuesCoverage = input.LocalQueuesCoverage
	out.LocalQueuesError = input.LocalQueuesError
	out.SubmissionUnresolved = input.SubmissionUnresolved

	if input.WorkloadsError != nil || input.WorkloadsCoverage == nil {
		return out
	}

	workloadsExact := isResourceCoverageClusterExact(input.WorkloadsCoverage)
	baseCertainty := capacityapi.CertaintyLowerBound
	if workloadsExact {
		baseCertainty = capacityapi.CertaintyExact
	}

	awaiting := capacityapi.NewKueueAwaitingSummary()
	rejected := capacityapi.NewKueueSeparatedWorkloadsSummary()
	deactivated := capacityapi.NewKueueSeparatedWorkloadsSummary()

	awaitingReasons := map[reasonKey]*reasonAccumulator{}
	rejectedReasons := map[reasonKey]*reasonAccumulator{}
	deactivatedReasons := map[reasonKey]*reasonAccumulator{}

	awaitingDeclared := corev1.ResourceList{}
	awaitingDeclaredComplete := true
	awaitingReserved := corev1.ResourceList{}
	awaitingReservedComplete := true

	var awaitingRows []capacityapi.KueueAdmissionWorkload
	var rejectedRows []capacityapi.KueueAdmissionWorkload
	var deactivatedRows []capacityapi.KueueAdmissionWorkload
	var admittedEntries []*admittedWorkloadEntry

	queues := map[string]*queueAccumulator{}
	seen := make(map[string]bool, len(input.Workloads))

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

		admission := classified.Admission.Clone()
		localQueueRef, clusterQueueRef, cqUnresolved, queueKey := resolveKueueQueueRefs(w, classified.QueueName, input.LocalQueues)
		ownerRef := workloadControllerOwnerIdentity(w)
		wlIdentity := workloadResourceIdentity(w)
		createdAt := workloadCreatedAt(w)

		switch {
		case admission.Inactive != nil:
			deactivated.Count++
			fact := admission.Inactive
			accumulateReason(deactivatedReasons, admission.State, admission.Attention, fact, nil, false, nil, false, reasonQueueIdentity(clusterQueueRef, localQueueRef))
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
			if queueKey != "" {
				q := getOrCreateQueue(queues, queueKey, clusterQueueRef, localQueueRef, cqUnresolved)
				q.deactivatedCount++
			}

		case classified.Phase == resourcecontext.KueuePhaseAdmitted:
			reserved, reservedKnown := workloadReservedUsage(w)
			prStatus, prMessage := workloadPodsReadyCondition(w)
			admittedEntries = append(admittedEntries, &admittedWorkloadEntry{
				workload:         w,
				identity:         wlIdentity,
				localQueue:       localQueueRef,
				clusterQueue:     clusterQueueRef,
				owner:            ownerRef,
				queueKey:         queueKey,
				reserved:         reserved,
				reservedKnown:    reservedKnown,
				podsReadyStatus:  prStatus,
				podsReadyMessage: prMessage,
				createdAt:        createdAt,
			})

		case classified.AwaitingAdmission() && admission.State == resourcecontext.KueueAdmissionCheckRejected:
			rejected.Count++
			fact := primaryAdmissionFact(admission)
			accumulateReason(rejectedReasons, admission.State, admission.Attention, fact, nil, false, nil, false, reasonQueueIdentity(clusterQueueRef, localQueueRef))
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
			if queueKey != "" {
				q := getOrCreateQueue(queues, queueKey, clusterQueueRef, localQueueRef, cqUnresolved)
				q.rejectedCount++
			}

		case classified.AwaitingAdmission():
			awaiting.Count++
			fact := primaryAdmissionFact(admission)
			reasonQueue := reasonQueueIdentity(clusterQueueRef, localQueueRef)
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

			var q *queueAccumulator
			if queueKey != "" {
				q = getOrCreateQueue(queues, queueKey, clusterQueueRef, localQueueRef, cqUnresolved)
				q.awaitingCount++
			}

			if classified.Phase == resourcecontext.KueuePhaseQuotaReserved {
				awaiting.QuotaReservedCount++
				reserved, reservedKnown := workloadReservedUsage(w)
				if !reservedKnown {
					awaitingReservedComplete = false
				} else if len(reserved) > 0 {
					addResources(awaitingReserved, reserved)
					obs := QuantityObservation(reserved, capacityapi.CertaintyExact, capacityapi.GranularityAggregate, input.GeneratedAt, "kueue.workloads.status.admission.podSetAssignments")
					row.ReservedUsage = &obs
				}
				accumulateReason(awaitingReasons, admission.State, admission.Attention, fact, nil, false, reserved, reservedKnown, reasonQueue)
				if q != nil {
					q.quotaReservedCount++
					q.reservedCount++
					if !reservedKnown {
						q.reservedComplete = false
					} else {
						addResources(q.reserved, reserved)
					}
					accumulateReason(q.awaitingReasons, admission.State, admission.Attention, fact, nil, false, reserved, reservedKnown, nil)
				}
			} else {
				awaiting.PendingCount++
				declared, declaredKnown, source := workloadDeclaredRequests(w)
				if !declaredKnown {
					awaitingDeclaredComplete = false
				} else if len(declared) > 0 {
					addResources(awaitingDeclared, declared)
					obs := QuantityObservation(declared, capacityapi.CertaintyExact, capacityapi.GranularityAggregate, input.GeneratedAt, source)
					row.DeclaredDemand = &obs
				}
				accumulateReason(awaitingReasons, admission.State, admission.Attention, fact, declared, declaredKnown, nil, false, reasonQueue)
				if q != nil {
					q.pendingCount++
					q.declaredCount++
					if !declaredKnown {
						q.declaredComplete = false
					} else {
						addResources(q.declared, declared)
					}
					accumulateReason(q.awaitingReasons, admission.State, admission.Attention, fact, declared, declaredKnown, nil, false, nil)
				}
			}
			awaitingRows = append(awaitingRows, row)
		}
	}

	if awaiting.PendingCount > 0 && (len(awaitingDeclared) > 0 || !awaitingDeclaredComplete) {
		certainty := baseCertainty
		if !awaitingDeclaredComplete {
			certainty = capacityapi.CertaintyLowerBound
		}
		obs := QuantityObservation(awaitingDeclared, certainty, capacityapi.GranularityAggregateNotBinpacked, input.GeneratedAt, "kueue.workloads.spec.podSets")
		awaiting.DeclaredDemand = &obs
	}
	if awaiting.QuotaReservedCount > 0 && (len(awaitingReserved) > 0 || !awaitingReservedComplete) {
		certainty := baseCertainty
		if !awaitingReservedComplete {
			certainty = capacityapi.CertaintyLowerBound
		}
		obs := QuantityObservation(awaitingReserved, certainty, capacityapi.GranularityAggregate, input.GeneratedAt, "kueue.workloads.status.admission.podSetAssignments")
		awaiting.ReservedUsage = &obs
	}

	awaiting.ByReason = finalizeReasonBuckets(awaitingReasons, baseCertainty, input.GeneratedAt)
	awaiting.Workloads, awaiting.WorkloadsMeta = sortAndBoundWorkloads(awaitingRows, limits.awaitingWorkloads)
	out.Awaiting = &awaiting

	rejected.ByReason = finalizeReasonBuckets(rejectedReasons, baseCertainty, input.GeneratedAt)
	rejected.Workloads, rejected.WorkloadsMeta = sortAndBoundWorkloads(rejectedRows, limits.separatedWorkloads)
	out.Rejected = &rejected

	deactivated.ByReason = finalizeReasonBuckets(deactivatedReasons, baseCertainty, input.GeneratedAt)
	deactivated.Workloads, deactivated.WorkloadsMeta = sortAndBoundWorkloads(deactivatedRows, limits.separatedWorkloads)
	out.Deactivated = &deactivated

	if input.PodsObserved {
		admittedSummary := buildAdmittedPendingPodsSummary(admittedEntries, queues, input, workloadsExact, limits.admittedWorkloads)
		out.AdmittedWithPendingPods = &admittedSummary
	}

	out.Queues, out.QueuesMeta = finalizeQueues(queues, baseCertainty, input.GeneratedAt, limits)
	return out
}

type kueueLimits struct {
	awaitingWorkloads  int
	separatedWorkloads int
	admittedWorkloads  int
	queues             int
	queueLocalQueues   int
	queueTopReasons    int
}

func normalizeKueueLimits(input KueueAdmissionInput) kueueLimits {
	pick := func(v, def int) int {
		if v > 0 {
			return v
		}
		return def
	}
	return kueueLimits{
		awaitingWorkloads:  pick(input.MaxAwaitingWorkloads, defaultKueueAwaitingWorkloadLimit),
		separatedWorkloads: pick(input.MaxSeparatedWorkloads, defaultKueueSeparatedWorkloadLimit),
		admittedWorkloads:  pick(input.MaxAdmittedPendingWorkloads, defaultKueueAdmittedWorkloadLimit),
		queues:             pick(input.MaxQueues, defaultKueueQueueLimit),
		queueLocalQueues:   pick(input.MaxQueueLocalQueues, defaultKueueQueueLocalQueueLimit),
		queueTopReasons:    pick(input.MaxQueueTopReasons, defaultKueueQueueTopReasonLimit),
	}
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

func resolveKueueQueueRefs(w *unstructured.Unstructured, queueName string, localQueues kueuequeues.LocalQueues) (localQueueRef, clusterQueueRef *capacityapi.ResourceIdentity, clusterQueueUnresolved bool, queueKey string) {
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
		queueKey = "cq:" + clusterQueueName
	} else if queueName != "" {
		queueKey = "lq:" + w.GetNamespace() + "/" + queueName
	}
	return localQueueRef, clusterQueueRef, clusterQueueUnresolved, queueKey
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

func reasonQueueIdentity(clusterQueue, localQueue *capacityapi.ResourceIdentity) *capacityapi.ResourceIdentity {
	if clusterQueue != nil {
		return clusterQueue
	}
	return localQueue
}

func accumulateReason(
	buckets map[reasonKey]*reasonAccumulator,
	state resourcecontext.KueueAdmissionCode,
	attention resourcecontext.KueueAttention,
	fact *resourcecontext.KueueAdmissionFact,
	declared corev1.ResourceList,
	declaredKnown bool,
	reserved corev1.ResourceList,
	reservedKnown bool,
	queue *capacityapi.ResourceIdentity,
) {
	key := reasonKey{state: state, attention: attention}
	acc := buckets[key]
	if acc == nil {
		acc = &reasonAccumulator{
			state:            state,
			attention:        attention,
			declared:         corev1.ResourceList{},
			declaredComplete: true,
			reserved:         corev1.ResourceList{},
			reservedComplete: true,
			queues:           map[string]*reasonQueueCount{},
		}
		buckets[key] = acc
	}
	acc.count++
	if fact != nil {
		if acc.nativeReason == "" && fact.Reason != "" {
			acc.nativeReason = fact.Reason
		}
		if acc.sampleMessage == "" && fact.Message != "" {
			acc.sampleMessage = fact.Message
		}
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
	if declared != nil || declaredKnown {
		acc.declaredCount++
		if !declaredKnown {
			acc.declaredComplete = false
		} else {
			addResources(acc.declared, declared)
		}
	}
	if reserved != nil || reservedKnown {
		acc.reservedCount++
		if !reservedKnown {
			acc.reservedComplete = false
		} else {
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
			Count:         acc.count,
			NativeReason:  acc.nativeReason,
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
			obs := QuantityObservation(acc.declared, certainty, capacityapi.GranularityAggregateNotBinpacked, generatedAt, "kueue.workloads.spec.podSets")
			bucket.DeclaredDemand = &obs
		}
		if acc.reservedCount > 0 && (len(acc.reserved) > 0 || !acc.reservedComplete) {
			certainty := baseCertainty
			if !acc.reservedComplete {
				certainty = capacityapi.CertaintyLowerBound
			}
			obs := QuantityObservation(acc.reserved, certainty, capacityapi.GranularityAggregate, generatedAt, "kueue.workloads.status.admission.podSetAssignments")
			bucket.ReservedUsage = &obs
		}
		out = append(out, bucket)
	}
	slices.SortFunc(out, func(a, b capacityapi.KueueReasonBucket) int {
		return cmp.Or(
			cmp.Compare(b.Count, a.Count),
			strings.Compare(string(a.State), string(b.State)),
			strings.Compare(string(a.Attention), string(b.Attention)),
		)
	})
	return out
}

func getOrCreateQueue(
	queues map[string]*queueAccumulator,
	key string,
	clusterQueue *capacityapi.ResourceIdentity,
	localQueue *capacityapi.ResourceIdentity,
	clusterQueueUnresolved bool,
) *queueAccumulator {
	q := queues[key]
	if q == nil {
		q = &queueAccumulator{
			key:                    key,
			clusterQueue:           clusterQueue,
			localQueuesByKey:       map[string]capacityapi.ResourceIdentity{},
			clusterQueueUnresolved: clusterQueueUnresolved,
			declared:               corev1.ResourceList{},
			declaredComplete:       true,
			reserved:               corev1.ResourceList{},
			reservedComplete:       true,
			awaitingReasons:        map[reasonKey]*reasonAccumulator{},
		}
		queues[key] = q
	}
	if localQueue != nil {
		lqKey := localQueue.Ref.Namespace + "/" + localQueue.Ref.Name
		if _, exists := q.localQueuesByKey[lqKey]; !exists {
			q.localQueuesByKey[lqKey] = *localQueue
		}
	}
	return q
}

func finalizeQueues(
	queues map[string]*queueAccumulator,
	baseCertainty capacityapi.Certainty,
	generatedAt time.Time,
	limits kueueLimits,
) ([]capacityapi.KueueQueueAdmissionSummary, capacityapi.BoundedResultMeta) {
	all := make([]capacityapi.KueueQueueAdmissionSummary, 0, len(queues))
	for _, q := range queues {
		summary := capacityapi.NewKueueQueueAdmissionSummary()
		summary.Key = q.key
		summary.ClusterQueue = q.clusterQueue
		summary.ClusterQueueUnresolved = q.clusterQueueUnresolved
		summary.AwaitingCount = q.awaitingCount
		summary.PendingCount = q.pendingCount
		summary.QuotaReservedCount = q.quotaReservedCount
		summary.RejectedCount = q.rejectedCount
		summary.DeactivatedCount = q.deactivatedCount
		summary.AdmittedPendingPodCount = q.admittedPendingPodCount

		lqKeys := make([]string, 0, len(q.localQueuesByKey))
		for k := range q.localQueuesByKey {
			lqKeys = append(lqKeys, k)
		}
		slices.Sort(lqKeys)
		summary.LocalQueuesMeta.Total = len(lqKeys)
		if len(lqKeys) > limits.queueLocalQueues {
			summary.LocalQueuesMeta.Truncated = true
			lqKeys = lqKeys[:limits.queueLocalQueues]
		}
		summary.LocalQueuesMeta.Returned = len(lqKeys)
		for _, k := range lqKeys {
			summary.LocalQueues = append(summary.LocalQueues, q.localQueuesByKey[k])
		}

		if q.declaredCount > 0 && (len(q.declared) > 0 || !q.declaredComplete) {
			certainty := baseCertainty
			if !q.declaredComplete {
				certainty = capacityapi.CertaintyLowerBound
			}
			obs := QuantityObservation(q.declared, certainty, capacityapi.GranularityAggregateNotBinpacked, generatedAt, "kueue.workloads.spec.podSets")
			summary.DeclaredDemand = &obs
		}
		if q.reservedCount > 0 && (len(q.reserved) > 0 || !q.reservedComplete) {
			certainty := baseCertainty
			if !q.reservedComplete {
				certainty = capacityapi.CertaintyLowerBound
			}
			obs := QuantityObservation(q.reserved, certainty, capacityapi.GranularityAggregate, generatedAt, "kueue.workloads.status.admission.podSetAssignments")
			summary.ReservedUsage = &obs
		}

		reasons := finalizeReasonBuckets(q.awaitingReasons, baseCertainty, generatedAt)
		summary.TopReasonsMeta.Total = len(reasons)
		if len(reasons) > limits.queueTopReasons {
			summary.TopReasonsMeta.Truncated = true
			reasons = reasons[:limits.queueTopReasons]
		}
		summary.TopReasonsMeta.Returned = len(reasons)
		summary.TopReasons = reasons

		all = append(all, summary)
	}
	slices.SortFunc(all, func(a, b capacityapi.KueueQueueAdmissionSummary) int {
		return cmp.Or(
			cmp.Compare(b.AwaitingCount, a.AwaitingCount),
			cmp.Compare(b.AdmittedPendingPodCount, a.AdmittedPendingPodCount),
			cmp.Compare(b.RejectedCount, a.RejectedCount),
			cmp.Compare(b.DeactivatedCount, a.DeactivatedCount),
			strings.Compare(a.Key, b.Key),
		)
	})
	meta := capacityapi.BoundedResultMeta{Total: len(all)}
	if len(all) > limits.queues {
		meta.Truncated = true
		all = all[:limits.queues]
	}
	meta.Returned = len(all)
	return all, meta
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

func buildAdmittedPendingPodsSummary(
	entries []*admittedWorkloadEntry,
	queues map[string]*queueAccumulator,
	input KueueAdmissionInput,
	workloadsExact bool,
	limit int,
) capacityapi.KueueAdmittedPendingPodsSummary {
	summary := capacityapi.NewKueueAdmittedPendingPodsSummary()
	if len(entries) == 0 || len(input.Pods) == 0 {
		return summary
	}

	// Sort deterministically before indexing so tie-breaking is stable.
	slices.SortFunc(entries, func(a, b *admittedWorkloadEntry) int {
		return cmp.Or(
			strings.Compare(a.identity.Ref.Namespace, b.identity.Ref.Namespace),
			strings.Compare(a.identity.Ref.Name, b.identity.Ref.Name),
			strings.Compare(a.identity.UID, b.identity.UID),
		)
	})

	byPodUID := map[types.UID]*admittedWorkloadEntry{}
	byPodName := map[string]*admittedWorkloadEntry{}
	byOwnerUID := map[string]*admittedWorkloadEntry{}
	byOwnerRef := map[string]*admittedWorkloadEntry{}

	for _, entry := range entries {
		ns := entry.workload.GetNamespace()
		for _, ref := range entry.workload.GetOwnerReferences() {
			group := resourceid.GroupFromAPIVersion(ref.APIVersion)
			if group == "" && ref.Kind == "Pod" {
				if ref.UID != "" {
					if _, exists := byPodUID[ref.UID]; !exists {
						byPodUID[ref.UID] = entry
					}
				}
				key := ns + "\x00" + ref.Name
				if _, exists := byPodName[key]; !exists {
					byPodName[key] = entry
				}
			}
			if ref.Controller != nil && *ref.Controller {
				if ref.UID != "" {
					uidKey := ns + "\x00" + string(ref.UID)
					if _, exists := byOwnerUID[uidKey]; !exists {
						byOwnerUID[uidKey] = entry
					}
				}
				refKey := ownerRefLookupKey(ns, group, ref.Kind, ref.Name)
				if _, exists := byOwnerRef[refKey]; !exists {
					byOwnerRef[refKey] = entry
				}
			}
		}
		if jobUID := entry.workload.GetLabels()["kueue.x-k8s.io/job-uid"]; jobUID != "" {
			uidKey := ns + "\x00" + jobUID
			if _, exists := byOwnerUID[uidKey]; !exists {
				byOwnerUID[uidKey] = entry
			}
		}
	}

	for _, pod := range input.Pods {
		if !isCapacityPendingPod(pod) {
			continue
		}
		matched := matchPodToAdmittedWorkload(pod, byPodUID, byPodName, byOwnerUID, byOwnerRef, input.ResolvePodOwner)
		if matched == nil {
			continue
		}
		matched.pendingPods = append(matched.pendingPods, pod)
	}

	certainty := capacityapi.CertaintyLowerBound
	if input.PodsExact && workloadsExact {
		certainty = capacityapi.CertaintyExact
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
			Workload:         entry.identity,
			LocalQueue:       entry.localQueue,
			ClusterQueue:     entry.clusterQueue,
			Owner:            entry.owner,
			PendingPodCount:  len(entry.pendingPods),
			PodsReadyStatus:  entry.podsReadyStatus,
			PodsReadyMessage: entry.podsReadyMessage,
			CreatedAt:        entry.createdAt,
		}
		if len(podRequests) > 0 {
			obs := QuantityObservation(podRequests, certainty, capacityapi.GranularityAggregateNotBinpacked, input.GeneratedAt, "pods.spec.resources")
			row.PendingPodRequests = &obs
		}
		if entry.reservedKnown && len(entry.reserved) > 0 {
			addResources(totalReserved, entry.reserved)
			obs := QuantityObservation(entry.reserved, capacityapi.CertaintyExact, capacityapi.GranularityAggregate, input.GeneratedAt, "kueue.workloads.status.admission.podSetAssignments")
			row.ReservedUsage = &obs
		} else if !entry.reservedKnown {
			allReservedKnown = false
		}
		rows = append(rows, row)

		if entry.queueKey != "" {
			q := getOrCreateQueue(queues, entry.queueKey, entry.clusterQueue, entry.localQueue, false)
			q.admittedPendingPodCount += len(entry.pendingPods)
		}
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
			summary.ReservedUsage = &obs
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

func isCapacityPendingPod(pod *corev1.Pod) bool {
	return pod != nil &&
		pod.Spec.NodeName == "" &&
		!isTerminal(pod) &&
		pod.DeletionTimestamp == nil &&
		!isDaemonSetPod(pod) &&
		!isSchedulingGatedPod(pod)
}

func ownerRefLookupKey(namespace, group, kind, name string) string {
	return namespace + "\x00" + group + "\x00" + kind + "\x00" + name
}

func matchPodToAdmittedWorkload(
	pod *corev1.Pod,
	byPodUID map[types.UID]*admittedWorkloadEntry,
	byPodName map[string]*admittedWorkloadEntry,
	byOwnerUID map[string]*admittedWorkloadEntry,
	byOwnerRef map[string]*admittedWorkloadEntry,
	resolvePodOwner func(*corev1.Pod) *subject.Ref,
) *admittedWorkloadEntry {
	if pod.UID != "" {
		if entry := byPodUID[pod.UID]; entry != nil {
			return entry
		}
	}
	if entry := byPodName[pod.Namespace+"\x00"+pod.Name]; entry != nil {
		return entry
	}
	for _, ref := range pod.OwnerReferences {
		if ref.Controller == nil || !*ref.Controller {
			continue
		}
		if ref.UID != "" {
			if entry := byOwnerUID[pod.Namespace+"\x00"+string(ref.UID)]; entry != nil {
				return entry
			}
		}
		group := resourceid.GroupFromAPIVersion(ref.APIVersion)
		if entry := byOwnerRef[ownerRefLookupKey(pod.Namespace, group, ref.Kind, ref.Name)]; entry != nil {
			return entry
		}
		break
	}
	if resolvePodOwner != nil {
		if top := resolvePodOwner(pod); top != nil {
			if entry := byOwnerRef[ownerRefLookupKey(pod.Namespace, top.Group, top.Kind, top.Name)]; entry != nil {
				return entry
			}
		}
	}
	return nil
}

// workloadDeclaredRequests returns the total declared resource requests of a
// Kueue Workload. Prefers Kueue's own computed status.resourceRequests when
// populated; otherwise computes from spec.podSets using the same
// component-helpers/resource.PodRequests helper Capacity uses for Pods.
func workloadDeclaredRequests(w *unstructured.Unstructured) (corev1.ResourceList, bool, string) {
	if rawReqs, found, _ := unstructured.NestedSlice(w.Object, "status", "resourceRequests"); found && len(rawReqs) > 0 {
		total := corev1.ResourceList{}
		okAll := true
		for _, item := range rawReqs {
			entry, ok := item.(map[string]any)
			if !ok {
				okAll = false
				continue
			}
			resMap, _ := entry["resources"].(map[string]any)
			if !addUnstructuredResourceMap(total, resMap) {
				okAll = false
			}
		}
		if okAll {
			return total, true, "kueue.workloads.status.resourceRequests"
		}
	}

	rawPodSets, found, _ := unstructured.NestedSlice(w.Object, "spec", "podSets")
	if !found || len(rawPodSets) == 0 {
		return nil, false, "kueue.workloads.spec.podSets"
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
		perPod := resourcehelper.PodRequests(&corev1.Pod{Spec: podSpec}, resourcehelper.PodResourcesOptions{
			UseStatusResources:                             false,
			InPlacePodLevelResourcesVerticalScalingEnabled: true,
		})
		delete(perPod, corev1.ResourcePods)
		addResources(total, multiplyResourceList(perPod, count))
	}
	return total, complete, "kueue.workloads.spec.podSets"
}

// applyContainerLimitRequestDefaults mirrors Kubernetes Pod defaulting for
// pod templates: when a container specifies a limit without a matching request
// (standard for GPU extended resources), Kubernetes defaults request = limit.
func applyContainerLimitRequestDefaults(spec *corev1.PodSpec) {
	fill := func(containers []corev1.Container) {
		for i := range containers {
			if len(containers[i].Resources.Limits) == 0 {
				continue
			}
			if containers[i].Resources.Requests == nil {
				containers[i].Resources.Requests = corev1.ResourceList{}
			}
			for name, limit := range containers[i].Resources.Limits {
				if _, exists := containers[i].Resources.Requests[name]; !exists {
					containers[i].Resources.Requests[name] = limit.DeepCopy()
				}
			}
		}
	}
	fill(spec.Containers)
	fill(spec.InitContainers)
}

// workloadReservedUsage sums Kueue's status.admission.podSetAssignments[].resourceUsage
// (each entry already carries the podSet total for its count).
func workloadReservedUsage(w *unstructured.Unstructured) (corev1.ResourceList, bool) {
	rawAssignments, found, _ := unstructured.NestedSlice(w.Object, "status", "admission", "podSetAssignments")
	if !found || len(rawAssignments) == 0 {
		return nil, false
	}
	total := corev1.ResourceList{}
	complete := true
	for _, item := range rawAssignments {
		entry, ok := item.(map[string]any)
		if !ok {
			complete = false
			continue
		}
		usageMap, ok := entry["resourceUsage"].(map[string]any)
		if !ok {
			complete = false
			continue
		}
		if !addUnstructuredResourceMap(total, usageMap) {
			complete = false
		}
	}
	return total, complete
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

func workloadPodsReadyCondition(w *unstructured.Unstructured) (status, message string) {
	items, _, _ := unstructured.NestedSlice(w.Object, "status", "conditions")
	for _, item := range items {
		cond, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if cond["type"] == "PodsReady" {
			status, _ = cond["status"].(string)
			msg, _ := cond["message"].(string)
			return status, truncateUTF8(strings.TrimSpace(msg), maxKueuePodsReadyMessageBytes)
		}
	}
	return "", ""
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	const suffix = "…"
	cut := maxBytes - len(suffix)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut]) + suffix
}
