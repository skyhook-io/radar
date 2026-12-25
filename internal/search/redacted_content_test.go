package search

import (
	"context"

	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func redactionSearchProvider() *fakeProvider {
	gvr := schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}
	return &fakeProvider{
		typed: map[string][]runtime.Object{
			"deployments": {&appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod"},
				Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "app", Env: []corev1.EnvVar{
						{Name: "API_PASSWORD", Value: "QZenvSecret9"},
						{Name: "LOG_LEVEL", Value: "QZverbose"},
					}}},
				}}},
			}},
		},
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {{Object: map[string]any{
			"apiVersion": "example.com/v1",
			"kind":       "Widget",
			"metadata":   map[string]any{"name": "w1", "namespace": "prod"},
			"spec":       map[string]any{"password": "QZcrdSecret3", "mode": "QZfast", "endpoint": "https://user:QZurlSecret@QZdbhost.example"},
		}}}},
		kinds: map[schema.GroupVersionResource]string{gvr: "Widget"},
	}
}

// Hidden content must not produce a hit, even for a partial match.
// Test the search result, not only the individual scoring helpers.
func TestSearchDoesNotMatchHiddenContent(t *testing.T) {
	for _, query := range []string{"QZenvSecret9", "QZenvSec", "QZcrdSecret3", "QZurlSecret"} {
		res, err := Search(context.Background(), redactionSearchProvider(), Parse(query), Options{Include: IncludeRaw})
		if err != nil {
			t.Fatal(err)
		}
		if res.TotalMatched != 0 || len(res.Hits) != 0 {
			t.Errorf("query %q matched hidden content: %+v", query, res.Hits)
		}
	}
}

func TestSearchStillMatchesVisibleValues(t *testing.T) {
	for _, query := range []string{"QZverbose", "QZfast", "QZdbhost"} {
		res, err := Search(context.Background(), redactionSearchProvider(), Parse(query), Options{Include: IncludeNone})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Hits) != 1 || len(res.Hits[0].Snippets) != 1 {
			t.Fatalf("query %q: want one hit with a snippet, got %+v", query, res.Hits)
		}
		if text := res.Hits[0].Snippets[0].Snippet; !strings.Contains(text, query) || strings.Contains(text, "QZurlSecret") {
			t.Errorf("unexpected snippet for %q: %s", query, text)
		}
	}
}

func TestSearchKeepsDottedSiblingKeys(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}
	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {{Object: map[string]any{
			"apiVersion": "example.com/v1",
			"kind":       "Widget",
			"metadata":   map[string]any{"name": "w1", "namespace": "prod"},
			"spec":       map[string]any{"selector": map[string]any{"app": "web", "app.kubernetes.io/name": "QZfrontend"}},
		}}}},
		kinds: map[schema.GroupVersionResource]string{gvr: "Widget"},
	}
	res, err := Search(context.Background(), p, Parse("QZfrontend"), Options{Include: IncludeNone})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 {
		t.Fatalf("a visible value under a dotted key should still match, got %+v", res.Hits)
	}
}

func TestSearchKeepsKeysThatFlattenAlike(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}
	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {{Object: map[string]any{
			"apiVersion": "example.com/v1",
			"kind":       "Widget",
			"metadata":   map[string]any{"name": "w1", "namespace": "prod"},
			"spec":       map[string]any{"foo": map[string]any{"bar": "QZnested"}, "foo.bar": "QZdotted"},
		}}}},
		kinds: map[schema.GroupVersionResource]string{gvr: "Widget"},
	}
	for _, query := range []string{"QZnested", "QZdotted"} {
		res, err := Search(context.Background(), p, Parse(query), Options{Include: IncludeNone})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Hits) != 1 {
			t.Fatalf("query %q: want one hit, got %+v", query, res.Hits)
		}
	}
}

func TestSearchKeepsEventMessageSnippets(t *testing.T) {
	p := &fakeProvider{typed: map[string][]runtime.Object{"events": {&corev1.Event{
		ObjectMeta: metav1.ObjectMeta{Name: "web.1", Namespace: "prod"},
		Reason:     "FailedScheduling",
		Message:    "0/3 nodes are available: QZinsufficient cpu",
		Type:       "Warning",
	}}}}
	res, err := Search(context.Background(), p, Parse("kind:Event QZinsufficient"), Options{Include: IncludeNone})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || len(res.Hits[0].Snippets) != 1 || !strings.Contains(res.Hits[0].Snippets[0].Snippet, "QZinsufficient cpu") {
		t.Fatalf("an Event message snippet should stay, got %+v", res.Hits)
	}
}

func TestSearchKeepsSnippetsOfACustomKindNamedEvent(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "events"}
	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {{Object: map[string]any{
			"apiVersion": "example.com/v1",
			"kind":       "Event",
			"metadata":   map[string]any{"name": "e1", "namespace": "prod"},
			"spec":       map[string]any{"message": "QZcustom event text"},
		}}}},
		kinds: map[schema.GroupVersionResource]string{gvr: "Event"},
	}
	res, err := Search(context.Background(), p, Parse("kind:Event QZcustom"), Options{Include: IncludeNone})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || len(res.Hits[0].Snippets) != 1 {
		t.Fatalf("a custom Event kind should keep its spec snippet, got %+v", res.Hits)
	}
}
