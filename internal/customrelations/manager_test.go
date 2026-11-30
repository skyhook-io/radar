package customrelations

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/skyhook-io/radar/pkg/relations"
)

const hubDoc = `
version: 1
rules:
- name: shared
  source: {group: hub.io, kind: App}
  ref: {path: .spec.svc, target: {group: "", kind: Service}}
- name: hub-only
  source: {group: hub.io, kind: App}
  ref: {path: .spec.db, target: {group: "", kind: Service}}
`

const fileDoc = `
version: 1
rules:
- name: shared
  source: {group: file.io, kind: App}
  ref: {path: .spec.svc, target: {group: "", kind: Service}}
`

func newManager(t *testing.T) (*Manager, *int) {
	t.Helper()
	t.Cleanup(func() { relations.SetCustomFamilies(nil) })
	m := &Manager{}
	changes := 0
	m.OnChange(func() { changes++ })
	return m, &changes
}

func TestLocalFileWinsAndHubChangesApply(t *testing.T) {
	m, changes := newManager(t)
	path := filepath.Join(t.TempDir(), "relations.yaml")
	if err := os.WriteFile(path, []byte(fileDoc), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.LoadFile(path); err != nil {
		t.Fatal(err)
	}
	if err := m.SetHub("r1", hubDoc); err != nil {
		t.Fatal(err)
	}
	st := m.Status()
	if len(st.Rules) != 2 || st.Rules[0].Origin != OriginFile || st.Rules[0].Source != "App.file.io" {
		t.Fatalf("rules %+v", st.Rules)
	}
	if len(st.Shadowed) != 1 || st.Shadowed[0].Winner != OriginFile {
		t.Fatalf("shadowed %+v", st.Shadowed)
	}
	if got := len(relations.CustomFamilies()); got != 2 {
		t.Fatalf("published %d families", got)
	}
	if *changes != 2 {
		t.Fatalf("changes = %d", *changes)
	}
	// The same document again changes nothing.
	_ = m.SetHub("r1", hubDoc)
	if *changes != 2 {
		t.Fatalf("an unchanged document notified: %d", *changes)
	}
	// Deleting the Hub's rules leaves the file's.
	if err := m.SetHub("empty", ""); err != nil {
		t.Fatal(err)
	}
	if st := m.Status(); len(st.Rules) != 1 || st.Rules[0].Origin != OriginFile || m.HubRevision() != "empty" {
		t.Fatalf("after delete %+v", st)
	}
}

func TestInvalidHubDocumentKeepsPreviousRules(t *testing.T) {
	m, changes := newManager(t)
	if err := m.SetHub("r1", hubDoc); err != nil {
		t.Fatal(err)
	}
	if err := m.SetHub("r2", "version: 1\nrules:\n- name: Bad\n"); err == nil {
		t.Fatal("invalid document accepted")
	}
	st := m.Status()
	if len(st.Rules) != 2 || st.Hub == nil || st.Hub.Error == "" || len(st.Hub.Problems) == 0 || st.Hub.Revision != "r2" {
		t.Fatalf("status %+v", st)
	}
	if *changes != 1 || len(relations.CustomFamilies()) != 2 {
		t.Fatalf("previous rules must stay in effect: changes=%d", *changes)
	}
}

func TestInvalidFileFailsStartup(t *testing.T) {
	m, _ := newManager(t)
	path := filepath.Join(t.TempDir(), "relations.yaml")
	_ = os.WriteFile(path, []byte("version: 1\nrules:\n- name: x\n  edge: protects\n"), 0o600)
	if err := m.LoadFile(path); err == nil {
		t.Fatal("invalid file accepted")
	}
	if err := m.LoadFile(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Fatal("missing file accepted")
	}
}

// A Hub document valid on its own but over a limit once merged with the
// local file leaves the Hub rules that were in effect.
func TestHubDocumentOverMergedLimitKeepsPreviousHubRules(t *testing.T) {
	m, _ := newManager(t)
	wide := func(prefix string, n int) string {
		doc := "version: 1\nrules:\n"
		for i := range n {
			doc += "- name: " + prefix + string(rune('a'+i)) + "\n  source: {kind: X}\n  ref: {path: .a, crossNamespace: true, target: {kind: Service}}\n"
		}
		return doc
	}
	path := filepath.Join(t.TempDir(), "relations.yaml")
	_ = os.WriteFile(path, []byte(wide("f", 15)), 0o600)
	if err := m.LoadFile(path); err != nil {
		t.Fatal(err)
	}
	if err := m.SetHub("r1", hubDoc); err != nil {
		t.Fatal(err)
	}
	if err := m.SetHub("r2", wide("h", 10)); err == nil {
		t.Fatal("25 wide rules accepted")
	}
	st := m.Status()
	if st.Hub.Revision != "r2" || st.Hub.RuleCount != 2 || st.Hub.Error == "" || len(st.Rules) != 17 {
		t.Fatalf("hub %+v, %d rules", st.Hub, len(st.Rules))
	}
}
