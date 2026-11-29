package resourceactions

import (
	"encoding/json"
	"os"
	"path/filepath"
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

	got := DefaultEngine().Catalog()
	gotCanonical, err := CanonicalJSON(got)
	if err != nil {
		t.Fatal(err)
	}
	wantCanonical, err := CanonicalJSON(fx.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotCanonical) != string(wantCanonical) {
		t.Fatalf("live catalog drifted from pkg/resourceactions/testdata/contract_fixtures.json:\n got: %s\nwant: %s", gotCanonical, wantCanonical)
	}

	// Pin that the shared preview fixture digest matches the canonical v1 digester.
	wantPreviewDigest, err := ComputeDigest(DigestInput{
		Version:       1,
		ActionID:      "apps/Deployment/scale",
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

	// Every D4 engine action must exist in the internal Registry with the exact same Family and Key.
	reg := Default()
	for _, entry := range got.Actions {
		regEntry, ok := reg.LookupByID(entry.ID)
		if !ok {
			t.Errorf("D4 action %q missing from internal Registry", entry.ID)
			continue
		}
		if regEntry.Family != entry.Family {
			t.Errorf("D4 action %q family = %q, internal Registry family = %q", entry.ID, entry.Family, regEntry.Family)
		}
		if regEntry.Key.Action != entry.Verb {
			t.Errorf("D4 action %q verb = %q, internal Registry verb = %q", entry.ID, entry.Verb, regEntry.Key.Action)
		}
	}
}
