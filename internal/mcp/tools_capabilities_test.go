package mcp

import (
	"context"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	fakeclientset "k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/server"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

type stubDiscoveryClient struct {
	discovery.DiscoveryInterface
	lists []*metav1.APIResourceList
	err   error
}

func (s *stubDiscoveryClient) ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	return nil, s.lists, s.err
}

func installStubDiscovery(t *testing.T, lists []*metav1.APIResourceList, err error) {
	t.Helper()
	base := fakeclientset.NewSimpleClientset().Discovery()
	restore, setErr := k8s.SetTestResourceDiscovery(&stubDiscoveryClient{
		DiscoveryInterface: base,
		lists:              lists,
		err:                err,
	})
	if setErr != nil {
		t.Fatalf("SetTestResourceDiscovery: %v", setErr)
	}
	t.Cleanup(restore)
}

func filteredToolNames(t *testing.T) []string {
	t.Helper()
	next := func(context.Context, string, mcpsdk.Request) (mcpsdk.Result, error) {
		return &mcpsdk.ListToolsResult{Tools: []*mcpsdk.Tool{
			{Name: "list_resources"},
			{Name: "list_vulnerabilities"},
			{Name: "manage_rollout"},
			{Name: "manage_gitops"},
			{Name: "manage_sveltos"},
		}}, nil
	}
	res, err := filterToolsByClusterCapabilities(next)(context.Background(), "tools/list", nil)
	if err != nil {
		t.Fatalf("filterToolsByClusterCapabilities: %v", err)
	}
	var names []string
	for _, tool := range res.(*mcpsdk.ListToolsResult).Tools {
		names = append(names, tool.Name)
	}
	return names
}

func TestFilterToolsByClusterCapabilities_CRDMatrix(t *testing.T) {
	allTools := []string{"list_resources", "list_vulnerabilities", "manage_rollout", "manage_gitops", "manage_sveltos"}

	t.Run("nil discovery fails open", func(t *testing.T) {
		t.Cleanup(k8s.SnapshotTestConnection())
		k8s.ResetResourceDiscovery()
		if got := filteredToolNames(t); !slices.Equal(got, allTools) {
			t.Fatalf("nil discovery = %v, want %v", got, allTools)
		}
	})

	t.Run("complete discovery with no CRDs hides all three", func(t *testing.T) {
		installStubDiscovery(t, []*metav1.APIResourceList{{
			GroupVersion: "v1",
			APIResources: []metav1.APIResource{{Name: "pods", Kind: "Pod", Namespaced: true}},
		}}, nil)
		want := []string{"list_resources"}
		if got := filteredToolNames(t); !slices.Equal(got, want) {
			t.Fatalf("no CRDs = %v, want %v", got, want)
		}
	})

	t.Run("same-kind collision in unrelated groups still hides", func(t *testing.T) {
		installStubDiscovery(t, []*metav1.APIResourceList{{
			GroupVersion: "example.io/v1",
			APIResources: []metav1.APIResource{
				{Name: "rollouts", Kind: "Rollout", Namespaced: true},
				{Name: "applications", Kind: "Application", Namespaced: true},
				{Name: "vulnerabilityreports", Kind: "VulnerabilityReport", Namespaced: true},
			},
		}}, nil)
		want := []string{"list_resources"}
		if got := filteredToolNames(t); !slices.Equal(got, want) {
			t.Fatalf("foreign-group collisions = %v, want %v", got, want)
		}
	})

	t.Run("argo rollouts only", func(t *testing.T) {
		installStubDiscovery(t, []*metav1.APIResourceList{{
			GroupVersion: "argoproj.io/v1alpha1",
			APIResources: []metav1.APIResource{{Name: "rollouts", Kind: "Rollout", Namespaced: true}},
		}}, nil)
		want := []string{"list_resources", "manage_rollout"}
		if got := filteredToolNames(t); !slices.Equal(got, want) {
			t.Fatalf("rollouts only = %v, want %v", got, want)
		}
	})

	t.Run("argo cd only", func(t *testing.T) {
		installStubDiscovery(t, []*metav1.APIResourceList{{
			GroupVersion: "argoproj.io/v1alpha1",
			APIResources: []metav1.APIResource{{Name: "applications", Kind: "Application", Namespaced: true}},
		}}, nil)
		want := []string{"list_resources", "manage_gitops"}
		if got := filteredToolNames(t); !slices.Equal(got, want) {
			t.Fatalf("argocd only = %v, want %v", got, want)
		}
	})

	for _, kind := range []string{"Profile", "ClusterProfile"} {
		t.Run("Sveltos "+kind, func(t *testing.T) {
			installStubDiscovery(t, []*metav1.APIResourceList{{GroupVersion: sveltos.ConfigGroup + "/v1beta1", APIResources: []metav1.APIResource{{Name: strings.ToLower(kind) + "s", Kind: kind, Namespaced: kind == "Profile"}}}}, nil)
			want := []string{"list_resources", "manage_sveltos"}
			if got := filteredToolNames(t); !slices.Equal(got, want) {
				t.Fatalf("%s: got %v, want %v", kind, got, want)
			}
		})
	}
	fluxKinds := gitops.FluxKinds()
	for _, kind := range []string{"FluxInstance", "ResourceSet", "ResourceSetInputProvider"} {
		entry, err := gitops.ResolveFluxKind(kind)
		if err != nil {
			t.Fatal(err)
		}
		fluxKinds = append(fluxKinds, entry)
	}
	for _, entry := range fluxKinds {
		t.Run("flux kind "+entry.Kind, func(t *testing.T) {
			installStubDiscovery(t, []*metav1.APIResourceList{{
				GroupVersion: entry.GVR.GroupVersion().String(),
				APIResources: []metav1.APIResource{{Name: entry.GVR.Resource, Kind: entry.Kind, Namespaced: true}},
			}}, nil)
			want := []string{"list_resources", "manage_gitops"}
			if got := filteredToolNames(t); !slices.Equal(got, want) {
				t.Fatalf("flux %s = %v, want %v", entry.Kind, got, want)
			}
		})
	}

	t.Run("partial discovery on argoproj.io fails open for argo tools only", func(t *testing.T) {
		partialErr := &discovery.ErrGroupDiscoveryFailed{
			Groups: map[schema.GroupVersion]error{
				{Group: "argoproj.io", Version: "v1alpha1"}: context.DeadlineExceeded,
			},
		}
		installStubDiscovery(t, []*metav1.APIResourceList{{
			GroupVersion: "v1",
			APIResources: []metav1.APIResource{{Name: "pods", Kind: "Pod", Namespaced: true}},
		}}, partialErr)
		want := []string{"list_resources", "manage_rollout", "manage_gitops"}
		if got := filteredToolNames(t); !slices.Equal(got, want) {
			t.Fatalf("argoproj.io partial = %v, want %v", got, want)
		}
	})

	t.Run("partial discovery on unrelated group still hides absent CRDs", func(t *testing.T) {
		partialErr := &discovery.ErrGroupDiscoveryFailed{
			Groups: map[schema.GroupVersion]error{
				{Group: "metrics.k8s.io", Version: "v1beta1"}: context.DeadlineExceeded,
			},
		}
		installStubDiscovery(t, []*metav1.APIResourceList{{
			GroupVersion: "v1",
			APIResources: []metav1.APIResource{{Name: "pods", Kind: "Pod", Namespaced: true}},
		}}, partialErr)
		want := []string{"list_resources"}
		if got := filteredToolNames(t); !slices.Equal(got, want) {
			t.Fatalf("unrelated partial = %v, want %v", got, want)
		}
	})

	t.Run("generic discovery error with usable rows fails open", func(t *testing.T) {
		installStubDiscovery(t, []*metav1.APIResourceList{{
			GroupVersion: "v1",
			APIResources: []metav1.APIResource{{Name: "pods", Kind: "Pod", Namespaced: true}},
		}}, context.DeadlineExceeded)
		if got := filteredToolNames(t); !slices.Equal(got, allTools) {
			t.Fatalf("generic error with partial rows = %v, want %v", got, allTools)
		}
	})

	t.Run("total refresh failure fails open", func(t *testing.T) {
		installStubDiscovery(t, nil, context.DeadlineExceeded)
		if got := filteredToolNames(t); !slices.Equal(got, allTools) {
			t.Fatalf("refresh failed = %v, want %v", got, allTools)
		}
	})

	t.Run("failed discovery keeps list_vulnerabilities listed and returns retryable kind_sync_pending", func(t *testing.T) {
		if err := k8s.InitTestResourceCache(fakeclientset.NewSimpleClientset()); err != nil {
			t.Fatalf("InitTestResourceCache: %v", err)
		}
		t.Cleanup(k8s.ResetTestState)
		installStubDiscovery(t, nil, context.DeadlineExceeded)
		if got := filteredToolNames(t); !slices.Contains(got, "list_vulnerabilities") {
			t.Fatalf("failed discovery hid list_vulnerabilities: %v", got)
		}
		_, _, err := handleListVulnerabilities(context.Background(), nil, listVulnerabilitiesInput{})
		if code := readErrorCode(t, err); code != readreason.KindSyncPending {
			t.Fatalf("failed discovery list_vulnerabilities code = %q (err=%v), want %q", code, err, readreason.KindSyncPending)
		}
	})
}

func TestHTTPMCPToolsListReflectsDiscoveryAndKeepsHandlersCallable(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "test"})
	if err := k8s.InitTestResourceCache(fakeclientset.NewSimpleClientset()); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)

	// Start with complete discovery and no optional CRDs.
	if err := k8s.InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), nil); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}

	srv := server.New(server.Config{
		DevMode:            true,
		MCPHandler:         NewHandler(),
		MCPReadOnlyHandler: NewReadOnlyHandler(),
	})
	httpServer := httptest.NewServer(srv.Handler())
	defer httpServer.Close()

	listNames := func(path string) map[string]bool {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "cap-test", Version: "test"}, nil)
		session, err := client.Connect(ctx, &mcpsdk.StreamableClientTransport{Endpoint: httpServer.URL + path}, nil)
		if err != nil {
			t.Fatalf("connect %s: %v", path, err)
		}
		defer session.Close()
		res, err := session.ListTools(ctx, nil)
		if err != nil {
			t.Fatalf("ListTools %s: %v", path, err)
		}
		got := make(map[string]bool, len(res.Tools))
		for _, tool := range res.Tools {
			got[tool.Name] = true
		}
		return got
	}

	fullNoCRDs := listNames("/mcp")
	for _, hidden := range []string{"list_vulnerabilities", "manage_rollout", "manage_gitops", "manage_sveltos"} {
		if fullNoCRDs[hidden] {
			t.Errorf("/mcp listed %q despite complete discovery with no CRDs", hidden)
		}
	}
	if !fullNoCRDs["list_resources"] || !fullNoCRDs["manage_workload"] {
		t.Errorf("/mcp missing core tools: list_resources=%v manage_workload=%v", fullNoCRDs["list_resources"], fullNoCRDs["manage_workload"])
	}

	roNoCRDs := listNames("/mcp-readonly")
	if roNoCRDs["list_vulnerabilities"] {
		t.Error("/mcp-readonly listed list_vulnerabilities without Trivy")
	}

	// Direct tools/call on a hidden tool still routes to its registered handler.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "cap-call", Version: "test"}, nil)
	session, err := client.Connect(ctx, &mcpsdk.StreamableClientTransport{Endpoint: httpServer.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatalf("connect for call: %v", err)
	}
	if initCaps := session.InitializeResult().Capabilities; initCaps == nil || initCaps.Tools == nil || initCaps.Tools.ListChanged {
		t.Fatalf("expected tools.listChanged=false on stateless MCP server, got %+v", initCaps)
	}
	callRes, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "list_vulnerabilities", Arguments: map[string]any{}})
	_ = session.Close()
	if err != nil {
		t.Fatalf("CallTool hidden tool: %v", err)
	}
	if !callRes.IsError || !strings.Contains(renderContent(callRes.Content), string(readreason.KindUnknown)) {
		t.Fatalf("expected kind_unknown from hidden list_vulnerabilities handler, got isError=%v body=%s", callRes.IsError, renderContent(callRes.Content))
	}

	// Relisting after discovery gains Trivy and Rollouts advertises them.
	if err := k8s.InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), []k8s.APIResource{
		{Group: aicontext.TrivyGroup, Version: "v1alpha1", Kind: "VulnerabilityReport", Name: "vulnerabilityreports", Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}},
		{Group: "argoproj.io", Version: "v1alpha1", Kind: "Rollout", Name: "rollouts", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch", "patch"}},
	}); err != nil {
		t.Fatalf("re-init discovery: %v", err)
	}
	fullWithCRDs := listNames("/mcp")
	if !fullWithCRDs["list_vulnerabilities"] || !fullWithCRDs["manage_rollout"] {
		t.Fatalf("expected Trivy and Rollout tools after discovery update, got list_vulnerabilities=%v manage_rollout=%v", fullWithCRDs["list_vulnerabilities"], fullWithCRDs["manage_rollout"])
	}
	if fullWithCRDs["manage_gitops"] {
		t.Error("manage_gitops should still be hidden when only Trivy and Rollouts are served")
	}
}
