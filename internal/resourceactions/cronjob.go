package resourceactions

import (
	"context"
	"fmt"
	"net/http"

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
	key := ActionKey{Group: "batch", Kind: "CronJob", Action: "trigger"}
	id := key.ID()

	def := ActionDefinition{
		Key:              key,
		ActionVersion:    1,
		Family:           FamilyCronJob,
		Scope:            pkgactions.ScopeNamespaced,
		Observe:          true,
		ParametersSchema: pkgactions.EmptyParametersSchema,
		PreviewPermissions: []Permission{
			{Group: "batch", Resource: "cronjobs", Verb: "get"},
		},
		ExecutePermissions: []Permission{
			{Group: "batch", Resource: "jobs", Verb: "get"},
			{Group: "batch", Resource: "jobs", Verb: "create"},
		},
		ValidateGuard: func(pre pkgactions.Precondition) error {
			if pre.Strategy != pkgactions.PreconditionResourceVersion {
				return fmt.Errorf("%s requires %q precondition strategy", id, pkgactions.PreconditionResourceVersion)
			}
			return nil
		},
	}

	def.Prepare = func(ctx context.Context, call ActionCall, _ any) (*PreparedAction, error) {
		gvr, apiVersion, err := def.ResolveTargetGVR(call.ResolveGVR)
		if err != nil {
			return nil, err
		}
		targetDesc := fmt.Sprintf("CronJob %s/%s", call.Target.Namespace, call.Target.Name)
		live, err := call.Client.Resource(gvr).Namespace(call.Target.Namespace).Get(ctx, call.Target.Name, metav1.GetOptions{})
		if err != nil {
			return nil, ClassifyReadError(err, targetDesc)
		}
		uid := string(live.GetUID())
		if call.ExpectedUID != "" && uid != call.ExpectedUID {
			return nil, ErrTargetReplaced(targetDesc + " was replaced after preview")
		}
		if uid == "" {
			return nil, ErrActionNotApplicable(targetDesc+" has no metadata.uid", nil)
		}
		if !live.GetDeletionTimestamp().IsZero() {
			return nil, ErrActionNotApplicable(targetDesc+" is terminating", nil)
		}

		templateSnap, cjAPIVersion, cjKind, err := k8score.CronJobTemplateSnapshot(live)
		if err != nil {
			return nil, ErrActionNotApplicable(targetDesc+" does not define a valid spec.jobTemplate", err)
		}

		sourceRef := pkgactions.ObjectRef{
			APIVersion: apiVersion,
			Kind:       "CronJob",
			Namespace:  call.Target.Namespace,
			Name:       call.Target.Name,
			UID:        uid,
		}
		jobRef := pkgactions.ObjectRef{
			APIVersion: "batch/v1",
			Kind:       "Job",
			Namespace:  call.Target.Namespace,
		}
		return &PreparedAction{
			Target: pkgactions.ResolvedTarget{
				Namespace:  call.Target.Namespace,
				Name:       call.Target.Name,
				UID:        uid,
				APIVersion: apiVersion,
			},
			Summary: fmt.Sprintf("Create a manual Job from CronJob %s/%s", call.Target.Namespace, call.Target.Name),
			Changes: []pkgactions.Change{{
				Object:     jobRef,
				ChangeType: pkgactions.ChangeTypeCreate,
				Deltas:     []pkgactions.Delta{},
			}},
			Preconditions: []pkgactions.Precondition{{
				Object:          sourceRef,
				Strategy:        pkgactions.PreconditionResourceVersion,
				UID:             uid,
				ResourceVersion: live.GetResourceVersion(),
			}},
			DigestInput: pkgactions.DigestInput{
				Version:       pkgactions.ContractVersion,
				ActionID:      id,
				ActionVersion: def.ActionVersion,
				Target: pkgactions.DigestTarget{
					Group:      "batch",
					Kind:       "CronJob",
					Namespace:  call.Target.Namespace,
					Name:       call.Target.Name,
					UID:        uid,
					APIVersion: apiVersion,
				},
				Parameters: map[string]any{},
				Changes: []pkgactions.DigestChange{{
					Object: pkgactions.DigestObject{
						APIVersion: "batch/v1",
						Kind:       "Job",
						Namespace:  call.Target.Namespace,
					},
					ChangeType: pkgactions.ChangeTypeCreate,
					Deltas:     []pkgactions.DigestDelta{},
				}},
				Inputs: map[string]any{
					"cronJobApiVersion": cjAPIVersion,
					"cronJobKind":       cjKind,
					"jobTemplate":       templateSnap,
				},
			},
			Noop: false,
			State: preparedCronJobTriggerState{
				cronJob: live.DeepCopy(),
			},
		}, nil
	}

	// Look up the derived Job BEFORE inspecting the CronJob source so a retry
	// recovers a confirmed receipt even if the CronJob was later edited or deleted.
	def.Replay = func(ctx context.Context, call ActionCall, fp pkgactions.FromPreview, executionID string) (*ExecuteResult, bool, error) {
		jobName := k8score.DeriveCronJobTriggerJobName(call.Target.Namespace, call.Target.Name, executionID)
		jobDesc := fmt.Sprintf("Job %s/%s", call.Target.Namespace, jobName)
		existing, err := call.Client.Resource(batchJobsGVR).Namespace(call.Target.Namespace).Get(ctx, jobName, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return nil, false, nil
			}
			return nil, false, ClassifyReadError(err, jobDesc)
		}
		sourceUID := fp.Preconditions[0].UID
		provenance := pkgactions.ActionProvenance(id, sourceUID, fp.Digest)
		if !k8score.MatchesCronJobTriggerProvenance(existing, call.Target.Namespace, jobName, call.Target.Name, types.UID(sourceUID), executionID, provenance) {
			return nil, false, ErrExecutionConflict(jobDesc + " already exists for a different attempt or workload")
		}
		return &ExecuteResult{
			HTTPStatus: http.StatusOK,
			Outcome:    pkgactions.OutcomeApplied,
			Effects:    []pkgactions.Effect{jobEffect(existing)},
		}, true, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, fp pkgactions.FromPreview, executionID string) (*ExecuteResult, error) {
		st := prepared.State.(preparedCronJobTriggerState)
		sourceUID := fp.Preconditions[0].UID
		jobName := k8score.DeriveCronJobTriggerJobName(call.Target.Namespace, call.Target.Name, executionID)
		provenance := pkgactions.ActionProvenance(id, sourceUID, fp.Digest)

		job, err := k8score.BuildCronJobJob(st.cronJob, call.Target.Namespace, call.Target.Name, jobName, map[string]string{
			pkgactions.ExecutionIDAnnotation:      executionID,
			pkgactions.ActionProvenanceAnnotation: provenance,
		})
		if err != nil {
			return nil, ErrActionNotApplicable("failed to build Job from CronJob template: "+err.Error(), err)
		}

		jobDesc := fmt.Sprintf("Job %s/%s", call.Target.Namespace, jobName)
		created, err := call.Client.Resource(batchJobsGVR).Namespace(call.Target.Namespace).Create(ctx, job, metav1.CreateOptions{})
		if err == nil {
			if !k8score.MatchesCronJobTriggerProvenance(created, call.Target.Namespace, jobName, call.Target.Name, types.UID(sourceUID), executionID, provenance) {
				return nil, ErrDispatchUnknown("Kubernetes created "+jobDesc+" but did not confirm the expected attempt provenance", nil)
			}
			return &ExecuteResult{
				HTTPStatus: http.StatusOK,
				Outcome:    pkgactions.OutcomeApplied,
				Effects:    []pkgactions.Effect{jobEffect(created)},
			}, nil
		}

		if apierrors.IsAlreadyExists(err) {
			existing, getErr := call.Client.Resource(batchJobsGVR).Namespace(call.Target.Namespace).Get(ctx, jobName, metav1.GetOptions{})
			if getErr != nil {
				return nil, ErrDispatchUnknown("Job "+jobName+" already existed during create and could not be verified", getErr)
			}
			if k8score.MatchesCronJobTriggerProvenance(existing, call.Target.Namespace, jobName, call.Target.Name, types.UID(sourceUID), executionID, provenance) {
				return &ExecuteResult{
					HTTPStatus: http.StatusOK,
					Outcome:    pkgactions.OutcomeApplied,
					Effects:    []pkgactions.Effect{jobEffect(existing)},
				}, nil
			}
			return nil, ErrExecutionConflict(jobDesc + " is already occupied by a different attempt or Job")
		}

		return nil, ClassifyPreconditionedWriteError(err, jobDesc)
	}

	def.ObserveEvidence = func(ctx context.Context, call ActionCall, fp pkgactions.FromPreview, executionID string) (pkgactions.ObserveDispatch, error) {
		jobName := k8score.DeriveCronJobTriggerJobName(call.Target.Namespace, call.Target.Name, executionID)
		jobDesc := fmt.Sprintf("Job %s/%s", call.Target.Namespace, jobName)
		existing, err := call.Client.Resource(batchJobsGVR).Namespace(call.Target.Namespace).Get(ctx, jobName, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return pkgactions.ObserveDispatch{State: pkgactions.ObserveStateUnknown, Terminal: false}, nil
			}
			return pkgactions.ObserveDispatch{}, ClassifyReadError(err, jobDesc)
		}
		sourceUID := fp.Preconditions[0].UID
		provenance := pkgactions.ActionProvenance(id, sourceUID, fp.Digest)
		if !k8score.MatchesCronJobTriggerProvenance(existing, call.Target.Namespace, jobName, call.Target.Name, types.UID(sourceUID), executionID, provenance) {
			return pkgactions.ObserveDispatch{}, ErrExecutionConflict(jobDesc + " belongs to a different attempt or Job")
		}
		return pkgactions.ObserveDispatch{State: pkgactions.ObserveStateLanded, Terminal: true}, nil
	}

	return e.Register(def)
}

func jobEffect(job *unstructured.Unstructured) pkgactions.Effect {
	return pkgactions.Effect{
		Object: pkgactions.ObjectRef{
			APIVersion: "batch/v1",
			Kind:       "Job",
			Namespace:  job.GetNamespace(),
			Name:       job.GetName(),
			UID:        string(job.GetUID()),
		},
		ResourceVersion: job.GetResourceVersion(),
		Generation:      job.GetGeneration(),
	}
}
