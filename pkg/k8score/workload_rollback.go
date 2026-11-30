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

	"github.com/skyhook-io/radar/pkg/rollouts"
)

const maxRollbackDiffItems = 16

var (
	ErrInvalidRollbackRevision  = errors.New("rollback revision must be a positive integer")
	ErrRollbackRevisionNotFound = errors.New("rollback revision not found")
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
	var diff DeploymentRollbackDiff
	var sections []string

	if keys := changedMapKeys(beforeAnn, afterAnn); len(keys) > 0 {
		diff.ChangedAnnotationKeys = capSlice(keys, maxRollbackDiffItems)
		sections = append(sections, "annotations")
	}

	before, errBefore := normalizePodTemplate(beforeMap, true)
	after, errAfter := normalizePodTemplate(afterMap, true)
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
	addTemplateIf(podTemplateHasOtherChanges(beforeMap, afterMap) || (!hasTemplateSection && templateChanged), "podSpec")

	sort.Strings(sections)
	diff.ChangedSections = capSlice(sections, maxRollbackDiffItems)
	diff.ImageChanges = capSlice(diffContainerImages(before.Spec, after.Spec), maxRollbackDiffItems)
	return diff
}

func podTemplateHasOtherChanges(beforeMap, afterMap map[string]any) bool {
	beforeRest := stripSummarizedPodTemplateFields(beforeMap)
	afterRest := stripSummarizedPodTemplateFields(afterMap)
	_, sameExact, err := comparePodTemplates(beforeRest, afterRest, true)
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
