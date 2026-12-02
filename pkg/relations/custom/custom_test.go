package custom

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

const appRules = `
version: 1
rules:
- name: app-backing-service
  source: {group: platform.acme.io, kind: InternalApp}
  label: backend
  ref:
    path: .spec.serviceName
    target: {group: "", kind: Service}
- name: app-dependencies
  source: {group: platform.acme.io, kind: InternalApp}
  ref:
    path: .spec.dependencies[*].serviceRef
    crossNamespace: true
    target: {group: "", kind: Service}
- name: app-routes
  source: {group: platform.acme.io, kind: InternalApp}
  label: routes to
  ref:
    path: .spec.backend
    target: {group: "", kind: Service}
- name: pipeline-outputs
  source: {group: platform.acme.io, kind: InternalApp}
  ref:
    path: .spec.outputs[*]
    targets:
    - {group: apps, kind: Deployment}
    - {group: platform.acme.io, kind: WorkerPool}
    - {group: "", kind: Namespace}
`

func internalApp(spec map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "platform.acme.io/v1",
		"kind":       "InternalApp",
		"metadata":   map[string]any{"name": "checkout", "namespace": "shop"},
		"spec":       spec,
	}}
}

func mustCompile(t *testing.T, doc string) *RuleSet {
	t.Helper()
	set, err := Compile([]byte(doc))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return set
}

func family(t *testing.T, set *RuleSet, rule string) *relations.Family {
	t.Helper()
	for _, f := range set.Families() {
		if f.Name == FamilyPrefix+rule {
			return f
		}
	}
	t.Fatalf("no family for rule %s", rule)
	return nil
}

func declared(t *testing.T, f *relations.Family, obj runtime.Object) ([]string, error) {
	t.Helper()
	var out []string
	err := f.Declared(obj, func(d relations.Declaration) {
		out = append(out, d.Target.Key()+" @"+d.Path)
	})
	return out, err
}

func TestDeclaredReadsEveryShape(t *testing.T) {
	set := mustCompile(t, appRules)
	obj := internalApp(map[string]any{
		"serviceName": "checkout-svc",
		"dependencies": []any{
			map[string]any{"serviceRef": map[string]any{"name": "redis", "namespace": "cache"}},
			map[string]any{"serviceRef": map[string]any{"name": "pg"}},
		},
		"backend": "edge/gateway",
		"outputs": []any{
			map[string]any{"kind": "Deployment", "apiVersion": "apps/v1", "name": "worker"},
			map[string]any{"kind": "WorkerPool", "group": "platform.acme.io", "name": "pool-a"},
			map[string]any{"kind": "Namespace", "name": "shop-jobs"},
			map[string]any{"kind": "ConfigMap", "name": "not-listed"},
		},
	})
	cases := []struct {
		rule string
		want []string
	}{
		{"app-backing-service", []string{resourceid.NewRef("", "Service", "shop", "checkout-svc").Key() + " @spec.serviceName"}},
		{"app-dependencies", []string{
			resourceid.NewRef("", "Service", "cache", "redis").Key() + " @spec.dependencies[].serviceRef",
			resourceid.NewRef("", "Service", "shop", "pg").Key() + " @spec.dependencies[].serviceRef",
		}},
		{"pipeline-outputs", []string{
			resourceid.NewRef("apps", "Deployment", "shop", "worker").Key() + " @spec.outputs[]",
			resourceid.NewRef("platform.acme.io", "WorkerPool", "shop", "pool-a").Key() + " @spec.outputs[]",
			resourceid.NewRef("", "Namespace", "", "shop-jobs").Key() + " @spec.outputs[]",
		}},
	}
	for _, c := range cases {
		got, err := declared(t, family(t, set, c.rule), obj)
		if err != nil {
			t.Fatalf("%s: %v", c.rule, err)
		}
		if strings.Join(got, "\n") != strings.Join(c.want, "\n") {
			t.Errorf("%s:\n got %q\nwant %q", c.rule, got, c.want)
		}
	}
	// The slash form names another namespace, which this rule does not allow:
	// the reference is reported, not silently placed in the source's namespace.
	got, err := declared(t, family(t, set, "app-routes"), obj)
	if err == nil || len(got) != 0 {
		t.Fatalf("app-routes: got %q, err %v; want a cross-namespace error", got, err)
	}
	got, err = declared(t, family(t, set, "app-routes"), internalApp(map[string]any{"backend": "shop/gateway"}))
	if err != nil || len(got) != 1 {
		t.Fatalf("app-routes same namespace: got %q, err %v", got, err)
	}
}

func TestDeclaredSkipsMissingAndReportsMalformed(t *testing.T) {
	set := mustCompile(t, appRules)
	f := family(t, set, "app-backing-service")
	got, err := declared(t, f, internalApp(map[string]any{}))
	if err != nil || len(got) != 0 {
		t.Fatalf("missing field: got %q, err %v", got, err)
	}
	if _, err := declared(t, f, internalApp(map[string]any{"serviceName": int64(3)})); err == nil {
		t.Fatal("a number is not a name; want an error")
	}
	if _, err := declared(t, f, internalApp(map[string]any{"serviceName": "a/b"})); err == nil {
		t.Fatal(`"a/b" names another namespace without crossNamespace; want an error`)
	}
	for _, bad := range []string{"/b", "a/", "a/b/c"} {
		if _, err := declared(t, f, internalApp(map[string]any{"serviceName": bad})); err == nil {
			t.Fatalf("%q is not a name or namespace/name; want an error", bad)
		}
	}
	got, err = declared(t, f, internalApp(map[string]any{"serviceName": "shop/api"}))
	if err != nil || len(got) != 1 {
		t.Fatalf(`"shop/api" in its own namespace: got %q, err %v`, got, err)
	}
	ns := family(t, mustCompile(t, `
version: 1
rules:
- name: app-namespace
  source: {group: platform.acme.io, kind: InternalApp}
  ref:
    path: .spec.home
    target: {group: "", kind: Namespace}
`), "app-namespace")
	if got, err := declared(t, ns, internalApp(map[string]any{"home": "shop/x"})); err == nil {
		t.Fatalf(`"shop/x" for a cluster-scoped target must not link Namespace x: got %q`, got)
	}
	if got, err := declared(t, ns, internalApp(map[string]any{"home": map[string]any{"name": "x", "namespace": "shop"}})); err == nil {
		t.Fatalf("an object naming a namespace for a cluster-scoped target must not link Namespace x: got %q", got)
	}
	if got, err := declared(t, ns, internalApp(map[string]any{"home": "x"})); err != nil || len(got) != 1 {
		t.Fatalf(`"x" names Namespace x: got %q, err %v`, got, err)
	}
}

func TestPolymorphicGroupResolution(t *testing.T) {
	set := mustCompile(t, `
version: 1
rules:
- name: outputs
  source: {group: platform.acme.io, kind: Pipeline}
  ref:
    path: .spec.outputs[*]
    targets:
    - {group: apps, kind: Deployment}
    - {group: acme.io, kind: Deployment}
    - {group: acme.io, kind: Thing}
`)
	f := family(t, set, "outputs")
	obj := func(outputs ...any) *unstructured.Unstructured {
		u := internalApp(map[string]any{"outputs": outputs})
		u.SetKind("Pipeline")
		return u
	}
	got, err := declared(t, f, obj(map[string]any{"kind": "Thing", "name": "t"}))
	if err != nil || len(got) != 1 || !strings.Contains(got[0], "acme.io") {
		t.Fatalf("the only listed Thing: got %q, err %v", got, err)
	}
	// Deployment is listed in two groups; the built-in group wins when the
	// value omits its group.
	got, err = declared(t, f, obj(map[string]any{"kind": "Deployment", "name": "d"}))
	if err != nil || len(got) != 1 || got[0] != resourceid.NewRef("apps", "Deployment", "shop", "d").Key()+" @spec.outputs[]" {
		t.Fatalf("built-in Deployment: got %q, err %v", got, err)
	}
	set = mustCompile(t, `
version: 1
rules:
- name: outputs
  source: {group: platform.acme.io, kind: Pipeline}
  ref:
    path: .spec.outputs[*]
    targets:
    - {group: a.io, kind: Thing}
    - {group: b.io, kind: Thing}
`)
	if _, err := declared(t, family(t, set, "outputs"), obj(map[string]any{"kind": "Thing", "name": "t"})); err == nil {
		t.Fatal("Thing in two custom groups without a group: want an ambiguity error")
	}
}

func TestDeclaredReadsTypedObjects(t *testing.T) {
	set := mustCompile(t, `
version: 1
rules:
- name: deploy-owner-app
  source: {group: apps, kind: Deployment}
  label: configured by
  ref:
    path: .metadata.annotations.acme\.io/config
    target: {group: "", kind: ConfigMap}
`)
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop", Annotations: map[string]string{"acme.io/config": "web-config"}}}
	got, err := declared(t, family(t, set, "deploy-owner-app"), d)
	if err != nil || len(got) != 1 || !strings.Contains(got[0], "web-config") {
		t.Fatalf("got %q, err %v", got, err)
	}
	r := family(t, set, "deploy-owner-app").Projection.Rules[0]
	if r.Reverse || r.Edge != Edge || r.Label != "configured by" {
		t.Fatalf("every rule draws a labelled reference from the declaring object: %+v", r)
	}
}

func TestTargetsPerObjectCap(t *testing.T) {
	set := mustCompile(t, appRules)
	var deps []any
	for i := range MaxTargetsPerObject + 5 {
		deps = append(deps, map[string]any{"serviceRef": map[string]any{"name": fmt.Sprintf("s%d", i)}})
	}
	got, err := declared(t, family(t, set, "app-dependencies"), internalApp(map[string]any{"dependencies": deps}))
	if !errors.Is(err, errTooManyTargets) || len(got) != MaxTargetsPerObject {
		t.Fatalf("got %d targets, err %v", len(got), err)
	}
}

func TestParseRejects(t *testing.T) {
	cases := map[string]string{
		"version":       "version: 2\nrules: []",
		"unknown field": "version: 1\nrules:\n- name: a\n  source: {kind: X}\n  ref: {path: .a, target: {kind: Service}}\n  extra: 1",
		"bad name":      "version: 1\nrules:\n- name: Bad_Name\n  source: {kind: X}\n  ref: {path: .a, target: {kind: Service}}",
		"duplicate":     "version: 1\nrules:\n- name: a\n  source: {kind: X}\n  ref: {path: .a, target: {kind: Service}}\n- name: a\n  source: {kind: X}\n  ref: {path: .b, target: {kind: Service}}",
		"edge":          "version: 1\nrules:\n- name: a\n  source: {kind: X}\n  edge: uses\n  ref: {path: .a, target: {kind: Service}}",
		"no dot":        "version: 1\nrules:\n- name: a\n  source: {kind: X}\n  ref: {path: spec.a, target: {kind: Service}}",
		"braces":        "version: 1\nrules:\n- name: a\n  source: {kind: X}\n  ref: {path: '.a}{.b', target: {kind: Service}}",
		"descent":       "version: 1\nrules:\n- name: a\n  source: {kind: X}\n  ref: {path: ..name, target: {kind: Service}}",
		"both targets":  "version: 1\nrules:\n- name: a\n  source: {kind: X}\n  ref: {path: .a, target: {kind: Service}, targets: [{kind: Pod}]}",
		"no target":     "version: 1\nrules:\n- name: a\n  source: {kind: X}\n  ref: {path: .a}",
		"format":        "version: 1\nrules:\n- name: a\n  source: {kind: X}\n  ref: {path: .a, format: name, target: {kind: Service}}",
		"no source":     "version: 1\nrules:\n- name: a\n  source: {group: x}\n  ref: {path: .a, target: {kind: Service}}",
		"not yaml":      "version: [1",
	}
	for name, doc := range cases {
		_, err := Parse([]byte(doc))
		var errs Errors
		if !errors.As(err, &errs) || len(errs) == 0 {
			t.Errorf("%s: want Errors, got %v", name, err)
		}
	}
	if _, err := Parse([]byte(strings.Repeat(" ", MaxDocumentBytes+1))); err == nil {
		t.Error("oversized document accepted")
	}
}

func TestLimitsAcrossLayers(t *testing.T) {
	rule := func(name string, wide bool) Rule {
		return Rule{Name: name, Source: GroupKind{Kind: "X"}, Ref: &Ref{Path: ".a", CrossNamespace: wide, Target: &Target{Kind: "Service"}}}
	}
	var a, b []Rule
	for i := range 15 {
		a = append(a, rule(fmt.Sprintf("a%d", i), true))
		b = append(b, rule(fmt.Sprintf("b%d", i), true))
	}
	_, err := Build([]Layer{{Origin: "file", Rules: a}, {Origin: "hub", Rules: b}})
	var errs Errors
	if !errors.As(err, &errs) || !strings.Contains(errs.Error(), "read every namespace") {
		t.Fatalf("30 wide rules across layers: got %v", err)
	}
}

func TestBuildMergesByNameLocalFirst(t *testing.T) {
	file := []Rule{{Name: "shared", Source: GroupKind{Kind: "A"}, Ref: &Ref{Path: ".a", Target: &Target{Kind: "Service"}}}}
	hub := []Rule{
		{Name: "shared", Source: GroupKind{Kind: "B"}, Ref: &Ref{Path: ".b", Target: &Target{Kind: "Service"}}},
		{Name: "hub-only", Source: GroupKind{Kind: "C"}, Ref: &Ref{Path: ".c", Target: &Target{Kind: "Service"}}},
	}
	set, err := Build([]Layer{{Origin: "file", Rules: file}, {Origin: "hub", Rules: hub}})
	if err != nil {
		t.Fatal(err)
	}
	rules := set.Rules()
	if len(rules) != 2 || rules[0].Origin != "file" || rules[0].Source != "A" || rules[1].Name != "hub-only" {
		t.Fatalf("rules: %+v", rules)
	}
	if sh := set.Shadowed(); len(sh) != 1 || sh[0] != (Shadowed{Name: "shared", Winner: "file", Shadowed: "hub"}) {
		t.Fatalf("shadowed: %+v", sh)
	}
	again, _ := Build([]Layer{{Origin: "file", Rules: file}, {Origin: "hub", Rules: hub}})
	if again.Revision != set.Revision {
		t.Fatal("revision is not deterministic")
	}
	swapped, _ := Build([]Layer{{Origin: "hub", Rules: hub}, {Origin: "file", Rules: file}})
	if swapped.Revision == set.Revision {
		t.Fatal("a different winner must change the revision")
	}
}

func TestEmptyDocumentCompilesToNothing(t *testing.T) {
	set, err := Compile([]byte("  \n"))
	if err != nil || len(set.Families()) != 0 {
		t.Fatalf("got %v, %v", set, err)
	}
}

func TestConcurrentDeclared(t *testing.T) {
	set := mustCompile(t, appRules)
	f := family(t, set, "app-dependencies")
	obj := internalApp(map[string]any{"dependencies": []any{map[string]any{"serviceRef": map[string]any{"name": "a"}}}})
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 200 {
				if got, err := declared(t, f, obj); err != nil || len(got) != 1 {
					t.Errorf("got %q, %v", got, err)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestParseRejectsVersionedGroups(t *testing.T) {
	_, err := Parse([]byte("version: 1\nrules:\n- name: a\n  source: {group: apps/v1, kind: Deployment}\n  ref: {path: .a, target: {group: v1, kind: Service}}\n"))
	var errs Errors
	if !errors.As(err, &errs) || !strings.Contains(err.Error(), "source.group") || strings.Contains(err.Error(), "ref.target.group") {
		t.Fatalf("got %v", err)
	}
	_, err = Parse([]byte("version: 1\nrules:\n- name: a\n  source: {group: apps, kind: Deployment}\n  ref: {path: .a, target: {group: networking.k8s.io/v1, kind: Ingress}}\n"))
	if err == nil || !strings.Contains(err.Error(), "ref.target.group") {
		t.Fatalf("got %v", err)
	}
}

// Template keywords and bare words parse as JSONPath identifiers; a rule
// path is only fields, indexes and filters, so they are refused up front.
func TestPathRejectsKeywordsAndBareWords(t *testing.T) {
	doc := func(path string) string {
		return "version: 1\nrules:\n- name: r\n  source: {kind: X}\n  ref: {path: '" + path + "', target: {kind: Service}}\n"
	}
	for _, p := range []string{".spec.items range .x", ".spec.foo bar", ".spec.a end"} {
		if _, err := Parse([]byte(doc(p))); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
	for _, p := range []string{".spec.serviceName", ".spec.deps[*].name", `.spec.selectors[?(@.type=="Main")]`, ".spec.a[0]"} {
		if _, err := Compile([]byte(doc(p))); err != nil {
			t.Errorf("%q refused: %v", p, err)
		}
	}
}
