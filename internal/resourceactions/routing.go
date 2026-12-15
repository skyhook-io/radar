package resourceactions

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func init() { registerEngineActions(registerRoutingActions) }

func registerRoutingActions(e *Engine) error {
	def, err := e.newAction(pkgactions.ActionServiceSetSelectorLabel)
	if err != nil {
		return err
	}
	def.Permissions = append(targetGetPatchPermissions("", "services"),
		Permission{Verb: "list", Resource: "pods"},
		Permission{Verb: "get", Group: "apps", Resource: "deployments"},
		Permission{Verb: "get", Group: "apps", Resource: "replicasets"})
	def.ValidateGuard = requireStrategyGuard(def.ID, PreconditionResourceVersion)
	type state struct {
		gvr      schema.GroupVersionResource
		selector map[string]string
		params   pkgactions.ServiceSelectorParams
	}
	def.Prepare = func(ctx context.Context, call ActionCall, raw any) (*PreparedAction, error) {
		params := raw.(pkgactions.ServiceSelectorParams)
		gvr, api, live, uid, err := fetchDynamicTarget(ctx, def, call)
		if err != nil {
			return nil, err
		}
		var svc corev1.Service
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(live.Object, &svc); err != nil {
			return nil, ErrActionNotApplicable("Cannot read Service specification", err)
		}
		spec := &svc.Spec
		if svc.DeletionTimestamp != nil || metav1.GetControllerOf(&svc) != nil {
			return nil, ErrActionNotApplicable("Cannot redirect a terminating or controller-owned Service", nil)
		}
		if spec.Type != corev1.ServiceTypeClusterIP || spec.ClusterIP == "" || spec.ClusterIP == corev1.ClusterIPNone || len(spec.ExternalIPs) > 0 || len(spec.IPFamilies) > 1 || len(spec.ClusterIPs) > 1 || spec.PublishNotReadyAddresses || (spec.InternalTrafficPolicy != nil && *spec.InternalTrafficPolicy == corev1.ServiceInternalTrafficPolicyLocal) {
			return nil, ErrActionNotApplicable("Review requires a single-stack internal ClusterIP Service with cluster-wide routing to Ready Pods", nil)
		}
		if len(spec.Ports) == 0 || len(spec.Ports) > 64 {
			return nil, ErrActionNotApplicable("Review requires 1 to 64 Service ports", nil)
		}
		for _, key := range []string{"pod-template-hash", "rollouts-pod-template-hash"} {
			if _, ok := spec.Selector[key]; ok {
				return nil, ErrActionNotApplicable("Cannot redirect a revision-pinned Service", nil)
			}
		}
		old, exists := spec.Selector[params.Key]
		if !exists {
			return nil, ErrActionNotApplicable("Only an existing Service selector key can be changed", nil)
		}
		after := maps.Clone(spec.Selector)
		after[params.Key] = params.Value
		target := pkgactions.ResolvedTarget{Namespace: svc.Namespace, Name: svc.Name, UID: uid, APIVersion: api}
		ref := targetObjectRef(api, def.Key.Kind, svc.Namespace, svc.Name, uid)
		inputs := map[string]any{"spec": live.Object["spec"]}
		prepared := &PreparedAction{
			Target: target, TargetObject: live, Summary: "The Service selector already has the requested value.",
			Noop: old == params.Value, Changes: []pkgactions.Change{},
			Preconditions: []Precondition{{Object: ref, Strategy: PreconditionResourceVersion, UID: uid, ResourceVersion: live.GetResourceVersion()}},
			State:         state{gvr, after, params},
		}
		if !prepared.Noop {
			impact, err := previewServiceRouting(ctx, call.Client, &svc, params, after)
			if err != nil {
				return nil, err
			}
			inputs["current"] = impact.CurrentReadyPods.ready
			inputs["proposed"] = impact.ProposedReadyPods.ready
			inputs["deploymentUID"] = impact.deploymentUID
			prepared.Detail = impact
			prepared.Summary = fmt.Sprintf("Route Service %s to Deployment %s. Matching Ready Pods would change from %d to %d. Proposed Pods include %s.", svc.Name, params.Deployment, impact.CurrentReadyPods.Count, impact.ProposedReadyPods.Count, strings.Join(impact.ProposedReadyPods.Names[:min(3, impact.ProposedReadyPods.Count)], ", "))
			prepared.Warnings = []pkgactions.Warning{{Code: "routing_change", Severity: pkgactions.WarningSeverityWarn, Message: "This redirects traffic. Radar checked Pod ownership, readiness and declared ports. Verify the destination and test requests after applying."}}
			delta := pkgactions.Delta{Path: k8score.JSONPointer("spec", "selector", params.Key), Before: old, After: params.Value}
			prepared.Changes = []pkgactions.Change{{Object: ref, ChangeType: pkgactions.ChangeTypeUpdate, Deltas: []pkgactions.Delta{delta}}}
		}
		prepared.DigestInput = buildDigestInput(def, target, map[string]any{"key": params.Key, "value": params.Value, "deployment": params.Deployment}, prepared.Changes, inputs)
		return prepared, nil
	}
	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, _ string, pres []Precondition, _ string) (*ExecuteResult, error) {
		st := prepared.State.(state)
		pre := pres[0]
		patch := map[string]any{"metadata": map[string]any{"uid": pre.UID, "resourceVersion": pre.ResourceVersion}}
		patch["spec"] = map[string]any{"selector": map[string]string{st.params.Key: st.params.Value}}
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
		actual, _, err := unstructured.NestedStringMap(stored.Object, "spec", "selector")
		if err != nil || !maps.Equal(actual, st.selector) {
			return nil, ErrDispatchUnknown("Kubernetes did not confirm the reviewed selector", err)
		}
		return &ExecuteResult{Outcome: pkgactions.OutcomeApplied, Effects: singleObjectEffect(t.APIVersion, def.Key.Kind, stored)}, nil
	}
	return e.Register(def)
}

// RoutingPodSample counts matches and caps the public sample. All Ready identities
// are bound to approval, even when the count stays the same.
type RoutingPodSample struct {
	Count int      `json:"count"`
	Names []string `json:"names"`
	ready map[string]string
}

type ServiceRoutingImpact struct {
	Deployment        string           `json:"deployment"`
	CurrentReadyPods  RoutingPodSample `json:"currentReadyPods"`
	ProposedReadyPods RoutingPodSample `json:"proposedReadyPods"`
	deploymentUID     string
}

func previewServiceRouting(ctx context.Context, client dynamic.Interface, svc *corev1.Service, params pkgactions.ServiceSelectorParams, after map[string]string) (*ServiceRoutingImpact, error) {
	apps := appsv1.SchemeGroupVersion
	dep, err := client.Resource(apps.WithResource("deployments")).Namespace(svc.Namespace).Get(ctx, params.Deployment, metav1.GetOptions{})
	if err != nil {
		return nil, ClassifyReadError(err, "destination Deployment")
	}
	var deployment appsv1.Deployment
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(dep.Object, &deployment); err != nil {
		return nil, ErrActionNotApplicable("Cannot inspect destination Deployment", err)
	}
	if deployment.DeletionTimestamp != nil || deployment.UID == "" || (deployment.Spec.Replicas != nil && *deployment.Spec.Replicas == 0) || !labels.SelectorFromSet(after).Matches(labels.Set(deployment.Spec.Template.Labels)) {
		return nil, ErrActionNotApplicable("The destination must be an active Deployment whose Pod template matches the new selector", nil)
	}
	template := corev1.Pod{Spec: deployment.Spec.Template.Spec}
	if err := checkRoutingPorts(svc, &template, "Deployment template"); err != nil {
		return nil, err
	}

	// Values differ on exactly one existing key. Read the disjoint sets in one snapshot.
	unchanged := maps.Clone(after)
	delete(unchanged, params.Key)
	selector, err := metav1.LabelSelectorAsSelector(&metav1.LabelSelector{MatchLabels: unchanged, MatchExpressions: []metav1.LabelSelectorRequirement{{Key: params.Key, Operator: metav1.LabelSelectorOpIn, Values: []string{svc.Spec.Selector[params.Key], params.Value}}}})
	if err != nil {
		return nil, ErrActionNotApplicable("Cannot compare Service selectors", err)
	}
	const limit = 500
	list, err := client.Resource(corev1.SchemeGroupVersion.WithResource("pods")).Namespace(svc.Namespace).List(ctx, metav1.ListOptions{LabelSelector: selector.String(), Limit: limit})
	if err != nil {
		return nil, ClassifyReadError(err, "Pods for Service routing review")
	}
	if list.GetContinue() != "" || len(list.Items) > limit {
		return nil, ErrActionNotApplicable("Routing review is limited to 500 matching Pods", nil)
	}
	current, proposed := map[string]string{}, map[string]string{}
	replicaSets := map[string]types.UID{}
	for i := range list.Items {
		var pod corev1.Pod
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(list.Items[i].Object, &pod); err != nil || pod.UID == "" {
			return nil, ErrActionNotApplicable("Cannot establish matching Pod identity", err)
		}
		if pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		ready := current
		if pod.Labels[params.Key] == params.Value {
			// A Pending or unready Pod can start receiving traffic after approval.
			owner := metav1.GetControllerOf(&pod)
			if owner == nil || owner.Kind != "ReplicaSet" || owner.APIVersion != "apps/v1" || owner.UID == "" || len(validation.IsDNS1123Subdomain(owner.Name)) != 0 {
				return nil, ErrActionNotApplicable("Proposed Pod "+pod.Name+" has no verifiable ReplicaSet controller", nil)
			}
			if _, ok := replicaSets[owner.Name]; !ok {
				if len(replicaSets) >= 10 {
					return nil, ErrActionNotApplicable("Routing review is limited to 10 destination ReplicaSets", nil)
				}
				rs, err := client.Resource(apps.WithResource("replicasets")).Namespace(svc.Namespace).Get(ctx, owner.Name, metav1.GetOptions{})
				if err != nil {
					return nil, ClassifyReadError(err, "destination ReplicaSet")
				}
				controller := metav1.GetControllerOf(rs)
				if rs.GetDeletionTimestamp() != nil || controller == nil || controller.Kind != "Deployment" || controller.APIVersion != "apps/v1" || controller.Name != deployment.Name || controller.UID != deployment.UID {
					return nil, ErrActionNotApplicable(fmt.Sprintf("Proposed Pod %s does not belong to Deployment %s", pod.Name, params.Deployment), nil)
				}
				replicaSets[owner.Name] = rs.GetUID()
			}
			if owner.UID != replicaSets[owner.Name] {
				return nil, ErrActionNotApplicable("Proposed Pod "+pod.Name+" refers to a replaced ReplicaSet", nil)
			}
			if err := checkRoutingPorts(svc, &pod, "Pod "+pod.Name); err != nil {
				return nil, err
			}
			ready = proposed
		}
		if pod.Status.Phase == corev1.PodRunning && pod.Status.PodIP != "" && slices.ContainsFunc(pod.Status.Conditions, func(c corev1.PodCondition) bool { return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue }) {
			ready[string(pod.UID)] = pod.Name
		}
	}
	if len(proposed) == 0 {
		return nil, ErrActionNotApplicable("The proposed selector matches no Ready Pods", nil)
	}
	return &ServiceRoutingImpact{Deployment: deployment.Name, deploymentUID: string(deployment.UID), CurrentReadyPods: sampleRoutingPods(current), ProposedReadyPods: sampleRoutingPods(proposed)}, nil
}

func checkRoutingPorts(svc *corev1.Service, pod *corev1.Pod, source string) error {
	for i := range svc.Spec.Ports {
		port := &svc.Spec.Ports[i]
		if !k8s.PodDeclaresServicePort(pod, port) {
			return ErrActionNotApplicable(fmt.Sprintf("%s lacks a declared target for Service port %d", source, port.Port), nil)
		}
	}
	return nil
}

func sampleRoutingPods(pods map[string]string) RoutingPodSample {
	names := make([]string, 0, len(pods))
	for _, name := range pods {
		names = append(names, name)
	}
	sort.Strings(names)

	return RoutingPodSample{Count: len(names), Names: names[:min(len(names), 10)], ready: pods}
}
