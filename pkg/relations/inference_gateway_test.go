package relations

import (
	"testing"

	"github.com/skyhook-io/radar/pkg/configrefs"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/runtime"
)

func TestInferencePoolBackendsAndCollisionIsolation(t *testing.T) {
	routeV1 := inNamespace(object("gateway.networking.k8s.io/v1", "HTTPRoute", "llm-route", map[string]any{
		"rules": []any{
			map[string]any{
				"backendRefs": []any{
					map[string]any{
						"group": configrefs.InferenceExtensionGroup,
						"kind":  "InferencePool",
						"name":  "llama-pool",
					},
					map[string]any{
						"name": "llama-pool", // colliding core Service with same name!
						"port": int64(8080),
					},
				},
			},
		},
	}), "ml")

	poolV1 := inNamespace(object("inference.networking.k8s.io/v1", "InferencePool", "llama-pool", map[string]any{
		"endpointPickerRef": map[string]any{"name": "llama-epp", "port": map[string]any{"number": int64(9002)}},
	}), "ml")

	svcSameName := inNamespace(object("v1", "Service", "llama-pool", nil), "ml")
	eppSvc := inNamespace(object("v1", "Service", "llama-epp", nil), "ml")
	objects := []runtime.Object{routeV1, poolV1, svcSameName, eppSvc}

	// InferencePoolBackends links ONLY to the InferencePool (preserving its group), never to core Service.
	checkFamily(t, InferencePoolBackends, objects, routeV1, inNamespaceRef(configrefs.InferenceExtensionGroup, "InferencePool", "ml", "llama-pool"), "spec.rules[].backendRefs[]")
	// Existing GatewayBackends links ONLY to the core Service, never to InferencePool.
	checkFamily(t, GatewayBackends, objects, routeV1, inNamespaceRef("", "Service", "ml", "llama-pool"), "spec.rules[].backendRefs[]")
	// InferencePoolExtensions links InferencePool -> EPP core Service.
	checkFamily(t, InferencePoolExtensions, objects, poolV1, inNamespaceRef("", "Service", "ml", "llama-epp"), "spec.endpointPickerRef")
}

func TestInferencePoolAlphaAndExtensionKindValidation(t *testing.T) {
	routeAlpha := inNamespace(object("gateway.networking.k8s.io/v1", "HTTPRoute", "alpha-route", map[string]any{
		"rules": []any{
			map[string]any{
				"backendRefs": []any{
					map[string]any{
						"group":     configrefs.InferenceExtensionAlphaGroup,
						"kind":      "InferencePool",
						"name":      "qwen-pool",
						"namespace": "serving",
					},
				},
			},
		},
	}), "gateway")

	poolAlpha := inNamespace(object("inference.networking.x-k8s.io/v1alpha2", "InferencePool", "qwen-pool", map[string]any{
		"extensionRef": map[string]any{"name": "qwen-epp"},
	}), "serving")
	poolCustomExt := inNamespace(object("inference.networking.k8s.io/v1", "InferencePool", "custom-pool", map[string]any{
		"endpointPickerRef": map[string]any{"group": "custom.io", "kind": "Picker", "name": "qwen-epp"},
	}), "serving")
	eppSvc := inNamespace(object("v1", "Service", "qwen-epp", nil), "serving")

	poolV1ForObj := inNamespace(object("inference.networking.k8s.io/v1", "InferencePool", "llama-pool", nil), "serving")
	poolV1ForAlphaDefault := inNamespace(object("inference.networking.k8s.io/v1", "InferencePool", "llama-pool-v1", nil), "serving")
	objLLMD := inNamespace(object("llm-d.ai/v1alpha2", "InferenceObjective", "chat-obj", map[string]any{
		"poolRef": map[string]any{"name": "llama-pool"},
	}), "serving")
	// Upstream inference.networking.x-k8s.io/v1alpha2 InferenceObjective defaults
	// omitted poolRef.group to inference.networking.k8s.io, and targets x-k8s.io
	// only when poolRef.group is explicitly set.
	objAlphaDefault := inNamespace(object("inference.networking.x-k8s.io/v1alpha2", "InferenceObjective", "alpha-default-obj", map[string]any{
		"poolRef": map[string]any{"name": "llama-pool-v1"},
	}), "serving")
	objAlphaExplicit := inNamespace(object("inference.networking.x-k8s.io/v1alpha2", "InferenceObjective", "legacy-obj", map[string]any{
		"poolRef": map[string]any{"group": configrefs.InferenceExtensionAlphaGroup, "name": "qwen-pool"},
	}), "serving")

	objects := []runtime.Object{routeAlpha, poolAlpha, poolV1ForObj, poolV1ForAlphaDefault, poolCustomExt, eppSvc, objLLMD, objAlphaDefault, objAlphaExplicit}

	checkFamily(t, InferencePoolBackends, objects, routeAlpha, inNamespaceRef(configrefs.InferenceExtensionAlphaGroup, "InferencePool", "serving", "qwen-pool"), "spec.rules[].backendRefs[]")
	checkFamily(t, InferencePoolExtensions, objects, poolAlpha, inNamespaceRef("", "Service", "serving", "qwen-epp"), "spec.extensionRef")
	// Non-core group/kind on endpointPickerRef must NOT resolve to a same-named core Service.
	var customTargets []Declaration
	_ = InferencePoolExtensions.Declared(poolCustomExt, func(d Declaration) { customTargets = append(customTargets, d) })
	if len(customTargets) != 0 {
		t.Fatalf("custom non-Service endpointPickerRef should yield 0 declarations, got %+v", customTargets)
	}

	checkFamily(t, InferenceObjectivePools, objects, objLLMD, inNamespaceRef(configrefs.InferenceExtensionGroup, "InferencePool", "serving", "llama-pool"), "spec.poolRef")
	checkFamily(t, InferenceObjectivePools, objects, objAlphaDefault, inNamespaceRef(configrefs.InferenceExtensionGroup, "InferencePool", "serving", "llama-pool-v1"), "spec.poolRef")
	checkFamily(t, InferenceObjectivePools, objects, objAlphaExplicit, inNamespaceRef(configrefs.InferenceExtensionAlphaGroup, "InferencePool", "serving", "qwen-pool"), "spec.poolRef")
}

func inNamespaceRef(group, kind, namespace, name string) resourceid.Ref {
	return resourceid.NewRef(group, kind, namespace, name)
}
