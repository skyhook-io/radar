package resourceactions

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func init() {
	registerEngineActions(registerSetImagesActions)
}

type setImagePreviewChange struct {
	Type   string `json:"type"`
	Name   string `json:"name"`
	Before string `json:"before"`
	After  string `json:"after"`
}

type setImagesPreviewDetail struct {
	ImageChanges []setImagePreviewChange        `json:"imageChanges"`
	Behavior     k8score.WorkloadUpdateBehavior `json:"behavior"`
}

type preparedSetImagesState struct {
	gvr               schema.GroupVersionResource
	apiVersion        string
	targetUID         string
	patchUpdates      []k8score.WorkloadContainerImage
	expectedInventory []k8score.WorkloadContainerImage
}

func registerSetImagesActions(e *Engine) error {
	for _, spec := range []struct {
		id       ActionID
		resource string
	}{
		{pkgactions.ActionDeploymentSetImages, "deployments"},
		{pkgactions.ActionStatefulSetSetImages, "statefulsets"},
		{pkgactions.ActionDaemonSetSetImages, "daemonsets"},
	} {
		def, err := buildSetImagesAction(e, spec.id, spec.resource)
		if err != nil {
			return err
		}
		if err := e.Register(def); err != nil {
			return err
		}
	}
	return nil
}

func buildSetImagesAction(e *Engine, id ActionID, resource string) (ActionDefinition, error) {
	def, err := e.newAction(id)
	if err != nil {
		return ActionDefinition{}, err
	}
	def.Permissions = targetGetPatchPermissions(def.Key.Group, resource)
	def.ValidateGuard = requireStrategyGuard(def.ID, PreconditionResourceVersion)

	def.Prepare = func(ctx context.Context, call ActionCall, rawParams any) (*PreparedAction, error) {
		params := rawParams.(pkgactions.SetImagesParams)
		gvr, apiVersion, live, uid, err := fetchDynamicTarget(ctx, def, call)
		if err != nil {
			return nil, err
		}
		targetDesc := fmt.Sprintf("%s %s/%s", def.Key.Kind, call.Target.Namespace, call.Target.Name)

		inventory, err := k8score.InspectNativeWorkloadImages(live)
		if err != nil {
			return nil, ErrActionNotApplicable(err.Error(), err)
		}

		type indexedContainer struct {
			index int
			image string
		}
		byKey := make(map[string]indexedContainer, len(inventory.Containers))
		regIdx, initIdx := 0, 0
		for _, c := range inventory.Containers {
			idx := regIdx
			if c.Type == k8score.WorkloadContainerTypeInit {
				idx = initIdx
				initIdx++
			} else {
				regIdx++
			}
			key := c.Type + "\x00" + c.Name
			if _, dup := byKey[key]; dup {
				return nil, ErrActionNotApplicable(fmt.Sprintf("%s defines duplicate %s %q", targetDesc, c.Type, c.Name), nil)
			}
			byKey[key] = indexedContainer{index: idx, image: c.Image}
		}

		// Bind the exact live pod template (preserving container/initContainer order)
		// and rollout-relevant spec fields so any template or strategy drift forces
		// reapproval rather than silently patching a changed workload.
		podTemplateHash, err := hashPodTemplate(live.Object, targetDesc, "spec", "template")
		if err != nil {
			return nil, err
		}
		inputs := map[string]any{
			"podTemplateHash": podTemplateHash,
		}
		if err := addWorkloadSpecInputs(inputs, def.Key.Kind, live.Object, targetDesc); err != nil {
			return nil, err
		}

		// Canonical intent ordering: params.Updates is deterministically sorted by
		// (type, name) during decoding, keeping preview detail, deltas, and the
		// canonical digest invariant to caller parameter ordering.
		imageChanges := make([]setImagePreviewChange, 0, len(params.Updates))
		deltas := make([]pkgactions.Delta, 0, len(params.Updates))
		digestUpdates := make([]map[string]any, 0, len(params.Updates))
		changedImages := make(map[string]string, len(params.Updates))

		for _, u := range params.Updates {
			key := u.Type + "\x00" + u.Name
			liveEntry, ok := byKey[key]
			if !ok {
				return nil, ErrActionNotApplicable(fmt.Sprintf("%s %q does not exist on %s", u.Type, u.Name, targetDesc), nil)
			}
			imageChanges = append(imageChanges, setImagePreviewChange{
				Type:   u.Type,
				Name:   u.Name,
				Before: liveEntry.image,
				After:  u.Image,
			})
			digestUpdates = append(digestUpdates, map[string]any{
				"type":  u.Type,
				"name":  u.Name,
				"image": u.Image,
			})
			if liveEntry.image != u.Image {
				field := "containers"
				if u.Type == k8score.WorkloadContainerTypeInit {
					field = "initContainers"
				}
				deltas = append(deltas, pkgactions.Delta{
					Path:   k8score.JSONPointer("spec", "template", "spec", field, strconv.Itoa(liveEntry.index), "image"),
					Before: liveEntry.image,
					After:  u.Image,
				})
				changedImages[key] = u.Image
			}
		}

		// Live inventory ordering: prepare Strategic Merge Patch updates and the
		// expected post-write container inventory in exact live order so
		// strategicpatch.mergeSlice never reorders containers or initContainers.
		patchUpdates := make([]k8score.WorkloadContainerImage, 0, len(changedImages))
		expectedInventory := make([]k8score.WorkloadContainerImage, 0, len(inventory.Containers))
		for _, c := range inventory.Containers {
			expected := c
			if newImage, changed := changedImages[c.Type+"\x00"+c.Name]; changed {
				expected.Image = newImage
				patchUpdates = append(patchUpdates, expected)
			}
			expectedInventory = append(expectedInventory, expected)
		}

		noop := len(patchUpdates) == 0
		inputs["noop"] = noop

		target := pkgactions.ResolvedTarget{
			Namespace:  call.Target.Namespace,
			Name:       call.Target.Name,
			UID:        uid,
			APIVersion: apiVersion,
		}
		objRef := targetObjectRef(apiVersion, def.Key.Kind, call.Target.Namespace, call.Target.Name, uid)

		changes := []pkgactions.Change{}
		var warnings []pkgactions.Warning
		if !noop {
			changes = []pkgactions.Change{{
				Object:     objRef,
				ChangeType: pkgactions.ChangeTypeUpdate,
				Deltas:     deltas,
			}}
			warnings = buildSetImagesWarnings(def.Key.Kind, inventory.Behavior, isRecreateStrategy(inputs["strategy"]))
		}

		return &PreparedAction{
			Target:   target,
			Summary:  setImagesSummary(def.Key.Kind, call.Target.Namespace, call.Target.Name, patchUpdates, inventory.Behavior),
			Changes:  changes,
			Warnings: warnings,
			Detail: setImagesPreviewDetail{
				ImageChanges: imageChanges,
				Behavior:     inventory.Behavior,
			},
			Preconditions: []Precondition{{
				Object:          objRef,
				Strategy:        PreconditionResourceVersion,
				UID:             uid,
				ResourceVersion: live.GetResourceVersion(),
			}},
			DigestInput:  buildDigestInput(def, target, map[string]any{"updates": digestUpdates}, changes, inputs),
			Noop:         noop,
			TargetObject: live,
			State: preparedSetImagesState{
				gvr:               gvr,
				apiVersion:        apiVersion,
				targetUID:         uid,
				patchUpdates:      patchUpdates,
				expectedInventory: expectedInventory,
			},
		}, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, _ string, pres []Precondition, _ string) (*ExecuteResult, error) {
		st := prepared.State.(preparedSetImagesState)
		pre := pres[0]
		body, err := k8score.BuildWorkloadImagesStrategicMergePatch(pre.UID, pre.ResourceVersion, st.patchUpdates)
		if err != nil {
			return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to build image update patch", err)
		}
		targetDesc := fmt.Sprintf("%s %s/%s", def.Key.Kind, call.Target.Namespace, call.Target.Name)
		updated, err := call.Client.Resource(st.gvr).Namespace(call.Target.Namespace).Patch(
			ctx, call.Target.Name, types.StrategicMergePatchType, body, metav1.PatchOptions{},
		)
		if err != nil {
			return nil, ClassifyRVGuardedWriteError(err, targetDesc)
		}
		if !k8score.ConfirmWorkloadImagesStored(updated, st.targetUID, def.Key.Kind, call.Target.Namespace, call.Target.Name, st.expectedInventory) {
			return nil, ErrDispatchUnknown("Kubernetes accepted the image update for "+targetDesc+" but did not confirm the requested stored images and container order", nil)
		}
		return &ExecuteResult{
			Outcome: pkgactions.OutcomeApplied,
			Effects: singleObjectEffect(st.apiVersion, def.Key.Kind, updated),
		}, nil
	}

	return def, nil
}

func isRecreateStrategy(strategy any) bool {
	m, ok := strategy.(map[string]any)
	if !ok {
		return false
	}
	t, _ := m["type"].(string)
	return t == "Recreate"
}

func buildSetImagesWarnings(kind string, behavior k8score.WorkloadUpdateBehavior, recreateStrategy bool) []pkgactions.Warning {
	switch behavior.Type {
	case "paused":
		warnings := []pkgactions.Warning{{
			Code:     "workload_paused",
			Severity: pkgactions.WarningSeverityWarn,
			Message:  kind + " is paused; updating images changes the pod template without starting a rollout until resumed",
		}}
		if recreateStrategy {
			warnings = append(warnings, pkgactions.Warning{
				Code:     "recreate_strategy",
				Severity: pkgactions.WarningSeverityWarn,
				Message:  kind + " uses the Recreate strategy; when resumed, existing pods will be terminated before new pods are created",
			})
		}
		return warnings
	case "recreate":
		return []pkgactions.Warning{{
			Code:     "recreate_strategy",
			Severity: pkgactions.WarningSeverityWarn,
			Message:  kind + " uses the Recreate strategy; existing pods will be terminated before new pods are created",
		}}
	case "onDelete":
		return []pkgactions.Warning{{
			Code:     "on_delete_strategy",
			Severity: pkgactions.WarningSeverityWarn,
			Message:  kind + " uses the OnDelete update strategy; existing pods will not run the new images until manually deleted",
		}}
	case "partitioned":
		partition := int64(0)
		if behavior.Partition != nil {
			partition = *behavior.Partition
		}
		return []pkgactions.Warning{{
			Code:     "partitioned_rollout",
			Severity: pkgactions.WarningSeverityWarn,
			Message:  fmt.Sprintf("%s rolling update partition is %d; %s", kind, partition, partitionReach(behavior)),
		}}
	default:
		return nil
	}
}

func setImagesSummary(kind, namespace, name string, patchUpdates []k8score.WorkloadContainerImage, behavior k8score.WorkloadUpdateBehavior) string {
	if len(patchUpdates) == 0 {
		return fmt.Sprintf("Container images on %s %s/%s already match the requested images (no-op)", kind, namespace, name)
	}
	implication := setImagesBehaviorLabel(behavior)
	if len(patchUpdates) == 1 {
		return fmt.Sprintf("Update image for %s %s on %s %s/%s (%s)", patchUpdates[0].Type, patchUpdates[0].Name, kind, namespace, name, implication)
	}
	return fmt.Sprintf("Update %d container images on %s %s/%s (%s)", len(patchUpdates), kind, namespace, name, implication)
}

func partitionReach(b k8score.WorkloadUpdateBehavior) string {
	if b.Partition == nil || b.FirstUpdatedOrdinal == nil {
		return "only some pods are updated"
	}
	reach := fmt.Sprintf("only pods numbered %d and up are updated", *b.FirstUpdatedOrdinal)
	if start := *b.FirstUpdatedOrdinal - *b.Partition; start > 0 {
		reach += fmt.Sprintf(" (counting from ordinals.start %d)", start)
	}
	return reach
}

func setImagesBehaviorLabel(behavior k8score.WorkloadUpdateBehavior) string {
	switch behavior.Type {
	case "paused":
		return "paused — will not roll out until resumed"
	case "recreate":
		return "Recreate strategy — terminates existing pods first"
	case "onDelete":
		return "OnDelete — pods update only when manually deleted"
	case "partitioned":
		return "partitioned rolling update — " + partitionReach(behavior)
	default:
		return "rolling update"
	}
}
