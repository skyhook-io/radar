package context

import (
	"encoding/json"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestAgentgatewayDynamoKubeAISummariesAndRedaction(t *testing.T) {
	const canaryKey = "sk-canary-super-secret-99999"

	t.Run("AgentgatewayBackend summary, PartiallyValid degradation, and fail-closed redaction", func(t *testing.T) {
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
							"key":          canaryKey,
							"clientSecret": canaryKey + "-client",
							"jwks":         canaryKey + "-jwks",
							"unknownToken": canaryKey + "-unknown",
							"secretRef":    map[string]any{"name": "openai-secret"},
						},
						"requestHeaderModifier": map[string]any{
							"set": []any{map[string]any{"name": "X-Custom-Auth", "value": canaryKey}},
						},
					},
				},
				"status": map[string]any{
					"conditions": []any{map[string]any{
						"type":    "Accepted",
						"status":  "True",
						"reason":  "PartiallyValid",
						"message": "one fallback target failed validation",
					}},
				},
			},
		}

		s := summarizeUnstructured(obj)
		if s.Type != "AI" || s.Target != "openai" || s.Status != "PartiallyValid" || !strings.Contains(s.Issue, "PartiallyValid") {
			t.Fatalf("PartiallyValid summary = %+v", s)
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

	t.Run("AgentgatewayPolicy uses status.ancestors, structured targetSelectors, and redacts basicAuthentication.users and extAuth", func(t *testing.T) {
		obj := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "agentgateway.dev/v1alpha1",
				"kind":       "AgentgatewayPolicy",
				"metadata":   map[string]any{"name": "metered-policy", "namespace": "gateway"},
				"spec": map[string]any{
					"targetSelectors": []any{map[string]any{
						"group":       "gateway.networking.k8s.io",
						"kind":        "HTTPRoute",
						"matchLabels": map[string]any{"tier": "gpu"},
						"sectionName": "https",
						"port":        int64(443),
					}},
					"traffic": map[string]any{
						"basicAuthentication": map[string]any{
							"users": []any{"alice:$apr1$" + canaryKey},
						},
						"extAuth": map[string]any{
							"http": map[string]any{
								"addRequestHeaders": map[string]any{
									"X-Ext-Secret": "Bearer " + canaryKey,
								},
							},
						},
					},
					"backend": map[string]any{
						"auth": map[string]any{"key": canaryKey},
					},
				},
				"status": map[string]any{
					"ancestors": []any{
						map[string]any{
							"ancestorRef":    map[string]any{"kind": "Gateway", "name": "ai-gw"},
							"controllerName": "agentgateway.dev/controller",
							"conditions": []any{
								map[string]any{
									"type":    "Accepted",
									"status":  "True",
									"reason":  "PartiallyValid",
									"message": "unrelated warning message",
								},
								map[string]any{
									"type":    "Attached",
									"status":  "False",
									"reason":  "NoMatchingTarget",
									"message": "no HTTPRoute matched tier=gpu",
								},
							},
						},
					},
				},
			},
		}
		s := summarizeUnstructured(obj)
		if s.Status != "NoMatchingTarget" || !strings.Contains(s.Issue, "no HTTPRoute matched") || strings.Contains(s.Issue, "unrelated warning") {
			t.Fatalf("policy ancestor rejection summary = %+v, want matching NoMatchingTarget message", s)
		}
		if !strings.Contains(s.Target, "HTTPRoute.gateway.networking.k8s.io[tier=gpu]:https:443") {
			t.Fatalf("policy target = %q, want structured targetSelector with port", s.Target)
		}

		// When the winning condition has an empty message, return verdict alone without borrowing another condition's message.
		emptyMsgPolicy := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "agentgateway.dev/v1alpha1",
				"kind":       "AgentgatewayPolicy",
				"metadata":   map[string]any{"name": "empty-msg-policy", "namespace": "gateway"},
				"status": map[string]any{
					"ancestors": []any{
						map[string]any{
							"ancestorRef": map[string]any{"kind": "Gateway", "name": "ai-gw"},
							"conditions": []any{
								map[string]any{"type": "Accepted", "status": "True", "reason": "PartiallyValid", "message": "unrelated warning"},
								map[string]any{"type": "Attached", "status": "False", "reason": "NoMatchingTarget", "message": ""},
							},
						},
					},
				},
			},
		}
		se := summarizeUnstructured(emptyMsgPolicy)
		if se.Status != "NoMatchingTarget" || se.Issue != "NoMatchingTarget" {
			t.Fatalf("empty-msg policy = %+v, want bare NoMatchingTarget without borrowed message", se)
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

	t.Run("AgentgatewayParameters redacts env and rawConfig", func(t *testing.T) {
		params := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "agentgateway.dev/v1alpha1",
				"kind":       "AgentgatewayParameters",
				"metadata":   map[string]any{"name": "proxy-params", "namespace": "gateway"},
				"spec": map[string]any{
					"env":       []any{map[string]any{"name": "PROXY_TOKEN", "value": canaryKey}},
					"rawConfig": "apiKey: " + canaryKey,
				},
			},
		}
		detail, err := minifyDetail(params)
		if err != nil {
			t.Fatalf("minifyDetail: %v", err)
		}
		raw, _ := json.Marshal(detail)
		if strings.Contains(string(raw), canaryKey) {
			t.Fatalf("AgentgatewayParameters detail leaked canary key: %s", raw)
		}
	})

	t.Run("DynamoGraphDeployment v1beta1 spec.components[], readiness ratio, Ready=False precedence, and env redaction", func(t *testing.T) {
		dgd := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "nvidia.com/v1beta1",
				"kind":       "DynamoGraphDeployment",
				"metadata":   map[string]any{"name": "llama3-dynamo", "namespace": "serving", "generation": int64(2)},
				"spec": map[string]any{
					"backendFramework": "vllm",
					"components": []any{
						map[string]any{
							"name": "Frontend",
							"extraPodSpec": map[string]any{
								"mainContainer": map[string]any{
									"env": []any{
										map[string]any{"name": "HF_TOKEN", "value": canaryKey},
										map[string]any{"name": "SECRET_REF_ENV", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "hf-secret", "key": "token"}}},
									},
								},
							},
						},
						map[string]any{"name": "Worker"},
					},
				},
				"status": map[string]any{
					"observedGeneration": int64(2),
					"state":              "successful",
					"components":         map[string]any{"Frontend": map[string]any{"ready": true}},
					"conditions": []any{map[string]any{
						"type":    "Ready",
						"status":  "False",
						"reason":  "WorkerPending",
						"message": "Worker component not scheduled",
					}},
				},
			},
		}
		s := summarizeUnstructured(dgd)
		if s.Type != "vllm" || s.Ready != "1/2 ready" || s.Status != "WorkerPending" || !strings.Contains(s.Issue, "Worker component not scheduled") {
			t.Fatalf("Dynamo v1beta1 summary = %+v", s)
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

	t.Run("DynamoComponentDeployment v1beta1 schema and stale observedGeneration", func(t *testing.T) {
		dcd := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "nvidia.com/v1beta1",
				"kind":       "DynamoComponentDeployment",
				"metadata":   map[string]any{"name": "llama-worker", "namespace": "serving", "generation": int64(2)},
				"spec":       map[string]any{"type": "worker", "replicas": int64(2)},
				"status": map[string]any{
					"observedGeneration": int64(1),
					"component":          map[string]any{"readyReplicas": int64(2)},
					"conditions":         []any{map[string]any{"type": "Ready", "status": "True"}},
				},
			},
		}
		s := summarizeUnstructured(dcd)
		if s.Type != "worker" || s.Ready != "2/2" || s.Status != "Updating" {
			t.Fatalf("stale DCD summary = %+v, want Type=worker Ready=2/2 Status=Updating", s)
		}

		// When readyReplicas is absent, do not manufacture 0/2.
		noObserved := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "nvidia.com/v1beta1",
				"kind":       "DynamoComponentDeployment",
				"metadata":   map[string]any{"name": "llama-worker-new", "namespace": "serving"},
				"spec":       map[string]any{"type": "worker", "replicas": int64(2)},
				"status":     map[string]any{},
			},
		}
		s2 := summarizeUnstructured(noObserved)
		if s2.Ready != "" || s2.Desired != 2 {
			t.Fatalf("unobserved DCD summary = %+v, want Ready='' Desired=2", s2)
		}

		// v1alpha1 status.service.readyReplicas + Grove PodCliqueScalingGroup availableReplicas
		alphaDCD := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "nvidia.com/v1alpha1",
				"kind":       "DynamoComponentDeployment",
				"metadata":   map[string]any{"name": "alpha-worker", "namespace": "serving"},
				"spec":       map[string]any{"componentType": "worker", "replicas": int64(3)},
				"status":     map[string]any{"service": map[string]any{"readyReplicas": int64(3)}},
			},
		}
		sa := summarizeUnstructured(alphaDCD)
		if sa.Ready != "3/3" || sa.Status != "Ready" {
			t.Fatalf("v1alpha1 DCD summary = %+v, want 3/3 Ready", sa)
		}

		groveDGD := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "nvidia.com/v1beta1",
				"kind":       "DynamoGraphDeployment",
				"metadata":   map[string]any{"name": "grove-graph", "namespace": "serving"},
				"spec":       map[string]any{"backendFramework": "vllm"},
				"status": map[string]any{
					"state": "successful",
					"components": map[string]any{
						"WorkerClique": map[string]any{"replicas": int64(2), "availableReplicas": int64(2)},
					},
				},
			},
		}
		sg := summarizeUnstructured(groveDGD)
		if sg.Ready != "1/1 ready" {
			t.Fatalf("Grove PodCliqueScalingGroup summary = %+v, want 1/1 ready", sg)
		}
	})

	t.Run("KubeAI Model distinguishes scale-to-zero, awaiting, scaling down, and redacts env+files+args+url", func(t *testing.T) {
		// Intentional scale-to-zero
		idle := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "kubeai.org/v1",
				"kind":       "Model",
				"metadata":   map[string]any{"name": "gemma-2b", "namespace": "serving"},
				"spec": map[string]any{
					"engine":          "VLLM",
					"url":             "https://user:" + canaryKey + "@models.example.com/gemma-2b?token=" + canaryKey,
					"adapters":        []any{map[string]any{"name": "lora-1", "url": "https://user:" + canaryKey + "@models.example.com/lora?sig=" + canaryKey}},
					"resourceProfile": "nvidia-gpu-l4:1",
					"minReplicas":     int64(0),
					"args":            []any{"--max-model-len=4096", "--api-key", canaryKey},
					"env":             map[string]any{"HUGGING_FACE_HUB_TOKEN": canaryKey},
					"files":           []any{map[string]any{"path": "/etc/secret.conf", "content": "token=" + canaryKey}},
				},
				"status": map[string]any{
					"replicas": map[string]any{"all": int64(0), "ready": int64(0)},
					"cache":    map[string]any{"loaded": true},
				},
			},
		}
		s := summarizeUnstructured(idle)
		if s.Status != "Scaled to zero" || s.Issue != "" || s.Type != "VLLM" || s.Ready != "0/0" || strings.Contains(s.Target, canaryKey) {
			t.Fatalf("KubeAI scale-to-zero summary = %+v", s)
		}
		detail, err := minifyDetail(idle)
		if err != nil {
			t.Fatalf("minifyDetail: %v", err)
		}
		raw, _ := json.Marshal(detail)
		if strings.Contains(string(raw), canaryKey) {
			t.Fatalf("KubeAI Model detail leaked canary key: %s", raw)
		}
		if !strings.Contains(string(raw), "/etc/secret.conf") || !strings.Contains(string(raw), "--max-model-len=4096") {
			t.Fatalf("KubeAI Model detail dropped safe path/arg: %s", raw)
		}

		// Scale-down (spec.replicas=1, all=3, ready=3) -> Scaling down with Desired=1 (never Desired=3!)
		scalingDown := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "kubeai.org/v1",
				"kind":       "Model",
				"metadata":   map[string]any{"name": "llama-draining", "namespace": "serving"},
				"spec":       map[string]any{"engine": "VLLM", "replicas": int64(1), "minReplicas": int64(0)},
				"status":     map[string]any{"replicas": map[string]any{"all": int64(3), "ready": int64(3)}},
			},
		}
		sd := summarizeUnstructured(scalingDown)
		if sd.Status != "Scaling down" || sd.Desired != 1 {
			t.Fatalf("KubeAI scaling down summary = %+v, want Scaling down Desired=1", sd)
		}

		// Omitted spec.replicas and spec.minReplicas -> never invent Desired from observed all.
		observedOnly := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "kubeai.org/v1",
				"kind":       "Model",
				"metadata":   map[string]any{"name": "llama-obs", "namespace": "serving"},
				"spec":       map[string]any{"engine": "VLLM"},
				"status":     map[string]any{"replicas": map[string]any{"all": int64(3), "ready": int64(3)}},
			},
		}
		so := summarizeUnstructured(observedOnly)
		if so.Desired != 0 || so.Ready != "3/3 observed" || so.Status != "Ready" {
			t.Fatalf("KubeAI observed-only summary = %+v, want Desired=0 Ready='3/3 observed'", so)
		}

		// Missing capacity with minReplicas=2 -> Awaiting replicas (never Scaled to zero!)
		awaiting := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "kubeai.org/v1",
				"kind":       "Model",
				"metadata":   map[string]any{"name": "llama-70b", "namespace": "serving"},
				"spec":       map[string]any{"engine": "VLLM", "replicas": int64(2), "minReplicas": int64(2)},
				"status":     map[string]any{"replicas": map[string]any{"all": int64(0), "ready": int64(0)}},
			},
		}
		sa := summarizeUnstructured(awaiting)
		if sa.Status != "Awaiting replicas" || sa.Desired != 2 || sa.Ready != "0/2" || sa.Issue == "" {
			t.Fatalf("KubeAI awaiting summary = %+v, want Awaiting replicas 0/2", sa)
		}

		// Partial replicas (1/2) -> Scaling with Desired=2 (never Ready 1/1!)
		scaling := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "kubeai.org/v1",
				"kind":       "Model",
				"metadata":   map[string]any{"name": "llama-70b", "namespace": "serving"},
				"spec":       map[string]any{"engine": "VLLM", "replicas": int64(2), "minReplicas": int64(2)},
				"status":     map[string]any{"replicas": map[string]any{"all": int64(1), "ready": int64(1)}},
			},
		}
		ss := summarizeUnstructured(scaling)
		if ss.Status != "Scaling" || ss.Desired != 2 || ss.Ready != "1/2" {
			t.Fatalf("KubeAI scaling summary = %+v, want Scaling 1/2 Desired=2", ss)
		}
	})

	t.Run("Unsupported API versions fall back to generic summary while preserving redaction", func(t *testing.T) {
		futureModel := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "kubeai.org/v2",
				"kind":       "Model",
				"metadata":   map[string]any{"name": "future-model", "namespace": "serving"},
				"spec":       map[string]any{"engine": "VLLM", "env": map[string]any{"TOKEN": canaryKey}},
				"status":     map[string]any{"replicas": map[string]any{"all": int64(0), "ready": int64(0)}},
			},
		}
		sf := summarizeUnstructured(futureModel)
		if sf.Status == "Scaled to zero" || sf.Type == "VLLM" {
			t.Fatalf("unsupported kubeai.org/v2 should not run v1 summary extractor: %+v", sf)
		}
		detail, err := minifyDetail(futureModel)
		if err != nil {
			t.Fatalf("minifyDetail: %v", err)
		}
		raw, _ := json.Marshal(detail)
		if strings.Contains(string(raw), canaryKey) {
			t.Fatalf("unsupported kubeai.org/v2 must still redact inline env secrets: %s", raw)
		}
	})
}
