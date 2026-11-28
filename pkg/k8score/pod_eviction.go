package k8score

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

// PodEvictionRefusalCode names why single-Pod eviction v1 refuses a Pod before dispatch.
type PodEvictionRefusalCode string

const (
	PodEvictionRefusalNone        PodEvictionRefusalCode = ""
	PodEvictionRefusalTerminal    PodEvictionRefusalCode = "terminal"
	PodEvictionRefusalMirror      PodEvictionRefusalCode = "mirror"
	PodEvictionRefusalTerminating PodEvictionRefusalCode = "terminating"
	PodEvictionRefusalUnmanaged   PodEvictionRefusalCode = "unmanaged"
	PodEvictionRefusalLocalData   PodEvictionRefusalCode = "local_data"
)

// PodEvictionOutcome classifies the single-attempt policy/v1 eviction response.
type PodEvictionOutcome string

const (
	// PodEvictionAccepted means the Eviction API accepted the request. Pod
	// termination and controller replacement readiness happen asynchronously.
	PodEvictionAccepted           PodEvictionOutcome = "accepted"
	PodEvictionBlockedByPDB       PodEvictionOutcome = "pdb_denied"
	PodEvictionThrottled          PodEvictionOutcome = "throttled"
	PodEvictionNotFound           PodEvictionOutcome = "not_found"
	PodEvictionPreconditionFailed PodEvictionOutcome = "precondition_failed"
	PodEvictionPermissionDenied   PodEvictionOutcome = "permission_denied"
	PodEvictionRejected           PodEvictionOutcome = "rejected"
	PodEvictionUnknownOutcome     PodEvictionOutcome = "unknown_outcome"
)

var (
	ErrInvalidPodEviction            = errors.New("invalid pod eviction request")
	ErrPodEvictionUIDRequired        = errors.New("pod UID precondition is required for single-pod eviction")
	ErrPodEvictionPDBDenied          = errors.New("pod eviction denied by PodDisruptionBudget")
	ErrPodEvictionThrottled          = errors.New("pod eviction throttled by the Kubernetes API server")
	ErrPodEvictionNotFound           = errors.New("pod no longer exists")
	ErrPodEvictionPreconditionFailed = errors.New("pod precondition failed")
	ErrPodEvictionPermissionDenied   = errors.New("permission denied to evict pod")
	ErrPodEvictionRejected           = errors.New("pod eviction rejected by the Kubernetes API server")
	ErrPodEvictionUnknownOutcome     = errors.New("pod eviction outcome is unknown")
)

// PodEvictionController identifies the Pod's managing controller for review visibility.
type PodEvictionController struct {
	APIVersion string    `json:"apiVersion,omitempty"`
	Kind       string    `json:"kind"`
	Name       string    `json:"name"`
	UID        types.UID `json:"uid,omitempty"`
}

// PodEvictionAssessment is the read-only safety and disruption assessment for
// evicting a single Pod in v1.
type PodEvictionAssessment struct {
	Namespace           string                 `json:"namespace"`
	Name                string                 `json:"name"`
	UID                 types.UID              `json:"uid"`
	ResourceVersion     string                 `json:"resourceVersion,omitempty"`
	NodeName            string                 `json:"nodeName,omitempty"`
	Phase               corev1.PodPhase        `json:"phase,omitempty"`
	Allowed             bool                   `json:"allowed"`
	RefusalCode         PodEvictionRefusalCode `json:"refusalCode,omitempty"`
	Reason              string                 `json:"reason"`
	Controller          *PodEvictionController `json:"controller,omitempty"`
	RecreatedOnSameNode bool                   `json:"recreatedOnSameNode,omitempty"`
	HasLocalStorage     bool                   `json:"hasLocalStorage"`
	Terminating         bool                   `json:"terminating"`
	BypassesPDB         bool                   `json:"bypassesPDB,omitempty"`
	PDBChecked          bool                   `json:"pdbChecked"`
	MatchingPDBs        []string               `json:"matchingPDBs,omitempty"`
	PDBMayBlock         bool                   `json:"pdbMayBlock,omitempty"`
	BlockingPDB         string                 `json:"blockingPDB,omitempty"`
	PDBReason           string                 `json:"pdbReason,omitempty"`
}

// PodEvictionPlan is the read-only cluster preview for evicting a single Pod.
type PodEvictionPlan struct {
	PodEvictionAssessment
	PDBsEvaluated bool   `json:"pdbsEvaluated"`
	PDBError      string `json:"pdbError,omitempty"`
}

// PodEvictionRequest configures one single-attempt policy/v1 Pod eviction.
type PodEvictionRequest struct {
	Namespace          string
	Name               string
	UID                types.UID
	ResourceVersion    string
	GracePeriodSeconds *int64
	DryRun             bool
}

// PodEvictionResult records the classified outcome of one eviction attempt.
type PodEvictionResult struct {
	Namespace         string             `json:"namespace"`
	Name              string             `json:"name"`
	UID               types.UID          `json:"uid"`
	DryRun            bool               `json:"dryRun,omitempty"`
	Accepted          bool               `json:"accepted"`
	Outcome           PodEvictionOutcome `json:"outcome"`
	RetryAfterSeconds int32              `json:"retryAfterSeconds,omitempty"`
}

// AssessPodEviction applies single-Pod v1 safety checks and PDB visibility.
// Unlike node drain, a single DaemonSet Pod is allowed so the DaemonSet
// controller can recreate it on the same node, while unmanaged, mirror,
// terminating, terminal, and emptyDir Pods are unconditionally refused.
func AssessPodEviction(pod corev1.Pod, pdbs []policyv1.PodDisruptionBudget) PodEvictionAssessment {
	assessment := PodEvictionAssessment{
		Namespace:       pod.Namespace,
		Name:            pod.Name,
		UID:             pod.UID,
		ResourceVersion: pod.ResourceVersion,
		NodeName:        pod.Spec.NodeName,
		Phase:           pod.Status.Phase,
		HasLocalStorage: hasLocalStorage(pod),
		Terminating:     isTerminatingPod(pod),
	}

	controller := metav1.GetControllerOf(&pod)
	if controller != nil {
		assessment.Controller = &PodEvictionController{
			APIVersion: controller.APIVersion,
			Kind:       controller.Kind,
			Name:       controller.Name,
			UID:        controller.UID,
		}
	}

	refuse := func(code PodEvictionRefusalCode, reason string) PodEvictionAssessment {
		assessment.Allowed = false
		assessment.RefusalCode = code
		assessment.Reason = reason
		return assessment
	}

	if isTerminalPod(pod) {
		return refuse(PodEvictionRefusalTerminal, fmt.Sprintf("pod is %s; nothing to evict", string(pod.Status.Phase)))
	}
	if isMirrorPod(pod) {
		return refuse(PodEvictionRefusalMirror, "static (mirror) pod managed by the kubelet; cannot be evicted")
	}
	if assessment.Terminating {
		return refuse(PodEvictionRefusalTerminating, "pod is already terminating")
	}
	if controller == nil {
		return refuse(PodEvictionRefusalUnmanaged, "pod is not managed by a controller and would not be recreated after eviction")
	}
	if assessment.HasLocalStorage {
		return refuse(PodEvictionRefusalLocalData, "pod uses emptyDir local storage whose data would be lost on eviction")
	}

	assessment.Allowed = true
	if controller.Kind == "DaemonSet" {
		assessment.RecreatedOnSameNode = true
		if pod.Spec.NodeName != "" {
			assessment.Reason = fmt.Sprintf("managed by DaemonSet %s; the DaemonSet controller will recreate a replacement pod on node %s", controller.Name, pod.Spec.NodeName)
		} else {
			assessment.Reason = fmt.Sprintf("managed by DaemonSet %s; the DaemonSet controller will recreate a replacement pod on its node", controller.Name)
		}
	} else {
		assessment.Reason = fmt.Sprintf("managed by %s %s; eviction asks Kubernetes to terminate this pod so its controller can create a replacement", controller.Kind, controller.Name)
	}

	if bypassesPDB(pod) {
		assessment.BypassesPDB = true
		return assessment
	}

	if pdbs != nil {
		assessment.PDBChecked = true
		matched := matchingPDBs(pod, pdbs)
		if len(matched) > 0 {
			names := make([]string, 0, len(matched))
			for _, p := range matched {
				names = append(names, p.Namespace+"/"+p.Name)
			}
			sort.Strings(names)
			assessment.MatchingPDBs = names
		}
		if name, reason, blocked := pdbBlocking(pod, pdbs); blocked {
			assessment.PDBMayBlock = true
			assessment.BlockingPDB = name
			assessment.PDBReason = reason
		}
	}

	return assessment
}

// PlanPodEviction reads the live Pod and, when relevant, the namespace's
// PodDisruptionBudgets using only the supplied client. A PDB list error leaves
// PDBsEvaluated=false and PDBError populated instead of failing the preview.
func PlanPodEviction(ctx context.Context, client kubernetes.Interface, namespace, name string) (*PodEvictionPlan, error) {
	if client == nil {
		return nil, fmt.Errorf("%w: kubernetes client must not be nil", ErrInvalidPodEviction)
	}
	if strings.TrimSpace(namespace) == "" || strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("%w: namespace and pod name are required", ErrInvalidPodEviction)
	}

	pod, err := client.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}

	assessment := AssessPodEviction(*pod, nil)
	plan := &PodEvictionPlan{
		PodEvictionAssessment: assessment,
		PDBsEvaluated:         false,
	}
	if !assessment.Allowed || assessment.BypassesPDB {
		return plan, nil
	}

	pdbList, err := client.PolicyV1().PodDisruptionBudgets(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		plan.PDBError = fmt.Sprintf("list PodDisruptionBudgets in %s: %v", namespace, err)
		return plan, nil
	}
	pdbs := pdbList.Items
	if pdbs == nil {
		pdbs = []policyv1.PodDisruptionBudget{}
	}
	plan.PodEvictionAssessment = AssessPodEviction(*pod, pdbs)
	plan.PDBsEvaluated = true
	return plan, nil
}

// buildPodEvictionRequest constructs a policy/v1 Eviction request. Both
// DrainNode and single-Pod reviewed eviction share this builder.
func buildPodEvictionRequest(namespace, name string, uid types.UID, resourceVersion string, gracePeriod *int64, dryRun bool) *policyv1.Eviction {
	eviction := &policyv1.Eviction{
		TypeMeta: metav1.TypeMeta{
			APIVersion: policyv1.SchemeGroupVersion.String(),
			Kind:       "Eviction",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
	}

	var deleteOpts *metav1.DeleteOptions
	ensureOpts := func() *metav1.DeleteOptions {
		if deleteOpts == nil {
			deleteOpts = &metav1.DeleteOptions{}
		}
		return deleteOpts
	}
	if gracePeriod != nil {
		gp := *gracePeriod
		ensureOpts().GracePeriodSeconds = &gp
	}
	if uid != "" || resourceVersion != "" {
		pre := &metav1.Preconditions{}
		if uid != "" {
			u := uid
			pre.UID = &u
		}
		if resourceVersion != "" {
			rv := resourceVersion
			pre.ResourceVersion = &rv
		}
		ensureOpts().Preconditions = pre
	}
	if dryRun {
		ensureOpts().DryRun = []string{metav1.DryRunAll}
	}
	eviction.DeleteOptions = deleteOpts
	return eviction
}

func dispatchPodEviction(ctx context.Context, client kubernetes.Interface, eviction *policyv1.Eviction) error {
	return client.PolicyV1().Evictions(eviction.Namespace).Evict(ctx, eviction)
}

// EvictPodOnce submits a single policy/v1 eviction request bound to the
// mandatory Pod UID precondition using only the supplied client. It never falls
// back to DELETE and never retries, preserving distinct error classifications
// for PDB denial, API throttling, missing Pod, UID precondition mismatch,
// caller permission denial, explicit rejection, and unknown transport outcome.
func EvictPodOnce(ctx context.Context, client kubernetes.Interface, req PodEvictionRequest) (*PodEvictionResult, error) {
	if client == nil {
		return nil, fmt.Errorf("%w: kubernetes client must not be nil", ErrInvalidPodEviction)
	}
	if strings.TrimSpace(req.Namespace) == "" || strings.TrimSpace(req.Name) == "" {
		return nil, fmt.Errorf("%w: namespace and pod name are required", ErrInvalidPodEviction)
	}
	if strings.TrimSpace(string(req.UID)) == "" {
		return nil, ErrPodEvictionUIDRequired
	}
	if req.GracePeriodSeconds != nil && *req.GracePeriodSeconds < 0 {
		return nil, fmt.Errorf("%w: gracePeriodSeconds must be non-negative", ErrInvalidPodEviction)
	}

	eviction := buildPodEvictionRequest(req.Namespace, req.Name, req.UID, req.ResourceVersion, req.GracePeriodSeconds, req.DryRun)
	err := dispatchPodEviction(ctx, client, eviction)
	if err == nil {
		return &PodEvictionResult{
			Namespace: req.Namespace,
			Name:      req.Name,
			UID:       req.UID,
			DryRun:    req.DryRun,
			Accepted:  true,
			Outcome:   PodEvictionAccepted,
		}, nil
	}

	return classifyPodEvictionError(req, err)
}

func classifyPodEvictionError(req PodEvictionRequest, err error) (*PodEvictionResult, error) {
	res := &PodEvictionResult{
		Namespace: req.Namespace,
		Name:      req.Name,
		UID:       req.UID,
		DryRun:    req.DryRun,
		Accepted:  false,
	}

	var apiStatus apierrors.APIStatus
	hasAPIStatus := errors.As(err, &apiStatus)
	if hasAPIStatus {
		if details := apiStatus.Status().Details; details != nil && details.RetryAfterSeconds > 0 {
			res.RetryAfterSeconds = details.RetryAfterSeconds
		}
	}

	switch {
	case apierrors.IsNotFound(err):
		res.Outcome = PodEvictionNotFound
		return res, fmt.Errorf("%w: %w", ErrPodEvictionNotFound, err)

	case apierrors.IsConflict(err):
		res.Outcome = PodEvictionPreconditionFailed
		return res, fmt.Errorf("%w: %w", ErrPodEvictionPreconditionFailed, err)

	case apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err):
		res.Outcome = PodEvictionPermissionDenied
		return res, fmt.Errorf("%w: %w", ErrPodEvictionPermissionDenied, err)

	case isPDBDisruptionError(err, hasAPIStatus, apiStatus):
		res.Outcome = PodEvictionBlockedByPDB
		return res, fmt.Errorf("%w: %w", ErrPodEvictionPDBDenied, err)

	case apierrors.IsTooManyRequests(err):
		res.Outcome = PodEvictionThrottled
		return res, fmt.Errorf("%w: %w", ErrPodEvictionThrottled, err)

	case apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err) || apierrors.IsServiceUnavailable(err):
		res.Outcome = PodEvictionUnknownOutcome
		return res, fmt.Errorf("%w: %w", ErrPodEvictionUnknownOutcome, err)

	case apierrors.IsBadRequest(err) || apierrors.IsInvalid(err) || apierrors.IsMethodNotSupported(err):
		res.Outcome = PodEvictionRejected
		return res, fmt.Errorf("%w: %w", ErrPodEvictionRejected, err)

	case hasAPIStatus && apiStatus.Status().Code >= 400 && apiStatus.Status().Code < 500:
		res.Outcome = PodEvictionRejected
		return res, fmt.Errorf("%w: %w", ErrPodEvictionRejected, err)

	default:
		// Transport failures, timeouts, EOFs, cancellations, or ambiguous 5xx
		// responses do not prove whether Kubernetes admitted the eviction.
		res.Outcome = PodEvictionUnknownOutcome
		return res, fmt.Errorf("%w: %w", ErrPodEvictionUnknownOutcome, err)
	}
}

func isPDBDisruptionError(err error, hasAPIStatus bool, apiStatus apierrors.APIStatus) bool {
	if hasAPIStatus {
		st := apiStatus.Status()
		if st.Details != nil {
			for _, cause := range st.Details.Causes {
				if cause.Type == "DisruptionBudget" {
					return true
				}
			}
		}
		lower := strings.ToLower(st.Message)
		if strings.Contains(lower, "disruption budget") || strings.Contains(lower, "poddisruptionbudget") {
			return true
		}
	}
	if apierrors.IsTooManyRequests(err) {
		lower := strings.ToLower(err.Error())
		if strings.Contains(lower, "disruption budget") || strings.Contains(lower, "poddisruptionbudget") {
			return true
		}
	}
	return false
}
