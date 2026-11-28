package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/integration"
	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/rollouts"
	"github.com/skyhook-io/radar/pkg/workloadrestart"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	kjson "sigs.k8s.io/json"
)

// An omitted version tolerates status updates. Explicit empty/null values must
// not accidentally downgrade a caller's exact-version review to that mode.
type optionalWorkloadVersion string

func (v *optionalWorkloadVersion) UnmarshalJSON(data []byte) error {
	var value string
	if err := json.Unmarshal(data, &value); err != nil || strings.TrimSpace(value) == "" {
		return errors.New("expectedResourceVersion must be a nonempty string")
	}
	*v = optionalWorkloadVersion(value)
	return nil
}

type workloadActionInput struct {
	Action                  string                  `json:"action"`
	Parameters              json.RawMessage         `json:"parameters,omitempty"`
	UID                     string                  `json:"uid,omitempty"`
	ReviewToken             string                  `json:"reviewToken,omitempty"`
	ExpectedResourceVersion optionalWorkloadVersion `json:"expectedResourceVersion,omitempty"`
	RequireUserIdentity     bool                    `json:"requireUserIdentity,omitempty"`
}

type scaleActionParameters struct {
	Replicas *int32 `json:"replicas"`
}

type labelActionParameters struct {
	LabelKey   string  `json:"labelKey"`
	LabelValue *string `json:"labelValue"`
}

type containerResourcesActionParameters struct {
	Container workloadResourceValue `json:"container"`
	Resource  workloadResourceValue `json:"resource"`
	Request   workloadResourceValue `json:"request,omitempty"`
	Limit     workloadResourceValue `json:"limit,omitempty"`
}

type restartExecuteParameters struct {
	RestartAt string `json:"restartAt"`
}

type workloadActionView struct {
	Container               string                   `json:"container,omitempty"`
	Resource                string                   `json:"resource,omitempty"`
	Action                  string                   `json:"action"`
	Kind                    string                   `json:"kind"`
	Namespace               string                   `json:"namespace"`
	Name                    string                   `json:"name"`
	UID                     string                   `json:"uid"`
	ResourceVersion         string                   `json:"resourceVersion"`
	Generation              int64                    `json:"generation,omitempty"`
	ReviewToken             string                   `json:"reviewToken"`
	Field                   string                   `json:"field"`
	Before                  any                      `json:"before"`
	After                   any                      `json:"after"`
	Effect                  string                   `json:"effect"`
	RoutingImpact           *serviceRoutingImpact    `json:"routingImpact,omitempty"`
	DeploymentServiceImpact *deploymentServiceImpact `json:"deploymentServiceImpact,omitempty"`
}

// workloadActionField represents a closed set of actions. No resource, patch
// path, or arbitrary arguments are accepted from the client.
type workloadActionField struct {
	resources *containerResourceChange
	gvr       schema.GroupVersionResource
	kind      string
	path      []string
	after     any
	effect    string
}

// Shared by the reviewer access check, preview and execution.
var reviewedActionsByKind = map[string][]string{
	"Deployment":  {"scale", "restart", "pause", "resume", "setPodTemplateLabel", "setContainerResources"},
	"StatefulSet": {"scale", "restart"},
	"DaemonSet":   {"restart"},
	"Rollout":     {"scale", "restart"},
	"CronJob":     {"suspend", "resume"},
	"Service":     {"setServiceSelectorLabel"},
}

func decodeWorkloadActionParameters(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("parameters must be a JSON object")
	}
	fieldErrors, err := kjson.UnmarshalStrict(trimmed, dst)
	if err != nil || len(fieldErrors) > 0 {
		return fmt.Errorf("invalid parameters: %s", errors.Join(append(fieldErrors, err)...))
	}
	return nil
}

func reviewedActionTarget(kind, action string) (workloadActionField, error) {
	var field workloadActionField
	b, ok := resourceid.BuiltinForName(kind)
	if ok {
		field.gvr = schema.GroupVersionResource{Group: b.Group, Version: b.Version, Resource: b.Resource}
		field.kind = b.Kind
	} else if k8score.NormalizeWorkloadKind(strings.ToLower(kind)) == "rollouts" {
		field.gvr = rollouts.GVR
		field.kind = "Rollout"
	}
	if slices.Contains(reviewedActionsByKind[field.kind], action) {
		return field, nil
	}
	return field, fmt.Errorf("action %q is not supported on %q", action, kind)
}

func resolveWorkloadAction(kind string, in workloadActionInput, execute bool, now time.Time) (workloadActionField, error) {
	field, err := reviewedActionTarget(kind, in.Action)
	if err != nil {
		return field, err
	}
	if execute {
		digest, err := hex.DecodeString(in.ReviewToken)
		if strings.TrimSpace(in.UID) == "" || err != nil || len(digest) != sha256.Size {
			return field, errors.New("execution requires the uid and reviewToken returned by preview")
		}
	} else if in.UID != "" || in.ReviewToken != "" || in.ExpectedResourceVersion != "" {
		return field, errors.New("preview accepts only the action and its parameters")
	}
	switch {
	case in.Action == "setContainerResources":
		var params containerResourcesActionParameters
		if err := decodeWorkloadActionParameters(in.Parameters, &params); err != nil {
			return field, err
		}
		change, err := resolveContainerResources(params)
		if err != nil {
			return field, err
		}
		field.resources = change
	case in.Action == "setPodTemplateLabel", in.Action == "setServiceSelectorLabel":
		var params labelActionParameters
		if err := decodeWorkloadActionParameters(in.Parameters, &params); err != nil {
			return field, err
		}
		if len(validation.IsQualifiedName(params.LabelKey)) != 0 || params.LabelValue == nil || len(validation.IsValidLabelValue(*params.LabelValue)) != 0 {
			return field, errors.New("the action requires a valid Kubernetes labelKey and labelValue")
		}
		if field.kind == "Deployment" {
			if params.LabelKey == "pod-template-hash" {
				return field, errors.New("pod-template-hash is assigned by the Deployment controller")
			}
			field.path = []string{"spec", "template", "metadata", "labels", params.LabelKey}
			field.effect = "Changing the Pod template starts a Deployment rollout. Wait for the new Pods to become Ready before changing a Service selector."
		} else {
			field.path = []string{"spec", "selector", params.LabelKey}
			field.effect = "The EndpointSlice controller reconciles Service backends to the new selector. Check published endpoints after the change."
		}
		field.after = *params.LabelValue
	case in.Action == "scale":
		var params scaleActionParameters
		if err := decodeWorkloadActionParameters(in.Parameters, &params); err != nil {
			return field, err
		}
		if params.Replicas == nil || *params.Replicas < 0 || *params.Replicas > 10000 {
			return field, errors.New("scale requires replicas between 0 and 10000")
		}
		field.path = []string{"spec", "replicas"}
		field.after = int64(*params.Replicas)
		field.effect = "The workload controller reconciles the requested replica count."
		if *params.Replicas == 0 {
			field.effect = "The workload controller scales this workload to zero Pods."
		}
	case (in.Action == "pause" || in.Action == "resume") && field.kind == "Deployment":
		if len(bytes.TrimSpace(in.Parameters)) != 0 {
			return field, fmt.Errorf("action %q does not accept parameters", in.Action)
		}
		field.path = []string{"spec", "paused"}
		field.after = in.Action == "pause"
		field.effect = "The Deployment controller resumes processing pending rollout changes."
		if in.Action == "pause" {
			field.effect = "New Deployment rollout changes wait until the Deployment is resumed. Existing Pods keep running."
		}
	case (in.Action == "suspend" || in.Action == "resume") && field.kind == "CronJob":
		if len(bytes.TrimSpace(in.Parameters)) != 0 {
			return field, fmt.Errorf("action %q does not accept parameters", in.Action)
		}
		field.path = []string{"spec", "suspend"}
		field.after = in.Action == "suspend"
		field.effect = "Scheduled Jobs can run again. Kubernetes may start missed Jobs according to the CronJob deadline."
		if in.Action == "suspend" {
			field.effect = "The CronJob stops scheduling new Jobs. Jobs already running continue."
		}
	case in.Action == "restart":
		layout := time.RFC3339Nano
		field.path = []string{"spec", "template", "metadata", "annotations", "kubectl.kubernetes.io/restartedAt"}
		if field.kind == "Rollout" {
			layout = time.RFC3339
			field.path = []string{"spec", rollouts.RestartAtField}
		}
		marker := now.UTC().Format(layout)
		if execute {
			var params restartExecuteParameters
			if err := decodeWorkloadActionParameters(in.Parameters, &params); err != nil {
				return field, err
			}
			t, err := time.Parse(layout, params.RestartAt)
			// Different Radar replicas can serve preview and execute. Keep a
			// minute for ordinary clock skew without accepting scheduled restarts.
			if err != nil || t.UTC().Format(layout) != params.RestartAt || t.After(now.Add(time.Minute)) {
				return field, errors.New("restartAt must be the UTC restart marker returned by preview")
			}
			marker = params.RestartAt
		} else if len(bytes.TrimSpace(in.Parameters)) != 0 {
			return field, errors.New("restart preview does not accept parameters")
		}
		field.after = marker
		field.effect = "The workload controller rolls Pods using its configured update strategy."
		if field.kind == "Rollout" {
			field.effect = "Argo Rollouts replaces Pods created before the reviewed restart time."
		}
	default:
		return field, fmt.Errorf("action %q is not supported on %q", in.Action, kind)
	}
	return field, nil
}

func (f workloadActionField) value(obj *unstructured.Unstructured) (any, error) {
	if f.resources != nil {
		return f.resources.values(obj)
	}
	v, found, err := unstructured.NestedFieldNoCopy(obj.Object, f.path...)
	if err != nil {
		return nil, err
	}
	switch f.after.(type) {
	case bool:
		// apps/v1 omits paused:false; CronJobs also default to running.
		if !found || v == nil {
			return false, nil
		}
		if value, ok := v.(bool); ok {
			return value, nil
		}
	case int64:
		if !found || v == nil {
			return nil, nil
		}
		if value, ok := v.(int64); ok {
			return value, nil
		}
	case string:
		if !found || v == nil {
			return nil, nil
		}
		if value, ok := v.(string); ok {
			return value, nil
		}
	}
	return nil, fmt.Errorf("unexpected type for %s on %s", strings.Join(f.path, "."), f.kind)
}

// The digest is a stale-review check, not an authorization credential. Hub owns
// the human decision. Exclude observed status so a rollout progressing during
// review does not itself invalidate the intended write. Keep the spec and its
// ownership: a target can be adopted between preview and execution.
func (f workloadActionField) reviewToken(obj *unstructured.Unstructured, action, connectionID string) (string, error) {
	var materialOwners []metav1.ManagedFieldsEntry
	for _, owner := range obj.GetManagedFields() {
		if owner.Subresource == "status" {
			continue
		}
		owner.Time = nil
		materialOwners = append(materialOwners, owner)
	}
	material := []any{
		connectionID, f.gvr, obj.GetNamespace(), obj.GetName(), obj.GetUID(),
		obj.GetGeneration(), obj.Object["spec"], obj.GetLabels(), obj.GetAnnotations(),
		obj.GetOwnerReferences(), materialOwners, action, f.path, f.after,
	}
	if f.resources != nil {
		material = append(material, f.resources)
	}
	digest, err := json.Marshal(material)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(digest)
	return hex.EncodeToString(sum[:]), nil
}

func (f workloadActionField) review(obj *unstructured.Unstructured, action, token string) (workloadActionView, error) {
	before, err := f.value(obj)
	if err != nil {
		return workloadActionView{}, err
	}
	var container, dimension string
	if f.resources != nil {
		container, dimension = f.resources.Container, f.resources.Resource
		f.after, f.effect, err = f.resources.plan(obj, before.(containerResourcePair))
		if err != nil {
			return workloadActionView{}, err
		}
	}
	field := strings.Join(f.path, ".")
	if f.resources != nil {
		field = f.resources.field()
	}
	if action == "setPodTemplateLabel" || action == "setServiceSelectorLabel" {
		field = strings.Join(f.path[:len(f.path)-1], ".") + "[" + strconv.Quote(f.path[len(f.path)-1]) + "]"
	}
	if action == "restart" && f.kind != "Rollout" {
		field = `spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"]`
	}
	return workloadActionView{
		Container: container, Resource: dimension, Action: action, Kind: f.kind, Namespace: obj.GetNamespace(), Name: obj.GetName(),
		UID: string(obj.GetUID()), ResourceVersion: obj.GetResourceVersion(),
		Generation:  max(obj.GetGeneration(), 0),
		ReviewToken: token, Field: field, Before: before, After: f.after, Effect: f.effect,
	}, nil
}

func (s *Server) handleWorkloadActionPreview(w http.ResponseWriter, r *http.Request) {
	s.workloadAction(w, r, chi.URLParam(r, "kind"), false)
}

func (s *Server) handleWorkloadActionExecute(w http.ResponseWriter, r *http.Request) {
	s.workloadAction(w, r, chi.URLParam(r, "kind"), true)
}

func (s *Server) handleServiceActionPreview(w http.ResponseWriter, r *http.Request) {
	s.workloadAction(w, r, "Service", false)
}

func (s *Server) handleServiceActionExecute(w http.ResponseWriter, r *http.Request) {
	s.workloadAction(w, r, "Service", true)
}

func (s *Server) workloadActionScope(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	ns, name := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	if len(validation.IsDNS1123Label(ns)) != 0 || len(validation.IsDNS1123Subdomain(name)) != 0 {
		s.writeError(w, http.StatusBadRequest, "a valid namespace and resource name are required")
		return "", "", false
	}
	if failure := outsideNamespacePin(ns); failure != nil {
		s.writeErrorCode(w, readStatusFor(failure.code), string(failure.code), failure.message)
		return "", "", false
	}
	return ns, name, true
}

func (s *Server) readWorkloadActionInput(w http.ResponseWriter, r *http.Request, in any) bool {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2048))
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			s.writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
		} else {
			s.writeError(w, http.StatusBadRequest, "could not read request body")
		}
		return false
	}
	fieldErrors, err := kjson.UnmarshalStrict(data, in)
	if err != nil || len(fieldErrors) > 0 {
		s.writeError(w, http.StatusBadRequest, "invalid workload action: "+errors.Join(append(fieldErrors, err)...).Error())
		return false
	}
	return true
}

func (s *Server) requireWorkloadActionUser(w http.ResponseWriter, r *http.Request) bool {
	user := auth.UserFromContext(r.Context())
	if !s.authConfig.Enabled() || user == nil || strings.TrimSpace(user.Username) == "" || user.System || pkgauth.IsReservedPrincipal(user.Username) || pkgauth.IsBackgroundUsername(user.Username) || (pkgauth.UserTokenMode() && user.Token == "") {
		s.writeErrorCode(w, http.StatusForbidden, "workload_action_user_required", "this reviewed change requires an authenticated Kubernetes user")
		return false
	}
	return true
}

// Both endpoints use the captured connection and caller's live Kubernetes
// identity. Preview issues only GET. Execute applies one reviewed field using
// the UID and current resourceVersion at the API server, with no blind retry.
func (s *Server) workloadAction(w http.ResponseWriter, r *http.Request, kind string, execute bool) {
	ns, name, ok := s.workloadActionScope(w, r)
	if !ok {
		return
	}
	var in workloadActionInput
	if !s.readWorkloadActionInput(w, r, &in) {
		return
	}
	field, err := resolveWorkloadAction(kind, in, execute, time.Now())
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if in.RequireUserIdentity && !s.requireWorkloadActionUser(w, r) {
		return
	}
	if field.kind == "Service" && chi.URLParam(r, "kind") != "" {
		s.writeError(w, http.StatusBadRequest, "use the Service action endpoint for a Service selector change")
		return
	}
	client := s.getDynamicClientForRequest(r)
	if client == nil {
		s.writeErrorCode(w, http.StatusServiceUnavailable, errCodeClusterUnavailable, "cluster client unavailable")
		return
	}
	audit := auth.AuditActionDetails{Action: in.Action, Kind: field.kind, Group: field.gvr.Group, Namespace: ns, Name: name, SelectedUID: in.UID, Source: "reviewed-action", Outcome: "no-write"}
	if execute {
		if field.resources != nil {
			audit.Container = field.resources.Container
			audit.ResourceDimension = field.resources.Resource
		}
		defer func() { auth.AuditLogAction(r, audit) }()
	}
	obj, err := client.Resource(field.gvr).Namespace(ns).Get(r.Context(), name, metav1.GetOptions{})
	if err != nil {
		s.writeWorkloadActionError(w, err, false)
		return
	}
	if obj.GetUID() == "" || obj.GetResourceVersion() == "" || obj.GetName() != name || obj.GetNamespace() != ns || obj.GetKind() != field.kind {
		s.writeError(w, http.StatusBadGateway, "Kubernetes returned a resource without the requested identity or version")
		return
	}
	if !obj.GetDeletionTimestamp().IsZero() {
		s.writeErrorCode(w, http.StatusConflict, errCodeWorkloadTerminating, "the workload is being deleted")
		return
	}
	// In-cluster replicas can serve the same Hub-bound cluster. The Hub binds
	// the cluster ID to its approval. Desktop connections can switch locally.
	var connectionID string
	if connectionIdentityPublished() {
		connectionID = k8s.ConnectionFrom(r.Context()).ID()
	}
	token, err := field.reviewToken(obj, in.Action, connectionID)
	if err != nil {
		s.writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	// A changed resource plan must report a stale review before interpreting
	// the replacement spec, including when someone already set one desired key.
	if execute && field.resources != nil && (string(obj.GetUID()) != in.UID || (in.ExpectedResourceVersion != "" && string(in.ExpectedResourceVersion) != obj.GetResourceVersion()) || in.ReviewToken != token) {
		s.writeErrorCode(w, http.StatusConflict, errCodeWorkloadChanged, "the Deployment, its version or the proposed resource settings changed. Read the current container settings and replica count before reviewing again")
		return
	}
	view, err := field.review(obj, in.Action, token)
	if err != nil {
		var refusal *integration.ActionError
		if errors.As(err, &refusal) {
			s.writeErrorCode(w, refusal.Status, refusal.Code, refusal.Message)
			return
		}
		s.writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	if execute && view.UID == in.UID && view.Before == view.After {
		s.writeErrorCode(w, http.StatusConflict, "workload_action_unchanged", "the reviewed value is already present; no new write was sent. Check the live resource for its outcome")
		return
	}
	if execute && (view.UID != in.UID || (in.ExpectedResourceVersion != "" && string(in.ExpectedResourceVersion) != view.ResourceVersion)) {
		s.writeErrorCode(w, http.StatusConflict, errCodeWorkloadChanged, "the target identity or exact version has changed. Inspect the live resource before considering another change")
		return
	}
	if in.Action == "setServiceSelectorLabel" && view.Before != view.After {
		impact, err := previewServiceRouting(r.Context(), client, obj, field.path[len(field.path)-1], field.after.(string))
		if err != nil {
			s.writeRoutingError(w, err)
			return
		}
		if impact.ProposedReadyPods.Count == 0 {
			s.writeErrorCode(w, http.StatusConflict, "routing_no_ready_pods", "the proposed selector currently matches zero Ready Pods; wait for the intended Pods to become Ready or change the selector")
			return
		}
		view.RoutingImpact = impact
		view.ReviewToken = impact.bindReview(view.ReviewToken)
	}
	if in.Action == "setPodTemplateLabel" && view.Before != view.After {
		impact, err := previewDeploymentServices(r.Context(), client, obj, field.path[len(field.path)-1], field.after.(string), view.ReviewToken)
		if err != nil {
			s.writeRoutingError(w, err)
			return
		}
		view.DeploymentServiceImpact = impact
		view.ReviewToken = impact.token
	}
	if execute && view.ReviewToken != in.ReviewToken {
		if view.RoutingImpact != nil || view.DeploymentServiceImpact != nil {
			s.writeErrorCode(w, http.StatusConflict, "routing_review_changed", "the reviewed target, selector or backing Pods changed. Preview again to inspect the current routing impact")
		} else {
			s.writeErrorCode(w, http.StatusConflict, errCodeWorkloadChanged, "the target or proposed change differs from the reviewed action; inspect the live workload before considering another change")
		}
		return
	}
	if in.Action == "restart" {
		if err := k8score.CheckReviewedRestart(obj); err != nil {
			code := errCodeRestartNotApplicable
			if errors.Is(err, k8score.ErrRestartPaused) {
				code = errCodeWorkloadPaused
			}
			s.writeErrorCode(w, http.StatusConflict, code, err.Error())
			return
		}
	}
	if view.Before == view.After {
		s.writeErrorCode(w, http.StatusConflict, "workload_action_unchanged", "the target is already in the requested state")
		return
	}
	if previous, ok := view.Before.(string); ok && field.kind == "Rollout" && in.Action == "restart" {
		if prior, err := time.Parse(time.RFC3339, previous); err == nil {
			marker, _ := time.Parse(time.RFC3339, view.After.(string))
			if !marker.After(prior) {
				s.writeErrorCode(w, http.StatusConflict, "workload_action_unchanged", "the existing rollout restart cutoff already covers the requested time")
				return
			}
		}
	}

	if !execute {
		s.writeJSON(w, view)
		return
	}
	patch := map[string]any{"metadata": map[string]any{"uid": view.UID}}
	patchType := types.MergePatchType
	if field.resources != nil {
		patch = field.resources.patch(view.UID)
		patchType = types.StrategicMergePatchType
	} else if err := unstructured.SetNestedField(patch, field.after, field.path...); err != nil {
		log.Printf("[workload-action] Failed to prepare reviewed patch for %s/%s: %v", ns, name, err)
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	stored, err := integration.ApplyVersionedPatch(r.Context(), client, field.gvr, obj, patchType, patch)
	if err != nil {
		audit.Outcome = s.writeWorkloadActionError(w, err, true)
		return
	}
	actual, err := field.value(stored)
	if err != nil || actual != view.After || stored.GetUID() != obj.GetUID() {
		audit.Outcome = "reviewed-value-not-confirmed"
		message := "Kubernetes accepted the request but did not return the reviewed value; check the live resource"
		if err == nil && stored.GetUID() == obj.GetUID() {
			message = fmt.Sprintf("Kubernetes accepted the request but returned %s = %v at resourceVersion %s. Inspect the live resource", view.Field, actual, stored.GetResourceVersion())
		}
		s.writeErrorCode(w, http.StatusConflict, "workload_action_not_stored", message)
		return
	}
	if field.resources != nil && (stored.GetResourceVersion() == "" || stored.GetResourceVersion() == view.ResourceVersion) {
		audit.Outcome = "unconfirmed"
		s.writeErrorCode(w, http.StatusBadGateway, "workload_action_unconfirmed", "Kubernetes returned no new resource version. Inspect the live Deployment before taking further action")
		return
	}
	if field.resources != nil && !field.resources.preservesSpec(obj, stored) {
		audit.Outcome = "reviewed-value-not-confirmed"
		s.writeErrorCode(w, http.StatusConflict, "workload_action_not_stored", "Kubernetes also changed other Deployment settings. Inspect the stored Pod template and rollout before taking further action")
		return
	}
	if in.Action == "setServiceSelectorLabel" || in.Action == "setPodTemplateLabel" {
		parentPath := field.path[:len(field.path)-1]
		expected, _, readErr := unstructured.NestedStringMap(obj.Object, parentPath...)
		if expected == nil {
			expected = map[string]string{}
		}
		expected[field.path[len(field.path)-1]] = field.after.(string)
		actualLabels, _, storedErr := unstructured.NestedStringMap(stored.Object, parentPath...)
		if readErr != nil || storedErr != nil || !maps.Equal(expected, actualLabels) {
			audit.Outcome = "reviewed-value-not-confirmed"
			s.writeErrorCode(w, http.StatusConflict, "workload_action_not_stored", "Kubernetes returned additional changes to the reviewed labels. Inspect the full live selector or Pod template before taking further action")
			return
		}
	}
	storedGeneration := max(stored.GetGeneration(), 0)
	if (field.gvr.Group == "apps" || field.gvr.Group == "batch") && view.Generation > 0 && storedGeneration <= view.Generation {
		audit.Outcome = "unconfirmed"
		s.writeErrorCode(w, http.StatusBadGateway, "workload_action_unconfirmed", "Kubernetes returned the requested value without an advancing workload generation. Inspect the live workload before taking further action")
		return
	}
	audit.Outcome = "stored"
	view.Generation = storedGeneration
	view.ResourceVersion = stored.GetResourceVersion()
	if field.resources != nil {
		view.Effect = "Kubernetes stored the reviewed Deployment template. Read the rollout and replacement Pods to verify scheduling, readiness and the original symptom."
	}
	s.writeJSON(w, view)
}

func (s *Server) writeWorkloadActionError(w http.ResponseWriter, err error, attemptedWrite bool) string {
	var status apierrors.APIStatus
	switch {
	case apierrors.IsNotFound(err):
		s.writeErrorCode(w, http.StatusNotFound, errCodeWorkloadNotFound, "the workload was not found")
	case apierrors.IsConflict(err) || workloadrestart.IsImmutableUID(err):
		s.writeErrorCode(w, http.StatusConflict, errCodeWorkloadChanged, "Kubernetes rejected the change as conflicting; refresh the preview")
	case errors.As(err, &status) && status.Status().Code >= 400 && status.Status().Code < 500 && status.Status().Code != http.StatusRequestTimeout:
		s.writeError(w, int(status.Status().Code), err.Error())
	case attemptedWrite:
		code := http.StatusBadGateway
		if errors.Is(err, context.DeadlineExceeded) || apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err) {
			code = http.StatusGatewayTimeout
		}
		s.writeErrorCode(w, code, "workload_action_unconfirmed", "Kubernetes did not confirm whether it applied the change. Inspect the live workload before taking further action: "+err.Error())
		return "unconfirmed"
	default:
		s.writeError(w, http.StatusBadGateway, "the live workload could not be read: "+err.Error())
	}
	return "rejected"
}
