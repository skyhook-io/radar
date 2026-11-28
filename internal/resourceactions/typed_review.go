package resourceactions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/rollouts"
	"github.com/skyhook-io/radar/pkg/workloadrestart"
)

func registerTypedReviewedActions(r *Registry) error {
	for _, spec := range pkgactions.Specs() {
		if spec.ReviewRoute != pkgactions.ReviewRouteTyped {
			continue
		}
		entry, err := buildTypedReviewedEntry(spec)
		if err != nil {
			return err
		}
		if err := r.Register(entry); err != nil {
			return err
		}
	}
	return nil
}

func buildTypedReviewedEntry(spec pkgactions.Spec) (Entry, error) {
	entry := Entry{
		Spec: spec,
		GVR:  gvrForTarget(spec.Target),
	}
	switch spec.Family {
	case pkgactions.FamilyDeploymentRollback:
		// Preserve unqualified lookup for existing direct rollback bindings (HTTP/MCP).
		entry.AllowUnqualified = true
		entry.TypedReview = reviewDeploymentRollback
	case pkgactions.FamilyCronJobTrigger:
		// Preserve unqualified lookup for existing direct trigger bindings (HTTP/MCP).
		entry.AllowUnqualified = true
		entry.TypedReview = reviewCronJobTrigger
	case pkgactions.FamilyPodEvict:
		entry.TypedReview = reviewPodEvict
	default:
		return Entry{}, fmt.Errorf("resourceactions: unhandled typed review family %q for %q", spec.Family, spec.ID)
	}
	return entry, nil
}

func materialManagedFields(entries []metav1.ManagedFieldsEntry) []metav1.ManagedFieldsEntry {
	var out []metav1.ManagedFieldsEntry
	for _, owner := range entries {
		if owner.Subresource == "status" {
			continue
		}
		owner.Time = nil
		out = append(out, owner)
	}
	return out
}

func computeTypedReviewToken(parts ...any) (string, error) {
	raw, err := json.Marshal(parts)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func reviewedTargetFromUnstructured(specTarget pkgactions.TargetResource, obj *unstructured.Unstructured) pkgactions.ReviewedTarget {
	return pkgactions.ReviewedTarget{
		Group:           specTarget.Group,
		Kind:            specTarget.Kind,
		Namespace:       obj.GetNamespace(),
		Name:            obj.GetName(),
		UID:             string(obj.GetUID()),
		ResourceVersion: obj.GetResourceVersion(),
		Generation:      max(obj.GetGeneration(), 0),
	}
}

func reviewedTargetFromPod(pod *corev1.Pod) pkgactions.ReviewedTarget {
	return pkgactions.ReviewedTarget{
		Group:           "",
		Kind:            "Pod",
		Namespace:       pod.Namespace,
		Name:            pod.Name,
		UID:             string(pod.UID),
		ResourceVersion: pod.ResourceVersion,
	}
}

func isDefinitiveClientAPIError(err error) bool {
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return false
	}
	code := status.Status().Code
	return code >= 400 && code < 500 && code != http.StatusRequestTimeout
}

// --- Typed Action 1: apps/Deployment/rollback ---

func rollbackChangedPaths(diff k8score.DeploymentRollbackDiff) ([]string, bool) {
	seen := map[string]struct{}{}
	var paths []string
	add := func(p string) {
		if p == "" {
			return
		}
		if _, exists := seen[p]; exists {
			return
		}
		seen[p] = struct{}{}
		paths = append(paths, p)
	}

	for _, img := range diff.ImageChanges {
		if strings.TrimSpace(img.Container) != "" {
			add(fmt.Sprintf("spec.template.spec.containers[name=%s].image", img.Container))
		}
	}
	for _, key := range diff.ChangedAnnotationKeys {
		if strings.TrimSpace(key) != "" {
			add(fmt.Sprintf("metadata.annotations[%q]", key))
		}
	}
	for _, section := range diff.ChangedSections {
		switch section {
		case "annotations":
			if len(diff.ChangedAnnotationKeys) == 0 {
				add("metadata.annotations")
			}
		case "containers":
			if len(diff.ImageChanges) == 0 {
				add("spec.template.spec.containers")
			}
		case "initContainers":
			add("spec.template.spec.initContainers")
		case "podLabels":
			add("spec.template.metadata.labels")
		case "podAnnotations":
			add("spec.template.metadata.annotations")
		case "volumes":
			add("spec.template.spec.volumes")
		case "serviceAccount":
			add("spec.template.spec.serviceAccountName")
		case "securityContext":
			add("spec.template.spec.securityContext")
		case "scheduling":
			add("spec.template.spec.scheduling")
		case "podSpec", "template":
			add("spec.template")
		default:
			if strings.TrimSpace(section) != "" {
				add("spec.template." + section)
			}
		}
	}
	if len(paths) == 0 {
		add("spec.template")
	}
	slices.Sort(paths)
	truncated := false
	if len(paths) > pkgactions.MaxRollbackChangedPaths {
		paths = paths[:pkgactions.MaxRollbackChangedPaths]
		truncated = true
	}
	return paths, truncated
}

func rollbackDiffHasTemplateChanges(diff k8score.DeploymentRollbackDiff) bool {
	if len(diff.ImageChanges) > 0 {
		return true
	}
	for _, section := range diff.ChangedSections {
		if section != "annotations" {
			return true
		}
	}
	return false
}

func reviewDeploymentRollback(ctx context.Context, entry Entry, in TypedReviewInput) (TypedReviewedOutcome, error) {
	params, ok := in.Params.(pkgactions.RollbackParams)
	if !ok {
		return TypedReviewedOutcome{}, newError(http.StatusBadRequest, "", fmt.Sprintf("rollback requires RollbackParams, got %T", in.Params), "no-write", nil)
	}
	if in.Client == nil {
		return TypedReviewedOutcome{}, newError(http.StatusServiceUnavailable, "cluster_unavailable", "cluster client unavailable", "no-write", nil)
	}
	gvr, err := entry.ResolveGVR(in.ResolveGVR)
	if err != nil {
		return TypedReviewedOutcome{}, newError(http.StatusNotFound, pkgactions.ErrCodeWorkloadNotFound, err.Error(), "no-write", err)
	}

	live, err := in.Client.Resource(gvr).Namespace(in.Namespace).Get(ctx, in.Name, metav1.GetOptions{})
	if err != nil {
		return TypedReviewedOutcome{}, classifyKubernetesError(err, false)
	}
	if live.GetUID() == "" || live.GetResourceVersion() == "" || live.GetName() != in.Name || live.GetNamespace() != in.Namespace || live.GetKind() != entry.Spec.Target.Kind {
		return TypedReviewedOutcome{}, newError(http.StatusBadGateway, "", "Kubernetes returned a Deployment without the requested identity or version", "no-write", nil)
	}
	if in.Execute && string(live.GetUID()) != in.UID {
		return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, "the Deployment was replaced since preview; refresh the preview before acting", "no-write", nil)
	}
	if !live.GetDeletionTimestamp().IsZero() {
		return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadTerminating, "the Deployment is being deleted", "no-write", nil)
	}

	manager := k8score.NewWorkloadManager(in.Client, nil)
	prepared, err := manager.PrepareDeploymentRollback(ctx, in.Namespace, in.Name, params.Revision)
	if err != nil {
		switch {
		case errors.Is(err, k8score.ErrInvalidRollbackRevision):
			return TypedReviewedOutcome{}, newError(http.StatusBadRequest, "", err.Error(), "no-write", err)
		case errors.Is(err, k8score.ErrWorkloadTerminating):
			return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadTerminating, "the Deployment is being deleted", "no-write", err)
		case errors.Is(err, k8score.ErrWorkloadPaused):
			return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadPaused, "the Deployment is paused and cannot be rolled back", "no-write", err)
		case errors.Is(err, k8score.ErrRollbackRevisionNotFound):
			if in.Execute {
				return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, "the selected rollback revision is no longer available; refresh the preview", "no-write", err)
			}
			return TypedReviewedOutcome{}, newError(http.StatusNotFound, pkgactions.ErrCodeRollbackRevisionNotFound, err.Error(), "no-write", err)
		case errors.Is(err, rollouts.ErrTemplateUnchanged):
			return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeActionUnchanged, "the Deployment already matches the selected revision; no write was sent", "no-write", err)
		default:
			return TypedReviewedOutcome{}, classifyKubernetesError(err, false)
		}
	}
	if prepared.Target.UID != live.GetUID() {
		return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, "the Deployment changed while preparing rollback; refresh the preview", "no-write", nil)
	}

	changedPaths, truncated := rollbackChangedPaths(prepared.Diff)
	templateDigest := "sha256:" + prepared.Revision.TemplateDigest
	reviewToken, err := computeTypedReviewToken(
		in.ConnectionID,
		entry.Spec.ID,
		gvr,
		live.GetNamespace(),
		live.GetName(),
		live.GetUID(),
		live.GetGeneration(),
		live.GetLabels(),
		live.GetOwnerReferences(),
		materialManagedFields(live.GetManagedFields()),
		prepared.Digest,
		changedPaths,
		truncated,
	)
	if err != nil {
		return TypedReviewedOutcome{}, newError(http.StatusBadGateway, "", err.Error(), "no-write", err)
	}

	target := reviewedTargetFromUnstructured(entry.Spec.Target, live)
	change := pkgactions.DeploymentRollbackPreviewChange{
		Revision:              prepared.Revision.Number,
		ReplicaSetName:        prepared.Revision.ReplicaSetName,
		ReplicaSetUID:         string(prepared.Revision.ReplicaSetUID),
		TemplateDigest:        templateDigest,
		ChangedPaths:          changedPaths,
		ChangedPathsTruncated: truncated,
	}

	if !in.Execute {
		preview, err := pkgactions.NewTypedReviewPreview(entry.Spec.ID, target, reviewToken, change)
		if err != nil {
			return TypedReviewedOutcome{}, newError(http.StatusBadGateway, "", err.Error(), "no-write", err)
		}
		return TypedReviewedOutcome{Preview: &preview, AuditOutcome: "no-write"}, nil
	}

	if target.UID != in.UID || reviewToken != in.ReviewToken || (in.ExpectedResourceVersion != "" && target.ResourceVersion != in.ExpectedResourceVersion) {
		return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, "the Deployment or rollback revision changed since preview; refresh the preview before acting", "no-write", nil)
	}

	beforeGen := max(live.GetGeneration(), 0)
	templateChanged := rollbackDiffHasTemplateChanges(prepared.Diff)
	res, err := manager.ApplyPreparedDeploymentRollback(ctx, prepared, in.ExpectedResourceVersion)
	if err != nil {
		switch {
		case errors.Is(err, k8score.ErrDeploymentRollbackChanged), errors.Is(err, k8score.ErrRollbackRevisionChanged):
			outcome := "no-write"
			if apierrors.IsConflict(err) || workloadrestart.IsImmutableUID(err) {
				outcome = "rejected"
			}
			return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, "the Deployment or rollback revision changed; refresh the preview before acting", outcome, err)
		case errors.Is(err, k8score.ErrWorkloadPaused):
			return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadPaused, "the Deployment is paused and cannot be rolled back", "no-write", err)
		case errors.Is(err, k8score.ErrWorkloadTerminating):
			return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadTerminating, "the Deployment is being deleted", "no-write", err)
		case errors.Is(err, k8score.ErrRollbackNotStored):
			return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeActionNotStored, "Kubernetes accepted the rollback request but did not store the reviewed template; inspect the live Deployment", "reviewed-value-not-confirmed", err)
		default:
			return TypedReviewedOutcome{}, classifyKubernetesError(err, true)
		}
	}

	if res == nil || res.AdmissionOutcome != k8score.RollbackAdmissionExact {
		return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeActionNotStored, "Kubernetes admission altered or did not store the reviewed rollback template and annotations; inspect the live Deployment", "reviewed-value-not-confirmed", nil)
	}
	if res.Target.UID != live.GetUID() ||
		res.Revision.Number != change.Revision ||
		res.Revision.ReplicaSetName != change.ReplicaSetName ||
		string(res.Revision.ReplicaSetUID) != change.ReplicaSetUID ||
		"sha256:"+res.Revision.TemplateDigest != change.TemplateDigest {
		return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeActionNotStored, "Kubernetes rollback response did not match the reviewed revision; inspect the live Deployment", "reviewed-value-not-confirmed", nil)
	}
	storedGen := max(res.PersistedGeneration, 0)
	if templateChanged && beforeGen > 0 && storedGen <= beforeGen {
		return TypedReviewedOutcome{}, newError(http.StatusBadGateway, pkgactions.ErrCodeActionUnconfirmed, "Kubernetes returned the rollback without an advancing Deployment generation; inspect the live Deployment before taking further action", "unconfirmed", nil)
	}

	wireRes, err := pkgactions.NewTypedReviewExecuteResult(entry.Spec.ID, target, pkgactions.DeploymentRollbackResult{
		Revision:        change.Revision,
		ReplicaSetName:  change.ReplicaSetName,
		ReplicaSetUID:   change.ReplicaSetUID,
		TemplateDigest:  change.TemplateDigest,
		ResourceVersion: res.PersistedResourceVersion,
		Generation:      storedGen,
	})
	if err != nil {
		return TypedReviewedOutcome{}, newError(http.StatusBadGateway, pkgactions.ErrCodeActionUnconfirmed, "Kubernetes returned an incomplete rollback receipt; inspect the live Deployment", "unconfirmed", err)
	}
	return TypedReviewedOutcome{Result: &wireRes, AuditOutcome: "stored"}, nil
}

// --- Typed Action 2: batch/CronJob/trigger ---

// cronJobSubmissionForJobName deterministically derives k8score's internal
// submission provenance token from the source CronJob identity and preselected
// Job name so preview and execute compute the identical provenance marker.
func cronJobSubmissionForJobName(namespace, cronJobName, cronJobUID, jobName string) string {
	sum := sha256.Sum256([]byte("radar-cronjob-trigger-v1\x00" + namespace + "\x00" + cronJobName + "\x00" + cronJobUID + "\x00" + jobName))
	return hex.EncodeToString(sum[:16])
}

func reviewCronJobTrigger(ctx context.Context, entry Entry, in TypedReviewInput) (TypedReviewedOutcome, error) {
	if in.Client == nil {
		return TypedReviewedOutcome{}, newError(http.StatusServiceUnavailable, "cluster_unavailable", "cluster client unavailable", "no-write", nil)
	}
	gvr, err := entry.ResolveGVR(in.ResolveGVR)
	if err != nil {
		return TypedReviewedOutcome{}, newError(http.StatusNotFound, pkgactions.ErrCodeWorkloadNotFound, err.Error(), "no-write", err)
	}

	live, err := in.Client.Resource(gvr).Namespace(in.Namespace).Get(ctx, in.Name, metav1.GetOptions{})
	if err != nil {
		return TypedReviewedOutcome{}, classifyKubernetesError(err, false)
	}
	if live.GetUID() == "" || live.GetResourceVersion() == "" || live.GetName() != in.Name || live.GetNamespace() != in.Namespace || live.GetKind() != entry.Spec.Target.Kind {
		return TypedReviewedOutcome{}, newError(http.StatusBadGateway, "", "Kubernetes returned a CronJob without the requested identity or version", "no-write", nil)
	}
	if in.Execute && string(live.GetUID()) != in.UID {
		return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, "the CronJob was replaced since preview; refresh the preview before acting", "no-write", nil)
	}
	if !live.GetDeletionTimestamp().IsZero() {
		return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadTerminating, "the CronJob is being deleted", "no-write", nil)
	}

	var jobName string
	if in.Execute {
		params, ok := in.Params.(pkgactions.CronJobTriggerExecuteParams)
		if !ok {
			return TypedReviewedOutcome{}, newError(http.StatusBadRequest, "", fmt.Sprintf("trigger execute requires CronJobTriggerExecuteParams, got %T", in.Params), "no-write", nil)
		}
		jobName = params.JobName
	} else {
		seed, err := k8score.BuildCronJobTrigger(live, k8score.PrepareCronJobTriggerOptions{})
		if err != nil {
			if errors.Is(err, k8score.ErrWorkloadTerminating) {
				return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadTerminating, "the CronJob is being deleted", "no-write", err)
			}
			return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, err.Error(), "no-write", err)
		}
		jobName = seed.JobName
	}

	submission := cronJobSubmissionForJobName(in.Namespace, in.Name, string(live.GetUID()), jobName)
	prepared, err := k8score.BuildCronJobTrigger(live, k8score.PrepareCronJobTriggerOptions{
		JobName:    jobName,
		Submission: submission,
	})
	if err != nil {
		switch {
		case errors.Is(err, k8score.ErrInvalidJobName):
			return TypedReviewedOutcome{}, newError(http.StatusBadRequest, "", err.Error(), "no-write", err)
		case errors.Is(err, k8score.ErrWorkloadTerminating):
			return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadTerminating, "the CronJob is being deleted", "no-write", err)
		default:
			return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, err.Error(), "no-write", err)
		}
	}

	payloadDigest := "sha256:" + prepared.Digest
	reviewToken, err := computeTypedReviewToken(
		in.ConnectionID,
		entry.Spec.ID,
		gvr,
		live.GetNamespace(),
		live.GetName(),
		live.GetUID(),
		live.GetGeneration(),
		live.Object["spec"],
		live.GetLabels(),
		live.GetAnnotations(),
		live.GetOwnerReferences(),
		materialManagedFields(live.GetManagedFields()),
		prepared.JobName,
		prepared.Digest,
	)
	if err != nil {
		return TypedReviewedOutcome{}, newError(http.StatusBadGateway, "", err.Error(), "no-write", err)
	}

	target := reviewedTargetFromUnstructured(entry.Spec.Target, live)
	change := pkgactions.CronJobTriggerPreviewChange{
		JobName:       prepared.JobName,
		PayloadDigest: payloadDigest,
	}

	if !in.Execute {
		preview, err := pkgactions.NewTypedReviewPreview(entry.Spec.ID, target, reviewToken, change)
		if err != nil {
			return TypedReviewedOutcome{}, newError(http.StatusBadGateway, "", err.Error(), "no-write", err)
		}
		return TypedReviewedOutcome{Preview: &preview, AuditOutcome: "no-write"}, nil
	}

	if target.UID != in.UID || reviewToken != in.ReviewToken || (in.ExpectedResourceVersion != "" && target.ResourceVersion != in.ExpectedResourceVersion) {
		return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, "the CronJob or Job name differs from the reviewed action; refresh the preview before acting", "no-write", nil)
	}

	manager := k8score.NewWorkloadManager(in.Client, nil)
	res, err := manager.CreatePreparedCronJobJob(ctx, prepared, in.ExpectedResourceVersion)
	if err != nil {
		switch {
		case errors.Is(err, k8score.ErrJobNameOccupied):
			return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeJobNameOccupied, fmt.Sprintf("Job %s/%s already exists from another source; generate a fresh preview to choose a new Job name", in.Namespace, prepared.JobName), "rejected", err)
		case errors.Is(err, k8score.ErrCronJobChanged):
			return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, "the CronJob changed before Job creation; refresh the preview before acting", "no-write", err)
		case errors.Is(err, k8score.ErrWorkloadTerminating):
			return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadTerminating, "the CronJob is being deleted", "no-write", err)
		case errors.Is(err, k8score.ErrCronJobProvenanceUnchecked):
			return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeActionNotStored, "Kubernetes created or returned a Job whose provenance does not match the reviewed trigger; inspect the live Job", "reviewed-value-not-confirmed", err)
		case isDefinitiveClientAPIError(err):
			return TypedReviewedOutcome{}, classifyKubernetesError(err, true)
		default:
			// Ambiguous transport/timeout/5xx error (lost receipt): attempt one
			// read-only provenance lookup without sending a second write.
			recovered, found, lookupErr := manager.LookupPreparedCronJobJob(ctx, prepared)
			if lookupErr == nil && found && recovered != nil {
				res = recovered
			} else if errors.Is(lookupErr, k8score.ErrJobNameOccupied) {
				return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeJobNameOccupied, fmt.Sprintf("Job %s/%s is occupied by an unrelated Job; inspect the namespace before retrying", in.Namespace, prepared.JobName), "rejected", lookupErr)
			} else {
				return TypedReviewedOutcome{}, classifyKubernetesError(err, true)
			}
		}
	}

	if res == nil || res.Namespace != target.Namespace || res.JobName != change.JobName || res.UID == "" || string(res.UID) == target.UID || res.Submission != prepared.Submission {
		return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeActionNotStored, "Kubernetes did not return a confirmed child Job matching the reviewed trigger; inspect the namespace", "reviewed-value-not-confirmed", nil)
	}

	wireRes, err := pkgactions.NewTypedReviewExecuteResult(entry.Spec.ID, target, pkgactions.CronJobTriggerResult{
		JobNamespace:  res.Namespace,
		JobName:       res.JobName,
		JobUID:        string(res.UID),
		PayloadDigest: change.PayloadDigest,
	})
	if err != nil {
		return TypedReviewedOutcome{}, newError(http.StatusBadGateway, pkgactions.ErrCodeActionUnconfirmed, "Kubernetes returned an invalid Job creation receipt; inspect the namespace", "unconfirmed", err)
	}
	auditOutcome := "stored"
	if res.Recovered {
		auditOutcome = "recovered"
	}
	return TypedReviewedOutcome{Result: &wireRes, AuditOutcome: auditOutcome}, nil
}

// --- Typed Action 3: core/Pod/evict ---

func buildPodDisruptionContext(namespace string, assessment k8score.PodEvictionAssessment) *pkgactions.PodDisruptionContext {
	if !assessment.PDBChecked {
		return nil
	}
	prefix := namespace + "/"
	names := make([]string, 0, len(assessment.MatchingPDBs))
	for _, full := range assessment.MatchingPDBs {
		names = append(names, strings.TrimPrefix(full, prefix))
	}
	slices.Sort(names)
	truncated := false
	if len(names) > pkgactions.MaxEvictDisruptionBudgets {
		names = names[:pkgactions.MaxEvictDisruptionBudgets]
		truncated = true
	}
	return &pkgactions.PodDisruptionContext{
		PodDisruptionBudgets: names,
		Truncated:            truncated,
		MayBlock:             assessment.PDBMayBlock,
	}
}

func podEvictionRefusalError(assessment k8score.PodEvictionAssessment) *Error {
	if assessment.RefusalCode == k8score.PodEvictionRefusalTerminating {
		return newError(http.StatusConflict, pkgactions.ErrCodeWorkloadTerminating, assessment.Reason, "no-write", nil)
	}
	return newError(http.StatusConflict, pkgactions.ErrCodePodEvictNotApplicable, assessment.Reason, "no-write", nil)
}

func reviewPodEvict(ctx context.Context, entry Entry, in TypedReviewInput) (TypedReviewedOutcome, error) {
	if in.TypedClient == nil {
		return TypedReviewedOutcome{}, newError(http.StatusServiceUnavailable, "cluster_unavailable", "cluster client unavailable", "no-write", nil)
	}
	gvr := schema.GroupVersionResource{Group: "", Version: "v1", Resource: "pods"}

	pod, err := in.TypedClient.CoreV1().Pods(in.Namespace).Get(ctx, in.Name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			msg := "the pod was not found"
			if in.Execute {
				msg = "the pod is already gone"
			}
			return TypedReviewedOutcome{}, newError(http.StatusNotFound, pkgactions.ErrCodeWorkloadNotFound, msg, "no-write", err)
		}
		return TypedReviewedOutcome{}, classifyKubernetesError(err, false)
	}
	if pod.UID == "" || pod.ResourceVersion == "" || pod.Name != in.Name || pod.Namespace != in.Namespace {
		return TypedReviewedOutcome{}, newError(http.StatusBadGateway, "", "Kubernetes returned a Pod without the requested identity or version", "no-write", nil)
	}
	if in.Execute && string(pod.UID) != in.UID {
		return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, "the pod was replaced since preview; refresh the preview before acting", "no-write", nil)
	}

	assessment := k8score.AssessPodEviction(*pod, nil)
	if !assessment.Allowed || assessment.Controller == nil {
		return TypedReviewedOutcome{}, podEvictionRefusalError(assessment)
	}

	reviewToken, err := computeTypedReviewToken(
		in.ConnectionID,
		entry.Spec.ID,
		gvr,
		pod.Namespace,
		pod.Name,
		pod.UID,
		pod.Spec,
		pod.Labels,
		pod.Annotations,
		pod.OwnerReferences,
		materialManagedFields(pod.ManagedFields),
		assessment.Controller.Kind,
		assessment.Controller.Name,
		assessment.Controller.UID,
	)
	if err != nil {
		return TypedReviewedOutcome{}, newError(http.StatusBadGateway, "", err.Error(), "no-write", err)
	}

	target := reviewedTargetFromPod(pod)

	if !in.Execute {
		var disruption *pkgactions.PodDisruptionContext
		if !assessment.BypassesPDB {
			if pdbList, pdbErr := in.TypedClient.PolicyV1().PodDisruptionBudgets(in.Namespace).List(ctx, metav1.ListOptions{}); pdbErr == nil {
				pdbs := pdbList.Items
				if pdbs == nil {
					pdbs = []policyv1.PodDisruptionBudget{}
				}
				assessment = k8score.AssessPodEviction(*pod, pdbs)
				disruption = buildPodDisruptionContext(in.Namespace, assessment)
			}
		}
		change := pkgactions.PodEvictPreviewChange{
			Controller: pkgactions.PodControllerRef{
				Kind: assessment.Controller.Kind,
				Name: assessment.Controller.Name,
			},
			NodeName:   pod.Spec.NodeName,
			Disruption: disruption,
		}
		preview, err := pkgactions.NewTypedReviewPreview(entry.Spec.ID, target, reviewToken, change)
		if err != nil {
			return TypedReviewedOutcome{}, newError(http.StatusBadGateway, "", err.Error(), "no-write", err)
		}
		return TypedReviewedOutcome{Preview: &preview, AuditOutcome: "no-write"}, nil
	}

	if reviewToken != in.ReviewToken || (in.ExpectedResourceVersion != "" && target.ResourceVersion != in.ExpectedResourceVersion) {
		return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, "the pod changed since preview; refresh the preview before acting", "no-write", nil)
	}

	evictRes, err := k8score.EvictPodOnce(ctx, in.TypedClient, k8score.PodEvictionRequest{
		Namespace:       in.Namespace,
		Name:            in.Name,
		UID:             pod.UID,
		ResourceVersion: pod.ResourceVersion,
	})
	if err != nil {
		switch {
		case errors.Is(err, k8score.ErrPodEvictionPDBDenied):
			return TypedReviewedOutcome{}, newError(http.StatusTooManyRequests, pkgactions.ErrCodePodEvictionPDBBlocked, "Kubernetes temporarily refused eviction because of a PodDisruptionBudget: "+err.Error(), "rejected", err)
		case apierrors.IsTooManyRequests(err):
			return TypedReviewedOutcome{}, newError(http.StatusTooManyRequests, pkgactions.ErrCodePodEvictionThrottled, "Kubernetes temporarily throttled the eviction request; the pod was not evicted: "+err.Error(), "rejected", err)
		case apierrors.IsNotFound(err):
			return TypedReviewedOutcome{}, newError(http.StatusNotFound, pkgactions.ErrCodeWorkloadNotFound, "the pod is already gone", "rejected", err)
		case apierrors.IsConflict(err) || workloadrestart.IsImmutableUID(err):
			return TypedReviewedOutcome{}, newError(http.StatusConflict, pkgactions.ErrCodeWorkloadChanged, "the pod changed or was replaced before eviction could apply; refresh the preview before acting", "rejected", err)
		default:
			return TypedReviewedOutcome{}, classifyKubernetesError(err, true)
		}
	}

	if evictRes == nil || !evictRes.Accepted || evictRes.UID != pod.UID {
		return TypedReviewedOutcome{}, newError(http.StatusBadGateway, pkgactions.ErrCodeActionUnconfirmed, "Kubernetes did not confirm pod eviction acceptance; inspect the live pod before taking further action", "unconfirmed", nil)
	}

	wireRes, err := pkgactions.NewTypedReviewExecuteResult(entry.Spec.ID, target, pkgactions.PodEvictResult{
		Accepted: true,
	})
	if err != nil {
		return TypedReviewedOutcome{}, newError(http.StatusBadGateway, pkgactions.ErrCodeActionUnconfirmed, "Kubernetes returned an invalid eviction receipt; inspect the live pod", "unconfirmed", err)
	}
	return TypedReviewedOutcome{Result: &wireRes, AuditOutcome: "accepted"}, nil
}
