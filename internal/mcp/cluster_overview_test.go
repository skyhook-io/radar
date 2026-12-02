package mcp

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
)

func overviewIssue(ns, name string, sev issuesapi.Severity, group issuesapi.CategoryGroup) issuesapi.Issue {
	return issuesapi.Issue{Namespace: ns, Name: name, Kind: "Deployment", Severity: sev, CategoryGroup: group, Reason: "R", Message: "m"}
}

// Cluster-wide, the engine's first issues can all be one category. The
// headlines name the other categories before repeating one, and still read
// criticals first.
func TestOverviewHeadlinesCoverCategoriesBeforeRepeating(t *testing.T) {
	var list []issuesapi.Issue
	for i := range 6 {
		list = append(list, overviewIssue("a", "unschedulable-"+string(rune('0'+i)), issuesapi.SeverityCritical, issuesapi.GroupScheduling))
	}
	list = append(list,
		overviewIssue("b", "storage", issuesapi.SeverityCritical, issuesapi.GroupStorage),
		overviewIssue("c", "gitops", issuesapi.SeverityWarning, issuesapi.GroupControlPlane),
	)
	s := summarizeIssues(list, nil, "")
	var names []string
	for _, h := range s.Top {
		names = append(names, h.Name)
	}
	if len(names) != overviewHeadlines || !slices.Contains(names, "storage") || !slices.Contains(names, "gitops") {
		t.Fatalf("headlines = %v, want 5 covering storage and gitops", names)
	}
	if s.Top[len(s.Top)-1].Severity != string(issuesapi.SeverityWarning) {
		t.Fatalf("criticals must lead: %v", s.Top)
	}
	if s.Total != 8 || s.Critical != 7 || s.Warning != 1 {
		t.Fatalf("counts = %d/%d/%d", s.Total, s.Critical, s.Warning)
	}
	if s.ByCategory[0].Category != issuesapi.GroupScheduling || s.ByCategory[0].Critical != 6 {
		t.Fatalf("byCategory = %+v", s.ByCategory)
	}
	if len(s.Hotspots) != 3 || s.Hotspots[0].Namespace != "a" {
		t.Fatalf("hotspots = %+v", s.Hotspots)
	}
}

// Within a category, the issue others are attributed to leads.
func TestOverviewHeadlinesPutTheRootFirstInACategory(t *testing.T) {
	symptom := overviewIssue("v", "maintenance-job", issuesapi.SeverityCritical, issuesapi.GroupStorage)
	symptom.IncidentParent = &issuesapi.IncidentParent{ID: "bsl"}
	list := []issuesapi.Issue{symptom}
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		list = append(list, overviewIssue("v", "other-"+n, issuesapi.SeverityCritical, issuesapi.GroupRuntime))
	}
	root := overviewIssue("v", "storage-location", issuesapi.SeverityCritical, issuesapi.GroupStorage)
	list = append(list, root)
	s := summarizeIssues(list, nil, "v")
	var names []string
	for _, h := range s.Top {
		names = append(names, h.Name)
	}
	rootAt, symptomAt := slices.Index(names, "storage-location"), slices.Index(names, "maintenance-job")
	if rootAt < 0 || (symptomAt >= 0 && symptomAt < rootAt) {
		t.Fatalf("headlines = %v, want the storage location ahead of the job attributed to it", names)
	}
	if len(s.Hotspots) != 0 {
		t.Fatalf("a namespace overview lists no hotspots: %+v", s.Hotspots)
	}
	if s.Next != "Call issues with namespace v for every issue with its cause, timing and recent changes." {
		t.Fatalf("next = %q", s.Next)
	}
}

func TestOverviewWithNoIssuesSaysSoWithoutAPointer(t *testing.T) {
	s := summarizeIssues(nil, nil, "")
	if s.Total != 0 || s.Next != "" || s.Top != nil {
		t.Fatalf("empty summary = %+v", s)
	}
}

// A caller who may read only team-a gets counts from team-a alone, and no
// node count it may not list: that is named as a coverage gap.
func TestOverviewCountsOnlyWhatTheCallerReads(t *testing.T) {
	seedTwoTeamCache(t)
	ctx := pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: "alice"})
	perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"team-a"}}
	perms.SetCanI("list", "", "nodes", "", false)
	perms.SetCanI("list", "", "namespaces", "", false)
	seedTestPermCache("alice", nil, perms)
	t.Cleanup(invalidateTestPermCache)
	result, _, err := handleGetClusterOverview(ctx, nil, clusterOverviewInput{})
	if err != nil {
		t.Fatal(err)
	}
	var o clusterOverview
	if err := json.Unmarshal([]byte(extractText(t, result)), &o); err != nil {
		t.Fatal(err)
	}
	if o.Counts["deployments"] != 1 || o.Counts["services"] != 1 {
		t.Fatalf("counts = %v, want team-a's one Deployment and one Service", o.Counts)
	}
	if _, has := o.Counts["namespaces"]; has || o.Nodes != nil {
		t.Fatalf("counted cluster-scoped kinds the caller can't list: counts=%v nodes=%v", o.Counts, o.Nodes)
	}
	// A narrowed overview counts no namespaces at all; the nodes it tried
	// and was refused are a gap.
	if gapCodes := overviewGapCodes(o); gapCodes["Node"] != readreason.UserForbidden {
		t.Fatalf("coverage gaps = %+v, want Node as user_forbidden", o.Coverage.Gaps)
	}
	if o.Coverage.Status != "partial" {
		t.Fatalf("coverage = %+v, want partial with unread kinds", o.Coverage)
	}
}

// Without authentication the overview covers every namespace.
func TestOverviewCoversEverythingWithoutAuth(t *testing.T) {
	seedTwoTeamCache(t)
	result, _, err := handleGetClusterOverview(t.Context(), nil, clusterOverviewInput{})
	if err != nil {
		t.Fatal(err)
	}
	var o clusterOverview
	if err := json.Unmarshal([]byte(extractText(t, result)), &o); err != nil {
		t.Fatal(err)
	}
	if o.Counts["deployments"] != 2 || o.Counts["namespaces"] != 3 {
		t.Fatalf("overview = counts %v coverage %+v", o.Counts, o.Coverage)
	}
	if o.Coverage.Status != "complete" || len(o.Coverage.NarrowedBy) != 0 {
		t.Fatalf("coverage = %+v", o.Coverage)
	}
}

func TestMCPClusterInfoFromInfo_NamesTheContext(t *testing.T) {
	cases := []struct {
		name      string
		info      k8s.ClusterInfo
		wantName  string
		wantEntry string // "" means the kubeconfigCluster key must be absent
	}{
		{"shared entry A", k8s.ClusterInfo{Context: "group/project:agent-a", Cluster: "gitlab_com"}, "group/project:agent-a", "gitlab_com"},
		{"shared entry B", k8s.ClusterInfo{Context: "group/project:agent-b", Cluster: "gitlab_com"}, "group/project:agent-b", "gitlab_com"},
		{"context equals entry", k8s.ClusterInfo{Context: "kind-dev", Cluster: "kind-dev"}, "kind-dev", "kind-dev"},
		{"no context", k8s.ClusterInfo{Cluster: "gitlab_com"}, "gitlab_com", "gitlab_com"},
		{"in-cluster", k8s.ClusterInfo{Context: "in-cluster", Cluster: "in-cluster", InCluster: true}, "in-cluster", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(mcpClusterInfoFromInfo(&tc.info))
			if err != nil {
				t.Fatal(err)
			}
			var payload map[string]any
			if err := json.Unmarshal(raw, &payload); err != nil {
				t.Fatal(err)
			}
			if payload["name"] != tc.wantName {
				t.Errorf("name = %v, want %q (%s)", payload["name"], tc.wantName, raw)
			}
			entry, has := payload["kubeconfigCluster"]
			if (tc.wantEntry == "") == has || (has && entry != tc.wantEntry) {
				t.Errorf("kubeconfigCluster = %v (present %v), want %q (%s)", entry, has, tc.wantEntry, raw)
			}
			if _, has := payload["context"]; has {
				t.Errorf("unexpected context key: %s", raw)
			}
		})
	}
}

// overviewGapCodes maps each kind a coverage gap names to the gap's code.
func overviewGapCodes(o clusterOverview) map[string]readreason.Code {
	codes := map[string]readreason.Code{}
	for _, g := range o.Coverage.Gaps {
		if g.Kinds == nil {
			continue
		}
		for _, k := range g.Kinds.Names {
			codes[k.Kind] = g.Code
		}
	}
	return codes
}

// Radar collects these kinds only in alpha. An overview of beta has no counts
// for them, only a gap saying Radar doesn't collect there; a cluster-wide one
// counts alpha and says the other namespaces weren't collected.
func TestOverviewNeverCountsAnUncollectedNamespaceAsEmpty(t *testing.T) {
	var objs []runtime.Object
	for _, ns := range []string{"alpha", "beta"} {
		objs = append(objs,
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}},
			&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: ns + "-app", Namespace: ns}},
		)
	}
	scoped := k8score.ResourceScope{Enabled: true, Namespace: "alpha"}
	if err := k8s.InitTestResourceCacheFromConfig(k8score.CacheConfig{
		Client:         fake.NewClientset(objs...),
		ResourceTypes:  map[string]bool{"namespaces": true, "pods": true, "deployments": true, "services": true},
		ResourceScopes: map[string]k8score.ResourceScope{"pods": scoped, "deployments": scoped, "services": scoped},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	deadline := time.Now().Add(5 * time.Second)
	for !k8s.GetResourceCache().AssessKindRead("deployments", []string{"alpha"}).Complete {
		if time.Now().After(deadline) {
			t.Fatal("alpha never synced")
		}
		time.Sleep(10 * time.Millisecond)
	}

	read := func(input clusterOverviewInput) clusterOverview {
		t.Helper()
		result, _, err := handleGetClusterOverview(context.Background(), nil, input)
		if err != nil {
			t.Fatal(err)
		}
		var o clusterOverview
		if err := json.Unmarshal([]byte(extractText(t, result)), &o); err != nil {
			t.Fatal(err)
		}
		return o
	}

	beta := read(clusterOverviewInput{Namespace: "beta"})
	if _, has := beta.Counts["deployments"]; has {
		t.Fatalf("counted Deployments in a namespace Radar doesn't collect: %v", beta.Counts)
	}
	if code := overviewGapCodes(beta)["Deployment"]; code != readreason.RadarNamespaceNotCollected || beta.Coverage.Status != "partial" {
		t.Fatalf("coverage = %+v, want a partial overview naming Deployments in beta as not collected", beta.Coverage)
	}

	all := read(clusterOverviewInput{})
	if all.Counts["deployments"] != 1 || overviewGapCodes(all)["Deployment"] != readreason.RadarNamespaceNotCollected || all.Coverage.Status != "partial" {
		t.Fatalf("cluster-wide overview = counts %v coverage %+v, want alpha's one Deployment as a bound, with Deployments not collected elsewhere", all.Counts, all.Coverage)
	}
}

// A caller who reads every namespace but may not list Nodes or Namespaces
// gets neither count, each named as a gap, and not the NotReady Node's issue,
// which a caller who may list Nodes does get.
func TestOverviewClusterScopedIssuesNeedListOnTheKind(t *testing.T) {
	notReady := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "worker-1"},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{
			Type: corev1.NodeReady, Status: corev1.ConditionFalse, Reason: "KubeletNotReady",
			LastTransitionTime: metav1.NewTime(time.Now().Add(-time.Hour)),
		}}},
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}}, notReady)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)

	read := func(user string, canListNodes bool) clusterOverview {
		t.Helper()
		ctx := pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: user})
		perms := &pkgauth.UserPermissions{}
		perms.SetCanI("list", "", "nodes", "", canListNodes)
		perms.SetCanI("list", "", "namespaces", "", false)
		seedTestPermCache(user, nil, perms)
		result, _, err := handleGetClusterOverview(ctx, nil, clusterOverviewInput{})
		if err != nil {
			t.Fatal(err)
		}
		var o clusterOverview
		if err := json.Unmarshal([]byte(extractText(t, result)), &o); err != nil {
			t.Fatal(err)
		}
		return o
	}
	t.Cleanup(invalidateTestPermCache)
	hasNodeIssue := func(o clusterOverview) bool {
		for _, h := range o.Issues.Top {
			if h.Kind == "Node" {
				return true
			}
		}
		return false
	}

	granted := read("admin", true)
	if !hasNodeIssue(granted) || granted.Nodes == nil {
		t.Fatalf("a caller who may list Nodes should see the NotReady Node: nodes=%v issues=%+v", granted.Nodes, granted.Issues)
	}
	denied := read("ops", false)
	if hasNodeIssue(denied) || denied.Issues.Total >= granted.Issues.Total || denied.Nodes != nil {
		t.Fatalf("a caller who may not list Nodes saw them: nodes=%v issues=%+v", denied.Nodes, denied.Issues)
	}
	if _, has := denied.Counts["namespaces"]; has {
		t.Fatalf("counted Namespaces the caller can't list: %v", denied.Counts)
	}
	codes := overviewGapCodes(denied)
	if codes["Node"] != readreason.UserForbidden || codes["Namespace"] != readreason.UserForbidden {
		t.Fatalf("coverage gaps = %+v, want Node and Namespace as user_forbidden", denied.Coverage.Gaps)
	}
}
