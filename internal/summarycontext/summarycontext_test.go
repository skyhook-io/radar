// Pure-function tests for the shared summarycontext core. The
// REST/MCP-specific wiring tests (attachSummaryContextToList,
// dispatch-on-CanReadClusterScoped, the ai-handler issueIndexNamespaces
// helper) stay at their respective handler sites in internal/server
// and internal/mcp.

package summarycontext

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/policyreports"
)

// fakeIssuesProvider is a minimal issues.Provider for the BuildIssueIndex
// tests. Only the fields the index path touches are wired.
//
// DetectProblems mirrors CacheProvider.DetectProblems: empty namespaces
// returns the full set; a non-empty slice drops cluster-scoped rows
// (Namespace=="") to match the production flattenNamespacedProblems
// behavior — needed so the cluster-scoped-filter regression test can
// pin the actual bug.
type fakeIssuesProvider struct {
	problems []k8s.Detection
	dynamic  map[schema.GroupVersionResource][]*unstructured.Unstructured
	kinds    map[schema.GroupVersionResource]string
}

func (f *fakeIssuesProvider) DetectProblems(namespaces []string) []k8s.Detection {
	if len(namespaces) == 0 {
		return f.problems
	}
	allowed := map[string]bool{}
	for _, ns := range namespaces {
		allowed[ns] = true
	}
	out := make([]k8s.Detection, 0, len(f.problems))
	for _, p := range f.problems {
		if p.Namespace == "" {
			continue
		}
		if allowed[p.Namespace] {
			out = append(out, p)
		}
	}
	return out
}
func (f *fakeIssuesProvider) DetectDynamicTerminatingProblems(_ []string, _ func(string, string, string) bool) []k8s.Detection {
	return nil
}
func (f *fakeIssuesProvider) DetectCAPIProblems(_ []string) []k8s.Detection   { return nil }
func (f *fakeIssuesProvider) DetectGitOpsProblems(_ []string) []k8s.Detection { return nil }
func (f *fakeIssuesProvider) DetectMissingRefs(_ []string) []k8s.Detection    { return nil }
func (f *fakeIssuesProvider) DetectScheduling(_ []string) []k8s.Detection     { return nil }
func (f *fakeIssuesProvider) WarningEvents(_ []string, _ time.Duration) []*corev1.Event {
	return nil
}
func (f *fakeIssuesProvider) WatchedDynamic() []schema.GroupVersionResource {
	var out []schema.GroupVersionResource
	for gvr := range f.dynamic {
		out = append(out, gvr)
	}
	return out
}
func (f *fakeIssuesProvider) ListDynamicReadOnly(gvr schema.GroupVersionResource, _ string) ([]*unstructured.Unstructured, error) {
	return f.dynamic[gvr], nil
}
func (f *fakeIssuesProvider) ListDynamicAllNamespacesReadOnly(gvr schema.GroupVersionResource) ([]*unstructured.Unstructured, error) {
	return f.dynamic[gvr], nil
}
func (f *fakeIssuesProvider) KindForGVR(gvr schema.GroupVersionResource) string { return f.kinds[gvr] }
func (f *fakeIssuesProvider) KyvernoFindings() []policyreports.SubjectFindings  { return nil }
func (f *fakeIssuesProvider) KyvernoStatus() string                             { return "" }

func fmtPodName(i int) string { return fmt.Sprintf("pod-%05d", i) }

// TestIssueIndexKey_GroupAware pins that two resources sharing
// kind+namespace+name but in different API groups get independent
// counts. Without group in the key, e.g. Knative serving.knative.dev/
// Service vs corev1 ""/Service collapse onto one bucket — and either
// the CRD inherits the core Service's count or vice versa. This breaks
// the moment a user has two operators each shipping a kind named
// "Cluster" in the same namespace.
func TestIssueIndexKey_GroupAware(t *testing.T) {
	idx := &IssueIndex{counts: map[string]int{}}
	// Same kind+ns+name, different groups — must be independent buckets.
	idx.counts[issueIndexKey("", "Service", "prod", "api")] = 2
	idx.counts[issueIndexKey("serving.knative.dev", "Service", "prod", "api")] = 5

	if got := idx.Count("", "Service", "prod", "api"); got != 2 {
		t.Errorf("core Service count = %d, want 2 (Knative bucket bleeding through?)", got)
	}
	if got := idx.Count("serving.knative.dev", "Service", "prod", "api"); got != 5 {
		t.Errorf("Knative Service count = %d, want 5 (collided with core Service bucket?)", got)
	}
	// Wrong group lookup is a miss, not a fallback.
	if got := idx.Count("example.io", "Service", "prod", "api"); got != 0 {
		t.Errorf("unknown-group lookup = %d, want 0 (key should not coalesce across groups)", got)
	}
}

// TestBuildIssueIndex_GroupAware exercises the full BuildIssueIndex
// path with two CRDs that share kind+namespace+name but live in
// different API groups. Pre-fix, both rows landed under the same
// "service|prod|api" key and one inherited the other's count.
func TestBuildIssueIndex_GroupAware(t *testing.T) {
	// Inject via a fake issues.Provider rather than the cache plumbing —
	// keeps the test focused on the index-key arithmetic.
	p := &fakeIssuesProvider{
		problems: []k8s.Detection{
			{Kind: "Service", Group: "", Namespace: "prod", Name: "api", Reason: "Endpoints", Severity: "warning"},
			{Kind: "Service", Group: "serving.knative.dev", Namespace: "prod", Name: "api", Reason: "RevisionFailed", Severity: "warning"},
			{Kind: "Service", Group: "serving.knative.dev", Namespace: "prod", Name: "api", Reason: "RouteNotReady", Severity: "warning"},
		},
	}
	idx := BuildIssueIndex(p, issues.Filters{})
	// The index counts GROUPED issues (consistent with the issues tool), not flat
	// rows: the two Knative rows share subject+category and fold into one grouped
	// issue → count 1. The core Service is a distinct group → its own key (the
	// group-awareness this test pins: the two never coalesce across API groups).
	if got := idx.Count("", "Service", "prod", "api"); got != 1 {
		t.Errorf("core Service count = %d, want 1", got)
	}
	if got := idx.Count("serving.knative.dev", "Service", "prod", "api"); got != 1 {
		t.Errorf("Knative Service count = %d, want 1 (two same-category rows fold to one grouped issue)", got)
	}
}

// An issue about another subject counts on each resource it affects that the
// caller can read, as the related-issues lookup shows it there.
func TestBuildIssueIndex_CountsAffectedResources(t *testing.T) {
	p := &fakeIssuesProvider{problems: []k8s.Detection{{
		Kind: "Secret", Namespace: "shop", Name: "shop-tls", Severity: "critical", Reason: k8s.TLSCertificateExpiredReason,
		AffectedRefs: []issuesapi.Ref{
			{Group: "networking.k8s.io", Kind: "Ingress", Namespace: "shop", Name: "web"},
			{Group: "networking.k8s.io", Kind: "Ingress", Namespace: "shop", Name: "api"},
		},
	}}}
	readAll := func(issues.Ref) bool { return true }
	idx := BuildIssueIndex(p, issues.Filters{CanReadRelated: readAll})
	for _, name := range []string{"web", "api"} {
		if got := idx.Count("networking.k8s.io", "Ingress", "shop", name); got != 1 {
			t.Errorf("Ingress %s count = %d, want 1", name, got)
		}
	}
	if got := idx.Count("", "Secret", "shop", "shop-tls"); got != 1 {
		t.Errorf("Secret count = %d, want 1", got)
	}
	notAPI := func(ref issues.Ref) bool { return ref.Name != "api" }
	idx = BuildIssueIndex(p, issues.Filters{CanReadRelated: notAPI})
	if got := idx.Count("networking.k8s.io", "Ingress", "shop", "api"); got != 0 {
		t.Errorf("unreadable Ingress count = %d, want 0", got)
	}
	noSecrets := func(ref issues.Ref) bool { return ref.Kind != "Secret" }
	idx = BuildIssueIndex(p, issues.Filters{CanReadRelated: readAll, CanReadSubject: noSecrets})
	if got := idx.Count("networking.k8s.io", "Ingress", "shop", "web"); got != 0 {
		t.Errorf("Ingress count without Secret access = %d, want 0", got)
	}
	if got := BuildIssueIndex(p, issues.Filters{}).Count("networking.k8s.io", "Ingress", "shop", "web"); got != 0 {
		t.Errorf("Ingress count without an authorizer = %d, want 0", got)
	}
}

// A NetworkPolicy that isolates a Service counts on that Service too.
func TestBuildIssueIndex_CountsNetworkPolicyOnIsolatedService(t *testing.T) {
	p := &fakeIssuesProvider{problems: []k8s.Detection{{
		Kind: "NetworkPolicy", Group: "networking.k8s.io", Namespace: "shop", Name: "deny-all",
		Severity: "warning", Reason: k8s.NetworkPolicyDenyAllIngressReason,
		AffectedRefs: []issuesapi.Ref{{Kind: "Service", Namespace: "shop", Name: "recommendation"}},
	}}}
	idx := BuildIssueIndex(p, issues.Filters{CanReadRelated: func(issues.Ref) bool { return true }})
	if got := idx.Count("", "Service", "shop", "recommendation"); got != 1 {
		t.Errorf("isolated Service count = %d, want 1", got)
	}
}

// TestBuildIssueIndex_GroupedSubjectPropagation is the contract that ties the
// issues tool to resource drill-down: a Pod-evidenced issue grouped under a
// Deployment must surface on BOTH the Deployment (the grouped subject an agent
// sees in `issues` and queries via get_resource) AND the Pod (the evidence).
// Before the grouped index, the Deployment read issueCount=0 — the drill-down
// contradicted the entry point.
func TestBuildIssueIndex_GroupedSubjectPropagation(t *testing.T) {
	p := &fakeIssuesProvider{
		problems: []k8s.Detection{
			{Kind: "Pod", Namespace: "prod", Name: "web-abc-1", Reason: "CrashLoopBackOff", Severity: "critical",
				OwnerGroup: "apps", OwnerKind: "Deployment", OwnerName: "web"},
		},
	}
	idx := BuildIssueIndex(p, issues.Filters{})
	if got := idx.Count("apps", "Deployment", "prod", "web"); got != 1 {
		t.Errorf("owning Deployment count = %d, want 1 (Pod-evidenced issue must surface on the grouped subject)", got)
	}
	if got := idx.Count("", "Pod", "prod", "web-abc-1"); got != 1 {
		t.Errorf("evidence Pod count = %d, want 1", got)
	}
}

// TestBuildIssueIndex_BeyondMaxLimit pins that resources whose issues
// would fall in the tail beyond MaxLimit still get correct issueCounts.
// Pre-fix, BuildIssueIndex passed Limit:MaxLimit (1000) to Compose; on
// a cluster with >1000 issues the post-sort truncation silently zeroed
// out counts for tail resources. The fix is Limit:NoLimit — the index
// is a bucketed count, not a paginated list.
func TestBuildIssueIndex_BeyondMaxLimit(t *testing.T) {
	probs := make([]k8s.Detection, 0, issues.MaxLimit+50)
	for i := 0; i < issues.MaxLimit+50; i++ {
		probs = append(probs, k8s.Detection{
			Kind: "Pod", Namespace: "prod", Name: fmtPodName(i), Reason: "ImagePullBackOff", Severity: "warning",
		})
	}
	p := &fakeIssuesProvider{problems: probs}
	idx := BuildIssueIndex(p, issues.Filters{})
	tailName := fmtPodName(issues.MaxLimit + 25)
	if got := idx.Count("", "Pod", "prod", tailName); got != 1 {
		t.Fatalf("tail pod %s count = %d, want 1 (silent MaxLimit truncation?)", tailName, got)
	}
	if got := idx.Count("", "Pod", "prod", fmtPodName(0)); got != 1 {
		t.Errorf("head pod count = %d, want 1", got)
	}
}

// TestCanonicalSingular pins the kind normalization used to align URL
// plurals with the singular form the issue engine emits.
func TestCanonicalSingular(t *testing.T) {
	cases := map[string]string{
		"pods":        "pod",
		"Pods":        "pod",
		"Deployment":  "deployment",
		"deployments": "deployment",
		"hpa":         "horizontalpodautoscaler",
		"unknownkind": "unknownkind",
	}
	for in, want := range cases {
		if got := CanonicalSingular(in); got != want {
			t.Errorf("CanonicalSingular(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestBuildIssueIndex_ClusterScopedIssueSurfacedWhenUnfiltered pins the
// end-to-end behavior: when the builder passes nil for the namespace
// filter (cluster-scoped kind), node-level issues at namespace=""
// surface in the index and the per-resource lookup returns the correct
// count. With a namespace filter populated, those same issues are
// dropped because Compose's per-namespace problem walk never sees them.
func TestBuildIssueIndex_ClusterScopedIssueSurfacedWhenUnfiltered(t *testing.T) {
	p := &fakeIssuesProvider{
		problems: []k8s.Detection{
			// Cluster-scoped Node issue: namespace="" — the actual shape
			// k8s.DetectProblems emits for NodeNotReady / DiskPressure etc.
			{Kind: "Node", Namespace: "", Name: "worker-1", Reason: "NotReady", Severity: "critical"},
		},
	}

	// Cluster-wide compose (nil namespaces) — issue surfaces.
	idx := BuildIssueIndex(p, issues.Filters{})
	if got := idx.Count("", "Node", "", "worker-1"); got != 1 {
		t.Errorf("cluster-wide index: Node issueCount = %d, want 1 (cluster-scoped issue should appear)", got)
	}

	// Namespace-scoped compose — same issue, but ns filter to
	// ["prod","staging"] drops it because the user-namespaced perm
	// slice never matches "". This is what the pre-fix handler did for
	// Node lists.
	scopedIdx := BuildIssueIndex(p, issues.Filters{Namespaces: []string{"prod", "staging"}})
	if got := scopedIdx.Count("", "Node", "", "worker-1"); got != 0 {
		t.Errorf("namespace-scoped index: Node issueCount = %d, want 0 (namespace filter drops cluster-scoped issue)", got)
	}
}

// TestBuildIssueIndex_CRDPlural_NonZeroCount pins the fix for a Bugbot
// finding on PR #722: a CRD listed by its plural form (e.g.
// "applications" for ArgoCD Application) silently returned
// issueCount=0 because BuildIssueIndex used to push the URL kind
// through CanonicalSingular into filters.Kinds. CanonicalSingular only
// covers built-in plurals — CRD plurals fell through unchanged
// ("applications" stayed "applications"), Compose's case-insensitive
// Kind filter then failed against the singular "Application" the
// issue engine emits, and every CRD row's count was zero. We dropped
// the Kinds filter entirely: bucketing by issueIndexKey(group, kind,
// ns, name) is already correct because the lookup side runs through
// CanonicalSingular too. Per-resource lookup uses the row's singular
// Kind (Pascal "Application") so the index and the query agree.
func TestBuildIssueIndex_CRDPlural_NonZeroCount(t *testing.T) {
	p := &fakeIssuesProvider{
		problems: []k8s.Detection{
			{Kind: "Application", Group: "argoproj.io", Namespace: "argocd", Name: "storefront", Reason: "SyncFailed", Severity: "critical"},
		},
	}

	// Pre-fix simulation: the handler would have passed kindFilter="applications"
	// — the URL plural. We no longer take a kindFilter, but verify that
	// the index contains the row keyed by the canonical singular form.
	idx := BuildIssueIndex(p, issues.Filters{Namespaces: []string{"argocd"}})
	if got := idx.Count("argoproj.io", "Application", "argocd", "storefront"); got != 1 {
		t.Errorf("CRD Application count (singular kind) = %d, want 1", got)
	}
	// Also pin the URL-form lookup path: the per-row Builder is called
	// with the kind as returned by MinifyUnstructured, which for CRDs
	// is the singular ("Application"). If a caller ever pushed the
	// plural ("applications") through Count(), CanonicalSingular won't
	// normalize unknown CRD plurals — that's a separate latent issue
	// that doesn't manifest today because the row source uses the
	// singular. Document the asymmetry explicitly.
	if got := idx.Count("argoproj.io", "applications", "argocd", "storefront"); got != 0 {
		t.Errorf("CRD lookup via plural = %d, want 0 (CanonicalSingular only normalizes built-ins; row source uses singular Kind, so lookup matches via singular path)", got)
	}
}

// TestNewSearchSummaryContextBuilder_BuildsDualIndex pins the end-to-end
// shape used by /api/search and MCP search: scanNamespaces is non-nil
// (a namespace-restricted user, or a user with a `ns:` query modifier),
// so the constructor must compose TWO issue indexes — one scoped to
// those namespaces, one cluster-wide for cluster-scoped hits. Without
// the second index, the Node hit's summaryContext.issueCount returns
// 0 because every Node issue lives at namespace="" and the namespace
// filter drops them.
func TestNewSearchSummaryContextBuilder_BuildsDualIndex(t *testing.T) {
	p := &fakeIssuesProvider{
		problems: []k8s.Detection{
			{Kind: "Node", Group: "", Namespace: "", Name: "worker-1", Reason: "NotReady", Severity: "critical"},
			{Kind: "Pod", Group: "", Namespace: "prod", Name: "api-7", Reason: "ImagePullBackOff", Severity: "warning"},
		},
	}

	// Build the two indexes the search constructor would build.
	namespacedIdx := BuildIssueIndex(p, issues.Filters{Namespaces: []string{"prod"}})
	clusterIdx := BuildIssueIndex(p, issues.Filters{})

	// Sanity: pre-fix, the search handler passed namespacedIdx for
	// both; Node issueCount silently zeroed.
	if got := namespacedIdx.Count("", "Node", "", "worker-1"); got != 0 {
		t.Errorf("namespacedIdx Node count = %d, want 0 (sanity — namespace filter drops cluster-scoped issues)", got)
	}
	if got := clusterIdx.Count("", "Node", "", "worker-1"); got != 1 {
		t.Errorf("clusterIdx Node count = %d, want 1 (cluster-wide compose surfaces namespace=\"\" issues)", got)
	}
	if got := namespacedIdx.Count("", "Pod", "prod", "api-7"); got != 1 {
		t.Errorf("namespacedIdx Pod count = %d, want 1", got)
	}

	// With both indexes built, the closure dispatches per-hit by
	// scope. Replay the dispatch via the shared helper to pin the
	// end-to-end shape. Topology is nil; managedBy is nil but
	// issueCount dispatch is what we're pinning here.
	build := BuilderFromIndexes(context.Background(), namespacedIdx, clusterIdx, nil, nil)
	if sc := build(nil, nil, "", "Node", "", "worker-1"); sc == nil || sc.IssueCount != 1 {
		t.Errorf("Node hit via builder: got %+v, want IssueCount=1 (was 0 pre-fix)", sc)
	}
	if sc := build(nil, nil, "", "Pod", "prod", "api-7"); sc == nil || sc.IssueCount != 1 {
		t.Errorf("Pod hit via builder: got %+v, want IssueCount=1", sc)
	}
}

// TestBuilderFromIndexes_DispatchesByScope pins the dual-index dispatch:
// cluster-scoped hits (Node, PV, …) read the cluster-wide index (where
// namespace="" issues live), namespaced hits (Pod, Deployment, …) read
// the namespace-scoped index. Without this dispatch, a search response
// that mixes Pods and Nodes silently zeros issueCount on the Node hits
// — the namespace-scoped index drops every namespace="" issue.
//
// A wiring inversion (cluster-scoped → namespaced index) would
// re-introduce the bug, so we additionally assert no cross-bucket leak.
func TestBuilderFromIndexes_DispatchesByScope(t *testing.T) {
	// Build two distinct indexes so we can tell which one was consulted.
	namespacedIdx := &IssueIndex{counts: map[string]int{}}
	namespacedIdx.counts[issueIndexKey("", "Pod", "prod", "api-7")] = 4

	clusterIdx := &IssueIndex{counts: map[string]int{}}
	clusterIdx.counts[issueIndexKey("", "Node", "", "worker-1")] = 2

	// Topology is nil — managedBy is nil but issueCount dispatch is
	// what we're pinning here.
	build := BuilderFromIndexes(context.Background(), namespacedIdx, clusterIdx, nil, nil)

	// Cluster-scoped Node hit — must read clusterIdx.
	if sc := build(nil, nil, "", "Node", "", "worker-1"); sc == nil || sc.IssueCount != 2 {
		t.Errorf("Node hit: got %+v, want IssueCount=2 from clusterIdx", sc)
	}
	// Namespaced Pod hit — must read namespacedIdx.
	if sc := build(nil, nil, "", "Pod", "prod", "api-7"); sc == nil || sc.IssueCount != 4 {
		t.Errorf("Pod hit: got %+v, want IssueCount=4 from namespacedIdx", sc)
	}
	// A cluster-scoped hit whose name only lives in the namespaced
	// index must return 0 (no cross-bucket leak).
	if sc := build(nil, nil, "", "Node", "", "api-7"); sc != nil && sc.IssueCount != 0 {
		t.Errorf("Node hit using Pod-bucket name leaked count: %+v", sc)
	}
	// And a namespaced hit whose name only lives in the cluster index
	// likewise returns 0.
	if sc := build(nil, nil, "", "Pod", "prod", "worker-1"); sc != nil && sc.IssueCount != 0 {
		t.Errorf("Pod hit using Node-bucket name leaked count: %+v", sc)
	}
}

func TestBuildIssueIndexDoesNotCountClusterIncidentOnNamespacedRun(t *testing.T) {
	if err := k8s.InitTestResourceCache(fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team"}})); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	var objects []runtime.Object
	for _, raw := range []string{
		`{"apiVersion":"kueue.x-k8s.io/v1beta2","kind":"Workload","metadata":{"name":"waiting","namespace":"team","uid":"waiting","generation":1,"creationTimestamp":"2026-01-01T00:00:00Z"},"spec":{"queueName":"q"},"status":{"conditions":[{"type":"QuotaReserved","status":"False","reason":"Inadmissible","message":"ClusterQueue gpu is inactive","observedGeneration":1}]}}`,
		`{"apiVersion":"kueue.x-k8s.io/v1beta2","kind":"LocalQueue","metadata":{"name":"q","namespace":"team","uid":"q","generation":1,"creationTimestamp":"2026-01-01T00:00:00Z"},"spec":{"clusterQueue":"gpu"},"status":{"conditions":[{"type":"Active","status":"False","reason":"ClusterQueueIsInactive","observedGeneration":1}]}}`,
		`{"apiVersion":"kueue.x-k8s.io/v1beta2","kind":"ClusterQueue","metadata":{"name":"gpu","uid":"gpu","generation":1,"creationTimestamp":"2026-01-01T00:00:00Z"},"spec":{"stopPolicy":"None"},"status":{"conditions":[{"type":"Active","status":"False","reason":"FlavorNotFound","message":"missing flavor","observedGeneration":1}]}}`,
	} {
		obj := &unstructured.Unstructured{}
		if err := json.Unmarshal([]byte(raw), obj); err != nil {
			t.Fatal(err)
		}
		objects = append(objects, obj)
	}
	resources := []k8s.APIResource{
		{Group: "kueue.x-k8s.io", Version: "v1beta2", Kind: "Workload", Name: "workloads", Namespaced: true},
		{Group: "kueue.x-k8s.io", Version: "v1beta2", Kind: "LocalQueue", Name: "localqueues", Namespaced: true},
		{Group: "kueue.x-k8s.io", Version: "v1beta2", Kind: "ClusterQueue", Name: "clusterqueues"},
	}
	listKinds := map[schema.GroupVersionResource]string{}
	for i, res := range resources {
		res.Verbs = []string{"get", "list", "watch"}
		resources[i] = res
		listKinds[schema.GroupVersionResource{Group: res.Group, Version: res.Version, Resource: res.Name}] = res.Kind + "List"
	}
	if err := k8s.InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, objects...), resources); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	for gvr := range listKinds {
		if _, err := k8s.GetDynamicResourceCache().ListBlocking(gvr, "", 5*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	ref := issuesapi.Ref{Group: "kueue.x-k8s.io", Kind: "Workload", Namespace: "team", Name: "waiting"}
	p := issues.NewCacheProviderFor(k8s.Current())
	allow := func(issues.Ref) bool { return true }
	allowEvidence := func(issues.EvidenceRead) bool { return true }
	for _, namespaces := range [][]string{nil, {"team"}} {
		idx := BuildIssueIndex(p, issues.Filters{Namespaces: namespaces, CanReadRelated: allow, CanReadEvidence: allowEvidence})
		detail := issues.RelatedIssues(p, issues.RelatedIssueOptions{Namespaces: []string{"team"}, CanReadRelated: allow, CanReadEvidence: allowEvidence}, ref.Group, ref.Kind, ref.Namespace, ref.Name)
		if got := idx.Count(ref.Group, ref.Kind, ref.Namespace, ref.Name); got != len(detail) || got != 1 {
			t.Fatalf("namespaces=%v: summary=%d detail=%+v", namespaces, got, detail)
		}
		if len(namespaces) == 0 && idx.Count("kueue.x-k8s.io", "ClusterQueue", "", "gpu") != 1 {
			t.Fatal("cluster incident lost its own count")
		}
	}
}

// Every run of a Job series counts the series issue, as its own page shows it,
// including a run whose only row folded into the series' crash loop.
func TestBuildIssueIndex_JobSeries(t *testing.T) {
	jobA := "repo-maintain-job-1796082323462"
	jobB := "repo-maintain-job-1796082623462"
	p := &fakeIssuesProvider{problems: []k8s.Detection{
		{Kind: "Pod", Namespace: "velero", Name: jobA + "-x7k2b", Reason: "CrashLoopBackOff", Severity: "warning", OwnerKind: "Job", OwnerGroup: "batch", OwnerName: jobA},
		{Kind: "Job", Group: "batch", Namespace: "velero", Name: jobB, Reason: "BackoffLimitExceeded", Severity: "warning"},
	}}
	idx := BuildIssueIndex(p, issues.Filters{})
	for _, name := range []string{jobA, jobB, "repo-maintain-job-1796082923462"} {
		for _, kind := range []string{"Job", "jobs"} {
			if got := idx.Count("batch", kind, "velero", name); got != 1 {
				t.Errorf("%s %s count = %d, want 1", kind, name, got)
			}
		}
	}
	if got := idx.Count("batch", "Job", "velero", "repo-maintain-job"); got != 0 {
		t.Errorf("plain Job named like the series: count = %d, want 0", got)
	}
}
