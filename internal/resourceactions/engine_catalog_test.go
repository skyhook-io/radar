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
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("unmarshal contract_fixtures.json: %v", err)
	}

	got := DefaultEngine().Catalog()
	gotCanonical, err := pkgactions.CanonicalJSON(got)
	if err != nil {
		t.Fatal(err)
	}
	wantCanonical, err := pkgactions.CanonicalJSON(fx.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotCanonical) != string(wantCanonical) {
		t.Fatalf("live catalog drifted from pkg/resourceactions/testdata/contract_fixtures.json:\n got: %s\nwant: %s", gotCanonical, wantCanonical)
	}

	// Every D4 engine action must exist in the internal Registry with the exact same Family.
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
	}
}
