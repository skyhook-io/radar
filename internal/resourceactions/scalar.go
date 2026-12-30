package resourceactions

import (
	"context"
	"fmt"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

func init() {
	registerEngineActions(registerScalarActions)
}

type scalarActionSpec struct {
	id          ActionID
	resource    string
	fieldPath   []string
	discoverCRD bool
	scale       bool
	boolTarget  bool
	// omittedBool is what an absent boolean field means; Kueue defaults spec.active to true.
	omittedBool bool
	checkTarget func(live *unstructured.Unstructured, targetDesc string, now time.Time) error
}

type preparedScalarState struct {
	gvr        schema.GroupVersionResource
	apiVersion string
	path       []string
	after      any
	targetUID  string
}

func registerScalarActions(e *Engine) error {
	specs := []scalarActionSpec{
		{id: pkgactions.ActionDeploymentScale, resource: "deployments", fieldPath: k8score.ScalePatchPath(), scale: true},
		{id: pkgactions.ActionStatefulSetScale, resource: "statefulsets", fieldPath: k8score.ScalePatchPath(), scale: true},
		{id: pkgactions.ActionRolloutScale, resource: rollouts.GVR.Resource, fieldPath: k8score.ScalePatchPath(), discoverCRD: true, scale: true},
		{id: pkgactions.ActionDeploymentPause, resource: "deployments", fieldPath: k8score.DeploymentPausedPatchPath(), boolTarget: true},
		{id: pkgactions.ActionDeploymentResume, resource: "deployments", fieldPath: k8score.DeploymentPausedPatchPath(), boolTarget: false},
		{id: pkgactions.ActionCronJobSuspend, resource: "cronjobs", fieldPath: k8score.CronJobSuspendPatchPath(), boolTarget: true},
		{id: pkgactions.ActionCronJobResume, resource: "cronjobs", fieldPath: k8score.CronJobSuspendPatchPath(), boolTarget: false},
		{id: pkgactions.ActionJobSuspend, resource: "jobs", fieldPath: k8score.CronJobSuspendPatchPath(), boolTarget: true, checkTarget: checkJobSuspension},
		{id: pkgactions.ActionJobResume, resource: "jobs", fieldPath: k8score.CronJobSuspendPatchPath(), boolTarget: false, checkTarget: checkJobSuspension},
		{id: pkgactions.ActionNodeCordon, resource: "nodes", fieldPath: k8score.NodeUnschedulablePatchPath(), boolTarget: true, checkTarget: rejectRemovingNode},
		{id: pkgactions.ActionNodeUncordon, resource: "nodes", fieldPath: k8score.NodeUnschedulablePatchPath(), boolTarget: false, checkTarget: rejectRemovingNode},
		{id: pkgactions.ActionKueueWorkloadStop, resource: "workloads", fieldPath: kueueWorkloadActivePath, discoverCRD: true, boolTarget: false, omittedBool: true, checkTarget: rejectFinishedKueueWorkload},
		{id: pkgactions.ActionKueueWorkloadResume, resource: "workloads", fieldPath: kueueWorkloadActivePath, discoverCRD: true, boolTarget: true, omittedBool: true, checkTarget: rejectFinishedKueueWorkload},
	}

	for _, fk := range gitops.FluxKinds() {
		var check func(live *unstructured.Unstructured, targetDesc string, now time.Time) error
		if fk.GVR.Group == "source.toolkit.fluxcd.io" && fk.Kind == "HelmRepository" {
			check = func(live *unstructured.Unstructured, targetDesc string, _ time.Time) error {
				return rejectOCIHelmRepository(live, targetDesc, "spec.suspend is ignored by Flux")
			}
		}
		for _, tc := range []struct {
			verb       string
			boolTarget bool
		}{
			{verb: "suspend", boolTarget: true},
			{verb: "resume", boolTarget: false},
		} {
			specs = append(specs, scalarActionSpec{
				id:          ActionKey{Group: fk.GVR.Group, Kind: fk.Kind, Verb: tc.verb}.ID(),
				resource:    fk.GVR.Resource,
				fieldPath:   k8score.CronJobSuspendPatchPath(),
				discoverCRD: true,
				boolTarget:  tc.boolTarget,
				checkTarget: check,
			})
		}
	}

	for _, sp := range specs {
		def, err := buildScalarActionDefinition(e, sp)
		if err != nil {
			return err
		}
		if err := e.Register(def); err != nil {
			return err
		}
	}
	return nil
}

var kueueWorkloadActivePath = []string{"spec", "active"}

func checkJobSuspension(live *unstructured.Unstructured, targetDesc string, _ time.Time) error {
	var job batchv1.Job
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(live.Object, &job); err != nil {
		return ErrActionNotApplicable(targetDesc+" could not be read as a Job", err)
	}
	if health.JobHasTerminalState(&job) {
		return ErrActionNotApplicable(targetDesc+" is finishing or has finished", nil)
	}
	const prebuilt = "kueue.x-k8s.io/prebuilt-workload-name"
	if job.Labels["kueue.x-k8s.io/queue-name"] != "" || job.Labels[prebuilt] != "" || job.Annotations[prebuilt] != "" {
		return ErrActionNotApplicable(targetDesc+" is managed by Kueue. Use its Workload instead.", nil)
	}
	if job.Spec.ManagedBy != nil && *job.Spec.ManagedBy != batchv1.JobControllerName {
		return ErrActionNotApplicable(targetDesc+" is managed by an external controller", nil)
	}
	for _, ref := range job.OwnerReferences {
		if ref.Controller != nil && *ref.Controller && (ref.Kind != "CronJob" || resourceid.GroupFromAPIVersion(ref.APIVersion) != "batch") {
			return ErrActionNotApplicable(targetDesc+" is controlled by "+ref.Kind+" "+ref.Name+". Manage it there instead.", nil)
		}
	}
	return nil
}

func rejectFinishedKueueWorkload(live *unstructured.Unstructured, targetDesc string, _ time.Time) error {
	conditions, _, _ := unstructured.NestedSlice(live.Object, "status", "conditions")
	for _, c := range conditions {
		if m, ok := c.(map[string]any); ok && m["type"] == "Finished" && m["status"] == "True" {
			return ErrActionNotApplicable(targetDesc+" has finished", nil)
		}
	}
	return nil
}

func rejectRemovingNode(live *unstructured.Unstructured, targetDesc string, now time.Time) error {
	var node corev1.Node
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(live.Object, &node); err != nil {
		return ErrActionNotApplicable(targetDesc+" could not be read as a Node", err)
	}
	if health.NodeLifecycle(&node, now).RemoverDrains() {
		return ErrActionNotApplicable(targetDesc+" is being removed; its remover keeps Pods off it and drains it", nil)
	}
	return nil
}

func resolveServedGVR(group, kind, resource string) func(GVRResolver) (schema.GroupVersionResource, string, error) {
	return func(resolver GVRResolver) (schema.GroupVersionResource, string, error) {
		if resolver != nil {
			if gvr, ok := resolver(group, kind, resource); ok && gvr.Group == group && gvr.Version != "" && gvr.Resource == resource {
				return gvr, gvr.GroupVersion().String(), nil
			}
		}
		return schema.GroupVersionResource{}, "", ErrAPIVersionUnavailable(fmt.Sprintf("%s/%s API is not available in this cluster", group, kind))
	}
}

func resolveRolloutGVR(resolver GVRResolver) (schema.GroupVersionResource, string, error) {
	return resolveServedGVR(rollouts.GVR.Group, "Rollout", rollouts.GVR.Resource)(resolver)
}

func rejectOCIHelmRepository(live *unstructured.Unstructured, targetDesc, effect string) error {
	val, found, err := unstructured.NestedFieldNoCopy(live.Object, "spec", "type")
	if err != nil {
		return ErrActionNotApplicable(targetDesc+" has an unreadable /spec/type field", err)
	}
	if !found || val == nil {
		return nil
	}
	repoType, ok := val.(string)
	if !ok {
		return ErrActionNotApplicable(targetDesc+" has an unreadable /spec/type field", fmt.Errorf("expected string, got %T", val))
	}
	if strings.EqualFold(strings.TrimSpace(repoType), "oci") {
		return ErrActionNotApplicable(targetDesc+" uses spec.type=oci, where "+effect, nil)
	}
	return nil
}

func buildScalarActionDefinition(e *Engine, sp scalarActionSpec) (ActionDefinition, error) {
	def, err := e.newAction(sp.id)
	if err != nil {
		return ActionDefinition{}, err
	}
	ptr := k8score.JSONPointer(sp.fieldPath...)
	def.Permissions = targetGetPatchPermissions(def.Key.Group, sp.resource)
	def.ValidateGuard = requireStrategyGuard(def.ID, PreconditionResourceVersion)
	if sp.discoverCRD {
		def.ResolveGVR = resolveServedGVR(def.Key.Group, def.Key.Kind, sp.resource)
	}

	def.Prepare = func(ctx context.Context, call ActionCall, rawParams any) (*PreparedAction, error) {
		gvr, apiVersion, live, uid, err := fetchDynamicTarget(ctx, def, call)
		if err != nil {
			return nil, err
		}
		targetDesc := formatTargetDesc(def.Key.Kind, call.Target.Namespace, call.Target.Name)
		if !live.GetDeletionTimestamp().IsZero() {
			return nil, ErrActionNotApplicable(targetDesc+" is terminating", nil)
		}
		if sp.checkTarget != nil {
			now := call.Now
			if now.IsZero() {
				now = time.Now()
			}
			if err := sp.checkTarget(live, targetDesc, now); err != nil {
				return nil, err
			}
		}

		var (
			before       any
			after        any
			digestParams = map[string]any{}
			inputs       map[string]any
			warnings     []pkgactions.Warning
			summary      string
		)
		if sp.scale {
			scaleParams := rawParams.(pkgactions.ScaleParams)
			after = int64(scaleParams.Replicas)
			digestParams["replicas"] = int64(scaleParams.Replicas)
			val, found, readErr := readInt64Field(live.Object, sp.fieldPath...)
			if readErr != nil {
				return nil, ErrActionNotApplicable(fmt.Sprintf("%s has an unreadable %s field", targetDesc, ptr), readErr)
			}
			if found {
				before = val
			} else {
				// Kubernetes defaults omitted spec.replicas to 1 for Deployment, StatefulSet, and Rollout.
				before = int64(1)
			}
			summary = scalarScaleSummary(def.Key.Kind, call.Target.Namespace, call.Target.Name, before.(int64), int64(scaleParams.Replicas))
			if def.ID == pkgactions.ActionStatefulSetScale {
				var sts appsv1.StatefulSet
				if err := runtime.DefaultUnstructuredConverter.FromUnstructured(live.Object, &sts); err != nil {
					return nil, ErrActionNotApplicable(targetDesc+" could not be read as a StatefulSet", err)
				}
				if first, end := deletedClaimOrdinals(&sts, before.(int64), int64(scaleParams.Replicas)); first < end {
					inputs = map[string]any{"deletedClaimOrdinals": []int64{first, end}}
					// Execute sets ExpectedUID and shows no warnings, so it skips the claim list.
					if call.ExpectedUID == "" {
						warnings = ScaleDownClaimWarnings(ctx, call.Client, &sts, before.(int64), int64(scaleParams.Replicas))
					}
				}
			}
		} else {
			after = sp.boolTarget
			val, found, readErr := readBoolField(live.Object, sp.fieldPath...)
			if readErr != nil {
				return nil, ErrActionNotApplicable(fmt.Sprintf("%s has an unreadable %s field", targetDesc, ptr), readErr)
			}
			if !found {
				val = sp.omittedBool
			}
			before = val
			summary = scalarBoolSummary(def.Key, call.Target.Namespace, call.Target.Name, val, sp.boolTarget)
			if def.Family == FamilyJob {
				if call.CheckJobQueue == nil {
					return nil, ErrActionNotApplicable("Cannot check whether Kueue manages this Job", nil)
				}
				if err := call.CheckJobQueue(live); err != nil {
					return nil, err
				}
				inputs = map[string]any{"generation": live.GetGeneration()}
				if owner := metav1.GetControllerOf(live); owner != nil {
					inputs["cronJobUID"] = string(owner.UID)
					if sp.boolTarget && !val {
						summary += " The CronJob schedule is unchanged. While this run is suspended, Forbid skips later runs and Replace can delete this Job."
					}
				}
			}
		}

		target := pkgactions.ResolvedTarget{
			Namespace:  call.Target.Namespace,
			Name:       call.Target.Name,
			UID:        uid,
			APIVersion: apiVersion,
		}
		objRef := targetObjectRef(apiVersion, def.Key.Kind, call.Target.Namespace, call.Target.Name, uid)
		pre := Precondition{
			Object:          objRef,
			Strategy:        PreconditionResourceVersion,
			UID:             uid,
			ResourceVersion: live.GetResourceVersion(),
		}
		changes := []pkgactions.Change{{
			Object:     objRef,
			ChangeType: pkgactions.ChangeTypeUpdate,
			Deltas:     []pkgactions.Delta{{Path: ptr, Before: before, After: after}},
		}}

		return &PreparedAction{
			Target:        target,
			Summary:       summary,
			Changes:       changes,
			Warnings:      warnings,
			Preconditions: []Precondition{pre},
			DigestInput:   buildDigestInput(def, target, digestParams, changes, inputs),
			Noop:          before == after,
			TargetObject:  live,
			State: preparedScalarState{
				gvr:        gvr,
				apiVersion: apiVersion,
				path:       sp.fieldPath,
				after:      after,
				targetUID:  uid,
			},
		}, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, _ string, pres []Precondition, _ string) (*ExecuteResult, error) {
		st := prepared.State.(preparedScalarState)
		pre := pres[0]
		patchPre := &k8score.ScalarPatchPrecondition{
			UID:             pre.UID,
			ResourceVersion: pre.ResourceVersion,
		}

		targetDesc := formatTargetDesc(def.Key.Kind, call.Target.Namespace, call.Target.Name)
		updated, err := k8score.ApplyScalarFieldPatch(ctx, call.Client, st.gvr, call.Target.Namespace, call.Target.Name, patchPre, st.after, st.path...)
		if err != nil {
			return nil, ClassifyRVGuardedWriteError(err, targetDesc)
		}
		if !confirmScalarStored(updated, st.targetUID, st.path, st.after, sp.scale, sp.omittedBool) {
			return nil, ErrDispatchUnknown("Kubernetes accepted the write for "+targetDesc+" but did not confirm the expected stored value", nil)
		}
		return &ExecuteResult{
			Outcome: pkgactions.OutcomeApplied,
			Effects: singleObjectEffect(st.apiVersion, def.Key.Kind, updated),
		}, nil
	}

	return def, nil
}

func confirmScalarStored(updated *unstructured.Unstructured, expectedUID string, path []string, want any, isScale, omittedBool bool) bool {
	if updated == nil || string(updated.GetUID()) != expectedUID {
		return false
	}
	if isScale {
		got, found, err := readInt64Field(updated.Object, path...)
		return err == nil && found && got == want.(int64)
	}
	got, found, err := readBoolField(updated.Object, path...)
	if !found {
		got = omittedBool
	}
	return err == nil && got == want.(bool)
}

func readInt64Field(obj map[string]any, path ...string) (int64, bool, error) {
	v, found, err := unstructured.NestedFieldNoCopy(obj, path...)
	if err != nil || !found || v == nil {
		return 0, false, err
	}
	switch n := v.(type) {
	case int64:
		return n, true, nil
	case int32:
		return int64(n), true, nil
	case int:
		return int64(n), true, nil
	case float64:
		if float64(int64(n)) == n {
			return int64(n), true, nil
		}
	}
	return 0, false, fmt.Errorf("expected integer, got %T", v)
}

func readBoolField(obj map[string]any, path ...string) (bool, bool, error) {
	v, found, err := unstructured.NestedFieldNoCopy(obj, path...)
	if err != nil || !found || v == nil {
		return false, false, err
	}
	b, ok := v.(bool)
	if !ok {
		return false, false, fmt.Errorf("expected boolean, got %T", v)
	}
	return b, true, nil
}

func scalarScaleSummary(kind, namespace, name string, before, after int64) string {
	if before == after {
		unit := "replicas"
		if after == 1 {
			unit = "replica"
		}
		return fmt.Sprintf("%s %s/%s is already at %d %s (no-op)", kind, namespace, name, after, unit)
	}
	return fmt.Sprintf("Scale %s %s/%s from %d to %d replicas", kind, namespace, name, before, after)
}

func scalarBoolSummary(key ActionKey, namespace, name string, before, after bool) string {
	targetDesc := formatTargetDesc(key.Kind, namespace, name)
	if before == after {
		switch key.ID() {
		case pkgactions.ActionFluxAlertSuspend:
			return fmt.Sprintf("Notification delivery for Alert %s/%s is already paused", namespace, name)
		case pkgactions.ActionFluxAlertResume:
			return fmt.Sprintf("Notification delivery for Alert %s/%s is already active", namespace, name)
		case pkgactions.ActionKueueWorkloadStop:
			return fmt.Sprintf("%s is already stopped (spec.active=false)", targetDesc)
		case pkgactions.ActionKueueWorkloadResume:
			return fmt.Sprintf("%s is already active (spec.active=true)", targetDesc)
		default:
			return fmt.Sprintf("%s is already in the requested state (%s)", targetDesc, key.Verb)
		}
	}
	switch key.ID() {
	case ActionDeploymentPause:
		return fmt.Sprintf("Pause rollouts for %s", targetDesc)
	case ActionDeploymentResume:
		return fmt.Sprintf("Resume rollouts for %s", targetDesc)
	case pkgactions.ActionJobSuspend:
		return fmt.Sprintf("Suspend %s. Kubernetes stops running Pods. They have their termination grace period to shut down. Any unfinished work they haven’t saved is lost.", targetDesc)
	case pkgactions.ActionJobResume:
		return fmt.Sprintf("Resume %s. Kubernetes can start new Pods for the remaining work. Any active deadline starts over.", targetDesc)
	case ActionCronJobSuspend:
		return fmt.Sprintf("Suspend %s", targetDesc)
	case ActionCronJobResume:
		return fmt.Sprintf("Resume %s", targetDesc)
	case ActionNodeCordon:
		return fmt.Sprintf("Cordon %s to mark it unschedulable for new pods", targetDesc)
	case ActionNodeUncordon:
		return fmt.Sprintf("Uncordon %s to mark it schedulable for new pods", targetDesc)
	case pkgactions.ActionFluxAlertSuspend:
		return fmt.Sprintf("Pause notification delivery for Alert %s/%s", namespace, name)
	case pkgactions.ActionFluxAlertResume:
		return fmt.Sprintf("Resume notification delivery for Alert %s/%s", namespace, name)
	case pkgactions.ActionKueueWorkloadStop:
		return fmt.Sprintf("Stop %s by setting spec.active=false; Kueue evicts it if admitted and holds it until resumed", targetDesc)
	case pkgactions.ActionKueueWorkloadResume:
		return fmt.Sprintf("Resume %s by setting spec.active=true so Kueue can queue and admit it again; admission can start its pods right away and, under its ClusterQueue preemption rules, evict other Workloads", targetDesc)
	default:
		switch key.Verb {
		case "suspend":
			return fmt.Sprintf("Suspend %s", targetDesc)
		case "resume":
			return fmt.Sprintf("Resume %s", targetDesc)
		default:
			return fmt.Sprintf("%s %s", key.Verb, targetDesc)
		}
	}
}
