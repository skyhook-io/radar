package search

import (
	"context"
	"encoding/json"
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

// assertNotQuoted fails when any hit carries one of values anywhere in its
// JSON form (snippets, summary or raw object), apart from the caller's own
// query echoed as a token.
func assertNotQuoted(t *testing.T, res Result, values ...string) {
	t.Helper()
	hits := make([]Hit, len(res.Hits))
	for i, hit := range res.Hits {
		hit.Matched = append([]MatchedField(nil), hit.Matched...)
		for j := range hit.Matched {
			hit.Matched[j].Token = ""
		}
		hit.Snippets = append([]MatchSnippet(nil), hit.Snippets...)
		for j := range hit.Snippets {
			hit.Snippets[j].Token = ""
		}
		hits[i] = hit
	}
	body, _ := json.Marshal(hits)
	for _, value := range values {
		if strings.Contains(string(body), value) {
			t.Fatalf("a hit quotes %q, which get_resource redacts: %s", value, body)
		}
	}
}

func TestAgentSearchFindsButNeverQuotesRedactedValues(t *testing.T) {
	cases := map[string]string{
		"QZenvSecret9": "QZenvSecret9",
		"QZenvSec":     "QZenvSecret9",
		"QZcrdSecret3": "QZcrdSecret3",
		"QZurlSecret":  "QZurlSecret",
	}
	for query, value := range cases {
		res, err := Search(context.Background(), redactionSearchProvider(), Parse(query), Options{Include: IncludeRaw, RedactSnippets: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Hits) != 1 {
			t.Fatalf("query %q: matching should be unchanged, got %+v", query, res.Hits)
		}
		assertNotQuoted(t, res, value)
	}
}

func TestAgentSearchKeepsExternalSecretsGeneratorValuesHidden(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "generators.external-secrets.io", Version: "v1alpha1", Resource: "fakes"}
	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {{Object: map[string]any{
			"apiVersion": "generators.external-secrets.io/v1alpha1",
			"kind":       "Fake",
			"metadata":   map[string]any{"name": "example", "namespace": "prod"},
			"spec":       map[string]any{"data": map[string]any{"ordinary": "short-private-value"}},
		}}}},
		kinds: map[schema.GroupVersionResource]string{gvr: "Fake"},
	}
	res, err := Search(context.Background(), p, Parse("short-private"), Options{Include: IncludeRaw, RedactSnippets: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 {
		t.Fatalf("matching should be unchanged, got %+v", res.Hits)
	}
	assertNotQuoted(t, res, "short-private-value")
}

func TestAgentSearchNeverQuotesValuesInsideCollapsedFields(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "helm.cattle.io", Version: "v1", Resource: "helmcharts"}
	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {{Object: map[string]any{
			"apiVersion": "helm.cattle.io/v1",
			"kind":       "HelmChart",
			"metadata":   map[string]any{"name": "db", "namespace": "kube-system"},
			"spec":       map[string]any{"chart": "postgresql", "values": map[string]any{"db": map[string]any{"pass": "QZhelmSecret5"}}},
		}}}},
		kinds: map[schema.GroupVersionResource]string{gvr: "HelmChart"},
	}
	res, err := Search(context.Background(), p, Parse("QZhelmSecret5"), Options{Include: IncludeRaw, RedactSnippets: true})
	if err != nil {
		t.Fatal(err)
	}
	assertNotQuoted(t, res, "QZhelmSecret5")
}

func TestAgentSearchNeverQuotesAppliedManifestCopies(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "helm.cattle.io", Version: "v1", Resource: "helmcharts"}
	chart := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "helm.cattle.io/v1",
		"kind":       "HelmChart",
		"metadata": map[string]any{"name": "db", "namespace": "kube-system", "annotations": map[string]any{
			"objectset.rio.cattle.io/applied": `{"spec":{"set":{"password":"QZhidden5 10.23.45.67"}}}`,
		}},
		"spec": map[string]any{"chart": "postgresql"},
	}}
	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {chart}},
		kinds:   map[schema.GroupVersionResource]string{gvr: "HelmChart"},
	}
	res, err := Search(context.Background(), p, Parse("QZhidden"), Options{Include: IncludeRaw, RedactSnippets: true})
	if err != nil {
		t.Fatal(err)
	}
	assertNotQuoted(t, res, "QZhidden5")
	if got := chart.GetAnnotations()["objectset.rio.cattle.io/applied"]; got == "" {
		t.Fatal("search must not modify the cached object")
	}
}

func TestAgentSearchStillMatchesVisibleValues(t *testing.T) {
	for _, query := range []string{"QZverbose", "QZfast", "QZdbhost"} {
		res, err := Search(context.Background(), redactionSearchProvider(), Parse(query), Options{Include: IncludeNone, RedactSnippets: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Hits) != 1 || len(res.Hits[0].Snippets) != 1 {
			t.Fatalf("query %q: want one hit with a snippet, got %+v", query, res.Hits)
		}
	}
}

func TestAgentSearchKeepsDottedSiblingKeys(t *testing.T) {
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
	res, err := Search(context.Background(), p, Parse("QZfrontend"), Options{Include: IncludeNone, RedactSnippets: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 {
		t.Fatalf("a visible value under a dotted key should still match, got %+v", res.Hits)
	}
}

func TestAgentSearchKeepsKeysThatFlattenAlike(t *testing.T) {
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
		res, err := Search(context.Background(), p, Parse(query), Options{Include: IncludeNone, RedactSnippets: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Hits) != 1 {
			t.Fatalf("query %q: want one hit, got %+v", query, res.Hits)
		}
	}
}

func TestSearchWithoutAgentOptionKeepsMatchingEveryValue(t *testing.T) {
	res, err := Search(context.Background(), redactionSearchProvider(), Parse("QZenvSecret9"), Options{Include: IncludeNone})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || !strings.Contains(res.Hits[0].Snippets[0].Snippet, "QZenvSecret9") {
		t.Fatalf("UI search should be unchanged, got %+v", res.Hits)
	}
}

func TestAgentSearchKeepsEventMessageSnippets(t *testing.T) {
	p := &fakeProvider{typed: map[string][]runtime.Object{"events": {&corev1.Event{
		ObjectMeta: metav1.ObjectMeta{Name: "web.1", Namespace: "prod"},
		Reason:     "FailedScheduling",
		Message:    "0/3 nodes are available: QZinsufficient cpu",
		Type:       "Warning",
	}}}}
	res, err := Search(context.Background(), p, Parse("kind:Event QZinsufficient"), Options{Include: IncludeNone, RedactSnippets: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || len(res.Hits[0].Snippets) != 1 || !strings.Contains(res.Hits[0].Snippets[0].Snippet, "QZinsufficient cpu") {
		t.Fatalf("an Event message snippet should stay, got %+v", res.Hits)
	}
}

func TestAgentSearchKeepsSnippetsOfACustomKindNamedEvent(t *testing.T) {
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
	res, err := Search(context.Background(), p, Parse("kind:Event QZcustom"), Options{Include: IncludeNone, RedactSnippets: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || len(res.Hits[0].Snippets) != 1 {
		t.Fatalf("a custom Event kind should keep its spec snippet, got %+v", res.Hits)
	}
}
