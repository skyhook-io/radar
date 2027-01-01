package k8s

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"sort"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/rollouts"
	"github.com/skyhook-io/radar/pkg/timeutil"
)

const probeFailureWindow = 10 * time.Minute

const (
	NoReadyEndpointsFingerprint            = "svc:no-ready-endpoints"
	SelectorMatchesNoPodsReason            = "Selector matches no pods"
	SelectorMatchesOnlyCompletedPodsReason = "Selector matches only completed pods"
	ScaledToZeroFingerprint                = "svc:scaled-to-zero"
	DaemonSetNoNodesFingerprint            = "svc:daemonset-no-nodes"
	DaemonSetNoNodesReason                 = "Backing DaemonSet has no matching nodes"
)

// ScaledToZeroReason is the detection reason for the benign scale-to-0 case,
// shared so the trace coverage layer can recognise the GROUPED issue (whose
// code is "<source>:<reason>" - issue grouping does not preserve the
// per-detection fingerprint) without hardcoding the literal.
const ScaledToZeroReason = "Backing workload scaled to 0"

const livenessProbeFailedReason = "LivenessProbeFailed"

// startupProbeFailedReason is evidence only: a failed startup probe restarts
// the container like a liveness failure, but it never becomes a row reason.
const startupProbeFailedReason = "StartupProbeFailed"

// Core ConfigMaps and Secrets have no kind-specific graceful termination phase.
// Once deletion starts, a remaining finalizer is the only thing keeping the
// object present, so delayed cleanup is actionable sooner than workload drain.
const configMapSecretTerminatingWarningAfter = 2 * time.Minute

const terminatingWarningAfter = health.NodeRemovalWarningAfter
const terminatingCriticalAfter = health.NodeRemovalCriticalAfter

type NodeStartupCorroboration struct {
	Node       string
	PodCount   int
	OwnerCount int
	Pods       []types.NamespacedName
}

// Detection is a transport-neutral raw operational finding emitted by the
// detector layer — a failing Deployment, a crashlooping pod, a dangling
// reference, a degraded Argo app. It carries NO classification, grouping, or
// ranking; those are the issues layer's job.
//
// detect.go and its sibling detectors (health.go, detect_missing_refs.go,
// detect_scheduling.go, detect_capi.go, detect_gitops.go) ARE that detector
// layer: each reads the live cache and returns []Detection. internal/issues is
// the layer ABOVE them —
// it classifies each Detection into a symptom Category, resolves its Subject,
// and folds replica fan-out into the public grouped Issue model; the Home
// dashboard also consumes Detections directly. So this is the bottom
// tier of the pipeline (detectors → classify/group → render) — the generalized
// successor to the v0 standalone "problems" feature, NOT a parallel surface to
// issues.
type Detection struct {
	TerminatingFinalizers []string `json:"-"`
	// TerminatingRemovals maps each operator finalizer to a dry-run removal.
	// Issue composition offers one only as a ConditionalCleanup, after finding
	// no running copy of the finalizer's catalog controller.
	TerminatingRemovals                   map[string]issuesapi.FinalizerRemoval `json:"-"`
	ConditionalCleanup                    *issuesapi.ConditionalCleanup         `json:"-"`
	NodeStartupCorroboration              *NodeStartupCorroboration             `json:"-"`
	KarpenterPoolProvisioning             *KarpenterPoolProvisioning            `json:"-"`
	KarpenterPinnedPool                   *KarpenterPinnedPoolDiagnosis         `json:"-"`
	SchedulingBlocker                     *issuesapi.SchedulingBlocker          `json:"-"`
	SchedulingPodUID                      string                                `json:"-"`
	SuppressSchedulingBlockerWhenVerified bool                                  `json:"-"`
	MessageBeforeCorroboration            string                                `json:"-"`
	Kind                                  string
	Namespace                             string
	Name                                  string
	Group                                 string // API group for CRD disambiguation (e.g., "cluster.x-k8s.io")
	Severity                              string // "critical", "high", "medium", "warning", or "info"
	Reason                                string
	Message                               string
	RawMessage                            string
	// MessageSource is issuesapi.MessageSourceRadar when Message is Radar's
	// own summary rather than text from Kubernetes or a controller.
	MessageSource     string
	Age               string // human-readable
	AgeSeconds        int64  // for sorting
	Duration          string // how long the problem has persisted
	DurationSeconds   int64
	OnsetAt           time.Time
	ResourceCreatedAt time.Time
	// OnsetUnknown is set when the snapshot proves the issue exists but carries
	// no defensible evidence for when the failing state began. Resource age may
	// still be populated independently.
	OnsetUnknown bool
	// RestartCount + LastTerminatedReason are populated for Pod problems where
	// the kubelet has recorded crash data. Together they answer the two
	// questions an agent needs about a CrashLoopBackOff in one read:
	// chronic-vs-acute (RestartCount: 2 vs 2000) and what kind of failure
	// (Reason: OOMKilled / Error / Completed — disambiguates memory pressure
	// from app bug from misconfigured-as-long-running). Zero / empty values
	// mean either non-Pod problem or no crash data on this Pod yet.
	RestartCount         int32
	LastTerminatedReason string
	// RestartLoop is set on a Pod crashloop row emitted because a container is
	// in an active restart loop (see activeRestartLoop). Nil otherwise.
	RestartLoop *issuesapi.RestartLoop
	// EvictedFromNode is spec.nodeName of an Evicted pod: the node whose
	// kubelet evicted it. The pod's own field, so it needs no node read.
	EvictedFromNode string `json:"-"`
	// DeviceNode is spec.nodeName of a Pod whose kubelet reports an allocated
	// device Unhealthy.
	DeviceNode string `json:"-"`
	// AffectedRefs names resources a detection on another subject affects
	// (the Services, workloads and Pods a NetworkPolicy isolates), so the issue
	// also shows up on those resources. Ordered most to least important; the
	// issues layer caps them.
	AffectedRefs []issuesapi.Ref `json:"-"`
	// RequiredReads names the inventories a detection read beyond its own
	// resource whose access is checked per kind, such as a Secret's history.
	// A caller who can't make them gets Degraded instead, or nothing when
	// Degraded is nil.
	RequiredReads []issuesapi.EvidenceRead   `json:"-"`
	Degraded      *issuesapi.DegradedFinding `json:"-"`
	// ExpectedWhenVerified: a caller who can make every RequiredRead doesn't
	// get this detection at all (see issuesapi.Issue).
	ExpectedWhenVerified bool `json:"-"`
	// OwnerKind + OwnerName name the topmost stable controller of a Pod
	// problem (Pod→Deployment, not the intermediate ReplicaSet), resolved
	// via topOwnerForPod when the Pod is detected. Empty for non-Pod and
	// standalone-pod problems — those are their own subject. Lets the
	// issues layer group member pods under one workload without re-walking
	// ownerReferences.
	OwnerGroup string
	OwnerKind  string
	OwnerName  string
	// Fingerprint is an optional STABLE cause key for detectors where one
	// subject+category can have multiple distinct causes that must NOT collapse
	// into one issue (e.g. a workload missing both a ConfigMap and a Secret —
	// both are missing_config_ref). It feeds the issue ID discriminator so each
	// cause is its own row. MUST be stable across polls (don't use a flapping
	// reason or a count); empty means "fold by category" (the common case).
	Fingerprint string
	// IssueTiming + IssueTimingBasis carry best-effort timing evidence derived at
	// detection time, where typed K8s objects are in hand. Empty = no confident
	// signal; the issues layer copies them to the Issue and the API omits them
	// (omitempty). Do NOT set these unless the signal is clean; absent timing
	// is honest while a wrong one misleads agents.
	//
	// IssueTiming values:
	//   "started_at_resource_creation"        — failing state began during creation/first reconciliation.
	//   "started_after_resource_was_healthy"  — a meaningful healthy window preceded the failing state.
	// Basis values: "condition" | "owner_condition" | "pod_creation" | "deletion" | "phase" | "spec".
	IssueTiming      string
	IssueTimingBasis string
	// Cause / Action / Remediation* carry parsed domain diagnosis so the issues
	// stream can surface a plain-English cause + next step when a detector has
	// enough evidence. Empty for detectors without a parser. RemediationKind
	// names a structured one-click fix (e.g. "create-namespace") and
	// RemediationTarget the resource it acts on.
	// Cross-resource diagnosis must be withheld when its source is unreadable.
	DiagnosisSource      *corev1.ObjectReference `json:"-"`
	Cause                string
	Action               string
	Hazard               string
	ActionPrimary        string
	ActionSecondaryTitle string
	ActionSecondary      []string
	RemediationKind      string
	RemediationTarget    string
	ReviewedActions      []issuesapi.ReviewedAction
	// OperationRetryCount / Stuck describe a controller operation that keeps
	// failing: the retry count parsed from a GitOps controller's message and
	// whether it has crossed the "no longer transient" threshold. Named
	// "operation" to distinguish from pod RestartCount above. Stuck is also set
	// for self-perpetuating states like a stuck-drift loop.
	OperationRetryCount int
	Stuck               bool
	// CapacityRelevant is set only for unschedulable pods that structurally
	// pin a Karpenter NodePool (a fact of the pod's own spec — safe to show
	// anyone who can see the pod). It drives the frontend's "View in
	// Capacity" link. False for every other detection.
	CapacityRelevant bool
	// CapacityRelevantCorrelated marks unschedulable pods whose demand group
	// evaluates declared-compatible against at least one NodePool. Derived
	// from cluster-scoped NodePool/NodeClass state, so the issues pipeline
	// only folds it into the wire flag for callers allowed to list NodePools
	// — otherwise it would be a probing oracle over hidden pool specs.
	CapacityRelevantCorrelated bool
}

func setDetectionOnset(d *Detection, now, onsetAt time.Time) {
	if onsetAt.IsZero() || onsetAt.After(now) {
		d.OnsetAt = time.Time{}
		d.Duration = ""
		d.DurationSeconds = 0
		d.OnsetUnknown = true
		return
	}
	d.OnsetAt = onsetAt.UTC()
	duration := now.Sub(onsetAt)
	d.Duration = timeutil.FormatAgeShort(duration)
	d.DurationSeconds = int64(duration.Seconds())
	d.OnsetUnknown = false
}

// podOwnerKindName resolves a Pod's topmost stable controller for issue
// grouping (Pod→Deployment, not ReplicaSet), returning empty strings for
// standalone pods. Thin wrapper over topOwnerForPod so the pod
// problem-emission sites stay terse.
func podOwnerKindName(cache *ResourceCache, pod *corev1.Pod) (group, kind, name string) {
	if to := topOwnerForPodResolved(cache, pod); to != nil {
		return to.Group, to.Kind, to.Name
	}
	return "", "", ""
}

// DetectProblems scans workloads in cache and returns detected problems.
// Covers: Deployments, StatefulSets, DaemonSets, HPAs, CronJobs, Nodes.
// Does NOT include pods (consumers handle pod problems differently).
// namespace="" scans all namespaces.
func DetectProblems(cache *ResourceCache, namespace string) []Detection {
	return DetectProblemsInScope(cache, namespace, nil)
}

// DetectProblemsInScope is DetectProblems sharing cluster-wide lookups with
// the other runs of one compose through scope.
func DetectProblemsInScope(cache *ResourceCache, namespace string, scope *DetectScope) []Detection {
	if scope == nil {
		scope = NewDetectScope()
	}
	var problems []Detection
	now := time.Now()
	problems = append(problems, detectConfigProblems(cache, namespace, now)...)

	if namespace == "" {
		if nsLister := cache.Namespaces(); nsLister != nil {
			namespaces, _ := nsLister.List(labels.Everything())
			for _, ns := range namespaces {
				if det, ok := namespaceTerminatingProblem(ns, now); ok {
					problems = append(problems, det)
				}
			}
		}
	}

	if cmLister := cache.ConfigMaps(); cmLister != nil {
		var configMaps []*corev1.ConfigMap
		if namespace != "" {
			configMaps, _ = cmLister.ConfigMaps(namespace).List(labels.Everything())
		} else {
			configMaps, _ = cmLister.List(labels.Everything())
		}
		for _, cm := range configMaps {
			if det, ok := terminatingProblem("ConfigMap", "", cm, now); ok {
				problems = append(problems, det)
			}
		}
	}

	if secretLister := cache.Secrets(); secretLister != nil {
		var secrets []*corev1.Secret
		if namespace != "" {
			secrets, _ = secretLister.Secrets(namespace).List(labels.Everything())
		} else {
			secrets, _ = secretLister.List(labels.Everything())
		}
		for _, secret := range secrets {
			if det, ok := terminatingProblem("Secret", "", secret, now); ok {
				problems = append(problems, det)
			}
		}
	}

	podsByNamespace := listPodsByNamespace(cache, namespace)

	// Deployment problems: unavailableReplicas > 0
	if depLister := cache.Deployments(); depLister != nil {
		var deps []*appsv1.Deployment
		if namespace != "" {
			deps, _ = depLister.Deployments(namespace).List(labels.Everything())
		} else {
			deps, _ = depLister.List(labels.Everything())
		}
		for _, d := range deps {
			if det, ok := terminatingProblem("Deployment", "apps", d, now); ok {
				problems = append(problems, det)
				continue
			}
			replicaFailure := deploymentReplicaFailure(d)
			stuck := deploymentProgressDeadlineExceeded(d)
			if replicaFailure != nil {
				ageDur := now.Sub(d.CreationTimestamp.Time)
				onsetAt := replicaFailure.LastTransitionTime.Time
				timingR := IssueTimingFromConditionLTT(replicaFailure.LastTransitionTime.Time, d.CreationTimestamp.Time, "condition")
				if _, neverHealthy := deploymentNeverHealthySince(d); neverHealthy && timingR.IssueTiming == "started_after_resource_was_healthy" {
					// Available=False since creation disproves a healthy window, but
					// cannot backdate a distinct ReplicaFailure condition.
					timingR = IssueTimingResult{}
				}
				detection := Detection{
					Kind:              "Deployment",
					Namespace:         d.Namespace,
					Name:              d.Name,
					Group:             "apps",
					Severity:          "critical",
					Reason:            "ReplicaFailure",
					Action:            "Check the ReplicaSet's events — pod creation is being rejected (often a quota, admission webhook, or PodSecurity rule).",
					Message:           replicaFailure.Message,
					Fingerprint:       "deployment:replica-failure",
					Age:               timeutil.FormatAgeShort(ageDur),
					AgeSeconds:        int64(ageDur.Seconds()),
					ResourceCreatedAt: d.CreationTimestamp.Time,
					IssueTiming:       timingR.IssueTiming,
					IssueTimingBasis:  timingR.Basis,
				}
				setDetectionOnset(&detection, now, onsetAt)
				problems = append(problems, detection)
			}

			if deploymentBelowDesiredAvailable(d) && !deploymentRolloutDipWithinBudget(d, now) && stuck == nil && replicaFailure == nil {
				ageDur := now.Sub(d.CreationTimestamp.Time)
				var availCondLTT time.Time
				for _, cond := range d.Status.Conditions {
					if cond.Type == appsv1.DeploymentAvailable && cond.Status == "False" && !cond.LastTransitionTime.IsZero() {
						availCondLTT = cond.LastTransitionTime.Time
						break
					}
				}
				timingR := IssueTimingFromConditionLTT(availCondLTT, d.CreationTimestamp.Time, "condition")
				// Report available/DESIRED: spec.replicas is the authoritative goal
				// (nil defaults to 1; a scale-down's terminating pods inflate
				// status.replicas above the target). schedDesiredReplicas encodes
				// the nil→1 default.
				desired := schedDesiredReplicas(d.Spec.Replicas)
				detection := Detection{
					Kind:              "Deployment",
					Namespace:         d.Namespace,
					Name:              d.Name,
					Group:             "apps",
					Severity:          "critical",
					Reason:            fmt.Sprintf("%d/%d available", d.Status.AvailableReplicas, desired),
					Age:               timeutil.FormatAgeShort(ageDur),
					AgeSeconds:        int64(ageDur.Seconds()),
					ResourceCreatedAt: d.CreationTimestamp.Time,
					IssueTiming:       timingR.IssueTiming,
					IssueTimingBasis:  timingR.Basis,
				}
				setDetectionOnset(&detection, now, availCondLTT)
				applyDeploymentStartupProbeDiagnosis(cache, d, &detection, now, false, detection.Message)
				problems = append(problems, detection)
			}

			if stuck != nil && replicaFailure == nil {
				message := stuck.Message
				action := "Inspect the new pods (image, readiness probe, resources) — the rollout is waiting on them to become ready."
				// The pod row's RollingUpdate Multi-Attach cause, when it holds,
				// replaces the generic advice so both rows say the same thing.
				cause := rolloutMultiAttachCause(cache, d)
				rwoDetail := ""
				if cause != "" {
					action = rollingUpdateRWOFix
				} else {
					rwoDetail = rolloutRWOVolumeDetail(cache, d)
				}
				// Progressing's LTT re-triggers on every rollout retry, so on a
				// never-healthy Deployment it reads as a recent transition and the
				// classifier would claim a healthy window that never existed. The
				// Available condition is the authority on "was it ever healthy":
				// Available=False whose LTT sits at creation means it never went
				// True — override to at-creation before trusting Progressing.
				onsetAt := stuck.LastTransitionTime.Time
				timingR := IssueTimingFromConditionLTT(onsetAt, d.CreationTimestamp.Time, "condition")
				if neverHealthyAt, ok := deploymentNeverHealthySince(d); ok {
					timingR = IssueTimingResult{IssueTiming: "started_at_resource_creation", Basis: "condition"}
					onsetAt = neverHealthyAt
				} else if timingR.IssueTiming == "" && d.Status.ObservedGeneration == 1 {
					// observedGeneration==1 rescues only the no-verdict case for
					// first-ever rollouts (slow clusters can exceed
					// progressDeadlineSeconds on gen 1). It must not override a
					// timestamp-backed verdict: generation only bumps on spec
					// changes, so a gen-1 Deployment that ran healthy for months
					// and then broke (image gone, node loss) is still gen 1.
					timingR = IssueTimingResult{IssueTiming: "started_at_resource_creation", Basis: "spec"}
				}
				detection := Detection{
					Kind:              "Deployment",
					Namespace:         d.Namespace,
					Name:              d.Name,
					Group:             "apps",
					Severity:          "critical",
					Reason:            "Rollout stuck",
					Cause:             cause,
					Action:            action,
					Message:           message,
					Age:               timeutil.FormatAgeShort(now.Sub(d.CreationTimestamp.Time)),
					AgeSeconds:        int64(now.Sub(d.CreationTimestamp.Time).Seconds()),
					ResourceCreatedAt: d.CreationTimestamp.Time,
					IssueTiming:       timingR.IssueTiming,
					IssueTimingBasis:  timingR.Basis,
				}
				setDetectionOnset(&detection, now, onsetAt)
				if cause == "" {
					degradedMessage := message
					if rwoDetail != "" {
						if degradedMessage != "" {
							degradedMessage += " " + rwoDetail
						} else {
							degradedMessage = rwoDetail
						}
					}
					if !applyDeploymentStartupProbeDiagnosis(cache, d, &detection, now, true, degradedMessage) {
						detection.Message = degradedMessage
					}
				}
				problems = append(problems, detection)
			}
		}
	}

	// StatefulSet problems: readyReplicas < replicas
	if ssLister := cache.StatefulSets(); ssLister != nil {
		var ssets []*appsv1.StatefulSet
		if namespace != "" {
			ssets, _ = ssLister.StatefulSets(namespace).List(labels.Everything())
		} else {
			ssets, _ = ssLister.List(labels.Everything())
		}
		for _, ss := range ssets {
			if det, ok := terminatingProblem("StatefulSet", "apps", ss, now); ok {
				problems = append(problems, det)
				continue
			}
			// status.replicas counts pods the controller has created so far; a
			// partitioned/ordered rollout wedged on an early ordinal (bad image)
			// can have ReadyReplicas == Replicas while spec.replicas is never
			// reached. Compare against the desired count so that stall surfaces.
			desired := ss.Status.Replicas
			if ss.Spec.Replicas != nil && *ss.Spec.Replicas > desired {
				desired = *ss.Spec.Replicas
			}
			if ss.Status.ReadyReplicas < desired {
				ageDur := now.Sub(ss.CreationTimestamp.Time)
				severity := "critical"
				if statefulSetRolloutWithinBudget(ss, desired) {
					severity = "warning"
				}
				problems = append(problems, Detection{
					Kind:              "StatefulSet",
					Namespace:         ss.Namespace,
					Name:              ss.Name,
					Group:             "apps",
					Severity:          severity,
					Reason:            fmt.Sprintf("%d/%d ready", ss.Status.ReadyReplicas, desired),
					Age:               timeutil.FormatAgeShort(ageDur),
					AgeSeconds:        int64(ageDur.Seconds()),
					ResourceCreatedAt: ss.CreationTimestamp.Time,
					OnsetUnknown:      true,
				})
			}
		}
	}

	// DaemonSet problems: numberUnavailable > 0
	if dsLister := cache.DaemonSets(); dsLister != nil {
		var dsets []*appsv1.DaemonSet
		if namespace != "" {
			dsets, _ = dsLister.DaemonSets(namespace).List(labels.Everything())
		} else {
			dsets, _ = dsLister.List(labels.Everything())
		}
		for _, ds := range dsets {
			if det, ok := terminatingProblem("DaemonSet", "apps", ds, now); ok {
				problems = append(problems, det)
				continue
			}
			ageDur := now.Sub(ds.CreationTimestamp.Time)
			appendDSProblem := func(reason, severity, fingerprint string) {
				problems = append(problems, Detection{
					Kind:              "DaemonSet",
					Namespace:         ds.Namespace,
					Name:              ds.Name,
					Group:             "apps",
					Severity:          severity,
					Reason:            reason,
					Fingerprint:       fingerprint,
					Age:               timeutil.FormatAgeShort(ageDur),
					AgeSeconds:        int64(ageDur.Seconds()),
					ResourceCreatedAt: ds.CreationTimestamp.Time,
					OnsetUnknown:      true,
				})
			}
			if ds.Status.NumberMisscheduled > 0 {
				appendDSProblem(fmt.Sprintf("%d misscheduled", ds.Status.NumberMisscheduled), "high", "daemonset:misscheduled")
			}
			// "not scheduled" stays critical even mid-rollout: status cannot tell
			// the moment between deleting a node's old pod and creating its
			// replacement from a replacement that can never be created.
			if ds.Status.DesiredNumberScheduled > ds.Status.CurrentNumberScheduled {
				appendDSProblem(fmt.Sprintf("%d not scheduled", ds.Status.DesiredNumberScheduled-ds.Status.CurrentNumberScheduled), "critical", "daemonset:not-scheduled")
			} else if ds.Status.NumberUnavailable > 0 {
				severity := "critical"
				if daemonSetUnavailableIsByDesignUnschedulable(cache, ds, podsByNamespace) {
					severity = "high"
				} else if daemonSetRolloutWithinBudget(ds) {
					severity = "warning"
				}
				appendDSProblem(fmt.Sprintf("%d unavailable", ds.Status.NumberUnavailable), severity, "daemonset:unavailable")
			}
		}
	}

	probeFailures, containerProbeFailures := latestProbeFailures(cache, namespace, now)
	var loopRows []loopRow
	pvcPendingFailures := latestPVCPendingFailures(cache, namespace)

	// Pod problems: high-signal container waiting/terminated states, old
	// Pending pods, and restart-heavy pods. These are useful direct pointers
	// even when a controller-level problem also exists.
	for _, pods := range podsByNamespace {
		for _, pod := range pods {
			if det, ok := podDeviceProblem(cache, pod, now); ok {
				problems = append(problems, det)
			}
			if det, ok := terminatingProblem("Pod", "", pod, now); ok {
				problems = append(problems, det)
				continue
			}
			problems = append(problems, podResizeProblems(cache, pod, now)...)
			podHealth := health.Pod(pod, now)
			healthStr := podHealth.LegacyString()
			earlyProbeTargetProblem, hasEarlyProbeTargetProblem := activeProbeTargetProblem(pod, "")
			// A restart loop keeps its row through the ticks where the pod
			// looks healthy between crashes; see restart_loop.go.
			loop, looping := activeRestartLoop(pod, containerProbeFailures, now)
			if healthStr == "healthy" && !hasEarlyProbeTargetProblem && !looping {
				continue
			}
			// Unschedulable pods are owned by the scheduling source, which
			// names the offending constraint instead of a bare "Pending".
			if health.IsPodUnschedulable(pod) {
				continue
			}
			ageDur := now.Sub(pod.CreationTimestamp.Time)
			severity := "high"
			if healthStr == "error" {
				severity = "critical"
			}
			restartCount, lastTermReason := health.PodRestartContext(pod)
			ownerGroup, ownerKind, ownerName := podOwnerKindName(cache, pod)
			reason := health.PodProblemReason(pod, now)
			message := health.PodProblemMessage(pod)
			if reason == readinessGatesNotReadyReason {
				message = podHealth.Message
			}
			if pf, ok := newestProbeFailure(probeFailures, pod, ""); ok && shouldUseProbeFailure(pod, reason, lastTermReason, pf.reason, now) {
				reason = pf.reason
				message = pf.message
			}
			// Every per-tick face of a restart loop (crash backoff, a bare
			// phase, probe failures, high restarts) becomes the one crashloop
			// row, so the issue id holds for the whole loop. Specific reasons
			// (image pulls, create errors) and an active OOM keep their own
			// paths. Applied before the structural checks below so an invalid
			// probe target still wins on every tick, not only on some.
			loopActive := looping
			// An OOM loop replaces the OOM reason too: the row keeps the
			// crashloop reason and classifies as oom_killed through the loop
			// container's OOMKilled termination. Another container's active
			// OOM still owns the row.
			oomLoop := looping && loop.lastReason == "OOMKilled"
			oomVeto := health.PodHasActiveOOMKilled(pod, now)
			if oomLoop {
				oomVeto = otherContainerActiveOOM(pod, loop.container, now)
			}
			if looping && (restartLoopMayReplace(reason) || (oomLoop && reason == "OOMKilled")) && !oomVeto {
				reason = crashLoopReason
				message = loop.message()
			} else {
				looping = false
			}
			rawMessage := ""
			fingerprint := ""
			if inv, ok := activeProbeTargetProblem(pod, reason); ok {
				reason = inv.reason
				message = inv.message
				fingerprint = inv.fingerprint
			} else if hasEarlyProbeTargetProblem {
				reason = earlyProbeTargetProblem.reason
				message = earlyProbeTargetProblem.message
				fingerprint = earlyProbeTargetProblem.fingerprint
			} else if init, ok := stalledInitContainerProblem(pod, now, loopingInitContainer(loop, looping)); ok {
				reason = init.reason
				message = init.message
				fingerprint = init.fingerprint
			}
			// Severity is pinned for the loop (set by setLoopSeverities once
			// every pod has been seen): serving or down at this instant is a
			// per-tick fact, and letting it move the severity would drop the
			// issue out of severity-filtered alerts and bring it back on every
			// cycle. A structural root (an invalid probe target) that wins the
			// row during a loop is pinned the same way.
			pinLoopSeverity := loopActive && (fingerprint != "" || (looping && reason == crashLoopReason))
			// Rows pinned for a loop carry its evidence, including a
			// structural root's row: the evidence is what lets the issues
			// layer fold the workload's availability row into either.
			var restartLoopEvidence *issuesapi.RestartLoop
			var oomStatuses []corev1.ContainerStatus
			if pinLoopSeverity {
				restartLoopEvidence = loop.evidence()
			}
			isLoopRow := looping && reason == crashLoopReason
			if isLoopRow {
				// The loop container's own restart count and last termination
				// replace the pod-wide ones so every field on the row
				// describes one container.
				restartCount = loop.restartCount
				lastTermReason = loop.lastReason
				rawMessage = loop.lastMessage
				oomStatuses = loop.oomStatuses()
			}
			cause, action, diagnosisSource := oomLimitDiagnosis(cache, pod, reason, lastTermReason, oomStatuses, now)
			if cause == "" {
				if isLoopRow {
					cause, action = loop.diagnosis()
				} else if reason == crashLoopReason {
					cause, action = health.PodCrashLoopDiagnosis(pod, now)
				} else if reason == readinessGatesNotReadyReason {
					cause = "Pod readiness is blocked by a declared gate."
					action = "Check the controller that reports the declared readiness gate condition and its related resource events."
				} else {
					cause, action = imagePullDiagnosis(reason, message)
				}
			}
			var evictedFrom, messageSource string
			var evictedAt time.Time
			if reason == health.PodEvictedReason && health.IsEvictedPod(pod) {
				ev := evictedPodProblem(pod, ownerKind)
				severity, message, rawMessage, fingerprint = ev.severity, ev.message, ev.raw, ev.fingerprint
				cause, action, evictedAt = ev.cause, ev.action, ev.onset
				messageSource = issuesapi.MessageSourceRadar
				evictedFrom = pod.Spec.NodeName
			}
			// IssueTiming: classify whether this pod has been failing since the Deployment
			// was first created (started_at_resource_creation) or broke after a period of
			// healthy operation (started_after_resource_was_healthy).
			//
			// The central hazard: restart-driven readiness cycling (CrashLoopBackOff,
			// OOM loops, liveness kills) flips the owner's Available condition
			// True↔False on every crash, so its lastTransitionTime stops marking
			// when the problem started. Every branch below is chosen to be
			// flap-immune; when no flap-immune evidence exists, timing is omitted —
			// an absent answer is honest, a flap-derived one actively misleads.
			//
			//  1. Never-healthy proof: Available=False whose LTT sits at creation
			//     never went True — it cannot have flapped. At-creation, any age.
			//  2. Young original rollout (<15min, pod or its RS created with the
			//     Deployment): creation-timestamp proximity. The 15-minute cap
			//     keeps month-old original pods that crash later (memory leak)
			//     from being misread as deploy-time faults.
			//  3. Surge-rollout regression: the pod belongs to a NEW ReplicaSet
			//     while Available is still True (old RS pods serving) — the
			//     workload was demonstrably healthy and this rollout brought the
			//     failure. failingSince = RS creation. Available=False new-RS
			//     cases are deliberately NOT classified: a broken→broken rollout
			//     (never-healthy workload, failed fix attempt) is
			//     indistinguishable from a regression there.
			//  4. Restart-cycling pods (restartCount ≥ 3) past those branches:
			//     omit — the Available LTT is flap-poisoned.
			//  5. Otherwise (old deployment, stable pods — e.g. ImagePullBackOff
			//     pods that never start, so readiness never cycles): the
			//     Available=False LTT is trustworthy; classify from it.
			//
			// Basis "pod_creation" documents creation-timestamp evidence (pod or
			// ReplicaSet vs Deployment); "owner_condition" documents owner
			// condition LTT evidence.
			const maxDeployAgeForProximityIssueTiming = 15 * time.Minute
			const establishedRestartLoop = 3
			var podIssueTiming IssueTimingResult
			if ownerKind == "Deployment" && ownerName != "" {
				if depLister := cache.Deployments(); depLister != nil {
					if dep, err := depLister.Deployments(pod.Namespace).Get(ownerName); err == nil {
						depAge := now.Sub(dep.CreationTimestamp.Time)
						podAge := now.Sub(pod.CreationTimestamp.Time)
						podCreatedWithDeploy := depAge > 0 && (depAge-podAge) < 60*time.Second
						// The owning ReplicaSet anchors rollout identity: backoff
						// recreations stay in the original RS, while a mid-life
						// rollout or scale-up creates a NEW RS.
						var ownRS *appsv1.ReplicaSet
						if rsLister := cache.ReplicaSets(); rsLister != nil {
							for _, ref := range pod.OwnerReferences {
								if ref.Kind != "ReplicaSet" {
									continue
								}
								if rs, rsErr := rsLister.ReplicaSets(pod.Namespace).Get(ref.Name); rsErr == nil {
									ownRS = rs
								}
								break
							}
						}
						rsCreatedWithDeploy := ownRS != nil && ownRS.CreationTimestamp.Time.Sub(dep.CreationTimestamp.Time) < 60*time.Second
						rsIsNewRollout := ownRS != nil && !rsCreatedWithDeploy
						var availCond *appsv1.DeploymentCondition
						for i := range dep.Status.Conditions {
							if dep.Status.Conditions[i].Type == appsv1.DeploymentAvailable {
								availCond = &dep.Status.Conditions[i]
								break
							}
						}
						_, neverHealthy := deploymentNeverHealthySince(dep)
						switch {
						case neverHealthy:
							podIssueTiming = IssueTimingResult{IssueTiming: "started_at_resource_creation", Basis: "owner_condition"}
						case depAge <= maxDeployAgeForProximityIssueTiming && (podCreatedWithDeploy || rsCreatedWithDeploy):
							// Original pod uses its own creation as the failingSince
							// proxy; a backoff replacement (recreated minutes later in
							// the original RS) backdates to Deployment creation so
							// healthyFor≈0 lands in the at-creation slop.
							failingSince := pod.CreationTimestamp.Time
							if !podCreatedWithDeploy {
								failingSince = dep.CreationTimestamp.Time
							}
							podIssueTiming = IssueTimingFromConditionLTT(failingSince, dep.CreationTimestamp.Time, "pod_creation")
						case rsIsNewRollout && availCond != nil && availCond.Status == corev1.ConditionTrue:
							podIssueTiming = IssueTimingFromConditionLTT(ownRS.CreationTimestamp.Time, dep.CreationTimestamp.Time, "pod_creation")
						case restartCount >= establishedRestartLoop:
							// flap-poisoned Available LTT — omit
						case availCond != nil && availCond.Status == corev1.ConditionFalse && !availCond.LastTransitionTime.IsZero():
							podIssueTiming = IssueTimingFromConditionLTT(availCond.LastTransitionTime.Time, dep.CreationTimestamp.Time, "owner_condition")
						}
					}
				}
			}
			detection := Detection{
				Kind:                 "Pod",
				Namespace:            pod.Namespace,
				Name:                 pod.Name,
				Severity:             severity,
				Reason:               reason,
				Message:              message,
				RawMessage:           rawMessage,
				MessageSource:        messageSource,
				EvictedFromNode:      evictedFrom,
				Fingerprint:          fingerprint,
				Age:                  timeutil.FormatAgeShort(ageDur),
				AgeSeconds:           int64(ageDur.Seconds()),
				ResourceCreatedAt:    pod.CreationTimestamp.Time,
				RestartCount:         restartCount,
				LastTerminatedReason: lastTermReason,
				RestartLoop:          restartLoopEvidence,
				OwnerGroup:           ownerGroup,
				OwnerKind:            ownerKind,
				OwnerName:            ownerName,
				IssueTiming:          podIssueTiming.IssueTiming,
				IssueTimingBasis:     podIssueTiming.Basis,
				DiagnosisSource:      diagnosisSource,
				Cause:                cause,
				Action:               action,
			}
			// The evidence above classifies workload/rollout timing, not when this
			// Pod's specific waiting or termination reason began.
			var onset time.Time
			if reason == readinessGatesNotReadyReason {
				onset, _ = health.PodReadinessGateFailure(pod, now)
			}
			if !evictedAt.IsZero() {
				onset = evictedAt
			}
			setDetectionOnset(&detection, now, onset)
			if pinLoopSeverity {
				loopRows = append(loopRows, loopRow{index: len(problems), owner: loopOwnerKey(pod, ownerGroup, ownerKind, ownerName), fast: loop.fast()})
			}
			problems = append(problems, detection)
		}
	}
	setLoopSeverities(cache, problems, loopRows, podsByNamespace)

	// Service problems: routing health that workload .status often misses.
	// EndpointSlice would be the strongest source for realized backend state,
	// but the typed cache intentionally does not watch noisy endpoint resources
	// today. Use selector -> Pod readiness here, and keep the targetPort check
	// conservative: only named targetPorts are flagged as unresolved.
	if svcLister := cache.Services(); svcLister != nil {
		var services []*corev1.Service
		if namespace != "" {
			services, _ = svcLister.Services(namespace).List(labels.Everything())
		} else {
			services, _ = svcLister.List(labels.Everything())
		}
		for _, svc := range services {
			if det, ok := terminatingProblem("Service", "", svc, now); ok {
				problems = append(problems, det)
				continue
			}
			ageDur := now.Sub(svc.CreationTimestamp.Time)
			if svc.Spec.Type == corev1.ServiceTypeLoadBalancer && len(svc.Status.LoadBalancer.Ingress) == 0 && ageDur > 5*time.Minute {
				det := Detection{
					Kind:              "Service",
					Namespace:         svc.Namespace,
					Name:              svc.Name,
					Severity:          "high",
					Reason:            "LoadBalancer pending",
					Action:            "Check the cloud load-balancer controller and provider quota / subnet annotations.",
					Message:           "Service is type LoadBalancer but has no assigned external address",
					Fingerprint:       "svc:loadbalancer-pending",
					Age:               timeutil.FormatAgeShort(ageDur),
					AgeSeconds:        int64(ageDur.Seconds()),
					OnsetUnknown:      true,
					ResourceCreatedAt: svc.CreationTimestamp.Time,
				}
				explainMetalLBPending(&det, svc, watchedMetalLBPools(cache, scope))
				problems = append(problems, det)
			}
			problems = append(problems, detectServiceBackendProblems(cache, svc, podsByNamespace[svc.Namespace], now)...)
		}
	}
	problems = append(problems, detectNetworkPolicyDenyAllIngress(cache, namespace, podsByNamespace, now)...)
	problems = append(problems, detectLiveTLSCertificates(cache, namespace, scope, now)...)

	// HPA problems
	if hpaLister := cache.HorizontalPodAutoscalers(); hpaLister != nil {
		var hpas []*autoscalingv2.HorizontalPodAutoscaler
		if namespace != "" {
			hpas, _ = hpaLister.HorizontalPodAutoscalers(namespace).List(labels.Everything())
		} else {
			hpas, _ = hpaLister.List(labels.Everything())
		}
		for _, hp := range DetectHPAProblems(hpas) {
			// "cannot-scale" is critical (HPA inert; workload's scaling
			// guarantees silently broken). "maxed" stays medium (HPA is
			// working; signal is that the ceiling was hit, which may or
			// may not be a problem depending on intent).
			severity := "medium"
			if hp.Problem == "cannot-scale" {
				severity = "critical"
			}
			var hpaCreatedAt, hpaOnsetAt time.Time
			for _, hpa := range hpas {
				if hpa.Name == hp.Name && hpa.Namespace == hp.Namespace {
					hpaCreatedAt = hpa.CreationTimestamp.Time
					break
				}
			}
			var ageDur time.Duration
			if !hpaCreatedAt.IsZero() && !hpaCreatedAt.After(now) {
				ageDur = now.Sub(hpaCreatedAt)
			}
			// IssueTiming for cannot-scale only: use ScalingActive condition LTT.
			// "maxed" carries no issue_timing — hitting the replica ceiling is a
			// capacity concern that doesn't cleanly map to
			// started_at_resource_creation vs started_after_resource_was_healthy.
			var hpaIssueTiming IssueTimingResult
			if hp.Problem == "cannot-scale" {
				for _, hpa := range hpas {
					if hpa.Name != hp.Name || hpa.Namespace != hp.Namespace {
						continue
					}
					for _, cond := range hpa.Status.Conditions {
						if cond.Type == autoscalingv2.ScalingActive && cond.Status == corev1.ConditionFalse && !cond.LastTransitionTime.IsZero() {
							hpaOnsetAt = cond.LastTransitionTime.Time
							hpaIssueTiming = IssueTimingFromConditionLTT(cond.LastTransitionTime.Time, hpa.CreationTimestamp.Time, "condition")
							break
						}
					}
					break
				}
			}
			detection := Detection{
				Kind:      "HorizontalPodAutoscaler",
				Namespace: hp.Namespace,
				Name:      hp.Name,
				Group:     "autoscaling",
				Severity:  severity,
				Reason:    hp.Problem,
				Message:   hp.Reason,
				Cause:     hp.Cause,
				Action:    hp.Action,
				// One HPA can be BOTH maxed and unable-to-scale at once — distinct
				// problems with distinct fixes. Fingerprint on the problem kind so
				// they don't collapse into one hpa_limited_or_failed row.
				Fingerprint:       "hpa:" + hp.Problem,
				Age:               timeutil.FormatAgeShort(ageDur),
				AgeSeconds:        int64(ageDur.Seconds()),
				ResourceCreatedAt: hpaCreatedAt,
				IssueTiming:       hpaIssueTiming.IssueTiming,
				IssueTimingBasis:  hpaIssueTiming.Basis,
			}
			setDetectionOnset(&detection, now, hpaOnsetAt)
			problems = append(problems, detection)
		}
	}

	var jobs []*batchv1.Job
	if jobLister := cache.Jobs(); jobLister != nil {
		if namespace != "" {
			jobs, _ = jobLister.Jobs(namespace).List(labels.Everything())
		} else {
			jobs, _ = jobLister.List(labels.Everything())
		}
	}

	// CronJob problems
	if cjLister := cache.CronJobs(); cjLister != nil {
		var cronjobs []*batchv1.CronJob
		if namespace != "" {
			cronjobs, _ = cjLister.CronJobs(namespace).List(labels.Everything())
		} else {
			cronjobs, _ = cjLister.List(labels.Everything())
		}
		scheduleEvents := detectCronJobScheduleEvents(cache, namespace, cronjobs, now)
		problems = append(problems, scheduleEvents.detections...)
		withScheduleEvidence := make(map[types.NamespacedName]bool, len(scheduleEvents.detections))
		for _, event := range scheduleEvents.detections {
			withScheduleEvidence[types.NamespacedName{Namespace: event.Namespace, Name: event.Name}] = true
		}
		for _, cj := range cronjobs {
			if cronJobScheduleEditPending(cj, scheduleEvents.evidence[cj.UID], now) {
				withScheduleEvidence[types.NamespacedName{Namespace: cj.Namespace, Name: cj.Name}] = true
			}
		}
		for _, cp := range DetectCronJobProblems(cronjobs, jobs, cache.cronJobScheduleObservations, now) {
			if (cp.Problem == "stale" || cp.Problem == "never-scheduled") &&
				withScheduleEvidence[types.NamespacedName{Namespace: cp.Namespace, Name: cp.Name}] {
				continue
			}
			var createdAt time.Time
			for _, cronjob := range cronjobs {
				if cronjob.Namespace == cp.Namespace && cronjob.Name == cp.Name {
					createdAt = cronjob.CreationTimestamp.Time
					break
				}
			}
			var ageDur time.Duration
			if !createdAt.IsZero() && !createdAt.After(now) {
				ageDur = now.Sub(createdAt)
			}
			detection := Detection{
				Kind:              "CronJob",
				Namespace:         cp.Namespace,
				Name:              cp.Name,
				Group:             "batch",
				Severity:          "medium",
				Reason:            cp.Problem,
				Message:           cp.Reason,
				Age:               timeutil.FormatAgeShort(ageDur),
				AgeSeconds:        int64(ageDur.Seconds()),
				ResourceCreatedAt: createdAt,
			}
			setDetectionOnset(&detection, now, cp.OnsetAt)
			problems = append(problems, detection)
		}
	}

	// PDBs that require every selected pod to stay healthy allow zero voluntary
	// evictions even when the workload is fully healthy. That is not an outage,
	// but it blocks node drains and upgrades; name the policy footgun from
	// status instead of leaving agents to infer it during a failed drain.
	if pdbLister := cache.PodDisruptionBudgets(); pdbLister != nil {
		cnpgContext := collectCNPGPDBContext(cache, namespace)
		var pdbs []*policyv1.PodDisruptionBudget
		if namespace != "" {
			pdbs, _ = pdbLister.PodDisruptionBudgets(namespace).List(labels.Everything())
		} else {
			pdbs, _ = pdbLister.List(labels.Everything())
		}
		for _, pdb := range pdbs {
			if det, ok := terminatingProblem("PodDisruptionBudget", "policy", pdb, now); ok {
				problems = append(problems, det)
				continue
			}
			if !pdbStructurallyBlocksEvictions(pdb) {
				continue
			}
			ageDur := now.Sub(pdb.CreationTimestamp.Time)
			var onsetAt time.Time
			for _, cond := range pdb.Status.Conditions {
				if cond.Type == policyv1.DisruptionAllowedCondition && cond.Status == metav1.ConditionFalse && !cond.LastTransitionTime.IsZero() {
					onsetAt = cond.LastTransitionTime.Time
					break
				}
			}
			detection := Detection{
				Kind:              "PodDisruptionBudget",
				Namespace:         pdb.Namespace,
				Name:              pdb.Name,
				Group:             "policy",
				Severity:          "high",
				Reason:            "Voluntary evictions blocked",
				Action:            "Relax the PDB (minAvailable / maxUnavailable) or add replicas so drains and node upgrades can proceed.",
				Message:           pdbBlocksEvictionsMessage(pdb),
				Fingerprint:       "pdb:zero-disruptions",
				Age:               timeutil.FormatAgeShort(ageDur),
				AgeSeconds:        int64(ageDur.Seconds()),
				ResourceCreatedAt: pdb.CreationTimestamp.Time,
			}
			cnpgContext.apply(&detection, pdb)
			setDetectionOnset(&detection, now, onsetAt)
			problems = append(problems, detection)
		}
	}

	// Node problems (cluster-scoped, not filtered by namespace)
	if nodeLister := cache.Nodes(); nodeLister != nil {
		if namespace == "" {
			problems = append(problems, nodeCertificateReports(cache, scope, now).detections...)
		}
		nodes, _ := nodeLister.List(labels.Everything())
		for _, np := range DetectNodeProblems(nodes) {
			ageDur := time.Duration(0)
			var nodeCreatedAt, nodeOnsetAt time.Time
			var nodeIssueTiming IssueTimingResult
			for _, n := range nodes {
				if n.Name != np.NodeName {
					continue
				}
				ageDur = now.Sub(n.CreationTimestamp.Time)
				nodeCreatedAt = n.CreationTimestamp.Time
				if np.Problem == "Removal delayed" {
					nodeOnsetAt = health.NodeLifecycle(n, now).StartedAt
				}
				if np.Fault != nil && !np.Fault.Since.IsZero() {
					nodeOnsetAt = np.Fault.Since
					nodeIssueTiming = IssueTimingFromConditionLTT(np.Fault.Since, n.CreationTimestamp.Time, "condition")
				}
				// Map each problem type to its own condition so issue_timing and
				// DurationSeconds reflect the right LTT:
				//   NotReady      → NodeReady condition
				//   *Pressure     → matching pressure condition
				//   Removal delayed → removal marker timestamp
				var targetCondType corev1.NodeConditionType
				switch np.Problem {
				case "NotReady":
					targetCondType = corev1.NodeReady
				case "MemoryPressure":
					targetCondType = corev1.NodeMemoryPressure
				case "DiskPressure":
					targetCondType = corev1.NodeDiskPressure
				case "PIDPressure":
					targetCondType = corev1.NodePIDPressure
				case "NetworkUnavailable":
					targetCondType = corev1.NodeNetworkUnavailable
				}
				if targetCondType != "" {
					for _, cond := range n.Status.Conditions {
						if cond.Type != targetCondType || cond.LastTransitionTime.IsZero() {
							continue
						}
						// Ready=False or pressure=True both mean the condition is active.
						if targetCondType == corev1.NodeReady && cond.Status == corev1.ConditionTrue {
							continue
						}
						if targetCondType != corev1.NodeReady && cond.Status != corev1.ConditionTrue {
							continue
						}
						nodeOnsetAt = cond.LastTransitionTime.Time
						nodeIssueTiming = IssueTimingFromConditionLTT(cond.LastTransitionTime.Time, n.CreationTimestamp.Time, "condition")
						break
					}
				}
				break
			}
			detection := Detection{
				Kind:              "Node",
				Name:              np.NodeName,
				Severity:          np.Severity,
				Action:            np.Action,
				Reason:            np.Problem,
				Message:           np.Reason,
				Age:               timeutil.FormatAgeShort(ageDur),
				AgeSeconds:        int64(ageDur.Seconds()),
				ResourceCreatedAt: nodeCreatedAt,
				IssueTiming:       nodeIssueTiming.IssueTiming,
				IssueTimingBasis:  nodeIssueTiming.Basis,
			}
			if np.Problem != "NotReady" {
				detection.Fingerprint = "node:" + np.Problem
			}
			// A namespace-filtered compose drops Node rows, so skip the Pod scan.
			if namespace == "" && np.Fault != nil && np.Fault.Accelerator {
				detection.AffectedRefs = acceleratorPodsByNode(cache, scope)[np.NodeName]
			}
			detection.ReviewedActions = np.ReviewedActions
			setDetectionOnset(&detection, now, nodeOnsetAt)
			problems = append(problems, detection)
		}
	}

	// PVC problems: stuck in Pending phase or Lost bound volume.
	if pvcLister := cache.PersistentVolumeClaims(); pvcLister != nil {
		var pvcs []*corev1.PersistentVolumeClaim
		if namespace != "" {
			pvcs, _ = pvcLister.PersistentVolumeClaims(namespace).List(labels.Everything())
		} else {
			pvcs, _ = pvcLister.List(labels.Everything())
		}
		for _, pvc := range pvcs {
			if det, ok := terminatingProblem("PersistentVolumeClaim", "", pvc, now); ok {
				problems = append(problems, det)
				continue
			}
			ageDur := now.Sub(pvc.CreationTimestamp.Time)
			if pvc.Status.Phase == corev1.ClaimLost {
				problems = append(problems, Detection{
					Kind:              "PersistentVolumeClaim",
					Namespace:         pvc.Namespace,
					Name:              pvc.Name,
					Severity:          "critical",
					Reason:            "Lost",
					Message:           "PVC has lost its bound volume",
					Action:            "The bound PersistentVolume is gone — restore it from backup or recreate the PVC (data may be unrecoverable).",
					Age:               timeutil.FormatAgeShort(ageDur),
					AgeSeconds:        int64(ageDur.Seconds()),
					ResourceCreatedAt: pvc.CreationTimestamp.Time,
					OnsetUnknown:      true,
					// IssueTiming omitted: Phase=Lost happened after the PVC existed, but
					// there is no condition LTT or event timestamp available at this
					// site. first_seen would show resource age, inconsistent with an
					// started_after_resource_was_healthy classification.
				})
				continue
			}
			if resize := pvcResizeProblem(pvc); resize.reason != "" {
				// Timing requires a real condition LTT — without one, Duration
				// falls back to resource age and first_seen would contradict the
				// label (same rule as the Lost/Failed sites). With one, run the
				// classifier like every other site: a resize error moments after
				// PVC creation is at-creation/gray, not a post-healthy regression.
				var resizeIssueTiming IssueTimingResult
				if !resize.lastTransitionTime.IsZero() {
					resizeIssueTiming = IssueTimingFromConditionLTT(resize.lastTransitionTime.Time, pvc.CreationTimestamp.Time, "condition")
				}
				detection := Detection{
					Kind:              "PersistentVolumeClaim",
					Namespace:         pvc.Namespace,
					Name:              pvc.Name,
					Severity:          resize.severity,
					Reason:            resize.reason,
					Message:           resize.message,
					Fingerprint:       "pvc:resize:" + resize.reason,
					Age:               timeutil.FormatAgeShort(ageDur),
					AgeSeconds:        int64(ageDur.Seconds()),
					ResourceCreatedAt: pvc.CreationTimestamp.Time,
					IssueTiming:       resizeIssueTiming.IssueTiming,
					IssueTimingBasis:  resizeIssueTiming.Basis,
				}
				setDetectionOnset(&detection, now, resize.lastTransitionTime.Time)
				problems = append(problems, detection)
			}
			if pvc.Status.Phase == corev1.ClaimPending {
				// A WaitForFirstConsumer PVC is Pending BY DESIGN until a pod that
				// mounts it is scheduled — dormant/scaled-to-zero/orphaned volumes
				// sit here forever and are not a fault. If a consumer is genuinely
				// stuck, that pod surfaces as unschedulable via the scheduling
				// source, so suppress the PVC row to avoid flagging every awaiting-
				// consumer volume.
				if pvcAwaitsFirstConsumer(cache, pvc) {
					continue
				}
				if ageDur > 5*time.Minute {
					message := "PVC is unbound — no volume has been provisioned"
					var cause, action string
					if failure, ok := pvcPendingFailures[pvc.Namespace+"/"+pvc.Name]; ok {
						message = failure.message
						cause = failure.cause
						action = failure.action
					}
					detection := Detection{
						Kind:              "PersistentVolumeClaim",
						Namespace:         pvc.Namespace,
						Name:              pvc.Name,
						Severity:          "high",
						Reason:            "Pending",
						Message:           message,
						Age:               timeutil.FormatAgeShort(ageDur),
						AgeSeconds:        int64(ageDur.Seconds()),
						ResourceCreatedAt: pvc.CreationTimestamp.Time,
						Cause:             cause,
						Action:            action,
						// Phase=Pending since creation means the PVC has never been bound —
						// present since creation (wrong StorageClass, missing or failing provisioner).
						IssueTiming:      "started_at_resource_creation",
						IssueTimingBasis: "phase",
					}
					setDetectionOnset(&detection, now, pvc.CreationTimestamp.Time)
					problems = append(problems, detection)
				}
			}
		}
	}

	if pvLister := cache.PersistentVolumes(); pvLister != nil && namespace == "" {
		pvs, _ := pvLister.List(labels.Everything())
		for _, pv := range pvs {
			if det, ok := terminatingProblem("PersistentVolume", "", pv, now); ok {
				problems = append(problems, det)
				continue
			}
			if pv.Status.Phase != corev1.VolumeFailed {
				continue
			}
			ageDur := now.Sub(pv.CreationTimestamp.Time)
			problems = append(problems, Detection{
				Kind:              "PersistentVolume",
				Name:              pv.Name,
				Severity:          "critical",
				Reason:            "Failed",
				Message:           pv.Status.Message,
				Action:            "Check the volume's status message and the storage backend / CSI driver events; replace the PV only after confirming the data and its reclaim policy.",
				Age:               timeutil.FormatAgeShort(ageDur),
				AgeSeconds:        int64(ageDur.Seconds()),
				ResourceCreatedAt: pv.CreationTimestamp.Time,
				OnsetUnknown:      true,
				// IssueTiming omitted: Phase=Failed happened after the PV existed, but
				// no condition LTT or event timestamp is available here; first_seen
				// would show resource age, contradicting started_after_resource_was_healthy.
			})
		}
	}

	// Job problems: a terminal failure condition, or a Job being deleted. Age
	// alone is not failure — a long-running active Job (training, migration, big
	// batch) with no failure evidence is in progress, not failed.
	if cache.Jobs() != nil {
		for _, job := range jobs {
			if det, ok := terminatingProblem("Job", "batch", job, now); ok {
				problems = append(problems, det)
				continue
			}
			ageDur := now.Sub(job.CreationTimestamp.Time)
			// A failed Job stays its OWN subject — deliberately NOT rolled up to a
			// CronJob owner. The Job's pods resolve their top owner to the CronJob
			// (skipping the Job), so stamping the CronJob here would move job_failed
			// off the Job and fold it away, leaving a failing Job's own detail page
			// with no Operational Issues. Keeping the Job as the subject preserves
			// that drill-down; standalone Jobs already fold with their pods (whose
			// top owner is the Job).
			if cond := failedJobCondition(job); cond != nil {
				reason := cond.Reason
				if reason == "" {
					reason = "Failed"
				}
				cause := ""
				if reason == batchv1.JobReasonPodFailurePolicy {
					if ruleName := podFailurePolicyRuleName(cond.Message); ruleName != "" {
						cause = fmt.Sprintf("Job failed because a Pod matched podFailurePolicy rule %q.", ruleName)
					}
				}
				detection := Detection{
					Kind:              "Job",
					Namespace:         job.Namespace,
					Name:              job.Name,
					Group:             "batch",
					Severity:          "critical",
					Reason:            reason,
					Message:           cond.Message,
					Cause:             cause,
					Age:               timeutil.FormatAgeShort(ageDur),
					AgeSeconds:        int64(ageDur.Seconds()),
					ResourceCreatedAt: job.CreationTimestamp.Time,
				}
				setDetectionOnset(&detection, now, cond.LastTransitionTime.Time)
				problems = append(problems, detection)
				continue
			}
			if cond := schedulingBlockedJobCondition(job, now); cond != nil {
				msg := cond.Message
				if cond.Reason != "" && msg != "" {
					msg = cond.Reason + ": " + msg
				} else if msg == "" {
					msg = cond.Reason
				}
				action := "Check the Job's scheduling.k8s.io/workload-name and scheduling.k8s.io/group-template-name annotations, spec.scheduling configuration, and any existing Workload or PodGroup ownership and structure."
				if cond.Reason == "SchedulingDependencyNotFound" {
					action = "Check the Job's scheduling.k8s.io/workload-name and scheduling.k8s.io/group-template-name annotations and ensure the referenced Workload and PodGroupTemplate exist (for delegated Jobs, check the parent controller such as JobSet or TrainJob)."
				}
				detection := Detection{
					Kind:              "Job",
					Namespace:         job.Namespace,
					Name:              job.Name,
					Group:             "batch",
					Severity:          "high",
					Reason:            "SchedulingBlocked",
					Fingerprint:       "job:scheduling-blocked",
					Message:           msg,
					Cause:             "The Job controller cannot create Pods because the Job's scheduling objects (Workload or PodGroup) are missing or invalid.",
					Action:            action,
					Age:               timeutil.FormatAgeShort(ageDur),
					AgeSeconds:        int64(ageDur.Seconds()),
					ResourceCreatedAt: job.CreationTimestamp.Time,
				}
				setDetectionOnset(&detection, now, cond.LastTransitionTime.Time)
				problems = append(problems, detection)
				continue
			}
		}
	}

	// Multi-replica Deployment sharing a single-node volume. ReadWriteOncePod
	// admits one pod, so the surplus replicas can't run: an active problem named
	// from spec. ReadWriteOnce limits the volume to one NODE, not one pod —
	// replicas on that node share it fine, and only a replica placed on another
	// node fails (Multi-Attach). From spec alone that is a risk, not a failure,
	// so it is info (posture, kept off the issues stream); the failure itself is
	// the pod's VolumeMultiAttach row, whose cause names this sharing.
	// StatefulSets are exempt (volumeClaimTemplates give each replica its own
	// PVC); DaemonSets are one-per-node by design.
	if depLister := cache.Deployments(); depLister != nil {
		var deps []*appsv1.Deployment
		if namespace != "" {
			deps, _ = depLister.Deployments(namespace).List(labels.Everything())
		} else {
			deps, _ = depLister.List(labels.Everything())
		}
		for _, d := range deps {
			if schedDesiredReplicas(d.Spec.Replicas) < 2 {
				continue
			}
			ageDur := now.Sub(d.CreationTimestamp.Time)
			for _, pvc := range sharedRWOVolumeConflicts(cache, d) {
				severity, reason, message := sharedRWOVolumeProblem(d, pvc)
				problems = append(problems, Detection{
					Kind:      "Deployment",
					Namespace: d.Namespace,
					Name:      d.Name,
					Group:     "apps",
					Severity:  severity,
					Reason:    reason,
					Message:   message,
					// One Deployment can share multiple distinct RWO PVCs; fingerprint
					// per PVC so each is its own row rather than collapsing into one.
					Fingerprint:       "pvc-rwo-multireplica:" + pvc.Name,
					Age:               timeutil.FormatAgeShort(ageDur),
					AgeSeconds:        int64(ageDur.Seconds()),
					ResourceCreatedAt: d.CreationTimestamp.Time,
					OnsetUnknown:      true,
				})
			}
		}
	}

	return problems
}

func detectServiceBackendProblems(cache *ResourceCache, svc *corev1.Service, pods []*corev1.Pod, now time.Time) []Detection {
	if svc.Spec.Type == corev1.ServiceTypeExternalName || len(svc.Spec.Selector) == 0 {
		return nil
	}
	ageDur := now.Sub(svc.CreationTimestamp.Time)
	selected := podsMatchingService(svc, pods)
	if len(selected) == 0 {
		severity := "warning"
		reason := SelectorMatchesNoPodsReason
		message := selectorMessage(svc.Spec.Selector)
		fingerprint := ""
		scan := scanBackingWorkloads(cache, svc)
		if scan.scaledToZero {
			reason = ScaledToZeroReason
			message = "selector matches a workload (Deployment/StatefulSet/Rollout) intentionally scaled to 0 replicas"
			fingerprint = ScaledToZeroFingerprint
		} else if selectorMatchesSucceededPod(svc, pods) {
			reason = SelectorMatchesOnlyCompletedPodsReason
			message = "selector matches finished Job pods, which are not routable endpoints"
		} else if len(scan.idleDaemonSets(cache, svc)) > 0 {
			reason = DaemonSetNoNodesReason
			message = "no node currently matches the DaemonSet that runs this Service's pods (node selector, affinity or taints), so it has no endpoints"
			fingerprint = DaemonSetNoNodesFingerprint
			if !health.ServiceExposedOutsideCluster(svc) {
				severity = "info"
			}
		} else {
			switch scan.outcome {
			case rolloutLookupConclusive:
				if !scan.active && cache != nil && !cache.KindCoversNamespace("daemonsets", svc.Namespace) {
					message += "; Radar can't read DaemonSets in this namespace, so a DaemonSet with no matching nodes may be the reason — check the backing workload directly"
				}
			case rolloutLookupForbidden:
				message += "; Radar doesn't have permission to list Argo Rollouts — if the backing workload is a Rollout scaled to 0 on purpose, this is expected"
			case rolloutLookupTransient:
				message += "; couldn't verify the backing workload yet (still loading) — re-check shortly"
			case rolloutLookupScopeUnverifiable:
				message += "; Radar can't read all workloads in this namespace, so scale-to-zero couldn't be confirmed — check the backing workload directly"
			case rolloutLookupRefUnresolved:
				message += "; a backing Argo Rollout delegates its pod template to a workload Radar couldn't resolve, so a scale-to-zero couldn't be confirmed - check the Rollout directly"
			}
		}
		return []Detection{serviceBackendDetection(svc, ageDur, severity, reason, message, fingerprint)}
	}

	ready := 0
	for _, pod := range selected {
		if isPodReadyForProblem(pod) {
			ready++
		}
	}
	var problems []Detection
	if ready == 0 && svc.Spec.PublishNotReadyAddresses {
		problems = append(problems, serviceBackendDetection(
			svc,
			ageDur,
			"info",
			fmt.Sprintf("0/%d selected pods ready", len(selected)),
			"no selected pod reports ready; this Service publishes endpoints regardless of readiness (publishNotReadyAddresses), so readiness alone doesn't stop routing",
			NoReadyEndpointsFingerprint,
		))
	} else if ready == 0 {
		zero, rolloutLookup := scaledToZeroBackingWorkload(cache, svc)
		if zero {
			return []Detection{serviceBackendDetection(
				svc,
				ageDur,
				"warning",
				ScaledToZeroReason,
				"selector matches a workload (Deployment/StatefulSet/Rollout) intentionally scaled to 0 replicas",
				ScaledToZeroFingerprint,
			)}
		}
		if rolloutLookup == rolloutLookupTransient {
			return []Detection{serviceBackendDetection(
				svc,
				ageDur,
				"warning",
				fmt.Sprintf("0/%d selected pods ready", len(selected)),
				"no ready endpoints; couldn't verify whether the backing workload is intentionally scaled to 0 (Rollout lookup failed) - re-check shortly",
				NoReadyEndpointsFingerprint,
			)}
		}
		if rolloutLookup == rolloutLookupScopeUnverifiable {
			return []Detection{serviceBackendDetection(
				svc,
				ageDur,
				"warning",
				fmt.Sprintf("0/%d selected pods ready", len(selected)),
				"no ready endpoints; Radar can't read all workloads in this namespace, so scale-to-zero couldn't be confirmed — check the backing workload directly",
				NoReadyEndpointsFingerprint,
			)}
		}
		det := serviceBackendDetection(
			svc,
			ageDur,
			"critical",
			fmt.Sprintf("0/%d selected pods ready", len(selected)),
			"",
			NoReadyEndpointsFingerprint,
		)
		if rolloutLookup == rolloutLookupForbidden {
			det.Message = "no ready endpoints; Radar doesn't have permission to list Argo Rollouts — if the backing workload is a Rollout scaled to 0 on purpose, this is expected"
		}
		// An unresolvable Rollout workloadRef can't confirm an intentional
		// scale-to-zero, but it must NOT soften a real zero-ready-pods outage: an
		// unrelated broken reference in the namespace would otherwise downgrade this
		// Service. Keep it critical and caveat it, as with a Rollout we can't list.
		if rolloutLookup == rolloutLookupRefUnresolved {
			det.Message = "no ready endpoints; couldn't check an Argo Rollout that delegates its pod template to a workload Radar couldn't resolve — if the backing workload is a Rollout scaled to 0 on purpose, this is expected"
		}
		problems = append(problems, det)
	}
	if missing := unresolvedNamedTargetPorts(svc, selected); len(missing) > 0 {
		problems = append(problems, serviceBackendDetection(
			svc,
			ageDur,
			"high",
			fmt.Sprintf("Unresolved named targetPort: %s", strings.Join(missing, ", ")),
			"No selected pod declares a container port with this name",
			"svc:unresolved-targetport",
		))
	}
	if backends := AnalyzeServiceBackends(cache, svc, selected); backends.Mismatched() {
		det := serviceBackendDetection(svc, ageDur, "warning", ServiceMixedBackendsReason, backends.Problem(svc.Name), ServiceMixedBackendsFingerprint)
		det.Cause = backends.Cause()
		det.Action = "If only one workload should receive traffic, narrow the Service selector to labels unique to its Pods. Compare live Pods with current templates. A mismatch alone cannot distinguish a rollout from labels added to live Pods."
		// The workload names and their ports come from the Pods, and from the
		// ReplicaSets behind them for a Deployment or Rollout.
		det.RequiredReads = []issuesapi.EvidenceRead{{Resource: "pods", Namespace: svc.Namespace, Verb: "list"}}
		if backends.ResolvedThroughReplicaSets {
			det.RequiredReads = append(det.RequiredReads, issuesapi.EvidenceRead{Group: "apps", Resource: "replicasets", Namespace: svc.Namespace, Verb: "list"})
		}
		det.Degraded = &issuesapi.DegradedFinding{
			Message: fmt.Sprintf("Service %s routes to pods of more than one %s", svc.Name, backends.Noun()),
			Cause:   fmt.Sprintf("The Service selector matches pods of more than one %s, so part of its traffic reaches pods that may not serve it.", backends.Noun()),
			Action:  det.Action,
		}
		problems = append(problems, det)
	}
	return problems
}

func serviceBackendDetection(svc *corev1.Service, age time.Duration, severity, reason, message, fingerprint string) Detection {
	return Detection{
		Kind:              "Service",
		Namespace:         svc.Namespace,
		Name:              svc.Name,
		Severity:          severity,
		Reason:            reason,
		Message:           message,
		Fingerprint:       fingerprint,
		Age:               timeutil.FormatAgeShort(age),
		AgeSeconds:        int64(age.Seconds()),
		ResourceCreatedAt: svc.CreationTimestamp.Time,
		OnsetUnknown:      true,
	}
}

type probeFailure struct {
	reason  string
	message string
	at      time.Time
}

type pvcPendingFailure struct {
	message string
	cause   string
	action  string
	at      time.Time
}

type podSpecificProblem struct {
	reason      string
	message     string
	fingerprint string
}

func activeProbeTargetProblem(pod *corev1.Pod, currentReason string) (podSpecificProblem, bool) {
	for _, c := range pod.Spec.Containers {
		if currentReason == readinessProbeFailedReason || podCurrentlyNotReady(pod) {
			if port, ok := missingNamedProbePort(c, c.ReadinessProbe); ok {
				return podSpecificProblem{
					reason:      readinessProbeInvalidReason,
					message:     fmt.Sprintf("readiness probe for container %q references named port %q, but the container declares no port with that name", c.Name, port),
					fingerprint: "probe:readiness:" + c.Name + ":" + port,
				}, true
			}
		}
		if currentReason == livenessProbeFailedReason || currentReason == crashLoopReason || currentReason == highRestartReason {
			if port, ok := missingNamedProbePort(c, c.LivenessProbe); ok {
				return podSpecificProblem{
					reason:      livenessProbeInvalidReason,
					message:     fmt.Sprintf("liveness probe for container %q references named port %q, but the container declares no port with that name", c.Name, port),
					fingerprint: "probe:liveness:" + c.Name + ":" + port,
				}, true
			}
		}
	}
	return podSpecificProblem{}, false
}

func podCurrentlyNotReady(pod *corev1.Pod) bool {
	if pod.Status.Phase != corev1.PodRunning {
		return false
	}
	for _, cond := range pod.Status.Conditions {
		if (cond.Type == corev1.PodReady || cond.Type == corev1.ContainersReady) && cond.Status == corev1.ConditionFalse {
			return true
		}
	}
	return false
}

func missingNamedProbePort(c corev1.Container, probe *corev1.Probe) (string, bool) {
	if probe == nil {
		return "", false
	}
	var port intstr.IntOrString
	switch {
	case probe.HTTPGet != nil:
		port = probe.HTTPGet.Port
	case probe.TCPSocket != nil:
		port = probe.TCPSocket.Port
	default:
		return "", false
	}
	if port.Type != intstr.String || port.StrVal == "" {
		return "", false
	}
	for _, declared := range c.Ports {
		if declared.Name == port.StrVal {
			return "", false
		}
	}
	return port.StrVal, true
}

// stalledInitContainerProblem reports an init container that has been running
// long enough to block the pod. skip names an init container already reported
// as a restart loop: each of its long attempts is part of that loop, not a
// separate stall.
func stalledInitContainerProblem(pod *corev1.Pod, now time.Time, skip string) (podSpecificProblem, bool) {
	if pod.Status.Phase != corev1.PodPending {
		return podSpecificProblem{}, false
	}
	for _, cs := range pod.Status.InitContainerStatuses {
		if cs.State.Running == nil || cs.State.Running.StartedAt.IsZero() || cs.Name == skip {
			continue
		}
		// A started native sidecar is meant to keep running and no longer
		// blocks the pod. One whose startup probe has not passed
		// (Started=false) still holds back the containers after it.
		if isNativeSidecarName(pod, cs.Name) && cs.Started != nil && *cs.Started {
			continue
		}
		if now.Sub(cs.State.Running.StartedAt.Time) < 5*time.Minute {
			continue
		}
		msg := fmt.Sprintf("init container %q has been running for %s and is blocking the pod from starting", cs.Name, timeutil.FormatAgeShort(now.Sub(cs.State.Running.StartedAt.Time)))
		if detail := initContainerSpecSummary(pod, cs.Name); detail != "" {
			msg += "; " + detail
		}
		return podSpecificProblem{
			reason:      initContainerStalledReason,
			message:     msg,
			fingerprint: "init-stalled:" + cs.Name,
		}, true
	}
	return podSpecificProblem{}, false
}

func initContainerSpecSummary(pod *corev1.Pod, name string) string {
	for _, c := range pod.Spec.InitContainers {
		if c.Name != name {
			continue
		}
		parts := make([]string, 0, 2)
		if c.Image != "" {
			parts = append(parts, "image "+c.Image)
		}
		if len(c.Command) > 0 {
			parts = append(parts, "command "+strings.Join(c.Command, " "))
		} else if len(c.Args) > 0 {
			parts = append(parts, "args "+strings.Join(c.Args, " "))
		}
		return strings.Join(parts, ", ")
	}
	return ""
}

func imagePullDiagnosis(reason, message string) (cause, action string) {
	if !isImagePullReason(reason) {
		return "", ""
	}
	ref := imageRefFromMessage(message)
	lower := strings.ToLower(message)

	switch {
	case reason == "InvalidImageName" || strings.Contains(lower, "invalid reference format"):
		return imageCause("Image reference is invalid", ref),
			"Fix the image reference in the pod spec; check registry, repository, tag, and digest syntax."
	case containsAny(lower, "unauthorized", "forbidden", "denied", "authentication required", "pull access denied") ||
		containsStatusCode(lower, "401") || containsStatusCode(lower, "403"):
		return imageCause("Not authorized to pull image", ref),
			"Check imagePullSecrets, the pod service account, registry permissions for this namespace, and whether the repository/tag exists."
	case containsAny(lower, "toomanyrequests", "too many requests", "rate limit"):
		return imageCause("Registry rate-limited", ref),
			"Use an authenticated pull secret, reduce pull frequency, or mirror/cache the image."
	case containsAny(lower, "no such host", "i/o timeout", "timeout", "connection refused", "dial tcp"):
		return imageCause("Registry unreachable", ref),
			"Check node egress, DNS, proxy/firewall rules, and the registry endpoint."
	case containsAny(lower, "not found", "manifest unknown", "no such image", "no such manifest"):
		return imageCause("Image not found", ref),
			"Verify the repository and tag, then update the image reference or publish the missing image."
	default:
		return "", ""
	}
}

func isImagePullReason(reason string) bool {
	switch reason {
	case "ImagePullBackOff", "ErrImagePull", "InvalidImageName", "ImageInspectError":
		return true
	default:
		return false
	}
}

func imageRefFromMessage(message string) string {
	const marker = `image "`
	start := strings.Index(message, marker)
	if start < 0 {
		return ""
	}
	rest := message[start+len(marker):]
	end := strings.Index(rest, `"`)
	if end < 0 {
		return ""
	}
	return rest[:end]
}

func imageCause(base, ref string) string {
	if ref == "" {
		return base
	}
	return base + ": " + ref
}

func containsAny(s string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

func containsStatusCode(s, code string) bool {
	for start := strings.Index(s, code); start >= 0; {
		end := start + len(code)
		beforeOK := start == 0 || !isASCIIAlnum(s[start-1])
		afterOK := end == len(s) || !isASCIIAlnum(s[end])
		if beforeOK && afterOK {
			return true
		}
		next := strings.Index(s[end:], code)
		if next < 0 {
			return false
		}
		start = end + next
	}
	return false
}

func isASCIIAlnum(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func latestPVCPendingFailures(cache *ResourceCache, namespace string) map[string]pvcPendingFailure {
	out := map[string]pvcPendingFailure{}
	if cache == nil || cache.Events() == nil {
		return out
	}
	events, _ := cache.FilterEvents(namespace, func(ev k8score.EventView) bool {
		return ev.Type() == corev1.EventTypeWarning && ev.InvolvedKind() == "PersistentVolumeClaim"
	})
	for _, e := range events {
		if e.Type != corev1.EventTypeWarning || e.InvolvedObject.Kind != "PersistentVolumeClaim" {
			continue
		}
		failure, ok := pvcPendingFailureFromEvent(e)
		if !ok {
			continue
		}
		if failure.at.IsZero() {
			continue
		}
		key := e.InvolvedObject.Namespace + "/" + e.InvolvedObject.Name
		if cur, exists := out[key]; exists && !failure.at.After(cur.at) {
			continue
		}
		out[key] = failure
	}
	return out
}

func pvcPendingFailureFromEvent(e *corev1.Event) (pvcPendingFailure, bool) {
	message := strings.TrimSpace(e.Message)
	if message == "" {
		message = e.Reason
	}
	f := pvcPendingFailure{message: message, at: eventLastTime(e)}
	switch e.Reason {
	case "ProvisioningFailed":
		f.cause = "Storage provisioner failed to create a volume."
		f.action = "Check the StorageClass/provisioner and CSI controller events or logs; fix the provisioner error, quota, credentials, or backend volume settings."
	case "FailedBinding":
		f.cause = "PVC could not bind to a PersistentVolume."
		f.action = "Check matching PersistentVolumes, StorageClass topology and volumeBindingMode, and any consuming pod scheduling constraints."
	default:
		return pvcPendingFailure{}, false
	}
	return f, true
}

// latestProbeFailures returns, per pod incarnation (probeFailureKey), the
// newest liveness or readiness probe failure inside probeFailureWindow, and
// the same newest failure per container and probe type (key + "/container/
// reason"; container is empty when the event carries no container fieldPath).
// Reducing within one incarnation keeps a predecessor's later-stamped event
// from displacing the current pod's.
func latestProbeFailures(cache *ResourceCache, namespace string, now time.Time) (map[string]probeFailure, map[string]probeFailure) {
	out := map[string]probeFailure{}
	byContainer := map[string]probeFailure{}
	if cache == nil || cache.Events() == nil {
		return out, byContainer
	}
	events, _ := cache.FilterEvents(namespace, func(ev k8score.EventView) bool {
		if ev.InvolvedKind() != "Pod" {
			return false
		}
		_, ok := classifyProbeFailureEvent(ev.Reason(), ev.Message())
		return ok
	})
	for _, e := range events {
		if e.InvolvedObject.Kind != "Pod" {
			continue
		}
		reason, ok := classifyProbeFailureEvent(e.Reason, e.Message)
		if !ok {
			continue
		}
		t := eventLastTime(e)
		if t.IsZero() || now.Sub(t) > probeFailureWindow {
			continue
		}
		key := probeFailureKey(e.InvolvedObject.Namespace, e.InvolvedObject.Name, e.InvolvedObject.UID)
		pf := probeFailure{reason: reason, message: strings.TrimSpace(e.Message), at: t}
		containerKey := key + "/" + eventContainerName(e.InvolvedObject.FieldPath) + "/" + reason
		if cur, exists := byContainer[containerKey]; !exists || t.After(cur.at) {
			byContainer[containerKey] = pf
		}
		if reason == startupProbeFailedReason {
			continue
		}
		if cur, exists := out[key]; exists && !t.After(cur.at) {
			continue
		}
		out[key] = pf
	}
	return out, byContainer
}

// eventContainerName extracts the container from a pod event's fieldPath
// ("spec.containers{app}" or "spec.initContainers{proxy}"); empty otherwise.
func eventContainerName(fieldPath string) string {
	for _, prefix := range []string{"spec.containers{", "spec.initContainers{"} {
		if rest, ok := strings.CutPrefix(fieldPath, prefix); ok {
			if name, ok := strings.CutSuffix(rest, "}"); ok {
				return name
			}
		}
	}
	return ""
}

func classifyProbeFailureEvent(reason, msg string) (string, bool) {
	if reason != "Unhealthy" {
		return "", false
	}
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "liveness probe failed"):
		return livenessProbeFailedReason, true
	case strings.Contains(lower, "readiness probe failed"):
		return readinessProbeFailedReason, true
	case strings.Contains(lower, "startup probe failed"):
		return startupProbeFailedReason, true
	default:
		return "", false
	}
}

func shouldUseProbeFailure(pod *corev1.Pod, currentReason, lastTerminatedReason, probeReason string, now time.Time) bool {
	switch probeReason {
	case readinessProbeFailedReason:
		return currentReason == readinessProbeFailedReason || health.PodHasReadinessProbeFailure(pod, now)
	case livenessProbeFailedReason:
		if lastTerminatedReason == "OOMKilled" {
			return false
		}
		switch currentReason {
		case "CrashLoopBackOff", "Error", "Failed", "Running", "Pending", "Unknown", "":
			return true
		}
		return false
	default:
		return false
	}
}

func terminatingProblem(kind, group string, obj metav1.Object, now time.Time) (Detection, bool) {
	if obj.GetDeletionTimestamp() == nil {
		return Detection{}, false
	}
	return terminatingProblemSince(kind, group, obj, now, obj.GetDeletionTimestamp().Time)
}

func terminatingProblemSince(kind, group string, obj metav1.Object, now, startedAt time.Time) (Detection, bool) {
	finalizers := obj.GetFinalizers()
	usesShortWarningWindow := group == "" &&
		(kind == "ConfigMap" || kind == "Secret") &&
		HasNonGarbageCollectionFinalizer(finalizers)
	warningAfter := terminatingWarningAfter
	if usesShortWarningWindow {
		warningAfter = configMapSecretTerminatingWarningAfter
	}
	duration := now.Sub(startedAt)
	if duration < warningAfter {
		return Detection{}, false
	}
	severity := "high"
	if usesShortWarningWindow && duration < terminatingWarningAfter {
		severity = "medium"
	} else if duration >= terminatingCriticalAfter {
		severity = "critical"
	}
	msg := "Resource is still present after deletion started"
	if len(finalizers) > 0 {
		msg = "Waiting on finalizers: " + strings.Join(finalizers, ", ")
	}
	// The stuck-termination issue began when deletion was requested — run the
	// classifier against the deletionTimestamp like any other timing site. A
	// resource deleted right after creation classifies at-creation; one that
	// existed for a real window before deletion classifies post-healthy. A
	// hardcoded post-healthy label would overstate the evidence for
	// create-then-delete churn.
	timingR := IssueTimingFromConditionLTT(startedAt, obj.GetCreationTimestamp().Time, "deletion")
	detection := Detection{
		Kind:              kind,
		Group:             group,
		Namespace:         obj.GetNamespace(),
		Name:              obj.GetName(),
		Severity:          severity,
		Reason:            "Terminating stuck",
		Action:            "Check for finalizers holding the object (metadata.finalizers) and whether their controller is running.",
		Message:           msg,
		Fingerprint:       "lifecycle:terminating",
		Age:               timeutil.FormatAgeShort(now.Sub(obj.GetCreationTimestamp().Time)),
		AgeSeconds:        int64(now.Sub(obj.GetCreationTimestamp().Time).Seconds()),
		ResourceCreatedAt: obj.GetCreationTimestamp().Time,
		IssueTiming:       timingR.IssueTiming,
		IssueTimingBasis:  timingR.Basis,
	}
	setDetectionOnset(&detection, now, startedAt)
	return detection, true
}

func HasNonGarbageCollectionFinalizer(finalizers []string) bool {
	for _, finalizer := range finalizers {
		// Garbage collection may legitimately wait for dependents to finish
		// terminating, so it keeps the generic grace period.
		if finalizer != metav1.FinalizerDeleteDependents && finalizer != metav1.FinalizerOrphanDependents {
			return true
		}
	}
	return false
}

func namespaceTerminatingProblem(ns *corev1.Namespace, now time.Time) (Detection, bool) {
	if ns == nil || ns.DeletionTimestamp == nil {
		return Detection{}, false
	}
	if ns.Status.Phase != "" && ns.Status.Phase != corev1.NamespaceTerminating {
		return Detection{}, false
	}
	det, ok := terminatingProblem("Namespace", "", ns, now)
	if !ok {
		return Detection{}, false
	}
	det.Reason = "Namespace terminating stuck"
	det.Fingerprint = "lifecycle:namespace-terminating"
	if msg := namespaceTerminationConditionMessage(ns); msg != "" {
		det.Message = msg
	}
	return det, true
}

func namespaceTerminationConditionMessage(ns *corev1.Namespace) string {
	var parts []string
	for _, cond := range ns.Status.Conditions {
		if cond.Status != corev1.ConditionTrue {
			continue
		}
		part := string(cond.Type)
		if cond.Reason != "" {
			part += ": " + cond.Reason
		}
		if cond.Message != "" {
			part += " - " + cond.Message
		}
		parts = append(parts, part)
		if len(parts) >= 3 {
			break
		}
	}
	return strings.Join(parts, "; ")
}

func pdbStructurallyBlocksEvictions(pdb *policyv1.PodDisruptionBudget) bool {
	return k8score.PodDisruptionBudgetEvictionState(pdb) == k8score.PDBEvictionBlocked
}

func pdbBlocksEvictionsMessage(pdb *policyv1.PodDisruptionBudget) string {
	return fmt.Sprintf("PDB selects %d healthy pod(s) and allows 0 voluntary disruptions; node drains and upgrades cannot evict these pods. Set maxUnavailable to at least 1, lower minAvailable, or scale the workload above the required healthy count.",
		pdb.Status.ExpectedPods)
}

const sharedRWOVolumeFix = "Use a ReadWriteMany volume, switch to a StatefulSet with volumeClaimTemplates (a volume per replica), or reduce to 1 replica."

// Stable reason literals for the multi-replica single-node-volume row; the
// issues category mapping keys on them.
const (
	SharedRWOVolumeReason  = "ReadWriteOnce volume shared across replicas"
	SharedRWOPVolumeReason = "ReadWriteOncePod volume shared across replicas"
)

// sharedRWOVolumeProblem words the multi-replica single-node-volume row:
// high for ReadWriteOncePod (one pod only), info for ReadWriteOnce (one node
// only, so it fails only when replicas land on different nodes).
func sharedRWOVolumeProblem(d *appsv1.Deployment, pvc *corev1.PersistentVolumeClaim) (severity, reason, message string) {
	replicas := schedDesiredReplicas(d.Spec.Replicas)
	if singleNodeAccessMode(pvc) == corev1.ReadWriteOncePod {
		return "high", SharedRWOPVolumeReason, fmt.Sprintf("Deployment wants %d replicas but mounts ReadWriteOncePod PVC %q, which only one pod at a time can use, so only one replica can run. %s",
			replicas, pvc.Name, sharedRWOVolumeFix)
	}
	return "info", SharedRWOVolumeReason, fmt.Sprintf("Deployment wants %d replicas that share ReadWriteOnce PVC %q. ReadWriteOnce lets only one node mount the volume: replicas on that node can share it, but a replica scheduled onto another node fails to attach (Multi-Attach). To spread replicas across nodes, use a ReadWriteMany volume or a StatefulSet with volumeClaimTemplates (a volume per replica).",
		replicas, pvc.Name)
}

// sharedRWOVolumeConflicts returns the PVCs the Deployment's pod template
// MOUNTS whose bound access modes permit only single-node attach
// (ReadWriteOnce / ReadWriteOncePod, no ReadWriteMany), sorted by name. Pending
// PVCs are skipped here because the binding/provisioning failure is the
// actionable blocker until a real volume can attach.
func sharedRWOVolumeConflicts(cache *ResourceCache, d *appsv1.Deployment) []*corev1.PersistentVolumeClaim {
	pvcl := cache.PersistentVolumeClaims()
	if pvcl == nil {
		return nil
	}
	spec := d.Spec.Template.Spec
	mounted := mountedVolumeNames(spec)
	var out []*corev1.PersistentVolumeClaim
	for _, v := range spec.Volumes {
		if v.PersistentVolumeClaim == nil || !mounted[v.Name] {
			continue
		}
		pvc, err := pvcl.PersistentVolumeClaims(d.Namespace).Get(v.PersistentVolumeClaim.ClaimName)
		if err != nil || pvc == nil {
			continue
		}
		if pvc.Status.Phase == corev1.ClaimBound && pvcSingleNodeAccessOnly(pvc) {
			out = append(out, pvc)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func rolloutRWOVolumeDetail(cache *ResourceCache, d *appsv1.Deployment) string {
	if d == nil || d.Spec.Strategy.Type == appsv1.RecreateDeploymentStrategyType {
		return ""
	}
	pvcs := sharedRWOVolumeConflicts(cache, d)
	if len(pvcs) == 0 {
		return ""
	}
	return fmt.Sprintf("This Deployment mounts ReadWriteOnce PVC %q and uses RollingUpdate; a surge pod can be blocked while the old pod still holds the volume. Use strategy: Recreate, a ReadWriteMany volume, or per-replica volumes.",
		pvcs[0].Name)
}

func mountedVolumeNames(spec corev1.PodSpec) map[string]bool {
	out := map[string]bool{}
	add := func(mounts []corev1.VolumeMount) {
		for _, mount := range mounts {
			out[mount.Name] = true
		}
	}
	for _, c := range spec.InitContainers {
		add(c.VolumeMounts)
	}
	for _, c := range spec.Containers {
		add(c.VolumeMounts)
	}
	for _, c := range spec.EphemeralContainers {
		add(c.VolumeMounts)
	}
	return out
}

// pvcSingleNodeAccessOnly reports whether a PVC's effective access modes permit
// attaching on only one node at a time (ReadWriteOnce / ReadWriteOncePod and NOT
// ReadWriteMany). Prefers the bound status modes; falls back to the requested
// spec modes. Empty/unknown modes → false (don't guess).
func pvcSingleNodeAccessOnly(pvc *corev1.PersistentVolumeClaim) bool {
	modes := pvc.Status.AccessModes
	if len(modes) == 0 {
		modes = pvc.Spec.AccessModes
	}
	restrictive := false
	for _, m := range modes {
		if m == corev1.ReadWriteMany {
			return false
		}
		if m == corev1.ReadWriteOnce || m == corev1.ReadWriteOncePod {
			restrictive = true
		}
	}
	return restrictive
}

type pvcResizeDetection struct {
	reason             string
	message            string
	severity           string
	lastTransitionTime metav1.Time
}

func pvcResizeProblem(pvc *corev1.PersistentVolumeClaim) pvcResizeDetection {
	for _, cond := range pvc.Status.Conditions {
		if cond.Status != corev1.ConditionTrue || !pvcErrorIsCurrent(pvc, cond) {
			continue
		}
		return pvcResizeDetection{
			reason:             string(cond.Type),
			message:            cond.Message,
			severity:           "critical",
			lastTransitionTime: cond.LastTransitionTime,
		}
	}
	return pvcResizeDetection{}
}

// pvcErrorIsCurrent reports whether cond is an error from the resize or class
// change the claim is in now. Kubernetes keeps these conditions after it moves
// on, so the claim's status decides. pvc-changes.ts applies the same rules to
// the claim's page, and testdata/pvc_changes.json holds the cases for both.
func pvcErrorIsCurrent(pvc *corev1.PersistentVolumeClaim, cond corev1.PersistentVolumeClaimCondition) bool {
	resizeStage := string(pvc.Status.AllocatedResourceStatuses[corev1.ResourceStorage])
	switch cond.Type {
	case corev1.PersistentVolumeClaimNodeResizeError:
		return !strings.HasPrefix(resizeStage, "ControllerResize") && !pvcDriverRefusesAgain(pvc)
	case corev1.PersistentVolumeClaimControllerResizeError:
		return !strings.HasPrefix(resizeStage, "NodeResize") || pvcDriverRefusesAgain(pvc)
	case corev1.PersistentVolumeClaimVolumeModifyVolumeError:
		change := pvc.Status.ModifyVolumeStatus
		if change == nil {
			return false
		}
		switch change.Status {
		case corev1.PersistentVolumeClaimModifyVolumePending:
			return false
		case corev1.PersistentVolumeClaimModifyVolumeInProgress:
			// InvalidArgument on this attempt would have made the status Infeasible.
			return cond.Reason != "InvalidArgument"
		case corev1.PersistentVolumeClaimModifyVolumeInfeasible:
			requested := pvc.Spec.VolumeAttributesClassName
			return requested != nil && *requested == change.TargetVolumeAttributesClassName
		}
		return true
	}
	return false
}

// pvcDriverRefusesAgain reports whether the driver now refuses a size that a
// node rejected. The resizer asks the driver again in that stage without
// changing it, and renews FileSystemResizePending each time the driver accepts.
// NodeResizeError can't be compared: the kubelet keeps the time of its first failure.
func pvcDriverRefusesAgain(pvc *corev1.PersistentVolumeClaim) bool {
	if pvc.Status.AllocatedResourceStatuses[corev1.ResourceStorage] != corev1.PersistentVolumeClaimNodeResizeInfeasible {
		return false
	}
	var accepted, refused time.Time
	for _, cond := range pvc.Status.Conditions {
		if cond.Status != corev1.ConditionTrue {
			continue
		}
		switch cond.Type {
		case corev1.PersistentVolumeClaimFileSystemResizePending:
			accepted = cond.LastTransitionTime.Time
		case corev1.PersistentVolumeClaimControllerResizeError:
			refused = cond.LastTransitionTime.Time
		}
	}
	return !accepted.IsZero() && refused.After(accepted)
}

// pvcAwaitsFirstConsumer reports whether a Pending PVC is bound to a
// WaitForFirstConsumer StorageClass — in which case Pending is the EXPECTED
// state until a consuming pod is scheduled, not a fault. Resolves the PVC's
// explicit StorageClass, falling back to the cluster default. Unknown SC →
// false (can't prove benign, so let the caller flag it).
func pvcAwaitsFirstConsumer(cache *ResourceCache, pvc *corev1.PersistentVolumeClaim) bool {
	scl := cache.StorageClasses()
	if scl == nil {
		return false
	}
	var sc *storagev1.StorageClass
	if name := pvc.Spec.StorageClassName; name != nil && *name != "" {
		sc, _ = scl.Get(*name)
	} else {
		all, _ := scl.List(labels.Everything())
		for _, c := range all {
			if c.Annotations["storageclass.kubernetes.io/is-default-class"] == "true" {
				sc = c
				break
			}
		}
	}
	return sc != nil && sc.VolumeBindingMode != nil && *sc.VolumeBindingMode == storagev1.VolumeBindingWaitForFirstConsumer
}

func daemonSetUnavailableIsByDesignUnschedulable(cache *ResourceCache, ds *appsv1.DaemonSet, podsByNamespace map[string][]*corev1.Pod) bool {
	byDesignTargets := map[string]bool{}
	for _, pod := range podsByNamespace[ds.Namespace] {
		_, ownerKind, ownerName := podOwnerKindName(cache, pod)
		if ownerKind != "DaemonSet" || ownerName != ds.Name {
			continue
		}
		if daemonSetPodIsAssignedButUnavailable(pod) {
			return false
		}
		cond := podScheduledCondition(pod)
		if cond == nil || cond.Status != corev1.ConditionFalse || cond.Reason != corev1.PodReasonUnschedulable {
			continue
		}
		_, reasons := parseSchedulerMessage(cond.Message)
		if len(reasons) == 0 || !allDaemonSetByDesignPlacementReasons(reasons) {
			return false
		}
		targetNode := daemonSetPodTargetNode(pod)
		if targetNode == "" {
			continue
		}
		byDesignTargets[targetNode] = true
	}
	return int32(len(byDesignTargets)) >= ds.Status.NumberUnavailable
}

// statefulSetRolloutWithinBudget reports whether a StatefulSet's shortfall is a
// RollingUpdate replacing one pod at a time. Unlike a Deployment there is no
// progress deadline to end a stuck rollout, so the caller lowers the row's
// severity rather than hiding it. The controller takes a pod down only when
// every other is available, and only allows more than one at a time behind a
// feature gate Radar cannot see, so the budget is one available replica short.
// Revisions also differ after a partitioned rollout finishes, so partitioned
// sets keep the critical row.
func statefulSetRolloutWithinBudget(ss *appsv1.StatefulSet, desired int32) bool {
	strategy := ss.Spec.UpdateStrategy
	if strategy.Type != "" && strategy.Type != appsv1.RollingUpdateStatefulSetStrategyType {
		return false
	}
	if strategy.RollingUpdate != nil && strategy.RollingUpdate.Partition != nil && *strategy.RollingUpdate.Partition > 0 {
		return false
	}
	return ss.Status.ObservedGeneration >= ss.Generation &&
		ss.Status.UpdateRevision != "" && ss.Status.CurrentRevision != ss.Status.UpdateRevision &&
		ss.Status.AvailableReplicas > 0 && desired-ss.Status.AvailableReplicas <= 1
}

// daemonSetRolloutWithinBudget reports whether a DaemonSet's unavailable nodes
// are a RollingUpdate within its maxUnavailable budget, resolved as the
// controller does: rounded up against the scheduled count, and 1 when neither
// surge nor unavailability is allowed. No progress deadline ends a stuck
// DaemonSet rollout, so the caller lowers the row's severity rather than hiding
// it. updatedNumberScheduled counts pods before they are available, so the last
// node's replacement turns the row critical again until it is up.
func daemonSetRolloutWithinBudget(ds *appsv1.DaemonSet) bool {
	if ds.Spec.UpdateStrategy.Type != appsv1.RollingUpdateDaemonSetStrategyType || ds.Spec.UpdateStrategy.RollingUpdate == nil {
		return false
	}
	desired := ds.Status.DesiredNumberScheduled
	if ds.Status.ObservedGeneration < ds.Generation || ds.Status.UpdatedNumberScheduled >= desired || ds.Status.NumberAvailable == 0 {
		return false
	}
	rolling := ds.Spec.UpdateStrategy.RollingUpdate
	maxUnavailable, err := intstr.GetScaledValueFromIntOrPercent(rolling.MaxUnavailable, int(desired), true)
	if err != nil {
		return false
	}
	maxSurge := 0
	if rolling.MaxSurge != nil {
		if maxSurge, err = intstr.GetScaledValueFromIntOrPercent(rolling.MaxSurge, int(desired), true); err != nil {
			return false
		}
	}
	if maxUnavailable == 0 && maxSurge == 0 {
		maxUnavailable = 1
	}
	return int(ds.Status.NumberUnavailable) <= maxUnavailable
}

func daemonSetPodIsAssignedButUnavailable(pod *corev1.Pod) bool {
	if pod == nil || pod.Spec.NodeName == "" {
		return false
	}
	for _, cond := range pod.Status.Conditions {
		if (cond.Type == corev1.PodReady || cond.Type == corev1.ContainersReady) && cond.Status == corev1.ConditionFalse {
			return true
		}
	}
	for _, status := range pod.Status.ContainerStatuses {
		if !status.Ready || status.State.Waiting != nil || status.State.Terminated != nil {
			return true
		}
	}
	return pod.Status.Phase == corev1.PodFailed
}

func daemonSetPodTargetNode(pod *corev1.Pod) string {
	if pod == nil {
		return ""
	}
	if pod.Spec.NodeName != "" {
		return pod.Spec.NodeName
	}
	if pod.Spec.Affinity == nil || pod.Spec.Affinity.NodeAffinity == nil {
		return ""
	}
	required := pod.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution
	if required == nil {
		return ""
	}
	for _, term := range required.NodeSelectorTerms {
		for _, field := range term.MatchFields {
			if field.Key == "metadata.name" && field.Operator == corev1.NodeSelectorOpIn && len(field.Values) == 1 {
				return field.Values[0]
			}
		}
	}
	return ""
}

func allDaemonSetByDesignPlacementReasons(reasons []SchedulingReason) bool {
	for _, reason := range reasons {
		switch reason.Class {
		case SchedNodeAffinitySelector:
			continue
		case SchedUntoleratedTaint:
			if reason.TaintKey != "" && !isNodeLifecycleTaint(reason.TaintKey) {
				continue
			}
		}
		return false
	}
	return len(reasons) > 0
}

func listPodsByNamespace(cache *ResourceCache, namespace string) map[string][]*corev1.Pod {
	out := make(map[string][]*corev1.Pod)
	if cache == nil || cache.Pods() == nil {
		return out
	}
	var pods []*corev1.Pod
	if namespace != "" {
		pods, _ = cache.Pods().Pods(namespace).List(labels.Everything())
	} else {
		pods, _ = cache.Pods().List(labels.Everything())
	}
	for _, pod := range pods {
		out[pod.Namespace] = append(out[pod.Namespace], pod)
	}
	return out
}

func podsMatchingService(svc *corev1.Service, pods []*corev1.Pod) []*corev1.Pod {
	if svc == nil || len(svc.Spec.Selector) == 0 {
		return nil
	}
	selector := labels.SelectorFromSet(labels.Set(svc.Spec.Selector))
	out := make([]*corev1.Pod, 0, len(pods))
	for _, pod := range pods {
		// Succeeded pods are never endpoints — Kubernetes excludes them from
		// EndpointSlices. A Service whose selector happens to overlap completed
		// Job pods (common when a chart shares app labels) must not be counted as
		// "0/N ready" because of those benign, finished pods. Failed pods are
		// deliberately kept: a Service backed only by Failed pods is a real
		// no-ready-endpoints outage, not a benign empty selector.
		if pod.Status.Phase == corev1.PodSucceeded {
			continue
		}
		if selector.Matches(labels.Set(pod.Labels)) {
			out = append(out, pod)
		}
	}
	return out
}

// selectorMatchesSucceededPod reports whether the Service's selector matches at
// least one Succeeded pod. Used only on the zero-live-endpoints branch to tell a
// genuinely-orphaned selector from one matching only completed Job pods, so the
// message stays accurate.
func selectorMatchesSucceededPod(svc *corev1.Service, pods []*corev1.Pod) bool {
	if svc == nil || len(svc.Spec.Selector) == 0 {
		return false
	}
	selector := labels.SelectorFromSet(labels.Set(svc.Spec.Selector))
	for _, pod := range pods {
		if pod.Status.Phase == corev1.PodSucceeded && selector.Matches(labels.Set(pod.Labels)) {
			return true
		}
	}
	return false
}

// rolloutLookupOutcome classifies how the scale-to-zero check ended when it
// found no intentionally-scaled-down backing workload. The observation "0/N
// selected pods ready" is certain either way; the outcome only qualifies
// whether an intentional scale-down could still be the benign explanation, and
// whether that gap will close on its own. Most values describe the Argo Rollout
// leg; rolloutLookupScopeUnverifiable covers the typed Deployment/StatefulSet
// leg when the cache can't authoritatively observe the namespace.
type rolloutLookupOutcome int

const (
	// rolloutLookupConclusive: the answer is certain. Either a matching workload
	// is active (replicas>0), which disproves intentional dormancy outright; or
	// the full scan ran to completion — every matching workload parked at 0, or
	// no matching workload at all (CRD absent, or present and readable) — with the
	// typed workload informers authoritatively covering the namespace.
	rolloutLookupConclusive rolloutLookupOutcome = iota
	// rolloutLookupTransient: the Rollout cache hasn't synced yet, or the
	// list failed for a non-RBAC reason. Self-heals by the next poll.
	rolloutLookupTransient
	// rolloutLookupForbidden: RBAC denies listing rollouts.argoproj.io.
	// Persistent — no future poll will ever answer.
	rolloutLookupForbidden
	// rolloutLookupScopeUnverifiable: the typed Deployment/StatefulSet informers
	// don't authoritatively cover the Service's namespace (namespace-scoped
	// RBAC), so their empty List is NOT proof the backing workload isn't
	// intentionally scaled to 0. Persistent for the session — the informer won't
	// start watching the namespace on a later poll — so a confident outage
	// critical here would be a scope artifact, not a verified break.
	rolloutLookupScopeUnverifiable
	// rolloutLookupRefUnresolved: a matching (or possibly-matching) Argo Rollout
	// delegates its pod template to a spec.workloadRef target Radar can't resolve
	// (an unsupported ref kind, a malformed ref, or a referenced workload it can't
	// read), so whether that Rollout is intentionally scaled to 0 is unknown.
	// Treated like scope-unverifiable: keep the non-downgraded row rather than
	// claim a confident outage.
	rolloutLookupRefUnresolved
)

// scaledToZeroBackingWorkload reports whether the Service's selector matches a
// workload (Deployment, StatefulSet, or Argo Rollout) that is intentionally
// scaled to 0 replicas. Such a Service has no endpoints by design (a disabled
// managed component, a dormant environment, a KEDA target idled to 0), which is
// a different - benign - state than a selector that matches nothing in the
// cluster. Only called on the rare zero-endpoint branch, so the per-Service
// workload scan is not a hot path.
//
// The gate is the workload's CURRENT replicas == 0, never a mere "can scale to
// 0" capability: a KEDA/Rollout target at replicas>0 with 0 ready pods is a real
// break and must stay critical. KEDA needs no special case here - it sets its
// target Deployment/Rollout's replicas to 0 when idle, which the checks below
// already see; minReplicaCount alone proves nothing about current state.
//
// The returned rolloutLookupOutcome is only meaningful when scaledZero=false:
// it tells the caller HOW the Argo Rollout part of the check ended, because
// the honest severity depends on whether the gap is about to close (transient
// - the next poll reads the synced cache) or never will (RBAC denies listing
// Rollouts on every poll).
// nestedNumberInt64 reads an integer field from an unstructured object, accepting
// both the int64 shape (k8s typed decode) and the float64 shape (plain JSON
// decode) that dynamic-informer objects can carry. A fractional float64 is not a
// valid integer and reports not-found.
func nestedNumberInt64(obj map[string]any, fields ...string) (int64, bool) {
	v, found, err := unstructured.NestedFieldNoCopy(obj, fields...)
	if err != nil || !found {
		return 0, false
	}
	switch n := v.(type) {
	case int64:
		return n, true
	case int32:
		return int64(n), true
	case int:
		return int64(n), true
	case float64:
		if n == float64(int64(n)) {
			return int64(n), true
		}
	}
	return 0, false
}

func scaledToZeroBackingWorkload(cache *ResourceCache, svc *corev1.Service) (scaledZero bool, outcome rolloutLookupOutcome) {
	scan := scanBackingWorkloads(cache, svc)
	return scan.scaledToZero, scan.outcome
}

type backingWorkloadScan struct {
	scaledToZero bool
	// active: a matching workload that wants pods was observed.
	active  bool
	outcome rolloutLookupOutcome
}

// idleDaemonSets returns the DaemonSets that explain a Service selecting no
// pods, or nil when the scan saw, or could not rule out, another workload.
// An unreadable Rollout list doesn't veto, as it doesn't for a Deployment at 0.
func (s backingWorkloadScan) idleDaemonSets(cache *ResourceCache, svc *corev1.Service) []*appsv1.DaemonSet {
	if cache == nil || s.scaledToZero || s.active || s.outcome == rolloutLookupScopeUnverifiable || s.outcome == rolloutLookupRefUnresolved {
		return nil
	}
	dsl, dl, sl := cache.DaemonSets(), cache.Deployments(), cache.StatefulSets()
	if dsl == nil || dl == nil || sl == nil {
		return nil
	}
	daemonSets, dsErr := dsl.DaemonSets(svc.Namespace).List(labels.Everything())
	deployments, dErr := dl.Deployments(svc.Namespace).List(labels.Everything())
	statefulSets, sErr := sl.StatefulSets(svc.Namespace).List(labels.Everything())
	if dsErr != nil || dErr != nil || sErr != nil {
		return nil
	}
	return health.IdleDaemonSetsForService(svc, daemonSets, deployments, statefulSets)
}

// ServiceIdleDaemonSets returns the DaemonSets that explain why a Service has no
// endpoints: no node matches them and nothing else could back the Service. It
// returns nil when the Service selects any pod or the reason can't be established.
func ServiceIdleDaemonSets(cache *ResourceCache, svc *corev1.Service) []*appsv1.DaemonSet {
	if cache == nil || svc == nil || len(svc.Spec.Selector) == 0 || svc.Spec.Type == corev1.ServiceTypeExternalName ||
		cache.Pods() == nil || !cache.KindCoversNamespace("pods", svc.Namespace) {
		return nil
	}
	pods, err := cache.Pods().Pods(svc.Namespace).List(labels.SelectorFromSet(svc.Spec.Selector))
	if err != nil || len(pods) > 0 {
		return nil
	}
	return scanBackingWorkloads(cache, svc).idleDaemonSets(cache, svc)
}

func scanBackingWorkloads(cache *ResourceCache, svc *corev1.Service) backingWorkloadScan {
	if cache == nil || len(svc.Spec.Selector) == 0 {
		return backingWorkloadScan{outcome: rolloutLookupConclusive}
	}
	// Scan EVERY matching workload, not just the first one parked at 0: a paused
	// workload must not mask an active sibling failing behind the same Service.
	// A workload we positively observe is trustworthy; an EMPTY typed List is only
	// authoritative when the informers cover this namespace (under namespace-scoped
	// RBAC it is indistinguishable from "not watched"), which gates the dormant and
	// no-match conclusions below.
	typedCovered := cache.KindCoversNamespace("deployments", svc.Namespace) &&
		cache.KindCoversNamespace("statefulsets", svc.Namespace)
	sel := labels.SelectorFromSet(labels.Set(svc.Spec.Selector))

	// Typed dormancy is tracked apart from Rollout dormancy: a found-dormant typed
	// workload is trusted as benign even when Rollouts can't be listed/synced
	// (preserving today's default-install reading), whereas a dormant verdict that
	// rests ONLY on the Rollout cache needs that cache to have finished syncing -
	// an incomplete Rollout scan could still be hiding an active sibling.
	var sawActive, sawDormantTyped, sawDormantRollout, sawUnknownMatching bool

	if dl := cache.Deployments(); dl != nil {
		deps, _ := dl.Deployments(svc.Namespace).List(labels.Everything())
		for _, d := range deps {
			if !sel.Matches(labels.Set(d.Spec.Template.Labels)) {
				continue
			}
			if typedReplicasZero(d.Spec.Replicas) {
				sawDormantTyped = true
			} else {
				sawActive = true
			}
		}
	}
	if sl := cache.StatefulSets(); sl != nil {
		stss, _ := sl.StatefulSets(svc.Namespace).List(labels.Everything())
		for _, s := range stss {
			if !sel.Matches(labels.Set(s.Spec.Template.Labels)) {
				continue
			}
			if typedReplicasZero(s.Spec.Replicas) {
				sawDormantTyped = true
			} else {
				sawActive = true
			}
		}
	}

	if dsl := cache.DaemonSets(); dsl != nil {
		dss, _ := dsl.DaemonSets(svc.Namespace).List(labels.Everything())
		for _, ds := range dss {
			if ds.Status.DesiredNumberScheduled > 0 && sel.Matches(labels.Set(ds.Spec.Template.Labels)) {
				sawActive = true
			}
		}
	}

	// Argo Rollouts are a Deployment-shaped CRD with their own spec.replicas, read
	// best-effort via the dynamic cache. A matching Rollout can be active (vetoes
	// dormancy), dormant, or unresolvable (a spec.workloadRef we can't follow -
	// unknown). The dynamic List is a cache read, so a background context suffices.
	conn := cache.connection()
	rolloutListOutcome := rolloutLookupConclusive
	rolloutList, err := cache.ListDynamicWithGroup(WithConnection(context.Background(), conn), "Rollout", svc.Namespace, "argoproj.io")
	switch {
	case err == nil:
		for _, r := range rolloutList {
			switch rolloutWorkloadMatch(cache, sel, r) {
			case rolloutMatchActive:
				sawActive = true
			case rolloutMatchDormant:
				sawDormantRollout = true
			case rolloutMatchUnknown:
				sawUnknownMatching = true
			}
		}
	case errors.Is(err, ErrDynamicNotReady) && cache.CustomResourcesPendingWith(conn.DynamicResourceCache()):
		rolloutListOutcome = rolloutLookupTransient
	case errors.Is(err, ErrUnknownDynamicKind) || errors.Is(err, ErrDynamicNotReady):
		// Absent CRD or dynamic support not wired = a clean no-match (Rollouts
		// genuinely aren't in play).
	case apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err):
		// RBAC denial is persistent - the SA lacks `list rollouts.argoproj.io`
		// (helm gates CRD groups behind rbac.crdGroups), so every future poll
		// fails identically.
		log.Printf("[detect] scale-to-zero Rollout lookup failed for Service %s/%s: %v", svc.Namespace, svc.Name, err)
		rolloutListOutcome = rolloutLookupForbidden
	default:
		log.Printf("[detect] scale-to-zero Rollout lookup failed for Service %s/%s: %v", svc.Namespace, svc.Name, err)
		rolloutListOutcome = rolloutLookupTransient
	}

	// Ordered evidence: an active workload we actually observed
	// disproves dormancy outright (a positive read is trustworthy regardless of
	// scope); otherwise an unresolvable matching Rollout keeps today's
	// non-downgraded row; otherwise an empty typed List is only authoritative when
	// the informers cover this namespace. A found-dormant typed workload is then
	// benign even if Rollouts are unreadable, but a Rollout-only dormant verdict
	// is trusted only from a complete (synced) Rollout scan.
	switch {
	case sawActive:
		return backingWorkloadScan{active: true, outcome: rolloutLookupConclusive}
	case sawUnknownMatching:
		return backingWorkloadScan{outcome: rolloutLookupRefUnresolved}
	case !typedCovered:
		return backingWorkloadScan{outcome: rolloutLookupScopeUnverifiable}
	case sawDormantTyped:
		return backingWorkloadScan{scaledToZero: true, outcome: rolloutLookupConclusive}
	case sawDormantRollout:
		if rolloutListOutcome == rolloutLookupConclusive && rolloutNamespaceSynced(conn, svc.Namespace) {
			return backingWorkloadScan{scaledToZero: true, outcome: rolloutLookupConclusive}
		}
		// An incomplete Rollout scan could be hiding an active sibling, so don't
		// harden into benign; stay transient (self-heals next poll).
		return backingWorkloadScan{outcome: rolloutLookupTransient}
	default:
		// No matching workload anywhere. A Rollout read we couldn't trust keeps its
		// outcome; an untrustworthy (not-yet-synced) empty read stays transient so
		// the caller keeps the warning framing until the next poll.
		if rolloutListOutcome != rolloutLookupConclusive {
			return backingWorkloadScan{outcome: rolloutListOutcome}
		}
		if !rolloutNamespaceSynced(conn, svc.Namespace) {
			return backingWorkloadScan{outcome: rolloutLookupTransient}
		}
		return backingWorkloadScan{outcome: rolloutLookupConclusive}
	}
}

// typedReplicasZero reports whether a typed workload is parked at 0. A nil
// Replicas pointer is Kubernetes' "unset", which defaults to 1 - an active
// workload, not a dormant one.
func typedReplicasZero(replicas *int32) bool {
	return replicas != nil && *replicas == 0
}

type rolloutMatch int

const (
	rolloutMatchNone rolloutMatch = iota
	rolloutMatchDormant
	rolloutMatchActive
	rolloutMatchUnknown
)

// rolloutWorkloadMatch classifies one Rollout against the Service selector. A
// spec.workloadRef Rollout carries no inline pod template, so its selector labels
// come from the referenced Deployment (resolved through the same resolver
// /api/workloads uses). A Rollout whose template or desired scale can't be read -
// an unsupported/malformed ref, or a referenced workload we can't observe -
// classifies as unknown, never as a confident dormant/active.
func rolloutWorkloadMatch(cache *ResourceCache, sel labels.Selector, r *unstructured.Unstructured) rolloutMatch {
	tmplLabels, ok := rolloutTemplateLabels(cache, r)
	if !ok {
		return rolloutMatchUnknown
	}
	if len(tmplLabels) == 0 || !sel.Matches(labels.Set(tmplLabels)) {
		return rolloutMatchNone
	}
	// Only now that the Rollout matches does its scale matter: a non-matching
	// workload with unreadable replicas is irrelevant, not uncertain.
	replicas, ok := rolloutDesiredReplicas(r)
	if !ok {
		return rolloutMatchUnknown
	}
	if replicas == 0 {
		return rolloutMatchDormant
	}
	return rolloutMatchActive
}

// rolloutTemplateLabels returns the pod-template labels that a Rollout's pods
// carry - inline, or from the Deployment named by spec.workloadRef. The second
// bool is false when the reference can't be resolved (unsupported/malformed ref,
// a non-Deployment target, or a referenced Deployment the cache can't read),
// which the caller treats as unknown. The referenced Deployment is read from the
// already-loaded typed cache, so this adds no API call or RBAC surface.
func rolloutTemplateLabels(cache *ResourceCache, r *unstructured.Unstructured) (map[string]string, bool) {
	// A present spec.workloadRef - even empty or partially populated - means the
	// Rollout delegates its pod template. It must resolve fully, or the Rollout is
	// unknown; never fall back to the (absent) inline template, which would make an
	// unresolved reference look like a non-match.
	if ref, hasRefField, _ := unstructured.NestedFieldNoCopy(r.Object, "spec", "workloadRef"); hasRefField && ref != nil {
		if _, _, ok := rollouts.WorkloadRef(r); !ok {
			return nil, false
		}
		target, err := rollouts.ResolveTemplateTarget(r)
		if err != nil {
			return nil, false
		}
		// Resolve only Deployment refs, cheaply, from the typed cache.
		if target.GVR.Group != "apps" || target.GVR.Resource != "deployments" {
			return nil, false
		}
		dl := cache.Deployments()
		if dl == nil {
			return nil, false
		}
		dep, err := dl.Deployments(r.GetNamespace()).Get(target.Name)
		if err != nil {
			return nil, false
		}
		return dep.Spec.Template.Labels, true
	}
	tmpl, _, _ := unstructured.NestedStringMap(r.Object, "spec", "template", "metadata", "labels")
	return tmpl, true
}

// rolloutDesiredReplicas reads a Rollout's desired replica count. An absent
// spec.replicas defaults to 1 (Argo's default), so a matching Rollout with no
// replicas field is active, not dormant. A present-but-unreadable value (a
// fractional or non-numeric shape) reports not-ok, which the caller treats as
// unknown.
func rolloutDesiredReplicas(r *unstructured.Unstructured) (int64, bool) {
	_, found, err := unstructured.NestedFieldNoCopy(r.Object, "spec", "replicas")
	if err != nil {
		return 0, false
	}
	if !found {
		return 1, true
	}
	// spec.replicas can arrive as int64 (k8s typed decode) OR float64 (plain JSON
	// decode) depending on how the object entered the cache, so read it tolerantly.
	return nestedNumberInt64(r.Object, "spec", "replicas")
}

// rolloutNamespaceSynced reports whether an empty/negative Rollout read for the
// namespace can be trusted. Only a cache we can positively see is NOT yet synced
// forces the caller to stay transient; when sync state is indeterminate (no
// discovery or dynamic cache wired) we trust the read rather than flap every
// no-match into "re-check shortly".
func rolloutNamespaceSynced(conn *Connection, namespace string) bool {
	disc := conn.Discovery()
	if disc == nil {
		return true
	}
	gvr, ok := disc.GetGVRWithGroup("Rollout", "argoproj.io")
	if !ok {
		return true
	}
	dc := conn.DynamicResourceCache()
	if dc == nil {
		return true
	}
	return dc.IsNamespaceSynced(gvr, namespace)
}

const (
	PodResizeInfeasibleReason = "PodResizeInfeasible"
	PodResizeErrorReason      = "PodResizeError"

	// Grace windows before surfacing failed in-place resize conditions.
	// Infeasible allows VPA / resize controllers that evict-and-recreate to act;
	// Error gives kubelet's retry loop a short window to clear transient runtime errors.
	podResizeInfeasibleGrace = time.Minute
	podResizeErrorGrace      = 2 * time.Minute
)

func podResizeProblems(cache *ResourceCache, pod *corev1.Pod, now time.Time) []Detection {
	if pod == nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
		return nil
	}
	active := ActivePodResizeConditions(pod)
	if len(active) == 0 {
		return nil
	}
	var out []Detection
	ageDur := now.Sub(pod.CreationTimestamp.Time)
	ownerGroup, ownerKind, ownerName := podOwnerKindName(cache, pod)
	for _, cond := range active {
		if cond.State != "infeasible" && cond.State != "error" {
			continue
		}
		grace := podResizeInfeasibleGrace
		if cond.State == "error" {
			grace = podResizeErrorGrace
		}
		if !cond.TransitionTime.IsZero() && now.Sub(cond.TransitionTime) < grace {
			continue
		}
		det := Detection{
			Kind:              "Pod",
			Namespace:         pod.Namespace,
			Name:              pod.Name,
			Severity:          "high",
			Age:               timeutil.FormatAgeShort(ageDur),
			AgeSeconds:        int64(ageDur.Seconds()),
			ResourceCreatedAt: pod.CreationTimestamp.Time,
			OwnerGroup:        ownerGroup,
			OwnerKind:         ownerKind,
			OwnerName:         ownerName,
		}
		msg := cond.Message
		if cond.State == "infeasible" {
			det.Reason = PodResizeInfeasibleReason
			det.Fingerprint = "pod:resize-infeasible"
			if msg == "" {
				msg = "In-place resource resize is infeasible on the current node"
				det.MessageSource = issuesapi.MessageSourceRadar
			}
			det.Message = msg
			det.Cause = "Kubelet rejected the requested in-place resource resize because the current node cannot satisfy the new requests, limits, or node resource policy."
			if ownerKind != "" {
				det.Action = "Adjust the workload template or VPA / resize automation to fit the node, or roll/recreate the Pod so the scheduler can place it on a node with enough capacity."
			} else {
				det.Action = "Lower the requested resize to fit the node, or recreate the Pod so the scheduler can place it on a node with enough capacity."
			}
		} else {
			det.Reason = PodResizeErrorReason
			det.Fingerprint = "pod:resize-error"
			if msg == "" {
				msg = "Kubelet encountered an error while applying the in-place resource resize"
				det.MessageSource = issuesapi.MessageSourceRadar
			}
			det.Message = msg
			det.Cause = "Kubelet failed while applying the allocated in-place resource resize in the container runtime (for example, a memory limit below current usage or a runtime constraint); kubelet will keep retrying."
			det.Action = "Check node kubelet logs and Pod events, raise the target limit if it is below current usage, or recreate the Pod if the runtime cannot apply the resize."
		}
		setDetectionOnset(&det, now, cond.TransitionTime)
		out = append(out, det)
	}
	return out
}

func isPodReadyForProblem(pod *corev1.Pod) bool {
	if pod == nil {
		return false
	}
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodReady {
			return cond.Status == corev1.ConditionTrue
		}
	}
	return false
}

func unresolvedNamedTargetPorts(svc *corev1.Service, pods []*corev1.Pod) []string {
	if svc == nil || len(pods) == 0 {
		return nil
	}
	declared := make(map[string]bool)
	for _, pod := range pods {
		for _, container := range pod.Spec.InitContainers {
			addNamedContainerPorts(declared, container.Ports)
		}
		for _, container := range pod.Spec.Containers {
			addNamedContainerPorts(declared, container.Ports)
		}
	}
	var missing []string
	seen := make(map[string]bool)
	for _, port := range svc.Spec.Ports {
		if port.TargetPort.Type != intstr.String || port.TargetPort.StrVal == "" {
			continue
		}
		name := port.TargetPort.StrVal
		if declared[name] || seen[name] {
			continue
		}
		seen[name] = true
		missing = append(missing, name)
	}
	return missing
}

func addNamedContainerPorts(dst map[string]bool, ports []corev1.ContainerPort) {
	for _, port := range ports {
		if port.Name != "" {
			dst[port.Name] = true
		}
	}
}

func selectorMessage(selector map[string]string) string {
	if len(selector) == 0 {
		return ""
	}
	parts := make([]string, 0, len(selector))
	for k, v := range selector {
		parts = append(parts, k+"="+v)
	}
	sort.Strings(parts)
	return "selector: " + strings.Join(parts, ", ")
}

func failedJobCondition(job *batchv1.Job) *batchv1.JobCondition {
	if job == nil {
		return nil
	}
	for i := range job.Status.Conditions {
		cond := &job.Status.Conditions[i]
		if cond.Type == batchv1.JobFailed && cond.Status == corev1.ConditionTrue {
			return cond
		}
	}
	return nil
}

const jobSchedulingDependencyGrace = time.Minute

func schedulingBlockedJobCondition(job *batchv1.Job, now time.Time) *batchv1.JobCondition {
	if job == nil || (job.Spec.Suspend != nil && *job.Spec.Suspend) || health.JobHasTerminalState(job) {
		return nil
	}
	var blocked *batchv1.JobCondition
	for i := range job.Status.Conditions {
		cond := &job.Status.Conditions[i]
		if cond.Type == health.JobConditionSchedulingBlocked && cond.Status == corev1.ConditionTrue {
			blocked = cond
		}
	}
	if blocked == nil {
		return nil
	}
	// Delegated Jobs (e.g. JobSet/TrainJob) can briefly see SchedulingDependencyNotFound
	// while the parent creates the Workload/PodGroupTemplate. Wait through a short grace
	// before raising an Issue; InvalidSchedulingObjects fires immediately.
	if blocked.Reason == "SchedulingDependencyNotFound" && !blocked.LastTransitionTime.IsZero() {
		elapsed := now.Sub(blocked.LastTransitionTime.Time)
		if elapsed >= 0 && elapsed < jobSchedulingDependencyGrace {
			return nil
		}
	}
	return blocked
}

func podFailurePolicyRuleName(message string) string {
	const marker = "matching FailJob rule at index "
	i := strings.Index(message, marker)
	if i < 0 {
		return ""
	}
	rest := message[i+len(marker):]
	j := 0
	for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
		j++
	}
	if j == 0 || !strings.HasPrefix(rest[j:], " (") {
		return ""
	}
	rest = rest[j+2:]
	end := strings.IndexByte(rest, ')')
	if end <= 0 {
		return ""
	}
	return rest[:end]
}

// deploymentBelowDesiredAvailable reports whether fewer pods are available than
// spec.replicas asks for. status.unavailableReplicas alone is not that signal:
// the controller computes it as the sum of every ReplicaSet's spec.replicas
// minus available, so a RollingUpdate's surge pod counts as unavailable while
// it starts even though every desired replica is still serving. A surge pod
// that never comes up surfaces on its own pod row and, past
// progressDeadlineSeconds, as a stuck rollout. Requiring both keeps a scale-up
// the controller has not yet observed (spec raised, status still from the
// previous generation) quiet until the controller reports the shortfall.
func deploymentBelowDesiredAvailable(dep *appsv1.Deployment) bool {
	return dep.Status.UnavailableReplicas > 0 && dep.Status.AvailableReplicas < schedDesiredReplicas(dep.Spec.Replicas)
}

// deploymentRolloutDipWithinBudget reports whether a shortfall below
// spec.replicas is a RollingUpdate taking pods down within its maxUnavailable
// budget. The controller sets Available=True exactly when available >=
// replicas - maxUnavailable, and keeps Progressing at ReplicaSetUpdated or
// NewReplicaSetCreated until the rollout completes; a pod lost after completion
// leaves the reason at NewReplicaSetAvailable, so steady-state capacity loss
// still reports. (FoundNewReplicaSet is only written when a progress deadline is
// first enabled, not by a rollout.) The guards keep a stale condition from
// vouching for the dip: a paused Deployment or one with no progress deadline
// never times out, a status older than the spec judged a different target, and
// progress last recorded longer ago than the deadline should already have timed
// out (a timestamp further ahead of this clock than ordinary skew can't vouch
// for anything either). Zero available is an outage even when the budget
// allows it.
func deploymentRolloutDipWithinBudget(dep *appsv1.Deployment, now time.Time) bool {
	deadline := dep.Spec.ProgressDeadlineSeconds
	if dep.Spec.Paused || deadline == nil || *deadline == math.MaxInt32 ||
		dep.Status.ObservedGeneration < dep.Generation || dep.Status.AvailableReplicas == 0 {
		return false
	}
	var available, progressing bool
	for _, cond := range dep.Status.Conditions {
		switch cond.Type {
		case appsv1.DeploymentAvailable:
			available = cond.Status == corev1.ConditionTrue
		case appsv1.DeploymentProgressing:
			sinceProgress := now.Sub(cond.LastUpdateTime.Time)
			progressing = cond.Status == corev1.ConditionTrue &&
				(cond.Reason == "ReplicaSetUpdated" || cond.Reason == "NewReplicaSetCreated") &&
				sinceProgress >= -onsetObservationMargin && sinceProgress <= time.Duration(*deadline)*time.Second
		}
	}
	return available && progressing
}

func deploymentReplicaFailure(dep *appsv1.Deployment) *appsv1.DeploymentCondition {
	if dep == nil {
		return nil
	}
	for i := range dep.Status.Conditions {
		cond := &dep.Status.Conditions[i]
		if cond.Type == appsv1.DeploymentReplicaFailure && cond.Status == corev1.ConditionTrue {
			return cond
		}
	}
	return nil
}

// deploymentNeverHealthySince reports when the Deployment's Available condition
// proves it was never healthy: Available=False with a lastTransitionTime still
// sitting at creation means it never once went True. This is flap-immune
// evidence — a condition that never transitioned can't have had its LTT reset —
// and outranks Progressing/ReplicaFailure timestamps, which re-trigger on
// retries. The 30s slop mirrors the classifier's condition-propagation slop.
func deploymentNeverHealthySince(dep *appsv1.Deployment) (time.Time, bool) {
	if dep == nil {
		return time.Time{}, false
	}
	for i := range dep.Status.Conditions {
		cond := &dep.Status.Conditions[i]
		if cond.Type == appsv1.DeploymentAvailable && cond.Status == corev1.ConditionFalse && !cond.LastTransitionTime.IsZero() {
			delta := cond.LastTransitionTime.Time.Sub(dep.CreationTimestamp.Time)
			if delta < 0 {
				return dep.CreationTimestamp.Time, true
			}
			if delta < 30*time.Second {
				return cond.LastTransitionTime.Time, true
			}
			return time.Time{}, false
		}
	}
	return time.Time{}, false
}

func deploymentProgressDeadlineExceeded(dep *appsv1.Deployment) *appsv1.DeploymentCondition {
	if dep == nil {
		return nil
	}
	for i := range dep.Status.Conditions {
		cond := &dep.Status.Conditions[i]
		if cond.Type == appsv1.DeploymentProgressing && cond.Status == corev1.ConditionFalse && cond.Reason == "ProgressDeadlineExceeded" {
			return cond
		}
	}
	return nil
}

// DetectCAPIProblems scans Cluster API resources for problems.
// Checks both status.phase and the rich condition system (Ready, InfrastructureReady,
// ControlPlaneReady, BootstrapReady, NodeHealthy, TopologyReconciled).
// Returns nil if CAPI is not installed in the cluster.

// IsImagePullReason reports whether a container waiting reason marks an
// image-pull failure. Exported so consumers outside this package share the one
// reason list instead of carrying drifting copies.
func IsImagePullReason(reason string) bool { return isImagePullReason(reason) }
