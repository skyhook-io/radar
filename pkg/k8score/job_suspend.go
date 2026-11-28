package k8score

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/skyhook-io/radar/pkg/jobset"
	"github.com/skyhook-io/radar/pkg/workloadrestart"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
)

const (
	// KueueQueueNameLabel marks a Job queued by Kueue. Kueue can also manage
	// unlabelled Jobs when configured to, which the owned-Workload check catches.
	KueueQueueNameLabel = "kueue.x-k8s.io/queue-name"

	kueueAPIGroup          = "kueue.x-k8s.io"
	kueueWorkloadsResource = "workloads"
)

var (
	// Package vars so tests can exercise pagination and over-budget refusals cheaply.
	kueueWorkloadScanLimit = 5000
	kueueWorkloadPageSize  = 500

	batchV1JobsGVR = schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}

	ErrJobTerminal             = errors.New("job has already completed or failed")
	ErrJobJobSetManaged        = errors.New("job is managed by a JobSet")
	ErrJobKueueManaged         = errors.New("job is managed by Kueue")
	ErrJobKueueCheckIncomplete = errors.New("cannot verify whether Kueue manages this job")
	ErrJobUIDMismatch          = errors.New("job UID does not match the target")
	ErrJobSuspendNotStored     = errors.New("Kubernetes did not store the requested spec.suspend value")
)

// KueueWorkloadAPIState reports what trusted discovery knows about Kueue's
// Workload API on the cluster. The zero value is unknown and fails closed.
type KueueWorkloadAPIState string

const (
	KueueWorkloadAPIUnknown KueueWorkloadAPIState = ""
	KueueWorkloadAPIAbsent  KueueWorkloadAPIState = "absent"
	KueueWorkloadAPIServed  KueueWorkloadAPIState = "served"
)

// KueueWorkloadAPI carries the caller-resolved state of kueue.x-k8s.io
// Workloads so SetJobSuspended never guesses discovery state or widens identity.
type KueueWorkloadAPI struct {
	State KueueWorkloadAPIState
	GVR   schema.GroupVersionResource
}

// JobSuspendRequest targets one live batch/v1 Job for suspend or resume.
type JobSuspendRequest struct {
	Namespace       string
	Name            string
	Suspend         bool
	UID             types.UID
	ResourceVersion string
	Kueue           KueueWorkloadAPI
}

// JobObservedStatus reports the Job's status fields observed at read/patch time,
// kept separate from API-server admission of spec.suspend.
type JobObservedStatus struct {
	ActivePods      int64  `json:"activePods"`
	TerminatingPods *int64 `json:"terminatingPods,omitempty"`
	SucceededPods   int64  `json:"succeededPods"`
	FailedPods      int64  `json:"failedPods"`
	Suspended       *bool  `json:"suspended,omitempty"`
}

// JobSuspendResult reports API-server admission of spec.suspend separately from
// asynchronous Job controller Pod termination or completion.
type JobSuspendResult struct {
	Namespace       string            `json:"namespace"`
	Name            string            `json:"name"`
	UID             types.UID         `json:"uid"`
	ResourceVersion string            `json:"resourceVersion"`
	Generation      int64             `json:"generation"`
	Suspended       bool              `json:"suspended"`
	Changed         bool              `json:"changed"`
	PatchAdmitted   bool              `json:"patchAdmitted"`
	ObservedStatus  JobObservedStatus `json:"observedStatus"`
}

// CheckJobSuspendable checks local, read-only Job guards (identity, deletion,
// terminal conditions, JobSet controller ownership, and the Kueue queue label).
// Full Kueue verification for unlabelled Jobs also requires checking
// same-namespace owned Workloads.
func CheckJobSuspendable(job *unstructured.Unstructured) error {
	if job == nil {
		return errors.New("job is required")
	}
	if !job.GetDeletionTimestamp().IsZero() {
		return fmt.Errorf("Job %s/%s: %w", job.GetNamespace(), job.GetName(), ErrWorkloadTerminating)
	}
	if reason, terminal := jobTerminalState(job); terminal {
		return fmt.Errorf("Job %s/%s (%s): %w", job.GetNamespace(), job.GetName(), reason, ErrJobTerminal)
	}
	if owner := jobset.ControllerOwner(job); owner != nil {
		return fmt.Errorf("Job %s/%s is controlled by JobSet %s: %w", job.GetNamespace(), job.GetName(), owner.Name, ErrJobJobSetManaged)
	}
	if _, ok := job.GetLabels()[KueueQueueNameLabel]; ok {
		return fmt.Errorf("Job %s/%s carries %s: %w", job.GetNamespace(), job.GetName(), KueueQueueNameLabel, ErrJobKueueManaged)
	}
	return nil
}

// SetJobSuspended sets only spec.suspend on a live batch/v1 Job using the
// caller's dynamic client with UID and resourceVersion preconditions.
func SetJobSuspended(ctx context.Context, client dynamic.Interface, req JobSuspendRequest) (JobSuspendResult, error) {
	if client == nil {
		return JobSuspendResult{}, errors.New("dynamic client not initialized")
	}
	if req.Namespace == "" || req.Name == "" {
		return JobSuspendResult{}, errors.New("job namespace and name are required")
	}

	jobs := client.Resource(batchV1JobsGVR).Namespace(req.Namespace)
	live, err := jobs.Get(ctx, req.Name, metav1.GetOptions{})
	if err != nil {
		return JobSuspendResult{}, err
	}
	if err := validateLiveJobIdentity(live, req); err != nil {
		return JobSuspendResult{}, err
	}
	if err := CheckJobSuspendable(live); err != nil {
		return JobSuspendResult{}, err
	}
	if err := checkUnlabelledJobKueueOwnership(ctx, client, req.Kueue, req.Namespace, live.GetUID(), kueueWorkloadScanLimit); err != nil {
		return JobSuspendResult{}, err
	}

	currentSuspended, err := readJobSuspend(live)
	if err != nil {
		return JobSuspendResult{}, err
	}
	if currentSuspended == req.Suspend {
		return buildJobSuspendResult(live, currentSuspended, false, false), nil
	}

	body, err := json.Marshal(map[string]any{
		"metadata": map[string]any{
			"uid":             string(live.GetUID()),
			"resourceVersion": live.GetResourceVersion(),
		},
		"spec": map[string]any{
			"suspend": req.Suspend,
		},
	})
	if err != nil {
		return JobSuspendResult{}, err
	}

	updated, err := jobs.Patch(ctx, req.Name, types.MergePatchType, body, metav1.PatchOptions{})
	if err != nil {
		if workloadrestart.IsImmutableUID(err) {
			return JobSuspendResult{}, fmt.Errorf("Job %s/%s: %w: %w", req.Namespace, req.Name, ErrJobUIDMismatch, err)
		}
		return JobSuspendResult{}, err
	}
	if updated == nil || updated.GetUID() != live.GetUID() {
		return JobSuspendResult{}, fmt.Errorf("Job %s/%s: %w", req.Namespace, req.Name, ErrJobUIDMismatch)
	}
	if updated.GetName() != req.Name || updated.GetNamespace() != req.Namespace || updated.GetKind() != "Job" {
		return JobSuspendResult{}, fmt.Errorf("Job %s/%s: %w (returned unexpected resource identity)", req.Namespace, req.Name, ErrJobSuspendNotStored)
	}
	storedSuspended, err := readJobSuspend(updated)
	if err != nil {
		return JobSuspendResult{}, fmt.Errorf("Job %s/%s: %w: %v", req.Namespace, req.Name, ErrJobSuspendNotStored, err)
	}
	if storedSuspended != req.Suspend {
		return buildJobSuspendResult(updated, storedSuspended, false, false), fmt.Errorf("Job %s/%s: %w (got %t)", req.Namespace, req.Name, ErrJobSuspendNotStored, storedSuspended)
	}

	return buildJobSuspendResult(updated, storedSuspended, true, true), nil
}

func validateLiveJobIdentity(job *unstructured.Unstructured, req JobSuspendRequest) error {
	if job == nil || job.GetUID() == "" || job.GetResourceVersion() == "" ||
		job.GetName() != req.Name || job.GetNamespace() != req.Namespace ||
		job.GetKind() != "Job" || (job.GetAPIVersion() != "" && job.GetAPIVersion() != "batch/v1") {
		return fmt.Errorf("Job %s/%s: Kubernetes returned a resource without the expected batch/v1 Job identity", req.Namespace, req.Name)
	}
	if req.UID != "" && job.GetUID() != req.UID {
		return fmt.Errorf("Job %s/%s: %w (expected %s, got %s)", req.Namespace, req.Name, ErrJobUIDMismatch, req.UID, job.GetUID())
	}
	if req.ResourceVersion != "" && job.GetResourceVersion() != req.ResourceVersion {
		return apierrors.NewConflict(batchV1JobsGVR.GroupResource(), req.Name,
			fmt.Errorf("resourceVersion changed from %s to %s", req.ResourceVersion, job.GetResourceVersion()))
	}
	return nil
}

func checkUnlabelledJobKueueOwnership(ctx context.Context, client dynamic.Interface, api KueueWorkloadAPI, namespace string, jobUID types.UID, maxItems int) error {
	switch api.State {
	case KueueWorkloadAPIAbsent:
		return nil
	case KueueWorkloadAPIServed:
		if api.GVR.Group != kueueAPIGroup || api.GVR.Resource != kueueWorkloadsResource || api.GVR.Version == "" {
			return fmt.Errorf("%w: invalid Kueue Workload resource mapping %s", ErrJobKueueCheckIncomplete, api.GVR.String())
		}
	default:
		return fmt.Errorf("%w: Kueue Workload API availability is unknown", ErrJobKueueCheckIncomplete)
	}

	workloads := client.Resource(api.GVR).Namespace(namespace)
	opts := metav1.ListOptions{}
	scanned := 0
	for {
		remaining := maxItems - scanned
		limit := min(kueueWorkloadPageSize, remaining+1)
		opts.Limit = int64(limit)
		page, err := workloads.List(ctx, opts)
		if err != nil {
			return fmt.Errorf("%w: failed to list same-namespace Kueue Workloads: %w", ErrJobKueueCheckIncomplete, err)
		}
		if page == nil {
			return fmt.Errorf("%w: empty response listing Kueue Workloads", ErrJobKueueCheckIncomplete)
		}
		for i := range page.Items {
			item := &page.Items[i]
			if item.GetNamespace() != namespace {
				continue
			}
			if ref := metav1.GetControllerOf(item); ref != nil && ref.UID == jobUID {
				return fmt.Errorf("Job %s/%s owns Kueue Workload %s: %w", namespace, jobUID, item.GetName(), ErrJobKueueManaged)
			}
		}
		scanned += len(page.Items)
		if scanned > maxItems {
			return fmt.Errorf("%w: %w", ErrJobKueueCheckIncomplete, ErrResourceListTooLarge)
		}
		nextContinue := page.GetContinue()
		if nextContinue == "" {
			return nil
		}
		if nextContinue == opts.Continue {
			return fmt.Errorf("%w: repeated continuation token listing Kueue Workloads", ErrJobKueueCheckIncomplete)
		}
		opts.Continue = nextContinue
	}
}

func jobTerminalState(job *unstructured.Unstructured) (string, bool) {
	if completionTime, found, _ := unstructured.NestedString(job.Object, "status", "completionTime"); found && strings.TrimSpace(completionTime) != "" {
		return "completed", true
	}
	raw, found, err := unstructured.NestedSlice(job.Object, "status", "conditions")
	if err != nil || !found {
		return "", false
	}
	for _, entry := range raw {
		cond, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		status, _ := cond["status"].(string)
		if status != "True" {
			continue
		}
		condType, _ := cond["type"].(string)
		switch condType {
		case "Complete":
			return "completed", true
		case "Failed":
			return "failed", true
		case "SuccessCriteriaMet":
			return "success criteria met", true
		case "FailureTarget":
			return "failure target", true
		}
	}
	return "", false
}

func readJobSuspend(job *unstructured.Unstructured) (bool, error) {
	v, found, err := unstructured.NestedFieldNoCopy(job.Object, "spec", "suspend")
	if err != nil {
		return false, err
	}
	if !found || v == nil {
		return false, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("unexpected non-boolean spec.suspend on Job %s/%s", job.GetNamespace(), job.GetName())
	}
	return b, nil
}

func readJobObservedStatus(job *unstructured.Unstructured) JobObservedStatus {
	var out JobObservedStatus
	if active, found, err := unstructured.NestedInt64(job.Object, "status", "active"); err == nil && found {
		out.ActivePods = active
	}
	if terminating, found, err := unstructured.NestedInt64(job.Object, "status", "terminating"); err == nil && found {
		v := terminating
		out.TerminatingPods = &v
	}
	if succeeded, found, err := unstructured.NestedInt64(job.Object, "status", "succeeded"); err == nil && found {
		out.SucceededPods = succeeded
	}
	if failed, found, err := unstructured.NestedInt64(job.Object, "status", "failed"); err == nil && found {
		out.FailedPods = failed
	}
	if raw, found, err := unstructured.NestedSlice(job.Object, "status", "conditions"); err == nil && found {
		for _, entry := range raw {
			cond, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			if condType, _ := cond["type"].(string); condType != "Suspended" {
				continue
			}
			switch status, _ := cond["status"].(string); status {
			case "True":
				v := true
				out.Suspended = &v
			case "False":
				v := false
				out.Suspended = &v
			}
		}
	}
	return out
}

func buildJobSuspendResult(job *unstructured.Unstructured, suspended, changed, patchAdmitted bool) JobSuspendResult {
	return JobSuspendResult{
		Namespace:       job.GetNamespace(),
		Name:            job.GetName(),
		UID:             job.GetUID(),
		ResourceVersion: job.GetResourceVersion(),
		Generation:      max(job.GetGeneration(), 0),
		Suspended:       suspended,
		Changed:         changed,
		PatchAdmitted:   patchAdmitted,
		ObservedStatus:  readJobObservedStatus(job),
	}
}
