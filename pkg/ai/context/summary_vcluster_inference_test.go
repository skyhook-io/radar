package context

import (
	"encoding/json"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestAgentgatewayDynamoKubeAISummariesAndRedaction(t *testing.T) {
	const canaryKey = "sk-canary-super-secret-99999"

	t.Run("AgentgatewayBackend summary and inline key redaction", func(t *testing.T) {
		obj := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "agentgateway.dev/v1alpha1",
				"kind":       "AgentgatewayBackend",
				"metadata": map[string]any{
					"name":      "openai-prod",
					"namespace": "gateway",
					"annotations": map[string]any{
						"kubectl.kubernetes.io/last-applied-configuration": `{"secret":"` + canaryKey + `"}`,
					},
				},
				"spec": map[string]any{
					"ai": map[string]any{
						"provider": map[string]any{"openai": map[string]any{"model": "gpt-4o"}},
					},
					"policies": map[string]any{
						"auth": map[string]any{
							"key":       canaryKey,
							"secretRef": map[string]any{"name": "openai-secret"},
						},
						"requestHeaderModifier": map[string]any{
							"set": []any{map[string]any{"name": "X-Custom-Auth", "value": canaryKey}},
						},
					},
				},
				"status": map[string]any{
					"conditions": []any{map[string]any{"type": "Accepted", "status": "True"}},
				},
			},
		}

		s := summarizeUnstructured(obj)
		if s.Type != "AI" || s.Target != "openai" || s.Status != "Accepted" {
			t.Fatalf("summary = %+v", s)
		}
		detail, err := minifyDetail(obj)
		if err != nil {
			t.Fatalf("minifyDetail: %v", err)
		}
		raw, _ := json.Marshal(detail)
		if strings.Contains(string(raw), canaryKey) {
			t.Fatalf("AgentgatewayBackend detail leaked canary key: %s", raw)
		}
		if !strings.Contains(string(raw), "openai-secret") {
			t.Fatalf("AgentgatewayBackend detail dropped secretRef name: %s", raw)
		}
	})

	t.Run("AgentgatewayPolicy discloses targetSelectors and redacts backend auth", func(t *testing.T) {
		obj := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "agentgateway.dev/v1alpha1",
				"kind":       "AgentgatewayPolicy",
				"metadata":   map[string]any{"name": "metered-policy", "namespace": "gateway"},
				"spec": map[string]any{
					"targetRefs":      []any{map[string]any{"kind": "HTTPRoute", "name": "llm-route"}},
					"targetSelectors": []any{map[string]any{"matchLabels": map[string]any{"tier": "gpu"}}},
					"traffic":         map[string]any{"rateLimit": map[string]any{"local": []any{}}},
					"backend": map[string]any{
						"auth": map[string]any{"key": canaryKey},
					},
				},
				"status": map[string]any{
					"conditions": []any{map[string]any{"type": "Accepted", "status": "True"}},
				},
			},
		}
		s := summarizeUnstructured(obj)
		if !strings.Contains(s.Target, "HTTPRoute/llm-route") || !strings.Contains(s.Target, "1 targetSelector(s)") {
			t.Fatalf("policy target = %q", s.Target)
		}
		detail, err := minifyDetail(obj)
		if err != nil {
			t.Fatalf("minifyDetail: %v", err)
		}
		raw, _ := json.Marshal(detail)
		if strings.Contains(string(raw), canaryKey) {
			t.Fatalf("AgentgatewayPolicy detail leaked canary key: %s", raw)
		}
	})

	t.Run("DynamoGraphDeployment v1beta1 and v1alpha1 summaries plus inline env redaction", func(t *testing.T) {
		dgd := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "nvidia.com/v1beta1",
				"kind":       "DynamoGraphDeployment",
				"metadata":   map[string]any{"name": "llama3-dynamo", "namespace": "serving"},
				"spec": map[string]any{
					"backendFramework": "vllm",
					"services": map[string]any{
						"Frontend": map[string]any{
							"extraPodSpec": map[string]any{
								"mainContainer": map[string]any{
									"env": []any{
										map[string]any{"name": "HF_TOKEN", "value": canaryKey},
										map[string]any{"name": "SECRET_REF_ENV", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "hf-secret", "key": "token"}}},
									},
								},
							},
						},
					},
				},
				"status": map[string]any{
					"state":      "successful",
					"components": map[string]any{"Frontend": map[string]any{"ready": true}, "Worker": map[string]any{"ready": true}},
				},
			},
		}
		s := summarizeUnstructured(dgd)
		if s.Type != "vllm" || s.Status != "successful" || s.Ready != "2 component(s)" {
			t.Fatalf("Dynamo summary = %+v", s)
		}
		detail, err := minifyDetail(dgd)
		if err != nil {
			t.Fatalf("minifyDetail: %v", err)
		}
		raw, _ := json.Marshal(detail)
		if strings.Contains(string(raw), canaryKey) {
			t.Fatalf("DynamoGraphDeployment detail leaked canary key: %s", raw)
		}
		if !strings.Contains(string(raw), "hf-secret") {
			t.Fatalf("DynamoGraphDeployment detail dropped valueFrom secretKeyRef: %s", raw)
		}
	})

	t.Run("KubeAI Model scale-to-zero is healthy idle and inline env redacted", func(t *testing.T) {
		model := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "kubeai.org/v1",
				"kind":       "Model",
				"metadata":   map[string]any{"name": "gemma-2b", "namespace": "serving"},
				"spec": map[string]any{
					"engine":          "VLLM",
					"url":             "hf://google/gemma-2b",
					"resourceProfile": "nvidia-gpu-l4:1",
					"env":             map[string]any{"HUGGING_FACE_HUB_TOKEN": canaryKey},
				},
				"status": map[string]any{
					"replicas": map[string]any{"all": int64(0), "ready": int64(0)},
					"cache":    map[string]any{"loaded": true},
				},
			},
		}
		s := summarizeUnstructured(model)
		if s.Status != "Scaled to zero" || s.Issue != "" || s.Type != "VLLM" || s.Ready != "0/0" {
			t.Fatalf("KubeAI scale-to-zero summary = %+v, want Scaled to zero with no Issue", s)
		}
		detail, err := minifyDetail(model)
		if err != nil {
			t.Fatalf("minifyDetail: %v", err)
		}
		raw, _ := json.Marshal(detail)
		if strings.Contains(string(raw), canaryKey) {
			t.Fatalf("KubeAI Model detail leaked canary key: %s", raw)
		}
	})
}
