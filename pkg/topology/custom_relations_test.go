package topology

import (
	"fmt"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/relations/custom"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

var internalAppGVR = schema.GroupVersionResource{Group: "platform.acme.io", Version: "v1", Resource: "internalapps"}

func customTestFamilies(t *testing.T) []*relations.Family {
	t.Helper()
	set, err := custom.Compile([]byte(`
version: 1
rules:
- name: backing-service
  source: {group: platform.acme.io, kind: InternalApp}
  label: backend
  ref: {path: .spec.serviceName, target: {group: "", kind: Service}}
- name: dependencies
  source: {group: platform.acme.io, kind: InternalApp}
  ref: {path: ".spec.dependencies[*]", crossNamespace: true, target: {group: "", kind: Service}}
`))
	if err != nil {
		t.Fatal(err)
	}
	return set.Families()
}

func customTestApp(name, namespace string, spec map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "platform.acme.io/v1", "kind": "InternalApp",
		"metadata": map[string]any{"name": name, "namespace": namespace},
		"spec":     spec,
	}}
}

func customTestDynamic(apps ...*unstructured.Unstructured) *genericIdentityDynamic {
	return &genericIdentityDynamic{
		watched:   []schema.GroupVersionResource{internalAppGVR},
		kinds:     map[schema.GroupVersionResource]string{internalAppGVR: "InternalApp"},
		resources: map[schema.GroupVersionResource][]*unstructured.Unstructured{internalAppGVR: apps},
		listCalls: map[schema.GroupVersionResource]int{},
	}
}

func serviceNode(namespace, name string) Node {
	return Node{ID: "service/" + namespace + "/" + name, Kind: KindService, Name: name, Data: map[string]any{"namespace": namespace}}
}

func TestCustomRelationEdgesDrawSourceAndEdges(t *testing.T) {
	b := &Builder{dynamic: customTestDynamic(
		customTestApp("checkout", "shop", map[string]any{"serviceName": "checkout-svc", "dependencies": []any{map[string]any{"name": "redis", "namespace": "cache"}}}),
		customTestApp("orphan", "shop", map[string]any{"serviceName": "not-drawn"}),
	)}
	nodes := []Node{serviceNode("shop", "checkout-svc"), serviceNode("cache", "redis")}
	builtin := Edge{ID: "x-to-y", Source: "x", Target: "y", Type: EdgeManages}
	nodes, edges := b.addCustomRelationEdges(nodes, []Edge{builtin}, BuildOptions{IncludeGenericCRDs: true}, customTestFamilies(t))

	if len(nodes) != 3 {
		t.Fatalf("want the two Services plus checkout (orphan names nothing drawn), got %d nodes: %+v", len(nodes), nodes)
	}
	app := nodes[2]
	if app.Kind != "InternalApp" || app.Name != "checkout" || app.Data[customRelationOnlyKey] != true {
		t.Fatalf("materialized node: %+v", app)
	}
	var ids []string
	for _, e := range edges[1:] {
		if e.Type != EdgeReferences || e.Source != app.ID {
			t.Errorf("edge %+v: want references from %s", e, app.ID)
		}
		ids = append(ids, e.ID)
	}
	want := []string{
		app.ID + "-to-service/shop/checkout-svc-custom-backing-service",
		app.ID + "-to-service/cache/redis-custom-dependencies",
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("edge IDs %q, want %q", ids, want)
	}
	if edges[0] != builtin {
		t.Fatal("built-in edges must be kept as they were")
	}
}

func TestCustomRelationEdgesRespectGenericCRDToggle(t *testing.T) {
	b := &Builder{dynamic: customTestDynamic(customTestApp("checkout", "shop", map[string]any{"serviceName": "checkout-svc"}))}
	nodes, edges := b.addCustomRelationEdges([]Node{serviceNode("shop", "checkout-svc")}, nil, BuildOptions{}, customTestFamilies(t))
	if len(nodes) != 1 || len(edges) != 0 {
		t.Fatalf("with generic CRDs off, no CRD node is added: %d nodes, %d edges", len(nodes), len(edges))
	}
}

func TestStripDropsCustomOnlyNodesCutOffFromTheGraph(t *testing.T) {
	topo := &Topology{
		Nodes: []Node{
			serviceNode("cache", "redis"),
			serviceNode("shop", "web"),
			{ID: "a", Name: "a", Data: map[string]any{customRelationOnlyKey: true}},
			{ID: "b", Name: "b", Data: map[string]any{customRelationOnlyKey: true}},
			{ID: "c", Name: "c", Data: map[string]any{customRelationOnlyKey: true}},
		},
		Edges: []Edge{
			{ID: "1", Source: "a", Target: "service/cache/redis"},
			{ID: "2", Source: "b", Target: "a"},
			{ID: "3", Source: "c", Target: "service/shop/web"},
		},
	}
	// The viewer can't see redis: a existed only for it, and b only links to
	// a, so both go; c still links to a Service the viewer sees.
	topo.StripNodeIDs(map[string]bool{"service/cache/redis": true})
	var kept []string
	for _, n := range topo.Nodes {
		kept = append(kept, n.ID)
	}
	if !slices.Equal(kept, []string{"service/shop/web", "c"}) {
		t.Fatalf("kept %q", kept)
	}
	if len(topo.Edges) != 1 || topo.Edges[0].ID != "3" {
		t.Fatalf("edges %+v", topo.Edges)
	}
}

// useCustomFamilies installs families for one test.
func useCustomFamilies(t *testing.T, families []*relations.Family) {
	t.Helper()
	relations.SetCustomFamilies(families)
	t.Cleanup(func() { relations.SetCustomFamilies(nil) })
}

// Related Resources answers a custom rule in both directions, through the
// same registry as built-in families.
func TestRelatedResourcesAnswerCustomRules(t *testing.T) {
	useCustomFamilies(t, customTestFamilies(t))
	app := customTestApp("checkout", "shop", map[string]any{"serviceName": "checkout-svc"})
	svc := projectionObject(&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "checkout-svc"}}, "", "Service")
	s := newProjectionSession(t, app, svc)
	access := ownership.Unrestricted()
	appRef, svcRef := projectionRef(app), projectionRef(svc)

	rel, _ := RelationsAnswerWithExtras(s, access, access, ownership.NewView(s, access), appRef, app, nil, nil)
	if !slices.ContainsFunc(rel.References, func(r ResourceRef) bool {
		return r.Kind == "Service" && r.Name == "checkout-svc" && r.Label == "backend"
	}) {
		t.Fatalf("app references = %+v, want the Service", rel.References)
	}
	if len(rel.Dependencies) > 0 {
		t.Fatalf("a rule's link is a reference, not a dependency: %+v", rel.Dependencies)
	}
	rel, _ = RelationsAnswerWithExtras(s, access, access, ownership.NewView(s, access), svcRef, svc, nil, nil)
	if !slices.ContainsFunc(rel.Referrers, func(r ResourceRef) bool {
		return r.Kind == "InternalApp" && r.Name == "checkout" && r.Label == "backend"
	}) {
		t.Fatalf("service referrers = %+v, want the InternalApp", rel.Referrers)
	}
	if len(rel.Dependents) > 0 {
		t.Fatalf("a rule's link is a reference, not a dependency: %+v", rel.Dependents)
	}
}

// A rule's declared fields are the ones the relationship graph fills, for a
// CRD naming another CRD and a CRD naming a Service.
func TestCustomRulesProjectTheirDeclaredFields(t *testing.T) {
	set, err := custom.Compile([]byte(`
version: 1
rules:
- name: r
  source: {group: platform.acme.io, kind: InternalApp}
  ref:
    path: .spec.target
    targets: [{group: platform.acme.io, kind: WorkerPool}, {group: "", kind: Service}]
`))
	if err != nil {
		t.Fatal(err)
	}
	f := set.Families()[0]
	hits := make([]bool, len(f.Projection.Rules))
	for _, target := range f.Targets {
		checkDispositionPair(t, f.Name, f.Projection, f.Sources[0].Kind, target, hits, func(s, d resourceid.Ref) (relationEdge, bool) { return edgeFor(f, s, d) })
	}
}

// A cluster-scoped source already drawn is linked while a namespace filter
// is active: the filter narrows namespaced objects only.
func TestCustomRelationEdgesFromClusterScopedSourceUnderNamespaceFilter(t *testing.T) {
	poolGVR := schema.GroupVersionResource{Group: "platform.acme.io", Version: "v1", Resource: "clusterpools"}
	pool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "platform.acme.io/v1", "kind": "ClusterPool",
		"metadata": map[string]any{"name": "pool"},
		"spec":     map[string]any{"service": map[string]any{"name": "web", "namespace": "shop"}},
	}}
	dyn := &genericIdentityDynamic{
		watched:   []schema.GroupVersionResource{poolGVR},
		kinds:     map[schema.GroupVersionResource]string{poolGVR: "ClusterPool"},
		resources: map[schema.GroupVersionResource][]*unstructured.Unstructured{poolGVR: {pool}},
		listCalls: map[schema.GroupVersionResource]int{},
	}
	set, err := custom.Compile([]byte(`
version: 1
rules:
- name: pool-service
  source: {group: platform.acme.io, kind: ClusterPool}
  ref: {path: .spec.service, crossNamespace: true, target: {group: "", kind: Service}}
`))
	if err != nil {
		t.Fatal(err)
	}
	poolNode := Node{ID: "clusterpool/pool", Kind: "ClusterPool", Name: "pool", Data: map[string]any{"apiVersion": "platform.acme.io/v1"}}
	b := &Builder{dynamic: dyn}
	_, edges := b.addCustomRelationEdges([]Node{poolNode, serviceNode("shop", "web")}, nil, BuildOptions{Namespaces: []string{"shop"}, IncludeGenericCRDs: true}, set.Families())
	if len(edges) != 1 || edges[0].Source != "clusterpool/pool" || edges[0].Target != "service/shop/web" {
		t.Fatalf("edges %+v", edges)
	}
}

// A rule over a kind whose objects need access to the kind itself, beyond
// the namespace, never draws them: a MetalLB BGPPeer can hold a password.
func TestCustomRelationEdgesNeverDrawExactAccessKinds(t *testing.T) {
	bgpGVR := schema.GroupVersionResource{Group: "metallb.io", Version: "v1beta2", Resource: "bgppeers"}
	peer := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "metallb.io/v1beta2", "kind": "BGPPeer",
		"metadata": map[string]any{"name": "peer", "namespace": "metallb-system"},
		"spec":     map[string]any{"svc": "edge"},
	}}
	set, err := custom.Compile([]byte(`
version: 1
rules:
- name: peer-service
  source: {group: metallb.io, kind: BGPPeer}
  ref: {path: .spec.svc, target: {group: "", kind: Service}}
`))
	if err != nil {
		t.Fatal(err)
	}
	b := &Builder{dynamic: &genericIdentityDynamic{
		watched:   []schema.GroupVersionResource{bgpGVR},
		kinds:     map[schema.GroupVersionResource]string{bgpGVR: "BGPPeer"},
		resources: map[schema.GroupVersionResource][]*unstructured.Unstructured{bgpGVR: {peer}},
		listCalls: map[schema.GroupVersionResource]int{},
	}}
	nodes, edges := b.addCustomRelationEdges([]Node{serviceNode("metallb-system", "edge")}, nil, BuildOptions{IncludeGenericCRDs: true}, set.Families())
	if len(nodes) != 1 || len(edges) != 0 {
		t.Fatalf("a BGPPeer was drawn: %d nodes, %d edges", len(nodes), len(edges))
	}
}

// Past the per-kind cap, the same objects are drawn on every rebuild.
func TestCustomRelationNodeCapIsStable(t *testing.T) {
	var apps []*unstructured.Unstructured
	for i := maxCustomNodesPerKind + 10; i > 0; i-- {
		apps = append(apps, customTestApp(fmt.Sprintf("app-%03d", i), "shop", map[string]any{"serviceName": "svc"}))
	}
	drawnNames := func() []string {
		b := &Builder{dynamic: customTestDynamic(apps...)}
		nodes, _ := b.addCustomRelationEdges([]Node{serviceNode("shop", "svc")}, nil, BuildOptions{IncludeGenericCRDs: true}, customTestFamilies(t))
		var names []string
		for _, n := range nodes[1:] {
			names = append(names, n.Name)
		}
		return names
	}
	first := drawnNames()
	if len(first) != maxCustomNodesPerKind || first[0] != "app-001" {
		t.Fatalf("drew %d, first %q", len(first), first[0])
	}
	slices.Reverse(apps)
	if again := drawnNames(); !slices.Equal(first, again) {
		t.Fatal("a different list order drew different objects")
	}
}

// A rule's link never names an object the caller may not read: a referrer
// of a denied kind is left out, and a denied target the subject's own spec
// names is marked denied rather than shown as readable.
func TestRuleReferencesRespectAccess(t *testing.T) {
	useCustomFamilies(t, customTestFamilies(t))
	app := customTestApp("checkout", "shop", map[string]any{"serviceName": "checkout-svc"})
	svc := projectionObject(&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "checkout-svc"}}, "", "Service")
	s := newProjectionSession(t, app, svc)

	rel := projectionAnswer(t, s, svc, projectionAccess{denied: []string{"InternalApp"}}, projectionAccess{denied: []string{"InternalApp"}})
	if rel != nil && len(rel.Referrers) > 0 {
		t.Fatalf("a referrer of a denied kind leaked: %+v", rel.Referrers)
	}
	rel = projectionAnswer(t, s, app, projectionAccess{denied: []string{"Service"}}, projectionAccess{denied: []string{"Service"}})
	if rel != nil {
		for _, r := range rel.References {
			if r.Kind == "Service" && r.State != ResourceStateDenied {
				t.Fatalf("a denied target is shown as readable: %+v", r)
			}
		}
	}
}

// The default neighborhood an agent reads follows a rule's link both ways.
func TestWalkNeighborhoodFollowsRuleReferences(t *testing.T) {
	useCustomFamilies(t, customTestFamilies(t))
	app := customTestApp("checkout", "shop", map[string]any{"serviceName": "checkout-svc"})
	svc := projectionObject(&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "checkout-svc"}}, "", "Service")
	s := newProjectionSession(t, app, svc)
	has := func(sub *Subgraph, name string) bool {
		return slices.ContainsFunc(sub.Nodes, func(n Node) bool { return n.Name == name })
	}
	if sub := walkTestNeighborhood(t, s, app, NeighborhoodOptions{}); !has(sub, "checkout-svc") {
		t.Fatalf("from the app, the Service is missing: %+v", sub.Nodes)
	}
	if sub := walkTestNeighborhood(t, s, svc, NeighborhoodOptions{}); !has(sub, "checkout") {
		t.Fatalf("from the Service, the app is missing: %+v", sub.Nodes)
	}
}

// Two rules linking the same pair keep both meanings: the object is listed
// once, with both labels.
func TestRuleReferencesKeepEveryLabelForOnePair(t *testing.T) {
	set, err := custom.Compile([]byte(`
version: 1
rules:
- name: primary
  source: {group: platform.acme.io, kind: InternalApp}
  label: primary
  ref: {path: .spec.primary, target: {group: "", kind: Service}}
- name: fallback
  source: {group: platform.acme.io, kind: InternalApp}
  label: fallback
  ref: {path: .spec.fallback, target: {group: "", kind: Service}}
`))
	if err != nil {
		t.Fatal(err)
	}
	useCustomFamilies(t, set.Families())
	app := customTestApp("checkout", "shop", map[string]any{"primary": "checkout-svc", "fallback": "checkout-svc"})
	svc := projectionObject(&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "checkout-svc"}}, "", "Service")
	s := newProjectionSession(t, app, svc)
	access := ownership.Unrestricted()
	rel, _ := RelationsAnswerWithExtras(s, access, access, ownership.NewView(s, access), projectionRef(app), app, nil, nil)
	if len(rel.References) != 1 || rel.References[0].Label != "fallback, primary" {
		t.Fatalf("app references = %+v, want the Service once with both labels", rel.References)
	}
	rel, _ = RelationsAnswerWithExtras(s, access, access, ownership.NewView(s, access), projectionRef(svc), svc, nil, nil)
	if len(rel.Referrers) != 1 || rel.Referrers[0].Label != "fallback, primary" {
		t.Fatalf("service referrers = %+v, want the app once with both labels", rel.Referrers)
	}
}

// A label never makes two different targets' edges look alike.
func TestRuleReferenceLabelsNeverMergeDifferentTargets(t *testing.T) {
	set, err := custom.Compile([]byte(`
version: 1
rules:
- name: a
  source: {group: platform.acme.io, kind: InternalApp}
  label: backup-blue
  ref: {path: .spec.a, target: {group: "", kind: Service}}
- name: b
  source: {group: platform.acme.io, kind: InternalApp}
  label: blue
  ref: {path: .spec.b, target: {group: "", kind: Service}}
`))
	if err != nil {
		t.Fatal(err)
	}
	useCustomFamilies(t, set.Families())
	app := customTestApp("checkout", "shop", map[string]any{"a": "api", "b": "api-backup"})
	api := projectionObject(&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "api"}}, "", "Service")
	backup := projectionObject(&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "api-backup"}}, "", "Service")
	s := newProjectionSession(t, app, api, backup)
	access := ownership.Unrestricted()
	rel, _ := RelationsAnswerWithExtras(s, access, access, ownership.NewView(s, access), projectionRef(app), app, nil, nil)
	if len(rel.References) != 2 {
		t.Fatalf("app references = %+v, want both Services", rel.References)
	}
}
