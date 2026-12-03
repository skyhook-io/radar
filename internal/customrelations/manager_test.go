package customrelations

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// writeRules writes name in dir, or removes it when doc is empty.
func writeRules(t *testing.T, dir, name, doc string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if doc == "" {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
}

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
	dir := t.TempDir()
	writeRules(t, dir, "apps.yaml", fileDoc)
	m.LoadDir(dir)
	if err := m.SetHub("r1", hubDoc); err != nil {
		t.Fatal(err)
	}
	st := m.Status()
	if len(st.Rules) != 2 || st.Rules[0].Origin != "file:apps.yaml" || st.Rules[0].Source != "App.file.io" {
		t.Fatalf("rules %+v", st.Rules)
	}
	if len(st.Shadowed) != 1 || st.Shadowed[0].Winner != "file:apps.yaml" {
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
	if st := m.Status(); len(st.Rules) != 1 || st.Rules[0].Origin != "file:apps.yaml" || m.HubRevision() != "empty" {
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

// Each file stands alone: a file Radar can't use is reported and keeps its
// last usable version, without affecting the other files or stopping Radar.
func TestLocalFilesAreCheckedOneByOne(t *testing.T) {
	m, changes := newManager(t)
	dir := t.TempDir()
	writeRules(t, dir, "apps.yaml", fileDoc)
	writeRules(t, dir, "broken.yaml", "version: 1\nrules:\n- name: x\n  source: {kind: X}\n")
	writeRules(t, dir, "notes.txt", "not a rule file")
	writeRules(t, dir, ".apps.yaml.swp", "editor swap file")
	m.LoadDir(dir)
	st := m.Status()
	if st.Local == nil || st.Local.Path != displayPath(dir) || strings.HasPrefix(st.Local.Path, "/") || st.Local.RuleCount != 1 || len(st.Local.Files) != 2 {
		t.Fatalf("local %+v", st.Local)
	}
	if f := st.Local.Files[1]; f.Name != "broken.yaml" || f.Error == "" || len(f.Problems) == 0 || f.RuleCount != 0 {
		t.Fatalf("broken file %+v", f)
	}
	if len(st.Rules) != 1 || *changes != 1 {
		t.Fatalf("rules %+v, changes %d", st.Rules, *changes)
	}

	// Breaking a file that worked keeps its previous rules in effect.
	writeRules(t, dir, "apps.yaml", "version: 1\nrules: [oops")
	m.LoadDir(dir)
	st = m.Status()
	if f := st.Local.Files[0]; f.Error == "" || f.RuleCount != 1 || len(st.Rules) != 1 || *changes != 1 {
		t.Fatalf("after breaking apps.yaml: %+v, rules %d, changes %d", f, len(st.Rules), *changes)
	}

	// Removing it drops its rules; the folder itself may disappear too.
	writeRules(t, dir, "apps.yaml", "")
	m.LoadDir(dir)
	if st := m.Status(); len(st.Rules) != 0 || *changes != 2 {
		t.Fatalf("after removing apps.yaml: %d rules, changes %d", len(st.Rules), *changes)
	}
	m.LoadDir(filepath.Join(dir, "missing"))
	if st := m.Status(); st.Local == nil || st.Local.RuleCount != 0 || len(st.Local.Files) != 0 {
		t.Fatalf("missing folder %+v", st.Local)
	}
}

// A folder or file Radar can't read keeps the rules in effect: a passing
// permission problem or a broken link is not a removal.
func TestUnreadableFolderOrFileKeepsRules(t *testing.T) {
	m, _ := newManager(t)
	dir := t.TempDir()
	writeRules(t, dir, "apps.yaml", fileDoc)
	m.LoadDir(dir)
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	m.LoadDir(dir)
	if st := m.Status(); len(st.Rules) != 1 || st.Local.Error == "" {
		t.Fatalf("unreadable folder: %d rules, local %+v", len(st.Rules), st.Local)
	}
	_ = os.Chmod(dir, 0o700)
	writeRules(t, dir, "apps.yaml", "")
	if err := os.Symlink(filepath.Join(dir, "gone.yaml"), filepath.Join(dir, "apps.yaml")); err != nil {
		t.Fatal(err)
	}
	m.LoadDir(dir)
	st := m.Status()
	if len(st.Rules) != 1 || st.Local.Error != "" || len(st.Local.Files) != 1 || st.Local.Files[0].Error == "" {
		t.Fatalf("broken link: %d rules, local %+v", len(st.Rules), st.Local)
	}
}

// Local files rejected because, with Hub's rules, they exceed a limit apply
// once Hub's rules shrink.
func TestRejectedLocalFilesApplyWhenHubShrinks(t *testing.T) {
	m, _ := newManager(t)
	wide := wideRules
	dir := t.TempDir()
	if err := m.SetHub("r1", wide("h", 15)); err != nil {
		t.Fatal(err)
	}
	writeRules(t, dir, "wide.yaml", wide("f", 10))
	m.LoadDir(dir)
	if st := m.Status(); len(st.Rules) != 15 || st.Local.Error == "" {
		t.Fatalf("over the limit: %d rules, local %+v", len(st.Rules), st.Local)
	}
	if err := m.SetHub("r2", ""); err != nil {
		t.Fatal(err)
	}
	m.LoadDir(dir)
	if st := m.Status(); len(st.Rules) != 10 || st.Local.Error != "" {
		t.Fatalf("after Hub shrank: %d rules, local %+v", len(st.Rules), st.Local)
	}
}

func wideRules(prefix string, n int) string {
	doc := "version: 1\nrules:\n"
	for i := range n {
		doc += "- name: " + prefix + string(rune('a'+i)) + "\n  source: {kind: X}\n  ref: {path: .a, crossNamespace: true, target: {kind: Service}}\n"
	}
	return doc
}

// A Hub document rejected together with the local rules applies as soon as
// the local files make room, without asking Hub for it again.
func TestRejectedHubDocumentAppliesWhenLocalShrinks(t *testing.T) {
	m, _ := newManager(t)
	dir := t.TempDir()
	writeRules(t, dir, "wide.yaml", wideRules("f", 15))
	m.LoadDir(dir)
	if err := m.SetHub("r1", wideRules("h", 10)); err == nil {
		t.Fatal("25 wide rules accepted")
	}
	writeRules(t, dir, "wide.yaml", wideRules("f", 5))
	m.LoadDir(dir)
	st := m.Status()
	if len(st.Rules) != 15 || st.Hub.Error != "" || st.Hub.RuleCount != 10 || m.HubRevision() != "r1" {
		t.Fatalf("after the local rules shrank: %d rules, hub %+v", len(st.Rules), st.Hub)
	}
}

// A newer Hub document, even an invalid one, supersedes a held one.
func TestNewerHubDocumentDropsAHeldOne(t *testing.T) {
	m, _ := newManager(t)
	dir := t.TempDir()
	writeRules(t, dir, "wide.yaml", wideRules("f", 15))
	m.LoadDir(dir)
	if err := m.SetHub("b", wideRules("h", 10)); err == nil {
		t.Fatal("25 wide rules accepted")
	}
	if err := m.SetHub("c", "version: 1\nrules:\n- name: Bad\n"); err == nil {
		t.Fatal("invalid document accepted")
	}
	if st := m.Status(); st.Effective.Error != "" {
		t.Fatalf("the dropped document's merge error is still reported: %+v", st.Effective)
	}
	writeRules(t, dir, "wide.yaml", wideRules("f", 5))
	m.LoadDir(dir)
	if st := m.Status(); m.HubRevision() != "c" || st.Hub.Error == "" || len(st.Rules) != 5 {
		t.Fatalf("revision %q, hub %+v, %d rules", m.HubRevision(), st.Hub, len(st.Rules))
	}
}

// The rejected Hub document is tried with the new local files, not merged
// against the Hub rules it replaced: removing local overrides of the old
// Hub rules can be what makes room.
func TestRejectedHubDocumentIsTriedWithTheNewLocalFiles(t *testing.T) {
	m, _ := newManager(t)
	dir := t.TempDir()
	// Hub A: 20 wide rules, all overridden locally by narrow ones.
	if err := m.SetHub("a", wideRules("ov", 20)); err != nil {
		t.Fatal(err)
	}
	narrow := "version: 1\nrules:\n"
	for i := range 20 {
		narrow += "- name: ov" + string(rune('a'+i)) + "\n  source: {kind: X}\n  ref: {path: .a, target: {kind: Service}}\n"
	}
	writeRules(t, dir, "narrow.yaml", narrow)
	writeRules(t, dir, "wide.yaml", wideRules("f", 15))
	m.LoadDir(dir)
	// Hub B: 10 other wide rules; with the 15 local ones, over the limit.
	if err := m.SetHub("b", wideRules("h", 10)); err == nil {
		t.Fatal("25 wide rules accepted")
	}
	// Dropping the overrides and 10 wide rules fits B, though not A.
	writeRules(t, dir, "narrow.yaml", "")
	writeRules(t, dir, "wide.yaml", wideRules("f", 5))
	m.LoadDir(dir)
	if st := m.Status(); st.Hub.Error != "" || m.HubRevision() != "b" || len(st.Rules) != 15 || st.Local.Error != "" {
		t.Fatalf("hub %+v, local %+v, %d rules", st.Hub, st.Local, len(st.Rules))
	}
}

// Two files defining the same rule: the first by name wins, the other is
// listed as shadowed.
func TestDuplicateRuleAcrossFilesIsShadowed(t *testing.T) {
	m, _ := newManager(t)
	dir := t.TempDir()
	writeRules(t, dir, "a.yaml", fileDoc)
	writeRules(t, dir, "b.yaml", fileDoc)
	m.LoadDir(dir)
	st := m.Status()
	if len(st.Rules) != 1 || st.Rules[0].Origin != "file:a.yaml" || len(st.Shadowed) != 1 || st.Shadowed[0].Shadowed != "file:b.yaml" {
		t.Fatalf("rules %+v shadowed %+v", st.Rules, st.Shadowed)
	}
}

// WatchDir picks up a file added after startup.
func TestWatchDirAppliesNewFiles(t *testing.T) {
	m, _ := newManager(t)
	dir := t.TempDir()
	stop := make(chan struct{})
	defer close(stop)
	m.WatchDir(dir, 10*time.Millisecond, stop)
	writeRules(t, dir, "apps.yaml", fileDoc)
	deadline := time.Now().Add(2 * time.Second)
	for len(m.Status().Rules) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("new file not applied")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A Hub document valid on its own but over a limit once merged with the
// local files leaves the Hub rules that were in effect.
func TestHubDocumentOverMergedLimitKeepsPreviousHubRules(t *testing.T) {
	m, _ := newManager(t)
	wide := wideRules
	dir := t.TempDir()
	writeRules(t, dir, "wide.yaml", wide("f", 15))
	m.LoadDir(dir)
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

// The status names the folder from the home directory and never an
// absolute path, since others than the person running Radar can read it.
func TestStatusNamesTheFolderFromHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	if got := displayPath(filepath.Join(home, ".radar", "relations")); got != "~/.radar/relations" {
		t.Fatalf("displayPath = %q", got)
	}
}

// A file over the size limit is reported without being read.
func TestOversizedRuleFileIsReportedNotRead(t *testing.T) {
	m, _ := newManager(t)
	dir := t.TempDir()
	writeRules(t, dir, "dump.json", strings.Repeat(" ", 300<<10))
	m.LoadDir(dir)
	if f := m.Status().Local.Files[0]; f.Error == "" || !strings.Contains(f.Error, "limit") || strings.Contains(f.Error, dir) {
		t.Fatalf("oversized file %+v", f)
	}
}
