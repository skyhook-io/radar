package sveltos

import (
	"slices"
	"testing"

	"github.com/skyhook-io/radar/pkg/k8score"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestSpecReadsSecret(t *testing.T) {
	tests := []struct {
		name string
		spec map[string]any
		want bool
	}{
		{
			name: "nil spec",
			spec: nil,
			want: false,
		},
		{
			name: "plain configmap policyRef and helm chart",
			spec: map[string]any{
				"syncMode":        "DryRun",
				"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "prod"}},
				"policyRefs": []any{
					map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cm", "deploymentType": "Remote"},
				},
				"helmCharts": []any{
					map[string]any{
						"repositoryURL":    "https://stefanprodan.github.io/podinfo",
						"repositoryName":   "podinfo",
						"chartName":        "podinfo/podinfo",
						"chartVersion":     "6.17.0",
						"releaseName":      "podinfo",
						"releaseNamespace": "apps",
						"helmChartAction":  "Install",
						"values":           "replicaCount: 2\n",
					},
				},
			},
			want: false,
		},
		{
			name: "templateResourceRefs referencing core Secret",
			spec: map[string]any{
				"templateResourceRefs": []any{
					map[string]any{
						"identifier": "DBCreds",
						"resource": map[string]any{
							"apiVersion": "v1",
							"kind":       "Secret",
							"namespace":  "prod",
							"name":       "db-creds",
						},
					},
				},
			},
			want: true,
		},
		{
			name: "templateResourceRefs referencing ConfigMap only",
			spec: map[string]any{
				"templateResourceRefs": []any{
					map[string]any{
						"identifier": "Cfg",
						"resource": map[string]any{
							"apiVersion": "v1",
							"kind":       "ConfigMap",
							"namespace":  "prod",
							"name":       "cfg",
						},
					},
				},
			},
			want: false,
		},
		{
			name: "policyRefs referencing Secret",
			spec: map[string]any{
				"policyRefs": []any{
					map[string]any{
						"kind":           "Secret",
						"namespace":      "platform",
						"name":           "manifests",
						"deploymentType": "Remote",
					},
				},
			},
			want: true,
		},
		{
			name: "helmCharts valuesFrom referencing Secret",
			spec: map[string]any{
				"helmCharts": []any{
					map[string]any{
						"repositoryURL":    "https://charts.example.io",
						"repositoryName":   "example",
						"chartName":        "example/app",
						"chartVersion":     "1.2.3",
						"releaseName":      "app",
						"releaseNamespace": "apps",
						"helmChartAction":  "Install",
						"valuesFrom": []any{
							map[string]any{"kind": "Secret", "namespace": "apps", "name": "app-values"},
						},
					},
				},
			},
			want: true,
		},
		{
			name: "kustomizationRefs directly referencing Secret",
			spec: map[string]any{
				"kustomizationRefs": []any{
					map[string]any{
						"kind":           "Secret",
						"namespace":      "apps",
						"name":           "kust-archive",
						"path":           "./overlays/prod",
						"deploymentType": "Remote",
					},
				},
			},
			want: true,
		},
		{
			name: "kustomizationRefs valuesFrom referencing Secret",
			spec: map[string]any{
				"kustomizationRefs": []any{
					map[string]any{
						"kind":           "GitRepository",
						"namespace":      "flux-system",
						"name":           "infra",
						"path":           "./clusters/prod",
						"deploymentType": "Remote",
						"valuesFrom": []any{
							map[string]any{"kind": "Secret", "namespace": "apps", "name": "kust-vars"},
						},
					},
				},
			},
			want: true,
		},
		{
			name: "patchesFrom referencing Secret",
			spec: map[string]any{
				"patchesFrom": []any{
					map[string]any{"kind": "Secret", "namespace": "apps", "name": "patch-data"},
				},
			},
			want: true,
		},
		{
			name: "future nested content field referencing Secret",
			spec: map[string]any{
				"futureSources": []any{
					map[string]any{
						"source": map[string]any{"kind": "Secret", "name": "future-secret"},
					},
				},
			},
			want: true,
		},
		{
			name: "case-insensitive secret kind",
			spec: map[string]any{
				"policyRefs": []any{map[string]any{"kind": "secret", "namespace": "apps", "name": "s"}},
			},
			want: true,
		},
		{
			name: "non-core group kind named Secret is ignored",
			spec: map[string]any{
				"templateResourceRefs": []any{
					map[string]any{
						"identifier": "Custom",
						"resource": map[string]any{
							"apiVersion": "custom.example.io/v1",
							"kind":       "Secret",
							"namespace":  "apps",
							"name":       "not-core",
						},
					},
				},
			},
			want: false,
		},
		{
			name: "excluded: helmCharts registryCredentialsConfig.credentials Secret",
			spec: map[string]any{
				"helmCharts": []any{
					map[string]any{
						"repositoryURL":    "oci://ghcr.io/org/charts",
						"repositoryName":   "org",
						"chartName":        "private-chart",
						"chartVersion":     "1.0.0",
						"releaseName":      "private-chart",
						"releaseNamespace": "apps",
						"helmChartAction":  "Install",
						"registryCredentialsConfig": map[string]any{
							"credentials": map[string]any{"kind": "Secret", "namespace": "sveltos", "name": "regcred"},
							"plainHTTP":   false,
						},
					},
				},
			},
			want: false,
		},
		{
			name: "excluded: policyRefs remoteURL secretRef",
			spec: map[string]any{
				"policyRefs": []any{
					map[string]any{
						"deploymentType": "Remote",
						"remoteURL": map[string]any{
							"url": "https://example.com/manifests.yaml",
							"secretRef": map[string]any{
								"apiVersion": "v1",
								"kind":       "Secret",
								"namespace":  "projectsveltos",
								"name":       "remote-auth",
							},
						},
					},
				},
			},
			want: false,
		},
		{
			name: "excluded: kustomizationRefs remoteURL secretRef",
			spec: map[string]any{
				"kustomizationRefs": []any{
					map[string]any{
						"path":           "./overlays/prod",
						"deploymentType": "Remote",
						"remoteURL": map[string]any{
							"url": "https://example.com/kust.tar.gz",
							"secretRef": map[string]any{
								"apiVersion": "v1",
								"kind":       "Secret",
								"namespace":  "projectsveltos",
								"name":       "remote-auth",
							},
						},
					},
				},
			},
			want: false,
		},
		{
			name: "excluded: driftExclusions target selecting Secret",
			spec: map[string]any{
				"driftExclusions": []any{
					map[string]any{
						"paths":  []any{"/data/tls.crt"},
						"target": map[string]any{"kind": "Secret", "namespace": "apps", "name": "app-tls"},
					},
				},
			},
			want: false,
		},
		{
			name: "excluded: patches target selecting Secret",
			spec: map[string]any{
				"patches": []any{
					map[string]any{
						"target": map[string]any{"kind": "Secret", "namespace": "apps", "name": "app-tls"},
						"patch":  "- op: add\n  path: /metadata/labels/env\n  value: prod\n",
					},
				},
			},
			want: false,
		},
		{
			name: "free-form map: extraLabels with kind Secret is not a source",
			spec: map[string]any{
				"extraLabels": map[string]any{"kind": "Secret", "tier": "platform"},
			},
			want: false,
		},
		{
			name: "free-form map: extraAnnotations with kind Secret is not a source",
			spec: map[string]any{
				"extraAnnotations": map[string]any{"kind": "Secret", "owner": "platform"},
			},
			want: false,
		},
		{
			name: "free-form map: kustomizationRefs inline values map with kind Secret is not a source",
			spec: map[string]any{
				"kustomizationRefs": []any{
					map[string]any{
						"kind":           "GitRepository",
						"namespace":      "flux-system",
						"name":           "infra",
						"path":           "./clusters/prod",
						"deploymentType": "Remote",
						"values":         map[string]any{"kind": "Secret", "env": "prod"},
					},
				},
			},
			want: false,
		},
		{
			name: "free-form map: clusterSelector matchLabels and helm options labels with kind Secret are not sources",
			spec: map[string]any{
				"clusterSelector": map[string]any{
					"matchLabels": map[string]any{"kind": "Secret"},
				},
				"helmCharts": []any{
					map[string]any{
						"repositoryURL":    "https://charts.example.io",
						"repositoryName":   "example",
						"chartName":        "example/app",
						"chartVersion":     "1.0.0",
						"releaseName":      "app",
						"releaseNamespace": "apps",
						"options": map[string]any{
							"installOptions": map[string]any{
								"labels": map[string]any{"kind": "Secret"},
							},
						},
					},
				},
			},
			want: false,
		},
		{
			name: "registryCredentialsConfig and extraLabels excluded while sibling valuesFrom Secret is still detected",
			spec: map[string]any{
				"extraLabels": map[string]any{"kind": "Secret"},
				"helmCharts": []any{
					map[string]any{
						"repositoryURL":    "oci://ghcr.io/org/charts",
						"repositoryName":   "org",
						"chartName":        "private-chart",
						"chartVersion":     "1.0.0",
						"releaseName":      "private-chart",
						"releaseNamespace": "apps",
						"registryCredentialsConfig": map[string]any{
							"credentials": map[string]any{"kind": "Secret", "namespace": "sveltos", "name": "regcred"},
						},
						"valuesFrom": []any{
							map[string]any{"kind": "Secret", "namespace": "apps", "name": "app-secret-values"},
						},
					},
				},
			},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SpecReadsSecret(tt.spec); got != tt.want {
				t.Errorf("SpecReadsSecret() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestProfileReadsSecretAndSummaryEmbeddedSpec(t *testing.T) {
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "p"},
		"spec": map[string]any{
			"templateResourceRefs": []any{
				map[string]any{"resource": map[string]any{"apiVersion": "v1", "kind": "Secret", "name": "s"}},
			},
		},
	}}
	if !ProfileReadsSecret(cp) {
		t.Error("expected ClusterProfile with Secret templateResourceRef to read Secret")
	}

	sum := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata":   map[string]any{"name": "p-sveltos-c", "namespace": "fleet"},
		"spec": map[string]any{
			"clusterProfileSpec": map[string]any{
				"policyRefs": []any{map[string]any{"kind": "Secret", "name": "s"}},
			},
		},
	}}
	if !HasEmbeddedProfileSpec(sum) {
		t.Error("expected HasEmbeddedProfileSpec=true")
	}
	if !ProfileReadsSecret(sum) {
		t.Error("expected ClusterSummary with Secret policyRef in clusterProfileSpec to read Secret")
	}

	sumNoSpec := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata":   map[string]any{"name": "p-sveltos-c", "namespace": "fleet"},
		"spec":       map[string]any{"clusterName": "c"},
	}}
	if HasEmbeddedProfileSpec(sumNoSpec) {
		t.Error("expected HasEmbeddedProfileSpec=false when clusterProfileSpec is absent")
	}
	if ProfileReadsSecret(nil) {
		t.Error("expected ProfileReadsSecret(nil)=false")
	}
}

func TestReadPlanWithOptions_SecretSourceWithholdingAndHashEquivalence(t *testing.T) {
	prof := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "secret-prof", "uid": "uid-1"},
		"spec": map[string]any{
			"syncMode": "DryRun",
			"templateResourceRefs": []any{
				map[string]any{"resource": map[string]any{"apiVersion": "v1", "kind": "Secret", "name": "s"}},
			},
			"policyRefs": []any{map[string]any{"kind": "ConfigMap", "name": "cm"}},
			"helmCharts": []any{map[string]any{"chartName": "app"}},
		},
	}}

	makeRep := func(cmDiff, errMsg string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterReport",
			"metadata":   map[string]any{"name": "secret-prof--sveltos--c", "namespace": "fleet"},
			"status": map[string]any{
				"resourceReports": []any{
					map[string]any{"action": "Update", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cm"}, "message": cmDiff},
					map[string]any{"action": "Error", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cm-err"}, "message": errMsg},
					map[string]any{"action": "Update", "resource": map[string]any{"kind": "Secret", "namespace": "apps", "name": "sec"}, "message": k8score.SveltosSecretDiffWithheld},
					map[string]any{"action": "No Action", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "same"}},
				},
				"releaseReports": []any{
					map[string]any{"action": "Update Values", "chartName": "app", "releaseNamespace": "apps", "message": k8score.SveltosValuesDiffWithheld},
				},
			},
		}}
	}

	repA := makeRep("--- old\n+++ new\n- val: secret-alpha\n", "webhook rejected secret-alpha")
	repB := makeRep("--- old\n+++ new\n- val: secret-beta\n", "webhook rejected secret-beta")

	planA := ReadPlanWithOptions(prof, repA, nil, nil, ReadPlanOptions{Detail: PlanDetailFull, WithholdSecretSource: true})
	planB := ReadPlanWithOptions(prof, repB, nil, nil, ReadPlanOptions{Detail: PlanDetailFull, WithholdSecretSource: true})

	if planA.Detail != PlanDetailFull || !slices.Contains(planA.WithheldReasons, WithheldSecretSourceProfile) || planA.EntriesExcludedNoAction != 1 {
		t.Fatalf("planA = %+v, want detail=full WithheldReasons including secret_source_profile and 1 excluded No Action", planA)
	}
	if planA.Hash != planB.Hash {
		t.Fatalf("secret-source withheld plans with differing diffs/messages must share identical hash: %s != %s", planA.Hash, planB.Hash)
	}
	for _, e := range planA.Entries {
		if e.Diff != "" || e.Note != "" {
			t.Errorf("secret-source plan leaked diff/note on %+v", e)
		}
		switch e.Ref.Name {
		case "cm", "cm-err":
			if e.WithheldReason != WithheldSecretSourceProfile {
				t.Errorf("entry %s withheldReason = %q, want %q", e.Ref.Name, e.WithheldReason, WithheldSecretSourceProfile)
			}
		case "sec":
			if e.WithheldReason != WithheldSecretObject {
				t.Errorf("entry %s withheldReason = %q, want %q", e.Ref.Name, e.WithheldReason, WithheldSecretObject)
			}
		case "app":
			if e.WithheldReason != WithheldHelmValues {
				t.Errorf("entry %s withheldReason = %q, want %q", e.Ref.Name, e.WithheldReason, WithheldHelmValues)
			}
		default:
			t.Errorf("unexpected entry in planA: %+v", e)
		}
	}

	// Full reader (WithholdSecretSource=false) distinguishes differing diffs.
	fullA := ReadPlanWithOptions(prof, repA, nil, nil, ReadPlanOptions{Detail: PlanDetailFull})
	fullB := ReadPlanWithOptions(prof, repB, nil, nil, ReadPlanOptions{Detail: PlanDetailFull})
	if fullA.Hash == fullB.Hash {
		t.Fatalf("full reader should see distinct hashes for differing diffs")
	}
}
