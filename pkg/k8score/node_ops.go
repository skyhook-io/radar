package k8score

import (
	"context"
	"fmt"
	"log"
	"slices"
	"sort"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

const (
	// defaultDrainTimeout bounds a drain that only admits evictions.
	defaultDrainTimeout = 60 * time.Second
	// defaultDrainWaitTimeout bounds a drain that also waits for the evicted pods to
	// disappear. Admitting an eviction is quick; a pod then runs through its termination
	// grace period (30s by default, often minutes), so the wait needs more headroom.
	defaultDrainWaitTimeout = 2 * time.Minute
	// drainFinalCheckTimeout bounds the one pod list taken after the drain deadline has
	// passed. PDB-blocked evictions retry until that deadline, so by the time the wait
	// phase runs its context can already be spent; without a fresh look, pods that left
	// long ago would be reported as still on the node.
	drainFinalCheckTimeout = 5 * time.Second
)

// drainWaitPollInterval is how often the wait phase re-lists the node's pods to see which
// evicted pods are gone. A package var so tests can shorten it.
var drainWaitPollInterval = 2 * time.Second

// DrainOptions configures a node drain operation.
type DrainOptions struct {
	IgnoreDaemonSets   bool          // Skip DaemonSet-managed pods (default should be true)
	DeleteEmptyDirData bool          // Allow draining pods that use emptyDir volumes
	Force              bool          // Evict pods not managed by a controller
	GracePeriodSeconds *int64        // Override pod termination grace period
	Timeout            time.Duration // Overall deadline for the drain (evictions and, if enabled, the wait)
	// WaitForDeletion makes DrainNode wait for the evicted pods to actually disappear before
	// returning, matching kubectl drain. Without it, DrainNode returns as soon as the Eviction
	// API has accepted every eviction, which does not mean the pods have finished terminating.
	WaitForDeletion bool
	// ApprovedPodUIDs, when non-nil, restricts the drain to these pods: if any other pod on
	// the node would be evicted, DrainNode evicts nothing and lists it in UnapprovedPods.
	// A non-nil empty slice approves no evictions. Terminating pods need no approval.
	ApprovedPodUIDs []types.UID
	// SkipCordon skips DrainNode's initial name-only cordon when the caller has already
	// applied a UID-bound cordon before calling DrainNode.
	SkipCordon bool
}

// DrainResult reports what happened during a drain operation.
type DrainResult struct {
	EvictedPods []string `json:"evictedPods"`
	// TerminatingPods were already terminating when the drain ran, so they were waited on
	// without sending a redundant eviction (unless GracePeriodSeconds shortened their grace).
	TerminatingPods []string               `json:"terminatingPods,omitempty"`
	SkippedPods     []PodDrainDecision     `json:"skippedPods,omitempty"` // pods left alone and why
	Errors          []string               `json:"errors,omitempty"`
	Outcome         DrainCompletionOutcome `json:"outcome"`
	// WaitedForDeletion is true when the drain waited for the evicted pods to actually be
	// deleted. When false, EvictedPods lists pods whose eviction was merely accepted and
	// which may still be terminating.
	WaitedForDeletion bool `json:"waitedForDeletion"`
	// PendingPods were observed on the node in the final successful verification.
	PendingPods []string `json:"pendingPods,omitempty"`
	// UnconfirmedPods could not be checked in the final verification.
	UnconfirmedPods   []string `json:"unconfirmedPods,omitempty"`
	VerificationError string   `json:"verificationError,omitempty"`
	// UnapprovedPods would have been evicted but are not in DrainOptions.ApprovedPodUIDs;
	// when set, no pod was evicted.
	UnapprovedPods []string `json:"unapprovedPods,omitempty"`
	// PendingPodRefs names the PendingPods by UID.
	PendingPodRefs []DrainPendingPod `json:"-"`
	// EvictionFailures records why each entry in Errors failed, so a caller can tell a
	// refusal from an eviction whose result is unknown.
	EvictionFailures []DrainEvictionFailure `json:"-"`
}

// DrainPodRef identifies one pod of a drain.
type DrainPodRef struct {
	Namespace string
	Name      string
	UID       types.UID
}

// DrainPendingPod is a pod still on the node after its eviction was accepted.
type DrainPendingPod struct {
	DrainPodRef
	// Deleting is true when the final check saw the pod's deletionTimestamp. Without it,
	// nothing shows the eviction took effect.
	Deleting bool
}

// DrainEvictionFailureReason classifies a failed eviction.
type DrainEvictionFailureReason string

const (
	// DrainEvictionPDBBlocked: every attempt was refused by a PodDisruptionBudget until the
	// drain deadline, so no eviction landed.
	DrainEvictionPDBBlocked DrainEvictionFailureReason = "pdb_blocked"
	// DrainEvictionNotAttempted: the drain deadline passed before the eviction was sent.
	DrainEvictionNotAttempted DrainEvictionFailureReason = "not_attempted"
	// DrainEvictionUnknown: any other failure; the eviction may have landed.
	DrainEvictionUnknown DrainEvictionFailureReason = "unknown"
)

// DrainEvictionFailure is one failed eviction and why it failed.
type DrainEvictionFailure struct {
	DrainPodRef
	Reason DrainEvictionFailureReason
}

// drainedPod identifies a pod whose eviction was accepted, so the wait phase can tell an
// evicted pod that is gone from a namesake recreated under a new UID.
type drainedPod struct {
	namespace string
	name      string
	uid       types.UID
	// deleting records whether the last pod list showed a deletionTimestamp.
	deleting bool
}

// CordonNode marks a node as unschedulable.
// Uses strategic merge patch (idempotent, no read-modify-write race).
func CordonNode(ctx context.Context, client kubernetes.Interface, nodeName string) error {
	patchType, patch, err := buildScalarFieldPatch(types.StrategicMergePatchType, nil, true, NodeUnschedulablePatchPath()...)
	if err != nil {
		return fmt.Errorf("cordon node: %w", err)
	}
	_, err = client.CoreV1().Nodes().Patch(ctx, nodeName, patchType, patch, metav1.PatchOptions{})
	if err != nil {
		return fmt.Errorf("cordon node: %w", err)
	}
	return nil
}

// UncordonNode marks a node as schedulable.
// Uses strategic merge patch (idempotent, no read-modify-write race).
func UncordonNode(ctx context.Context, client kubernetes.Interface, nodeName string) error {
	patchType, patch, err := buildScalarFieldPatch(types.StrategicMergePatchType, nil, nil, NodeUnschedulablePatchPath()...)
	if err != nil {
		return fmt.Errorf("uncordon node: %w", err)
	}
	_, err = client.CoreV1().Nodes().Patch(ctx, nodeName, patchType, patch, metav1.PatchOptions{})
	if err != nil {
		return fmt.Errorf("uncordon node: %w", err)
	}
	return nil
}

// drainTimeout resolves the overall drain deadline, honouring an explicit Timeout and
// otherwise choosing a default sized for what the drain does: admitting evictions is quick,
// waiting for pods to finish terminating is not.
func drainTimeout(opts DrainOptions) time.Duration {
	switch {
	case opts.Timeout != 0:
		return opts.Timeout
	case opts.WaitForDeletion:
		return defaultDrainWaitTimeout
	default:
		return defaultDrainTimeout
	}
}

// terminatingPodNeedsEviction reports whether a pod needs an eviction request sent.
// Non-terminating pods always do; already-terminating pods only need an eviction when
// the caller explicitly supplies a shorter GracePeriodSeconds than the pod's remaining
// deletionGracePeriodSeconds.
func terminatingPodNeedsEviction(pod corev1.Pod, opts DrainOptions) bool {
	if pod.DeletionTimestamp == nil {
		return true
	}
	if opts.GracePeriodSeconds == nil {
		return false
	}
	return pod.DeletionGracePeriodSeconds == nil || *opts.GracePeriodSeconds < *pod.DeletionGracePeriodSeconds
}

// DrainNode cordons the node and evicts all eligible pods.
func DrainNode(ctx context.Context, client kubernetes.Interface, nodeName string, opts DrainOptions) (*DrainResult, error) {
	opts.Timeout = drainTimeout(opts)

	// Cordon first to prevent new pods from being scheduled, unless the caller already
	// applied a UID-bound cordon.
	if !opts.SkipCordon {
		if err := CordonNode(ctx, client, nodeName); err != nil {
			return nil, fmt.Errorf("cordon before drain: %w", err)
		}
	}

	// List all pods on this node
	podList, err := client.CoreV1().Pods("").List(ctx, metav1.ListOptions{
		FieldSelector: "spec.nodeName=" + nodeName,
	})
	if err != nil {
		return nil, fmt.Errorf("list pods on node: %w", err)
	}

	// Decide per pod with the same classifier the drain plan uses. PDBs are not
	// pre-checked here: the Eviction API is authoritative and evictPod retries on 429.
	// Already-terminating pods are leaving on their own, so we wait for them without
	// sending redundant eviction calls unless the caller explicitly requests a shorter
	// grace period than the pod's remaining deletionGracePeriodSeconds.
	result := &DrainResult{}
	var toEvict []corev1.Pod
	var terminating []drainedPod
	for _, pod := range podList.Items {
		decision := ClassifyPodForDrain(pod, opts, nil)
		if decision.Outcome == DrainOutcomeSkip {
			result.SkippedPods = append(result.SkippedPods, decision)
			continue
		}
		if !terminatingPodNeedsEviction(pod, opts) {
			terminating = append(terminating, drainedPod{
				namespace: pod.Namespace,
				name:      pod.Name,
				uid:       pod.UID,
				deleting:  true,
			})
			continue
		}
		toEvict = append(toEvict, pod)
	}
	logSkippedPods(nodeName, result.SkippedPods)

	if opts.ApprovedPodUIDs != nil {
		for _, pod := range toEvict {
			if pod.DeletionTimestamp == nil && !slices.Contains(opts.ApprovedPodUIDs, pod.UID) {
				result.UnapprovedPods = append(result.UnapprovedPods, pod.Namespace+"/"+pod.Name)
			}
		}
		if len(result.UnapprovedPods) > 0 {
			result.Outcome = result.CompletionOutcome()
			return result, nil
		}
	}

	result.TerminatingPods = pendingPodNames(terminating)

	if len(toEvict) == 0 && len(terminating) == 0 {
		result.Outcome = result.CompletionOutcome()
		return result, nil
	}

	drainCtx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()

	var evicted []drainedPod
	if len(toEvict) > 0 {
		evicted = evictPods(drainCtx, client, toEvict, opts.GracePeriodSeconds, result)
	}

	// An accepted eviction is not a departed pod: the kubelet still runs it through its
	// termination grace period. Without this wait a caller that reboots on "drained"
	// SIGKILLs pods mid-shutdown, the exact thing draining is meant to avoid.
	toWait := append(evicted, terminating...)
	if opts.WaitForDeletion && len(toWait) > 0 {
		result.WaitedForDeletion = true
		remaining, verificationErr := waitForPodsGone(ctx, drainCtx, client, nodeName, toWait)
		if verificationErr != nil {
			result.UnconfirmedPods = pendingPodNames(remaining)
			result.VerificationError = verificationErr.Error()
		} else {
			result.PendingPods = pendingPodNames(remaining)
			for _, p := range remaining {
				result.PendingPodRefs = append(result.PendingPodRefs, DrainPendingPod{DrainPodRef: DrainPodRef{Namespace: p.namespace, Name: p.name, UID: p.uid}, Deleting: p.deleting})
			}
		}
	}

	result.Outcome = result.CompletionOutcome()
	return result, nil
}

func logSkippedPods(nodeName string, skipped []PodDrainDecision) {
	if len(skipped) == 0 {
		return
	}
	names := make([]string, 0, len(skipped))
	for _, d := range skipped {
		names = append(names, d.Namespace+"/"+d.Name)
	}
	log.Printf("[node-ops] Drain %s: skipping %d pods: %v", nodeName, len(names), names)
}

// evictPods evicts every pod in toEvict with bounded concurrency, recording each outcome on
// result, and returns the pods whose eviction was accepted so the caller can wait them out.
func evictPods(ctx context.Context, client kubernetes.Interface, toEvict []corev1.Pod, gracePeriod *int64, result *DrainResult) []drainedPod {
	const maxConcurrent = 5
	sem := make(chan struct{}, maxConcurrent)
	var mu sync.Mutex
	var wg sync.WaitGroup

	var evicted []drainedPod
	for i := range toEvict {
		pod := toEvict[i]
		wg.Add(1)
		go func() {
			defer wg.Done()

			reason, err := evictPod(ctx, client, pod, gracePeriod, sem)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				result.Errors = append(result.Errors, fmt.Sprintf("%s/%s: %v", pod.Namespace, pod.Name, err))
				result.EvictionFailures = append(result.EvictionFailures, DrainEvictionFailure{
					DrainPodRef: DrainPodRef{Namespace: pod.Namespace, Name: pod.Name, UID: pod.UID},
					Reason:      reason,
				})
			} else {
				result.EvictedPods = append(result.EvictedPods, pod.Namespace+"/"+pod.Name)
				evicted = append(evicted, drainedPod{namespace: pod.Namespace, name: pod.Name, uid: pod.UID})
			}
		}()
	}
	wg.Wait()
	return evicted
}

// pendingPodNames turns the pods still present after a wait into a sorted namespace/name list.
func pendingPodNames(pods []drainedPod) []string {
	if len(pods) == 0 {
		return nil
	}
	names := make([]string, 0, len(pods))
	for _, p := range pods {
		names = append(names, p.namespace+"/"+p.name)
	}
	sort.Strings(names)
	return names
}

// A changed UID confirms the original pod was deleted, even if a controller reused its name.
// The final read outlives the drain deadline so PDB retries cannot hide completed deletions,
// but it remains bounded by the caller's cancellation and drainFinalCheckTimeout.
func waitForPodsGone(callerCtx, drainCtx context.Context, client kubernetes.Interface, nodeName string, evicted []drainedPod) ([]drainedPod, error) {
	remaining := make(map[types.UID]drainedPod, len(evicted))
	for _, p := range evicted {
		remaining[p.uid] = p
	}

	if pollUntilPodsGone(drainCtx, client, nodeName, remaining) {
		return nil, nil
	}
	if err := callerCtx.Err(); err != nil {
		return mapValues(remaining), err
	}

	finalCtx, cancel := context.WithTimeout(callerCtx, drainFinalCheckTimeout)
	defer cancel()
	if gone, err := pruneDepartedPods(finalCtx, client, nodeName, remaining); err != nil {
		return mapValues(remaining), err
	} else if gone {
		return nil, nil
	}
	return mapValues(remaining), nil
}

// pollUntilPodsGone re-lists the node's pods until remaining is empty (returning true) or ctx
// is done (returning false). It makes no attempt at all when ctx is already done.
func pollUntilPodsGone(ctx context.Context, client kubernetes.Interface, nodeName string, remaining map[types.UID]drainedPod) bool {
	if ctx.Err() != nil {
		return false
	}
	if gone, _ := pruneDepartedPods(ctx, client, nodeName, remaining); gone {
		return true
	}

	ticker := time.NewTicker(drainWaitPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
			if gone, _ := pruneDepartedPods(ctx, client, nodeName, remaining); gone {
				return true
			}
		}
	}
}

// pruneDepartedPods drops from remaining every pod no longer present on the node, records
// whether each one left is being deleted, and reports whether the set is now empty. A failed list leaves the set untouched, so a transient error
// costs one poll interval rather than a false "still here".
func pruneDepartedPods(ctx context.Context, client kubernetes.Interface, nodeName string, remaining map[types.UID]drainedPod) (bool, error) {
	list, err := client.CoreV1().Pods("").List(ctx, metav1.ListOptions{
		FieldSelector: "spec.nodeName=" + nodeName,
	})
	if err != nil {
		return false, err
	}
	present := make(map[types.UID]bool, len(list.Items))
	for i := range list.Items {
		present[list.Items[i].UID] = list.Items[i].DeletionTimestamp != nil
	}
	for uid, p := range remaining {
		deleting, ok := present[uid]
		if !ok {
			delete(remaining, uid)
			continue
		}
		p.deleting = deleting
		remaining[uid] = p
	}
	return len(remaining) == 0, nil
}

// mapValues returns the values of m in unspecified order.
func mapValues(m map[types.UID]drainedPod) []drainedPod {
	out := make([]drainedPod, 0, len(m))
	for _, p := range m {
		out = append(out, p)
	}
	return out
}

func hasLocalStorage(pod corev1.Pod) bool {
	for _, vol := range pod.Spec.Volumes {
		if vol.EmptyDir != nil {
			return true
		}
	}
	return false
}

// evictPod evicts a single pod, retrying on PDB conflicts until the context deadline.
// The concurrency slot is held only around each Eviction call, never across the
// backoff sleep: a handful of PDB-blocked pods sleeping in their retry loops would
// otherwise occupy every slot until the shared deadline, and pods with no budget at
// all would time out without a single eviction attempt.
// On failure it also says why. Only a 429 carrying a DisruptionBudget cause proves the
// eviction was refused; any 429 is still retried, but one without that cause leaves the
// failure unknown.
func evictPod(ctx context.Context, client kubernetes.Interface, pod corev1.Pod, gracePeriod *int64, sem chan struct{}) (DrainEvictionFailureReason, error) {
	// The UID precondition keeps a namesake recreated after the list from being evicted.
	eviction := &policyv1.Eviction{
		ObjectMeta: metav1.ObjectMeta{
			Name:      pod.Name,
			Namespace: pod.Namespace,
		},
		DeleteOptions: &metav1.DeleteOptions{
			GracePeriodSeconds: gracePeriod,
			Preconditions:      &metav1.Preconditions{UID: &pod.UID},
		},
	}

	backoff := 500 * time.Millisecond
	maxBackoff := 5 * time.Second
	attempted := false
	everyRefusalByPDB := true

	deadlineErr := func() (DrainEvictionFailureReason, error) {
		if attempted {
			return timedOutOnPDB(everyRefusalByPDB), fmt.Errorf("timed out waiting for PDB to allow eviction: %w", ctx.Err())
		}
		return DrainEvictionNotAttempted, fmt.Errorf("drain deadline passed before this pod could be attempted: %w", ctx.Err())
	}

	for {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return deadlineErr()
		}
		// The select above can pick the slot even when cancellation is also ready.
		if ctx.Err() != nil {
			<-sem
			return deadlineErr()
		}
		var err error
		// A single-attempt (reviewed) drain needs the HTTP status to agree with the body
		// before it trusts either; a legacy drain keeps client-go's own retries.
		if isSingleAttemptWriteContext(ctx) {
			err = dispatchPodEvictionNoRetry(ctx, client, eviction)
		} else {
			err = client.PolicyV1().Evictions(pod.Namespace).Evict(ctx, eviction)
		}
		<-sem
		attempted = true

		if err == nil {
			return "", nil
		}

		// Pod already gone. A conflict can only be the UID precondition: the
		// listed pod left and a namesake took its name.
		if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
			return "", nil
		}

		// PDB blocking eviction — retry with backoff
		if apierrors.IsTooManyRequests(err) {
			if !IsPodEvictionPDBDenied(err) {
				everyRefusalByPDB = false
			}
			select {
			case <-ctx.Done():
				return timedOutOnPDB(everyRefusalByPDB), fmt.Errorf("timed out waiting for PDB to allow eviction: %w", ctx.Err())
			case <-time.After(backoff):
				backoff *= 2
				if backoff > maxBackoff {
					backoff = maxBackoff
				}
				continue
			}
		}

		return DrainEvictionUnknown, fmt.Errorf("evict: %w", err)
	}
}

func timedOutOnPDB(everyRefusalByPDB bool) DrainEvictionFailureReason {
	if everyRefusalByPDB {
		return DrainEvictionPDBBlocked
	}
	return DrainEvictionUnknown
}
