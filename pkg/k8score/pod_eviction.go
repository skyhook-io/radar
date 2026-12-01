package k8score

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// PodEvictionRefusalCode names why single-Pod eviction refuses a Pod before dispatch.
type PodEvictionRefusalCode string

const (
	PodEvictionRefusalNone        PodEvictionRefusalCode = ""
	PodEvictionRefusalTerminal    PodEvictionRefusalCode = "terminal"
	PodEvictionRefusalMirror      PodEvictionRefusalCode = "mirror"
	PodEvictionRefusalTerminating PodEvictionRefusalCode = "terminating"
	PodEvictionRefusalUnmanaged   PodEvictionRefusalCode = "unmanaged"
	PodEvictionRefusalLocalData   PodEvictionRefusalCode = "local_data"
)

var (
	ErrInvalidPodEviction     = errors.New("invalid pod eviction request")
	ErrPodEvictionUIDRequired = errors.New("pod UID precondition is required for single-pod eviction")
	ErrPodEvictionPDBDenied   = errors.New("pod eviction denied by PodDisruptionBudget")
)

// PodEvictionController identifies the Pod's managing controller for review visibility.
type PodEvictionController struct {
	APIVersion string    `json:"apiVersion,omitempty"`
	Kind       string    `json:"kind"`
	Name       string    `json:"name"`
	UID        types.UID `json:"uid,omitempty"`
}

// PodEvictionAssessment is the read-only safety and disruption preview for
// evicting a single Pod.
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
	BypassesPDB         bool                   `json:"bypassesPDB,omitempty"`
	PDBChecked          bool                   `json:"pdbChecked"`
	MatchingPDBs        []string               `json:"matchingPDBs,omitempty"`
	PDBMayBlock         bool                   `json:"pdbMayBlock,omitempty"`
	BlockingPDB         string                 `json:"blockingPDB,omitempty"`
	PDBReason           string                 `json:"pdbReason,omitempty"`
}

// PodEvictionRequest configures one single-attempt policy/v1 Pod eviction.
// UID is mandatory and always sent in DeleteOptions.Preconditions.UID.
type PodEvictionRequest struct {
	Namespace string
	Name      string
	UID       types.UID
}

// PodEvictionResult records an accepted single-Pod eviction.
type PodEvictionResult struct {
	Namespace string    `json:"namespace"`
	Name      string    `json:"name"`
	UID       types.UID `json:"uid"`
	Accepted  bool      `json:"accepted"`
}

// AssessPodEviction applies single-Pod safety checks and PDB visibility.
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
	if isTerminatingPod(pod) {
		return refuse(PodEvictionRefusalTerminating, "pod is already terminating")
	}
	if controller == nil {
		return refuse(PodEvictionRefusalUnmanaged, "pod is not managed by a controller and would not be recreated after eviction")
	}
	if hasLocalStorage(pod) {
		return refuse(PodEvictionRefusalLocalData, "pod uses emptyDir local storage whose data would be lost on eviction")
	}

	assessment.Allowed = true
	switch controller.Kind {
	case "DaemonSet":
		assessment.RecreatedOnSameNode = true
		if pod.Spec.NodeName != "" {
			assessment.Reason = fmt.Sprintf("managed by DaemonSet %s; eviction asks Kubernetes to terminate this pod and the DaemonSet controller manages replacement on node %s", controller.Name, pod.Spec.NodeName)
		} else {
			assessment.Reason = fmt.Sprintf("managed by DaemonSet %s; eviction asks Kubernetes to terminate this pod and the DaemonSet controller manages replacement on its node", controller.Name)
		}
	case "Job":
		assessment.Reason = fmt.Sprintf("managed by Job %s; eviction asks Kubernetes to terminate this pod, its controller determines what happens next, and eviction can cause the Job to fail", controller.Name)
	default:
		assessment.Reason = fmt.Sprintf("managed by %s %s; eviction asks Kubernetes to terminate this pod and its controller determines what happens next", controller.Kind, controller.Name)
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

// IsPodEvictionPDBDenied reports whether the Kubernetes Eviction API explicitly
// denied a Pod eviction with HTTP 429 TooManyRequests and a DisruptionBudget
// status cause. Other statuses carrying DisruptionBudget (such as HTTP 403 in
// Kubernetes 1.37+) return false so callers do not classify them as retry-later.
func IsPodEvictionPDBDenied(err error) bool {
	if !apierrors.IsTooManyRequests(err) || apierrors.IsUnexpectedServerError(err) {
		return false
	}
	var apiStatus apierrors.APIStatus
	if !errors.As(err, &apiStatus) {
		return false
	}
	details := apiStatus.Status().Details
	if details == nil {
		return false
	}
	for _, cause := range details.Causes {
		if cause.Type == policyv1.DisruptionBudgetCause {
			return true
		}
	}
	return false
}

func dispatchPodEvictionNoRetry(ctx context.Context, client kubernetes.Interface, eviction *policyv1.Eviction) error {
	if rc := client.PolicyV1().RESTClient(); rc != nil {
		// client-go's fake PolicyV1 client returns a typed-nil *rest.RESTClient.
		if concrete, ok := rc.(*rest.RESTClient); !ok || concrete != nil {
			res := rc.Post().
				AbsPath("/api/v1").
				Namespace(eviction.Namespace).
				Resource("pods").
				Name(eviction.Name).
				SubResource("eviction").
				Body(eviction).
				MaxRetries(0).
				Do(ctx)
			var statusCode int
			res.StatusCode(&statusCode)
			// Result.Get decodes using the response's own Kubernetes type metadata
			// (rejecting typeless JSON like {"status":"Success"}), while supporting
			// every serializer negotiated by the client (including protobuf).
			obj, err := res.Get()
			if err != nil {
				// Require the real HTTP wire status to agree before propagating a
				// structured error: a 2xx carrying StatusFailure or a non-429 HTTP
				// response (for example 403) whose body claims 429 + DisruptionBudget
				// must stay an unknown eviction error rather than PDB retry-later.
				if statusCode >= http.StatusOK && statusCode < http.StatusMultipleChoices {
					return fmt.Errorf("pod eviction returned HTTP %d without a confirmed Kubernetes Status Success: %s", statusCode, err.Error())
				}
				if statusCode != 0 && statusCode != http.StatusTooManyRequests && IsPodEvictionPDBDenied(err) {
					return fmt.Errorf("pod eviction returned HTTP %d with mismatched 429 PDB status body: %s", statusCode, err.Error())
				}
				return err
			}
			if statusCode != 0 && (statusCode < http.StatusOK || statusCode >= http.StatusMultipleChoices) {
				return fmt.Errorf("pod eviction returned unexpected HTTP %d", statusCode)
			}
			status, ok := obj.(*metav1.Status)
			if !ok || status.Status != metav1.StatusSuccess {
				return fmt.Errorf("pod eviction response did not confirm Kubernetes Status %s (got %T)", metav1.StatusSuccess, obj)
			}
			return nil
		}
	}
	return client.PolicyV1().Evictions(eviction.Namespace).Evict(ctx, eviction)
}

// EvictPodOnce submits a single policy/v1 eviction POST bound to the mandatory
// Pod UID precondition with client-go retries disabled (MaxRetries(0)). It never
// falls back to DELETE.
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

	uid := req.UID
	eviction := &policyv1.Eviction{
		TypeMeta: metav1.TypeMeta{
			APIVersion: policyv1.SchemeGroupVersion.String(),
			Kind:       "Eviction",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      req.Name,
			Namespace: req.Namespace,
		},
		DeleteOptions: &metav1.DeleteOptions{
			Preconditions: &metav1.Preconditions{
				UID: &uid,
			},
		},
	}

	if err := dispatchPodEvictionNoRetry(ctx, client, eviction); err != nil {
		if IsPodEvictionPDBDenied(err) {
			return nil, fmt.Errorf("%w: %w", ErrPodEvictionPDBDenied, err)
		}
		return nil, err
	}

	return &PodEvictionResult{
		Namespace: req.Namespace,
		Name:      req.Name,
		UID:       req.UID,
		Accepted:  true,
	}, nil
}
