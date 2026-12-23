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
	describe func(namespace, name string, spec map[string]any) (string, []pkgactions.Warning)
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
		summary, warnings := sync.describe(call.Target.Namespace, call.Target.Name, spec)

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
			DigestInput: buildDigestInput(def, target, map[string]any{}, change(nil), map[string]any{
				"operation": "sync",
				"specHash":  specHash,
			}),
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

func describeExternalSecretSync(namespace, name string, spec map[string]any) (string, []pkgactions.Warning) {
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
	switch policy, _, _ := unstructured.NestedString(spec, "target", "deletionPolicy"); policy {
	case "Delete":
		warnings = append(warnings, mayDeleteWarning(fmt.Sprintf("deletionPolicy is Delete: keys the provider no longer has are removed from %s, and it is deleted if none are left.", target)))
	case "Merge":
		warnings = append(warnings, mayDeleteWarning(fmt.Sprintf("deletionPolicy is Merge: keys the provider no longer has are removed from %s.", target)))
	}
	return "Request a sync of " + formatTargetDesc("ExternalSecret", namespace, name), warnings
}

func describePushSecretSync(namespace, _ string, spec map[string]any) (string, []pkgactions.Warning) {
	keepsExisting := spec["updatePolicy"] == "IfNotExists"
	secretName, _, _ := unstructured.NestedString(spec, "selector", "secret", "name")
	generator := generatorDesc(spec, "selector", "generatorRef")

	source := "the Secrets matching its label selector"
	switch {
	case generator != "":
		source = "a new value from " + generator
	case secretName != "":
		source = formatTargetDesc("Secret", namespace, secretName)
	}
	existing := "overwritten"
	if keepsExisting {
		existing = "kept"
	}

	var warnings []pkgactions.Warning
	if generator != "" && !keepsExisting {
		warnings = newValueWarnings([]string{generator})
	}
	if spec["deletionPolicy"] == "Delete" {
		message := "deletionPolicy is Delete: values this PushSecret wrote earlier are deleted from the provider if they are no longer part of the push"
		if secretName != "" {
			message += ", and all of them if " + source + " no longer exists"
		}
		warnings = append(warnings, mayDeleteWarning(message+"."))
	}
	return fmt.Sprintf("Push %s to %s now. Entries that already exist there are %s.", source, pushSecretStoresDesc(spec), existing), warnings
}

func mayDeleteWarning(message string) pkgactions.Warning {
	return pkgactions.Warning{Code: "may_delete_values", Severity: pkgactions.WarningSeverityWarn, Message: message}
}

func pushSecretStoresDesc(spec map[string]any) string {
	const maxNamed = 3
	var stores []string
	for _, ref := range mapSlice(spec, "secretStoreRefs") {
		kind, _ := ref["kind"].(string)
		if kind == "" {
			kind = "SecretStore"
		}
		desc := "the " + kind + "s matching its label selector"
		if name, _ := ref["name"].(string); name != "" {
			desc = kind + " " + name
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
	return []pkgactions.Warning{{Code: "generates_new_value", Severity: pkgactions.WarningSeverityWarn, Message: message}}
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
