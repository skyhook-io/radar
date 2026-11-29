package resourceactions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

const (
	routingEvidenceLimit      = 500
	endpointSliceServiceLabel = "kubernetes.io/service-name"
	maxReviewedServicePorts   = 64
)

// Keep the published EndpointSlice observations distinct from a projection of
// which Ready Pods match the old and new selectors. Endpoints can lag behind
// Pod readiness, and numeric equality does not mean every port has a backend.
type RoutingPodSample struct {
	Count   int      `json:"count"`
	Names   []string `json:"names"`
	members []string
	ready   map[string]string
}

// ServiceRoutingImpact holds the pre-write routing evidence returned for
// core/Service/setServiceSelectorLabel.
type ServiceRoutingImpact struct {
	PublishedReadyPods            RoutingPodSample `json:"publishedReadyPods"`
	PublishedOtherEndpointEntries int              `json:"publishedOtherEndpointEntries"`
	CurrentReadyPods              RoutingPodSample `json:"currentReadyPods"`
	ProposedReadyPods             RoutingPodSample `json:"proposedReadyPods"`
	AddedReadyPods                RoutingPodSample `json:"addedReadyPods"`
	RemovedReadyPods              RoutingPodSample `json:"removedReadyPods"`
	VerifyEndpointSlices          string           `json:"verifyEndpointSlices"`
	PublishNotReadyAddresses      bool             `json:"publishNotReadyAddresses"`
	NamedTargetPorts              []string         `json:"namedTargetPorts"`
}

// Only material Pod membership and readiness enter the token. Pod and
// EndpointSlice resourceVersions can advance without changing the reviewed impact.
func (i *ServiceRoutingImpact) bindReview(token string) string {
	payload, _ := json.Marshal([][]string{{token}, i.CurrentReadyPods.members, i.ProposedReadyPods.members, i.PublishedReadyPods.members})
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:])
}

// DeploymentServiceImpact holds the namespace Service selector evidence
// returned for apps/Deployment/setPodTemplateLabel.
type DeploymentServiceImpact struct {
	NewServiceSelectors      []string `json:"newServiceSelectors"`
	ExistingServiceSelectors []string `json:"existingServiceSelectors"`
	token                    string
}

// DroppedDeploymentServices identifies Services whose selector would stop
// matching the Deployment's Pods after a Pod template label change.
type DroppedDeploymentServices struct {
	Count int      `json:"count"`
	Names []string `json:"names"`
}

func (d *DroppedDeploymentServices) Error() string {
	return "the Deployment rollout would remove its Pods from these Service selectors: " + strings.Join(d.Names, ", ") + ". Review those Services before changing this label"
}

var (
	errRoutingUnsupported      = errors.New("this routing change cannot be reviewed")
	errRoutingIncomplete       = errors.New("routing evidence is incomplete")
	errRoutingSelectorMismatch = errors.New("the proposed Pod template labels would no longer match the Deployment selector")
)

func routingReviewChangedMessage() string {
	return "the reviewed target, selector or backing Pods changed. Preview again to inspect the current routing impact"
}

type serviceRoutingPreviewChange struct {
	pkgactions.FieldChange
	RoutingImpact *ServiceRoutingImpact `json:"routingImpact,omitempty"`
}

type serviceRoutingExecuteResult struct {
	pkgactions.FieldChangeResult
	RoutingImpact *ServiceRoutingImpact `json:"routingImpact,omitempty"`
}

type deploymentServicePreviewChange struct {
	pkgactions.FieldChange
	DeploymentServiceImpact *DeploymentServiceImpact `json:"deploymentServiceImpact,omitempty"`
}

type deploymentServiceExecuteResult struct {
	pkgactions.FieldChangeResult
	DeploymentServiceImpact *DeploymentServiceImpact `json:"deploymentServiceImpact,omitempty"`
}

func reviewDeploymentPodTemplateLabel(entry Entry, obj *unstructured.Unstructured, in ReviewInput) (PreparedReview, error) {
	params, ok := in.Params.(pkgactions.LabelParams)
	if !ok {
		return PreparedReview{}, fmt.Errorf("setPodTemplateLabel requires LabelParams, got %T", in.Params)
	}
	path := []string{"spec", "template", "metadata", "labels", params.LabelKey}
	displayField := `spec.template.metadata.labels[` + strconv.Quote(params.LabelKey) + `]`
	effect := "Changing the Pod template starts a Deployment rollout. Wait for the new Pods to become Ready before changing a Service selector."
	prepared, err := prepareScalarFieldReviewWithVerify(
		entry, obj, path, displayField, params.LabelValue, effect, params, nil,
		verifySiblingLabels(path[:len(path)-1], params.LabelKey, params.LabelValue),
	)
	if err != nil {
		return PreparedReview{}, err
	}
	prepared.BindEvidence = func(ctx context.Context, client dynamic.Interface, live *unstructured.Unstructured, baseToken string) (ReviewEvidence, error) {
		impact, err := previewDeploymentServices(ctx, client, live, params.LabelKey, params.LabelValue, baseToken)
		if err != nil {
			return ReviewEvidence{}, classifyRoutingError(err)
		}
		return ReviewEvidence{
			PreviewToken: impact.token,
			PreviewChange: func(base pkgactions.FieldChange) any {
				return deploymentServicePreviewChange{
					FieldChange:             base,
					DeploymentServiceImpact: impact,
				}
			},
			ExecuteResult: func(_ *unstructured.Unstructured, base pkgactions.FieldChangeResult) any {
				return deploymentServiceExecuteResult{
					FieldChangeResult:       base,
					DeploymentServiceImpact: impact,
				}
			},
			TokenMismatchCode:    ErrCodeRoutingReviewChanged,
			TokenMismatchMessage: routingReviewChangedMessage(),
		}, nil
	}
	return prepared, nil
}

func reviewServiceSelectorLabel(entry Entry, obj *unstructured.Unstructured, in ReviewInput) (PreparedReview, error) {
	params, ok := in.Params.(pkgactions.LabelParams)
	if !ok {
		return PreparedReview{}, fmt.Errorf("setServiceSelectorLabel requires LabelParams, got %T", in.Params)
	}
	path := []string{"spec", "selector", params.LabelKey}
	displayField := `spec.selector[` + strconv.Quote(params.LabelKey) + `]`
	effect := "The EndpointSlice controller reconciles Service backends to the new selector. Check published endpoints after the change."
	prepared, err := prepareScalarFieldReviewWithVerify(
		entry, obj, path, displayField, params.LabelValue, effect, params, nil,
		verifySiblingLabels(path[:len(path)-1], params.LabelKey, params.LabelValue),
	)
	if err != nil {
		return PreparedReview{}, err
	}
	prepared.BindEvidence = func(ctx context.Context, client dynamic.Interface, live *unstructured.Unstructured, baseToken string) (ReviewEvidence, error) {
		impact, err := previewServiceRouting(ctx, client, live, params.LabelKey, params.LabelValue)
		if err != nil {
			return ReviewEvidence{}, classifyRoutingError(err)
		}
		if impact.ProposedReadyPods.Count == 0 {
			return ReviewEvidence{}, newError(
				http.StatusConflict,
				ErrCodeRoutingNoReadyPods,
				"the proposed selector currently matches zero Ready Pods; wait for the intended Pods to become Ready or change the selector",
				"no-write",
				nil,
			)
		}
		return ReviewEvidence{
			PreviewToken: impact.bindReview(baseToken),
			PreviewChange: func(base pkgactions.FieldChange) any {
				return serviceRoutingPreviewChange{
					FieldChange:   base,
					RoutingImpact: impact,
				}
			},
			ExecuteResult: func(_ *unstructured.Unstructured, base pkgactions.FieldChangeResult) any {
				return serviceRoutingExecuteResult{
					FieldChangeResult: base,
					RoutingImpact:     impact,
				}
			},
			TokenMismatchCode:    ErrCodeRoutingReviewChanged,
			TokenMismatchMessage: routingReviewChangedMessage(),
		}, nil
	}
	return prepared, nil
}

func verifySiblingLabels(parentPath []string, key, value string) func(live, stored *unstructured.Unstructured) error {
	return func(live, stored *unstructured.Unstructured) error {
		expected, _, readErr := unstructured.NestedStringMap(live.Object, parentPath...)
		if expected == nil {
			expected = map[string]string{}
		}
		expected[key] = value
		actualLabels, _, storedErr := unstructured.NestedStringMap(stored.Object, parentPath...)
		if readErr != nil || storedErr != nil || !maps.Equal(expected, actualLabels) {
			return newError(
				http.StatusConflict,
				pkgactions.ErrCodeActionNotStored,
				"Kubernetes returned additional changes to the reviewed labels. Inspect the full live selector or Pod template before taking further action",
				"reviewed-value-not-confirmed",
				errors.Join(readErr, storedErr),
			)
		}
		return nil
	}
}

func validateDeploymentTemplateLabel(obj *unstructured.Unstructured, key, value string) error {
	paused, _, err := unstructured.NestedBool(obj.Object, "spec", "paused")
	if err != nil {
		return err
	}
	if paused {
		return fmt.Errorf("%w: resume the Deployment before changing its Pod template label", errRoutingUnsupported)
	}
	raw, ok, err := unstructured.NestedMap(obj.Object, "spec", "selector")
	if err != nil || !ok {
		return errors.New("the Deployment selector could not be read")
	}
	var spec metav1.LabelSelector
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &spec); err != nil {
		return err
	}
	selector, err := metav1.LabelSelectorAsSelector(&spec)
	if err != nil {
		return err
	}
	podLabels, _, err := unstructured.NestedStringMap(obj.Object, "spec", "template", "metadata", "labels")
	if err != nil {
		return err
	}
	if podLabels == nil {
		podLabels = map[string]string{}
	}
	podLabels[key] = value
	if !selector.Matches(labels.Set(podLabels)) {
		return errRoutingSelectorMismatch
	}
	return nil
}

func previewServiceRouting(ctx context.Context, client dynamic.Interface, obj *unstructured.Unstructured, key, value string) (*ServiceRoutingImpact, error) {
	var svc corev1.Service
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &svc); err != nil {
		return nil, err
	}
	if svc.Spec.Type == corev1.ServiceTypeExternalName || len(svc.Spec.Selector) == 0 {
		return nil, fmt.Errorf("%w: only Services with a nonempty Pod selector can be changed", errRoutingUnsupported)
	}
	if len(svc.Spec.Ports) > maxReviewedServicePorts {
		return nil, fmt.Errorf("%w: this Service has more than %d ports", errRoutingIncomplete, maxReviewedServicePorts)
	}
	impact := &ServiceRoutingImpact{PublishNotReadyAddresses: svc.Spec.PublishNotReadyAddresses, NamedTargetPorts: []string{}}
	for _, port := range svc.Spec.Ports {
		if port.TargetPort.StrVal != "" {
			impact.NamedTargetPorts = append(impact.NamedTargetPorts, port.TargetPort.StrVal)
		}
	}
	ns := svc.Namespace
	old, err := routingReadyPods(ctx, client, ns, svc.Spec.Selector, nil, svc.Spec.PublishNotReadyAddresses)
	if err != nil {
		return nil, err
	}
	impact.CurrentReadyPods = old
	proposedSelector := maps.Clone(svc.Spec.Selector)
	proposedSelector[key] = value
	proposed, err := routingReadyPods(ctx, client, ns, proposedSelector, svc.Spec.Ports, svc.Spec.PublishNotReadyAddresses)
	if err != nil {
		return nil, err
	}
	impact.ProposedReadyPods = proposed
	impact.AddedReadyPods = changedReadyPods(proposed, old)
	impact.RemovedReadyPods = changedReadyPods(old, proposed)
	impact.VerifyEndpointSlices = fmt.Sprintf("/api/services/%s/%s/endpointslices", ns, svc.Name)
	list, err := listRoutingEvidence(ctx, client, discoveryv1.SchemeGroupVersion.WithResource("endpointslices"), ns, labels.Set{endpointSliceServiceLabel: svc.Name})
	if err != nil {
		return nil, err
	}
	ready := map[string]string{}
	var published []string
	for i := range list.Items {
		var es discoveryv1.EndpointSlice
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(list.Items[i].Object, &es); err != nil {
			return nil, err
		}
		for _, endpoint := range es.Endpoints {
			ref := endpoint.TargetRef
			isReady := (endpoint.Conditions.Ready == nil || *endpoint.Conditions.Ready) && (endpoint.Conditions.Terminating == nil || !*endpoint.Conditions.Terminating)
			target := ""
			if ref != nil {
				target = fmt.Sprintf("%s/%s/%s/%s", ref.Kind, ref.Namespace, ref.Name, ref.UID)
			}
			addresses := slices.Clone(endpoint.Addresses)
			sort.Strings(addresses)
			published = append(published, fmt.Sprintf("%s:%t:%s", target, isReady, strings.Join(addresses, ",")))
			if ref == nil || ref.Kind != "Pod" || (ref.Namespace != "" && ref.Namespace != ns) || ref.Name == "" || !isReady {
				impact.PublishedOtherEndpointEntries++
				continue
			}
			identity := string(ref.UID)
			if identity == "" {
				identity = ref.Name
			}
			ready[identity] = ref.Name
		}
	}
	impact.PublishedReadyPods = sampleRoutingPods(ready, published)
	return impact, nil
}

func routingReadyPods(ctx context.Context, client dynamic.Interface, namespace string, selector labels.Set, ports []corev1.ServicePort, publishNotReady bool) (RoutingPodSample, error) {
	list, err := listRoutingEvidence(ctx, client, corev1.SchemeGroupVersion.WithResource("pods"), namespace, selector)
	if err != nil {
		return RoutingPodSample{}, err
	}
	ready := map[string]string{}
	var members []string
	resolved := make([]bool, len(ports))
	for i := range list.Items {
		var pod corev1.Pod
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(list.Items[i].Object, &pod); err != nil {
			return RoutingPodSample{}, err
		}
		if pod.UID == "" {
			return RoutingPodSample{}, fmt.Errorf("%w: Pod %s has no UID", errRoutingIncomplete, pod.Name)
		}
		isReady := pod.DeletionTimestamp == nil && pod.Status.Phase == corev1.PodRunning && pod.Status.PodIP != "" && slices.ContainsFunc(pod.Status.Conditions, func(c corev1.PodCondition) bool { return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue })
		if isReady || publishNotReady {
			members = append(members, fmt.Sprintf("%s/%s:%t:%s", pod.Name, pod.UID, isReady, pod.Status.PodIP))
		}
		if !isReady {
			continue
		}
		ready[string(pod.UID)] = pod.Name
		for j, port := range ports {
			if !resolved[j] && port.TargetPort.StrVal != "" && k8score.PodDeclaresNamedPort(&pod, port.TargetPort.StrVal, port.Protocol) {
				resolved[j] = true
			}
		}
	}
	if len(ready) > 0 {
		for j, port := range ports {
			if port.TargetPort.StrVal != "" && !resolved[j] {
				protocol := port.Protocol
				if protocol == "" {
					protocol = corev1.ProtocolTCP
				}
				return RoutingPodSample{}, fmt.Errorf("%w: no proposed Ready Pod declares named target port %q for protocol %s", errRoutingUnsupported, port.TargetPort.StrVal, protocol)
			}
		}
	}
	return sampleRoutingPods(ready, members), nil
}

func listRoutingEvidence(ctx context.Context, client dynamic.Interface, gvr schema.GroupVersionResource, ns string, selector labels.Set) (*unstructured.UnstructuredList, error) {
	sel, err := labels.ValidatedSelectorFromSet(selector)
	if err != nil {
		return nil, err
	}
	list, err := client.Resource(gvr).Namespace(ns).List(ctx, metav1.ListOptions{LabelSelector: sel.String(), Limit: routingEvidenceLimit})
	if err != nil {
		return nil, fmt.Errorf("could not list %s for the routing preview: %w", gvr.Resource, err)
	}
	if list.GetContinue() != "" || len(list.Items) > routingEvidenceLimit {
		return nil, fmt.Errorf("%w: more than %d matching %s", errRoutingIncomplete, routingEvidenceLimit, gvr.Resource)
	}
	return list, nil
}

func sampleRoutingPods(pods map[string]string, members []string) RoutingPodSample {
	names := make([]string, 0, len(pods))
	for _, name := range pods {
		names = append(names, name)
	}
	sort.Strings(names)
	sort.Strings(members)
	return RoutingPodSample{Count: len(names), Names: names[:min(len(names), 10)], members: members, ready: pods}
}

func changedReadyPods(from, without RoutingPodSample) RoutingPodSample {
	diff := map[string]string{}
	for uid, name := range from.ready {
		if _, ok := without.ready[uid]; !ok {
			diff[uid] = name
		}
	}
	return sampleRoutingPods(diff, nil)
}

// Match both template label sets against live Service selectors. An approved
// label operation may add backend Pods, but cannot silently drain a Service.
func previewDeploymentServices(ctx context.Context, client dynamic.Interface, obj *unstructured.Unstructured, key, value, token string) (*DeploymentServiceImpact, error) {
	if err := validateDeploymentTemplateLabel(obj, key, value); err != nil {
		return nil, err
	}
	before, _, err := unstructured.NestedStringMap(obj.Object, "spec", "template", "metadata", "labels")
	if err != nil {
		return nil, err
	}
	after := labels.Merge(labels.Set(before), labels.Set{key: value})
	services, err := listRoutingEvidence(ctx, client, corev1.SchemeGroupVersion.WithResource("services"), obj.GetNamespace(), nil)
	if err != nil {
		return nil, err
	}
	impact := &DeploymentServiceImpact{NewServiceSelectors: []string{}, ExistingServiceSelectors: []string{}}
	var binding, removed []string
	for i := range services.Items {
		svc := &services.Items[i]
		sel, _, err := unstructured.NestedStringMap(svc.Object, "spec", "selector")
		if err != nil {
			return nil, err
		}
		serviceType, _, err := unstructured.NestedString(svc.Object, "spec", "type")
		if err != nil {
			return nil, err
		}
		if len(sel) == 0 || serviceType == string(corev1.ServiceTypeExternalName) {
			continue
		}
		selector := labels.SelectorFromSet(sel)
		was, is := selector.Matches(labels.Set(before)), selector.Matches(after)
		switch {
		case was && !is:
			removed = append(removed, svc.GetName())
		case !was && is:
			impact.NewServiceSelectors = append(impact.NewServiceSelectors, svc.GetName())
		case was && is:
			impact.ExistingServiceSelectors = append(impact.ExistingServiceSelectors, svc.GetName())
		default:
			continue
		}
		binding = append(binding, fmt.Sprintf("%s/%s:%s", svc.GetName(), svc.GetUID(), selector.String()))
	}
	if len(removed) > 0 {
		sort.Strings(removed)
		return nil, &DroppedDeploymentServices{Count: len(removed), Names: removed[:min(len(removed), 10)]}
	}
	sort.Strings(impact.NewServiceSelectors)
	sort.Strings(impact.ExistingServiceSelectors)
	sort.Strings(binding)
	payload, _ := json.Marshal([][]string{{token}, binding})
	sum := sha256.Sum256(payload)
	impact.token = hex.EncodeToString(sum[:])
	return impact, nil
}

func classifyRoutingError(err error) *Error {
	var dropped *DroppedDeploymentServices
	switch {
	case errors.As(err, &dropped):
		e := newError(http.StatusConflict, ErrCodeRoutingDeploymentDropServices, dropped.Error(), "no-write", err)
		e.Details = map[string]any{"affectedServices": dropped}
		return e
	case errors.Is(err, errRoutingSelectorMismatch):
		return newError(http.StatusBadRequest, ErrCodeRoutingInvalidLabel, err.Error(), "no-write", err)
	case errors.Is(err, errRoutingUnsupported):
		return newError(http.StatusConflict, ErrCodeRoutingActionNotApplicable, err.Error(), "no-write", err)
	case errors.Is(err, errRoutingIncomplete):
		return newError(http.StatusConflict, ErrCodeRoutingEvidenceIncomplete, err.Error(), "no-write", err)
	case apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err):
		return newError(http.StatusForbidden, ErrCodeRoutingEvidenceDenied, err.Error(), "no-write", err)
	default:
		return newError(http.StatusServiceUnavailable, ErrCodeRoutingEvidenceUnavailable, err.Error(), "no-write", err)
	}
}
