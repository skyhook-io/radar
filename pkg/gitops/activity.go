package gitops

import (
	"strconv"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Activity is what a GitOps controller is doing to an object right now,
// beside its sync and health verdict, which it never changes. Either a pass is
// running (Since, Message and Timeout as the controller reports them), or one
// was requested and the controller hasn't picked it up yet (Requested).
type Activity struct {
	Requested bool
	// Since is when the running pass began (RFC 3339); empty when unknown.
	Since string
	// Message is the controller's own words about the pass.
	Message string
	// Timeout is the pass's timeout as written in the spec ("10m").
	Timeout string
	// Until is when an unanswered request stops counting as pending (RFC
	// 3339), so a surface that isn't rebuilt in the meantime lets it go.
	Until string
}

// Data is the activity as node data, the shape the GitOps tree and topology
// emit under "inFlight".
func (a Activity) Data() map[string]any {
	data := map[string]any{}
	if a.Requested {
		data["requested"] = true
	}
	for key, value := range map[string]string{"since": a.Since, "message": a.Message, "timeout": a.Timeout, "until": a.Until} {
		if value != "" {
			data[key] = value
		}
	}
	return data
}

// FluxActivity reports a Flux object its controller is working on now, or a
// reconcile someone requested that it hasn't picked up yet. Never for a
// suspended object, which isn't worked on whatever conditions it still
// carries, nor for a failed one: a controller keeps Reconciling=True for as
// long as it retries, which can be forever, and there the failure is the news.
func FluxActivity(obj *unstructured.Unstructured) (Activity, bool) {
	return fluxActivityAt(obj, time.Now())
}

func fluxActivityAt(obj *unstructured.Unstructured, now time.Time) (Activity, bool) {
	if obj == nil || obj.GetDeletionTimestamp() != nil || ToolOf(obj) != ToolFluxCD {
		return Activity{}, false
	}
	state := FluxStatus(obj)
	if state.Health == "Suspended" || state.Health == "Degraded" {
		return Activity{}, false
	}
	timeout, _, _ := unstructured.NestedString(obj.Object, "spec", "timeout")
	// Only the controller's own Reconciling=True says a pass is running. A
	// generation it hasn't observed yet is a change waiting for it, which a
	// stopped controller would leave waiting forever.
	if state.Reconciling {
		activity := Activity{Timeout: timeout}
		var readyMessage string
		for _, c := range fluxConditions(obj) {
			switch {
			case c.typ == "Reconciling" && c.status == "True":
				activity.Since, activity.Message = c.lastTransitionTime, c.message
			case c.typ == "Ready" && c.status != "True":
				readyMessage = c.message
			}
		}
		if activity.Message == "" {
			activity.Message = readyMessage
		}
		return activity, true
	}
	if until, ok := fluxReconcileRequestPending(obj, now); ok {
		return Activity{Requested: true, Timeout: timeout, Until: until.UTC().Format(time.RFC3339)}, true
	}
	return Activity{}, false
}

// fluxReconcileRequestKinds are the kinds whose controllers answer a
// reconcile.fluxcd.io/requestedAt annotation by copying it to
// status.lastHandledReconcileAt. The rest (Alert, Provider, ExternalArtifact)
// never do, so an annotation left on one would read as pending forever.
var fluxReconcileRequestKinds = map[string]bool{
	"Kustomization":  true,
	"HelmRelease":    true,
	"GitRepository":  true,
	"OCIRepository":  true,
	"HelmRepository": true,
	"HelmChart":      true,
	"Bucket":         true,
	"Receiver":       true,
}

// fluxReconcileRequestWindow bounds how long an unanswered request counts as
// pending. A running controller picks one up within seconds; past this it is
// not coming, and a spinner would claim otherwise.
const fluxReconcileRequestWindow = 10 * time.Minute

// fluxReconcileRequestPending reports an unanswered request and when it stops
// counting as pending.
func fluxReconcileRequestPending(obj *unstructured.Unstructured, now time.Time) (time.Time, bool) {
	requested := obj.GetAnnotations()["reconcile.fluxcd.io/requestedAt"]
	if requested == "" || !fluxReconcileRequestKinds[obj.GetKind()] {
		return time.Time{}, false
	}
	if handled, _, _ := unstructured.NestedString(obj.Object, "status", "lastHandledReconcileAt"); handled == requested {
		return time.Time{}, false
	}
	at, ok := fluxReconcileRequestTime(requested)
	// A token dated ahead of the clock (skew, or epoch milliseconds read as
	// seconds) would stay pending for as long as it is ahead.
	if !ok || at.After(now.Add(fluxReconcileRequestSkew)) {
		return time.Time{}, false
	}
	until := at.Add(fluxReconcileRequestWindow)
	return until, now.Before(until)
}

// fluxReconcileRequestSkew is how far ahead of Radar's clock a request may be
// dated and still be read: the writer's clock can run a little fast.
const fluxReconcileRequestSkew = time.Minute

// fluxReconcileRequestTime dates a request from its token. Flux treats the
// value as opaque; its CLI and Radar write an RFC 3339 time and its docs use
// `date +%s`. Any other token can't be dated, so it can't be bounded and is
// not read as pending.
func fluxReconcileRequestTime(token string) (time.Time, bool) {
	if at, err := time.Parse(time.RFC3339Nano, token); err == nil {
		return at, true
	}
	if seconds, err := strconv.ParseInt(token, 10, 64); err == nil && seconds > 0 {
		return time.Unix(seconds, 0), true
	}
	return time.Time{}, false
}

// ActivityOf is FluxActivity or ArgoActivity, whichever applies to obj.
func ActivityOf(obj *unstructured.Unstructured) (Activity, bool) {
	if activity, ok := FluxActivity(obj); ok {
		return activity, true
	}
	return ArgoActivity(obj)
}

// ArgoActivity reports an Argo CD Application whose operation Argo is
// running, with its startedAt and message ("waiting for healthy state of
// apps/Deployment/web"). An operation requested and not yet started isn't
// reported: Argo CD records no time for the request, so a controller that
// never picks it up would leave it pending forever.
func ArgoActivity(obj *unstructured.Unstructured) (Activity, bool) {
	if obj == nil || obj.GetKind() != "Application" || ToolOf(obj) != ToolArgoCD {
		return Activity{}, false
	}
	phase, _, _ := unstructured.NestedString(obj.Object, "status", "operationState", "phase")
	if phase != "Running" && phase != "Terminating" {
		return Activity{}, false
	}
	var activity Activity
	activity.Since, _, _ = unstructured.NestedString(obj.Object, "status", "operationState", "startedAt")
	activity.Message, _, _ = unstructured.NestedString(obj.Object, "status", "operationState", "message")
	return activity, true
}
