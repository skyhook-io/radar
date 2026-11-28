package k8score

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	// cronJobProvenanceAnnotation binds a reviewed Job to both its submission
	// token and the SHA-256 digest of the exact prepared child Job payload.
	cronJobProvenanceAnnotation = "radar.skyhook.io/submission"

	apiserverGenerateNameSuffixLen = 5
	cronJobAutoNameSuffixLen       = 8
	minCronJobSubmissionLen        = 8
	maxCronJobSubmissionLen        = 128
)

var (
	ErrInvalidCronJobSubmission   = errors.New("invalid cronjob submission token")
	ErrCronJobChanged             = errors.New("cronjob changed after review")
	ErrJobNameOccupied            = errors.New("job name is already occupied by another job")
	ErrCronJobProvenanceUnchecked = errors.New("job provenance could not be verified")
)

// CronJobSource captures the reviewed CronJob identity without embedding raw templates.
type CronJobSource struct {
	Namespace       string    `json:"namespace"`
	Name            string    `json:"name"`
	UID             types.UID `json:"uid"`
	ResourceVersion string    `json:"resourceVersion"`
	Generation      int64     `json:"generation,omitempty"`
	APIVersion      string    `json:"apiVersion"`
	Kind            string    `json:"kind"`
	Suspended       bool      `json:"suspended"`
	Schedule        string    `json:"schedule,omitempty"`
}

// PrepareCronJobTriggerOptions configures reviewed named Job preparation from a CronJob.
type PrepareCronJobTriggerOptions struct {
	JobName    string
	Submission string
}

// PreparedCronJobTrigger holds non-template binding data produced at preview time.
// The exact Job payload remains private so raw templates and annotations never
// cross a wire contract.
type PreparedCronJobTrigger struct {
	Source     CronJobSource `json:"source"`
	JobName    string        `json:"jobName"`
	Submission string        `json:"submission"`
	Digest     string        `json:"digest"`

	job *unstructured.Unstructured
}

func (p *PreparedCronJobTrigger) provenanceMarker() string {
	return p.Submission + ":" + p.Digest
}

// CronJobTriggerResult reports the outcome of dispatching a prepared CronJob Job.
type CronJobTriggerResult struct {
	Source     CronJobSource `json:"source"`
	Namespace  string        `json:"namespace"`
	JobName    string        `json:"jobName"`
	UID        types.UID     `json:"uid,omitempty"`
	Submission string        `json:"submission"`
	Created    bool          `json:"created"`
	Recovered  bool          `json:"recovered,omitempty"`
}

// ValidateCronJobSubmission verifies that a submission provenance token is safe
// to store as an annotation and use in deterministic Job name derivation.
func ValidateCronJobSubmission(submission string) error {
	if len(submission) < minCronJobSubmissionLen || len(submission) > maxCronJobSubmissionLen {
		return fmt.Errorf("%w: must be %d to %d characters", ErrInvalidCronJobSubmission, minCronJobSubmissionLen, maxCronJobSubmissionLen)
	}
	for i := 0; i < len(submission); i++ {
		c := submission[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '-' && c != '_' && c != '.' {
			return fmt.Errorf("%w: contains disallowed character %q", ErrInvalidCronJobSubmission, c)
		}
	}
	return nil
}

func generateCronJobSubmission() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate submission token: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

func validateCronJobJobName(jobName string, indexRoom int) error {
	if err := ValidateJobName(jobName); err != nil {
		return err
	}
	if indexRoom > 0 && strings.Contains(jobName, ".") {
		return fmt.Errorf("%w %q: an Indexed Job's name becomes its Pods' hostnames, which cannot contain '.'", ErrInvalidJobName, jobName)
	}
	if maxLen := validation.LabelValueMaxLength - indexRoom; indexRoom > 0 && len(jobName) > maxLen {
		return fmt.Errorf("%w %q: must be no more than %d characters, so the Pods' hostnames <job>-<index> fit 63", ErrInvalidJobName, jobName, maxLen)
	}
	return nil
}

// manualJobNamePrefix keeps "-manual-" whole within the 63-character job-name
// label limit after reserving suffixLen (5 for API-server generateName, 8 for
// deterministic reviewed names) and indexRoom for Indexed Job Pod hostnames.
func manualJobNamePrefix(cronJobName string, indexRoom, suffixLen int) string {
	const suffix = "-manual-"
	maxBase := validation.LabelValueMaxLength - suffixLen - indexRoom
	if indexRoom > 0 {
		cronJobName = strings.ReplaceAll(cronJobName, ".", "-")
	}
	if len(cronJobName)+len(suffix) > maxBase {
		cut := max(maxBase-len(suffix), 0)
		cronJobName = strings.TrimRight(cronJobName[:cut], "-.")
	}
	if cronJobName == "" {
		return "job-manual-"
	}
	return cronJobName + suffix
}

func deterministicCronJobJobName(namespace, cronJobName string, cronJobUID types.UID, indexRoom int, submission string) string {
	sum := sha256.Sum256([]byte(namespace + "\x00" + cronJobName + "\x00" + string(cronJobUID) + "\x00" + submission))
	return manualJobNamePrefix(cronJobName, indexRoom, cronJobAutoNameSuffixLen) + hex.EncodeToString(sum[:cronJobAutoNameSuffixLen/2])
}

func cronJobPayloadDigest(job *unstructured.Unstructured) (string, error) {
	clean := job.DeepCopy()
	if ann := clean.GetAnnotations(); ann != nil {
		delete(ann, cronJobProvenanceAnnotation)
		clean.SetAnnotations(ann)
	}
	material, err := json.Marshal(clean.Object)
	if err != nil {
		return "", fmt.Errorf("marshal cronjob payload digest: %w", err)
	}
	sum := sha256.Sum256(material)
	return hex.EncodeToString(sum[:]), nil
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

// buildCronJobJob constructs the exact batch/v1 Job payload for both manual
// TriggerCronJobNamed (submission=="") and reviewed preparation (submission!="").
func buildCronJobJob(cronJob *unstructured.Unstructured, namespace, cronJobName, jobName, submission string) (*unstructured.Unstructured, string, error) {
	if cronJob == nil {
		return nil, "", fmt.Errorf("cronjob is required")
	}
	if namespace == "" {
		namespace = cronJob.GetNamespace()
	}
	if cronJobName == "" {
		cronJobName = cronJob.GetName()
	}

	jobTemplate, found, err := unstructured.NestedMap(cronJob.Object, "spec", "jobTemplate")
	if err != nil {
		return nil, "", fmt.Errorf("failed to get job template from cronjob %s/%s: %w", namespace, cronJobName, err)
	}
	if !found {
		return nil, "", fmt.Errorf("cronjob %s/%s has no spec.jobTemplate", namespace, cronJobName)
	}
	jobSpec, _, _ := unstructured.NestedMap(jobTemplate, "spec")
	indexRoom := indexSuffixLength(jobSpec)

	if submission != "" && jobName == "" {
		jobName = deterministicCronJobJobName(namespace, cronJobName, cronJob.GetUID(), indexRoom, submission)
	}
	if jobName != "" {
		if err := validateCronJobJobName(jobName, indexRoom); err != nil {
			return nil, "", err
		}
	}

	apiVersion, kind := cronJobAPIVersionKind(cronJob)
	annotations := map[string]any{"cronjob.kubernetes.io/instantiate": "manual"}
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
		job.SetGenerateName(manualJobNamePrefix(cronJobName, indexRoom, apiserverGenerateNameSuffixLen))
	}

	if jobSpec != nil {
		if err := unstructured.SetNestedMap(job.Object, runtime.DeepCopyJSON(jobSpec), "spec"); err != nil {
			return nil, "", fmt.Errorf("failed to set job spec: %w", err)
		}
	}
	if labels, found, _ := unstructured.NestedStringMap(jobTemplate, "metadata", "labels"); found {
		if err := unstructured.SetNestedStringMap(job.Object, maps.Clone(labels), "metadata", "labels"); err != nil {
			return nil, "", fmt.Errorf("failed to set job labels: %w", err)
		}
	}

	if submission == "" {
		return job, "", nil
	}

	digest, err := cronJobPayloadDigest(job)
	if err != nil {
		return nil, "", err
	}
	annotations[cronJobProvenanceAnnotation] = submission + ":" + digest
	return job, digest, nil
}

// BuildCronJobTrigger prepares a reviewed named Job payload and its payload
// digest directly from a fetched CronJob object.
func BuildCronJobTrigger(cronJob *unstructured.Unstructured, opts PrepareCronJobTriggerOptions) (*PreparedCronJobTrigger, error) {
	if cronJob == nil {
		return nil, fmt.Errorf("cronjob is required")
	}
	if !cronJob.GetDeletionTimestamp().IsZero() {
		return nil, fmt.Errorf("CronJob %s/%s: %w", cronJob.GetNamespace(), cronJob.GetName(), ErrWorkloadTerminating)
	}
	if cronJob.GetUID() == "" {
		return nil, fmt.Errorf("cronjob %s/%s has no metadata.uid", cronJob.GetNamespace(), cronJob.GetName())
	}

	submission := strings.TrimSpace(opts.Submission)
	if submission == "" {
		var err error
		submission, err = generateCronJobSubmission()
		if err != nil {
			return nil, err
		}
	} else if err := ValidateCronJobSubmission(submission); err != nil {
		return nil, err
	}

	job, digest, err := buildCronJobJob(cronJob, cronJob.GetNamespace(), cronJob.GetName(), strings.TrimSpace(opts.JobName), submission)
	if err != nil {
		return nil, err
	}

	suspended, _, _ := unstructured.NestedBool(cronJob.Object, "spec", "suspend")
	schedule, _, _ := unstructured.NestedString(cronJob.Object, "spec", "schedule")
	apiVersion, kind := cronJobAPIVersionKind(cronJob)

	return &PreparedCronJobTrigger{
		Source: CronJobSource{
			Namespace:       cronJob.GetNamespace(),
			Name:            cronJob.GetName(),
			UID:             cronJob.GetUID(),
			ResourceVersion: cronJob.GetResourceVersion(),
			Generation:      cronJob.GetGeneration(),
			APIVersion:      apiVersion,
			Kind:            kind,
			Suspended:       suspended,
			Schedule:        schedule,
		},
		JobName:    job.GetName(),
		Submission: submission,
		Digest:     digest,
		job:        job,
	}, nil
}

// PrepareCronJobTrigger reads the live CronJob and builds the reviewed named
// Job payload, deterministic name/provenance, source identity, and digest.
func (m *WorkloadManager) PrepareCronJobTrigger(ctx context.Context, namespace, name string, opts PrepareCronJobTriggerOptions) (*PreparedCronJobTrigger, error) {
	if jobName := strings.TrimSpace(opts.JobName); jobName != "" {
		if err := ValidateJobName(jobName); err != nil {
			return nil, err
		}
	}
	if submission := strings.TrimSpace(opts.Submission); submission != "" {
		if err := ValidateCronJobSubmission(submission); err != nil {
			return nil, err
		}
	}
	cronJobGVR, err := m.requireWorkloadGVR("cronjobs")
	if err != nil {
		return nil, err
	}
	cronJob, err := m.dynClient.Resource(cronJobGVR).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to get cronjob: %w", err)
	}
	return BuildCronJobTrigger(cronJob, opts)
}

func validatePreparedCronJobTrigger(prepared *PreparedCronJobTrigger) error {
	if prepared == nil || prepared.job == nil || prepared.Source.Namespace == "" || prepared.Source.Name == "" || prepared.Source.UID == "" || prepared.Digest == "" {
		return fmt.Errorf("prepared cronjob trigger, source identity, digest, and job payload are required")
	}
	if err := ValidateJobName(prepared.JobName); err != nil {
		return err
	}
	if err := ValidateCronJobSubmission(prepared.Submission); err != nil {
		return err
	}
	if prepared.job.GetName() != prepared.JobName || prepared.job.GetGenerateName() != "" || prepared.job.GetNamespace() != prepared.Source.Namespace {
		return fmt.Errorf("prepared job payload must match namespace %q and exact name %q", prepared.Source.Namespace, prepared.JobName)
	}
	if prepared.job.GetAnnotations()[cronJobProvenanceAnnotation] != prepared.provenanceMarker() {
		return fmt.Errorf("prepared job payload is missing matching provenance marker")
	}
	digest, err := cronJobPayloadDigest(prepared.job)
	if err != nil || digest != prepared.Digest {
		return fmt.Errorf("prepared job payload does not match prepared digest")
	}
	return nil
}

func matchesPreparedCronJobProvenance(job *unstructured.Unstructured, prepared *PreparedCronJobTrigger) bool {
	if job == nil || prepared == nil || job.GetUID() == "" ||
		job.GetNamespace() != prepared.Source.Namespace || job.GetName() != prepared.JobName ||
		job.GetAnnotations()[cronJobProvenanceAnnotation] != prepared.provenanceMarker() {
		return false
	}
	for _, ref := range job.GetOwnerReferences() {
		if ref.UID == prepared.Source.UID && ref.Name == prepared.Source.Name && ref.Kind == prepared.Source.Kind && ref.Controller != nil && *ref.Controller {
			return true
		}
	}
	return false
}

func (m *WorkloadManager) lookupPreparedCronJobJob(ctx context.Context, jobGVR schema.GroupVersionResource, prepared *PreparedCronJobTrigger) (*CronJobTriggerResult, bool, error) {
	existing, err := m.dynClient.Resource(jobGVR).Namespace(prepared.Source.Namespace).Get(ctx, prepared.JobName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !matchesPreparedCronJobProvenance(existing, prepared) {
		return nil, true, fmt.Errorf("job %s/%s: %w", prepared.Source.Namespace, prepared.JobName, ErrJobNameOccupied)
	}
	return &CronJobTriggerResult{
		Source:     prepared.Source,
		Namespace:  existing.GetNamespace(),
		JobName:    existing.GetName(),
		UID:        existing.GetUID(),
		Submission: prepared.Submission,
		Recovered:  true,
	}, true, nil
}

// LookupPreparedCronJobJob checks whether the preselected Job already exists and
// distinguishes a confirmed prior create (matching fixed name, source UID, Job
// UID, and digest-bound provenance) from an occupied name (ErrJobNameOccupied).
func (m *WorkloadManager) LookupPreparedCronJobJob(ctx context.Context, prepared *PreparedCronJobTrigger) (*CronJobTriggerResult, bool, error) {
	if err := validatePreparedCronJobTrigger(prepared); err != nil {
		return nil, false, err
	}
	jobGVR, err := m.requireWorkloadGVR("jobs")
	if err != nil {
		return nil, false, err
	}
	return m.lookupPreparedCronJobJob(ctx, jobGVR, prepared)
}

// CreatePreparedCronJobJob re-reads the live CronJob, creates the exact prepared
// Job, and validates the created Job's name, UID, source UID, and provenance.
//
// Cross-object race: Job creation with a fixed name is atomic on name uniqueness,
// but re-reading the CronJob and creating the Job span two distinct objects and
// are not atomic together; a concurrent CronJob edit or deletion can land between
// the source check and Create. The created Job still carries the exact prepared
// payload, and recovery binds source UID, fixed name, and payload digest so a
// repeated marker for a different template is refused.
func (m *WorkloadManager) CreatePreparedCronJobJob(ctx context.Context, prepared *PreparedCronJobTrigger, expectedResourceVersion string) (*CronJobTriggerResult, error) {
	if err := validatePreparedCronJobTrigger(prepared); err != nil {
		return nil, err
	}
	jobGVR, err := m.requireWorkloadGVR("jobs")
	if err != nil {
		return nil, err
	}

	if err := m.verifyCronJobTriggerSource(ctx, prepared, expectedResourceVersion); err != nil {
		if errors.Is(err, ErrCronJobChanged) || errors.Is(err, ErrWorkloadTerminating) || apierrors.IsNotFound(err) {
			if recovered, found, lookupErr := m.lookupPreparedCronJobJob(ctx, jobGVR, prepared); lookupErr == nil && found {
				return recovered, nil
			}
		}
		return nil, err
	}

	created, err := m.dynClient.Resource(jobGVR).Namespace(prepared.Source.Namespace).Create(ctx, prepared.job.DeepCopy(), metav1.CreateOptions{})
	if err == nil {
		if !matchesPreparedCronJobProvenance(created, prepared) {
			return nil, fmt.Errorf("job %s/%s: %w", prepared.Source.Namespace, prepared.JobName, ErrCronJobProvenanceUnchecked)
		}
		return &CronJobTriggerResult{
			Source:     prepared.Source,
			Namespace:  created.GetNamespace(),
			JobName:    created.GetName(),
			UID:        created.GetUID(),
			Submission: prepared.Submission,
			Created:    true,
		}, nil
	}

	if apierrors.IsAlreadyExists(err) {
		recovered, found, lookupErr := m.lookupPreparedCronJobJob(ctx, jobGVR, prepared)
		if lookupErr == nil && found {
			return recovered, nil
		}
		if errors.Is(lookupErr, ErrJobNameOccupied) {
			return nil, lookupErr
		}
		if lookupErr != nil {
			return nil, fmt.Errorf("job %s/%s: %w (%w)", prepared.Source.Namespace, prepared.JobName, ErrCronJobProvenanceUnchecked, lookupErr)
		}
		return nil, fmt.Errorf("job %s/%s: %w", prepared.Source.Namespace, prepared.JobName, ErrCronJobProvenanceUnchecked)
	}

	return nil, fmt.Errorf("failed to create job: %w", err)
}

func (m *WorkloadManager) verifyCronJobTriggerSource(ctx context.Context, prepared *PreparedCronJobTrigger, expectedRV string) error {
	cronJobGVR, err := m.requireWorkloadGVR("cronjobs")
	if err != nil {
		return err
	}
	live, err := m.dynClient.Resource(cronJobGVR).Namespace(prepared.Source.Namespace).Get(ctx, prepared.Source.Name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("failed to re-read cronjob: %w", err)
	}
	if !live.GetDeletionTimestamp().IsZero() {
		return fmt.Errorf("CronJob %s/%s: %w", live.GetNamespace(), live.GetName(), ErrWorkloadTerminating)
	}
	if live.GetUID() != prepared.Source.UID || (expectedRV != "" && live.GetResourceVersion() != expectedRV) {
		return fmt.Errorf("CronJob %s/%s identity or version changed: %w", live.GetNamespace(), live.GetName(), ErrCronJobChanged)
	}
	_, digest, err := buildCronJobJob(live, live.GetNamespace(), live.GetName(), prepared.JobName, prepared.Submission)
	if err != nil {
		return fmt.Errorf("CronJob %s/%s template is no longer valid (%v): %w", live.GetNamespace(), live.GetName(), err, ErrCronJobChanged)
	}
	if digest != prepared.Digest {
		return fmt.Errorf("CronJob %s/%s jobTemplate changed: %w", live.GetNamespace(), live.GetName(), ErrCronJobChanged)
	}
	return nil
}
