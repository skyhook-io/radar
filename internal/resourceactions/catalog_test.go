package resourceactions

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/skyhook-io/radar/pkg/gitops"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func TestFullCatalogCountFamiliesAndReviewedCapabilityInvariant(t *testing.T) {
	reg := NewDefaultRegistry()
	entries := reg.Entries()

	const wantTotal = 130
	if len(entries) != wantTotal {
		t.Fatalf("catalog entry count = %d, want %d", len(entries), wantTotal)
	}

	byFamily := map[pkgactions.Family]int{}
	var registeredFluxSyncIDs []pkgactions.ActionID
	for _, e := range entries {
		if !e.Spec.Key.Valid() {
			t.Errorf("invalid key for %q", e.Spec.ID)
		}
		if e.Spec.ID != e.Spec.Key.ID() {
			t.Errorf("ID mismatch: %q != %q", e.Spec.ID, e.Spec.Key.ID())
		}
		byFamily[e.Spec.Family]++
		if e.Spec.Family == FamilyFluxCD && e.Spec.Key.Action == "sync-with-source" {
			registeredFluxSyncIDs = append(registeredFluxSyncIDs, e.Spec.ID)
		}
	}

	wantFamilies := map[pkgactions.Family]int{
		pkgactions.FamilyScale:                        3,
		pkgactions.FamilyDeploymentPause:              2,
		pkgactions.FamilyCronJobSuspend:               2,
		pkgactions.FamilyRestart:                      4,
		pkgactions.FamilyDeploymentPodTemplateLabel:   1,
		pkgactions.FamilyServiceSelectorLabel:         1,
		pkgactions.FamilyDeploymentContainerResources: 1,
		pkgactions.FamilyDeploymentRollback:           1,
		pkgactions.FamilyCronJobTrigger:               1,
		pkgactions.FamilyPodEvict:                     1,
		FamilyWorkloadRollback:                        3,
		FamilyWorkloadImages:                          4,
		FamilyJobSuspend:                              2,
		FamilyExternalSecrets:                         1,
		FamilyRolloutDelivery:                         5,
		FamilyArgoWorkflows:                           2,
		FamilyArgoCD:                                  7,
		FamilyFluxCD:                                  26,
		FamilyCNPG:                                    23,
		FamilyVelero:                                  12,
		FamilyNode:                                    5,
		FamilyPodSession:                              7,
		FamilyGenericResource:                         4,
		FamilyHelm:                                    6,
		FamilyCAPI:                                    1,
		FamilyOperationalProbes:                       5,
	}
	for fam, want := range wantFamilies {
		if got := byFamily[fam]; got != want {
			t.Errorf("family %q count = %d, want %d", fam, got, want)
		}
	}
	if len(byFamily) != len(wantFamilies) {
		t.Errorf("family count = %d, want %d (%v)", len(byFamily), len(wantFamilies), byFamily)
	}

	// Only entries with live callable review implementations are advertised:
	// 13 scalar workload actions + 1 Service routing action + 3 typed reviewed actions = 17 total,
	// with pairwise strictly disjoint route sets.
	cap := reg.ReviewedCapability()
	if len(cap.Actions) != 17 {
		t.Fatalf("ReviewedCapability().Actions count = %d, want 17 (%v)", len(cap.Actions), cap.Actions)
	}
	scalarIDs := reg.ReviewedActionIDs(pkgactions.ReviewRouteScalar)
	serviceIDs := reg.ReviewedActionIDs(pkgactions.ReviewRouteService)
	typedIDs := reg.ReviewedActionIDs(pkgactions.ReviewRouteTyped)
	if len(scalarIDs) != 13 || len(serviceIDs) != 1 || len(typedIDs) != 3 {
		t.Fatalf("scalar=%d (%v) service=%d (%v) typed=%d (%v), want 13, 1, and 3", len(scalarIDs), scalarIDs, len(serviceIDs), serviceIDs, len(typedIDs), typedIDs)
	}
	if !slices.Contains(scalarIDs, pkgactions.ActionDeploymentSetPodTemplateLabel) {
		t.Errorf("scalar reviewed actions missing %q: %v", pkgactions.ActionDeploymentSetPodTemplateLabel, scalarIDs)
	}
	if !slices.Contains(scalarIDs, pkgactions.ActionDeploymentSetContainerResources) {
		t.Errorf("scalar reviewed actions missing %q: %v", pkgactions.ActionDeploymentSetContainerResources, scalarIDs)
	}
	if slices.Contains(scalarIDs, pkgactions.ActionServiceSetSelectorLabel) {
		t.Errorf("Service-only action %q must not be attached to scalar workload route: %v", pkgactions.ActionServiceSetSelectorLabel, scalarIDs)
	}
	if !slices.Equal(serviceIDs, []pkgactions.ActionID{pkgactions.ActionServiceSetSelectorLabel}) {
		t.Errorf("service reviewed actions = %v, want [%s]", serviceIDs, pkgactions.ActionServiceSetSelectorLabel)
	}
	for _, id := range typedIDs {
		if slices.Contains(scalarIDs, id) || slices.Contains(serviceIDs, id) {
			t.Errorf("typed action %q overlaps scalar/service route IDs", id)
		}
	}
	for _, id := range serviceIDs {
		if slices.Contains(scalarIDs, id) || slices.Contains(typedIDs, id) {
			t.Errorf("service action %q overlaps scalar/typed route IDs", id)
		}
	}
	for _, id := range cap.Actions {
		if _, ok := pkgactions.LookupByID(id); !ok {
			t.Errorf("ReviewedCapability advertises %q which is not in pkg/resourceactions trusted specs", id)
		}
	}

	// FluxActionIDs must stay derived from pkg/gitops's authoritative kind table.
	fluxKinds := gitops.FluxKinds()
	if got := FluxActionIDs("reconcile"); len(got) != len(fluxKinds) {
		t.Errorf("FluxActionIDs(reconcile) count = %d, want %d", len(got), len(fluxKinds))
	}
	wantFluxSyncIDs := []pkgactions.ActionID{
		"helm.toolkit.fluxcd.io/HelmRelease/sync-with-source",
		"kustomize.toolkit.fluxcd.io/Kustomization/sync-with-source",
	}
	if got := FluxActionIDs("sync-with-source"); !slices.Equal(got, wantFluxSyncIDs) {
		t.Errorf("FluxActionIDs(sync-with-source) = %v, want %v", got, wantFluxSyncIDs)
	}
	if !slices.Equal(registeredFluxSyncIDs, wantFluxSyncIDs) {
		t.Errorf("registered Flux sync-with-source IDs = %v, want %v", registeredFluxSyncIDs, wantFluxSyncIDs)
	}

	wantRolloutIDs := []pkgactions.ActionID{
		"argoproj.io/Rollout/abort",
		"argoproj.io/Rollout/promote",
		"argoproj.io/Rollout/promote-full",
		"argoproj.io/Rollout/retry",
		"argoproj.io/Rollout/skip-step",
	}
	if got := reg.FamilyActionIDs(FamilyRolloutDelivery); !slices.Equal(got, wantRolloutIDs) {
		t.Errorf("FamilyActionIDs(FamilyRolloutDelivery) = %v, want %v", got, wantRolloutIDs)
	}
}

func TestCatalogPermissionBoundaryAndHTTPBinding(t *testing.T) {
	reg := NewDefaultRegistry()

	// Reviewed actions retain their typed, checked permission metadata from
	// pkg/resourceactions (reviewed-only routing entries intentionally omit
	// DirectPermissions and keep read/evidence PreviewPermissions distinct from
	// write-dispatching ExecutePermissions); non-reviewed catalog entries carry
	// no speculative catalog-only permission lists.
	for _, e := range reg.Entries() {
		if e.Spec.Reviewable {
			if len(e.Spec.PreviewPermissions) == 0 || len(e.Spec.ExecutePermissions) == 0 {
				t.Errorf("reviewed entry %q lost typed permission metadata: %+v", e.Spec.ID, e.Spec)
			}
			isReviewedOnly := e.Spec.ID == pkgactions.ActionDeploymentSetPodTemplateLabel ||
				e.Spec.ID == pkgactions.ActionServiceSetSelectorLabel ||
				e.Spec.ID == pkgactions.ActionDeploymentSetContainerResources
			if isReviewedOnly {
				if len(e.Spec.DirectPermissions) != 0 {
					t.Errorf("reviewed-only entry %q should not declare DirectPermissions: %+v", e.Spec.ID, e.Spec.DirectPermissions)
				}
			} else if len(e.Spec.DirectPermissions) == 0 {
				t.Errorf("direct+reviewed entry %q lost DirectPermissions: %+v", e.Spec.ID, e.Spec)
			}
			continue
		}
		if len(e.Spec.DirectPermissions) != 0 || len(e.Spec.PreviewPermissions) != 0 || len(e.Spec.ExecutePermissions) != 0 {
			t.Errorf("non-reviewed catalog entry %q should not carry speculative permission lists: %+v", e.Spec.ID, e.Spec)
		}
	}

	// Port-forward stop is registered as its own lifecycle operation alongside start.
	if _, ok := reg.LookupByID(ActionPodPortForwardStop); !ok {
		t.Fatalf("missing %q in default registry", ActionPodPortForwardStop)
	}

	// Job suspend/resume and ExternalSecret refresh are registered as non-reviewed
	// group-qualified direct actions; ExternalSecret leaves Spec.Target.Version empty for
	// live cluster discovery across v1/v1beta1.
	for _, id := range []pkgactions.ActionID{ActionJobSuspend, ActionJobResume, ActionExternalSecretRefresh} {
		entry, ok := reg.LookupByID(id)
		if !ok {
			t.Fatalf("missing %q in default registry", id)
		}
		if entry.Spec.Reviewable || entry.AllowUnqualified {
			t.Errorf("%q reviewable=%v allowUnqualified=%v, want false/false", id, entry.Spec.Reviewable, entry.AllowUnqualified)
		}
	}
	esEntry, _ := reg.LookupByID(ActionExternalSecretRefresh)
	if esEntry.Spec.Target.Version != "" {
		t.Errorf("%q Spec.Target.Version = %q, want empty for live version discovery", ActionExternalSecretRefresh, esEntry.Spec.Target.Version)
	}
	if _, ok := reg.ResolveUnqualified("Job", pkgactions.VerbSuspend); ok {
		t.Error("batch/Job/suspend unexpectedly resolved unqualified")
	}
	if _, ok := reg.ResolveUnqualified("ExternalSecret", "refresh"); ok {
		t.Error("external-secrets.io/ExternalSecret/refresh unexpectedly resolved unqualified")
	}

	// Verify BindHTTPHandler preserves ServeHTTP and exposes single and multi-ID RouteBindings.
	called := false
	h := BindHTTPHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusSwitchingProtocols)
	}), ActionPodExec)
	binding, ok := UnwrapRouteBinding(h)
	if !ok || !slices.Equal(binding.ActionIDs, []pkgactions.ActionID{ActionPodExec}) {
		t.Fatalf("UnwrapRouteBinding = %+v, %v", binding, ok)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/pods/default/app/exec", nil))
	if !called || rec.Code != http.StatusSwitchingProtocols {
		t.Fatalf("ServeHTTP called=%v code=%d", called, rec.Code)
	}

	multiIDs := []pkgactions.ActionID{ActionPodPortForward, ActionPodPortForwardStop}
	multi := BindHTTPHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), multiIDs...)
	multiIDs[0] = "mutated/after/bind"
	multiBinding, ok := UnwrapRouteBinding(multi)
	if !ok || !slices.Equal(multiBinding.ActionIDs, []pkgactions.ActionID{ActionPodPortForward, ActionPodPortForwardStop}) {
		t.Fatalf("multi-ID UnwrapRouteBinding = %+v, %v", multiBinding, ok)
	}
}
