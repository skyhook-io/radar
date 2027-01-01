package k8s

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/skyhook-io/radar/pkg/resourceid"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/gitops/diagnose"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/redaction"
	"github.com/skyhook-io/radar/pkg/sveltos"
	"github.com/skyhook-io/redact"
)

// Type aliases — canonical definitions live in pkg/k8score.
type OwnerInfo = k8score.OwnerInfo
type DiffInfo = k8score.DiffInfo
type FieldChange = k8score.FieldChange

// kindDiffFunc is the per-kind diff dispatcher signature used by diffFunctions.
type kindDiffFunc func(oldObj, newObj any) ([]FieldChange, []string)

type kindDiffRegistration struct {
	group string
	diff  kindDiffFunc
	// backstopRoot names the field whose changes the backstop reports when
	// the diff function has no row for them (see untrackedSpecChanges): spec,
	// or webhooks for admission webhook configurations. Set it only for kinds
	// whose diff function uses the same path notation, or the backstop
	// repeats its rows. Empty disables the backstop.
	backstopRoot string
	// backstopIgnored are paths under backstopRoot that controllers rewrite
	// on their own, which the backstop does not report.
	backstopIgnored []string
	// requestRoots are top-level fields a controller writes as an operation
	// handshake; the diff function records their effect through status.
	requestRoots []string
}

// diffFunctions is the single source of truth for kinds with audited diff
// coverage. ComputeDiff dispatches via this map, KindHasDiffer reads its
// keys — no separate "kinds we know about" list to drift out of sync.
//
// Adding a registration here is a CONTRACT: the diff function MUST surface every
// status field a user would care about, because for kinds in this map,
// recordToTimelineStore drops update events when the diff is empty.
// Versions within a group intentionally share a differ; a same-kind object
// from any other group uses the generic unstructured differ instead.
var diffFunctions = map[string]kindDiffRegistration{
	"Deployment":                     {group: "apps", diff: diffDeployment, backstopRoot: "spec"},
	"Pod":                            {group: "", diff: diffPod},
	"Service":                        {group: "", diff: chainDiffs(diffService, diffServicePolicy), backstopRoot: "spec"},
	"ConfigMap":                      {group: "", diff: diffConfigMap},
	"Secret":                         {group: "", diff: diffSecret},
	"SealedSecret":                   {group: "bitnami.com", diff: diffSealedSecret},
	"Ingress":                        {group: "networking.k8s.io", diff: chainDiffs(diffIngress, diffIngressRouting), backstopRoot: "spec"},
	"NetworkPolicy":                  {group: "networking.k8s.io", diff: diffNetworkPolicy},
	"ReplicaSet":                     {group: "apps", diff: diffReplicaSet},
	"DaemonSet":                      {group: "apps", diff: diffDaemonSet, backstopRoot: "spec"},
	"StatefulSet":                    {group: "apps", diff: diffStatefulSet, backstopRoot: "spec"},
	"HorizontalPodAutoscaler":        {group: "autoscaling", diff: chainDiffs(diffHPA, diffHPAScalingConfig), backstopRoot: "spec", backstopIgnored: hpaBehaviorCovered},
	"Job":                            {group: "batch", diff: diffJob, backstopRoot: "spec"},
	"CronJob":                        {group: "batch", diff: diffCronJob, backstopRoot: "spec"},
	"PodDisruptionBudget":            {group: "policy", diff: diffPDB, backstopRoot: "spec"},
	"Node":                           {group: "", diff: diffNode},
	"PersistentVolumeClaim":          {group: "", diff: diffPVC},
	"ClusterProfile":                 {group: sveltos.ConfigGroup, diff: diffSveltos, backstopRoot: "spec"},
	"Profile":                        {group: sveltos.ConfigGroup, diff: diffSveltos, backstopRoot: "spec"},
	"ClusterSummary":                 {group: sveltos.ConfigGroup, diff: diffSveltos, requestRoots: []string{"spec"}},
	"ClusterReport":                  {group: sveltos.ConfigGroup, diff: diffSveltosReport},
	"SveltosCluster":                 {group: sveltos.ClusterGroup, diff: diffSveltos, backstopRoot: "spec"},
	"Application":                    {group: "argoproj.io", diff: diffApplication, backstopRoot: "spec", requestRoots: []string{"operation"}},
	"Kustomization":                  {group: "kustomize.toolkit.fluxcd.io", diff: diffKustomization},
	"HelmRelease":                    {group: "helm.toolkit.fluxcd.io", diff: diffFluxHelmRelease},
	"GitRepository":                  {group: "source.toolkit.fluxcd.io", diff: func(o, n any) ([]FieldChange, []string) { return diffFluxSource(o, n, "GitRepository") }},
	"OCIRepository":                  {group: "source.toolkit.fluxcd.io", diff: func(o, n any) ([]FieldChange, []string) { return diffFluxSource(o, n, "OCIRepository") }},
	"HelmRepository":                 {group: "source.toolkit.fluxcd.io", diff: func(o, n any) ([]FieldChange, []string) { return diffFluxSource(o, n, "HelmRepository") }},
	"Gateway":                        {group: "gateway.networking.k8s.io", diff: diffGateway, backstopRoot: "spec"},
	"GatewayClass":                   {group: "gateway.networking.k8s.io", diff: diffGatewayClass, backstopRoot: "spec"},
	"HTTPRoute":                      {group: "gateway.networking.k8s.io", diff: diffGatewayRoute, backstopRoot: "spec"},
	"GRPCRoute":                      {group: "gateway.networking.k8s.io", diff: diffGatewayRoute, backstopRoot: "spec"},
	"TCPRoute":                       {group: "gateway.networking.k8s.io", diff: diffGatewayRoute, backstopRoot: "spec"},
	"UDPRoute":                       {group: "gateway.networking.k8s.io", diff: diffGatewayRoute, backstopRoot: "spec"},
	"TLSRoute":                       {group: "gateway.networking.k8s.io", diff: diffGatewayRoute, backstopRoot: "spec"},
	"ReferenceGrant":                 {group: "gateway.networking.k8s.io", diff: diffReferenceGrant, backstopRoot: "spec"},
	"ResourceQuota":                  {group: "", diff: diffResourceQuota, backstopRoot: "spec"},
	"LimitRange":                     {group: "", diff: diffLimitRange, backstopRoot: "spec"},
	"MutatingWebhookConfiguration":   {group: "admissionregistration.k8s.io", diff: diffAdmissionWebhookConfiguration, backstopRoot: "webhooks", backstopIgnored: webhookControllerWrittenPaths},
	"ValidatingWebhookConfiguration": {group: "admissionregistration.k8s.io", diff: diffAdmissionWebhookConfiguration, backstopRoot: "webhooks", backstopIgnored: webhookControllerWrittenPaths},
	"Rollout":                        {group: "argoproj.io", diff: chainDiffs(diffRollout, diffRolloutSpec), backstopRoot: "spec"},
	"Role":                           {group: "rbac.authorization.k8s.io", diff: diffRBACRole},
	"ClusterRole":                    {group: "rbac.authorization.k8s.io", diff: diffRBACRole},
	"RoleBinding":                    {group: "rbac.authorization.k8s.io", diff: diffRBACBinding},
	"ClusterRoleBinding":             {group: "rbac.authorization.k8s.io", diff: diffRBACBinding},
	"Workload":                       {group: "kueue.x-k8s.io", diff: diffKueueWorkload, backstopRoot: "spec"},
	"ProvisioningRequest":            {group: "autoscaling.x-k8s.io", diff: diffProvisioningRequest, backstopRoot: "spec"},
}

// ComputeDiff computes the diff between old and new objects based on kind and
// API group. Returns nil when the inputs cannot be diffed or no meaningful
// changes were detected.
func ComputeDiff(kind string, oldObj, newObj any) *DiffInfo {
	registration, ok := diffFunctions[kind]
	oldAPIVersion := extractAPIVersion(kind, oldObj)
	newAPIVersion := extractAPIVersion(kind, newObj)
	if oldAPIVersion != "" && newAPIVersion != "" && resourceid.GroupFromAPIVersion(oldAPIVersion) != resourceid.GroupFromAPIVersion(newAPIVersion) {
		return nil
	}
	apiVersion := newAPIVersion
	if apiVersion == "" {
		apiVersion = oldAPIVersion
	}
	if ok && apiVersion != "" && resourceid.GroupFromAPIVersion(apiVersion) != registration.group {
		ok = false
	}
	if !ok {
		oldU, newU, ok := unstructuredPair(oldObj, newObj)
		if !ok {
			return nil
		}
		changes, summaryParts := diffGenericUnstructured(oldU, newU)
		if len(changes) == 0 {
			return nil
		}
		return buildDiff(changes, summaryParts)
	}
	// The backstop compares the objects as received: the typed projection the
	// explicit differs read drops fields the compiled types do not know.
	backstopOld, backstopNew := oldObj, newObj
	var projectedOld, projectedNew any
	if oldU, newU, unstructured := unstructuredPair(oldObj, newObj); unstructured {
		oldObj = diffInputForUnstructured(kind, oldU)
		newObj = diffInputForUnstructured(kind, newU)
		projectedOld, projectedNew = oldObj, newObj
	}
	changes, summaryParts := registration.diff(oldObj, newObj)
	if registration.backstopRoot != "" {
		untracked, untrackedSummary := untrackedSpecChanges(backstopOld, backstopNew, projectedOld, projectedNew, registration.backstopRoot, registration.backstopIgnored, changes)
		changes = append(changes, untracked...)
		summaryParts = append(summaryParts, untrackedSummary...)
	}
	if len(changes) == 0 {
		return nil
	}

	return buildDiff(changes, summaryParts)
}

func ComputeDiffFromUnstructured(kind string, oldU, newU *unstructured.Unstructured) *DiffInfo {
	if oldU == nil || newU == nil {
		return nil
	}
	return ComputeDiff(kind, oldU, newU)
}

func diffInputForUnstructured(kind string, u *unstructured.Unstructured) any {
	switch kind {
	case "Deployment":
		return typedOrUnstructured[appsv1.Deployment](u)
	case "Pod":
		return typedOrUnstructured[corev1.Pod](u)
	case "Service":
		return typedOrUnstructured[corev1.Service](u)
	case "ConfigMap":
		return typedOrUnstructured[corev1.ConfigMap](u)
	case "Secret":
		return typedOrUnstructured[corev1.Secret](u)
	case "Ingress":
		return typedOrUnstructured[networkingv1.Ingress](u)
	case "NetworkPolicy":
		return typedOrUnstructured[networkingv1.NetworkPolicy](u)
	case "ReplicaSet":
		return typedOrUnstructured[appsv1.ReplicaSet](u)
	case "DaemonSet":
		return typedOrUnstructured[appsv1.DaemonSet](u)
	case "StatefulSet":
		return typedOrUnstructured[appsv1.StatefulSet](u)
	case "HorizontalPodAutoscaler":
		return typedOrUnstructured[autoscalingv2.HorizontalPodAutoscaler](u)
	case "Job":
		return typedOrUnstructured[batchv1.Job](u)
	case "CronJob":
		return typedOrUnstructured[batchv1.CronJob](u)
	case "PodDisruptionBudget":
		return typedOrUnstructured[policyv1.PodDisruptionBudget](u)
	case "Node":
		return typedOrUnstructured[corev1.Node](u)
	case "PersistentVolumeClaim":
		return typedOrUnstructured[corev1.PersistentVolumeClaim](u)
	case "ResourceQuota":
		return typedOrUnstructured[corev1.ResourceQuota](u)
	case "LimitRange":
		return typedOrUnstructured[corev1.LimitRange](u)
	case "Role":
		return typedOrUnstructured[rbacv1.Role](u)
	case "ClusterRole":
		return typedOrUnstructured[rbacv1.ClusterRole](u)
	case "RoleBinding":
		return typedOrUnstructured[rbacv1.RoleBinding](u)
	case "ClusterRoleBinding":
		return typedOrUnstructured[rbacv1.ClusterRoleBinding](u)
	default:
		return u.DeepCopy()
	}
}

func typedOrUnstructured[T any](u *unstructured.Unstructured) any {
	var out T
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &out); err != nil {
		return u.DeepCopy()
	}
	return &out
}

func buildDiff(changes []FieldChange, summaryParts []string) *DiffInfo {
	var summary strings.Builder
	if len(summaryParts) > 0 {
		for i, part := range summaryParts {
			if i > 0 {
				summary.WriteString(", ")
			}
			summary.WriteString(part)
		}
	}

	// The timeline keeps these, and a status message can quote a secret.
	for i := range changes {
		changes[i].Path = redaction.RedactKnownSecrets(changes[i].Path)
		changes[i].OldValue = redactChange(changes[i].OldValue)
		changes[i].NewValue = redactChange(changes[i].NewValue)
	}
	return &DiffInfo{
		Fields:  changes,
		Summary: redaction.RedactKnownSecrets(summary.String()),
	}
}

// redactChange hides the secrets in one side of a change. Not every type that a
// differ puts there is one of a JSON document.
func redactChange(value any) any {
	switch value.(type) {
	case string, []string, map[string]string, map[string]any, []any:
		clean, err := redact.Object(value)
		if err == nil {
			return clean
		}
		// A map can hold a Kubernetes type, such as the list of resources.
		raw, err := json.Marshal(value)
		if err != nil || json.Unmarshal(raw, &value) != nil {
			return redaction.HiddenValue
		}
		if clean, err = redact.Object(value); err != nil {
			return redaction.HiddenValue
		}
		return clean
	}
	return value
}

func unstructuredPair(oldObj, newObj any) (*unstructured.Unstructured, *unstructured.Unstructured, bool) {
	oldU, ok1 := oldObj.(*unstructured.Unstructured)
	newU, ok2 := newObj.(*unstructured.Unstructured)
	return oldU, newU, ok1 && ok2 && oldU != nil && newU != nil
}

// typeAssertWarnedKinds dedups one-time warnings about type-assertion failures
// inside the per-kind diff helpers. A failure means an informer for a kind in
// KindHasDiffer is wired with the wrong factory — every update for that kind
// would silently drop as "no diff." Logging once per kind keeps it diagnosable
// without spamming.
var typeAssertWarnedKinds sync.Map

// warnUnstructuredAssertFailed logs once per kind when an unstructured diff
// helper receives a non-unstructured object.
func warnUnstructuredAssertFailed(kind string, got any) {
	if _, loaded := typeAssertWarnedKinds.LoadOrStore(kind, true); loaded {
		return
	}
	log.Printf("[history] WARN: %s diff received non-unstructured object (%T) — every %s update will silently drop. Likely informer wired to wrong factory.", kind, got, kind)
}

// KindHasDiffer reports whether the given kind has audited ComputeDiff
// coverage. The no-diff drop only fires for kinds in this set.
func KindHasDiffer(kind string) bool {
	_, ok := diffFunctions[kind]
	return ok
}

func diffGenericUnstructured(oldU, newU *unstructured.Unstructured) ([]FieldChange, []string) {
	var changes []FieldChange
	var summary []string
	oldDesired, newDesired := genericDesiredState(oldU), genericDesiredState(newU)

	if oldU.GetDeletionTimestamp() == nil && newU.GetDeletionTimestamp() != nil && reflect.DeepEqual(oldDesired, newDesired) {
		// Without this row the update would read as "resource changed".
		changes = append(changes, FieldChange{
			Path:     "metadata.deletionTimestamp",
			OldValue: nil,
			NewValue: newU.GetDeletionTimestamp().UTC().Format(time.RFC3339),
		})
		summary = append(summary, "deletion started")
	} else if oldGen, newGen := oldU.GetGeneration(), newU.GetGeneration(); oldGen != newGen && oldGen > 0 && newGen > 0 {
		var paths []changedSpecPath
		for _, root := range unionKeys(oldDesired, newDesired) {
			oldValue, oldFound := oldDesired[root]
			newValue, newFound := newDesired[root]
			before := len(paths)
			// A custom kind's list order may be significant (route or
			// rule precedence), and its schema cannot say, so any reorder
			// of a keyed list is reported.
			collectChangedPaths(root, oldValue, newValue, "", func(string) bool { return true }, &paths)
			if len(paths) == before && (oldFound != newFound || !reflect.DeepEqual(oldValue, newValue)) {
				paths = append(paths, changedSpecPath{path: root + " (order or structure changed)", oldV: hiddenValueMarker, newV: hiddenValueMarker})
			}
		}
		paths = collapseUntracked(paths, nil, nil)
		for i := range paths {
			// A bare key has no schema-backed identifier meaning on a CR.
			if sensitivePath(paths[i].path) || slices.Contains(splitSpecPath(paths[i].path), "key") {
				paths[i].oldV, paths[i].newV = hiddenValues(paths[i].oldV != nil, paths[i].newV != nil)
			}
		}
		changes, summary = untrackedSpecRows("desired state", paths)
		if len(changes) == 0 && desiredStateStripped(newU) {
			changes = []FieldChange{{Path: "spec.versions[].schema or spec.conversion", OldValue: hiddenValueMarker, NewValue: hiddenValueMarker}}
			summary = []string{"schema or conversion changed (fields Radar does not keep)"}
		}
		if len(changes) > 0 {
			changes = append(changes, FieldChange{Path: "metadata.generation", OldValue: oldGen, NewValue: newGen})
		}
	}

	genChanged := len(changes) > 0
	for _, change := range genericConditionChanges(oldU, newU, "status", "conditions") {
		changes = append(changes, change)
		summary = append(summary, fmt.Sprintf("%s changed", change.Path))
	}

	// Objects without a generation would otherwise report only their
	// conditions when spec changed in the same update.
	if !genChanged && len(changes) > 0 && !reflect.DeepEqual(oldU.Object["spec"], newU.Object["spec"]) {
		changes = append(changes, FieldChange{Path: "spec", OldValue: hiddenValueMarker, NewValue: hiddenValueMarker})
		summary = append(summary, "spec changed (fields not specifically tracked)")
	}

	if len(changes) > 0 {
		return changes, summary
	}

	oldNorm := normalizedUnstructuredForTimeline(oldU)
	newNorm := normalizedUnstructuredForTimeline(newU)
	if reflect.DeepEqual(oldNorm, newNorm) {
		return nil, nil
	}

	return []FieldChange{{
		Path:     "resource",
		OldValue: "changed",
		NewValue: "changed",
	}}, []string{"resource changed"}
}

// desiredStateStripped reports kinds whose informer transform removes
// desired-state fields (pkg/k8score/transform.go drops CRD schemas and
// conversion settings), so a generation bump with no visible desired-state
// change is still an edit.
func desiredStateStripped(u *unstructured.Unstructured) bool {
	return u.GetKind() == "CustomResourceDefinition" && resourceid.GroupFromAPIVersion(u.GetAPIVersion()) == "apiextensions.k8s.io"
}

func genericDesiredState(u *unstructured.Unstructured) map[string]any {
	out := make(map[string]any, len(u.Object))
	for key, value := range u.Object {
		switch key {
		case "apiVersion", "kind", "metadata", "status":
			continue
		}
		out[key] = value
	}
	return out
}

func genericConditionChanges(oldU, newU *unstructured.Unstructured, fields ...string) []FieldChange {
	oldConditions := genericConditionSignalMap(oldU.Object, fields...)
	newConditions := genericConditionSignalMap(newU.Object, fields...)
	keys := make(map[string]struct{}, len(oldConditions)+len(newConditions))
	for k := range oldConditions {
		keys[k] = struct{}{}
	}
	for k := range newConditions {
		keys[k] = struct{}{}
	}

	var changes []FieldChange
	for key := range keys {
		oldVal, oldOK := oldConditions[key]
		newVal, newOK := newConditions[key]
		if oldOK != newOK || oldVal != newVal {
			changes = append(changes, FieldChange{
				Path:     fmt.Sprintf("%s[%s]", strings.Join(fields, "."), key),
				OldValue: oldVal,
				NewValue: newVal,
			})
		}
	}
	return changes
}

func genericConditionSignalMap(obj map[string]any, fields ...string) map[string]string {
	conditions, found, _ := unstructured.NestedSlice(obj, fields...)
	if !found {
		return nil
	}
	out := make(map[string]string, len(conditions))
	for _, item := range conditions {
		cond, ok := item.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := cond["type"].(string)
		if typ == "" {
			continue
		}
		status, _ := cond["status"].(string)
		reason, _ := cond["reason"].(string)
		// Quote both components to avoid delimiter collisions and NULs in jsonb.
		out[typ] = fmt.Sprintf("%q:%q", status, reason)
	}
	return out
}

func normalizedUnstructuredForTimeline(u *unstructured.Unstructured) map[string]any {
	cp := u.DeepCopy().Object
	unstructured.RemoveNestedField(cp, "metadata", "generation")
	normalizeTimelineObject(cp)
	return cp
}

func normalizeTimelineObject(v any) {
	switch typed := v.(type) {
	case map[string]any:
		for k, child := range typed {
			if isTimelineNoiseKey(k) {
				delete(typed, k)
				continue
			}
			normalizeTimelineObject(child)
		}
	case []any:
		for _, child := range typed {
			normalizeTimelineObject(child)
		}
	}
}

func isTimelineNoiseKey(key string) bool {
	switch key {
	case "resourceVersion", "managedFields", "observedGeneration",
		"lastTransitionTime", "lastUpdateTime", "lastHeartbeatTime", "lastProbeTime",
		"lastReconcileTime", "lastReconciledTime", "lastSyncTime",
		"lastHandledReconcileAt", "lastHandledRefresh":
		return true
	default:
		return false
	}
}

// diffDeployment computes diff for Deployment resources
func diffDeployment(oldObj, newObj any) ([]FieldChange, []string) {
	oldDep, ok1 := oldObj.(*appsv1.Deployment)
	newDep, ok2 := newObj.(*appsv1.Deployment)
	if !ok1 || !ok2 {
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	// Check replicas
	oldReplicas := int32(1)
	newReplicas := int32(1)
	if oldDep.Spec.Replicas != nil {
		oldReplicas = *oldDep.Spec.Replicas
	}
	if newDep.Spec.Replicas != nil {
		newReplicas = *newDep.Spec.Replicas
	}
	if oldReplicas != newReplicas {
		changes = append(changes, FieldChange{
			Path:     "spec.replicas",
			OldValue: oldReplicas,
			NewValue: newReplicas,
		})
		summary = append(summary, fmt.Sprintf("replicas: %d→%d", oldReplicas, newReplicas))
	}

	imageChanges, imageSummary := diffContainerImages(oldDep.Spec.Template.Spec, newDep.Spec.Template.Spec)
	changes = append(changes, imageChanges...)
	summary = append(summary, imageSummary...)

	// Check resource limits/requests
	oldResources := getContainerResources(oldDep.Spec.Template.Spec.Containers)
	newResources := getContainerResources(newDep.Spec.Template.Spec.Containers)
	if !equalResourceMaps(oldResources, newResources) {
		changes = append(changes, FieldChange{
			Path:     "spec.template.spec.containers[*].resources",
			OldValue: oldResources,
			NewValue: newResources,
		})
		summary = append(summary, "resources changed")
	}

	podTemplateChanges, podTemplateSummary := diffPodTemplateConfig(oldDep.Spec.Template.Spec, newDep.Spec.Template.Spec)
	changes = append(changes, podTemplateChanges...)
	summary = append(summary, podTemplateSummary...)

	templateMetaChanges, templateMetaSummary := diffPodTemplateMetadata(oldDep.Spec.Template.ObjectMeta, newDep.Spec.Template.ObjectMeta)
	changes = append(changes, templateMetaChanges...)
	summary = append(summary, templateMetaSummary...)

	rolloutChanges, rolloutSummary := diffDeploymentRolloutConfig(oldDep, newDep)
	changes = append(changes, rolloutChanges...)
	summary = append(summary, rolloutSummary...)

	// Check paused state
	if oldDep.Spec.Paused != newDep.Spec.Paused {
		changes = append(changes, FieldChange{
			Path:     "spec.paused",
			OldValue: oldDep.Spec.Paused,
			NewValue: newDep.Spec.Paused,
		})
		if newDep.Spec.Paused {
			summary = append(summary, "rollout paused")
		} else {
			summary = append(summary, "rollout resumed")
		}
	}

	// Check ready replicas (rollout progress)
	if oldDep.Status.ReadyReplicas != newDep.Status.ReadyReplicas {
		changes = append(changes, FieldChange{
			Path:     "status.readyReplicas",
			OldValue: oldDep.Status.ReadyReplicas,
			NewValue: newDep.Status.ReadyReplicas,
		})
		summary = append(summary, fmt.Sprintf("ready: %d→%d", oldDep.Status.ReadyReplicas, newDep.Status.ReadyReplicas))
	}

	// Check updated replicas (new version rollout)
	if oldDep.Status.UpdatedReplicas != newDep.Status.UpdatedReplicas {
		changes = append(changes, FieldChange{
			Path:     "status.updatedReplicas",
			OldValue: oldDep.Status.UpdatedReplicas,
			NewValue: newDep.Status.UpdatedReplicas,
		})
		// Only add to summary if not already showing ready replicas change
		if oldDep.Status.ReadyReplicas == newDep.Status.ReadyReplicas {
			summary = append(summary, fmt.Sprintf("updated: %d→%d", oldDep.Status.UpdatedReplicas, newDep.Status.UpdatedReplicas))
		}
	}

	// Available=False = rollout failed minAvailable check; Progressing=False =
	// rollout stalled / deadline exceeded. Replica counts alone don't reveal these.
	for _, condType := range []appsv1.DeploymentConditionType{appsv1.DeploymentAvailable, appsv1.DeploymentProgressing} {
		oldStatus := getDeploymentConditionStatus(oldDep, condType)
		newStatus := getDeploymentConditionStatus(newDep, condType)
		if oldStatus != newStatus && (oldStatus != "" || newStatus != "") {
			changes = append(changes, FieldChange{
				Path:     fmt.Sprintf("status.conditions[%s]", condType),
				OldValue: oldStatus,
				NewValue: newStatus,
			})
			summary = append(summary, fmt.Sprintf("%s: %s→%s", condType, oldStatus, newStatus))
		}
	}

	return changes, summary
}

// diffPod computes diff for Pod resources
func diffPod(oldObj, newObj any) ([]FieldChange, []string) {
	oldPod, ok1 := oldObj.(*corev1.Pod)
	newPod, ok2 := newObj.(*corev1.Pod)
	if !ok1 || !ok2 {
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	// Kubernetes allows editing images in place but fixes the names and
	// order of a Pod's containers. A replacement is a different Pod.
	if oldPod.UID != "" && oldPod.UID == newPod.UID {
		images := func(path string, before, after []corev1.Container) {
			for i := range before {
				if i >= len(after) || before[i].Name != after[i].Name || before[i].Image == after[i].Image {
					continue
				}
				name := after[i].Name
				changes = append(changes, FieldChange{
					Path:     path + "[" + name + "].image",
					OldValue: before[i].Image,
					NewValue: after[i].Image,
				})
				summary = append(summary, "image changed ("+name+")")
			}
		}
		images("spec.containers", oldPod.Spec.Containers, newPod.Spec.Containers)
		images("spec.initContainers", oldPod.Spec.InitContainers, newPod.Spec.InitContainers)
	}

	// A label edit changes which Services and NetworkPolicies select the pod.
	if !equalStringMaps(oldPod.Labels, newPod.Labels) {
		changes = append(changes, FieldChange{
			Path:     "metadata.labels",
			OldValue: oldPod.Labels,
			NewValue: newPod.Labels,
		})
		summary = append(summary, "labels changed")
	}

	// Check phase
	if oldPod.Status.Phase != newPod.Status.Phase {
		changes = append(changes, FieldChange{
			Path:     "status.phase",
			OldValue: string(oldPod.Status.Phase),
			NewValue: string(newPod.Status.Phase),
		})
		summary = append(summary, fmt.Sprintf("phase: %s→%s", oldPod.Status.Phase, newPod.Status.Phase))
	}

	// Check restart counts
	oldRestarts := getTotalRestarts(oldPod.Status.ContainerStatuses)
	newRestarts := getTotalRestarts(newPod.Status.ContainerStatuses)
	if oldRestarts != newRestarts {
		changes = append(changes, FieldChange{
			Path:     "status.containerStatuses[*].restartCount",
			OldValue: oldRestarts,
			NewValue: newRestarts,
		})
		summary = append(summary, fmt.Sprintf("restarts: %d→%d", oldRestarts, newRestarts))
	}

	// Check for OOMKilled in any container
	for _, cs := range newPod.Status.ContainerStatuses {
		if cs.LastTerminationState.Terminated != nil && cs.LastTerminationState.Terminated.Reason == "OOMKilled" {
			// Check if this is a new OOM (not in old status)
			var wasOOM bool
			for _, oldCS := range oldPod.Status.ContainerStatuses {
				if oldCS.Name == cs.Name && oldCS.LastTerminationState.Terminated != nil &&
					oldCS.LastTerminationState.Terminated.Reason == "OOMKilled" &&
					oldCS.LastTerminationState.Terminated.FinishedAt == cs.LastTerminationState.Terminated.FinishedAt {
					wasOOM = true
					break
				}
			}
			if !wasOOM {
				changes = append(changes, FieldChange{
					Path:     fmt.Sprintf("status.containerStatuses[%s].lastState", cs.Name),
					OldValue: nil,
					NewValue: "OOMKilled",
				})
				summary = append(summary, fmt.Sprintf("%s: OOMKilled", cs.Name))
			}
		}
	}

	// Check container state transitions (Running, Waiting, Terminated)
	for _, newCS := range newPod.Status.ContainerStatuses {
		for _, oldCS := range oldPod.Status.ContainerStatuses {
			if oldCS.Name != newCS.Name {
				continue
			}
			oldState := getContainerState(oldCS)
			newState := getContainerState(newCS)
			if oldState != newState && oldState != "" && newState != "" {
				changes = append(changes, FieldChange{
					Path:     fmt.Sprintf("status.containerStatuses[%s].state", newCS.Name),
					OldValue: oldState,
					NewValue: newState,
				})
				summary = append(summary, fmt.Sprintf("%s: %s→%s", newCS.Name, oldState, newState))
			}
		}
	}

	// Check for node assignment (scheduling)
	if oldPod.Spec.NodeName == "" && newPod.Spec.NodeName != "" {
		changes = append(changes, FieldChange{
			Path:     "spec.nodeName",
			OldValue: "",
			NewValue: newPod.Spec.NodeName,
		})
		summary = append(summary, fmt.Sprintf("scheduled to %s", newPod.Spec.NodeName))
	}

	// Check for IP assignment
	if oldPod.Status.PodIP == "" && newPod.Status.PodIP != "" {
		changes = append(changes, FieldChange{
			Path:     "status.podIP",
			OldValue: "",
			NewValue: newPod.Status.PodIP,
		})
		summary = append(summary, fmt.Sprintf("IP: %s", newPod.Status.PodIP))
	}

	// Ephemeral containers (kubectl debug attach). Status surfaces them as a
	// new EphemeralContainerStatuses entry — invisible to phase/restart/state.
	if len(newPod.Status.EphemeralContainerStatuses) > len(oldPod.Status.EphemeralContainerStatuses) {
		changes = append(changes, FieldChange{
			Path:     "status.ephemeralContainerStatuses",
			OldValue: len(oldPod.Status.EphemeralContainerStatuses),
			NewValue: len(newPod.Status.EphemeralContainerStatuses),
		})
		summary = append(summary, fmt.Sprintf("debug container attached (%d total)", len(newPod.Status.EphemeralContainerStatuses)))
	}

	// PodReady and ContainersReady transitions. Probe failures on a Running
	// container flip these without changing container state, so we'd otherwise
	// miss them entirely.
	for _, condType := range []corev1.PodConditionType{corev1.PodReady, corev1.ContainersReady} {
		oldStatus := getPodConditionStatus(oldPod, condType)
		newStatus := getPodConditionStatus(newPod, condType)
		if oldStatus != newStatus && (oldStatus != "" || newStatus != "") {
			changes = append(changes, FieldChange{
				Path:     fmt.Sprintf("status.conditions[%s]", condType),
				OldValue: oldStatus,
				NewValue: newStatus,
			})
			summary = append(summary, fmt.Sprintf("%s: %s→%s", condType, oldStatus, newStatus))
		}
	}

	return changes, summary
}

func getPodConditionStatus(p *corev1.Pod, condType corev1.PodConditionType) string {
	for _, c := range p.Status.Conditions {
		if c.Type == condType {
			return string(c.Status)
		}
	}
	return ""
}

// getContainerState returns a string describing the container's current state
func getContainerState(cs corev1.ContainerStatus) string {
	if cs.State.Running != nil {
		return "Running"
	}
	if cs.State.Waiting != nil {
		if cs.State.Waiting.Reason != "" {
			return cs.State.Waiting.Reason
		}
		return "Waiting"
	}
	if cs.State.Terminated != nil {
		if cs.State.Terminated.Reason != "" {
			return cs.State.Terminated.Reason
		}
		return "Terminated"
	}
	return ""
}

// diffService computes diff for Service resources
func diffService(oldObj, newObj any) ([]FieldChange, []string) {
	oldSvc, ok1 := oldObj.(*corev1.Service)
	newSvc, ok2 := newObj.(*corev1.Service)
	if !ok1 || !ok2 {
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	// Check type
	if oldSvc.Spec.Type != newSvc.Spec.Type {
		changes = append(changes, FieldChange{
			Path:     "spec.type",
			OldValue: string(oldSvc.Spec.Type),
			NewValue: string(newSvc.Spec.Type),
		})
		summary = append(summary, fmt.Sprintf("type: %s→%s", oldSvc.Spec.Type, newSvc.Spec.Type))
	}

	// Check ports
	oldPorts := getServicePorts(oldSvc.Spec.Ports)
	newPorts := getServicePorts(newSvc.Spec.Ports)
	if !equalStringSlices(oldPorts, newPorts) {
		changes = append(changes, FieldChange{
			Path:     "spec.ports",
			OldValue: oldPorts,
			NewValue: newPorts,
		})
		summary = append(summary, "ports changed")
	}

	// Check selector
	if !equalStringMaps(oldSvc.Spec.Selector, newSvc.Spec.Selector) {
		changes = append(changes, FieldChange{
			Path:     "spec.selector",
			OldValue: oldSvc.Spec.Selector,
			NewValue: newSvc.Spec.Selector,
		})
		summary = append(summary, "selector changed")
	}

	// Check LoadBalancer status (IP/hostname assignment)
	oldLBAddrs := getLBAddresses(oldSvc.Status.LoadBalancer.Ingress)
	newLBAddrs := getLBAddresses(newSvc.Status.LoadBalancer.Ingress)
	if !equalStringSlices(oldLBAddrs, newLBAddrs) {
		if len(oldLBAddrs) == 0 && len(newLBAddrs) > 0 {
			changes = append(changes, FieldChange{
				Path:     "status.loadBalancer.ingress",
				OldValue: nil,
				NewValue: newLBAddrs,
			})
			summary = append(summary, fmt.Sprintf("LB ready: %s", joinStrings(newLBAddrs, ", ")))
		} else if len(newLBAddrs) == 0 && len(oldLBAddrs) > 0 {
			changes = append(changes, FieldChange{
				Path:     "status.loadBalancer.ingress",
				OldValue: oldLBAddrs,
				NewValue: nil,
			})
			summary = append(summary, "LB removed")
		} else {
			changes = append(changes, FieldChange{
				Path:     "status.loadBalancer.ingress",
				OldValue: oldLBAddrs,
				NewValue: newLBAddrs,
			})
			summary = append(summary, "LB addresses changed")
		}
	}

	// Check ExternalIPs
	if !equalStringSlices(oldSvc.Spec.ExternalIPs, newSvc.Spec.ExternalIPs) {
		changes = append(changes, FieldChange{
			Path:     "spec.externalIPs",
			OldValue: oldSvc.Spec.ExternalIPs,
			NewValue: newSvc.Spec.ExternalIPs,
		})
		summary = append(summary, "externalIPs changed")
	}

	return changes, summary
}

// getLBAddresses extracts IP/hostname addresses from LoadBalancer ingress
func getLBAddresses(ingress []corev1.LoadBalancerIngress) []string {
	var addrs []string
	for _, ing := range ingress {
		if ing.IP != "" {
			addrs = append(addrs, ing.IP)
		} else if ing.Hostname != "" {
			addrs = append(addrs, ing.Hostname)
		}
	}
	return addrs
}

// diffResourceQuota surfaces spec.hard changes ("quota tightened/loosened") —
// the admission-relevant signal. status.used churns with normal pod lifecycle
// and is deliberately excluded: used-only updates drop as empty diffs.
func diffResourceQuota(oldObj, newObj any) ([]FieldChange, []string) {
	oldRQ, ok1 := oldObj.(*corev1.ResourceQuota)
	newRQ, ok2 := newObj.(*corev1.ResourceQuota)
	if !ok1 || !ok2 {
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	keys := map[string]struct{}{}
	for k := range oldRQ.Spec.Hard {
		keys[string(k)] = struct{}{}
	}
	for k := range newRQ.Spec.Hard {
		keys[string(k)] = struct{}{}
	}
	names := make([]string, 0, len(keys))
	for k := range keys {
		names = append(names, k)
	}
	sort.Strings(names)

	for _, name := range names {
		oldQ, oldOK := oldRQ.Spec.Hard[corev1.ResourceName(name)]
		newQ, newOK := newRQ.Spec.Hard[corev1.ResourceName(name)]
		oldVal, newVal := "", ""
		if oldOK {
			oldVal = oldQ.String()
		}
		if newOK {
			newVal = newQ.String()
		}
		if oldVal == newVal {
			continue
		}
		changes = append(changes, FieldChange{
			Path:     "spec.hard." + name,
			OldValue: valueOrNil(oldVal, oldOK),
			NewValue: valueOrNil(newVal, newOK),
		})
		summary = append(summary, fmt.Sprintf("quota %s: %s→%s", name, emptyAsNone(oldVal), emptyAsNone(newVal)))
	}
	return changes, summary
}

// diffLimitRange surfaces spec.limits changes as compact per-item renderings.
func diffLimitRange(oldObj, newObj any) ([]FieldChange, []string) {
	oldLR, ok1 := oldObj.(*corev1.LimitRange)
	newLR, ok2 := newObj.(*corev1.LimitRange)
	if !ok1 || !ok2 {
		return nil, nil
	}

	oldItems := limitRangeItemRefs(oldLR.Spec.Limits)
	newItems := limitRangeItemRefs(newLR.Spec.Limits)
	if equalStringSlices(oldItems, newItems) {
		return nil, nil
	}
	return []FieldChange{{
		Path:     "spec.limits",
		OldValue: oldItems,
		NewValue: newItems,
	}}, []string{"limit ranges changed"}
}

func limitRangeItemRefs(items []corev1.LimitRangeItem) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		parts := []string{string(item.Type)}
		appendQuantities := func(label string, list corev1.ResourceList) {
			if len(list) == 0 {
				return
			}
			keys := make([]string, 0, len(list))
			for k := range list {
				keys = append(keys, string(k))
			}
			sort.Strings(keys)
			for _, k := range keys {
				q := list[corev1.ResourceName(k)]
				parts = append(parts, fmt.Sprintf("%s.%s=%s", label, k, q.String()))
			}
		}
		appendQuantities("max", item.Max)
		appendQuantities("min", item.Min)
		appendQuantities("default", item.Default)
		appendQuantities("defaultRequest", item.DefaultRequest)
		appendQuantities("maxLimitRequestRatio", item.MaxLimitRequestRatio)
		out = append(out, strings.Join(parts, " "))
	}
	sort.Strings(out)
	return out
}

// diffAdmissionWebhookConfiguration surfaces changes to Mutating/Validating
// webhook configurations — high-blast-radius cluster objects that gate or
// silently rewrite admission for every matching resource. Per-webhook it
// tracks failurePolicy, the backend (service ref or url), the CA bundle
// presence/size, the operation/resource rules, and sideEffects. The caBundle
// bytes are NEVER emitted — only its length, so a cert rotation shows as a
// size change without leaking the cert. Keyed by webhook name so a webhook
// added / removed / changed are distinct entries.
func diffAdmissionWebhookConfiguration(oldObj, newObj any) ([]FieldChange, []string) {
	oldU, newU, ok := unstructuredPair(oldObj, newObj)
	if !ok {
		warnUnstructuredAssertFailed("AdmissionWebhookConfiguration", oldObj)
		return nil, nil
	}

	// Compare raw summaries; show summaries with selector values under
	// secret-looking keys masked.
	oldHooks := indexWebhooksByName(oldU, false)
	newHooks := indexWebhooksByName(newU, false)
	oldShown := indexWebhooksByName(oldU, true)
	newShown := indexWebhooksByName(newU, true)

	names := map[string]struct{}{}
	for n := range oldHooks {
		names[n] = struct{}{}
	}
	for n := range newHooks {
		names[n] = struct{}{}
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)

	var changes []FieldChange
	var summary []string
	for _, name := range sorted {
		oldS, oldOK := oldHooks[name]
		newS, newOK := newHooks[name]
		if oldOK && newOK && oldS == newS {
			continue
		}
		shownNew := newShown[name]
		if oldOK && newOK && oldShown[name] == shownNew {
			shownNew += " (masked values changed)"
		}
		changes = append(changes, FieldChange{
			Path:     "webhooks[" + name + "]",
			OldValue: valueOrNil(oldShown[name], oldOK),
			NewValue: valueOrNil(shownNew, newOK),
		})
		switch {
		case !oldOK:
			summary = append(summary, "webhook "+name+" added")
		case !newOK:
			summary = append(summary, "webhook "+name+" removed")
		case webhookSummaryWithoutCA(oldS) == webhookSummaryWithoutCA(newS):
			summary = append(summary, "webhook "+name+" caBundle rotated")
		default:
			summary = append(summary, "webhook "+name+" changed")
		}
	}
	return changes, summary
}

// indexWebhooksByName maps each webhook's name to a compact, comparable summary
// of the fields that matter for diagnosis. Unnamed entries are skipped.
func indexWebhooksByName(u *unstructured.Unstructured, redact bool) map[string]string {
	out := map[string]string{}
	hooks, _, _ := unstructured.NestedSlice(u.Object, "webhooks")
	for _, h := range hooks {
		hm, ok := h.(map[string]any)
		if !ok {
			continue
		}
		name, _, _ := unstructured.NestedString(hm, "name")
		if name == "" {
			continue
		}
		out[name] = webhookSummary(hm, redact)
	}
	return out
}

func webhookSummary(hm map[string]any, redact bool) string {
	var parts []string
	if fp, ok, _ := unstructured.NestedString(hm, "failurePolicy"); ok {
		parts = append(parts, "failurePolicy="+fp)
	}
	// Backend: a Service ref or a raw URL — both decide where admission calls go.
	if svcName, ok, _ := unstructured.NestedString(hm, "clientConfig", "service", "name"); ok {
		svcNS, _, _ := unstructured.NestedString(hm, "clientConfig", "service", "namespace")
		backend := "service=" + svcNS + "/" + svcName
		if port, ok, _ := unstructured.NestedInt64(hm, "clientConfig", "service", "port"); ok && port != 0 {
			backend += fmt.Sprintf(":%d", port)
		}
		if path, ok, _ := unstructured.NestedString(hm, "clientConfig", "service", "path"); ok && path != "" {
			backend += path
		}
		parts = append(parts, backend)
	} else if url, ok, _ := unstructured.NestedString(hm, "clientConfig", "url"); ok {
		parts = append(parts, "url="+url)
	}
	// CA bundle: a short non-reversible digest, NEVER the bytes. The digest (not
	// length) catches a same-length cert rotation — the expired_tls/tls_mismatch
	// fault class. The bundle is a public CA cert, so the digest leaks nothing.
	if ca, ok, _ := unstructured.NestedString(hm, "clientConfig", "caBundle"); ok && ca != "" {
		sum := sha256.Sum256([]byte(ca))
		parts = append(parts, "caBundle=sha256:"+hex.EncodeToString(sum[:])[:12])
	} else {
		parts = append(parts, "caBundle=none")
	}
	if se, ok, _ := unstructured.NestedString(hm, "sideEffects"); ok {
		parts = append(parts, "sideEffects="+se)
	}
	// matchPolicy/timeoutSeconds/reinvocationPolicy each change how/when the
	// webhook fires; the drop-empty contract means an omitted field that changes
	// alone would vanish from the feed, so summarize them.
	if mp, ok, _ := unstructured.NestedString(hm, "matchPolicy"); ok {
		parts = append(parts, "matchPolicy="+mp)
	}
	if to, ok, _ := unstructured.NestedInt64(hm, "timeoutSeconds"); ok {
		parts = append(parts, fmt.Sprintf("timeoutSeconds=%d", to))
	}
	if rp, ok, _ := unstructured.NestedString(hm, "reinvocationPolicy"); ok {
		parts = append(parts, "reinvocationPolicy="+rp)
	}
	// Selectors are the webhook's blast radius — a re-scoping change (e.g. now
	// matching the prod namespace) must register. Without these, a selector-only
	// update would diff empty and recordToTimelineStore would silently drop it.
	if ns := webhookSelectorSummary(hm, "namespaceSelector", redact); ns != "" {
		parts = append(parts, "namespaceSelector={"+ns+"}")
	}
	if objSel := webhookSelectorSummary(hm, "objectSelector", redact); objSel != "" {
		parts = append(parts, "objectSelector={"+objSel+"}")
	}
	parts = append(parts, "rules="+webhookRulesSummary(hm))
	return strings.Join(parts, " ")
}

// webhookSelectorSummary renders a namespaceSelector/objectSelector compactly as
// sorted matchLabels + matchExpressions. Empty (match-everything) selector → "".
func webhookSelectorSummary(hm map[string]any, field string, redact bool) string {
	matchLabels, _, _ := unstructured.NestedStringMap(hm, field, "matchLabels")
	exprs, _, _ := unstructured.NestedSlice(hm, field, "matchExpressions")
	if len(matchLabels) == 0 && len(exprs) == 0 {
		return ""
	}
	keys := make([]string, 0, len(matchLabels))
	for k := range matchLabels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys)+len(exprs))
	for _, k := range keys {
		value := matchLabels[k]
		if redact && envNameLooksSecret(k) {
			value = "[REDACTED]"
		}
		parts = append(parts, k+"="+value)
	}
	exprStrs := make([]string, 0, len(exprs))
	for _, e := range exprs {
		em, ok := e.(map[string]any)
		if !ok {
			continue
		}
		key, _, _ := unstructured.NestedString(em, "key")
		op, _, _ := unstructured.NestedString(em, "operator")
		vals, _, _ := unstructured.NestedStringSlice(em, "values")
		if redact && envNameLooksSecret(key) && len(vals) > 0 {
			vals = []string{"[REDACTED]"}
		}
		exprStrs = append(exprStrs, key+" "+op+" ["+strings.Join(vals, ",")+"]")
	}
	sort.Strings(exprStrs)
	parts = append(parts, exprStrs...)
	return strings.Join(parts, ",")
}

func webhookRulesSummary(hm map[string]any) string {
	rules, _, _ := unstructured.NestedSlice(hm, "rules")
	var out []string
	for _, r := range rules {
		rm, ok := r.(map[string]any)
		if !ok {
			continue
		}
		ops, _, _ := unstructured.NestedStringSlice(rm, "operations")
		groups, _, _ := unstructured.NestedStringSlice(rm, "apiGroups")
		versions, _, _ := unstructured.NestedStringSlice(rm, "apiVersions")
		res, _, _ := unstructured.NestedStringSlice(rm, "resources")
		// apiGroups/apiVersions/scope are part of the rule's match set — two
		// rules differing only in apiGroup target different resources, so the
		// full tuple must round-trip (resources alone would conflate them).
		entry := strings.Join(ops, "/") + ":" +
			strings.Join(groups, ",") + "/" + strings.Join(versions, ",") + "/" + strings.Join(res, ",")
		if scope, ok, _ := unstructured.NestedString(rm, "scope"); ok && scope != "" {
			entry += "[" + scope + "]"
		}
		out = append(out, entry)
	}
	sort.Strings(out)
	return strings.Join(out, ";")
}

func diffConfigMap(oldObj, newObj any) ([]FieldChange, []string) {
	oldCM, ok1 := oldObj.(*corev1.ConfigMap)
	newCM, ok2 := newObj.(*corev1.ConfigMap)
	if !ok1 || !ok2 {
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	// Parseable structured values are path- and pattern-redacted before
	// emission; all other values remain key-only.
	oldKeys := getMapKeys(oldCM.Data)
	newKeys := getMapKeys(newCM.Data)

	addedKeys := diffStringSlices(newKeys, oldKeys)
	removedKeys := diffStringSlices(oldKeys, newKeys)
	modifiedKeys := getModifiedKeys(oldCM.Data, newCM.Data)

	if len(addedKeys) > 0 {
		changes = append(changes, FieldChange{
			Path:     "data (added keys)",
			OldValue: nil,
			NewValue: addedKeys,
		})
		summary = append(summary, fmt.Sprintf("added keys: %v", addedKeys))
	}
	if len(removedKeys) > 0 {
		changes = append(changes, FieldChange{
			Path:     "data (removed keys)",
			OldValue: removedKeys,
			NewValue: nil,
		})
		summary = append(summary, fmt.Sprintf("removed keys: %v", removedKeys))
	}
	if len(modifiedKeys) > 0 {
		// A reordered key is named, not structurally diffed: the entry-level
		// diff would report every moved entry as a change.
		reordered := reorderedValueKeys(oldCM.Data, newCM.Data, modifiedKeys)
		structured, structuredSummary, fallback := diffConfigMapModifiedKeys(oldCM.Data, newCM.Data, slices.DeleteFunc(slices.Clone(modifiedKeys), func(key string) bool {
			return slices.Contains(reordered, key)
		}))
		fallback = append(fallback, reordered...)
		sort.Strings(fallback)
		changes = append(changes, structured...)
		summary = append(summary, structuredSummary...)
		if len(fallback) > 0 {
			changes = append(changes, FieldChange{
				Path:     "data (modified keys)",
				OldValue: fallback,
				NewValue: fallback,
			})
			summary = append(summary, fmt.Sprintf("modified keys: %v", fallback))
		}
		appendReorderedKeys(&changes, &summary, "data", reordered)
	}

	appendSensitiveMapChanges(&changes, &summary, "binaryData", oldCM.BinaryData, newCM.BinaryData, false)

	// Immutable flag flips are user-meaningful (locks the CM until recreated).
	oldImmut := oldCM.Immutable != nil && *oldCM.Immutable
	newImmut := newCM.Immutable != nil && *newCM.Immutable
	if oldImmut != newImmut {
		changes = append(changes, FieldChange{Path: "immutable", OldValue: oldImmut, NewValue: newImmut})
		if newImmut {
			summary = append(summary, "marked immutable")
		} else {
			summary = append(summary, "immutable cleared")
		}
	}

	return changes, summary
}

func diffSecret(oldObj, newObj any) ([]FieldChange, []string) {
	oldSecret, ok1 := oldObj.(*corev1.Secret)
	newSecret, ok2 := newObj.(*corev1.Secret)
	if !ok1 || !ok2 {
		return nil, nil
	}

	var changes []FieldChange
	var summary []string
	appendSensitiveMapChanges(&changes, &summary, "data", oldSecret.Data, newSecret.Data, true)
	appendSensitiveMapChanges(&changes, &summary, "stringData", oldSecret.StringData, newSecret.StringData, true)

	if oldSecret.Type != newSecret.Type {
		changes = append(changes, FieldChange{Path: "type", OldValue: oldSecret.Type, NewValue: newSecret.Type})
		summary = append(summary, fmt.Sprintf("type changed from %s to %s", oldSecret.Type, newSecret.Type))
	}
	oldImmutable := oldSecret.Immutable != nil && *oldSecret.Immutable
	newImmutable := newSecret.Immutable != nil && *newSecret.Immutable
	if oldImmutable != newImmutable {
		changes = append(changes, FieldChange{Path: "immutable", OldValue: oldImmutable, NewValue: newImmutable})
		summary = append(summary, "immutable changed")
	}

	return changes, summary
}

func diffSealedSecret(oldObj, newObj any) ([]FieldChange, []string) {
	oldSecret, newSecret, ok := unstructuredPair(oldObj, newObj)
	if !ok {
		return nil, nil
	}

	oldData, _, _ := unstructured.NestedMap(oldSecret.Object, "spec", "encryptedData")
	newData, _, _ := unstructured.NestedMap(newSecret.Object, "spec", "encryptedData")
	var changes []FieldChange
	var summary []string
	appendSensitiveMapChanges(&changes, &summary, "spec.encryptedData", oldData, newData, false)
	if len(changes) == 0 {
		oldGeneration, newGeneration := oldSecret.GetGeneration(), newSecret.GetGeneration()
		if oldGeneration != newGeneration && oldGeneration > 0 && newGeneration > 0 {
			changes = append(changes, FieldChange{Path: "spec", OldValue: "changed", NewValue: "changed"})
			summary = append(summary, "sealed secret configuration changed")
		}
	}

	for _, change := range genericConditionChanges(oldSecret, newSecret, "status", "conditions") {
		changes = append(changes, change)
		summary = append(summary, fmt.Sprintf("%s changed", change.Path))
	}

	return changes, summary
}

// appendSensitiveMapChanges records key names only, never values. With
// orderAware, a modified key whose new value holds the same comma-separated
// entries in another order is also listed under "(reordered keys)". It stays
// under "(modified keys)" too, so a reader that doesn't know the annotation
// still sees a change.
func appendSensitiveMapChanges[T any](changes *[]FieldChange, summary *[]string, field string, oldData, newData map[string]T, orderAware bool) {
	oldKeys := genericMapKeys(oldData)
	newKeys := genericMapKeys(newData)
	added := diffStringSlices(newKeys, oldKeys)
	removed := diffStringSlices(oldKeys, newKeys)
	var modified []string
	for key, oldValue := range oldData {
		if newValue, ok := newData[key]; ok && !reflect.DeepEqual(oldValue, newValue) {
			modified = append(modified, key)
		}
	}
	sort.Strings(modified)

	if len(added) > 0 {
		*changes = append(*changes, FieldChange{Path: field + " (added keys)", NewValue: added})
		*summary = append(*summary, fmt.Sprintf("%s added keys: %v", field, added))
	}
	if len(removed) > 0 {
		*changes = append(*changes, FieldChange{Path: field + " (removed keys)", OldValue: removed})
		*summary = append(*summary, fmt.Sprintf("%s removed keys: %v", field, removed))
	}
	if len(modified) > 0 {
		*changes = append(*changes, FieldChange{
			Path:     field + " (modified keys)",
			OldValue: modified,
			NewValue: modified,
		})
		*summary = append(*summary, fmt.Sprintf("%s modified keys: %v", field, modified))
	}
	if orderAware {
		appendReorderedKeys(changes, summary, field, reorderedValueKeys(oldData, newData, modified))
	}
}

func appendReorderedKeys(changes *[]FieldChange, summary *[]string, field string, reordered []string) {
	if len(reordered) == 0 {
		return
	}
	*changes = append(*changes, FieldChange{Path: field + ReorderedKeysPathSuffix, OldValue: reordered, NewValue: reordered})
	*summary = append(*summary, fmt.Sprintf("%s reordered keys: %v", field, reordered))
}

const (
	configMapStructuredValueBytes = 64 * 1024
	configMapStructuredFieldCap   = 50
	configMapStructuredDepthCap   = 8
	configMapStructuredNodeCap    = 1000
)

func diffConfigMapModifiedKeys(oldData, newData map[string]string, keys []string) ([]FieldChange, []string, []string) {
	var changes []FieldChange
	var summary []string
	var fallback []string
	for _, key := range keys {
		structured, ok := structuredConfigValueDiff(key, oldData[key], newData[key])
		if !ok || len(structured) == 0 || len(changes)+len(structured) > configMapStructuredFieldCap {
			fallback = append(fallback, key)
			continue
		}
		changes = append(changes, structured...)
		if len(structured) == 1 {
			summary = append(summary, fmt.Sprintf("%s changed", structured[0].Path))
		} else {
			summary = append(summary, fmt.Sprintf("%s: %d structured fields changed", key, len(structured)))
		}
	}
	return changes, summary, fallback
}

func structuredConfigValueDiff(key, oldVal, newVal string) ([]FieldChange, bool) {
	if len(oldVal) > configMapStructuredValueBytes || len(newVal) > configMapStructuredValueBytes {
		return nil, false
	}
	if !shouldParseStructuredConfigValue(key, oldVal, newVal) {
		return nil, false
	}
	oldParsed, okOld := parseStructuredConfigValue(key, oldVal)
	newParsed, okNew := parseStructuredConfigValue(key, newVal)
	if !okOld || !okNew {
		return nil, false
	}
	state := structuredDiffState{
		fieldCap:     configMapStructuredFieldCap,
		nodeCap:      configMapStructuredNodeCap,
		redactValues: isPropertiesConfigKey(key),
	}
	// What a value is called tells whether it is a secret, as in {"name":
	// "DB_PASSWORD", "value": …}, so hide those before the values are taken apart.
	oldClean, errOld := redact.Object(oldParsed)
	newClean, errNew := redact.Object(newParsed)
	if errOld != nil || errNew != nil {
		return nil, false
	}
	state.diff(fmt.Sprintf("data.%s", key), oldParsed, newParsed, oldClean, newClean, 0)
	if state.capped {
		return nil, false
	}
	return state.changes, true
}

func shouldParseStructuredConfigValue(key, oldVal, newVal string) bool {
	lowerKey := strings.ToLower(strings.TrimSpace(key))
	if strings.HasSuffix(lowerKey, ".json") || strings.HasSuffix(lowerKey, ".yaml") || strings.HasSuffix(lowerKey, ".yml") || isPropertiesConfigKey(lowerKey) {
		return true
	}
	return looksLikeStructuredConfigValue(oldVal) && looksLikeStructuredConfigValue(newVal)
}

func looksLikeStructuredConfigValue(value string) bool {
	trimmed := strings.TrimSpace(value)
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		return true
	}

	// A block threshold avoids common one-line prose; structuredRoot remains
	// the fail-closed guard after YAML parsing.
	significantLines := 0
	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		significantLines++
		if significantLines >= 2 {
			return true
		}
	}
	return false
}

func parseStructuredConfigValue(key, value string) (any, bool) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return nil, false
	}
	if isPropertiesConfigKey(key) {
		if parsed, ok := parsePropertiesConfigValue(trimmed); ok {
			return parsed, true
		}
	}
	var parsed any
	if json.Unmarshal([]byte(trimmed), &parsed) == nil && structuredRoot(parsed) {
		return normalizeStructuredValue(parsed), true
	}
	// YAML parsers may accept a leading flow collection while ignoring trailing
	// format-specific text, so bracketed values must be valid JSON.
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		return nil, false
	}
	if parsed, ok := parseSingleStructuredYAML(trimmed); ok {
		return parsed, true
	}
	return nil, false
}

func parseSingleStructuredYAML(value string) (any, bool) {
	decoder := k8syaml.NewYAMLOrJSONDecoder(strings.NewReader(value), 4096)
	var parsed any
	if err := decoder.Decode(&parsed); err != nil || !structuredRoot(parsed) {
		return nil, false
	}
	for {
		var extra any
		err := decoder.Decode(&extra)
		if err == io.EOF {
			return normalizeStructuredValue(parsed), true
		}
		if err != nil || extra != nil {
			return nil, false
		}
	}
}

func isPropertiesConfigKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	return strings.HasSuffix(lower, ".properties") || isDotEnvConfigKey(lower)
}

func isDotEnvConfigKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	// A structured extension wins: app.env.yaml / app.env.json are YAML/JSON
	// overlay files that happen to contain ".env.", not dotenv content.
	if strings.HasSuffix(lower, ".yaml") || strings.HasSuffix(lower, ".yml") || strings.HasSuffix(lower, ".json") {
		return false
	}
	return lower == ".env" || strings.HasPrefix(lower, ".env.") ||
		strings.HasSuffix(lower, ".env") || strings.Contains(lower, ".env.")
}

func parsePropertiesConfigValue(value string) (any, bool) {
	parsed := map[string]any{}
	for _, rawLine := range strings.Split(value, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#!") || strings.HasSuffix(line, "\\") {
			return nil, false
		}
		if strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || !validPropertiesKey(key) {
			return nil, false
		}
		if _, duplicate := parsed[key]; duplicate {
			return nil, false
		}
		parsed[key] = strings.TrimSpace(val)
	}
	return parsed, len(parsed) > 0
}

func validPropertiesKey(key string) bool {
	if key == "" {
		return false
	}
	for _, ch := range key {
		if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' ||
			ch == '_' || ch == '-' || ch == '.' || ch == '/' {
			continue
		}
		return false
	}
	return true
}

func structuredRoot(value any) bool {
	switch value.(type) {
	case map[string]any, map[any]any, []any:
		return true
	default:
		return false
	}
}

func normalizeStructuredValue(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, child := range typed {
			out[k] = normalizeStructuredValue(child)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(typed))
		for k, child := range typed {
			out[fmt.Sprint(k)] = normalizeStructuredValue(child)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, child := range typed {
			out[i] = normalizeStructuredValue(child)
		}
		return out
	default:
		return typed
	}
}

type structuredDiffState struct {
	changes      []FieldChange
	fields       int
	nodes        int
	fieldCap     int
	nodeCap      int
	redactValues bool
	capped       bool
}

// diff compares the values, and adds the clean ones of what differs.
func (s *structuredDiffState) diff(path string, oldVal, newVal, oldClean, newClean any, depth int) {
	if s.capped {
		return
	}
	s.nodes++
	if s.nodes > s.nodeCap || depth > configMapStructuredDepthCap {
		s.capped = true
		return
	}

	oldMap, oldIsMap := oldVal.(map[string]any)
	newMap, newIsMap := newVal.(map[string]any)
	if oldIsMap && newIsMap {
		keys := make(map[string]struct{}, len(oldMap)+len(newMap))
		for k := range oldMap {
			keys[k] = struct{}{}
		}
		for k := range newMap {
			keys[k] = struct{}{}
		}
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		oldCleanMap, _ := oldClean.(map[string]any)
		newCleanMap, _ := newClean.(map[string]any)
		for _, k := range sorted {
			s.diff(path+"."+k, oldMap[k], newMap[k], oldCleanMap[k], newCleanMap[k], depth+1)
		}
		return
	}

	oldSlice, oldIsSlice := oldVal.([]any)
	newSlice, newIsSlice := newVal.([]any)
	if oldIsSlice && newIsSlice {
		if len(oldSlice) != len(newSlice) {
			s.add(path, oldClean, newClean, depth)
			return
		}
		oldCleanSlice, _ := oldClean.([]any)
		newCleanSlice, _ := newClean.([]any)
		for i := range oldSlice {
			s.diff(fmt.Sprintf("%s[%d]", path, i), oldSlice[i], newSlice[i], oldCleanSlice[i], newCleanSlice[i], depth+1)
		}
		return
	}

	if !reflect.DeepEqual(oldVal, newVal) {
		s.add(path, oldClean, newClean, depth)
	}
}

func (s *structuredDiffState) add(path string, oldVal, newVal any, depth int) {
	if s.fields >= s.fieldCap {
		s.capped = true
		return
	}
	s.fields++
	if s.redactValues {
		oldVal = redactPresentConfigValue(oldVal)
		newVal = redactPresentConfigValue(newVal)
	}
	oldSanitized := s.sanitizeConfigValue(path, oldVal, depth)
	newSanitized := s.sanitizeConfigValue(path, newVal, depth)
	if s.capped {
		return
	}
	s.changes = append(s.changes, FieldChange{
		Path:     path,
		OldValue: oldSanitized,
		NewValue: newSanitized,
	})
}

func redactPresentConfigValue(value any) any {
	if value == nil {
		return nil
	}
	return "[REDACTED]"
}

func (s *structuredDiffState) sanitizeConfigValue(path string, value any, depth int) any {
	if s.capped {
		return nil
	}
	s.nodes++
	if s.nodes > s.nodeCap || depth > configMapStructuredDepthCap {
		s.capped = true
		return nil
	}
	if sensitivePath(path) {
		return "[REDACTED]"
	}
	switch typed := value.(type) {
	case string:
		return truncateConfigScalar(redaction.RedactSecrets(typed), 200)
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, child := range typed {
			if s.fields >= s.fieldCap {
				s.capped = true
				return nil
			}
			s.fields++
			out[k] = s.sanitizeConfigValue(path+"."+k, child, depth+1)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, child := range typed {
			out[i] = s.sanitizeConfigValue(fmt.Sprintf("%s[%d]", path, i), child, depth+1)
		}
		return out
	case nil:
		return nil
	default:
		return typed
	}
}

func sensitivePath(path string) bool {
	if redaction.IsSensitiveEnvName(path) {
		return true
	}
	parts := strings.FieldsFunc(path, func(r rune) bool { return r == '.' || r == '[' || r == ']' || r == '/' || r == '-' || r == '_' })
	for i, part := range parts {
		if redaction.IsSensitiveEnvName(part) || sensitiveConfigPathPart(parts, i) {
			return true
		}
	}
	return false
}

func sensitiveConfigPathPart(parts []string, index int) bool {
	part := strings.ToLower(parts[index])
	switch part {
	case "pass", "pw", "pwd", "passphrase", "cred", "creds":
		return true
	case "auth", "dsn", "webhook":
		return terminalConfigPathPart(parts, index)
	case "key":
		if index > 0 && sensitiveConfigKeyQualifier(parts[index-1]) {
			return true
		}
	}
	for _, suffix := range []string{"pass", "pwd", "pw", "key"} {
		if qualifier, ok := strings.CutSuffix(part, suffix); ok && qualifier != "" && sensitiveConfigKeyQualifier(qualifier) {
			return true
		}
	}
	return false
}

func terminalConfigPathPart(parts []string, index int) bool {
	for _, part := range parts[index+1:] {
		if part == "" {
			return false
		}
		for _, char := range part {
			if char < '0' || char > '9' {
				return false
			}
		}
	}
	return true
}

func sensitiveConfigKeyQualifier(part string) bool {
	switch strings.ToLower(part) {
	case "access", "admin", "api", "app", "auth", "client", "database", "db", "encryption", "hmac", "jwt", "license", "master", "mongo", "mongodb", "mysql", "pg", "postgres", "postgresql", "private", "redis", "secret", "signing", "smtp", "ssh", "stripe", "tls", "user":
		return true
	default:
		return false
	}
}

func truncateConfigScalar(value string, max int) string {
	value = redaction.BeforeCut(value, max)
	if len(value) <= max {
		return value
	}
	return value[:max-1] + "…"
}

// diffIngress computes diff for Ingress resources
func diffIngress(oldObj, newObj any) ([]FieldChange, []string) {
	oldIng, ok1 := oldObj.(*networkingv1.Ingress)
	newIng, ok2 := newObj.(*networkingv1.Ingress)
	if !ok1 || !ok2 {
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	// Rules keyed by host report which rule came or went; otherwise only the
	// count is comparable.
	rulesKeyedByHost := false
	if !reflect.DeepEqual(oldIng.Spec.Rules, newIng.Spec.Rules) {
		if ruleChanges, ruleSummary, keyed := keyedListChanges("spec.rules", "rule", ingressRulesList(oldIng), ingressRulesList(newIng), ingressRuleBackends); keyed {
			rulesKeyedByHost = true
			changes = append(changes, ruleChanges...)
			summary = append(summary, ruleSummary...)
		} else if len(oldIng.Spec.Rules) != len(newIng.Spec.Rules) {
			changes = append(changes, FieldChange{
				Path:     "spec.rules",
				OldValue: len(oldIng.Spec.Rules),
				NewValue: len(newIng.Spec.Rules),
			})
			summary = append(summary, fmt.Sprintf("rules: %d→%d", len(oldIng.Spec.Rules), len(newIng.Spec.Rules)))
		}
	}

	// Check TLS
	oldTLS := len(oldIng.Spec.TLS)
	newTLS := len(newIng.Spec.TLS)
	if oldTLS != newTLS {
		changes = append(changes, FieldChange{
			Path:     "spec.tls",
			OldValue: oldTLS,
			NewValue: newTLS,
		})
		summary = append(summary, fmt.Sprintf("tls: %d→%d", oldTLS, newTLS))
	}

	// Check LoadBalancer status (address assignment)
	oldLBAddrs := getIngressLBAddresses(oldIng.Status.LoadBalancer.Ingress)
	newLBAddrs := getIngressLBAddresses(newIng.Status.LoadBalancer.Ingress)
	if !equalStringSlices(oldLBAddrs, newLBAddrs) {
		if len(oldLBAddrs) == 0 && len(newLBAddrs) > 0 {
			changes = append(changes, FieldChange{
				Path:     "status.loadBalancer.ingress",
				OldValue: nil,
				NewValue: newLBAddrs,
			})
			summary = append(summary, fmt.Sprintf("LB ready: %s", joinStrings(newLBAddrs, ", ")))
		} else if len(newLBAddrs) == 0 && len(oldLBAddrs) > 0 {
			changes = append(changes, FieldChange{
				Path:     "status.loadBalancer.ingress",
				OldValue: oldLBAddrs,
				NewValue: nil,
			})
			summary = append(summary, "LB removed")
		} else {
			changes = append(changes, FieldChange{
				Path:     "status.loadBalancer.ingress",
				OldValue: oldLBAddrs,
				NewValue: newLBAddrs,
			})
			summary = append(summary, "LB addresses changed")
		}
	}

	// Check hosts
	oldHosts := getIngressHosts(oldIng.Spec.Rules)
	newHosts := getIngressHosts(newIng.Spec.Rules)
	if !equalStringSlices(oldHosts, newHosts) {
		changes = append(changes, FieldChange{
			Path:     "spec.rules[*].host",
			OldValue: oldHosts,
			NewValue: newHosts,
		})
		// Host-keyed rule rows already name each host that came or went.
		if !rulesKeyedByHost {
			summary = append(summary, "hosts changed")
		}
	}

	return changes, summary
}

// getIngressLBAddresses extracts IP/hostname addresses from Ingress LoadBalancer status
func getIngressLBAddresses(ingress []networkingv1.IngressLoadBalancerIngress) []string {
	var addrs []string
	for _, ing := range ingress {
		if ing.IP != "" {
			addrs = append(addrs, ing.IP)
		} else if ing.Hostname != "" {
			addrs = append(addrs, ing.Hostname)
		}
	}
	return addrs
}

// getIngressHosts extracts hosts from Ingress rules
func getIngressHosts(rules []networkingv1.IngressRule) []string {
	var hosts []string
	for _, rule := range rules {
		if rule.Host != "" {
			hosts = append(hosts, rule.Host)
		}
	}
	return hosts
}

// diffReplicaSet computes diff for ReplicaSet resources
func diffReplicaSet(oldObj, newObj any) ([]FieldChange, []string) {
	oldRS, ok1 := oldObj.(*appsv1.ReplicaSet)
	newRS, ok2 := newObj.(*appsv1.ReplicaSet)
	if !ok1 || !ok2 {
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	// Check replicas
	oldReplicas := int32(1)
	newReplicas := int32(1)
	if oldRS.Spec.Replicas != nil {
		oldReplicas = *oldRS.Spec.Replicas
	}
	if newRS.Spec.Replicas != nil {
		newReplicas = *newRS.Spec.Replicas
	}
	if oldReplicas != newReplicas {
		changes = append(changes, FieldChange{
			Path:     "spec.replicas",
			OldValue: oldReplicas,
			NewValue: newReplicas,
		})
		summary = append(summary, fmt.Sprintf("replicas: %d→%d", oldReplicas, newReplicas))
	}

	// Check ready replicas
	if oldRS.Status.ReadyReplicas != newRS.Status.ReadyReplicas {
		changes = append(changes, FieldChange{
			Path:     "status.readyReplicas",
			OldValue: oldRS.Status.ReadyReplicas,
			NewValue: newRS.Status.ReadyReplicas,
		})
		summary = append(summary, fmt.Sprintf("ready: %d→%d", oldRS.Status.ReadyReplicas, newRS.Status.ReadyReplicas))
	}

	if oldRS.Status.AvailableReplicas != newRS.Status.AvailableReplicas {
		changes = append(changes, FieldChange{
			Path:     "status.availableReplicas",
			OldValue: oldRS.Status.AvailableReplicas,
			NewValue: newRS.Status.AvailableReplicas,
		})
		if oldRS.Status.ReadyReplicas == newRS.Status.ReadyReplicas {
			summary = append(summary, fmt.Sprintf("available: %d→%d", oldRS.Status.AvailableReplicas, newRS.Status.AvailableReplicas))
		}
	}

	// ReplicaFailure=True surfaces pod-create failures (quota, image pull, scheduling).
	oldRF := getReplicaSetConditionStatus(oldRS, appsv1.ReplicaSetReplicaFailure)
	newRF := getReplicaSetConditionStatus(newRS, appsv1.ReplicaSetReplicaFailure)
	if oldRF != newRF && (oldRF != "" || newRF != "") {
		changes = append(changes, FieldChange{
			Path:     "status.conditions[ReplicaFailure]",
			OldValue: oldRF,
			NewValue: newRF,
		})
		summary = append(summary, fmt.Sprintf("ReplicaFailure: %s→%s", oldRF, newRF))
	}

	return changes, summary
}

// diffDaemonSet computes diff for DaemonSet resources
func diffDaemonSet(oldObj, newObj any) ([]FieldChange, []string) {
	oldDS, ok1 := oldObj.(*appsv1.DaemonSet)
	newDS, ok2 := newObj.(*appsv1.DaemonSet)
	if !ok1 || !ok2 {
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	imageChanges, imageSummary := diffContainerImages(oldDS.Spec.Template.Spec, newDS.Spec.Template.Spec)
	changes = append(changes, imageChanges...)
	summary = append(summary, imageSummary...)

	podTemplateChanges, podTemplateSummary := diffPodTemplateConfig(oldDS.Spec.Template.Spec, newDS.Spec.Template.Spec)
	changes = append(changes, podTemplateChanges...)
	summary = append(summary, podTemplateSummary...)

	templateMetaChanges, templateMetaSummary := diffPodTemplateMetadata(oldDS.Spec.Template.ObjectMeta, newDS.Spec.Template.ObjectMeta)
	changes = append(changes, templateMetaChanges...)
	summary = append(summary, templateMetaSummary...)

	rolloutChanges, rolloutSummary := diffDaemonSetRolloutConfig(oldDS.Spec, newDS.Spec)
	changes = append(changes, rolloutChanges...)
	summary = append(summary, rolloutSummary...)

	// Check desired/ready
	if oldDS.Status.DesiredNumberScheduled != newDS.Status.DesiredNumberScheduled {
		changes = append(changes, FieldChange{
			Path:     "status.desiredNumberScheduled",
			OldValue: oldDS.Status.DesiredNumberScheduled,
			NewValue: newDS.Status.DesiredNumberScheduled,
		})
		summary = append(summary, fmt.Sprintf("desired: %d→%d", oldDS.Status.DesiredNumberScheduled, newDS.Status.DesiredNumberScheduled))
	}

	// Check ready pods
	if oldDS.Status.NumberReady != newDS.Status.NumberReady {
		changes = append(changes, FieldChange{
			Path:     "status.numberReady",
			OldValue: oldDS.Status.NumberReady,
			NewValue: newDS.Status.NumberReady,
		})
		summary = append(summary, fmt.Sprintf("ready: %d→%d", oldDS.Status.NumberReady, newDS.Status.NumberReady))
	}

	// Check updated pods (rollout progress)
	if oldDS.Status.UpdatedNumberScheduled != newDS.Status.UpdatedNumberScheduled {
		changes = append(changes, FieldChange{
			Path:     "status.updatedNumberScheduled",
			OldValue: oldDS.Status.UpdatedNumberScheduled,
			NewValue: newDS.Status.UpdatedNumberScheduled,
		})
		summary = append(summary, fmt.Sprintf("updated: %d→%d nodes", oldDS.Status.UpdatedNumberScheduled, newDS.Status.UpdatedNumberScheduled))
	}

	// Check unavailable
	if oldDS.Status.NumberUnavailable != newDS.Status.NumberUnavailable {
		changes = append(changes, FieldChange{
			Path:     "status.numberUnavailable",
			OldValue: oldDS.Status.NumberUnavailable,
			NewValue: newDS.Status.NumberUnavailable,
		})
		if newDS.Status.NumberUnavailable > 0 {
			summary = append(summary, fmt.Sprintf("unavailable: %d", newDS.Status.NumberUnavailable))
		}
	}

	// NumberMisscheduled = pods running on nodes the selector now excludes
	// (e.g. taint added). Real signal that a tolerations/selector change took effect.
	if oldDS.Status.NumberMisscheduled != newDS.Status.NumberMisscheduled {
		changes = append(changes, FieldChange{
			Path:     "status.numberMisscheduled",
			OldValue: oldDS.Status.NumberMisscheduled,
			NewValue: newDS.Status.NumberMisscheduled,
		})
		if newDS.Status.NumberMisscheduled > 0 {
			summary = append(summary, fmt.Sprintf("misscheduled: %d", newDS.Status.NumberMisscheduled))
		}
	}

	return changes, summary
}

// diffStatefulSet computes diff for StatefulSet resources
func diffStatefulSet(oldObj, newObj any) ([]FieldChange, []string) {
	oldSTS, ok1 := oldObj.(*appsv1.StatefulSet)
	newSTS, ok2 := newObj.(*appsv1.StatefulSet)
	if !ok1 || !ok2 {
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	// Check replicas (spec)
	oldReplicas := int32(1)
	newReplicas := int32(1)
	if oldSTS.Spec.Replicas != nil {
		oldReplicas = *oldSTS.Spec.Replicas
	}
	if newSTS.Spec.Replicas != nil {
		newReplicas = *newSTS.Spec.Replicas
	}
	if oldReplicas != newReplicas {
		changes = append(changes, FieldChange{
			Path:     "spec.replicas",
			OldValue: oldReplicas,
			NewValue: newReplicas,
		})
		summary = append(summary, fmt.Sprintf("replicas: %d→%d", oldReplicas, newReplicas))
	}

	imageChanges, imageSummary := diffContainerImages(oldSTS.Spec.Template.Spec, newSTS.Spec.Template.Spec)
	changes = append(changes, imageChanges...)
	summary = append(summary, imageSummary...)

	podTemplateChanges, podTemplateSummary := diffPodTemplateConfig(oldSTS.Spec.Template.Spec, newSTS.Spec.Template.Spec)
	changes = append(changes, podTemplateChanges...)
	summary = append(summary, podTemplateSummary...)

	templateMetaChanges, templateMetaSummary := diffPodTemplateMetadata(oldSTS.Spec.Template.ObjectMeta, newSTS.Spec.Template.ObjectMeta)
	changes = append(changes, templateMetaChanges...)
	summary = append(summary, templateMetaSummary...)

	rolloutChanges, rolloutSummary := diffStatefulSetRolloutConfig(oldSTS.Spec, newSTS.Spec)
	changes = append(changes, rolloutChanges...)
	summary = append(summary, rolloutSummary...)

	// Check ready replicas
	if oldSTS.Status.ReadyReplicas != newSTS.Status.ReadyReplicas {
		changes = append(changes, FieldChange{
			Path:     "status.readyReplicas",
			OldValue: oldSTS.Status.ReadyReplicas,
			NewValue: newSTS.Status.ReadyReplicas,
		})
		summary = append(summary, fmt.Sprintf("ready: %d→%d", oldSTS.Status.ReadyReplicas, newSTS.Status.ReadyReplicas))
	}

	// Check updated replicas (rolling update progress)
	if oldSTS.Status.UpdatedReplicas != newSTS.Status.UpdatedReplicas {
		changes = append(changes, FieldChange{
			Path:     "status.updatedReplicas",
			OldValue: oldSTS.Status.UpdatedReplicas,
			NewValue: newSTS.Status.UpdatedReplicas,
		})
		if oldSTS.Status.ReadyReplicas == newSTS.Status.ReadyReplicas {
			summary = append(summary, fmt.Sprintf("updated: %d→%d", oldSTS.Status.UpdatedReplicas, newSTS.Status.UpdatedReplicas))
		}
	}

	// Check current revision vs update revision
	if oldSTS.Status.CurrentRevision != newSTS.Status.CurrentRevision {
		changes = append(changes, FieldChange{
			Path:     "status.currentRevision",
			OldValue: oldSTS.Status.CurrentRevision,
			NewValue: newSTS.Status.CurrentRevision,
		})
		summary = append(summary, "revision updated")
	}

	if oldSTS.Status.AvailableReplicas != newSTS.Status.AvailableReplicas {
		changes = append(changes, FieldChange{
			Path:     "status.availableReplicas",
			OldValue: oldSTS.Status.AvailableReplicas,
			NewValue: newSTS.Status.AvailableReplicas,
		})
		if oldSTS.Status.ReadyReplicas == newSTS.Status.ReadyReplicas {
			summary = append(summary, fmt.Sprintf("available: %d→%d", oldSTS.Status.AvailableReplicas, newSTS.Status.AvailableReplicas))
		}
	}

	return changes, summary
}

// diffHPA computes diff for HorizontalPodAutoscaler resources
func diffHPA(oldObj, newObj any) ([]FieldChange, []string) {
	oldHPA, ok1 := oldObj.(*autoscalingv2.HorizontalPodAutoscaler)
	newHPA, ok2 := newObj.(*autoscalingv2.HorizontalPodAutoscaler)
	if !ok1 || !ok2 {
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	// Check min replicas
	oldMin := int32(1)
	newMin := int32(1)
	if oldHPA.Spec.MinReplicas != nil {
		oldMin = *oldHPA.Spec.MinReplicas
	}
	if newHPA.Spec.MinReplicas != nil {
		newMin = *newHPA.Spec.MinReplicas
	}
	if oldMin != newMin {
		changes = append(changes, FieldChange{
			Path:     "spec.minReplicas",
			OldValue: oldMin,
			NewValue: newMin,
		})
		summary = append(summary, fmt.Sprintf("minReplicas: %d→%d", oldMin, newMin))
	}

	// Check max replicas
	if oldHPA.Spec.MaxReplicas != newHPA.Spec.MaxReplicas {
		changes = append(changes, FieldChange{
			Path:     "spec.maxReplicas",
			OldValue: oldHPA.Spec.MaxReplicas,
			NewValue: newHPA.Spec.MaxReplicas,
		})
		summary = append(summary, fmt.Sprintf("maxReplicas: %d→%d", oldHPA.Spec.MaxReplicas, newHPA.Spec.MaxReplicas))
	}

	// Check current replicas (scaling event)
	if oldHPA.Status.CurrentReplicas != newHPA.Status.CurrentReplicas {
		changes = append(changes, FieldChange{
			Path:     "status.currentReplicas",
			OldValue: oldHPA.Status.CurrentReplicas,
			NewValue: newHPA.Status.CurrentReplicas,
		})
		direction := "scaled up"
		if newHPA.Status.CurrentReplicas < oldHPA.Status.CurrentReplicas {
			direction = "scaled down"
		}
		summary = append(summary, fmt.Sprintf("%s: %d→%d", direction, oldHPA.Status.CurrentReplicas, newHPA.Status.CurrentReplicas))
	}

	// Check desired replicas (scaling decision)
	if oldHPA.Status.DesiredReplicas != newHPA.Status.DesiredReplicas {
		changes = append(changes, FieldChange{
			Path:     "status.desiredReplicas",
			OldValue: oldHPA.Status.DesiredReplicas,
			NewValue: newHPA.Status.DesiredReplicas,
		})
		if oldHPA.Status.CurrentReplicas == newHPA.Status.CurrentReplicas {
			// Only show desired if current didn't change (otherwise it's redundant)
			summary = append(summary, fmt.Sprintf("target: %d→%d replicas", oldHPA.Status.DesiredReplicas, newHPA.Status.DesiredReplicas))
		}
	}

	// Conditions: ScalingActive=False means HPA can't fetch metrics. AbleToScale=False
	// means it's hit a cooldown / spec error. ScalingLimited=True means the policy
	// capped the decision. All three are silent failures without this.
	for _, condType := range []autoscalingv2.HorizontalPodAutoscalerConditionType{
		autoscalingv2.ScalingActive, autoscalingv2.AbleToScale, autoscalingv2.ScalingLimited,
	} {
		oldStatus := getHPAConditionStatus(oldHPA, condType)
		newStatus := getHPAConditionStatus(newHPA, condType)
		if oldStatus != newStatus && (oldStatus != "" || newStatus != "") {
			changes = append(changes, FieldChange{
				Path:     fmt.Sprintf("status.conditions[%s]", condType),
				OldValue: oldStatus,
				NewValue: newStatus,
			})
			summary = append(summary, fmt.Sprintf("%s: %s→%s", condType, oldStatus, newStatus))
		}
	}

	return changes, summary
}

// diffJob computes diff for Job resources
func diffJob(oldObj, newObj any) ([]FieldChange, []string) {
	oldJob, ok1 := oldObj.(*batchv1.Job)
	newJob, ok2 := newObj.(*batchv1.Job)
	if !ok1 || !ok2 {
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	// Check active pods
	if oldJob.Status.Active != newJob.Status.Active {
		changes = append(changes, FieldChange{
			Path:     "status.active",
			OldValue: oldJob.Status.Active,
			NewValue: newJob.Status.Active,
		})
		summary = append(summary, fmt.Sprintf("active: %d→%d", oldJob.Status.Active, newJob.Status.Active))
	}

	// Check succeeded pods
	if oldJob.Status.Succeeded != newJob.Status.Succeeded {
		changes = append(changes, FieldChange{
			Path:     "status.succeeded",
			OldValue: oldJob.Status.Succeeded,
			NewValue: newJob.Status.Succeeded,
		})
		summary = append(summary, fmt.Sprintf("succeeded: %d→%d", oldJob.Status.Succeeded, newJob.Status.Succeeded))
	}

	// Check failed pods
	if oldJob.Status.Failed != newJob.Status.Failed {
		changes = append(changes, FieldChange{
			Path:     "status.failed",
			OldValue: oldJob.Status.Failed,
			NewValue: newJob.Status.Failed,
		})
		summary = append(summary, fmt.Sprintf("failed: %d→%d", oldJob.Status.Failed, newJob.Status.Failed))
	}

	// Check terminal conditions. CompletionTime alone misses Failed jobs
	// (which never set CompletionTime) and the FailureTarget signal.
	jobCondSummary := map[batchv1.JobConditionType]string{
		batchv1.JobComplete:      "completed",
		batchv1.JobFailed:        "failed",
		batchv1.JobFailureTarget: "failure target",
		batchv1.JobSuspended:     "suspended",
	}
	for _, condType := range []batchv1.JobConditionType{batchv1.JobComplete, batchv1.JobFailed, batchv1.JobSuspended, batchv1.JobFailureTarget} {
		oldStatus := getJobConditionStatus(oldJob, condType)
		newStatus := getJobConditionStatus(newJob, condType)
		if oldStatus != newStatus && (oldStatus != "" || newStatus != "") {
			changes = append(changes, FieldChange{
				Path:     fmt.Sprintf("status.conditions[%s]", condType),
				OldValue: oldStatus,
				NewValue: newStatus,
			})
			label := jobCondSummary[condType]
			switch newStatus {
			case "True":
				summary = append(summary, label)
			case "False":
				if oldStatus == "True" {
					summary = append(summary, "no longer "+label)
				} else {
					summary = append(summary, fmt.Sprintf("%s: %s→%s", condType, oldStatus, newStatus))
				}
			default:
				summary = append(summary, fmt.Sprintf("%s: %s→%s", condType, oldStatus, newStatus))
			}
		}
	}

	// First scheduling — startTime fills in when the controller picks up the job.
	if oldJob.Status.StartTime == nil && newJob.Status.StartTime != nil {
		changes = append(changes, FieldChange{
			Path:     "status.startTime",
			OldValue: nil,
			NewValue: newJob.Status.StartTime.Time,
		})
		summary = append(summary, "started")
	}

	// Check suspended
	oldSuspended := oldJob.Spec.Suspend != nil && *oldJob.Spec.Suspend
	newSuspended := newJob.Spec.Suspend != nil && *newJob.Spec.Suspend
	if oldSuspended != newSuspended {
		changes = append(changes, FieldChange{
			Path:     "spec.suspend",
			OldValue: oldSuspended,
			NewValue: newSuspended,
		})
		if newSuspended {
			summary = append(summary, "suspended")
		} else {
			summary = append(summary, "resumed")
		}
	}

	return changes, summary
}

// diffNode computes diff for Node resources
func diffNode(oldObj, newObj any) ([]FieldChange, []string) {
	oldNode, ok1 := oldObj.(*corev1.Node)
	newNode, ok2 := newObj.(*corev1.Node)
	if !ok1 || !ok2 {
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	// Check unschedulable (cordon/uncordon)
	if oldNode.Spec.Unschedulable != newNode.Spec.Unschedulable {
		changes = append(changes, FieldChange{
			Path:     "spec.unschedulable",
			OldValue: oldNode.Spec.Unschedulable,
			NewValue: newNode.Spec.Unschedulable,
		})
		if newNode.Spec.Unschedulable {
			summary = append(summary, "cordoned")
		} else {
			summary = append(summary, "uncordoned")
		}
	}

	// Check taints
	oldTaintValues := nodeTaintsByKey(oldNode.Spec.Taints)
	newTaintValues := nodeTaintsByKey(newNode.Spec.Taints)
	oldTaints := genericMapKeys(oldTaintValues)
	newTaints := genericMapKeys(newTaintValues)
	if !equalStringSlices(oldTaints, newTaints) {
		changes = append(changes, FieldChange{
			Path:     "spec.taints",
			OldValue: oldTaints,
			NewValue: newTaints,
		})
		added := diffStringSlices(newTaints, oldTaints)
		removed := diffStringSlices(oldTaints, newTaints)
		if len(added) > 0 {
			summary = append(summary, fmt.Sprintf("taints added: %v", added))
		}
		if len(removed) > 0 {
			summary = append(summary, fmt.Sprintf("taints removed: %v", removed))
		}
	}
	for _, key := range oldTaints {
		// Compare before redaction so sensitive value rotations remain visible.
		if newValues, ok := newTaintValues[key]; ok && !reflect.DeepEqual(oldTaintValues[key], newValues) {
			changes = append(changes, FieldChange{
				Path:     "spec.taints[" + key + "]",
				OldValue: nodeTaintDisplayValues(oldTaintValues[key]),
				NewValue: nodeTaintDisplayValues(newValues),
			})
			summary = append(summary, fmt.Sprintf("taint %s changed", key))
		}
	}

	joining := nodeJoining(newNode)
	for _, key := range changedMapKeys(oldNode.Labels, newNode.Labels) {
		if nodeMetadataKeyIgnored(key, false) {
			continue
		}
		oldVal, oldOK := oldNode.Labels[key]
		newVal, newOK := newNode.Labels[key]
		if joining && !oldOK && !nodePolicyMetadataKey(key) {
			continue
		}
		changes = append(changes, FieldChange{
			Path:     specPathKey("metadata.labels", key),
			OldValue: templateLabelValue(key, oldVal, oldOK),
			NewValue: templateLabelValue(key, newVal, newOK),
		})
		summary = append(summary, fmt.Sprintf("label %s %s", key, mapKeyVerb(oldOK, newOK)))
	}
	for _, key := range changedMapKeys(oldNode.Annotations, newNode.Annotations) {
		if nodeMetadataKeyIgnored(key, true) {
			continue
		}
		_, oldOK := oldNode.Annotations[key]
		_, newOK := newNode.Annotations[key]
		if joining && !oldOK && !nodePolicyMetadataKey(key) {
			continue
		}
		// Like pod-template annotations, these can hold arbitrary config or
		// credentials. Keep the field and presence without storing the value.
		oldShown, newShown := hiddenValues(oldOK, newOK)
		changes = append(changes, FieldChange{
			Path:     specPathKey("metadata.annotations", key),
			OldValue: oldShown,
			NewValue: newShown,
		})
		summary = append(summary, fmt.Sprintf("annotation %s %s", key, mapKeyVerb(oldOK, newOK)))
	}

	// Check pressure + ready conditions. MemoryPressure / DiskPressure /
	// PIDPressure flips signal imminent eviction or scheduling failures —
	// just as actionable as Ready, and previously missed entirely.
	for _, condType := range []corev1.NodeConditionType{
		corev1.NodeReady, corev1.NodeMemoryPressure, corev1.NodeDiskPressure,
		corev1.NodePIDPressure, corev1.NodeNetworkUnavailable,
	} {
		oldStatus := getNodeConditionStatus(oldNode, condType)
		newStatus := getNodeConditionStatus(newNode, condType)
		if oldStatus != newStatus {
			changes = append(changes, FieldChange{
				Path:     fmt.Sprintf("status.conditions[%s]", condType),
				OldValue: oldStatus,
				NewValue: newStatus,
			})
			summary = append(summary, fmt.Sprintf("%s: %s→%s", condType, oldStatus, newStatus))
		}
	}

	// Kubelet / kernel upgrades — captured by version flips on Node.Status.NodeInfo.
	if oldNode.Status.NodeInfo.KubeletVersion != newNode.Status.NodeInfo.KubeletVersion {
		changes = append(changes, FieldChange{
			Path:     "status.nodeInfo.kubeletVersion",
			OldValue: oldNode.Status.NodeInfo.KubeletVersion,
			NewValue: newNode.Status.NodeInfo.KubeletVersion,
		})
		summary = append(summary, fmt.Sprintf("kubelet: %s→%s", oldNode.Status.NodeInfo.KubeletVersion, newNode.Status.NodeInfo.KubeletVersion))
	}
	if oldNode.Status.NodeInfo.KernelVersion != newNode.Status.NodeInfo.KernelVersion {
		changes = append(changes, FieldChange{
			Path:     "status.nodeInfo.kernelVersion",
			OldValue: oldNode.Status.NodeInfo.KernelVersion,
			NewValue: newNode.Status.NodeInfo.KernelVersion,
		})
		summary = append(summary, "kernel upgraded")
	}

	// Allocatable capacity (cpu / memory / pods). Reduction during draining or
	// kubelet --reserved tuning is operator-relevant; expansion during hot-add
	// likewise. Capacity is the underlying physical; Allocatable is what the
	// scheduler sees and what changes more often, so we diff that one.
	for _, res := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory, corev1.ResourcePods} {
		oldVal := oldNode.Status.Allocatable[res]
		newVal := newNode.Status.Allocatable[res]
		if oldVal.Cmp(newVal) != 0 {
			changes = append(changes, FieldChange{
				Path:     fmt.Sprintf("status.allocatable.%s", res),
				OldValue: oldVal.String(),
				NewValue: newVal.String(),
			})
			summary = append(summary, fmt.Sprintf("allocatable %s: %s→%s", res, oldVal.String(), newVal.String()))
		}
	}

	return changes, summary
}

// diffPVC computes diff for PersistentVolumeClaim resources
func diffPVC(oldObj, newObj any) ([]FieldChange, []string) {
	oldPVC, ok1 := oldObj.(*corev1.PersistentVolumeClaim)
	newPVC, ok2 := newObj.(*corev1.PersistentVolumeClaim)
	if !ok1 || !ok2 {
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	// Check phase
	if oldPVC.Status.Phase != newPVC.Status.Phase {
		changes = append(changes, FieldChange{
			Path:     "status.phase",
			OldValue: string(oldPVC.Status.Phase),
			NewValue: string(newPVC.Status.Phase),
		})
		summary = append(summary, fmt.Sprintf("phase: %s→%s", oldPVC.Status.Phase, newPVC.Status.Phase))
	}

	// Check volume binding
	if oldPVC.Spec.VolumeName == "" && newPVC.Spec.VolumeName != "" {
		changes = append(changes, FieldChange{
			Path:     "spec.volumeName",
			OldValue: "",
			NewValue: newPVC.Spec.VolumeName,
		})
		summary = append(summary, fmt.Sprintf("bound to %s", newPVC.Spec.VolumeName))
	}

	// Check capacity change (resize)
	oldCap := oldPVC.Status.Capacity[corev1.ResourceStorage]
	newCap := newPVC.Status.Capacity[corev1.ResourceStorage]
	if !oldCap.IsZero() && !newCap.IsZero() && oldCap.Cmp(newCap) != 0 {
		changes = append(changes, FieldChange{
			Path:     "status.capacity.storage",
			OldValue: oldCap.String(),
			NewValue: newCap.String(),
		})
		summary = append(summary, fmt.Sprintf("capacity: %s→%s", oldCap.String(), newCap.String()))
	}

	// Resize lifecycle conditions — Resizing=True signals an in-flight expansion;
	// FileSystemResizePending=True signals the volume needs a pod restart to grow.
	for _, condType := range []corev1.PersistentVolumeClaimConditionType{
		corev1.PersistentVolumeClaimResizing,
		corev1.PersistentVolumeClaimFileSystemResizePending,
	} {
		oldStatus := getPVCConditionStatus(oldPVC, condType)
		newStatus := getPVCConditionStatus(newPVC, condType)
		if oldStatus != newStatus && (oldStatus != "" || newStatus != "") {
			changes = append(changes, FieldChange{
				Path:     fmt.Sprintf("status.conditions[%s]", condType),
				OldValue: oldStatus,
				NewValue: newStatus,
			})
			summary = append(summary, fmt.Sprintf("%s: %s→%s", condType, oldStatus, newStatus))
		}
	}

	return changes, summary
}

// diffApplication computes diff for ArgoCD Application resources (CRD)
func diffApplication(oldObj, newObj any) ([]FieldChange, []string) {
	oldApp, ok1 := oldObj.(*unstructured.Unstructured)
	newApp, ok2 := newObj.(*unstructured.Unstructured)
	if !ok1 || !ok2 {
		warnUnstructuredAssertFailed("Application", oldObj)
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	// Extract status fields
	oldStatus, _, _ := unstructured.NestedMap(oldApp.Object, "status")
	newStatus, _, _ := unstructured.NestedMap(newApp.Object, "status")

	// Check sync status
	oldSync, _, _ := unstructured.NestedString(oldStatus, "sync", "status")
	newSync, _, _ := unstructured.NestedString(newStatus, "sync", "status")
	if oldSync != newSync && oldSync != "" && newSync != "" {
		changes = append(changes, FieldChange{
			Path:     "status.sync.status",
			OldValue: oldSync,
			NewValue: newSync,
		})
		summary = append(summary, fmt.Sprintf("sync: %s→%s", oldSync, newSync))
	}

	// Check health status
	oldHealth, _, _ := unstructured.NestedString(oldStatus, "health", "status")
	newHealth, _, _ := unstructured.NestedString(newStatus, "health", "status")
	if oldHealth != newHealth && oldHealth != "" && newHealth != "" {
		changes = append(changes, FieldChange{
			Path:     "status.health.status",
			OldValue: oldHealth,
			NewValue: newHealth,
		})
		summary = append(summary, fmt.Sprintf("health: %s→%s", oldHealth, newHealth))
	}

	// Check revision (Git commit SHA)
	oldRevision, _, _ := unstructured.NestedString(oldStatus, "sync", "revision")
	newRevision, _, _ := unstructured.NestedString(newStatus, "sync", "revision")
	if oldRevision != newRevision && newRevision != "" {
		changes = append(changes, FieldChange{
			Path:     "status.sync.revision",
			OldValue: truncateRevision(oldRevision),
			NewValue: truncateRevision(newRevision),
		})
		if oldRevision == "" {
			summary = append(summary, fmt.Sprintf("revision: %s", truncateRevision(newRevision)))
		} else {
			summary = append(summary, fmt.Sprintf("revision: %s→%s", truncateRevision(oldRevision), truncateRevision(newRevision)))
		}
	}

	// Check operation state (sync operation started/completed)
	oldOp, oldOpExists, _ := unstructured.NestedMap(oldStatus, "operationState")
	newOp, newOpExists, _ := unstructured.NestedMap(newStatus, "operationState")

	// Operation started
	if !oldOpExists && newOpExists {
		opPhase, _, _ := unstructured.NestedString(newOp, "phase")
		opMessage, _, _ := unstructured.NestedString(newOp, "message")
		changes = append(changes, FieldChange{
			Path:     "status.operationState.phase",
			OldValue: nil,
			NewValue: opPhase,
		})
		if opPhase == "Running" {
			summary = append(summary, "sync started")
		} else if opPhase != "" {
			summary = append(summary, fmt.Sprintf("operation: %s", opPhase))
		}
		if opMessage != "" && opPhase == "Failed" {
			opMessage = diagnose.CleanArgoControllerMessage(opMessage)
			summary = append(summary, fmt.Sprintf("error: %s", truncateMessage(opMessage)))
		}
	}

	// Operation phase changed
	if oldOpExists && newOpExists {
		oldPhase, _, _ := unstructured.NestedString(oldOp, "phase")
		newPhase, _, _ := unstructured.NestedString(newOp, "phase")
		if oldPhase != newPhase && newPhase != "" {
			changes = append(changes, FieldChange{
				Path:     "status.operationState.phase",
				OldValue: oldPhase,
				NewValue: newPhase,
			})
			switch newPhase {
			case "Succeeded":
				summary = append(summary, "sync completed")
			case "Failed":
				opMessage, _, _ := unstructured.NestedString(newOp, "message")
				summary = append(summary, "sync failed")
				if opMessage != "" {
					opMessage = diagnose.CleanArgoControllerMessage(opMessage)
					summary = append(summary, fmt.Sprintf("error: %s", truncateMessage(opMessage)))
				}
			case "Running":
				summary = append(summary, "sync in progress")
			default:
				summary = append(summary, fmt.Sprintf("operation: %s", newPhase))
			}
		}
	}

	// Operation completed (removed from status)
	if oldOpExists && !newOpExists {
		oldPhase, _, _ := unstructured.NestedString(oldOp, "phase")
		if oldPhase == "Running" {
			changes = append(changes, FieldChange{
				Path:     "status.operationState",
				OldValue: "Running",
				NewValue: nil,
			})
			summary = append(summary, "operation cleared")
		}
	}

	// Check sync policy changes (auto-sync enabled/disabled). Argo CD 3.x can
	// switch automation off in place with `automated.enabled: false`, so
	// compare the effective state, not whether the block exists.
	if oldAutoEnabled, newAutoEnabled := gitops.ArgoAutoSyncEnabled(oldApp), gitops.ArgoAutoSyncEnabled(newApp); oldAutoEnabled != newAutoEnabled {
		changes = append(changes, FieldChange{
			Path:     "spec.syncPolicy.automated",
			OldValue: argoAutomatedBlock(oldApp),
			NewValue: argoAutomatedBlock(newApp),
		})
		if newAutoEnabled {
			summary = append(summary, "auto-sync enabled")
		} else {
			summary = append(summary, "auto-sync disabled")
		}
	}

	// Check target revision change
	oldTargetRev, _, _ := unstructured.NestedString(oldApp.Object, "spec", "source", "targetRevision")
	newTargetRev, _, _ := unstructured.NestedString(newApp.Object, "spec", "source", "targetRevision")
	if oldTargetRev != newTargetRev && newTargetRev != "" {
		changes = append(changes, FieldChange{
			Path:     "spec.source.targetRevision",
			OldValue: oldTargetRev,
			NewValue: newTargetRev,
		})
		summary = append(summary, fmt.Sprintf("target: %s→%s", oldTargetRev, newTargetRev))
	}

	// Check destination namespace change
	oldDestNS, _, _ := unstructured.NestedString(oldApp.Object, "spec", "destination", "namespace")
	newDestNS, _, _ := unstructured.NestedString(newApp.Object, "spec", "destination", "namespace")
	if oldDestNS != newDestNS && newDestNS != "" {
		changes = append(changes, FieldChange{
			Path:     "spec.destination.namespace",
			OldValue: oldDestNS,
			NewValue: newDestNS,
		})
		summary = append(summary, fmt.Sprintf("destination ns: %s→%s", oldDestNS, newDestNS))
	}

	// status.conditions — Argo surfaces non-standard signals here:
	// SyncError, ComparisonError, OrphanedResourceWarning, ExcludedResourceWarning,
	// SharedResourceWarning, RepeatedResourceWarning. These flip on operator
	// config issues that don't show in sync.status / health.status.
	oldAppConds := getConditionMap(oldStatus, "conditions")
	newAppConds := getConditionMap(newStatus, "conditions")
	for condType, newCond := range newAppConds {
		if oldAppConds[condType] != newCond {
			changes = append(changes, FieldChange{
				Path:     fmt.Sprintf("status.conditions[%s]", condType),
				OldValue: oldAppConds[condType],
				NewValue: newCond,
			})
			summary = append(summary, fmt.Sprintf("%s: %s→%s", condType, oldAppConds[condType], newCond))
		}
	}
	for condType, oldCond := range oldAppConds {
		if _, present := newAppConds[condType]; !present {
			changes = append(changes, FieldChange{
				Path:     fmt.Sprintf("status.conditions[%s]", condType),
				OldValue: oldCond,
				NewValue: nil,
			})
			summary = append(summary, fmt.Sprintf("%s cleared", condType))
		}
	}

	// Image rolls — an already-Synced+Healthy app can roll new images via auto-sync
	// without flipping sync.status or health.status. Without this, those updates
	// drop as no-diff and the timeline misses the actual deploy event.
	oldImages, _, _ := unstructured.NestedStringSlice(oldStatus, "summary", "images")
	newImages, _, _ := unstructured.NestedStringSlice(newStatus, "summary", "images")
	if !equalStringSlices(oldImages, newImages) {
		added := diffStringSlices(newImages, oldImages)
		removed := diffStringSlices(oldImages, newImages)
		changes = append(changes, FieldChange{
			Path:     "status.summary.images",
			OldValue: oldImages,
			NewValue: newImages,
		})
		switch {
		case len(added) > 0 && len(removed) == 0:
			summary = append(summary, fmt.Sprintf("images +%d", len(added)))
		case len(removed) > 0 && len(added) == 0:
			summary = append(summary, fmt.Sprintf("images -%d", len(removed)))
		default:
			summary = append(summary, "images changed")
		}
	}

	return changes, summary
}

// argoAutomatedBlock returns spec.syncPolicy.automated, or nil (not a nil map)
// when the block is absent, so the change record reads null.
func argoAutomatedBlock(app *unstructured.Unstructured) any {
	if automated, found, _ := unstructured.NestedMap(app.Object, "spec", "syncPolicy", "automated"); found {
		return automated
	}
	return nil
}

// Step index, weights, pause conditions and abort/promoteFull all move without
// phase changing — uncovered, those updates drop as no-diff.
func diffRollout(oldObj, newObj any) ([]FieldChange, []string) {
	oldRO, ok1 := oldObj.(*unstructured.Unstructured)
	newRO, ok2 := newObj.(*unstructured.Unstructured)
	if !ok1 || !ok2 {
		warnUnstructuredAssertFailed("Rollout", oldObj)
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	oldStatus, _, _ := unstructured.NestedMap(oldRO.Object, "status")
	newStatus, _, _ := unstructured.NestedMap(newRO.Object, "status")

	addString := func(path, label, oldVal, newVal string) {
		if oldVal == newVal {
			return
		}
		changes = append(changes, FieldChange{Path: path, OldValue: oldVal, NewValue: newVal})
		switch {
		case oldVal == "":
			summary = append(summary, fmt.Sprintf("%s: %s", label, newVal))
		case newVal == "":
			summary = append(summary, fmt.Sprintf("%s cleared", label))
		default:
			summary = append(summary, fmt.Sprintf("%s: %s→%s", label, oldVal, newVal))
		}
	}

	oldPhase, _, _ := unstructured.NestedString(oldStatus, "phase")
	newPhase, _, _ := unstructured.NestedString(newStatus, "phase")
	addString("status.phase", "phase", oldPhase, newPhase)

	oldMsg, _, _ := unstructured.NestedString(oldStatus, "message")
	newMsg, _, _ := unstructured.NestedString(newStatus, "message")
	if oldMsg != newMsg && newMsg != "" {
		changes = append(changes, FieldChange{Path: "status.message", OldValue: oldMsg, NewValue: newMsg})
		summary = append(summary, fmt.Sprintf("message: %s", truncateMessage(newMsg)))
	}

	oldAbort, _, _ := unstructured.NestedBool(oldStatus, "abort")
	newAbort, _, _ := unstructured.NestedBool(newStatus, "abort")
	if oldAbort != newAbort {
		changes = append(changes, FieldChange{Path: "status.abort", OldValue: oldAbort, NewValue: newAbort})
		if newAbort {
			summary = append(summary, "aborted — traffic reverted to stable")
		} else {
			summary = append(summary, "abort cleared (retried)")
		}
	}

	oldPromoteFull, _, _ := unstructured.NestedBool(oldStatus, "promoteFull")
	newPromoteFull, _, _ := unstructured.NestedBool(newStatus, "promoteFull")
	if oldPromoteFull != newPromoteFull {
		changes = append(changes, FieldChange{Path: "status.promoteFull", OldValue: oldPromoteFull, NewValue: newPromoteFull})
		if newPromoteFull {
			summary = append(summary, "promoted to full — remaining steps skipped")
		} else {
			summary = append(summary, "promoteFull cleared")
		}
	}

	oldStep, oldStepFound, _ := unstructured.NestedInt64(oldStatus, "currentStepIndex")
	newStep, newStepFound, _ := unstructured.NestedInt64(newStatus, "currentStepIndex")
	if (oldStepFound || newStepFound) && oldStep != newStep {
		totalSteps, _, _ := unstructured.NestedSlice(newRO.Object, "spec", "strategy", "canary", "steps")
		changes = append(changes, FieldChange{Path: "status.currentStepIndex", OldValue: oldStep, NewValue: newStep})
		if len(totalSteps) > 0 {
			summary = append(summary, fmt.Sprintf("step %d/%d", newStep, len(totalSteps)))
		} else {
			summary = append(summary, fmt.Sprintf("step: %d→%d", oldStep, newStep))
		}
	}

	oldHash, _, _ := unstructured.NestedString(oldStatus, "currentPodHash")
	newHash, _, _ := unstructured.NestedString(newStatus, "currentPodHash")
	addString("status.currentPodHash", "pod hash", oldHash, newHash)

	oldStable, _, _ := unstructured.NestedString(oldStatus, "stableRS")
	newStable, _, _ := unstructured.NestedString(newStatus, "stableRS")
	addString("status.stableRS", "stable rs", oldStable, newStable)

	oldActive, _, _ := unstructured.NestedString(oldStatus, "blueGreen", "activeSelector")
	newActive, _, _ := unstructured.NestedString(newStatus, "blueGreen", "activeSelector")
	addString("status.blueGreen.activeSelector", "active", oldActive, newActive)

	oldPreview, _, _ := unstructured.NestedString(oldStatus, "blueGreen", "previewSelector")
	newPreview, _, _ := unstructured.NestedString(newStatus, "blueGreen", "previewSelector")
	addString("status.blueGreen.previewSelector", "preview", oldPreview, newPreview)

	for _, side := range []string{"canary", "stable"} {
		oldWeight, oldFound, _ := unstructured.NestedInt64(oldStatus, "canary", "weights", side, "weight")
		newWeight, newFound, _ := unstructured.NestedInt64(newStatus, "canary", "weights", side, "weight")
		if (oldFound || newFound) && oldWeight != newWeight {
			changes = append(changes, FieldChange{
				Path:     fmt.Sprintf("status.canary.weights.%s.weight", side),
				OldValue: oldWeight,
				NewValue: newWeight,
			})
			summary = append(summary, fmt.Sprintf("%s weight: %d%%→%d%%", side, oldWeight, newWeight))
		}
	}

	oldPauses := rolloutPauseReasons(oldStatus)
	newPauses := rolloutPauseReasons(newStatus)
	if !equalStringSlices(oldPauses, newPauses) {
		changes = append(changes, FieldChange{Path: "status.pauseConditions", OldValue: oldPauses, NewValue: newPauses})
		if len(newPauses) == 0 {
			summary = append(summary, "pause cleared")
		} else {
			summary = append(summary, fmt.Sprintf("paused: %s", strings.Join(newPauses, ", ")))
		}
	}

	oldControllerPause, _, _ := unstructured.NestedBool(oldStatus, "controllerPause")
	newControllerPause, _, _ := unstructured.NestedBool(newStatus, "controllerPause")
	if oldControllerPause != newControllerPause {
		changes = append(changes, FieldChange{Path: "status.controllerPause", OldValue: oldControllerPause, NewValue: newControllerPause})
		if newControllerPause {
			summary = append(summary, "controller paused")
		} else {
			summary = append(summary, "controller pause cleared")
		}
	}

	for _, replicaField := range []struct{ field, label string }{
		{"replicas", "replicas"},
		{"readyReplicas", "ready"},
		{"availableReplicas", "available"},
		{"updatedReplicas", "updated"},
	} {
		oldCount, oldFound, _ := unstructured.NestedInt64(oldStatus, replicaField.field)
		newCount, newFound, _ := unstructured.NestedInt64(newStatus, replicaField.field)
		if (oldFound || newFound) && oldCount != newCount {
			changes = append(changes, FieldChange{
				Path:     "status." + replicaField.field,
				OldValue: oldCount,
				NewValue: newCount,
			})
			summary = append(summary, fmt.Sprintf("%s: %d→%d", replicaField.label, oldCount, newCount))
		}
	}

	oldDesired, oldFound, _ := unstructured.NestedInt64(oldRO.Object, "spec", "replicas")
	newDesired, newFound, _ := unstructured.NestedInt64(newRO.Object, "spec", "replicas")
	if (oldFound || newFound) && oldDesired != newDesired {
		changes = append(changes, FieldChange{Path: "spec.replicas", OldValue: oldDesired, NewValue: newDesired})
		summary = append(summary, fmt.Sprintf("scaled: %d→%d", oldDesired, newDesired))
	}

	oldPaused, _, _ := unstructured.NestedBool(oldRO.Object, "spec", "paused")
	newPaused, _, _ := unstructured.NestedBool(newRO.Object, "spec", "paused")
	if oldPaused != newPaused {
		changes = append(changes, FieldChange{Path: "spec.paused", OldValue: oldPaused, NewValue: newPaused})
		if newPaused {
			summary = append(summary, "spec paused")
		} else {
			summary = append(summary, "spec unpaused")
		}
	}

	oldRestartAt, _, _ := unstructured.NestedString(oldRO.Object, "spec", "restartAt")
	newRestartAt, _, _ := unstructured.NestedString(newRO.Object, "spec", "restartAt")
	if oldRestartAt != newRestartAt && newRestartAt != "" {
		changes = append(changes, FieldChange{Path: "spec.restartAt", OldValue: oldRestartAt, NewValue: newRestartAt})
		summary = append(summary, "restart requested")
	}

	oldImages := rolloutTemplateImages(oldRO)
	newImages := rolloutTemplateImages(newRO)
	if !equalStringSlices(oldImages, newImages) {
		changes = append(changes, FieldChange{Path: "spec.template.spec.containers[].image", OldValue: oldImages, NewValue: newImages})
		summary = append(summary, fmt.Sprintf("image: %s", strings.Join(newImages, ", ")))
	}

	oldConds := getConditionMap(oldStatus, "conditions")
	newConds := getConditionMap(newStatus, "conditions")
	for condType, newCond := range newConds {
		if oldConds[condType] != newCond {
			changes = append(changes, FieldChange{
				Path:     fmt.Sprintf("status.conditions[%s]", condType),
				OldValue: oldConds[condType],
				NewValue: newCond,
			})
			summary = append(summary, fmt.Sprintf("%s: %s→%s", condType, oldConds[condType], newCond))
		}
	}
	for condType, oldCond := range oldConds {
		if _, present := newConds[condType]; !present {
			changes = append(changes, FieldChange{
				Path:     fmt.Sprintf("status.conditions[%s]", condType),
				OldValue: oldCond,
				NewValue: nil,
			})
			summary = append(summary, fmt.Sprintf("%s cleared", condType))
		}
	}

	return changes, summary
}

func rolloutPauseReasons(status map[string]any) []string {
	conditions, _, _ := unstructured.NestedSlice(status, "pauseConditions")
	reasons := make([]string, 0, len(conditions))
	for _, raw := range conditions {
		condition, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if reason, ok := condition["reason"].(string); ok && reason != "" {
			reasons = append(reasons, reason)
		}
	}
	sort.Strings(reasons)
	return reasons
}

func rolloutTemplateImages(ro *unstructured.Unstructured) []string {
	containers, _, _ := unstructured.NestedSlice(ro.Object, "spec", "template", "spec", "containers")
	images := make([]string, 0, len(containers))
	for _, raw := range containers {
		container, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if image, ok := container["image"].(string); ok && image != "" {
			images = append(images, image)
		}
	}
	return images
}

// truncateRevision truncates a git revision to first 7 chars (short SHA)
func truncateRevision(rev string) string {
	if len(rev) > 7 {
		return rev[:7]
	}
	return rev
}

// truncateMessage truncates a message to a reasonable display length
func truncateMessage(msg string) string {
	msg = redaction.RedactKnownSecrets(msg) // before a cut that could leave half a key
	if len(msg) > 50 {
		return msg[:47] + "..."
	}
	return msg
}

// diffKustomization computes diff for FluxCD Kustomization resources (CRD)
func diffKustomization(oldObj, newObj any) ([]FieldChange, []string) {
	oldKs, ok1 := oldObj.(*unstructured.Unstructured)
	newKs, ok2 := newObj.(*unstructured.Unstructured)
	if !ok1 || !ok2 {
		warnUnstructuredAssertFailed("Kustomization", oldObj)
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	// Extract status fields
	oldStatus, _, _ := unstructured.NestedMap(oldKs.Object, "status")
	newStatus, _, _ := unstructured.NestedMap(newKs.Object, "status")

	// Check ready condition
	oldReady := getFluxConditionStatus(oldStatus, "Ready")
	newReady := getFluxConditionStatus(newStatus, "Ready")
	if oldReady != newReady && oldReady != "" && newReady != "" {
		changes = append(changes, FieldChange{
			Path:     "status.conditions[Ready]",
			OldValue: oldReady,
			NewValue: newReady,
		})
		summary = append(summary, fmt.Sprintf("ready: %s→%s", oldReady, newReady))
	}

	// Check reconciling condition (sync in progress)
	oldReconciling := getFluxConditionStatus(oldStatus, "Reconciling")
	newReconciling := getFluxConditionStatus(newStatus, "Reconciling")
	if oldReconciling != newReconciling {
		if newReconciling == "True" {
			summary = append(summary, "reconciling")
		} else if oldReconciling == "True" && newReconciling == "False" {
			summary = append(summary, "reconcile completed")
		}
	}

	// Stalled=True means Flux gave up retrying — terminal failure that Ready alone hides.
	oldStalled := getFluxConditionStatus(oldStatus, "Stalled")
	newStalled := getFluxConditionStatus(newStatus, "Stalled")
	if oldStalled != newStalled && (oldStalled != "" || newStalled != "") {
		changes = append(changes, FieldChange{Path: "status.conditions[Stalled]", OldValue: oldStalled, NewValue: newStalled})
		summary = append(summary, fmt.Sprintf("stalled: %s→%s", oldStalled, newStalled))
	}

	// Check last applied revision
	oldRevision, _, _ := unstructured.NestedString(oldStatus, "lastAppliedRevision")
	newRevision, _, _ := unstructured.NestedString(newStatus, "lastAppliedRevision")
	if oldRevision != newRevision && newRevision != "" {
		changes = append(changes, FieldChange{
			Path:     "status.lastAppliedRevision",
			OldValue: truncateRevision(oldRevision),
			NewValue: truncateRevision(newRevision),
		})
		if oldRevision == "" {
			summary = append(summary, fmt.Sprintf("revision: %s", truncateRevision(newRevision)))
		} else {
			summary = append(summary, fmt.Sprintf("revision: %s→%s", truncateRevision(oldRevision), truncateRevision(newRevision)))
		}
	}

	// Check inventory count (number of managed resources)
	oldInventory, _, _ := unstructured.NestedSlice(oldStatus, "inventory", "entries")
	newInventory, _, _ := unstructured.NestedSlice(newStatus, "inventory", "entries")
	if len(oldInventory) != len(newInventory) {
		changes = append(changes, FieldChange{
			Path:     "status.inventory.entries",
			OldValue: len(oldInventory),
			NewValue: len(newInventory),
		})
		summary = append(summary, fmt.Sprintf("resources: %d→%d", len(oldInventory), len(newInventory)))
	}

	// Check suspended state
	oldSuspend, _, _ := unstructured.NestedBool(oldKs.Object, "spec", "suspend")
	newSuspend, _, _ := unstructured.NestedBool(newKs.Object, "spec", "suspend")
	if oldSuspend != newSuspend {
		changes = append(changes, FieldChange{
			Path:     "spec.suspend",
			OldValue: oldSuspend,
			NewValue: newSuspend,
		})
		if newSuspend {
			summary = append(summary, "suspended")
		} else {
			summary = append(summary, "resumed")
		}
	}

	// Check source reference change
	oldSourceRef, _, _ := unstructured.NestedString(oldKs.Object, "spec", "sourceRef", "name")
	newSourceRef, _, _ := unstructured.NestedString(newKs.Object, "spec", "sourceRef", "name")
	if oldSourceRef != newSourceRef && newSourceRef != "" {
		changes = append(changes, FieldChange{
			Path:     "spec.sourceRef.name",
			OldValue: oldSourceRef,
			NewValue: newSourceRef,
		})
		summary = append(summary, fmt.Sprintf("source: %s→%s", oldSourceRef, newSourceRef))
	}

	// Check path change
	oldPath, _, _ := unstructured.NestedString(oldKs.Object, "spec", "path")
	newPath, _, _ := unstructured.NestedString(newKs.Object, "spec", "path")
	if oldPath != newPath && newPath != "" {
		changes = append(changes, FieldChange{
			Path:     "spec.path",
			OldValue: oldPath,
			NewValue: newPath,
		})
		summary = append(summary, fmt.Sprintf("path: %s→%s", oldPath, newPath))
	}

	return changes, summary
}

// diffFluxHelmRelease computes diff for FluxCD HelmRelease resources (CRD)
func diffFluxHelmRelease(oldObj, newObj any) ([]FieldChange, []string) {
	oldHR, ok1 := oldObj.(*unstructured.Unstructured)
	newHR, ok2 := newObj.(*unstructured.Unstructured)
	if !ok1 || !ok2 {
		warnUnstructuredAssertFailed("HelmRelease", oldObj)
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	// Extract status fields
	oldStatus, _, _ := unstructured.NestedMap(oldHR.Object, "status")
	newStatus, _, _ := unstructured.NestedMap(newHR.Object, "status")

	// Check ready condition
	oldReady := getFluxConditionStatus(oldStatus, "Ready")
	newReady := getFluxConditionStatus(newStatus, "Ready")
	if oldReady != newReady && oldReady != "" && newReady != "" {
		changes = append(changes, FieldChange{
			Path:     "status.conditions[Ready]",
			OldValue: oldReady,
			NewValue: newReady,
		})
		summary = append(summary, fmt.Sprintf("ready: %s→%s", oldReady, newReady))
	}

	// Released / Stalled conditions — Released=False is the canonical Helm install
	// failure signal; Stalled=True is the give-up state that Ready alone obscures.
	for _, condType := range []string{"Released", "Stalled"} {
		oldCond := getFluxConditionStatus(oldStatus, condType)
		newCond := getFluxConditionStatus(newStatus, condType)
		if oldCond != newCond && (oldCond != "" || newCond != "") {
			changes = append(changes, FieldChange{Path: fmt.Sprintf("status.conditions[%s]", condType), OldValue: oldCond, NewValue: newCond})
			summary = append(summary, fmt.Sprintf("%s: %s→%s", condType, oldCond, newCond))
		}
	}

	// The newest status.history entry names the release; it is what current
	// Flux records, so its summary line wins over lastAppliedRevision's.
	historyChanged := false
	if newHistory := gitops.FluxHelmHistory(newHR); len(newHistory) > 0 {
		n := newHistory[0]
		outcome := ""
		if n.Status != "" && n.Status != "deployed" {
			outcome = ", " + n.Status
		}
		newValue := fmt.Sprintf("%s (release %d)", n.ChartVersion, n.Version)
		if oldHistory := gitops.FluxHelmHistory(oldHR); len(oldHistory) == 0 {
			historyChanged = true
			changes = append(changes, FieldChange{Path: "status.history[0]", NewValue: newValue})
			summary = append(summary, fmt.Sprintf("chart %s (release %d%s)", n.ChartVersion, n.Version, outcome))
		} else if o := oldHistory[0]; o.Version != n.Version || o.ChartVersion != n.ChartVersion {
			historyChanged = true
			changes = append(changes, FieldChange{Path: "status.history[0]", OldValue: fmt.Sprintf("%s (release %d)", o.ChartVersion, o.Version), NewValue: newValue})
			summary = append(summary, fmt.Sprintf("chart %s → %s (release %d → %d%s)", o.ChartVersion, n.ChartVersion, o.Version, n.Version, outcome))
		} else if o.Status != n.Status && n.Status != "" {
			// Helm keeps the release number while an upgrade moves from
			// pending-upgrade to its outcome.
			historyChanged = true
			changes = append(changes, FieldChange{Path: "status.history[0]", OldValue: fmt.Sprintf("%s (release %d, %s)", o.ChartVersion, o.Version, o.Status), NewValue: fmt.Sprintf("%s (release %d, %s)", n.ChartVersion, n.Version, n.Status)})
			summary = append(summary, fmt.Sprintf("chart %s (release %d, %s)", n.ChartVersion, n.Version, n.Status))
		}
	}

	// Check last applied revision: a chart version string on current Flux,
	// an integer on objects from older API versions.
	appliedChanged := false
	oldApplied, _, _ := unstructured.NestedString(oldStatus, "lastAppliedRevision")
	newApplied, _, _ := unstructured.NestedString(newStatus, "lastAppliedRevision")
	if newApplied != "" {
		if oldApplied != newApplied {
			appliedChanged = true
			changes = append(changes, FieldChange{Path: "status.lastAppliedRevision", OldValue: oldApplied, NewValue: newApplied})
			if !historyChanged {
				summary = append(summary, fmt.Sprintf("revision: %s→%s", oldApplied, newApplied))
			}
		}
	} else {
		oldRevision, _, _ := unstructured.NestedInt64(oldStatus, "lastAppliedRevision")
		newRevision, _, _ := unstructured.NestedInt64(newStatus, "lastAppliedRevision")
		if oldRevision != newRevision && newRevision != 0 {
			appliedChanged = true
			changes = append(changes, FieldChange{Path: "status.lastAppliedRevision", OldValue: oldRevision, NewValue: newRevision})
			if !historyChanged {
				summary = append(summary, fmt.Sprintf("revision: %d→%d", oldRevision, newRevision))
			}
		}
	}

	// Check last released revision
	oldReleased, _, _ := unstructured.NestedInt64(oldStatus, "lastReleaseRevision")
	newReleased, _, _ := unstructured.NestedInt64(newStatus, "lastReleaseRevision")
	if oldReleased != newReleased && newReleased != 0 {
		changes = append(changes, FieldChange{
			Path:     "status.lastReleaseRevision",
			OldValue: oldReleased,
			NewValue: newReleased,
		})
		if !appliedChanged && !historyChanged { // Only show if not already showing the release change
			summary = append(summary, fmt.Sprintf("released: rev %d→%d", oldReleased, newReleased))
		}
	}

	// Check suspended state
	oldSuspend, _, _ := unstructured.NestedBool(oldHR.Object, "spec", "suspend")
	newSuspend, _, _ := unstructured.NestedBool(newHR.Object, "spec", "suspend")
	if oldSuspend != newSuspend {
		changes = append(changes, FieldChange{
			Path:     "spec.suspend",
			OldValue: oldSuspend,
			NewValue: newSuspend,
		})
		if newSuspend {
			summary = append(summary, "suspended")
		} else {
			summary = append(summary, "resumed")
		}
	}

	// Check chart version change
	oldChartVersion, _, _ := unstructured.NestedString(oldHR.Object, "spec", "chart", "spec", "version")
	newChartVersion, _, _ := unstructured.NestedString(newHR.Object, "spec", "chart", "spec", "version")
	if oldChartVersion != newChartVersion && newChartVersion != "" {
		changes = append(changes, FieldChange{
			Path:     "spec.chart.spec.version",
			OldValue: oldChartVersion,
			NewValue: newChartVersion,
		})
		summary = append(summary, fmt.Sprintf("chart: %s→%s", oldChartVersion, newChartVersion))
	}

	// Check upgrade/install failures
	oldFailures, _, _ := unstructured.NestedInt64(oldStatus, "installFailures")
	newFailures, _, _ := unstructured.NestedInt64(newStatus, "installFailures")
	if newFailures > oldFailures {
		changes = append(changes, FieldChange{
			Path:     "status.installFailures",
			OldValue: oldFailures,
			NewValue: newFailures,
		})
		summary = append(summary, fmt.Sprintf("install failures: %d", newFailures))
	}

	oldUpgradeFailures, _, _ := unstructured.NestedInt64(oldStatus, "upgradeFailures")
	newUpgradeFailures, _, _ := unstructured.NestedInt64(newStatus, "upgradeFailures")
	if newUpgradeFailures > oldUpgradeFailures {
		changes = append(changes, FieldChange{
			Path:     "status.upgradeFailures",
			OldValue: oldUpgradeFailures,
			NewValue: newUpgradeFailures,
		})
		summary = append(summary, fmt.Sprintf("upgrade failures: %d", newUpgradeFailures))
	}

	return changes, summary
}

// diffFluxSource computes diff for FluxCD source resources (GitRepository, OCIRepository, HelmRepository)
func diffFluxSource(oldObj, newObj any, kind string) ([]FieldChange, []string) {
	oldSrc, ok1 := oldObj.(*unstructured.Unstructured)
	newSrc, ok2 := newObj.(*unstructured.Unstructured)
	if !ok1 || !ok2 {
		warnUnstructuredAssertFailed(kind, oldObj)
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	// Extract status fields
	oldStatus, _, _ := unstructured.NestedMap(oldSrc.Object, "status")
	newStatus, _, _ := unstructured.NestedMap(newSrc.Object, "status")

	// Check ready condition
	oldReady := getFluxConditionStatus(oldStatus, "Ready")
	newReady := getFluxConditionStatus(newStatus, "Ready")
	if oldReady != newReady && oldReady != "" && newReady != "" {
		changes = append(changes, FieldChange{
			Path:     "status.conditions[Ready]",
			OldValue: oldReady,
			NewValue: newReady,
		})
		summary = append(summary, fmt.Sprintf("ready: %s→%s", oldReady, newReady))
	}

	// Stalled / FetchFailed — fetch errors flip these without flipping Ready
	// the same way (Stalled implies give-up; FetchFailed is the upstream signal).
	for _, condType := range []string{"Stalled", "FetchFailed"} {
		oldCond := getFluxConditionStatus(oldStatus, condType)
		newCond := getFluxConditionStatus(newStatus, condType)
		if oldCond != newCond && (oldCond != "" || newCond != "") {
			changes = append(changes, FieldChange{Path: fmt.Sprintf("status.conditions[%s]", condType), OldValue: oldCond, NewValue: newCond})
			summary = append(summary, fmt.Sprintf("%s: %s→%s", condType, oldCond, newCond))
		}
	}

	// Check artifact revision (commit SHA or chart version)
	oldArtifactRev, _, _ := unstructured.NestedString(oldStatus, "artifact", "revision")
	newArtifactRev, _, _ := unstructured.NestedString(newStatus, "artifact", "revision")
	if oldArtifactRev != newArtifactRev && newArtifactRev != "" {
		changes = append(changes, FieldChange{
			Path:     "status.artifact.revision",
			OldValue: truncateSourceRevision(oldArtifactRev),
			NewValue: truncateSourceRevision(newArtifactRev),
		})
		if oldArtifactRev == "" {
			summary = append(summary, fmt.Sprintf("artifact: %s", truncateSourceRevision(newArtifactRev)))
		} else {
			summary = append(summary, fmt.Sprintf("artifact: %s→%s", truncateSourceRevision(oldArtifactRev), truncateSourceRevision(newArtifactRev)))
		}
	}

	// Check suspended state
	oldSuspend, _, _ := unstructured.NestedBool(oldSrc.Object, "spec", "suspend")
	newSuspend, _, _ := unstructured.NestedBool(newSrc.Object, "spec", "suspend")
	if oldSuspend != newSuspend {
		changes = append(changes, FieldChange{
			Path:     "spec.suspend",
			OldValue: oldSuspend,
			NewValue: newSuspend,
		})
		if newSuspend {
			summary = append(summary, "suspended")
		} else {
			summary = append(summary, "resumed")
		}
	}

	// GitRepository specific: check URL or ref change
	if kind == "GitRepository" {
		oldURL, _, _ := unstructured.NestedString(oldSrc.Object, "spec", "url")
		newURL, _, _ := unstructured.NestedString(newSrc.Object, "spec", "url")
		if oldURL != newURL && newURL != "" {
			changes = append(changes, FieldChange{
				Path:     "spec.url",
				OldValue: oldURL,
				NewValue: newURL,
			})
			summary = append(summary, "url changed")
		}

		oldRef, _, _ := unstructured.NestedString(oldSrc.Object, "spec", "ref", "branch")
		newRef, _, _ := unstructured.NestedString(newSrc.Object, "spec", "ref", "branch")
		if oldRef != newRef && newRef != "" {
			changes = append(changes, FieldChange{
				Path:     "spec.ref.branch",
				OldValue: oldRef,
				NewValue: newRef,
			})
			summary = append(summary, fmt.Sprintf("branch: %s→%s", oldRef, newRef))
		}
	}

	// HelmRepository specific: check URL change
	if kind == "HelmRepository" {
		oldURL, _, _ := unstructured.NestedString(oldSrc.Object, "spec", "url")
		newURL, _, _ := unstructured.NestedString(newSrc.Object, "spec", "url")
		if oldURL != newURL && newURL != "" {
			changes = append(changes, FieldChange{
				Path:     "spec.url",
				OldValue: oldURL,
				NewValue: newURL,
			})
			summary = append(summary, "url changed")
		}
	}

	return changes, summary
}

// getFluxConditionStatus extracts the status of a named condition from Flux status
func getFluxConditionStatus(status map[string]any, conditionType string) string {
	conditions, ok, _ := unstructured.NestedSlice(status, "conditions")
	if !ok {
		return ""
	}

	for _, c := range conditions {
		cond, ok := c.(map[string]any)
		if !ok {
			continue
		}
		if cond["type"] == conditionType {
			if status, ok := cond["status"].(string); ok {
				return status
			}
		}
	}
	return ""
}

// truncateSourceRevision truncates a source revision (may include branch@sha format)
func truncateSourceRevision(rev string) string {
	// Handle "branch@sha:commit" format from FluxCD
	if before, after, ok := strings.Cut(rev, "@"); ok {
		branch := before
		rest := after
		// Truncate the SHA part
		if colonIdx := strings.Index(rest, ":"); colonIdx != -1 {
			sha := rest[colonIdx+1:]
			if len(sha) > 7 {
				sha = sha[:7]
			}
			return branch + "@" + sha
		}
		if len(rest) > 7 {
			rest = rest[:7]
		}
		return branch + "@" + rest
	}
	// Simple revision - just truncate
	if len(rev) > 12 {
		return rev[:12]
	}
	return rev
}

func nodeTaintsByKey(taints []corev1.Taint) map[string][]corev1.Taint {
	values := make(map[string][]corev1.Taint)
	for _, taint := range taints {
		// Autoscaler values are controller timestamps, not user configuration.
		switch taint.Key {
		case "ToBeDeletedByClusterAutoscaler", "DeletionCandidateOfClusterAutoscaler":
			taint.Value = ""
		}
		// TimeAdded is controller bookkeeping, not a scheduling change.
		taint.TimeAdded = nil
		values[taint.Key] = append(values[taint.Key], taint)
	}
	for _, taints := range values {
		sort.Slice(taints, func(i, j int) bool { return taints[i].ToString() < taints[j].ToString() })
	}
	return values
}

func nodeTaintDisplayValues(taints []corev1.Taint) []string {
	values := make([]string, 0, len(taints))
	for _, taint := range taints {
		taint.Value = fmt.Sprint(templateLabelValue(taint.Key, taint.Value, true))
		values = append(values, taint.ToString())
	}
	sort.Strings(values)
	return values
}

// nodeJoinWindow covers the metadata a new node collects after registering:
// cloud-controller topology labels within a second, Karpenter instance labels
// about 20s later, CNI annotations at boot.
const nodeJoinWindow = 5 * time.Minute

// nodeJoining reports whether keys added to this node now are most likely
// join-time bookkeeping rather than a change someone made.
func nodeJoining(node *corev1.Node) bool {
	created := node.CreationTimestamp.Time
	return !created.IsZero() && time.Since(created) < nodeJoinWindow
}

// nodePolicyMetadataKey is user-set disruption and scale-down policy, recorded
// even on a joining node.
func nodePolicyMetadataKey(key string) bool {
	switch key {
	case "karpenter.sh/do-not-disrupt", "karpenter.sh/do-not-evict", "karpenter.sh/do-not-repair",
		"cluster-autoscaler.kubernetes.io/scale-down-disabled":
		return true
	}
	return false
}

func nodeMetadataKeyIgnored(key string, annotation bool) bool {
	if key == "node.alpha.kubernetes.io/ttl" || key == "nvidia.com/gfd.timestamp" || strings.HasPrefix(key, "rke2.io/") || strings.HasPrefix(key, "k3s.io/") {
		return true
	}
	if !annotation {
		return false
	}
	switch key {
	case "volumes.kubernetes.io/controller-managed-attach-detach", "csi.volume.kubernetes.io/nodeid",
		"alpha.kubernetes.io/provided-node-ip", "kubectl.kubernetes.io/last-applied-configuration", "kubevirt.io/heartbeat":
		return true
	// Rancher recomputes the node's pod request/limit totals every 15s.
	case "management.cattle.io/pod-requests", "management.cattle.io/pod-limits":
		return true
	}
	// User policy must remain visible even when the controller's runtime
	// annotations are excluded. Karpenter labels also drive scheduling.
	if nodePolicyMetadataKey(key) {
		return false
	}
	for _, prefix := range []string{
		"kubeadm.alpha.kubernetes.io/", "kubelet.alpha.kubernetes.io/",
		"flannel.alpha.coreos.com/", "cluster-autoscaler.kubernetes.io/", "karpenter.sh/",
	} {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// getNodeConditionStatus gets the status of a specific node condition
func getNodeConditionStatus(node *corev1.Node, condType corev1.NodeConditionType) string {
	for _, cond := range node.Status.Conditions {
		if cond.Type == condType {
			return string(cond.Status)
		}
	}
	return "Unknown"
}

// Per-kind condition lookups. Each Conditions field on the typed K8s structs
// has a different element type, so we can't share one generic helper without
// reflection — and the per-kind helpers stay short.

func getDeploymentConditionStatus(d *appsv1.Deployment, condType appsv1.DeploymentConditionType) string {
	for _, c := range d.Status.Conditions {
		if c.Type == condType {
			return string(c.Status)
		}
	}
	return ""
}

func getReplicaSetConditionStatus(rs *appsv1.ReplicaSet, condType appsv1.ReplicaSetConditionType) string {
	for _, c := range rs.Status.Conditions {
		if c.Type == condType {
			return string(c.Status)
		}
	}
	return ""
}

func getJobConditionStatus(j *batchv1.Job, condType batchv1.JobConditionType) string {
	for _, c := range j.Status.Conditions {
		if c.Type == condType {
			return string(c.Status)
		}
	}
	return ""
}

func getHPAConditionStatus(h *autoscalingv2.HorizontalPodAutoscaler, condType autoscalingv2.HorizontalPodAutoscalerConditionType) string {
	for _, c := range h.Status.Conditions {
		if c.Type == condType {
			return string(c.Status)
		}
	}
	return ""
}

func getPVCConditionStatus(pvc *corev1.PersistentVolumeClaim, condType corev1.PersistentVolumeClaimConditionType) string {
	for _, c := range pvc.Status.Conditions {
		if c.Type == condType {
			return string(c.Status)
		}
	}
	return ""
}

// Helper functions

func getContainerResources(containers []corev1.Container) map[string]any {
	resources := make(map[string]any)
	for _, c := range containers {
		resources[c.Name] = map[string]any{
			"limits":   c.Resources.Limits,
			"requests": c.Resources.Requests,
		}
	}
	return resources
}

func diffContainerImages(oldSpec, newSpec corev1.PodSpec) ([]FieldChange, []string) {
	oldContainers := containerConfigMap(oldSpec)
	newContainers := containerConfigMap(newSpec)
	names := make([]string, 0, len(oldContainers))
	for name := range oldContainers {
		names = append(names, name)
	}
	sort.Strings(names)

	var changes []FieldChange
	var summary []string
	for _, name := range names {
		oldContainer := oldContainers[name]
		newContainer, ok := newContainers[name]
		if !ok || oldContainer.pathPrefix != newContainer.pathPrefix || oldContainer.Image == newContainer.Image {
			continue
		}
		changes = append(changes, FieldChange{
			Path:     newContainer.fieldPath(name, "image"),
			OldValue: oldContainer.Image,
			NewValue: newContainer.Image,
		})
		summary = append(summary, fmt.Sprintf("image(%s): %s→%s", name, truncateImage(oldContainer.Image), truncateImage(newContainer.Image)))
	}
	return changes, summary
}

func diffPodTemplateConfig(oldSpec, newSpec corev1.PodSpec) ([]FieldChange, []string) {
	oldContainers := containerConfigMap(oldSpec)
	newContainers := containerConfigMap(newSpec)
	keys := make(map[string]struct{}, len(oldContainers)+len(newContainers))
	for name := range oldContainers {
		keys[name] = struct{}{}
	}
	for name := range newContainers {
		keys[name] = struct{}{}
	}
	names := make([]string, 0, len(keys))
	for name := range keys {
		names = append(names, name)
	}
	sort.Strings(names)

	var changes []FieldChange
	var summary []string
	for _, name := range names {
		oldC, oldOK := oldContainers[name]
		newC, newOK := newContainers[name]
		// An added or removed container is itself the meaningful change — one
		// row naming it (with its image), not a per-field fan-out of its
		// entire config against nothing.
		if !oldOK {
			changes = append(changes, FieldChange{Path: newC.fieldPath(name, ""), OldValue: nil, NewValue: newC.Image})
			summary = append(summary, fmt.Sprintf("%s %s added (%s)", newC.summaryKind(), name, truncateImage(newC.Image)))
			continue
		}
		if !newOK {
			changes = append(changes, FieldChange{Path: oldC.fieldPath(name, ""), OldValue: oldC.Image, NewValue: nil})
			summary = append(summary, fmt.Sprintf("%s %s removed", oldC.summaryKind(), name))
			continue
		}
		if oldC.pathPrefix != newC.pathPrefix {
			changes = append(changes,
				FieldChange{Path: oldC.fieldPath(name, ""), OldValue: oldC.Image, NewValue: nil},
				FieldChange{Path: newC.fieldPath(name, ""), OldValue: nil, NewValue: newC.Image},
			)
			summary = append(summary,
				fmt.Sprintf("%s %s removed", oldC.summaryKind(), name),
				fmt.Sprintf("%s %s added (%s)", newC.summaryKind(), name, truncateImage(newC.Image)),
			)
			continue
		}
		for _, change := range diffContainerEnv(newC.fieldPath(name, ""), oldC.Env, newC.Env) {
			changes = append(changes, change)
			summary = append(summary, envChangeSummary(change, name))
		}
		if oldEnvFrom, newEnvFrom := envFromRefs(oldC.EnvFrom), envFromRefs(newC.EnvFrom); !equalStringSlices(oldEnvFrom, newEnvFrom) {
			changes = append(changes, FieldChange{Path: newC.fieldPath(name, "envFrom"), OldValue: oldEnvFrom, NewValue: newEnvFrom})
			summary = append(summary, fmt.Sprintf("envFrom(%s) changed", name))
		}
		if oldC.ImagePullPolicy != newC.ImagePullPolicy {
			changes = append(changes, FieldChange{
				Path:     newC.fieldPath(name, "imagePullPolicy"),
				OldValue: string(oldC.ImagePullPolicy),
				NewValue: string(newC.ImagePullPolicy),
			})
			summary = append(summary, fmt.Sprintf("imagePullPolicy(%s): %s→%s", name, oldC.ImagePullPolicy, newC.ImagePullPolicy))
		}
		for _, probeName := range []string{"readinessProbe", "livenessProbe", "startupProbe"} {
			oldProbe := normalizedProbe(probeForName(oldC.Container, probeName))
			newProbe := normalizedProbe(probeForName(newC.Container, probeName))
			if !reflect.DeepEqual(oldProbe, newProbe) {
				oldShown, newShown := probeDisplay(oldProbe), probeDisplay(newProbe)
				// Only hidden parts changed: say so, or the row reads as no change.
				if m, ok := newShown.(map[string]any); ok && reflect.DeepEqual(oldShown, newShown) {
					m["hiddenFieldsChanged"] = true
				}
				changes = append(changes, FieldChange{Path: newC.fieldPath(name, probeName), OldValue: oldShown, NewValue: newShown})
				summary = append(summary, fmt.Sprintf("%s(%s) changed", probeName, name))
			}
		}
		if !equalStringSlices(oldC.Command, newC.Command) {
			oldCommand, _ := commandDisplayValues(oldC.Container)
			newCommand, _ := commandDisplayValues(newC.Container)
			changes = append(changes, FieldChange{Path: newC.fieldPath(name, "command"), OldValue: oldCommand, NewValue: newCommand})
			summary = append(summary, fmt.Sprintf("command(%s) changed", name))
		}
		if !equalStringSlices(oldC.Args, newC.Args) {
			_, oldArgs := commandDisplayValues(oldC.Container)
			_, newArgs := commandDisplayValues(newC.Container)
			changes = append(changes, FieldChange{Path: newC.fieldPath(name, "args"), OldValue: oldArgs, NewValue: newArgs})
			summary = append(summary, fmt.Sprintf("args(%s) changed", name))
		}
		if oldMounts, newMounts := volumeMountRefs(oldC.VolumeMounts), volumeMountRefs(newC.VolumeMounts); !equalStringSlices(oldMounts, newMounts) {
			changes = append(changes, FieldChange{Path: newC.fieldPath(name, "volumeMounts"), OldValue: oldMounts, NewValue: newMounts})
			summary = append(summary, fmt.Sprintf("volumeMounts(%s) changed", name))
		}
		if oldPorts, newPorts := containerPortRefs(oldC.Ports), containerPortRefs(newC.Ports); !equalStringSlices(oldPorts, newPorts) {
			changes = append(changes, FieldChange{Path: newC.fieldPath(name, "ports"), OldValue: oldPorts, NewValue: newPorts})
			summary = append(summary, fmt.Sprintf("ports(%s) changed", name))
		}
		// Boolean-level only: securityContext values (capabilities, uids,
		// seccomp profiles) are deep structures whose exact contents rarely
		// matter to triage — that something changed does.
		if !reflect.DeepEqual(oldC.SecurityContext, newC.SecurityContext) {
			changes = append(changes, FieldChange{Path: newC.fieldPath(name, "securityContext"), OldValue: "changed", NewValue: "changed"})
			summary = append(summary, fmt.Sprintf("securityContext(%s) changed", name))
		}
	}

	// Pod-level fields. Volume diffs carry source references only (never
	// contents); tolerations are summarized to compact strings; affinity is a
	// bare "changed" marker — its tree is too large to diff usefully.
	oldDNSPolicy := normalizedDNSPolicy(oldSpec.DNSPolicy)
	newDNSPolicy := normalizedDNSPolicy(newSpec.DNSPolicy)
	if oldDNSPolicy != newDNSPolicy {
		changes = append(changes, FieldChange{Path: "spec.template.spec.dnsPolicy", OldValue: oldDNSPolicy, NewValue: newDNSPolicy})
		summary = append(summary, fmt.Sprintf("dnsPolicy: %s→%s", oldDNSPolicy, newDNSPolicy))
	}
	oldNameservers, oldSearches, oldDNSOptions := dnsConfigValues(oldSpec.DNSConfig)
	newNameservers, newSearches, newDNSOptions := dnsConfigValues(newSpec.DNSConfig)
	if !equalStringSlices(oldNameservers, newNameservers) {
		changes = append(changes, FieldChange{Path: "spec.template.spec.dnsConfig.nameservers", OldValue: oldNameservers, NewValue: newNameservers})
		summary = append(summary, "dnsConfig.nameservers changed")
	}
	if !equalStringSlices(oldSearches, newSearches) {
		changes = append(changes, FieldChange{Path: "spec.template.spec.dnsConfig.searches", OldValue: oldSearches, NewValue: newSearches})
		summary = append(summary, "dnsConfig.searches changed")
	}
	if !equalStringSlices(oldDNSOptions, newDNSOptions) {
		changes = append(changes, FieldChange{Path: "spec.template.spec.dnsConfig.options", OldValue: oldDNSOptions, NewValue: newDNSOptions})
		summary = append(summary, "dnsConfig.options changed")
	}
	if oldVols, newVols := volumeSourceRefs(oldSpec.Volumes), volumeSourceRefs(newSpec.Volumes); !equalStringSlices(oldVols, newVols) {
		changes = append(changes, FieldChange{Path: "spec.template.spec.volumes", OldValue: oldVols, NewValue: newVols})
		summary = append(summary, "volumes changed")
	}
	if oldSpec.ServiceAccountName != newSpec.ServiceAccountName {
		changes = append(changes, FieldChange{Path: "spec.template.spec.serviceAccountName", OldValue: oldSpec.ServiceAccountName, NewValue: newSpec.ServiceAccountName})
		summary = append(summary, fmt.Sprintf("serviceAccountName: %s→%s", emptyAsNone(oldSpec.ServiceAccountName), emptyAsNone(newSpec.ServiceAccountName)))
	}
	if !reflect.DeepEqual(oldSpec.NodeSelector, newSpec.NodeSelector) {
		oldSel, newSel := redactedLabelMaps(oldSpec.NodeSelector, newSpec.NodeSelector)
		changes = append(changes, FieldChange{Path: "spec.template.spec.nodeSelector", OldValue: oldSel, NewValue: newSel})
		summary = append(summary, "nodeSelector changed")
	}
	if oldTol, newTol := tolerationRefs(oldSpec.Tolerations), tolerationRefs(newSpec.Tolerations); !equalStringSlices(oldTol, newTol) {
		changes = append(changes, FieldChange{Path: "spec.template.spec.tolerations", OldValue: oldTol, NewValue: newTol})
		summary = append(summary, "tolerations changed")
	}
	if !reflect.DeepEqual(oldSpec.Affinity, newSpec.Affinity) {
		changes = append(changes, FieldChange{Path: "spec.template.spec.affinity", OldValue: "changed", NewValue: "changed"})
		summary = append(summary, "affinity changed")
	}
	if !reflect.DeepEqual(oldSpec.SecurityContext, newSpec.SecurityContext) {
		changes = append(changes, FieldChange{Path: "spec.template.spec.securityContext", OldValue: "changed", NewValue: "changed"})
		summary = append(summary, "pod securityContext changed")
	}
	return changes, summary
}

func normalizedDNSPolicy(policy corev1.DNSPolicy) string {
	if policy == "" {
		return string(corev1.DNSClusterFirst)
	}
	return string(policy)
}

func dnsConfigValues(config *corev1.PodDNSConfig) (nameservers, searches, options []string) {
	nameservers = []string{}
	searches = []string{}
	options = []string{}
	if config == nil {
		return nameservers, searches, options
	}
	nameservers = append(nameservers, config.Nameservers...)
	searches = append(searches, config.Searches...)
	for _, option := range config.Options {
		value := option.Name
		if option.Value != nil {
			value += "=" + *option.Value
		}
		options = append(options, value)
	}
	return nameservers, searches, options
}

// volumeSourceRefs renders volumes as "name:sourceType/sourceName" references
// — never volume contents.
func volumeSourceRefs(vols []corev1.Volume) []string {
	out := make([]string, 0, len(vols))
	for _, v := range vols {
		ref := "other"
		switch {
		case v.ConfigMap != nil:
			ref = "configMap/" + v.ConfigMap.Name
		case v.Secret != nil:
			ref = "secret/" + v.Secret.SecretName
		case v.PersistentVolumeClaim != nil:
			ref = "pvc/" + v.PersistentVolumeClaim.ClaimName
		case v.EmptyDir != nil:
			ref = "emptyDir"
		case v.HostPath != nil:
			ref = "hostPath/" + v.HostPath.Path
		case v.Projected != nil:
			ref = "projected"
		case v.DownwardAPI != nil:
			ref = "downwardAPI"
		case v.CSI != nil:
			ref = "csi/" + v.CSI.Driver
		}
		out = append(out, v.Name+":"+ref)
	}
	sort.Strings(out)
	return out
}

func volumeMountRefs(mounts []corev1.VolumeMount) []string {
	out := make([]string, 0, len(mounts))
	for _, m := range mounts {
		ref := m.Name + "→" + m.MountPath
		if m.SubPath != "" {
			ref += "/" + m.SubPath
		}
		if m.ReadOnly {
			ref += "(ro)"
		}
		out = append(out, ref)
	}
	sort.Strings(out)
	return out
}

func containerPortRefs(ports []corev1.ContainerPort) []string {
	out := make([]string, 0, len(ports))
	for _, p := range ports {
		proto := string(p.Protocol)
		if proto == "" {
			proto = "TCP"
		}
		ref := fmt.Sprintf("%d/%s", p.ContainerPort, proto)
		if p.Name != "" {
			ref += "(" + p.Name + ")"
		}
		out = append(out, ref)
	}
	sort.Strings(out)
	return out
}

func tolerationRefs(tols []corev1.Toleration) []string {
	out := make([]string, 0, len(tols))
	for _, t := range tols {
		ref := t.Key
		if t.Operator == corev1.TolerationOpExists {
			ref += " exists"
		} else if t.Value != "" {
			ref += "=" + t.Value
		}
		if t.Effect != "" {
			ref += ":" + string(t.Effect)
		}
		out = append(out, ref)
	}
	sort.Strings(out)
	return out
}

func emptyAsNone(s string) string {
	if s == "" {
		return "(default)"
	}
	return s
}

type podTemplateContainer struct {
	corev1.Container
	pathPrefix string
}

func (c podTemplateContainer) fieldPath(name, field string) string {
	path := fmt.Sprintf("%s[%s]", c.pathPrefix, name)
	if field != "" {
		path += "." + field
	}
	return path
}

func (c podTemplateContainer) summaryKind() string {
	if c.pathPrefix == "spec.template.spec.initContainers" {
		return "init container"
	}
	return "container"
}

func containerConfigMap(spec corev1.PodSpec) map[string]podTemplateContainer {
	out := make(map[string]podTemplateContainer, len(spec.InitContainers)+len(spec.Containers))
	for _, c := range spec.InitContainers {
		out[c.Name] = podTemplateContainer{Container: c, pathPrefix: "spec.template.spec.initContainers"}
	}
	for _, c := range spec.Containers {
		out[c.Name] = podTemplateContainer{Container: c, pathPrefix: "spec.template.spec.containers"}
	}
	return out
}

func diffContainerEnv(containerPath string, oldEnv, newEnv []corev1.EnvVar) []FieldChange {
	oldMap := envVarMap(oldEnv)
	newMap := envVarMap(newEnv)
	keys := make(map[string]struct{}, len(oldMap)+len(newMap))
	for name := range oldMap {
		keys[name] = struct{}{}
	}
	for name := range newMap {
		keys[name] = struct{}{}
	}
	names := make([]string, 0, len(keys))
	for name := range keys {
		names = append(names, name)
	}
	sort.Strings(names)

	var changes []FieldChange
	for _, name := range names {
		oldVal, oldOK := oldMap[name]
		newVal, newOK := newMap[name]
		if oldOK && newOK && oldVal == newVal {
			continue
		}
		changes = append(changes, FieldChange{
			Path:     fmt.Sprintf("%s.env[%s]", containerPath, name),
			OldValue: valueOrNil(oldVal, oldOK),
			NewValue: valueOrNil(newVal, newOK),
		})
	}
	return changes
}

func envVarMap(env []corev1.EnvVar) map[string]string {
	out := make(map[string]string, len(env))
	for _, item := range env {
		out[item.Name] = envVarDisplayValue(item)
	}
	return out
}

func envVarDisplayValue(env corev1.EnvVar) string {
	if env.ValueFrom != nil {
		return envValueFromDisplay(env.ValueFrom)
	}
	if envNameLooksSecret(env.Name) {
		return "[REDACTED]"
	}
	return truncateConfigScalar(redaction.RedactSecrets(redaction.RedactField(env.Name, env.Value)), 200)
}

func envValueFromDisplay(from *corev1.EnvVarSource) string {
	switch {
	case from == nil:
		return ""
	case from.ConfigMapKeyRef != nil:
		return fmt.Sprintf("configMapKeyRef:%s/%s", from.ConfigMapKeyRef.Name, from.ConfigMapKeyRef.Key)
	case from.SecretKeyRef != nil:
		return fmt.Sprintf("secretKeyRef:%s/%s", from.SecretKeyRef.Name, from.SecretKeyRef.Key)
	case from.FieldRef != nil:
		return fmt.Sprintf("fieldRef:%s", from.FieldRef.FieldPath)
	case from.ResourceFieldRef != nil:
		return fmt.Sprintf("resourceFieldRef:%s", from.ResourceFieldRef.Resource)
	default:
		return "valueFrom"
	}
}

func envFromRefs(refs []corev1.EnvFromSource) []string {
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		prefix := ref.Prefix
		switch {
		case ref.ConfigMapRef != nil:
			out = append(out, fmt.Sprintf("configMap:%s prefix=%s", ref.ConfigMapRef.Name, prefix))
		case ref.SecretRef != nil:
			out = append(out, fmt.Sprintf("secret:%s prefix=%s", ref.SecretRef.Name, prefix))
		}
	}
	sort.Strings(out)
	return out
}

func probeForName(c corev1.Container, name string) *corev1.Probe {
	switch name {
	case "readinessProbe":
		return c.ReadinessProbe
	case "livenessProbe":
		return c.LivenessProbe
	case "startupProbe":
		return c.StartupProbe
	default:
		return nil
	}
}

// probeDisplay redacts a normalized probe for output: exec commands are
// hidden, HTTP query values are hidden, and the rest goes through
// secret-pattern redaction. Comparison uses the raw normalized probe.
func probeDisplay(normalized any) any {
	m, ok := normalized.(map[string]any)
	if !ok {
		return normalized
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	switch handler := out["handler"].(type) {
	case string:
		out["handler"] = redaction.RedactSecrets(withoutQueryValues(handler))
	case map[string]any:
		// Exec probes routinely embed credentials in forms no argument
		// classifier can bound (curl -u, quoted scripts), so the command is
		// never shown; the row still says the probe changed.
		if _, ok := handler["exec"]; ok {
			out["handler"] = map[string]any{"exec": hiddenValueMarker}
		}
	}
	return out
}

// withoutQueryValues keeps an HTTP probe path's query keys and hides every
// value: tokens and API keys in probe URLs have no recognizable format.
func withoutQueryValues(handler string) string {
	path, query, ok := strings.Cut(handler, "?")
	if !ok {
		return handler
	}
	params := strings.Split(query, "&")
	for i, param := range params {
		if key, _, hasValue := strings.Cut(param, "="); hasValue {
			params[i] = key + "=[REDACTED]"
		}
	}
	return path + "?" + strings.Join(params, "&")
}

func normalizedProbe(p *corev1.Probe) any {
	if p == nil {
		return nil
	}
	out := map[string]any{
		"initialDelaySeconds": p.InitialDelaySeconds,
		"timeoutSeconds":      p.TimeoutSeconds,
		"periodSeconds":       p.PeriodSeconds,
		"successThreshold":    p.SuccessThreshold,
		"failureThreshold":    p.FailureThreshold,
	}
	if p.HTTPGet != nil {
		// Port.String() handles both numeric and named ports — IntVal renders
		// every named port as 0, hiding real edits and conflating distinct names.
		out["handler"] = fmt.Sprintf("httpGet:%s:%s%s", p.HTTPGet.Scheme, p.HTTPGet.Port.String(), p.HTTPGet.Path)
	} else if p.TCPSocket != nil {
		out["handler"] = fmt.Sprintf("tcpSocket:%s", p.TCPSocket.Port.String())
	} else if p.GRPC != nil {
		service := ""
		if p.GRPC.Service != nil {
			service = *p.GRPC.Service
		}
		out["handler"] = fmt.Sprintf("grpc:%d/%s", p.GRPC.Port, service)
	} else if p.Exec != nil {
		out["handler"] = map[string]any{"exec": p.Exec.Command}
	}
	return out
}

func envChangeSummary(change FieldChange, container string) string {
	name := change.Path
	if idx := strings.LastIndex(name, ".env["); idx >= 0 {
		name = strings.TrimSuffix(strings.TrimPrefix(name[idx+5:], "["), "]")
	}
	switch {
	case change.OldValue == nil:
		return fmt.Sprintf("env(%s/%s) added", container, name)
	case change.NewValue == nil:
		return fmt.Sprintf("env(%s/%s) removed", container, name)
	default:
		return fmt.Sprintf("env(%s/%s) changed", container, name)
	}
}

func valueOrNil(v string, ok bool) any {
	if !ok {
		return nil
	}
	return v
}

func envNameLooksSecret(name string) bool {
	return redaction.IsSensitiveEnvName(name)
}

// commandDisplayValues returns the command and the args of a container as they
// are shown. They are one command line: the last word of the command can be the
// flag whose value is the first of the args.
func commandDisplayValues(c corev1.Container) (command, args []string) {
	line := slices.Concat(c.Command, c.Args)
	shown := commandArgDisplayValues(line)
	if clean, err := redact.Object(shown); err == nil {
		shown = clean.([]string)
	}
	n := len(c.Command)
	return shown[:n:n], shown[n:]
}

func commandArgDisplayValues(values []string) []string {
	out := make([]string, len(values))
	redactNext := false
	for i, value := range values {
		if redactNext {
			out[i] = "[REDACTED]"
			redactNext = false
			continue
		}
		out[i], redactNext = commandArgDisplayValue(value)
	}
	return out
}

func commandArgDisplayValue(value string) (string, bool) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return value, false
	}
	// A shell script passed as one argument (sh -c "...") carries its own
	// flags and values, and quoting makes their extent unknowable: if any
	// word looks like a credential flag, hide the whole argument.
	if words := strings.Fields(trimmed); len(words) > 1 {
		for _, word := range words {
			if _, inline := splitInlineSecretArg(word); inline || commandArgNameLooksSecret(word) || attachedUserCredential(word) {
				return "[REDACTED script]", false
			}
		}
	}
	if attachedUserCredential(trimmed) {
		return "[REDACTED]", false
	}
	if prefix, ok := splitInlineSecretArg(trimmed); ok {
		return prefix + "[REDACTED]", false
	}
	if commandArgNameLooksSecret(trimmed) {
		return trimmed, true
	}
	return truncateConfigScalar(redaction.RedactSecrets(value), 200), false
}

func splitInlineSecretArg(value string) (string, bool) {
	for _, sep := range []string{"=", ":"} {
		if before, _, ok := strings.Cut(value, sep); ok && commandArgNameLooksSecret(before) {
			return before + sep, true
		}
	}
	return "", false
}

// attachedUserCredential matches curl-style credentials attached to their
// flag: -uuser:password, --user=user:password, --proxy-user=user:password.
func attachedUserCredential(value string) bool {
	v := strings.Trim(value, "\"'")
	if strings.HasPrefix(v, "--user=") || strings.HasPrefix(v, "--proxy-user=") {
		return true
	}
	return strings.HasPrefix(v, "-u") && !strings.HasPrefix(v, "--") && len(v) > 2
}

func commandArgNameLooksSecret(value string) bool {
	name := strings.Trim(strings.TrimSpace(value), "\"'")
	// curl and most HTTP clients take user:password after -u / --user.
	switch name {
	case "-u", "--user", "--proxy-user":
		return true
	}
	name = strings.TrimLeft(name, "-")
	if name == "key" {
		return true
	}
	return redaction.IsSensitiveEnvName(name)
}

func getTotalRestarts(statuses []corev1.ContainerStatus) int32 {
	var total int32
	for _, s := range statuses {
		total += s.RestartCount
	}
	return total
}

func getServicePorts(ports []corev1.ServicePort) []string {
	result := make([]string, len(ports))
	for i, p := range ports {
		target := p.TargetPort.String()
		switch {
		case p.TargetPort.Type == intstr.Int && p.TargetPort.IntVal == 0, target == "":
			target = fmt.Sprint(p.Port)
		case p.TargetPort.Type == intstr.String && len(validation.IsValidPortName(target)) != 0:
			// Rendered Helm manifests may not have passed API validation.
			target = "(invalid port name)"
		}
		result[i] = fmt.Sprintf("%s/%d→%s", portProtocol(p.Protocol), p.Port, target)
	}
	return result
}

func getMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func genericMapKeys[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func getModifiedKeys(old, new map[string]string) []string {
	var modified []string
	for k, oldV := range old {
		if newV, ok := new[k]; ok && oldV != newV {
			modified = append(modified, k)
		}
	}
	sort.Strings(modified)
	return modified
}

func diffStringSlices(a, b []string) []string {
	bMap := make(map[string]bool)
	for _, s := range b {
		bMap[s] = true
	}
	var diff []string
	for _, s := range a {
		if !bMap[s] {
			diff = append(diff, s)
		}
	}
	sort.Strings(diff)
	return diff
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalStringMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func equalResourceMaps(a, b map[string]any) bool {
	// Simple comparison - could be more sophisticated
	aJSON, _ := json.Marshal(a)
	bJSON, _ := json.Marshal(b)
	return string(aJSON) == string(bJSON)
}

func truncateImage(image string) string {
	// Show just the tag or digest if image is long
	if len(image) > 40 {
		// Try to find tag
		for i := len(image) - 1; i >= 0; i-- {
			if image[i] == ':' || image[i] == '@' {
				return "..." + image[i:]
			}
		}
		return image[:37] + "..."
	}
	return image
}

func joinStrings(parts []string, sep string) string {
	if len(parts) == 0 {
		return ""
	}
	var result strings.Builder
	result.WriteString(parts[0])
	for i := 1; i < len(parts); i++ {
		result.WriteString(sep + parts[i])
	}
	return result.String()
}

// extractPrimaryIssue extracts the primary issue from a diff summary string
// Returns the most significant issue (OOMKilled, CrashLoopBackOff, etc.) or empty string
func extractPrimaryIssue(summary string) string {
	if summary == "" {
		return ""
	}

	// Priority order of issues to detect
	priorityIssues := []string{
		"OOMKilled",
		"CrashLoopBackOff",
		"ImagePullBackOff",
		"ErrImagePull",
		"CreateContainerConfigError",
		"CreateContainerError",
		"InvalidImageName",
		"RunContainerError",
		"PreStartHookError",
		"PostStartHookError",
		"Unschedulable",
		"FailedScheduling",
		"FailedMount",
		"NodeNotReady",
		"Evicted",
	}

	for _, issue := range priorityIssues {
		if strings.Contains(summary, issue) {
			return issue
		}
	}

	return ""
}

// diffGateway computes diff for Gateway API Gateway resources (unstructured)
func diffGateway(oldObj, newObj any) ([]FieldChange, []string) {
	oldGW, ok1 := oldObj.(*unstructured.Unstructured)
	newGW, ok2 := newObj.(*unstructured.Unstructured)
	if !ok1 || !ok2 {
		warnUnstructuredAssertFailed("Gateway", oldObj)
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	// Check listener count
	oldListeners, _, _ := unstructured.NestedSlice(oldGW.Object, "spec", "listeners")
	newListeners, _, _ := unstructured.NestedSlice(newGW.Object, "spec", "listeners")
	if listenerChanges, listenerSummary, keyed := keyedListChanges("spec.listeners", "listener", oldListeners, newListeners, gatewayListenerString); keyed {
		changes = append(changes, listenerChanges...)
		summary = append(summary, listenerSummary...)
	} else if len(oldListeners) != len(newListeners) {
		changes = append(changes, FieldChange{
			Path:     "spec.listeners",
			OldValue: fmt.Sprintf("%d listeners", len(oldListeners)),
			NewValue: fmt.Sprintf("%d listeners", len(newListeners)),
		})
		summary = append(summary, fmt.Sprintf("listeners: %d→%d", len(oldListeners), len(newListeners)))
	}

	// Check addresses
	oldAddrs, _, _ := unstructured.NestedSlice(oldGW.Object, "status", "addresses")
	newAddrs, _, _ := unstructured.NestedSlice(newGW.Object, "status", "addresses")
	if len(oldAddrs) != len(newAddrs) {
		changes = append(changes, FieldChange{
			Path:     "status.addresses",
			OldValue: fmt.Sprintf("%d addresses", len(oldAddrs)),
			NewValue: fmt.Sprintf("%d addresses", len(newAddrs)),
		})
		summary = append(summary, fmt.Sprintf("addresses: %d→%d", len(oldAddrs), len(newAddrs)))
	}

	// Check conditions (Accepted, Programmed)
	oldConditions := getConditionMap(oldGW.Object, "status", "conditions")
	newConditions := getConditionMap(newGW.Object, "status", "conditions")
	for _, condType := range []string{"Accepted", "Programmed"} {
		oldStatus := oldConditions[condType]
		newStatus := newConditions[condType]
		if oldStatus != newStatus && oldStatus != "" && newStatus != "" {
			changes = append(changes, FieldChange{
				Path:     fmt.Sprintf("status.conditions.%s", condType),
				OldValue: oldStatus,
				NewValue: newStatus,
			})
			summary = append(summary, fmt.Sprintf("%s: %s→%s", condType, oldStatus, newStatus))
		}
	}

	return changes, summary
}

// diffGatewayRoute computes diff for Gateway API route resources (HTTPRoute, GRPCRoute, TCPRoute, TLSRoute, UDPRoute)
func diffGatewayRoute(oldObj, newObj any) ([]FieldChange, []string) {
	oldRoute, ok1 := oldObj.(*unstructured.Unstructured)
	newRoute, ok2 := newObj.(*unstructured.Unstructured)
	if !ok1 || !ok2 {
		warnUnstructuredAssertFailed("GatewayRoute", oldObj)
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	// Check hostnames
	oldHostnames, _, _ := unstructured.NestedStringSlice(oldRoute.Object, "spec", "hostnames")
	newHostnames, _, _ := unstructured.NestedStringSlice(newRoute.Object, "spec", "hostnames")
	if strings.Join(oldHostnames, ",") != strings.Join(newHostnames, ",") {
		changes = append(changes, FieldChange{
			Path:     "spec.hostnames",
			OldValue: strings.Join(oldHostnames, ", "),
			NewValue: strings.Join(newHostnames, ", "),
		})
		summary = append(summary, fmt.Sprintf("hostnames: %s→%s", strings.Join(oldHostnames, ","), strings.Join(newHostnames, ",")))
	}

	// Named rules report which rule came or went; otherwise only the count
	// is comparable.
	oldRules, _, _ := unstructured.NestedSlice(oldRoute.Object, "spec", "rules")
	newRules, _, _ := unstructured.NestedSlice(newRoute.Object, "spec", "rules")
	if ruleChanges, ruleSummary, keyed := keyedListChanges("spec.rules", "rule", oldRules, newRules, routeRuleBackends); keyed {
		changes = append(changes, ruleChanges...)
		summary = append(summary, ruleSummary...)
	} else if len(oldRules) != len(newRules) {
		changes = append(changes, FieldChange{
			Path:     "spec.rules",
			OldValue: fmt.Sprintf("%d rules", len(oldRules)),
			NewValue: fmt.Sprintf("%d rules", len(newRules)),
		})
		summary = append(summary, fmt.Sprintf("rules: %d→%d", len(oldRules), len(newRules)))
	}

	// Per-parent per-condition diff. Counting "accepted parents" misses
	// flips on Programmed / ResolvedRefs (which are how a route signals
	// "config invalid" or "backend missing") — those leave Accepted=True
	// while the route is functionally broken.
	oldParents, _, _ := unstructured.NestedSlice(oldRoute.Object, "status", "parents")
	newParents, _, _ := unstructured.NestedSlice(newRoute.Object, "status", "parents")
	if len(oldParents) != len(newParents) {
		changes = append(changes, FieldChange{
			Path:     "status.parents",
			OldValue: fmt.Sprintf("%d parents", len(oldParents)),
			NewValue: fmt.Sprintf("%d parents", len(newParents)),
		})
		summary = append(summary, fmt.Sprintf("parents: %d→%d", len(oldParents), len(newParents)))
	}
	oldByParent := indexParentConditions(oldParents)
	newByParent := indexParentConditions(newParents)

	// Walk the union of parent keys so we catch parents that disappeared from
	// the new snapshot too — a parent vanishing is a real signal even when
	// total parent count is unchanged (one removed + one added).
	parentKeys := make(map[string]struct{}, len(oldByParent)+len(newByParent))
	for k := range oldByParent {
		parentKeys[k] = struct{}{}
	}
	for k := range newByParent {
		parentKeys[k] = struct{}{}
	}
	for parentKey := range parentKeys {
		oldConds := oldByParent[parentKey]
		newConds := newByParent[parentKey]
		for _, condType := range []string{"Accepted", "ResolvedRefs", "Programmed"} {
			oldStatus, oldHas := oldConds[condType]
			newStatus, newHas := newConds[condType]
			if !oldHas && !newHas {
				continue
			}
			if oldStatus != newStatus {
				changes = append(changes, FieldChange{
					Path:     fmt.Sprintf("status.parents[%s].conditions[%s]", parentKey, condType),
					OldValue: oldStatus,
					NewValue: newStatus,
				})
				summary = append(summary, fmt.Sprintf("%s/%s: %s→%s", parentKey, condType, oldStatus, newStatus))
			}
		}
	}

	return changes, summary
}

// diffGatewayClass computes diff for Gateway-API GatewayClass resources.
// GatewayClass is a cluster-scoped declaration that controllers reconcile;
// status updates fire on every reconcile and are noise except when the
// Accepted/SupportedVersion conditions flip or the controller name changes.
func diffGatewayClass(oldObj, newObj any) ([]FieldChange, []string) {
	oldGC, ok1 := oldObj.(*unstructured.Unstructured)
	newGC, ok2 := newObj.(*unstructured.Unstructured)
	if !ok1 || !ok2 {
		warnUnstructuredAssertFailed("GatewayClass", oldObj)
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	// Controller name change (rebinding to a different implementation).
	oldCtrl, _, _ := unstructured.NestedString(oldGC.Object, "spec", "controllerName")
	newCtrl, _, _ := unstructured.NestedString(newGC.Object, "spec", "controllerName")
	if oldCtrl != newCtrl && (oldCtrl != "" || newCtrl != "") {
		changes = append(changes, FieldChange{Path: "spec.controllerName", OldValue: oldCtrl, NewValue: newCtrl})
		summary = append(summary, fmt.Sprintf("controller: %s→%s", oldCtrl, newCtrl))
	}

	// Accepted / SupportedVersion conditions.
	oldConditions := getConditionMap(oldGC.Object, "status", "conditions")
	newConditions := getConditionMap(newGC.Object, "status", "conditions")
	for _, condType := range []string{"Accepted", "SupportedVersion"} {
		oldStatus := oldConditions[condType]
		newStatus := newConditions[condType]
		if oldStatus != newStatus && (oldStatus != "" || newStatus != "") {
			changes = append(changes, FieldChange{Path: fmt.Sprintf("status.conditions.%s", condType), OldValue: oldStatus, NewValue: newStatus})
			summary = append(summary, fmt.Sprintf("%s: %s→%s", condType, oldStatus, newStatus))
		}
	}

	return changes, summary
}

// diffReferenceGrant computes diff for Gateway-API ReferenceGrant resources.
// ReferenceGrant is cross-namespace permission. The interesting state lives
// entirely in spec.from / spec.to — everything else is reconcile noise.
func diffReferenceGrant(oldObj, newObj any) ([]FieldChange, []string) {
	oldRG, ok1 := oldObj.(*unstructured.Unstructured)
	newRG, ok2 := newObj.(*unstructured.Unstructured)
	if !ok1 || !ok2 {
		warnUnstructuredAssertFailed("ReferenceGrant", oldObj)
		return nil, nil
	}

	var changes []FieldChange
	var summary []string

	oldFrom, _, _ := unstructured.NestedSlice(oldRG.Object, "spec", "from")
	newFrom, _, _ := unstructured.NestedSlice(newRG.Object, "spec", "from")
	if len(oldFrom) != len(newFrom) {
		changes = append(changes, FieldChange{Path: "spec.from", OldValue: len(oldFrom), NewValue: len(newFrom)})
		summary = append(summary, fmt.Sprintf("from: %d→%d", len(oldFrom), len(newFrom)))
	}

	oldTo, _, _ := unstructured.NestedSlice(oldRG.Object, "spec", "to")
	newTo, _, _ := unstructured.NestedSlice(newRG.Object, "spec", "to")
	if len(oldTo) != len(newTo) {
		changes = append(changes, FieldChange{Path: "spec.to", OldValue: len(oldTo), NewValue: len(newTo)})
		summary = append(summary, fmt.Sprintf("to: %d→%d", len(oldTo), len(newTo)))
	}

	return changes, summary
}

// indexParentConditions extracts {parentKey -> {conditionType -> "status (reason)"}} from
// a Gateway-API route's status.parents. The parent key is
// "<group>/<kind>/<ns>/<name>/<sectionName>/<port>" — Gateway API permits a
// route to attach to the same Gateway twice via different listeners
// disambiguated by sectionName / port, so omitting them collapses distinct
// per-listener conditions into one bucket and silently loses flips on the
// second listener.
func indexParentConditions(parents []any) map[string]map[string]string {
	out := make(map[string]map[string]string, len(parents))
	for _, p := range parents {
		pMap, ok := p.(map[string]any)
		if !ok {
			continue
		}
		group, _, _ := unstructured.NestedString(pMap, "parentRef", "group")
		kind, _, _ := unstructured.NestedString(pMap, "parentRef", "kind")
		ns, _, _ := unstructured.NestedString(pMap, "parentRef", "namespace")
		name, _, _ := unstructured.NestedString(pMap, "parentRef", "name")
		sectionName, _, _ := unstructured.NestedString(pMap, "parentRef", "sectionName")
		port, _, _ := unstructured.NestedInt64(pMap, "parentRef", "port")
		key := fmt.Sprintf("%s/%s/%s/%s/%s/%d", group, kind, ns, name, sectionName, port)
		conds := make(map[string]string)
		conditions, _, _ := unstructured.NestedSlice(pMap, "conditions")
		for _, c := range conditions {
			cMap, ok := c.(map[string]any)
			if !ok {
				continue
			}
			t, _ := cMap["type"].(string)
			s, _ := cMap["status"].(string)
			// The reason is part of the value: a route can stay False while its
			// cause changes (BackendNotFound to RefNotPermitted).
			if r, _ := cMap["reason"].(string); r != "" {
				s += " (" + r + ")"
			}
			if t != "" {
				conds[t] = s
			}
		}
		out[key] = conds
	}
	return out
}

// getConditionMap extracts a map of condition type -> status from nested conditions
func getConditionMap(obj map[string]any, path ...string) map[string]string {
	result := make(map[string]string)
	conditions, _, _ := unstructured.NestedSlice(obj, path...)
	for _, c := range conditions {
		cMap, ok := c.(map[string]any)
		if !ok {
			continue
		}
		condType, _ := cMap["type"].(string)
		condStatus, _ := cMap["status"].(string)
		if condType != "" {
			result[condType] = condStatus
		}
	}
	return result
}
