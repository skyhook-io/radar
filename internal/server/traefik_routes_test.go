package server

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/k8score"
)

func tRoute(ns, name string, entryPoints []any, tls map[string]any, rules ...map[string]any) *unstructured.Unstructured {
	rs := make([]any, len(rules))
	for i, r := range rules {
		rs[i] = r
	}
	spec := map[string]any{"routes": rs}
	if entryPoints != nil {
		spec["entryPoints"] = entryPoints
	}
	if tls != nil {
		spec["tls"] = tls
	}
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "traefik.io/v1alpha1", "kind": "IngressRoute", "metadata": map[string]any{"namespace": ns, "name": name}, "spec": spec}}
}

func tRule(match string, services []string, middlewares ...string) map[string]any {
	r := map[string]any{"match": match, "kind": "Rule"}
	var svcs, mws []any
	for _, s := range services {
		svcs = append(svcs, map[string]any{"name": s, "port": int64(80)})
	}
	for _, m := range middlewares {
		mws = append(mws, map[string]any{"name": m})
	}
	if svcs != nil {
		r["services"] = svcs
	}
	if mws != nil {
		r["middlewares"] = mws
	}
	return r
}

func boolp(b bool) *bool { return &b }

type tFixture struct {
	refs     map[string][]k8s.TraefikRuleRefs
	services map[string]*corev1.Service
	pods     map[string][]*corev1.Pod
	cert     map[string]struct {
		state string
		at    *time.Time
	}
	denyRead bool
	hidden   map[string]bool
}

func (f tFixture) input(routes ...*unstructured.Unstructured) traefikRoutesInput {
	return traefikRoutesInput{
		Routes: routes,
		Refs: func(u *unstructured.Unstructured) []k8s.TraefikRuleRefs {
			if r, ok := f.refs[u.GetNamespace()+"/"+u.GetName()]; ok {
				return r
			}
			return k8s.ParseTraefikRuleRefs(u)
		},
		CanRead:   func(issuesapi.EvidenceRead) bool { return !f.denyRead },
		NSVisible: func(ns string) bool { return !f.hidden[ns] },
		Service: func(ns, name string) (*corev1.Service, bool) {
			s, ok := f.services[ns+"/"+name]
			return s, ok
		},
		Pods: func(ns string, sel labels.Selector) ([]*corev1.Pod, error) { return f.pods[ns], nil },
		Cert: func(ns, name string) (string, *time.Time) {
			c, ok := f.cert[ns+"/"+name]
			if !ok {
				return "notFound", nil
			}
			return c.state, c.at
		},
		Now:   time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC),
		Limit: 5000,
	}
}

func readyPod(ready bool) *corev1.Pod {
	s := corev1.ConditionFalse
	if ready {
		s = corev1.ConditionTrue
	}
	return &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.0.0.1", Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: s}}}}
}

func selService(ns, name string) *corev1.Service {
	return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Spec: corev1.ServiceSpec{Selector: map[string]string{"app": name}}}
}

func hasProblem(r traefikRouteRow, code string) bool {
	for _, p := range r.Problems {
		if p == code {
			return true
		}
	}
	return false
}

func TestBuildTraefikRoutesRowsAndProblems(t *testing.T) {
	f := tFixture{
		services: map[string]*corev1.Service{"shop/ui": selService("shop", "ui")},
		pods:     map[string][]*corev1.Pod{"shop": {readyPod(false), readyPod(false)}},
		refs: map[string][]k8s.TraefikRuleRefs{"shop/ui": {
			{Services: []k8s.TraefikRefVerdict{{Kind: "Service", Namespace: "shop", Name: "ui", Missing: boolp(false)}}},
			{Services: []k8s.TraefikRefVerdict{{Kind: "Service", Namespace: "shop", Name: "gone", Missing: boolp(true)}}, Middlewares: []k8s.TraefikRefVerdict{{Kind: "Middleware", Namespace: "shop", Name: "auth", Missing: boolp(true)}}},
		}},
	}
	rows, _, truncated := buildTraefikRoutes(f.input(tRoute("shop", "ui", nil, nil,
		tRule("Host(`ui.example.com`)", []string{"ui"}),
		tRule("Host(`api.example.com`)", []string{"gone"}, "auth"))))
	if len(rows) != 2 || rows[0].Rule != 0 || rows[1].Rule != 1 || truncated {
		t.Fatalf("rows = %+v", rows)
	}
	if b := rows[0].Services[0]; b.ReadyPods == nil || *b.ReadyPods != 0 || *b.TotalPods != 2 || !hasProblem(rows[0], "backend_not_ready") {
		t.Errorf("row 0 = %+v", rows[0])
	}
	if rows[0].Hosts[0] != "ui.example.com" {
		t.Errorf("hosts = %v", rows[0].Hosts)
	}
	if m := rows[1].Middlewares[0]; m.Exists == nil || *m.Exists || !hasProblem(rows[1], "middleware_missing") || !hasProblem(rows[1], "backend_missing") {
		t.Errorf("row 1 = %+v", rows[1])
	}
}

// Traefik v3 also applies Middlewares named on a backend
// (routes[].services[].middlewares); a route using one only there still
// uses it, so the Middleware is never read as unused.
func TestBuildTraefikRoutesCountsServiceLevelMiddlewares(t *testing.T) {
	rule := map[string]any{"match": "Host(`ui.example.com`)", "kind": "Rule",
		"services": []any{map[string]any{"name": "ui", "port": int64(80), "middlewares": []any{map[string]any{"name": "auth"}}}}}
	route := tRoute("shop", "ui", nil, nil, rule)
	if got := traefikAppliedMiddlewares(route, nil); !slices.Contains(got, [2]string{"shop", "auth"}) {
		t.Fatalf("applied = %v", got)
	}
	in := tFixture{}.input(route)
	rows, uses, _ := buildTraefikRoutes(in)
	if len(uses) != 1 || uses[0].Name != "auth" || uses[0].UsedBy != 1 {
		t.Errorf("uses = %+v", uses)
	}
	if !rowUsesMiddleware(rows[0], "shop", "auth") {
		t.Errorf("the Middleware drawer keeps a rule that uses it on a backend: %+v", rows[0])
	}
}

// A chain Middleware that exists but leads to a missing member is not itself
// missing: the member is named, and the router still fails.
func TestBuildTraefikRoutesNamesTheMissingChainMember(t *testing.T) {
	chain := k8s.TraefikRefVerdict{Kind: "Middleware", Namespace: "shop", Name: "secure-chain", Missing: boolp(false),
		Target: `Middleware "shop/gone-auth"`, Via: `chain Middleware "shop/secure-chain"`,
		Reads: []issuesapi.EvidenceRead{{Group: "traefik.io", Resource: "middlewares", Namespace: "shop", Verb: "list"}}}
	f := tFixture{refs: map[string][]k8s.TraefikRuleRefs{"shop/ui": {{Middlewares: []k8s.TraefikRefVerdict{chain}}}}}
	route := tRoute("shop", "ui", nil, nil, tRule("Host(`ui.example.com`)", nil, "secure-chain"))
	rows, _, _ := buildTraefikRoutes(f.input(route))
	if m := rows[0].Middlewares[0]; m.Exists == nil || !*m.Exists || m.MissingTarget != `Middleware "shop/gone-auth"` || !hasProblem(rows[0], "middleware_missing") {
		t.Errorf("chain = %+v, problems %v", m, rows[0].Problems)
	}
	f.denyRead = true
	rows, _, _ = buildTraefikRoutes(f.input(route))
	if m := rows[0].Middlewares[0]; m.Exists != nil || m.MissingTarget != "" || hasProblem(rows[0], "middleware_missing") {
		t.Errorf("a caller who can't read the evidence isn't told: %+v %v", m, rows[0].Problems)
	}
}

func TestBuildTraefikRoutesCantTellIsNotMissing(t *testing.T) {
	refs := map[string][]k8s.TraefikRuleRefs{"shop/ui": {{Services: []k8s.TraefikRefVerdict{{Kind: "Service", Namespace: "other", Name: "ui", Missing: boolp(true), Reads: []issuesapi.EvidenceRead{{Resource: "services", Namespace: "other", Verb: "list"}}}}}}}
	route := tRoute("shop", "ui", nil, nil, map[string]any{"match": "Host(`ui`)", "services": []any{map[string]any{"name": "ui", "namespace": "other", "port": int64(80)}}})
	for name, f := range map[string]tFixture{
		"read denied":         {refs: refs, denyRead: true},
		"namespace invisible": {refs: refs, hidden: map[string]bool{"other": true}, services: map[string]*corev1.Service{"other/ui": selService("other", "ui")}},
	} {
		rows, _, _ := buildTraefikRoutes(f.input(route))
		b := rows[0].Services[0]
		if b.Exists != nil || hasProblem(rows[0], "backend_missing") {
			t.Errorf("%s: %+v", name, rows[0])
		}
		if name == "namespace invisible" && (b.ReadyPods != nil || b.TotalPods != nil) {
			t.Errorf("%s: counts must be unknown: %+v", name, b)
		}
	}
}

func TestBuildTraefikRoutesSelectorlessService(t *testing.T) {
	f := tFixture{services: map[string]*corev1.Service{"shop/ext": {ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "ext"}}}}
	rows, _, _ := buildTraefikRoutes(f.input(tRoute("shop", "ui", nil, nil, tRule("Host(`ui`)", []string{"ext"}))))
	if b := rows[0].Services[0]; b.ReadyPods != nil || b.TotalPods != nil || hasProblem(rows[0], "backend_not_ready") {
		t.Errorf("selectorless = %+v", rows[0])
	}
}

func TestBuildTraefikRoutesTLS(t *testing.T) {
	now := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := now.Add(d); return &v }
	cases := []struct {
		name   string
		tls    map[string]any
		state  string
		notAft *time.Time
		mode   string
		want   string
	}{
		{"expiring", map[string]any{"secretName": "s"}, "read", at(72 * time.Hour), "secret", "cert_expiring"},
		{"expired", map[string]any{"secretName": "s"}, "read", at(-time.Hour), "secret", "cert_expired"},
		{"fine", map[string]any{"secretName": "s"}, "read", at(30 * 24 * time.Hour), "secret", ""},
		{"denied", map[string]any{"secretName": "s"}, "denied", nil, "secret", ""},
		{"resolver", map[string]any{"certResolver": "le"}, "", nil, "resolver", ""},
		{"default", map[string]any{}, "", nil, "default", ""},
		{"none", nil, "", nil, "none", ""},
	}
	for _, c := range cases {
		f := tFixture{cert: map[string]struct {
			state string
			at    *time.Time
		}{"shop/s": {c.state, c.notAft}}}
		rows, _, _ := buildTraefikRoutes(f.input(tRoute("shop", "ui", nil, c.tls, tRule("Host(`ui`)", nil))))
		tls := rows[0].TLS
		if tls.Mode != c.mode || (c.want != "" && !hasProblem(rows[0], c.want)) || (c.want == "" && (hasProblem(rows[0], "cert_expiring") || hasProblem(rows[0], "cert_expired"))) {
			t.Errorf("%s: tls=%+v problems=%v", c.name, tls, rows[0].Problems)
		}
		if c.name == "denied" && (tls.NotAfter != nil || tls.Certificate != "denied") {
			t.Errorf("denied must carry no notAfter: %+v", tls)
		}
		if c.name == "resolver" && tls.Resolver != "le" {
			t.Errorf("resolver = %+v", tls)
		}
	}
}

func TestBuildTraefikRoutesDuplicateHost(t *testing.T) {
	f := tFixture{}
	dup := func(epA, epB []any) []traefikRouteRow {
		rows, _, _ := buildTraefikRoutes(f.input(
			tRoute("shop", "a", epA, nil, tRule("Host(`a`)||Host(`b`)", nil)),
			tRoute("shop", "b", epB, nil, tRule("Host(`b`) || Host(`a`)", nil)),
		))
		return rows
	}
	for _, r := range dup([]any{"websecure"}, []any{"web", "websecure"}) {
		if !hasProblem(r, "duplicate_host") {
			t.Errorf("overlapping entry points: %+v", r)
		}
	}
	for _, r := range dup([]any{"web"}, []any{"websecure"}) {
		if hasProblem(r, "duplicate_host") {
			t.Errorf("disjoint entry points: %+v", r)
		}
	}
	rows, _, _ := buildTraefikRoutes(f.input(tRoute("shop", "a", nil, nil, tRule("Host(`a`)", nil), tRule("Host(`a`)", nil))))
	for _, r := range rows {
		if hasProblem(r, "duplicate_host") {
			t.Errorf("two rules of one route are not duplicates: %+v", r)
		}
	}
}

// A child IngressRoute (spec.parentRefs, Traefik 3.6 multi-layer routing)
// is matched only after its parent's rule, so it neither duplicates its
// parent's host nor listens on entry points of its own.
func TestBuildTraefikRoutesChildRoute(t *testing.T) {
	child := tRoute("shop", "child", nil, nil, tRule("Host(`a`)", nil))
	child.Object["spec"].(map[string]any)["parentRefs"] = []any{map[string]any{"name": "parent"}, map[string]any{"name": "edge", "namespace": "gw"}}
	rows, _, _ := buildTraefikRoutes(tFixture{}.input(tRoute("shop", "parent", []any{"websecure"}, nil, tRule("Host(`a`)", nil)), child))
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	for _, r := range rows {
		if hasProblem(r, "duplicate_host") {
			t.Errorf("a child route doesn't duplicate its parent: %+v", r)
		}
	}
	want := []traefikRouteRef{{Group: "traefik.io", Namespace: "shop", Name: "parent"}, {Group: "traefik.io", Namespace: "gw", Name: "edge"}}
	if got := rows[0].Parents; !slices.Equal(got, want) {
		t.Errorf("child parents = %+v, want %+v", got, want)
	}
	if rows[1].Parents != nil {
		t.Errorf("parent route has no parents: %+v", rows[1].Parents)
	}
}

func TestBuildTraefikRoutesMiddlewareUse(t *testing.T) {
	f := tFixture{}
	rule := func(mw map[string]any) map[string]any {
		return map[string]any{"match": "Host(`x`)", "middlewares": []any{mw}}
	}
	_, uses, _ := buildTraefikRoutes(f.input(
		tRoute("shop", "a", nil, nil, rule(map[string]any{"name": "redirect"})),
		tRoute("shop", "b", nil, nil, rule(map[string]any{"name": "redirect", "namespace": "shop"})),
		tRoute("edge", "c", nil, nil, rule(map[string]any{"name": "redirect", "namespace": "shop"})),
		tRoute("shop", "d", nil, nil, rule(map[string]any{"name": "redirect@file"})),
	))
	if len(uses) != 1 || uses[0].Namespace != "shop" || uses[0].Name != "redirect" || uses[0].UsedBy != 3 {
		t.Fatalf("uses = %+v", uses)
	}
}

// A Traefik that refuses cross-namespace references never applies the
// Middleware for a route in another namespace, so that route doesn't use it.
func TestBuildTraefikRoutesMiddlewareUseSkipsRefused(t *testing.T) {
	rule := map[string]any{"match": "Host(`x`)", "middlewares": []any{map[string]any{"name": "redirect", "namespace": "shop"}}}
	in := tFixture{}.input(
		tRoute("shop", "a", nil, nil, rule),
		tRoute("edge", "c", nil, nil, rule),
	)
	in.RefusesCrossNamespace = func(*unstructured.Unstructured) bool { return true }
	_, uses, _ := buildTraefikRoutes(in)
	if len(uses) != 1 || uses[0].UsedBy != 1 {
		t.Fatalf("uses = %+v", uses)
	}
}

func TestBuildTraefikRoutesTruncates(t *testing.T) {
	in := tFixture{}.input(tRoute("shop", "a", nil, nil, tRule("Host(`a`)", nil), tRule("Host(`b`)", nil), tRule("Host(`c`)", nil)))
	in.Limit = 2
	rows, _, truncated := buildTraefikRoutes(in)
	if len(rows) != 2 || !truncated {
		t.Fatalf("rows=%d truncated=%v", len(rows), truncated)
	}
}

// Only selected routes are enriched, while use counts and duplicate hosts
// still come from every route the caller can see.
func TestBuildTraefikRoutesSelectEnrichesOnlySelected(t *testing.T) {
	podLists := 0
	f := tFixture{services: map[string]*corev1.Service{"shop/ui": selService("shop", "ui")}, pods: map[string][]*corev1.Pod{"shop": {readyPod(true)}}}
	in := f.input(
		tRoute("shop", "a", nil, nil, tRule("Host(`a`)", []string{"ui"}, "auth")),
		tRoute("shop", "b", nil, nil, tRule("Host(`a`)", []string{"ui"}, "auth"), tRule("Host(`b`)", []string{"ui"}, "auth")),
		tRoute("shop", "c", nil, nil, tRule("Host(`c`)", []string{"ui"})),
	)
	pods := in.Pods
	in.Pods = func(ns string, sel labels.Selector) ([]*corev1.Pod, error) { podLists++; return pods(ns, sel) }
	in.Select = func(u *unstructured.Unstructured) bool { return u.GetName() == "b" }
	rows, uses, _ := buildTraefikRoutes(in)
	if len(rows) != 2 || rows[0].Ref.Name != "b" || rows[1].Ref.Name != "b" {
		t.Fatalf("rows = %+v", rows)
	}
	if !hasProblem(rows[0], "duplicate_host") {
		t.Errorf("duplicate with an unselected route must be marked: %+v", rows[0])
	}
	if len(uses) != 1 || uses[0].UsedBy != 2 {
		t.Errorf("usedBy counts distinct routes over all: %+v", uses)
	}
	if podLists != 1 {
		t.Errorf("pods listed %d times, want once per backend", podLists)
	}
}

func TestBuildTraefikRoutesCountsGatedOnServicesAndRefusal(t *testing.T) {
	f := tFixture{services: map[string]*corev1.Service{"shop/ui": selService("shop", "ui")}, pods: map[string][]*corev1.Pod{"shop": {readyPod(true)}}}
	route := tRoute("shop", "a", nil, nil, tRule("Host(`a`)", []string{"ui"}))
	f.denyRead = true
	rows, _, _ := buildTraefikRoutes(f.input(route))
	if b := rows[0].Services[0]; b.ReadyPods != nil {
		t.Errorf("no counts without reading Services: %+v", b)
	}
	f.denyRead = false
	f.refs = map[string][]k8s.TraefikRuleRefs{"shop/a": {{Services: []k8s.TraefikRefVerdict{{Kind: "Service", Namespace: "shop", Name: "ui", Refused: true}}}}}
	rows, _, _ = buildTraefikRoutes(f.input(route))
	if b := rows[0].Services[0]; b.ReadyPods != nil {
		t.Errorf("no counts for a backend Traefik refuses: %+v", b)
	}
}

func TestTraefikReadGateChecksTheKindInTheNamespace(t *testing.T) {
	gate := traefikReadGate(func(issuesapi.EvidenceRead) bool { return true }, func(group, resource, ns, verb string) bool {
		return resource != "services" || ns != "shop"
	})
	if gate(issuesapi.EvidenceRead{Resource: "services", Namespace: "shop", Verb: "list"}) {
		t.Error("a visible namespace must not stand in for listing Services there")
	}
	if !gate(issuesapi.EvidenceRead{Group: "traefik.io", Resource: "middlewares", Namespace: "shop", Verb: "list"}) {
		t.Error("an allowed read was refused")
	}
	denyAll := traefikReadGate(func(issuesapi.EvidenceRead) bool { return false }, func(string, string, string, string) bool { return true })
	if denyAll(issuesapi.EvidenceRead{Resource: "pods", Namespace: "shop", Verb: "list"}) {
		t.Error("the evidence gate still applies")
	}
}

func TestBuildTraefikRoutesCountsNeedPodAccess(t *testing.T) {
	f := tFixture{services: map[string]*corev1.Service{"shop/ui": selService("shop", "ui")}, pods: map[string][]*corev1.Pod{"shop": {readyPod(true)}}}
	in := f.input(tRoute("shop", "a", nil, nil, tRule("Host(`a`)", []string{"ui"})))
	in.CanRead = func(r issuesapi.EvidenceRead) bool { return r.Resource != "pods" }
	rows, _, _ := buildTraefikRoutes(in)
	if b := rows[0].Services[0]; b.ReadyPods != nil || b.TotalPods != nil {
		t.Errorf("no counts without listing pods: %+v", b)
	}
}

// Duplicates are found against routes past the cap, an empty entry-point
// list overlaps every entry point, and two rules of one route never count.
func TestMarkDuplicateHostsGroups(t *testing.T) {
	rows := []traefikRouteRow{
		{Ref: traefikRouteRef{Name: "a"}, Match: "Host(`x`)", Hosts: []string{"x"}, EntryPoints: []string{"web"}},
		{Ref: traefikRouteRef{Name: "a"}, Match: "Host(`x`)", Hosts: []string{"x"}, EntryPoints: []string{"web"}},
		{Ref: traefikRouteRef{Name: "b"}, Match: "Host(`x`)", Hosts: []string{"x"}, EntryPoints: []string{"websecure"}},
		{Ref: traefikRouteRef{Name: "c"}, Match: "Host(`y`)", Hosts: []string{"y"}, EntryPoints: []string{"WEB"}},
		{Ref: traefikRouteRef{Name: "d"}, Match: "Host(`y`)", Hosts: []string{"y"}},
		{Ref: traefikRouteRef{Name: "e"}, Match: "Host(`z`)", Hosts: []string{"z"}},
		{Ref: traefikRouteRef{Name: "e"}, Match: "Host(`z`)", Hosts: []string{"z"}},
	}
	markDuplicateHosts(rows)
	want := []bool{false, false, false, true, true, false, false}
	for i, w := range want {
		if hasProblem(rows[i], "duplicate_host") != w {
			t.Errorf("row %d (%s %v) duplicate=%v, want %v", i, rows[i].Ref.Name, rows[i].EntryPoints, !w, w)
		}
	}
	var many []*unstructured.Unstructured
	for i := 0; i < 50; i++ {
		many = append(many, tRoute("shop", fmt.Sprintf("r%02d", i), []any{"websecure"}, nil, tRule("Host(`same`)", nil)))
	}
	in := tFixture{}.input(many...)
	in.Limit = 1
	got, _, _ := buildTraefikRoutes(in)
	if len(got) != 1 || !hasProblem(got[0], "duplicate_host") {
		t.Errorf("a duplicate past the cap must still mark the returned row: %+v", got)
	}
}

// A Secret Radar can't read from its cache is loading, failed, or in a
// namespace Radar doesn't collect Secrets in, which never resolves by waiting.
func TestTraefikUnreadSecretState(t *testing.T) {
	for _, tc := range []struct {
		name string
		a    k8score.KindReadAssessment
		want string
	}{
		{"namespace informer still syncing", k8score.KindReadAssessment{Readiness: k8score.KindPending, Read: []string{}, Loading: []string{"apps"}}, "loading"},
		{"not watched", k8score.KindReadAssessment{Readiness: k8score.KindUnavailable}, "notCollected"},
		{"namespace not covered", k8score.KindReadAssessment{Readiness: k8score.KindReady, Read: []string{}, Uncovered: []string{"apps"}}, "notCollected"},
		{"load failed", k8score.KindReadAssessment{Readiness: k8score.KindPending, Read: []string{}, Failed: []string{"apps"}}, "failed"},
	} {
		if got := traefikUnreadSecretState(tc.a); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Traefik drops the router when a Service backend's port matches none of the
// Service's ports (a number against spec.ports[].port, a name against
// spec.ports[].name), so pods being ready says nothing about the route.
func TestBuildTraefikRoutesFlagsAPortTheServiceDoesNotExpose(t *testing.T) {
	svc := selService("shop", "web")
	svc.Spec.Ports = []corev1.ServicePort{{Name: "http", Port: 80}}
	f := tFixture{
		services: map[string]*corev1.Service{"shop/web": svc},
		pods:     map[string][]*corev1.Pod{"shop": {readyPod(true), readyPod(true)}},
	}
	rule := func(port any) map[string]any {
		return map[string]any{"match": "Host(`web.example.com`)", "kind": "Rule", "services": []any{map[string]any{"name": "web", "port": port}}}
	}
	for _, tc := range []struct {
		port    any
		missing bool
	}{
		{int64(8080), true},
		{int64(80), false},
		{"http", false},
		{"80", true},
		{"https", true},
	} {
		rows, _, _ := buildTraefikRoutes(f.input(tRoute("shop", "web", nil, nil, rule(tc.port))))
		b := rows[0].Services[0]
		if b.PortMissing != tc.missing || hasProblem(rows[0], "backend_port_missing") != tc.missing {
			t.Errorf("port %v: portMissing = %v, problems %v", tc.port, b.PortMissing, rows[0].Problems)
		}
	}
	external := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web"}, Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeExternalName, ExternalName: "web.example.com"}}
	f.services["shop/web"] = external
	if rows, _, _ := buildTraefikRoutes(f.input(tRoute("shop", "web", nil, nil, rule(int64(8443))))); rows[0].Services[0].PortMissing {
		t.Errorf("an ExternalName Service takes any numeric port: %+v", rows[0].Services[0])
	}
	f.denyRead = true
	f.services["shop/web"] = svc
	if rows, _, _ := buildTraefikRoutes(f.input(tRoute("shop", "web", nil, nil, rule(int64(8080))))); rows[0].Services[0].PortMissing {
		t.Errorf("a Service the caller can't list is not judged: %+v", rows[0].Services[0])
	}
	// The port needs only the Service; Pod access gates the readiness count.
	f.denyRead = false
	in := f.input(tRoute("shop", "web", nil, nil, rule(int64(8080))))
	in.CanRead = func(r issuesapi.EvidenceRead) bool { return r.Resource != "pods" }
	if rows, _, _ := buildTraefikRoutes(in); !rows[0].Services[0].PortMissing || rows[0].Services[0].ReadyPods != nil || !hasProblem(rows[0], "backend_port_missing") {
		t.Errorf("a caller without Pod access still sees the missing port, without a pod count: %+v %v", rows[0].Services[0], rows[0].Problems)
	}
	in = f.input(tRoute("shop", "web", nil, nil, rule(int64(8080))))
	in.Pods = nil
	if rows, _, _ := buildTraefikRoutes(in); !rows[0].Services[0].PortMissing || rows[0].Services[0].ReadyPods != nil {
		t.Errorf("an incomplete pod cache still checks the port: %+v", rows[0].Services[0])
	}
}

func TestTraefikGatedRefusalNeedsTraefikPods(t *testing.T) {
	traefikPods := []issuesapi.EvidenceRead{{Resource: "pods", Namespace: "traefik", Verb: "list"}}
	refusal := func(refuses bool) func(*unstructured.Unstructured) (bool, []issuesapi.EvidenceRead) {
		return func(*unstructured.Unstructured) (bool, []issuesapi.EvidenceRead) { return refuses, traefikPods }
	}
	noTraefikPods := func(r issuesapi.EvidenceRead) bool { return r.Resource != "pods" || r.Namespace != "traefik" }
	all := func(issuesapi.EvidenceRead) bool { return true }
	route := tRoute("shop", "a", nil, nil)
	if traefikGatedRefusal(refusal(true), noTraefikPods)(route) {
		t.Error("a caller who can't read Traefik's pods must not be told it refuses")
	}
	if !traefikGatedRefusal(refusal(true), all)(route) {
		t.Error("a caller who can read Traefik's pods gets the refusal")
	}
	if traefikGatedRefusal(refusal(false), all)(route) {
		t.Error("no refusal, no filtering")
	}
}

func TestBuildTraefikRoutesRefusedBackendCountedWithoutTraefikPods(t *testing.T) {
	f := tFixture{services: map[string]*corev1.Service{"shop/ui": selService("shop", "ui")}, pods: map[string][]*corev1.Pod{"shop": {readyPod(true)}}}
	route := tRoute("shop", "a", nil, nil, tRule("Host(`a`)", []string{"ui"}))
	f.refs = map[string][]k8s.TraefikRuleRefs{"shop/a": {{Services: []k8s.TraefikRefVerdict{{Kind: "Service", Namespace: "shop", Name: "ui", Refused: true,
		Reads: []issuesapi.EvidenceRead{{Resource: "pods", Namespace: "traefik", Verb: "list"}}}}}}}
	in := f.input(route)
	in.CanRead = func(r issuesapi.EvidenceRead) bool { return r.Resource != "pods" || r.Namespace != "traefik" }
	rows, _, _ := buildTraefikRoutes(in)
	if b := rows[0].Services[0]; b.ReadyPods == nil || *b.ReadyPods != 1 {
		t.Errorf("a refusal the caller can't see must not hide the count: %+v", b)
	}
}

func TestBuildTraefikRoutesGatewayRouteHost(t *testing.T) {
	f := tFixture{}
	httpRoute := func(ns, name string, hostnames ...any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "gateway.networking.k8s.io/v1", "kind": "HTTPRoute",
			"metadata": map[string]any{"namespace": ns, "name": name},
			"spec":     map[string]any{"hostnames": hostnames},
		}}
	}
	in := f.input(tRoute("shop", "web", nil, nil,
		tRule("Host(`shop.example.com`)", nil),
		tRule("Host(`api.example.com`) && PathPrefix(`/v1`)", nil),
		tRule("HostRegexp(`^.+\\.example\\.com$`)", nil),
		tRule("Host(`other.test`)", nil),
	))
	in.GatewayRoutes = []*unstructured.Unstructured{
		httpRoute("shop", "web-gw", "SHOP.example.com"),
		httpRoute("edge", "wild", "*.example.com"),
		httpRoute("edge", "no-hosts"),
	}
	rows, _, _ := buildTraefikRoutes(in)
	got := map[int][]string{}
	for _, r := range rows {
		for _, g := range r.GatewayRoutes {
			got[r.Rule] = append(got[r.Rule], g.Kind+" "+g.Namespace+"/"+g.Name+" "+g.Hostname)
		}
		if hasProblem(r, "gateway_route_host") != (len(r.GatewayRoutes) > 0) {
			t.Errorf("rule %d: problem and list disagree: %+v", r.Rule, r)
		}
	}
	want := map[int][]string{
		0: {"HTTPRoute edge/wild *.example.com", "HTTPRoute shop/web-gw shop.example.com"},
		1: {"HTTPRoute edge/wild *.example.com"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("gateway routes = %v, want %v", got, want)
	}
}

func TestMarkGatewayRouteHostsWildcards(t *testing.T) {
	route := func(name string, hostnames ...any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"kind": "HTTPRoute", "metadata": map[string]any{"namespace": "edge", "name": name}, "spec": map[string]any{"hostnames": hostnames}}}
	}
	routes := []*unstructured.Unstructured{route("wild", "*.example.com"), route("apex", "example.com"), route("other", "*.bad-example.com")}
	for _, tc := range []struct {
		match string
		want  []string
	}{
		{"Host(`a.b.example.com`)", []string{"wild *.example.com"}},
		{"Host(`example.com`)", []string{"apex example.com"}},
		{"Host(`badexample.com`)", nil},
		{"Host(`shop.example.com.`)", []string{"wild *.example.com"}},
	} {
		rows := []traefikRouteRow{{Match: tc.match}}
		markGatewayRouteHosts(rows, routes)
		var got []string
		for _, g := range rows[0].GatewayRoutes {
			got = append(got, g.Name+" "+g.Hostname)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.match, got, tc.want)
		}
	}
}
