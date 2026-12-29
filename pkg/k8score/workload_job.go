package k8score

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

var (
	// ErrJobRerunConflict: the Job's current state rules a re-run out for now.
	ErrJobRerunConflict = errors.New("job cannot be re-run now")
	// ErrJobRerunUnsupported: the Job can never be re-run from its own spec.
	ErrJobRerunUnsupported = errors.New("job cannot be re-run")
)

// JobRerunRefusal is why a Job was not re-run. Its text is shown as is.
type JobRerunRefusal struct {
	Reason string
	kind   error
}

func (e *JobRerunRefusal) Error() string { return e.Reason }
func (e *JobRerunRefusal) Unwrap() error { return e.kind }

// The Job controller sets these on the Pod template and the API server refuses
// a new Job that carries another Job's values.
var jobControllerTemplateLabels = []string{
	"controller-uid", "job-name",
	"batch.kubernetes.io/controller-uid", "batch.kubernetes.io/job-name",
}

// Metadata that ties the original Job to whatever applied it. On the copy it
// would make Helm, Argo CD or Flux treat a one-off run as theirs, and prune it.
var jobManagerMetadataPrefixes = []string{
	"argocd.argoproj.io/", "helm.sh/", "meta.helm.sh/",
	"kustomize.toolkit.fluxcd.io/", "helm.toolkit.fluxcd.io/",
	"kubectl.kubernetes.io/", "batch.kubernetes.io/",
	// Written on the Job by the Radar action that created it.
	"radar.skyhook.io/execution-id", "radar.skyhook.io/action-provenance",
}

const rerunOfLabel = "radarhq.io/rerun-of"

// QueuedByKueue reports whether a Job was submitted through Kueue, which owns
// spec.suspend and rewrites the Pod template when it admits the Job.
func QueuedByKueue(job metav1.Object) bool {
	const prebuilt = "kueue.x-k8s.io/prebuilt-workload-name"
	labels := job.GetLabels()
	return labels["kueue.x-k8s.io/queue-name"] != "" || labels[prebuilt] != "" || job.GetAnnotations()[prebuilt] != ""
}

var rerunSuffix = regexp.MustCompile(`-rerun-[a-z0-9]{5}$`)

// BuildJobRerun returns a new Job that runs a finished Job's spec again. A Job
// cannot be restarted in place: its Pod template is immutable and a finished
// one stays finished.
func BuildJobRerun(job *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	if job.GetDeletionTimestamp() != nil {
		return nil, &JobRerunRefusal{"the Job is being deleted", ErrJobRerunConflict}
	}
	spec, found, err := unstructured.NestedMap(job.Object, "spec")
	if err != nil || !found {
		return nil, fmt.Errorf("job %s/%s has no readable spec", job.GetNamespace(), job.GetName())
	}
	if !jobFinished(job) {
		// Kueue suspends a Job until it admits it, so resuming is not the user's step.
		if suspended, _, _ := unstructured.NestedBool(spec, "suspend"); suspended && !QueuedByKueue(job) {
			return nil, &JobRerunRefusal{"the Job is suspended; resume it instead", ErrJobRerunConflict}
		}
		return nil, &JobRerunRefusal{"the Job has not finished", ErrJobRerunConflict}
	}
	// A hand-written selector would match the original's Pods too.
	if manual, _, _ := unstructured.NestedBool(spec, "manualSelector"); manual {
		return nil, &JobRerunRefusal{"the Job sets its own Pod selector, so a copy would clash with it", ErrJobRerunUnsupported}
	}
	if managedBy, _, _ := unstructured.NestedString(spec, "managedBy"); managedBy != "" && managedBy != batchv1.JobControllerName {
		return nil, &JobRerunRefusal{fmt.Sprintf("the Job is run by %s; run it again from there", managedBy), ErrJobRerunUnsupported}
	}
	// The template still carries the node selectors and tolerations of the last
	// admission, and Kueue refuses to admit a copy whose new ones differ.
	if QueuedByKueue(job) {
		return nil, &JobRerunRefusal{"the Job was queued by Kueue, which changed its settings; submit it again instead", ErrJobRerunUnsupported}
	}

	rerun := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "batch/v1", "kind": "Job"}}
	rerun.SetNamespace(job.GetNamespace())
	rerun.SetGenerateName(jobGenerateName(rerunSuffix.ReplaceAllString(job.GetName(), ""), "-rerun-", indexSuffixLength(spec)))

	annotations := withoutManagerMetadata(job.GetAnnotations())
	labels := withoutManagerMetadata(job.GetLabels())
	for _, key := range jobControllerTemplateLabels {
		delete(labels, key)
	}
	delete(labels, "app.kubernetes.io/managed-by")
	delete(labels, "app.kubernetes.io/instance")
	// The API server gives a Job without labels its Pod template's, which would
	// bring back the instance label Argo CD tracks by.
	labels[rerunOfLabel] = job.GetName()

	if owner := metav1.GetControllerOf(job); owner != nil {
		if owner.Kind != "CronJob" || !strings.HasPrefix(owner.APIVersion, "batch/") {
			return nil, &JobRerunRefusal{fmt.Sprintf("the Job is run by %s %s; run it again from there", owner.Kind, owner.Name), ErrJobRerunUnsupported}
		}
		// blockOwnerDeletion needs update on the CronJob's finalizers, which
		// someone allowed only to create Jobs does not have.
		owner.BlockOwnerDeletion = nil
		rerun.SetOwnerReferences([]metav1.OwnerReference{*owner})
		annotations["cronjob.kubernetes.io/instantiate"] = "manual"
	}
	rerun.SetLabels(labels)
	if len(annotations) > 0 {
		rerun.SetAnnotations(annotations)
	}

	spec = runtime.DeepCopyJSON(spec)
	delete(spec, "selector")
	delete(spec, "manualSelector")
	delete(spec, "suspend")
	for _, key := range jobControllerTemplateLabels {
		unstructured.RemoveNestedField(spec, "template", "metadata", "labels", key)
	}
	unstructured.RemoveNestedField(spec, "template", "metadata", "creationTimestamp")
	rerun.Object["spec"] = spec
	return rerun, nil
}

// RerunJob creates a new Job from the finished one with this uid, so a Job
// recreated under the same name since it was chosen is not run.
func (m *WorkloadManager) RerunJob(ctx context.Context, namespace, name, uid string) (*unstructured.Unstructured, error) {
	if m.dynClient == nil {
		return nil, fmt.Errorf("dynamic client not initialized")
	}
	gvr, ok, err := m.workloadGVR("jobs")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("jobs resource is not available")
	}
	jobs := m.dynClient.Resource(gvr).Namespace(namespace)
	job, err := jobs.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to get job: %w", err)
	}
	if string(job.GetUID()) != uid {
		return nil, &JobRerunRefusal{"the Job was replaced since you selected it", ErrJobRerunConflict}
	}
	rerun, err := BuildJobRerun(job)
	if err != nil {
		return nil, err
	}
	// The API server names the copy, so a resent create would run the Job twice.
	created, err := jobs.Create(WithSingleAttemptWrite(ctx), rerun, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to create job: %w", err)
	}
	return created, nil
}

func jobFinished(job *unstructured.Unstructured) bool {
	conditions, _, _ := unstructured.NestedSlice(job.Object, "status", "conditions")
	for _, c := range conditions {
		condition, _ := c.(map[string]any)
		if condition["status"] == "True" && (condition["type"] == "Complete" || condition["type"] == "Failed") {
			return true
		}
	}
	return false
}

func withoutManagerMetadata(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
next:
	for key, value := range in {
		for _, prefix := range jobManagerMetadataPrefixes {
			if strings.HasPrefix(key, prefix) {
				continue next
			}
		}
		out[key] = value
	}
	return out
}
