package sveltos

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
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

const (
	testConfigAPIVersion  = ConfigGroup + "/v1beta1"
	testClusterAPIVersion = ClusterGroup + "/v1beta1"
)

func makeTestUnstructured(apiVersion, kind, ns, name string, labels, spec, status map[string]any) *unstructured.Unstructured {
	meta := map[string]any{"name": name}
	if ns != "" {
		meta["namespace"] = ns
	}
	if len(labels) > 0 {
		meta["labels"] = labels
	}
	obj := map[string]any{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata":   meta,
	}
	if spec != nil {
		obj["spec"] = spec
	}
	if status != nil {
		obj["status"] = status
	}
	return &unstructured.Unstructured{Object: obj}
}

func makeTestOwnerRef(kind, name, uid string) []metav1.OwnerReference {
	return []metav1.OwnerReference{{
		APIVersion: testConfigAPIVersion,
		Kind:       kind,
		Name:       name,
		UID:        types.UID(uid),
	}}
}

func testNowTime() *metav1.Time {
	t := metav1.Now()
	return &t
}

func testCompleteScope() ScopeRead {
	return ScopeRead{
		Complete: true,

		Covers: func(string) bool { return true },
	}
}

func testNamespaceScope(allowed ...string) ScopeRead {
	set := make(map[string]bool, len(allowed))
	for _, ns := range allowed {
		set[ns] = true
	}
	return ScopeRead{
		Covers: func(ns string) bool { return set[ns] },
	}
}

func makeSummary(ns, name, ownerKind, ownerName, ownerUID, clusterKind, clusterName, syncMode string, featureSummaries []any) *unstructured.Unstructured {
	clusterType := "Sveltos"
	if clusterKind == "Cluster" {
		clusterType = "Capi"
	}
	obj := makeTestUnstructured(testConfigAPIVersion, "ClusterSummary", ns, name,
		nil,
		map[string]any{
			"clusterNamespace": ns,
			"clusterName":      clusterName,
			"clusterType":      clusterType,
			"clusterProfileSpec": map[string]any{
				"syncMode": syncMode,
			},
		},
		map[string]any{
			"featureSummaries": featureSummaries,
		},
	)
	obj.SetOwnerReferences(makeTestOwnerRef(ownerKind, ownerName, ownerUID))
	return obj
}

func makeReadySveltosCluster(ns, name string, ready, paused bool) *unstructured.Unstructured {
	status := map[string]any{"ready": ready, "connectionStatus": "Healthy"}
	if !ready {
		status["connectionStatus"] = "Down"
	}
	spec := map[string]any{}
	if paused {
		spec["paused"] = true
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"namespace": ns, "name": name, "uid": ns + "-" + name},
		"spec":       spec,
		"status":     status,
	}}
}
