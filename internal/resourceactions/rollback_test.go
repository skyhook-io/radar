package resourceactions

import (
	"reflect"
	"testing"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func TestRollbackImageDeltas(t *testing.T) {
	tpl := func(containers, initContainers []map[string]any) map[string]any {
		spec := map[string]any{}
		if containers != nil {
			raw := make([]any, len(containers))
			for i, c := range containers {
				raw[i] = c
			}
			spec["containers"] = raw
		}
		if initContainers != nil {
			raw := make([]any, len(initContainers))
			for i, c := range initContainers {
				raw[i] = c
			}
			spec["initContainers"] = raw
		}
		return map[string]any{"spec": spec}
	}

	tests := []struct {
		name string
		plan *k8score.DeploymentRollbackPlan
		want []pkgactions.Delta
	}{
		{
			name: "container and initContainer updated in place use array indices",
			plan: &k8score.DeploymentRollbackPlan{
				LiveTemplate: tpl(
					[]map[string]any{
						{"name": "sidecar", "image": "envoy:1.28"},
						{"name": "api", "image": "api:v3"},
					},
					[]map[string]any{
						{"name": "migrate", "image": "migrate:v3"},
					},
				),
				TargetTemplate: tpl(
					[]map[string]any{
						{"name": "sidecar", "image": "envoy:1.28"},
						{"name": "api", "image": "api:v2"},
					},
					[]map[string]any{
						{"name": "migrate", "image": "migrate:v2"},
					},
				),
				Diff: k8score.DeploymentRollbackDiff{
					ImageChanges: []k8score.DeploymentRollbackImageChange{
						{Container: "api", Before: "api:v3", After: "api:v2"},
						{Container: "migrate", Before: "migrate:v3", After: "migrate:v2"},
					},
				},
			},
			want: []pkgactions.Delta{
				{Path: "/spec/template/spec/containers/1/image", Before: "api:v3", After: "api:v2"},
				{Path: "/spec/template/spec/initContainers/0/image", Before: "migrate:v3", After: "migrate:v2"},
			},
		},
		{
			name: "reordered or shifted containers omit ambiguous index deltas",
			plan: &k8score.DeploymentRollbackPlan{
				LiveTemplate: tpl(
					[]map[string]any{
						{"name": "sidecar", "image": "envoy:1.28"},
						{"name": "api", "image": "api:v3"},
					},
					nil,
				),
				TargetTemplate: tpl(
					[]map[string]any{
						{"name": "api", "image": "api:v2"},
					},
					nil,
				),
				Diff: k8score.DeploymentRollbackDiff{
					ImageChanges: []k8score.DeploymentRollbackImageChange{
						{Container: "api", Before: "api:v3", After: "api:v2"},
						{Container: "sidecar", Before: "envoy:1.28", After: ""},
					},
				},
			},
			want: []pkgactions.Delta{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := rollbackImageDeltas(tc.plan)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("rollbackImageDeltas() = %#v, want %#v", got, tc.want)
			}
		})
	}
}
