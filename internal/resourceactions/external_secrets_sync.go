package resourceactions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func init() {
	registerEngineActions(registerExternalSecretsSyncActions)
}

const externalSecretsForceSyncAnnotation = "external-secrets.io/force-sync"

var externalSecretsForceSyncPath = []string{"metadata", "annotations", externalSecretsForceSyncAnnotation}

type externalSecretsSyncSpec struct {
	id       ActionID
	resource string
	// noEffect returns why a sync request would change nothing, or "".
	noEffect func(live map[string]any, spec map[string]any) string
	describe func(live *unstructured.Unstructured, spec map[string]any) (string, []pkgactions.Warning)
}

type preparedExternalSecretsSyncState struct {
	gvr              schema.GroupVersionResource
	apiVersion       string
	targetUID        string
	priorRequestedAt string
}

func registerExternalSecretsSyncActions(e *Engine) error {
	for _, spec := range []externalSecretsSyncSpec{
		{
			id:       pkgactions.ActionExternalSecretSync,
			resource: "externalsecrets",
			noEffect: func(live, spec map[string]any) string {
				return externalSecretSyncNoEffect(spec, trueReadyReason(live))
			},
			describe: describeExternalSecretSync,
		},
		{
			id:       pkgactions.ActionPushSecretSync,
			resource: "pushsecrets",
			noEffect: func(_, _ map[string]any) string { return "" },
			describe: describePushSecretSync,
		},
	} {
		def, err := buildExternalSecretsSyncAction(e, spec)
		if err != nil {
			return err
		}
		if err := e.Register(def); err != nil {
			return err
		}
	}
	return nil
}

func buildExternalSecretsSyncAction(e *Engine, sync externalSecretsSyncSpec) (ActionDefinition, error) {
	def, err := e.newAction(sync.id)
	if err != nil {
		return ActionDefinition{}, err
	}
	ptr := k8score.JSONPointer(externalSecretsForceSyncPath...)
	def.Permissions = targetGetPatchPermissions(def.Key.Group, sync.resource)
	def.ValidateGuard = requireStrategyGuard(def.ID, PreconditionResourceVersion)
	def.ResolveGVR = resolveServedGVR(def.Key.Group, def.Key.Kind, sync.resource)

	def.Prepare = func(ctx context.Context, call ActionCall, _ any) (*PreparedAction, error) {
		gvr, apiVersion, live, uid, err := fetchDynamicTarget(ctx, def, call)
		if err != nil {
			return nil, err
		}
		targetDesc := formatTargetDesc(def.Key.Kind, call.Target.Namespace, call.Target.Name)
		if !live.GetDeletionTimestamp().IsZero() {
			return nil, ErrActionNotApplicable(targetDesc+" is terminating", nil)
		}
		spec, err := readOptionalMapField(live.Object, "spec")
		if err != nil || len(spec) == 0 {
			return nil, ErrActionNotApplicable(targetDesc+" does not define a valid spec", err)
		}
		if reason := sync.noEffect(live.Object, spec); reason != "" {
			return nil, ErrActionNotApplicable(targetDesc+": "+reason, nil)
		}
		specHash, err := canonicalSHA256(spec)
		if err != nil {
			return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to hash target spec", err)
		}
		priorRequestedAt, err := readRequestAnnotation(live, externalSecretsForceSyncPath, targetDesc)
		if err != nil {
			return nil, err
		}

		target := pkgactions.ResolvedTarget{
			Namespace:  call.Target.Namespace,
			Name:       call.Target.Name,
			UID:        uid,
			APIVersion: apiVersion,
		}
		objRef := targetObjectRef(apiVersion, def.Key.Kind, call.Target.Namespace, call.Target.Name, uid)
		change := func(after any) []pkgactions.Change {
			return []pkgactions.Change{{
				Object:     objRef,
				ChangeType: pkgactions.ChangeTypeUpdate,
				Deltas:     []pkgactions.Delta{{Path: ptr, Before: nil, After: after}},
			}}
		}
		summary, warnings := sync.describe(live, spec)
		operation := map[string]any{"operation": "sync", "specHash": specHash}
		// A warning depends on this owner, so a change of owner needs a new review.
		if owner := clusterPushSecretOwner(live); owner != "" {
			operation["clusterPushSecret"] = owner
		}

		return &PreparedAction{
			Target:   target,
			Summary:  summary,
			Changes:  change(generatedAtExecute),
			Warnings: warnings,
			Preconditions: []Precondition{{
				Object:          objRef,
				Strategy:        PreconditionResourceVersion,
				UID:             uid,
				ResourceVersion: live.GetResourceVersion(),
			}},
			DigestInput:  buildDigestInput(def, target, map[string]any{}, change(nil), operation),
			TargetObject: live,
			State: preparedExternalSecretsSyncState{
				gvr:              gvr,
				apiVersion:       apiVersion,
				targetUID:        uid,
				priorRequestedAt: priorRequestedAt,
			},
		}, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, _ string, pres []Precondition, _ string) (*ExecuteResult, error) {
		st := prepared.State.(preparedExternalSecretsSyncState)
		requestedAt := nextRequestTimestamp(call.Now, st.priorRequestedAt)
		body, err := json.Marshal(map[string]any{
			"metadata": map[string]any{
				"uid":             pres[0].UID,
				"resourceVersion": pres[0].ResourceVersion,
				"annotations":     map[string]any{externalSecretsForceSyncAnnotation: requestedAt},
			},
		})
		if err != nil {
			return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to build sync patch", err)
		}
		targetDesc := formatTargetDesc(def.Key.Kind, call.Target.Namespace, call.Target.Name)
		updated, err := call.Client.Resource(st.gvr).Namespace(call.Target.Namespace).Patch(
			ctx, call.Target.Name, types.MergePatchType, body, metav1.PatchOptions{},
		)
		if err != nil {
			return nil, ClassifyRVGuardedWriteError(err, targetDesc)
		}
		if !confirmRequestAnnotationStored(updated, externalSecretsForceSyncPath, st.targetUID, requestedAt) {
			return nil, ErrDispatchUnknown("Kubernetes accepted the write for "+targetDesc+" but did not confirm the expected sync request annotation", nil)
		}
		return &ExecuteResult{
			Outcome: pkgactions.OutcomeApplied,
			Effects: singleObjectEffect(st.apiVersion, def.Key.Kind, updated),
		}, nil
	}

	return def, nil
}

// externalSecretSyncNoEffect returns why a sync request would change nothing,
// or "" when it could. readyReason is the reason of a True Ready condition:
// while the object is failing, the operator may still retry whatever the
// refresh policy says, so nothing is refused. The UI applies the same rule with
// the same sentences; testdata/external_secrets_sync.json tests both.
func externalSecretSyncNoEffect(spec map[string]any, readyReason string) string {
	if readyReason != "SecretSynced" && readyReason != "ResourceSynced" {
		return ""
	}
	immutable, _, _ := unstructured.NestedBool(spec, "target", "immutable")
	if immutable && readyReason == "SecretSynced" {
		return "spec.target.immutable is on, so the operator never changes this Secret after creating it."
	}
	policy, _, _ := unstructured.NestedString(spec, "refreshPolicy")
	switch policy {
	case "CreatedOnce":
		return "refreshPolicy is CreatedOnce, so the operator syncs once and ignores sync requests. Change refreshPolicy to sync again."
	case "", "Periodic":
		raw, _, _ := unstructured.NestedString(spec, "refreshInterval")
		if interval, err := time.ParseDuration(raw); err == nil && interval <= 0 {
			return "refreshInterval is 0, so the operator syncs once and ignores sync requests. Set an interval, or refreshPolicy OnChange, to sync again."
		}
	}
	return ""
}

func trueReadyReason(live map[string]any) string {
	conditions, _, _ := unstructured.NestedSlice(live, "status", "conditions")
	for _, raw := range conditions {
		condition, _ := raw.(map[string]any)
		if condition["type"] == "Ready" && condition["status"] == "True" {
			reason, _ := condition["reason"].(string)
			return reason
		}
	}
	return ""
}

func describeExternalSecretSync(live *unstructured.Unstructured, spec map[string]any) (string, []pkgactions.Warning) {
	namespace, name := live.GetNamespace(), live.GetName()
	summary := "Request a sync of " + formatTargetDesc("ExternalSecret", namespace, name)
	if creationPolicy, _, _ := unstructured.NestedString(spec, "target", "creationPolicy"); creationPolicy == "None" {
		return summary, nil // The operator writes no Secret.
	}

	// spec.data accepts a generatorRef too, but the operator ignores it there.
	var generators []string
	for _, entry := range mapSlice(spec, "dataFrom") {
		if generator := generatorDesc(entry, "sourceRef", "generatorRef"); generator != "" && !slices.Contains(generators, generator) {
			generators = append(generators, generator)
		}
	}
	warnings := newValueWarnings(generators)

	target := formatTargetDesc("Secret", namespace, name)
	if manifestKind, _, _ := unstructured.NestedString(spec, "target", "manifest", "kind"); manifestKind != "" {
		target = formatTargetDesc(manifestKind, namespace, name)
	}
	if targetName, _, _ := unstructured.NestedString(spec, "target", "name"); targetName != "" {
		target = strings.TrimSuffix(target, name) + targetName
	}
	refreshPolicy, _, _ := unstructured.NestedString(spec, "refreshPolicy")
	deletionPolicy, _, _ := unstructured.NestedString(spec, "target", "deletionPolicy")
	// Retain on a schedule needs no warning: the next refresh does the same.
	switch {
	case deletionPolicy == "Delete":
		warnings = append(warnings, mayDeleteWarning(fmt.Sprintf("deletionPolicy is Delete: keys the provider no longer has can be removed from %s, which can be deleted if none are left.", target)))
	case refreshPolicy == "OnChange":
		warnings = append(warnings, mayDeleteWarning(fmt.Sprintf("refreshPolicy is OnChange, so %s keeps its current content until the spec changes or a request like this one. This sync replaces it with what the provider has now.", target)))
	case deletionPolicy == "Merge":
		warnings = append(warnings, mayDeleteWarning(fmt.Sprintf("deletionPolicy is Merge: keys the provider no longer has can be removed from %s.", target)))
	}
	windows, _, _ := unstructured.NestedSlice(spec, "syncWindows", "windows")
	if (refreshPolicy == "" || refreshPolicy == "Periodic") && len(windows) > 0 {
		warnings = append(warnings, pkgactions.Warning{
			Code:     "bypasses_sync_windows",
			Severity: pkgactions.WarningSeverityWarn,
			Message:  "syncWindows limits when scheduled refreshes run. This sync runs now, even if they are blocked at the moment.",
		})
	}
	return summary, warnings
}

func describePushSecretSync(live *unstructured.Unstructured, spec map[string]any) (string, []pkgactions.Warning) {
	namespace := live.GetNamespace()
	keepsExisting := spec["updatePolicy"] == "IfNotExists"
	secretName, _, _ := unstructured.NestedString(spec, "selector", "secret", "name")
	generator := generatorDesc(spec, "selector", "generatorRef")

	source := matchingDesc("Secret", namespace, spec, "selector", "secret", "selector")
	switch {
	case generator != "":
		source = "a new value from " + generator
	case secretName != "":
		source = formatTargetDesc("Secret", namespace, secretName)
	}
	existing := "overwritten, unless the provider refuses entries the operator didn't create"
	if keepsExisting {
		existing = "not overwritten"
	}

	var warnings []pkgactions.Warning
	if generator != "" && !keepsExisting {
		warnings = newValueWarnings([]string{generator})
		if owner := clusterPushSecretOwner(live); owner != "" {
			warnings[0].Message += fmt.Sprintf(" ClusterPushSecret %s removes the request at once. The operator can treat that as another change and push a second new value.", owner)
		}
	}
	if generator != "" && keepsExisting {
		warnings = append(warnings, newValueWarning(fmt.Sprintf("Generator %s makes a new value on every sync, even when the stored one is kept. With some generators, an earlier credential then stops working.", generator)))
	}
	if spec["deletionPolicy"] == "Delete" {
		// The operator also records the entries it found in a store and left alone.
		message := "deletionPolicy is Delete: entries recorded from earlier pushes are deleted from their stores if they are no longer part of the push. That can include entries that were already there, and stores this PushSecret no longer uses."
		if generator == "" && secretName != "" {
			message += " If " + source + " no longer exists, all of them are deleted."
		}
		warnings = append(warnings, mayDeleteWarning(message))
	}
	return fmt.Sprintf("Push %s to %s now. Entries that already exist there are %s.", source, pushSecretStoresDesc(namespace, spec), existing), warnings
}

// clusterPushSecretOwner names the ClusterPushSecret that created a PushSecret.
// It puts the object's annotations back at once, and the operator pushes for any
// annotation change, so one request can lead to two pushes.
func clusterPushSecretOwner(live *unstructured.Unstructured) string {
	owner := metav1.GetControllerOf(live)
	if owner == nil || owner.Kind != "ClusterPushSecret" || !strings.HasPrefix(owner.APIVersion, "external-secrets.io/") {
		return ""
	}
	return owner.Name
}

func mayDeleteWarning(message string) pkgactions.Warning {
	return pkgactions.Warning{Code: "may_delete_values", Severity: pkgactions.WarningSeverityWarn, Message: message}
}

// matchingDesc describes the objects of a kind that a label selector picks.
func matchingDesc(kind, namespace string, obj map[string]any, path ...string) string {
	desc := "all " + kind + "s"
	if namespace != "" {
		desc += " in namespace " + namespace
	}
	raw, _ := readOptionalMapField(obj, path...)
	var selector metav1.LabelSelector
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &selector); err != nil {
		return desc + " matching its label selector"
	}
	if len(selector.MatchLabels)+len(selector.MatchExpressions) == 0 {
		return desc
	}
	return desc + " with " + metav1.FormatLabelSelector(&selector)
}

func pushSecretStoresDesc(namespace string, spec map[string]any) string {
	const maxNamed = 3
	var stores []string
	for _, ref := range mapSlice(spec, "secretStoreRefs") {
		kind, _ := ref["kind"].(string)
		if kind == "" {
			kind = "SecretStore"
		}
		name, _ := ref["name"].(string)
		desc := kind + " " + name
		// With both a selector and a name, the operator uses the selector.
		if ref["labelSelector"] != nil {
			storeNamespace := namespace
			if kind == "ClusterSecretStore" {
				storeNamespace = ""
			}
			desc = matchingDesc(kind, storeNamespace, ref, "labelSelector")
		}
		if !slices.Contains(stores, desc) {
			stores = append(stores, desc)
		}
	}
	if len(stores) == 0 {
		return "its stores"
	}
	if len(stores) > maxNamed {
		stores = append(stores[:maxNamed:maxNamed], fmt.Sprintf("%d more", len(stores)-maxNamed))
	}
	return joinWithAnd(stores)
}

func newValueWarnings(generators []string) []pkgactions.Warning {
	if len(generators) == 0 {
		return nil
	}
	message := fmt.Sprintf("Generator %s runs again on every sync and usually returns a new value, which replaces the current one.", generators[0])
	if len(generators) > 1 {
		message = fmt.Sprintf("Generators %s run again on every sync and usually return new values, which replace the current ones.", joinWithAnd(generators))
	}
	return []pkgactions.Warning{newValueWarning(message)}
}

func newValueWarning(message string) pkgactions.Warning {
	return pkgactions.Warning{Code: "generates_new_value", Severity: pkgactions.WarningSeverityWarn, Message: message}
}

func generatorDesc(obj map[string]any, path ...string) string {
	ref, _ := readOptionalMapField(obj, path...)
	kind, _ := ref["kind"].(string)
	name, _ := ref["name"].(string)
	if kind == "" || name == "" {
		return ""
	}
	return kind + "/" + name
}

func mapSlice(obj map[string]any, field string) []map[string]any {
	items, _ := obj[field].([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func joinWithAnd(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}
