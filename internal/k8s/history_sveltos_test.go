package k8s

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

const sveltosV1Beta1 = "config.projectsveltos.io/v1beta1"

func sveltosClusterRef(kind, ns, name string) map[string]any {
	apiVersion := "lib.projectsveltos.io/v1beta1"
	if kind == "Cluster" {
		apiVersion = "cluster.x-k8s.io/v1beta1"
	}
	return map[string]any{
		"apiVersion": apiVersion,
		"kind":       kind,
		"namespace":  ns,
		"name":       name,
	}
}

func sveltosProfile(kind, ns, name string, mutate ...func(map[string]any)) *unstructured.Unstructured {
	meta := map[string]any{
		"name":            name,
		"uid":             "prof-uid-" + name,
		"resourceVersion": "1",
		"generation":      int64(1),
		"annotations":     map[string]any{},
	}
	if ns != "" {
		meta["namespace"] = ns
	}
	obj := map[string]any{
		"apiVersion": sveltosV1Beta1,
		"kind":       kind,
		"metadata":   meta,
		"spec": map[string]any{
			"syncMode": "Continuous",
			"tier":     int64(100),
		},
		"status": map[string]any{
			"matchingClusters": []any{
				sveltosClusterRef("SveltosCluster", "fleet", "spoke-a"),
				sveltosClusterRef("SveltosCluster", "fleet", "spoke-b"),
			},
		},
	}
	for _, m := range mutate {
		m(obj)
	}
	return &unstructured.Unstructured{Object: obj}
}

func sveltosSummary(name, syncMode string, mutate ...func(map[string]any)) *unstructured.Unstructured {
	obj := map[string]any{
		"apiVersion": sveltosV1Beta1,
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"name":            name,
			"namespace":       "fleet",
			"uid":             "sum-uid-" + name,
			"resourceVersion": "1",
			"generation":      int64(1),
		},
		"spec": map[string]any{
			"clusterName":      "spoke-a",
			"clusterNamespace": "fleet",
			"clusterType":      "Sveltos",
			"clusterProfileSpec": map[string]any{
				"syncMode": syncMode,
				"tier":     int64(100),
			},
		},
		"status": map[string]any{
			"dependencies":      "no dependencies",
			"nextReconcileTime": "2026-12-06T12:00:00Z",
			"featureSummaries": []any{
				map[string]any{
					"featureID":       "Helm",
					"status":          "Provisioned",
					"lastAppliedTime": "2026-12-06T11:59:00Z",
					"hash":            "abc123",
				},
			},
			"helmReleaseSummaries": []any{
				map[string]any{
					"releaseNamespace": "podinfo",
					"releaseName":      "podinfo",
					"chartVersion":     "6.17.0",
					"status":           "Managing",
					"lastCheckedTime":  "2026-12-06T11:59:00Z",
				},
			},
		},
	}
	for _, m := range mutate {
		m(obj)
	}
	return &unstructured.Unstructured{Object: obj}
}

func sveltosClusterReport(apiVersion string, mutate ...func(map[string]any)) *unstructured.Unstructured {
	obj := map[string]any{
		"apiVersion": apiVersion,
		"kind":       "ClusterReport",
		"metadata": map[string]any{
			"name":            "team-quotas--sveltos--spoke-a",
			"namespace":       "fleet",
			"uid":             "rep-uid-1",
			"resourceVersion": "1",
		},
		"spec": map[string]any{
			"clusterName":      "spoke-a",
			"clusterNamespace": "fleet",
		},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{
					"action":  "Update",
					"message": "--- deployed: ConfigMap team-quotas\n+++ proposed: ConfigMap team-quotas\n-  cpu: \"40\"\n+  cpu: \"60\"\n",
					"resource": map[string]any{
						"group":           "",
						"version":         "v1",
						"kind":            "ConfigMap",
						"namespace":       "platform-baseline",
						"name":            "team-quotas",
						"lastAppliedTime": "2026-12-06T12:00:00Z",
					},
				},
			},
		},
	}
	for _, m := range mutate {
		m(obj)
	}
	return &unstructured.Unstructured{Object: obj}
}

func diffContainsString(d *DiffInfo, needle string) bool {
	if d == nil {
		return false
	}
	if strings.Contains(d.Summary, needle) {
		return true
	}
	raw, _ := json.Marshal(d.Fields)
	return strings.Contains(string(raw), needle)
}

func TestSveltosProfileDiff_MatchingClustersAndNoise(t *testing.T) {
	for _, tc := range []struct {
		kind, ns string
	}{
		{"ClusterProfile", ""},
		{"Profile", "fleet"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			base := sveltosProfile(tc.kind, tc.ns, "canary-config")

			// Reorder-only matchingClusters plus resourceVersion/managedFields churn -> nil.
			reordered := base.DeepCopy()
			reordered.SetResourceVersion("2")
			_ = unstructured.SetNestedSlice(reordered.Object, []any{
				sveltosClusterRef("SveltosCluster", "fleet", "spoke-b"),
				sveltosClusterRef("SveltosCluster", "fleet", "spoke-a"),
			}, "status", "matchingClusters")
			if d := ComputeDiff(tc.kind, base, reordered); d != nil {
				t.Fatalf("reorder-only matchingClusters produced diff: %+v", d)
			}

			// Cluster added and removed -> single clear entry.
			changed := base.DeepCopy()
			_ = unstructured.SetNestedSlice(changed.Object, []any{
				sveltosClusterRef("SveltosCluster", "fleet", "spoke-b"),
				sveltosClusterRef("SveltosCluster", "fleet", "spoke-c"),
			}, "status", "matchingClusters")
			d := ComputeDiff(tc.kind, base, changed)
			if d == nil {
				t.Fatal("expected diff when matchingClusters membership changed")
			}
			_ = field(t, d, "status.matchingClusters")
			if want := "matching clusters: +fleet/spoke-c, −fleet/spoke-a"; d.Summary != want {
				t.Fatalf("summary = %q, want %q", d.Summary, want)
			}

			// Swapping updatedClusters.clusters and updatingClusters.clusters with
			// duplicate bare names across namespaces or kinds produces no diff.
			withRollout := base.DeepCopy()
			_ = unstructured.SetNestedMap(withRollout.Object, map[string]any{
				"clusters": []any{
					sveltosClusterRef("SveltosCluster", "east", "spoke"),
					sveltosClusterRef("SveltosCluster", "west", "spoke"),
					sveltosClusterRef("Cluster", "east", "spoke"),
				},
			}, "status", "updatedClusters")
			_ = unstructured.SetNestedMap(withRollout.Object, map[string]any{
				"clusters": []any{
					sveltosClusterRef("SveltosCluster", "east", "spoke"),
					sveltosClusterRef("SveltosCluster", "west", "spoke"),
				},
			}, "status", "updatingClusters")
			swapped := withRollout.DeepCopy()
			_ = unstructured.SetNestedMap(swapped.Object, map[string]any{
				"clusters": []any{
					sveltosClusterRef("Cluster", "east", "spoke"),
					sveltosClusterRef("SveltosCluster", "west", "spoke"),
					sveltosClusterRef("SveltosCluster", "east", "spoke"),
				},
			}, "status", "updatedClusters")
			_ = unstructured.SetNestedMap(swapped.Object, map[string]any{
				"clusters": []any{
					sveltosClusterRef("SveltosCluster", "west", "spoke"),
					sveltosClusterRef("SveltosCluster", "east", "spoke"),
				},
			}, "status", "updatingClusters")
			if d := ComputeDiff(tc.kind, withRollout, swapped); d != nil {
				t.Fatalf("reordered updatedClusters/updatingClusters produced diff: %+v", d)
			}

			// Adding a cluster to updatedClusters.clusters still reports a change.
			withAdded := swapped.DeepCopy()
			_ = unstructured.SetNestedSlice(withAdded.Object, []any{
				sveltosClusterRef("SveltosCluster", "west", "spoke"),
				sveltosClusterRef("SveltosCluster", "north", "spoke"),
				sveltosClusterRef("SveltosCluster", "east", "spoke"),
				sveltosClusterRef("Cluster", "east", "spoke"),
			}, "status", "updatedClusters", "clusters")
			if d := ComputeDiff(tc.kind, withRollout, withAdded); d == nil || !strings.Contains(d.Summary, "updatedClusters.clusters") {
				t.Fatalf("added updatedClusters member diff = %+v", d)
			}
		})
	}
}

func TestSveltosProfileDiff_SpecBackstopAndInlineSanitization(t *testing.T) {
	const (
		oldHelmSecret = "apiToken: old-inline-helm-secret"
		newHelmSecret = "apiToken: new-inline-helm-secret"
		oldKustSecret = "dbPassword: old-kust-secret"
		newKustSecret = "dbPassword: new-kust-secret"
		oldPatchBody  = "secret: old-patch-secret"
		newPatchBody  = "secret: new-patch-secret"
	)

	for _, tc := range []struct {
		kind, ns string
	}{
		{"ClusterProfile", ""},
		{"Profile", "fleet"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			base := sveltosProfile(tc.kind, tc.ns, "edge", func(obj map[string]any) {
				spec := obj["spec"].(map[string]any)
				spec["helmCharts"] = []any{map[string]any{
					"chartName": "podinfo/podinfo", "chartVersion": "6.17.0", "values": oldHelmSecret,
				}}
				spec["kustomizationRefs"] = []any{map[string]any{
					"kind": "GitRepository", "name": "repo", "values": oldKustSecret,
				}}
				spec["patches"] = []any{map[string]any{
					"patch": oldPatchBody,
				}}
			})

			// Spec edit on non-inline field -> reported by spec backstop.
			specEdit := base.DeepCopy()
			_ = unstructured.SetNestedField(specEdit.Object, int64(2), "metadata", "generation")
			_ = unstructured.SetNestedField(specEdit.Object, int64(200), "spec", "tier")
			d := ComputeDiff(tc.kind, base, specEdit)
			if d == nil {
				t.Fatal("expected diff for spec.tier edit")
			}
			got := field(t, d, "spec.tier")
			if got.OldValue != int64(100) || got.NewValue != int64(200) {
				t.Fatalf("spec.tier = %v → %v", got.OldValue, got.NewValue)
			}

			// Inline values / patch-only edit -> fingerprinted by prepare, reported with
			// identity and hidden markers, never leaking content or fingerprint hashes.
			inlineOnly := base.DeepCopy()
			_ = unstructured.SetNestedField(inlineOnly.Object, int64(2), "metadata", "generation")
			inlineSpec := inlineOnly.Object["spec"].(map[string]any)
			inlineSpec["helmCharts"].([]any)[0].(map[string]any)["values"] = newHelmSecret
			inlineSpec["kustomizationRefs"].([]any)[0].(map[string]any)["values"] = newKustSecret
			inlineSpec["patches"].([]any)[0].(map[string]any)["patch"] = newPatchBody
			d = ComputeDiff(tc.kind, base, inlineOnly)
			if d == nil {
				t.Fatal("expected diff for inline-only values/patch edit")
			}
			if len(d.Fields) != 3 {
				t.Fatalf("want 3 inline fields (no duplicate backstop rows), got %d: %+v", len(d.Fields), d.Fields)
			}
			for _, path := range []string{
				"spec.helmCharts[podinfo/podinfo].values",
				"spec.kustomizationRefs[repo].values",
				"spec.patches[0].patch",
			} {
				got := field(t, d, path)
				if got.OldValue != hiddenValueMarker || got.NewValue != hiddenValueMarker {
					t.Fatalf("%s = %v → %v, want %q → %q", path, got.OldValue, got.NewValue, hiddenValueMarker, hiddenValueMarker)
				}
				if !strings.Contains(d.Summary, path+": changed (value hidden)") {
					t.Fatalf("summary %q missing %q", d.Summary, path+": changed (value hidden)")
				}
			}
			for _, leaked := range []string{
				oldHelmSecret, newHelmSecret, oldKustSecret, newKustSecret, oldPatchBody, newPatchBody,
				sveltosInlineFingerprintPrefix, "old-inline", "new-inline",
			} {
				if diffContainsString(d, leaked) {
					t.Fatalf("inline edit leaked %q in diff: %+v", leaked, d)
				}
			}

			// Combined tier + inline values edit -> reports both spec.tier and inline fields,
			// with no duplicate backstop index rows and zero secret/fingerprint leakage.
			combined := inlineOnly.DeepCopy()
			_ = unstructured.SetNestedField(combined.Object, int64(250), "spec", "tier")
			d = ComputeDiff(tc.kind, base, combined)
			if d == nil {
				t.Fatal("expected diff for combined spec.tier + inline edit")
			}
			if len(d.Fields) != 4 {
				t.Fatalf("want 4 fields (3 inline + spec.tier), got %d: %+v", len(d.Fields), d.Fields)
			}
			_ = field(t, d, "spec.tier")
			_ = field(t, d, "spec.helmCharts[podinfo/podinfo].values")
			_ = field(t, d, "spec.kustomizationRefs[repo].values")
			_ = field(t, d, "spec.patches[0].patch")
			for _, leaked := range []string{
				oldHelmSecret, newHelmSecret, oldKustSecret, newKustSecret, oldPatchBody, newPatchBody,
				sveltosInlineFingerprintPrefix,
			} {
				if diffContainsString(d, leaked) {
					t.Fatalf("combined edit leaked %q in diff: %+v", leaked, d)
				}
			}

			// prepareSveltosInlineConfig must replace inline blobs in place with stable
			// irreversible fingerprints (not raw values) and drop last-applied-configuration.
			withLastApplied := base.DeepCopy()
			withLastApplied.SetAnnotations(map[string]string{
				"kubectl.kubernetes.io/last-applied-configuration": `{"secret":"drop-profile-secret"}`,
			})
			prep1 := prepareSveltosInlineConfig(withLastApplied.DeepCopy())
			prep2 := prepareSveltosInlineConfig(withLastApplied.DeepCopy())
			prepSpec1 := prep1.Object["spec"].(map[string]any)
			prepSpec2 := prep2.Object["spec"].(map[string]any)
			for _, pair := range [][2]string{{"helmCharts", "values"}, {"kustomizationRefs", "values"}, {"patches", "patch"}} {
				fp1, _ := prepSpec1[pair[0]].([]any)[0].(map[string]any)[pair[1]].(string)
				fp2, _ := prepSpec2[pair[0]].([]any)[0].(map[string]any)[pair[1]].(string)
				if !strings.HasPrefix(fp1, sveltosInlineFingerprintPrefix) || fp1 != fp2 {
					t.Fatalf("%s %s.%s fingerprint = %q / %q", tc.kind, pair[0], pair[1], fp1, fp2)
				}
			}
			rawPrepProfile, _ := json.Marshal(prep1.Object)
			for _, leaked := range []string{oldHelmSecret, oldKustSecret, oldPatchBody, "drop-profile-secret"} {
				if strings.Contains(string(rawPrepProfile), leaked) {
					t.Fatalf("prepared %s leaked %q: %s", tc.kind, leaked, rawPrepProfile)
				}
			}

			// Caller inputs must not be mutated by prepare.
			if v := base.Object["spec"].(map[string]any)["helmCharts"].([]any)[0].(map[string]any)["values"]; v != oldHelmSecret {
				t.Fatalf("ComputeDiff mutated old input: values = %v", v)
			}
			if v := combined.Object["spec"].(map[string]any)["helmCharts"].([]any)[0].(map[string]any)["values"]; v != newHelmSecret {
				t.Fatalf("ComputeDiff mutated new input: values = %v", v)
			}
		})
	}

	// Release identity, added/removed values, map-typed kustomizationRefs values
	// with multi-path disambiguation, targeted patches, and ClusterSummary prepare.
	t.Run("identities_lifecycle_and_clusterSummary_prepare", func(t *testing.T) {
		oldP := sveltosProfile("ClusterProfile", "", "multi-inline", func(obj map[string]any) {
			spec := obj["spec"].(map[string]any)
			spec["helmCharts"] = []any{
				map[string]any{"chartName": "podinfo/podinfo", "releaseNamespace": "edge", "releaseName": "edge"},
			}
			spec["kustomizationRefs"] = []any{
				map[string]any{"kind": "GitRepository", "namespace": "flux-system", "name": "repo", "path": "./apps/a", "values": map[string]any{"k1": "v1", "k2": "v2"}},
				map[string]any{"kind": "GitRepository", "namespace": "flux-system", "name": "repo", "path": "./apps/b", "values": map[string]any{"secret": "old-b"}},
			}
			spec["patches"] = []any{
				map[string]any{"target": map[string]any{"kind": "Deployment", "namespace": "edge", "name": "api"}, "patch": "spec:\n  replicas: 1\n"},
			}
		})
		newP := oldP.DeepCopy()
		_ = unstructured.SetNestedField(newP.Object, int64(2), "metadata", "generation")
		newSpec := newP.Object["spec"].(map[string]any)
		// Add values on edge/edge chart, keep ./apps/a map equal, edit ./apps/b, remove patch body.
		newSpec["helmCharts"].([]any)[0].(map[string]any)["values"] = "replicaCount: 2\n"
		newSpec["kustomizationRefs"].([]any)[0].(map[string]any)["values"] = map[string]any{"k2": "v2", "k1": "v1"}
		newSpec["kustomizationRefs"].([]any)[1].(map[string]any)["values"] = map[string]any{"secret": "new-b"}
		delete(newSpec["patches"].([]any)[0].(map[string]any), "patch")

		d := ComputeDiff("ClusterProfile", oldP, newP)
		if d == nil {
			t.Fatal("expected diff for inline add/change/remove")
		}
		if len(d.Fields) != 3 {
			t.Fatalf("want 3 fields, got %d: %+v", len(d.Fields), d.Fields)
		}
		added := field(t, d, "spec.helmCharts[edge/edge].values")
		if added.OldValue != nil || added.NewValue != hiddenSetMarker {
			t.Fatalf("added values = %v → %v", added.OldValue, added.NewValue)
		}
		changed := field(t, d, "spec.kustomizationRefs[flux-system/repo:./apps/b].values")
		if changed.OldValue != hiddenValueMarker || changed.NewValue != hiddenValueMarker {
			t.Fatalf("changed kustomize values = %v → %v", changed.OldValue, changed.NewValue)
		}
		removed := field(t, d, "spec.patches[Deployment edge/api].patch")
		if removed.OldValue != hiddenSetMarker || removed.NewValue != nil {
			t.Fatalf("removed patch = %v → %v", removed.OldValue, removed.NewValue)
		}
		for _, leaked := range []string{"replicaCount", "old-b", "new-b", "replicas: 1", sveltosInlineFingerprintPrefix} {
			if diffContainsString(d, leaked) {
				t.Fatalf("leaked %q in diff: %+v", leaked, d)
			}
		}

		// prepareSveltosInlineConfig fingerprints ClusterSummary clusterProfileSpec inline blobs
		// with stable irreversible hashes and drops last-applied-configuration.
		sum := sveltosSummary("edge-sveltos-spoke-a", "Continuous", func(obj map[string]any) {
			obj["metadata"].(map[string]any)["annotations"] = map[string]any{
				"kubectl.kubernetes.io/last-applied-configuration": `{"secret":"drop-me"}`,
			}
			cps := obj["spec"].(map[string]any)["clusterProfileSpec"].(map[string]any)
			cps["helmCharts"] = []any{map[string]any{"releaseNamespace": "edge", "releaseName": "edge", "values": "token: sum-helm-secret"}}
			cps["kustomizationRefs"] = []any{map[string]any{"name": "repo", "values": map[string]any{"pw": "sum-kust-secret"}}}
			cps["patches"] = []any{map[string]any{"patch": "secret: sum-patch-secret"}}
		})
		prepA := prepareSveltosInlineConfig(sum.DeepCopy())
		prepB := prepareSveltosInlineConfig(sum.DeepCopy())
		cpsA := prepA.Object["spec"].(map[string]any)["clusterProfileSpec"].(map[string]any)
		cpsB := prepB.Object["spec"].(map[string]any)["clusterProfileSpec"].(map[string]any)
		for _, pair := range [][2]string{{"helmCharts", "values"}, {"kustomizationRefs", "values"}, {"patches", "patch"}} {
			fpA, _ := cpsA[pair[0]].([]any)[0].(map[string]any)[pair[1]].(string)
			fpB, _ := cpsB[pair[0]].([]any)[0].(map[string]any)[pair[1]].(string)
			if !strings.HasPrefix(fpA, sveltosInlineFingerprintPrefix) || fpA != fpB {
				t.Fatalf("ClusterSummary %s.%s fingerprint = %q / %q", pair[0], pair[1], fpA, fpB)
			}
		}
		rawPrep, _ := json.Marshal(prepA.Object)
		for _, leaked := range []string{"drop-me", "sum-helm-secret", "sum-kust-secret", "sum-patch-secret"} {
			if strings.Contains(string(rawPrep), leaked) {
				t.Fatalf("prepared ClusterSummary leaked %q: %s", leaked, rawPrep)
			}
		}
	})

	t.Run("patch_identity_matches_unchanged_siblings_for_same_target", func(t *testing.T) {
		target := map[string]any{"kind": "Deployment", "namespace": "edge", "name": "api"}
		p1 := map[string]any{"target": target, "patch": "spec:\n  replicas: 2\n"}
		p2 := map[string]any{"target": target, "patch": "spec:\n  revisionHistoryLimit: 3\n"}

		onePatch := sveltosProfile("ClusterProfile", "", "patch-siblings", func(obj map[string]any) {
			obj["spec"].(map[string]any)["patches"] = []any{p1}
		})
		appended := onePatch.DeepCopy()
		_ = unstructured.SetNestedField(appended.Object, int64(2), "metadata", "generation")
		appended.Object["spec"].(map[string]any)["patches"] = []any{p1, p2}

		d := ComputeDiff("ClusterProfile", onePatch, appended)
		if d == nil {
			t.Fatal("expected diff when adding a second patch for the same target")
		}
		var patchFields []FieldChange
		for _, f := range d.Fields {
			if strings.HasPrefix(f.Path, "spec.patches[") && strings.HasSuffix(f.Path, "].patch") {
				patchFields = append(patchFields, f)
			}
		}
		if len(patchFields) != 1 {
			t.Fatalf("want exactly 1 added patch field (no rename + removal), got %+v", patchFields)
		}
		if patchFields[0].OldValue != nil || patchFields[0].NewValue != hiddenSetMarker {
			t.Fatalf("added sibling patch = %+v, want nil -> hiddenSetMarker", patchFields[0])
		}
		if strings.Contains(d.Summary, "removed") {
			t.Fatalf("adding sibling patch must not report a removal: %q", d.Summary)
		}

		// Prepending a second patch before an unchanged one also yields a single add.
		prepended := onePatch.DeepCopy()
		_ = unstructured.SetNestedField(prepended.Object, int64(2), "metadata", "generation")
		prepended.Object["spec"].(map[string]any)["patches"] = []any{p2, p1}
		d = ComputeDiff("ClusterProfile", onePatch, prepended)
		if d == nil {
			t.Fatal("expected diff when prepending a second patch for the same target")
		}
		patchFields = nil
		for _, f := range d.Fields {
			if strings.HasPrefix(f.Path, "spec.patches[") && strings.HasSuffix(f.Path, "].patch") {
				patchFields = append(patchFields, f)
			}
		}
		if len(patchFields) != 1 || patchFields[0].OldValue != nil || patchFields[0].NewValue != hiddenSetMarker {
			t.Fatalf("prepended sibling patch fields = %+v, want single add", patchFields)
		}

		// Removing the first of two patches for the same target reports only 1 removal.
		onlySecond := appended.DeepCopy()
		_ = unstructured.SetNestedField(onlySecond.Object, int64(3), "metadata", "generation")
		onlySecond.Object["spec"].(map[string]any)["patches"] = []any{p2}
		d = ComputeDiff("ClusterProfile", appended, onlySecond)
		if d == nil {
			t.Fatal("expected diff when removing one of two sibling patches")
		}
		patchFields = nil
		for _, f := range d.Fields {
			if strings.HasPrefix(f.Path, "spec.patches[") && strings.HasSuffix(f.Path, "].patch") {
				patchFields = append(patchFields, f)
			}
		}
		if len(patchFields) != 1 || patchFields[0].OldValue != hiddenSetMarker || patchFields[0].NewValue != nil {
			t.Fatalf("removed sibling patch fields = %+v, want single removal", patchFields)
		}
	})
}

func TestSveltosProfileDiff_RolloutUpdatingClustersAndHashNoise(t *testing.T) {
	for _, tc := range []struct {
		kind, ns string
	}{
		{"ClusterProfile", ""},
		{"Profile", "fleet"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			idle := sveltosProfile(tc.kind, tc.ns, "edge", func(obj map[string]any) {
				status := obj["status"].(map[string]any)
				status["updatedClusters"] = map[string]any{}
				status["updatingClusters"] = map[string]any{}
			})

			// Hash-only updates (set, changed, cleared) -> nil.
			hashSet := idle.DeepCopy()
			_ = unstructured.SetNestedField(hashSet.Object, "hash-v1", "status", "updatedClusters", "hash")
			_ = unstructured.SetNestedField(hashSet.Object, "hash-v1", "status", "updatingClusters", "hash")
			if d := ComputeDiff(tc.kind, idle, hashSet); d != nil {
				t.Fatalf("hash-only set produced diff: %+v", d)
			}
			hashChanged := hashSet.DeepCopy()
			_ = unstructured.SetNestedField(hashChanged.Object, "hash-v2", "status", "updatedClusters", "hash")
			_ = unstructured.SetNestedField(hashChanged.Object, "hash-v2", "status", "updatingClusters", "hash")
			if d := ComputeDiff(tc.kind, hashSet, hashChanged); d != nil {
				t.Fatalf("hash-only change produced diff: %+v", d)
			}
			if d := ComputeDiff(tc.kind, hashChanged, idle); d != nil {
				t.Fatalf("hash-only clear produced diff: %+v", d)
			}

			// Rollout started: empty -> 1 cluster (with hashes also set).
			oneUpdating := hashSet.DeepCopy()
			_ = unstructured.SetNestedSlice(oneUpdating.Object, []any{
				sveltosClusterRef("SveltosCluster", "fleet", "spoke-a"),
			}, "status", "updatingClusters", "clusters")
			d := ComputeDiff(tc.kind, idle, oneUpdating)
			if d == nil {
				t.Fatal("expected diff when rollout started")
			}
			if len(d.Fields) != 1 || d.Fields[0].Path != "status.updatingClusters.clusters" {
				t.Fatalf("unexpected rollout start fields: %+v", d.Fields)
			}
			if want := "rollout started: 1 cluster updating (fleet/spoke-a)"; d.Summary != want {
				t.Fatalf("summary = %q, want %q", d.Summary, want)
			}

			// Hash changes while updatingClusters.clusters stays the same -> nil.
			oneUpdatingHashBump := oneUpdating.DeepCopy()
			_ = unstructured.SetNestedField(oneUpdatingHashBump.Object, "hash-v2", "status", "updatedClusters", "hash")
			_ = unstructured.SetNestedField(oneUpdatingHashBump.Object, "hash-v2", "status", "updatingClusters", "hash")
			if d := ComputeDiff(tc.kind, oneUpdating, oneUpdatingHashBump); d != nil {
				t.Fatalf("hash change during rollout produced diff: %+v", d)
			}

			// Membership change in between: spoke-a -> spoke-b.
			waveTwo := oneUpdatingHashBump.DeepCopy()
			_ = unstructured.SetNestedSlice(waveTwo.Object, []any{
				sveltosClusterRef("SveltosCluster", "fleet", "spoke-b"),
			}, "status", "updatingClusters", "clusters")
			d = ComputeDiff(tc.kind, oneUpdatingHashBump, waveTwo)
			if d == nil || d.Summary != "rollout updating: +fleet/spoke-b, −fleet/spoke-a" {
				t.Fatalf("wave transition diff = %+v", d)
			}

			// Clearing updatingClusters without completion evidence in updatedClusters -> "no clusters updating".
			d = ComputeDiff(tc.kind, waveTwo, idle)
			if d == nil {
				t.Fatal("expected diff when updatingClusters cleared")
			}
			if len(d.Fields) != 1 || d.Fields[0].Path != "status.updatingClusters.clusters" {
				t.Fatalf("unexpected rollout clear fields: %+v", d.Fields)
			}
			if want := "no clusters updating"; d.Summary != want {
				t.Fatalf("summary = %q, want %q", d.Summary, want)
			}

			// Removing a target while it was updating (not present in updatedClusters) -> "no clusters updating".
			targetRemoved := idle.DeepCopy()
			_ = unstructured.SetNestedSlice(targetRemoved.Object, []any{
				sveltosClusterRef("SveltosCluster", "fleet", "spoke-a"),
			}, "status", "matchingClusters")
			_ = unstructured.SetNestedSlice(targetRemoved.Object, []any{
				sveltosClusterRef("SveltosCluster", "fleet", "spoke-a"),
			}, "status", "updatedClusters", "clusters")
			d = ComputeDiff(tc.kind, waveTwo, targetRemoved)
			if d == nil || !strings.Contains(d.Summary, "no clusters updating") || strings.Contains(d.Summary, "rollout finished") {
				t.Fatalf("removing updating target summary = %+v, want no clusters updating (not rollout finished)", d)
			}

			// Clearing updatingClusters with updatedClusters confirming completion -> "rollout finished".
			waveTwoWithUpdatedA := waveTwo.DeepCopy()
			_ = unstructured.SetNestedSlice(waveTwoWithUpdatedA.Object, []any{
				sveltosClusterRef("SveltosCluster", "fleet", "spoke-a"),
			}, "status", "updatedClusters", "clusters")
			finished := idle.DeepCopy()
			_ = unstructured.SetNestedSlice(finished.Object, []any{
				sveltosClusterRef("SveltosCluster", "fleet", "spoke-a"),
				sveltosClusterRef("SveltosCluster", "fleet", "spoke-b"),
			}, "status", "updatedClusters", "clusters")
			d = ComputeDiff(tc.kind, waveTwoWithUpdatedA, finished)
			if d == nil || !strings.Contains(d.Summary, "rollout finished") {
				t.Fatalf("completed rollout summary = %+v, want rollout finished", d)
			}

			// Empty -> 5 clusters (bounded to 3 named + "+2 more") and kind disambiguation.
			fiveUpdating := idle.DeepCopy()
			_ = unstructured.SetNestedSlice(fiveUpdating.Object, []any{
				sveltosClusterRef("SveltosCluster", "fleet", "spoke-e"),
				sveltosClusterRef("SveltosCluster", "fleet", "spoke-b"),
				sveltosClusterRef("SveltosCluster", "fleet", "spoke-a"),
				sveltosClusterRef("SveltosCluster", "fleet", "spoke-d"),
				sveltosClusterRef("SveltosCluster", "fleet", "spoke-c"),
			}, "status", "updatingClusters", "clusters")
			d = ComputeDiff(tc.kind, idle, fiveUpdating)
			if want := "rollout started: 5 clusters updating (fleet/spoke-a, fleet/spoke-b, fleet/spoke-c, +2 more)"; d == nil || d.Summary != want {
				t.Fatalf("5-cluster rollout start diff = %+v, want %q", d, want)
			}

			dupKinds := idle.DeepCopy()
			_ = unstructured.SetNestedSlice(dupKinds.Object, []any{
				sveltosClusterRef("SveltosCluster", "east", "spoke"),
				sveltosClusterRef("Cluster", "east", "spoke"),
			}, "status", "updatingClusters", "clusters")
			d = ComputeDiff(tc.kind, idle, dupKinds)
			if want := "rollout started: 2 clusters updating (Cluster/east/spoke, SveltosCluster/east/spoke)"; d == nil || d.Summary != want {
				t.Fatalf("duplicate-name cross-kind rollout start diff = %+v, want %q", d, want)
			}
		})
	}
}

func TestSveltosProfileDiff_PauseDeletionConditionsSuspensionFailedAndOther(t *testing.T) {
	base := sveltosProfile("ClusterProfile", "", "platform")

	// Pause annotation added with empty string value -> paused; removed -> resumed.
	paused := base.DeepCopy()
	paused.SetAnnotations(map[string]string{sveltos.PauseAnnotation: ""})
	d := ComputeDiff("ClusterProfile", base, paused)
	if d == nil || d.Summary != "paused" {
		t.Fatalf("pause diff = %+v, want summary 'paused'", d)
	}
	_ = field(t, d, "metadata.annotations["+sveltos.PauseAnnotation+"]")

	d = ComputeDiff("ClusterProfile", paused, base)
	if d == nil || d.Summary != "resumed" {
		t.Fatalf("resume diff = %+v, want summary 'resumed'", d)
	}

	// Deletion timestamp set -> deletion started.
	deleting := base.DeepCopy()
	_ = unstructured.SetNestedField(deleting.Object, "2026-12-06T12:10:00Z", "metadata", "deletionTimestamp")
	d = ComputeDiff("ClusterProfile", base, deleting)
	if d == nil || d.Summary != "deletion started" {
		t.Fatalf("deletion diff = %+v", d)
	}

	// Conditions + reconciliationSuspended + suspensionReason.
	suspended := base.DeepCopy()
	_ = unstructured.SetNestedField(suspended.Object, true, "status", "reconciliationSuspended")
	_ = unstructured.SetNestedField(suspended.Object, "ClusterProfile is paused", "status", "suspensionReason")
	_ = unstructured.SetNestedSlice(suspended.Object, []any{
		map[string]any{"type": "Ready", "status": "False", "reason": "Paused", "message": "profile paused"},
	}, "status", "conditions")
	d = ComputeDiff("ClusterProfile", base, suspended)
	if d == nil {
		t.Fatal("expected diff for suspension and condition")
	}
	_ = field(t, d, "status.reconciliationSuspended")
	_ = field(t, d, "status.suspensionReason")
	_ = field(t, d, "status.conditions[Ready]")
	if !strings.Contains(d.Summary, "reconciliation suspended (ClusterProfile is paused)") {
		t.Fatalf("summary = %q", d.Summary)
	}

	// failedClusters added, reordered (no diff), cleared.
	failed := base.DeepCopy()
	_ = unstructured.SetNestedSlice(failed.Object, []any{
		map[string]any{"clusterRef": sveltosClusterRef("SveltosCluster", "fleet", "spoke-a"), "failureMessage": "template failed"},
		map[string]any{"clusterRef": sveltosClusterRef("SveltosCluster", "fleet", "spoke-b"), "failureMessage": "chart missing"},
	}, "status", "failedClusters")
	d = ComputeDiff("ClusterProfile", base, failed)
	if d == nil {
		t.Fatal("expected diff for failedClusters")
	}
	_ = field(t, d, "status.failedClusters[fleet/spoke-a]")
	_ = field(t, d, "status.failedClusters[fleet/spoke-b]")

	failedReordered := failed.DeepCopy()
	_ = unstructured.SetNestedSlice(failedReordered.Object, []any{
		map[string]any{"clusterRef": sveltosClusterRef("SveltosCluster", "fleet", "spoke-b"), "failureMessage": "chart missing"},
		map[string]any{"clusterRef": sveltosClusterRef("SveltosCluster", "fleet", "spoke-a"), "failureMessage": "template failed"},
	}, "status", "failedClusters")
	if d := ComputeDiff("ClusterProfile", failed, failedReordered); d != nil {
		t.Fatalf("reorder-only failedClusters produced diff: %+v", d)
	}

	// Untracked status field -> catch-all other status changes.
	extra := base.DeepCopy()
	_ = unstructured.SetNestedField(extra.Object, "wave-2", "status", "customRolloutNote")
	d = ComputeDiff("ClusterProfile", base, extra)
	if d == nil || !strings.Contains(d.Summary, "other status changes: customRolloutNote") {
		t.Fatalf("untracked status diff = %+v", d)
	}
}

func TestSveltosClusterSummaryDiff_HeartbeatRetryAndTransitions(t *testing.T) {
	base := sveltosSummary("podinfo-sveltos-spoke-a", "Continuous")

	// Heartbeat-only: nextReconcileTime, featureSummaries[].lastAppliedTime, helmReleaseSummaries[].lastCheckedTime -> nil.
	heartbeat := base.DeepCopy()
	heartbeat.SetResourceVersion("2")
	_ = unstructured.SetNestedField(heartbeat.Object, "2026-12-06T12:01:00Z", "status", "nextReconcileTime")
	heartbeat.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)["lastAppliedTime"] = "2026-12-06T12:00:30Z"
	heartbeat.Object["status"].(map[string]any)["helmReleaseSummaries"].([]any)[0].(map[string]any)["lastCheckedTime"] = "2026-12-06T12:00:30Z"
	if d := ComputeDiff("ClusterSummary", base, heartbeat); d != nil {
		t.Fatalf("heartbeat-only ClusterSummary produced diff: %+v", d)
	}

	// Feature Provisioned -> Failed -> one entry.
	failed3 := base.DeepCopy()
	_ = unstructured.SetNestedSlice(failed3.Object, []any{
		map[string]any{
			"featureID":           "Helm",
			"status":              "Failed",
			"failureMessage":      "chart version 99.0.0 not found",
			"consecutiveFailures": int64(3),
			"lastAppliedTime":     "2026-12-06T12:01:00Z",
			"hash":                "abc123",
		},
	}, "status", "featureSummaries")
	d := ComputeDiff("ClusterSummary", base, failed3)
	if d == nil {
		t.Fatal("expected diff for Provisioned -> Failed")
	}
	got := field(t, d, "status.featureSummaries[Helm].status")
	if got.OldValue != "Provisioned" || got.NewValue != "Failed" {
		t.Fatalf("status = %v → %v", got.OldValue, got.NewValue)
	}
	if d.Summary != "Helm: Provisioned → Failed" {
		t.Fatalf("summary = %q, want %q", d.Summary, "Helm: Provisioned → Failed")
	}

	// Retry cycle: Failed (cf=3) -> Provisioning-with-failure (cf=3) -> Failed (cf=4) -> no entries.
	retrying := failed3.DeepCopy()
	retrying.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)["status"] = "Provisioning"
	retrying.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)["lastAppliedTime"] = "2026-12-06T12:02:00Z"
	_ = unstructured.SetNestedField(retrying.Object, "2026-12-06T12:03:00Z", "status", "nextReconcileTime")
	if d := ComputeDiff("ClusterSummary", failed3, retrying); d != nil {
		t.Fatalf("Failed -> Provisioning-with-failure produced diff: %+v", d)
	}

	failed4 := failed3.DeepCopy()
	failed4.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)["consecutiveFailures"] = int64(4)
	failed4.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)["lastAppliedTime"] = "2026-12-06T12:02:30Z"
	if d := ComputeDiff("ClusterSummary", retrying, failed4); d != nil {
		t.Fatalf("Provisioning-with-failure -> Failed (cf=4) produced diff: %+v", d)
	}

	// consecutiveFailures 3 -> 4 directly while still failing -> no entry.
	if d := ComputeDiff("ClusterSummary", failed3, failed4); d != nil {
		t.Fatalf("consecutiveFailures 3 -> 4 while failing produced diff: %+v", d)
	}

	// failureMessage changes while still failing -> 1 entry, consecutiveFailures rides along.
	failedNewMsg := failed4.DeepCopy()
	failedNewMsg.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)["failureMessage"] = "timeout fetching chart index"
	failedNewMsg.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)["consecutiveFailures"] = int64(5)
	d = ComputeDiff("ClusterSummary", failed4, failedNewMsg)
	if d == nil {
		t.Fatal("expected diff when failureMessage changed")
	}
	_ = field(t, d, "status.featureSummaries[Helm].failureMessage")
	cf := field(t, d, "status.featureSummaries[Helm].consecutiveFailures")
	if cf.OldValue != int64(4) || cf.NewValue != int64(5) {
		t.Fatalf("consecutiveFailures = %v → %v", cf.OldValue, cf.NewValue)
	}
	if !strings.Contains(d.Summary, "Helm failure changed (failures: 5)") {
		t.Fatalf("summary = %q", d.Summary)
	}
}

func TestSveltosClusterSummaryDiff_DryRunDriftHelmReleasesAndOther(t *testing.T) {
	// DryRun benign failure message & Provisioning <-> Failed(DryRunMessage) -> no entry.
	dryBase := sveltosSummary("preview-sveltos-spoke-a", "DryRun", func(obj map[string]any) {
		obj["status"] = map[string]any{
			"dependencies":      "no dependencies",
			"nextReconcileTime": "2026-12-06T12:00:00Z",
			"featureSummaries": []any{
				map[string]any{
					"featureID":       "Helm",
					"status":          "Failed",
					"failureMessage":  sveltos.DryRunMessage,
					"lastAppliedTime": "2026-12-06T12:00:00Z",
				},
			},
		}
	})
	dryProv := dryBase.DeepCopy()
	dryProv.Object["status"].(map[string]any)["featureSummaries"].([]any)[0] = map[string]any{
		"featureID":       "Helm",
		"status":          "Provisioning",
		"lastAppliedTime": "2026-12-06T12:01:00Z",
	}
	if d := ComputeDiff("ClusterSummary", dryBase, dryProv); d != nil {
		t.Fatalf("DryRun benign Failed <-> Provisioning produced diff: %+v", d)
	}

	// Real failure on DryRun -> reported.
	dryRealFail := dryBase.DeepCopy()
	dryRealFail.Object["status"].(map[string]any)["featureSummaries"].([]any)[0] = map[string]any{
		"featureID":       "Helm",
		"status":          "Failed",
		"failureMessage":  "template error: key not found",
		"lastAppliedTime": "2026-12-06T12:02:00Z",
	}
	d := ComputeDiff("ClusterSummary", dryBase, dryRealFail)
	if d == nil || d.Summary != "Helm: Dry run → Failed" {
		t.Fatalf("real DryRun failure diff = %+v", d)
	}

	// Drift detected -> row for feature driftHistory.lastDetectedTime.
	base := sveltosSummary("guardrails-sveltos-spoke-a", "ContinuousWithDriftDetection", func(obj map[string]any) {
		obj["status"] = map[string]any{
			"dependencies": "no dependencies",
			"featureSummaries": []any{
				map[string]any{"featureID": "Resources", "status": "Provisioned", "lastAppliedTime": "2026-12-06T12:00:00Z"},
			},
		}
	})
	drifted := base.DeepCopy()
	drifted.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)["driftHistory"] = map[string]any{
		"lastDetectedTime": "2026-12-06T12:05:00Z",
		"resources": []any{
			map[string]any{"kind": "ConfigMap", "namespace": "platform-guardrails", "name": "guardrails"},
		},
	}
	d = ComputeDiff("ClusterSummary", base, drifted)
	if d == nil || !strings.Contains(d.Summary, "Resources: drift detected") || !strings.Contains(d.Summary, "featureSummaries[Resources].driftHistory.resources") {
		t.Fatalf("drift diff = %+v", d)
	}
	_ = field(t, d, "status.featureSummaries[Resources].driftHistory.lastDetectedTime")
	_ = field(t, d, "status.featureSummaries[Resources].driftHistory.resources")

	// Drift resource changing while lastDetectedTime stays fixed -> reported by feature identity.
	driftedResourceChanged := drifted.DeepCopy()
	driftedResourceChanged.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)["driftHistory"] = map[string]any{
		"lastDetectedTime": "2026-12-06T12:05:00Z",
		"resources": []any{
			map[string]any{"kind": "ConfigMap", "namespace": "platform-guardrails", "name": "guardrails"},
			map[string]any{"kind": "ConfigMap", "namespace": "platform-guardrails", "name": "guardrails-extra"},
		},
	}
	d = ComputeDiff("ClusterSummary", drifted, driftedResourceChanged)
	if d == nil || !strings.Contains(d.Summary, "featureSummaries[Resources].driftHistory.resources") {
		t.Fatalf("drift resources change with fixed lastDetectedTime diff = %+v", d)
	}
	_ = field(t, d, "status.featureSummaries[Resources].driftHistory.resources[guardrails-extra]")

	// Feature resourceSummaryDeployed false -> true -> reported by feature identity.
	rsdFalse := base.DeepCopy()
	rsdFalse.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)["resourceSummaryDeployed"] = false
	rsdTrue := rsdFalse.DeepCopy()
	rsdTrue.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)["resourceSummaryDeployed"] = true
	d = ComputeDiff("ClusterSummary", rsdFalse, rsdTrue)
	if d == nil || !strings.Contains(d.Summary, "featureSummaries[Resources].resourceSummaryDeployed") {
		t.Fatalf("resourceSummaryDeployed diff = %+v", d)
	}
	rsdField := field(t, d, "status.featureSummaries[Resources].resourceSummaryDeployed")
	if rsdField.OldValue != false || rsdField.NewValue != true {
		t.Fatalf("resourceSummaryDeployed = %v → %v", rsdField.OldValue, rsdField.NewValue)
	}

	// Helm release needsRedeploy false -> true -> reported by release identity.
	redeployFalse := sveltosSummary("podinfo-sveltos-spoke-a", "ContinuousWithDriftDetection")
	redeployFalse.Object["status"].(map[string]any)["helmReleaseSummaries"].([]any)[0].(map[string]any)["needsRedeploy"] = false
	redeployTrue := redeployFalse.DeepCopy()
	redeployTrue.Object["status"].(map[string]any)["helmReleaseSummaries"].([]any)[0].(map[string]any)["needsRedeploy"] = true
	d = ComputeDiff("ClusterSummary", redeployFalse, redeployTrue)
	if d == nil || !strings.Contains(d.Summary, "helmReleaseSummaries[podinfo/podinfo].needsRedeploy") {
		t.Fatalf("needsRedeploy diff = %+v", d)
	}
	rdField := field(t, d, "status.helmReleaseSummaries[podinfo/podinfo].needsRedeploy")
	if rdField.OldValue != false || rdField.NewValue != true {
		t.Fatalf("needsRedeploy = %v → %v", rdField.OldValue, rdField.NewValue)
	}

	// Reordering featureSummaries and helmReleaseSummaries produces no diff.
	multiBase := sveltosSummary("multi-sveltos-spoke-a", "Continuous", func(obj map[string]any) {
		obj["status"] = map[string]any{
			"featureSummaries": []any{
				map[string]any{"featureID": "Helm", "status": "Provisioned", "resourceSummaryDeployed": true},
				map[string]any{"featureID": "Resources", "status": "Provisioned", "resourceSummaryDeployed": false},
			},
			"helmReleaseSummaries": []any{
				map[string]any{"releaseNamespace": "ns-a", "releaseName": "podinfo", "status": "Managing", "needsRedeploy": false},
				map[string]any{"releaseNamespace": "ns-b", "releaseName": "podinfo", "status": "Managing", "needsRedeploy": true},
			},
		}
	})
	multiSwapped := multiBase.DeepCopy()
	multiSwapped.Object["status"] = map[string]any{
		"featureSummaries": []any{
			map[string]any{"featureID": "Resources", "status": "Provisioned", "resourceSummaryDeployed": false},
			map[string]any{"featureID": "Helm", "status": "Provisioned", "resourceSummaryDeployed": true},
		},
		"helmReleaseSummaries": []any{
			map[string]any{"releaseNamespace": "ns-b", "releaseName": "podinfo", "status": "Managing", "needsRedeploy": true},
			map[string]any{"releaseNamespace": "ns-a", "releaseName": "podinfo", "status": "Managing", "needsRedeploy": false},
		},
	}
	if d := ComputeDiff("ClusterSummary", multiBase, multiSwapped); d != nil {
		t.Fatalf("reordering featureSummaries/helmReleaseSummaries produced diff: %+v", d)
	}

	// Helm release Managing -> Conflict (own row, not catch-all), plus added & removed.
	helmBase := sveltosSummary("podinfo-sveltos-spoke-a", "Continuous")
	helmConflict := helmBase.DeepCopy()
	helmConflict.Object["status"].(map[string]any)["helmReleaseSummaries"] = []any{
		map[string]any{
			"releaseNamespace": "podinfo",
			"releaseName":      "podinfo",
			"chartVersion":     "6.17.0",
			"status":           "Conflict",
			"conflictMessage":  "ClusterSummary other-sveltos-spoke-a managing it",
		},
	}
	d = ComputeDiff("ClusterSummary", helmBase, helmConflict)
	if d == nil {
		t.Fatal("expected diff for Helm release Managing -> Conflict")
	}
	relStatus := field(t, d, "status.helmReleaseSummaries[podinfo/podinfo].status")
	if relStatus.OldValue != "Managing" || relStatus.NewValue != "Conflict" {
		t.Fatalf("helm release status = %v → %v", relStatus.OldValue, relStatus.NewValue)
	}
	if d.Summary != "Helm release podinfo/podinfo: Managing → Conflict" {
		t.Fatalf("summary = %q", d.Summary)
	}
	if strings.Contains(d.Summary, "other status changes") {
		t.Fatalf("Helm release change fell into catch-all: %q", d.Summary)
	}

	// Helm release added and removed -> own rows.
	helmAdded := helmBase.DeepCopy()
	helmAdded.Object["status"].(map[string]any)["helmReleaseSummaries"] = append(
		helmAdded.Object["status"].(map[string]any)["helmReleaseSummaries"].([]any),
		map[string]any{"releaseNamespace": "cache", "releaseName": "redis", "status": "Managing"},
	)
	d = ComputeDiff("ClusterSummary", helmBase, helmAdded)
	if d == nil || d.Summary != "Helm release cache/redis: Managing" {
		t.Fatalf("Helm release added diff = %+v", d)
	}
	d = ComputeDiff("ClusterSummary", helmAdded, helmBase)
	if d == nil || d.Summary != "Helm release cache/redis removed" {
		t.Fatalf("Helm release removed diff = %+v", d)
	}

	// Untracked status field on ClusterSummary -> catch-all.
	extra := helmBase.DeepCopy()
	_ = unstructured.SetNestedField(extra.Object, "sha256:abc", "status", "clusterDataHash")
	d = ComputeDiff("ClusterSummary", helmBase, extra)
	if d == nil || !strings.Contains(d.Summary, "other status changes: clusterDataHash") {
		t.Fatalf("untracked status diff = %+v", d)
	}

	// Deletion, pause annotation, top-level failureMessage, dependencies, suspension.
	metaChanged := helmBase.DeepCopy()
	metaChanged.SetAnnotations(map[string]string{sveltos.PauseAnnotation: "true"})
	_ = unstructured.SetNestedField(metaChanged.Object, "2026-12-06T12:10:00Z", "metadata", "deletionTimestamp")
	_ = unstructured.SetNestedField(metaChanged.Object, "failed to reach spoke", "status", "failureMessage")
	_ = unstructured.SetNestedField(metaChanged.Object, "ClusterProfile base is not deployed", "status", "dependencies")
	_ = unstructured.SetNestedField(metaChanged.Object, true, "status", "reconciliationSuspended")
	_ = unstructured.SetNestedField(metaChanged.Object, "Cluster is paused", "status", "suspensionReason")
	d = ComputeDiff("ClusterSummary", helmBase, metaChanged)
	if d == nil {
		t.Fatal("expected diff for summary metadata/top-level status changes")
	}
	for _, p := range []string{
		"metadata.deletionTimestamp",
		"metadata.annotations[" + sveltos.PauseAnnotation + "]",
		"status.failureMessage",
		"status.dependencies",
		"status.reconciliationSuspended",
		"status.suspensionReason",
	} {
		_ = field(t, d, p)
	}
}

func TestSveltosClusterReportDiff_HeartbeatMembershipActionsAndRedaction(t *testing.T) {
	const (
		secretDiffV1 = "--- deployed: Secret quota-api-key\n+++ proposed: Secret quota-api-key\n@@ -1,4 +1,4 @@\n data:\n-  key: c2VjcmV0LXYx\n+  key: c2VjcmV0LXYy\n"
		secretDiffV2 = "--- deployed: Secret quota-api-key\n+++ proposed: Secret quota-api-key\n@@ -1,4 +1,4 @@\n data:\n-  key: c2VjcmV0LXYx\n+  key: c2VjcmV0LXYz\n"
		valuesDiffV1 = "--- deployed values\n+++ proposed values\n@@ -1,2 +1,2 @@\n-password: old-values-pw\n+password: new-values-pw\n"
		valuesDiffV2 = "--- deployed values\n+++ proposed values\n@@ -1,2 +1,2 @@\n-password: old-values-pw\n+password: newer-values-pw\n"
	)

	base := sveltosClusterReport(sveltosV1Beta1)

	// Heartbeat-only (lastAppliedTime changes) -> nil.
	heartbeat := base.DeepCopy()
	heartbeat.SetResourceVersion("2")
	heartbeat.Object["status"].(map[string]any)["resourceReports"].([]any)[0].(map[string]any)["resource"].(map[string]any)["lastAppliedTime"] = "2026-12-06T12:05:00Z"
	if d := ComputeDiff("ClusterReport", base, heartbeat); d != nil {
		t.Fatalf("heartbeat-only ClusterReport produced diff: %+v", d)
	}

	// Resource membership added/removed and action changed across report lists.
	withMore := base.DeepCopy()
	status := withMore.Object["status"].(map[string]any)
	status["resourceReports"] = []any{
		map[string]any{
			"action":  "Conflict",
			"message": "A conflict was detected",
			"resource": map[string]any{
				"group": "", "version": "v1", "kind": "ConfigMap", "namespace": "platform-baseline", "name": "team-quotas",
			},
		},
		map[string]any{
			"action": "Create",
			"resource": map[string]any{
				"group": "apps", "version": "v1", "kind": "Deployment", "namespace": "default", "name": "web",
			},
		},
	}
	status["releaseReports"] = []any{
		map[string]any{
			"action": "Install", "chartName": "podinfo-preview", "chartVersion": "6.17.0", "releaseNamespace": "podinfo",
		},
	}
	d := ComputeDiff("ClusterReport", base, withMore)
	if d == nil {
		t.Fatal("expected diff for ClusterReport membership and action changes")
	}
	cmField := field(t, d, "status.resourceReports[ConfigMap platform-baseline/team-quotas]")
	if cmField.OldValue != "Update" || cmField.NewValue != "Conflict" {
		t.Fatalf("ConfigMap action = %v → %v", cmField.OldValue, cmField.NewValue)
	}
	_ = field(t, d, "status.resourceReports[Deployment.apps default/web]")
	_ = field(t, d, "status.releaseReports[podinfo/podinfo-preview]")

	// Removing resources/releases -> reported as removed.
	d = ComputeDiff("ClusterReport", withMore, base)
	if d == nil {
		t.Fatal("expected diff when ClusterReport entries are removed")
	}
	if !strings.Contains(d.Summary, "Deployment.apps default/web removed") || !strings.Contains(d.Summary, "Helm release podinfo/podinfo-preview removed") {
		t.Fatalf("removal summary = %q", d.Summary)
	}

	// Secret & Helm-values unified diffs must be redacted via prepare across all report lists, never leaked.
	secretOld := sveltosClusterReport(sveltosV1Beta1, func(obj map[string]any) {
		secretEntry := func(name, msg string) any {
			return map[string]any{
				"action":  "Update",
				"message": msg,
				"resource": map[string]any{
					"group": "", "version": "v1", "kind": "Secret", "namespace": "platform-baseline", "name": name,
				},
			}
		}
		obj["status"] = map[string]any{
			"resourceReports":          []any{secretEntry("quota-api-key", secretDiffV1)},
			"helmResourceReports":      []any{secretEntry("helm-secret", secretDiffV1)},
			"kustomizeResourceReports": []any{secretEntry("kust-secret", secretDiffV1)},
			"releaseReports": []any{
				map[string]any{
					"action":           "Update Values",
					"chartName":        "podinfo",
					"releaseNamespace": "podinfo",
					"chartVersion":     "6.17.0",
					"message":          valuesDiffV1,
				},
			},
		}
	})
	secretNew := secretOld.DeepCopy()
	for _, listName := range []string{"resourceReports", "helmResourceReports", "kustomizeResourceReports"} {
		secretNew.Object["status"].(map[string]any)[listName].([]any)[0].(map[string]any)["message"] = secretDiffV2
	}
	secretNew.Object["status"].(map[string]any)["releaseReports"].([]any)[0].(map[string]any)["message"] = valuesDiffV2

	// Both diffs redact to the same withheld placeholders -> nil diff and zero leakage.
	if d := ComputeDiff("ClusterReport", secretOld, secretNew); d != nil {
		t.Fatalf("changing only redacted Secret/values diffs produced diff: %+v", d)
	}

	// Adding Secret & Helm-values unified diffs -> emits identity, action, and
	// version only; no report body, diff, or message text is stored.
	emptyReport := sveltosClusterReport(sveltosV1Beta1, func(obj map[string]any) {
		obj["status"] = map[string]any{}
	})
	d = ComputeDiff("ClusterReport", emptyReport, secretNew)
	if d == nil {
		t.Fatal("expected diff when report entries are added")
	}
	for _, tc := range []struct {
		path string
		want string
	}{
		{"status.resourceReports[Secret platform-baseline/quota-api-key]", "Update"},
		{"status.helmResourceReports[Secret platform-baseline/helm-secret]", "Update"},
		{"status.kustomizeResourceReports[Secret platform-baseline/kust-secret]", "Update"},
		{"status.releaseReports[podinfo/podinfo]", "Update Values"},
	} {
		if got := field(t, d, tc.path).NewValue; got != tc.want {
			t.Fatalf("%s = %q, want %q", tc.path, got, tc.want)
		}
	}
	if got := field(t, d, "status.releaseReports[podinfo/podinfo].chartVersion").NewValue; got != "6.17.0" {
		t.Fatalf("chartVersion = %q, want 6.17.0", got)
	}
	for _, f := range d.Fields {
		if strings.HasSuffix(f.Path, ".message") {
			t.Fatalf("unexpected report message field stored on add: %+v", f)
		}
	}
	for _, leaked := range []string{
		"c2VjcmV0LXYx", "c2VjcmV0LXYz", "old-values-pw", "newer-values-pw",
		k8score.SveltosSecretDiffWithheld, k8score.SveltosValuesDiffWithheld,
	} {
		if diffContainsString(d, leaked) {
			t.Fatalf("report diff leaked %q: %+v", leaked, d)
		}
	}
	// Caller input must not be mutated.
	if msg := secretNew.Object["status"].(map[string]any)["resourceReports"].([]any)[0].(map[string]any)["message"]; msg != secretDiffV2 {
		t.Fatalf("ComputeDiff mutated ClusterReport input: message = %v", msg)
	}

	// Non-Secret rendered Deployment env diff and non-"--- " Helm Update Values
	// messages must emit only an opaque details-changed marker with zero text stored.
	deployOld := sveltosClusterReport(sveltosV1Beta1, func(obj map[string]any) {
		obj["status"] = map[string]any{
			"helmResourceReports": []any{
				map[string]any{
					"action":  "Update",
					"message": "--- deployed: Deployment web\n+++ proposed: Deployment web\n-  value: sample-old\n+  value: sample-v1\n",
					"resource": map[string]any{
						"group": "apps", "version": "v1", "kind": "Deployment", "namespace": "default", "name": "web",
					},
				},
			},
			"releaseReports": []any{
				map[string]any{
					"action":           "Update Values",
					"chartName":        "podinfo",
					"releaseNamespace": "podinfo",
					"chartVersion":     "6.17.0",
					"message":          "values changed: token=plain-old-token",
				},
			},
		}
	})
	deployNew := deployOld.DeepCopy()
	deployNew.Object["status"].(map[string]any)["helmResourceReports"].([]any)[0].(map[string]any)["message"] = "--- deployed: Deployment web\n+++ proposed: Deployment web\n-  value: sample-old\n+  value: sample-new\n"
	deployNew.Object["status"].(map[string]any)["releaseReports"].([]any)[0].(map[string]any)["message"] = "values changed: token=plain-new-token"

	d = ComputeDiff("ClusterReport", deployOld, deployNew)
	if d == nil {
		t.Fatal("expected opaque details-changed diff for Deployment env and Update Values changes")
	}
	for _, path := range []string{
		"status.helmResourceReports[Deployment.apps default/web].message",
		"status.releaseReports[podinfo/podinfo].message",
	} {
		got := field(t, d, path)
		if got.OldValue != hiddenValueMarker || got.NewValue != hiddenValueMarker {
			t.Fatalf("%s = %v → %v, want %q → %q", path, got.OldValue, got.NewValue, hiddenValueMarker, hiddenValueMarker)
		}
	}
	if !strings.Contains(d.Summary, "Deployment.apps default/web details changed") || !strings.Contains(d.Summary, "Helm release podinfo/podinfo details changed") {
		t.Fatalf("details changed summary = %q", d.Summary)
	}
	for _, leaked := range []string{"sample-old", "sample-v1", "sample-new", "plain-old-token", "plain-new-token", "values changed", "--- deployed"} {
		if diffContainsString(d, leaked) {
			t.Fatalf("report diff leaked %q: %+v", leaked, d)
		}
	}

	// Untracked status field on ClusterReport -> catch-all.
	extra := base.DeepCopy()
	_ = unstructured.SetNestedField(extra.Object, "partial", "status", "reportState")
	d = ComputeDiff("ClusterReport", base, extra)
	if d == nil || !strings.Contains(d.Summary, "other status changes: reportState") {
		t.Fatalf("untracked ClusterReport status diff = %+v", d)
	}
}

func TestSveltosDiff_ForeignAPIGroupUsesGenericDiffer(t *testing.T) {
	// openreports.io/ClusterReport must dispatch to the generic differ, not Sveltos.
	oldOR := sveltosClusterReport("openreports.io/v1alpha1")
	newOR := oldOR.DeepCopy()
	newOR.Object["status"].(map[string]any)["resourceReports"].([]any)[0].(map[string]any)["resource"].(map[string]any)["lastAppliedTime"] = "2026-12-06T12:05:00Z"
	d := ComputeDiff("ClusterReport", oldOR, newOR)
	if d == nil || d.Summary != "resource changed" {
		t.Fatalf("openreports.io/ClusterReport should use generic differ, got %+v", d)
	}

	// Same check for foreign ClusterProfile, Profile, ClusterSummary.
	for _, kind := range []string{"ClusterProfile", "Profile", "ClusterSummary"} {
		oldF := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "example.com/v1",
			"kind":       kind,
			"metadata":   map[string]any{"name": "x", "namespace": "default"},
			"status":     map[string]any{"nextReconcileTime": "2026-12-06T12:00:00Z"},
		}}
		newF := oldF.DeepCopy()
		_ = unstructured.SetNestedField(newF.Object, "2026-12-06T12:01:00Z", "status", "nextReconcileTime")
		if d := ComputeDiff(kind, oldF, newF); d == nil || d.Summary != "resource changed" {
			t.Fatalf("foreign %s should use generic differ, got %+v", kind, d)
		}
	}
}

func TestSveltosDiff_RealEKSFixtureShapes(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "pkg", "sveltos", "testdata", "sveltos-v1.18-eks.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fixture struct {
		Profiles           []map[string]any `json:"profiles"`
		NamespacedProfiles []map[string]any `json:"namespacedProfiles"`
		Summaries          []map[string]any `json:"summaries"`
		Reports            []map[string]any `json:"reports"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}

	// ClusterProfile canary-config: reversing matchingClusters produces nil.
	var canary *unstructured.Unstructured
	for _, p := range fixture.Profiles {
		if p["metadata"].(map[string]any)["name"] == "canary-config" {
			canary = &unstructured.Unstructured{Object: p}
			break
		}
	}
	if canary == nil {
		t.Fatal("canary-config not found in fixture")
	}
	canaryReordered := canary.DeepCopy()
	mc, _, _ := unstructured.NestedSlice(canaryReordered.Object, "status", "matchingClusters")
	if len(mc) < 2 {
		t.Fatalf("expected >=2 matchingClusters on canary-config, got %d", len(mc))
	}
	mc[0], mc[1] = mc[1], mc[0]
	_ = unstructured.SetNestedSlice(canaryReordered.Object, mc, "status", "matchingClusters")
	if d := ComputeDiff("ClusterProfile", canary, canaryReordered); d != nil {
		t.Fatalf("fixture canary-config reorder produced diff: %+v", d)
	}

	// ClusterSummary canary-config-sveltos-spoke-a: retry cycle + heartbeat produces nil.
	var canarySum *unstructured.Unstructured
	for _, s := range fixture.Summaries {
		if s["metadata"].(map[string]any)["name"] == "canary-config-sveltos-spoke-a" {
			canarySum = &unstructured.Unstructured{Object: s}
			break
		}
	}
	if canarySum == nil {
		t.Fatal("canary-config-sveltos-spoke-a not found in fixture")
	}
	canaryRetry := canarySum.DeepCopy()
	_ = unstructured.SetNestedField(canaryRetry.Object, "2026-12-05T21:06:16Z", "status", "nextReconcileTime")
	fs, _, _ := unstructured.NestedSlice(canaryRetry.Object, "status", "featureSummaries")
	fs[0].(map[string]any)["status"] = "Provisioning"
	fs[0].(map[string]any)["lastAppliedTime"] = "2026-12-05T21:05:16Z"
	_ = unstructured.SetNestedSlice(canaryRetry.Object, fs, "status", "featureSummaries")
	if d := ComputeDiff("ClusterSummary", canarySum, canaryRetry); d != nil {
		t.Fatalf("fixture canary-config-sveltos-spoke-a retry produced diff: %+v", d)
	}

	// ClusterReport team-quotas--sveltos--spoke-a: lastAppliedTime bump produces nil.
	var quotasRep *unstructured.Unstructured
	for _, r := range fixture.Reports {
		if r["metadata"].(map[string]any)["name"] == "team-quotas--sveltos--spoke-a" {
			quotasRep = &unstructured.Unstructured{Object: r}
			break
		}
	}
	if quotasRep == nil {
		t.Fatal("team-quotas--sveltos--spoke-a not found in fixture")
	}
	quotasRepBump := quotasRep.DeepCopy()
	rr, _, _ := unstructured.NestedSlice(quotasRepBump.Object, "status", "resourceReports")
	rr[0].(map[string]any)["resource"].(map[string]any)["lastAppliedTime"] = "2026-12-05T21:05:11Z"
	_ = unstructured.SetNestedSlice(quotasRepBump.Object, rr, "status", "resourceReports")
	if d := ComputeDiff("ClusterReport", quotasRep, quotasRepBump); d != nil {
		t.Fatalf("fixture team-quotas ClusterReport heartbeat produced diff: %+v", d)
	}
}

func TestRecordToTimelineStore_SveltosChurnDroppedRealChangeKept(t *testing.T) {
	state := newConnectionCache()
	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 20}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(timeline.ResetStore)

	sum := sveltosSummary("canary-sveltos-spoke-a", "Continuous")
	hb := sum.DeepCopy()
	hb.SetResourceVersion("2")
	_ = unstructured.SetNestedField(hb.Object, "2026-12-06T12:01:00Z", "status", "nextReconcileTime")
	hb.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)["lastAppliedTime"] = "2026-12-06T12:00:30Z"

	failed := hb.DeepCopy()
	failed.SetResourceVersion("3")
	failed.Object["status"].(map[string]any)["featureSummaries"] = []any{
		map[string]any{
			"featureID":           "Helm",
			"status":              "Failed",
			"failureMessage":      "chart missing",
			"consecutiveFailures": int64(1),
			"lastAppliedTime":     "2026-12-06T12:01:30Z",
			"hash":                "abc123",
		},
	}

	retry := failed.DeepCopy()
	retry.SetResourceVersion("4")
	retry.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)["status"] = "Provisioning"

	state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "ClusterSummary", "fleet", sum.GetName(), string(sum.GetUID()), "update", sum, hb, nil, false)
	state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "ClusterSummary", "fleet", sum.GetName(), string(sum.GetUID()), "update", hb, failed, nil, false)
	state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "ClusterSummary", "fleet", sum.GetName(), string(sum.GetUID()), "update", failed, retry, nil, false)

	events, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{
		Kinds:          []string{"ClusterSummary"},
		Namespaces:     []string{"fleet"},
		IncludeManaged: true,
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("want 1 event (Provisioned -> Failed only), got %d: %+v", len(events), events)
	}
	if events[0].Diff == nil || events[0].Diff.Summary != "Helm: Provisioned → Failed" {
		t.Fatalf("diff = %+v", events[0].Diff)
	}
}

func TestRecordToTimelineStore_SveltosPrecomputedInformerPath(t *testing.T) {
	setupStore := func(t *testing.T) *connectionCache {
		t.Helper()
		state := newConnectionCache()
		state.initialSyncComplete.Store(true)
		timeline.ResetStore()
		if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 50}); err != nil {
			t.Fatalf("InitStore: %v", err)
		}
		t.Cleanup(timeline.ResetStore)
		return state
	}

	mustJSON := func(t *testing.T, v any) string {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		return string(raw)
	}

	t.Run("ClusterReport rendered Deployment env change stores opaque marker without literals", func(t *testing.T) {
		state := setupStore(t)
		oldRep := sveltosClusterReport(sveltosV1Beta1, func(obj map[string]any) {
			obj["status"] = map[string]any{
				"helmResourceReports": []any{
					map[string]any{
						"action":  "Update",
						"message": "--- deployed: Deployment web\n+++ proposed: Deployment web\n-  value: sample-old\n+  value: sample-prev\n",
						"resource": map[string]any{
							"group": "apps", "version": "v1", "kind": "Deployment", "namespace": "default", "name": "web",
						},
					},
				},
			}
		})
		newRep := oldRep.DeepCopy()
		newRep.SetResourceVersion("2")
		newRep.Object["status"].(map[string]any)["helmResourceReports"].([]any)[0].(map[string]any)["message"] = "--- deployed: Deployment web\n+++ proposed: Deployment web\n-  value: sample-old\n+  value: sample-new\n"

		k8score.RedactSveltosUnstructured(oldRep)
		k8score.RedactSveltosUnstructured(newRep)
		precomputed := ComputeDiff("ClusterReport", oldRep, newRep)
		state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "ClusterReport", "fleet", newRep.GetName(), string(newRep.GetUID()), "update", oldRep, newRep, precomputed, true)

		events, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{
			Kinds:          []string{"ClusterReport"},
			Namespaces:     []string{"fleet"},
			IncludeManaged: true,
		})
		if err != nil {
			t.Fatalf("Query: %v", err)
		}
		if len(events) != 1 {
			t.Fatalf("want 1 stored ClusterReport event, got %d: %+v", len(events), events)
		}
		ev := events[0]
		if ev.Diff == nil || ev.Diff.Summary != "Deployment.apps default/web details changed" {
			t.Fatalf("stored diff = %+v", ev.Diff)
		}
		if len(ev.Diff.Fields) != 1 || ev.Diff.Fields[0].Path != "status.helmResourceReports[Deployment.apps default/web].message" ||
			ev.Diff.Fields[0].OldValue != hiddenValueMarker || ev.Diff.Fields[0].NewValue != hiddenValueMarker {
			t.Fatalf("stored fields = %+v", ev.Diff.Fields)
		}
		serialized := mustJSON(t, ev)
		for _, leaked := range []string{"sample-old", "sample-prev", "sample-new", "--- deployed"} {
			if strings.Contains(serialized, leaked) {
				t.Fatalf("stored event leaked %q: %s", leaked, serialized)
			}
		}
	})

	t.Run("create and delete rows carry metadata only without secret payloads", func(t *testing.T) {
		state := setupStore(t)
		prof := sveltosProfile("ClusterProfile", "", "edge-lifecycle", func(obj map[string]any) {
			obj["spec"].(map[string]any)["helmCharts"] = []any{
				map[string]any{"chartName": "podinfo/podinfo", "values": "token: create-delete-inline-secret"},
			}
		})
		prof.SetCreationTimestamp(metav1.Now())

		rep := sveltosClusterReport(sveltosV1Beta1, func(obj map[string]any) {
			obj["status"] = map[string]any{
				"helmResourceReports": []any{
					map[string]any{
						"action":  "Update",
						"message": "--- deployed\n+  value: create-delete-report-secret\n",
						"resource": map[string]any{
							"group": "apps", "version": "v1", "kind": "Deployment", "namespace": "default", "name": "web",
						},
					},
				},
			}
		})
		rep.SetCreationTimestamp(metav1.Now())

		state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "ClusterProfile", "", prof.GetName(), string(prof.GetUID()), "add", nil, prof, nil, true)
		state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "ClusterProfile", "", prof.GetName(), string(prof.GetUID()), "delete", nil, prof, nil, true)
		state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "ClusterReport", "fleet", rep.GetName(), string(rep.GetUID()), "add", nil, rep, nil, true)
		state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "ClusterReport", "fleet", rep.GetName(), string(rep.GetUID()), "delete", nil, rep, nil, true)

		events, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{
			Kinds:          []string{"ClusterProfile", "ClusterReport"},
			IncludeManaged: true,
		})
		if err != nil {
			t.Fatalf("Query: %v", err)
		}
		if len(events) != 6 {
			t.Fatalf("want 6 lifecycle events (4 informer + 2 historical created), got %d: %+v", len(events), events)
		}
		seenInformer := make(map[string]bool, 4)
		historicalCount := 0
		for _, ev := range events {
			if ev.Diff != nil {
				t.Fatalf("expected nil diff on %s %s (%s), got %+v", ev.Kind, ev.EventType, ev.Source, ev.Diff)
			}
			switch ev.Source {
			case timeline.SourceInformer:
				seenInformer[ev.Kind+":"+string(ev.EventType)] = true
			case timeline.SourceHistorical:
				historicalCount++
			default:
				t.Fatalf("unexpected source %q on %+v", ev.Source, ev)
			}
			serialized := mustJSON(t, ev)
			for _, leaked := range []string{"create-delete-inline-secret", "create-delete-report-secret"} {
				if strings.Contains(serialized, leaked) {
					t.Fatalf("lifecycle row leaked %q: %s", leaked, serialized)
				}
			}
		}
		if historicalCount != 2 {
			t.Fatalf("want 2 historical created events, got %d", historicalCount)
		}
		for _, want := range []string{
			"ClusterProfile:" + string(timeline.EventTypeAdd),
			"ClusterProfile:" + string(timeline.EventTypeDelete),
			"ClusterReport:" + string(timeline.EventTypeAdd),
			"ClusterReport:" + string(timeline.EventTypeDelete),
		} {
			if !seenInformer[want] {
				t.Fatalf("missing informer lifecycle row %s; got %v", want, seenInformer)
			}
		}
	})

	t.Run("inline-values-only profile edit stores hidden values row without content or hashes", func(t *testing.T) {
		state := setupStore(t)
		oldProf := sveltosProfile("ClusterProfile", "", "inline-only", func(obj map[string]any) {
			obj["spec"].(map[string]any)["helmCharts"] = []any{
				map[string]any{
					"chartName": "podinfo/podinfo", "chartVersion": "6.17.0",
					"releaseNamespace": "podinfo", "releaseName": "podinfo",
					"values": "apiKey: inline-secret-v1",
				},
			}
		})
		newProf := oldProf.DeepCopy()
		newProf.SetResourceVersion("2")
		_ = unstructured.SetNestedField(newProf.Object, int64(2), "metadata", "generation")
		newProf.Object["spec"].(map[string]any)["helmCharts"].([]any)[0].(map[string]any)["values"] = "apiKey: inline-secret-v2"

		precomputed := ComputeDiff("ClusterProfile", oldProf, newProf)
		if precomputed == nil {
			t.Fatal("expected non-nil ComputeDiff for inline-values-only edit")
		}
		state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "ClusterProfile", "", newProf.GetName(), string(newProf.GetUID()), "update", oldProf, newProf, precomputed, true)

		events, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{
			Kinds:          []string{"ClusterProfile"},
			IncludeManaged: true,
		})
		if err != nil {
			t.Fatalf("Query: %v", err)
		}
		if len(events) != 1 {
			t.Fatalf("want 1 stored ClusterProfile event, got %d: %+v", len(events), events)
		}
		ev := events[0]
		if ev.Diff == nil || ev.Diff.Summary != "spec.helmCharts[podinfo/podinfo].values: changed (value hidden)" {
			t.Fatalf("stored diff = %+v", ev.Diff)
		}
		if len(ev.Diff.Fields) != 1 || ev.Diff.Fields[0].Path != "spec.helmCharts[podinfo/podinfo].values" ||
			ev.Diff.Fields[0].OldValue != hiddenValueMarker || ev.Diff.Fields[0].NewValue != hiddenValueMarker {
			t.Fatalf("stored fields = %+v", ev.Diff.Fields)
		}
		serialized := mustJSON(t, ev)
		for _, leaked := range []string{"inline-secret-v1", "inline-secret-v2", sveltosInlineFingerprintPrefix} {
			if strings.Contains(serialized, leaked) {
				t.Fatalf("inline values row leaked %q: %s", leaked, serialized)
			}
		}
	})

	t.Run("two releases of one chart in different namespaces stay distinct", func(t *testing.T) {
		state := setupStore(t)

		// ClusterReport: v1.18 serializes ReleaseName as chartName.
		oldRep := sveltosClusterReport(sveltosV1Beta1, func(obj map[string]any) {
			obj["status"] = map[string]any{
				"releaseReports": []any{
					map[string]any{"chartName": "podinfo", "releaseNamespace": "ns-a", "chartVersion": "6.17.0", "action": "No Action"},
					map[string]any{"chartName": "podinfo", "releaseNamespace": "ns-b", "chartVersion": "6.17.0", "action": "No Action"},
				},
			}
		})
		newRep := oldRep.DeepCopy()
		newRep.SetResourceVersion("2")
		newRep.Object["status"].(map[string]any)["releaseReports"].([]any)[1] = map[string]any{
			"chartName": "podinfo", "releaseNamespace": "ns-b", "chartVersion": "6.18.0", "action": "Upgrade",
		}

		preRep := ComputeDiff("ClusterReport", oldRep, newRep)
		state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "ClusterReport", "fleet", newRep.GetName(), string(newRep.GetUID()), "update", oldRep, newRep, preRep, true)

		repEvents, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{
			Kinds:          []string{"ClusterReport"},
			Namespaces:     []string{"fleet"},
			IncludeManaged: true,
		})
		if err != nil {
			t.Fatalf("Query ClusterReport: %v", err)
		}
		if len(repEvents) != 1 {
			t.Fatalf("want 1 ClusterReport event, got %d: %+v", len(repEvents), repEvents)
		}
		repDiff := repEvents[0].Diff
		if repDiff == nil || repDiff.Summary != "Helm release ns-b/podinfo: No Action → Upgrade" {
			t.Fatalf("ClusterReport diff = %+v", repDiff)
		}
		repJSON := mustJSON(t, repDiff)
		if !strings.Contains(repJSON, "status.releaseReports[ns-b/podinfo]") || !strings.Contains(repJSON, "status.releaseReports[ns-b/podinfo].chartVersion") {
			t.Fatalf("expected ns-b/podinfo action and chartVersion rows, got %s", repJSON)
		}
		if strings.Contains(repJSON, "ns-a/podinfo") {
			t.Fatalf("unchanged ns-a/podinfo should not appear in diff: %s", repJSON)
		}

		// ClusterSummary: two releases of one chart in different namespaces.
		oldSum := sveltosSummary("dual-podinfo-sveltos-spoke-a", "Continuous", func(obj map[string]any) {
			obj["status"].(map[string]any)["helmReleaseSummaries"] = []any{
				map[string]any{"releaseNamespace": "ns-a", "releaseName": "podinfo", "chartVersion": "6.17.0", "status": "Managing"},
				map[string]any{"releaseNamespace": "ns-b", "releaseName": "podinfo", "chartVersion": "6.17.0", "status": "Managing"},
			}
		})
		newSum := oldSum.DeepCopy()
		newSum.SetResourceVersion("2")
		newSum.Object["status"].(map[string]any)["helmReleaseSummaries"].([]any)[1] = map[string]any{
			"releaseNamespace": "ns-b", "releaseName": "podinfo", "chartVersion": "6.17.0", "status": "Conflict",
		}

		preSum := ComputeDiff("ClusterSummary", oldSum, newSum)
		state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "ClusterSummary", "fleet", newSum.GetName(), string(newSum.GetUID()), "update", oldSum, newSum, preSum, true)

		sumEvents, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{
			Kinds:          []string{"ClusterSummary"},
			Namespaces:     []string{"fleet"},
			IncludeManaged: true,
		})
		if err != nil {
			t.Fatalf("Query ClusterSummary: %v", err)
		}
		if len(sumEvents) != 1 {
			t.Fatalf("want 1 ClusterSummary event, got %d: %+v", len(sumEvents), sumEvents)
		}
		sumDiff := sumEvents[0].Diff
		if sumDiff == nil || sumDiff.Summary != "Helm release ns-b/podinfo: Managing → Conflict" {
			t.Fatalf("ClusterSummary diff = %+v", sumDiff)
		}
		sumJSON := mustJSON(t, sumDiff)
		if strings.Contains(sumJSON, "ns-a/podinfo") {
			t.Fatalf("unchanged ns-a/podinfo should not appear in ClusterSummary diff: %s", sumJSON)
		}
	})

	t.Run("live capture replay for edge ClusterProfile edit, pause, resume, revert", func(t *testing.T) {
		state := setupStore(t)

		const (
			valuesV1 = "replicaCount: 1\nresources:\n  requests: {cpu: 10m, memory: 16Mi}\n"
			valuesV2 = "replicaCount: 2\nresources:\n  requests: {cpu: 10m, memory: 16Mi}\n"
		)

		edgeObj := func(rv string, gen, tier int64, values string, paused bool, suspended bool, suspReason string, hash string, updating []any) *unstructured.Unstructured {
			ann := map[string]any{}
			if paused {
				ann[sveltos.PauseAnnotation] = "true"
			}
			updatedClusters := map[string]any{}
			updatingClusters := map[string]any{}
			if hash != "" {
				updatedClusters["hash"] = hash
				updatingClusters["hash"] = hash
			}
			if len(updating) > 0 {
				updatingClusters["clusters"] = updating
			}
			status := map[string]any{
				"matchingClusters": []any{
					sveltosClusterRef("SveltosCluster", "fleet", "spoke-a"),
					sveltosClusterRef("SveltosCluster", "fleet", "spoke-b"),
				},
				"reconciliationSuspended": suspended,
				"updatedClusters":         updatedClusters,
				"updatingClusters":        updatingClusters,
			}
			if suspReason != "" {
				status["suspensionReason"] = suspReason
			}
			return &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": sveltosV1Beta1,
				"kind":       "ClusterProfile",
				"metadata": map[string]any{
					"name":            "edge",
					"uid":             "ae3ad726-399c-4940-95a6-e2431aded08b",
					"resourceVersion": rv,
					"generation":      gen,
					"annotations":     ann,
				},
				"spec": map[string]any{
					"maxUpdate": int64(1),
					"syncMode":  "Continuous",
					"tier":      tier,
					"helmCharts": []any{
						map[string]any{
							"chartName":        "podinfo/podinfo",
							"chartVersion":     "6.17.0",
							"helmChartAction":  "Install",
							"releaseName":      "edge",
							"releaseNamespace": "edge",
							"repositoryName":   "podinfo",
							"repositoryURL":    "https://stefanprodan.github.io/podinfo",
							"values":           values,
						},
					},
				},
				"status": status,
			}}
		}

		spokeA := []any{sveltosClusterRef("SveltosCluster", "fleet", "spoke-a")}
		states := []*unstructured.Unstructured{
			edgeObj("1", 1, 100, valuesV1, false, false, "", "", nil),                        // initial
			edgeObj("2", 2, 101, valuesV2, false, false, "", "", nil),                        // 19:45:49 tier 100->101 + values replicaCount 1->2
			edgeObj("3", 2, 101, valuesV2, false, false, "", "hash-edit-1", spokeA),          // 19:45:50 rollout started
			edgeObj("4", 2, 101, valuesV2, false, false, "", "", nil),                        // 19:46:00 rollout finished
			edgeObj("5", 2, 101, valuesV2, true, false, "", "", nil),                         // 19:46:41 paused annotation
			edgeObj("6", 2, 101, valuesV2, true, true, "ClusterProfile is paused", "", nil),  // 19:46:41 reconciliation suspended
			edgeObj("7", 2, 101, valuesV2, false, true, "ClusterProfile is paused", "", nil), // 19:47:22 paused annotation removed
			edgeObj("8", 2, 101, valuesV2, false, false, "", "hash-resume-1", spokeA),        // 19:47:22 reconciliation resumed + rollout started
			edgeObj("9", 3, 100, valuesV1, false, false, "", "hash-resume-1", spokeA),        // 19:47:23 tier 101->100 + values replicaCount 2->1
			edgeObj("10", 3, 100, valuesV1, false, false, "", "hash-revert-2", spokeA),       // 19:47:24 hash-only bookkeeping update (noise -> dropped)
			edgeObj("11", 3, 100, valuesV1, false, false, "", "", nil),                       // 19:47:34 rollout finished
		}

		for i := 1; i < len(states); i++ {
			oldObj, newObj := states[i-1], states[i]
			pre := ComputeDiff("ClusterProfile", oldObj, newObj)
			state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), "ClusterProfile", "", newObj.GetName(), string(newObj.GetUID()), "update", oldObj, newObj, pre, true)
		}

		events, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{
			Kinds:          []string{"ClusterProfile"},
			IncludeManaged: true,
		})
		if err != nil {
			t.Fatalf("Query: %v", err)
		}

		// Store returns newest first; reverse to chronological order.
		wantSummaries := []string{
			"spec.helmCharts[edge/edge].values: changed (value hidden), other spec changes: tier",
			"rollout started: 1 cluster updating (fleet/spoke-a)",
			"no clusters updating",
			"paused",
			"reconciliation suspended (ClusterProfile is paused)",
			"resumed",
			"reconciliation resumed, rollout started: 1 cluster updating (fleet/spoke-a)",
			"spec.helmCharts[edge/edge].values: changed (value hidden), other spec changes: tier",
			"no clusters updating",
		}
		if len(events) != len(wantSummaries) {
			t.Fatalf("want %d stored events (10 transitions minus 1 hash-only noise), got %d: %+v", len(wantSummaries), len(events), events)
		}
		for i, want := range wantSummaries {
			ev := events[len(events)-1-i]
			if ev.Diff == nil || ev.Diff.Summary != want {
				t.Fatalf("event[%d] summary = %v, want %q", i, ev.Diff, want)
			}
			serialized := mustJSON(t, ev)
			for _, forbidden := range []string{
				"replicaCount", "10m", "16Mi", "hash-edit-1", "hash-resume-1", "hash-revert-2",
				"updatedClusters.hash", "updatingClusters.hash", sveltosInlineFingerprintPrefix,
			} {
				if strings.Contains(serialized, forbidden) {
					t.Fatalf("event[%d] leaked %q: %s", i, forbidden, serialized)
				}
			}
		}

		// Verify the two combined edit rows carry both spec.helmCharts[edge/edge].values (hidden) and spec.tier.
		for _, idx := range []int{0, 7} {
			ev := events[len(events)-1-idx]
			if len(ev.Diff.Fields) != 2 {
				t.Fatalf("edit event[%d] fields = %+v, want 2", idx, ev.Diff.Fields)
			}
			vField := ev.Diff.Fields[0]
			if vField.Path != "spec.helmCharts[edge/edge].values" || vField.OldValue != hiddenValueMarker || vField.NewValue != hiddenValueMarker {
				t.Fatalf("edit event[%d] values field = %+v", idx, vField)
			}
			if ev.Diff.Fields[1].Path != "spec.tier" {
				t.Fatalf("edit event[%d] second field = %+v, want spec.tier", idx, ev.Diff.Fields[1])
			}
		}
	})
}

func TestSveltosDeliveryChangeNeedsSSE(t *testing.T) {
	base := sveltosSummary("edge-sveltos-spoke-a", "Continuous")

	// lastAppliedTime-only update stays out of timeline storage, but notifies SSE.
	lastAppliedOnly := base.DeepCopy()
	fs := lastAppliedOnly.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)
	fs["lastAppliedTime"] = "2026-12-06T12:05:00Z"
	if d := ComputeDiff("ClusterSummary", base, lastAppliedOnly); d != nil {
		t.Fatalf("lastAppliedTime-only update should not produce timeline diff, got %+v", d)
	}
	if !SveltosDeliveryChangeNeedsSSE("ClusterSummary", sveltos.ConfigGroup, base, lastAppliedOnly, true) {
		t.Fatal("lastAppliedTime-only update must trigger SSE invalidation")
	}

	// Heartbeat (nextReconcileTime + lastCheckedTime + resourceVersion) stays quiet on both timeline and SSE.
	heartbeat := base.DeepCopy()
	heartbeat.SetResourceVersion("2")
	_ = unstructured.SetNestedField(heartbeat.Object, "2026-12-06T12:05:00Z", "status", "nextReconcileTime")
	heartbeat.Object["status"].(map[string]any)["helmReleaseSummaries"].([]any)[0].(map[string]any)["lastCheckedTime"] = "2026-12-06T12:05:00Z"
	if SveltosDeliveryChangeNeedsSSE("ClusterSummary", sveltos.ConfigGroup, base, heartbeat, true) {
		t.Fatal("heartbeat update must not trigger SSE invalidation")
	}
	if SveltosDeliveryChangeNeedsSSE("ClusterSummary", sveltos.ConfigGroup, base, heartbeat, false) {
		t.Fatal("heartbeat update without timeline storage must not trigger SSE invalidation")
	}

	// Without timeline storage (timelineDiffComputed == false), real delivery updates still notify SSE.
	failed := base.DeepCopy()
	failed.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)["status"] = "Failed"
	failed.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)["failureMessage"] = "boom"
	if !SveltosDeliveryChangeNeedsSSE("ClusterSummary", sveltos.ConfigGroup, base, failed, false) {
		t.Fatal("delivery failure without timeline storage must still trigger SSE invalidation")
	}

	// ClusterProfile label change updates board facets even though timeline doesn't diff labels.
	profBase := sveltosProfile("ClusterProfile", "", "edge")
	profLabeled := profBase.DeepCopy()
	profLabeled.SetLabels(map[string]string{"team": "platform"})
	if !SveltosDeliveryChangeNeedsSSE("ClusterProfile", sveltos.ConfigGroup, profBase, profLabeled, true) {
		t.Fatal("ClusterProfile label change must trigger SSE invalidation")
	}
	// Without timeline storage, ClusterProfile matchingClusters change still notifies SSE.
	profUnmatched := profBase.DeepCopy()
	_ = unstructured.SetNestedSlice(profUnmatched.Object, nil, "status", "matchingClusters")
	if !SveltosDeliveryChangeNeedsSSE("ClusterProfile", sveltos.ConfigGroup, profBase, profUnmatched, false) {
		t.Fatal("ClusterProfile matchingClusters change without timeline storage must trigger SSE invalidation")
	}
	// Non-Sveltos group never matches.
	if SveltosDeliveryChangeNeedsSSE("Profile", "other.example.io", profBase, profLabeled, false) {
		t.Fatal("non-Sveltos group must not trigger Sveltos SSE notification")
	}

	// configureDynamicCallbacks wires ShouldNotifySSE even when timeline storage is absent.
	var cfg k8score.DynamicCacheConfig
	(&Connection{}).configureDynamicCallbacks(&cfg)
	if cfg.ShouldNotifySSE == nil {
		t.Fatal("configureDynamicCallbacks did not wire ShouldNotifySSE without timeline storage")
	}
	gvr := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	if !cfg.ShouldNotifySSE("ClusterSummary", gvr, base, lastAppliedOnly) {
		t.Fatal("ShouldNotifySSE without timeline storage must fire on lastAppliedTime change")
	}

	// SveltosCluster connection/readiness/label/pause/version updates fire independent of timeline storage;
	// heartbeat-only agentLastReportTime updates stay quiet.
	scBase := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet", "labels": map[string]any{"env": "prod"}},
		"spec":       map[string]any{"pullMode": false, "paused": false},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy", "version": "v1.31.0"},
	}}
	scDown := scBase.DeepCopy()
	_ = unstructured.SetNestedField(scDown.Object, false, "status", "ready")
	_ = unstructured.SetNestedField(scDown.Object, "Down", "status", "connectionStatus")
	scHeartbeat := scBase.DeepCopy()
	scHeartbeat.SetResourceVersion("9")
	_ = unstructured.SetNestedField(scHeartbeat.Object, "2026-12-06T12:10:00Z", "status", "agentLastReportTime")

	for _, timelineComputed := range []bool{true, false} {
		if !SveltosDeliveryChangeNeedsSSE("SveltosCluster", sveltos.ClusterGroup, scBase, scDown, timelineComputed) {
			t.Fatalf("SveltosCluster connection/readiness change must trigger SSE (timelineComputed=%v)", timelineComputed)
		}
		if SveltosDeliveryChangeNeedsSSE("SveltosCluster", sveltos.ClusterGroup, scBase, scHeartbeat, timelineComputed) {
			t.Fatalf("SveltosCluster heartbeat-only update must not trigger SSE (timelineComputed=%v)", timelineComputed)
		}
	}
	scGVR := schema.GroupVersionResource{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}
	if !cfg.ShouldNotifySSE("SveltosCluster", scGVR, scBase, scDown) {
		t.Fatal("ShouldNotifySSE without timeline storage must fire on SveltosCluster readiness/connection change")
	}

	// CAPI Cluster: label or pause changes only; status-only updates stay quiet.
	capiBase := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.CAPIGroup + "/v1beta1",
		"kind":       "Cluster",
		"metadata":   map[string]any{"name": "capi-a", "namespace": "fleet", "labels": map[string]any{"env": "prod"}},
		"spec":       map[string]any{"paused": false},
		"status":     map[string]any{"phase": "Provisioned"},
	}}
	capiRelabeled := capiBase.DeepCopy()
	capiRelabeled.SetLabels(map[string]string{"env": "staging"})
	capiPausedSpec := capiBase.DeepCopy()
	_ = unstructured.SetNestedField(capiPausedSpec.Object, true, "spec", "paused")
	capiPausedAnn := capiBase.DeepCopy()
	capiPausedAnn.SetAnnotations(map[string]string{sveltos.CAPIPauseAnnotation: "true"})
	capiStatusOnly := capiBase.DeepCopy()
	_ = unstructured.SetNestedField(capiStatusOnly.Object, "Deleting", "status", "phase")

	for _, timelineComputed := range []bool{true, false} {
		if !SveltosDeliveryChangeNeedsSSE("Cluster", sveltos.CAPIGroup, capiBase, capiRelabeled, timelineComputed) {
			t.Fatalf("CAPI Cluster label change must trigger SSE (timelineComputed=%v)", timelineComputed)
		}
		if !SveltosDeliveryChangeNeedsSSE("Cluster", sveltos.CAPIGroup, capiBase, capiPausedSpec, timelineComputed) {
			t.Fatalf("CAPI Cluster spec.paused change must trigger SSE (timelineComputed=%v)", timelineComputed)
		}
		if !SveltosDeliveryChangeNeedsSSE("Cluster", sveltos.CAPIGroup, capiBase, capiPausedAnn, timelineComputed) {
			t.Fatalf("CAPI Cluster pause annotation change must trigger SSE (timelineComputed=%v)", timelineComputed)
		}
		if SveltosDeliveryChangeNeedsSSE("Cluster", sveltos.CAPIGroup, capiBase, capiStatusOnly, timelineComputed) {
			t.Fatalf("CAPI Cluster status-only change must not trigger SSE (timelineComputed=%v)", timelineComputed)
		}
		if SveltosDeliveryChangeNeedsSSE("Cluster", "postgresql.cnpg.io", capiBase, capiRelabeled, timelineComputed) {
			t.Fatalf("CNPG Cluster must not trigger Sveltos CAPI SSE (timelineComputed=%v)", timelineComputed)
		}
	}
	capiGVR := schema.GroupVersionResource{Group: sveltos.CAPIGroup, Version: "v1beta1", Resource: "clusters"}
	if !cfg.ShouldNotifySSE("Cluster", capiGVR, capiBase, capiPausedSpec) {
		t.Fatal("ShouldNotifySSE without timeline storage must fire on CAPI Cluster pause change")
	}
	if cfg.ShouldNotifySSE("Cluster", capiGVR, capiBase, capiStatusOnly) {
		t.Fatal("ShouldNotifySSE without timeline storage must ignore CAPI Cluster status-only change")
	}
	if cfg.ShouldNotifySSE("ClusterSummary", gvr, base, heartbeat) {
		t.Fatal("ShouldNotifySSE without timeline storage must ignore heartbeat")
	}

	// With timeline storage enabled, ComputeDiff emits a non-nil diff for CAPI status-only
	// changes (phase or conditions); ShouldNotifySSE still distinguishes label/pause changes
	// from status-only churn so the client does not refetch Sveltos cluster detail on churn.
	capiConditionChurn := capiBase.DeepCopy()
	_ = unstructured.SetNestedSlice(capiConditionChurn.Object, []any{
		map[string]any{"type": "Ready", "status": "True", "reason": "Provisioned"},
	}, "status", "conditions")
	for _, churn := range []*unstructured.Unstructured{capiStatusOnly, capiConditionChurn} {
		diff := ComputeDiff("Cluster", capiBase, churn)
		if diff == nil {
			t.Fatal("expected timeline ComputeDiff to produce a non-nil diff for CAPI status change")
		}
		if SveltosDeliveryChangeNeedsSSE("Cluster", sveltos.CAPIGroup, capiBase, churn, true) {
			t.Fatal("CAPI status-only change with non-nil timeline diff must not set NotifySSE")
		}
	}
	for _, relevant := range []*unstructured.Unstructured{capiRelabeled, capiPausedSpec, capiPausedAnn} {
		if !SveltosDeliveryChangeNeedsSSE("Cluster", sveltos.CAPIGroup, capiBase, relevant, true) {
			t.Fatal("CAPI label/pause change with timeline enabled must set NotifySSE")
		}
	}
}

func TestSveltosBlockedObserverBoundsAndPurge(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
	t1 := t0.Add(2 * time.Minute)
	t2 := t0.Add(6 * time.Minute)

	mkSummary := func(uid types.UID, status string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltosV1Beta1,
			"kind":       "ClusterSummary",
			"metadata":   map[string]any{"namespace": "fleet", "name": "s-" + string(uid), "uid": string(uid)},
			"status": map[string]any{
				"featureSummaries": []any{
					map[string]any{"featureID": "Resources", "status": status},
				},
			},
		}}
	}

	t.Run("delete purges tracked entry", func(t *testing.T) {
		rc := &ResourceCache{sveltosBlocked: newArgoDriftTracker()}
		uid := types.UID("sum-del")
		if got := rc.ObserveSveltosBlocked(uid, true, t0); !got.Equal(t0) {
			t.Fatalf("initial onset = %v, want %v", got, t0)
		}
		handleSveltosSummaryBlockedChange(rc, ResourceChange{
			Group:     sveltos.ConfigGroup,
			Kind:      "ClusterSummary",
			UID:       string(uid),
			Operation: "delete",
		}, nil)
		if len(rc.sveltosBlocked.entries) != 0 {
			t.Fatalf("expected delete to purge entry, got %+v", rc.sveltosBlocked.entries)
		}
		if got := rc.ObserveSveltosBlocked(uid, true, t2); !got.Equal(t2) {
			t.Fatalf("onset after delete = %v, want fresh %v", got, t2)
		}
	})

	t.Run("recover between scans then re-block starts fresh onset", func(t *testing.T) {
		rc := &ResourceCache{sveltosBlocked: newArgoDriftTracker()}
		uid := types.UID("sum-recover")
		if got := rc.ObserveSveltosBlocked(uid, true, t0); !got.Equal(t0) {
			t.Fatalf("initial onset = %v, want %v", got, t0)
		}
		// Summary recovers between Issues scans; informer update clears tracker.
		handleSveltosSummaryBlockedChange(rc, ResourceChange{
			Group:     sveltos.ConfigGroup,
			Kind:      "ClusterSummary",
			UID:       string(uid),
			Operation: "update",
		}, mkSummary(uid, "Provisioned"))
		if len(rc.sveltosBlocked.entries) != 0 {
			t.Fatalf("expected recovery update to clear entry, got %+v", rc.sveltosBlocked.entries)
		}
		// Later re-block starts a new onset rather than inheriting t0.
		if got := rc.ObserveSveltosBlocked(uid, true, t2); !got.Equal(t2) {
			t.Fatalf("onset after recover+reblock = %v, want fresh %v (not old %v)", got, t2, t0)
		}
	})

	t.Run("cap evicts oldest entry", func(t *testing.T) {
		tr := &argoDriftTracker{
			entries:    map[types.UID]argoDriftEntry{},
			maxEntries: 3,
		}
		tr.observe("u1", true, t0)
		tr.observe("u2", true, t0.Add(time.Second))
		tr.observe("u3", true, t0.Add(2*time.Second))
		// Refresh u1 so u2 becomes the oldest lastObserved.
		tr.observe("u1", true, t1)
		tr.observe("u4", true, t1.Add(time.Second))
		if len(tr.entries) != 3 {
			t.Fatalf("entries len = %d, want 3", len(tr.entries))
		}
		if _, exists := tr.entries["u2"]; exists {
			t.Fatalf("expected oldest u2 to be evicted, got %+v", tr.entries)
		}
		for _, want := range []types.UID{"u1", "u3", "u4"} {
			if _, exists := tr.entries[want]; !exists {
				t.Fatalf("expected %s to remain, got %+v", want, tr.entries)
			}
		}
	})

	t.Run("DetectGitOpsProblems cluster-wide pass purges stale sveltosBlocked entries", func(t *testing.T) {
		rc := &ResourceCache{
			argoDrift:      newArgoDriftTracker(),
			sveltosBlocked: newArgoDriftTracker(),
		}
		stale := time.Now().Add(-argoDriftRetain - time.Minute)
		rc.ObserveSveltosBlocked("stale-uid", true, stale)
		rc.ObserveSveltosBlocked("fresh-uid", true, time.Now())

		DetectGitOpsProblems(rc, &DynamicResourceCache{}, &ResourceDiscovery{}, "")
		if _, exists := rc.sveltosBlocked.entries["stale-uid"]; exists {
			t.Fatalf("expected stale-uid to be purged by DetectGitOpsProblems")
		}
		if _, exists := rc.sveltosBlocked.entries["fresh-uid"]; !exists {
			t.Fatalf("expected fresh-uid to remain after DetectGitOpsProblems")
		}
	})
}
