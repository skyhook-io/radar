package k8score

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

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
	// RollbackAdmissionExact means the persisted Deployment template and
	// restored annotations match the reviewed target exactly.
	RollbackAdmissionExact RollbackAdmissionOutcome = "exact"
	// RollbackAdmissionMutated means Kubernetes persisted a template change,
	// but admission modified the template or restored annotations relative to
	// the reviewed target.
	RollbackAdmissionMutated RollbackAdmissionOutcome = "mutated"
	// RollbackAdmissionNotStored means admission reverted the template so the
	// persisted Deployment still matches the pre-rollback template.
	RollbackAdmissionNotStored RollbackAdmissionOutcome = "not_stored"
)

// DeploymentRollbackTarget pins the reviewed Deployment identity.
type DeploymentRollbackTarget struct {
	Namespace       string    `json:"namespace"`
	Name            string    `json:"name"`
	UID             types.UID `json:"uid"`
	ResourceVersion string    `json:"resourceVersion"`
	Generation      int64     `json:"generation,omitempty"`
	CurrentRevision int64     `json:"currentRevision,omitempty"`
}

// DeploymentRollbackRevisionRef pins the exact owned ReplicaSet and template
// digest selected for rollback.
type DeploymentRollbackRevisionRef struct {
	Number                    int64     `json:"number"`
	ReplicaSetName            string    `json:"replicaSetName"`
	ReplicaSetUID             types.UID `json:"replicaSetUID"`
	ReplicaSetResourceVersion string    `json:"replicaSetResourceVersion,omitempty"`
	PodHash                   string    `json:"podHash,omitempty"`
	CreatedAt                 time.Time `json:"createdAt,omitempty"`
	ChangeCause               string    `json:"changeCause,omitempty"`
	TemplateDigest            string    `json:"templateDigest"`
}

// DeploymentRollbackContainerChange describes one redacted container change.
type DeploymentRollbackContainerChange struct {
	Type        string `json:"type"`
	Name        string `json:"name"`
	Change      string `json:"change"` // "added", "removed", "updated"
	BeforeImage string `json:"beforeImage,omitempty"`
	AfterImage  string `json:"afterImage,omitempty"`
}

// DeploymentRollbackDiff holds redacted, operator-facing rollback changes
// without exposing raw Pod templates or secret/env values.
type DeploymentRollbackDiff struct {
	ContainerChanges   []DeploymentRollbackContainerChange `json:"containerChanges,omitempty"`
	ChangedSections    []string                            `json:"changedSections,omitempty"`
	EnvKeysAdded       []string                            `json:"envKeysAdded,omitempty"`
	EnvKeysRemoved     []string                            `json:"envKeysRemoved,omitempty"`
	EnvKeysChanged     []string                            `json:"envKeysChanged,omitempty"`
	VolumesAdded       []string                            `json:"volumesAdded,omitempty"`
	VolumesRemoved     []string                            `json:"volumesRemoved,omitempty"`
	VolumesChanged     []string                            `json:"volumesChanged,omitempty"`
	AnnotationsAdded   []string                            `json:"annotationsAdded,omitempty"`
	AnnotationsRemoved []string                            `json:"annotationsRemoved,omitempty"`
	AnnotationsChanged []string                            `json:"annotationsChanged,omitempty"`
}

// DeploymentRollbackSummary is the safe UI summary for a Deployment rollback.
type DeploymentRollbackSummary struct {
	FromRevision     int64                  `json:"fromRevision,omitempty"`
	ToRevision       int64                  `json:"toRevision"`
	TargetReplicaSet string                 `json:"targetReplicaSet"`
	TargetPodHash    string                 `json:"targetPodHash,omitempty"`
	ChangeCause      string                 `json:"changeCause,omitempty"`
	Diff             DeploymentRollbackDiff `json:"diff"`
}

// PreparedDeploymentRollback pins both the live Deployment and the exact owned
// ReplicaSet revision used for preview. Raw template and annotation maps are
// excluded from JSON serialization so raw templates never cross an API contract.
type PreparedDeploymentRollback struct {
	Target              DeploymentRollbackTarget      `json:"target"`
	Revision            DeploymentRollbackRevisionRef `json:"revision"`
	Summary             DeploymentRollbackSummary     `json:"summary"`
	Digest              string                        `json:"digest"`
	DigestMaterial      []byte                        `json:"-"`
	TargetTemplate      map[string]any                `json:"-"`
	RestoredAnnotations map[string]string             `json:"-"`
}

// DeploymentRollbackDispatchOptions controls version preconditions and dry-run.
type DeploymentRollbackDispatchOptions struct {
	// ExpectedResourceVersion optionally requires an exact Deployment
	// resourceVersion. When empty, status-only resourceVersion churn is
	// re-checked and retried (bounded) while any UID, live-template, pause,
	// terminating, or target-revision change is refused.
	ExpectedResourceVersion string
	// DryRun sends the conditional JSON patch with server dry-run.
	DryRun bool
}

// DeploymentRollbackResult reports the persisted outcome of a reviewed rollback.
type DeploymentRollbackResult struct {
	Target                   DeploymentRollbackTarget      `json:"target"`
	Revision                 DeploymentRollbackRevisionRef `json:"revision"`
	Summary                  DeploymentRollbackSummary     `json:"summary"`
	PersistedResourceVersion string                        `json:"persistedResourceVersion,omitempty"`
	PersistedGeneration      int64                         `json:"persistedGeneration,omitempty"`
	Changed                  bool                          `json:"changed"`
	StoredMatchesRequested   bool                          `json:"storedMatchesRequested"`
	AdmissionOutcome         RollbackAdmissionOutcome      `json:"admissionOutcome"`
	AdmissionDiff            *DeploymentRollbackDiff       `json:"admissionDiff,omitempty"`
}

// selectDeploymentRevisionReplicaSet finds the ReplicaSet owned by deploymentUID
// matching revision.
func selectDeploymentRevisionReplicaSet(rsList []unstructured.Unstructured, deploymentUID types.UID, revision int64) *unstructured.Unstructured {
	for i := range rsList {
		rs := &rsList[i]
		if !ownedBy(rs, deploymentUID) {
			continue
		}
		revNum, err := strconv.ParseInt(rs.GetAnnotations()["deployment.kubernetes.io/revision"], 10, 64)
		if err == nil && revNum == revision {
			return rs
		}
	}
	return nil
}

// extractDeploymentRollbackTemplate copies targetRS's spec.template and strips
// the controller-managed pod-template-hash label.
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

// mergeDeploymentRollbackAnnotations preserves Deployment controller bookkeeping
// annotations from live and restores every other annotation from targetRS.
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

func canonicalPodTemplateDigest(template map[string]any) (string, error) {
	var typed corev1.PodTemplateSpec
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(template, &typed); err != nil {
		return "", err
	}
	if len(typed.Labels) > 0 {
		delete(typed.Labels, appsv1.DefaultDeploymentUniqueLabelKey)
		if len(typed.Labels) == 0 {
			typed.Labels = nil
		}
	}
	b, err := json.Marshal(typed)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

type deploymentRollbackDigestEnvelope struct {
	Namespace               string            `json:"namespace"`
	Name                    string            `json:"name"`
	UID                     types.UID         `json:"uid"`
	LiveTemplateDigest      string            `json:"liveTemplateDigest"`
	LiveNonKeptAnnotations  map[string]string `json:"liveNonKeptAnnotations"`
	RevisionNumber          int64             `json:"revisionNumber"`
	ReplicaSetName          string            `json:"replicaSetName"`
	ReplicaSetUID           types.UID         `json:"replicaSetUID"`
	TargetTemplateDigest    string            `json:"targetTemplateDigest"`
	RestoredTargetNonKept   map[string]string `json:"restoredTargetNonKept"`
}

func deploymentRollbackDigest(
	deployment, targetRS *unstructured.Unstructured,
	revision int64,
	liveTemplate, targetTemplate map[string]any,
) (templateDigest string, material []byte, digest string, err error) {
	liveDigest, err := canonicalPodTemplateDigest(liveTemplate)
	if err != nil {
		return "", nil, "", fmt.Errorf("hash live pod template: %w", err)
	}
	templateDigest, err = canonicalPodTemplateDigest(targetTemplate)
	if err != nil {
		return "", nil, "", fmt.Errorf("hash target pod template: %w", err)
	}
	material, err = json.Marshal(deploymentRollbackDigestEnvelope{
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
		return "", nil, "", fmt.Errorf("marshal deployment rollback digest material: %w", err)
	}
	sum := sha256.Sum256(material)
	return templateDigest, material, hex.EncodeToString(sum[:]), nil
}

func buildPreparedDeploymentRollback(deployment, targetRS *unstructured.Unstructured, revision int64) (*PreparedDeploymentRollback, error) {
	if deployment == nil {
		return nil, fmt.Errorf("deployment is required")
	}
	if revision < 1 {
		return nil, fmt.Errorf("%w: got %d", ErrInvalidRollbackRevision, revision)
	}
	namespace, name := deployment.GetNamespace(), deployment.GetName()
	if !deployment.GetDeletionTimestamp().IsZero() {
		return nil, fmt.Errorf("Deployment %s/%s: %w", namespace, name, ErrWorkloadTerminating)
	}
	if deployment.GetUID() == "" {
		return nil, fmt.Errorf("Deployment %s/%s has no metadata.uid", namespace, name)
	}
	if paused, _, _ := unstructured.NestedBool(deployment.Object, "spec", "paused"); paused {
		return nil, fmt.Errorf("Deployment %s/%s: %w", namespace, name, ErrWorkloadPaused)
	}
	if targetRS == nil {
		return nil, fmt.Errorf("%w: revision %d of Deployment %s/%s", ErrRollbackRevisionNotFound, revision, namespace, name)
	}
	if targetRS.GetUID() == "" {
		return nil, fmt.Errorf("ReplicaSet %s/%s for revision %d has no metadata.uid", namespace, targetRS.GetName(), revision)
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

	restoredAnnotations := mergeDeploymentRollbackAnnotations(deployment, targetRS)
	templateDigest, material, digest, err := deploymentRollbackDigest(deployment, targetRS, revision, liveTemplate, targetTemplate)
	if err != nil {
		return nil, err
	}

	currentRev, _ := strconv.ParseInt(deployment.GetAnnotations()["deployment.kubernetes.io/revision"], 10, 64)
	diff := summarizeDeploymentRollbackDiff(
		liveTemplate,
		targetTemplate,
		nonKeptDeploymentAnnotations(deployment.GetAnnotations()),
		nonKeptDeploymentAnnotations(targetRS.GetAnnotations()),
	)

	target := DeploymentRollbackTarget{
		Namespace:       namespace,
		Name:            name,
		UID:             deployment.GetUID(),
		ResourceVersion: deployment.GetResourceVersion(),
		Generation:      deployment.GetGeneration(),
		CurrentRevision: currentRev,
	}
	revRef := DeploymentRollbackRevisionRef{
		Number:                    revision,
		ReplicaSetName:            targetRS.GetName(),
		ReplicaSetUID:             targetRS.GetUID(),
		ReplicaSetResourceVersion: targetRS.GetResourceVersion(),
		PodHash:                   targetRS.GetLabels()[appsv1.DefaultDeploymentUniqueLabelKey],
		CreatedAt:                 targetRS.GetCreationTimestamp().Time,
		ChangeCause:               targetRS.GetAnnotations()["kubernetes.io/change-cause"],
		TemplateDigest:            templateDigest,
	}
	summary := DeploymentRollbackSummary{
		FromRevision:     currentRev,
		ToRevision:       revision,
		TargetReplicaSet: revRef.ReplicaSetName,
		TargetPodHash:    revRef.PodHash,
		ChangeCause:      revRef.ChangeCause,
		Diff:             diff,
	}

	return &PreparedDeploymentRollback{
		Target:              target,
		Revision:            revRef,
		Summary:             summary,
		Digest:              digest,
		DigestMaterial:      material,
		TargetTemplate:      targetTemplate,
		RestoredAnnotations: restoredAnnotations,
	}, nil
}

// PrepareDeploymentRollback reads the live Deployment and its owned ReplicaSet
// for the explicit revision, pinning both and computing redacted summary and
// digest material for review.
func (m *WorkloadManager) PrepareDeploymentRollback(ctx context.Context, namespace, name string, revision int64) (*PreparedDeploymentRollback, error) {
	if revision < 1 {
		return nil, fmt.Errorf("%w: got %d", ErrInvalidRollbackRevision, revision)
	}
	if m.dynClient == nil {
		return nil, fmt.Errorf("dynamic client not initialized")
	}
	deployGVR, ok, err := m.workloadGVR("deployments")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("deployments resource not found")
	}
	deployment, err := m.dynClient.Resource(deployGVR).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to get deployment: %w", err)
	}
	rsList, err := m.listDeploymentReplicaSets(ctx, namespace)
	if err != nil {
		return nil, err
	}
	targetRS := selectDeploymentRevisionReplicaSet(rsList, deployment.GetUID(), revision)
	return buildPreparedDeploymentRollback(deployment, targetRS, revision)
}

func validatePreparedDeploymentRollback(prepared *PreparedDeploymentRollback) error {
	if prepared == nil {
		return fmt.Errorf("prepared deployment rollback is required")
	}
	if prepared.Target.Namespace == "" || prepared.Target.Name == "" || prepared.Target.UID == "" {
		return fmt.Errorf("prepared deployment target identity (namespace, name, uid) is required")
	}
	if prepared.Revision.Number < 1 || prepared.Revision.ReplicaSetName == "" || prepared.Revision.ReplicaSetUID == "" || prepared.Revision.TemplateDigest == "" {
		return fmt.Errorf("prepared rollback revision identity and template digest are required")
	}
	if prepared.Digest == "" || prepared.TargetTemplate == nil {
		return fmt.Errorf("prepared rollback digest and target template are required")
	}
	actualTemplateDigest, err := canonicalPodTemplateDigest(prepared.TargetTemplate)
	if err != nil {
		return fmt.Errorf("invalid prepared target template: %w", err)
	}
	if actualTemplateDigest != prepared.Revision.TemplateDigest {
		return fmt.Errorf("prepared target template does not match revision template digest")
	}
	return nil
}

// ApplyPreparedDeploymentRollback re-verifies the live Deployment and pinned
// owned ReplicaSet, applies a conditional JSON Patch bound to UID and
// resourceVersion, and classifies the persisted admission outcome.
func (m *WorkloadManager) ApplyPreparedDeploymentRollback(ctx context.Context, prepared *PreparedDeploymentRollback, opts DeploymentRollbackDispatchOptions) (*DeploymentRollbackResult, error) {
	if err := validatePreparedDeploymentRollback(prepared); err != nil {
		return nil, err
	}
	if m.dynClient == nil {
		return nil, fmt.Errorf("dynamic client not initialized")
	}
	deployGVR, ok, err := m.workloadGVR("deployments")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("deployments resource not found")
	}

	namespace, name := prepared.Target.Namespace, prepared.Target.Name
	deploys := m.dynClient.Resource(deployGVR).Namespace(namespace)

	maxAttempts := 4
	if opts.ExpectedResourceVersion != "" || opts.DryRun {
		maxAttempts = 1
	}

	for attempt := 1; ; attempt++ {
		live, err := deploys.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("failed to get deployment: %w", err)
		}
		if live.GetUID() != prepared.Target.UID {
			return nil, fmt.Errorf("Deployment %s/%s UID changed: %w", namespace, name, ErrDeploymentRollbackChanged)
		}
		if !live.GetDeletionTimestamp().IsZero() {
			return nil, fmt.Errorf("Deployment %s/%s: %w", namespace, name, ErrWorkloadTerminating)
		}
		if paused, _, _ := unstructured.NestedBool(live.Object, "spec", "paused"); paused {
			return nil, fmt.Errorf("Deployment %s/%s: %w", namespace, name, ErrWorkloadPaused)
		}
		if opts.ExpectedResourceVersion != "" && live.GetResourceVersion() != opts.ExpectedResourceVersion {
			return nil, fmt.Errorf("Deployment %s/%s resourceVersion changed: %w", namespace, name, ErrDeploymentRollbackChanged)
		}

		rsList, err := m.listDeploymentReplicaSets(ctx, namespace)
		if err != nil {
			return nil, err
		}
		targetRS := selectDeploymentRevisionReplicaSet(rsList, live.GetUID(), prepared.Revision.Number)
		if targetRS == nil {
			return nil, fmt.Errorf("revision %d of Deployment %s/%s is no longer present: %w", prepared.Revision.Number, namespace, name, ErrRollbackRevisionChanged)
		}
		if targetRS.GetUID() != prepared.Revision.ReplicaSetUID || targetRS.GetName() != prepared.Revision.ReplicaSetName {
			return nil, fmt.Errorf("revision %d ReplicaSet was replaced: %w", prepared.Revision.Number, ErrRollbackRevisionChanged)
		}

		liveTargetTemplate, err := extractDeploymentRollbackTemplate(targetRS, prepared.Revision.Number)
		if err != nil {
			return nil, err
		}
		liveTargetDigest, err := canonicalPodTemplateDigest(liveTargetTemplate)
		if err != nil {
			return nil, fmt.Errorf("hash live revision template: %w", err)
		}
		if liveTargetDigest != prepared.Revision.TemplateDigest {
			return nil, fmt.Errorf("revision %d template contents changed: %w", prepared.Revision.Number, ErrRollbackRevisionChanged)
		}

		rebuilt, err := buildPreparedDeploymentRollback(live, targetRS, prepared.Revision.Number)
		if err != nil {
			return nil, err
		}
		if rebuilt.Digest != prepared.Digest {
			if !mapsEqual(nonKeptDeploymentAnnotations(targetRS.GetAnnotations()), nonKeptDeploymentAnnotations(prepared.RestoredAnnotations)) {
				return nil, fmt.Errorf("revision %d annotations changed: %w", prepared.Revision.Number, ErrRollbackRevisionChanged)
			}
			return nil, fmt.Errorf("Deployment %s/%s changed after review: %w", namespace, name, ErrDeploymentRollbackChanged)
		}

		liveVersion := live.GetResourceVersion()
		patch, err := buildDeploymentRollbackPatch(liveVersion, prepared.Target.UID, prepared.TargetTemplate, rebuilt.RestoredAnnotations)
		if err != nil {
			return nil, err
		}

		patchOpts := metav1.PatchOptions{}
		if opts.DryRun {
			patchOpts.DryRun = []string{metav1.DryRunAll}
		}
		updated, err := deploys.Patch(ctx, name, types.JSONPatchType, patch, patchOpts)
		if apierrors.IsConflict(err) {
			latest, readErr := deploys.Get(ctx, name, metav1.GetOptions{})
			if readErr != nil {
				return nil, fmt.Errorf("failed to re-read deployment after conflict: %w", readErr)
			}
			if latest.GetUID() != prepared.Target.UID {
				return nil, fmt.Errorf("Deployment %s/%s UID changed: %w", namespace, name, ErrDeploymentRollbackChanged)
			}
			if latest.GetResourceVersion() == liveVersion {
				return nil, rollbackPatchError("Deployment", namespace, name, err)
			}
			if opts.ExpectedResourceVersion != "" || opts.DryRun || attempt == maxAttempts {
				return nil, fmt.Errorf("Deployment %s/%s resourceVersion changed: %w", namespace, name, ErrDeploymentRollbackChanged)
			}
			continue
		}
		if err != nil {
			if workloadrestart.IsImmutableUID(err) || isUIDTestFailure(err) {
				return nil, fmt.Errorf("Deployment %s/%s UID changed: %w", namespace, name, ErrDeploymentRollbackChanged)
			}
			return nil, rollbackPatchError("Deployment", namespace, name, err)
		}

		liveTemplate, _, _ := unstructured.NestedMap(live.Object, "spec", "template")
		return classifyRollbackAdmission(prepared, liveTemplate, updated, opts.DryRun)
	}
}

func isUIDTestFailure(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "/metadata/uid") && (strings.Contains(msg, "test") || strings.Contains(msg, "does not match"))
}

func classifyRollbackAdmission(
	prepared *PreparedDeploymentRollback,
	liveTemplate map[string]any,
	updated *unstructured.Unstructured,
	dryRun bool,
) (*DeploymentRollbackResult, error) {
	result := &DeploymentRollbackResult{
		Target:   prepared.Target,
		Revision: prepared.Revision,
		Summary:  prepared.Summary,
	}
	if updated == nil {
		return result, fmt.Errorf("deployment rollback returned no object")
	}
	if !dryRun {
		result.PersistedResourceVersion = updated.GetResourceVersion()
		result.PersistedGeneration = updated.GetGeneration()
	}

	storedTemplate, _, _ := unstructured.NestedMap(updated.Object, "spec", "template")
	storedMatchesRequested, err := podTemplatesEqual(storedTemplate, prepared.TargetTemplate, true)
	if err != nil {
		return result, fmt.Errorf("compare persisted template with requested rollback: %w", err)
	}
	storedStillLive, err := podTemplatesEqual(storedTemplate, liveTemplate, true)
	if err != nil {
		return result, fmt.Errorf("compare persisted template with prior template: %w", err)
	}

	if storedStillLive && !storedMatchesRequested {
		result.Changed = false
		result.StoredMatchesRequested = false
		result.AdmissionOutcome = RollbackAdmissionNotStored
		diff := summarizeDeploymentRollbackDiff(
			prepared.TargetTemplate,
			storedTemplate,
			nonKeptDeploymentAnnotations(prepared.RestoredAnnotations),
			nonKeptDeploymentAnnotations(updated.GetAnnotations()),
		)
		result.AdmissionDiff = &diff
		return result, ErrRollbackNotStored
	}

	expectedNonKept := nonKeptDeploymentAnnotations(prepared.RestoredAnnotations)
	storedNonKept := nonKeptDeploymentAnnotations(updated.GetAnnotations())
	annotationsMatch := mapsEqual(expectedNonKept, storedNonKept)

	result.Changed = true
	if storedMatchesRequested && annotationsMatch {
		result.StoredMatchesRequested = true
		result.AdmissionOutcome = RollbackAdmissionExact
		return result, nil
	}

	result.StoredMatchesRequested = false
	result.AdmissionOutcome = RollbackAdmissionMutated
	diff := summarizeDeploymentRollbackDiff(prepared.TargetTemplate, storedTemplate, expectedNonKept, storedNonKept)
	result.AdmissionDiff = &diff
	return result, nil
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func summarizeDeploymentRollbackDiff(beforeMap, afterMap map[string]any, beforeAnn, afterAnn map[string]string) DeploymentRollbackDiff {
	var diff DeploymentRollbackDiff
	sections := map[string]bool{}

	annAdded, annRemoved, annChanged := diffStringMapKeys(beforeAnn, afterAnn)
	diff.AnnotationsAdded = annAdded
	diff.AnnotationsRemoved = annRemoved
	diff.AnnotationsChanged = annChanged
	if len(annAdded) > 0 || len(annRemoved) > 0 || len(annChanged) > 0 {
		sections["annotations"] = true
	}

	var before, after corev1.PodTemplateSpec
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(beforeMap, &before); err != nil {
		sections["template"] = true
		diff.ChangedSections = sortedTrueKeys(sections)
		return diff
	}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(afterMap, &after); err != nil {
		sections["template"] = true
		diff.ChangedSections = sortedTrueKeys(sections)
		return diff
	}
	delete(before.Labels, appsv1.DefaultDeploymentUniqueLabelKey)
	delete(after.Labels, appsv1.DefaultDeploymentUniqueLabelKey)

	if !mapsEqual(before.Labels, after.Labels) {
		sections["podLabels"] = true
	}
	if !mapsEqual(before.Annotations, after.Annotations) {
		sections["podAnnotations"] = true
	}

	containerChanges, envAdded, envRemoved, envChanged, containerSections := diffContainerSets(
		before.Spec.Containers, after.Spec.Containers, containerTypeRegular,
	)
	initChanges, initEnvAdded, initEnvRemoved, initEnvChanged, initSections := diffContainerSets(
		before.Spec.InitContainers, after.Spec.InitContainers, containerTypeInit,
	)
	diff.ContainerChanges = append(containerChanges, initChanges...)
	diff.EnvKeysAdded = append(envAdded, initEnvAdded...)
	diff.EnvKeysRemoved = append(envRemoved, initEnvRemoved...)
	diff.EnvKeysChanged = append(envChanged, initEnvChanged...)
	sort.Strings(diff.EnvKeysAdded)
	sort.Strings(diff.EnvKeysRemoved)
	sort.Strings(diff.EnvKeysChanged)
	for s := range containerSections {
		sections[s] = true
	}
	for s := range initSections {
		sections[s] = true
	}

	volAdded, volRemoved, volChanged := diffVolumes(before.Spec.Volumes, after.Spec.Volumes)
	diff.VolumesAdded = volAdded
	diff.VolumesRemoved = volRemoved
	diff.VolumesChanged = volChanged
	if len(volAdded) > 0 || len(volRemoved) > 0 || len(volChanged) > 0 {
		sections["volumes"] = true
	}

	if before.Spec.ServiceAccountName != after.Spec.ServiceAccountName ||
		!apiequality.Semantic.DeepEqual(before.Spec.AutomountServiceAccountToken, after.Spec.AutomountServiceAccountToken) {
		sections["serviceAccount"] = true
	}
	if !apiequality.Semantic.DeepEqual(before.Spec.SecurityContext, after.Spec.SecurityContext) {
		sections["securityContext"] = true
	}
	if !apiequality.Semantic.DeepEqual(before.Spec.NodeSelector, after.Spec.NodeSelector) ||
		!apiequality.Semantic.DeepEqual(before.Spec.Affinity, after.Spec.Affinity) ||
		!apiequality.Semantic.DeepEqual(before.Spec.Tolerations, after.Spec.Tolerations) ||
		!apiequality.Semantic.DeepEqual(before.Spec.TopologySpreadConstraints, after.Spec.TopologySpreadConstraints) ||
		before.Spec.PriorityClassName != after.Spec.PriorityClassName {
		sections["scheduling"] = true
	}
	if len(sections) == 0 && !apiequality.Semantic.DeepEqual(before, after) {
		sections["podSpec"] = true
	}

	diff.ChangedSections = sortedTrueKeys(sections)
	return diff
}

func diffContainerSets(before, after []corev1.Container, cType string) (
	changes []DeploymentRollbackContainerChange,
	envAdded, envRemoved, envChanged []string,
	sections map[string]bool,
) {
	sections = map[string]bool{}
	beforeByName := make(map[string]corev1.Container, len(before))
	for _, c := range before {
		beforeByName[c.Name] = c
	}
	afterByName := make(map[string]corev1.Container, len(after))
	for _, c := range after {
		afterByName[c.Name] = c
	}

	namesSet := make(map[string]struct{}, len(before)+len(after))
	for _, c := range before {
		namesSet[c.Name] = struct{}{}
	}
	for _, c := range after {
		namesSet[c.Name] = struct{}{}
	}
	names := make([]string, 0, len(namesSet))
	for n := range namesSet {
		names = append(names, n)
	}
	sort.Strings(names)

	sectionKey := "containers"
	if cType == containerTypeInit {
		sectionKey = "initContainers"
	}

	for _, name := range names {
		bc, inBefore := beforeByName[name]
		ac, inAfter := afterByName[name]
		switch {
		case !inBefore && inAfter:
			sections[sectionKey] = true
			changes = append(changes, DeploymentRollbackContainerChange{
				Type:       cType,
				Name:       name,
				Change:     "added",
				AfterImage: ac.Image,
			})
			for _, e := range ac.Env {
				envAdded = append(envAdded, name+":"+e.Name)
			}
			if len(ac.Env) > 0 {
				sections["env"] = true
			}
		case inBefore && !inAfter:
			sections[sectionKey] = true
			changes = append(changes, DeploymentRollbackContainerChange{
				Type:        cType,
				Name:        name,
				Change:      "removed",
				BeforeImage: bc.Image,
			})
			for _, e := range bc.Env {
				envRemoved = append(envRemoved, name+":"+e.Name)
			}
			if len(bc.Env) > 0 {
				sections["env"] = true
			}
		case !apiequality.Semantic.DeepEqual(bc, ac):
			sections[sectionKey] = true
			changes = append(changes, DeploymentRollbackContainerChange{
				Type:        cType,
				Name:        name,
				Change:      "updated",
				BeforeImage: bc.Image,
				AfterImage:  ac.Image,
			})
			ea, er, ec := diffEnvVars(name, bc.Env, ac.Env)
			envAdded = append(envAdded, ea...)
			envRemoved = append(envRemoved, er...)
			envChanged = append(envChanged, ec...)
			if len(ea) > 0 || len(er) > 0 || len(ec) > 0 || !apiequality.Semantic.DeepEqual(bc.EnvFrom, ac.EnvFrom) {
				sections["env"] = true
			}
			if !apiequality.Semantic.DeepEqual(bc.Resources, ac.Resources) {
				sections["resources"] = true
			}
			if !apiequality.Semantic.DeepEqual(bc.LivenessProbe, ac.LivenessProbe) ||
				!apiequality.Semantic.DeepEqual(bc.ReadinessProbe, ac.ReadinessProbe) ||
				!apiequality.Semantic.DeepEqual(bc.StartupProbe, ac.StartupProbe) {
				sections["probes"] = true
			}
			if !apiequality.Semantic.DeepEqual(bc.SecurityContext, ac.SecurityContext) {
				sections["securityContext"] = true
			}
			if !apiequality.Semantic.DeepEqual(bc.VolumeMounts, ac.VolumeMounts) {
				sections["volumes"] = true
			}
		}
	}
	return changes, envAdded, envRemoved, envChanged, sections
}

func diffEnvVars(container string, before, after []corev1.EnvVar) (added, removed, changed []string) {
	beforeMap := make(map[string]corev1.EnvVar, len(before))
	for _, e := range before {
		beforeMap[e.Name] = e
	}
	afterMap := make(map[string]corev1.EnvVar, len(after))
	for _, e := range after {
		afterMap[e.Name] = e
	}
	for k, ae := range afterMap {
		be, ok := beforeMap[k]
		if !ok {
			added = append(added, container+":"+k)
		} else if !apiequality.Semantic.DeepEqual(be, ae) {
			changed = append(changed, container+":"+k)
		}
	}
	for k := range beforeMap {
		if _, ok := afterMap[k]; !ok {
			removed = append(removed, container+":"+k)
		}
	}
	return added, removed, changed
}

func diffVolumes(before, after []corev1.Volume) (added, removed, changed []string) {
	beforeMap := make(map[string]corev1.Volume, len(before))
	for _, v := range before {
		beforeMap[v.Name] = v
	}
	afterMap := make(map[string]corev1.Volume, len(after))
	for _, v := range after {
		afterMap[v.Name] = v
	}
	for k, av := range afterMap {
		bv, ok := beforeMap[k]
		if !ok {
			added = append(added, k)
		} else if !apiequality.Semantic.DeepEqual(bv, av) {
			changed = append(changed, k)
		}
	}
	for k := range beforeMap {
		if _, ok := afterMap[k]; !ok {
			removed = append(removed, k)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	sort.Strings(changed)
	return added, removed, changed
}

func diffStringMapKeys(before, after map[string]string) (added, removed, changed []string) {
	for k, av := range after {
		bv, ok := before[k]
		if !ok {
			added = append(added, k)
		} else if bv != av {
			changed = append(changed, k)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			removed = append(removed, k)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	sort.Strings(changed)
	return added, removed, changed
}

func sortedTrueKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k, v := range m {
		if v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
