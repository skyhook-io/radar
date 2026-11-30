package search

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/internal/k8s"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
)

func typedDetailView(obj runtime.Object) any {
	obj = obj.DeepCopyObject()
	k8s.SetTypeMeta(obj)
	view, err := aicontext.Minify(obj, aicontext.LevelDetail)
	if err != nil {
		return nil
	}
	return view
}

// snippetsAsShown rewrites each snippet with the field's value as the detail
// view (get_resource) shows it, so a snippet never quotes a value that view
// redacts. Matching is unchanged: only the quoted text is. A core Event is
// indexed by its message fields (eventContent), so its view is read the same way. A snippet whose
// field the view doesn't show as exactly one value is dropped, since nothing
// says what is safe to quote.
func snippetsAsShown(snippets []MatchSnippet, view any, kind string, coreEvent bool) []MatchSnippet {
	if len(snippets) == 0 {
		return snippets
	}
	m, _ := view.(map[string]any)
	if m == nil {
		return nil
	}
	shown := make(map[string][]string)
	fields := contentFromMap(m, kind)
	if coreEvent {
		fields = eventContent(m)
	}
	for _, field := range fields {
		shown[field.Path] = append(shown[field.Path], field.Value)
	}
	out := make([]MatchSnippet, 0, len(snippets))
	for _, snippet := range snippets {
		values := shown[snippet.Path]
		if len(values) != 1 {
			continue
		}
		snippet.Snippet = snippetForToken(values[0], snippet.Token)
		out = append(out, snippet)
	}
	return out
}

// shownSnippets rewrites a returned hit's snippets from its source object's
// detail view. It runs after sorting and the limit, so only hits that ship pay
// for the minify. Trivy reports are searched through their projected
// findings, which already leave out secret matches.
func shownSnippets(p pendingHit) []MatchSnippet {
	switch {
	case p.obj != nil:
		_, coreEvent := p.obj.(*corev1.Event)
		return snippetsAsShown(p.hit.Snippets, typedDetailView(p.obj), p.c.Kind, coreEvent)
	case p.u != nil && p.c.Group != trivyGroup:
		return snippetsAsShown(p.hit.Snippets, aicontext.MinifyUnstructured(p.u, aicontext.LevelDetail), p.c.Kind, false)
	case p.u != nil:
		return p.hit.Snippets
	}
	return nil
}
