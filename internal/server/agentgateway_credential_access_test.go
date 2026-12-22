package server

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
)

const agentgatewayCanarySecret = "agw-canary-secret-token-7777"

var agentgatewayCredKinds = []struct {
	resource, kind, name string
	spec                 map[string]any
}{
	{"agentgatewaybackends", "AgentgatewayBackend", "openai-backend", map[string]any{
		"ai": map[string]any{"provider": map[string]any{"openai": map[string]any{"model": "gpt-4o"}}},
		"policies": map[string]any{
			"auth": map[string]any{"key": agentgatewayCanarySecret},
		},
	}},
	{"agentgatewaypolicies", "AgentgatewayPolicy", "metered-policy", map[string]any{
		"targetRefs": []any{map[string]any{"kind": "HTTPRoute", "name": "llm-route"}},
		"backend": map[string]any{
			"auth": map[string]any{"key": agentgatewayCanarySecret},
		},
	}},
	{"agentgatewayparameters", "AgentgatewayParameters", "proxy-params", map[string]any{
		"env":       []any{map[string]any{"name": "OPENAI_API_KEY", "value": agentgatewayCanarySecret}},
		"rawConfig": "auth: " + agentgatewayCanarySecret,
	}},
}

func TestProxyAuth_AgentgatewayCredentialKindsFollowKindRBAC(t *testing.T) {
	addPackageNamespaces(t, "gateway")
	listKinds := map[schema.GroupVersionResource]string{
		{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices"}: "EndpointSliceList",
	}
	var resources []k8s.APIResource
	for _, kind := range agentgatewayCredKinds {
		gvr := schema.GroupVersionResource{Group: "agentgateway.dev", Version: "v1alpha1", Resource: kind.resource}
		listKinds[gvr] = kind.kind + "List"
		resources = append(resources, k8s.APIResource{
			Group: gvr.Group, Version: gvr.Version, Kind: kind.kind, Name: kind.resource,
			Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"},
		})
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)
	for _, kind := range agentgatewayCredKinds {
		gvr := schema.GroupVersionResource{Group: "agentgateway.dev", Version: "v1alpha1", Resource: kind.resource}
		obj := &unstructured.Unstructured{Object: map[string]any{"spec": kind.spec}}
		obj.SetAPIVersion(gvr.GroupVersion().String())
		obj.SetKind(kind.kind)
		obj.SetNamespace("gateway")
		obj.SetName(kind.name)
		// Create via exact GVR so plural-kind CRDs (AgentgatewayParameters) don't
		// get mis-registered as "agentgatewayparameterses" by UnsafeGuessKindToResource.
		if _, err := dyn.Resource(gvr).Namespace("gateway").Create(context.Background(), obj, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := k8s.InitTestDynamicResourceCache(dyn, resources); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	dc := k8s.GetDynamicResourceCache()
	for _, kind := range agentgatewayCredKinds {
		gvr := schema.GroupVersionResource{Group: "agentgateway.dev", Version: "v1alpha1", Resource: kind.resource}
		if err := dc.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		if !dc.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("%s cache did not sync", gvr.Resource)
		}
	}

	for _, kind := range agentgatewayCredKinds {
		countsKey := "agentgateway.dev/" + kind.kind
		for _, tt := range []struct {
			name    string
			granted bool
		}{{"without " + kind.resource + " RBAC", false}, {"with " + kind.resource + " RBAC", true}} {
			t.Run(tt.name, func(t *testing.T) {
				env := newAuthTestServer(t)
				perms := &auth.UserPermissions{AllowedNamespaces: []string{"gateway"}}
				for _, ns := range []string{"", "gateway"} {
					perms.SetCanI("list", "agentgateway.dev", kind.resource, ns, tt.granted)
					perms.SetCanI("get", "agentgateway.dev", kind.resource, ns, tt.granted)
				}
				env.srv.seedUserPerms("viewer", nil, perms)

				for _, path := range []string{
					"/api/resources/" + kind.resource + "?group=agentgateway.dev&namespaces=gateway",
					"/api/resources/" + kind.resource + "/gateway/" + kind.name + "?group=agentgateway.dev",
					"/api/ai/resources/" + kind.resource + "/gateway/" + kind.name + "?group=agentgateway.dev",
				} {
					resp := env.authGet(t, path, "viewer", "")
					body := readBody(t, resp)
					if tt.granted && resp.StatusCode != http.StatusOK {
						t.Errorf("%s: status %d, want 200", path, resp.StatusCode)
					}
					if !tt.granted && (resp.StatusCode != http.StatusForbidden || strings.Contains(body, agentgatewayCanarySecret)) {
						t.Errorf("%s: status %d body %s, want 403 without the object", path, resp.StatusCode, body)
					}
					if tt.granted && strings.HasPrefix(path, "/api/ai/") && strings.Contains(body, agentgatewayCanarySecret) {
						t.Errorf("%s: AI context carries the literal credential: %s", path, body)
					}
				}

				if !tt.granted {
					resp := env.authGet(t, "/api/search?q="+kind.name+"&include=raw", "viewer", "")
					if body := readBody(t, resp); strings.Contains(body, kind.kind) {
						t.Errorf("search returned the %s: %s", kind.kind, body)
					}
					resp = env.authGet(t, "/api/dashboard/crds", "viewer", "")
					if body := readBody(t, resp); strings.Contains(body, kind.kind) {
						t.Errorf("dashboard CRD counts include the %s: %s", kind.kind, body)
					}
				}

				resp := env.authGet(t, "/api/resource-counts", "viewer", "")
				var counts testCounts
				if err := json.Unmarshal([]byte(readBody(t, resp)), &counts); err != nil {
					t.Fatal(err)
				}
				if tt.granted && counts.Counts[countsKey] != 1 {
					t.Errorf("count = %d, want 1", counts.Counts[countsKey])
				}
				if !tt.granted && !slices.Contains(counts.Forbidden, countsKey) {
					t.Errorf("counts forbidden = %v, want %s", counts.Forbidden, countsKey)
				}

				access := env.srv.issueSubjectAccess(requestWithUser(http.MethodGet, "/", &auth.User{Username: "viewer"}))
				if got := access(issues.Ref{Group: "agentgateway.dev", Kind: kind.kind, Namespace: "gateway", Name: kind.name}); got != tt.granted {
					t.Errorf("issue subject access = %v, want %v", got, tt.granted)
				}
			})
		}
	}
}
