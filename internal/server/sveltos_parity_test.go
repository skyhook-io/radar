package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/mcp"
	"github.com/skyhook-io/radar/internal/server"
	"github.com/skyhook-io/radar/internal/timeline"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

type handlerRoundTripper struct {
	handler http.Handler
	headers http.Header
}

func (h handlerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	var bodyBytes []byte
	if req.Body != nil {
		var err error
		bodyBytes, err = io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
	}
	clone := httptest.NewRequest(req.Method, req.URL.String(), bytes.NewReader(bodyBytes))
	for k, vals := range req.Header {
		for _, v := range vals {
			clone.Header.Add(k, v)
		}
	}
	for k, vals := range h.headers {
		clone.Header.Del(k)
		for _, v := range vals {
			clone.Header.Add(k, v)
		}
	}
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, clone)
	return rec.Result(), nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newInMemoryMCPSession(t *testing.T, handler http.Handler, endpoint string, headers http.Header) *mcpsdk.ClientSession {
	t.Helper()
	client := &http.Client{Transport: handlerRoundTripper{handler: handler, headers: headers}}
	session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "sveltos-parity", Version: "test"}, nil).Connect(
		context.Background(),
		&mcpsdk.StreamableClientTransport{
			Endpoint:   "http://127.0.0.1" + endpoint,
			HTTPClient: client,
		},
		nil,
	)
	if err != nil {
		t.Fatalf("connect in-memory MCP session (%s): %v", endpoint, err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func callMCPText(t *testing.T, session *mcpsdk.ClientSession, name string, args map[string]any) string {
	t.Helper()
	res, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("MCP %s(%v) transport error: %v", name, args, err)
	}
	if res.IsError {
		var text string
		if len(res.Content) > 0 {
			if tc, ok := res.Content[0].(*mcpsdk.TextContent); ok {
				text = tc.Text
			}
		}
		t.Fatalf("MCP %s(%v) returned tool error: %s", name, args, text)
	}
	if len(res.Content) == 0 {
		t.Fatalf("MCP %s(%v) returned empty content", name, args)
	}
	tc, ok := res.Content[0].(*mcpsdk.TextContent)
	if !ok {
		t.Fatalf("MCP %s(%v) returned %T, want TextContent", name, args, res.Content[0])
	}
	return tc.Text
}

func callMCPJSON(t *testing.T, session *mcpsdk.ClientSession, name string, args map[string]any, dst any) {
	t.Helper()
	text := callMCPText(t, session, name, args)
	if err := json.Unmarshal([]byte(text), dst); err != nil {
		t.Fatalf("unmarshal MCP %s response: %v\nbody: %s", name, err, text)
	}
}

func getRESTJSON(t *testing.T, handler http.Handler, path string, headers http.Header, dst any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil)
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("REST GET %s returned %d: %s", path, rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), dst); err != nil {
		t.Fatalf("unmarshal REST GET %s: %v\nbody: %s", path, err, rec.Body.String())
	}
}

func setupSveltosParityCluster(t *testing.T, sarClient *kubernetes.Clientset, namespaces []string, dynObjs []runtime.Object) {
	t.Helper()
	var typedObjs []runtime.Object
	for _, ns := range namespaces {
		typedObjs = append(typedObjs, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	}
	t.Cleanup(k8s.SwapResourceCacheForTest(nil))
	t.Cleanup(k8s.ResetResourceCache)
	if err := k8s.InitTestResourceCache(fake.NewClientset(typedObjs...)); err != nil {
		t.Fatalf("init typed cache: %v", err)
	}
	if sarClient != nil {
		prevClient := k8s.SetTestClient(sarClient)
		t.Cleanup(func() { k8s.SetTestClient(prevClient) })
	}

	resources := append(server.SveltosTestAPIResourcesWithCAPI(), server.SveltosTestEvidenceAPIResources()...)
	gvrs := make([]schema.GroupVersionResource, 0, len(resources))
	listKinds := make(map[schema.GroupVersionResource]string, len(resources))
	for _, resource := range resources {
		gvr := schema.GroupVersionResource{Group: resource.Group, Version: resource.Version, Resource: resource.Name}
		gvrs = append(gvrs, gvr)
		listKinds[gvr] = resource.Kind + "List"
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, dynObjs...)
	if err := k8s.InitTestDynamicResourceCache(dyn, resources); err != nil {
		t.Fatalf("init dynamic cache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	dc := k8s.GetDynamicResourceCache()
	discovered := make(chan struct{})
	dc.OnCRDDiscoveryComplete(func() { close(discovered) })
	dc.DiscoverAllCRDs()
	select {
	case <-discovered:
	case <-time.After(10 * time.Second):
		t.Fatal("CRD discovery timed out")
	}
	for _, gvr := range gvrs {
		if err := dc.EnsureWatching(gvr); err != nil || !dc.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("sync %s failed: %v", gvr.Resource, err)
		}
	}
}

func TestSveltosRESTMCPParityLiveEKSFixture(t *testing.T) {
	objs := server.LoadSveltosTestEKSFixture(t)
	// Inject inline values into one ClusterProfile to verify MCP get_resource
	// and diagnose strip inline config while deriving on unstripped objects.
	for _, o := range objs {
		u := o.(*unstructured.Unstructured)
		if u.GetKind() == "ClusterProfile" && u.GetName() == "podinfo" {
			charts, _, _ := unstructured.NestedSlice(u.Object, "spec", "helmCharts")
			if len(charts) > 0 {
				if cm, ok := charts[0].(map[string]any); ok {
					cm["values"] = "secretToken: must-not-leak-via-mcp"
				}
			}
			_ = unstructured.SetNestedSlice(u.Object, charts, "spec", "helmCharts")
		}
	}

	setupSveltosParityCluster(t, nil, []string{"default", "fleet", "kube-system"}, objs)

	srv := server.New(server.Config{
		DevMode:            true,
		MCPHandler:         mcp.NewHandler(),
		MCPReadOnlyHandler: mcp.NewReadOnlyHandler(),
	})
	t.Cleanup(srv.Stop)

	session := newInMemoryMCPSession(t, srv.Handler(), "/mcp", nil)
	roSession := newInMemoryMCPSession(t, srv.Handler(), "/mcp-readonly", nil)

	// 1. REST overview vs MCP list_resources (clusterprofiles + profiles)
	var restOverview sveltos.Overview
	getRESTJSON(t, srv.Handler(), "/api/sveltos/overview?include=profiles", nil, &restOverview)
	restByKey := map[string]sveltos.ProfileSummary{}
	for _, p := range restOverview.Profiles.Items {
		restByKey[p.Kind+"/"+p.Namespace+"/"+p.Name] = p
	}
	if len(restByKey) == 0 {
		t.Fatal("expected profiles in REST overview from EKS fixture")
	}

	for _, tc := range []struct {
		listKind string
		wantKind string
	}{
		{"clusterprofiles", "ClusterProfile"},
		{"profiles", "Profile"},
	} {
		var mcpList struct {
			Summary         string                           `json:"summary"`
			Coverage        resourceapi.Coverage             `json:"coverage"`
			RelatedCoverage map[string]*resourceapi.Coverage `json:"relatedCoverage"`
			Items           []aicontext.ResourceSummary      `json:"items"`
		}
		callMCPJSON(t, session, "list_resources", map[string]any{
			"kind":  tc.listKind,
			"group": sveltos.ConfigGroup,
		}, &mcpList)
		if err := mcpList.Coverage.Validate(); err != nil {
			t.Fatalf("MCP list_resources(%s) invalid coverage: %v", tc.listKind, err)
		}
		sumCov := mcpList.RelatedCoverage["clustersummaries"]
		if sumCov == nil {
			t.Fatalf("MCP list_resources(%s) missing relatedCoverage.clustersummaries", tc.listKind)
		}
		if err := sumCov.Validate(); err != nil {
			t.Fatalf("MCP list_resources(%s) invalid relatedCoverage.clustersummaries: %v", tc.listKind, err)
		}
		if !reflect.DeepEqual(sumCov, restOverview.Coverage["clustersummaries"]) {
			t.Fatalf("MCP list_resources(%s) clustersummaries coverage %+v != REST %+v", tc.listKind, sumCov, restOverview.Coverage["clustersummaries"])
		}
		if len(mcpList.Items) == 0 {
			t.Fatalf("MCP list_resources(%s) returned 0 items", tc.listKind)
		}
		for _, item := range mcpList.Items {
			key := tc.wantKind + "/" + item.Namespace + "/" + item.Name
			want, ok := restByKey[key]
			if !ok {
				t.Fatalf("MCP item %s missing from REST overview", key)
			}
			if item.Sveltos == nil {
				t.Fatalf("MCP item %s missing sveltos delivery block", key)
			}
			if item.Sveltos.SyncMode != want.SyncMode ||
				item.Sveltos.Paused != want.Paused ||
				item.Sveltos.PauseAnnotationPresent != want.PauseAnnotationPresent ||
				item.Sveltos.PauseState != want.PauseState ||
				item.Sveltos.TargetsNotEvaluated != want.TargetsNotEvaluated ||
				item.Sveltos.Partial != want.Partial ||
				!reflect.DeepEqual(item.Sveltos.Delivery, want.Delivery) {
				t.Fatalf("MCP list_resources(%s) row %s = %+v, REST = %+v", tc.listKind, key, item.Sveltos, want)
			}
		}

		// context=none omits sveltos block and relatedCoverage.
		var bareList struct {
			RelatedCoverage map[string]*resourceapi.Coverage `json:"relatedCoverage"`
			Items           []aicontext.ResourceSummary      `json:"items"`
		}
		callMCPJSON(t, session, "list_resources", map[string]any{
			"kind":    tc.listKind,
			"group":   sveltos.ConfigGroup,
			"context": "none",
		}, &bareList)
		if len(bareList.RelatedCoverage) != 0 {
			t.Fatalf("context=none unexpectedly returned relatedCoverage: %+v", bareList.RelatedCoverage)
		}
		for _, item := range bareList.Items {
			if item.Sveltos != nil {
				t.Fatalf("context=none unexpectedly attached sveltos on %s", item.Name)
			}
		}
	}

	// 2. REST profile detail vs MCP get_resource & diagnose (ClusterProfile + Profile)
	for _, tc := range []struct {
		kind      string
		plural    string
		namespace string
		name      string
	}{
		{"ClusterProfile", "clusterprofiles", "", "canary-config"},
		{"ClusterProfile", "clusterprofiles", "", "podinfo"},
		{"Profile", "profiles", "fleet", "team-a"},
	} {
		restNS := tc.namespace
		if restNS == "" {
			restNS = "_"
		}
		var restDetail sveltos.ProfileDetail
		getRESTJSON(t, srv.Handler(), fmt.Sprintf("/api/sveltos/profiles/%s/%s/%s?include=evidence,plan-overview", tc.plural, restNS, tc.name), nil, &restDetail)

		getArgs := map[string]any{"kind": tc.kind, "group": sveltos.ConfigGroup, "name": tc.name}
		if tc.namespace != "" {
			getArgs["namespace"] = tc.namespace
		}
		var mcpGet struct {
			Resource        json.RawMessage                 `json:"resource"`
			ResourceContext resourcecontext.ResourceContext `json:"resourceContext"`
		}
		callMCPJSON(t, session, "get_resource", getArgs, &mcpGet)
		if strings.Contains(string(mcpGet.Resource), "must-not-leak-via-mcp") {
			t.Fatalf("get_resource(%s/%s) leaked inline Helm values", tc.kind, tc.name)
		}
		if mcpGet.ResourceContext.Sveltos == nil || mcpGet.ResourceContext.Sveltos.Profile == nil {
			t.Fatalf("get_resource(%s/%s) missing resourceContext.sveltos.profile", tc.kind, tc.name)
		}
		assertProfileContextMatchesREST(t, "get_resource("+tc.name+")", mcpGet.ResourceContext.Sveltos.Profile, restDetail)
		if mcpGet.ResourceContext.Sveltos.Profile.Targeting != nil {
			t.Fatalf("get_resource(%s/%s) emitted targeting without evaluation", tc.kind, tc.name)
		}

		// diagnose: for ClusterProfile test both "" and "_" namespace (and /mcp-readonly).
		nsVariants := []string{tc.namespace}
		if tc.namespace == "" {
			nsVariants = []string{"", "_"}
		}
		for _, nsArg := range nsVariants {
			var mcpDiag struct {
				Resource json.RawMessage `json:"resource"`
				Sveltos  *struct {
					Profile *sveltos.ProfileDetail `json:"profile"`
				} `json:"sveltos"`
			}
			callMCPJSON(t, roSession, "diagnose", map[string]any{
				"kind":      tc.kind,
				"group":     sveltos.ConfigGroup,
				"namespace": nsArg,
				"name":      tc.name,
			}, &mcpDiag)
			if strings.Contains(string(mcpDiag.Resource), "must-not-leak-via-mcp") {
				t.Fatalf("diagnose(%s/%s) leaked inline Helm values", tc.kind, tc.name)
			}
			if mcpDiag.Sveltos == nil || mcpDiag.Sveltos.Profile == nil {
				t.Fatalf("diagnose(%s/%s, ns=%q) missing sveltos.profile", tc.kind, tc.name, nsArg)
			}
			assertProfileContextMatchesREST(t, fmt.Sprintf("diagnose(%s,ns=%q)", tc.name, nsArg), mcpDiag.Sveltos.Profile, restDetail)
		}
	}

	// ClusterProfile diagnose rejects a real namespace name.
	badRes, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{
		Name: "diagnose",
		Arguments: map[string]any{
			"kind":      "ClusterProfile",
			"group":     sveltos.ConfigGroup,
			"namespace": "fleet",
			"name":      "canary-config",
		},
	})
	if err != nil || !badRes.IsError {
		t.Fatalf("diagnose ClusterProfile with namespace=fleet should fail, err=%v res=%+v", err, badRes)
	}

	// 3. ClusterSummary get_resource + diagnose (with parent profile context + relatedIssues)
	var restSummaryRes struct {
		Sveltos *sveltos.ResourceFacts `json:"sveltos"`
	}
	getRESTJSON(t, srv.Handler(), "/api/resources/clustersummaries/fleet/canary-config-sveltos-spoke-a?group="+sveltos.ConfigGroup, nil, &restSummaryRes)
	if restSummaryRes.Sveltos == nil || restSummaryRes.Sveltos.Summary == nil {
		t.Fatal("REST resource read for ClusterSummary missing sveltos.summary")
	}

	var mcpSummaryGet struct {
		ResourceContext resourcecontext.ResourceContext `json:"resourceContext"`
	}
	callMCPJSON(t, session, "get_resource", map[string]any{
		"kind":      "ClusterSummary",
		"group":     sveltos.ConfigGroup,
		"namespace": "fleet",
		"name":      "canary-config-sveltos-spoke-a",
	}, &mcpSummaryGet)
	if mcpSummaryGet.ResourceContext.Sveltos == nil || !reflect.DeepEqual(mcpSummaryGet.ResourceContext.Sveltos.Summary, restSummaryRes.Sveltos.Summary) {
		t.Fatalf("MCP get_resource(ClusterSummary) sveltos.summary = %+v, REST = %+v", mcpSummaryGet.ResourceContext.Sveltos, restSummaryRes.Sveltos.Summary)
	}

	var restCanary sveltos.ProfileDetail
	getRESTJSON(t, srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/canary-config?target=sveltos/fleet/spoke-a&include=evidence", nil, &restCanary)
	if mcpSummaryGet.ResourceContext.Sveltos.ParentProfile == nil {
		t.Fatal("get_resource(ClusterSummary) missing parentProfile")
	}
	assertProfileContextMatchesREST(t, "get_resource(ClusterSummary).parentProfile", mcpSummaryGet.ResourceContext.Sveltos.ParentProfile, restCanary)

	var mcpSummaryDiag struct {
		Sveltos *struct {
			Summary       *sveltos.SummaryDrawerFacts `json:"summary"`
			ParentProfile *sveltos.ProfileDetail      `json:"parentProfile"`
		} `json:"sveltos"`
		RelatedIssues []struct {
			Reason string `json:"reason"`
		} `json:"relatedIssues"`
	}
	callMCPJSON(t, session, "diagnose", map[string]any{
		"kind":      "ClusterSummary",
		"group":     sveltos.ConfigGroup,
		"namespace": "fleet",
		"name":      "canary-config-sveltos-spoke-a",
	}, &mcpSummaryDiag)
	if mcpSummaryDiag.Sveltos == nil || !reflect.DeepEqual(mcpSummaryDiag.Sveltos.Summary, restSummaryRes.Sveltos.Summary) {
		t.Fatalf("diagnose(ClusterSummary) summary mismatch: got %+v, want %+v", mcpSummaryDiag.Sveltos, restSummaryRes.Sveltos.Summary)
	}
	if mcpSummaryDiag.Sveltos.ParentProfile == nil {
		t.Fatal("diagnose(ClusterSummary) missing parentProfile")
	}
	assertProfileContextMatchesREST(t, "diagnose(ClusterSummary).parentProfile", mcpSummaryDiag.Sveltos.ParentProfile, restCanary)
	if len(mcpSummaryDiag.RelatedIssues) == 0 || mcpSummaryDiag.RelatedIssues[0].Reason != "SveltosFeatureFailed" {
		t.Fatalf("diagnose(ClusterSummary) relatedIssues = %+v, want SveltosFeatureFailed", mcpSummaryDiag.RelatedIssues)
	}

	// 4. REST /api/issues vs MCP issues parity on EKS fixture
	var restIssues struct {
		Issues []struct {
			Kind      string `json:"kind"`
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
			Reason    string `json:"reason"`
		} `json:"issues"`
	}
	getRESTJSON(t, srv.Handler(), "/api/issues", nil, &restIssues)
	var mcpIssues struct {
		Issues []struct {
			Kind      string `json:"kind"`
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
			Reason    string `json:"reason"`
		} `json:"issues"`
	}
	callMCPJSON(t, session, "issues", map[string]any{}, &mcpIssues)
	var restKeys, mcpKeys []string
	for _, iss := range restIssues.Issues {
		restKeys = append(restKeys, fmt.Sprintf("%s/%s/%s:%s", iss.Kind, iss.Namespace, iss.Name, iss.Reason))
	}
	for _, iss := range mcpIssues.Issues {
		mcpKeys = append(mcpKeys, fmt.Sprintf("%s/%s/%s:%s", iss.Kind, iss.Namespace, iss.Name, iss.Reason))
	}
	slices.Sort(restKeys)
	slices.Sort(mcpKeys)
	if !slices.Equal(restKeys, mcpKeys) {
		t.Fatalf("Sveltos issues parity mismatch:\nREST: %v\nMCP:  %v", restKeys, mcpKeys)
	}
	if len(mcpKeys) == 0 {
		t.Fatal("expected Sveltos issues on EKS fixture")
	}
}

func assertProfileContextMatchesREST(t *testing.T, label string, got *sveltos.ProfileDetail, want sveltos.ProfileDetail) {
	t.Helper()
	if got.SyncMode != want.SyncMode ||
		got.Paused != want.Paused ||
		got.PauseState != want.PauseState ||
		got.Partial != want.Partial ||
		got.Targets.Total != want.Targets.Total ||
		got.PlanUnavailableCount != want.PlanUnavailableCount ||
		!reflect.DeepEqual(got.Delivery, want.Delivery) ||
		!reflect.DeepEqual(got.SelectedTarget, want.SelectedTarget) ||
		!(len(got.PlanOverview.Items) == 0 && len(want.PlanOverview.Items) == 0 || reflect.DeepEqual(got.PlanOverview.Items, want.PlanOverview.Items)) ||
		!reflect.DeepEqual(got.Targets.Items, want.Targets.Items) ||
		!(len(got.Cleanup.Items) == 0 && len(want.Cleanup.Items) == 0 || reflect.DeepEqual(got.Cleanup.Items, want.Cleanup.Items)) {
		t.Fatalf("%s mismatch:\nMCP:  %+v\nREST: %+v", label, got, want)
	}
	if !reflect.DeepEqual(got.Coverage["clustersummaries"], want.Coverage["clustersummaries"]) {
		t.Fatalf("%s coverage mismatch:\nMCP:  %+v\nREST: %+v", label, got.Coverage["clustersummaries"], want.Coverage["clustersummaries"])
	}
}

func TestSveltosRESTMCPParityCoverageCapAndParentDenial(t *testing.T) {
	// 20 namespaces; caller can access 18 (ns-00..ns-17): > MCPSetLimit (16), <= RESTSetLimit (64).
	namespaces := make([]string, 20)
	for i := range namespaces {
		namespaces[i] = fmt.Sprintf("ns-%02d", i)
	}
	allowedSet := map[string]bool{}
	for i := range 18 {
		allowedSet[namespaces[i]] = true
	}

	matching := make([]any, 0, len(namespaces))
	var dynObjs []runtime.Object
	for _, ns := range namespaces {
		matching = append(matching, map[string]any{
			"apiVersion": sveltos.ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"namespace":  ns,
			"name":       "spoke",
		})
		dynObjs = append(dynObjs, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"metadata": map[string]any{
				"name":      "spoke",
				"namespace": ns,
				"uid":       "uid-" + ns + "-spoke",
			},
			"status": map[string]any{"ready": true, "connectionStatus": "Healthy"},
		}})
		// Leave ns-17 (a readable namespace past MCPSetLimit=16) without a
		// ClusterSummary so uncapped ScopeRead must classify it as notStarted
		// rather than unknown.
		if ns == "ns-17" {
			continue
		}
		dynObjs = append(dynObjs, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":      "fleet-app-sveltos-spoke",
				"namespace": ns,
				"ownerReferences": []any{map[string]any{
					"apiVersion": sveltos.ConfigGroup + "/v1beta1",
					"kind":       "ClusterProfile",
					"name":       "fleet-app",
					"uid":        "cp-fleet-app",
				}},
			},
			"spec": map[string]any{
				"clusterNamespace": ns,
				"clusterName":      "spoke",
				"clusterType":      "Sveltos",
			},
			"status": map[string]any{
				"featureSummaries": []any{
					map[string]any{"featureID": "Resources", "status": "Provisioned"},
				},
			},
		}})
	}
	dynObjs = append(dynObjs, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "fleet-app", "uid": "cp-fleet-app"},
		"spec":       map[string]any{"syncMode": "Continuous"},
		"status":     map[string]any{"matchingClusters": matching},
	}})

	nsItems := make([]map[string]any, 0, len(namespaces))
	for _, ns := range namespaces {
		nsItems = append(nsItems, map[string]any{"metadata": map[string]any{"name": ns}})
	}
	nsListBytes, err := json.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "NamespaceList", "items": nsItems,
	})
	if err != nil {
		t.Fatal(err)
	}

	k8sClient, err := kubernetes.NewForConfig(&rest.Config{
		Host:  "https://k8s.test",
		QPS:   1000,
		Burst: 1000,
		ContentConfig: rest.ContentConfig{
			ContentType: "application/json",
		},
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch {
			case req.URL.Path == "/api/v1/namespaces":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader(nsListBytes)),
				}, nil
			case strings.Contains(req.URL.Path, "subjectaccessreviews"):
				bodyBytes, _ := io.ReadAll(req.Body)
				var sar struct {
					Spec struct {
						User               string `json:"user"`
						ResourceAttributes struct {
							Namespace string `json:"namespace"`
							Verb      string `json:"verb"`
							Group     string `json:"group"`
							Resource  string `json:"resource"`
						} `json:"resourceAttributes"`
					} `json:"spec"`
				}
				_ = json.Unmarshal(bodyBytes, &sar)
				user := sar.Spec.User
				if user == "" {
					user = req.Header.Get("Impersonate-User")
				}
				ra := sar.Spec.ResourceAttributes
				allowed := false
				switch user {
				case "scoped-user":
					if ra.Group == sveltos.ConfigGroup && ra.Resource == "clusterprofiles" && ra.Namespace == "" {
						allowed = true
					} else if ra.Namespace != "" && allowedSet[ra.Namespace] {
						allowed = true
					}
				case "no-summary-list-user":
					// Has ClusterProfile access and namespace visibility in allowedSet,
					// but is explicitly denied list clustersummaries.
					if ra.Group == sveltos.ConfigGroup && ra.Resource == "clustersummaries" && ra.Verb == "list" {
						allowed = false
					} else if ra.Group == sveltos.ConfigGroup && ra.Resource == "clusterprofiles" && ra.Namespace == "" {
						allowed = true
					} else if ra.Namespace != "" && allowedSet[ra.Namespace] {
						allowed = true
					}
				case "summary-only-user":
					// Can read ClusterSummaries in ns-00, but denied ClusterProfile GET/LIST.
					if ra.Namespace == "ns-00" && ra.Resource != "clusterprofiles" {
						allowed = true
					}
				}
				respBytes, _ := json.Marshal(map[string]any{
					"apiVersion": "authorization.k8s.io/v1",
					"kind":       "SubjectAccessReview",
					"status":     map[string]any{"allowed": allowed},
				})
				return &http.Response{
					StatusCode: http.StatusCreated,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader(respBytes)),
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"apiVersion":"v1","kind":"List","items":[]}`)),
				}, nil
			}
		}),
	})
	if err != nil {
		t.Fatal(err)
	}

	setupSveltosParityCluster(t, k8sClient, namespaces, dynObjs)

	srv := server.New(server.Config{
		DevMode: true,
		AuthConfig: auth.Config{
			Mode:         "proxy",
			Secret:       "test-secret",
			UserHeader:   "X-Forwarded-User",
			GroupsHeader: "X-Forwarded-Groups",
		},
		MCPHandler:         mcp.NewHandler(),
		MCPReadOnlyHandler: mcp.NewReadOnlyHandler(),
	})
	t.Cleanup(srv.Stop)

	assertVisibleAbsenceStates := func(label string, targets []sveltos.TargetDetail) {
		t.Helper()
		states := map[string]sveltos.TargetState{}
		for _, td := range targets {
			states[td.Ref.Namespace] = td.State
		}
		if states["ns-17"] != sveltos.StateNotStarted {
			t.Fatalf("%s ns-17 state = %q, want %q", label, states["ns-17"], sveltos.StateNotStarted)
		}
		if _, leaked18 := states["ns-18"]; leaked18 {
			t.Fatalf("%s leaked hidden ns-18 target: %+v", label, targets)
		}
		if _, leaked19 := states["ns-19"]; leaked19 {
			t.Fatalf("%s leaked hidden ns-19 target: %+v", label, targets)
		}
	}

	scopedHeaders := http.Header{"X-Forwarded-User": {"scoped-user"}}
	scopedSession := newInMemoryMCPSession(t, srv.Handler(), "/mcp", scopedHeaders)
	scopedROSession := newInMemoryMCPSession(t, srv.Handler(), "/mcp-readonly", scopedHeaders)

	var restOverview sveltos.Overview
	getRESTJSON(t, srv.Handler(), "/api/sveltos/overview?include=profiles", scopedHeaders, &restOverview)
	restCov := restOverview.Coverage["clustersummaries"]
	if restCov == nil || restCov.Scope.Namespaces == nil || restCov.Scope.Namespaces.Count != 18 || len(restCov.Scope.Namespaces.Names) != 18 {
		t.Fatalf("REST clustersummaries coverage = %+v, want 18 listed names", restCov)
	}
	if len(restOverview.Profiles.Items) != 1 ||
		restOverview.Profiles.Items[0].Delivery.Bucket != sveltos.DeliveryBucketProgressing ||
		restOverview.Profiles.Items[0].Delivery.Counts.Total != 18 ||
		restOverview.Profiles.Items[0].Delivery.Counts.Delivered != 17 ||
		restOverview.Profiles.Items[0].Delivery.Counts.AwaitingStatus != 1 ||
		restOverview.Profiles.Items[0].Delivery.Counts.Unread != 0 ||
		restOverview.Profiles.Items[0].Partial {
		t.Fatalf("REST overview profile = %+v, want 17 delivered + 1 awaitingStatus(notStarted) + 0 unread + non-partial", restOverview.Profiles.Items)
	}

	var restDetail sveltos.ProfileDetail
	getRESTJSON(t, srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/fleet-app", scopedHeaders, &restDetail)
	assertVisibleAbsenceStates("REST detail", restDetail.Targets.Items)

	var mcpList struct {
		Summary         string                           `json:"summary"`
		Coverage        resourceapi.Coverage             `json:"coverage"`
		RelatedCoverage map[string]*resourceapi.Coverage `json:"relatedCoverage"`
		Items           []aicontext.ResourceSummary      `json:"items"`
	}
	callMCPJSON(t, scopedSession, "list_resources", map[string]any{
		"kind":  "clusterprofiles",
		"group": sveltos.ConfigGroup,
	}, &mcpList)
	mcpCov := mcpList.RelatedCoverage["clustersummaries"]
	if mcpCov == nil {
		t.Fatal("MCP list_resources missing relatedCoverage.clustersummaries")
	}
	if err := mcpCov.Validate(); err != nil {
		t.Fatalf("MCP clustersummaries coverage invalid: %v", err)
	}
	if mcpCov.Scope.Namespaces == nil || mcpCov.Scope.Namespaces.Count != 18 || mcpCov.Scope.Namespaces.Names != nil {
		t.Fatalf("MCP clustersummaries scope should cap Names above MCPSetLimit=16: %+v", mcpCov.Scope.Namespaces)
	}
	// Delivery evaluation uses uncapped ScopeRead over visible namespaces (ns-00..ns-17),
	// projecting out hidden ns-18/ns-19 while keeping REST/MCP identical.
	if len(mcpList.Items) != 1 || mcpList.Items[0].Sveltos == nil ||
		mcpList.Items[0].Sveltos.Partial ||
		!reflect.DeepEqual(mcpList.Items[0].Sveltos.Delivery, restOverview.Profiles.Items[0].Delivery) {
		t.Fatalf("MCP list_resources delivery mismatch: got %+v, REST=%+v", mcpList.Items, restOverview.Profiles.Items[0])
	}

	// get_resource and diagnose also cap clustersummaries coverage at MCPSetLimit=16 while preserving exact 17/1 visible counts and hiding ns-18/ns-19.
	var mcpGet struct {
		ResourceContext resourcecontext.ResourceContext `json:"resourceContext"`
	}
	callMCPJSON(t, scopedSession, "get_resource", map[string]any{
		"kind":  "ClusterProfile",
		"group": sveltos.ConfigGroup,
		"name":  "fleet-app",
	}, &mcpGet)
	getCov := mcpGet.ResourceContext.Sveltos.Profile.Coverage["clustersummaries"]
	if getCov == nil || getCov.Validate() != nil || getCov.Scope.Namespaces.Count != 18 || getCov.Scope.Namespaces.Names != nil {
		t.Fatalf("MCP get_resource clustersummaries coverage = %+v, want count=18 names=nil", getCov)
	}
	if mcpGet.ResourceContext.Sveltos.Profile.Delivery.Counts.Total != 18 ||
		mcpGet.ResourceContext.Sveltos.Profile.Delivery.Counts.Delivered != 17 ||
		mcpGet.ResourceContext.Sveltos.Profile.Delivery.Counts.AwaitingStatus != 1 ||
		mcpGet.ResourceContext.Sveltos.Profile.Delivery.Counts.Unread != 0 {
		t.Fatalf("MCP get_resource counts = %+v, want 17 delivered + 1 awaitingStatus + 0 unread", mcpGet.ResourceContext.Sveltos.Profile.Delivery.Counts)
	}
	assertVisibleAbsenceStates("MCP get_resource", mcpGet.ResourceContext.Sveltos.Profile.Targets.Items)

	var mcpDiag struct {
		Sveltos *struct {
			Profile *sveltos.ProfileDetail `json:"profile"`
		} `json:"sveltos"`
	}
	callMCPJSON(t, scopedROSession, "diagnose", map[string]any{
		"kind":      "ClusterProfile",
		"group":     sveltos.ConfigGroup,
		"namespace": "_",
		"name":      "fleet-app",
	}, &mcpDiag)
	if mcpDiag.Sveltos == nil || mcpDiag.Sveltos.Profile == nil ||
		mcpDiag.Sveltos.Profile.Delivery.Counts.Total != 18 ||
		mcpDiag.Sveltos.Profile.Delivery.Counts.Delivered != 17 ||
		mcpDiag.Sveltos.Profile.Delivery.Counts.AwaitingStatus != 1 ||
		mcpDiag.Sveltos.Profile.Delivery.Counts.Unread != 0 {
		t.Fatalf("MCP diagnose counts = %+v, want 17 delivered + 1 awaitingStatus + 0 unread", mcpDiag.Sveltos)
	}
	assertVisibleAbsenceStates("MCP diagnose", mcpDiag.Sveltos.Profile.Targets.Items)

	// Authenticated /mcp and /mcp-readonly caller denied list clustersummaries:
	// pins the namespace-visibility join policy shared with REST.
	noSummaryListHeaders := http.Header{"X-Forwarded-User": {"no-summary-list-user"}}
	var restDeniedSummaryList sveltos.Overview
	getRESTJSON(t, srv.Handler(), "/api/sveltos/overview?include=profiles", noSummaryListHeaders, &restDeniedSummaryList)
	if len(restDeniedSummaryList.Profiles.Items) != 1 ||
		restDeniedSummaryList.Profiles.Items[0].Delivery.Counts.Delivered != 17 ||
		restDeniedSummaryList.Profiles.Items[0].Delivery.Counts.AwaitingStatus != 1 ||
		restDeniedSummaryList.Profiles.Items[0].Delivery.Counts.Unread != 0 {
		t.Fatalf("REST denied list clustersummaries overview = %+v", restDeniedSummaryList.Profiles.Items)
	}
	for _, mount := range []string{"/mcp", "/mcp-readonly"} {
		sess := newInMemoryMCPSession(t, srv.Handler(), mount, noSummaryListHeaders)
		var listResp struct {
			RelatedCoverage map[string]*resourceapi.Coverage `json:"relatedCoverage"`
			Items           []aicontext.ResourceSummary      `json:"items"`
		}
		callMCPJSON(t, sess, "list_resources", map[string]any{
			"kind":  "clusterprofiles",
			"group": sveltos.ConfigGroup,
		}, &listResp)
		if len(listResp.Items) != 1 || listResp.Items[0].Sveltos == nil ||
			listResp.Items[0].Sveltos.Delivery.Counts.Delivered != 17 ||
			listResp.Items[0].Sveltos.Delivery.Counts.AwaitingStatus != 1 ||
			listResp.Items[0].Sveltos.Delivery.Counts.Unread != 0 {
			t.Fatalf("%s denied list clustersummaries list_resources = %+v", mount, listResp.Items)
		}
		var diagResp struct {
			Sveltos *struct {
				Profile *sveltos.ProfileDetail `json:"profile"`
			} `json:"sveltos"`
		}
		callMCPJSON(t, sess, "diagnose", map[string]any{
			"kind":      "ClusterProfile",
			"group":     sveltos.ConfigGroup,
			"namespace": "",
			"name":      "fleet-app",
		}, &diagResp)
		if diagResp.Sveltos == nil || diagResp.Sveltos.Profile == nil ||
			diagResp.Sveltos.Profile.Delivery.Counts.Delivered != 17 ||
			diagResp.Sveltos.Profile.Delivery.Counts.AwaitingStatus != 1 ||
			diagResp.Sveltos.Profile.Delivery.Counts.Unread != 0 {
			t.Fatalf("%s denied list clustersummaries diagnose = %+v", mount, diagResp.Sveltos)
		}
		assertVisibleAbsenceStates(mount+" denied list clustersummaries", diagResp.Sveltos.Profile.Targets.Items)
	}

	// Summary-only user diagnosing ClusterSummary gets summary facts + notice, without leaking denied parent ClusterProfile.
	summaryHeaders := http.Header{"X-Forwarded-User": {"summary-only-user"}}
	summarySession := newInMemoryMCPSession(t, srv.Handler(), "/mcp", summaryHeaders)
	var deniedParentDiag struct {
		Sveltos *struct {
			Summary             *sveltos.SummaryDrawerFacts `json:"summary"`
			ParentProfile       *sveltos.ProfileDetail      `json:"parentProfile"`
			ParentProfileNotice string                      `json:"parentProfileNotice"`
		} `json:"sveltos"`
	}
	callMCPJSON(t, summarySession, "diagnose", map[string]any{
		"kind":      "ClusterSummary",
		"group":     sveltos.ConfigGroup,
		"namespace": "ns-00",
		"name":      "fleet-app-sveltos-spoke",
	}, &deniedParentDiag)
	if deniedParentDiag.Sveltos == nil || deniedParentDiag.Sveltos.Summary == nil {
		t.Fatalf("diagnose(ClusterSummary) for summary-only user missing summary facts: %+v", deniedParentDiag)
	}
	if deniedParentDiag.Sveltos.ParentProfile != nil {
		t.Fatalf("diagnose(ClusterSummary) leaked denied parent ClusterProfile: %+v", deniedParentDiag.Sveltos.ParentProfile)
	}
	if !strings.Contains(deniedParentDiag.Sveltos.ParentProfileNotice, "could not be read") {
		t.Fatalf("expected parentProfileNotice for denied parent, got %q", deniedParentDiag.Sveltos.ParentProfileNotice)
	}
}

func TestSveltosMCPRedactsSecretsAcrossTools(t *testing.T) {
	const literal = "example-password"
	const boundaryLiteral = "boundary-secret-value"
	longFailure := strings.Repeat("x", (4<<10)-30) + "password=" + boundaryLiteral

	dynObjs := []runtime.Object{
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "secret-app", "uid": "cp-secret"},
			"spec":       map[string]any{"syncMode": "Continuous"},
			"status": map[string]any{
				"matchingClusters": []any{
					map[string]any{
						"apiVersion": sveltos.ClusterGroup + "/v1beta1",
						"kind":       "SveltosCluster",
						"namespace":  "fleet",
						"name":       "spoke-a",
						"uid":        "uid-a",
					},
					map[string]any{
						"apiVersion": sveltos.ClusterGroup + "/v1beta1",
						"kind":       "SveltosCluster",
						"namespace":  "fleet",
						"name":       "spoke-b",
						"uid":        "uid-b",
					},
				},
				"failedClusters": []any{
					map[string]any{
						"clusterRef": map[string]any{
							"apiVersion": sveltos.ClusterGroup + "/v1beta1",
							"kind":       "SveltosCluster",
							"namespace":  "fleet",
							"name":       "spoke-b",
							"uid":        "uid-b",
						},
						"failureMessage": "write failed: password=" + literal,
					},
				},
			},
		}},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":      "secret-app-sveltos-spoke-a",
				"namespace": "fleet",
				"ownerReferences": []any{map[string]any{
					"apiVersion": sveltos.ConfigGroup + "/v1beta1",
					"kind":       "ClusterProfile",
					"name":       "secret-app",
					"uid":        "cp-secret",
				}},
			},
			"spec": map[string]any{
				"clusterNamespace": "fleet",
				"clusterName":      "spoke-a",
				"clusterType":      "Sveltos",
			},
			"status": map[string]any{
				"failureMessage": "install failed: password=" + literal,
				"featureSummaries": []any{
					map[string]any{
						"featureID":      "Helm",
						"status":         "Failed",
						"failureMessage": longFailure,
					},
					map[string]any{
						"featureID":      "Resources",
						"status":         "Failed",
						"failureMessage": "apply failed: password=" + literal,
					},
				},
				"helmReleaseSummaries": []any{
					map[string]any{
						"releaseNamespace": "app",
						"releaseName":      "web",
						"status":           "Managing",
						"failureMessage":   "chart auth failed: password=" + literal,
					},
					map[string]any{
						"releaseNamespace": "app",
						"releaseName":      "cache",
						"status":           "Conflict",
						"conflictMessage":  "managed with password=" + literal,
					},
				},
			},
		}},
		// Unmatched ClusterSummary exercises TargetSummary.Reason redaction.
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":      "secret-app-sveltos-old",
				"namespace": "fleet",
				"ownerReferences": []any{map[string]any{
					"apiVersion": sveltos.ConfigGroup + "/v1beta1",
					"kind":       "ClusterProfile",
					"name":       "secret-app",
					"uid":        "cp-secret",
				}},
			},
			"spec": map[string]any{
				"clusterNamespace": "fleet",
				"clusterName":      "spoke-old",
				"clusterType":      "Sveltos",
			},
			"status": map[string]any{
				"failureMessage": "cleanup failed: password=" + literal,
			},
		}},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"metadata": map[string]any{
				"name":      "spoke-a",
				"namespace": "fleet",
				"uid":       "uid-a",
			},
			"status": map[string]any{
				"ready":            false,
				"connectionStatus": "Down password=" + literal,
				"version":          "v1.31.1-password=" + literal,
				"failureMessage":   "connect failed: password=" + literal,
			},
		}},
	}

	setupSveltosParityCluster(t, nil, []string{"default", "fleet"}, dynObjs)

	srv := server.New(server.Config{
		DevMode:            true,
		MCPHandler:         mcp.NewHandler(),
		MCPReadOnlyHandler: mcp.NewReadOnlyHandler(),
	})
	t.Cleanup(srv.Stop)

	session := newInMemoryMCPSession(t, srv.Handler(), "/mcp", nil)
	roSession := newInMemoryMCPSession(t, srv.Handler(), "/mcp-readonly", nil)

	cases := []struct {
		label        string
		session      *mcpsdk.ClientSession
		tool         string
		args         map[string]any
		expectMarker bool
	}{
		{
			label:        "get_resource(ClusterSummary)",
			session:      session,
			tool:         "get_resource",
			args:         map[string]any{"kind": "ClusterSummary", "group": sveltos.ConfigGroup, "namespace": "fleet", "name": "secret-app-sveltos-spoke-a", "include": "issues"},
			expectMarker: true,
		},
		{
			label:        "diagnose(ClusterSummary)",
			session:      session,
			tool:         "diagnose",
			args:         map[string]any{"kind": "ClusterSummary", "group": sveltos.ConfigGroup, "namespace": "fleet", "name": "secret-app-sveltos-spoke-a"},
			expectMarker: true,
		},
		{
			label:        "diagnose-readonly(ClusterSummary)",
			session:      roSession,
			tool:         "diagnose",
			args:         map[string]any{"kind": "ClusterSummary", "group": sveltos.ConfigGroup, "namespace": "fleet", "name": "secret-app-sveltos-spoke-a"},
			expectMarker: true,
		},
		{
			label:        "get_resource(ClusterProfile)",
			session:      session,
			tool:         "get_resource",
			args:         map[string]any{"kind": "ClusterProfile", "group": sveltos.ConfigGroup, "name": "secret-app", "include": "issues"},
			expectMarker: true,
		},
		{
			label:        "diagnose(ClusterProfile)",
			session:      session,
			tool:         "diagnose",
			args:         map[string]any{"kind": "ClusterProfile", "group": sveltos.ConfigGroup, "namespace": "_", "name": "secret-app"},
			expectMarker: true,
		},
		{
			label:   "list_resources(clustersummaries)",
			session: session,
			tool:    "list_resources",
			args:    map[string]any{"kind": "clustersummaries", "group": sveltos.ConfigGroup},
		},
		{
			label:   "list_resources(clusterprofiles)",
			session: session,
			tool:    "list_resources",
			args:    map[string]any{"kind": "clusterprofiles", "group": sveltos.ConfigGroup},
		},
		{
			label:        "list_resources(sveltosclusters)",
			session:      session,
			tool:         "list_resources",
			args:         map[string]any{"kind": "sveltosclusters", "group": sveltos.ClusterGroup},
			expectMarker: true,
		},
		{
			label:        "get_resource(SveltosCluster)",
			session:      session,
			tool:         "get_resource",
			args:         map[string]any{"kind": "SveltosCluster", "group": sveltos.ClusterGroup, "namespace": "fleet", "name": "spoke-a", "include": "issues"},
			expectMarker: true,
		},
		{
			label:        "diagnose(SveltosCluster)",
			session:      session,
			tool:         "diagnose",
			args:         map[string]any{"kind": "SveltosCluster", "group": sveltos.ClusterGroup, "namespace": "fleet", "name": "spoke-a"},
			expectMarker: true,
		},
		{
			label:        "diagnose-readonly(SveltosCluster)",
			session:      roSession,
			tool:         "diagnose",
			args:         map[string]any{"kind": "SveltosCluster", "group": sveltos.ClusterGroup, "namespace": "fleet", "name": "spoke-a"},
			expectMarker: true,
		},
	}

	for _, tc := range cases {
		raw := callMCPText(t, tc.session, tc.tool, tc.args)
		if strings.Contains(raw, literal) {
			t.Fatalf("%s leaked %q in serialized response:\n%s", tc.label, literal, raw)
		}
		if strings.Contains(raw, "boundary-secret") {
			t.Fatalf("%s leaked boundary secret prefix in serialized response", tc.label)
		}
		if tc.expectMarker && !strings.Contains(raw, "[REDACTED]") {
			t.Fatalf("%s expected [REDACTED] marker in response:\n%s", tc.label, raw)
		}
	}
}

func TestSveltosClusterRESTAndMCPParity(t *testing.T) {
	objs := server.LoadSveltosTestEKSFixture(t)
	capiObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.CAPIGroup + "/v1beta1",
		"kind":       "Cluster",
		"metadata": map[string]any{
			"name":      "capi-spoke",
			"namespace": "fleet",
			"uid":       "uid-capi-spoke",
			"labels":    map[string]any{"env": "prod"},
		},
	}}
	capiCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "capi-baseline", "uid": "uid-capi-baseline"},
		"spec":       map[string]any{"syncMode": "Continuous"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.CAPIGroup + "/v1beta1", "kind": "Cluster", "namespace": "fleet", "name": "capi-spoke"},
			},
		},
	}}
	objs = append(objs, capiObj, capiCP)
	setupSveltosParityCluster(t, nil, []string{"default", "fleet"}, objs)

	srv := server.New(server.Config{
		DevMode:            true,
		MCPHandler:         mcp.NewHandler(),
		MCPReadOnlyHandler: mcp.NewReadOnlyHandler(),
	})
	t.Cleanup(srv.Stop)

	session := newInMemoryMCPSession(t, srv.Handler(), "/mcp", nil)
	roSession := newInMemoryMCPSession(t, srv.Handler(), "/mcp-readonly", nil)

	// 1. REST overview?include=registrations vs MCP list_resources(sveltosclusters)
	var restOverview sveltos.Overview
	getRESTJSON(t, srv.Handler(), "/api/sveltos/overview?include=registrations", nil, &restOverview)
	restRegs := make(map[string]sveltos.RegistrationRow, len(restOverview.Registrations.Items))
	for _, r := range restOverview.Registrations.Items {
		if r.Ref.Kind == "SveltosCluster" {
			restRegs[r.Ref.Namespace+"/"+r.Ref.Name] = r
		}
	}

	var mcpList struct {
		Coverage        resourceapi.Coverage             `json:"coverage"`
		RelatedCoverage map[string]*resourceapi.Coverage `json:"relatedCoverage"`
		Items           []aicontext.ResourceSummary      `json:"items"`
	}
	callMCPJSON(t, session, "list_resources", map[string]any{
		"kind":  "sveltosclusters",
		"group": sveltos.ClusterGroup,
	}, &mcpList)
	if len(mcpList.Items) != 2 {
		t.Fatalf("MCP list_resources(sveltosclusters) returned %d items, want 2", len(mcpList.Items))
	}
	for _, k := range []string{"clusterprofiles", "profiles", "clustersummaries"} {
		if mcpList.RelatedCoverage[k] == nil {
			t.Fatalf("MCP list_resources(sveltosclusters) missing relatedCoverage[%q]", k)
		}
	}
	for _, item := range mcpList.Items {
		key := item.Namespace + "/" + item.Name
		want, ok := restRegs[key]
		if !ok {
			t.Fatalf("MCP sveltoscluster %s missing from REST overview", key)
		}
		if item.SveltosCluster == nil {
			t.Fatalf("MCP sveltoscluster %s missing sveltosCluster rollup", key)
		}
		got := item.SveltosCluster
		if got.Disconnected != want.Disconnected ||
			got.ConnectionStatus != want.ConnectionStatus ||
			got.Reason != want.Reason ||
			got.PullMode != want.PullMode ||
			got.ProfileCount != want.ProfileCount ||
			got.ProfilesPartial != want.ProfilesPartial ||
			got.Partial != want.Partial ||
			!reflect.DeepEqual(got.Delivery, want.Delivery) {
			t.Fatalf("MCP list_resources(sveltosclusters) %s = %+v, REST = %+v", key, got, want)
		}
	}

	// context=none omits sveltosCluster block and relatedCoverage.
	var bareList struct {
		RelatedCoverage map[string]*resourceapi.Coverage `json:"relatedCoverage"`
		Items           []aicontext.ResourceSummary      `json:"items"`
	}
	callMCPJSON(t, session, "list_resources", map[string]any{
		"kind":    "sveltosclusters",
		"group":   sveltos.ClusterGroup,
		"context": "none",
	}, &bareList)
	if len(bareList.RelatedCoverage) != 0 {
		t.Fatalf("context=none unexpectedly returned relatedCoverage: %+v", bareList.RelatedCoverage)
	}
	for _, item := range bareList.Items {
		if item.SveltosCluster != nil {
			t.Fatalf("context=none unexpectedly attached sveltosCluster on %s", item.Name)
		}
	}

	// 2. REST cluster detail vs MCP get_resource & diagnose for SveltosCluster.
	for _, name := range []string{"spoke-a", "spoke-b"} {
		var restDetail sveltos.ClusterDetail
		getRESTJSON(t, srv.Handler(), "/api/sveltos/clusters/sveltos/fleet/"+name+"?include=applied,non-targeting", nil, &restDetail)

		var mcpGet struct {
			ResourceContext resourcecontext.ResourceContext `json:"resourceContext"`
		}
		callMCPJSON(t, session, "get_resource", map[string]any{
			"kind":      "SveltosCluster",
			"group":     sveltos.ClusterGroup,
			"namespace": "fleet",
			"name":      name,
		}, &mcpGet)
		if mcpGet.ResourceContext.Sveltos == nil || mcpGet.ResourceContext.Sveltos.Cluster == nil {
			t.Fatalf("get_resource(SveltosCluster/%s) missing resourceContext.sveltos.cluster", name)
		}
		assertClusterContextMatchesREST(t, "get_resource("+name+")", mcpGet.ResourceContext.Sveltos.Cluster, restDetail)

		var mcpDiag struct {
			Sveltos *struct {
				Cluster *sveltos.ClusterDetail `json:"cluster"`
			} `json:"sveltos"`
		}
		callMCPJSON(t, roSession, "diagnose", map[string]any{
			"kind":      "SveltosCluster",
			"group":     sveltos.ClusterGroup,
			"namespace": "fleet",
			"name":      name,
		}, &mcpDiag)
		if mcpDiag.Sveltos == nil || mcpDiag.Sveltos.Cluster == nil {
			t.Fatalf("diagnose(SveltosCluster/%s) missing sveltos.cluster", name)
		}
		assertClusterContextMatchesREST(t, "diagnose("+name+")", mcpDiag.Sveltos.Cluster, restDetail)
	}

	// 3. REST cluster detail vs MCP list_resources, get_resource & diagnose for CAPI Cluster.
	var restCapi sveltos.ClusterDetail
	getRESTJSON(t, srv.Handler(), "/api/sveltos/clusters/capi/fleet/capi-spoke?include=applied,non-targeting", nil, &restCapi)

	var mcpCapiList struct {
		Coverage        resourceapi.Coverage             `json:"coverage"`
		RelatedCoverage map[string]*resourceapi.Coverage `json:"relatedCoverage"`
		Items           []aicontext.ResourceSummary      `json:"items"`
	}
	callMCPJSON(t, session, "list_resources", map[string]any{
		"kind":  "clusters",
		"group": sveltos.CAPIGroup,
	}, &mcpCapiList)
	if len(mcpCapiList.Items) != 1 || mcpCapiList.Items[0].Name != "capi-spoke" {
		t.Fatalf("MCP list_resources(CAPI clusters) = %+v, want [capi-spoke]", mcpCapiList.Items)
	}
	if mcpCapiList.Items[0].SveltosCluster == nil {
		t.Fatal("MCP list_resources(CAPI clusters) missing sveltosCluster rollup")
	}
	for _, k := range []string{"clusterprofiles", "profiles", "clustersummaries"} {
		if mcpCapiList.RelatedCoverage[k] == nil {
			t.Fatalf("MCP list_resources(CAPI clusters) missing relatedCoverage[%q]", k)
		}
	}
	gotCapiRollup := mcpCapiList.Items[0].SveltosCluster
	if gotCapiRollup.ProfileCount != restCapi.Registration.ProfileCount ||
		gotCapiRollup.UnevaluatedProfiles != restCapi.Registration.UnevaluatedProfiles ||
		!reflect.DeepEqual(gotCapiRollup.Delivery, restCapi.Registration.Delivery) {
		t.Fatalf("MCP list_resources(CAPI clusters) rollup = %+v, REST = %+v", gotCapiRollup, restCapi.Registration)
	}

	var mcpCapiGet struct {
		ResourceContext resourcecontext.ResourceContext `json:"resourceContext"`
	}
	callMCPJSON(t, session, "get_resource", map[string]any{
		"kind":      "Cluster",
		"group":     sveltos.CAPIGroup,
		"namespace": "fleet",
		"name":      "capi-spoke",
	}, &mcpCapiGet)
	if mcpCapiGet.ResourceContext.Sveltos == nil || mcpCapiGet.ResourceContext.Sveltos.Cluster == nil {
		t.Fatal("get_resource(CAPI Cluster) missing resourceContext.sveltos.cluster")
	}
	assertClusterContextMatchesREST(t, "get_resource(capi-spoke)", mcpCapiGet.ResourceContext.Sveltos.Cluster, restCapi)

	var mcpCapiDiag struct {
		Sveltos *struct {
			Cluster *sveltos.ClusterDetail `json:"cluster"`
		} `json:"sveltos"`
	}
	callMCPJSON(t, roSession, "diagnose", map[string]any{
		"kind":      "Cluster",
		"group":     sveltos.CAPIGroup,
		"namespace": "fleet",
		"name":      "capi-spoke",
	}, &mcpCapiDiag)
	if mcpCapiDiag.Sveltos == nil || mcpCapiDiag.Sveltos.Cluster == nil {
		t.Fatal("diagnose(CAPI Cluster) missing sveltos.cluster")
	}
	assertClusterContextMatchesREST(t, "diagnose(capi-spoke)", mcpCapiDiag.Sveltos.Cluster, restCapi)
}

func TestSveltosClusterAuthParity(t *testing.T) {
	objs := server.LoadSveltosTestEKSFixture(t)
	capiObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.CAPIGroup + "/v1beta1",
		"kind":       "Cluster",
		"metadata": map[string]any{
			"name":      "capi-spoke",
			"namespace": "fleet",
			"uid":       "uid-capi-spoke",
			"labels":    map[string]any{"env": "prod"},
		},
	}}
	capiCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "capi-baseline", "uid": "uid-capi-baseline"},
		"spec":       map[string]any{"syncMode": "Continuous"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.CAPIGroup + "/v1beta1", "kind": "Cluster", "namespace": "fleet", "name": "capi-spoke"},
			},
		},
	}}
	hiddenSC := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"name": "spoke-hidden", "namespace": "secret-ns", "uid": "uid-sc-hidden"},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy", "version": "v1.31.9"},
	}}
	hiddenCAPI := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.CAPIGroup + "/v1beta1",
		"kind":       "Cluster",
		"metadata":   map[string]any{"name": "capi-hidden", "namespace": "secret-ns", "uid": "uid-capi-hidden"},
	}}
	hiddenCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "hidden-targets", "uid": "uid-hidden-cp"},
		"spec":       map[string]any{"syncMode": "Continuous"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "secret-ns", "name": "spoke-hidden"},
				map[string]any{"apiVersion": sveltos.CAPIGroup + "/v1beta1", "kind": "Cluster", "namespace": "secret-ns", "name": "capi-hidden"},
			},
		},
	}}
	objs = append(objs, capiObj, capiCP, hiddenSC, hiddenCAPI, hiddenCP)

	nsListBytes, err := json.Marshal(map[string]any{
		"apiVersion": "v1",
		"kind":       "NamespaceList",
		"items": []map[string]any{
			{"metadata": map[string]any{"name": "default"}},
			{"metadata": map[string]any{"name": "fleet"}},
			{"metadata": map[string]any{"name": "secret-ns"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Authenticated caller "ns-viewer" sees namespace "fleet" (list pods) and can list
	// ClusterProfiles/Profiles, has NO exact list/get on SveltosCluster or CAPI Cluster,
	// and CANNOT see namespace "secret-ns".
	k8sClient, err := kubernetes.NewForConfig(&rest.Config{
		Host:          "https://k8s.test",
		QPS:           1000,
		Burst:         1000,
		ContentConfig: rest.ContentConfig{ContentType: "application/json"},
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch {
			case req.URL.Path == "/api/v1/namespaces":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader(nsListBytes)),
				}, nil
			case strings.Contains(req.URL.Path, "subjectaccessreviews"):
				bodyBytes, _ := io.ReadAll(req.Body)
				var sar struct {
					Spec struct {
						ResourceAttributes struct {
							Namespace string `json:"namespace"`
							Verb      string `json:"verb"`
							Group     string `json:"group"`
							Resource  string `json:"resource"`
						} `json:"resourceAttributes"`
					} `json:"spec"`
				}
				_ = json.Unmarshal(bodyBytes, &sar)
				ra := sar.Spec.ResourceAttributes
				allowed := false
				switch {
				case ra.Group == "" && ra.Resource == "pods" && ra.Namespace == "fleet":
					allowed = true
				case ra.Group == sveltos.ConfigGroup && (ra.Resource == "clusterprofiles" || ra.Resource == "profiles"):
					allowed = ra.Namespace == "" || ra.Namespace == "fleet"
				case ra.Group == sveltos.ClusterGroup && ra.Resource == "sveltosclusters":
					allowed = false
				case ra.Group == sveltos.CAPIGroup && ra.Resource == "clusters":
					allowed = false
				}
				respBytes, _ := json.Marshal(map[string]any{
					"apiVersion": "authorization.k8s.io/v1",
					"kind":       "SubjectAccessReview",
					"status":     map[string]any{"allowed": allowed},
				})
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader(respBytes)),
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"items":[]}`)),
				}, nil
			}
		}),
	})
	if err != nil {
		t.Fatal(err)
	}

	setupSveltosParityCluster(t, k8sClient, []string{"default", "fleet", "secret-ns"}, objs)

	srv := server.New(server.Config{
		DevMode:            true,
		AuthConfig:         auth.Config{Mode: "proxy", UserHeader: "X-Auth-User"},
		MCPHandler:         mcp.NewHandler(),
		MCPReadOnlyHandler: mcp.NewReadOnlyHandler(),
	})
	t.Cleanup(srv.Stop)

	headers := http.Header{"X-Auth-User": []string{"ns-viewer"}}
	session := newInMemoryMCPSession(t, srv.Handler(), "/mcp", headers)

	// --- Visible namespace ("fleet"): facts appear consistently on every REST and MCP surface ---

	var restOv sveltos.Overview
	getRESTJSON(t, srv.Handler(), "/api/sveltos/overview?include=registrations", headers, &restOv)
	restOvByKey := map[sveltos.TargetKey]sveltos.RegistrationRow{}
	for _, r := range restOv.Registrations.Items {
		if r.Ref.Namespace == "secret-ns" {
			t.Fatalf("REST overview?include=registrations leaked hidden namespace: %+v", r)
		}
		restOvByKey[r.Ref.Key()] = r
	}
	spokeAOv, ok := restOvByKey[sveltos.TargetKey{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}]
	if !ok || !spokeAOv.Registered || spokeAOv.Ready == nil || !*spokeAOv.Ready || spokeAOv.ConnectionStatus != "Healthy" {
		t.Fatalf("REST overview?include=registrations missing visible fleet/spoke-a facts: %+v", spokeAOv)
	}

	// Destination identity keeps its exact per-kind LIST gate isolated under
	// coverage["destinations"] without mutating sveltosclusters coverage.
	var restDest sveltos.Overview
	getRESTJSON(t, srv.Handler(), "/api/sveltos/overview?include=destinations", headers, &restDest)
	if restDest.Coverage["sveltosclusters"] == nil || restDest.Coverage["sveltosclusters"].Status != resourceapi.CoverageComplete {
		t.Fatalf("REST overview?include=destinations must keep sveltosclusters complete: %+v", restDest.Coverage["sveltosclusters"])
	}
	if restDest.Coverage["destinations"] == nil || len(restDest.Coverage["destinations"].Gaps) == 0 || restDest.Coverage["destinations"].Gaps[0].Code != readreason.UserForbidden {
		t.Fatalf("REST overview?include=destinations destinations coverage = %+v, want user_forbidden", restDest.Coverage["destinations"])
	}

	var restDetailSC, restDetailCAPI sveltos.ClusterDetail
	getRESTJSON(t, srv.Handler(), "/api/sveltos/clusters/sveltos/fleet/spoke-a?include=applied,non-targeting", headers, &restDetailSC)
	if !restDetailSC.Registration.Registered || restDetailSC.Registration.Ready == nil || !*restDetailSC.Registration.Ready || restDetailSC.Registration.ConnectionStatus != "Healthy" {
		t.Fatalf("REST cluster detail (SveltosCluster) missing facts in visible ns: %+v", restDetailSC.Registration)
	}
	if cov := restDetailSC.Coverage["sveltosclusters"]; cov == nil || len(cov.Gaps) == 0 || cov.Gaps[0].Code != readreason.UserForbidden {
		t.Fatalf("REST cluster detail non-targeting missing sveltosclusters user_forbidden gap: %+v", cov)
	}
	getRESTJSON(t, srv.Handler(), "/api/sveltos/clusters/capi/fleet/capi-spoke?include=applied,non-targeting", headers, &restDetailCAPI)
	if restDetailCAPI.Registration.Labels["env"] != "prod" || len(restDetailCAPI.Profiles.Items) == 0 {
		t.Fatalf("REST cluster detail (CAPI Cluster) missing facts in visible ns: %+v", restDetailCAPI)
	}
	if cov := restDetailCAPI.Coverage["clusters"]; cov == nil || len(cov.Gaps) == 0 || cov.Gaps[0].Code != readreason.UserForbidden {
		t.Fatalf("REST cluster detail non-targeting missing CAPI clusters user_forbidden gap: %+v", cov)
	}
	var genericDrawer struct {
		Sveltos *sveltos.ResourceFacts `json:"sveltos"`
	}
	getRESTJSON(t, srv.Handler(), "/api/resources/sveltosclusters/fleet/spoke-a?group="+sveltos.ClusterGroup, headers, &genericDrawer)
	if genericDrawer.Sveltos == nil || genericDrawer.Sveltos.Cluster == nil || genericDrawer.Sveltos.Cluster.ConnectionStatus != "Healthy" {
		t.Fatalf("REST generic drawer missing facts in visible ns: %+v", genericDrawer.Sveltos)
	}

	for _, tc := range []struct {
		kind, group, name string
		wantDetail        sveltos.ClusterDetail
	}{
		{"sveltosclusters", sveltos.ClusterGroup, "spoke-a", restDetailSC},
		{"clusters", sveltos.CAPIGroup, "capi-spoke", restDetailCAPI},
	} {
		var listResp struct {
			Items []aicontext.ResourceSummary `json:"items"`
		}
		callMCPJSON(t, session, "list_resources", map[string]any{
			"kind":      tc.kind,
			"group":     tc.group,
			"namespace": "fleet",
		}, &listResp)
		var found bool
		for _, item := range listResp.Items {
			if item.Name == tc.name {
				found = true
				if item.SveltosCluster == nil || item.SveltosCluster.ProfileCount != tc.wantDetail.Registration.ProfileCount {
					t.Fatalf("MCP list_resources(%s/%s) sveltosCluster = %+v, want profileCount=%d", tc.kind, tc.name, item.SveltosCluster, tc.wantDetail.Registration.ProfileCount)
				}
			}
		}
		if !found {
			t.Fatalf("MCP list_resources(%s) missing visible cluster %s", tc.kind, tc.name)
		}

		singular := "SveltosCluster"
		if tc.group == sveltos.CAPIGroup {
			singular = "Cluster"
		}
		var getResp struct {
			ResourceContext resourcecontext.ResourceContext `json:"resourceContext"`
		}
		callMCPJSON(t, session, "get_resource", map[string]any{
			"kind":      singular,
			"group":     tc.group,
			"namespace": "fleet",
			"name":      tc.name,
		}, &getResp)
		if getResp.ResourceContext.Sveltos == nil || getResp.ResourceContext.Sveltos.Cluster == nil {
			t.Fatalf("MCP get_resource(%s/%s) missing resourceContext.sveltos.cluster", singular, tc.name)
		}
		assertClusterContextMatchesREST(t, "auth get_resource("+singular+")", getResp.ResourceContext.Sveltos.Cluster, tc.wantDetail)

		var diagResp struct {
			Sveltos *struct {
				Cluster *sveltos.ClusterDetail `json:"cluster"`
			} `json:"sveltos"`
		}
		callMCPJSON(t, session, "diagnose", map[string]any{
			"kind":      singular,
			"group":     tc.group,
			"namespace": "fleet",
			"name":      tc.name,
		}, &diagResp)
		if diagResp.Sveltos == nil || diagResp.Sveltos.Cluster == nil {
			t.Fatalf("MCP diagnose(%s/%s) missing sveltos.cluster", singular, tc.name)
		}
		assertClusterContextMatchesREST(t, "auth diagnose("+singular+")", diagResp.Sveltos.Cluster, tc.wantDetail)
	}

	// --- Hidden namespace ("secret-ns"): zero facts on every REST and MCP surface ---

	for _, path := range []string{
		"/api/sveltos/clusters/sveltos/secret-ns/spoke-hidden",
		"/api/sveltos/clusters/capi/secret-ns/capi-hidden",
	} {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil)
		req.Header = headers.Clone()
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), string(readreason.ObjectNotFound)) {
			t.Fatalf("REST hidden %s = %d %s, want 404 object_not_found", path, w.Code, w.Body.String())
		}
	}

	for _, path := range []string{
		"/api/resources/sveltosclusters/secret-ns/spoke-hidden?group=" + sveltos.ClusterGroup,
		"/api/resources/clusters/secret-ns/capi-hidden?group=" + sveltos.CAPIGroup,
	} {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil)
		req.Header = headers.Clone()
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("REST generic hidden %s = %d %s, want 403", path, w.Code, w.Body.String())
		}
	}

	for _, call := range []struct {
		tool string
		args map[string]any
	}{
		{"list_resources", map[string]any{"kind": "sveltosclusters", "group": sveltos.ClusterGroup, "namespace": "secret-ns"}},
		{"list_resources", map[string]any{"kind": "clusters", "group": sveltos.CAPIGroup, "namespace": "secret-ns"}},
		{"get_resource", map[string]any{"kind": "SveltosCluster", "group": sveltos.ClusterGroup, "namespace": "secret-ns", "name": "spoke-hidden"}},
		{"get_resource", map[string]any{"kind": "Cluster", "group": sveltos.CAPIGroup, "namespace": "secret-ns", "name": "capi-hidden"}},
		{"diagnose", map[string]any{"kind": "SveltosCluster", "group": sveltos.ClusterGroup, "namespace": "secret-ns", "name": "spoke-hidden"}},
		{"diagnose", map[string]any{"kind": "Cluster", "group": sveltos.CAPIGroup, "namespace": "secret-ns", "name": "capi-hidden"}},
	} {
		res, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{
			Name:      call.tool,
			Arguments: call.args,
		})
		if err != nil {
			t.Fatalf("MCP %s(%v) transport error: %v", call.tool, call.args, err)
		}
		if !res.IsError {
			t.Fatalf("MCP %s(%v) unexpectedly succeeded for hidden namespace", call.tool, call.args)
		}
	}
}

func assertClusterContextMatchesREST(t *testing.T, label string, got *sveltos.ClusterDetail, want sveltos.ClusterDetail) {
	t.Helper()
	if !reflect.DeepEqual(got.Registration, want.Registration) {
		t.Fatalf("%s registration mismatch:\n got=%+v\nwant=%+v", label, got.Registration, want.Registration)
	}
	if got.Profiles.Total != want.Profiles.Total {
		t.Fatalf("%s profilesTotal = %d, want %d", label, got.Profiles.Total, want.Profiles.Total)
	}
	const mcpLimit = 20
	wantProfiles := want.Profiles.Items
	if len(wantProfiles) > mcpLimit {
		wantProfiles = wantProfiles[:mcpLimit]
	}
	if len(got.Profiles.Items) != len(wantProfiles) || !reflect.DeepEqual(got.Profiles.Items, wantProfiles) {
		t.Fatalf("%s profiles mismatch (len %d vs %d):\n got=%+v\nwant=%+v", label, len(got.Profiles.Items), len(wantProfiles), got.Profiles.Items, wantProfiles)
	}
	if !(len(got.Applied.Items) == 0 && len(want.Applied.Items) == 0 || reflect.DeepEqual(got.Applied.Items, want.Applied.Items)) {
		t.Fatalf("%s applied mismatch:\n got=%+v\nwant=%+v", label, got.Applied.Items, want.Applied.Items)
	}
	if !reflect.DeepEqual(got.Coverage, want.Coverage) {
		t.Fatalf("%s coverage mismatch:\n got=%+v\nwant=%+v", label, got.Coverage, want.Coverage)
	}
	if want.NonTargeting != nil && (want.NonTargeting.NextCursor == "") && !want.Partial && !got.Partial {
		var wantUnrecDisagreements []sveltos.ClusterProfileRow
		for _, nt := range want.NonTargeting.Items {
			if nt.Explanation.Disagreement {
				wantUnrecDisagreements = append(wantUnrecDisagreements, nt)
			}
		}
		var gotUnrecDisagreements []sveltos.ClusterProfileRow
		for _, d := range got.TargetingDisagreements.Items {
			if d.Explanation.Recorded != sveltos.RecordedMatch {
				gotUnrecDisagreements = append(gotUnrecDisagreements, d)
			}
		}
		if !(len(gotUnrecDisagreements) == 0 && len(wantUnrecDisagreements) == 0 || reflect.DeepEqual(gotUnrecDisagreements, wantUnrecDisagreements)) {
			t.Fatalf("%s unrecorded targeting disagreements mismatch:\n got=%+v\nwant=%+v", label, gotUnrecDisagreements, wantUnrecDisagreements)
		}
	}
}

func TestSveltosEvidencePlanRedactionAndMCPParity(t *testing.T) {
	const (
		secretToken   = "top-secret-token-value"
		valuesSecret  = "helm-values-secret-password"
		cmVisibleDiff = "replicas-from-42"
	)

	dryCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "dry-quotas", "uid": "cp-dry-uid"},
		"spec": map[string]any{
			"syncMode":   "DryRun",
			"policyRefs": []any{map[string]any{"kind": "ConfigMap", "name": "limits"}},
			"helmCharts": []any{map[string]any{"chartName": "app"}},
		},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a", "uid": "sc-a"},
			},
		},
	}}
	drySum := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"name":      "dry-quotas-sveltos-spoke-a",
			"namespace": "fleet",
			"ownerReferences": []any{map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "dry-quotas", "uid": "cp-dry-uid",
			}},
		},
		"spec": map[string]any{
			"clusterNamespace":   "fleet",
			"clusterName":        "spoke-a",
			"clusterType":        "Sveltos",
			"clusterProfileSpec": map[string]any{"syncMode": "DryRun"},
		},
		"status": map[string]any{
			"featureSummaries": []any{
				map[string]any{"featureID": "Resources", "status": "Provisioning", "failureMessage": "mode is DryRun. Nothing is reconciled"},
			},
		},
	}}
	dryRep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterReport",
		"metadata": map[string]any{
			"name":      "dry-quotas--sveltos--spoke-a",
			"namespace": "fleet",
			"labels":    map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences": []any{map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "dry-quotas", "uid": "cp-dry-uid",
			}},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a"},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{
					"action":   "Update",
					"resource": map[string]any{"kind": "Secret", "namespace": "apps", "name": "creds"},
					"message":  "--- deployed\n+++ proposed\n-  token: " + secretToken + "\n",
				},
				map[string]any{
					"action":   "Update",
					"resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "limits"},
					"message":  "--- deployed\n+++ proposed\n-  cpu: " + cmVisibleDiff + "\n",
				},
			},
			"releaseReports": []any{
				map[string]any{
					"action":           "Update Values",
					"chartName":        "app",
					"releaseNamespace": "apps",
					"message":          "--- old\n+++ new\n-  password: " + valuesSecret + "\n",
				},
			},
		},
	}}

	liveCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "apps", "uid": "cp-apps-uid"},
		"spec": map[string]any{
			"syncMode":   "ContinuousWithDriftDetection",
			"policyRefs": []any{map[string]any{"kind": "ConfigMap", "name": "app-cfg"}},
		},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a", "uid": "sc-a"},
			},
		},
	}}
	liveSum := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"name":      "apps-sveltos-spoke-a",
			"namespace": "fleet",
			"ownerReferences": []any{map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "apps", "uid": "cp-apps-uid",
			}},
		},
		"spec": map[string]any{
			"clusterNamespace": "fleet",
			"clusterName":      "spoke-a",
			"clusterType":      "Sveltos",
			"clusterProfileSpec": map[string]any{
				"syncMode":   "ContinuousWithDriftDetection",
				"policyRefs": []any{map[string]any{"kind": "ConfigMap", "name": "app-cfg"}},
			},
		},
		"status": map[string]any{
			"featureSummaries": []any{
				map[string]any{
					"featureID":       "Resources",
					"status":          "Provisioning",
					"lastAppliedTime": "2026-12-06T10:00:00Z",
					"driftHistory": map[string]any{
						"lastDetectedTime": "2026-12-06T10:05:00Z",
						"resources": []any{
							map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "app-cfg", "detectedTime": "2026-12-06T10:05:00Z"},
						},
					},
				},
			},
		},
	}}
	spokeA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet", "uid": "sc-a"},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	cfgA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterConfiguration",
		"metadata": map[string]any{
			"name":      "sveltos--spoke-a",
			"namespace": "fleet",
			"labels": map[string]any{
				"projectsveltos.io/cluster-name": "spoke-a",
				"projectsveltos.io/cluster-type": "Sveltos",
			},
		},
		"status": map[string]any{
			"clusterProfileResources": []any{
				map[string]any{
					"clusterProfileName": "apps",
					"Features": []any{
						map[string]any{
							"featureID": "Resources",
							"resources": []any{
								map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "app-cfg", "deploymentType": "Remote"},
							},
						},
						map[string]any{
							"featureID": "Helm",
							"charts": []any{
								map[string]any{"namespace": "apps", "releaseName": "web", "chartVersion": "1.2.3"},
							},
						},
					},
				},
			},
		},
	}}

	setupSveltosParityCluster(t, nil, []string{"fleet"}, []runtime.Object{dryCP, drySum, dryRep, liveCP, liveSum, spokeA, cfgA})

	srv := server.New(server.Config{
		DevMode:            true,
		MCPHandler:         mcp.NewHandler(),
		MCPReadOnlyHandler: mcp.NewReadOnlyHandler(),
	})
	t.Cleanup(srv.Stop)
	session := newInMemoryMCPSession(t, srv.Handler(), "/mcp", nil)

	// 1. DryRun plan parity & redaction across REST and MCP (ClusterReport, ClusterProfile, ClusterSummary).
	var restDry sveltos.ProfileDetail
	getRESTJSON(t, srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/dry-quotas?include=evidence,plan-overview", nil, &restDry)
	if len(restDry.PlanOverview.Items) != 1 || len(restDry.Targets.Items) != 1 || restDry.Targets.Items[0].Plan == nil {
		t.Fatalf("REST dry-quotas missing plan evidence: %+v", restDry)
	}

	rawReport := callMCPText(t, session, "get_resource", map[string]any{
		"kind": "ClusterReport", "group": sveltos.ConfigGroup, "namespace": "fleet", "name": "dry-quotas--sveltos--spoke-a",
	})
	if strings.Contains(rawReport, secretToken) || strings.Contains(rawReport, valuesSecret) || !strings.Contains(rawReport, cmVisibleDiff) {
		t.Fatalf("MCP get_resource(ClusterReport) redaction failure: %s", rawReport)
	}

	rawDryCP := callMCPText(t, session, "get_resource", map[string]any{
		"kind": "ClusterProfile", "group": sveltos.ConfigGroup, "name": "dry-quotas",
	})
	if strings.Contains(rawDryCP, secretToken) || strings.Contains(rawDryCP, valuesSecret) || !strings.Contains(rawDryCP, cmVisibleDiff) {
		t.Fatalf("MCP get_resource(dry-quotas) redaction failure: %s", rawDryCP)
	}
	var mcpDryCP struct {
		ResourceContext resourcecontext.ResourceContext `json:"resourceContext"`
	}
	if err := json.Unmarshal([]byte(rawDryCP), &mcpDryCP); err != nil {
		t.Fatal(err)
	}
	assertProfileContextMatchesREST(t, "get_resource(dry-quotas)", mcpDryCP.ResourceContext.Sveltos.Profile, restDry)

	rawDryDiag := callMCPText(t, session, "diagnose", map[string]any{
		"kind": "ClusterProfile", "group": sveltos.ConfigGroup, "namespace": "", "name": "dry-quotas",
	})
	if strings.Contains(rawDryDiag, secretToken) || strings.Contains(rawDryDiag, valuesSecret) || !strings.Contains(rawDryDiag, cmVisibleDiff) {
		t.Fatalf("MCP diagnose(dry-quotas) redaction failure: %s", rawDryDiag)
	}

	rawDrySumDiag := callMCPText(t, session, "diagnose", map[string]any{
		"kind": "ClusterSummary", "group": sveltos.ConfigGroup, "namespace": "fleet", "name": "dry-quotas-sveltos-spoke-a",
	})
	if strings.Contains(rawDrySumDiag, secretToken) || strings.Contains(rawDrySumDiag, valuesSecret) || !strings.Contains(rawDrySumDiag, cmVisibleDiff) {
		t.Fatalf("MCP diagnose(dry-quotas ClusterSummary) redaction failure: %s", rawDrySumDiag)
	}

	// 2. Continuous profile drift + applied objects parity across REST and MCP.
	var restLive sveltos.ProfileDetail
	getRESTJSON(t, srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/apps?include=evidence", nil, &restLive)
	if restLive.Delivery.DriftTargets != 1 || len(restLive.Targets.Items) != 1 || !restLive.Targets.Items[0].HasDrift || restLive.Targets.Items[0].Applied == nil || len(restLive.Targets.Items[0].Applied.Resources.Items) != 1 {
		t.Fatalf("REST live apps missing drift/applied: %+v", restLive)
	}
	var mcpLiveCP struct {
		ResourceContext resourcecontext.ResourceContext `json:"resourceContext"`
	}
	callMCPJSON(t, session, "get_resource", map[string]any{
		"kind": "ClusterProfile", "group": sveltos.ConfigGroup, "name": "apps",
	}, &mcpLiveCP)
	assertProfileContextMatchesREST(t, "get_resource(apps)", mcpLiveCP.ResourceContext.Sveltos.Profile, restLive)

	var restCluster sveltos.ClusterDetail
	getRESTJSON(t, srv.Handler(), "/api/sveltos/clusters/sveltos/fleet/spoke-a?include=applied", nil, &restCluster)
	if len(restCluster.Applied.Items) != 1 || len(restCluster.Applied.Items[0].Resources.Items) != 1 || len(restCluster.Applied.Items[0].Charts.Items) != 1 {
		t.Fatalf("REST cluster applied = %+v, want 1 group with 1 resource and 1 chart", restCluster.Applied.Items)
	}
	if restCluster.Applied.Items[0].Charts.Items[0].StorageNamespace != "apps" || restCluster.Applied.Items[0].Charts.Items[0].ReleaseName != "web" {
		t.Fatalf("REST cluster applied chart = %+v, want releaseNamespace=apps releaseName=web", restCluster.Applied.Items[0].Charts.Items[0])
	}
	var mcpCluster struct {
		ResourceContext resourcecontext.ResourceContext `json:"resourceContext"`
	}
	callMCPJSON(t, session, "get_resource", map[string]any{
		"kind": "SveltosCluster", "group": sveltos.ClusterGroup, "namespace": "fleet", "name": "spoke-a",
	}, &mcpCluster)
	assertClusterContextMatchesREST(t, "get_resource(spoke-a)", mcpCluster.ResourceContext.Sveltos.Cluster, restCluster)
	if len(mcpCluster.ResourceContext.Sveltos.Cluster.Applied.Items) != 1 || mcpCluster.ResourceContext.Sveltos.Cluster.Applied.Items[0].Charts.Items[0].StorageNamespace != "apps" {
		t.Fatalf("MCP cluster applied chart = %+v, want releaseNamespace=apps", mcpCluster.ResourceContext.Sveltos.Cluster.Applied)
	}
}

func TestSveltosTargetingRESTAndMCPParity(t *testing.T) {
	spokeA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet", "uid": "uid-sc-a", "labels": map[string]any{"env": "demo"}},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	spokeB := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"name": "spoke-b", "namespace": "fleet", "uid": "uid-sc-b", "labels": map[string]any{"env": "staging"}},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	zeroTargetCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "prod-only", "uid": "uid-prod-only"},
		"spec":       map[string]any{"syncMode": "Continuous", "clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "prod"}}},
	}}
	staleRecordedCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "stale-recorded", "uid": "uid-stale-rec"},
		"spec":       map[string]any{"syncMode": "Continuous", "clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "prod"}}},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a", "uid": "uid-sc-a"},
			},
		},
	}}
	staleUnrecordedCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "stale-unrecorded", "uid": "uid-stale-unrec"},
		"spec":       map[string]any{"syncMode": "Continuous", "clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "demo"}}},
	}}

	setupSveltosParityCluster(t, nil, []string{"default", "fleet"}, []runtime.Object{
		spokeA, spokeB, zeroTargetCP, staleRecordedCP, staleUnrecordedCP,
	})

	srv := server.New(server.Config{
		DevMode:            true,
		MCPHandler:         mcp.NewHandler(),
		MCPReadOnlyHandler: mcp.NewReadOnlyHandler(),
	})
	t.Cleanup(srv.Stop)

	session := newInMemoryMCPSession(t, srv.Handler(), "/mcp", nil)

	// 1. Profile targeting parity: REST ?explain= vs MCP get_resource & diagnose on zero-target profile.
	var restProfile sveltos.ProfileDetail
	getRESTJSON(t, srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/prod-only?explain=sveltos/fleet/spoke-a,sveltos/fleet/spoke-b", nil, &restProfile)
	if len(restProfile.Targeting.Items) != 2 || restProfile.Targeting.Total != 2 {
		t.Fatalf("REST profile targeting = %+v (total=%d), want 2", restProfile.Targeting.Items, restProfile.Targeting.Total)
	}

	var mcpProfileGet struct {
		ResourceContext resourcecontext.ResourceContext `json:"resourceContext"`
	}
	callMCPJSON(t, session, "get_resource", map[string]any{
		"kind": "ClusterProfile", "group": sveltos.ConfigGroup, "name": "prod-only",
	}, &mcpProfileGet)
	gotProf := mcpProfileGet.ResourceContext.Sveltos.Profile
	if gotProf == nil {
		t.Fatal("MCP get_resource(prod-only) missing profile context")
	}
	if !reflect.DeepEqual(gotProf.Targeting.Items, restProfile.Targeting.Items) || gotProf.Targeting.Total != restProfile.Targeting.Total {
		t.Fatalf("MCP get_resource targeting mismatch:\nMCP:  %+v (total=%d)\nREST: %+v (total=%d)",
			gotProf.Targeting.Items, gotProf.Targeting.Total,
			restProfile.Targeting.Items, restProfile.Targeting.Total)
	}

	var mcpProfileDiag struct {
		Sveltos *struct {
			Profile *sveltos.ProfileDetail `json:"profile"`
		} `json:"sveltos"`
	}
	callMCPJSON(t, session, "diagnose", map[string]any{
		"kind": "ClusterProfile", "group": sveltos.ConfigGroup, "namespace": "", "name": "prod-only",
	}, &mcpProfileDiag)
	if mcpProfileDiag.Sveltos == nil || mcpProfileDiag.Sveltos.Profile == nil ||
		!reflect.DeepEqual(mcpProfileDiag.Sveltos.Profile.Targeting.Items, restProfile.Targeting.Items) {
		t.Fatalf("MCP diagnose targeting mismatch:\nMCP:  %+v\nREST: %+v", mcpProfileDiag.Sveltos, restProfile.Targeting.Items)
	}

	// 2. Cluster targeting disagreements parity: REST (?explain= on recorded + ?include=applied,non-targeting) vs MCP.
	var restCluster sveltos.ClusterDetail
	getRESTJSON(t, srv.Handler(), "/api/sveltos/clusters/sveltos/fleet/spoke-a?include=applied,non-targeting", nil, &restCluster)
	var restRecordedExplain sveltos.ProfileDetail
	getRESTJSON(t, srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/stale-recorded?explain=sveltos/fleet/spoke-a", nil, &restRecordedExplain)
	if len(restRecordedExplain.Targeting.Items) != 1 || !restRecordedExplain.Targeting.Items[0].Disagreement {
		t.Fatalf("REST recorded explain = %+v, want 1 disagreement", restRecordedExplain.Targeting)
	}

	var mcpClusterDiag struct {
		Sveltos *struct {
			Cluster *sveltos.ClusterDetail `json:"cluster"`
		} `json:"sveltos"`
	}
	callMCPJSON(t, session, "diagnose", map[string]any{
		"kind": "SveltosCluster", "group": sveltos.ClusterGroup, "namespace": "fleet", "name": "spoke-a",
	}, &mcpClusterDiag)
	gotCluster := mcpClusterDiag.Sveltos.Cluster
	if gotCluster == nil {
		t.Fatal("MCP diagnose(spoke-a) missing cluster context")
	}
	assertClusterContextMatchesREST(t, "targeting parity diagnose(spoke-a)", gotCluster, restCluster)
	if gotCluster.TargetingDisagreements.Total != 2 || len(gotCluster.TargetingDisagreements.Items) != 2 {
		t.Fatalf("MCP disagreements = %+v (total=%d), want 2 exact",
			gotCluster.TargetingDisagreements.Items, gotCluster.TargetingDisagreements.Total)
	}
	if !reflect.DeepEqual(gotCluster.TargetingDisagreements.Items[0].Explanation, &restRecordedExplain.Targeting.Items[0]) {
		t.Fatalf("recorded disagreement explanation mismatch:\nMCP:  %+v\nREST: %+v",
			gotCluster.TargetingDisagreements.Items[0].Explanation, &restRecordedExplain.Targeting.Items[0])
	}
}

func TestSveltosMCPClusterDetailPacksLargeTargetingDisagreements(t *testing.T) {
	cluster := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet", "uid": "uid-spoke-a"},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	values := make([]any, 56)
	for i := range values {
		values[i] = fmt.Sprintf("%02d-%s", i, strings.Repeat("long-", 11)+"value")
	}
	expressions := make([]any, 400)
	for i := range expressions {
		expressions[i] = map[string]any{"key": fmt.Sprintf("example.io/label-%03d", i), "operator": "In", "values": values}
	}
	matching := map[string]any{
		"apiVersion": cluster.GetAPIVersion(), "kind": cluster.GetKind(), "namespace": cluster.GetNamespace(),
		"name": cluster.GetName(), "uid": string(cluster.GetUID()),
	}
	objects := []runtime.Object{cluster}
	target := sveltos.Ref{Group: sveltos.ClusterGroup, Kind: cluster.GetKind(), Namespace: cluster.GetNamespace(), Name: cluster.GetName(), UID: string(cluster.GetUID())}
	wantChecks := make(map[string]int, 2)
	rawBytes := 0
	for i := range 2 {
		name := fmt.Sprintf("long-selector-%d", i)
		profile := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": name, "uid": "uid-" + name},
			"spec":       map[string]any{"syncMode": "Continuous", "clusterSelector": map[string]any{"matchExpressions": expressions}},
			"status":     map[string]any{"matchingClusters": []any{matching}},
		}}
		objects = append(objects, profile)
		fullDetail, err := sveltos.BuildProfileDetail(sveltos.ProfileDetailInput{
			Profile: profile, SveltosClusters: []*unstructured.Unstructured{cluster},
			ExplainTargets: []sveltos.TargetKey{target.Key()}, ByteBudget: 16 << 20,
			SiblingProfilesRead: sveltos.ScopeRead{ClusterComplete: true}, Redact: aicontext.RedactSecrets,
		})
		if err != nil {
			t.Fatal(err)
		}
		if fullDetail.Targeting == nil || len(fullDetail.Targeting.Items) != 1 {
			t.Fatal("fixture did not produce one targeting explanation")
		}
		explanation := fullDetail.Targeting.Items[0]
		if explanation.Checks.Truncated() {
			t.Fatal("fixture targeting checks must be untrimmed")
		}
		if !explanation.Disagreement || explanation.Checks.Total < len(expressions) {
			t.Fatalf("fixture produced %d checks and disagreement=%v", explanation.Checks.Total, explanation.Disagreement)
		}
		wantChecks[name] = explanation.Checks.Total
		wire, err := json.Marshal(explanation)
		if err != nil {
			t.Fatal(err)
		}
		rawBytes += len(wire)
	}
	if rawBytes <= sveltos.DefaultByteBudget {
		t.Fatalf("fixture explanations total %d bytes, must exceed %d", rawBytes, sveltos.DefaultByteBudget)
	}

	setupSveltosParityCluster(t, nil, []string{"fleet"}, objects)
	srv := server.New(server.Config{DevMode: true, MCPHandler: mcp.NewHandler()})
	t.Cleanup(srv.Stop)
	session := newInMemoryMCPSession(t, srv.Handler(), "/mcp", nil)
	args := map[string]any{"kind": target.Kind, "group": target.Group, "namespace": target.Namespace, "name": target.Name}
	var get struct {
		ResourceContext resourcecontext.ResourceContext `json:"resourceContext"`
	}
	callMCPJSON(t, session, "get_resource", args, &get)
	var diagnose struct {
		Sveltos *resourcecontext.SveltosContext `json:"sveltos"`
	}
	callMCPJSON(t, session, "diagnose", args, &diagnose)
	for tool, ctx := range map[string]*resourcecontext.SveltosContext{"get_resource": get.ResourceContext.Sveltos, "diagnose": diagnose.Sveltos} {
		if ctx == nil || ctx.Cluster == nil {
			t.Fatalf("%s omitted cluster context", tool)
		}
		page := ctx.Cluster.TargetingDisagreements
		if !ctx.Cluster.Partial || page.Total != 2 || len(page.Items) != 2 {
			t.Fatalf("%s disagreements = %d/%d, partial=%v, want 2/2 with clipping", tool, len(page.Items), page.Total, ctx.Cluster.Partial)
		}
		for _, row := range page.Items {
			if e := row.Explanation; e == nil || !e.Disagreement || e.Checks.Total != wantChecks[row.Profile.Name] || len(e.Checks.Items) == 0 || !e.Checks.Truncated() {
				t.Fatalf("%s lost the disagreement or check counts for %s", tool, row.Profile.Name)
			}
		}
	}
}

func TestSveltosDryRunPlanConflictParity(t *testing.T) {
	spokeA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet", "uid": "uid-sc-a"},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	cpUID := "uid-guardrails-next"
	dryCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "guardrails-next", "uid": cpUID},
		"spec": map[string]any{
			"syncMode":   "DryRun",
			"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "sveltos-fixtures", "name": "guardrails"}},
		},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a", "uid": "uid-sc-a"},
			},
		},
	}}
	drySum := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"name": "guardrails-next-sveltos-spoke-a", "namespace": "fleet",
			"ownerReferences": []any{map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "guardrails-next", "uid": cpUID,
			}},
		},
		"spec": map[string]any{
			"clusterNamespace": "fleet", "clusterName": "spoke-a", "clusterType": "Sveltos",
			"clusterProfileSpec": map[string]any{
				"syncMode":   "DryRun",
				"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "sveltos-fixtures", "name": "guardrails"}},
			},
		},
		"status": map[string]any{
			"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioning"}},
		},
	}}
	conflictRep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterReport",
		"metadata": map[string]any{
			"name": "guardrails-next--sveltos--spoke-a", "namespace": "fleet",
			"labels": map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences": []any{map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "guardrails-next", "uid": cpUID,
			}},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a"},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{
					"action":   "Conflict",
					"message":  "A conflict was detected while deploying resource ConfigMap:platform-guardrails/guardrails.",
					"resource": map[string]any{"kind": "ConfigMap", "namespace": "platform-guardrails", "name": "guardrails"},
				},
			},
		},
	}}

	setupSveltosParityCluster(t, nil, []string{"default", "fleet"}, []runtime.Object{spokeA, dryCP, drySum, conflictRep})

	srv := server.New(server.Config{
		DevMode:            true,
		MCPHandler:         mcp.NewHandler(),
		MCPReadOnlyHandler: mcp.NewReadOnlyHandler(),
	})
	t.Cleanup(srv.Stop)
	session := newInMemoryMCPSession(t, srv.Handler(), "/mcp", nil)

	wantReason := "ConfigMap platform-guardrails/guardrails would conflict with another profile"

	// 1. REST overview (profiles + registrations).
	var restOverview sveltos.Overview
	getRESTJSON(t, srv.Handler(), "/api/sveltos/overview?include=profiles,registrations", nil, &restOverview)
	if len(restOverview.Profiles.Items) != 1 || restOverview.Profiles.Items[0].Delivery.State != sveltos.StateWouldConflict || restOverview.Profiles.Items[0].Delivery.Counts.WouldConflict != 1 {
		t.Fatalf("REST overview profiles = %+v, want wouldConflict (1)", restOverview.Profiles.Items)
	}
	if len(restOverview.Registrations.Items) != 1 || restOverview.Registrations.Items[0].Delivery == nil || restOverview.Registrations.Items[0].Delivery.Counts.WouldConflict != 1 {
		t.Fatalf("REST overview registrations = %+v, want wouldConflict=1", restOverview.Registrations.Items)
	}

	// 2. REST profile detail (default request without include=evidence/plan-overview, as the drawer and profile page call it).
	var restProfile sveltos.ProfileDetail
	getRESTJSON(t, srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/guardrails-next", nil, &restProfile)
	if restProfile.Delivery.State != sveltos.StateWouldConflict || restProfile.Delivery.Counts.WouldConflict != 1 || len(restProfile.Targets.Items) != 1 || restProfile.Targets.Items[0].State != sveltos.StateWouldConflict || restProfile.Targets.Items[0].Reason != wantReason {
		t.Fatalf("REST profile detail = delivery=%+v targets=%+v", restProfile.Delivery, restProfile.Targets)
	}

	// 3. REST cluster detail.
	var restCluster sveltos.ClusterDetail
	getRESTJSON(t, srv.Handler(), "/api/sveltos/clusters/sveltos/fleet/spoke-a", nil, &restCluster)
	if len(restCluster.Profiles.Items) != 1 || restCluster.Profiles.Items[0].Delivery.State != sveltos.StateWouldConflict || restCluster.Profiles.Items[0].Delivery.Reason != wantReason {
		t.Fatalf("REST cluster detail profiles = %+v, want wouldConflict with %q", restCluster.Profiles.Items, wantReason)
	}

	// 4. MCP list_resources (clusterprofiles + sveltosclusters) agrees with REST overview.
	var mcpProfiles struct {
		Items []aicontext.ResourceSummary `json:"items"`
	}
	callMCPJSON(t, session, "list_resources", map[string]any{"kind": "clusterprofiles", "group": sveltos.ConfigGroup}, &mcpProfiles)
	if len(mcpProfiles.Items) != 1 || mcpProfiles.Items[0].Sveltos == nil || mcpProfiles.Items[0].Sveltos.Delivery.State != sveltos.StateWouldConflict || mcpProfiles.Items[0].Sveltos.Delivery.Counts.WouldConflict != 1 {
		t.Fatalf("MCP list_resources(clusterprofiles) = %+v, want wouldConflict (1)", mcpProfiles.Items)
	}

	var mcpClusters struct {
		Items []aicontext.ResourceSummary `json:"items"`
	}
	callMCPJSON(t, session, "list_resources", map[string]any{"kind": "sveltosclusters", "group": sveltos.ClusterGroup}, &mcpClusters)
	if len(mcpClusters.Items) != 1 || mcpClusters.Items[0].SveltosCluster == nil || mcpClusters.Items[0].SveltosCluster.Delivery == nil || mcpClusters.Items[0].SveltosCluster.Delivery.Counts.WouldConflict != 1 {
		t.Fatalf("MCP list_resources(sveltosclusters) = %+v, want wouldConflict=1", mcpClusters.Items)
	}

	// 5. MCP get_resource on ClusterProfile and SveltosCluster agrees with REST detail.
	var mcpProfileGet struct {
		ResourceContext resourcecontext.ResourceContext `json:"resourceContext"`
	}
	callMCPJSON(t, session, "get_resource", map[string]any{"kind": "ClusterProfile", "group": sveltos.ConfigGroup, "name": "guardrails-next"}, &mcpProfileGet)
	gotProf := mcpProfileGet.ResourceContext.Sveltos.Profile
	if gotProf == nil || gotProf.Delivery.State != sveltos.StateWouldConflict || len(gotProf.Targets.Items) != 1 || gotProf.Targets.Items[0].State != sveltos.StateWouldConflict || gotProf.Targets.Items[0].Reason != wantReason {
		t.Fatalf("MCP get_resource(ClusterProfile) = %+v, want wouldConflict with %q", gotProf, wantReason)
	}

	var mcpClusterGet struct {
		ResourceContext resourcecontext.ResourceContext `json:"resourceContext"`
	}
	callMCPJSON(t, session, "get_resource", map[string]any{"kind": "SveltosCluster", "group": sveltos.ClusterGroup, "namespace": "fleet", "name": "spoke-a"}, &mcpClusterGet)
	gotCluster := mcpClusterGet.ResourceContext.Sveltos.Cluster
	if gotCluster == nil || len(gotCluster.Profiles.Items) != 1 || gotCluster.Profiles.Items[0].Delivery.State != sveltos.StateWouldConflict || gotCluster.Profiles.Items[0].Delivery.Reason != wantReason {
		t.Fatalf("MCP get_resource(SveltosCluster) = %+v, want wouldConflict with %q", gotCluster, wantReason)
	}

	// 6. Live Issues omits DryRun previews (SveltosWouldConflict stays on board/plan/detail surfaces).
	var restIssues struct {
		Issues []struct {
			Reason   string `json:"reason"`
			Category string `json:"category"`
			Message  string `json:"message"`
		} `json:"issues"`
	}
	getRESTJSON(t, srv.Handler(), "/api/issues", nil, &restIssues)
	for _, iss := range restIssues.Issues {
		if iss.Reason == "SveltosWouldConflict" {
			t.Fatalf("REST /api/issues unexpectedly emitted DryRun preview %+v", iss)
		}
	}
}

func TestSveltosMCPDiagnoseTargetAndCombinedBudget(t *testing.T) {
	spokeA := map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"}
	spokeB := map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-b"}

	scA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"namespace": "fleet", "name": "spoke-a", "uid": "sc-a"},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	scB := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"namespace": "fleet", "name": "spoke-b", "uid": "sc-b"},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}

	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "podinfo", "uid": "cp-pod-1"},
		"spec":       map[string]any{"syncMode": "Continuous"},
		"status":     map[string]any{"matchingClusters": []any{spokeA, spokeB}},
	}}
	sumA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"namespace": "fleet",
			"name":      "podinfo-sveltos-spoke-a",
			"uid":       "sum-a",
			"ownerReferences": []any{map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1",
				"kind":       "ClusterProfile",
				"name":       "podinfo",
				"uid":        "cp-pod-1",
			}},
		},
		"spec": map[string]any{
			"clusterNamespace":   "fleet",
			"clusterName":        "spoke-a",
			"clusterType":        "Sveltos",
			"clusterProfileSpec": map[string]any{"syncMode": "Continuous"},
		},
		"status": map[string]any{
			"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioned"}},
		},
	}}

	manyRefs := make([]any, 65)
	for i := range manyRefs {
		manyRefs[i] = map[string]any{
			"apiVersion": sveltos.ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"namespace":  "fleet",
			"name":       fmt.Sprintf("spoke-%03d", i),
		}
	}
	cpBig := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "big-fleet", "uid": "cp-big-1"},
		"spec":       map[string]any{"syncMode": "Continuous"},
		"status": map[string]any{
			"matchingClusters": manyRefs,
			"updatedClusters":  map[string]any{"clusters": manyRefs},
			"updatingClusters": map[string]any{"clusters": manyRefs},
		},
	}}

	// Seed a real Deployment in fleet to verify diagnose(Deployment, target=...) succeeds identically to without target.
	replicas := int32(1)
	k8sClient := fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web-app", Namespace: "fleet"},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web-app"}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "web-app"}},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "web", Image: "nginx:1.27"}}},
				},
			},
			Status: appsv1.DeploymentStatus{Replicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
		},
	)

	// Heavy-evidence DryRun ClusterProfile with large diffs and an active halted rollout wave
	// so diagnose's combined 64 KiB budget trimmer is guaranteed to fire.
	heavyDyn := []runtime.Object{scA, scB, cp, sumA, cpBig}
	heavyRefs := make([]any, 0, 20)
	for i := range 20 {
		name := fmt.Sprintf("heavy-%02d", i)
		ref := map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": name, "uid": "sc-" + name}
		heavyRefs = append(heavyRefs, ref)
		heavyDyn = append(heavyDyn, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
			"metadata": map[string]any{"namespace": "fleet", "name": name, "uid": "sc-" + name},
			"status":   map[string]any{"ready": true, "connectionStatus": "Healthy"},
		}})
		featStatus := "Provisioned"
		featMsg := ""
		if i == 0 {
			featStatus = "Failed"
			featMsg = "health check failed: " + strings.Repeat("x", 200)
		}
		heavyDyn = append(heavyDyn, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
			"metadata": map[string]any{
				"namespace": "fleet", "name": "heavy-profile-sveltos-" + name,
				"ownerReferences": []any{map[string]any{
					"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "heavy-profile", "uid": "cp-heavy-1",
				}},
			},
			"spec": map[string]any{
				"clusterNamespace": "fleet", "clusterName": name, "clusterType": "Sveltos",
				"clusterProfileSpec": map[string]any{"syncMode": "DryRun", "maxUpdate": int64(1)},
			},
			"status": map[string]any{
				"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": featStatus, "failureMessage": featMsg}},
			},
		}})
		repEntries := make([]any, 0, 12)
		for j := range 12 {
			repEntries = append(repEntries, map[string]any{
				"action":   "Update",
				"resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": fmt.Sprintf("cfg-%02d-%02d", i, j)},
				"message":  "--- deployed\n+++ proposed\n" + strings.Repeat(fmt.Sprintf("+ line-%02d-%02d: payload-data\n", i, j), 60),
			})
		}
		heavyDyn = append(heavyDyn, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterReport",
			"metadata": map[string]any{
				"namespace": "fleet", "name": "heavy-profile--sveltos--" + name,
				"labels": map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
				"ownerReferences": []any{map[string]any{
					"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "heavy-profile", "uid": "cp-heavy-1",
				}},
			},
			"spec":   map[string]any{"clusterNamespace": "fleet", "clusterName": name, "clusterType": "Sveltos"},
			"status": map[string]any{"resourceReports": repEntries},
		}})
	}
	cpHeavy := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "heavy-profile", "uid": "cp-heavy-1"},
		"spec":     map[string]any{"syncMode": "DryRun", "maxUpdate": int64(1)},
		"status": map[string]any{
			"matchingClusters": heavyRefs,
			"updatingClusters": map[string]any{"clusters": []any{heavyRefs[0]}},
		},
	}}
	heavyDyn = append(heavyDyn, cpHeavy)

	setupSveltosParityCluster(t, nil, []string{"default", "fleet"}, heavyDyn)
	if err := k8s.InitTestResourceCache(k8sClient); err != nil {
		t.Fatalf("init typed cache with Deployment: %v", err)
	}

	srv := server.New(server.Config{
		DevMode:            true,
		MCPHandler:         mcp.NewHandler(),
		MCPReadOnlyHandler: mcp.NewReadOnlyHandler(),
	})
	t.Cleanup(srv.Stop)
	handler := srv.Handler()

	// 1. REST vs MCP diagnose(target=...) selectedTarget parity.
	var restDet sveltos.ProfileDetail
	getRESTJSON(t, handler, "/api/sveltos/profiles/clusterprofiles/_/podinfo?target=sveltos/fleet/spoke-a&explain=sveltos/fleet/spoke-a&include=evidence", nil, &restDet)
	if restDet.SelectedTarget == nil || restDet.SelectedTarget.Membership != sveltos.MembershipActive {
		t.Fatalf("REST selectedTarget = %+v, want active", restDet.SelectedTarget)
	}

	session := newInMemoryMCPSession(t, handler, "/mcp", nil)
	var mcpDiag struct {
		Sveltos *struct {
			Profile *sveltos.ProfileDetail `json:"profile"`
		} `json:"sveltos"`
	}
	callMCPJSON(t, session, "diagnose", map[string]any{
		"kind":      "ClusterProfile",
		"group":     sveltos.ConfigGroup,
		"namespace": "_",
		"name":      "podinfo",
		"target":    "sveltos/fleet/spoke-a",
	}, &mcpDiag)
	if mcpDiag.Sveltos == nil || mcpDiag.Sveltos.Profile == nil || mcpDiag.Sveltos.Profile.SelectedTarget == nil {
		t.Fatalf("MCP diagnose(target) missing selectedTarget: %+v", mcpDiag.Sveltos)
	}
	if !reflect.DeepEqual(mcpDiag.Sveltos.Profile.SelectedTarget, restDet.SelectedTarget) {
		t.Fatalf("REST vs MCP diagnose selectedTarget mismatch:\n got=%+v\nwant=%+v", mcpDiag.Sveltos.Profile.SelectedTarget, restDet.SelectedTarget)
	}

	// 2. Malformed target on Sveltos profile returns tool error; ignored on non-Sveltos kind.
	badRes, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{
		Name: "diagnose",
		Arguments: map[string]any{
			"kind":      "ClusterProfile",
			"group":     sveltos.ConfigGroup,
			"namespace": "_",
			"name":      "podinfo",
			"target":    "malformed-target-key",
		},
	})
	if err != nil {
		t.Fatalf("MCP diagnose malformed target transport err: %v", err)
	}
	if !badRes.IsError {
		t.Fatalf("MCP diagnose malformed target unexpectedly succeeded: %+v", badRes)
	}

	// Non-Sveltos kind (real Deployment) succeeds with and without target and produces identical diagnosis.
	var depWithout, depWith map[string]any
	callMCPJSON(t, session, "diagnose", map[string]any{
		"kind":      "Deployment",
		"namespace": "fleet",
		"name":      "web-app",
	}, &depWithout)
	callMCPJSON(t, session, "diagnose", map[string]any{
		"kind":      "Deployment",
		"namespace": "fleet",
		"name":      "web-app",
		"target":    "ignored-for-non-sveltos",
	}, &depWith)
	if !reflect.DeepEqual(depWithout, depWith) {
		t.Fatalf("diagnose(Deployment) differed with target arg:\nwithout=%+v\nwith=%+v", depWithout, depWith)
	}

	// 3. diagnose caps status.matchingClusters / updatedClusters / updatingClusters to 50 and enforces combined 64 KiB budget;
	// get_resource(context="none") stays un-budgeted.
	var bigDiag struct {
		Resource map[string]any  `json:"resource"`
		Sveltos  json.RawMessage `json:"sveltos"`
	}
	callMCPJSON(t, session, "diagnose", map[string]any{
		"kind":      "ClusterProfile",
		"group":     sveltos.ConfigGroup,
		"namespace": "_",
		"name":      "big-fleet",
	}, &bigDiag)
	status, _ := bigDiag.Resource["status"].(map[string]any)
	if status == nil {
		t.Fatalf("big-fleet diagnose missing resource.status: %+v", bigDiag.Resource)
	}
	mc, _ := status["matchingClusters"].([]any)
	if len(mc) != 50 || status["matchingClustersTotal"] != float64(65) || status["matchingClustersTruncated"] != true {
		t.Fatalf("big-fleet matchingClusters cap = len:%d total:%v trunc:%v", len(mc), status["matchingClustersTotal"], status["matchingClustersTruncated"])
	}
	for _, field := range []string{"updatedClusters", "updatingClusters"} {
		obj, _ := status[field].(map[string]any)
		arr, _ := obj["clusters"].([]any)
		if len(arr) != 50 || status[field+"Total"] != float64(65) || status[field+"Truncated"] != true {
			t.Fatalf("big-fleet %s cap = len:%d total:%v trunc:%v", field, len(arr), status[field+"Total"], status[field+"Truncated"])
		}
	}
	resBytes, _ := json.Marshal(bigDiag.Resource)
	if combined := len(resBytes) + len(bigDiag.Sveltos); combined > 65536 {
		t.Fatalf("big-fleet combined resource+sveltos = %d bytes, exceeds 64 KiB budget", combined)
	}

	var rawGet map[string]any
	callMCPJSON(t, session, "get_resource", map[string]any{
		"kind":    "ClusterProfile",
		"group":   sveltos.ConfigGroup,
		"name":    "big-fleet",
		"context": "none",
	}, &rawGet)
	rawStatus, _ := rawGet["status"].(map[string]any)
	rawMC, _ := rawStatus["matchingClusters"].([]any)
	if len(rawMC) != 65 {
		t.Fatalf("get_resource(context=none) matchingClusters len = %d, want un-budgeted 65", len(rawMC))
	}

	// 4. Heavy-evidence profile forces the combined 64 KiB budget trimmer to fire
	// while keeping resource+sveltos <= 64 KiB and preserving RolloutHaltedBy + selectedTarget.
	var heavyDiag struct {
		Resource map[string]any `json:"resource"`
		Sveltos  *struct {
			Profile *sveltos.ProfileDetail `json:"profile"`
		} `json:"sveltos"`
	}
	callMCPJSON(t, session, "diagnose", map[string]any{
		"kind":      "ClusterProfile",
		"group":     sveltos.ConfigGroup,
		"namespace": "_",
		"name":      "heavy-profile",
		"target":    "sveltos/fleet/heavy-00",
	}, &heavyDiag)
	if heavyDiag.Sveltos == nil || heavyDiag.Sveltos.Profile == nil {
		t.Fatal("heavy-profile diagnose missing sveltos.profile")
	}
	heavyBudgetBytes, _ := json.Marshal(map[string]any{"resource": heavyDiag.Resource, "sveltos": heavyDiag.Sveltos})
	if len(heavyBudgetBytes) > 65536 {
		t.Fatalf("heavy-profile resource+sveltos = %d bytes, exceeds 64 KiB budget", len(heavyBudgetBytes))
	}
	if !heavyDiag.Sveltos.Profile.Partial {
		t.Fatalf("expected budget bound to mark heavy-profile partial=true, got %+v", heavyDiag.Sveltos.Profile)
	}
	if len(heavyDiag.Sveltos.Profile.Delivery.RolloutHaltedBy) != 1 || heavyDiag.Sveltos.Profile.Delivery.RolloutHaltedBy[0].Name != "heavy-00" {
		t.Fatalf("heavy-profile budget trimmer dropped priority-1 RolloutHaltedBy: %+v", heavyDiag.Sveltos.Profile.Delivery)
	}
	if heavyDiag.Sveltos.Profile.SelectedTarget == nil || heavyDiag.Sveltos.Profile.SelectedTarget.Membership != sveltos.MembershipActive {
		t.Fatalf("heavy-profile budget trimmer lost selectedTarget: %+v", heavyDiag.Sveltos.Profile.SelectedTarget)
	}
}

func newParitySARClient(t *testing.T, namespaces []string, allow func(user, group, resource, namespace, verb string) bool) *kubernetes.Clientset {
	t.Helper()
	nsItems := make([]corev1.Namespace, 0, len(namespaces))
	for _, ns := range namespaces {
		nsItems = append(nsItems, corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	}
	nsListBytes, err := json.Marshal(corev1.NamespaceList{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "NamespaceList"},
		Items:    nsItems,
	})
	if err != nil {
		t.Fatal(err)
	}
	client, err := kubernetes.NewForConfig(&rest.Config{
		Host:  "https://k8s.test",
		QPS:   1000,
		Burst: 1000,
		ContentConfig: rest.ContentConfig{
			ContentType: "application/json",
		},
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch {
			case req.URL.Path == "/api/v1/namespaces":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader(nsListBytes)),
				}, nil
			case strings.Contains(req.URL.Path, "subjectaccessreviews"):
				bodyBytes, _ := io.ReadAll(req.Body)
				var sar struct {
					Spec struct {
						User               string `json:"user"`
						ResourceAttributes struct {
							Group     string `json:"group"`
							Resource  string `json:"resource"`
							Namespace string `json:"namespace"`
							Verb      string `json:"verb"`
						} `json:"resourceAttributes"`
					} `json:"spec"`
				}
				_ = json.Unmarshal(bodyBytes, &sar)
				user := sar.Spec.User
				if user == "" {
					user = req.Header.Get("Impersonate-User")
				}
				ra := sar.Spec.ResourceAttributes
				allowed := allow(user, ra.Group, ra.Resource, ra.Namespace, ra.Verb)
				respBytes, _ := json.Marshal(map[string]any{
					"apiVersion": "authorization.k8s.io/v1", "kind": "SubjectAccessReview",
					"status": map[string]any{"allowed": allowed},
				})
				return &http.Response{
					StatusCode: http.StatusCreated,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader(respBytes)),
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"apiVersion":"v1","kind":"List","items":[]}`)),
				}, nil
			}
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestSveltosMCPDiagnoseHiddenStatusProjection(t *testing.T) {
	runDiag := func(withHidden bool) ([]byte, map[string]any) {
		nsList := []string{"fleet"}
		fleetRef := map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a", "uid": "sc-a"}
		matching := []any{fleetRef}
		dynObjs := []runtime.Object{
			&unstructured.Unstructured{Object: map[string]any{
				"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
				"metadata": map[string]any{"namespace": "fleet", "name": "spoke-a", "uid": "sc-a"},
				"status":   map[string]any{"ready": true, "connectionStatus": "Healthy"},
			}},
			&unstructured.Unstructured{Object: map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
				"metadata": map[string]any{
					"namespace": "fleet", "name": "shared-cp-sveltos-spoke-a",
					"ownerReferences": []any{map[string]any{
						"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "shared-cp", "uid": "cp-shared",
					}},
				},
				"spec":   map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a", "clusterType": "Sveltos"},
				"status": map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioned"}}},
			}},
		}
		if withHidden {
			for i := range 10 {
				hns := fmt.Sprintf("secret-ns-%02d", i)
				nsList = append(nsList, hns)
				matching = append(matching, map[string]any{
					"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
					"namespace": hns, "name": fmt.Sprintf("hidden-%02d", i), "uid": fmt.Sprintf("sc-h-%02d", i),
				})
			}
		}
		dynObjs = append(dynObjs, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
			"metadata": map[string]any{
				"name": "shared-cp", "uid": "cp-shared",
				"creationTimestamp": "2026-12-01T00:00:00Z",
			},
			"spec": map[string]any{"syncMode": "Continuous"},
			"status": map[string]any{
				"matchingClusters": matching,
				"updatedClusters":  map[string]any{"clusters": matching},
			},
		}})

		k8sClient := newParitySARClient(t, nsList, func(_, group, resource, namespace, _ string) bool {
			return (group == sveltos.ConfigGroup && resource == "clusterprofiles" && namespace == "") ||
				namespace == "fleet"
		})
		setupSveltosParityCluster(t, k8sClient, nsList, dynObjs)
		srv := server.New(server.Config{
			DevMode: true,
			AuthConfig: auth.Config{
				Mode: "proxy", Secret: "test-secret",
				UserHeader: "X-Forwarded-User", GroupsHeader: "X-Forwarded-Groups",
			},
			MCPHandler:         mcp.NewHandler(),
			MCPReadOnlyHandler: mcp.NewReadOnlyHandler(),
		})
		t.Cleanup(srv.Stop)

		headers := http.Header{"X-Forwarded-User": {"fleet-reader"}}
		session := newInMemoryMCPSession(t, srv.Handler(), "/mcp", headers)
		var out map[string]any
		callMCPJSON(t, session, "diagnose", map[string]any{
			"kind": "ClusterProfile", "group": sveltos.ConfigGroup, "namespace": "_", "name": "shared-cp",
		}, &out)
		b, _ := json.Marshal(out)
		return b, out
	}

	rawA, _ := runDiag(false)
	rawB, outB := runDiag(true)
	if !bytes.Equal(rawA, rawB) {
		t.Fatalf("MCP diagnose diverged with hidden targets:\nA=%s\nB=%s", rawA, rawB)
	}
	if strings.Contains(string(rawB), "secret-ns-") {
		t.Fatalf("MCP diagnose leaked hidden namespace: %s", rawB)
	}
	resMap, _ := outB["resource"].(map[string]any)
	status, _ := resMap["status"].(map[string]any)
	if status["clusterRefsScope"] != "visible_namespaces_only" || status["matchingClustersTotal"] != float64(1) {
		t.Fatalf("MCP diagnose resource.status = %+v, want clusterRefsScope=visible_namespaces_only total=1", status)
	}
}

func TestSveltosRolloutSplitPermissionParityAcrossRESTAndMCP(t *testing.T) {
	canaryRef := map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "canary", "name": "canary-a", "uid": "sc-canary-a"}
	prodRef := map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "production", "name": "prod-a", "uid": "sc-prod-a"}

	dynObjs := []runtime.Object{
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
			"metadata": map[string]any{"namespace": "canary", "name": "canary-a", "uid": "sc-canary-a"},
			"status":   map[string]any{"ready": true, "connectionStatus": "Healthy"},
		}},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
			"metadata": map[string]any{"namespace": "production", "name": "prod-a", "uid": "sc-prod-a"},
			"status":   map[string]any{"ready": true, "connectionStatus": "Healthy"},
		}},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
			"metadata": map[string]any{"name": "canary-rollout", "uid": "cp-roll-1"},
			"spec":     map[string]any{"syncMode": "Continuous", "maxUpdate": int64(1)},
			"status": map[string]any{
				"matchingClusters": []any{canaryRef, prodRef},
				"updatingClusters": map[string]any{"clusters": []any{canaryRef}},
			},
		}},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
			"metadata": map[string]any{
				"namespace": "canary", "name": "canary-rollout-sveltos-canary-a",
				"ownerReferences": []any{map[string]any{
					"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "canary-rollout", "uid": "cp-roll-1",
				}},
			},
			"spec":   map[string]any{"clusterNamespace": "canary", "clusterName": "canary-a", "clusterType": "Sveltos"},
			"status": map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioning"}}},
		}},
	}

	k8sClient := newParitySARClient(t, []string{"canary", "production"}, func(_, group, resource, namespace, verb string) bool {
		switch {
		case group == sveltos.ClusterGroup && resource == "sveltosclusters" && verb == "list":
			return false
		case group == sveltos.ConfigGroup && resource == "clusterprofiles" && namespace == "":
			return true
		case namespace == "canary" || namespace == "production":
			return true
		default:
			return false
		}
	})
	setupSveltosParityCluster(t, k8sClient, []string{"canary", "production"}, dynObjs)
	srv := server.New(server.Config{
		DevMode: true,
		AuthConfig: auth.Config{
			Mode: "proxy", Secret: "test-secret",
			UserHeader: "X-Forwarded-User", GroupsHeader: "X-Forwarded-Groups",
		},
		MCPHandler:         mcp.NewHandler(),
		MCPReadOnlyHandler: mcp.NewReadOnlyHandler(),
	})
	t.Cleanup(srv.Stop)

	headers := http.Header{"X-Forwarded-User": {"split-rollout-user"}}
	session := newInMemoryMCPSession(t, srv.Handler(), "/mcp", headers)

	// 1. REST profile detail: prod-a must stay pending without rollout position or canary leakage.
	var restProf sveltos.ProfileDetail
	getRESTJSON(t, srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/canary-rollout", headers, &restProf)
	var restProd *sveltos.TargetDetail
	for i := range restProf.Targets.Items {
		if restProf.Targets.Items[i].Ref.Name == "prod-a" {
			restProd = &restProf.Targets.Items[i]
		}
	}
	if restProd == nil || restProd.State != sveltos.StateNotStarted || restProd.RolloutPosition != "" || strings.Contains(restProd.Reason, "canary") {
		t.Fatalf("REST profile detail prod-a = %+v, want pending without rollout position or canary leakage", restProd)
	}

	// 2. REST cluster detail: matches REST profile detail.
	var restCluster sveltos.ClusterDetail
	getRESTJSON(t, srv.Handler(), "/api/sveltos/clusters/sveltos/production/prod-a", headers, &restCluster)
	if len(restCluster.Profiles.Items) != 1 || restCluster.Profiles.Items[0].Delivery.State != sveltos.StateNotStarted || restCluster.Profiles.Items[0].Delivery.RolloutPosition != "" || strings.Contains(restCluster.Profiles.Items[0].Delivery.Reason, "canary") {
		t.Fatalf("REST cluster detail profiles = %+v, want pending without rollout position or canary leakage", restCluster.Profiles.Items)
	}

	// 3. MCP diagnose(ClusterProfile): matches REST profile detail.
	var mcpProfDiag struct {
		Sveltos *struct {
			Profile *sveltos.ProfileDetail `json:"profile"`
		} `json:"sveltos"`
	}
	callMCPJSON(t, session, "diagnose", map[string]any{
		"kind": "ClusterProfile", "group": sveltos.ConfigGroup, "namespace": "_", "name": "canary-rollout",
	}, &mcpProfDiag)
	var mcpProd *sveltos.TargetDetail
	for i := range mcpProfDiag.Sveltos.Profile.Targets.Items {
		if mcpProfDiag.Sveltos.Profile.Targets.Items[i].Ref.Name == "prod-a" {
			mcpProd = &mcpProfDiag.Sveltos.Profile.Targets.Items[i]
		}
	}
	if mcpProd == nil || mcpProd.State != sveltos.StateNotStarted || mcpProd.RolloutPosition != "" || strings.Contains(mcpProd.Reason, "canary") {
		t.Fatalf("MCP profile diagnose prod-a = %+v, want pending without rollout position or canary leakage", mcpProd)
	}

	// 4. MCP diagnose(SveltosCluster): matches REST cluster detail.
	var mcpClusterDiag struct {
		Sveltos *struct {
			Cluster *sveltos.ClusterDetail `json:"cluster"`
		} `json:"sveltos"`
	}
	callMCPJSON(t, session, "diagnose", map[string]any{
		"kind": "SveltosCluster", "group": sveltos.ClusterGroup, "namespace": "production", "name": "prod-a",
	}, &mcpClusterDiag)
	if len(mcpClusterDiag.Sveltos.Cluster.Profiles.Items) != 1 ||
		mcpClusterDiag.Sveltos.Cluster.Profiles.Items[0].Delivery.State != sveltos.StateNotStarted ||
		mcpClusterDiag.Sveltos.Cluster.Profiles.Items[0].Delivery.RolloutPosition != "" ||
		strings.Contains(mcpClusterDiag.Sveltos.Cluster.Profiles.Items[0].Delivery.Reason, "canary") {
		t.Fatalf("MCP cluster diagnose profiles = %+v, want pending without rollout position or canary leakage", mcpClusterDiag.Sveltos.Cluster.Profiles.Items)
	}
}

func TestSveltosRolloutParityDestinationOnlyGrantAndNamespaceFilter(t *testing.T) {
	canaryRef := map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "canary", "name": "canary-a", "uid": "sc-can-1"}
	prodRef := map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "production", "name": "prod-a", "uid": "sc-prod-1"}
	dynObjs := []runtime.Object{
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
			"metadata": map[string]any{"namespace": "canary", "name": "canary-a", "uid": "sc-can-1"},
			"status":   map[string]any{"ready": true},
		}},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
			"metadata": map[string]any{"namespace": "production", "name": "prod-a", "uid": "sc-prod-1"},
			"status":   map[string]any{"ready": true},
		}},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
			"metadata": map[string]any{"name": "canary-rollout", "uid": "cp-roll-2"},
			"spec":     map[string]any{"syncMode": "Continuous", "maxUpdate": int64(1)},
			"status": map[string]any{
				"matchingClusters": []any{canaryRef, prodRef},
				"updatingClusters": map[string]any{"clusters": []any{canaryRef}},
			},
		}},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
			"metadata": map[string]any{
				"namespace": "canary", "name": "canary-rollout-sveltos-canary-a",
				"ownerReferences": []any{map[string]any{
					"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "canary-rollout", "uid": "cp-roll-2",
				}},
			},
			"spec":   map[string]any{"clusterNamespace": "canary", "clusterName": "canary-a", "clusterType": "Sveltos"},
			"status": map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": "apply error"}}},
		}},
	}

	k8sClient := newParitySARClient(t, []string{"canary", "production"}, func(user, group, resource, namespace, verb string) bool {
		if user == "full-user" {
			return true
		}
		// dest-only-user: cluster-wide namespace visibility + summaries in both canary and production,
		// registrations listable in production ONLY (denied in canary and cluster-wide).
		switch {
		case group == "" && resource == "pods" && verb == "list" && namespace == "":
			return true
		case group == sveltos.ConfigGroup && resource == "clusterprofiles" && namespace == "":
			return true
		case group == sveltos.ConfigGroup && resource == "clustersummaries" && (namespace == "canary" || namespace == "production"):
			return true
		case group == sveltos.ClusterGroup && resource == "sveltosclusters" && namespace == "production":
			return true
		case group == sveltos.ClusterGroup && resource == "sveltosclusters":
			return false
		case namespace == "canary" || namespace == "production":
			return true
		default:
			return false
		}
	})
	setupSveltosParityCluster(t, k8sClient, []string{"canary", "production"}, dynObjs)
	srv := server.New(server.Config{
		DevMode: true,
		AuthConfig: auth.Config{
			Mode: "proxy", Secret: "test-secret",
			UserHeader: "X-Forwarded-User", GroupsHeader: "X-Forwarded-Groups",
		},
		MCPHandler:         mcp.NewHandler(),
		MCPReadOnlyHandler: mcp.NewReadOnlyHandler(),
	})
	t.Cleanup(srv.Stop)

	t.Run("destination-only registration grant withholds canary wave-holder consistently across REST and MCP", func(t *testing.T) {
		headers := http.Header{"X-Forwarded-User": {"dest-only-user"}}
		session := newInMemoryMCPSession(t, srv.Handler(), "/mcp", headers)

		var restProf sveltos.ProfileDetail
		getRESTJSON(t, srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/canary-rollout", headers, &restProf)
		var profProd *sveltos.TargetDetail
		for i := range restProf.Targets.Items {
			if restProf.Targets.Items[i].Ref.Name == "prod-a" {
				profProd = &restProf.Targets.Items[i]
			}
		}
		if profProd == nil || profProd.State != sveltos.StateNotStarted || profProd.RolloutPosition != "" {
			t.Fatalf("REST profile detail prod-a = %+v, want pending without rollout position when wave holder registration is unreadable", profProd)
		}
		if strings.Contains(profProd.Reason, "canary-a") || len(restProf.Delivery.RolloutHaltedBy) != 0 {
			t.Fatalf("REST profile detail leaked canary wave-holder: reason=%q halted=%+v", profProd.Reason, restProf.Delivery.RolloutHaltedBy)
		}

		var restCluster sveltos.ClusterDetail
		getRESTJSON(t, srv.Handler(), "/api/sveltos/clusters/sveltos/production/prod-a", headers, &restCluster)
		if len(restCluster.Profiles.Items) != 1 || restCluster.Profiles.Items[0].Delivery.State != sveltos.StateNotStarted || restCluster.Profiles.Items[0].Delivery.RolloutPosition != "" {
			t.Fatalf("REST cluster detail profiles = %+v, want pending without rollout position", restCluster.Profiles.Items)
		}
		if strings.Contains(restCluster.Profiles.Items[0].Delivery.Reason, "canary-a") {
			t.Fatalf("REST cluster detail leaked canary wave-holder name: %q", restCluster.Profiles.Items[0].Delivery.Reason)
		}
		if restCluster.Profiles.Items[0].Delivery.Reason != profProd.Reason {
			t.Fatalf("REST cluster reason %q != profile reason %q", restCluster.Profiles.Items[0].Delivery.Reason, profProd.Reason)
		}

		var mcpClusterDiag struct {
			Sveltos *struct {
				Cluster *sveltos.ClusterDetail `json:"cluster"`
			} `json:"sveltos"`
		}
		callMCPJSON(t, session, "diagnose", map[string]any{
			"kind": "SveltosCluster", "group": sveltos.ClusterGroup, "namespace": "production", "name": "prod-a",
		}, &mcpClusterDiag)
		if len(mcpClusterDiag.Sveltos.Cluster.Profiles.Items) != 1 ||
			strings.Contains(mcpClusterDiag.Sveltos.Cluster.Profiles.Items[0].Delivery.Reason, "canary-a") ||
			mcpClusterDiag.Sveltos.Cluster.Profiles.Items[0].Delivery.Reason != profProd.Reason {
			t.Fatalf("MCP cluster diagnose profiles = %+v, want parity reason %q without canary-a", mcpClusterDiag.Sveltos.Cluster.Profiles.Items, profProd.Reason)
		}
	})

	t.Run("unscoped full grant proves waiting while namespace filter stays within requested scope", func(t *testing.T) {
		headers := http.Header{"X-Forwarded-User": {"full-user"}}

		var unscoped sveltos.ProfileDetail
		getRESTJSON(t, srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/canary-rollout", headers, &unscoped)
		var filtered sveltos.ProfileDetail
		getRESTJSON(t, srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/canary-rollout?namespaces=production", headers, &filtered)

		var unscopedProd, filteredProd *sveltos.TargetDetail
		for i := range unscoped.Targets.Items {
			if unscoped.Targets.Items[i].Ref.Name == "prod-a" {
				unscopedProd = &unscoped.Targets.Items[i]
			}
		}
		for i := range filtered.Targets.Items {
			if filtered.Targets.Items[i].Ref.Name == "prod-a" {
				filteredProd = &filtered.Targets.Items[i]
			}
		}
		if unscopedProd == nil || filteredProd == nil {
			t.Fatalf("missing prod-a across views: unscoped=%v filtered=%v", unscopedProd, filteredProd)
		}
		if unscopedProd.State != sveltos.StateWaiting || !strings.Contains(unscopedProd.Reason, "canary-a") || len(unscoped.Delivery.RolloutHaltedBy) != 1 {
			t.Fatalf("unscoped profile detail prod-a = %+v halted=%+v, want waiting with canary-a", unscopedProd, unscoped.Delivery.RolloutHaltedBy)
		}
		if filteredProd.State != sveltos.StateNotStarted || filteredProd.RolloutPosition != "" || len(filtered.Delivery.RolloutHaltedBy) != 0 {
			t.Fatalf("namespace-filtered profile detail prod-a = %+v halted=%+v, want pending within production scope", filteredProd, filtered.Delivery.RolloutHaltedBy)
		}
	})
}

func TestSveltosMCPGetChangesClusterReportMessageGating(t *testing.T) {
	k8sClient := newParitySARClient(t, []string{"fleet"}, func(user, _, resource, namespace, _ string) bool {
		switch user {
		case "tier2-summary":
			return namespace == "fleet" && resource != "clusterreports"
		case "tier1-reports":
			return namespace == "fleet"
		default:
			return false
		}
	})
	setupSveltosParityCluster(t, k8sClient, []string{"fleet"}, nil)
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 200}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { timeline.ResetStore() })

	oldRep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterReport",
		"metadata": map[string]any{"namespace": "fleet", "name": "secret-tmpl--sveltos--spoke-a"},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{"action": "Update", "message": "old-secret-render", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cfg"}},
			},
		},
	}}
	msgOnlyRep := oldRep.DeepCopy()
	_ = unstructured.SetNestedSlice(msgOnlyRep.Object, []any{
		map[string]any{"action": "Update", "message": "new-secret-render", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cfg"}},
	}, "status", "resourceReports")
	if diff := k8s.ComputeDiff("ClusterReport", oldRep, msgOnlyRep); diff != nil {
		t.Fatalf("message-only ClusterReport edit must emit nil diff, got %+v", diff)
	}

	structRep := oldRep.DeepCopy()
	_ = unstructured.SetNestedSlice(structRep.Object, []any{
		map[string]any{"action": "Delete", "message": "new-secret-render", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cfg"}},
	}, "status", "resourceReports")
	structDiff := k8s.ComputeDiff("ClusterReport", oldRep, structRep)
	if structDiff == nil {
		t.Fatal("structural ClusterReport action edit must emit diff")
	}
	if err := timeline.GetStore().Append(context.Background(), timeline.TimelineEvent{
		ID:             "mcp-cr-struct",
		Timestamp:      time.Now().UTC().Add(-20 * time.Second),
		Source:         timeline.SourceInformer,
		ClusterContext: k8s.TimelineClusterContext(k8s.ActiveClusterContext()),
		Kind:           "ClusterReport",
		APIVersion:     sveltos.ConfigGroup + "/v1beta1",
		Namespace:      "fleet",
		Name:           "secret-tmpl--sveltos--spoke-a",
		EventType:      timeline.EventTypeUpdate,
		Diff:           structDiff,
	}); err != nil {
		t.Fatal(err)
	}

	srv := server.New(server.Config{
		DevMode: true,
		AuthConfig: auth.Config{
			Mode: "proxy", Secret: "test-secret",
			UserHeader: "X-Forwarded-User", GroupsHeader: "X-Forwarded-Groups",
		},
		MCPHandler:         mcp.NewHandler(),
		MCPReadOnlyHandler: mcp.NewReadOnlyHandler(),
	})
	t.Cleanup(srv.Stop)

	tier2Session := newInMemoryMCPSession(t, srv.Handler(), "/mcp", http.Header{"X-Forwarded-User": {"tier2-summary"}})
	var tier2Resp struct {
		Changes []map[string]any `json:"changes"`
	}
	callMCPJSON(t, tier2Session, "get_changes", map[string]any{
		"namespace": "fleet", "kind": "ClusterReport",
	}, &tier2Resp)
	if len(tier2Resp.Changes) != 1 {
		t.Fatalf("Tier 2 summary-only MCP get_changes expected 1 structural change, got %+v", tier2Resp.Changes)
	}
	raw2, _ := json.Marshal(tier2Resp)
	if strings.Contains(string(raw2), "new-secret-render") || strings.Contains(string(raw2), "old-secret-render") {
		t.Fatalf("Tier 2 structural ClusterReport change leaked message text: %s", string(raw2))
	}

	deniedSession := newInMemoryMCPSession(t, srv.Handler(), "/mcp", http.Header{"X-Forwarded-User": {"denied-user"}})
	var deniedResp struct {
		Changes []map[string]any `json:"changes"`
	}
	callMCPJSON(t, deniedSession, "get_changes", map[string]any{
		"namespace": "fleet", "kind": "ClusterReport",
	}, &deniedResp)
	if len(deniedResp.Changes) != 0 {
		t.Fatalf("denied user MCP get_changes leaked ClusterReport: %+v", deniedResp.Changes)
	}

	tier1Session := newInMemoryMCPSession(t, srv.Handler(), "/mcp", http.Header{"X-Forwarded-User": {"tier1-reports"}})
	var tier1Resp struct {
		Changes []map[string]any `json:"changes"`
	}
	callMCPJSON(t, tier1Session, "get_changes", map[string]any{
		"namespace": "fleet", "kind": "ClusterReport",
	}, &tier1Resp)
	if len(tier1Resp.Changes) != 1 {
		t.Fatalf("Tier 1 exact-reports MCP get_changes expected 1 structural change, got %+v", tier1Resp.Changes)
	}
	raw, _ := json.Marshal(tier1Resp)
	if strings.Contains(string(raw), "new-secret-render") || strings.Contains(string(raw), "old-secret-render") {
		t.Fatalf("structural ClusterReport change leaked message text: %s", string(raw))
	}
}
