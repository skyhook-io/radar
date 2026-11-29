package resourceactions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/workloadrestart"
)

func TestRegistryReviewedCapabilityDerivedFromLiveRegistrations(t *testing.T) {
	reg := NewDefaultRegistry()

	// Confirm non-reviewable catalog entries exist in Default() but are excluded
	// from ReviewedCapability().
	nodeDrain, ok := reg.LookupByID(ActionNodeDrain)
	if !ok || nodeDrain.Spec.Reviewable {
		t.Fatalf("expected non-reviewable %q in default registry, got %+v, %v", ActionNodeDrain, nodeDrain.Spec, ok)
	}
	// Confirm promoted entries retain their direct catalog IDs and gain typed review.
	for _, id := range []pkgactions.ActionID{
		pkgactions.ActionDeploymentRollback,
		pkgactions.ActionCronJobTrigger,
		pkgactions.ActionPodEvict,
	} {
		entry, ok := reg.LookupByID(id)
		if !ok || !entry.Spec.Reviewable || entry.Spec.ReviewRoute != pkgactions.ReviewRouteTyped || entry.TypedReview == nil {
			t.Fatalf("expected typed reviewable %q in default registry, got %+v (ok=%v)", id, entry.Spec, ok)
		}
	}

	cap := reg.ReviewedCapability()
	if cap.ContractVersion != pkgactions.ContractVersion {
		t.Fatalf("ContractVersion = %d, want %d", cap.ContractVersion, pkgactions.ContractVersion)
	}
	want := []pkgactions.ActionID{
		pkgactions.ActionDaemonSetRestart,
		pkgactions.ActionDeploymentPause,
		pkgactions.ActionDeploymentRestart,
		pkgactions.ActionDeploymentResume,
		pkgactions.ActionDeploymentRollback,
		pkgactions.ActionDeploymentScale,
		pkgactions.ActionDeploymentSetContainerResources,
		pkgactions.ActionDeploymentSetPodTemplateLabel,
		pkgactions.ActionServiceSetSelectorLabel,
		pkgactions.ActionStatefulSetRestart,
		pkgactions.ActionStatefulSetScale,
		pkgactions.ActionRolloutRestart,
		pkgactions.ActionRolloutScale,
		pkgactions.ActionCronJobResume,
		pkgactions.ActionCronJobSuspend,
		pkgactions.ActionCronJobTrigger,
		pkgactions.ActionPodEvict,
	}
	slices.Sort(want)
	if !slices.Equal(cap.Actions, want) {
		t.Fatalf("ReviewedCapability.Actions = %v, want %v", cap.Actions, want)
	}

	// Verify routing and sizing entries have distinct catalog registrations and route boundaries.
	depLabel, ok := reg.LookupByID(pkgactions.ActionDeploymentSetPodTemplateLabel)
	if !ok || !depLabel.Spec.Reviewable || depLabel.Spec.ReviewRoute != pkgactions.ReviewRouteScalar || depLabel.Review == nil || depLabel.TypedReview != nil {
		t.Fatalf("unexpected Deployment routing entry: %+v (ok=%v)", depLabel.Spec, ok)
	}
	depSizing, ok := reg.LookupByID(pkgactions.ActionDeploymentSetContainerResources)
	if !ok || !depSizing.Spec.Reviewable || depSizing.Spec.ReviewRoute != pkgactions.ReviewRouteScalar || depSizing.Review == nil || depSizing.TypedReview != nil {
		t.Fatalf("unexpected Deployment sizing entry: %+v (ok=%v)", depSizing.Spec, ok)
	}
	svcLabel, ok := reg.LookupByID(pkgactions.ActionServiceSetSelectorLabel)
	if !ok || !svcLabel.Spec.Reviewable || svcLabel.Spec.ReviewRoute != pkgactions.ReviewRouteService || svcLabel.Review == nil || svcLabel.TypedReview != nil || svcLabel.AllowUnqualified {
		t.Fatalf("unexpected Service routing entry: %+v (ok=%v allowUnqualified=%v)", svcLabel.Spec, ok, svcLabel.AllowUnqualified)
	}
	if _, ok := reg.ResolveUnqualified("Service", pkgactions.VerbSetServiceSelectorLabel); ok {
		t.Error("core/Service/setServiceSelectorLabel unexpectedly resolved unqualified")
	}
	if got, ok := reg.Resolve("", "Service", pkgactions.VerbSetServiceSelectorLabel); !ok || got.Spec.ID != pkgactions.ActionServiceSetSelectorLabel {
		t.Fatalf("Resolve('', Service, setServiceSelectorLabel) = %q, %v", got.Spec.ID, ok)
	}
}

func TestRegistryValidationAndGroupDisambiguation(t *testing.T) {
	reg := NewRegistry()
	spec, _ := pkgactions.LookupByID(pkgactions.ActionDeploymentScale)
	entry := Entry{Spec: spec, Direct: directScale, Review: reviewScale}
	if err := reg.Register(entry); err != nil {
		t.Fatalf("first Register failed: %v", err)
	}
	wantDeployGVR := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	if gotGVR, err := entry.ResolveGVR(func(group, kind, resource string) (schema.GroupVersionResource, bool) {
		t.Errorf("ResolveGVR unexpectedly called resolver for fixed-version target %s/%s", group, kind)
		return schema.GroupVersionResource{}, false
	}); err != nil || gotGVR != wantDeployGVR {
		t.Fatalf("ResolveGVR(fixed) = %v, %v; want %v", gotGVR, err, wantDeployGVR)
	}
	if err := reg.Register(entry); err == nil {
		t.Error("duplicate Register succeeded, want error")
	}

	badReview := Entry{
		Spec: pkgactions.Spec{
			Key:        pkgactions.ActionKey{Group: "batch", Kind: "CronJob", Action: "trigger"},
			Reviewable: false,
		},
		Review: reviewCronJobSuspend,
	}
	if err := reg.Register(badReview); err == nil {
		t.Error("Register allowed Review handler when Spec.Reviewable is false")
	}

	if got, ok := reg.Resolve("apps", "deployments", "scale"); !ok || got.Spec.ID != pkgactions.ActionDeploymentScale {
		t.Fatalf("Resolve(apps, deployments, scale) = %v, %v", got.Spec.ID, ok)
	}
	for _, wrongGroup := range []string{"", "custom.example.com", "extensions"} {
		if got, ok := reg.Resolve(wrongGroup, "Deployment", "scale"); ok {
			t.Errorf("Resolve(%q, Deployment, scale) unexpectedly matched %q", wrongGroup, got.Spec.ID)
		}
	}

	// Custom CRD with explicit group and dynamic version discovery resolves by
	// explicit group only, never unqualified unless opted in.
	extSecretKey := pkgactions.ActionKey{Group: "external-secrets.io", Kind: "ExternalSecret", Action: "refresh"}
	if err := reg.Register(Entry{
		Spec: pkgactions.Spec{
			ID:     extSecretKey.ID(),
			Key:    extSecretKey,
			Target: pkgactions.TargetResource{Group: "external-secrets.io", Kind: "ExternalSecret", Resource: "externalsecrets", Scope: pkgactions.ScopeNamespaced},
		},
		Aliases: []string{"es"},
	}); err != nil {
		t.Fatalf("Register ExternalSecret: %v", err)
	}
	if got, ok := reg.Resolve("external-secrets.io", "es", "refresh"); !ok || got.Spec.ID != extSecretKey.ID() {
		t.Fatalf("Resolve(external-secrets.io, es, refresh) = %q, %v", got.Spec.ID, ok)
	}
	if _, ok := reg.ResolveUnqualified("externalsecrets", "refresh"); ok {
		t.Error("CRD without AllowUnqualified unexpectedly resolved unqualified")
	}
	extEntry, _ := reg.Lookup(extSecretKey)
	if _, err := extEntry.ResolveGVR(nil); err == nil {
		t.Error("ResolveGVR(nil) succeeded for dynamic-version CRD, want error")
	}
	wantGVR := schema.GroupVersionResource{Group: "external-secrets.io", Version: "v1beta1", Resource: "externalsecrets"}
	gotGVR, err := extEntry.ResolveGVR(func(group, kind, resource string) (schema.GroupVersionResource, bool) {
		if group == "external-secrets.io" && kind == "ExternalSecret" {
			return wantGVR, true
		}
		return schema.GroupVersionResource{}, false
	})
	if err != nil || gotGVR != wantGVR {
		t.Fatalf("ResolveGVR = %v, %v; want %v", gotGVR, err, wantGVR)
	}
	// Discovered mapping with mismatched resource must be rejected when Target.Resource is specified.
	if _, err := extEntry.ResolveGVR(func(group, kind, resource string) (schema.GroupVersionResource, bool) {
		return schema.GroupVersionResource{Group: "external-secrets.io", Version: "v1beta1", Resource: "otherresources"}, true
	}); err == nil {
		t.Error("ResolveGVR accepted mismatched resource, want error")
	}

	// Group-qualified alias collision must fail before inserting any registry entries.
	collidingKey := pkgactions.ActionKey{Group: "external-secrets.io", Kind: "ClusterExternalSecret", Action: "refresh"}
	if err := reg.Register(Entry{
		Spec: pkgactions.Spec{
			ID:     collidingKey.ID(),
			Key:    collidingKey,
			Target: pkgactions.TargetResource{Group: "external-secrets.io", Kind: "ClusterExternalSecret", Resource: "clusterexternalsecrets", Scope: pkgactions.ScopeCluster},
		},
		Aliases:          []string{"es"},
		AllowUnqualified: true,
	}); err == nil {
		t.Fatal("Register allowed group-qualified alias collision, want error")
	}
	if _, ok := reg.Lookup(collidingKey); ok {
		t.Error("colliding entry leaked into byKey after failed Register")
	}
	if _, ok := reg.LookupByID(collidingKey.ID()); ok {
		t.Error("colliding entry leaked into byID after failed Register")
	}
	if _, ok := reg.Resolve("external-secrets.io", "ClusterExternalSecret", "refresh"); ok {
		t.Error("colliding entry leaked into byGroupName after failed Register")
	}
	if _, ok := reg.ResolveUnqualified("ClusterExternalSecret", "refresh"); ok {
		t.Error("colliding entry leaked into byUnqualified after failed Register")
	}
	if got, ok := reg.Resolve("external-secrets.io", "es", "refresh"); !ok || got.Spec.ID != extSecretKey.ID() {
		t.Fatalf("existing alias corrupted after collision: %q, %v", got.Spec.ID, ok)
	}

	// Old kind spellings are preserved: no invented "ro" alias and no whitespace padding.
	def := NewDefaultRegistry()
	if _, ok := def.ResolveUnqualified("ro", pkgactions.VerbScale); ok {
		t.Error("ResolveUnqualified unexpectedly accepted non-legacy alias 'ro'")
	}
	if _, ok := def.ResolveUnqualified(" Deployment ", pkgactions.VerbScale); ok {
		t.Error("ResolveUnqualified unexpectedly accepted whitespace-padded kind")
	}

	// Ambiguous unqualified spellings across two groups are refused unqualified
	// while remaining unambiguous with explicit group.
	knativeSvc := pkgactions.ActionKey{Group: "serving.knative.dev", Kind: "Service", Action: "delete"}
	coreSvc := pkgactions.ActionKey{Group: "", Kind: "Service", Action: "delete"}
	for _, e := range []Entry{
		{Spec: pkgactions.Spec{ID: coreSvc.ID(), Key: coreSvc, Target: pkgactions.TargetResource{Group: "", Version: "v1", Kind: "Service", Resource: "services", Scope: pkgactions.ScopeNamespaced}}, AllowUnqualified: true},
		{Spec: pkgactions.Spec{ID: knativeSvc.ID(), Key: knativeSvc, Target: pkgactions.TargetResource{Group: "serving.knative.dev", Version: "v1", Kind: "Service", Resource: "services", Scope: pkgactions.ScopeNamespaced}}, AllowUnqualified: true},
	} {
		if err := reg.Register(e); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := reg.ResolveUnqualified("Service", "delete"); ok {
		t.Error("ambiguous unqualified Service/delete resolved, want false")
	}
	if got, ok := reg.Resolve("", "Service", "delete"); !ok || got.Spec.ID != coreSvc.ID() {
		t.Fatalf("Resolve('', Service, delete) = %q, %v", got.Spec.ID, ok)
	}
	if got, ok := reg.Resolve("serving.knative.dev", "Service", "delete"); !ok || got.Spec.ID != knativeSvc.ID() {
		t.Fatalf("Resolve(serving.knative.dev, Service, delete) = %q, %v", got.Spec.ID, ok)
	}
}

func TestDirectPatchOnlyActionsIssueSinglePatch(t *testing.T) {
	reg := NewDefaultRegistry()

	cases := []struct {
		name      string
		key       pkgactions.ActionKey
		obj       *unstructured.Unstructured
		params    any
		patchPath []string
		wantVal   any
	}{
		{
			name: "scale deployment to zero",
			key:  pkgactions.ActionKey{Group: "apps", Kind: "Deployment", Action: "scale"},
			obj: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "apps/v1", "kind": "Deployment",
				"metadata": map[string]any{"name": "web", "namespace": "prod"},
				"spec":     map[string]any{"replicas": int64(3)},
			}},
			params:    pkgactions.ScaleParams{Replicas: 0},
			patchPath: []string{"spec", "replicas"},
			wantVal:   float64(0),
		},
		{
			name: "scale rollout",
			key:  pkgactions.ActionKey{Group: "argoproj.io", Kind: "Rollout", Action: "scale"},
			obj: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
				"metadata": map[string]any{"name": "web", "namespace": "prod"},
				"spec":     map[string]any{"replicas": int64(2)},
			}},
			params:    pkgactions.ScaleParams{Replicas: 5},
			patchPath: []string{"spec", "replicas"},
			wantVal:   float64(5),
		},
		{
			name: "pause deployment",
			key:  pkgactions.ActionKey{Group: "apps", Kind: "Deployment", Action: "pause"},
			obj: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "apps/v1", "kind": "Deployment",
				"metadata": map[string]any{"name": "web", "namespace": "prod"},
				"spec":     map[string]any{"paused": false},
			}},
			params:    pkgactions.NoParams{},
			patchPath: []string{"spec", "paused"},
			wantVal:   true,
		},
		{
			name: "suspend cronjob",
			key:  pkgactions.ActionKey{Group: "batch", Kind: "CronJob", Action: "suspend"},
			obj: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "batch/v1", "kind": "CronJob",
				"metadata": map[string]any{"name": "web", "namespace": "prod"},
				"spec":     map[string]any{"suspend": false},
			}},
			params:    pkgactions.NoParams{},
			patchPath: []string{"spec", "suspend"},
			wantVal:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), tc.obj)
			if _, err := reg.ExecuteDirect(context.Background(), tc.key, DirectRequest{
				Client:    dyn,
				Namespace: "prod",
				Name:      "web",
				Params:    tc.params,
			}); err != nil {
				t.Fatalf("ExecuteDirect: %v", err)
			}
			actions := dyn.Actions()
			if len(actions) != 1 || actions[0].GetVerb() != "patch" {
				t.Fatalf("expected 1 patch-only call, got %v", actions)
			}
			var patch map[string]any
			if err := json.Unmarshal(actions[0].(clienttesting.PatchAction).GetPatch(), &patch); err != nil {
				t.Fatal(err)
			}
			got, found, err := unstructured.NestedFieldNoCopy(patch, tc.patchPath...)
			if err != nil || !found || got != tc.wantVal {
				t.Fatalf("patch %v: field %v = %v (found=%v), want %v", patch, tc.patchPath, got, found, tc.wantVal)
			}
		})
	}
}

func TestDirectRestartModes(t *testing.T) {
	reg := NewDefaultRegistry()

	t.Run("unconditional statefulset is patch-only", func(t *testing.T) {
		sts := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "StatefulSet",
			"metadata": map[string]any{"name": "db", "namespace": "prod", "uid": "uid-1", "resourceVersion": "7"},
			"spec":     map[string]any{},
		}}
		dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), sts)
		res, err := reg.ExecuteDirect(context.Background(), pkgactions.ActionKey{Group: "apps", Kind: "StatefulSet", Action: "restart"}, DirectRequest{
			Client: dyn, Namespace: "prod", Name: "db",
		})
		if err != nil {
			t.Fatalf("ExecuteDirect: %v", err)
		}
		if res.Restart == nil || !res.Restart.Changed || res.Restart.RestartedAt == "" {
			t.Fatalf("unexpected restart result: %+v", res.Restart)
		}
		if len(dyn.Actions()) != 1 || dyn.Actions()[0].GetVerb() != "patch" {
			t.Fatalf("expected single patch, got %v", dyn.Actions())
		}
	})

	t.Run("guarded restart retries conflict when RV is omitted and stops when pinned", func(t *testing.T) {
		deployGVR := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
		dep := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "Deployment",
			"metadata": map[string]any{"name": "web", "namespace": "prod", "uid": "uid-1", "resourceVersion": "7"},
			"spec":     map[string]any{},
		}}
		dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), dep)
		conflicts := 0
		dyn.PrependReactor("patch", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
			if conflicts == 0 {
				conflicts++
				dep.SetResourceVersion("8")
				_ = dyn.Tracker().Update(deployGVR, dep, "prod")
				return true, nil, apierrors.NewConflict(deployGVR.GroupResource(), "web", errors.New("modified"))
			}
			return false, nil, nil
		})
		res, err := reg.ExecuteDirect(context.Background(), pkgactions.ActionKey{Group: "apps", Kind: "Deployment", Action: "restart"}, DirectRequest{
			Client: dyn, Namespace: "prod", Name: "web",
			Params: DirectRestartParams{Preconditions: &workloadrestart.Preconditions{UID: "uid-1"}},
		})
		if err != nil || res.Restart == nil || !res.Restart.Changed {
			t.Fatalf("expected conflict retry to succeed, got res=%+v err=%v", res.Restart, err)
		}

		// Pinned resourceVersion refuses on stale version without patching.
		_, err = reg.ExecuteDirect(context.Background(), pkgactions.ActionKey{Group: "apps", Kind: "Deployment", Action: "restart"}, DirectRequest{
			Client: dyn, Namespace: "prod", Name: "web",
			Params: DirectRestartParams{Preconditions: &workloadrestart.Preconditions{UID: "uid-1", ResourceVersion: "7"}},
		})
		if !errors.Is(err, workloadrestart.ErrChanged) {
			t.Fatalf("expected workloadrestart.ErrChanged for stale RV, got %v", err)
		}
	})
}

// TestReviewLifecycleSupportsChildCreation proves the PreparedReview boundary
// accommodates non-patch operations (such as CronJob child Job creation) without
// changing the review lifecycle.
func TestReviewLifecycleSupportsChildCreation(t *testing.T) {
	reg := NewRegistry()
	cronGVR := schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "cronjobs"}
	jobGVR := schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}
	triggerKey := pkgactions.ActionKey{Group: "batch", Kind: "CronJob", Action: "trigger"}
	spec := pkgactions.Spec{
		ID:         triggerKey.ID(),
		Key:        triggerKey,
		Target:     pkgactions.TargetResource{Group: "batch", Version: "v1", Kind: "CronJob", Resource: "cronjobs", Scope: pkgactions.ScopeNamespaced},
		Reviewable: true,
	}
	if err := reg.Register(Entry{
		Spec: spec,
		Review: func(entry Entry, obj *unstructured.Unstructured, in ReviewInput) (PreparedReview, error) {
			jobName := "nightly-manual-1"
			return PreparedReview{
				Field:          "job.metadata.name",
				Before:         nil,
				After:          jobName,
				Effect:         "Creates a one-off Job from the CronJob template.",
				DigestMaterial: []any{jobName},
				Execute: func(ctx context.Context, client dynamic.Interface, _ schema.GroupVersionResource, live *unstructured.Unstructured, _ *pkgactions.ReviewView) (string, error) {
					created, err := k8score.NewWorkloadManager(client, nil).TriggerCronJobNamed(ctx, live.GetNamespace(), live.GetName(), jobName)
					if err != nil {
						return "", err
					}
					if created.GetName() != jobName {
						return "", newError(http.StatusConflict, pkgactions.ErrCodeActionNotStored, "unexpected Job name", "reviewed-value-not-confirmed", nil)
					}
					return "stored", nil
				},
			}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}

	cj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "batch/v1", "kind": "CronJob",
		"metadata": map[string]any{"name": "nightly", "namespace": "prod", "uid": "cj-1", "resourceVersion": "3"},
		"spec":     map[string]any{"jobTemplate": map[string]any{"spec": map[string]any{}}},
	}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cronGVR: "CronJobList", jobGVR: "JobList",
	}, cj)

	entry, _ := reg.Lookup(triggerKey)
	preview, err := reg.RunReviewed(context.Background(), entry, nil, ReviewedRequest{
		Client: dyn, Kind: "CronJob", Namespace: "prod", Name: "nightly",
		Envelope: pkgactions.ReviewRequest{Action: "trigger"},
		Now:      time.Now().UTC(),
	})
	if err != nil || preview.View.After != "nightly-manual-1" {
		t.Fatalf("preview = %+v, err = %v", preview, err)
	}

	execOut, err := reg.RunReviewed(context.Background(), entry, nil, ReviewedRequest{
		Client: dyn, Kind: "CronJob", Namespace: "prod", Name: "nightly",
		Envelope: pkgactions.ReviewRequest{
			Action:      "trigger",
			UID:         preview.View.UID,
			ReviewToken: preview.View.ReviewToken,
		},
		Execute: true,
		Now:     time.Now().UTC(),
	})
	if err != nil || execOut.AuditOutcome != "stored" {
		t.Fatalf("execute = %+v, err = %v", execOut, err)
	}
	if _, err := dyn.Tracker().Get(jobGVR, "prod", "nightly-manual-1"); err != nil {
		t.Fatalf("expected created child Job: %v", err)
	}
}

func TestReviewedFailedInitialGETAuditsNoWrite(t *testing.T) {
	reg := NewDefaultRegistry()
	entry, ok := reg.LookupByID(pkgactions.ActionDeploymentScale)
	if !ok {
		t.Fatal("missing deployment scale entry")
	}

	cases := []struct {
		name       string
		getErr     error
		wantStatus int
		wantCode   string
	}{
		{"not found", apierrors.NewNotFound(schema.GroupResource{Group: "apps", Resource: "deployments"}, "web"), http.StatusNotFound, pkgactions.ErrCodeWorkloadNotFound},
		{"forbidden", apierrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "deployments"}, "web", errors.New("denied")), http.StatusForbidden, ""},
		{"upstream failure", errors.New("connection refused"), http.StatusBadGateway, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
			dyn.PrependReactor("get", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
				return true, nil, tc.getErr
			})
			_, err := reg.RunReviewed(context.Background(), entry, pkgactions.ScaleParams{Replicas: 2}, ReviewedRequest{
				Client:    dyn,
				Kind:      "Deployment",
				Namespace: "prod",
				Name:      "web",
				Envelope:  pkgactions.ReviewRequest{Action: "scale", UID: "uid-1", ReviewToken: "aa"},
				Execute:   true,
				Now:       time.Now().UTC(),
			})
			var actionErr *Error
			if !errors.As(err, &actionErr) {
				t.Fatalf("expected *Error, got %T (%v)", err, err)
			}
			if actionErr.Status != tc.wantStatus || actionErr.Code != tc.wantCode {
				t.Fatalf("status=%d code=%q, want status=%d code=%q", actionErr.Status, actionErr.Code, tc.wantStatus, tc.wantCode)
			}
			if actionErr.AuditOutcome != "no-write" {
				t.Fatalf("AuditOutcome = %q, want %q on failed initial GET", actionErr.AuditOutcome, "no-write")
			}
		})
	}
}

func TestLabelParamsMatchesKubernetesValidation(t *testing.T) {
	keys := []string{
		"",
		"app",
		"routing.example.com/track",
		"a.b-c/d_e.f-1",
		"bad key",
		"/track",
		"prefix/",
		"a/b/c",
		"UPPER.example.com/track",
		"-leading",
		"trailing-",
		"a..b/track",
	}
	values := []string{
		"",
		"stable",
		"v1.2_3-rc1",
		"-bad",
		"bad-",
		"has space",
		"bad/slash",
	}
	for _, k := range keys {
		for _, v := range values {
			val := v
			_, err := pkgactions.ValidateLabelParams(k, &val, false)
			k8sOK := len(validation.IsQualifiedName(k)) == 0 && len(validation.IsValidLabelValue(v)) == 0
			if (err == nil) != k8sOK {
				t.Errorf("ValidateLabelParams(%q, %q): ok=%v (err=%v), k8s validation ok=%v", k, v, err == nil, err, k8sOK)
			}
		}
	}
}

func TestLiveResourceValueValidation(t *testing.T) {
	for _, tc := range []struct {
		dimension, raw, want string
	}{
		{"cpu", "1000m", "1"},
		{"cpu", "500m", "500m"},
		{"memory", "1024Mi", "1Gi"},
		{"memory", "536870912", "512Mi"},
		{"memory", "1e999999999", ""},
		{"memory", "400m", ""},
		{"cpu", "-100m", ""},
	} {
		got, err := liveResourceValue(tc.raw, tc.dimension)
		if (err != nil) != (tc.want == "") || string(got) != tc.want {
			t.Errorf("liveResourceValue(%q, %q) = %q, %v; want %q", tc.raw, tc.dimension, got, err, tc.want)
		}
	}
}

func TestRegistryResolveReviewedEntryAndPreconditions(t *testing.T) {
	reg := NewDefaultRegistry()

	if _, ok := (*Registry)(nil).ResolveReviewedEntry(pkgactions.ReviewRouteScalar, "", false, "Deployment", "scale"); ok {
		t.Error("nil registry unexpectedly resolved reviewed entry")
	}

	// Scalar and Service routes resolve their respective reviewed entries.
	for _, tc := range []struct {
		route    pkgactions.ReviewRoute
		group    string
		hasGroup bool
		kind     string
		action   string
		wantID   pkgactions.ActionID
	}{
		{pkgactions.ReviewRouteScalar, "", false, "deploy", "scale", pkgactions.ActionDeploymentScale},
		{pkgactions.ReviewRouteScalar, "apps", true, "Deployment", "setContainerResources", pkgactions.ActionDeploymentSetContainerResources},
		{pkgactions.ReviewRouteScalar, "", false, "Deployment", "setPodTemplateLabel", pkgactions.ActionDeploymentSetPodTemplateLabel},
		{pkgactions.ReviewRouteService, "", true, "Service", "setServiceSelectorLabel", pkgactions.ActionServiceSetSelectorLabel},
	} {
		entry, ok := reg.ResolveReviewedEntry(tc.route, tc.group, tc.hasGroup, tc.kind, tc.action)
		if !ok || entry.Spec.ID != tc.wantID {
			t.Errorf("ResolveReviewedEntry(%+v) = %q, %v; want %q, true", tc, entry.Spec.ID, ok, tc.wantID)
		}
	}

	// Route gating excludes cross-route, unqualified Service, typed, non-reviewable, and unknown routes.
	for _, tc := range []struct {
		route    pkgactions.ReviewRoute
		group    string
		hasGroup bool
		kind     string
		action   string
	}{
		{pkgactions.ReviewRouteScalar, "", false, "Service", "setServiceSelectorLabel"},
		{pkgactions.ReviewRouteScalar, "", true, "Service", "setServiceSelectorLabel"},
		{pkgactions.ReviewRouteService, "", false, "Service", "setServiceSelectorLabel"},
		{pkgactions.ReviewRouteService, "apps", true, "Deployment", "scale"},
		{pkgactions.ReviewRouteScalar, "", false, "Deployment", "rollback"},
		{pkgactions.ReviewRouteScalar, "", false, "Pod", "evict"},
		{pkgactions.ReviewRouteTyped, "apps", true, "Deployment", "rollback"},
		{pkgactions.ReviewRouteTyped, "", true, "Pod", "evict"},
		{"", "", false, "Deployment", "scale"},
		{pkgactions.ReviewRouteScalar, "", false, "Node", "drain"},
	} {
		if entry, ok := reg.ResolveReviewedEntry(tc.route, tc.group, tc.hasGroup, tc.kind, tc.action); ok {
			t.Errorf("ResolveReviewedEntry(%+v) unexpectedly matched %q", tc, entry.Spec.ID)
		}
	}

	// ResolveReviewed retains preview-only precondition validation and the helpful Service wrong-route error.
	if _, _, err := reg.ResolveReviewed(ReviewedRequest{
		Route:    pkgactions.ReviewRouteScalar,
		Kind:     "Deployment",
		Envelope: pkgactions.ReviewRequest{Action: "pause", UID: "uid-1"},
		Execute:  false,
	}); err == nil || errors.Is(err, ErrUnsupportedAction) {
		t.Fatalf("preview with uid: got err=%v, want precondition error", err)
	}
	if _, _, err := reg.ResolveReviewed(ReviewedRequest{
		Route:    pkgactions.ReviewRouteScalar,
		Kind:     "Service",
		Envelope: pkgactions.ReviewRequest{Action: "setServiceSelectorLabel"},
		Execute:  false,
	}); err == nil || !errors.Is(err, ErrUnsupportedAction) || err.Error() != "use the Service action endpoint for a Service selector change" {
		t.Fatalf("scalar route Service selector error = %v, want Service action endpoint guidance", err)
	}
}
