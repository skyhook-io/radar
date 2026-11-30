package resourceactions

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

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

func TestRollbackDigestBindsStrategyReplicasAndGoldenVectorParity(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "pkg", "resourceactions", "testdata", "digest_vectors.json"))
	if err != nil {
		t.Fatalf("read digest_vectors.json: %v", err)
	}
	var file digestVectorFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("unmarshal digest_vectors.json: %v", err)
	}
	wantGolden := ""
	for _, v := range file.Vectors {
		if v.Name == "deployment_rollback_unstructured_inputs" {
			wantGolden = v.Digest
		}
	}
	if wantGolden == "" {
		t.Fatal("missing deployment_rollback_unstructured_inputs golden vector")
	}

	makeDep := func(rv string, replicas any, strategy map[string]any) *unstructured.Unstructured {
		spec := map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"containers": []any{map[string]any{"name": "app", "image": "app:v3"}},
				},
			},
		}
		if replicas != nil {
			spec["replicas"] = replicas
		}
		if strategy != nil {
			spec["strategy"] = strategy
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "Deployment",
			"metadata": map[string]any{"namespace": "shop", "name": "checkout", "uid": "uid-deploy-1", "resourceVersion": rv},
			"spec":     spec,
		}}
	}
	makeRS := func() *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "ReplicaSet",
			"metadata": map[string]any{
				"namespace": "shop", "name": "checkout-rs-2", "uid": "uid-rs-2",
				"annotations": map[string]any{
					"deployment.kubernetes.io/revision": "2",
					"kubernetes.io/change-cause":        "deploy v2",
				},
				"ownerReferences": []any{map[string]any{
					"apiVersion": "apps/v1", "kind": "Deployment", "name": "checkout", "uid": "uid-deploy-1", "controller": true,
				}},
			},
			"spec": map[string]any{
				"template": map[string]any{
					"spec": map[string]any{
						"containers":    []any{map[string]any{"name": "app", "image": "app:v2"}},
						"xUnknownField": "preserved",
					},
				},
			},
		}}
	}

	def, ok := DefaultEngine().Lookup(pkgactions.ActionDeploymentRollback)
	if !ok {
		t.Fatal("rollback action missing")
	}
	preview := func(dep *unstructured.Unstructured) *pkgactions.PreviewResponse {
		t.Helper()
		resp, actErr := DefaultEngine().Preview(context.Background(), def, ActionCall{
			Client: newRestartFakeClient(dep, makeRS()),
			Caller: pkgactions.CallerIdentity{User: "alice", Groups: []string{"devs"}},
		}, pkgactions.PreviewRequest{
			Target:     pkgactions.TargetRef{Namespace: "shop", Name: "checkout"},
			Parameters: json.RawMessage(`{"revision":2}`),
		})
		if actErr != nil {
			t.Fatalf("rollback preview failed: %v", actErr)
		}
		return resp
	}

	rolling := map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxSurge": "25%", "maxUnavailable": "25%"}}
	recreate := map[string]any{"type": "Recreate"}

	base := preview(makeDep("10", int64(2), rolling))
	if base.FromPreview.Digest != wantGolden {
		t.Fatalf("live rollback digest = %q, golden vector = %q", base.FromPreview.Digest, wantGolden)
	}
	if rvChurn := preview(makeDep("99", int64(2), rolling)); rvChurn.FromPreview.Digest != base.FromPreview.Digest {
		t.Fatalf("status-only RV churn changed rollback digest: %s != %s", rvChurn.FromPreview.Digest, base.FromPreview.Digest)
	}
	if stratChanged := preview(makeDep("11", int64(2), recreate)); stratChanged.FromPreview.Digest == base.FromPreview.Digest {
		t.Fatal("changing spec.strategy alone did not change rollback digest")
	}
	if repChanged := preview(makeDep("11", int64(4), rolling)); repChanged.FromPreview.Digest == base.FromPreview.Digest {
		t.Fatal("changing spec.replicas alone did not change rollback digest")
	}
	omittedRep := preview(makeDep("10", nil, rolling))
	explicitOne := preview(makeDep("10", int64(1), rolling))
	if omittedRep.FromPreview.Digest != explicitOne.FromPreview.Digest {
		t.Fatalf("omitted spec.replicas digest %s != explicit 1 digest %s", omittedRep.FromPreview.Digest, explicitOne.FromPreview.Digest)
	}
}
