package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/server"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/sveltos"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func TestSveltosActions(t *testing.T) {
	if err := k8s.InitScopedTestResourceCache(fake.NewClientset(), map[string]k8score.ResourceScope{k8score.Namespaces: {}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	t.Cleanup(getPermCache().Invalidate)
	for _, kind := range []string{"Profile", "ClusterProfile"} {
		t.Run(kind, func(t *testing.T) {
			ns := "alpha"
			if kind == "ClusterProfile" {
				ns = ""
			}
			gvr := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: strings.ToLower(kind) + "s"}
			u := &unstructured.Unstructured{Object: map[string]any{"kind": kind, "apiVersion": sveltos.ConfigGroup + "/v1beta1", "spec": map[string]any{"syncMode": "Continuous"}}}
			u.SetName("base")
			u.SetNamespace(ns)
			u.SetUID("one")
			u.SetResourceVersion("1")
			client := setupMCPDynamicResource(t, gvr, kind+"List", k8s.APIResource{Group: gvr.Group, Version: gvr.Version, Kind: kind, Name: gvr.Resource, Namespaced: ns != "", Verbs: []string{"get", "patch"}}, u)
			k8s.ForceNamespaceScope = true
			k8s.SetFallbackNamespace("alpha")
			t.Cleanup(func() { k8s.ForceNamespaceScope = false; k8s.SetFallbackNamespace("") })
			k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
			if ns != "" {
				_, _, err := handleManageGitOps(context.WithValue(context.Background(), runtimeLocalCallerKey{}, true), nil, manageGitOpsInput{Tool: "sveltos", Action: "pause", Kind: kind, Namespace: "beta", Name: "base"})
				if err == nil || !strings.Contains(err.Error(), "scope") {
					t.Fatal(err)
				}
			}
			limited := withRestrictedUser(t, "reader", []string{"alpha"})
			if ns != "" {
				preview := true
				_, _, err := handleManageGitOps(limited, nil, manageGitOpsInput{Tool: "sveltos", Action: "pause", Kind: kind, Namespace: "beta", Name: "base", DryRun: &preview})
				if err == nil || strings.Contains(err.Error(), "scope") {
					t.Fatalf("pin exposed to denied caller: %v", err)
				}
			}
			var retire atomic.Bool
			var patches atomic.Int32
			previous := k8s.SetTestConfig(&rest.Config{Host: "https://test.invalid", Transport: execRoundTripper(func(req *http.Request) (*http.Response, error) {
				if req.Method == "GET" {
					live, err := client.Resource(gvr).Namespace(ns).Get(req.Context(), "base", metav1.GetOptions{})
					if err != nil {
						return nil, err
					}
					if retire.Swap(false) {
						k8s.RetireServingConnection()
					}
					raw, _ := live.MarshalJSON()
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
				}
				if req.Method == http.MethodPatch && strings.HasSuffix(req.URL.Path, "/base") {
					patches.Add(1)
				}
				return &http.Response{StatusCode: 403, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,"message":"cannot patch profile"}`))}, nil
			})})
			t.Cleanup(func() { k8s.SetTestConfig(previous) })
			for _, action := range []string{"pause", "resume"} {
				in := manageGitOpsInput{Tool: "sveltos", Kind: kind, Namespace: ns, Name: "base", Action: action}
				if action == "resume" {
					in.Kind = strings.ToLower(kind) + "s"
				}

				ctx := context.WithValue(context.Background(), runtimeLocalCallerKey{}, true)
				preview := true
				in.DryRun = &preview
				tunnel := server.WithWorkloadSourcePolicy(ctx, server.WorkloadSourcePolicy{RequiresIdentity: true})
				if _, _, err := handleManageGitOps(tunnel, nil, in); err == nil || !strings.Contains(err.Error(), "identity") {
					t.Fatalf("unsigned request: %v", err)
				}
				dry, _, err := handleManageGitOps(ctx, nil, in)
				if err != nil {
					t.Fatal(err)
				}
				if text := extractText(t, dry); !strings.Contains(text, "preview") || action == "resume" && !strings.Contains(text, "no longer match") {
					t.Fatal(text)
				}
				if body := decodeToolResult(t, dry); body["status"] != "ok" || body["dry_run"] != true {
					t.Fatal(body)
				}
				before, err := client.Resource(gvr).Namespace(ns).Get(ctx, "base", metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := before.GetAnnotations()[sveltos.PauseAnnotation]; ok != (action == "resume") {
					t.Fatal("preview wrote the annotation")
				}
				in.DryRun = nil
				if action == "resume" {
					if _, _, err := handleManageGitOps(ctx, nil, in); err == nil || !strings.Contains(err.Error(), "previewDigest") {
						t.Fatalf("resumed without review: %v", err)
					}
					in.PreviewDigest = decodeToolResult(t, dry)["previewDigest"].(string)
				}
				k8s.SetTestAPIUnreachable(true)
				_, _, offline := handleManageGitOps(ctx, nil, in)
				k8s.SetTestAPIUnreachable(false)
				if offline != k8s.ErrClusterUnreachable {
					t.Fatalf("offline apply: %v", offline)
				}
				restore := k8s.SnapshotTestConnection()
				retire.Store(true)
				_, _, retired := handleManageGitOps(limited, nil, in)
				restore()
				if retired == nil || !strings.Contains(retired.Error(), "connection changed") {
					t.Fatalf("retired connection: %v", retired)
				}
				sent := patches.Load()
				if _, _, err := handleManageGitOps(limited, nil, in); err == nil || patches.Load() != sent+1 {
					t.Fatalf("wanted patch denial, got %v", err)
				}
				if action == "resume" {
					for _, field := range []string{"spec", "uid"} {
						changed := before.DeepCopy()
						if field == "uid" {
							changed.SetUID("replacement")
						} else {
							changed.Object["spec"].(map[string]any)["stopMatchingBehavior"] = "LeavePolicies"
						}
						if _, err := client.Resource(gvr).Namespace(ns).Update(ctx, changed, metav1.UpdateOptions{}); err != nil {
							t.Fatal(err)
						}
						if _, _, err := handleManageGitOps(ctx, nil, in); err == nil || !strings.Contains(err.Error(), "changed") {
							t.Fatalf("accepted stale %s: %v", field, err)
						}
						if _, err := client.Resource(gvr).Namespace(ns).Update(ctx, before, metav1.UpdateOptions{}); err != nil {
							t.Fatal(err)
						}
					}
				}
				result, _, err := handleManageGitOps(ctx, nil, in)
				if err != nil {
					t.Fatal(err)
				}
				text := extractText(t, result)
				if !strings.Contains(text, "applied") || action == "pause" && !strings.Contains(text, "until Sveltos") || action == "resume" && !strings.Contains(text, "no longer match") {
					t.Fatal(text)
				}
				if body := decodeToolResult(t, result); body["status"] != "ok" || body["noChange"] == true || body["dry_run"] == true {
					t.Fatal(body)
				}
				in.PreviewDigest = ""
				in.DryRun = &preview
				dry, _, err = handleManageGitOps(ctx, nil, in)
				if err != nil {
					t.Fatal(err)
				}
				in.DryRun = nil
				in.PreviewDigest = decodeToolResult(t, dry)["previewDigest"].(string)
				noop, _, err := handleManageGitOps(ctx, nil, in)
				if err != nil {
					t.Fatal(err)
				}
				if body := decodeToolResult(t, noop); body["status"] != "ok" || body["noChange"] != true {
					t.Fatal(body)
				}
				live, err := client.Resource(gvr).Namespace(ns).Get(context.Background(), "base", metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := live.GetAnnotations()[sveltos.PauseAnnotation]; ok != (action == "pause") {
					t.Fatal(live)
				}
			}
		})
	}
}

func TestResumeNote(t *testing.T) {
	cluster := resourceid.Ref{Namespace: "fleet", Name: "east"}
	for name, c := range map[string]struct {
		preview sveltos.ResumePreview
		want    string
	}{
		"nothing":           {sveltos.ResumePreview{}, "no clusters leaving"},
		"departure":         {sveltos.ResumePreview{Leaving: []sveltos.LeavingCluster{{Ref: cluster}}}, "may lose deployed resources: 1"},
		"departure, keeps":  {sveltos.ResumePreview{Leaving: []sveltos.LeavingCluster{{Ref: cluster, KeepsResources: true}}}, ""},
		"uninstall":         {sveltos.ResumePreview{Removals: []sveltos.Removal{{Kind: "HelmChart"}}, OmittedRemovals: 4}, "matching clusters: 5"},
		"new match":         {sveltos.ResumePreview{Joining: []resourceid.Ref{cluster}}, ""},
		"missing source":    {sveltos.ResumePreview{Pending: []sveltos.PendingChange{{Kind: "ConfigMap", Change: "Removed"}}}, ""},
		"paused cluster":    {sveltos.ResumePreview{StillPaused: 2}, "skipped: 2"},
		"unreadable record": {sveltos.ResumePreview{Unreadable: 1}, "unreadable"},
		"cut short":         {sveltos.ResumePreview{Truncated: true}, "couldn’t check"},
	} {
		if got := resumeNote(&c.preview); (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
	d := sveltosDelivery{Results: &sveltos.Results{Resume: &sveltos.ResumePreview{Leaving: make([]sveltos.LeavingCluster, 500), Joining: make([]resourceid.Ref, 30)}}}
	d.limit()
	if len(d.Resume.Leaving) != 25 || d.LeavingOmitted != 475 || len(d.Resume.Joining) != 25 || d.JoiningOmitted != 5 {
		t.Fatal(len(d.Resume.Leaving), d.LeavingOmitted, len(d.Resume.Joining), d.JoiningOmitted)
	}
}

func TestSveltosInput(t *testing.T) {
	for _, q := range []diagnoseCommonInput{
		{Kind: "Cluster", Group: "postgresql.cnpg.io", Namespace: "db", Name: "store"},
		{Kind: "Profile", Group: "kubeflow.org", Name: "alice"},
		{Kind: "Profile", Name: "app", Target: "Cluster/team/east"},
	} {
		_, _, err := handleDiagnose(context.Background(), nil, diagnoseInput{diagnoseCommonInput: q})
		if err == nil || q.Group != "" && !strings.Contains(err.Error(), "get_resource") || q.Group == "" && !strings.Contains(err.Error(), "namespace") {
			t.Errorf("%+v: %v", q, err)
		}
	}
}

func TestSveltosFleet(t *testing.T) {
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
	var matches []any
	fixtures := []runtime.Object{page}
	capi := object(`{"apiVersion":"cluster.x-k8s.io/v1beta1","kind":"Cluster","metadata":{"namespace":"alpha","name":"east-039","uid":"same"}}`)
	fixtures = append(fixtures, capi)
	for j := range 15 {
		other := object(`{"apiVersion":"lib.projectsveltos.io/v1beta1","kind":"SveltosCluster","metadata":{"namespace":"other"},"status":{"ready":false}}`)
		if j == 14 {
			other.Object["spec"] = map[string]any{"pullMode": true, "paused": true}
			other.Object["status"] = map[string]any{"ready": false, "connectionStatus": "Down", "version": "v1.24.0", "failureMessage": "agent unreachable"}
		}
		other.SetName(fmt.Sprintf("missing-label-%02d", j))
		other.SetUID(types.UID(other.GetName()))
		fixtures = append(fixtures, other)
	}
	page.Object["spec"] = map[string]any{"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "prod"}}}
	for i := range 300 {
		name := fmt.Sprintf("east-%03d", i)
		matches = append(matches, map[string]any{"namespace": "alpha", "name": name, "kind": "SveltosCluster", "apiVersion": "lib.projectsveltos.io/v1beta1"})
		c := object(`{"apiVersion":"lib.projectsveltos.io/v1beta1","kind":"SveltosCluster","metadata":{"namespace":"alpha"},"status":{"ready":true,"version":"v1.30.1","connectionStatus":"Healthy"}}`)
		c.SetLabels(map[string]string{"env": "prod"})
		c.SetName(name)
		c.SetUID(types.UID(name))
		u := object(`{"apiVersion":"config.projectsveltos.io/v1beta1","kind":"ClusterSummary","metadata":{"namespace":"alpha","ownerReferences":[{"kind":"ClusterProfile","name":"base","uid":"one","apiVersion":"config.projectsveltos.io/v1beta1"}]},"spec":{"clusterType":"Sveltos","clusterNamespace":"alpha"},"status":{"featureSummaries":[{"featureID":"Resources","status":"Provisioned"}]}}`)
		u.SetName("base-" + name)
		u.Object["spec"].(map[string]any)["clusterName"] = name
		if i < 40 {
			u.Object["status"] = map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "FailedNonRetriable", "failureMessage": "admission denied", "consecutiveFailures": int64(4)}}}
		}
		if i == 39 {
			u.Object["status"].(map[string]any)["helmReleaseSummaries"] = []any{map[string]any{"status": "Conflict", "releaseNamespace": "shop", "releaseName": "cart", "conflictMessage": "managed by ClusterProfile checkout"}}
		}
		fixtures = append(fixtures, c, u)
	}
	page.Object["status"] = map[string]any{"matchingClusters": matches, "updatedClusters": map[string]any{"clusters": matches}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, fixtures...)
	if err := k8s.InitTestDynamicResourceCache(dyn, resources); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	ctx := context.Background()
	for gvr := range lists {
		if _, err := k8s.GetDynamicResourceCache().ListBlockingReadOnlyContext(ctx, gvr, "", 3*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	r, _, err := handleGetResource(ctx, nil, getResourceInput{Kind: "clusterprofiles", Name: "base"})
	if err != nil {
		t.Fatal(err)
	}
	body := extractText(t, r)
	t.Log("get", len(body))
	if !strings.Contains(body, `"Failed":40`) || !strings.Contains(body, `"rowsOmitted":275`) || strings.Contains(body, "matchingClusters") {
		t.Fatal("profile counts or truncation incorrect")
	}
	diagnose := func(target string) string {
		r, _, err := handleDiagnose(ctx, nil, diagnoseInput{diagnoseCommonInput: diagnoseCommonInput{Kind: "ClusterProfile", Name: "base", Target: target}})
		if err != nil {
			t.Fatal(err)
		}
		return extractText(t, r)
	}
	down, _, err := handleListResources(ctx, nil, listResourcesInput{Kind: "sveltosclusters", Namespace: "other"})
	if err != nil {
		t.Fatal(err)
	}
	_, _, inventory := decodeListEnvelope(t, extractText(t, down))
	if len(inventory) != 15 {
		t.Fatalf("expected 15 rows, got %d", len(inventory))
	}
	foundDown := false
	for _, c := range inventory {
		if c["name"] == "missing-label-14" {
			foundDown = true
			if c["paused"] != true || c["pullMode"] != true || c["issue"] != "agent unreachable" || c["version"] != "v1.24.0" || c["status"] != "Down" {
				t.Fatal(c)
			}
		}
	}
	if !foundDown {
		t.Fatal("missing down cluster")
	}
	diagnostic := diagnose("")
	t.Log("diagnose", len(diagnostic))
	if !strings.Contains(diagnostic, "admission denied") || !strings.Contains(diagnostic, "target=SveltosCluster/alpha/east-025") || !strings.Contains(diagnostic, `"detailOmitted":15`) || !strings.Contains(diagnostic, `"Failed":40`) || strings.Contains(diagnostic, "matchingClusters") || strings.Count(diagnostic, `"feature":"Resources"`) != 25 || len(diagnostic) > 30000 || len(body) > 15000 {
		t.Fatal("fleet response lost evidence or exceeded budget")
	}
	if got := diagnose("SveltosCluster/alpha/east-039"); !strings.Contains(got, "admission denied") || !strings.Contains(got, "base-east-039") || !strings.Contains(got, "managed by ClusterProfile checkout") || !strings.Contains(got, `"consecutiveFailures":4`) {
		t.Fatal(got[max(0, len(got)-750):])
	}
	for _, q := range []diagnoseCommonInput{{Kind: "ClusterSummary", Name: "base-east-039", Namespace: "alpha"}, {Kind: "SveltosCluster", Name: "east-039", Namespace: "alpha"}} {
		r, _, err := handleDiagnose(ctx, nil, diagnoseInput{diagnoseCommonInput: q})
		if err != nil {
			t.Fatal(err)
		}
		answer := extractText(t, r)

		if !strings.Contains(answer, "admission denied") || !strings.Contains(answer, "base") || !strings.Contains(answer, "managed by ClusterProfile checkout") {
			t.Fatal(answer)
		}
	}
	if _, _, err := handleDiagnose(ctx, nil, diagnoseInput{diagnoseCommonInput: diagnoseCommonInput{Kind: "SveltosCluster", Namespace: "alpha", Name: "east-039", Target: "Cluster/alpha/east-039"}}); err == nil || !strings.Contains(err.Error(), "target") {
		t.Fatalf("invalid target accepted: %v", err)
	}
	if _, _, err := handleDiagnose(ctx, nil, diagnoseInput{diagnoseCommonInput: diagnoseCommonInput{Kind: "Cluster", Namespace: "alpha", Name: "east-039"}}); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"Cluster/alpha/east-039", "SveltosCluster/other/missing-label-14"} {
		answer := diagnose(target)

		if !strings.Contains(answer, "notMatching") || !strings.Contains(answer, strings.Split(target, "/")[2]) || strings.Contains(answer, "base-east-039") {
			t.Fatal(answer)
		}
	}
	if got := diagnose("SveltosCluster/alpha/missing"); !strings.Contains(got, "couldn’t find") {
		t.Fatal(got)
	}
	for _, kind := range []string{"clusterprofiles", "sveltosclusters", "clustersummaries"} {
		r, _, err := handleListResources(ctx, nil, listResourcesInput{Kind: kind, Namespace: map[string]string{"clustersummaries": "alpha", "sveltosclusters": "alpha"}[kind]})
		if err != nil {
			t.Fatal(err)
		}
		body := extractText(t, r)
		for _, term := range map[string][]string{"clusterprofiles": {"Failed", "40", "260"}, "clustersummaries": {"admission denied", "ClusterProfile/base", "SveltosCluster/alpha/east-039"}, "sveltosclusters": {"v1.30.1", "Connected", "profileResults"}}[kind] {
			if !strings.Contains(body, term) {
				t.Fatal(kind, term)
			}
		}
		if len(body) > 90000 {
			t.Fatalf("%s too large: %d", kind, len(body))
		}
		t.Log(kind, len(body))
		if kind == "sveltosclusters" {
			_, _, rows := decodeListEnvelope(t, body)
			found := false
			for _, r := range rows {
				if r["name"] == "east-039" {
					found = true
					if !strings.Contains(fmt.Sprint(r["profileResults"]), "Failed:1") {
						t.Fatal(r)
					}
				}
			}
			if !found {
				t.Fatal("missing failed cluster")
			}
		}
	}
}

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
	explicit := page.DeepCopy()
	delete(explicit.Object, "status")
	explicit.SetName("listed")
	explicit.SetUID("listed")
	explicit.Object["spec"] = map[string]any{"clusterRefs": []any{map[string]any{"name": "listed-only", "namespace": "alpha"}}}
	page.SetLabels(map[string]string{"test": "base"})
	other := page.DeepCopy()
	other.SetName("other")
	other.SetUID("other")
	other.SetLabels(nil)
	other.SetDeletionTimestamp(&metav1.Time{Time: time.Now()})
	other.SetFinalizers([]string{"cleanup"})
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
	fixtures := []runtime.Object{api, report, page, summary, cluster, empty, profile, previous, former, other, explicit}
	for i := 2; i < 11; i++ {
		candidate := cluster.DeepCopy()
		candidate.SetNamespace("gamma")
		candidate.SetName(fmt.Sprintf("candidate-%02d", i))
		candidate.Object["status"] = map[string]any{"ready": false}
		fixtures = append(fixtures, candidate)
	}
	failed := profile.DeepCopy()
	failed.SetNamespace("gamma")
	failed.SetName("frozen")
	failed.SetLabels(map[string]string{"test": "frozen"})
	failed.SetUID("frozen")
	ref := map[string]any{"namespace": "gamma", "name": "candidate-10", "kind": "SveltosCluster", "apiVersion": cluster.GetAPIVersion()}
	failed.Object["status"] = map[string]any{"matchingClusters": []any{ref}, "failedClusters": []any{map[string]any{"clusterRef": ref, "failureMessage": "admission rejected: changes frozen"}}}
	fixtures = append(fixtures, failed)
	for i, name := range []string{"skipped", "unreadable"} {
		paused := profile.DeepCopy()
		paused.SetNamespace("gamma")
		paused.SetName(name)
		paused.SetUID(types.UID(name))
		paused.SetAnnotations(map[string]string{sveltos.PauseAnnotation: ""})
		target := cluster.DeepCopy()
		target.SetNamespace("gamma")
		target.SetName(fmt.Sprintf("candidate-%02d", i))
		target.SetUID(types.UID(name))
		if name == "skipped" {
			target.Object["spec"] = map[string]any{"paused": true}
		}
		match := map[string]any{"name": target.GetName(), "namespace": target.GetNamespace(), "kind": target.GetKind(), "apiVersion": target.GetAPIVersion()}
		paused.Object["status"] = map[string]any{"matchingClusters": []any{match}}
		paused.Object["spec"] = map[string]any{"clusterRefs": []any{match}}
		record := summary.DeepCopy()
		record.SetNamespace(target.GetNamespace())
		record.SetName(name)
		record.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: paused.GetAPIVersion(), Kind: "Profile", Name: name, UID: paused.GetUID()}})
		record.Object["spec"] = map[string]any{"clusterType": "Sveltos", "clusterNamespace": target.GetNamespace(), "clusterName": target.GetName()}
		fixtures = append(fixtures, paused, target, record)
	}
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
	for name, term := range map[string]string{"skipped": "Paused clusters", "unreadable": "delivery records"} {
		result, _, err := handleDiagnose(ctx, nil, diagnoseInput{diagnoseCommonInput: diagnoseCommonInput{Kind: "Profile", Namespace: "gamma", Name: name}})
		if err != nil {
			t.Fatal(err)
		}
		if answer := extractText(t, result); !strings.Contains(answer, term) || strings.Contains(answer, "Radar found no clusters") || strings.Contains(answer, "matchesIncomplete") {
			t.Fatal(answer)
		}
	}
	if got := get(ctx, getResourceInput{Kind: "clusters", Namespace: "beta", Name: "west"}); !strings.Contains(got, `"sveltos":`) || !strings.Contains(got, `"name":"api-result"`) || strings.Contains(got, `"state":""`) {
		t.Fatal(got)
	}
	for _, q := range []diagnoseCommonInput{{Kind: "Profile", Namespace: "gamma", Name: "frozen"}, {Kind: "Cluster", Group: "cluster.x-k8s.io", Namespace: "beta", Name: "west"}} {
		result, _, err := handleDiagnose(ctx, nil, diagnoseInput{diagnoseCommonInput: q})
		if err != nil {
			t.Fatal(err)
		}
		got := extractText(t, result)
		if !strings.Contains(got, "sveltos") || !strings.Contains(got, "Failed") {
			t.Fatal(got)
		}
	}
	const resultRef = `"clusterSummary":{"group":"config.projectsveltos.io","kind":"ClusterSummary","namespace":"beta","name":"result"}`
	deleting, _, err := handleDiagnose(ctx, nil, diagnoseInput{diagnoseCommonInput: diagnoseCommonInput{Kind: "ClusterProfile", Name: "other", Target: "SveltosCluster/alpha/empty"}})
	if err != nil {
		t.Fatal(err)
	}
	if text := extractText(t, deleting); !strings.Contains(text, "Deleting") || !strings.Contains(text, "being deleted") {
		t.Fatal(text)
	}
	limited := withRestrictedUser(t, "limited", []string{"alpha"})
	grantClusterRead(t, "limited", sveltos.ConfigGroup+"/clusterprofiles")
	restrictedAnswer, _, err := handleDiagnose(limited, nil, diagnoseInput{diagnoseCommonInput: diagnoseCommonInput{Kind: "ClusterProfile", Name: "base", Target: "SveltosCluster/beta/west"}})
	if err != nil {
		t.Fatal(err)
	}
	if answer := extractText(t, restrictedAnswer); strings.Contains(answer, "private error") || !strings.Contains(answer, "No access") {
		t.Fatal(answer)
	}
	if got := get(limited, input); !strings.Contains(got, `"No access":1`) || !strings.Contains(got, `"rowsOmitted":1`) || strings.Contains(got, "private error") || strings.Contains(got, "clusterSummary") {
		t.Fatal(got)
	}
	if _, _, err := handleDiagnose(limited, nil, diagnoseInput{diagnoseCommonInput: diagnoseCommonInput{Kind: "ClusterSummary", Namespace: "beta", Name: "result"}}); err == nil {
		t.Fatal("restricted caller read a hidden summary")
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
	if got := list(ctx, listResourcesInput{Kind: "profiles", Namespace: "gamma", LabelSelector: "test=frozen"}); !strings.Contains(got, `"clusterResults":{"Failed":1}`) {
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
	for _, ns := range []string{"alpha", "beta"} {
		_, _, err := handleDiagnose(restricted, nil, diagnoseInput{diagnoseCommonInput: diagnoseCommonInput{Kind: "ClusterProfile", Name: "base", Target: "SveltosCluster/" + ns + "/missing"}})
		if err == nil || strings.Contains(err.Error(), "scope") {
			t.Fatalf("pin exposed to denied caller: %v", err)
		}
	}
	both := withRestrictedUser(t, "both", []string{"alpha", "beta"})
	grantClusterRead(t, "both", sveltos.ConfigGroup+"/clusterprofiles")
	reply, _, err := handleDiagnose(both, nil, diagnoseInput{diagnoseCommonInput: diagnoseCommonInput{Kind: "clusterprofiles", Name: "listed", Target: "SveltosCluster/alpha/empty"}})
	if err != nil {
		t.Fatal(err)
	}
	if text := extractText(t, reply); !strings.Contains(text, "isn’t listed") {
		t.Fatal(text)
	}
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
