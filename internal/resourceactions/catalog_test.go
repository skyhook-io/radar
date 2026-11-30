package resourceactions

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	cnpgsvc "github.com/skyhook-io/radar/internal/cnpg"
	velerosvc "github.com/skyhook-io/radar/internal/velero"
	"github.com/skyhook-io/radar/pkg/gitops"
	pkgresourceactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

var (
	_ pkgresourceactions.ActionID  = ActionPodExec
	_ pkgresourceactions.ActionKey = ActionKey{}
	_ pkgresourceactions.Family    = FamilyRestart
)

func TestDefaultCatalogCountFamiliesAndProviderTables(t *testing.T) {
	reg := NewDefaultRegistry()
	entries := reg.Entries()

	const wantTotal = 125
	if len(entries) != wantTotal {
		t.Fatalf("catalog entry count = %d, want %d", len(entries), wantTotal)
	}

	byFamily := map[Family]int{}
	var registeredFluxSyncIDs []ActionID
	for _, e := range entries {
		if !e.Key.Valid() {
			t.Errorf("invalid key for %q", e.ID)
		}
		if e.ID != e.Key.ID() {
			t.Errorf("ID mismatch: %q != %q", e.ID, e.Key.ID())
		}
		byFamily[e.Family]++
		if e.Family == FamilyFluxCD && e.Key.Verb == "sync-with-source" {
			registeredFluxSyncIDs = append(registeredFluxSyncIDs, e.ID)
		}
	}

	wantFamilies := map[Family]int{
		FamilyRestart:                      4,
		FamilyScale:                        3,
		FamilyDeploymentPause:              2,
		FamilyDeploymentContainerResources: 1,
		FamilyWorkloadRollback:             4,
		FamilyWorkloadImages:               4,
		FamilyCronJob:                      3,
		FamilyRolloutDelivery:              5,
		FamilyArgoWorkflows:                2,
		FamilyArgoCD:                       7,
		FamilyFluxCD:                       26,
		FamilyCNPG:                         23,
		FamilyVelero:                       12,
		FamilyNode:                         5,
		FamilyPodSession:                   7,
		FamilyPodEvict:                     1,
		FamilyGenericResource:              4,
		FamilyHelm:                         6,
		FamilyCAPI:                         1,
		FamilyOperationalProbes:            5,
	}
	for fam, want := range wantFamilies {
		if got := byFamily[fam]; got != want {
			t.Errorf("family %q count = %d, want %d", fam, got, want)
		}
	}
	if len(byFamily) != len(wantFamilies) {
		t.Errorf("family count = %d, want %d (%v)", len(byFamily), len(wantFamilies), byFamily)
	}

	// Flux sync-with-source is strictly limited to Kustomization and HelmRelease.
	fluxKinds := gitops.FluxKinds()
	if got := FluxActionIDs("reconcile"); len(got) != len(fluxKinds) {
		t.Errorf("FluxActionIDs(reconcile) count = %d, want %d", len(got), len(fluxKinds))
	}
	wantFluxSyncIDs := []ActionID{
		"helm.toolkit.fluxcd.io/HelmRelease/sync-with-source",
		"kustomize.toolkit.fluxcd.io/Kustomization/sync-with-source",
	}
	if got := FluxActionIDs("sync-with-source"); !slices.Equal(got, wantFluxSyncIDs) {
		t.Errorf("FluxActionIDs(sync-with-source) = %v, want %v", got, wantFluxSyncIDs)
	}
	if !slices.Equal(registeredFluxSyncIDs, wantFluxSyncIDs) {
		t.Errorf("registered Flux sync-with-source IDs = %v, want %v", registeredFluxSyncIDs, wantFluxSyncIDs)
	}

	// Rollouts, CNPG, and Velero catalog slices stay tied to their live provider tables.
	if got := reg.FamilyActionIDs(FamilyRolloutDelivery); len(got) != len(rollouts.Operations()) {
		t.Errorf("FamilyRolloutDelivery count = %d, want %d", len(got), len(rollouts.Operations()))
	}
	if got := CNPGClusterActionIDs(); len(got) != len(cnpgsvc.ClusterActions()) {
		t.Errorf("CNPGClusterActionIDs count = %d, want %d", len(got), len(cnpgsvc.ClusterActions()))
	}
	if got := CNPGScheduleActionIDs(); len(got) != len(cnpgsvc.ScheduleActions()) {
		t.Errorf("CNPGScheduleActionIDs count = %d, want %d", len(got), len(cnpgsvc.ScheduleActions()))
	}
	if got := CNPGPoolerActionIDs(); len(got) != len(cnpgsvc.PoolerActions()) {
		t.Errorf("CNPGPoolerActionIDs count = %d, want %d", len(got), len(cnpgsvc.PoolerActions()))
	}
	if got := VeleroRunArtifactActionIDs("messages"); len(got) != len(velerosvc.RunKinds()) {
		t.Errorf("VeleroRunArtifactActionIDs(messages) count = %d, want %d", len(got), len(velerosvc.RunKinds()))
	}

	// Distinct lifecycle effects remain distinct.
	for _, id := range []ActionID{ActionPodPortForward, ActionPodPortForwardStop} {
		if _, ok := reg.LookupByID(id); !ok {
			t.Errorf("missing %q in default registry", id)
		}
	}

	// Out-of-scope operations must not be registered.
	for _, excluded := range []ActionID{
		"batch/Job/suspend",
		"batch/Job/resume",
		"external-secrets.io/ExternalSecret/refresh",
		"source.toolkit.fluxcd.io/GitRepository/sync-with-source",
		"notification.toolkit.fluxcd.io/Alert/sync-with-source",
	} {
		if _, ok := reg.LookupByID(excluded); ok {
			t.Errorf("unexpectedly registered excluded action %q", excluded)
		}
	}
}

func TestRegistryKeepsSameKindInDifferentGroups(t *testing.T) {
	reg := NewRegistry()
	for _, group := range []string{"postgresql.cnpg.io", "cluster.x-k8s.io"} {
		entry := Entry{Key: ActionKey{Group: group, Kind: "Cluster", Verb: "restart"}}
		if err := reg.Register(entry); err != nil {
			t.Fatal(err)
		}
		if got, ok := reg.LookupByID(entry.Key.ID()); !ok || got.Key != entry.Key {
			t.Fatalf("LookupByID(%q) = (%+v, %v)", entry.Key.ID(), got, ok)
		}
		if err := reg.Register(entry); err == nil {
			t.Fatalf("registered duplicate %q", entry.Key.ID())
		}
	}
}

func TestBindHTTPHandlerPreservesServeHTTPAndOwnsIDs(t *testing.T) {
	called := false
	base := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusSwitchingProtocols)
	})
	ids := []ActionID{ActionPodPortForward, ActionPodPortForwardStop}
	bound := BindHTTPHandler(base, ids...)
	ids[0] = "mutated/after/bind"

	if !slices.Equal(bound.Binding.ActionIDs, []ActionID{ActionPodPortForward, ActionPodPortForwardStop}) {
		t.Fatalf("bound actions = %v", bound.Binding.ActionIDs)
	}
	rec := httptest.NewRecorder()
	bound.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/portforwards", nil))
	if !called || rec.Code != http.StatusSwitchingProtocols {
		t.Fatalf("ServeHTTP called=%v code=%d", called, rec.Code)
	}
}
