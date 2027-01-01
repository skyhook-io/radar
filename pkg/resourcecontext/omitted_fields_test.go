package resourcecontext

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The investigation page names every path in testdata/omitted_fields.json, and
// its own test reads that file, so a path added here without a name fails there.
func TestOmittedFieldsFixtureListsEveryPath(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	// A path is the argument before the tracker, the tracker's own first
	// argument, or a value in addRelationshipOmissions' table.
	passed := regexp.MustCompile(`"([\w.]+)",\s*(?:omitted|pending)\)|\b(?:omitted|pending)\.add\("([\w.]+)"`)
	table := regexp.MustCompile(`"\w+":\s*\{("[^}]+")\}`)
	var found []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range passed.FindAllStringSubmatch(string(source), -1) {
			found = append(found, match[1]+match[2])
		}
		if file != "relationships.go" {
			continue
		}
		for _, match := range table.FindAllStringSubmatch(string(source), -1) {
			var names []string
			if err := json.Unmarshal([]byte("["+match[1]+"]"), &names); err != nil {
				t.Fatal(err)
			}
			found = append(found, names...)
		}
	}
	slices.Sort(found)
	found = slices.Compact(found)

	raw, err := os.ReadFile("testdata/omitted_fields.json")
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(found, listed) {
		t.Errorf("testdata/omitted_fields.json is out of step\nsource: %q\nlisted: %q", found, listed)
	}
}
