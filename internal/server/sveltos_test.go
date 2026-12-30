package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/sveltos"
	"github.com/skyhook-io/radar/pkg/topology"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

func TestSingleResourceSveltosFacts(t *testing.T) {
	for _, tc := range []struct {
		kind, group string
		want        bool
	}{
		{"ClusterSummary", "config.projectsveltos.io", true},
		{"Profile", "config.projectsveltos.io", true},
		{"Profile", "other.config.projectsveltos.io", false},
		{"ClusterReport", "openreports.io", false},
		{"Cluster", "postgresql.cnpg.io", false},
		{"Cluster", "cluster.x-k8s.io", false},
		{"ClusterSet", "lib.projectsveltos.io", true},
		{"Classifier", "lib.projectsveltos.io", true},
		{"ManagementClusterClassifier", "lib.projectsveltos.io", true},
		{"Classifier", "wrong.lib.projectsveltos.io", false},
		{"SveltosCluster", "lib.projectsveltos.io", true},
	} {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": tc.group + "/v1beta1", "kind": tc.kind}}
		data, err := json.Marshal((&Server{}).resourceReadResponseFor(httptest.NewRequest("GET", "/", nil), topology.ResourceWithRelationships{Resource: u}))
		if err != nil {
			t.Fatal(err)
		}
		var response map[string]any
		if err := json.Unmarshal(data, &response); err != nil {
			t.Fatal(err)
		}
		if _, ok := response["sveltos"]; ok != tc.want {
			t.Errorf("%s: %s", tc.kind, data)
		}
	}
}

func TestSveltosClassifierList(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(testNamespaces("alpha", "beta")...))
	registrations := schema.GroupVersionResource{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}
	classifiers := registrations
	classifiers.Resource = "classifiers"
	classifier := &unstructured.Unstructured{}
	classifier.SetAPIVersion(sveltos.ClusterGroup + "/" + registrations.Version)
	classifier.SetKind("Classifier")
	classifier.SetName("second")
	classifier.SetUID("second-id")
	classifier.Object["spec"] = map[string]any{"classifierLabels": []any{map[string]any{"key": "tier", "value": "blue"}}}
	reports := registrations
	reports.Resource = "classifierreports"
	objects := []runtime.Object{classifier}
	for _, ns := range []string{"alpha", "alpha", "beta"} {
		target := &unstructured.Unstructured{}
		target.SetAPIVersion(classifier.GetAPIVersion())
		target.SetKind("SveltosCluster")
		target.SetNamespace(ns)
		target.SetName(fmt.Sprintf("edge-%d", len(objects)))
		report := &unstructured.Unstructured{}
		report.SetAPIVersion(target.GetAPIVersion())
		report.SetKind("ClassifierReport")
		report.SetName(target.GetName())
		report.SetNamespace(target.GetNamespace())
		report.Object["spec"] = map[string]any{"classifierName": "second", "clusterType": "Sveltos", "clusterName": target.GetName(), "clusterNamespace": target.GetNamespace(), "match": true}
		report.Object["status"] = map[string]any{
			"deploymentStatus": "Provisioned",
			"unmanagedLabels":  []any{map[string]any{"key": "tier", "failureMessage": "classifier first currently manages this label"}},
		}
		objects = append(objects, target, report)
	}

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		classifiers: "ClassifierList", registrations: "SveltosClusterList", reports: "ClassifierReportList",
	}, objects...)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: classifiers.Group, Version: classifiers.Version, Name: classifiers.Resource, Kind: "Classifier", IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: reports.Group, Version: reports.Version, Name: reports.Resource, Kind: "ClassifierReport", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: registrations.Group, Version: registrations.Version, Name: registrations.Resource, Kind: "SveltosCluster", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	for _, resource := range []schema.GroupVersionResource{registrations, classifiers} {
		if _, err := k8s.GetDynamicResourceCache().ListBlockingReadOnlyContext(t.Context(), resource, "", 3*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	s := newAuthServer(auth.Config{Mode: "proxy"})
	router := chi.NewRouter()
	router.Get("/api/resources/{kind}", s.handleListResources)
	for _, tc := range []struct {
		user       string
		namespaces []string
		count      int
	}{
		{"full", nil, 3}, {"limited", []string{"alpha"}, 2},
	} {
		perms := &auth.UserPermissions{AllowedNamespaces: tc.namespaces}
		perms.SetCanI("list", sveltos.ClusterGroup, "classifiers", "", true)
		s.seedUserPerms(tc.user, nil, perms)
		r := requestWithUser(http.MethodGet, "/api/resources/classifiers?group="+sveltos.ClusterGroup, &auth.User{Username: tc.user})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, r)
		var envelope struct {
			Counts map[string]sveltos.ClassifierCounts `json:"sveltosClassifications"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil || envelope.Counts["second-id"] != (sveltos.ClassifierCounts{Matched: tc.count, Problems: tc.count, Incomplete: tc.namespaces != nil}) {
			t.Fatalf("classifier list: %v %s", err, rec.Body.String())
		}
	}
}

func TestSveltosNamespaceAccess(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(testNamespaces("alpha", "beta")...))
	gvr := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	hidden := &unstructured.Unstructured{}
	if err := hidden.UnmarshalJSON([]byte(`{"kind":"ClusterSummary","apiVersion":"config.projectsveltos.io/v1beta1","metadata":{"namespace":"beta","name":"hidden",
 "ownerReferences":[{"kind":"ClusterProfile","name":"base","apiVersion":"config.projectsveltos.io/v1beta1","uid":"parent"}]},
 "spec":{"clusterNamespace":"beta","clusterName":"b","clusterType":"Sveltos"},"status":{"failureMessage":"private error","pendingFeatures":[{"featureID":"Resources","reason":"EvaluationFailed","message":"private error"}]}}`)); err != nil {
		t.Fatal(err)
	}
	owners := gvr
	owners.Resource = "clusterprofiles"
	owner := &unstructured.Unstructured{}
	if err := owner.UnmarshalJSON([]byte(`{"apiVersion":"config.projectsveltos.io/v1beta1","kind":"ClusterProfile","metadata":{"name":"base","uid":"parent"},"spec":{"maxUpdate":1},"status":{"matchingClusters":[{"namespace":"beta","name":"c"},{"namespace":"alpha","name":"new"}],"updatingClusters":{"hash":"private"}}}`)); err != nil {
		t.Fatal(err)
	}
	success := hidden.DeepCopy()
	success.SetName("recorded")
	success.Object["spec"] = map[string]any{"clusterNamespace": "beta", "clusterName": "c", "clusterType": "Sveltos"}
	success.Object["status"] = map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioned"}}}
	preview := success.DeepCopy()
	preview.SetName("retained")
	preview.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: owner.GetAPIVersion(), Kind: owner.GetKind(), Name: "preview", UID: "preview"}})
	preview.Object["spec"].(map[string]any)["clusterProfileSpec"] = map[string]any{"syncMode": "DryRun"}
	preview.Object["status"] = map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioning"}}}
	former := owner.DeepCopy()
	former.SetName("preview")
	former.SetUID("preview")
	delete(former.Object, "status")
	registrations := schema.GroupVersionResource{Group: sveltos.ClusterGroup, Version: gvr.Version, Resource: "sveltosclusters"}
	visible := &unstructured.Unstructured{}
	if err := visible.UnmarshalJSON([]byte(`{"kind":"SveltosCluster","apiVersion":"lib.projectsveltos.io/v1beta1","metadata":{"namespace":"alpha","name":"visible"}}`)); err != nil {
		t.Fatal(err)
	}
	private := visible.DeepCopy()
	private.SetNamespace("beta")
	private.SetName("hidden-target")
	private.SetLabels(map[string]string{"team": "hidden-value"})
	groups := registrations
	groups.Resource = "clustersets"
	group := &unstructured.Unstructured{}
	if err := group.UnmarshalJSON([]byte(`{"kind":"ClusterSet","apiVersion":"lib.projectsveltos.io/v1beta1","metadata":{"name":"private-set"},"status":{"selectedClusterRefs":[{"namespace":"alpha","name":"a"}]}}`)); err != nil {
		t.Fatal(err)
	}
	profiles := gvr
	profiles.Resource = "profiles"
	capi := schema.GroupVersionResource{Group: "cluster.x-k8s.io", Version: "v1beta1", Resource: "clusters"}
	apiCluster := visible.DeepCopy()
	apiCluster.SetKind("Cluster")
	apiCluster.SetAPIVersion(capi.GroupVersion().String())
	apiCluster.SetName("api")
	apiCluster.SetNamespace("capi")
	apiCluster.SetCreationTimestamp(metav1.NewTime(time.Unix(100, 0)))
	apiSummary := success.DeepCopy()
	apiSummary.SetName("api-result")
	apiSummary.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: owner.GetAPIVersion(), Kind: owner.GetKind(), Name: "api-profile", UID: "api-profile"}})
	apiSummary.SetNamespace("capi")
	apiSummary.Object["spec"] = map[string]any{"clusterNamespace": "capi", "clusterName": "api", "clusterType": "Capi"}
	apiSummary.Object["status"] = map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioned", "lastAppliedTime": "1970-01-01T00:00:01Z"}}}
	reports := gvr
	reports.Resource = "clusterreports"
	report := success.DeepCopy()
	report.SetKind("ClusterReport")
	report.SetName("base--sveltos--c")
	report.SetLabels(map[string]string{"projectsveltos.io/cluster-type": "Sveltos"})
	report.Object["status"] = map[string]any{"resourceReports": []any{map[string]any{"action": "Delete", "resource": map[string]any{"kind": "Secret", "name": "sensitive"}}}}
	alpha := report.DeepCopy()
	alpha.SetName("base--sveltos--a")
	alpha.SetNamespace("alpha")
	alpha.Object["spec"] = map[string]any{"clusterNamespace": "alpha", "clusterName": "a"}
	alpha.Object["status"] = map[string]any{"releaseReports": []any{map[string]any{"action": "Upgrade", "chartName": "visible"}}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{reports: "ClusterReportList", capi: "ClusterList", profiles: "ProfileList", gvr: "ClusterSummaryList", owners: "ClusterProfileList", registrations: "SveltosClusterList", groups: "ClusterSetList"}, report, alpha, apiCluster, apiSummary, group, visible, private, hidden, owner, success, former, preview)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: reports.Group, Version: reports.Version, Name: reports.Resource, Kind: "ClusterReport", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: capi.Group, Version: capi.Version, Name: capi.Resource, Kind: "Cluster", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: profiles.Group, Version: profiles.Version, Name: profiles.Resource, Kind: "Profile", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: groups.Group, Version: gvr.Version, Name: groups.Resource, Kind: "ClusterSet", IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: registrations.Group, Version: gvr.Version, Name: registrations.Resource, Kind: "SveltosCluster", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: owners.Group, Version: owners.Version, Name: owners.Resource, Kind: "ClusterProfile", IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: gvr.Group, Version: gvr.Version, Name: gvr.Resource, Kind: "ClusterSummary", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	s := newAuthServer(auth.Config{Mode: "proxy"})
	reader := &auth.UserPermissions{AllowedNamespaces: []string{"alpha"}}
	reader.SetCanI("list", sveltos.ClusterGroup, "clustersets", "", false)
	reader.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", false)
	s.seedUserPerms("reader", nil, reader)
	r := requestWithUser(http.MethodGet, "/?namespaces=beta", &auth.User{Username: "reader"})
	page := &unstructured.Unstructured{}
	if err := page.UnmarshalJSON([]byte(`{"kind":"ClusterProfile","metadata":{"name":"base","uid":"parent"},"status":{"matchingClusters":[{"namespace":"alpha","name":"a"},{"namespace":"beta","name":"b"}]}}`)); err != nil {
		t.Fatal(err)
	}
	if rows := s.sveltosResults(r, page).Rows; len(rows) != 2 || rows[0].State != "Unavailable" {
		t.Fatalf("cold cache: %+v", rows)
	}
	if _, err := k8s.GetDynamicResourceCache().ListBlockingReadOnlyContext(r.Context(), gvr, "", 3*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := k8s.GetDynamicResourceCache().ListBlockingReadOnlyContext(r.Context(), registrations, "", 3*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := k8s.GetDynamicResourceCache().ListBlockingReadOnlyContext(r.Context(), profiles, "", 3*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := k8s.GetDynamicResourceCache().ListBlockingReadOnlyContext(r.Context(), groups, "", 3*time.Second); err != nil {
		t.Fatal(err)
	}
	t.Run("profile list checks Cluster API registration time", func(t *testing.T) {
		if _, err := k8s.GetDynamicResourceCache().ListBlockingReadOnlyContext(r.Context(), capi, "", 3*time.Second); err != nil {
			t.Fatal(err)
		}
		s.seedUserPerms("api-reader", nil, &auth.UserPermissions{AllowedNamespaces: []string{"capi"}})
		req := requestWithUser(http.MethodGet, "/", &auth.User{Username: "api-reader"})
		item := owner.DeepCopy()
		item.SetUID("api-profile")
		item.SetName("api-profile")
		item.Object["status"] = map[string]any{"matchingClusters": []any{map[string]any{"namespace": "capi", "name": "api", "kind": "Cluster"}}}
		pages := []*unstructured.Unstructured{item}
		if got := s.readSveltos(req, pages, false).Rollups(pages)[item.GetUID()]; got.Worst != "Delivered earlier" {
			t.Fatal(got)
		}
	})
	inventory := s.sveltosInventory(r, group)
	visibleClusters := inventory.clusters()
	for ref := range visibleClusters {
		if ref.Namespace != "alpha" {
			t.Fatalf("out-of-scope cluster: %+v", ref)
		}
	}
	if !inventory.incomplete || len(visibleClusters) != 1 {
		t.Fatalf("expected one readable namespace, got %+v", visibleClusters)
	}
	inventory.incomplete = false
	if rows := inventory.list("clusterprofiles", sveltos.ConfigGroup, false); len(rows) != 0 || !inventory.incomplete {
		t.Fatal("denied profile coverage")
	}

	if inventory.coverage["sveltosclusters"]["beta"] || !inventory.coverage["sveltosclusters"]["alpha"] {
		t.Fatal(inventory.coverage)
	}
	localInventory := s.sveltosInventory(r, visible)
	if len(localInventory.clusters()) != 1 || localInventory.incomplete {
		t.Fatal("a readable namespace should be complete")
	}
	for _, resource := range []string{"managementclusterclassifiers", "managementclusterclassifierreports"} {
		if items := localInventory.list(resource, sveltos.ClusterGroup, strings.HasSuffix(resource, "reports")); len(items) > 0 || localInventory.incomplete {
			t.Fatalf("absent %s narrowed results", resource)
		}
	}
	page.Object["spec"] = map[string]any{"clusterSelector": map[string]any{"matchLabels": map[string]any{"team": "qa"}}, "setRefs": []any{"private-set"}}
	page.SetAnnotations(map[string]string{sveltos.PauseAnnotation: ""})
	got := s.sveltosResults(r, page)
	if got.Resume == nil || got.Resume.Unreadable != 1 || !got.Resume.MatchesIncomplete || len(got.Resume.Pending) > 0 || len(got.Resume.Leaving) > 0 {
		t.Fatalf("partial resume preview: %+v", got.Resume)
	}
	page.SetAnnotations(nil)
	if len(got.Rows) != 2 || len(got.NotMatching) != 1 || got.NotMatching[0].Target.Name != "visible" || strings.Contains(got.NotMatching[0].Reason, "hidden-value") {
		t.Fatal(got)
	}
	if msg := strings.Join(got.MatchNotes, " "); !strings.Contains(msg, "can’t read") || !strings.Contains(msg, "private-set") || got.Rows[1].Target.Name != "b" || got.Rows[1].MatchReason != "" {
		t.Fatal(got)
	}
	allowed := &auth.UserPermissions{AllowedNamespaces: []string{"alpha"}}
	allowed.SetCanI("list", sveltos.ClusterGroup, "clustersets", "", true)
	s.seedUserPerms("set-reader", nil, allowed)
	grant := requestWithUser(http.MethodGet, "/", &auth.User{Username: "set-reader"})
	if result := s.sveltosResults(grant, page); len(result.Rows) != 2 || result.Rows[0].MatchReason != "Matched by ClusterSet private-set." {
		t.Fatal(result)
	}
	if data := s.readSveltos(r, []*unstructured.Unstructured{page}, false); data.targeting != nil || len(data.profiles) != 0 || !data.loaded["alpha"] {
		t.Fatal("single-row list requested targeting data", data)
	}
	if len(got.Rows) != 2 || got.Rows[0].State != "Pending" || got.Rows[1].State != "No access" || got.Rows[1].ClusterSummary != nil || got.Rows[1].Reason == "private error" {
		t.Fatal(got)
	}

	page.SetAPIVersion(hidden.GetAPIVersion())
	checkList := func(req *http.Request, want, worst, reason string) {
		t.Helper()
		rec := httptest.NewRecorder()
		item := page.DeepCopy()
		item.Object["spec"] = map[string]any{"patches": []any{"large"}, "helmCharts": []any{map[string]any{"values": "private", "chartName": "app"}}}
		s.writeResourceList(rec, req, readCache(k8s.BoundOrCurrent(req.Context())), false, "clusterprofiles", sveltos.ConfigGroup, []*unstructured.Unstructured{item}, resourceapi.Coverage{}, true)
		raw := httptest.NewRecorder()
		s.writeResourceList(raw, req, nil, false, "clusterprofiles", sveltos.ConfigGroup, []*unstructured.Unstructured{page}, resourceapi.Coverage{}, false)
		if strings.Contains(raw.Body.String(), `"sveltos":`) {
			t.Fatal(raw.Body.String())
		}
		var response struct {
			Sveltos map[string]sveltos.DeliveryRollup
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		entry := response.Sveltos["parent"]
		if strings.Contains(rec.Body.String(), `"targets":`) != (req.URL.Query().Get("targets") == "1") {
			t.Fatal(rec.Body.String())
		}
		if entry.Worst != worst || entry.Reason != reason || entry.Counts[want] != 1 || entry.Counts["Pending"] != 1 || len(entry.Counts) != 2 {
			t.Fatal(rec.Body.String())
		}
		if reason == "" && entry.Target != nil || reason != "" && (entry.Target == nil || entry.Target.Namespace != "beta" || entry.Target.Name != "b") {
			t.Fatal(entry)
		}
		body := strings.Replace(rec.Body.String(), reason, "", 1)
		if strings.Contains(body, "private") || strings.Contains(body, "large") || !strings.Contains(body, "chartName") {
			t.Fatal(rec.Body.String())
		}
	}
	if _, err := k8s.GetDynamicResourceCache().ListBlockingReadOnlyContext(r.Context(), owners, "", 3*time.Second); err != nil {
		t.Fatal(err)
	}
	t.Run("waiting without summaries", func(t *testing.T) {
		cluster := &unstructured.Unstructured{}
		if err := cluster.UnmarshalJSON([]byte(`{"apiVersion":"lib.projectsveltos.io/v1beta1","kind":"SveltosCluster","metadata":{"namespace":"alpha","name":"new"},"status":{"ready":true}}`)); err != nil {
			t.Fatal(err)
		}
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"alpha"}}
		perms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
		s.seedUserPerms("waiter", nil, perms)
		req := requestWithUser(http.MethodGet, "/", &auth.User{Username: "waiter"})
		if rows := s.sveltosResults(req, cluster).Rows; len(rows) != 1 || rows[0].Reason != "Waiting for its turn." {
			t.Fatal(rows)
		}
	})
	checkList(r, "No access", "Pending", "")
	s.seedUserPerms("both", nil, &auth.UserPermissions{AllowedNamespaces: []string{"alpha", "beta"}})
	both := requestWithUser(http.MethodGet, "/?namespaces=alpha", &auth.User{Username: "both"})
	if rows := s.sveltosResults(both, page).Rows; len(rows) != 3 || rows[0].ClusterSummary == nil || rows[0].ClusterSummary.Name != "hidden" || rows[1].State != "Pending" ||
		rows[2].State != "Delivered earlier" || !rows[2].OutsideMatch || rows[2].ClusterSummary == nil || rows[2].ClusterSummary.Name != "recorded" {
		t.Fatalf("picker narrowed delivery: %+v", rows)
	}
	checkList(both, "Failed", "Failed", "private error")
	opt := both.Clone(both.Context())
	opt.URL.RawQuery = "include=summary&targets=1"
	checkList(opt, "Failed", "Failed", "private error")
	t.Run("report permission by namespace", func(t *testing.T) {
		dry := page.DeepCopy()
		dry.Object["spec"] = map[string]any{"syncMode": "DryRun"}
		limited := dry.DeepCopy()
		limited.Object["status"] = map[string]any{"matchingClusters": []any{map[string]any{"namespace": "alpha", "name": "a"}}}
		current := s.sveltosResults(r, limited)
		if !current.PartialSummaries || len(current.Rows) != 1 || current.Rows[0].Target.Name != "a" || current.Rows[0].OutsideMatch {
			t.Fatalf("partial former matches: %+v", current)
		}
		for _, allow := range []bool{false, true} {
			user := &auth.User{Username: fmt.Sprintf("report-%t", allow)}
			perms := &auth.UserPermissions{AllowedNamespaces: []string{"alpha", "beta"}}
			perms.SetCanI("get", sveltos.ConfigGroup, "clusterreports", "alpha", allow)
			perms.SetCanI("get", sveltos.ConfigGroup, "clusterreports", "beta", false)
			s.seedUserPerms(user.Username, nil, perms)
			req := requestWithUser(http.MethodGet, "/", user)
			results := s.sveltosResults(req, dry)
			if !results.PartialSummaries {
				t.Fatal("restricted coverage")
			}
			for _, row := range results.Rows {
				if row.Preview == nil {
					t.Fatal(row)
				}
				if row.Target.Namespace == "alpha" && allow {
					if row.Preview.Report != alpha.GetName() {
						t.Fatalf("allowed: %+v", row.Preview)
					}
				} else if row.Preview.State != "Unreadable" || row.Preview.Plan != "" || row.Preview.Report != "" {
					t.Fatalf("denied: %+v", row.Preview)
				}
			}
			body, _ := json.Marshal(results)
			if len(results.Rows) != 3 || strings.Contains(string(body), "sensitive") || (len(results.Plans) > 0) != allow {
				t.Fatal(string(body))
			}
		}
	})
	t.Run("reverse profile access", func(t *testing.T) {
		cluster := &unstructured.Unstructured{}
		if err := cluster.UnmarshalJSON([]byte(`{"apiVersion":"lib.projectsveltos.io/v1beta1","kind":"SveltosCluster","metadata":{"namespace":"beta","name":"c"},"status":{"ready":true}}`)); err != nil {
			t.Fatal(err)
		}
		for _, allowed := range []bool{true, false} {
			user := &auth.User{Username: fmt.Sprint(allowed)}
			perms := &auth.UserPermissions{AllowedNamespaces: []string{"beta"}}
			perms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", allowed)
			s.seedUserPerms(user.Username, nil, perms)
			req := requestWithUser(http.MethodGet, "/", user)
			pages := []*unstructured.Unstructured{cluster}
			data := s.readSveltos(req, pages, false)
			got := data.Rollups(pages)[cluster.GetUID()]
			if got.Partial == allowed || data.targeting != nil || got.Counts["Delivered earlier"] != 1 || (got.Counts["Dry run"] == 1) == allowed {
				t.Fatalf("allowed=%v: %+v", allowed, got)
			}
			rows := s.sveltosResults(req, cluster).Rows
			empty := cluster.DeepCopy()
			empty.SetName("empty")
			pages = []*unstructured.Unstructured{empty}
			if rollup := s.readSveltos(req, pages, false).Rollups(pages)[empty.GetUID()]; (rollup.Worst == "No access") == allowed {
				t.Fatalf("allowed=%v: %+v", allowed, rollup)
			}
			if len(rows) != 2 || rows[0].Target.Name == "" || rows[0].State != "Delivered earlier" || rows[0].ClusterSummary == nil || rows[0].ClusterSummary.Name != "recorded" || strings.Contains(rows[0].RolloutNote, "Waiting") != allowed ||
				rows[1].State != "Dry run" || rows[1].ClusterSummary == nil || rows[1].ClusterSummary.Name != "retained" {
				t.Fatalf("allowed=%v: %+v", allowed, rows)
			}
			if rows[0].OutsideMatch || rows[1].OutsideMatch != allowed || strings.Contains(rows[0].Reason, "couldn’t check") == allowed {
				t.Fatalf("allowed=%v: %+v", allowed, rows)
			}
			detail := s.readSveltos(req, []*unstructured.Unstructured{cluster}, true)
			waiting := success.DeepCopy()
			waiting.SetName("waiting")
			waiting.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: owner.GetAPIVersion(), Kind: "ClusterProfile", Name: "app", UID: "app"}})
			waiting.Object["spec"].(map[string]any)["clusterProfileSpec"] = map[string]any{"dependsOn": []any{"base"}}
			waiting.Object["status"] = map[string]any{"dependencies": "ClusterProfile base is a dependency and it is not fully deployed yet"}
			detail.summaries = append(detail.summaries, waiting)
			found := false
			for _, row := range detail.Results(cluster).Rows {
				if row.Target.Name != "app" {
					continue
				}
				found = true
				if (len(row.Blockers) > 0) != allowed || allowed && (row.Blockers[0].ClusterSummary == nil || row.Blockers[0].ClusterSummary.Name != "recorded") {
					t.Fatalf("allowed=%v: %+v", allowed, row)
				}
			}
			if !found {
				t.Fatal("waiting row missing")
			}
		}
	})
	k8s.ForceNamespaceScope = true
	k8s.SetFallbackNamespace("alpha")
	t.Cleanup(func() { k8s.ForceNamespaceScope = false; k8s.SetFallbackNamespace("") })
	checkList(both, "No access", "Pending", "")
	if rows := s.sveltosResults(both, page).Rows; len(rows) != 2 || rows[1].State != "No access" || rows[1].ClusterSummary != nil {
		t.Fatalf("pin: %+v", rows)
	}
	local := newAuthServer(auth.Config{Mode: "none"})
	if rows := local.sveltosResults(httptest.NewRequest(http.MethodGet, "/", nil), page).Rows; len(rows) != 2 || rows[1].State != "Unavailable" || rows[1].ClusterSummary != nil {
		t.Fatalf("local pin: %+v", rows)
	}
}

func TestSveltosPermissionCheckFailure(t *testing.T) {
	s := newAuthServer(auth.Config{Mode: "proxy"})
	r := requestWithUser(http.MethodGet, "/", &auth.User{Username: "unchecked"})
	page := &unstructured.Unstructured{}
	if err := page.UnmarshalJSON([]byte(`{"kind":"ClusterProfile","status":{"matchingClusters":[{"namespace":"alpha","name":"a"}]}}`)); err != nil {
		t.Fatal(err)
	}
	if rows := s.sveltosResults(r, page).Rows; len(rows) != 1 || rows[0].State != "Unavailable" {
		t.Fatalf("%+v", rows)
	}
	page.SetAnnotations(map[string]string{sveltos.PauseAnnotation: ""})
	delete(page.Object, "status")
	if preview := s.sveltosResults(r, page).Resume; preview == nil || !preview.MatchesIncomplete {
		t.Fatal(preview)
	}
}

func TestSveltosConfigurationHidesRepositoryCredentials(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(testNamespaces("fleet")...))
	gvr := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterconfigurations"}
	record := &unstructured.Unstructured{}
	if err := record.UnmarshalJSON([]byte(`{"apiVersion":"config.projectsveltos.io/v1beta1","kind":"ClusterConfiguration",
    "metadata":{"name":"sveltos--east","namespace":"fleet"},"status":{
    "clusterProfileResources":[{"Features":[{"charts":[{"releaseName":"edge","repoURL":"https://user:password@example.org"}]}]}],
    "profileResources":[{"Features":[{"charts":[{"releaseName":"app","repoURL":"https://example.org?token=password"}]}]}]}}`)); err != nil {
		t.Fatal(err)
	}
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), record)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{{Group: gvr.Group, Version: gvr.Version, Name: gvr.Resource, Kind: record.GetKind(), Namespaced: true, IsCRD: true, Verbs: []string{"get"}}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	resp := get(t, "/api/resources/clusterconfigurations/fleet/sveltos--east?group="+gvr.Group)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || strings.Count(string(body), "releaseName") != 2 || strings.Contains(string(body), "password") {
		t.Fatalf("unexpected inventory response: %d %s %v", resp.StatusCode, body, err)
	}
}
