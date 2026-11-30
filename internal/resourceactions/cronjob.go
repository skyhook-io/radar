package resourceactions

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func init() {
	registerEngineActions(registerCronJobTriggerAction)
}

var batchJobsGVR = schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}

type preparedCronJobTriggerState struct {
	cronJob *unstructured.Unstructured
}

func registerCronJobTriggerAction(e *Engine) error {
	def, err := e.newAction(ActionCronJobTrigger)
	if err != nil {
		return err
	}
	def.Permissions = []Permission{
		{Group: "batch", Resource: "cronjobs", Verb: "get"},
		{Group: "batch", Resource: "jobs", Verb: "get"},
		{Group: "batch", Resource: "jobs", Verb: "create"},
	}
	def.ValidateGuard = requireStrategyGuard(def.ID, PreconditionUIDOnly)

	def.Prepare = func(ctx context.Context, call ActionCall, _ any) (*PreparedAction, error) {
		_, apiVersion, live, uid, err := fetchDynamicTarget(ctx, def, call)
		if err != nil {
			return nil, err
		}
		targetDesc := fmt.Sprintf("CronJob %s/%s", call.Target.Namespace, call.Target.Name)
		if !live.GetDeletionTimestamp().IsZero() {
			return nil, ErrActionNotApplicable(targetDesc+" is terminating", nil)
		}

		templateSnap, cjAPIVersion, cjKind, err := k8score.CronJobTemplateSnapshot(live)
		if err != nil {
			return nil, ErrActionNotApplicable(targetDesc+" does not define a valid spec.jobTemplate", err)
		}

		target := pkgactions.ResolvedTarget{Namespace: call.Target.Namespace, Name: call.Target.Name, UID: uid, APIVersion: apiVersion}
		sourceRef := targetObjectRef(apiVersion, "CronJob", call.Target.Namespace, call.Target.Name, uid)
		changes := []pkgactions.Change{{
			Object:     pkgactions.ObjectRef{APIVersion: "batch/v1", Kind: "Job", Namespace: call.Target.Namespace},
			ChangeType: pkgactions.ChangeTypeCreate,
			Deltas:     []pkgactions.Delta{},
		}}
		return &PreparedAction{
			Target:  target,
			Summary: fmt.Sprintf("Create a manual Job from CronJob %s/%s", call.Target.Namespace, call.Target.Name),
			Changes: changes,
			Preconditions: []Precondition{{
				Object:   sourceRef,
				Strategy: PreconditionUIDOnly,
				UID:      uid,
			}},
			DigestInput: buildDigestInput(def, target, map[string]any{}, changes, map[string]any{
				"cronJobApiVersion": cjAPIVersion,
				"cronJobKind":       cjKind,
				"jobTemplate":       templateSnap,
			}),
			TargetObject: live,
			State:        preparedCronJobTriggerState{cronJob: live.DeepCopy()},
		}, nil
	}

	// Look up the derived Job independently of the CronJob source so replay and
	// /observe recover matching Job receipts even if the CronJob was edited,
	// replaced, or deleted.
	def.Replay = func(ctx context.Context, call ActionCall, digest string, pres []Precondition, executionID string) (EvidenceLookup, error) {
		existing, matched, err := inspectCronJobTriggerEvidence(ctx, def.ID, call, digest, pres[0].UID, executionID)
		if err != nil || !matched {
			return EvidenceLookup{}, err
		}
		return EvidenceLookup{
			Matched: true,
			Result: &ExecuteResult{
				Outcome: pkgactions.OutcomeApplied,
				Effects: singleObjectEffect("batch/v1", "Job", existing),
			},
		}, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, digest string, pres []Precondition, executionID string) (*ExecuteResult, error) {
		st := prepared.State.(preparedCronJobTriggerState)
		sourceUID := pres[0].UID
		jobName := k8score.DeriveCronJobTriggerJobName(call.Target.Namespace, call.Target.Name, executionID)
		provenance := ActionProvenance(def.ID, sourceUID, digest)

		job, err := k8score.BuildCronJobJob(st.cronJob, call.Target.Namespace, call.Target.Name, jobName, k8score.CronJobJobOptions{
			ExtraAnnotations: map[string]string{
				ExecutionIDAnnotation:      executionID,
				ActionProvenanceAnnotation: provenance,
			},
			OmitBlockOwnerDeletion: true,
		})
		if err != nil {
			return nil, ErrActionNotApplicable("failed to build Job from CronJob template: "+err.Error(), err)
		}

		jobDesc := fmt.Sprintf("Job %s/%s", call.Target.Namespace, jobName)
		created, err := call.Client.Resource(batchJobsGVR).Namespace(call.Target.Namespace).Create(ctx, job, metav1.CreateOptions{})
		if err == nil {
			if !matchesCronJobTriggerProvenance(created, call.Target.Namespace, jobName, call.Target.Name, types.UID(sourceUID), executionID, provenance) {
				return nil, ErrDispatchUnknown("Kubernetes created "+jobDesc+" but did not confirm the expected attempt provenance", nil)
			}
			return &ExecuteResult{
				Outcome: pkgactions.OutcomeApplied,
				Effects: singleObjectEffect("batch/v1", "Job", created),
			}, nil
		}

		if apierrors.IsAlreadyExists(err) {
			existing, getErr := call.Client.Resource(batchJobsGVR).Namespace(call.Target.Namespace).Get(ctx, jobName, metav1.GetOptions{})
			if getErr != nil {
				if apierrors.IsUnexpectedServerError(err) {
					return nil, ErrDispatchUnknown("write outcome is unknown; inspect "+jobDesc+" before retrying", getErr)
				}
				return nil, ErrDispatchUnknown("Job "+jobName+" already existed during create and could not be verified", getErr)
			}
			// A matching AlreadyExists Job was created by an earlier/concurrent
			// dispatch; treat it as an unattributed replay based on provenance
			// metadata only (do not attribute the current caller or claim the
			// stored Job spec matches the template).
			if matchesCronJobTriggerProvenance(existing, call.Target.Namespace, jobName, call.Target.Name, types.UID(sourceUID), executionID, provenance) {
				return &ExecuteResult{
					Outcome:  pkgactions.OutcomeApplied,
					Effects:  singleObjectEffect("batch/v1", "Job", existing),
					Replayed: true,
				}, nil
			}
			return nil, ErrExecutionConflict(cronJobTriggerProvenanceConflictMessage(
				existing, call.Target.Namespace, jobName, executionID, provenance,
				jobDesc+" is already occupied by a different attempt or Job",
			))
		}

		return nil, ClassifyPreconditionedWriteError(err, jobDesc)
	}

	return e.Register(def)
}

func inspectCronJobTriggerEvidence(ctx context.Context, id ActionID, call ActionCall, digest, sourceUID, executionID string) (*unstructured.Unstructured, bool, error) {
	jobName := k8score.DeriveCronJobTriggerJobName(call.Target.Namespace, call.Target.Name, executionID)
	jobDesc := fmt.Sprintf("Job %s/%s", call.Target.Namespace, jobName)
	existing, err := call.Client.Resource(batchJobsGVR).Namespace(call.Target.Namespace).Get(ctx, jobName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, false, nil
		}
		return nil, false, ClassifyReadError(err, jobDesc)
	}
	provenance := ActionProvenance(id, sourceUID, digest)
	if !matchesCronJobTriggerProvenance(existing, call.Target.Namespace, jobName, call.Target.Name, types.UID(sourceUID), executionID, provenance) {
		return nil, false, ErrExecutionConflict(cronJobTriggerProvenanceConflictMessage(
			existing, call.Target.Namespace, jobName, executionID, provenance,
			jobDesc+" already exists for a different attempt or workload",
		))
	}
	return existing, true, nil
}

func cronJobTriggerProvenanceConflictMessage(job *unstructured.Unstructured, namespace, jobName, executionID, provenance, defaultMsg string) string {
	if job != nil && job.GetUID() != "" && job.GetNamespace() == namespace && job.GetName() == jobName {
		ann := job.GetAnnotations()
		if ann[ExecutionIDAnnotation] == executionID && ann[ActionProvenanceAnnotation] == provenance {
			return fmt.Sprintf("Job %s/%s has matching attempt annotations but incomplete controller ownerReference provenance", namespace, jobName)
		}
	}
	return defaultMsg
}

// matchesCronJobTriggerProvenance verifies attempt provenance metadata only
// (deterministic name, controller ownerReference, execution-id, and
// action-provenance annotations). It does not verify the stored Job spec.
func matchesCronJobTriggerProvenance(job *unstructured.Unstructured, namespace, jobName, sourceName string, sourceUID types.UID, executionID, provenance string) bool {
	if job == nil || job.GetUID() == "" || job.GetNamespace() != namespace || job.GetName() != jobName {
		return false
	}
	ann := job.GetAnnotations()
	if ann[ExecutionIDAnnotation] != executionID || ann[ActionProvenanceAnnotation] != provenance {
		return false
	}
	for _, ref := range job.GetOwnerReferences() {
		if ref.UID == sourceUID && ref.Name == sourceName && ref.Kind == "CronJob" && ref.Controller != nil && *ref.Controller {
			return true
		}
	}
	return false
}
