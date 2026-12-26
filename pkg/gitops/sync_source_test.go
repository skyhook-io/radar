package gitops

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestMatchesArgoSyncSource(t *testing.T) {
	old, selected := strings.Repeat("a", 40), strings.Repeat("b", 40)
	matches := func(a *unstructured.Unstructured, id int64, previous, revision string) bool {
		pair, ok := RenderableArgoSyncPairs(a)[id]
		return ok && pair.Previous == previous && pair.Revision == revision
	}
	source := map[string]any{"repoURL": "https://example.test/git", "path": "a", "targetRevision": "main", "kustomize": map[string]any{"namePrefix": "demo-"}}
	app := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"source": source, "destination": map[string]any{"name": "in-cluster"}}, "status": map[string]any{"history": []any{
		map[string]any{"id": float64(4), "revision": old, "source": source},
		map[string]any{"id": int64(5), "revision": selected, "source": source},
	}}}}
	if !matches(app, 5, old, selected) {
		t.Fatal("eligible pair rejected")
	}
	overrides := app.DeepCopy()
	cur := overrides.Object["spec"].(map[string]any)["source"].(map[string]any)
	cur["targetRevision"], cur["chart"] = "other-branch", ""
	if !matches(overrides, 5, old, selected) {
		t.Error("targetRevision override / empty chart rejected")
	}
	for _, tc := range []struct {
		name               string
		id                 int64
		previous, revision string
	}{
		{"gap", 6, old, selected}, {"wrong order", 5, selected, old}, {"same commit", 5, selected, selected}, {"wrong revision", 5, old, "unknown"},
	} {
		if matches(app, tc.id, tc.previous, tc.revision) {
			t.Errorf("%s accepted", tc.name)
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(spec, first, second map[string]any)
	}{
		{"remote destination", func(spec, _, _ map[string]any) {
			spec["destination"] = map[string]any{"server": "https://other.cluster"}
		}},
		{"abbreviated SHA", func(_, entry, _ map[string]any) { entry["revision"] = "abc1234" }},
		{"changed source options", func(_, first, _ map[string]any) { delete(first["source"].(map[string]any), "kustomize") }},
		{"repurposed Application", func(spec, _, _ map[string]any) { spec["source"].(map[string]any)["path"] = "elsewhere" }},
		{"multi source Application", func(spec, _, _ map[string]any) { spec["sources"] = []any{source} }},
		{"historic multi source", func(_, _, second map[string]any) { second["sources"] = []any{source} }},
		{"historic multi revision", func(_, _, second map[string]any) { second["revisions"] = []any{"x"} }},
		{"source hydrator", func(spec, _, _ map[string]any) { spec["sourceHydrator"] = map[string]any{} }},
		{"chart version", func(spec, _, _ map[string]any) { spec["source"].(map[string]any)["chart"] = "demo" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			test := app.DeepCopy()
			entries := test.Object["status"].(map[string]any)["history"].([]any)
			tc.mutate(test.Object["spec"].(map[string]any), entries[0].(map[string]any), entries[1].(map[string]any))
			if matches(test, 5, old, selected) {
				t.Error("accepted ineligible pair")
			}
		})
	}
}

func TestRenderableArgoSyncRevisionsOmitsDuplicatesAndInvalid(t *testing.T) {
	sha0 := strings.Repeat("0", 40)
	sha1 := strings.Repeat("1", 40)
	sha2 := strings.Repeat("2", 40)
	source := map[string]any{"repoURL": "https://example.test/git", "path": "a", "targetRevision": "main"}
	otherSource := map[string]any{"repoURL": "https://example.test/git", "path": "b", "targetRevision": "main"}
	app := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"source": source, "destination": map[string]any{"name": "in-cluster"}},
		"status": map[string]any{"history": []any{
			map[string]any{"id": int64(0), "revision": sha0, "source": source},
			map[string]any{"id": int64(1), "revision": sha1, "source": otherSource},
			// Three duplicate ID=2 entries: even if the first was invalid and the third valid, ID=2 must stay absent.
			map[string]any{"id": int64(2), "revision": "short", "source": source},
			map[string]any{"id": int64(2), "revision": sha2, "source": source},
			map[string]any{"id": int64(2), "revision": sha2, "source": source},
			map[string]any{"id": int64(5), "revision": sha2, "source": source},
		}},
	}}
	got := RenderableArgoSyncRevisions(app)
	if len(got) != 2 || got[0] != sha0 || got[5] != sha2 {
		t.Fatalf("RenderableArgoSyncRevisions = %+v, want only IDs 0 and 5", got)
	}
	if _, exists := got[1]; exists {
		t.Error("mismatched source entry must not appear as map key")
	}
	if _, exists := got[2]; exists {
		t.Error("duplicate ID entry must not appear as map key")
	}
}

func TestRenderableArgoSyncRevisionsNormalizesZeroDefaultsAndRejectsRemoteComparison(t *testing.T) {
	sha0 := strings.Repeat("0", 40)
	sha1 := strings.Repeat("1", 40)
	specSource := map[string]any{
		"repoURL":        "https://example.test/git",
		"path":           "",
		"targetRevision": "main",
		"directory":      map[string]any{"recurse": false},
		"kustomize":      map[string]any{},
		"helm":           map[string]any{"ignoreMissingValueFiles": false},
	}
	// Argo CD marshals status.history[].source with Go omitempty, stripping zero defaults.
	historySource := map[string]any{
		"repoURL":        "https://example.test/git",
		"targetRevision": "main",
	}
	app := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"source": specSource, "destination": map[string]any{"name": "in-cluster"}},
		"status": map[string]any{"history": []any{
			map[string]any{"id": int64(0), "revision": sha0, "source": historySource},
			map[string]any{"id": int64(1), "revision": sha1, "source": historySource},
		}},
	}}
	got := RenderableArgoSyncRevisions(app)
	if len(got) != 2 || got[0] != sha0 || got[1] != sha1 {
		t.Fatalf("explicit zero defaults in spec.source should match omitempty history: got %+v", got)
	}

	// Non-zero spec option must still reject mismatched history.
	nonZero := app.DeepCopy()
	nonZero.Object["spec"].(map[string]any)["source"].(map[string]any)["directory"] = map[string]any{"recurse": true}
	if got := RenderableArgoSyncRevisions(nonZero); len(got) != 0 {
		t.Fatalf("non-zero directory.recurse=true should not match history without recurse: got %+v", got)
	}

	// If last comparison recorded a remote destination, refuse local rendering.
	remoteCompared := app.DeepCopy()
	remoteCompared.Object["status"].(map[string]any)["sync"] = map[string]any{
		"comparedTo": map[string]any{"destination": map[string]any{"server": "https://other.cluster.example"}},
	}
	if got := RenderableArgoSyncRevisions(remoteCompared); got != nil {
		t.Fatalf("recorded remote comparison should reject local rendering: got %+v", got)
	}
}
