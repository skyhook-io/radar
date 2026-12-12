package search

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/internal/filter"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/k8score"
)

// Filter integration tests — exercise the full Search() walker with
// a compiled CEL filter installed, covering the silent-drop policy,
// eval-error stats, and the dynamic-CRD path.

func TestSearch_FilterDropsNonMatching(t *testing.T) {
	p := &fakeProvider{
		typed: map[string][]runtime.Object{
			"pods": {
				&corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: "prod-east", Name: "a"},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "x"}}},
				},
				&corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: "dev", Name: "b"},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "x"}}},
				},
			},
		},
	}
	f, err := filter.CompileObjectFilter(`metadata.namespace.startsWith("prod-")`)
	if err != nil {
		t.Fatal(err)
	}
	// No free tokens — pure filter-only query. Both Pods would otherwise
	// score 1 from the modifier-less match; the CEL filter is what
	// narrows to the prod-east one.
	res, err := Search(context.Background(), p, Parse(""), Options{Include: IncludeNone, Filter: f})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || res.Hits[0].Name != "a" {
		t.Fatalf("expected only prod-east pod, got %+v", res.Hits)
	}
	if res.FilterErrors != 0 {
		t.Errorf("clean filter, expected no eval errors, got %d", res.FilterErrors)
	}
}

func TestSearch_FilterEvalError_DropsRowAndReportsCount(t *testing.T) {
	// Filter references a field that doesn't exist on the candidate's
	// concrete object — CEL emits an eval error per row; we want the
	// row dropped, the count surfaced, and no 500.
	p := &fakeProvider{
		typed: map[string][]runtime.Object{
			"pods": {
				&corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: "p", Name: "a"},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "x"}}},
				},
			},
		},
	}
	// `status.thing_that_isnt_there` is a runtime-only error path
	// (compiles against the dyn-typed status binding, fails at eval
	// because the field's absent). Wrap in `has()` would prevent the
	// error — the test deliberately doesn't.
	f, err := filter.CompileObjectFilter(`status.thing_that_isnt_there == "x"`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Search(context.Background(), p, Parse("a"), Options{Include: IncludeNone, Filter: f})
	if err != nil {
		t.Fatalf("Search returned error instead of dropping row: %v", err)
	}
	if len(res.Hits) != 0 {
		t.Fatalf("expected 0 hits (filter eval errored), got %+v", res.Hits)
	}
	if res.FilterErrors == 0 {
		t.Error("expected FilterErrors > 0 so agents can distinguish empty-result vs filter-broken")
	}
	if res.FilterErrorSample == "" {
		t.Error("expected FilterErrorSample to be populated")
	}
}

func TestSearch_FilterAgainstDynamicCRD(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata":   map[string]any{"name": "my-app", "namespace": "argocd"},
		"spec":       map[string]any{"project": "default"},
	}}
	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {app}},
		kinds:   map[schema.GroupVersionResource]string{gvr: "Application"},
	}
	// Filter exercises the unstructuredActivation path.
	f, err := filter.CompileObjectFilter(`spec.project == "default"`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Search(context.Background(), p, Parse(""), Options{Include: IncludeNone, Filter: f})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 {
		t.Fatalf("expected 1 CRD hit, got %+v", res.Hits)
	}
}

func TestSearch_SveltosClusterReportRedactsAndGates(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterreports"}
	const (
		secretDiff    = "c3VwZXItc2VjcmV0"
		inlineSecret  = "sk-liveSecretToken1234567890abcd"
		visibleChange = "replicas-from-60"
	)
	rep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1",
		"kind":       "ClusterReport",
		"metadata":   map[string]any{"name": "prof--sveltos--spoke-a", "namespace": "fleet"},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{
					"action":   "Update",
					"resource": map[string]any{"kind": "Secret", "namespace": "apps", "name": "creds"},
					"message":  "--- deployed\n+++ proposed\n- token: " + secretDiff + "\n",
				},
				map[string]any{
					"action":   "Update",
					"resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "limits"},
					"message":  "--- deployed\n+++ proposed\n- cpu: " + visibleChange + "\n- key: " + inlineSecret + "\n",
				},
			},
		},
	}}
	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {rep}},
		kinds:   map[schema.GroupVersionResource]string{gvr: "ClusterReport"},
	}

	// Broad free-text search (no kind:ClusterReport) matches identity/structure only, not diff text.
	broadDiffRes, err := Search(context.Background(), p, Parse(visibleChange), Options{Include: IncludeRaw})
	if err != nil {
		t.Fatal(err)
	}
	if len(broadDiffRes.Hits) != 0 {
		t.Fatalf("broad search without kind:ClusterReport matched diff text: %+v", broadDiffRes.Hits)
	}
	broadStructRes, err := Search(context.Background(), p, Parse("prof--sveltos--spoke-a"), Options{Include: IncludeRaw})
	if err != nil {
		t.Fatal(err)
	}
	if len(broadStructRes.Hits) != 1 {
		t.Fatalf("broad search missed ClusterReport identity match: %+v", broadStructRes.Hits)
	}

	// Local / no-auth: explicit kind:ClusterReport searches authorized diff text while Secret diff and inline secret are redacted before matching, CEL, and raw hits.
	res, err := Search(context.Background(), p, Parse("kind:ClusterReport "+visibleChange), Options{Include: IncludeRaw})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 {
		t.Fatalf("expected 1 ClusterReport hit on visible diff, got %+v", res.Hits)
	}
	wire, _ := json.Marshal(res.Hits[0])
	if strings.Contains(string(wire), secretDiff) || strings.Contains(string(wire), inlineSecret) {
		t.Fatalf("ClusterReport search hit leaked redacted secret: %s", wire)
	}

	for _, secretTerm := range []string{secretDiff, inlineSecret} {
		secRes, err := Search(context.Background(), p, Parse("kind:ClusterReport "+secretTerm), Options{Include: IncludeRaw})
		if err != nil {
			t.Fatal(err)
		}
		if len(secRes.Hits) != 0 {
			t.Fatalf("token search matched redacted ClusterReport secret %q: %+v", secretTerm, secRes.Hits)
		}
		f, err := filter.CompileObjectFilter(`status.resourceReports.exists(r, r.message.contains("` + secretTerm + `"))`)
		if err != nil {
			t.Fatal(err)
		}
		celRes, err := Search(context.Background(), p, Parse("kind:ClusterReport"), Options{Include: IncludeRaw, Filter: f})
		if err != nil {
			t.Fatal(err)
		}
		if len(celRes.Hits) != 0 {
			t.Fatalf("CEL filter matched redacted ClusterReport secret %q: %+v", secretTerm, celRes.Hits)
		}
	}

	// Auth-enabled mode with exact list clusterreports denied returns 0 hits for both token and CEL queries.
	deniedAccess := &DynamicKindAccess{
		ClusterWide:  func(string, string) (bool, bool) { return false, true },
		InNamespaces: func(string, string, []string) ([]string, []string) { return nil, nil },
	}
	fVisible, err := filter.CompileObjectFilter(`status.resourceReports.exists(r, r.message.contains("` + visibleChange + `"))`)
	if err != nil {
		t.Fatal(err)
	}
	deniedRes, err := Search(context.Background(), p, Parse("kind:ClusterReport "+visibleChange), Options{
		Include:           IncludeRaw,
		Filter:            fVisible,
		DynamicKindAccess: deniedAccess,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(deniedRes.Hits) != 0 {
		t.Fatalf("denied DynamicKindAccess returned ClusterReport hits: %+v", deniedRes.Hits)
	}

	// Secret-source projection prevents matching withheld diff text via token or CEL filter,
	// while still letting name searches return the withheld object without leaking the diff.
	secretSourceRes, err := Search(context.Background(), p, Parse("kind:ClusterReport "+visibleChange), Options{
		Include:              IncludeRaw,
		ProjectSveltosReport: k8score.RedactSveltosClusterReportSecretSourceCopy,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(secretSourceRes.Hits) != 0 {
		t.Fatalf("secret-source projection matched withheld diff via token search: %+v", secretSourceRes.Hits)
	}
	secretSourceCEL, err := Search(context.Background(), p, Parse("kind:ClusterReport"), Options{
		Include:              IncludeRaw,
		Filter:               fVisible,
		ProjectSveltosReport: k8score.RedactSveltosClusterReportSecretSourceCopy,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(secretSourceCEL.Hits) != 0 {
		t.Fatalf("secret-source projection matched withheld diff via CEL filter: %+v", secretSourceCEL.Hits)
	}
	nameRes, err := Search(context.Background(), p, Parse("kind:ClusterReport prof--sveltos--spoke-a"), Options{
		Include:              IncludeRaw,
		ProjectSveltosReport: k8score.RedactSveltosClusterReportSecretSourceCopy,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(nameRes.Hits) != 1 {
		t.Fatalf("expected 1 ClusterReport hit by name under secret-source projection, got %+v", nameRes.Hits)
	}
	nameWire, _ := json.Marshal(nameRes.Hits[0])
	if strings.Contains(string(nameWire), visibleChange) || !strings.Contains(string(nameWire), k8score.SveltosSecretSourceWithheld) {
		t.Fatalf("secret-source name hit wire = %s, want SveltosSecretSourceWithheld without visibleChange", nameWire)
	}
}

func TestSearchSveltosReportOrderingExistenceBeforeCountAndIdentityBeforeProject(t *testing.T) {
	crGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterreports"}
	mkReport := func(name, appLabel string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "config.projectsveltos.io/v1beta1",
			"kind":       "ClusterReport",
			"metadata": map[string]any{
				"name":      name,
				"namespace": "fleet",
				"labels":    map[string]any{"app": appLabel},
			},
			"status": map[string]any{
				"resourceReports": []any{
					map[string]any{"action": "Update", "message": "payload-" + name, "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cfg"}},
				},
			},
		}}
	}
	repDenied := mkReport("rep-denied", "web")
	repExcluded := mkReport("rep-excluded", "other")
	repMatch := mkReport("rep-match", "web")

	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			crGVR: {repDenied, repExcluded, repMatch},
		},
		kinds:      map[schema.GroupVersionResource]string{crGVR: "ClusterReport"},
		namespaced: map[schema.GroupVersionResource]bool{crGVR: true},
	}

	projected := map[string]int{}
	res, err := Search(context.Background(), p, Parse("kind:ClusterReport label:app=web"), Options{
		Include: IncludeNone,
		CanReadSveltosReport: func(u *unstructured.Unstructured) bool {
			return u.GetName() != "rep-denied"
		},
		ProjectSveltosReport: func(u *unstructured.Unstructured) *unstructured.Unstructured {
			projected[u.GetName()]++
			return k8score.RedactSveltosClusterReportWithCopy(u, nil)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Searched != 2 {
		t.Fatalf("res.Searched = %d, want 2 (denied report excluded before counting)", res.Searched)
	}
	if len(res.Hits) != 1 || res.Hits[0].Name != "rep-match" {
		t.Fatalf("hits = %+v, want only rep-match", res.Hits)
	}
	if projected["rep-denied"] != 0 || projected["rep-excluded"] != 0 {
		t.Fatalf("denied or label-excluded reports were projected: %+v", projected)
	}
	if projected["rep-match"] != 0 {
		t.Fatalf("IncludeNone identity-only match projected report content unnecessarily: %+v", projected)
	}

	// Token search still projects the matching report while skipping label-excluded rows.
	projected = map[string]int{}
	tokenRes, err := Search(context.Background(), p, Parse("kind:ClusterReport label:app=web payload-rep-match"), Options{
		Include: IncludeRaw,
		CanReadSveltosReport: func(u *unstructured.Unstructured) bool {
			return u.GetName() != "rep-denied"
		},
		ProjectSveltosReport: func(u *unstructured.Unstructured) *unstructured.Unstructured {
			projected[u.GetName()]++
			return k8score.RedactSveltosClusterReportWithCopy(u, nil)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(tokenRes.Hits) != 1 || tokenRes.Hits[0].Name != "rep-match" {
		t.Fatalf("token hits = %+v, want rep-match", tokenRes.Hits)
	}
	if projected["rep-excluded"] != 0 || projected["rep-match"] != 1 {
		t.Fatalf("projected counts = %+v, want rep-excluded=0 rep-match=1", projected)
	}
}

func TestSearchUnscopedClusterReportNoObjectDerivedSARLeak(t *testing.T) {
	crGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterreports"}
	mkReport := func(ns, name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "config.projectsveltos.io/v1beta1",
			"kind":       "ClusterReport",
			"metadata":   map[string]any{"name": name, "namespace": ns},
			"status": map[string]any{
				"resourceReports": []any{
					map[string]any{"action": "Update", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cfg"}},
				},
			},
		}}
	}

	runUnscoped := func(hiddenCount int) (Result, []string) {
		objs := []*unstructured.Unstructured{mkReport("z-fleet", "rep-z")}
		for i := 0; i < hiddenCount; i++ {
			objs = append(objs, mkReport(fmt.Sprintf("a-%02d", i), fmt.Sprintf("rep-%02d", i)))
		}
		p := &fakeProvider{
			dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{crGVR: objs},
			kinds:      map[schema.GroupVersionResource]string{crGVR: "ClusterReport"},
			namespaced: map[schema.GroupVersionResource]bool{crGVR: true},
		}
		var probedNS []string
		res, err := Search(context.Background(), p, Parse("rep"), Options{
			DynamicKindAccess: &DynamicKindAccess{
				ClusterWide: func(group, resource string) (bool, bool) {
					return false, true
				},
				InNamespaces: func(group, resource string, namespaces []string) ([]string, []string) {
					probedNS = append(probedNS, namespaces...)
					var allowed []string
					for _, ns := range namespaces {
						if ns == "z-fleet" {
							allowed = append(allowed, ns)
						}
					}
					return allowed, nil
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return res, probedNS
	}

	res0, probed0 := runUnscoped(0)
	res40, probed40 := runUnscoped(40)
	if len(probed0) != 0 || len(probed40) != 0 {
		t.Fatalf("unscoped search issued object-derived ClusterReport SARs: 0-hidden=%v 40-hidden=%v", probed0, probed40)
	}
	b0, _ := json.Marshal(res0)
	b40, _ := json.Marshal(res40)
	if string(b0) != string(b40) {
		t.Fatalf("unscoped search response differed with hidden ClusterReports:\n0-hidden:  %s\n40-hidden: %s", b0, b40)
	}

	// Explicit namespace narrowing to z-fleet still finds the readable report.
	p := &fakeProvider{
		dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{crGVR: {mkReport("a-00", "rep-00"), mkReport("z-fleet", "rep-z")}},
		kinds:      map[schema.GroupVersionResource]string{crGVR: "ClusterReport"},
		namespaced: map[schema.GroupVersionResource]bool{crGVR: true},
	}
	var explicitProbed []string
	scopedRes, err := Search(context.Background(), p, Parse("rep"), Options{
		Selection: readscope.Selection{Namespaces: []string{"z-fleet"}},
		DynamicKindAccess: &DynamicKindAccess{
			ClusterWide: func(string, string) (bool, bool) { return false, true },
			InNamespaces: func(_ string, _ string, namespaces []string) ([]string, []string) {
				explicitProbed = append(explicitProbed, namespaces...)
				var allowed []string
				for _, ns := range namespaces {
					if ns == "z-fleet" {
						allowed = append(allowed, ns)
					}
				}
				return allowed, nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(scopedRes.Hits) != 1 || scopedRes.Hits[0].Name != "rep-z" {
		t.Fatalf("explicit z-fleet hits = %+v, want [rep-z]", scopedRes.Hits)
	}
	if len(explicitProbed) != 1 || explicitProbed[0] != "z-fleet" {
		t.Fatalf("explicit z-fleet probed namespaces = %v, want [z-fleet]", explicitProbed)
	}
}
