package resourceactions

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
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
	def, err := e.newAction(pkgactions.ActionServiceRouteToDeployment)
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
		local := spec.InternalTrafficPolicy != nil && *spec.InternalTrafficPolicy == corev1.ServiceInternalTrafficPolicyLocal
		if spec.Type != corev1.ServiceTypeClusterIP || spec.ClusterIP == "" || spec.ClusterIP == corev1.ClusterIPNone ||
			len(spec.ExternalIPs) > 0 || len(spec.IPFamilies) > 1 || len(spec.ClusterIPs) > 1 || spec.PublishNotReadyAddresses || local {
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
			inputs["current"] = impact.currentByOwner
			inputs["proposed"] = impact.ProposedReadyPods.ready
			inputs["deploymentUID"] = impact.deploymentUID
			inputs["deploymentGeneration"] = impact.generation
			inputs["podControllers"] = impact.controllers
			prepared.Detail = impact
			prepared.Summary = impact.summary()
			warning := "This redirects traffic. Verify the destination and test requests after applying. Changes to the workload or matching Pods may require another review."
			if impact.ProposedReadyPods.Count < impact.CurrentReadyCount {
				warning = "Fewer Ready Pods would receive traffic. Check capacity before applying. " + warning
			}
			prepared.Warnings = []pkgactions.Warning{{Code: "routing_change", Severity: pkgactions.WarningSeverityWarn, Message: warning}}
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

// RoutingPodSample caps the public names without truncating the identities bound to approval.
type RoutingPodSample struct {
	Count int      `json:"count"`
	Names []string `json:"names"`
	ready map[string]string
}

type ServiceRoutingImpact struct {
	Deployment          string            `json:"deployment"`
	CurrentSelector     map[string]string `json:"currentSelector"`
	ProposedSelector    map[string]string `json:"proposedSelector"`
	CurrentReadyCount   int               `json:"currentReadyCount"`
	CurrentBackends     []string          `json:"currentBackends"`
	currentByOwner      map[string]int
	ProposedReadyPods   RoutingPodSample `json:"proposedReadyPods"`
	UnreadyProposedPods int              `json:"unreadyProposedPods"`
	deploymentUID       string
	generation          int64
	controllers         map[string]string // All active proposed Pod UIDs to verified ReplicaSet UIDs.
}

func (i *ServiceRoutingImpact) summary() string {
	before, after := i.CurrentReadyCount, i.ProposedReadyPods
	s := fmt.Sprintf("Matching Ready Pods would change from %d to %d. ", before, after.Count)
	if before > 0 {
		s += fmt.Sprintf("Current matches include %s. ", strings.Join(i.CurrentBackends[:min(2, len(i.CurrentBackends))], ", "))
	}
	s += fmt.Sprintf("Proposed matches for Deployment %s include %s", i.Deployment, strings.Join(after.Names[:min(2, after.Count)], ", "))
	if after.Count > 2 {
		s += fmt.Sprintf(" and %d more", after.Count-2)
	}
	s += "."
	if i.UnreadyProposedPods > 0 {
		s += fmt.Sprintf(" Other matching Pods without a Ready address: %d.", i.UnreadyProposedPods)
	}
	return s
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
	address, err := netip.ParseAddr(svc.Spec.ClusterIP)
	if err != nil {
		return nil, ErrActionNotApplicable("Cannot determine the Service address family", err)
	}
	currentByOwner := map[string]int{}
	currentNames := map[string]string{}
	currentCount := 0
	proposed := map[string]string{}
	controllers := map[string]string{}
	replicaSets := map[string]types.UID{}
	reader := client.Resource(apps.WithResource("replicasets")).Namespace(svc.Namespace)
	for i := range list.Items {
		var pod corev1.Pod
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(list.Items[i].Object, &pod); err != nil || pod.UID == "" {
			return nil, ErrActionNotApplicable("Cannot establish matching Pod identity", err)
		}
		if pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		owner := metav1.GetControllerOf(&pod)
		if pod.Labels[params.Key] != params.Value {
			// Replacing one source Pod under the same controller does not change
			// the cutover. A capacity or owner change does require another review.
			if readyForService(&pod, address) {
				id, name := string(pod.UID), "Pod/"+pod.Name
				if owner != nil && owner.UID != "" && len(validation.IsDNS1123Subdomain(owner.Name)) == 0 {
					switch owner.Kind {
					case "ReplicaSet", "StatefulSet", "DaemonSet", "Job", "ReplicationController":
						id, name = string(owner.UID), owner.Kind+"/"+owner.Name
					}
				}
				currentByOwner[id]++
				currentNames[id] = name
				currentCount++
			}
			continue
		}

		// A Pending or unready Pod can start receiving traffic after approval.
		if err := verifyRoutingOwner(ctx, pod.Name, owner, &deployment, reader, replicaSets); err != nil {
			return nil, err
		}
		controllers[string(pod.UID)] = string(owner.UID)
		if err := checkRoutingPorts(svc, &pod, "Pod "+pod.Name); err != nil {
			return nil, err
		}
		if readyForService(&pod, address) {
			proposed[string(pod.UID)] = pod.Name
		}
	}
	if len(proposed) == 0 {
		return nil, ErrActionNotApplicable("The proposed selector matches no Ready Pods with a usable Service address", nil)
	}
	return &ServiceRoutingImpact{
		Deployment: deployment.Name, deploymentUID: string(deployment.UID), generation: deployment.Generation,
		CurrentSelector: svc.Spec.Selector, ProposedSelector: after,
		CurrentReadyCount: currentCount, CurrentBackends: sampleRoutingPods(currentNames).Names, currentByOwner: currentByOwner,
		ProposedReadyPods:   sampleRoutingPods(proposed),
		UnreadyProposedPods: len(controllers) - len(proposed), controllers: controllers,
	}, nil
}

func readyForService(pod *corev1.Pod, address netip.Addr) bool {
	if pod.Status.Phase != corev1.PodRunning || !slices.ContainsFunc(pod.Status.Conditions, func(c corev1.PodCondition) bool { return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue }) {
		return false
	}
	// A single-stack Service can select a Pod on a dual-stack cluster.
	matches := func(ip string) bool { a, err := netip.ParseAddr(ip); return err == nil && a.Is4() == address.Is4() }
	return matches(pod.Status.PodIP) || slices.ContainsFunc(pod.Status.PodIPs, func(ip corev1.PodIP) bool { return matches(ip.IP) })
}

func verifyRoutingOwner(ctx context.Context, podName string, owner *metav1.OwnerReference, deployment *appsv1.Deployment, reader dynamic.ResourceInterface, replicaSets map[string]types.UID) error {

	if owner == nil || owner.Kind != "ReplicaSet" || owner.APIVersion != "apps/v1" || owner.UID == "" || len(validation.IsDNS1123Subdomain(owner.Name)) != 0 {
		return ErrActionNotApplicable("Proposed Pod "+podName+" has no verifiable ReplicaSet controller", nil)
	}
	if _, ok := replicaSets[owner.Name]; !ok {
		if len(replicaSets) >= 10 {
			return ErrActionNotApplicable("Routing review is limited to 10 destination ReplicaSets", nil)
		}
		rs, err := reader.Get(ctx, owner.Name, metav1.GetOptions{})
		if err != nil {
			return ClassifyReadError(err, "destination ReplicaSet")
		}
		controller := metav1.GetControllerOf(rs)
		if rs.GetDeletionTimestamp() != nil || controller == nil || controller.Kind != "Deployment" || controller.APIVersion != "apps/v1" || controller.Name != deployment.Name || controller.UID != deployment.UID {
			return ErrActionNotApplicable(fmt.Sprintf("Proposed Pod %s does not belong to Deployment %s", podName, deployment.Name), nil)
		}
		replicaSets[owner.Name] = rs.GetUID()
	}
	if owner.UID != replicaSets[owner.Name] {
		return ErrActionNotApplicable("Proposed Pod "+podName+" refers to a replaced ReplicaSet", nil)
	}
	return nil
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
