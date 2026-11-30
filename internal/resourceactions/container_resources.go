package resourceactions

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"strconv"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func init() {
	registerEngineActions(registerContainerResourcesAction)
}

type containerResourcePair struct {
	Request      string
	Limit        string
	RequestValue int64
	LimitValue   int64
	HasRequest   bool
	HasLimit     bool
}

func (p containerResourcePair) String() string {
	request := p.Request
	if !p.HasRequest {
		request = "unset"
	}
	limit := p.Limit
	if !p.HasLimit {
		limit = "unset"
	}
	return "request=" + request + ", limit=" + limit
}

func (p containerResourcePair) equal(other containerResourcePair) bool {
	return p.HasRequest == other.HasRequest &&
		p.HasLimit == other.HasLimit &&
		p.Request == other.Request &&
		p.Limit == other.Limit
}

func (p containerResourcePair) wire() containerResourcePairWire {
	var out containerResourcePairWire
	if p.HasRequest {
		v := p.Request
		out.Request = &v
	}
	if p.HasLimit {
		v := p.Limit
		out.Limit = &v
	}
	return out
}

func (p containerResourcePair) digestMap() map[string]any {
	var reqVal, limVal any
	if p.HasRequest {
		reqVal = p.Request
	}
	if p.HasLimit {
		limVal = p.Limit
	}
	return map[string]any{
		"request": reqVal,
		"limit":   limVal,
	}
}

type containerResourcePairWire struct {
	Request *string `json:"request"`
	Limit   *string `json:"limit"`
}

type containerResourcesPreviewDetail struct {
	Container string                    `json:"container"`
	Resource  string                    `json:"resource"`
	Before    containerResourcePairWire `json:"before"`
	After     containerResourcePairWire `json:"after"`
	Rollout   string                    `json:"rollout"`
	Notes     []string                  `json:"notes,omitempty"`
}

type preparedContainerResourcesState struct {
	gvr        schema.GroupVersionResource
	apiVersion string
	targetUID  string
	live       *unstructured.Unstructured
	params     pkgactions.ContainerResourcesParams
	desired    containerResourcePair
}

func registerContainerResourcesAction(e *Engine) error {
	def, err := e.newAction(pkgactions.ActionDeploymentSetContainerResources)
	if err != nil {
		return err
	}
	def.Permissions = targetGetPatchPermissions("apps", "deployments")
	def.ValidateGuard = requireStrategyGuard(def.ID, PreconditionResourceVersion)

	def.Prepare = func(ctx context.Context, call ActionCall, rawParams any) (*PreparedAction, error) {
		params := rawParams.(pkgactions.ContainerResourcesParams)
		gvr, apiVersion, live, uid, err := fetchDynamicTarget(ctx, def, call)
		if err != nil {
			return nil, err
		}
		targetDesc := fmt.Sprintf("Deployment %s/%s", call.Target.Namespace, call.Target.Name)
		if !live.GetDeletionTimestamp().IsZero() {
			return nil, ErrActionNotApplicable(targetDesc+" is terminating", nil)
		}

		paused, _, err := readBoolField(live.Object, "spec", "paused")
		if err != nil {
			return nil, ErrActionNotApplicable(targetDesc+" has an unreadable /spec/paused field", err)
		}
		if paused {
			return nil, ErrActionNotApplicable(targetDesc+" is paused; resume it before changing container resources", nil)
		}

		for _, key := range []string{"requests", "limits"} {
			val, found, readErr := unstructured.NestedFieldNoCopy(live.Object, "spec", "template", "spec", "resources", key, params.Resource)
			if readErr != nil {
				return nil, ErrActionNotApplicable(targetDesc+" has an unreadable Pod-level resources field", readErr)
			}
			if found && val != nil {
				return nil, ErrActionNotApplicable(
					fmt.Sprintf("%s already sets Pod-level %s.%s; review that budget before resizing one container", targetDesc, key, params.Resource),
					nil,
				)
			}
		}

		containerIdx, containerMap, err := findRegularContainer(live, params.Container, targetDesc)
		if err != nil {
			return nil, err
		}
		before, err := readContainerResourcePair(containerMap, params.Container, params.Resource, targetDesc)
		if err != nil {
			return nil, err
		}

		after := before
		if params.Request != "" {
			canon, scaled, parseErr := pkgactions.ParseDesiredResourceQuantity(params.Request, params.Resource)
			if parseErr != nil {
				return nil, ErrInvalidRequest("parameters.request: " + parseErr.Error())
			}
			after.Request = canon
			after.RequestValue = scaled
			after.HasRequest = true
		}
		if params.Limit != "" {
			if !after.HasRequest {
				return nil, ErrActionNotApplicable(
					fmt.Sprintf("include an explicit %s request with this limit; Kubernetes otherwise defaults a new Pod's request to its limit", params.Resource),
					nil,
				)
			}
			canon, scaled, parseErr := pkgactions.ParseDesiredResourceQuantity(params.Limit, params.Resource)
			if parseErr != nil {
				return nil, ErrInvalidRequest("parameters.limit: " + parseErr.Error())
			}
			after.Limit = canon
			after.LimitValue = scaled
			after.HasLimit = true
		}
		if after.HasRequest && after.HasLimit && after.RequestValue > after.LimitValue {
			return nil, ErrActionNotApplicable(
				fmt.Sprintf("the resulting %s request %s exceeds the limit %s; adjust the request and limit together", params.Resource, after.Request, after.Limit),
				nil,
			)
		}

		replicas, err := readNormalizedReplicas(live.Object, targetDesc)
		if err != nil {
			return nil, err
		}
		strategy, err := readOptionalMapField(live.Object, "spec", "strategy")
		if err != nil {
			return nil, ErrActionNotApplicable(targetDesc+" has an unreadable /spec/strategy field", err)
		}
		strategyType := ""
		if rawType, ok := strategy["type"]; ok && rawType != nil {
			s, ok := rawType.(string)
			if !ok {
				return nil, ErrActionNotApplicable(targetDesc+" has an unreadable /spec/strategy/type field", nil)
			}
			strategyType = s
		}

		target := pkgactions.ResolvedTarget{
			Namespace:  call.Target.Namespace,
			Name:       call.Target.Name,
			UID:        uid,
			APIVersion: apiVersion,
		}
		objRef := targetObjectRef(apiVersion, "Deployment", call.Target.Namespace, call.Target.Name, uid)
		noop := before.equal(after)

		var changes []pkgactions.Change
		if !noop {
			deltas := make([]pkgactions.Delta, 0, 2)
			if before.HasRequest != after.HasRequest || before.Request != after.Request {
				var beforeVal any
				if before.HasRequest {
					beforeVal = before.Request
				}
				deltas = append(deltas, pkgactions.Delta{
					Path:   k8score.JSONPointer("spec", "template", "spec", "containers", strconv.Itoa(containerIdx), "resources", "requests", params.Resource),
					Before: beforeVal,
					After:  after.Request,
				})
			}
			if before.HasLimit != after.HasLimit || before.Limit != after.Limit {
				var beforeVal any
				if before.HasLimit {
					beforeVal = before.Limit
				}
				deltas = append(deltas, pkgactions.Delta{
					Path:   k8score.JSONPointer("spec", "template", "spec", "containers", strconv.Itoa(containerIdx), "resources", "limits", params.Resource),
					Before: beforeVal,
					After:  after.Limit,
				})
			}
			changes = []pkgactions.Change{{
				Object:     objRef,
				ChangeType: pkgactions.ChangeTypeUpdate,
				Deltas:     deltas,
			}}
		} else {
			changes = []pkgactions.Change{}
		}

		rolloutNote, notes := buildContainerResourcesGuidance(params, before, after, replicas, strategyType, noop)
		label := resourceDimensionLabel(params.Resource)
		summary := fmt.Sprintf("Set container %q %s on %s from %s to %s. %s", params.Container, label, targetDesc, before, after, rolloutNote)
		if noop {
			summary = fmt.Sprintf("Container %q %s on %s is already %s (no-op)", params.Container, label, targetDesc, after)
		}

		digestParams := map[string]any{
			"container": params.Container,
			"resource":  params.Resource,
		}
		if params.Request != "" {
			digestParams["request"] = params.Request
		}
		if params.Limit != "" {
			digestParams["limit"] = params.Limit
		}

		return &PreparedAction{
			Target:  target,
			Summary: summary,
			Changes: changes,
			Detail: containerResourcesPreviewDetail{
				Container: params.Container,
				Resource:  params.Resource,
				Before:    before.wire(),
				After:     after.wire(),
				Rollout:   rolloutNote,
				Notes:     notes,
			},
			Preconditions: []Precondition{{
				Object:          objRef,
				Strategy:        PreconditionResourceVersion,
				UID:             uid,
				ResourceVersion: live.GetResourceVersion(),
			}},
			DigestInput: buildDigestInput(def, target, digestParams, changes, map[string]any{
				"container": params.Container,
				"resource":  params.Resource,
				"before":    before.digestMap(),
				"after":     after.digestMap(),
				"noop":      noop,
				"replicas":  replicas,
				"strategy":  strategy,
				"paused":    false,
			}),
			Noop:         noop,
			TargetObject: live,
			State: preparedContainerResourcesState{
				gvr:        gvr,
				apiVersion: apiVersion,
				targetUID:  uid,
				live:       live.DeepCopy(),
				params:     params,
				desired:    after,
			},
		}, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, _ string, pres []Precondition, _ string) (*ExecuteResult, error) {
		st := prepared.State.(preparedContainerResourcesState)
		pre := pres[0]
		targetDesc := fmt.Sprintf("Deployment %s/%s", call.Target.Namespace, call.Target.Name)

		body, err := buildContainerResourcesStrategicMergePatch(pre.UID, pre.ResourceVersion, st.params)
		if err != nil {
			return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to build container resources patch", err)
		}
		updated, err := call.Client.Resource(st.gvr).Namespace(call.Target.Namespace).Patch(
			ctx, call.Target.Name, types.StrategicMergePatchType, body, metav1.PatchOptions{},
		)
		if err != nil {
			return nil, ClassifyRVGuardedWriteError(err, targetDesc)
		}
		if !confirmContainerResourcesStored(st.live, updated, st.targetUID, pre.ResourceVersion, st.params, st.desired) {
			return nil, ErrDispatchUnknown("Kubernetes accepted the container resources write for "+targetDesc+" but did not confirm the expected stored spec", nil)
		}
		return &ExecuteResult{
			Outcome: pkgactions.OutcomeApplied,
			Effects: singleObjectEffect(st.apiVersion, "Deployment", updated),
		}, nil
	}

	return e.Register(def)
}

func resourceDimensionLabel(dimension string) string {
	if dimension == "cpu" {
		return "CPU"
	}
	return dimension
}

func findRegularContainer(obj *unstructured.Unstructured, name, targetDesc string) (int, map[string]any, error) {
	raw, found, err := unstructured.NestedFieldNoCopy(obj.Object, "spec", "template", "spec", "containers")
	if err != nil {
		return -1, nil, ErrActionNotApplicable(targetDesc+" has an unreadable spec.template.spec.containers field", err)
	}
	if !found || raw == nil {
		return -1, nil, ErrActionNotApplicable(fmt.Sprintf("%s has no regular container named %q", targetDesc, name), nil)
	}
	containers, ok := raw.([]any)
	if !ok {
		return -1, nil, ErrActionNotApplicable(targetDesc+" spec.template.spec.containers must be a list", nil)
	}
	matchIdx := -1
	var match map[string]any
	for i, item := range containers {
		container, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if container["name"] == name {
			if match != nil {
				return -1, nil, ErrActionNotApplicable(fmt.Sprintf("%s has multiple regular containers named %q", targetDesc, name), nil)
			}
			matchIdx = i
			match = container
		}
	}
	if match == nil {
		return -1, nil, ErrActionNotApplicable(fmt.Sprintf("%s has no regular container named %q", targetDesc, name), nil)
	}
	return matchIdx, match, nil
}

func readContainerResourcePair(container map[string]any, containerName, dimension, targetDesc string) (containerResourcePair, error) {
	var pair containerResourcePair
	for _, field := range []struct {
		key   string
		canon *string
		val   *int64
		has   *bool
	}{
		{"requests", &pair.Request, &pair.RequestValue, &pair.HasRequest},
		{"limits", &pair.Limit, &pair.LimitValue, &pair.HasLimit},
	} {
		raw, found, err := unstructured.NestedFieldNoCopy(container, "resources", field.key, dimension)
		if err != nil {
			return pair, ErrActionNotApplicable(fmt.Sprintf("%s container %q has an unreadable resources.%s.%s field", targetDesc, containerName, field.key, dimension), err)
		}
		if !found || raw == nil {
			continue
		}
		s, ok := raw.(string)
		if !ok {
			return pair, ErrActionNotApplicable(fmt.Sprintf("%s container %q resources.%s.%s must be a string quantity", targetDesc, containerName, field.key, dimension), nil)
		}
		canon, scaled, err := pkgactions.ParseLiveResourceQuantity(s, dimension)
		if err != nil {
			return pair, ErrActionNotApplicable(fmt.Sprintf("%s container %q resources.%s.%s: %v", targetDesc, containerName, field.key, dimension, err), err)
		}
		*field.canon = canon
		*field.val = scaled
		*field.has = true
	}
	return pair, nil
}

func buildContainerResourcesGuidance(
	params pkgactions.ContainerResourcesParams,
	before, after containerResourcePair,
	replicas int64,
	strategyType string,
	noop bool,
) (string, []string) {
	if noop {
		return "No change; no Deployment rollout will start.", nil
	}

	rollout := "Changing the Pod template starts a Deployment rollout."
	if replicas == 0 {
		rollout = "The Deployment has zero replicas. Future Pods use the new template when it scales up."
	} else if strategyType == "Recreate" {
		rollout = "The Recreate rollout stops existing Pods before starting replacements. Expect a service interruption."
	}

	label := resourceDimensionLabel(params.Resource)
	var notes []string
	if before.HasRequest != after.HasRequest || before.Request != after.Request {
		notes = append(notes, buildRequestGuidanceNotes(params, before, after, label, replicas)...)
	}
	if before.HasLimit != after.HasLimit || before.Limit != after.Limit {
		if params.Resource == "cpu" {
			notes = append(notes, "A container that reaches its CPU limit is throttled.")
		} else {
			notes = append(notes, "Compare actual memory usage with the new limit. Exceeding it can OOM-kill the container.")
		}
	}
	if before.HasLimit && (!before.HasRequest || before.Request == before.Limit) && (!after.HasRequest || !after.HasLimit || after.Request != after.Limit) {
		notes = append(notes, "If current Pods have Guaranteed QoS, splitting request and limit can make replacements Burstable.")
	}
	if replicas == 0 {
		notes = append(notes, "Check admission and readiness when the Deployment scales up.")
	} else {
		notes = append(notes, "Pod admission can change or reject replacements. Check rollout readiness and events.")
	}
	return rollout, notes
}

func buildRequestGuidanceNotes(
	params pkgactions.ContainerResourcesParams,
	before, after containerResourcePair,
	label string,
	replicas int64,
) []string {
	notes := []string{"The request can change scheduling and node capacity requirements."}
	hasPrev := before.HasRequest
	prevCanon := before.Request
	prevValue := before.RequestValue
	if !hasPrev && before.HasLimit {
		hasPrev = true
		prevCanon = before.Limit
		prevValue = before.LimitValue
		notes = append(notes, fmt.Sprintf("Where admission inherited the prior %s limit as the request, the previous effective request was %s.", label, prevCanon))
	}
	if !hasPrev || prevValue == 0 {
		return append(notes, "Setting the request can change utilization-based HPA decisions.")
	}
	delta := after.RequestValue - prevValue
	if delta == 0 {
		return append(notes, "The explicit request equals the inherited value.")
	}
	amount, utilization := "more", "lowers"
	if delta < 0 {
		delta, amount, utilization = -delta, "less", "raises"
	}
	if replicas > 0 && delta <= math.MaxInt64/replicas {
		notes = append(notes, fmt.Sprintf("Across %d desired replicas, %s requests %s %s %s before surge or admission changes.",
			replicas, params.Container, pkgactions.CanonicalResourceValue(delta*replicas, params.Resource), amount, label))
	}
	return append(notes, "At the same usage, this "+utilization+" measured utilization for an HPA using this "+label+" request.")
}

// Strategic merge on a native Deployment merges containers by name. An RFC
// 7396 merge patch with this array would replace every other container.
func buildContainerResourcesStrategicMergePatch(uid, resourceVersion string, params pkgactions.ContainerResourcesParams) ([]byte, error) {
	if uid == "" || resourceVersion == "" {
		return nil, fmt.Errorf("uid and resourceVersion preconditions are required")
	}
	settings := map[string]any{}
	if params.Request != "" {
		settings["requests"] = map[string]any{params.Resource: params.Request}
	}
	if params.Limit != "" {
		settings["limits"] = map[string]any{params.Resource: params.Limit}
	}
	patch := map[string]any{
		"metadata": map[string]any{
			"uid":             uid,
			"resourceVersion": resourceVersion,
		},
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"containers": []any{
						map[string]any{
							"name":      params.Container,
							"resources": settings,
						},
					},
				},
			},
		},
	}
	return json.Marshal(patch)
}

func confirmContainerResourcesStored(
	live, stored *unstructured.Unstructured,
	expectedUID, sentRV string,
	params pkgactions.ContainerResourcesParams,
	desired containerResourcePair,
) bool {
	if live == nil || stored == nil || string(stored.GetUID()) != expectedUID {
		return false
	}
	if stored.GetResourceVersion() == "" || stored.GetResourceVersion() == sentRV {
		return false
	}
	if live.GetGeneration() > 0 && stored.GetGeneration() <= live.GetGeneration() {
		return false
	}
	_, gotContainer, err := findRegularContainer(stored, params.Container, "Deployment")
	if err != nil {
		return false
	}
	actual, err := readContainerResourcePair(gotContainer, params.Container, params.Resource, "Deployment")
	if err != nil || !actual.equal(desired) {
		return false
	}
	return preservesContainerResourcesSpec(live, stored, gotContainer, params.Container, params.Resource)
}

// Compare the complete spec, including unknown native fields. The selected
// quantities were compared semantically already, so adopt Kubernetes' returned
// spelling for those approved positions before comparing everything else.
func preservesContainerResourcesSpec(before, stored *unstructured.Unstructured, gotContainer map[string]any, containerName, dimension string) bool {
	expected := before.DeepCopy()
	_, wantContainer, err := findRegularContainer(expected, containerName, "Deployment")
	if err != nil {
		return false
	}
	for _, key := range []string{"requests", "limits"} {
		value, found, err := unstructured.NestedString(gotContainer, "resources", key, dimension)
		if err != nil {
			return false
		}
		if found {
			if err := unstructured.SetNestedField(wantContainer, value, "resources", key, dimension); err != nil {
				return false
			}
		}
	}
	return reflect.DeepEqual(expected.Object["spec"], stored.Object["spec"])
}
