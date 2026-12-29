package resourceactions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/configrefs"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

func init() {
	registerEngineActions(registerPauseActions)
}

const maxKEDARefusalLen = 300

// kedaPauseKeys are the annotations these actions write. KEDA reads the count
// only on a ScaledObject.
func kedaPauseKeys(kind string) []string {
	if kind == "ScaledJob" {
		return []string{health.KEDAPausedAnnotation}
	}
	return []string{health.KEDAPausedAnnotation, health.KEDAPausedReplicasAnnotation}
}

// pauseWrite holds the annotations to change. A nil value removes the key.
type pauseWrite map[string]*string

type preparedPauseState struct {
	gvr        schema.GroupVersionResource
	apiVersion string
	targetUID  string
	write      pauseWrite
	// want holds every pause annotation the object should have afterwards.
	want map[string]string
}

func registerPauseActions(e *Engine) error {
	for _, tc := range []struct {
		id       ActionID
		resource string
	}{
		{pkgactions.ActionScaledObjectPause, "scaledobjects"},
		{pkgactions.ActionScaledObjectResume, "scaledobjects"},
		{pkgactions.ActionScaledJobPause, "scaledjobs"},
		{pkgactions.ActionScaledJobResume, "scaledjobs"},
		{pkgactions.ActionSveltosClusterProfilePause, "clusterprofiles"},
		{pkgactions.ActionSveltosClusterProfileResume, "clusterprofiles"},
		{pkgactions.ActionSveltosProfilePause, "profiles"},
		{pkgactions.ActionSveltosProfileResume, "profiles"},
	} {
		def, err := buildPauseAction(e, tc.id, tc.resource)
		if err != nil {
			return err
		}
		if err := e.Register(def); err != nil {
			return err
		}
	}
	return nil
}

func buildPauseAction(e *Engine, id ActionID, resource string) (ActionDefinition, error) {
	def, err := e.newAction(id)
	if err != nil {
		return ActionDefinition{}, err
	}
	def.Permissions = targetGetPatchPermissions(def.Key.Group, resource)
	def.ValidateGuard = requireStrategyGuard(def.ID, PreconditionResourceVersion)
	def.ResolveGVR = resolveServedGVR(def.Key.Group, def.Key.Kind, resource)

	def.Prepare = func(ctx context.Context, call ActionCall, rawParams any) (*PreparedAction, error) {
		gvr, apiVersion, live, uid, err := fetchDynamicTarget(ctx, def, call)
		if err != nil {
			return nil, err
		}
		targetDesc := formatTargetDesc(def.Key.Kind, call.Target.Namespace, call.Target.Name)
		canFinishDeletion := def.Family == FamilySveltos && def.Key.Verb == "resume"
		if !live.GetDeletionTimestamp().IsZero() && !canFinishDeletion {
			return nil, ErrActionNotApplicable(targetDesc+" is terminating", nil)
		}
		spec, err := readOptionalMapField(live.Object, "spec")
		if err != nil {
			return nil, ErrActionNotApplicable(targetDesc+" does not define a valid spec", err)
		}
		specHash, err := canonicalSHA256(spec)
		if err != nil {
			return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to hash target spec", err)
		}

		target := pkgactions.ResolvedTarget{
			Namespace:  call.Target.Namespace,
			Name:       call.Target.Name,
			UID:        uid,
			APIVersion: apiVersion,
		}
		objRef := targetObjectRef(apiVersion, def.Key.Kind, call.Target.Namespace, call.Target.Name, uid)
		state := preparedPauseState{gvr: gvr, apiVersion: apiVersion, targetUID: uid}
		if def.Family == FamilySveltos {
			return prepareSveltosPause(def, live, spec, target, objRef, state, specHash), nil
		}

		var hold *int32
		digestParams := map[string]any{}
		if params, ok := rawParams.(pkgactions.KEDAPauseParams); ok && params.Replicas != nil {
			hold = params.Replicas
			digestParams["replicas"] = int64(*hold)
		}

		annotations := live.GetAnnotations()
		pause := health.KEDAPauseOf(live)
		keys := kedaPauseKeys(def.Key.Kind)
		write := kedaPauseWriteFor(def.Key.Verb, keys, hold, pause, annotations)
		publicDeltas, digestDeltas := kedaPauseDeltas(keys, write, annotations)

		// KEDA rewrites status on every poll, so the digest binds the spec and
		// the pause annotations instead of the resourceVersion.
		inputs := map[string]any{
			"operation":        def.Key.Verb,
			"specHash":         specHash,
			"pauseAnnotations": kedaPauseAnnotations(annotations),
		}
		if warnsStaleKEDAPause(def.Key, pause) {
			inputs["stalePauseStatus"] = true
		}
		want := kedaPauseAnnotations(annotations)
		for key, value := range write {
			if value == nil {
				delete(want, key)
			} else {
				want[key] = *value
			}
		}

		state.write, state.want = write, want
		return &PreparedAction{
			Target:   target,
			Summary:  kedaPauseSummary(def.Key, targetDesc, kedaTargetName(live), pause, hold, len(write) == 0),
			Warnings: kedaPauseWarnings(def.Key, live, pause, hold, len(write) == 0),
			Changes:  []pkgactions.Change{{Object: objRef, ChangeType: pkgactions.ChangeTypeUpdate, Deltas: publicDeltas}},
			Preconditions: []Precondition{{
				Object:          objRef,
				Strategy:        PreconditionResourceVersion,
				UID:             uid,
				ResourceVersion: live.GetResourceVersion(),
			}},
			DigestInput: buildDigestInput(def, target, digestParams,
				[]pkgactions.Change{{Object: objRef, ChangeType: pkgactions.ChangeTypeUpdate, Deltas: digestDeltas}}, inputs),
			Noop:         len(write) == 0,
			TargetObject: live,
			State:        state,
		}, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, _ string, pres []Precondition, _ string) (*ExecuteResult, error) {
		st := prepared.State.(preparedPauseState)
		pre := pres[0]
		// KEDA scales freely between writes, so its two keys must change together.
		body, err := json.Marshal(map[string]any{"metadata": map[string]any{
			"uid":             pre.UID,
			"resourceVersion": pre.ResourceVersion,
			"annotations":     st.write,
		}})
		if err != nil {
			return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to build pause patch", err)
		}
		targetDesc := formatTargetDesc(def.Key.Kind, call.Target.Namespace, call.Target.Name)
		updated, err := call.Client.Resource(st.gvr).Namespace(call.Target.Namespace).Patch(
			ctx, call.Target.Name, types.MergePatchType, body, metav1.PatchOptions{},
		)
		if err != nil {
			if def.Family == FamilyKEDA {
				if refusal := kedaWebhookRefusal(err); refusal != nil {
					return nil, refusal
				}
			}
			return nil, ClassifyRVGuardedWriteError(err, targetDesc)
		}
		if !confirmPauseStored(updated, st) {
			return nil, ErrDispatchUnknown("Kubernetes accepted the write for "+targetDesc+" but did not confirm the expected pause annotations", nil)
		}
		return &ExecuteResult{
			Outcome: pkgactions.OutcomeApplied,
			Effects: singleObjectEffect(st.apiVersion, def.Key.Kind, updated),
		}, nil
	}

	return def, nil
}

// kedaPauseWriteFor returns only the keys that have to change, so an empty
// result means the object is already in the requested state.
func kedaPauseWriteFor(verb string, keys []string, hold *int32, pause health.KEDAPause, annotations map[string]string) pauseWrite {
	want := pauseWrite{}
	for _, key := range keys {
		want[key] = nil
	}
	if verb == "pause" {
		if hold != nil {
			count := strconv.Itoa(int(*hold))
			want[health.KEDAPausedReplicasAnnotation] = &count
		} else {
			if _, holds := annotations[health.KEDAPausedReplicasAnnotation]; pause.Full && !holds {
				return nil
			}
			value := "true"
			want[health.KEDAPausedAnnotation] = &value
		}
	}
	for _, key := range keys {
		have, ok := annotations[key]
		if want[key] == nil && !ok || want[key] != nil && ok && have == *want[key] {
			delete(want, key)
		}
	}
	return want
}

func kedaPauseDeltas(keys []string, write pauseWrite, annotations map[string]string) (public, digest []pkgactions.Delta) {
	for _, key := range keys {
		after, changes := write[key]
		if !changes {
			continue
		}
		path := k8score.JSONPointer("metadata", "annotations", key)
		var before, shownBefore, afterValue any
		if raw, ok := annotations[key]; ok {
			before, shownBefore = raw, kedaPublicAnnotationValue(raw)
		}
		if after != nil {
			afterValue = *after
		}
		public = append(public, pkgactions.Delta{Path: path, Before: shownBefore, After: afterValue})
		digest = append(digest, pkgactions.Delta{Path: path, Before: before, After: afterValue})
	}
	return public, digest
}

// kedaPublicAnnotationValue shows only the values KEDA can read. Anything else
// is arbitrary text, which previews don't repeat.
func kedaPublicAnnotationValue(raw string) string {
	if _, err := strconv.ParseBool(raw); err == nil {
		return raw
	}
	if _, err := strconv.ParseInt(raw, 10, 32); err == nil {
		return raw
	}
	return "<not shown>"
}

func kedaTargetName(live *unstructured.Unstructured) string {
	if _, kind, name, ok := configrefs.KEDAScaleTarget(live); ok {
		return kind + " " + name
	}
	return "its workload"
}

func kedaReplicas(n int32) string {
	if n == 1 {
		return "1 replica"
	}
	return fmt.Sprintf("%d replicas", n)
}

func kedaPauseSummary(key ActionKey, targetDesc, workload string, pause health.KEDAPause, hold *int32, noop bool) string {
	switch key.ID() {
	case pkgactions.ActionScaledJobPause:
		if noop {
			return targetDesc + " is already set to pause"
		}
		return "Pause " + targetDesc + ". KEDA starts no new Jobs. Jobs already running continue. This needs KEDA 2.11 or newer."
	case pkgactions.ActionScaledJobResume:
		if noop {
			return targetDesc + " has no pause to remove"
		}
		return "Resume " + targetDesc + ". KEDA can start Jobs again right away."
	case pkgactions.ActionScaledObjectResume:
		if noop {
			return targetDesc + " has no full pause to remove"
		}
		// The one_way_pause warning says how KEDA can scale then.
		if pause.ScaleIn || pause.ScaleOut {
			return fmt.Sprintf("Resume autoscaling for %s. KEDA recreates its HPA for %s.", targetDesc, workload)
		}
		return fmt.Sprintf("Resume autoscaling for %s. KEDA recreates its HPA and can scale %s right away, up or down.", targetDesc, workload)
	}
	verb := "Pause autoscaling for"
	if pause.Full {
		verb = "Keep autoscaling paused for"
	}
	switch {
	case hold != nil && noop:
		return fmt.Sprintf("%s is already set to pause at %s", targetDesc, kedaReplicas(*hold))
	case hold != nil:
		return fmt.Sprintf("%s %s and hold %s at %s, whatever the load.", verb, targetDesc, workload, kedaReplicas(*hold))
	case noop:
		return targetDesc + " is already set to pause"
	case pause.Full:
		return fmt.Sprintf("%s %s. %s keeps the replicas it has when KEDA pauses it. This needs KEDA 2.12 or newer.", verb, targetDesc, workload)
	default:
		return fmt.Sprintf("%s %s. KEDA stops scaling %s and removes its HPA until you resume. The workload keeps the replicas it has when KEDA pauses it. This needs KEDA 2.12 or newer.", verb, targetDesc, workload)
	}
}

func kedaPauseWarnings(key ActionKey, live *unstructured.Unstructured, pause health.KEDAPause, hold *int32, noop bool) []pkgactions.Warning {
	var out []pkgactions.Warning
	warn := func(code, message string) {
		out = append(out, pkgactions.Warning{Code: code, Severity: pkgactions.WarningSeverityWarn, Message: message})
	}
	if !noop && hold != nil && *hold == 0 {
		warn("holds_at_zero", "At 0 replicas all Pods stop, and triggers can't start any until autoscaling is resumed.")
	}
	if pause.ScaleIn || pause.ScaleOut {
		var keys []string
		if pause.ScaleIn {
			keys = append(keys, health.KEDAPausedScaleInAnnotation)
		}
		if pause.ScaleOut {
			keys = append(keys, health.KEDAPausedScaleOutAnnotation)
		}
		names := strings.Join(keys, " and ")
		if key.Verb == "resume" {
			effect := "won't remove replicas"
			switch {
			case pause.ScaleIn && pause.ScaleOut:
				effect = "neither adds nor removes replicas"
			case pause.ScaleOut:
				effect = "won't add replicas"
			}
			warn("one_way_pause", fmt.Sprintf("This doesn't remove %s, so KEDA still %s in response to load.", names, effect))
		} else {
			warn("one_way_pause", fmt.Sprintf("KEDA 2.18 and 2.19 can ignore this pause while %s is set, and keep scaling. There, remove that first and wait until the status is no longer paused.", names))
		}
	}
	if warnsStaleKEDAPause(key, pause) {
		check := "its HPA is gone from Related Resources"
		if key.Kind == "ScaledJob" {
			check = "no new Jobs start"
		}
		warn("stale_pause_status", fmt.Sprintf("KEDA still reports the earlier pause. Until that clears, KEDA 2.19 and older can ignore a new one and keep scaling. After pausing, check that %s.", check))
	}
	if !noop && key.ID() == pkgactions.ActionScaledJobResume && !kedaGradualRollout(live) {
		warn("resume_may_delete_jobs", "If this ScaledJob was edited while paused, resuming deletes the Jobs KEDA created before the edit, even ones still running. KEDA 2.14.0 and older always delete all of its Jobs.")
	}
	return out
}

// warnsStaleKEDAPause is true when a new pause starts while KEDA still reports
// one whose annotations are gone.
func warnsStaleKEDAPause(key ActionKey, pause health.KEDAPause) bool {
	return key.Verb == "pause" && pause.ResumeRequested
}

func kedaGradualRollout(live *unstructured.Unstructured) bool {
	strategy, _, _ := unstructured.NestedString(live.Object, "spec", "rolloutStrategy")
	if strategy == "" {
		strategy, _, _ = unstructured.NestedString(live.Object, "spec", "rollout", "strategy")
	}
	return strategy == "gradual"
}

// kedaWebhookRefusal passes on the reason KEDA's own validating webhook gives.
// It describes objects in the caller's request, sent as the caller. Any other
// webhook's text stays hidden.
func kedaWebhookRefusal(err error) *Error {
	if radarRefusal(err) != nil || apierrors.IsUnexpectedServerError(err) {
		return nil
	}
	var admission *gitops.AdmissionDenied
	if !errors.As(gitops.ClassifyPermissionError(err, "patch", schema.GroupVersionResource{}, "", ""), &admission) {
		return nil
	}
	if admission.Mechanism != "admission webhook" || (admission.Policy != "vscaledobject.kb.io" && admission.Policy != "vscaledjob.kb.io") {
		return nil
	}
	message := strings.Join(strings.Fields(admission.Message), " ")
	if message == "" {
		return nil
	}
	if runes := []rune(message); len(runes) > maxKEDARefusalLen {
		message = string(runes[:maxKEDARefusalLen]) + "…"
	}
	return ErrActionNotApplicable("KEDA refused this change: "+message, err)
}

func confirmPauseStored(updated *unstructured.Unstructured, st preparedPauseState) bool {
	if updated == nil || string(updated.GetUID()) != st.targetUID {
		return false
	}
	if _, ok := st.write[sveltos.PauseAnnotation]; ok {
		_, paused := updated.GetAnnotations()[sveltos.PauseAnnotation]
		return paused == (st.write[sveltos.PauseAnnotation] != nil)
	}
	return maps.Equal(kedaPauseAnnotations(updated.GetAnnotations()), st.want)
}

func kedaPauseAnnotations(annotations map[string]string) map[string]string {
	out := map[string]string{}
	for _, key := range []string{health.KEDAPausedAnnotation, health.KEDAPausedReplicasAnnotation, health.KEDAPausedScaleInAnnotation, health.KEDAPausedScaleOutAnnotation} {
		if v, ok := annotations[key]; ok {
			out[key] = v
		}
	}
	return out
}
