package resourceactions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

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
