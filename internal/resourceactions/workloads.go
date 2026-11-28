package resourceactions

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/skyhook-io/radar/internal/integration"
	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

var (
	nativeRestartPath  = []string{"spec", "template", "metadata", "annotations", "kubectl.kubernetes.io/restartedAt"}
	rolloutRestartPath = []string{"spec", rollouts.RestartAtField}
)

const nativeRestartDisplayField = `spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"]`

func registerReviewedWorkloadFamilies(r *Registry) error {
	for _, spec := range pkgactions.Specs() {
		if spec.ReviewRoute != pkgactions.ReviewRouteScalar && spec.ReviewRoute != pkgactions.ReviewRouteService {
			continue
		}
		entry, err := buildWorkloadEntry(spec)
		if err != nil {
			return err
		}
		if err := r.Register(entry); err != nil {
			return err
		}
	}
	return nil
}

func buildWorkloadEntry(spec pkgactions.Spec) (Entry, error) {
	entry := Entry{
		Spec:             spec,
		GVR:              gvrForTarget(spec.Target),
		AllowUnqualified: true,
	}
	switch spec.Family {
	case pkgactions.FamilyScale:
		entry.Direct = directScale
		entry.Review = reviewScale
	case pkgactions.FamilyDeploymentPause:
		entry.Direct = directDeploymentPause
		entry.Review = reviewDeploymentPause
	case pkgactions.FamilyCronJobSuspend:
		entry.Direct = directCronJobSuspend
		entry.Review = reviewCronJobSuspend
	case pkgactions.FamilyRestart:
		entry.Direct = directRestart
		entry.Review = reviewRestart
	case pkgactions.FamilyDeploymentPodTemplateLabel:
		entry.Review = reviewDeploymentPodTemplateLabel
	case pkgactions.FamilyServiceSelectorLabel:
		entry.AllowUnqualified = false
		entry.Review = reviewServiceSelectorLabel
	case pkgactions.FamilyDeploymentContainerResources:
		entry.Review = reviewDeploymentContainerResources
	default:
		return Entry{}, fmt.Errorf("resourceactions: unhandled family %q for %q", spec.Family, spec.ID)
	}
	return entry, nil
}

func readScalarField(obj *unstructured.Unstructured, kind string, path []string, after any) (any, error) {
	v, found, err := unstructured.NestedFieldNoCopy(obj.Object, path...)
	if err != nil {
		return nil, err
	}
	switch after.(type) {
	case bool:
		// apps/v1 omits paused:false; CronJobs also default to running.
		if !found || v == nil {
			return false, nil
		}
		if value, ok := v.(bool); ok {
			return value, nil
		}
	case int64:
		if !found || v == nil {
			return nil, nil
		}
		if value, ok := v.(int64); ok {
			return value, nil
		}
	case string:
		if !found || v == nil {
			return nil, nil
		}
		if value, ok := v.(string); ok {
			return value, nil
		}
	}
	return nil, fmt.Errorf("unexpected type for %s on %s", strings.Join(path, "."), kind)
}

func prepareScalarFieldReview(entry Entry, obj *unstructured.Unstructured, path []string, displayField string, after any, effect string, extraLiveCheck func(*unstructured.Unstructured) error) (PreparedReview, error) {
	return prepareScalarFieldReviewWithVerify(entry, obj, path, displayField, after, effect, extraLiveCheck, nil)
}

func prepareScalarFieldReviewWithVerify(entry Entry, obj *unstructured.Unstructured, path []string, displayField string, after any, effect string, extraLiveCheck func(*unstructured.Unstructured) error, verifyStored func(live, stored *unstructured.Unstructured) error) (PreparedReview, error) {
	before, err := readScalarField(obj, entry.Spec.Target.Kind, path, after)
	if err != nil {
		return PreparedReview{}, err
	}
	if displayField == "" {
		displayField = displayFieldPath(path)
	}
	return PreparedReview{
		Field:          displayField,
		Before:         before,
		After:          after,
		Effect:         effect,
		DigestMaterial: []any{path, after},
		AlreadySatisfied: func(*unstructured.Unstructured) bool {
			return before == after
		},
		CheckLive: func(live *unstructured.Unstructured) error {
			if extraLiveCheck != nil {
				if err := extraLiveCheck(live); err != nil {
					return err
				}
			}
			if before == after {
				return newError(http.StatusConflict, pkgactions.ErrCodeActionUnchanged, "the target is already in the requested state", "no-write", nil)
			}
			return nil
		},
		Execute: func(ctx context.Context, client dynamic.Interface, gvr schema.GroupVersionResource, live *unstructured.Unstructured, view *pkgactions.ReviewView) (string, error) {
			patch, err := k8score.BuildScalarFieldMergePatch(string(live.GetUID()), after, path...)
			if err != nil {
				return "", newError(http.StatusInternalServerError, "", err.Error(), "no-write", err)
			}
			stored, err := integration.ApplyVersionedMergePatch(ctx, client, gvr, live, patch)
			if err != nil {
				return "", classifyKubernetesError(err, true)
			}
			actual, err := readScalarField(stored, entry.Spec.Target.Kind, path, after)
			if err != nil || actual != after || stored.GetUID() != live.GetUID() {
				message := "Kubernetes accepted the request but did not return the reviewed value; check the live resource"
				if err == nil && stored.GetUID() == live.GetUID() {
					message = fmt.Sprintf("Kubernetes accepted the request but returned %s = %v at resourceVersion %s. Inspect the live resource", displayField, actual, stored.GetResourceVersion())
				}
				return "", newError(http.StatusConflict, pkgactions.ErrCodeActionNotStored, message, "reviewed-value-not-confirmed", err)
			}
			if verifyStored != nil {
				if err := verifyStored(live, stored); err != nil {
					return "", err
				}
			}
			beforeGen := max(live.GetGeneration(), 0)
			storedGen := max(stored.GetGeneration(), 0)
			if (gvr.Group == "apps" || gvr.Group == "batch") && beforeGen > 0 && storedGen <= beforeGen {
				return "", newError(http.StatusBadGateway, pkgactions.ErrCodeActionUnconfirmed, "Kubernetes returned the requested value without an advancing workload generation. Inspect the live workload before taking further action", "unconfirmed", nil)
			}
			view.Generation = storedGen
			view.ResourceVersion = stored.GetResourceVersion()
			return "stored", nil
		},
	}, nil
}

// --- Family 1: Scale ---

func directScale(ctx context.Context, entry Entry, req DirectRequest) (DirectResult, error) {
	params, ok := req.Params.(pkgactions.ScaleParams)
	if !ok {
		return DirectResult{}, fmt.Errorf("scale requires ScaleParams, got %T", req.Params)
	}
	gvr, err := entry.ResolveGVR(req.ResolveGVR)
	if err != nil {
		return DirectResult{}, err
	}
	if err := k8score.ApplyScalarFieldMergePatch(ctx, req.Client, gvr, req.Namespace, req.Name, int64(params.Replicas), k8score.ScalePatchPath()...); err != nil {
		return DirectResult{}, fmt.Errorf("failed to scale workload: %w", err)
	}
	return DirectResult{}, nil
}

func reviewScale(entry Entry, obj *unstructured.Unstructured, in ReviewInput) (PreparedReview, error) {
	params, ok := in.Params.(pkgactions.ScaleParams)
	if !ok {
		return PreparedReview{}, fmt.Errorf("scale requires ScaleParams, got %T", in.Params)
	}
	effect := "The workload controller reconciles the requested replica count."
	if params.Replicas == 0 {
		effect = "The workload controller scales this workload to zero Pods."
	}
	return prepareScalarFieldReview(entry, obj, k8score.ScalePatchPath(), "spec.replicas", int64(params.Replicas), effect, nil)
}

// --- Family 2: Deployment Pause / Resume ---

func directDeploymentPause(ctx context.Context, entry Entry, req DirectRequest) (DirectResult, error) {
	gvr, err := entry.ResolveGVR(req.ResolveGVR)
	if err != nil {
		return DirectResult{}, err
	}
	paused := entry.Spec.Key.Action == pkgactions.VerbPause
	if err := k8score.ApplyScalarFieldMergePatch(ctx, req.Client, gvr, req.Namespace, req.Name, paused, k8score.DeploymentPausedPatchPath()...); err != nil {
		return DirectResult{}, fmt.Errorf("failed to patch deployment: %w", err)
	}
	return DirectResult{}, nil
}

func reviewDeploymentPause(entry Entry, obj *unstructured.Unstructured, _ ReviewInput) (PreparedReview, error) {
	paused := entry.Spec.Key.Action == pkgactions.VerbPause
	effect := "The Deployment controller resumes processing pending rollout changes."
	if paused {
		effect = "New Deployment rollout changes wait until the Deployment is resumed. Existing Pods keep running."
	}
	return prepareScalarFieldReview(entry, obj, k8score.DeploymentPausedPatchPath(), "spec.paused", paused, effect, nil)
}

// --- Family 3: CronJob Suspend / Resume ---

func directCronJobSuspend(ctx context.Context, entry Entry, req DirectRequest) (DirectResult, error) {
	gvr, err := entry.ResolveGVR(req.ResolveGVR)
	if err != nil {
		return DirectResult{}, err
	}
	suspend := entry.Spec.Key.Action == pkgactions.VerbSuspend
	if err := k8score.ApplyScalarFieldMergePatch(ctx, req.Client, gvr, req.Namespace, req.Name, suspend, k8score.CronJobSuspendPatchPath()...); err != nil {
		return DirectResult{}, fmt.Errorf("failed to patch cronjob: %w", err)
	}
	return DirectResult{}, nil
}

func reviewCronJobSuspend(entry Entry, obj *unstructured.Unstructured, _ ReviewInput) (PreparedReview, error) {
	suspend := entry.Spec.Key.Action == pkgactions.VerbSuspend
	effect := "Scheduled Jobs can run again. Kubernetes may start missed Jobs according to the CronJob deadline."
	if suspend {
		effect = "The CronJob stops scheduling new Jobs. Jobs already running continue."
	}
	return prepareScalarFieldReview(entry, obj, k8score.CronJobSuspendPatchPath(), "spec.suspend", suspend, effect, nil)
}

// --- Family 4: Restart ---

func restartFieldSpec(target pkgactions.TargetResource) (path []string, displayField, layout, effect string) {
	if target.Group == rollouts.GVR.Group && target.Kind == "Rollout" {
		return rolloutRestartPath, "spec." + rollouts.RestartAtField, time.RFC3339, "Argo Rollouts replaces Pods created before the reviewed restart time."
	}
	return nativeRestartPath, nativeRestartDisplayField, time.RFC3339Nano, "The workload controller rolls Pods using its configured update strategy."
}

func directRestart(ctx context.Context, entry Entry, req DirectRequest) (DirectResult, error) {
	var params DirectRestartParams
	switch p := req.Params.(type) {
	case nil:
	case DirectRestartParams:
		params = p
	case *DirectRestartParams:
		if p != nil {
			params = *p
		}
	default:
		return DirectResult{}, fmt.Errorf("restart requires DirectRestartParams, got %T", req.Params)
	}
	manager := k8score.NewWorkloadManager(req.Client, nil)
	if params.Preconditions != nil && params.Preconditions.UID != "" {
		res, err := manager.RestartReviewedWorkload(ctx, entry.Spec.Target.Kind, req.Namespace, req.Name, *params.Preconditions)
		return DirectResult{Restart: &res}, err
	}
	res, err := manager.RestartWorkloadWithResult(ctx, entry.Spec.Target.Kind, req.Namespace, req.Name)
	return DirectResult{Restart: &res}, err
}

func reviewRestart(entry Entry, obj *unstructured.Unstructured, in ReviewInput) (PreparedReview, error) {
	path, displayField, layout, effect := restartFieldSpec(entry.Spec.Target)
	marker := in.Now.UTC().Format(layout)
	if in.Execute {
		params, ok := in.Params.(pkgactions.RestartExecuteParams)
		if !ok {
			return PreparedReview{}, fmt.Errorf("restart execute requires RestartExecuteParams, got %T", in.Params)
		}
		marker = params.RestartAt
	}
	extraCheck := func(live *unstructured.Unstructured) error {
		if err := k8score.CheckReviewedRestart(live); err != nil {
			code := ErrCodeRestartNotApplicable
			if errors.Is(err, k8score.ErrRestartPaused) {
				code = pkgactions.ErrCodeWorkloadPaused
			}
			return newError(http.StatusConflict, code, err.Error(), "no-write", err)
		}
		return nil
	}
	prepared, err := prepareScalarFieldReview(entry, obj, path, displayField, marker, effect, extraCheck)
	if err != nil {
		return PreparedReview{}, err
	}
	baseCheck := prepared.CheckLive
	prepared.CheckLive = func(live *unstructured.Unstructured) error {
		if err := baseCheck(live); err != nil {
			return err
		}
		if previous, ok := prepared.Before.(string); ok && entry.Spec.Target.Group == rollouts.GVR.Group && entry.Spec.Target.Kind == "Rollout" {
			if prior, err := time.Parse(time.RFC3339, previous); err == nil {
				markerTime, _ := time.Parse(time.RFC3339, marker)
				if !markerTime.After(prior) {
					return newError(http.StatusConflict, pkgactions.ErrCodeActionUnchanged, "the existing rollout restart cutoff already covers the requested time", "no-write", nil)
				}
			}
		}
		return nil
	}
	return prepared, nil
}
