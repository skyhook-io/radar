package resourceactions

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/strategicpatch"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func setImagesWorkload(kind, ns, name, uid, rv string, spec map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       kind,
		"metadata": map[string]any{
			"namespace":       ns,
			"name":            name,
			"uid":             uid,
			"resourceVersion": rv,
			"generation":      int64(1),
		},
		"spec": spec,
	}}
}

func TestSetImagesPreviewBehaviorWarningsAndDigestInvariants(t *testing.T) {
	eng := NewDefaultEngine()
	depDef, ok := eng.Lookup(pkgactions.ActionDeploymentSetImages)
	if !ok {
		t.Fatal("missing apps/Deployment/set-images")
	}
	stsDef, ok := eng.Lookup(pkgactions.ActionStatefulSetSetImages)
	if !ok {
		t.Fatal("missing apps/StatefulSet/set-images")
	}
	dsDef, ok := eng.Lookup(pkgactions.ActionDaemonSetSetImages)
	if !ok {
		t.Fatal("missing apps/DaemonSet/set-images")
	}

	preview := func(def ActionDefinition, obj *unstructured.Unstructured, params string) *pkgactions.PreviewResponse {
		t.Helper()
		resp, err := eng.Preview(context.Background(), def, ActionCall{
			Client: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), obj),
			Caller: pkgactions.CallerIdentity{User: "alice", Groups: []string{"devs"}},
		}, pkgactions.PreviewRequest{
			Target:     pkgactions.TargetRef{Namespace: obj.GetNamespace(), Name: obj.GetName()},
			Parameters: json.RawMessage(params),
		})
		if err != nil {
			t.Fatalf("Preview(%s) failed: %+v", def.ID, err)
		}
		return resp
	}

	baseSpec := func(containers []any, initContainers []any, extra map[string]any) map[string]any {
		podSpec := map[string]any{"containers": containers}
		if initContainers != nil {
			podSpec["initContainers"] = initContainers
		}
		spec := map[string]any{
			"template": map[string]any{"spec": podSpec},
		}
		for k, v := range extra {
			spec[k] = v
		}
		return spec
	}

	rolling := map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxSurge": "25%", "maxUnavailable": "25%"}}
	recreate := map[string]any{"type": "Recreate"}
	dep := setImagesWorkload("Deployment", "shop", "checkout", "uid-deploy-1", "10", baseSpec(
		[]any{
			map[string]any{"name": "app", "image": "repo/app:v1"},
			map[string]any{"name": "sidecar", "image": "repo/sidecar:v1"},
		},
		[]any{map[string]any{"name": "migrate", "image": "repo/migrate:v1"}},
		map[string]any{"replicas": int64(2), "strategy": rolling},
	))

	paramsA := `{"updates":[{"type":"initContainer","name":"migrate","image":"repo/migrate:v2"},{"type":"container","name":"app","image":"repo/app:v2"}]}`
	paramsB := `{"updates":[{"type":"container","name":"app","image":"repo/app:v2"},{"type":"initContainer","name":"migrate","image":"repo/migrate:v2"}]}`

	p1 := preview(depDef, dep, paramsA)
	p2 := preview(depDef, dep, paramsB)
	if p1.FromPreview.Digest != p2.FromPreview.Digest {
		t.Fatalf("parameter reorder changed digest: %s != %s", p1.FromPreview.Digest, p2.FromPreview.Digest)
	}
	if len(p1.Warnings) != 0 {
		t.Fatalf("rolling deployment warnings = %+v, want none", p1.Warnings)
	}
	if len(p1.Changes) != 1 || len(p1.Changes[0].Deltas) != 2 {
		t.Fatalf("changes = %+v, want 1 change with 2 deltas", p1.Changes)
	}
	if p1.Changes[0].Deltas[0] != (pkgactions.Delta{Path: "/spec/template/spec/containers/0/image", Before: "repo/app:v1", After: "repo/app:v2"}) {
		t.Fatalf("delta[0] = %+v", p1.Changes[0].Deltas[0])
	}
	if p1.Changes[0].Deltas[1] != (pkgactions.Delta{Path: "/spec/template/spec/initContainers/0/image", Before: "repo/migrate:v1", After: "repo/migrate:v2"}) {
		t.Fatalf("delta[1] = %+v", p1.Changes[0].Deltas[1])
	}

	// Status-only RV churn keeps identical digest.
	depRV := dep.DeepCopy()
	depRV.SetResourceVersion("99")
	if pRV := preview(depDef, depRV, paramsA); pRV.FromPreview.Digest != p1.FromPreview.Digest {
		t.Fatalf("RV-only churn changed digest: %s != %s", pRV.FromPreview.Digest, p1.FromPreview.Digest)
	}

	// Material drifts MUST change digest (requiring reapproval):
	// 1. Live container reorder
	reordered := setImagesWorkload("Deployment", "shop", "checkout", "uid-deploy-1", "11", baseSpec(
		[]any{
			map[string]any{"name": "sidecar", "image": "repo/sidecar:v1"},
			map[string]any{"name": "app", "image": "repo/app:v1"},
		},
		[]any{map[string]any{"name": "migrate", "image": "repo/migrate:v1"}},
		map[string]any{"replicas": int64(2), "strategy": rolling},
	))
	if pReordered := preview(depDef, reordered, paramsA); pReordered.FromPreview.Digest == p1.FromPreview.Digest {
		t.Fatal("live container reorder did not change digest")
	}

	// 2. Unrelated pod template field drift
	envDrifted := dep.DeepCopy()
	_ = unstructured.SetNestedField(envDrifted.Object, "sa-v2", "spec", "template", "spec", "serviceAccountName")
	if pEnv := preview(depDef, envDrifted, paramsA); pEnv.FromPreview.Digest == p1.FromPreview.Digest {
		t.Fatal("pod template drift did not change digest")
	}

	// 3. Deployment strategy, paused, replicas, UID
	depRecreate := dep.DeepCopy()
	_ = unstructured.SetNestedMap(depRecreate.Object, recreate, "spec", "strategy")
	pRecreate := preview(depDef, depRecreate, paramsA)
	if pRecreate.FromPreview.Digest == p1.FromPreview.Digest {
		t.Fatal("strategy change did not change digest")
	}
	if len(pRecreate.Warnings) != 1 || pRecreate.Warnings[0].Code != "recreate_strategy" {
		t.Fatalf("recreate warnings = %+v, want recreate_strategy", pRecreate.Warnings)
	}

	depPaused := dep.DeepCopy()
	_ = unstructured.SetNestedField(depPaused.Object, true, "spec", "paused")
	pPaused := preview(depDef, depPaused, paramsA)
	if pPaused.FromPreview.Digest == p1.FromPreview.Digest {
		t.Fatal("paused change did not change digest")
	}
	if len(pPaused.Warnings) != 1 || pPaused.Warnings[0].Code != "workload_paused" {
		t.Fatalf("paused warnings = %+v, want workload_paused", pPaused.Warnings)
	}

	depReplicas := dep.DeepCopy()
	_ = unstructured.SetNestedField(depReplicas.Object, int64(5), "spec", "replicas")
	if pRep := preview(depDef, depReplicas, paramsA); pRep.FromPreview.Digest == p1.FromPreview.Digest {
		t.Fatal("replicas change did not change digest")
	}

	depUID := dep.DeepCopy()
	depUID.SetUID("uid-deploy-2")
	if pUID := preview(depDef, depUID, paramsA); pUID.FromPreview.Digest == p1.FromPreview.Digest {
		t.Fatal("UID change did not change digest")
	}

	// Normalized defaults: omitted replicas == 1, omitted paused == false.
	depOmitted := setImagesWorkload("Deployment", "shop", "checkout", "uid-deploy-1", "10", baseSpec(
		[]any{map[string]any{"name": "app", "image": "repo/app:v1"}}, nil, map[string]any{"strategy": rolling},
	))
	depExplicit := setImagesWorkload("Deployment", "shop", "checkout", "uid-deploy-1", "10", baseSpec(
		[]any{map[string]any{"name": "app", "image": "repo/app:v1"}}, nil, map[string]any{"replicas": int64(1), "paused": false, "strategy": rolling},
	))
	if preview(depDef, depOmitted, `{"updates":[{"type":"container","name":"app","image":"repo/app:v2"}]}`).FromPreview.Digest !=
		preview(depDef, depExplicit, `{"updates":[{"type":"container","name":"app","image":"repo/app:v2"}]}`).FromPreview.Digest {
		t.Fatal("omitted replicas/paused did not normalize to 1/false")
	}

	// StatefulSet partitioned + OnDelete warnings and strategy binding.
	stsPartition := setImagesWorkload("StatefulSet", "shop", "db", "uid-sts-1", "20", baseSpec(
		[]any{map[string]any{"name": "db", "image": "postgres:16"}}, nil,
		map[string]any{
			"replicas":       int64(3),
			"updateStrategy": map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"partition": int64(2)}},
		},
	))
	pStsPart := preview(stsDef, stsPartition, `{"updates":[{"type":"container","name":"db","image":"postgres:17"}]}`)
	if len(pStsPart.Warnings) != 1 || pStsPart.Warnings[0].Code != "partitioned_rollout" {
		t.Fatalf("partitioned StatefulSet warnings = %+v, want partitioned_rollout", pStsPart.Warnings)
	}
	stsOrdinals := stsPartition.DeepCopy()
	_ = unstructured.SetNestedField(stsOrdinals.Object, int64(5), "spec", "ordinals", "start")
	const reach = "only pods numbered 7 and up are updated, counting from ordinals.start 5"
	if p := preview(stsDef, stsOrdinals, `{"updates":[{"type":"container","name":"db","image":"postgres:17"}]}`); len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0].Message, reach) || !strings.Contains(p.Summary, reach) {
		t.Fatalf("summary = %q, warnings = %+v, want %q in both", p.Summary, p.Warnings, reach)
	} else if p.FromPreview.Digest == pStsPart.FromPreview.Digest {
		t.Fatal("ordinals.start decides which pods a partition updates, but did not change the digest")
	} else if detail, err := json.Marshal(p.Detail); err != nil || !strings.Contains(string(detail), `"firstUpdatedOrdinal":7`) {
		t.Fatalf("detail = %s, error = %v", detail, err)
	}
	_ = unstructured.SetNestedField(stsOrdinals.Object, int64(0), "spec", "ordinals", "start")
	if p := preview(stsDef, stsOrdinals, `{"updates":[{"type":"container","name":"db","image":"postgres:17"}]}`); p.FromPreview.Digest != pStsPart.FromPreview.Digest {
		t.Fatal("ordinals.start 0 is the default, but changed the digest")
	}
	stsOnDelete := stsPartition.DeepCopy()
	_ = unstructured.SetNestedMap(stsOnDelete.Object, map[string]any{"type": "OnDelete"}, "spec", "updateStrategy")
	pStsOD := preview(stsDef, stsOnDelete, `{"updates":[{"type":"container","name":"db","image":"postgres:17"}]}`)
	if len(pStsOD.Warnings) != 1 || pStsOD.Warnings[0].Code != "on_delete_strategy" {
		t.Fatalf("OnDelete StatefulSet warnings = %+v, want on_delete_strategy", pStsOD.Warnings)
	}
	if pStsOD.FromPreview.Digest == pStsPart.FromPreview.Digest {
		t.Fatal("StatefulSet updateStrategy change did not change digest")
	}

	// DaemonSet OnDelete warning and updateStrategy binding.
	dsRolling := setImagesWorkload("DaemonSet", "ops", "agent", "uid-ds-1", "30", baseSpec(
		[]any{map[string]any{"name": "agent", "image": "agent:v1"}}, nil,
		map[string]any{"updateStrategy": map[string]any{"type": "RollingUpdate"}},
	))
	dsOnDelete := dsRolling.DeepCopy()
	_ = unstructured.SetNestedMap(dsOnDelete.Object, map[string]any{"type": "OnDelete"}, "spec", "updateStrategy")
	pDsRoll := preview(dsDef, dsRolling, `{"updates":[{"type":"container","name":"agent","image":"agent:v2"}]}`)
	pDsOD := preview(dsDef, dsOnDelete, `{"updates":[{"type":"container","name":"agent","image":"agent:v2"}]}`)
	if len(pDsRoll.Warnings) != 0 || len(pDsOD.Warnings) != 1 || pDsOD.Warnings[0].Code != "on_delete_strategy" {
		t.Fatalf("DaemonSet warnings rolling=%+v onDelete=%+v", pDsRoll.Warnings, pDsOD.Warnings)
	}
	if pDsRoll.FromPreview.Digest == pDsOD.FromPreview.Digest {
		t.Fatal("DaemonSet updateStrategy change did not change digest")
	}

	// Verify golden vector parity when present in digest_vectors.json.
	raw, err := os.ReadFile(filepath.Join("..", "..", "pkg", "resourceactions", "testdata", "digest_vectors.json"))
	if err != nil {
		t.Fatalf("read digest_vectors.json: %v", err)
	}
	var vecFile digestVectorFile
	if err := json.Unmarshal(raw, &vecFile); err != nil {
		t.Fatalf("unmarshal digest_vectors.json: %v", err)
	}
	for _, v := range vecFile.Vectors {
		if v.Name == "deployment_set_images" {
			if p1.FromPreview.Digest != v.Digest {
				t.Fatalf("live set-images digest = %q, golden vector = %q", p1.FromPreview.Digest, v.Digest)
			}
		}
	}
}

func TestSetImagesApplicabilityNoopPartialNoopAndStoredRewrite(t *testing.T) {
	eng := NewDefaultEngine()
	def, _ := eng.Lookup(pkgactions.ActionDeploymentSetImages)

	dep := setImagesWorkload("Deployment", "shop", "web", "uid-dep-1", "10", map[string]any{
		"replicas": int64(2),
		"template": map[string]any{
			"spec": map[string]any{
				"containers": []any{
					map[string]any{"name": "app", "image": "repo/app:v1"},
					map[string]any{"name": "sidecar", "image": "repo/sidecar:v1"},
				},
			},
		},
	})

	// 1. Missing container / wrong type -> 422 action_not_applicable.
	for _, params := range []string{
		`{"updates":[{"type":"container","name":"missing","image":"x:1"}]}`,
		`{"updates":[{"type":"initContainer","name":"app","image":"repo/app:v2"}]}`,
	} {
		_, err := eng.Preview(context.Background(), def, ActionCall{
			Client: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), dep.DeepCopy()),
			Caller: pkgactions.CallerIdentity{User: "alice"},
		}, pkgactions.PreviewRequest{
			Target:     pkgactions.TargetRef{Namespace: "shop", Name: "web"},
			Parameters: json.RawMessage(params),
		})
		if err == nil || err.Status != http.StatusUnprocessableEntity || err.Code != pkgactions.ErrCodeActionNotApplicable {
			t.Fatalf("params %s err = %+v, want 422 action_not_applicable", params, err)
		}
	}

	// 2. Terminating workload -> 422 action_not_applicable.
	term := dep.DeepCopy()
	now := metav1.Now()
	term.SetDeletionTimestamp(&now)
	if _, err := eng.Preview(context.Background(), def, ActionCall{
		Client: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), term),
		Caller: pkgactions.CallerIdentity{User: "alice"},
	}, pkgactions.PreviewRequest{
		Target:     pkgactions.TargetRef{Namespace: "shop", Name: "web"},
		Parameters: json.RawMessage(`{"updates":[{"type":"container","name":"app","image":"repo/app:v2"}]}`),
	}); err == nil || err.Status != http.StatusUnprocessableEntity || err.Code != pkgactions.ErrCodeActionNotApplicable {
		t.Fatalf("terminating err = %+v, want 422 action_not_applicable", err)
	}

	// 3. Full no-op -> 200 noop with empty effects and zero PATCH calls.
	noopClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), dep.DeepCopy())
	noopParams := json.RawMessage(`{"updates":[{"type":"container","name":"app","image":"repo/app:v1"}]}`)
	noopPrev, prevErr := eng.Preview(context.Background(), def, ActionCall{
		Client: noopClient,
		Caller: pkgactions.CallerIdentity{User: "alice"},
	}, pkgactions.PreviewRequest{
		Target:     pkgactions.TargetRef{Namespace: "shop", Name: "web"},
		Parameters: noopParams,
	})
	if prevErr != nil {
		t.Fatalf("noop preview: %+v", prevErr)
	}
	if len(noopPrev.Changes) != 0 {
		t.Fatalf("noop preview changes = %+v, want empty", noopPrev.Changes)
	}
	noopResp, status, auditOutcome, execErr := eng.Execute(context.Background(), def, ActionCall{
		Client: noopClient,
		Caller: pkgactions.CallerIdentity{User: "alice"},
	}, pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
		Parameters:  noopParams,
		ExecutionID: "exec-noop-1",
		FromPreview: &noopPrev.FromPreview,
	})
	if execErr != nil || status != http.StatusOK || auditOutcome != "noop" || noopResp.Outcome != pkgactions.OutcomeNoop || len(noopResp.Effects) != 0 {
		t.Fatalf("noop execute = (%+v, %d, %q, %+v)", noopResp, status, auditOutcome, execErr)
	}
	for _, a := range noopClient.Actions() {
		if _, ok := a.(clienttesting.PatchAction); ok {
			t.Fatalf("noop execute unexpectedly issued PATCH: %v", a)
		}
	}

	// 4. Partial no-op: only changed container ("app") is sent in SMP; both requested containers are confirmed.
	partialParams := json.RawMessage(`{"updates":[{"type":"container","name":"app","image":"repo/app:v2"},{"type":"container","name":"sidecar","image":"repo/sidecar:v1"}]}`)
	var capturedPatch []byte
	var capturedType types.PatchType
	partialClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), dep.DeepCopy())
	partialClient.PrependReactor("patch", "deployments", func(action clienttesting.Action) (bool, runtime.Object, error) {
		pa := action.(clienttesting.PatchAction)
		capturedPatch = pa.GetPatch()
		capturedType = pa.GetPatchType()
		updated := dep.DeepCopy()
		updated.SetResourceVersion("11")
		_ = unstructured.SetNestedSlice(updated.Object, []any{
			map[string]any{"name": "app", "image": "repo/app:v2"},
			map[string]any{"name": "sidecar", "image": "repo/sidecar:v1"},
		}, "spec", "template", "spec", "containers")
		return true, updated, nil
	})
	partialPrev, prevErr := eng.Preview(context.Background(), def, ActionCall{
		Client: partialClient,
		Caller: pkgactions.CallerIdentity{User: "alice"},
	}, pkgactions.PreviewRequest{
		Target:     pkgactions.TargetRef{Namespace: "shop", Name: "web"},
		Parameters: partialParams,
	})
	if prevErr != nil {
		t.Fatalf("partial preview: %+v", prevErr)
	}
	resp, status, _, execErr := eng.Execute(context.Background(), def, ActionCall{
		Client: partialClient,
		Caller: pkgactions.CallerIdentity{User: "alice"},
	}, pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
		Parameters:  partialParams,
		ExecutionID: "exec-partial-1",
		FromPreview: &partialPrev.FromPreview,
	})
	if execErr != nil || status != http.StatusOK || resp.Outcome != pkgactions.OutcomeApplied {
		t.Fatalf("partial execute = (%+v, %d, %+v)", resp, status, execErr)
	}
	if capturedType != types.StrategicMergePatchType {
		t.Fatalf("patch type = %q, want strategic-merge-patch", capturedType)
	}
	var gotPatch map[string]any
	if err := json.Unmarshal(capturedPatch, &gotPatch); err != nil {
		t.Fatal(err)
	}
	wantPatch := map[string]any{
		"metadata": map[string]any{"uid": "uid-dep-1", "resourceVersion": "10"},
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"containers": []any{map[string]any{"name": "app", "image": "repo/app:v2"}},
				},
			},
		},
	}
	if !reflect.DeepEqual(gotPatch, wantPatch) {
		t.Fatalf("partial SMP =\n%#v\nwant:\n%#v", gotPatch, wantPatch)
	}
}

func TestSetImagesPreservesLiveInitOrderUnderRealStrategicMergePatch(t *testing.T) {
	eng := NewDefaultEngine()
	def, ok := eng.Lookup(pkgactions.ActionDeploymentSetImages)
	if !ok {
		t.Fatal("missing apps/Deployment/set-images")
	}

	dep := setImagesWorkload("Deployment", "shop", "checkout", "uid-order-1", "10", map[string]any{
		"replicas": int64(2),
		"template": map[string]any{
			"spec": map[string]any{
				"containers": []any{
					map[string]any{"name": "zeta-sidecar", "image": "repo/sidecar:v1"},
					map[string]any{"name": "alpha-app", "image": "repo/app:v1"},
				},
				"initContainers": []any{
					map[string]any{"name": "zeta-setup", "image": "repo/zeta:v1"},
					map[string]any{"name": "mid-check", "image": "repo/mid:v1"},
					map[string]any{"name": "alpha-migrate", "image": "repo/alpha:v1"},
				},
			},
		},
	})

	// Two differently-ordered caller payloads: canonical intent ordering must stay identical.
	paramsAlphaFirst := json.RawMessage(`{"updates":[
		{"type":"initContainer","name":"alpha-migrate","image":"repo/alpha:v2"},
		{"type":"initContainer","name":"zeta-setup","image":"repo/zeta:v2"},
		{"type":"container","name":"alpha-app","image":"repo/app:v2"},
		{"type":"container","name":"zeta-sidecar","image":"repo/sidecar:v1"}
	]}`)
	paramsZetaFirst := json.RawMessage(`{"updates":[
		{"type":"container","name":"zeta-sidecar","image":"repo/sidecar:v1"},
		{"type":"initContainer","name":"zeta-setup","image":"repo/zeta:v2"},
		{"type":"container","name":"alpha-app","image":"repo/app:v2"},
		{"type":"initContainer","name":"alpha-migrate","image":"repo/alpha:v2"}
	]}`)

	pAlpha, err := eng.Preview(context.Background(), def, ActionCall{
		Client: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), dep.DeepCopy()),
		Caller: pkgactions.CallerIdentity{User: "alice"},
	}, pkgactions.PreviewRequest{
		Target:     pkgactions.TargetRef{Namespace: "shop", Name: "checkout"},
		Parameters: paramsAlphaFirst,
	})
	if err != nil {
		t.Fatalf("Preview(alpha-first): %+v", err)
	}
	pZeta, err := eng.Preview(context.Background(), def, ActionCall{
		Client: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), dep.DeepCopy()),
		Caller: pkgactions.CallerIdentity{User: "alice"},
	}, pkgactions.PreviewRequest{
		Target:     pkgactions.TargetRef{Namespace: "shop", Name: "checkout"},
		Parameters: paramsZetaFirst,
	})
	if err != nil {
		t.Fatalf("Preview(zeta-first): %+v", err)
	}
	if pAlpha.FromPreview.Digest != pZeta.FromPreview.Digest {
		t.Fatalf("canonical digest differed across parameter order: %s != %s", pAlpha.FromPreview.Digest, pZeta.FromPreview.Digest)
	}

	// Canonical intent ordering in preview deltas stays sorted by (type, name):
	// container/alpha-app (index 1), initContainer/alpha-migrate (index 2), initContainer/zeta-setup (index 0).
	wantDeltas := []pkgactions.Delta{
		{Path: "/spec/template/spec/containers/1/image", Before: "repo/app:v1", After: "repo/app:v2"},
		{Path: "/spec/template/spec/initContainers/2/image", Before: "repo/alpha:v1", After: "repo/alpha:v2"},
		{Path: "/spec/template/spec/initContainers/0/image", Before: "repo/zeta:v1", After: "repo/zeta:v2"},
	}
	if len(pAlpha.Changes) != 1 || !reflect.DeepEqual(pAlpha.Changes[0].Deltas, wantDeltas) {
		t.Fatalf("preview deltas =\n%+v\nwant:\n%+v", pAlpha.Changes, wantDeltas)
	}

	// Execute against real Kubernetes strategicpatch.StrategicMergePatch.
	var capturedPatch []byte
	var mergedResult *unstructured.Unstructured
	client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), dep.DeepCopy())
	client.PrependReactor("patch", "deployments", func(action clienttesting.Action) (bool, runtime.Object, error) {
		pa := action.(clienttesting.PatchAction)
		if pa.GetPatchType() != types.StrategicMergePatchType {
			t.Fatalf("patch type = %q, want strategic-merge-patch", pa.GetPatchType())
		}
		capturedPatch = pa.GetPatch()
		liveJSON, marshalErr := json.Marshal(dep.Object)
		if marshalErr != nil {
			return true, nil, marshalErr
		}
		mergedJSON, mergeErr := strategicpatch.StrategicMergePatch(liveJSON, capturedPatch, &appsv1.Deployment{})
		if mergeErr != nil {
			return true, nil, mergeErr
		}
		var out unstructured.Unstructured
		if unmarshalErr := json.Unmarshal(mergedJSON, &out.Object); unmarshalErr != nil {
			return true, nil, unmarshalErr
		}
		out.SetResourceVersion("11")
		mergedResult = &out
		return true, &out, nil
	})

	resp, status, _, execErr := eng.Execute(context.Background(), def, ActionCall{
		Client: client,
		Caller: pkgactions.CallerIdentity{User: "alice"},
	}, pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "checkout"},
		Parameters:  paramsAlphaFirst,
		ExecutionID: "exec-order-preserve-1",
		FromPreview: &pAlpha.FromPreview,
	})
	if execErr != nil || status != http.StatusOK || resp.Outcome != pkgactions.OutcomeApplied {
		t.Fatalf("Execute = (%+v, %d, %+v), want 200 applied", resp, status, execErr)
	}

	// Captured SMP must preserve live inventory order: zeta-setup before alpha-migrate.
	var gotPatch map[string]any
	if err := json.Unmarshal(capturedPatch, &gotPatch); err != nil {
		t.Fatal(err)
	}
	wantPatch := map[string]any{
		"metadata": map[string]any{"uid": "uid-order-1", "resourceVersion": "10"},
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"containers": []any{
						map[string]any{"name": "alpha-app", "image": "repo/app:v2"},
					},
					"initContainers": []any{
						map[string]any{"name": "zeta-setup", "image": "repo/zeta:v2"},
						map[string]any{"name": "alpha-migrate", "image": "repo/alpha:v2"},
					},
				},
			},
		},
	}
	if !reflect.DeepEqual(gotPatch, wantPatch) {
		t.Fatalf("captured SMP =\n%#v\nwant:\n%#v", gotPatch, wantPatch)
	}

	// Real strategicpatch result must preserve exact live container and initContainer order.
	gotInv, invErr := k8score.InspectNativeWorkloadImages(mergedResult)
	if invErr != nil {
		t.Fatalf("InspectNativeWorkloadImages(merged): %v", invErr)
	}
	wantInv := []k8score.WorkloadContainerImage{
		{Type: k8score.WorkloadContainerTypeRegular, Name: "zeta-sidecar", Image: "repo/sidecar:v1"},
		{Type: k8score.WorkloadContainerTypeRegular, Name: "alpha-app", Image: "repo/app:v2"},
		{Type: k8score.WorkloadContainerTypeInit, Name: "zeta-setup", Image: "repo/zeta:v2"},
		{Type: k8score.WorkloadContainerTypeInit, Name: "mid-check", Image: "repo/mid:v1"},
		{Type: k8score.WorkloadContainerTypeInit, Name: "alpha-migrate", Image: "repo/alpha:v2"},
	}
	if !slices.Equal(gotInv.Containers, wantInv) {
		t.Fatalf("merged stored inventory =\n%+v\nwant:\n%+v", gotInv.Containers, wantInv)
	}

	// If the server response reorders initContainers (even with exact requested images), Execute fails closed.
	reorderClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), dep.DeepCopy())
	reorderClient.PrependReactor("patch", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
		reordered := dep.DeepCopy()
		reordered.SetResourceVersion("12")
		_ = unstructured.SetNestedSlice(reordered.Object, []any{
			map[string]any{"name": "zeta-sidecar", "image": "repo/sidecar:v1"},
			map[string]any{"name": "alpha-app", "image": "repo/app:v2"},
		}, "spec", "template", "spec", "containers")
		_ = unstructured.SetNestedSlice(reordered.Object, []any{
			map[string]any{"name": "mid-check", "image": "repo/mid:v1"},
			map[string]any{"name": "alpha-migrate", "image": "repo/alpha:v2"},
			map[string]any{"name": "zeta-setup", "image": "repo/zeta:v2"},
		}, "spec", "template", "spec", "initContainers")
		return true, reordered, nil
	})
	badResp, _, _, badErr := eng.Execute(context.Background(), def, ActionCall{
		Client: reorderClient,
		Caller: pkgactions.CallerIdentity{User: "alice"},
	}, pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "checkout"},
		Parameters:  paramsAlphaFirst,
		ExecutionID: "exec-order-reorder-fail-1",
		FromPreview: &pAlpha.FromPreview,
	})
	if badResp != nil || badErr == nil || badErr.Status != http.StatusServiceUnavailable ||
		badErr.Code != pkgactions.ErrCodeDispatchUnknown || badErr.Dispatch != pkgactions.DispatchUnknown || badErr.Retry != pkgactions.RetryNone {
		t.Fatalf("reordered response execute = (%+v, %+v), want 503 dispatch_unknown", badResp, badErr)
	}
}

func TestSetImagesPausedRecreateDeploymentPreviewWarnings(t *testing.T) {
	eng := NewDefaultEngine()
	depDef, ok := eng.Lookup(pkgactions.ActionDeploymentSetImages)
	if !ok {
		t.Fatal("missing apps/Deployment/set-images")
	}

	dep := setImagesWorkload("Deployment", "shop", "checkout", "uid-deploy-pr-1", "10", map[string]any{
		"replicas": int64(2),
		"paused":   true,
		"strategy": map[string]any{"type": "Recreate"},
		"template": map[string]any{
			"spec": map[string]any{
				"containers": []any{
					map[string]any{"name": "app", "image": "repo/app:v1"},
				},
			},
		},
	})

	resp, err := eng.Preview(context.Background(), depDef, ActionCall{
		Client: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), dep),
		Caller: pkgactions.CallerIdentity{User: "alice", Groups: []string{"devs"}},
	}, pkgactions.PreviewRequest{
		Target:     pkgactions.TargetRef{Namespace: "shop", Name: "checkout"},
		Parameters: json.RawMessage(`{"updates":[{"type":"container","name":"app","image":"repo/app:v2"}]}`),
	})
	if err != nil {
		t.Fatalf("Preview failed: %+v", err)
	}

	if len(resp.Warnings) != 2 {
		t.Fatalf("warnings = %+v, want 2 warnings (workload_paused and recreate_strategy)", resp.Warnings)
	}
	if resp.Warnings[0].Code != "workload_paused" || resp.Warnings[0].Severity != pkgactions.WarningSeverityWarn {
		t.Fatalf("warnings[0] = %+v, want workload_paused warn", resp.Warnings[0])
	}
	if resp.Warnings[1].Code != "recreate_strategy" || resp.Warnings[1].Severity != pkgactions.WarningSeverityWarn {
		t.Fatalf("warnings[1] = %+v, want recreate_strategy warn", resp.Warnings[1])
	}
	if !strings.Contains(resp.Warnings[1].Message, "Recreate") || !strings.Contains(resp.Warnings[1].Message, "when resumed") {
		t.Fatalf("warnings[1].Message = %q, want Recreate strategy clarified to apply when resumed", resp.Warnings[1].Message)
	}

	detail, ok := resp.Detail.(setImagesPreviewDetail)
	if !ok {
		t.Fatalf("detail type = %T, want setImagesPreviewDetail", resp.Detail)
	}
	if detail.Behavior != (k8score.WorkloadUpdateBehavior{Type: "paused"}) {
		t.Fatalf("detail.Behavior = %+v, want paused", detail.Behavior)
	}
}
