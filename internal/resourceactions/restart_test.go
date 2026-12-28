package resourceactions

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

func newRestartFakeClient(objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		{Group: "apps", Version: "v1", Resource: "deployments"}:           "DeploymentList",
		{Group: "apps", Version: "v1", Resource: "statefulsets"}:          "StatefulSetList",
		{Group: "apps", Version: "v1", Resource: "daemonsets"}:            "DaemonSetList",
		{Group: "apps", Version: "v1", Resource: "replicasets"}:           "ReplicaSetList",
		{Group: "", Version: "v1", Resource: "podtemplates"}:              "PodTemplateList",
		{Group: "argoproj.io", Version: "v1alpha1", Resource: "rollouts"}: "RolloutList",
	}, objs...)
}

func testResolveRolloutGVR(group, kind, _ string) (schema.GroupVersionResource, bool) {
	if group == "argoproj.io" && kind == "Rollout" {
		return rollouts.GVR, true
	}
	return schema.GroupVersionResource{}, false
}

func previewRestart(t *testing.T, id ActionID, ns, name string, now time.Time, client *dynamicfake.FakeDynamicClient) (*pkgactions.PreviewResponse, *Error) {
	t.Helper()
	def, ok := DefaultEngine().Lookup(id)
	if !ok {
		t.Fatalf("missing action %s", id)
	}
	return DefaultEngine().Preview(context.Background(), def, ActionCall{
		Client:     client,
		ResolveGVR: testResolveRolloutGVR,
		Caller:     pkgactions.CallerIdentity{User: "alice", Groups: []string{"devs"}},
		Now:        now,
	}, pkgactions.PreviewRequest{
		Target: pkgactions.TargetRef{Namespace: ns, Name: name},
	})
}

func TestRestartFailsClosedOnMissingInlineTemplate(t *testing.T) {
	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		id   ActionID
		obj  *unstructured.Unstructured
	}{
		{
			name: "Deployment_missing_template",
			id:   "apps/Deployment/restart",
			obj: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "apps/v1", "kind": "Deployment",
				"metadata": map[string]any{"namespace": "shop", "name": "web", "uid": "u1", "resourceVersion": "1"},
				"spec":     map[string]any{"replicas": int64(2)},
			}},
		},
		{
			name: "Deployment_empty_template",
			id:   "apps/Deployment/restart",
			obj: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "apps/v1", "kind": "Deployment",
				"metadata": map[string]any{"namespace": "shop", "name": "web", "uid": "u1", "resourceVersion": "1"},
				"spec":     map[string]any{"template": map[string]any{}},
			}},
		},
		{
			name: "StatefulSet_missing_template",
			id:   "apps/StatefulSet/restart",
			obj: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "apps/v1", "kind": "StatefulSet",
				"metadata": map[string]any{"namespace": "shop", "name": "web", "uid": "u2", "resourceVersion": "1"},
				"spec":     map[string]any{"replicas": int64(2)},
			}},
		},
		{
			name: "DaemonSet_missing_template",
			id:   "apps/DaemonSet/restart",
			obj: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "apps/v1", "kind": "DaemonSet",
				"metadata": map[string]any{"namespace": "shop", "name": "web", "uid": "u3", "resourceVersion": "1"},
				"spec":     map[string]any{},
			}},
		},
		{
			name: "Rollout_inline_missing_template",
			id:   "argoproj.io/Rollout/restart",
			obj: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
				"metadata": map[string]any{"namespace": "shop", "name": "web", "uid": "u4", "resourceVersion": "1"},
				"spec":     map[string]any{"replicas": int64(2)},
			}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, actErr := previewRestart(t, tc.id, "shop", "web", fixedNow, newRestartFakeClient(tc.obj))
			if actErr == nil || actErr.Status != http.StatusUnprocessableEntity || actErr.Code != pkgactions.ErrCodeActionNotApplicable {
				t.Fatalf("got %+v, want 422 action_not_applicable", actErr)
			}
		})
	}
}

func TestRestartDigestInputsAcrossWorkloadKinds(t *testing.T) {
	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	assertDigest := func(t *testing.T, id ActionID, base, rvChurn *unstructured.Unstructured, mutations map[string]*unstructured.Unstructured) {
		t.Helper()
		ns, name := base.GetNamespace(), base.GetName()
		b, err := previewRestart(t, id, ns, name, fixedNow, newRestartFakeClient(base))
		if err != nil {
			t.Fatalf("base preview: %v", err)
		}
		same, err := previewRestart(t, id, ns, name, fixedNow.Add(time.Minute), newRestartFakeClient(rvChurn))
		if err != nil || same.FromPreview.Digest != b.FromPreview.Digest {
			t.Fatalf("status-only RV churn changed digest: err=%v %s != %s", err, same.FromPreview.Digest, b.FromPreview.Digest)
		}
		for label, mut := range mutations {
			d, err := previewRestart(t, id, ns, name, fixedNow, newRestartFakeClient(mut))
			if err != nil {
				t.Fatalf("%s preview: %v", label, err)
			}
			if d.FromPreview.Digest == b.FromPreview.Digest {
				t.Errorf("%s did not change digest", label)
			}
		}
	}

	// Deployment: omitted replicas normalizes to 1, and replicas/strategy/image/prior-marker change digest.
	dep := func(rv string, replicas any, image, maxUnavail, restartedAt string) *unstructured.Unstructured {
		ann := map[string]any{}
		if restartedAt != "" {
			ann["kubectl.kubernetes.io/restartedAt"] = restartedAt
		}
		spec := map[string]any{
			"strategy": map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxSurge": "25%", "maxUnavailable": maxUnavail}},
			"template": map[string]any{
				"metadata": map[string]any{"annotations": ann},
				"spec":     map[string]any{"containers": []any{map[string]any{"name": "app", "image": image}}},
			},
		}
		if replicas != nil {
			spec["replicas"] = replicas
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "Deployment",
			"metadata": map[string]any{"namespace": "shop", "name": "checkout", "uid": "u-dep", "resourceVersion": rv},
			"spec":     spec,
		}}
	}
	assertDigest(t, "apps/Deployment/restart", dep("10", int64(2), "app:v1", "25%", ""), dep("99", int64(2), "app:v1", "25%", ""), map[string]*unstructured.Unstructured{
		"replicas":     dep("11", int64(4), "app:v1", "25%", ""),
		"strategy":     dep("11", int64(2), "app:v1", "50%", ""),
		"image":        dep("11", int64(2), "app:v2", "25%", ""),
		"prior_marker": dep("11", int64(2), "app:v1", "25%", "2026-01-01T00:00:00Z"),
	})
	omittedRep, _ := previewRestart(t, "apps/Deployment/restart", "shop", "checkout", fixedNow, newRestartFakeClient(dep("10", nil, "app:v1", "25%", "")))
	explicitOne, _ := previewRestart(t, "apps/Deployment/restart", "shop", "checkout", fixedNow, newRestartFakeClient(dep("10", int64(1), "app:v1", "25%", "")))
	if omittedRep.FromPreview.Digest != explicitOne.FromPreview.Digest {
		t.Fatalf("omitted replicas digest %s != explicit 1 digest %s", omittedRep.FromPreview.Digest, explicitOne.FromPreview.Digest)
	}

	// StatefulSet: replicas, image, and updateStrategy change digest.
	sts := func(rv string, replicas int64, image, maxUnavail string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "StatefulSet",
			"metadata": map[string]any{"namespace": "shop", "name": "db", "uid": "u-sts", "resourceVersion": rv},
			"spec": map[string]any{
				"replicas":       replicas,
				"updateStrategy": map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"partition": int64(0), "maxUnavailable": maxUnavail}},
				"template":       map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "db", "image": image}}}},
			},
		}}
	}
	stsFrom5 := sts("21", 3, "pg:16", "1")
	_ = unstructured.SetNestedField(stsFrom5.Object, int64(5), "spec", "ordinals", "start")
	assertDigest(t, "apps/StatefulSet/restart", sts("20", 3, "pg:16", "1"), sts("21", 3, "pg:16", "1"), map[string]*unstructured.Unstructured{
		"ordinals.start": stsFrom5,
		"replicas":       sts("21", 5, "pg:16", "1"),
		"image":          sts("21", 3, "pg:17", "1"),
		"updateStrategy": sts("21", 3, "pg:16", "2"),
	})

	// DaemonSet: omits replicas in DigestInput.Inputs; image and updateStrategy change digest.
	ds := func(rv, image, maxUnavail string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "DaemonSet",
			"metadata": map[string]any{"namespace": "ops", "name": "agent", "uid": "u-ds", "resourceVersion": rv},
			"spec": map[string]any{
				"updateStrategy": map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxUnavailable": maxUnavail}},
				"template":       map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "agent", "image": image}}}},
			},
		}}
	}
	dsDef, _ := DefaultEngine().Lookup("apps/DaemonSet/restart")
	dsPrep, err := dsDef.Prepare(context.Background(), ActionCall{
		Client: newRestartFakeClient(ds("30", "agent:v1", "1")),
		Target: pkgactions.TargetRef{Namespace: "ops", Name: "agent"},
		Now:    fixedNow,
	}, struct{}{})
	if err != nil {
		t.Fatalf("DaemonSet Prepare: %v", err)
	}
	if _, hasReplicas := dsPrep.DigestInput.Inputs["replicas"]; hasReplicas {
		t.Fatalf("DaemonSet DigestInput.Inputs must not contain replicas: %#v", dsPrep.DigestInput.Inputs)
	}
	assertDigest(t, "apps/DaemonSet/restart", ds("30", "agent:v1", "1"), ds("31", "agent:v1", "1"), map[string]*unstructured.Unstructured{
		"image":          ds("31", "agent:v2", "1"),
		"updateStrategy": ds("31", "agent:v1", "2"),
	})

	// Inline Rollout: paused, replicas, image, and strategy change digest.
	ro := func(rv string, replicas int64, paused bool, image string, weight int64) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
			"metadata": map[string]any{"namespace": "shop", "name": "canary", "uid": "u-ro", "resourceVersion": rv},
			"spec": map[string]any{
				"replicas":  replicas,
				"paused":    paused,
				"restartAt": "2026-01-01T00:00:00Z",
				"strategy":  map[string]any{"canary": map[string]any{"steps": []any{map[string]any{"setWeight": weight}}}},
				"template":  map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "app", "image": image}}}},
			},
		}}
	}
	assertDigest(t, "argoproj.io/Rollout/restart", ro("40", 3, false, "app:v1", 20), ro("41", 3, false, "app:v1", 20), map[string]*unstructured.Unstructured{
		"paused":   ro("41", 3, true, "app:v1", 20),
		"replicas": ro("41", 5, false, "app:v1", 20),
		"image":    ro("41", 3, false, "app:v2", 20),
		"strategy": ro("41", 3, false, "app:v1", 50),
	})
}

func TestRolloutWorkloadRefReplicaSetPodTemplateAndMalformedCases(t *testing.T) {
	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	makeRefRO := func(ref any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
			"metadata": map[string]any{"namespace": "shop", "name": "canary", "uid": "u-ro", "resourceVersion": "40"},
			"spec":     map[string]any{"replicas": int64(3), "workloadRef": ref},
		}}
	}

	// ReplicaSet and PodTemplate ref paths (Deployment ref is exercised at the mounted HTTP layer).
	for _, tc := range []struct {
		name      string
		ref       map[string]any
		targetObj *unstructured.Unstructured
		mutateImg func(*unstructured.Unstructured)
	}{
		{
			name: "ReplicaSet",
			ref:  map[string]any{"apiVersion": "apps/v1", "kind": "ReplicaSet", "name": "web-rs"},
			targetObj: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "apps/v1", "kind": "ReplicaSet",
				"metadata": map[string]any{"namespace": "shop", "name": "web-rs", "uid": "u-rs", "resourceVersion": "10"},
				"spec":     map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "app", "image": "app:v1"}}}}},
			}},
			mutateImg: func(o *unstructured.Unstructured) {
				o.Object["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["image"] = "app:v2"
			},
		},
		{
			name: "PodTemplate",
			ref:  map[string]any{"apiVersion": "v1", "kind": "PodTemplate", "name": "web-tpl"},
			targetObj: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "v1", "kind": "PodTemplate",
				"metadata": map[string]any{"namespace": "shop", "name": "web-tpl", "uid": "u-pt", "resourceVersion": "10"},
				"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "app", "image": "app:v1"}}}},
			}},
			mutateImg: func(o *unstructured.Unstructured) {
				o.Object["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["image"] = "app:v2"
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ro := makeRefRO(tc.ref)
			base, err := previewRestart(t, "argoproj.io/Rollout/restart", "shop", "canary", fixedNow, newRestartFakeClient(ro, tc.targetObj.DeepCopy()))
			if err != nil {
				t.Fatalf("base preview: %v", err)
			}
			rvBumped := tc.targetObj.DeepCopy()
			rvBumped.SetResourceVersion("99")
			if same, err := previewRestart(t, "argoproj.io/Rollout/restart", "shop", "canary", fixedNow, newRestartFakeClient(ro, rvBumped)); err != nil || same.FromPreview.Digest != base.FromPreview.Digest {
				t.Fatalf("ref RV churn changed digest: err=%v", err)
			}
			uidBumped := tc.targetObj.DeepCopy()
			uidBumped.SetUID("u-replaced")
			if diff, err := previewRestart(t, "argoproj.io/Rollout/restart", "shop", "canary", fixedNow, newRestartFakeClient(ro, uidBumped)); err != nil || diff.FromPreview.Digest == base.FromPreview.Digest {
				t.Fatalf("ref UID replacement did not change digest: err=%v", err)
			}
			imgBumped := tc.targetObj.DeepCopy()
			tc.mutateImg(imgBumped)
			if diff, err := previewRestart(t, "argoproj.io/Rollout/restart", "shop", "canary", fixedNow, newRestartFakeClient(ro, imgBumped)); err != nil || diff.FromPreview.Digest == base.FromPreview.Digest {
				t.Fatalf("ref template change did not change digest: err=%v", err)
			}
		})
	}

	// Malformed refs and incomplete referenced objects fail closed with 422 action_not_applicable.
	for _, tc := range []struct {
		name string
		ref  any
		objs []runtime.Object
	}{
		{name: "empty_ref", ref: map[string]any{}},
		{name: "missing_name", ref: map[string]any{"apiVersion": "apps/v1", "kind": "Deployment"}},
		{name: "non_object", ref: "Deployment/web"},
		{name: "wrong_group", ref: map[string]any{"apiVersion": "custom.io/v1", "kind": "Deployment", "name": "web"}},
		{
			name: "ref_missing_template",
			ref:  map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "web"},
			objs: []runtime.Object{&unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "apps/v1", "kind": "Deployment",
				"metadata": map[string]any{"namespace": "shop", "name": "web", "uid": "u-ref"},
				"spec":     map[string]any{},
			}}},
		},
		{
			name: "ref_missing_uid",
			ref:  map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "web"},
			objs: []runtime.Object{&unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "apps/v1", "kind": "Deployment",
				"metadata": map[string]any{"namespace": "shop", "name": "web"},
				"spec":     map[string]any{"template": map[string]any{"spec": map[string]any{}}},
			}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			all := append([]runtime.Object{makeRefRO(tc.ref)}, tc.objs...)
			_, actErr := previewRestart(t, "argoproj.io/Rollout/restart", "shop", "canary", fixedNow, newRestartFakeClient(all...))
			if actErr == nil || actErr.Status != http.StatusUnprocessableEntity || actErr.Code != pkgactions.ErrCodeActionNotApplicable {
				t.Fatalf("got %+v, want 422 action_not_applicable", actErr)
			}
		})
	}
}

func TestRestartGoldenVectorParity(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "pkg", "resourceactions", "testdata", "digest_vectors.json"))
	if err != nil {
		t.Fatalf("read digest_vectors.json: %v", err)
	}
	var file digestVectorFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("unmarshal digest_vectors.json: %v", err)
	}
	byName := map[string]string{}
	for _, v := range file.Vectors {
		byName[v.Name] = v.Digest
	}

	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	dep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"namespace": "shop", "name": "checkout", "uid": "uid-deploy-1", "resourceVersion": "10"},
		"spec": map[string]any{
			"replicas": int64(2),
			"strategy": map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxSurge": "25%", "maxUnavailable": "25%"}},
			"template": map[string]any{
				"metadata": map[string]any{"labels": map[string]any{"app": "checkout"}},
				"spec":     map[string]any{"containers": []any{map[string]any{"name": "app", "image": "app:v1"}}},
			},
		},
	}}
	ds := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "DaemonSet",
		"metadata": map[string]any{"namespace": "ops", "name": "agent", "uid": "uid-ds-1", "resourceVersion": "20"},
		"spec": map[string]any{
			"updateStrategy": map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxUnavailable": int64(1)}},
			"template":       map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "agent", "image": "agent:v1"}}}},
		},
	}}
	roInline := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
		"metadata": map[string]any{"namespace": "shop", "name": "canary", "uid": "uid-ro-1", "resourceVersion": "30"},
		"spec": map[string]any{
			"replicas":  int64(3),
			"restartAt": "2026-01-01T00:00:00Z",
			"strategy":  map[string]any{"canary": map[string]any{"steps": []any{map[string]any{"setWeight": int64(20)}}}},
			"template":  map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "app", "image": "canary:v1"}}}},
		},
	}}
	roRef := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
		"metadata": map[string]any{"namespace": "shop", "name": "canary-ref", "uid": "uid-ro-ref-1", "resourceVersion": "31"},
		"spec": map[string]any{
			"replicas":    int64(3),
			"strategy":    map[string]any{"canary": map[string]any{"steps": []any{map[string]any{"setWeight": int64(20)}}}},
			"workloadRef": map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "checkout", "scaleDown": "onsuccess"},
		},
	}}

	client := newRestartFakeClient(dep, ds, roInline, roRef)
	for _, tc := range []struct {
		vector, ns, name string
		id               ActionID
	}{
		{"deployment_restart_first_time_null_before", "shop", "checkout", "apps/Deployment/restart"},
		{"daemonset_restart_no_replicas", "ops", "agent", "apps/DaemonSet/restart"},
		{"rollout_restart_previous_cutoff", "shop", "canary", "argoproj.io/Rollout/restart"},
		{"rollout_restart_workload_ref", "shop", "canary-ref", "argoproj.io/Rollout/restart"},
	} {
		resp, actErr := previewRestart(t, tc.id, tc.ns, tc.name, fixedNow, client)
		if actErr != nil {
			t.Fatalf("%s preview failed: %v", tc.vector, actErr)
		}
		if got, want := resp.FromPreview.Digest, byName[tc.vector]; got != want {
			t.Fatalf("%s live digest = %q, golden vector = %q", tc.vector, got, want)
		}
	}
}

func TestNativeRestartTimestampRedactionAndRawDigestBinding(t *testing.T) {
	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	makeDep := func(restartedAt string) *unstructured.Unstructured {
		ann := map[string]any{}
		if restartedAt != "" {
			ann["kubectl.kubernetes.io/restartedAt"] = restartedAt
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "Deployment",
			"metadata": map[string]any{"namespace": "shop", "name": "checkout", "uid": "u-dep", "resourceVersion": "10"},
			"spec": map[string]any{
				"replicas": int64(2),
				"template": map[string]any{
					"metadata": map[string]any{"annotations": ann},
					"spec":     map[string]any{"containers": []any{map[string]any{"name": "app", "image": "app:v1"}}},
				},
			},
		}}
	}

	// Valid RFC3339 timestamps (whole-second and nano) are preserved in preview delta display.
	for _, ts := range []string{"2026-01-01T00:00:00Z", "2026-01-01T00:00:00.123456789Z"} {
		resp, actErr := previewRestart(t, "apps/Deployment/restart", "shop", "checkout", fixedNow, newRestartFakeClient(makeDep(ts)))
		if actErr != nil {
			t.Fatalf("preview valid timestamp %q: %v", ts, actErr)
		}
		if got := resp.Changes[0].Deltas[0].Before; got != ts {
			t.Fatalf("valid RFC3339 %q delta.Before = %#v, want %q", ts, got, ts)
		}
	}

	// Invalid arbitrary text is suppressed from public preview output while remaining bound in digest.
	absent, actErr := previewRestart(t, "apps/Deployment/restart", "shop", "checkout", fixedNow, newRestartFakeClient(makeDep("")))
	if actErr != nil {
		t.Fatalf("preview absent: %v", actErr)
	}
	secret1, actErr := previewRestart(t, "apps/Deployment/restart", "shop", "checkout", fixedNow, newRestartFakeClient(makeDep("SECRET_ARBITRARY_TEXT")))
	if actErr != nil {
		t.Fatalf("preview invalid text 1: %v", actErr)
	}
	secret2, actErr := previewRestart(t, "apps/Deployment/restart", "shop", "checkout", fixedNow, newRestartFakeClient(makeDep("OTHER_ARBITRARY_TEXT")))
	if actErr != nil {
		t.Fatalf("preview invalid text 2: %v", actErr)
	}
	if secret1.Changes[0].Deltas[0].Before != nil {
		t.Fatalf("invalid restartedAt delta.Before = %#v, want nil (suppressed)", secret1.Changes[0].Deltas[0].Before)
	}
	wireJSON, _ := json.Marshal(secret1)
	if strings.Contains(string(wireJSON), "SECRET_ARBITRARY_TEXT") {
		t.Fatalf("preview JSON leaked invalid restartedAt text: %s", wireJSON)
	}
	if secret1.FromPreview.Digest == absent.FromPreview.Digest {
		t.Fatal("invalid restartedAt text produced same digest as absent annotation")
	}
	if secret1.FromPreview.Digest == secret2.FromPreview.Digest {
		t.Fatal("distinct invalid restartedAt values produced identical digests")
	}
}
