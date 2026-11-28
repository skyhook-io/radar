package resourceactions

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func TestFullCatalogCountFamiliesAndReviewedCapabilityInvariant(t *testing.T) {
	reg := NewDefaultRegistry()
	entries := reg.Entries()

	const wantTotal = 128
	if len(entries) != wantTotal {
		t.Fatalf("catalog entry count = %d, want %d", len(entries), wantTotal)
	}

	byFamily := map[pkgactions.Family]int{}
	for _, e := range entries {
		if !e.Spec.Key.Valid() {
			t.Errorf("invalid key for %q", e.Spec.ID)
		}
		if e.Spec.ID != e.Spec.Key.ID() {
			t.Errorf("ID mismatch: %q != %q", e.Spec.ID, e.Spec.Key.ID())
		}
		byFamily[e.Spec.Family]++
	}

	wantFamilies := map[pkgactions.Family]int{
		pkgactions.FamilyScale:              3,
		pkgactions.FamilyDeploymentPause:    2,
		pkgactions.FamilyCronJobSuspend:     2,
		pkgactions.FamilyRestart:            4,
		pkgactions.FamilyDeploymentRollback: 1,
		pkgactions.FamilyCronJobTrigger:     1,
		pkgactions.FamilyPodEvict:           1,
		FamilyWorkloadRollback:              3,
		FamilyWorkloadImages:                4,
		FamilyRolloutDelivery:               5,
		FamilyArgoWorkflows:                 2,
		FamilyArgoCD:                        7,
		FamilyFluxCD:                        31,
		FamilyCNPG:                          23,
		FamilyVelero:                        12,
		FamilyNode:                          5,
		FamilyPodSession:                    6,
		FamilyGenericResource:               4,
		FamilyHelm:                          6,
		FamilyCAPI:                          1,
		FamilyOperationalProbes:             5,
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
	// 11 scalar workload actions + 3 typed reviewed actions = 14 total, with
	// strictly disjoint scalar and typed route sets.
	cap := reg.ReviewedCapability()
	if len(cap.Actions) != 14 {
		t.Fatalf("ReviewedCapability().Actions count = %d, want 14 (%v)", len(cap.Actions), cap.Actions)
	}
	scalarIDs := reg.ReviewedActionIDs(pkgactions.ReviewRouteScalar)
	typedIDs := reg.ReviewedActionIDs(pkgactions.ReviewRouteTyped)
	if len(scalarIDs) != 11 || len(typedIDs) != 3 {
		t.Fatalf("scalar=%d (%v) typed=%d (%v), want 11 and 3", len(scalarIDs), scalarIDs, len(typedIDs), typedIDs)
	}
	for _, id := range typedIDs {
		if slices.Contains(scalarIDs, id) {
			t.Errorf("typed action %q overlaps scalar route IDs", id)
		}
	}
	for _, id := range cap.Actions {
		if _, ok := pkgactions.LookupByID(id); !ok {
			t.Errorf("ReviewedCapability advertises %q which is not in pkg/resourceactions trusted specs", id)
		}
	}
}

func TestCatalogSubresourcePermissionsAndHTTPBinding(t *testing.T) {
	reg := NewDefaultRegistry()

	// Verify exact subresource representation on real contracts.
	for _, tc := range []struct {
		id              pkgactions.ActionID
		wantSubresource string
	}{
		{ActionRolloutAbort, "rollouts/status"},
		{ActionCNPGClusterSwitchover, "clusters/status"},
		{ActionNodeDrain, "pods/eviction"},
		{ActionPodExec, "pods/exec"},
		{ActionPodDebug, "pods/ephemeralcontainers"},
		{ActionPodPortForward, "pods/portforward"},
	} {
		entry, ok := reg.LookupByID(tc.id)
		if !ok {
			t.Fatalf("missing catalog entry %q", tc.id)
		}
		found := false
		for _, p := range entry.Spec.DirectPermissions {
			if p.ResourceWithSubresource() == tc.wantSubresource {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%q DirectPermissions %+v missing subresource %q", tc.id, entry.Spec.DirectPermissions, tc.wantSubresource)
		}
	}

	// Verify BindHTTPHandler preserves ServeHTTP and exposes its RouteBinding.
	called := false
	h := BindHTTPHandler(reg, ActionPodExec, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusSwitchingProtocols)
	}))
	binding, ok := UnwrapRouteBinding(h)
	if !ok || !slices.Equal(binding.ActionIDs, []pkgactions.ActionID{ActionPodExec}) {
		t.Fatalf("UnwrapRouteBinding = %+v, %v", binding, ok)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/pods/default/app/exec", nil))
	if !called || rec.Code != http.StatusSwitchingProtocols {
		t.Fatalf("ServeHTTP called=%v code=%d", called, rec.Code)
	}
}
