package k8score

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/rollouts"
	"github.com/skyhook-io/radar/pkg/workloadrestart"
)

const maxRollbackDiffItems = 16

var (
	ErrInvalidRollbackRevision   = errors.New("rollback revision must be a positive integer")
	ErrRollbackRevisionNotFound  = errors.New("rollback revision not found")
	ErrDeploymentRollbackChanged = errors.New("deployment changed after rollback review")
	ErrRollbackRevisionChanged   = errors.New("target rollback revision changed after review")
	ErrRollbackNotStored         = errors.New("Kubernetes did not store the requested rollback template")
)

// RollbackAdmissionOutcome classifies what the API server persisted after a
// conditional Deployment rollback patch succeeded.
type RollbackAdmissionOutcome string

const (
	RollbackAdmissionExact     RollbackAdmissionOutcome = "exact"
	RollbackAdmissionMutated   RollbackAdmissionOutcome = "mutated"
	RollbackAdmissionNotStored RollbackAdmissionOutcome = "not_stored"
)

// DeploymentRollbackTarget pins the reviewed Deployment identity.
type DeploymentRollbackTarget struct {
	Namespace       string
	Name            string
	UID             types.UID
	ResourceVersion string
}

// DeploymentRollbackRevisionRef pins the exact owned ReplicaSet and template
// digest selected for rollback without exposing arbitrary annotation values.
type DeploymentRollbackRevisionRef struct {
	Number         int64
	ReplicaSetName string
	ReplicaSetUID  types.UID
	TemplateDigest string
}

// DeploymentRollbackImageChange describes one container image transition.
type DeploymentRollbackImageChange struct {
	Container string
	Before    string
	After     string
}

// DeploymentRollbackDiff holds a bounded, redacted summary of rollback changes
// without exposing raw Pod templates or annotation/env values.
type DeploymentRollbackDiff struct {
	ChangedSections       []string
	ImageChanges          []DeploymentRollbackImageChange
	ChangedAnnotationKeys []string
}

// PreparedDeploymentRollback pins both the live Deployment and the exact owned
// ReplicaSet revision used for preview. Raw templates and annotation values
// stay private.
type PreparedDeploymentRollback struct {
	Target   DeploymentRollbackTarget
	Revision DeploymentRollbackRevisionRef
	Diff     DeploymentRollbackDiff
	Digest   string

	targetTemplate      map[string]any
	restoredAnnotations map[string]string
}

// DeploymentRollbackResult reports the persisted outcome of one reviewed rollback.
type DeploymentRollbackResult struct {
	Target                   DeploymentRollbackTarget
	Revision                 DeploymentRollbackRevisionRef
	PersistedResourceVersion string
	PersistedGeneration      int64
	AdmissionOutcome         RollbackAdmissionOutcome
	AdmissionDiff            *DeploymentRollbackDiff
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

func buildDeploymentRollbackPatch(resourceVersion string, pinUID types.UID, template map[string]any, annotations map[string]string) ([]byte, error) {
	ops := make([]map[string]any, 0, 4)
	ops = append(ops, map[string]any{"op": "replace", "path": "/metadata/resourceVersion", "value": resourceVersion})
	if pinUID != "" {
		ops = append(ops, map[string]any{"op": "test", "path": "/metadata/uid", "value": string(pinUID)})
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

type deploymentRollbackPlan struct {
	targetRS            *unstructured.Unstructured
	liveTemplate        map[string]any
	targetTemplate      map[string]any
	restoredAnnotations map[string]string
}

func (m *WorkloadManager) prepareDeploymentRollbackCore(ctx context.Context, deployment *unstructured.Unstructured, revision int64) (*deploymentRollbackPlan, error) {
	namespace, name := deployment.GetNamespace(), deployment.GetName()
	if paused, _, _ := unstructured.NestedBool(deployment.Object, "spec", "paused"); paused {
		return nil, fmt.Errorf("Deployment %s/%s: %w", namespace, name, ErrWorkloadPaused)
	}

	rsList, err := m.listDeploymentReplicaSets(ctx, namespace)
	if err != nil {
		return nil, err
	}

	targetRS := selectDeploymentRevisionReplicaSet(rsList, deployment.GetUID(), revision)
	if targetRS == nil {
		return nil, fmt.Errorf("%w: revision %d of Deployment %s/%s", ErrRollbackRevisionNotFound, revision, namespace, name)
	}

	targetTemplate, err := extractDeploymentRollbackTemplate(targetRS, revision)
	if err != nil {
		return nil, err
	}

	liveTemplate, _, _ := unstructured.NestedMap(deployment.Object, "spec", "template")
	if same, err := podTemplatesEqual(liveTemplate, targetTemplate, true); err != nil {
		return nil, fmt.Errorf("failed to compare revision %d with the current template: %w", revision, err)
	} else if same {
		return nil, fmt.Errorf("revision %d of Deployment %s/%s: %w", revision, namespace, name, rollouts.ErrTemplateUnchanged)
	}

	return &deploymentRollbackPlan{
		targetRS:            targetRS,
		liveTemplate:        liveTemplate,
		targetTemplate:      targetTemplate,
		restoredAnnotations: mergeDeploymentRollbackAnnotations(deployment, targetRS),
	}, nil
}

func (m *WorkloadManager) applyDeploymentRollbackPatch(
	ctx context.Context,
	namespace, name, resourceVersion string,
	pinUID types.UID,
	template map[string]any,
	annotations map[string]string,
) (*unstructured.Unstructured, error) {
	deployGVR, err := m.requireWorkloadGVR("deployments")
	if err != nil {
		return nil, err
	}
	patch, err := buildDeploymentRollbackPatch(resourceVersion, pinUID, template, annotations)
	if err != nil {
		return nil, err
	}
	updated, err := m.dynClient.Resource(deployGVR).Namespace(namespace).Patch(ctx, name, types.JSONPatchType, patch, metav1.PatchOptions{})
	if err != nil {
		if pinUID != "" && (apierrors.IsConflict(err) || workloadrestart.IsImmutableUID(err) || isUIDTestFailure(err)) {
			return nil, fmt.Errorf("Deployment %s/%s changed: %w: %w", namespace, name, ErrDeploymentRollbackChanged, err)
		}
		return nil, rollbackPatchError("Deployment", namespace, name, err)
	}
	return updated, nil
}

func canonicalPodTemplateDigest(template map[string]any) (string, error) {
	typed, err := normalizePodTemplate(template, true)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(typed)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

type deploymentRollbackDigestEnvelope struct {
	Namespace              string            `json:"namespace"`
	Name                   string            `json:"name"`
	UID                    types.UID         `json:"uid"`
	LiveTemplateDigest     string            `json:"liveTemplateDigest"`
	LiveNonKeptAnnotations map[string]string `json:"liveNonKeptAnnotations"`
	RevisionNumber         int64             `json:"revisionNumber"`
	ReplicaSetName         string            `json:"replicaSetName"`
	ReplicaSetUID          types.UID         `json:"replicaSetUID"`
	TargetTemplateDigest   string            `json:"targetTemplateDigest"`
	RestoredTargetNonKept  map[string]string `json:"restoredTargetNonKept"`
}

func deploymentRollbackDigest(deployment, targetRS *unstructured.Unstructured, revision int64, liveTemplate, targetTemplate map[string]any) (templateDigest, digest string, err error) {
	liveDigest, err := canonicalPodTemplateDigest(liveTemplate)
	if err != nil {
		return "", "", fmt.Errorf("hash live pod template: %w", err)
	}
	templateDigest, err = canonicalPodTemplateDigest(targetTemplate)
	if err != nil {
		return "", "", fmt.Errorf("hash target pod template: %w", err)
	}
	material, err := json.Marshal(deploymentRollbackDigestEnvelope{
		Namespace:              deployment.GetNamespace(),
		Name:                   deployment.GetName(),
		UID:                    deployment.GetUID(),
		LiveTemplateDigest:     liveDigest,
		LiveNonKeptAnnotations: nonKeptDeploymentAnnotations(deployment.GetAnnotations()),
		RevisionNumber:         revision,
		ReplicaSetName:         targetRS.GetName(),
		ReplicaSetUID:          targetRS.GetUID(),
		TargetTemplateDigest:   templateDigest,
		RestoredTargetNonKept:  nonKeptDeploymentAnnotations(targetRS.GetAnnotations()),
	})
	if err != nil {
		return "", "", fmt.Errorf("marshal deployment rollback digest: %w", err)
	}
	sum := sha256.Sum256(material)
	return templateDigest, hex.EncodeToString(sum[:]), nil
}

func checkDeploymentRollbackPreconditions(deployment *unstructured.Unstructured) error {
	if deployment == nil {
		return fmt.Errorf("deployment is required")
	}
	namespace, name := deployment.GetNamespace(), deployment.GetName()
	if namespace == "" || name == "" {
		return fmt.Errorf("deployment namespace and name are required")
	}
	if !deployment.GetDeletionTimestamp().IsZero() {
		return fmt.Errorf("Deployment %s/%s: %w", namespace, name, ErrWorkloadTerminating)
	}
	if deployment.GetUID() == "" {
		return fmt.Errorf("Deployment %s/%s has no metadata.uid", namespace, name)
	}
	if paused, _, _ := unstructured.NestedBool(deployment.Object, "spec", "paused"); paused {
		return fmt.Errorf("Deployment %s/%s: %w", namespace, name, ErrWorkloadPaused)
	}
	return nil
}

// PrepareDeploymentRollback resolves the owned ReplicaSet for the explicit
// revision against the caller's Deployment snapshot, pinning both and computing
// a bounded, redacted diff.
func (m *WorkloadManager) PrepareDeploymentRollback(ctx context.Context, deployment *unstructured.Unstructured, revision int64) (*PreparedDeploymentRollback, error) {
	if revision < 1 {
		return nil, fmt.Errorf("%w: got %d", ErrInvalidRollbackRevision, revision)
	}
	if err := checkDeploymentRollbackPreconditions(deployment); err != nil {
		return nil, err
	}
	plan, err := m.prepareDeploymentRollbackCore(ctx, deployment, revision)
	if err != nil {
		return nil, err
	}
	namespace, name := deployment.GetNamespace(), deployment.GetName()
	if plan.targetRS.GetUID() == "" {
		return nil, fmt.Errorf("ReplicaSet %s/%s for revision %d has no metadata.uid", namespace, plan.targetRS.GetName(), revision)
	}

	templateDigest, digest, err := deploymentRollbackDigest(deployment, plan.targetRS, revision, plan.liveTemplate, plan.targetTemplate)
	if err != nil {
		return nil, err
	}

	return &PreparedDeploymentRollback{
		Target: DeploymentRollbackTarget{
			Namespace:       namespace,
			Name:            name,
			UID:             deployment.GetUID(),
			ResourceVersion: deployment.GetResourceVersion(),
		},
		Revision: DeploymentRollbackRevisionRef{
			Number:         revision,
			ReplicaSetName: plan.targetRS.GetName(),
			ReplicaSetUID:  plan.targetRS.GetUID(),
			TemplateDigest: templateDigest,
		},
		Diff: summarizeDeploymentRollbackDiff(
			plan.liveTemplate,
			plan.targetTemplate,
			nonKeptDeploymentAnnotations(deployment.GetAnnotations()),
			nonKeptDeploymentAnnotations(plan.targetRS.GetAnnotations()),
		),
		Digest:              digest,
		targetTemplate:      plan.targetTemplate,
		restoredAnnotations: plan.restoredAnnotations,
	}, nil
}

func validatePreparedDeploymentRollback(prepared *PreparedDeploymentRollback) error {
	if prepared == nil || prepared.Target.Namespace == "" || prepared.Target.Name == "" || prepared.Target.UID == "" ||
		prepared.Revision.Number < 1 || prepared.Revision.ReplicaSetName == "" || prepared.Revision.ReplicaSetUID == "" ||
		prepared.Revision.TemplateDigest == "" || prepared.Digest == "" || prepared.targetTemplate == nil {
		return fmt.Errorf("prepared deployment rollback identity, revision, digest, and target template are required")
	}
	actualTemplateDigest, err := canonicalPodTemplateDigest(prepared.targetTemplate)
	if err != nil || actualTemplateDigest != prepared.Revision.TemplateDigest {
		return fmt.Errorf("prepared target template does not match revision template digest")
	}
	return nil
}

// ApplyPreparedDeploymentRollback re-verifies the live Deployment and pinned
// owned ReplicaSet, dispatches one conditional JSON Patch bound to UID and
// resourceVersion without retrying, and classifies the persisted outcome.
// A Kubernetes conflict requires a fresh review; a lost response never triggers
// another mutation.
func (m *WorkloadManager) ApplyPreparedDeploymentRollback(ctx context.Context, prepared *PreparedDeploymentRollback, expectedResourceVersion string) (*DeploymentRollbackResult, error) {
	if err := validatePreparedDeploymentRollback(prepared); err != nil {
		return nil, err
	}
	deployGVR, err := m.requireWorkloadGVR("deployments")
	if err != nil {
		return nil, err
	}

	namespace, name := prepared.Target.Namespace, prepared.Target.Name
	deploys := m.dynClient.Resource(deployGVR).Namespace(namespace)

	live, err := deploys.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to get deployment: %w", err)
	}
	if live.GetUID() != prepared.Target.UID {
		return nil, fmt.Errorf("Deployment %s/%s UID changed: %w", namespace, name, ErrDeploymentRollbackChanged)
	}
	if err := checkDeploymentRollbackPreconditions(live); err != nil {
		return nil, err
	}
	if expectedResourceVersion != "" && live.GetResourceVersion() != expectedResourceVersion {
		return nil, fmt.Errorf("Deployment %s/%s resourceVersion changed: %w", namespace, name, ErrDeploymentRollbackChanged)
	}

	rsList, err := m.listDeploymentReplicaSets(ctx, namespace)
	if err != nil {
		return nil, err
	}
	targetRS := selectDeploymentRevisionReplicaSet(rsList, live.GetUID(), prepared.Revision.Number)
	if targetRS == nil || targetRS.GetUID() != prepared.Revision.ReplicaSetUID || targetRS.GetName() != prepared.Revision.ReplicaSetName {
		return nil, fmt.Errorf("revision %d ReplicaSet changed or missing: %w", prepared.Revision.Number, ErrRollbackRevisionChanged)
	}

	liveTargetTemplate, err := extractDeploymentRollbackTemplate(targetRS, prepared.Revision.Number)
	if err != nil {
		return nil, err
	}
	liveTemplate, _, _ := unstructured.NestedMap(live.Object, "spec", "template")
	liveTargetDigest, liveDigest, err := deploymentRollbackDigest(live, targetRS, prepared.Revision.Number, liveTemplate, liveTargetTemplate)
	if err != nil {
		return nil, err
	}
	if liveDigest != prepared.Digest {
		if liveTargetDigest != prepared.Revision.TemplateDigest ||
			!maps.Equal(nonKeptDeploymentAnnotations(targetRS.GetAnnotations()), nonKeptDeploymentAnnotations(prepared.restoredAnnotations)) {
			return nil, fmt.Errorf("revision %d contents changed: %w", prepared.Revision.Number, ErrRollbackRevisionChanged)
		}
		return nil, fmt.Errorf("Deployment %s/%s changed after review: %w", namespace, name, ErrDeploymentRollbackChanged)
	}

	restoredAnnotations := mergeDeploymentRollbackAnnotations(live, targetRS)
	updated, err := m.applyDeploymentRollbackPatch(ctx, namespace, name, live.GetResourceVersion(), prepared.Target.UID, prepared.targetTemplate, restoredAnnotations)
	if err != nil {
		return nil, err
	}

	return classifyRollbackAdmission(prepared, liveTemplate, updated)
}

func isUIDTestFailure(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "/metadata/uid") && (strings.Contains(msg, "test") || strings.Contains(msg, "does not match"))
}

func classifyRollbackAdmission(prepared *PreparedDeploymentRollback, liveTemplate map[string]any, updated *unstructured.Unstructured) (*DeploymentRollbackResult, error) {
	result := &DeploymentRollbackResult{
		Target:   prepared.Target,
		Revision: prepared.Revision,
	}
	if updated == nil || updated.GetUID() != prepared.Target.UID || updated.GetNamespace() != prepared.Target.Namespace || updated.GetName() != prepared.Target.Name {
		result.AdmissionOutcome = RollbackAdmissionNotStored
		return result, fmt.Errorf("deployment rollback returned unexpected target object: %w", ErrRollbackNotStored)
	}

	result.PersistedResourceVersion = updated.GetResourceVersion()
	result.PersistedGeneration = updated.GetGeneration()

	storedTemplate, _, _ := unstructured.NestedMap(updated.Object, "spec", "template")
	storedMatchesRequested, err := podTemplatesEqual(storedTemplate, prepared.targetTemplate, true)
	if err != nil {
		return result, fmt.Errorf("compare persisted template with requested rollback: %w", err)
	}
	storedStillLive, err := podTemplatesEqual(storedTemplate, liveTemplate, true)
	if err != nil {
		return result, fmt.Errorf("compare persisted template with prior template: %w", err)
	}

	expectedNonKept := nonKeptDeploymentAnnotations(prepared.restoredAnnotations)
	storedNonKept := nonKeptDeploymentAnnotations(updated.GetAnnotations())

	if storedStillLive && !storedMatchesRequested {
		result.AdmissionOutcome = RollbackAdmissionNotStored
		diff := summarizeDeploymentRollbackDiff(prepared.targetTemplate, storedTemplate, expectedNonKept, storedNonKept)
		result.AdmissionDiff = &diff
		return result, ErrRollbackNotStored
	}
	if storedMatchesRequested && maps.Equal(expectedNonKept, storedNonKept) {
		result.AdmissionOutcome = RollbackAdmissionExact
		return result, nil
	}

	result.AdmissionOutcome = RollbackAdmissionMutated
	diff := summarizeDeploymentRollbackDiff(prepared.targetTemplate, storedTemplate, expectedNonKept, storedNonKept)
	result.AdmissionDiff = &diff
	return result, nil
}

func summarizeDeploymentRollbackDiff(beforeMap, afterMap map[string]any, beforeAnn, afterAnn map[string]string) DeploymentRollbackDiff {
	var diff DeploymentRollbackDiff
	var sections []string

	if keys := changedMapKeys(beforeAnn, afterAnn); len(keys) > 0 {
		diff.ChangedAnnotationKeys = capSlice(keys, maxRollbackDiffItems)
		sections = append(sections, "annotations")
	}

	before, errBefore := normalizePodTemplate(beforeMap, true)
	after, errAfter := normalizePodTemplate(afterMap, true)
	if errBefore != nil || errAfter != nil {
		diff.ChangedSections = capSlice(append(sections, "template"), maxRollbackDiffItems)
		return diff
	}

	addIf := func(cond bool, section string) {
		if cond {
			sections = append(sections, section)
		}
	}
	addIf(!maps.Equal(before.Labels, after.Labels), "podLabels")
	addIf(!maps.Equal(before.Annotations, after.Annotations), "podAnnotations")
	addIf(!apiequality.Semantic.DeepEqual(before.Spec.Containers, after.Spec.Containers), "containers")
	addIf(!apiequality.Semantic.DeepEqual(before.Spec.InitContainers, after.Spec.InitContainers), "initContainers")
	addIf(!apiequality.Semantic.DeepEqual(before.Spec.Volumes, after.Spec.Volumes), "volumes")
	addIf(before.Spec.ServiceAccountName != after.Spec.ServiceAccountName ||
		!apiequality.Semantic.DeepEqual(before.Spec.AutomountServiceAccountToken, after.Spec.AutomountServiceAccountToken), "serviceAccount")
	addIf(!apiequality.Semantic.DeepEqual(before.Spec.SecurityContext, after.Spec.SecurityContext), "securityContext")
	addIf(!apiequality.Semantic.DeepEqual(before.Spec.NodeSelector, after.Spec.NodeSelector) ||
		!apiequality.Semantic.DeepEqual(before.Spec.Affinity, after.Spec.Affinity) ||
		!apiequality.Semantic.DeepEqual(before.Spec.Tolerations, after.Spec.Tolerations) ||
		!apiequality.Semantic.DeepEqual(before.Spec.TopologySpreadConstraints, after.Spec.TopologySpreadConstraints) ||
		before.Spec.PriorityClassName != after.Spec.PriorityClassName, "scheduling")
	addIf(len(sections) == 0 && !apiequality.Semantic.DeepEqual(before, after), "podSpec")

	sort.Strings(sections)
	diff.ChangedSections = capSlice(sections, maxRollbackDiffItems)
	diff.ImageChanges = capSlice(diffContainerImages(before.Spec, after.Spec), maxRollbackDiffItems)
	return diff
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
