package sveltos

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type fixtureBundle struct {
	Profiles           []map[string]any `json:"profiles"`
	NamespacedProfiles []map[string]any `json:"namespacedProfiles"`
	Summaries          []map[string]any `json:"summaries"`
	Clusters           []map[string]any `json:"clusters"`
	ClusterSets        []map[string]any `json:"clusterSets"`
	Configurations     []map[string]any `json:"configurations"`
	Reports            []map[string]any `json:"reports"`
}

func loadFixture(t *testing.T, name string) (clusterProfiles, profiles, summaries, clusters, clusterSets, configs, reports []*unstructured.Unstructured) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	var b fixtureBundle
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatalf("unmarshal fixture %s: %v", name, err)
	}
	for _, m := range b.Profiles {
		u := &unstructured.Unstructured{Object: m}
		if u.GetKind() == "Profile" {
			profiles = append(profiles, u)
		} else {
			clusterProfiles = append(clusterProfiles, u)
		}
	}
	for _, m := range b.NamespacedProfiles {
		profiles = append(profiles, &unstructured.Unstructured{Object: m})
	}
	for _, m := range b.Summaries {
		summaries = append(summaries, &unstructured.Unstructured{Object: m})
	}
	for _, m := range b.Clusters {
		clusters = append(clusters, &unstructured.Unstructured{Object: m})
	}
	for _, m := range b.ClusterSets {
		clusterSets = append(clusterSets, &unstructured.Unstructured{Object: m})
	}
	for _, m := range b.Configurations {
		configs = append(configs, &unstructured.Unstructured{Object: m})
	}
	for _, m := range b.Reports {
		reports = append(reports, &unstructured.Unstructured{Object: m})
	}
	return clusterProfiles, profiles, summaries, clusters, clusterSets, configs, reports
}

func findByName(t *testing.T, items []*unstructured.Unstructured, name string) *unstructured.Unstructured {
	t.Helper()
	for _, u := range items {
		if u.GetName() == name {
			return u.DeepCopy()
		}
	}
	t.Fatalf("object %q not found in fixture", name)
	return nil
}

func TestNestedInt64Float64(t *testing.T) {
	obj := map[string]any{"integer": float64(3), "fractional": float64(3.5)}
	if got, ok := nestedInt64(obj, "integer"); got != 3 || !ok {
		t.Fatalf("integer = (%d, %v), want (3, true)", got, ok)
	}
	if got, ok := nestedInt64(obj, "fractional"); got != 0 || ok {
		t.Fatalf("fractional = (%d, %v), want (0, false)", got, ok)
	}
}
