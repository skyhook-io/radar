package server

import (
	"encoding/json"
	"testing"

	"github.com/skyhook-io/radar/pkg/topology"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestSingleResourceSveltosFacts(t *testing.T) {
	for _, tc := range []struct {
		kind, group string
		want        bool
	}{
		{"ClusterSummary", "config.projectsveltos.io", true},
		{"Profile", "config.projectsveltos.io", true},
		{"Profile", "other.config.projectsveltos.io", false},
		{"ClusterReport", "openreports.io", false},
		{"ClusterSet", "lib.projectsveltos.io", false},
		{"SveltosCluster", "lib.projectsveltos.io", true},
	} {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": tc.group + "/v1beta1", "kind": tc.kind}}
		data, err := json.Marshal(newResourceReadResponse(topology.ResourceWithRelationships{Resource: u}))
		if err != nil {
			t.Fatal(err)
		}
		var response map[string]any
		if err := json.Unmarshal(data, &response); err != nil {
			t.Fatal(err)
		}
		if _, ok := response["sveltos"]; ok != tc.want {
			t.Errorf("%s: %s", tc.kind, data)
		}
	}
}
