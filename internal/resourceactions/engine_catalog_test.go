package resourceactions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/pkg/gitops"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func TestDefaultEngineCatalogMatchesSharedFixtureAndRegistry(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "pkg", "resourceactions", "testdata", "contract_fixtures.json"))
	if err != nil {
		t.Fatalf("read contract_fixtures.json: %v", err)
	}
	var fx struct {
		Catalog pkgactions.CatalogResponse `json:"catalog"`
		Preview struct {
			Response pkgactions.PreviewResponse `json:"response"`
		} `json:"preview"`
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("unmarshal contract_fixtures.json: %v", err)
	}

	eng := DefaultEngine()
	got := eng.Catalog()
	pub := pkgactions.Catalog()

	gotCanonical, err := CanonicalJSON(got)
	if err != nil {
		t.Fatal(err)
	}
	pubCanonical, err := CanonicalJSON(pub)
	if err != nil {
		t.Fatal(err)
	}
	wantCanonical, err := CanonicalJSON(fx.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotCanonical) != string(pubCanonical) {
		t.Fatalf("DefaultEngine().Catalog() drifted from pkg/resourceactions.Catalog():\nengine: %s\npublic: %s", gotCanonical, pubCanonical)
	}
	if string(gotCanonical) != string(wantCanonical) {
		t.Fatalf("live catalog drifted from pkg/resourceactions/testdata/contract_fixtures.json:\n got: %s\nwant: %s", gotCanonical, wantCanonical)
	}
	pubIDs := make([]ActionID, len(pub.Actions))
	for i, entry := range pub.Actions {
		pubIDs[i] = entry.ID
	}
	if !slices.Equal(eng.ActionIDs(), pubIDs) {
		t.Fatalf("DefaultEngine().ActionIDs() = %v, want %v", eng.ActionIDs(), pubIDs)
	}

	// Pin that the shared preview fixture digest matches the canonical v1 digester.
	wantPreviewDigest, err := ComputeDigest(DigestInput{
		Version:       1,
		ActionID:      pkgactions.ActionDeploymentScale,
		ActionVersion: 1,
		Target:        DigestTarget{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "checkout", UID: "uid-deploy-1", APIVersion: "apps/v1"},
		Parameters:    map[string]any{"replicas": int64(5)},
		Changes: []pkgactions.Change{{
			Object:     pkgactions.ObjectRef{APIVersion: "apps/v1", Kind: "Deployment", Namespace: "shop", Name: "checkout", UID: "uid-deploy-1"},
			ChangeType: pkgactions.ChangeTypeUpdate,
			Deltas:     []pkgactions.Delta{{Path: "/spec/replicas", Before: int64(2), After: int64(5)}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if fx.Preview.Response.FromPreview.Digest != wantPreviewDigest {
		t.Fatalf("contract fixture preview digest = %q, want %q", fx.Preview.Response.FromPreview.Digest, wantPreviewDigest)
	}

	// Every public catalog entry must match both the concrete Engine registration
	// and the canonical internal Registry (#2996).
	reg := Default()
	for _, entry := range pub.Actions {
		def, ok := eng.Lookup(entry.ID)
		if !ok {
			t.Errorf("public catalog action %q missing from DefaultEngine", entry.ID)
			continue
		}
		if def.ID != entry.ID || def.ActionVersion != entry.ActionVersion || def.Family != entry.Family || def.Key.Verb != entry.Verb || def.Scope != entry.Scope {
			t.Errorf("engine registration %q metadata mismatch: def=(id=%q ver=%d fam=%q verb=%q scope=%q) catalog=(id=%q ver=%d fam=%q verb=%q scope=%q)",
				entry.ID, def.ID, def.ActionVersion, def.Family, def.Key.Verb, def.Scope,
				entry.ID, entry.ActionVersion, entry.Family, entry.Verb, entry.Scope)
		}
		if (def.Replay != nil) != entry.Observe {
			t.Errorf("engine action %q Replay!=nil (%v) disagrees with catalog Observe (%v)", entry.ID, def.Replay != nil, entry.Observe)
		}
		if def.Prepare == nil || def.Dispatch == nil {
			t.Errorf("engine action %q missing Prepare or Dispatch", entry.ID)
		}

		regEntry, ok := reg.LookupByID(entry.ID)
		if !ok {
			t.Errorf("D4 action %q missing from internal Registry", entry.ID)
			continue
		}
		if regEntry.Family != entry.Family {
			t.Errorf("D4 action %q family = %q, internal Registry family = %q", entry.ID, entry.Family, regEntry.Family)
		}
		if regEntry.Key.Verb != entry.Verb {
			t.Errorf("D4 action %q verb = %q, internal Registry verb = %q", entry.ID, entry.Verb, regEntry.Key.Verb)
		}
	}
}

func TestPublicCatalogFluxSuspendResumeBidirectionalParity(t *testing.T) {
	// Derive the authoritative Flux suspend/resume action set from pkg/gitops's
	// single provider kind table via the internal provider helpers.
	wantFluxIDs := append(FluxActionIDs("suspend"), FluxActionIDs("resume")...)
	slices.Sort(wantFluxIDs)
	if wantCount := len(gitops.FluxKinds()) * 2; len(wantFluxIDs) != wantCount || wantCount != 16 {
		t.Fatalf("provider Flux suspend/resume IDs = %d (want %d from %d kinds)", len(wantFluxIDs), wantCount, len(gitops.FluxKinds()))
	}

	// Collect every Flux entry in the dependency-light public catalog, checking
	// both FamilyFluxCD membership and any *.toolkit.fluxcd.io API group.
	pub := pkgactions.Catalog()
	var gotFluxIDs []ActionID
	for _, entry := range pub.Actions {
		key, ok := pkgactions.ParseActionID(entry.ID)
		if !ok {
			t.Fatalf("invalid public catalog ID %q", entry.ID)
		}
		isFluxGroup := strings.HasSuffix(key.Group, ".toolkit.fluxcd.io")
		if entry.Family == pkgactions.FamilyFluxCD || isFluxGroup {
			if entry.Family != pkgactions.FamilyFluxCD || !isFluxGroup {
				t.Errorf("public catalog action %q has inconsistent Flux family=%q group=%q", entry.ID, entry.Family, key.Group)
			}
			if entry.ActionVersion != 1 || entry.Scope != pkgactions.ScopeNamespaced || entry.Observe {
				t.Errorf("public Flux action %q metadata = (ver=%d scope=%q observe=%v), want 1/namespaced/false", entry.ID, entry.ActionVersion, entry.Scope, entry.Observe)
			}
			gotFluxIDs = append(gotFluxIDs, entry.ID)
		}
	}
	slices.Sort(gotFluxIDs)

	// Exact bidirectional parity: public Flux entries == provider-derived suspend/resume IDs.
	if !slices.Equal(gotFluxIDs, wantFluxIDs) {
		t.Fatalf("public Flux catalog IDs drifted from provider-derived suspend/resume IDs:\npublic:   %v\nprovider: %v", gotFluxIDs, wantFluxIDs)
	}

	// Internal registry Flux suspend/resume entries must match identically, while
	// reconcile and sync-with-source stay out of the public catalog and DefaultEngine.
	reg := Default()
	eng := DefaultEngine()
	var regSuspendResume []ActionID
	for _, id := range reg.FamilyActionIDs(FamilyFluxCD) {
		entry, ok := reg.LookupByID(id)
		if !ok {
			t.Fatalf("missing registry entry %q", id)
		}
		switch entry.Key.Verb {
		case "suspend", "resume":
			regSuspendResume = append(regSuspendResume, id)
		case "reconcile", "sync-with-source":
			if _, ok := pkgactions.LookupCatalogEntry(id); ok {
				t.Errorf("non-suspend Flux action %q must not be in public catalog", id)
			}
			if _, ok := eng.Lookup(id); ok {
				t.Errorf("non-suspend Flux action %q must not be in DefaultEngine", id)
			}
		default:
			t.Errorf("unexpected Flux verb %q for %q", entry.Key.Verb, id)
		}
	}
	slices.Sort(regSuspendResume)
	if !slices.Equal(regSuspendResume, gotFluxIDs) {
		t.Fatalf("registry Flux suspend/resume IDs = %v, want %v", regSuspendResume, gotFluxIDs)
	}
}
