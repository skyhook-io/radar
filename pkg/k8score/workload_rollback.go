package k8score

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

const maxRollbackDiffItems = 16

var (
	ErrInvalidRollbackRevision         = errors.New("rollback revision must be a positive integer")
	ErrRollbackRevisionNotFound        = errors.New("rollback revision not found")
	ErrRollbackRevisionAmbiguous       = errors.New("multiple controller-owned ControllerRevisions match the requested rollback revision")
	ErrMalformedControllerRevisionData = errors.New("controller revision data is malformed or unsupported")
)

// DeploymentRollbackImageChange describes one container image transition.
type DeploymentRollbackImageChange struct {
	Container string `json:"container"`
	Before    string `json:"before"`
	After     string `json:"after"`
}

// DeploymentRollbackDiff holds a bounded, redacted summary of rollback changes
// without exposing raw Pod templates, secret/env values, or template hashes.
type DeploymentRollbackDiff struct {
	ChangedSections       []string                        `json:"changedSections,omitempty"`
	ImageChanges          []DeploymentRollbackImageChange `json:"imageChanges,omitempty"`
	ChangedAnnotationKeys []string                        `json:"changedAnnotationKeys,omitempty"`
}

// DeploymentRollbackPlan holds the resolved owned ReplicaSet, exact unstructured
// templates (preserving unknown Kubernetes fields), merged annotations, and
// redacted diff. Raw templates stay internal and never cross a public wire API.
type DeploymentRollbackPlan struct {
	Revision                 int64
	ReplicaSetName           string
	ReplicaSetUID            types.UID
	SameTemplate             bool
	SameTemplateExact        bool
	LiveTemplate             map[string]any
	TargetTemplate           map[string]any
	LiveNonKeptAnnotations   map[string]string
	TargetNonKeptAnnotations map[string]string
	RestoredAnnotations      map[string]string
	Diff                     DeploymentRollbackDiff
}

// ControllerRevisionRollbackPlan holds the resolved owned ControllerRevision,
// exact unstructured pod templates (preserving unknown Kubernetes fields),
// normalized Strategic Merge Patch data, and redacted diff for StatefulSet and
// DaemonSet rollbacks. Raw templates stay internal and never cross a public wire API.
type ControllerRevisionRollbackPlan struct {
	Revision               int64
	ControllerRevisionName string
	ControllerRevisionUID  types.UID
	SameTemplateExact      bool
	LiveTemplate           map[string]any
	TargetTemplate         map[string]any
	PatchData              map[string]any
	Diff                   DeploymentRollbackDiff
}

func (m *WorkloadManager) listNamespaceControllerRevisions(ctx context.Context, namespace string) (*unstructured.UnstructuredList, error) {
	crGVR, ok, err := m.workloadGVR("controllerrevisions")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("controllerrevisions resource not found")
	}
	crList, err := m.dynClient.Resource(crGVR).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to list controllerrevisions: %w", err)
	}
	return crList, nil
}

func selectOwnedControllerRevision(crList []unstructured.Unstructured, owner *unstructured.Unstructured, revision int64, strict bool) (*unstructured.Unstructured, error) {
	if owner == nil || owner.GetUID() == "" {
		return nil, nil
	}
	var match *unstructured.Unstructured
	for i := range crList {
		cr := &crList[i]
		if strict {
			if !ownership.HasControllerOwner(cr, owner) {
				continue
			}
		} else if !ownedBy(cr, owner.GetUID()) {
			continue
		}
		revNum, found, err := unstructured.NestedInt64(cr.Object, "revision")
		if err == nil && found && revNum == revision {
			if !strict {
				return cr, nil
			}
			if match != nil {
				return nil, fmt.Errorf("%w: revision %d of %s %s/%s", ErrRollbackRevisionAmbiguous, revision, owner.GetKind(), owner.GetNamespace(), owner.GetName())
			}
			match = cr
		}
	}
	return match, nil
}

func hasNestedSMPDirective(v any) bool {
	switch cur := v.(type) {
	case map[string]any:
		for k, val := range cur {
			if k == "$patch" || hasNestedSMPDirective(val) {
				return true
			}
		}
	case []any:
		for _, item := range cur {
			if hasNestedSMPDirective(item) {
				return true
			}
		}
	}
	return false
}

func extractControllerRevisionTemplateAndPatch(targetCR *unstructured.Unstructured, revision int64) (map[string]any, map[string]any, error) {
	rawData, found, err := unstructured.NestedFieldNoCopy(targetCR.Object, "data")
	if err != nil || !found || rawData == nil {
		return nil, nil, fmt.Errorf("%w: revision %d has no data object", ErrMalformedControllerRevisionData, revision)
	}
	data, ok := rawData.(map[string]any)
	if !ok {
		return nil, nil, fmt.Errorf("%w: revision %d data must be an object", ErrMalformedControllerRevisionData, revision)
	}
	for k := range data {
		if k != "spec" {
			return nil, nil, fmt.Errorf("%w: revision %d data contains unsupported field %q outside spec.template", ErrMalformedControllerRevisionData, revision, k)
		}
	}
	rawSpec, ok := data["spec"].(map[string]any)
	if !ok || rawSpec == nil {
		return nil, nil, fmt.Errorf("%w: revision %d data.spec must be an object", ErrMalformedControllerRevisionData, revision)
	}
	for k := range rawSpec {
		if k != "template" {
			return nil, nil, fmt.Errorf("%w: revision %d data.spec contains unsupported field %q outside spec.template", ErrMalformedControllerRevisionData, revision, k)
		}
	}
	rawTemplate, ok := rawSpec["template"].(map[string]any)
	if !ok || len(rawTemplate) == 0 {
		return nil, nil, fmt.Errorf("%w: revision %d data.spec.template must be a non-empty object", ErrMalformedControllerRevisionData, revision)
	}

	if patchDirective, hasPatch := rawTemplate["$patch"]; hasPatch {
		directive, ok := patchDirective.(string)
		if !ok || directive != "replace" {
			return nil, nil, fmt.Errorf("%w: revision %d data.spec.template carries unsupported $patch directive", ErrMalformedControllerRevisionData, revision)
		}
	}

	targetTemplate := runtime.DeepCopyJSON(rawTemplate)
	delete(targetTemplate, "$patch")
	if len(targetTemplate) == 0 {
		return nil, nil, fmt.Errorf("%w: revision %d data.spec.template is empty", ErrMalformedControllerRevisionData, revision)
	}
	if hasNestedSMPDirective(targetTemplate) {
		return nil, nil, fmt.Errorf("%w: revision %d data.spec.template contains unsupported nested $patch directive", ErrMalformedControllerRevisionData, revision)
	}

	smpTemplate := runtime.DeepCopyJSON(targetTemplate)
	smpTemplate["$patch"] = "replace"
	patchData := map[string]any{
		"spec": map[string]any{
			"template": smpTemplate,
		},
	}
	return targetTemplate, patchData, nil
}

// BuildControllerRevisionRollbackPatch builds the Strategic Merge Patch body
// for a StatefulSet or DaemonSet ControllerRevision rollback. When pinUID is
// non-empty, metadata.uid is included alongside metadata.resourceVersion so
// Kubernetes update UID immutability and RV conflict checks guard the write.
// When pinUID is empty, metadata.uid is omitted so legacy callers remain
// byte-identical.
func BuildControllerRevisionRollbackPatch(patchData map[string]any, resourceVersion string, pinUID types.UID) ([]byte, error) {
	patch := runtime.DeepCopyJSON(patchData)
	if patch == nil {
		patch = map[string]any{}
	}
	meta := map[string]any{"resourceVersion": resourceVersion}
	if pinUID != "" {
		meta["uid"] = string(pinUID)
	}
	patch["metadata"] = meta
	patchBytes, err := json.Marshal(patch)
	if err != nil {
		return nil, fmt.Errorf("failed to build rollback patch: %w", err)
	}
	return patchBytes, nil
}

// PrepareControllerRevisionRollbackPlan resolves the owned ControllerRevision
// for revision on a StatefulSet or DaemonSet, validates that its data strictly
// replaces spec.template, and computes exact unstructured templates, normalized
// Strategic Merge Patch data, and redacted diff.
func (m *WorkloadManager) PrepareControllerRevisionRollbackPlan(ctx context.Context, workload *unstructured.Unstructured, revision int64) (*ControllerRevisionRollbackPlan, error) {
	if revision < 1 {
		return nil, fmt.Errorf("%w: got %d", ErrInvalidRollbackRevision, revision)
	}
	if workload == nil {
		return nil, errors.New("workload is required")
	}
	namespace, name, kind := workload.GetNamespace(), workload.GetName(), workload.GetKind()
	rawLiveTemplate, found, err := unstructured.NestedMap(workload.Object, "spec", "template")
	if err != nil || !found || len(rawLiveTemplate) == 0 {
		return nil, fmt.Errorf("%w: live %s %s/%s has no valid pod template", ErrMalformedControllerRevisionData, kind, namespace, name)
	}

	crList, err := m.listNamespaceControllerRevisions(ctx, namespace)
	if err != nil {
		return nil, err
	}
	targetCR, err := selectOwnedControllerRevision(crList.Items, workload, revision, true)
	if err != nil {
		return nil, err
	}
	if targetCR == nil {
		return nil, fmt.Errorf("%w: revision %d of %s %s/%s", ErrRollbackRevisionNotFound, revision, kind, namespace, name)
	}

	targetTemplate, patchData, err := extractControllerRevisionTemplateAndPatch(targetCR, revision)
	if err != nil {
		return nil, err
	}

	liveTemplate := runtime.DeepCopyJSON(rawLiveTemplate)
	_, sameExact, err := comparePodTemplates(liveTemplate, targetTemplate, false)
	if err != nil {
		return nil, fmt.Errorf("%w: failed to compare revision %d with the current template: %v", ErrMalformedControllerRevisionData, revision, err)
	}

	diff := summarizePodTemplateRollbackDiff(liveTemplate, targetTemplate, nil, nil, !sameExact, false)

	return &ControllerRevisionRollbackPlan{
		Revision:               revision,
		ControllerRevisionName: targetCR.GetName(),
		ControllerRevisionUID:  targetCR.GetUID(),
		SameTemplateExact:      sameExact,
		LiveTemplate:           liveTemplate,
		TargetTemplate:         targetTemplate,
		PatchData:              patchData,
		Diff:                   diff,
	}, nil
}

// ConfirmRollbackTemplateStored verifies that a template-only rollback write
// response (shared by StatefulSet/DaemonSet ControllerRevision and inline
// Rollout rollbacks) persisted the expected workload UID and exact pod template
// (without ignoring Deployment's pod-template-hash; using typed semantic
// equality for recognized fields and conservative raw JSON equality when either
// template contains unknown unstructured fields).
func ConfirmRollbackTemplateStored(updated *unstructured.Unstructured, expectedUID types.UID, expectedTemplate map[string]any) bool {
	if updated == nil || updated.GetUID() != expectedUID {
		return false
	}
	storedTemplate, found, err := unstructured.NestedMap(updated.Object, "spec", "template")
	if err != nil || !found {
		return false
	}
	_, sameTemplate, err := comparePodTemplates(storedTemplate, expectedTemplate, false)
	return err == nil && sameTemplate
}

// SummarizePodTemplateRollback compares two unstructured pod templates (without
// ignoring Deployment's pod-template-hash) and returns exact template equality
// and a bounded, redacted diff summary.
func SummarizePodTemplateRollback(liveTemplate, targetTemplate map[string]any) (bool, DeploymentRollbackDiff, error) {
	_, sameExact, err := comparePodTemplates(liveTemplate, targetTemplate, false)
	if err != nil {
		return false, DeploymentRollbackDiff{}, err
	}
	diff := summarizePodTemplateRollbackDiff(liveTemplate, targetTemplate, nil, nil, !sameExact, false)
	return sameExact, diff, nil
}

func selectDeploymentRevisionReplicaSet(rsList []unstructured.Unstructured, deploymentUID types.UID, revision int64) *unstructured.Unstructured {
	for i := range rsList {
		rs := &rsList[i]
		if !ownedBy(rs, deploymentUID) {
			continue
		}
		if revNum, err := strconv.ParseInt(rs.GetAnnotations()["deployment.kubernetes.io/revision"], 10, 64); err == nil && revNum == revision {
			return rs
		}
	}
	return nil
}

func extractDeploymentRollbackTemplate(targetRS *unstructured.Unstructured, revision int64) (map[string]any, error) {
	rawTemplate, found, err := unstructured.NestedMap(targetRS.Object, "spec", "template")
	if err != nil || !found {
		return nil, fmt.Errorf("failed to extract pod template from revision %d", revision)
	}
	template := runtime.DeepCopyJSON(rawTemplate)
	if labels, found, _ := unstructured.NestedStringMap(template, "metadata", "labels"); found {
		delete(labels, appsv1.DefaultDeploymentUniqueLabelKey)
		if len(labels) == 0 {
			unstructured.RemoveNestedField(template, "metadata", "labels")
		} else if err := unstructured.SetNestedStringMap(template, labels, "metadata", "labels"); err != nil {
			return nil, fmt.Errorf("failed to strip pod-template-hash from revision %d: %w", revision, err)
		}
	}
	return template, nil
}

func mergeDeploymentRollbackAnnotations(live, targetRS *unstructured.Unstructured) map[string]string {
	annotations := map[string]string{}
	for k, v := range live.GetAnnotations() {
		if deploymentRollbackKeptAnnotations[k] {
			annotations[k] = v
		}
	}
	for k, v := range targetRS.GetAnnotations() {
		if !deploymentRollbackKeptAnnotations[k] {
			annotations[k] = v
		}
	}
	return annotations
}

func nonKeptDeploymentAnnotations(ann map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range ann {
		if !deploymentRollbackKeptAnnotations[k] {
			out[k] = v
		}
	}
	return out
}

// BuildDeploymentRollbackPatch builds the RFC 6902 JSON Patch restoring a
// Deployment's pod template and annotations. When pinUID is non-empty, a
// replace op on /metadata/uid is included alongside /metadata/resourceVersion
// so Kubernetes update UID immutability and RV conflict checks guard the write
// without RFC 6902 test-op 422 ambiguity.
func BuildDeploymentRollbackPatch(resourceVersion string, pinUID types.UID, template map[string]any, annotations map[string]string) ([]byte, error) {
	ops := make([]map[string]any, 0, 4)
	ops = append(ops, map[string]any{"op": "replace", "path": "/metadata/resourceVersion", "value": resourceVersion})
	if pinUID != "" {
		ops = append(ops, map[string]any{"op": "replace", "path": "/metadata/uid", "value": string(pinUID)})
	}
	ops = append(ops,
		map[string]any{"op": "replace", "path": "/spec/template", "value": runtime.DeepCopyJSON(template)},
		map[string]any{"op": "add", "path": "/metadata/annotations", "value": annotations},
	)
	patch, err := json.Marshal(ops)
	if err != nil {
		return nil, fmt.Errorf("failed to build rollback patch: %w", err)
	}
	return patch, nil
}

// PrepareDeploymentRollbackPlan resolves the owned ReplicaSet for revision and
// computes the exact unstructured patch data and redacted diff. Shared by both
// legacy rollbackDeployment and D4 apps/Deployment/rollback.
func (m *WorkloadManager) PrepareDeploymentRollbackPlan(ctx context.Context, deployment *unstructured.Unstructured, revision int64) (*DeploymentRollbackPlan, error) {
	if revision < 1 {
		return nil, fmt.Errorf("%w: got %d", ErrInvalidRollbackRevision, revision)
	}
	if deployment == nil {
		return nil, errors.New("deployment is required")
	}
	namespace, name := deployment.GetNamespace(), deployment.GetName()
	if paused, _, _ := unstructured.NestedBool(deployment.Object, "spec", "paused"); paused {
		return nil, fmt.Errorf("Deployment %s/%s: %w", namespace, name, ErrWorkloadPaused)
	}

	rsGVR, ok, err := m.workloadGVR("replicasets")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("replicasets resource not found")
	}
	rsList, err := m.dynClient.Resource(rsGVR).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to list replicasets: %w", err)
	}

	targetRS := selectDeploymentRevisionReplicaSet(rsList.Items, deployment.GetUID(), revision)
	if targetRS == nil {
		return nil, fmt.Errorf("%w: revision %d of Deployment %s/%s", ErrRollbackRevisionNotFound, revision, namespace, name)
	}

	targetTemplate, err := extractDeploymentRollbackTemplate(targetRS, revision)
	if err != nil {
		return nil, err
	}

	rawLiveTemplate, _, _ := unstructured.NestedMap(deployment.Object, "spec", "template")
	liveTemplate := runtime.DeepCopyJSON(rawLiveTemplate)
	same, sameExact, err := comparePodTemplates(liveTemplate, targetTemplate, true)
	if err != nil {
		return nil, fmt.Errorf("failed to compare revision %d with the current template: %w", revision, err)
	}

	liveNonKept := nonKeptDeploymentAnnotations(deployment.GetAnnotations())
	targetNonKept := nonKeptDeploymentAnnotations(targetRS.GetAnnotations())
	diff := summarizeDeploymentRollbackDiff(liveTemplate, targetTemplate, liveNonKept, targetNonKept, !sameExact)

	return &DeploymentRollbackPlan{
		Revision:                 revision,
		ReplicaSetName:           targetRS.GetName(),
		ReplicaSetUID:            targetRS.GetUID(),
		SameTemplate:             same,
		SameTemplateExact:        sameExact,
		LiveTemplate:             liveTemplate,
		TargetTemplate:           targetTemplate,
		LiveNonKeptAnnotations:   liveNonKept,
		TargetNonKeptAnnotations: targetNonKept,
		RestoredAnnotations:      mergeDeploymentRollbackAnnotations(deployment, targetRS),
		Diff:                     diff,
	}, nil
}

// ApplyDeploymentRollbackPatch dispatches the JSON Patch built by
// BuildDeploymentRollbackPatch onto the Deployment.
func (m *WorkloadManager) ApplyDeploymentRollbackPatch(
	ctx context.Context,
	namespace, name, resourceVersion string,
	pinUID types.UID,
	template map[string]any,
	annotations map[string]string,
) (*unstructured.Unstructured, error) {
	deployGVR, ok, err := m.workloadGVR("deployments")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("deployments resource not found")
	}
	patch, err := BuildDeploymentRollbackPatch(resourceVersion, pinUID, template, annotations)
	if err != nil {
		return nil, err
	}
	return m.dynClient.Resource(deployGVR).Namespace(namespace).Patch(ctx, name, types.JSONPatchType, patch, metav1.PatchOptions{})
}

// ConfirmDeploymentRollbackStored verifies that the Kubernetes write response
// persisted the expected Deployment UID, pod template, and non-kept annotations.
// Recognized templates use Kubernetes typed semantic equality; when either
// template contains unknown unstructured fields, it falls back conservatively
// to raw JSON equality after ignoring only pod-template-hash.
func ConfirmDeploymentRollbackStored(updated *unstructured.Unstructured, expectedUID types.UID, expectedTemplate map[string]any, expectedAnnotations map[string]string) bool {
	if updated == nil || updated.GetUID() != expectedUID {
		return false
	}
	storedTemplate, _, _ := unstructured.NestedMap(updated.Object, "spec", "template")
	_, sameTemplate, err := comparePodTemplates(storedTemplate, expectedTemplate, true)
	if err != nil || !sameTemplate {
		return false
	}
	return maps.Equal(nonKeptDeploymentAnnotations(updated.GetAnnotations()), nonKeptDeploymentAnnotations(expectedAnnotations))
}

func normalizePodTemplateStrict(m map[string]any, ignoreDeploymentHash bool) (corev1.PodTemplateSpec, bool, error) {
	var t corev1.PodTemplateSpec
	hasUnknown := false
	if err := runtime.DefaultUnstructuredConverter.FromUnstructuredWithValidation(m, &t, true); err != nil {
		if !runtime.IsStrictDecodingError(err) {
			return corev1.PodTemplateSpec{}, false, err
		}
		hasUnknown = true
	}
	if ignoreDeploymentHash {
		delete(t.Labels, appsv1.DefaultDeploymentUniqueLabelKey)
	}
	return t, hasUnknown, nil
}

// comparePodTemplates returns both legacy typed semantic equality (sameTyped)
// and exact equality (sameExact). When neither template has unknown fields,
// sameExact equals sameTyped. When either template carries unknown fields,
// sameExact falls back conservatively to raw equality after ignoring only the
// Deployment controller's pod-template-hash label.
func comparePodTemplates(a, b map[string]any, ignoreDeploymentHash bool) (sameTyped, sameExact bool, err error) {
	ta, unknownA, err := normalizePodTemplateStrict(a, ignoreDeploymentHash)
	if err != nil {
		return false, false, err
	}
	tb, unknownB, err := normalizePodTemplateStrict(b, ignoreDeploymentHash)
	if err != nil {
		return false, false, err
	}
	sameTyped = apiequality.Semantic.DeepEqual(ta, tb)
	if !sameTyped {
		return false, false, nil
	}
	if !unknownA && !unknownB {
		return true, true, nil
	}
	sameRaw, err := rawPodTemplatesEqual(a, b, ignoreDeploymentHash)
	if err != nil {
		return false, false, err
	}
	return true, sameRaw, nil
}

func rawPodTemplatesEqual(a, b map[string]any, ignoreDeploymentHash bool) (bool, error) {
	if ignoreDeploymentHash {
		a = stripDeploymentHash(a)
		b = stripDeploymentHash(b)
	}
	ba, err := json.Marshal(a)
	if err != nil {
		return false, err
	}
	bb, err := json.Marshal(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(ba, bb), nil
}

func stripDeploymentHash(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	cp := runtime.DeepCopyJSON(m)
	if meta, ok := cp["metadata"].(map[string]any); ok {
		if labels, ok := meta["labels"].(map[string]any); ok {
			delete(labels, appsv1.DefaultDeploymentUniqueLabelKey)
			if len(labels) == 0 {
				delete(meta, "labels")
			}
		}
	}
	return cp
}

// RollbackDeploymentUnchangedError wraps rollouts.ErrTemplateUnchanged for legacy callers.
func rollbackDeploymentUnchangedError(revision int64, namespace, name string) error {
	return fmt.Errorf("revision %d of Deployment %s/%s: %w", revision, namespace, name, rollouts.ErrTemplateUnchanged)
}

func summarizeDeploymentRollbackDiff(beforeMap, afterMap map[string]any, beforeAnn, afterAnn map[string]string, templateChanged bool) DeploymentRollbackDiff {
	return summarizePodTemplateRollbackDiff(beforeMap, afterMap, beforeAnn, afterAnn, templateChanged, true)
}

func summarizePodTemplateRollbackDiff(beforeMap, afterMap map[string]any, beforeAnn, afterAnn map[string]string, templateChanged, ignoreDeploymentHash bool) DeploymentRollbackDiff {
	var diff DeploymentRollbackDiff
	var sections []string

	if keys := changedMapKeys(beforeAnn, afterAnn); len(keys) > 0 {
		diff.ChangedAnnotationKeys = capSlice(keys, maxRollbackDiffItems)
		sections = append(sections, "annotations")
	}

	before, errBefore := normalizePodTemplate(beforeMap, ignoreDeploymentHash)
	after, errAfter := normalizePodTemplate(afterMap, ignoreDeploymentHash)
	if errBefore != nil || errAfter != nil {
		sections = append(sections, "template")
		sort.Strings(sections)
		diff.ChangedSections = capSlice(sections, maxRollbackDiffItems)
		return diff
	}

	hasTemplateSection := false
	addTemplateIf := func(cond bool, section string) {
		if cond {
			sections = append(sections, section)
			hasTemplateSection = true
		}
	}
	addTemplateIf(!maps.Equal(before.Labels, after.Labels), "podLabels")
	addTemplateIf(!maps.Equal(before.Annotations, after.Annotations), "podAnnotations")
	addTemplateIf(!apiequality.Semantic.DeepEqual(before.Spec.Containers, after.Spec.Containers), "containers")
	addTemplateIf(!apiequality.Semantic.DeepEqual(before.Spec.InitContainers, after.Spec.InitContainers), "initContainers")
	addTemplateIf(!apiequality.Semantic.DeepEqual(before.Spec.Volumes, after.Spec.Volumes), "volumes")
	addTemplateIf(before.Spec.ServiceAccountName != after.Spec.ServiceAccountName ||
		!apiequality.Semantic.DeepEqual(before.Spec.AutomountServiceAccountToken, after.Spec.AutomountServiceAccountToken), "serviceAccount")
	addTemplateIf(!apiequality.Semantic.DeepEqual(before.Spec.SecurityContext, after.Spec.SecurityContext), "securityContext")
	addTemplateIf(!apiequality.Semantic.DeepEqual(before.Spec.NodeSelector, after.Spec.NodeSelector) ||
		!apiequality.Semantic.DeepEqual(before.Spec.Affinity, after.Spec.Affinity) ||
		!apiequality.Semantic.DeepEqual(before.Spec.Tolerations, after.Spec.Tolerations) ||
		!apiequality.Semantic.DeepEqual(before.Spec.TopologySpreadConstraints, after.Spec.TopologySpreadConstraints) ||
		before.Spec.PriorityClassName != after.Spec.PriorityClassName, "scheduling")
	addTemplateIf(podTemplateHasOtherChanges(beforeMap, afterMap, ignoreDeploymentHash) || (!hasTemplateSection && templateChanged), "podSpec")

	sort.Strings(sections)
	diff.ChangedSections = capSlice(sections, maxRollbackDiffItems)
	diff.ImageChanges = capSlice(diffContainerImages(before.Spec, after.Spec), maxRollbackDiffItems)
	return diff
}

func podTemplateHasOtherChanges(beforeMap, afterMap map[string]any, ignoreDeploymentHash bool) bool {
	beforeRest := stripSummarizedPodTemplateFields(beforeMap)
	afterRest := stripSummarizedPodTemplateFields(afterMap)
	_, sameExact, err := comparePodTemplates(beforeRest, afterRest, ignoreDeploymentHash)
	if err != nil {
		return true
	}
	return !sameExact
}

func stripSummarizedPodTemplateFields(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	cp := runtime.DeepCopyJSON(m)
	if meta, ok := cp["metadata"].(map[string]any); ok {
		delete(meta, "labels")
		delete(meta, "annotations")
		if len(meta) == 0 {
			delete(cp, "metadata")
		}
	}
	if spec, ok := cp["spec"].(map[string]any); ok {
		for _, key := range []string{
			"containers",
			"initContainers",
			"volumes",
			"serviceAccountName",
			"automountServiceAccountToken",
			"securityContext",
			"nodeSelector",
			"affinity",
			"tolerations",
			"topologySpreadConstraints",
			"priorityClassName",
		} {
			delete(spec, key)
		}
		if len(spec) == 0 {
			delete(cp, "spec")
		}
	}
	return cp
}

func collectContainerImages(spec corev1.PodSpec) map[string]string {
	imgs := make(map[string]string, len(spec.Containers)+len(spec.InitContainers))
	for _, c := range spec.Containers {
		imgs[c.Name] = c.Image
	}
	for _, c := range spec.InitContainers {
		imgs[c.Name] = c.Image
	}
	return imgs
}

func diffContainerImages(before, after corev1.PodSpec) []DeploymentRollbackImageChange {
	beforeImg := collectContainerImages(before)
	afterImg := collectContainerImages(after)
	var changes []DeploymentRollbackImageChange
	for _, name := range changedMapKeys(beforeImg, afterImg) {
		changes = append(changes, DeploymentRollbackImageChange{
			Container: name,
			Before:    beforeImg[name],
			After:     afterImg[name],
		})
	}
	return changes
}

func changedMapKeys(before, after map[string]string) []string {
	var keys []string
	for k, av := range after {
		if bv, ok := before[k]; !ok || bv != av {
			keys = append(keys, k)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

func capSlice[T any](s []T, limit int) []T {
	if len(s) > limit {
		return s[:limit]
	}
	return s
}
