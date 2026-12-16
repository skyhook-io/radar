package server

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
)

const kagentLiteralCredential = "literal-kagent-credential"

var kagentCredentialKinds = []struct {
	resource, kind, name string
	spec                 map[string]any
}{
	{"remotemcpservers", "RemoteMCPServer", "github", map[string]any{
		"url":         "https://mcp.example.com/",
		"headersFrom": []any{map[string]any{"name": "X-Api-Key", "value": kagentLiteralCredential}},
	}},
	{"modelconfigs", "ModelConfig", "gpt-4o", map[string]any{
		"provider": "OpenAI", "model": "gpt-4o", "defaultHeaders": map[string]any{"X-Api-Key": kagentLiteralCredential},
	}},
	{"harnesses", "Harness", "runtime", map[string]any{
		"env": []any{map[string]any{"name": "RUNTIME_CREDENTIAL", "value": kagentLiteralCredential}},
	}},
	{"sandboxtemplates", "SandboxTemplate", "python", map[string]any{
		"env": []any{map[string]any{"name": "RUNTIME_CREDENTIAL", "value": kagentLiteralCredential}},
	}},
}

func TestProxyAuth_KagentCredentialKindsFollowKindRBAC(t *testing.T) {
	addPackageNamespaces(t, "agents")
	listKinds := map[schema.GroupVersionResource]string{
		{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices"}: "EndpointSliceList",
	}
	var objects []runtime.Object
	var resources []k8s.APIResource
	for _, kind := range kagentCredentialKinds {
		gvr := schema.GroupVersionResource{Group: "api.kagent.dev", Version: "v1alpha3", Resource: kind.resource}
		obj := &unstructured.Unstructured{Object: map[string]any{"spec": kind.spec}}
		obj.SetAPIVersion(gvr.GroupVersion().String())
		obj.SetKind(kind.kind)
		obj.SetNamespace("agents")
		obj.SetName(kind.name)
		objects = append(objects, obj)
		listKinds[gvr] = kind.kind + "List"
		resources = append(resources, k8s.APIResource{
			Group: gvr.Group, Version: gvr.Version, Kind: kind.kind, Name: kind.resource,
			Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"},
		})
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, objects...)
	if err := k8s.InitTestDynamicResourceCache(dyn, resources); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	dc := k8s.GetDynamicResourceCache()
	for _, kind := range kagentCredentialKinds {
		gvr := schema.GroupVersionResource{Group: "api.kagent.dev", Version: "v1alpha3", Resource: kind.resource}
		if err := dc.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		if !dc.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("%s cache did not sync", gvr.Resource)
		}
	}

	for _, kind := range kagentCredentialKinds {
		countsKey := "api.kagent.dev/" + kind.kind
		for _, tt := range []struct {
			name    string
			granted bool
		}{{"without " + kind.resource + " RBAC", false}, {"with " + kind.resource + " RBAC", true}} {
			t.Run(tt.name, func(t *testing.T) {
				env := newAuthTestServer(t)
				perms := &auth.UserPermissions{AllowedNamespaces: []string{"agents"}}
				for _, ns := range []string{"", "agents"} {
					perms.SetCanI("list", "api.kagent.dev", kind.resource, ns, tt.granted)
					perms.SetCanI("get", "api.kagent.dev", kind.resource, ns, tt.granted)
				}
				env.srv.seedUserPerms("viewer", nil, perms)

				for _, path := range []string{
					"/api/resources/" + kind.resource + "?group=api.kagent.dev&namespaces=agents",
					"/api/resources/" + kind.resource + "/agents/" + kind.name + "?group=api.kagent.dev",
					"/api/ai/resources/" + kind.resource + "/agents/" + kind.name + "?group=api.kagent.dev",
				} {
					resp := env.authGet(t, path, "viewer", "")
					body := readBody(t, resp)
					if tt.granted && resp.StatusCode != http.StatusOK {
						t.Errorf("%s: status %d, want 200", path, resp.StatusCode)
					}
					if !tt.granted && (resp.StatusCode != http.StatusForbidden || strings.Contains(body, kagentLiteralCredential)) {
						t.Errorf("%s: status %d body %s, want 403 without the object", path, resp.StatusCode, body)
					}
					if tt.granted && strings.HasPrefix(path, "/api/ai/") && strings.Contains(body, kagentLiteralCredential) {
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
				if got := access(issues.Ref{Group: "api.kagent.dev", Kind: kind.kind, Namespace: "agents", Name: kind.name}); got != tt.granted {
					t.Errorf("issue subject access = %v, want %v", got, tt.granted)
				}
			})
		}
	}
}
