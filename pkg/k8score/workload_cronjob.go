package k8score

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

const cronJobDerivedNameMaxPrefix = 31

// DeriveCronJobTriggerJobName deterministically derives a valid DNS-1123 Job
// name from (namespace, cronJobName, executionID) alone so replay and observe
// resolve the exact same Job name across CronJob spec edits or deletion.
//
// The derived name has no dots and is at most 50 characters, leaving room for
// Indexed Job Pod hostnames (<job>-<index>) within the 63-character label limit.
func DeriveCronJobTriggerJobName(namespace, cronJobName, executionID string) string {
	var clean strings.Builder
	prevHyphen := false
	for _, r := range strings.ToLower(cronJobName) {
		isAlnum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if isAlnum {
			clean.WriteRune(r)
			prevHyphen = false
		} else if !prevHyphen && clean.Len() > 0 {
			clean.WriteByte('-')
			prevHyphen = true
		}
		if clean.Len() >= cronJobDerivedNameMaxPrefix {
			break
		}
	}
	prefix := strings.Trim(clean.String(), "-")
	if prefix == "" {
		prefix = "job"
	}
	sum := sha256.Sum256([]byte("radar-cronjob-trigger-v1\x00" + namespace + "\x00" + cronJobName + "\x00" + executionID))
	return prefix + "-run-" + hex.EncodeToString(sum[:7])
}

// CronJobTemplateSnapshot returns the canonical unstructured fields copied from
// a CronJob's spec.jobTemplate when creating a manual Job.
func CronJobTemplateSnapshot(cronJob *unstructured.Unstructured) (map[string]any, string, string, error) {
	if cronJob == nil {
		return nil, "", "", fmt.Errorf("cronjob is required")
	}
	jobTemplate, found, err := unstructured.NestedMap(cronJob.Object, "spec", "jobTemplate")
	if err != nil {
		return nil, "", "", fmt.Errorf("failed to get job template from cronjob %s/%s: %w", cronJob.GetNamespace(), cronJob.GetName(), err)
	}
	if !found {
		return nil, "", "", fmt.Errorf("cronjob %s/%s has no spec.jobTemplate", cronJob.GetNamespace(), cronJob.GetName())
	}
	snap := map[string]any{}
	if jobSpec, specFound, _ := unstructured.NestedMap(jobTemplate, "spec"); specFound && jobSpec != nil {
		snap["spec"] = runtime.DeepCopyJSON(jobSpec)
	}
	if labels, labelsFound, _ := unstructured.NestedStringMap(jobTemplate, "metadata", "labels"); labelsFound && len(labels) > 0 {
		snap["metadata"] = map[string]any{"labels": maps.Clone(labels)}
	}
	apiVersion, kind := cronJobAPIVersionKind(cronJob)
	return snap, apiVersion, kind, nil
}

func cronJobAPIVersionKind(cronJob *unstructured.Unstructured) (string, string) {
	apiVersion, kind := cronJob.GetAPIVersion(), cronJob.GetKind()
	if apiVersion == "" {
		apiVersion = "batch/v1"
	}
	if kind == "" {
		kind = "CronJob"
	}
	return apiVersion, kind
}

// BuildCronJobJob constructs the batch/v1 Job payload for both legacy
// TriggerCronJobNamed (extraAnnotations == nil, optional jobName or generateName)
// and D4 batch/CronJob/trigger (deterministic jobName + provenance annotations).
func BuildCronJobJob(cronJob *unstructured.Unstructured, namespace, cronJobName, jobName string, extraAnnotations map[string]string) (*unstructured.Unstructured, error) {
	if cronJob == nil {
		return nil, fmt.Errorf("cronjob is required")
	}
	if namespace == "" {
		namespace = cronJob.GetNamespace()
	}
	if cronJobName == "" {
		cronJobName = cronJob.GetName()
	}

	jobTemplate, found, err := unstructured.NestedMap(cronJob.Object, "spec", "jobTemplate")
	if err != nil {
		return nil, fmt.Errorf("failed to get job template from cronjob %s/%s: %w", namespace, cronJobName, err)
	}
	if !found {
		return nil, fmt.Errorf("cronjob %s/%s has no spec.jobTemplate", namespace, cronJobName)
	}
	jobSpec, _, _ := unstructured.NestedMap(jobTemplate, "spec")
	indexRoom := indexSuffixLength(jobSpec)

	if jobName != "" {
		if err := ValidateJobName(jobName); err != nil {
			return nil, err
		}
		if indexRoom > 0 && strings.Contains(jobName, ".") {
			return nil, fmt.Errorf("%w %q: an Indexed Job's name becomes its Pods' hostnames, which cannot contain '.'", ErrInvalidJobName, jobName)
		}
		if maxLen := validation.LabelValueMaxLength - indexRoom; indexRoom > 0 && len(jobName) > maxLen {
			return nil, fmt.Errorf("%w %q: must be no more than %d characters, so the Pods' hostnames <job>-<index> fit 63", ErrInvalidJobName, jobName, maxLen)
		}
	}

	apiVersion, kind := cronJobAPIVersionKind(cronJob)
	annotations := map[string]any{
		"cronjob.kubernetes.io/instantiate": "manual",
	}
	for k, v := range extraAnnotations {
		annotations[k] = v
	}

	job := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "batch/v1",
			"kind":       "Job",
			"metadata": map[string]any{
				"namespace":   namespace,
				"annotations": annotations,
				"ownerReferences": []any{
					map[string]any{
						"apiVersion":         apiVersion,
						"kind":               kind,
						"name":               cronJob.GetName(),
						"uid":                string(cronJob.GetUID()),
						"controller":         true,
						"blockOwnerDeletion": true,
					},
				},
			},
		},
	}

	if jobName != "" {
		job.SetName(jobName)
	} else {
		job.SetGenerateName(manualJobGenerateName(cronJobName, indexRoom))
	}

	if jobSpec != nil {
		if err := unstructured.SetNestedMap(job.Object, runtime.DeepCopyJSON(jobSpec), "spec"); err != nil {
			return nil, fmt.Errorf("failed to set job spec: %w", err)
		}
	}
	if labels, found, _ := unstructured.NestedStringMap(jobTemplate, "metadata", "labels"); found {
		if err := unstructured.SetNestedStringMap(job.Object, maps.Clone(labels), "metadata", "labels"); err != nil {
			return nil, fmt.Errorf("failed to set job labels: %w", err)
		}
	}
	return job, nil
}

// MatchesCronJobTriggerProvenance reports whether job is a confirmed match for
// the expected CronJob source UID, deterministic name, execution ID, and action
// provenance digest.
func MatchesCronJobTriggerProvenance(job *unstructured.Unstructured, namespace, jobName, sourceName string, sourceUID types.UID, executionID, provenance string) bool {
	if job == nil || job.GetUID() == "" || job.GetNamespace() != namespace || job.GetName() != jobName {
		return false
	}
	ann := job.GetAnnotations()
	if ann[pkgactions.ExecutionIDAnnotation] != executionID || ann[pkgactions.ActionProvenanceAnnotation] != provenance {
		return false
	}
	for _, ref := range job.GetOwnerReferences() {
		if ref.UID == sourceUID && ref.Name == sourceName && ref.Kind == "CronJob" && ref.Controller != nil && *ref.Controller {
			return true
		}
	}
	return false
}
