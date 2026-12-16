package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/readreason"
)

func TestMCPResourceAndIssuesToolsGateKagentCredentialKinds(t *testing.T) {
	if err := k8s.InitTestResourceCache(fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetResourceCache)
	k8s.ResetTestDynamicState()
	t.Cleanup(k8s.ResetTestDynamicState)

	failing := func(kind, name string, condition map[string]any) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"observedGeneration": int64(1), "conditions": []any{condition}}}}
		u.SetAPIVersion("api.kagent.dev/v1alpha3")
		u.SetKind(kind)
		u.SetNamespace("agents")
		u.SetName(name)
		u.SetGeneration(1)
		u.SetCreationTimestamp(metav1.NewTime(time.Now().Add(-time.Hour)))
		return u
	}
	since := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	cases := []struct {
		kind, resource, name, condition, reason, message string
	}{
		{"RemoteMCPServer", "remotemcpservers", "github", "Accepted", "DiscoveryFailed", "no such host"},
		{"ModelConfig", "modelconfigs", "gpt", "ResolvedRefs", "APIKeySecretNotFound", "secret openai not found"},
		{"SandboxTemplate", "sandboxtemplates", "python", "Ready", "WorkerPoolNotFound", "WorkerPool not found"},
		{"Harness", "harnesses", "runtime", "", "", ""},
	}
	listKinds := map[schema.GroupVersionResource]string{}
	var objects []runtime.Object
	var resources []k8s.APIResource
	for _, tt := range cases {
		gvr := schema.GroupVersionResource{Group: "api.kagent.dev", Version: "v1alpha3", Resource: tt.resource}
		obj := failing(tt.kind, tt.name, map[string]any{
			"type": tt.condition, "status": "False", "reason": tt.reason, "message": tt.message,
			"observedGeneration": int64(1), "lastTransitionTime": since,
		})
		if tt.condition == "" {
			delete(obj.Object, "status")
		}
		if tt.kind == "Harness" || tt.kind == "SandboxTemplate" {
			obj.Object["spec"] = map[string]any{
				"env": []any{map[string]any{"name": "RUNTIME_CREDENTIAL", "value": "literal-runtime-credential"}},
			}
		}
		listKinds[gvr] = tt.kind + "List"
		objects = append(objects, obj)
		resources = append(resources, k8s.APIResource{
			Group: gvr.Group, Version: gvr.Version, Kind: tt.kind, Name: gvr.Resource,
			Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"},
		})
	}
	sharedModel := failing("ModelConfig", "shared", map[string]any{
		"type": "ResolvedRefs", "status": "False", "reason": "APIKeySecretNotFound", "message": "secret shared-key not found",
		"observedGeneration": int64(1), "lastTransitionTime": since,
	})
	sharedModel.SetNamespace("models")
	sharedModel.Object["spec"] = map[string]any{"allowedNamespaces": map[string]any{"from": "All"}}
	agent := failing("Agent", "helper", map[string]any{
		"type": "Ready", "status": "False", "reason": "Blocked",
		"observedGeneration": int64(1), "lastTransitionTime": since,
	})
	agent.Object["spec"] = map[string]any{"template": map[string]any{"inline": map[string]any{
		"modelConfig": map[string]any{"namespace": "models", "name": "shared"},
	}}}
	agentGVR := schema.GroupVersionResource{Group: "api.kagent.dev", Version: "v1alpha3", Resource: "agents"}
	listKinds[agentGVR] = "AgentList"
	objects = append(objects, agent, sharedModel)
	resources = append(resources, k8s.APIResource{
		Group: agentGVR.Group, Version: agentGVR.Version, Name: agentGVR.Resource, Kind: "Agent",
		Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"},
	})
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, objects...)
	if err := k8s.InitTestDynamicResourceCache(client, resources); err != nil {
		t.Fatal(err)
	}
	dc := k8s.GetDynamicResourceCache()
	for gvr := range listKinds {
		if err := dc.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		if !dc.WaitForSync(gvr, 2*time.Second) {
			t.Fatalf("%s cache did not sync", gvr.Resource)
		}
	}

	ctx := pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: "kagent-reader"})
	perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"agents"}}
	getPermCache().Set("kagent-reader", nil, perms)
	t.Cleanup(func() { getPermCache().Invalidate() })

	for _, tt := range cases {
		for _, granted := range []bool{false, true} {
			perms.SetCanI("get", "api.kagent.dev", tt.resource, "agents", granted)
			perms.SetCanI("list", "api.kagent.dev", tt.resource, "agents", granted)
			get, _, getErr := handleGetResource(ctx, nil, getResourceInput{
				Kind: tt.resource, Group: "api.kagent.dev", Namespace: "agents", Name: tt.name,
			})
			list, _, listErr := handleListResources(ctx, nil, listResourcesInput{
				Kind: tt.resource, Group: "api.kagent.dev", Namespace: "agents",
			})
			for verb, result := range map[string]struct {
				value string
				err   error
			}{
				"get":  {mcpKagentText(t, get), getErr},
				"list": {mcpKagentText(t, list), listErr},
			} {
				if granted && (result.err != nil || !strings.Contains(result.value, tt.name)) {
					t.Errorf("%s %s with access: result %s, error %v", verb, tt.kind, result.value, result.err)
				}
				if !granted {
					code, _ := readErrorCodeOf(result.err)
					if code != readreason.UserForbidden {
						t.Errorf("%s %s without access: want forbidden, got %v", verb, tt.kind, result.err)
					}
				}
				if strings.Contains(result.value, "literal-runtime-credential") {
					t.Errorf("%s %s returned a literal credential", verb, tt.kind)
				}
			}
			if tt.condition == "" {
				continue
			}
			result, _, err := handleIssuesTool(ctx, nil, issuesInput{Namespace: "agents", Kind: tt.kind})
			if err != nil {
				t.Fatal(err)
			}
			var response issuesapi.Response
			if err := json.Unmarshal([]byte(extractText(t, result)), &response); err != nil {
				t.Fatal(err)
			}
			found := 0
			for _, iss := range response.Issues {
				if iss.Kind == tt.kind && iss.Group == "api.kagent.dev" {
					found++
				}
			}
			if want := map[bool]int{false: 0, true: 1}[granted]; found != want {
				t.Errorf("%s with get=%v: %d issues, want %d (%+v)", tt.kind, granted, found, want, response.Issues)
			}
		}
	}
	t.Run("related cross-namespace model requires exact get", func(t *testing.T) {
		perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"agents", "models"}}
		perms.SetCanI("list", "api.kagent.dev", "agents", "agents", true)
		getPermCache().Set("kagent-reader", nil, perms)
		for _, canGet := range []bool{false, true} {
			perms.SetCanI("get", "api.kagent.dev", "modelconfigs", "models", canGet)
			result, _, err := handleGetResource(ctx, nil, getResourceInput{
				Kind: "Agent", Group: "api.kagent.dev", Namespace: "agents", Name: "helper", Include: "issues",
			})
			if err != nil {
				t.Fatal(err)
			}
			var response struct {
				Issues []issuesapi.Issue `json:"relatedIssues"`
			}
			if err := json.Unmarshal([]byte(extractText(t, result)), &response); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, i := range response.Issues {
				if i.Kind == "ModelConfig" && i.Namespace == "models" && i.Name == "shared" {
					found = true
				}
			}
			if found != canGet {
				t.Fatalf("cross-namespace ModelConfig visible=%v with get=%v: %+v", found, canGet, response.Issues)
			}
		}
	})
}

func mcpKagentText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if result == nil {
		return ""
	}
	return extractText(t, result)
}
