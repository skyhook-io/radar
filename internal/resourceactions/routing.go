package resourceactions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func init() { registerEngineActions(registerRoutingActions) }

func registerRoutingActions(e *Engine) error {
	for _, id := range []ActionID{pkgactions.ActionServiceSetSelectorLabel, pkgactions.ActionDeploymentSetPodTemplateLabel} {
		def, err := e.newAction(id)
		if err != nil {
			return err
		}
		service := id == pkgactions.ActionServiceSetSelectorLabel
		path := []string{"spec", "template", "metadata", "labels"}
		warning := "Changing a Pod template starts a rollout and can change traffic and NetworkPolicy selection."
		if service {
			path = []string{"spec", "selector"}
			warning = "This change reroutes traffic. Ready Pods may still fail requests. EndpointSlices can take time to update."
			def.Permissions = append(targetGetPatchPermissions("", "services"), Permission{Verb: "list", Resource: "pods"}, Permission{Verb: "list", Group: discoveryv1.GroupName, Resource: "endpointslices"})
		} else {
			def.Permissions = append(targetGetPatchPermissions("apps", "deployments"), Permission{Verb: "list", Resource: "services"})
		}
		def.ValidateGuard = requireStrategyGuard(id, PreconditionResourceVersion)
		type state struct {
			gvr    schema.GroupVersionResource
			labels map[string]string
			params pkgactions.LabelParams
		}
		def.Prepare = func(ctx context.Context, call ActionCall, raw any) (*PreparedAction, error) {
			params := raw.(pkgactions.LabelParams)
			gvr, api, live, uid, err := fetchDynamicTarget(ctx, def, call)
			if err != nil {
				return nil, err
			}
			ns, name := live.GetNamespace(), live.GetName()
			before, _, err := unstructured.NestedStringMap(live.Object, path...)
			if err != nil || len(before) == 0 {
				return nil, ErrActionNotApplicable("A nonempty selector or Pod template label set is required", err)
			}
			inputs := map[string]any{"before": before}
			var detail any
			summary := fmt.Sprintf("Set %s=%q on %s %s/%s.", params.Key, params.Value, def.Key.Kind, ns, name)
			if service {
				var impact *ServiceRoutingImpact
				impact, err = previewServiceRouting(ctx, call.Client, live, params.Key, params.Value)
				if err == nil {
					detail = impact
					inputs["current"] = impact.CurrentReadyPods.members
					inputs["proposed"] = impact.ProposedReadyPods.members
					inputs["published"] = impact.PublishedReadyPods.members
					inputs["spec"] = live.Object["spec"]
					summary += fmt.Sprintf(" Ready Pods matching the selector change from %d to %d (%d added, %d removed). EndpointSlices currently publish %d ready Pods. Proposed sample includes %s.", impact.CurrentReadyPods.Count, impact.ProposedReadyPods.Count, impact.AddedReadyPods.Count, impact.RemovedReadyPods.Count, impact.PublishedReadyPods.Count, strings.Join(impact.ProposedReadyPods.Names, ", "))
				}
			} else {
				var impact *DeploymentServiceImpact
				impact, err = previewDeploymentServices(ctx, call.Client, live, params.Key, params.Value)
				if err == nil {
					detail = impact
					inputs["services"] = impact.binding
					summary += fmt.Sprintf(" %d Service selectors keep matching. %d start matching.", len(impact.ExistingServiceSelectors), len(impact.NewServiceSelectors))
					if n := len(impact.NewServiceSelectors); n > 0 {
						summary += " Newly matched Services include " + strings.Join(impact.NewServiceSelectors[:min(n, 10)], ", ") + "."
					}
					inputs["podTemplateHash"], err = hashPodTemplate(live.Object, formatTargetDesc(def.Key.Kind, ns, name), "spec", "template")
				}
			}
			if err != nil {
				var readErr *Error
				if errors.As(err, &readErr) {
					return nil, readErr
				}
				return nil, ErrActionNotApplicable(err.Error(), err)
			}
			target := pkgactions.ResolvedTarget{Namespace: ns, Name: name, UID: uid, APIVersion: api}
			ref := targetObjectRef(api, def.Key.Kind, ns, name, uid)
			old, exists := before[params.Key]
			noop := exists && old == params.Value
			var previous any
			if exists {
				previous = old
			}
			changes := []pkgactions.Change{}
			if !noop {
				delta := pkgactions.Delta{Path: k8score.JSONPointer(append(slices.Clone(path), params.Key)...), Before: previous, After: params.Value}
				changes = append(changes, pkgactions.Change{Object: ref, ChangeType: pkgactions.ChangeTypeUpdate, Deltas: []pkgactions.Delta{delta}})
			}
			after := maps.Clone(before)
			after[params.Key] = params.Value
			var warnings []pkgactions.Warning
			if noop {
				summary = "The label already has the requested value."
			} else {
				warnings = []pkgactions.Warning{{Code: "routing_change", Severity: pkgactions.WarningSeverityWarn, Message: warning}}
			}
			return &PreparedAction{
				Target: target, Summary: summary,
				Changes: changes, Detail: detail, Noop: noop, TargetObject: live,
				Warnings:      warnings,
				Preconditions: []Precondition{{Object: ref, Strategy: PreconditionResourceVersion, UID: uid, ResourceVersion: live.GetResourceVersion()}},
				DigestInput:   buildDigestInput(def, target, map[string]any{"key": params.Key, "value": params.Value}, changes, inputs),
				State:         state{gvr, after, params},
			}, nil
		}
		def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, _ string, pres []Precondition, _ string) (*ExecuteResult, error) {
			st := prepared.State.(state)
			pre := pres[0]
			patch := map[string]any{"metadata": map[string]any{"uid": pre.UID, "resourceVersion": pre.ResourceVersion}}
			if err := unstructured.SetNestedStringMap(patch, map[string]string{st.params.Key: st.params.Value}, path...); err != nil {
				return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "Cannot prepare label patch", err)
			}
			body, err := json.Marshal(patch)
			if err != nil {
				return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "Cannot encode label patch", err)
			}
			t := prepared.Target
			stored, err := call.Client.Resource(st.gvr).Namespace(t.Namespace).Patch(ctx, t.Name, types.MergePatchType, body, metav1.PatchOptions{})
			if err != nil {
				return nil, ClassifyRVGuardedWriteError(err, formatTargetDesc(def.Key.Kind, t.Namespace, t.Name))
			}
			if stored == nil || string(stored.GetUID()) != t.UID || stored.GetNamespace() != t.Namespace || stored.GetName() != t.Name || stored.GetKind() != def.Key.Kind {
				return nil, ErrDispatchUnknown("Kubernetes did not confirm the reviewed target", nil)
			}
			actual, _, err := unstructured.NestedStringMap(stored.Object, path...)
			if err != nil || !maps.Equal(actual, st.labels) {
				return nil, ErrDispatchUnknown("Kubernetes did not confirm the reviewed labels", err)
			}
			return &ExecuteResult{Outcome: pkgactions.OutcomeApplied, Effects: singleObjectEffect(t.APIVersion, def.Key.Kind, stored)}, nil
		}
		if err := e.Register(def); err != nil {
			return err
		}
	}
	return nil
}

const (
	routingEvidenceLimit = 500

	maxReviewedServicePorts = 64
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
// core/Service/set-selector-label.
type ServiceRoutingImpact struct {
	PublishedReadyPods            RoutingPodSample `json:"publishedReadyPods"`
	PublishedOtherEndpointEntries int              `json:"publishedOtherEndpointEntries"`
	CurrentReadyPods              RoutingPodSample `json:"currentReadyPods"`
	ProposedReadyPods             RoutingPodSample `json:"proposedReadyPods"`
	AddedReadyPods                RoutingPodSample `json:"addedReadyPods"`
	RemovedReadyPods              RoutingPodSample `json:"removedReadyPods"`

	NamedTargetPorts []string `json:"namedTargetPorts"`
}

// DeploymentServiceImpact holds the namespace Service selector evidence
// returned for apps/Deployment/set-pod-template-label.
type DeploymentServiceImpact struct {
	NewServiceSelectors      []string `json:"newServiceSelectors"`
	ExistingServiceSelectors []string `json:"existingServiceSelectors"`
	binding                  []string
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
	if svc.Spec.PublishNotReadyAddresses {
		return nil, fmt.Errorf("%w: this Service also publishes unready Pods", errRoutingUnsupported)
	}
	if len(svc.Spec.Ports) > maxReviewedServicePorts {
		return nil, fmt.Errorf("%w: this Service has more than %d ports", errRoutingIncomplete, maxReviewedServicePorts)
	}
	impact := &ServiceRoutingImpact{NamedTargetPorts: []string{}}
	for _, port := range svc.Spec.Ports {
		if port.TargetPort.StrVal != "" {
			impact.NamedTargetPorts = append(impact.NamedTargetPorts, port.TargetPort.StrVal)
		}
	}
	ns := svc.Namespace
	old, err := routingReadyPods(ctx, client, ns, svc.Spec.Selector, nil)
	if err != nil {
		return nil, err
	}
	impact.CurrentReadyPods = old
	proposedSelector := maps.Clone(svc.Spec.Selector)
	proposedSelector[key] = value
	proposed, err := routingReadyPods(ctx, client, ns, proposedSelector, svc.Spec.Ports)
	if err != nil {
		return nil, err
	}
	if proposed.Count == 0 {
		return nil, fmt.Errorf("%w: the proposed selector matches no Ready Pods", errRoutingUnsupported)
	}
	impact.ProposedReadyPods = proposed
	impact.AddedReadyPods = changedReadyPods(proposed, old)
	impact.RemovedReadyPods = changedReadyPods(old, proposed)
	list, err := listRoutingEvidence(ctx, client, discoveryv1.SchemeGroupVersion.WithResource("endpointslices"), ns, labels.Set{discoveryv1.LabelServiceName: svc.Name})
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
		if len(published)+len(es.Endpoints) > routingEvidenceLimit {
			return nil, fmt.Errorf("%w: more than %d published endpoints", errRoutingIncomplete, routingEvidenceLimit)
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

func routingReadyPods(ctx context.Context, client dynamic.Interface, namespace string, selector labels.Set, ports []corev1.ServicePort) (RoutingPodSample, error) {
	list, err := listRoutingEvidence(ctx, client, corev1.SchemeGroupVersion.WithResource("pods"), namespace, selector)
	if err != nil {
		return RoutingPodSample{}, err
	}
	ready := map[string]string{}
	var members []string

	for i := range list.Items {
		var pod corev1.Pod
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(list.Items[i].Object, &pod); err != nil {
			return RoutingPodSample{}, err
		}
		if pod.UID == "" {
			return RoutingPodSample{}, fmt.Errorf("%w: Pod %s has no UID", errRoutingIncomplete, pod.Name)
		}
		isReady := pod.DeletionTimestamp == nil && pod.Status.Phase == corev1.PodRunning && pod.Status.PodIP != "" && slices.ContainsFunc(pod.Status.Conditions, func(c corev1.PodCondition) bool { return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue })
		if isReady {
			members = append(members, fmt.Sprintf("%s/%s:%t:%s", pod.Name, pod.UID, isReady, pod.Status.PodIP))
		}
		if !isReady {
			continue
		}
		ready[string(pod.UID)] = pod.Name
		for _, port := range ports {
			if port.TargetPort.StrVal != "" && !k8score.PodDeclaresNamedPort(&pod, port.TargetPort.StrVal, port.Protocol) {
				return RoutingPodSample{}, fmt.Errorf("%w: proposed Ready Pod %s lacks named target port %q for protocol %s", errRoutingUnsupported, pod.Name, port.TargetPort.StrVal, port.Protocol)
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
		return nil, ClassifyReadError(err, gvr.Resource+" for routing review")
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
func previewDeploymentServices(ctx context.Context, client dynamic.Interface, obj *unstructured.Unstructured, key, value string) (*DeploymentServiceImpact, error) {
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
	impact.binding = binding
	return impact, nil
}
