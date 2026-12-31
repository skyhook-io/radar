package gitops

import (
	"strconv"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func activityCond(typ, status, reason, message, since string) map[string]any {
	return map[string]any{"type": typ, "status": status, "reason": reason, "message": message, "lastTransitionTime": since, "observedGeneration": int64(2)}
}

func fluxRelease(spec map[string]any, annotations map[string]string, status map[string]any) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease",
		"metadata": map[string]any{"name": "web", "namespace": "apps", "generation": int64(2)},
		"spec":     spec,
		"status":   status,
	}}
	obj.SetAnnotations(annotations)
	return obj
}

// A pass in flight is activity; a failure that keeps retrying, or a pause, is
// not, whatever Reconciling condition the object still carries.
func TestFluxActivity(t *testing.T) {
	now := time.Date(2026, 11, 18, 1, 0, 0, 0, time.UTC)
	upgrading := []any{
		activityCond("Reconciling", "True", "Progressing", "Running 'upgrade' action with timeout of 10m0s", "2026-11-18T00:58:00Z"),
		activityCond("Ready", "Unknown", "Progressing", "Running 'upgrade' action with timeout of 10m0s", "2026-11-18T00:58:00Z"),
	}
	cases := map[string]struct {
		spec   map[string]any
		status map[string]any
		want   *Activity
	}{
		"mid-pass": {
			spec:   map[string]any{"timeout": "10m"},
			status: map[string]any{"observedGeneration": int64(2), "conditions": upgrading},
			want:   &Activity{Since: "2026-11-18T00:58:00Z", Message: "Running 'upgrade' action with timeout of 10m0s", Timeout: "10m"},
		},
		"applied, pass running": {
			status: map[string]any{"observedGeneration": int64(2), "conditions": []any{
				activityCond("Ready", "True", "ReconciliationSucceeded", "Release reconciliation succeeded", "2026-11-18T00:00:00Z"),
				activityCond("Reconciling", "True", "Progressing", "", "2026-11-18T00:59:00Z"),
			}},
			want: &Activity{Since: "2026-11-18T00:59:00Z"},
		},
		"failing and retrying": {
			status: map[string]any{"observedGeneration": int64(2), "conditions": []any{
				activityCond("Ready", "False", "InstallFailed", "install failed", "2026-11-18T00:00:00Z"),
				activityCond("Reconciling", "True", "Progressing", "", "2026-11-18T00:59:00Z"),
			}},
		},
		"suspended with a stale pass": {
			spec:   map[string]any{"suspend": true},
			status: map[string]any{"observedGeneration": int64(2), "conditions": upgrading},
		},
		"edited while the controller is away": {
			status: map[string]any{"observedGeneration": int64(1), "conditions": []any{
				map[string]any{"type": "Ready", "status": "True", "reason": "ReconciliationSucceeded", "observedGeneration": int64(1)},
			}},
		},
		"settled": {
			status: map[string]any{"observedGeneration": int64(2), "conditions": []any{
				activityCond("Ready", "True", "ReconciliationSucceeded", "", "2026-11-18T00:00:00Z"),
			}},
		},
	}
	for name, c := range cases {
		got, ok := fluxActivityAt(fluxRelease(c.spec, nil, c.status), now)
		if c.want == nil {
			if ok {
				t.Errorf("%s: activity %+v, want none", name, got)
			}
			continue
		}
		if !ok || got != *c.want {
			t.Errorf("%s: activity %+v (%v), want %+v", name, got, ok, *c.want)
		}
	}
}

// A requested reconcile is pending on a kind that answers requests until it
// is answered, however long that takes, with when it was made when that can
// be told.
func TestFluxReconcileRequested(t *testing.T) {
	now := time.Date(2026, 11, 18, 1, 0, 0, 0, time.UTC)
	fresh := now.Add(-5 * time.Second).Format(time.RFC3339Nano)
	settled := []any{activityCond("Ready", "True", "ReconciliationSucceeded", "", "2026-11-18T00:00:00Z")}
	request := func(kind, token, handled string) (Activity, bool) {
		status := map[string]any{"observedGeneration": int64(2), "conditions": settled}
		if handled != "" {
			status["lastHandledReconcileAt"] = handled
		}
		obj := fluxRelease(nil, map[string]string{"reconcile.fluxcd.io/requestedAt": token}, status)
		if kind == "Kustomization" {
			obj.SetAPIVersion("kustomize.toolkit.fluxcd.io/v1")
		} else if kind == "ResourceSet" {
			obj.SetAPIVersion("fluxcd.controlplane.io/v1")
		}
		obj.SetKind(kind)
		activity, ok := fluxActivityAt(obj, now)
		return activity, ok && activity.Requested
	}
	for name, c := range map[string]struct {
		kind, token, handled string
		pending              bool
		at                   string
	}{
		"fresh":                     {"HelmRelease", fresh, "", true, "2026-11-18T00:59:55Z"},
		"epoch seconds":             {"Kustomization", strconv.FormatInt(now.Add(-5*time.Second).Unix(), 10), "", true, "2026-11-18T00:59:55Z"},
		"answered":                  {"HelmRelease", fresh, fresh, false, ""},
		"unanswered for an hour":    {"HelmRelease", now.Add(-time.Hour).Format(time.RFC3339Nano), "", true, "2026-11-18T00:00:00Z"},
		"resource set":              {"ResourceSet", fresh, "", true, "2026-11-18T00:59:55Z"},
		"kind that never answers":   {"Alert", fresh, "", false, ""},
		"clock a little fast":       {"HelmRelease", now.Add(30 * time.Second).Format(time.RFC3339Nano), "", true, "2026-11-18T01:00:30Z"},
		"dated an hour ahead":       {"HelmRelease", now.Add(time.Hour).Format(time.RFC3339Nano), "", true, ""},
		"epoch milliseconds":        {"HelmRelease", strconv.FormatInt(now.UnixMilli(), 10), "", true, ""},
		"token that can't be dated": {"HelmRelease", "please", "", true, ""},
	} {
		activity, pending := request(c.kind, c.token, c.handled)
		if pending != c.pending || activity.RequestedAt != c.at {
			t.Errorf("%s: pending %v at %q, want %v at %q", name, pending, activity.RequestedAt, c.pending, c.at)
		}
	}
}

// Reconciling=True is kstatus, which Crossplane and others also set; only a
// Flux object is read the Flux way.
func TestFluxActivityIgnoresOtherKinds(t *testing.T) {
	obj := fluxRelease(nil, nil, map[string]any{"conditions": []any{
		activityCond("Reconciling", "True", "Creating", "", "2026-11-18T00:58:00Z"),
	}})
	obj.SetAPIVersion("database.example.org/v1alpha1")
	obj.SetKind("PostgreSQLInstance")
	if activity, ok := FluxActivity(obj); ok {
		t.Errorf("a non-Flux custom resource read as in flight: %+v", activity)
	}
}

func TestArgoActivity(t *testing.T) {
	app := func(operation bool, state map[string]any) *unstructured.Unstructured {
		obj := map[string]any{
			"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
			"metadata": map[string]any{"name": "shop", "namespace": "argocd"},
			"status":   map[string]any{},
		}
		if operation {
			obj["operation"] = map[string]any{"sync": map[string]any{}}
		}
		if state != nil {
			obj["status"] = map[string]any{"operationState": state}
		}
		return &unstructured.Unstructured{Object: obj}
	}
	running, ok := ArgoActivity(app(true, map[string]any{"phase": "Running", "startedAt": "2026-11-18T00:58:00Z", "message": "waiting for healthy state of apps/Deployment/web"}))
	if !ok || running != (Activity{Since: "2026-11-18T00:58:00Z", Message: "waiting for healthy state of apps/Deployment/web"}) {
		t.Errorf("running sync = %+v (%v)", running, ok)
	}
	if requested, ok := ArgoActivity(app(true, map[string]any{"phase": "Succeeded"})); ok {
		t.Errorf("an operation Argo hasn't started can't be bounded, got %+v", requested)
	}
	deleting := app(true, map[string]any{"phase": "Running", "startedAt": "2026-11-18T00:58:00Z"})
	now := metav1.Now()
	deleting.SetDeletionTimestamp(&now)
	if _, ok := ArgoActivity(deleting); ok {
		t.Error("an Application being deleted is no sync in flight")
	}
	if _, ok := ArgoActivity(app(false, map[string]any{"phase": "Succeeded"})); ok {
		t.Error("a finished operation is no activity")
	}
}

func TestActivityData(t *testing.T) {
	if got := (Activity{Requested: true}).Data(); len(got) != 1 || got["requested"] != true {
		t.Errorf("requested data = %v", got)
	}
	if got := (Activity{Since: "t", Timeout: "10m"}).Data(); len(got) != 2 || got["since"] != "t" || got["timeout"] != "10m" {
		t.Errorf("running data = %v", got)
	}
}
