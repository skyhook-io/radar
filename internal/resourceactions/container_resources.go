package resourceactions

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/skyhook-io/radar/internal/integration"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

const (
	ErrCodeResourceContainerMissing    = "resource_container_missing"
	ErrCodeResourceQuantityUnsupported = "resource_quantity_unsupported"
	ErrCodeResourcePodBudget           = "resource_pod_budget"
	ErrCodeResourceRequestRequired     = "resource_request_required"
	ErrCodeResourceRequestExceedsLimit = "resource_request_exceeds_limit"
)

type containerResourcesTarget struct {
	Container string `json:"container"`
	Resource  string `json:"resource"`
}

type containerResourceChange struct {
	pkgactions.ContainerResourcesParams
}

func reviewDeploymentContainerResources(_ Entry, _ *unstructured.Unstructured, in ReviewInput) (PreparedReview, error) {
	params, ok := in.Params.(pkgactions.ContainerResourcesParams)
	if !ok {
		return PreparedReview{}, fmt.Errorf("setContainerResources requires ContainerResourcesParams, got %T", in.Params)
	}
	change := containerResourceChange{ContainerResourcesParams: params}
	return PreparedReview{
		Field:                change.field(),
		ExecuteParameters:    params,
		DigestMaterial:       []any{params},
		TokenMismatchMessage: "the Deployment, its version or the proposed resource settings changed. Read the current container settings and replica count before reviewing again",
		Plan: func(live *unstructured.Unstructured, review *PreparedReview) error {
			before, err := change.values(live)
			if err != nil {
				return err
			}
			after, effect, err := change.plan(live, before)
			if err != nil {
				return err
			}
			if before == after {
				msg := "the target is already in the requested state"
				if in.Execute {
					msg = "the reviewed value is already present; no new write was sent. Check the live resource for its outcome"
				}
				return newError(http.StatusConflict, pkgactions.ErrCodeActionUnchanged, msg, "no-write", nil)
			}

			review.Before, review.After, review.Effect = before, after, effect
			facts := containerResourcesTarget{Container: params.Container, Resource: params.Resource}
			review.PreviewChange = struct {
				pkgactions.FieldChange
				containerResourcesTarget
			}{
				FieldChange:              pkgactions.FieldChange{Field: review.Field, Before: before, After: after, Effect: effect},
				containerResourcesTarget: facts,
			}
			review.ExecuteResult = func(_ *unstructured.Unstructured, base pkgactions.FieldChangeResult) any {
				base.Effect = "Kubernetes stored the reviewed Deployment template. Read the rollout and replacement Pods to verify scheduling, readiness and the original symptom."
				return struct {
					pkgactions.FieldChangeResult
					containerResourcesTarget
				}{FieldChangeResult: base, containerResourcesTarget: facts}
			}
			review.Execute = func(ctx context.Context, client dynamic.Interface, gvr schema.GroupVersionResource, live *unstructured.Unstructured) (*unstructured.Unstructured, string, error) {
				return change.apply(ctx, client, gvr, live, after)
			}
			return nil
		},
	}, nil
}

func (c containerResourceChange) apply(ctx context.Context, client dynamic.Interface, gvr schema.GroupVersionResource, live *unstructured.Unstructured, desired pkgactions.ContainerResourcePair) (*unstructured.Unstructured, string, error) {
	patch := c.patch(string(live.GetUID()))
	stored, err := integration.ApplyVersionedPatch(ctx, client, gvr, live, types.StrategicMergePatchType, patch)
	if err != nil {
		return nil, "", classifyKubernetesError(err, true)
	}
	actual, err := c.values(stored)
	if err != nil || actual != desired || stored.GetUID() != live.GetUID() {
		message := "Kubernetes accepted the request but did not return the reviewed value; check the live resource"
		if err == nil && stored.GetUID() == live.GetUID() {
			message = fmt.Sprintf("Kubernetes accepted the request but returned %s = %v at resourceVersion %s. Inspect the live resource", c.field(), actual, stored.GetResourceVersion())
		}
		return nil, "", newError(http.StatusConflict, pkgactions.ErrCodeActionNotStored, message, "reviewed-value-not-confirmed", err)
	}
	if stored.GetResourceVersion() == "" || stored.GetResourceVersion() == live.GetResourceVersion() {
		return nil, "", newError(http.StatusBadGateway, pkgactions.ErrCodeActionUnconfirmed, "Kubernetes returned no new resource version. Inspect the live Deployment before taking further action", "unconfirmed", nil)
	}
	if !c.preservesSpec(live, stored) {
		return nil, "", newError(http.StatusConflict, pkgactions.ErrCodeActionNotStored, "Kubernetes also changed other Deployment settings. Inspect the stored Pod template and rollout before taking further action", "reviewed-value-not-confirmed", nil)
	}
	if live.GetGeneration() > 0 && stored.GetGeneration() <= live.GetGeneration() {
		return nil, "", newError(http.StatusBadGateway, pkgactions.ErrCodeActionUnconfirmed, "Kubernetes returned the requested value without an advancing workload generation. Inspect the live workload before taking further action", "unconfirmed", nil)
	}
	return stored, "stored", nil
}

func (c containerResourceChange) field() string {
	return "spec.template.spec.containers[name=" + strconv.Quote(c.Container) + "].resources"
}

func (c containerResourceChange) container(obj *unstructured.Unstructured) (map[string]any, error) {
	raw, _, err := unstructured.NestedFieldNoCopy(obj.Object, "spec", "template", "spec", "containers")
	if err != nil {
		return nil, err
	}
	containers, _ := raw.([]any)
	for _, item := range containers {
		container, ok := item.(map[string]any)
		if ok && container["name"] == c.Container {
			return container, nil
		}
	}
	return nil, newError(
		http.StatusConflict,
		ErrCodeResourceContainerMissing,
		fmt.Sprintf("Deployment has no regular container named %q. Inspect its current container names", c.Container),
		"no-write",
		nil,
	)
}

func (c containerResourceChange) values(obj *unstructured.Unstructured) (pkgactions.ContainerResourcePair, error) {
	target, err := c.container(obj)
	if err != nil {
		return pkgactions.ContainerResourcePair{}, err
	}
	var pair pkgactions.ContainerResourcePair
	for _, item := range []struct {
		name  string
		value *pkgactions.ContainerResourceValue
	}{{"requests", &pair.Request}, {"limits", &pair.Limit}} {
		raw, found, err := unstructured.NestedString(target, "resources", item.name, c.Resource)
		if err != nil {
			return pair, err
		}
		if found {
			*item.value, err = liveResourceValue(raw, c.Resource)
			if err != nil {
				return pair, newError(
					http.StatusConflict,
					ErrCodeResourceQuantityUnsupported,
					fmt.Sprintf("%s.%s in container %q: %v", item.name, c.Resource, c.Container, err),
					"no-write",
					err,
				)
			}
		}
	}
	return pair, nil
}

func (c containerResourceChange) plan(obj *unstructured.Unstructured, before pkgactions.ContainerResourcePair) (pkgactions.ContainerResourcePair, string, error) {
	paused, _, err := unstructured.NestedBool(obj.Object, "spec", "paused")
	if err != nil {
		return before, "", err
	}
	if paused {
		return before, "", newError(http.StatusConflict, pkgactions.ErrCodeWorkloadPaused, "the Deployment is paused. Resume it before changing container resources", "no-write", nil)
	}
	for _, name := range []string{"requests", "limits"} {
		_, found, err := unstructured.NestedFieldNoCopy(obj.Object, "spec", "template", "spec", "resources", name, c.Resource)
		if err != nil {
			return before, "", err
		}
		if found {
			return before, "", newError(
				http.StatusConflict,
				ErrCodeResourcePodBudget,
				fmt.Sprintf("the Pod template already sets Pod-level %s.%s. Review that budget before resizing one container", name, c.Resource),
				"no-write",
				nil,
			)
		}
	}
	after := before
	if c.Request != "" {
		after.Request = c.Request
	}
	if c.Limit != "" {
		if after.Request == "" {
			return before, "", newError(
				http.StatusConflict,
				ErrCodeResourceRequestRequired,
				fmt.Sprintf("include an explicit %s request with this limit. A new Pod can otherwise default its request to its limit", c.Resource),
				"no-write",
				nil,
			)
		}
		after.Limit = c.Limit
	}
	if after.Request != "" && after.Limit != "" {
		req, lim := resource.MustParse(string(after.Request)), resource.MustParse(string(after.Limit))
		if req.Cmp(lim) > 0 {
			return before, "", newError(
				http.StatusConflict,
				ErrCodeResourceRequestExceedsLimit,
				fmt.Sprintf("the resulting %s request %s exceeds the limit %s. Adjust the request and limit together", c.Resource, after.Request, after.Limit),
				"no-write",
				nil,
			)
		}
	}
	replicas, known, err := unstructured.NestedInt64(obj.Object, "spec", "replicas")
	if err != nil {
		return before, "", err
	}
	strategy, _, err := unstructured.NestedString(obj.Object, "spec", "strategy", "type")
	if err != nil {
		return before, "", err
	}
	effect := "Changing the Pod template starts a Deployment rollout."
	if known && replicas == 0 {
		effect = "The Deployment has zero replicas. Future Pods use the new template when it scales up."
	} else if strategy == "Recreate" {
		effect = "The Recreate rollout stops existing Pods before starting replacements. Expect a service interruption."
	}
	label := c.Resource
	if c.Resource == "cpu" {
		label = "CPU"
	}
	if after.Request != before.Request {
		effect += c.requestEffect(before, after, label, replicas)
	}
	if after.Limit != before.Limit {
		if c.Resource == "cpu" {
			effect += " A container that reaches its CPU limit is throttled."
		} else {
			effect += " Compare actual memory usage with the new limit. Exceeding it can OOM-kill the container."
		}
	}
	if before.Limit != "" && (before.Request == before.Limit || before.Request == "") && after.Request != after.Limit {
		effect += " If current Pods have Guaranteed QoS, splitting request and limit can make replacements Burstable."
	}
	if known && replicas == 0 {
		effect += " Check admission and readiness when the Deployment scales up."
	} else {
		effect += " Pod admission can change or reject replacements. Check rollout readiness and events."
	}
	return after, effect, nil
}

func (c containerResourceChange) requestEffect(before, after pkgactions.ContainerResourcePair, label string, replicas int64) string {
	effect := " The request can change scheduling and node capacity requirements."
	previous := before.Request
	if previous == "" && before.Limit != "" {
		previous = before.Limit
		effect += fmt.Sprintf(" Where admission inherited the prior %s limit as the request, the previous effective request was %s.", label, previous)
	}
	if previous == "" || previous == "0" {
		return effect + " Setting the request can change utilization-based HPA decisions."
	}
	old, next := resource.MustParse(string(previous)), resource.MustParse(string(after.Request))
	scale := resource.Scale(0)
	if c.Resource == "cpu" {
		scale = resource.Milli
	}
	delta := next.ScaledValue(scale) - old.ScaledValue(scale)
	if delta == 0 {
		return effect + " The explicit request equals the inherited value."
	}
	amount, utilization := "more", "lowers"
	if delta < 0 {
		delta, amount, utilization = -delta, "less", "raises"
	}
	if replicas > 0 && delta <= math.MaxInt64/replicas {
		effect += fmt.Sprintf(" Across %d desired replicas, %s requests %s %s %s before surge or admission changes.", replicas, c.Container, pkgactions.CanonicalResourceValue(delta*replicas, c.Resource), amount, label)
	}
	return effect + " At the same usage, this " + utilization + " measured utilization for an HPA using this " + label + " request."
}

// Strategic merge on a native Deployment merges containers by name. An RFC
// 7396 merge patch with this array would replace every other container.
func (c containerResourceChange) patch(uid string) map[string]any {
	settings := map[string]any{}
	if c.Request != "" {
		settings["requests"] = map[string]any{c.Resource: string(c.Request)}
	}
	if c.Limit != "" {
		settings["limits"] = map[string]any{c.Resource: string(c.Limit)}
	}
	return map[string]any{
		"metadata": map[string]any{"uid": uid},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
			"containers": []any{map[string]any{"name": c.Container, "resources": settings}},
		}}},
	}
}

// Compare the complete spec, including unknown native fields. The selected
// quantities were compared semantically already. Use Kubernetes' returned
// spelling for those approved positions when checking everything else.
func (c containerResourceChange) preservesSpec(before, stored *unstructured.Unstructured) bool {
	expected := before.DeepCopy()
	want, err := c.container(expected)
	if err != nil {
		return false
	}
	got, err := c.container(stored)
	if err != nil {
		return false
	}
	for _, key := range []string{"requests", "limits"} {
		value, found, err := unstructured.NestedString(got, "resources", key, c.Resource)
		if err != nil {
			return false
		}
		if found {
			if err := unstructured.SetNestedField(want, value, "resources", key, c.Resource); err != nil {
				return false
			}
		}
	}
	return reflect.DeepEqual(expected.Object["spec"], stored.Object["spec"])
}

// Kubernetes may return a different valid unit than the desired input. Limit
// exponent size before invoking arbitrary-precision arithmetic, even on reads.
var liveQuantityExponent = regexp.MustCompile(`[eE]([+-]?[0-9]+)$`)

func liveResourceValue(raw, dimension string) (pkgactions.ContainerResourceValue, error) {
	if len(raw) > 64 {
		return "", errors.New("live resource quantity exceeds the supported range")
	}
	if exponent := liveQuantityExponent.FindStringSubmatch(raw); exponent != nil && len(strings.TrimLeft(exponent[1], "+-")) > 2 {
		return "", errors.New("live resource exponent exceeds the supported range")
	}
	q, err := resource.ParseQuantity(raw)
	if err != nil || q.Sign() < 0 {
		return "", errors.New("Kubernetes returned an invalid resource quantity")
	}
	scale := resource.Scale(0)
	bound := resource.NewQuantity(math.MaxInt64, resource.DecimalSI)
	if dimension == "cpu" {
		scale = resource.Milli
		bound = resource.NewMilliQuantity(math.MaxInt64, resource.DecimalSI)
	}
	if _, exact := q.AsScale(scale); !exact || q.Cmp(*bound) > 0 {
		return "", fmt.Errorf("live %s cannot be represented exactly in millicores or bytes", dimension)
	}
	return pkgactions.CanonicalResourceValue(q.ScaledValue(scale), dimension), nil
}
