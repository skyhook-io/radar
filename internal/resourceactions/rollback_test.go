package resourceactions

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/rollouts"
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
	recreateWarnings := buildRollbackWarnings("StatefulSet", k8score.WorkloadUpdateBehavior{Type: "recreate"})
	if len(recreateWarnings) != 1 || recreateWarnings[0].Code != "recreate_strategy" {
		t.Fatalf("StatefulSet Recreate rollback warnings = %+v, want recreate_strategy", recreateWarnings)
	}
	if label := rollbackBehaviorLabel(k8score.WorkloadUpdateBehavior{Type: "recreate"}); !strings.Contains(label, "Recreate") {
		t.Fatalf("rollbackBehaviorLabel(recreate) = %q, want Recreate description", label)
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

func newRollbackCall(resolveGVR GVRResolver, objs ...runtime.Object) (*dynamicfake.FakeDynamicClient, ActionCall) {
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		{Group: "apps", Version: "v1", Resource: "statefulsets"}:          "StatefulSetList",
		{Group: "apps", Version: "v1", Resource: "daemonsets"}:            "DaemonSetList",
		{Group: "apps", Version: "v1", Resource: "controllerrevisions"}:   "ControllerRevisionList",
		{Group: "apps", Version: "v1", Resource: "replicasets"}:           "ReplicaSetList",
		{Group: "argoproj.io", Version: "v1alpha1", Resource: "rollouts"}: "RolloutList",
	}, objs...)
	return client, ActionCall{Client: client, Caller: pkgactions.CallerIdentity{User: "alice"}, ResolveGVR: resolveGVR}
}

func TestControllerRevisionAndRolloutRollbackDigestDetailWarningsAndSafety(t *testing.T) {
	eng := DefaultEngine()

	makeSTS := func(rv string, replicas int64, updateStrategy map[string]any, image string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "StatefulSet",
			"metadata": map[string]any{"namespace": "shop", "name": "db", "uid": "uid-sts-1", "resourceVersion": rv},
			"spec": map[string]any{
				"replicas":       replicas,
				"updateStrategy": updateStrategy,
				"template": map[string]any{
					"metadata": map[string]any{"labels": map[string]any{"app": "db"}},
					"spec": map[string]any{"containers": []any{map[string]any{
						"name": "db", "image": image,
						"env": []any{map[string]any{"name": "DB_PASS", "value": "SUPER_SECRET_LIVE"}},
					}}},
				},
			},
		}}
	}
	makeCR := func(name, uid string, rev int64, image string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "ControllerRevision",
			"metadata": map[string]any{
				"namespace": "shop", "name": name, "uid": uid,
				"ownerReferences": []any{map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet", "name": "db", "uid": "uid-sts-1", "controller": true}},
			},
			"revision": rev,
			"data": map[string]any{"spec": map[string]any{"template": map[string]any{
				"$patch":   "replace",
				"metadata": map[string]any{"labels": map[string]any{"app": "db"}},
				"spec": map[string]any{"containers": []any{map[string]any{
					"name": "db", "image": image,
					"env": []any{map[string]any{"name": "DB_PASS", "value": "SUPER_SECRET_TARGET"}},
				}}},
			}}},
		}}
	}

	t.Run("StatefulSet digest binds strategy/replicas/template, ignores RV churn, redacts secrets, and fails closed on confirm mismatch", func(t *testing.T) {
		def, _ := eng.Lookup(pkgactions.ActionStatefulSetRollback)
		previewSTS := func(sts, cr *unstructured.Unstructured) *pkgactions.PreviewResponse {
			t.Helper()
			_, call := newRollbackCall(nil, sts, cr)
			resp, err := eng.Preview(context.Background(), def, call, pkgactions.PreviewRequest{Target: pkgactions.TargetRef{Namespace: "shop", Name: "db"}, Parameters: json.RawMessage(`{"revision":1}`)})
			if err != nil {
				t.Fatalf("Preview: %+v", err)
			}
			return resp
		}

		part1 := map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"partition": int64(1)}}
		part2 := map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"partition": int64(2)}}
		onDel := map[string]any{"type": "OnDelete"}
		cr1 := makeCR("db-rev1", "uid-cr-1", 1, "postgres:16")

		base := previewSTS(makeSTS("10", 3, part1, "postgres:17"), cr1)
		if rvChurn := previewSTS(makeSTS("99", 3, part1, "postgres:17"), cr1); rvChurn.FromPreview.Digest != base.FromPreview.Digest {
			t.Fatalf("RV churn changed StatefulSet rollback digest")
		}
		if p2 := previewSTS(makeSTS("11", 3, part2, "postgres:17"), cr1); p2.FromPreview.Digest == base.FromPreview.Digest {
			t.Fatal("partition change did not change StatefulSet rollback digest")
		}
		if od := previewSTS(makeSTS("11", 3, onDel, "postgres:17"), cr1); od.FromPreview.Digest == base.FromPreview.Digest {
			t.Fatal("OnDelete strategy change did not change StatefulSet rollback digest")
		}
		if rep := previewSTS(makeSTS("11", 5, part1, "postgres:17"), cr1); rep.FromPreview.Digest == base.FromPreview.Digest {
			t.Fatal("replicas change did not change StatefulSet rollback digest")
		}
		if crMoved := previewSTS(makeSTS("10", 3, part1, "postgres:17"), makeCR("db-rev1", "uid-cr-other", 1, "postgres:16")); crMoved.FromPreview.Digest == base.FromPreview.Digest {
			t.Fatal("ControllerRevision UID change did not change StatefulSet rollback digest")
		}

		rawPreview, _ := json.Marshal(base)
		for _, secret := range []string{"SUPER_SECRET_LIVE", "SUPER_SECRET_TARGET", "DB_PASS"} {
			if strings.Contains(string(rawPreview), secret) {
				t.Fatalf("preview leaked secret %q: %s", secret, rawPreview)
			}
		}
		if len(base.Warnings) != 1 || base.Warnings[0].Code != "partitioned_rollout" {
			t.Fatalf("warnings = %+v, want [partitioned_rollout]", base.Warnings)
		}
		ordinals := makeSTS("10", 3, part1, "postgres:17")
		_ = unstructured.SetNestedField(ordinals.Object, int64(5), "spec", "ordinals", "start")
		const reach = "only pods numbered 6 and up are updated, counting from ordinals.start 5"
		if p := previewSTS(ordinals, cr1); len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0].Message, reach) || !strings.Contains(p.Summary, reach) {
			t.Fatalf("summary = %q, warnings = %+v, want %q in both", p.Summary, p.Warnings, reach)
		} else if p.FromPreview.Digest == base.FromPreview.Digest {
			t.Fatal("ordinals.start decides which pods a partition updates, but did not change the digest")
		}
		if !strings.Contains(base.Summary, "Store pod template") {
			t.Fatalf("summary = %q, want stored-template wording", base.Summary)
		}

		// Confirmation mismatch must fail closed with 503 dispatch_unknown and zero secret leakage.
		mutatedClient, mutatedCall := newRollbackCall(nil, makeSTS("10", 3, part1, "postgres:17"), cr1)
		mutatedClient.PrependReactor("patch", "statefulsets", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, makeSTS("11", 3, part1, "postgres:mutated"), nil
		})
		_, _, _, execErr := eng.Execute(context.Background(), def, mutatedCall, pkgactions.ExecuteRequest{
			ExecutionID: "exec-sts-mismatch",
			Target:      pkgactions.TargetRef{Namespace: "shop", Name: "db"},
			Parameters:  json.RawMessage(`{"revision":1}`),
			FromPreview: &base.FromPreview,
		})
		if execErr == nil || execErr.Status != http.StatusServiceUnavailable || execErr.Code != pkgactions.ErrCodeDispatchUnknown {
			t.Fatalf("confirmation mismatch err = %+v, want 503 dispatch_unknown", execErr)
		}
		for _, secret := range []string{"SUPER_SECRET_LIVE", "SUPER_SECRET_TARGET", "postgres:mutated"} {
			if strings.Contains(execErr.Message, secret) {
				t.Fatalf("dispatch_unknown message leaked %q: %s", secret, execErr.Message)
			}
		}
	})

	t.Run("Rollout digest, warnings, defaulted current noop, unsafe historical refusals, and workloadRef guidance", func(t *testing.T) {
		def, _ := eng.Lookup(pkgactions.ActionRolloutRollback)
		makeRO := func(rv string, gen int64, paused bool, strategy map[string]any, image string, status map[string]any, workloadRef map[string]any) *unstructured.Unstructured {
			meta := map[string]any{"namespace": "shop", "name": "canary", "uid": "uid-ro-1", "resourceVersion": rv}
			if gen > 0 {
				meta["generation"] = gen
			}
			spec := map[string]any{
				"replicas": int64(2),
				"paused":   paused,
				"strategy": strategy,
			}
			if workloadRef != nil {
				spec["workloadRef"] = workloadRef
			} else {
				spec["template"] = map[string]any{
					"metadata": map[string]any{"labels": map[string]any{"app": "web"}},
					"spec": map[string]any{"containers": []any{map[string]any{
						"name": "app", "image": image,
						"env": []any{map[string]any{"name": "API_TOKEN", "value": "SECRET_RO_TOKEN"}},
					}}},
				}
			}
			obj := map[string]any{
				"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
				"metadata": meta,
				"spec":     spec,
			}
			if status != nil {
				obj["status"] = status
			}
			return &unstructured.Unstructured{Object: obj}
		}
		makeRS := func(name, uid, rev, podHash, image string, mutate func(map[string]any)) *unstructured.Unstructured {
			obj := map[string]any{
				"apiVersion": "apps/v1", "kind": "ReplicaSet",
				"metadata": map[string]any{
					"namespace": "shop", "name": name, "uid": uid,
					"labels":          map[string]any{"app": "web", rollouts.PodTemplateHashLabel: podHash},
					"annotations":     map[string]any{rollouts.RevisionAnnotation: rev},
					"ownerReferences": []any{map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout", "name": "canary", "uid": "uid-ro-1", "controller": true}},
				},
				"spec": map[string]any{"template": map[string]any{
					"metadata": map[string]any{"labels": map[string]any{"app": "web", rollouts.PodTemplateHashLabel: podHash}},
					"spec": map[string]any{"containers": []any{map[string]any{
						"name": "app", "image": image,
						"env": []any{map[string]any{"name": "API_TOKEN", "value": "SECRET_RO_TOKEN"}},
					}}},
				}},
			}
			if mutate != nil {
				mutate(obj)
			}
			return &unstructured.Unstructured{Object: obj}
		}
		addK8sPodDefaults := func(rs map[string]any) {
			podSpec := rs["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
			podSpec["restartPolicy"] = "Always"
			podSpec["dnsPolicy"] = "ClusterFirst"
			podSpec["schedulerName"] = "default-scheduler"
			podSpec["terminationGracePeriodSeconds"] = int64(30)
			c := podSpec["containers"].([]any)[0].(map[string]any)
			c["imagePullPolicy"] = "IfNotPresent"
			c["terminationMessagePath"] = "/dev/termination-log"
			c["terminationMessagePolicy"] = "File"
		}
		previewRO := func(ro, rs *unstructured.Unstructured) (*pkgactions.PreviewResponse, *Error) {
			_, call := newRollbackCall(testResolveRolloutGVR, ro, rs)
			return eng.Preview(context.Background(), def, call, pkgactions.PreviewRequest{Target: pkgactions.TargetRef{Namespace: "shop", Name: "canary"}, Parameters: json.RawMessage(`{"revision":1}`)})
		}

		canary := map[string]any{"canary": map[string]any{"steps": []any{map[string]any{"setWeight": int64(20)}, map[string]any{"pause": map[string]any{}}}}}
		bgManual := map[string]any{"blueGreen": map[string]any{"autoPromotionEnabled": false}}
		observedV2 := map[string]any{"currentPodHash": "hash-v2", "observedGeneration": "2"}
		rs1 := makeRS("canary-rs-1", "uid-rs-1", "1", "hash-v1", "web:v1", nil)

		assertRolloutBehaviorWire := func(name string, resp *pkgactions.PreviewResponse, wantType string) {
			t.Helper()
			rawDetail, marshalErr := json.Marshal(resp.Detail)
			if marshalErr != nil {
				t.Fatalf("%s marshal detail: %v", name, marshalErr)
			}
			var wire struct {
				Behavior map[string]any `json:"behavior"`
			}
			if unmarshalErr := json.Unmarshal(rawDetail, &wire); unmarshalErr != nil {
				t.Fatalf("%s unmarshal detail: %v", name, unmarshalErr)
			}
			if !reflect.DeepEqual(wire.Behavior, map[string]any{"type": wantType}) {
				t.Fatalf("%s detail.behavior = %#v, want only type=%q (without gated/autoPromote)", name, wire.Behavior, wantType)
			}
		}

		base, err := previewRO(makeRO("10", 2, false, canary, "web:v2", observedV2, nil), rs1)
		if err != nil {
			t.Fatalf("Preview(canary): %+v", err)
		}
		if len(base.Warnings) != 0 {
			t.Fatalf("canary warnings = %+v, want none (no categorical canary_gated)", base.Warnings)
		}
		assertRolloutBehaviorWire("canary", base, "canary")
		if !strings.Contains(base.Summary, "controller handles rollout according to its policy") || !strings.Contains(base.Summary, "stored ReplicaSet defaults") {
			t.Fatalf("canary summary = %q, want policy and stored RS defaults copy", base.Summary)
		}
		rawBase, _ := json.Marshal(base)
		for _, secret := range []string{"API_TOKEN", "SECRET_RO_TOKEN"} {
			if strings.Contains(string(rawBase), secret) {
				t.Fatalf("Rollout preview leaked %q: %s", secret, rawBase)
			}
		}
		if rvChurn, err := previewRO(makeRO("88", 2, false, canary, "web:v2", observedV2, nil), rs1); err != nil || rvChurn.FromPreview.Digest != base.FromPreview.Digest {
			t.Fatalf("RV churn changed Rollout rollback digest: err=%+v", err)
		}
		if hashChanged, err := previewRO(makeRO("10", 2, false, canary, "web:v2", observedV2, nil), makeRS("canary-rs-1", "uid-rs-1", "1", "hash-v1-alt", "web:v1", nil)); err != nil || hashChanged.FromPreview.Digest == base.FromPreview.Digest {
			t.Fatalf("selected RS hash change did not change Rollout rollback digest: err=%+v", err)
		}
		bgResp, err := previewRO(makeRO("10", 2, false, bgManual, "web:v2", observedV2, nil), rs1)
		if err != nil {
			t.Fatalf("Preview(blueGreen): %+v", err)
		}
		if len(bgResp.Warnings) != 0 {
			t.Fatalf("blueGreen warnings = %+v, want none (no categorical bluegreen_manual_promotion)", bgResp.Warnings)
		}
		assertRolloutBehaviorWire("blueGreen", bgResp, "blueGreen")
		if !strings.Contains(bgResp.Summary, "controller handles rollout according to its policy") {
			t.Fatalf("blueGreen summary = %q, want policy copy", bgResp.Summary)
		}
		pausedResp, err := previewRO(makeRO("11", 2, true, bgManual, "web:v2", observedV2, nil), rs1)
		if err != nil {
			t.Fatalf("Preview(paused+blueGreen): %+v", err)
		}
		if pausedResp.FromPreview.Digest == base.FromPreview.Digest {
			t.Fatal("paused/strategy change did not change Rollout rollback digest")
		}
		if len(pausedResp.Warnings) != 1 || pausedResp.Warnings[0].Code != "workload_paused" {
			t.Fatalf("paused+blueGreen warnings = %+v, want [workload_paused]", pausedResp.Warnings)
		}

		// Realistic current observed revision: ReplicaSet carries API-server pod defaults
		// (and even ephemeral metadata) absent from Rollout spec.template -> no-op with zero writes.
		rsCurrentDefaulted := makeRS("canary-rs-1", "uid-rs-1", "1", "hash-v1", "web:v1", func(o map[string]any) {
			addK8sPodDefaults(o)
			o["metadata"].(map[string]any)["annotations"].(map[string]any)[rollouts.EphemeralMetadataAnnotation] = `{"labels":{"role":"stable"}}`
		})
		roCurrent := makeRO("10", 2, false, canary, "web:v1", map[string]any{"currentPodHash": "hash-v1", "observedGeneration": "2"}, nil)
		noopClient, noopCall := newRollbackCall(testResolveRolloutGVR, roCurrent, rsCurrentDefaulted)
		noopResp, err := eng.Preview(context.Background(), def, noopCall, pkgactions.PreviewRequest{
			Target:     pkgactions.TargetRef{Namespace: "shop", Name: "canary"},
			Parameters: json.RawMessage(`{"revision":1}`),
		})
		if err != nil {
			t.Fatalf("Preview(current defaulted noop): %+v", err)
		}
		if len(noopResp.Changes) != 0 || len(noopResp.Warnings) != 0 || !strings.Contains(noopResp.Summary, "already uses the pod template") {
			t.Fatalf("unexpected current defaulted noop preview: summary=%q changes=%v warnings=%v", noopResp.Summary, noopResp.Changes, noopResp.Warnings)
		}
		noopExec, status, _, execErr := eng.Execute(context.Background(), def, noopCall, pkgactions.ExecuteRequest{
			ExecutionID: "exec-ro-defaulted-noop",
			Target:      pkgactions.TargetRef{Namespace: "shop", Name: "canary"},
			Parameters:  json.RawMessage(`{"revision":1}`),
			FromPreview: &noopResp.FromPreview,
		})
		if execErr != nil || status != http.StatusOK || noopExec == nil || noopExec.Outcome != pkgactions.OutcomeNoop || len(noopExec.Effects) != 0 {
			t.Fatalf("Execute(current defaulted noop) = (%+v, %d, %+v), want 200 noop with empty effects", noopExec, status, execErr)
		}
		for _, act := range noopClient.Actions() {
			if act.GetVerb() == "patch" {
				t.Fatalf("current observed defaulted Rollout revision unexpectedly wrote patch: %+v", act)
			}
		}

		// Same reported currentPodHash while controller has not observed latest generation -> 503 temporarily_unavailable retry:later.
		roUnobserved := makeRO("11", 3, false, canary, "web:v1", map[string]any{"currentPodHash": "hash-v1", "observedGeneration": "2"}, nil)
		_, unobsErr := previewRO(roUnobserved, rsCurrentDefaulted)
		if unobsErr == nil || unobsErr.Status != http.StatusServiceUnavailable || unobsErr.Code != pkgactions.ErrCodeTemporarilyUnavailable || unobsErr.Retry != pkgactions.RetryLater || unobsErr.Dispatch != pkgactions.DispatchNotDispatched {
			t.Fatalf("unobserved current revision err = %+v, want 503 temporarily_unavailable retry=later", unobsErr)
		}

		// Historical revisions with controller-injected ephemeral metadata, controller-owned
		// podAntiAffinity, or unreadable affinity structure are refused with 422 action_not_applicable.
		setPodAntiAffinity := func(o map[string]any, podAntiAffinity any) {
			o["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["affinity"] = map[string]any{"podAntiAffinity": podAntiAffinity}
		}
		antiAffinityTerm := func(selector map[string]any) map[string]any {
			return map[string]any{"topologyKey": "kubernetes.io/hostname", "labelSelector": selector}
		}
		roHist := makeRO("10", 2, false, canary, "web:v2", observedV2, nil)
		for _, tc := range []struct {
			name   string
			mutate func(map[string]any)
		}{
			{
				name: "ephemeral_metadata_marker",
				mutate: func(o map[string]any) {
					o["metadata"].(map[string]any)["annotations"].(map[string]any)[rollouts.EphemeralMetadataAnnotation] = `{"labels":{"role":"canary","secret":"DO_NOT_LEAK_MARKER"}}`
				},
			},
			{
				name: "required_controller_anti_affinity",
				mutate: func(o map[string]any) {
					setPodAntiAffinity(o, map[string]any{
						"requiredDuringSchedulingIgnoredDuringExecution": []any{antiAffinityTerm(map[string]any{
							"matchExpressions": []any{map[string]any{
								"key": rollouts.PodTemplateHashLabel, "operator": "In", "values": []any{"hash-v1"},
							}},
						})},
					})
				},
			},
			{
				name: "preferred_controller_anti_affinity",
				mutate: func(o map[string]any) {
					setPodAntiAffinity(o, map[string]any{
						"preferredDuringSchedulingIgnoredDuringExecution": []any{map[string]any{
							"weight": int64(100),
							"podAffinityTerm": antiAffinityTerm(map[string]any{
								"matchLabels": map[string]any{rollouts.PodTemplateHashLabel: "hash-v1"},
							}),
						}},
					})
				},
			},
			{
				name: "malformed_pod_anti_affinity_fails_closed",
				mutate: func(o map[string]any) {
					setPodAntiAffinity(o, "unexpected-shape")
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rs := makeRS("canary-rs-1", "uid-rs-1", "1", "hash-v1", "web:v1", tc.mutate)
				_, unsafeErr := previewRO(roHist, rs)
				if unsafeErr == nil || unsafeErr.Status != http.StatusUnprocessableEntity || unsafeErr.Code != pkgactions.ErrCodeActionNotApplicable {
					t.Fatalf("%s err = %+v, want 422 action_not_applicable", tc.name, unsafeErr)
				}
				if strings.Contains(unsafeErr.Message, "DO_NOT_LEAK_MARKER") {
					t.Fatalf("%s error leaked annotation value: %s", tc.name, unsafeErr.Message)
				}
			})
		}

		// User-owned podAntiAffinity (no rollouts-pod-template-hash) remains eligible for rollback.
		rsUserFields := makeRS("canary-rs-1", "uid-rs-1", "1", "hash-v1", "web:v1", func(o map[string]any) {
			o["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["xUserCustomField"] = "keep-me"
			setPodAntiAffinity(o, map[string]any{
				"requiredDuringSchedulingIgnoredDuringExecution": []any{antiAffinityTerm(map[string]any{
					"matchLabels": map[string]any{"app": "web"},
				})},
			})
		})
		if _, err := previewRO(roHist, rsUserFields); err != nil {
			t.Fatalf("Preview(user-owned pod anti-affinity): %+v", err)
		}

		// Supported workloadRef names legacy HTTP API and MCP tool; unsupported workloadRef does not misdirect.
		_, supRefErr := previewRO(makeRO("10", 2, false, canary, "", nil, map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "checkout"}), rs1)
		if supRefErr == nil || supRefErr.Status != http.StatusUnprocessableEntity || supRefErr.Code != pkgactions.ErrCodeActionNotApplicable {
			t.Fatalf("supported workloadRef err = %+v, want 422 action_not_applicable", supRefErr)
		}
		if !strings.Contains(supRefErr.Message, "POST /api/workloads/rollouts/{namespace}/{name}/rollback") || !strings.Contains(supRefErr.Message, "manage_workload") {
			t.Fatalf("supported workloadRef message %q missing legacy API/tool alternative", supRefErr.Message)
		}
		_, unsupRefErr := previewRO(makeRO("10", 2, false, canary, "", nil, map[string]any{"kind": "StatefulSet", "name": "unsupported"}), rs1)
		if unsupRefErr == nil || unsupRefErr.Status != http.StatusUnprocessableEntity || unsupRefErr.Code != pkgactions.ErrCodeActionNotApplicable {
			t.Fatalf("unsupported workloadRef err = %+v, want 422 action_not_applicable", unsupRefErr)
		}
		if strings.Contains(unsupRefErr.Message, "/api/workloads/rollouts/") {
			t.Fatalf("unsupported workloadRef message %q should not direct to legacy Rollout rollback route", unsupRefErr.Message)
		}
	})
}

func TestRollbackStrictSelectionErrorMapping(t *testing.T) {
	eng := DefaultEngine()
	podTpl := func(img string) map[string]any {
		return map[string]any{
			"metadata": map[string]any{"labels": map[string]any{"app": "svc"}},
			"spec":     map[string]any{"containers": []any{map[string]any{"name": "app", "image": img}}},
		}
	}
	makeCR := func(name, uid, ownerKind, ownerName, ownerUID string, controller bool) *unstructured.Unstructured {
		tpl := podTpl("svc:v1")
		tpl["$patch"] = "replace"
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "ControllerRevision",
			"metadata": map[string]any{
				"namespace": "shop", "name": name, "uid": uid,
				"ownerReferences": []any{map[string]any{"apiVersion": "apps/v1", "kind": ownerKind, "name": ownerName, "uid": ownerUID, "controller": controller}},
			},
			"revision": int64(1),
			"data":     map[string]any{"spec": map[string]any{"template": tpl}},
		}}
	}
	makeRS := func(name, uid string, controller bool) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "ReplicaSet",
			"metadata": map[string]any{
				"namespace": "shop", "name": name, "uid": uid,
				"labels":          map[string]any{"app": "svc", rollouts.PodTemplateHashLabel: "hash-v1"},
				"annotations":     map[string]any{rollouts.RevisionAnnotation: "1"},
				"ownerReferences": []any{map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout", "name": "canary", "uid": "uid-ro-1", "controller": controller}},
			},
			"spec": map[string]any{"template": podTpl("svc:v1")},
		}}
	}

	sts := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "StatefulSet",
		"metadata": map[string]any{"namespace": "shop", "name": "db", "uid": "uid-sts-1", "resourceVersion": "10"},
		"spec":     map[string]any{"replicas": int64(1), "template": podTpl("svc:v2")},
	}}
	ro := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
		"metadata": map[string]any{"namespace": "shop", "name": "canary", "uid": "uid-ro-1", "resourceVersion": "10"},
		"spec":     map[string]any{"replicas": int64(1), "template": podTpl("svc:v2")},
	}}

	wrongRolloutGroup := makeRS("canary-wrong-owner", "rs-wrong-owner", true)
	controller := wrongRolloutGroup.GetOwnerReferences()
	controller[0].APIVersion = "example.com/v1"
	wrongRolloutGroup.SetOwnerReferences(controller)

	cases := []struct {
		name         string
		actionID     ActionID
		targetName   string
		resolveGVR   GVRResolver
		objs         []runtime.Object
		wantStatus   int
		wantCode     pkgactions.ErrorCode
		wantContains string
	}{
		{
			name:         "statefulset_non_controller_returns_404",
			actionID:     pkgactions.ActionStatefulSetRollback,
			targetName:   "db",
			objs:         []runtime.Object{sts, makeCR("db-1", "cr-1", "StatefulSet", "db", "uid-sts-1", false)},
			wantStatus:   http.StatusNotFound,
			wantCode:     pkgactions.ErrCodeTargetNotFound,
			wantContains: "controller-owned",
		},
		{
			name:       "statefulset_ambiguous_returns_422",
			actionID:   pkgactions.ActionStatefulSetRollback,
			targetName: "db",
			objs: []runtime.Object{
				sts,
				makeCR("db-1a", "cr-1a", "StatefulSet", "db", "uid-sts-1", true),
				makeCR("db-1b", "cr-1b", "StatefulSet", "db", "uid-sts-1", true),
			},
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   pkgactions.ErrCodeActionNotApplicable,
		},
		{
			name:         "rollout_wrong_owner_group_returns_404",
			actionID:     pkgactions.ActionRolloutRollback,
			targetName:   "canary",
			resolveGVR:   testResolveRolloutGVR,
			objs:         []runtime.Object{ro, wrongRolloutGroup},
			wantStatus:   http.StatusNotFound,
			wantCode:     pkgactions.ErrCodeTargetNotFound,
			wantContains: "controller-owned",
		},
		{
			name:       "rollout_ambiguous_returns_422",
			actionID:   pkgactions.ActionRolloutRollback,
			targetName: "canary",
			resolveGVR: testResolveRolloutGVR,
			objs: []runtime.Object{
				ro,
				makeRS("canary-1a", "rs-1a", true),
				makeRS("canary-1b", "rs-1b", true),
			},
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   pkgactions.ErrCodeActionNotApplicable,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			def, ok := eng.Lookup(tc.actionID)
			if !ok {
				t.Fatalf("missing action %s", tc.actionID)
			}
			_, call := newRollbackCall(tc.resolveGVR, tc.objs...)
			_, actErr := eng.Preview(context.Background(), def, call, pkgactions.PreviewRequest{
				Target:     pkgactions.TargetRef{Namespace: "shop", Name: tc.targetName},
				Parameters: json.RawMessage(`{"revision":1}`),
			})
			if actErr == nil || actErr.Status != tc.wantStatus || actErr.Code != tc.wantCode || actErr.Retry != pkgactions.RetryNone || actErr.Dispatch != pkgactions.DispatchNotDispatched {
				t.Fatalf("Preview err = %+v, want status=%d code=%s retry=none dispatch=not_dispatched", actErr, tc.wantStatus, tc.wantCode)
			}
			if tc.wantContains != "" && !strings.Contains(actErr.Message, tc.wantContains) {
				t.Fatalf("Preview err message = %q, want substring %q", actErr.Message, tc.wantContains)
			}
		})
	}
}
