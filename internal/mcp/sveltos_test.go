package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/sveltos"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func TestSveltosResourceTools(t *testing.T) {
	if err := k8s.InitScopedTestResourceCache(fake.NewClientset(), map[string]k8score.ResourceScope{k8score.Namespaces: {}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	t.Cleanup(getPermCache().Invalidate)
	object := func(raw string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		if err := u.UnmarshalJSON([]byte(raw)); err != nil {
			t.Fatal(err)
		}
		return u
	}
	page := object(`{"apiVersion":"config.projectsveltos.io/v1beta1","kind":"ClusterProfile","metadata":{"uid":"one","name":"base"}}`)
	matches := []any{map[string]any{"namespace": "beta", "name": "west"}}
	for i := 0; i < 25; i++ {
		matches = append(matches, map[string]any{"namespace": "alpha", "name": fmt.Sprintf("east-%d", i)})
	}
	page.Object["status"] = map[string]any{"matchingClusters": matches}
	summary := object(`{"apiVersion":"config.projectsveltos.io/v1beta1","kind":"ClusterSummary","metadata":{"namespace":"beta","name":"result",
 "ownerReferences":[{"kind":"ClusterProfile","name":"base","uid":"one","apiVersion":"config.projectsveltos.io/v1beta1"}]},
 "spec":{"clusterName":"west","clusterType":"Sveltos","clusterNamespace":"beta"},"status":{"failureMessage":"private error"}}`)
	cluster := object(`{"apiVersion":"lib.projectsveltos.io/v1beta1","kind":"SveltosCluster","metadata":{"namespace":"beta","name":"west"},"status":{"ready":true}}`)
	cluster.SetUID("west")
	empty := cluster.DeepCopy()
	empty.SetUID("empty")
	empty.SetName("empty")
	empty.SetNamespace("alpha")
	page.SetLabels(map[string]string{"test": "base"})
	other := page.DeepCopy()
	other.SetName("other")
	other.SetUID("other")
	other.SetLabels(nil)
	previous := summary.DeepCopy()
	owners := previous.GetOwnerReferences()
	owners[0].Name, owners[0].UID = other.GetName(), other.GetUID()
	previous.SetOwnerReferences(owners)
	previous.SetName("previous")
	previous.Object["status"] = map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioned"}}}
	former := summary.DeepCopy()
	former.SetName("former")
	former.Object["spec"].(map[string]any)["clusterName"] = "former"
	profile := object(`{"apiVersion":"config.projectsveltos.io/v1beta1","kind":"Profile","metadata":{"namespace":"alpha","name":"empty","uid":"two"}}`)
	summaries := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	api := cluster.DeepCopy()
	api.SetKind("Cluster")
	api.SetAPIVersion("cluster.x-k8s.io/v1beta1")
	api.SetUID("api")
	report := summary.DeepCopy()
	report.SetName("api-result")
	report.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: page.GetAPIVersion(), Kind: "Profile", Name: "monitoring", UID: "monitoring"}})
	report.Object["spec"].(map[string]any)["clusterType"] = "Capi"
	resources := []k8s.APIResource{
		{Group: "cluster.x-k8s.io", Kind: "Cluster", Name: "clusters", Namespaced: true},
		{Group: sveltos.ConfigGroup, Kind: "ClusterProfile", Name: "clusterprofiles"},
		{Group: sveltos.ConfigGroup, Kind: "Profile", Name: "profiles", Namespaced: true},
		{Group: sveltos.ConfigGroup, Kind: "ClusterSummary", Name: "clustersummaries", Namespaced: true},
		{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Name: "sveltosclusters", Namespaced: true},
	}
	lists := map[schema.GroupVersionResource]string{}
	for i := range resources {
		lists[schema.GroupVersionResource{Group: resources[i].Group, Version: "v1beta1", Resource: resources[i].Name}] = resources[i].Kind + "List"
		resources[i].Version = "v1beta1"
		resources[i].Verbs = []string{"get", "list", "watch"}
		resources[i].IsCRD = true
	}
	page.Object["spec"] = map[string]any{"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "prod"}}, "setRefs": []any{"one"}}
	empty.SetLabels(map[string]string{"env": "prod"})
	fixtures := []runtime.Object{api, report, page, summary, cluster, empty, profile, previous, former, other}
	for i := range 11 {
		candidate := cluster.DeepCopy()
		candidate.SetNamespace("gamma")
		candidate.SetName(fmt.Sprintf("candidate-%02d", i))
		candidate.Object["status"] = map[string]any{"ready": false}
		fixtures = append(fixtures, candidate)
	}
	failed := profile.DeepCopy()
	failed.SetNamespace("gamma")
	failed.SetName("frozen")
	failed.SetUID("frozen")
	ref := map[string]any{"namespace": "gamma", "name": "candidate-10", "kind": "SveltosCluster", "apiVersion": cluster.GetAPIVersion()}
	failed.Object["status"] = map[string]any{"matchingClusters": []any{ref}, "failedClusters": []any{map[string]any{"clusterRef": ref, "failureMessage": "admission rejected: changes frozen"}}}
	fixtures = append(fixtures, failed)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, fixtures...)
	if err := k8s.InitTestDynamicResourceCache(dyn, resources); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	get := func(ctx context.Context, input getResourceInput) string {
		t.Helper()
		result, _, err := handleGetResource(ctx, nil, input)
		if err != nil {
			t.Fatal(err)
		}
		return extractText(t, result)
	}
	list := func(ctx context.Context, input listResourcesInput) string {
		t.Helper()
		result, _, err := handleListResources(ctx, nil, input)
		if err != nil {
			t.Fatal(err)
		}
		_, _, items := decodeListEnvelope(t, extractText(t, result))
		if len(items) != 1 {
			t.Fatal(items)
		}
		data, err := json.Marshal(items[0])
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	ctx := context.Background()
	input := getResourceInput{Kind: "clusterprofiles", Name: "base"}
	query := listResourcesInput{Kind: "clusterprofiles", LabelSelector: "test=base"}
	reverse := getResourceInput{Kind: "sveltosclusters", Namespace: "beta", Name: "west"}
	if got := get(ctx, reverse); !strings.Contains(got, `"unavailable":true`) || strings.Contains(got, `"counts":`) {
		t.Fatal(got)
	}
	clusters := listResourcesInput{Kind: "sveltosclusters", Namespace: "beta"}
	if got := list(ctx, clusters); !strings.Contains(got, `"profileResultsPartial":true`) {
		t.Fatal(got)
	}
	if got := list(ctx, query); !strings.Contains(got, `"clusterResults":{"Unavailable":26}`) {
		t.Fatal(got)
	}
	profiles := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "profiles"}
	if _, err := k8s.GetDynamicResourceCache().ListBlockingReadOnlyContext(ctx, profiles, "", 3*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := get(ctx, getResourceInput{Kind: "sveltosclusters", Namespace: "gamma", Name: "candidate-10"}); !strings.Contains(got, `"unavailable":true`) || !strings.Contains(got, `"counts":{"Failed":1}`) || !strings.Contains(got, "changes frozen") {
		t.Fatal(got)
	}
	if _, err := k8s.GetDynamicResourceCache().ListBlockingReadOnlyContext(ctx, summaries, "", 3*time.Second); err != nil {
		t.Fatal(err)
	}
	registrations := schema.GroupVersionResource{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}
	if _, err := k8s.GetDynamicResourceCache().ListBlockingReadOnlyContext(ctx, registrations, "", 3*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := get(ctx, getResourceInput{Kind: "clusters", Namespace: "beta", Name: "west"}); !strings.Contains(got, `"sveltos":`) || !strings.Contains(got, `"name":"api-result"`) || strings.Contains(got, `"state":""`) {
		t.Fatal(got)
	}
	const resultRef = `"clusterSummary":{"group":"config.projectsveltos.io","kind":"ClusterSummary","namespace":"beta","name":"result"}`
	limited := withRestrictedUser(t, "limited", []string{"alpha"})
	grantClusterRead(t, "limited", sveltos.ConfigGroup+"/clusterprofiles")
	if got := get(limited, input); !strings.Contains(got, `"No access":1`) || !strings.Contains(got, `"rowsOmitted":1`) || strings.Contains(got, "private error") || strings.Contains(got, "clusterSummary") {
		t.Fatal(got)
	}
	if got := list(limited, query); !strings.Contains(got, `"clusterResults":{"No access":1,"Pending":25}`) {
		t.Fatal(got)
	}
	if got := get(ctx, input); !strings.Contains(got, resultRef) || !strings.Contains(got, `"rowsOmitted":2`) || !strings.Contains(got, `"counts":{"Failed":1,"Pending":25}`) {
		t.Fatal(got)
	}
	if got := list(ctx, query); !strings.Contains(got, `"clusterResults":{"Failed":1,"Pending":25}`) {
		t.Fatal(got)
	}
	if _, err := k8s.GetDynamicResourceCache().ListBlockingReadOnlyContext(ctx, schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}, "", 3*time.Second); err != nil {
		t.Fatal(err)
	}
	for _, request := range []getResourceInput{{Kind: "profiles", Namespace: "gamma", Name: "frozen"}, {Kind: "sveltosclusters", Namespace: "gamma", Name: "candidate-10"}} {
		if got := get(ctx, request); !strings.Contains(got, `"counts":{"Failed":1}`) || !strings.Contains(got, "changes frozen") {
			t.Fatal(got)
		}
	}
	if got := list(ctx, listResourcesInput{Kind: "profiles", Namespace: "gamma"}); !strings.Contains(got, `"clusterResults":{"Failed":1}`) {
		t.Fatal(got)
	}
	denied := withRestrictedUser(t, "denied-owner", []string{"beta"})
	denyClusterRead(t, "denied-owner", sveltos.ConfigGroup+"/clusterprofiles")
	for _, tc := range []struct {
		ctx     context.Context
		allowed bool
	}{{ctx, true}, {denied, false}} {
		got := get(tc.ctx, reverse)
		if !strings.Contains(got, resultRef) || strings.Contains(got, "couldn’t check all profiles") == tc.allowed || strings.Contains(got, "rowsOmitted") {
			t.Fatal(got)
		}
	}
	got := get(ctx, input)
	if !strings.Contains(got, `"notMatching":[`) || !strings.Contains(got, `"matchNotes":[`) || !strings.Contains(got, `"notMatchingOmitted":3`) ||
		strings.Count(got, `"target":`) != 35 || !strings.Contains(got, `"name":"empty"`) || strings.Contains(got, "candidate-09") {
		t.Fatal(got)
	}
	if got := get(ctx, getResourceInput{Kind: "sveltosclusters", Namespace: "alpha", Name: "empty"}); !strings.Contains(got, `"counts":{}`) || strings.Contains(got, `"unavailable":true`) {
		t.Fatal(got)
	}
	if got := get(ctx, getResourceInput{Kind: "clustersummaries", Namespace: "beta", Name: "result"}); !strings.Contains(got, "private error") || strings.Contains(got, `"sveltos":`) {
		t.Fatal(got)
	}
	if got := list(ctx, clusters); !strings.Contains(got, `"profileResults":{"Delivered":1,"Failed":1}`) || strings.Contains(got, "profileResultsPartial") {
		t.Fatal(got)
	}
	if got := list(denied, clusters); !strings.Contains(got, `"profileResults":{"Delivered earlier":1,"Failed":1}`) || !strings.Contains(got, `"profileResultsPartial":true`) {
		t.Fatal(got)
	}
	clusters.Namespace = "alpha"
	if got := list(ctx, clusters); !strings.Contains(got, `"profileResults":{}`) || strings.Contains(got, "profileResultsPartial") {
		t.Fatal(got)
	}
	if got := list(ctx, listResourcesInput{Kind: "clusters", Group: "cluster.x-k8s.io", Namespace: "beta"}); !strings.Contains(got, `"profileResults":{"Failed":1}`) {
		t.Fatal(got)
	}
	restricted := withRestrictedUser(t, "restricted-empty", []string{"alpha"})
	denyClusterRead(t, "restricted-empty", sveltos.ConfigGroup+"/clusterprofiles")
	if got := list(restricted, clusters); !strings.Contains(got, `"profileResultsPartial":true`) {
		t.Fatal(got)
	}
	t.Run("namespace list failed", func(t *testing.T) {
		client, err := kubernetes.NewForConfig(&rest.Config{
			Host: "https://discovery.invalid",
			Transport: execRoundTripper(func(*http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("namespace discovery unavailable")
			}),
		})
		if err != nil {
			t.Fatal(err)
		}
		previous := k8s.SetTestClient(client)
		t.Cleanup(func() { k8s.SetTestClient(previous) })
		stubSubjectCanI(t, func(_ context.Context, _ kubernetes.Interface, _ string, _ []string, _, group, resource, verb string) (bool, error) {
			return group == sveltos.ConfigGroup && resource == "clusterprofiles" && verb == "get", nil
		})
		got := get(userContext("unchecked"), input)
		if !strings.Contains(got, `"counts":{"Unavailable":26}`) || strings.Contains(got, "clusterSummary") || strings.Contains(got, "private error") {
			t.Fatal(got)
		}
	})
	k8s.ForceNamespaceScope = true
	k8s.SetFallbackNamespace("alpha")
	t.Cleanup(func() { k8s.ForceNamespaceScope = false; k8s.SetFallbackNamespace("") })
	if got := list(ctx, query); !strings.Contains(got, `"clusterResults":{"Pending":25,"Unavailable":1}`) {
		t.Fatal(got)
	}
	both := withRestrictedUser(t, "both", []string{"alpha", "beta"})
	grantClusterRead(t, "both", sveltos.ConfigGroup+"/clusterprofiles")
	if got := list(both, query); !strings.Contains(got, `"clusterResults":{"No access":1,"Pending":25}`) {
		t.Fatal(got)
	}
	if got := list(ctx, listResourcesInput{Kind: "profiles", Namespace: "alpha"}); !strings.Contains(got, `"clusterResults":{}`) {
		t.Fatal(got)
	}
	input.Context, query.Context = "none", "none"
	if strings.Contains(get(ctx, input), "resourceContext") || strings.Contains(list(ctx, query), "clusterResults") {
		t.Fatal("context=none enriched the response")
	}
}

func TestSveltosDryRunPrioritizesDeletes(t *testing.T) {
	page := &unstructured.Unstructured{}
	page.SetKind("ClusterProfile")
	page.SetName("db")
	page.SetUID("db")
	page.Object["spec"] = map[string]any{"syncMode": "DryRun"}
	results := &sveltos.Results{}
	var reports []*unstructured.Unstructured
	for i := range 30 {
		name := fmt.Sprintf("edge-%02d", i)
		action := "Conflict"
		if i == 29 {
			action = "Delete"
		}
		results.Rows = append(results.Rows, sveltos.Result{Target: resourceid.Ref{Namespace: "ns", Kind: "SveltosCluster", Name: name}, State: "Pending"})
		report := &unstructured.Unstructured{}
		report.SetName("db--sveltos--" + name)
		report.SetNamespace("ns")
		report.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: sveltos.ConfigGroup + "/v1beta1", Kind: "ClusterProfile", Name: "db", UID: "db"}})
		report.SetLabels(map[string]string{"projectsveltos.io/cluster-type": "Sveltos"})
		report.Object["spec"] = map[string]any{"clusterName": name, "clusterNamespace": "ns"}
		report.Object["status"] = map[string]any{"releaseReports": []any{map[string]any{"action": action, "chartName": name}}}
		reports = append(reports, report)
	}
	results.AddPlans(page, nil, func(string) ([]*unstructured.Unstructured, string) { return reports, "" }, nil)
	answer := sveltosDelivery{Results: results}
	answer.limit()
	top := answer.Rows[0]
	if answer.RowsOmitted != 5 || top.Target.Name != "edge-29" || answer.Plans[top.Preview.Plan].Releases["Delete"] != 1 {
		t.Fatalf("first result: %+v", top)
	}
}

func TestDryRunContextLimit(t *testing.T) {
	results := &sveltos.Results{Plans: map[string]sveltos.Plan{}, PartialSummaries: true}
	for i := range 40 {
		key := fmt.Sprint(i)
		results.Rows = append(results.Rows, sveltos.Result{Preview: &sveltos.Preview{Plan: key}})
		results.Plans[key] = sveltos.Plan{Counts: map[string]int{"Delete": 1}, Objects: []sveltos.PlanObject{{Name: "private"}}}
	}
	answer := sveltosDelivery{Results: results}
	answer.limit()
	body, err := json.Marshal(answer)
	if err != nil || len(answer.Plans) != 25 || !strings.Contains(string(body), `"partialSummaries":true`) || answer.RowsOmitted != 15 || strings.Contains(string(body), "private") || strings.Contains(string(body), `"25":`) {
		t.Fatal(err, string(body))
	}
}
