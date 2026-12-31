package context

import (
	"encoding/json"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const credentialSentinel = "CRED-SENTINEL"

func credentialObject(apiVersion, kind string, spec map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion, "kind": kind,
		"metadata": map[string]any{"name": "x", "namespace": "ns", "annotations": map[string]any{
			"kubectl.kubernetes.io/last-applied-configuration": `{"spec":"` + credentialSentinel + `"}`,
		}},
		"spec": spec,
	}}
}

func TestCredentialCRDValuesNeverReachAIContext(t *testing.T) {
	webhookSpec := func() map[string]any {
		return map[string]any{
			"url":     "https://hook.example.com/issue?token=" + credentialSentinel,
			"method":  "POST",
			"headers": map[string]any{"X-Api-Key": credentialSentinel},
			"body":    `{"key":"` + credentialSentinel + `"}`,
			"result":  map[string]any{"jsonPath": "$.token"},
			"secrets": []any{map[string]any{"name": "auth", "secretRef": map[string]any{"name": "hook-auth", "key": "token"}}},
		}
	}
	fakeSpec := func() map[string]any {
		return map[string]any{"data": map[string]any{"DB_AUTH": credentialSentinel}}
	}
	s3Output := func() map[string]any {
		return map[string]any{"s3": map[string]any{
			"s3_bucket":   "logs",
			"aws_sec_key": map[string]any{"value": credentialSentinel},
			"aws_key_id":  map[string]any{"valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "s3", "key": "id"}}},
		}}
	}
	cases := []struct {
		name string
		obj  func() *unstructured.Unstructured
		keep []string
	}{
		{"Fake", func() *unstructured.Unstructured {
			return credentialObject("generators.external-secrets.io/v1alpha1", "Fake", fakeSpec())
		}, []string{`"DB_AUTH"`}},
		{"Webhook", func() *unstructured.Unstructured {
			return credentialObject("generators.external-secrets.io/v1alpha1", "Webhook", webhookSpec())
		}, []string{`"X-Api-Key"`, "hook.example.com", "hook-auth", "$.token"}},
		{"ClusterGenerator", func() *unstructured.Unstructured {
			return credentialObject("generators.external-secrets.io/v1alpha1", "ClusterGenerator", map[string]any{
				"kind": "Webhook", "generator": map[string]any{"webhookSpec": webhookSpec(), "fakeSpec": fakeSpec()},
			})
		}, []string{`"X-Api-Key"`, `"DB_AUTH"`}},
		{"GeneratorState", func() *unstructured.Unstructured {
			return credentialObject("generators.external-secrets.io/v1alpha1", "GeneratorState", map[string]any{
				"resource": map[string]any{"apiVersion": "generators.external-secrets.io/v1alpha1", "kind": "Fake", "spec": fakeSpec()},
				"state":    map[string]any{"secret": credentialSentinel, "nested": []any{credentialSentinel}},
			})
		}, []string{`"DB_AUTH"`, `"secret"`}},
		{"ClusterReport", func() *unstructured.Unstructured {
			u := credentialObject("config.projectsveltos.io/v1beta1", "ClusterReport", nil)
			u.Object["status"] = map[string]any{
				"releaseReports": []any{map[string]any{
					"chartName": "shop", "action": "Update Values", "message": " ui:\n+  message: " + credentialSentinel,
				}},
				"resourceReports": []any{map[string]any{
					"resource": map[string]any{"kind": "Secret", "name": "settings"},
					"action":   "Update", "message": "--- deployed: Secret settings\n+++ proposed: Secret settings\n@@ -6,3 +6,3 @@\n   d: abc\n-  e: " + credentialSentinel + "\n+  e: c2VjcmV0",
				}},
				"helmResourceReports": []any{map[string]any{
					"resource": map[string]any{"kind": "Secret", "group": ""},
					"action":   "Error", "message": "invalid value " + credentialSentinel,
				}},
				"kustomizeResourceReports": []any{map[string]any{
					"resource": map[string]any{"kind": "Secret"}, "message": credentialSentinel,
				}},
			}
			return u
		}, []string{"settings", "Update", "Error", "shop", "Update Values"}},
		{"ClusterSummary", func() *unstructured.Unstructured {
			u := credentialObject("config.projectsveltos.io/v1beta1", "ClusterSummary", map[string]any{"clusterProfileSpec": map[string]any{"helmCharts": []any{map[string]any{"releaseName": "shop", "values": credentialSentinel}}}})
			failure := map[string]any{"failureMessage": `error executing template "` + credentialSentinel + ` {{.missing}}": missing key`}
			u.Object["status"] = map[string]any{
				"featureSummaries": []any{failure}, "helmReleaseSummaries": []any{failure},
				"pendingFeatures": []any{map[string]any{"message": failure["failureMessage"]}},
			}
			return u
		}, []string{"shop"}},
		{"ClusterSummary patch", func() *unstructured.Unstructured {
			u := credentialObject("config.projectsveltos.io/v1beta1", "ClusterSummary", nil)
			msg := "chart=shop: failed to unmarshal patch 'key:\n  " + credentialSentinel + "': invalid YAML"
			u.Object["status"] = map[string]any{
				"featureSummaries": []any{map[string]any{"failureMessage": msg}},
				"pendingFeatures":  []any{map[string]any{"message": msg}},
			}
			return u
		}, []string{"chart=shop"}},
		{"Output", func() *unstructured.Unstructured {
			return credentialObject("logging.banzaicloud.io/v1beta1", "Output", s3Output())
		}, []string{`"aws_sec_key"`, "secretKeyRef"}},
		{"SyslogNGClusterOutput", func() *unstructured.Unstructured {
			return credentialObject("logging.banzaicloud.io/v1beta1", "SyslogNGClusterOutput", map[string]any{
				"mongodb": map[string]any{"uri": map[string]any{"value": credentialSentinel}},
			})
		}, []string{`"uri"`}},
		{"Kargo ProjectConfig", func() *unstructured.Unstructured {
			u := credentialObject("kargo.akuity.io/v1alpha1", "ProjectConfig", nil)
			u.Object["status"] = map[string]any{"webhookReceivers": []any{map[string]any{
				"name": "docker-hub", "path": "/webhooks/dockerhub/" + credentialSentinel, "url": "https://kargo.example.com/webhooks/dockerhub/" + credentialSentinel,
			}}}
			return u
		}, []string{"docker-hub"}},
		{"Kargo ClusterConfig", func() *unstructured.Unstructured {
			u := credentialObject("kargo.akuity.io/v1alpha1", "ClusterConfig", nil)
			u.Object["status"] = map[string]any{"webhookReceivers": []any{map[string]any{
				"name": "docker-hub", "path": "/webhooks/dockerhub/" + credentialSentinel, "url": "https://kargo.example.com/webhooks/dockerhub/" + credentialSentinel,
			}}}
			return u
		}, []string{"docker-hub"}},
	}
	for _, tc := range cases {
		for _, level := range []VerbosityLevel{LevelSummary, LevelDetail, LevelCompact} {
			raw, _ := json.Marshal(MinifyUnstructured(tc.obj(), level))
			if strings.Contains(string(raw), credentialSentinel) {
				t.Errorf("%s at level %d leaks a credential: %s", tc.name, level, raw)
			}
		}
		raw, _ := json.Marshal(MinifyUnstructured(tc.obj(), LevelDetail))
		for _, want := range tc.keep {
			if !strings.Contains(string(raw), want) {
				t.Errorf("%s drops %s, which names what is configured: %s", tc.name, want, raw)
			}
		}
	}
}

// A non-credential value field of a logging output, such as GCS object
// metadata, is configuration and stays.
func TestLoggingOutputKeepsNonSecretValues(t *testing.T) {
	obj := credentialObject("logging.banzaicloud.io/v1beta1", "Output", map[string]any{
		"gcs": map[string]any{"object_metadata": []any{map[string]any{"key": "team", "value": "payments"}}},
	})
	raw, _ := json.Marshal(MinifyUnstructured(obj, LevelDetail))
	if !strings.Contains(string(raw), `"payments"`) {
		t.Errorf("object metadata value was redacted: %s", raw)
	}
}

func TestCredentialCRDRedactionIgnoresOtherGroups(t *testing.T) {
	obj := credentialObject("example.com/v1", "Fake", map[string]any{"data": map[string]any{"DB_AUTH": credentialSentinel}})
	obj.SetAnnotations(nil)
	raw, _ := json.Marshal(MinifyUnstructured(obj, LevelDetail))
	if !strings.Contains(string(raw), credentialSentinel) {
		t.Errorf("a foreign Fake is not this redaction's to touch: %s", raw)
	}
}

func TestCredentialCRDRedactionToleratesMissingSpec(t *testing.T) {
	for _, kind := range []string{"Fake", "Webhook", "ClusterGenerator", "GeneratorState"} {
		for _, spec := range []any{nil, "absent"} {
			obj := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "generators.external-secrets.io/v1alpha1", "kind": kind,
				"metadata": map[string]any{"name": "x", "namespace": "ns"},
			}}
			if spec == nil {
				obj.Object["spec"] = nil
			}
			for _, level := range []VerbosityLevel{LevelDetail, LevelCompact} {
				MinifyUnstructured(obj.DeepCopy(), level)
			}
		}
	}
}

func TestCredentialCRDRedactionAddsNoFields(t *testing.T) {
	obj := credentialObject("generators.external-secrets.io/v1alpha1", "Webhook", map[string]any{"url": "https://hook.example.com/x"})
	raw, _ := json.Marshal(MinifyUnstructured(obj, LevelDetail))
	for _, field := range []string{`"headers"`, `"body"`} {
		if strings.Contains(string(raw), field) {
			t.Errorf("redaction added %s: %s", field, raw)
		}
	}
}
