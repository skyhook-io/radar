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
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/workloadrestart"
)

func TestRegistryReviewedCapabilityDerivedFromLiveRegistrations(t *testing.T) {
	reg := NewDefaultRegistry()

	// Add a non-reviewable entry to confirm ReviewedCapability projects only
	// live review-capable registrations.
	nonReviewSpec := pkgactions.Spec{
		ID:         pkgactions.ActionID("batch/CronJob/trigger"),
		Key:        pkgactions.ActionKey{Group: "batch", Kind: "CronJob", Action: "trigger"},
		Target:     pkgactions.TargetResource{Group: "batch", Version: "v1", Kind: "CronJob", Resource: "cronjobs", Scope: pkgactions.ScopeNamespaced},
		Reviewable: false,
	}
	if err := reg.Register(Entry{Spec: nonReviewSpec, GVR: gvrForTarget(nonReviewSpec.Target)}); err != nil {
		t.Fatalf("Register non-reviewable: %v", err)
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
		pkgactions.ActionDeploymentScale,
		pkgactions.ActionStatefulSetRestart,
		pkgactions.ActionStatefulSetScale,
		pkgactions.ActionRolloutRestart,
		pkgactions.ActionRolloutScale,
		pkgactions.ActionCronJobResume,
		pkgactions.ActionCronJobSuspend,
	}
	slices.Sort(want)
	if !slices.Equal(cap.Actions, want) {
		t.Fatalf("ReviewedCapability.Actions = %v, want %v", cap.Actions, want)
	}
}

func TestRegistryValidationAndGroupDisambiguation(t *testing.T) {
	reg := NewRegistry()
	spec, _ := pkgactions.LookupByID(pkgactions.ActionDeploymentScale)
	entry := Entry{Spec: spec, GVR: gvrForTarget(spec.Target), Direct: directScale, Review: reviewScale}
	if err := reg.Register(entry); err != nil {
		t.Fatalf("first Register failed: %v", err)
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
		GVR:  cronGVR,
		Review: func(entry Entry, obj *unstructured.Unstructured, in ReviewInput) (PreparedReview, error) {
			jobName := "nightly-manual-1"
			return PreparedReview{
				Field:          "job.metadata.name",
				Before:         nil,
				After:          jobName,
				Effect:         "Creates a one-off Job from the CronJob template.",
				DigestMaterial: []any{jobName},
				Apply: func(ctx context.Context, client dynamic.Interface, _ schema.GroupVersionResource, live *unstructured.Unstructured) (*unstructured.Unstructured, error) {
					return k8score.NewWorkloadManager(client, nil).TriggerCronJobNamed(ctx, live.GetNamespace(), live.GetName(), jobName)
				},
				Verify: func(_, created *unstructured.Unstructured) error {
					if created.GetName() != jobName {
						return newError(http.StatusConflict, ErrCodeActionNotStored, "unexpected Job name", "reviewed-value-not-confirmed", nil)
					}
					return nil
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
