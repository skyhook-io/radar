package k8score

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	// CronJobSubmissionAnnotation marks a Job created by Radar's reviewed
	// CronJob trigger so retries can distinguish a confirmed prior create from
	// an unrelated Job that occupies the same name.
	CronJobSubmissionAnnotation = "radar.skyhook.io/submission"

	cronJobAutoNameSuffixLen = 8
	minCronJobSubmissionLen  = 8
	maxCronJobSubmissionLen  = 128
)

var (
	ErrInvalidCronJobSubmission   = errors.New("invalid cronjob submission token")
	ErrCronJobChanged             = errors.New("cronjob changed after review")
	ErrJobNameOccupied            = errors.New("job name is already occupied by another job")
	ErrCronJobProvenanceUnchecked = errors.New("job already exists and its provenance could not be verified")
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

// CrossObjectCreateAtomicity tells callers what Kubernetes enforces atomically
// when creating a child object from a distinct source object.
type CrossObjectCreateAtomicity struct {
	// NamedCreateAtomic is true: Kubernetes enforces name uniqueness atomically
	// when creating the named Job.
	NamedCreateAtomic bool `json:"namedCreateAtomic"`
	// SourceCheckAtomicWithCreate is false: Kubernetes has no cross-object
	// compare-and-swap between reading the CronJob and creating the Job.
	SourceCheckAtomicWithCreate bool `json:"sourceCheckAtomicWithCreate"`
	// Summary states the boundary explicitly for adapters and audit records.
	Summary string `json:"summary"`
}

// CronJobTriggerAtomicity describes the exact atomicity boundary of creating a
// named Job from a CronJob.
var CronJobTriggerAtomicity = CrossObjectCreateAtomicity{
	NamedCreateAtomic:           true,
	SourceCheckAtomicWithCreate: false,
	Summary:                     "Job creation with a fixed name is atomic on name uniqueness; the pre-dispatch CronJob check and Job creation span two distinct objects and are not atomic together.",
}

// PrepareCronJobTriggerOptions configures reviewed named Job preparation from a CronJob.
type PrepareCronJobTriggerOptions struct {
	// JobName optionally fixes the Job name. When empty, Prepare selects a
	// valid deterministic name derived from the CronJob identity and Submission.
	JobName string
	// Submission identifies one reviewed trigger attempt and is written to
	// CronJobSubmissionAnnotation for recovery. When empty, Prepare generates a
	// random token.
	Submission string
}

// PreparedCronJobTrigger holds the exact Job payload and non-template binding
// data produced at preview time. Job and DigestMaterial are excluded from JSON
// serialization so raw templates do not leak into wire or Hub contracts.
type PreparedCronJobTrigger struct {
	Source         CronJobSource              `json:"source"`
	JobName        string                     `json:"jobName"`
	Submission     string                     `json:"submission"`
	Digest         string                     `json:"digest"`
	Atomicity      CrossObjectCreateAtomicity `json:"atomicity"`
	DigestMaterial []byte                     `json:"-"`
	Job            *unstructured.Unstructured `json:"-"`
}

// CronJobTriggerDispatchOptions controls pre-dispatch source verification and dry-run.
type CronJobTriggerDispatchOptions struct {
	// ExpectedSourceResourceVersion optionally requires an exact CronJob
	// resourceVersion on the pre-dispatch re-read. When empty, the re-read still
	// binds UID, non-terminating state, and the recomputed Job digest so
	// status-only CronJob updates do not cause spurious conflicts.
	ExpectedSourceResourceVersion string
	// SkipSourceReverify skips the pre-dispatch CronJob GET when the caller
	// already re-read and verified the CronJob immediately beforehand.
	SkipSourceReverify bool
	// DryRun sends the Create with server dry-run without persisting a Job.
	DryRun bool
}

// CronJobTriggerResult reports the outcome of dispatching a prepared CronJob Job.
type CronJobTriggerResult struct {
	Source     CronJobSource              `json:"source"`
	Namespace  string                     `json:"namespace"`
	JobName    string                     `json:"jobName"`
	UID        types.UID                  `json:"uid,omitempty"`
	Submission string                     `json:"submission"`
	Created    bool                       `json:"created"`
	Recovered  bool                       `json:"recovered,omitempty"`
	Atomicity  CrossObjectCreateAtomicity `json:"atomicity"`
	Job        *unstructured.Unstructured `json:"-"`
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

func manualJobNamePrefix(cronJobName string, indexRoom, suffixLen int) string {
	const suffix = "-manual-"
	maxBase := validation.LabelValueMaxLength - suffixLen - indexRoom
	if indexRoom > 0 {
		cronJobName = strings.ReplaceAll(cronJobName, ".", "-")
	}
	if len(cronJobName)+len(suffix) > maxBase {
		cut := maxBase - len(suffix)
		if cut < 0 {
			cut = 0
		}
		cronJobName = strings.TrimRight(cronJobName[:cut], "-.")
	}
	if cronJobName == "" {
		return "job-manual-"
	}
	return cronJobName + suffix
}

func deterministicCronJobJobName(namespace, cronJobName string, cronJobUID types.UID, indexRoom int, submission string) string {
	sum := sha256.Sum256([]byte(namespace + "\x00" + cronJobName + "\x00" + string(cronJobUID) + "\x00" + submission))
	suffix := hex.EncodeToString(sum[:cronJobAutoNameSuffixLen/2])
	return manualJobNamePrefix(cronJobName, indexRoom, cronJobAutoNameSuffixLen) + suffix
}

// buildCronJobJob constructs the batch/v1 Job payload from a CronJob. Both the
// legacy manual TriggerCronJobNamed helper and the reviewed preparation path
// call this builder so naming, Indexed constraints, labels, annotations, and
// ownerReferences stay identical.
func buildCronJobJob(cronJob *unstructured.Unstructured, namespace, cronJobName, jobName, submission string) (*unstructured.Unstructured, int, error) {
	if cronJob == nil {
		return nil, 0, fmt.Errorf("cronjob is required")
	}
	if namespace == "" {
		namespace = cronJob.GetNamespace()
	}
	if cronJobName == "" {
		cronJobName = cronJob.GetName()
	}

	jobTemplate, found, err := unstructured.NestedMap(cronJob.Object, "spec", "jobTemplate")
	if err != nil {
		return nil, 0, fmt.Errorf("failed to get job template from cronjob %s/%s: %w", namespace, cronJobName, err)
	}
	if !found {
		return nil, 0, fmt.Errorf("cronjob %s/%s has no spec.jobTemplate", namespace, cronJobName)
	}
	jobSpec, _, _ := unstructured.NestedMap(jobTemplate, "spec")
	indexRoom := indexSuffixLength(jobSpec)
	if jobName != "" {
		if err := validateCronJobJobName(jobName, indexRoom); err != nil {
			return nil, 0, err
		}
	}

	annotations := map[string]any{
		"cronjob.kubernetes.io/instantiate": "manual",
	}
	if submission != "" {
		annotations[CronJobSubmissionAnnotation] = submission
	}

	apiVersion := cronJob.GetAPIVersion()
	if apiVersion == "" {
		apiVersion = "batch/v1"
	}
	kind := cronJob.GetKind()
	if kind == "" {
		kind = "CronJob"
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
			return nil, 0, fmt.Errorf("failed to set job spec: %w", err)
		}
	}
	if labels, found, _ := unstructured.NestedStringMap(jobTemplate, "metadata", "labels"); found {
		copied := make(map[string]string, len(labels))
		for k, v := range labels {
			copied[k] = v
		}
		if err := unstructured.SetNestedStringMap(job.Object, copied, "metadata", "labels"); err != nil {
			return nil, 0, fmt.Errorf("failed to set job labels: %w", err)
		}
	}

	return job, indexRoom, nil
}

type cronJobDigestEnvelope struct {
	SourceNamespace  string         `json:"sourceNamespace"`
	SourceName       string         `json:"sourceName"`
	SourceUID        types.UID      `json:"sourceUID"`
	SourceAPIVersion string         `json:"sourceAPIVersion"`
	SourceKind       string         `json:"sourceKind"`
	Submission       string         `json:"submission"`
	Job              map[string]any `json:"job"`
}

func cronJobSourceFromObject(cronJob *unstructured.Unstructured) CronJobSource {
	suspended, _, _ := unstructured.NestedBool(cronJob.Object, "spec", "suspend")
	schedule, _, _ := unstructured.NestedString(cronJob.Object, "spec", "schedule")
	apiVersion := cronJob.GetAPIVersion()
	if apiVersion == "" {
		apiVersion = "batch/v1"
	}
	kind := cronJob.GetKind()
	if kind == "" {
		kind = "CronJob"
	}
	return CronJobSource{
		Namespace:       cronJob.GetNamespace(),
		Name:            cronJob.GetName(),
		UID:             cronJob.GetUID(),
		ResourceVersion: cronJob.GetResourceVersion(),
		Generation:      cronJob.GetGeneration(),
		APIVersion:      apiVersion,
		Kind:            kind,
		Suspended:       suspended,
		Schedule:        schedule,
	}
}

func cronJobTriggerDigest(source CronJobSource, submission string, job *unstructured.Unstructured) ([]byte, string, error) {
	material, err := json.Marshal(cronJobDigestEnvelope{
		SourceNamespace:  source.Namespace,
		SourceName:       source.Name,
		SourceUID:        source.UID,
		SourceAPIVersion: source.APIVersion,
		SourceKind:       source.Kind,
		Submission:       submission,
		Job:              job.Object,
	})
	if err != nil {
		return nil, "", fmt.Errorf("marshal cronjob trigger digest material: %w", err)
	}
	sum := sha256.Sum256(material)
	return material, hex.EncodeToString(sum[:]), nil
}

// BuildCronJobTrigger prepares a reviewed named Job payload and stable digest
// material directly from a fetched CronJob object.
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

	jobName := strings.TrimSpace(opts.JobName)
	if jobName != "" {
		if err := ValidateJobName(jobName); err != nil {
			return nil, err
		}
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

	jobTemplate, found, err := unstructured.NestedMap(cronJob.Object, "spec", "jobTemplate")
	if err != nil {
		return nil, fmt.Errorf("failed to get job template from cronjob %s/%s: %w", cronJob.GetNamespace(), cronJob.GetName(), err)
	}
	if !found {
		return nil, fmt.Errorf("cronjob %s/%s has no spec.jobTemplate", cronJob.GetNamespace(), cronJob.GetName())
	}
	jobSpec, _, _ := unstructured.NestedMap(jobTemplate, "spec")
	indexRoom := indexSuffixLength(jobSpec)

	if jobName == "" {
		jobName = deterministicCronJobJobName(cronJob.GetNamespace(), cronJob.GetName(), cronJob.GetUID(), indexRoom, submission)
	}

	job, _, err := buildCronJobJob(cronJob, cronJob.GetNamespace(), cronJob.GetName(), jobName, submission)
	if err != nil {
		return nil, err
	}

	source := cronJobSourceFromObject(cronJob)
	material, digest, err := cronJobTriggerDigest(source, submission, job)
	if err != nil {
		return nil, err
	}

	return &PreparedCronJobTrigger{
		Source:         source,
		JobName:        jobName,
		Submission:     submission,
		Digest:         digest,
		Atomicity:      CronJobTriggerAtomicity,
		DigestMaterial: material,
		Job:            job,
	}, nil
}

// PrepareCronJobTrigger reads the live CronJob and builds the reviewed named
// Job payload, deterministic name/provenance, source identity, and digest material.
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
	if m.dynClient == nil {
		return nil, fmt.Errorf("dynamic client not initialized")
	}
	cronJobGVR, ok, err := m.workloadGVR("cronjobs")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("cronjobs resource not found")
	}

	cronJob, err := m.dynClient.Resource(cronJobGVR).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to get cronjob: %w", err)
	}
	return BuildCronJobTrigger(cronJob, opts)
}

func validatePreparedCronJobTrigger(prepared *PreparedCronJobTrigger) error {
	if prepared == nil || prepared.Job == nil {
		return fmt.Errorf("prepared cronjob trigger and job payload are required")
	}
	if prepared.Source.Namespace == "" || prepared.Source.Name == "" || prepared.Source.UID == "" {
		return fmt.Errorf("prepared cronjob source identity (namespace, name, uid) is required")
	}
	if err := ValidateJobName(prepared.JobName); err != nil {
		return err
	}
	if err := ValidateCronJobSubmission(prepared.Submission); err != nil {
		return err
	}
	if prepared.Digest == "" {
		return fmt.Errorf("prepared cronjob trigger digest is required")
	}
	if prepared.Job.GetName() != prepared.JobName || prepared.Job.GetGenerateName() != "" {
		return fmt.Errorf("prepared job payload must carry the exact preselected name %q without generateName", prepared.JobName)
	}
	if prepared.Job.GetNamespace() != prepared.Source.Namespace {
		return fmt.Errorf("prepared job namespace %q does not match cronjob namespace %q", prepared.Job.GetNamespace(), prepared.Source.Namespace)
	}
	if prepared.Job.GetAnnotations()[CronJobSubmissionAnnotation] != prepared.Submission {
		return fmt.Errorf("prepared job payload is missing matching submission provenance annotation")
	}
	_, digest, err := cronJobTriggerDigest(prepared.Source, prepared.Submission, prepared.Job)
	if err != nil {
		return err
	}
	if digest != prepared.Digest {
		return fmt.Errorf("prepared job payload does not match prepared digest")
	}
	return nil
}

func matchesPreparedCronJobProvenance(job *unstructured.Unstructured, prepared *PreparedCronJobTrigger) bool {
	if job == nil || prepared == nil {
		return false
	}
	if job.GetNamespace() != prepared.Source.Namespace || job.GetName() != prepared.JobName {
		return false
	}
	if job.GetAnnotations()[CronJobSubmissionAnnotation] != prepared.Submission {
		return false
	}
	for _, ref := range job.GetOwnerReferences() {
		if ref.UID == prepared.Source.UID &&
			ref.Name == prepared.Source.Name &&
			ref.Kind == prepared.Source.Kind &&
			ref.Controller != nil && *ref.Controller {
			return true
		}
	}
	return false
}

// LookupPreparedCronJobJob checks whether the preselected Job already exists and
// distinguishes a confirmed previously created Job (matching both submission
// provenance and CronJob controller ownership) from a name occupied by another
// Job (ErrJobNameOccupied). Returns (nil, false, nil) when no Job exists yet.
func (m *WorkloadManager) LookupPreparedCronJobJob(ctx context.Context, prepared *PreparedCronJobTrigger) (*CronJobTriggerResult, bool, error) {
	if err := validatePreparedCronJobTrigger(prepared); err != nil {
		return nil, false, err
	}
	if m.dynClient == nil {
		return nil, false, fmt.Errorf("dynamic client not initialized")
	}
	jobGVR, ok, err := m.workloadGVR("jobs")
	if err != nil {
		return nil, false, err
	}
	if !ok {
		return nil, false, fmt.Errorf("jobs resource not found")
	}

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
		Created:    false,
		Recovered:  true,
		Atomicity:  CronJobTriggerAtomicity,
		Job:        existing,
	}, true, nil
}

// CreatePreparedCronJobJob creates the exact prepared Job after re-reading and
// binding the source CronJob (unless SkipSourceReverify is set).
//
// Atomicity boundary: Job creation with a fixed name is atomic with respect to
// Job name uniqueness, so at most one Job with prepared.JobName can be created.
// Re-reading the CronJob and creating the Job are two separate API calls against
// distinct objects and are NOT atomic together; a concurrent CronJob edit or
// deletion can land between the check and Create. The created Job still carries
// the exact reviewed payload prepared before dispatch.
//
// On AlreadyExists (or when retrying after a lost response even if the source
// CronJob later changed), provenance verification distinguishes a confirmed
// previously created Job (Recovered=true, Created=false) from a name collision
// with an unrelated Job (ErrJobNameOccupied).
func (m *WorkloadManager) CreatePreparedCronJobJob(ctx context.Context, prepared *PreparedCronJobTrigger, opts CronJobTriggerDispatchOptions) (*CronJobTriggerResult, error) {
	if err := validatePreparedCronJobTrigger(prepared); err != nil {
		return nil, err
	}
	if m.dynClient == nil {
		return nil, fmt.Errorf("dynamic client not initialized")
	}

	if !opts.SkipSourceReverify {
		if err := m.verifyCronJobTriggerSource(ctx, prepared, opts.ExpectedSourceResourceVersion); err != nil {
			if !opts.DryRun && (errors.Is(err, ErrCronJobChanged) || errors.Is(err, ErrWorkloadTerminating) || apierrors.IsNotFound(err)) {
				if recovered, found, lookupErr := m.LookupPreparedCronJobJob(ctx, prepared); lookupErr == nil && found {
					return recovered, nil
				}
			}
			return nil, err
		}
	}

	jobGVR, ok, err := m.workloadGVR("jobs")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("jobs resource not found")
	}

	createOpts := metav1.CreateOptions{}
	if opts.DryRun {
		createOpts.DryRun = []string{metav1.DryRunAll}
	}
	created, err := m.dynClient.Resource(jobGVR).Namespace(prepared.Source.Namespace).Create(ctx, prepared.Job.DeepCopy(), createOpts)
	if err == nil {
		var uid types.UID
		if !opts.DryRun {
			uid = created.GetUID()
		}
		return &CronJobTriggerResult{
			Source:     prepared.Source,
			Namespace:  created.GetNamespace(),
			JobName:    created.GetName(),
			UID:        uid,
			Submission: prepared.Submission,
			Created:    true,
			Recovered:  false,
			Atomicity:  CronJobTriggerAtomicity,
			Job:        created,
		}, nil
	}

	if apierrors.IsAlreadyExists(err) {
		existing, getErr := m.dynClient.Resource(jobGVR).Namespace(prepared.Source.Namespace).Get(ctx, prepared.JobName, metav1.GetOptions{})
		if getErr != nil {
			return nil, fmt.Errorf("job %s/%s: %w (%w)", prepared.Source.Namespace, prepared.JobName, ErrCronJobProvenanceUnchecked, getErr)
		}
		if matchesPreparedCronJobProvenance(existing, prepared) {
			return &CronJobTriggerResult{
				Source:     prepared.Source,
				Namespace:  existing.GetNamespace(),
				JobName:    existing.GetName(),
				UID:        existing.GetUID(),
				Submission: prepared.Submission,
				Created:    false,
				Recovered:  true,
				Atomicity:  CronJobTriggerAtomicity,
				Job:        existing,
			}, nil
		}
		return nil, fmt.Errorf("job %s/%s: %w", prepared.Source.Namespace, prepared.JobName, ErrJobNameOccupied)
	}

	return nil, fmt.Errorf("failed to create job: %w", err)
}

func (m *WorkloadManager) verifyCronJobTriggerSource(ctx context.Context, prepared *PreparedCronJobTrigger, expectedRV string) error {
	cronJobGVR, ok, err := m.workloadGVR("cronjobs")
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("cronjobs resource not found")
	}
	live, err := m.dynClient.Resource(cronJobGVR).Namespace(prepared.Source.Namespace).Get(ctx, prepared.Source.Name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("failed to re-read cronjob: %w", err)
	}
	if !live.GetDeletionTimestamp().IsZero() {
		return fmt.Errorf("CronJob %s/%s: %w", live.GetNamespace(), live.GetName(), ErrWorkloadTerminating)
	}
	if live.GetUID() != prepared.Source.UID {
		return fmt.Errorf("CronJob %s/%s UID changed: %w", live.GetNamespace(), live.GetName(), ErrCronJobChanged)
	}
	if expectedRV != "" && live.GetResourceVersion() != expectedRV {
		return fmt.Errorf("CronJob %s/%s resourceVersion changed: %w", live.GetNamespace(), live.GetName(), ErrCronJobChanged)
	}
	rebuilt, err := BuildCronJobTrigger(live, PrepareCronJobTriggerOptions{
		JobName:    prepared.JobName,
		Submission: prepared.Submission,
	})
	if err != nil {
		return fmt.Errorf("CronJob %s/%s template is no longer valid (%v): %w", live.GetNamespace(), live.GetName(), err, ErrCronJobChanged)
	}
	if rebuilt.Digest != prepared.Digest {
		return fmt.Errorf("CronJob %s/%s jobTemplate changed: %w", live.GetNamespace(), live.GetName(), ErrCronJobChanged)
	}
	return nil
}
