package resourceactions

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func TestExternalSecretSyncNoEffect(t *testing.T) {
	raw, err := os.ReadFile("testdata/external_secrets_sync.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct {
			Name     string         `json:"name"`
			Object   map[string]any `json:"object"`
			NoEffect string         `json:"noEffect"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			spec, _ := tc.Object["spec"].(map[string]any)
			if got := externalSecretSyncNoEffect(spec, trueReadyReason(tc.Object)); got != tc.NoEffect {
				t.Fatalf("noEffect = %q, want %q", got, tc.NoEffect)
			}
		})
	}
}

func TestDescribeExternalSecretsSync(t *testing.T) {
	generatorRef := func(name string) map[string]any {
		return map[string]any{"generatorRef": map[string]any{"apiVersion": "generators.external-secrets.io/v1alpha1", "kind": "Password", "name": name}}
	}
	store := func(kind, name string) map[string]any {
		ref := map[string]any{"name": name}
		if kind != "" {
			ref["kind"] = kind
		}
		return ref
	}
	pushSpec := func(extra map[string]any) map[string]any {
		spec := map[string]any{
			"secretStoreRefs": []any{store("", "aws")},
			"selector":        map[string]any{"secret": map[string]any{"name": "db"}},
			"data": []any{map[string]any{
				"match":    map[string]any{"secretKey": "password", "remoteRef": map[string]any{"remoteKey": "prod/db"}},
				"metadata": map[string]any{"note": "do-not-show"},
			}},
			"template": map[string]any{"data": map[string]any{"password": "do-not-show"}},
		}
		for k, v := range extra {
			spec[k] = v
		}
		return spec
	}
	const mayDelete = "may_delete_values: deletionPolicy is Delete: entries recorded from earlier pushes are deleted from their stores if they are no longer part of the push. That can include entries that were already there, and stores this PushSecret no longer uses."
	const mayDrop = "may_delete_values: refreshPolicy is OnChange, so nothing refreshes Secret shop/db until a change or a request like this one. Keys that dataFrom no longer finds are then removed from it."
	const bypassesWindows = "bypasses_sync_windows: syncWindows limits when scheduled refreshes run. This sync runs now, even if they are blocked at the moment."
	extract := []any{map[string]any{"extract": map[string]any{"key": "prod/db"}}}
	template := map[string]any{"data": map[string]any{"url": "postgres://{{ .user }}@db"}}
	windows := map[string]any{"kind": "deny", "windows": []any{map[string]any{"schedule": "0 8 * * 1-5", "duration": "9h"}}}
	const newValue = "generates_new_value: Generator Password/gen runs again on every sync and usually returns a new value, which replaces the current one."

	for _, tc := range []struct {
		name     string
		describe func(*unstructured.Unstructured, map[string]any) (string, []pkgactions.Warning)
		spec     map[string]any
		owner    string
		summary  string
		warnings []string
	}{
		{
			name: "ExternalSecret", describe: describeExternalSecretSync,
			spec:    map[string]any{"data": []any{map[string]any{"secretKey": "password", "remoteRef": map[string]any{"key": "prod/db"}}}},
			summary: "Request a sync of ExternalSecret shop/db",
		},
		{
			name: "ExternalSecret from a generator", describe: describeExternalSecretSync,
			spec:     map[string]any{"dataFrom": []any{map[string]any{"sourceRef": generatorRef("gen")}, map[string]any{"sourceRef": generatorRef("gen")}}},
			summary:  "Request a sync of ExternalSecret shop/db",
			warnings: []string{newValue},
		},
		{
			name: "ExternalSecret from two generators", describe: describeExternalSecretSync,
			spec:     map[string]any{"dataFrom": []any{map[string]any{"sourceRef": generatorRef("a")}, map[string]any{"sourceRef": generatorRef("b")}}},
			summary:  "Request a sync of ExternalSecret shop/db",
			warnings: []string{"generates_new_value: Generators Password/a and Password/b run again on every sync and usually return new values, which replace the current ones."},
		},
		{
			name: "ExternalSecret with a generator where the operator ignores it", describe: describeExternalSecretSync,
			spec:    map[string]any{"data": []any{map[string]any{"secretKey": "a", "sourceRef": generatorRef("a")}}},
			summary: "Request a sync of ExternalSecret shop/db",
		},
		{
			name: "ExternalSecret that retains", describe: describeExternalSecretSync,
			spec:    map[string]any{"target": map[string]any{"name": "app", "deletionPolicy": "Retain"}},
			summary: "Request a sync of ExternalSecret shop/db",
		},
		{
			name: "ExternalSecret that copies a provider entry on a schedule", describe: describeExternalSecretSync,
			spec:    map[string]any{"dataFrom": extract},
			summary: "Request a sync of ExternalSecret shop/db",
		},
		{
			name: "ExternalSecret that copies a provider entry only on change", describe: describeExternalSecretSync,
			spec:     map[string]any{"dataFrom": extract, "refreshPolicy": "OnChange"},
			summary:  "Request a sync of ExternalSecret shop/db",
			warnings: []string{mayDrop},
		},
		{
			name: "ExternalSecret that finds entries only on change", describe: describeExternalSecretSync,
			spec:     map[string]any{"dataFrom": []any{map[string]any{"find": map[string]any{"name": map[string]any{"regexp": "^prod/"}}}}, "refreshPolicy": "OnChange"},
			summary:  "Request a sync of ExternalSecret shop/db",
			warnings: []string{mayDrop},
		},
		{
			name: "ExternalSecret whose template sets the keys, only on change", describe: describeExternalSecretSync,
			spec:    map[string]any{"dataFrom": extract, "refreshPolicy": "OnChange", "target": map[string]any{"template": template}},
			summary: "Request a sync of ExternalSecret shop/db",
		},
		{
			name: "ExternalSecret that deletes, whose template sets the keys", describe: describeExternalSecretSync,
			spec:     map[string]any{"dataFrom": extract, "target": map[string]any{"template": template, "deletionPolicy": "Delete"}},
			summary:  "Request a sync of ExternalSecret shop/db",
			warnings: []string{"may_delete_values: deletionPolicy is Delete: Secret shop/db is deleted if the provider has none of its values left."},
		},
		{
			name: "ExternalSecret that merges, whose template sets the keys", describe: describeExternalSecretSync,
			spec:    map[string]any{"dataFrom": extract, "target": map[string]any{"template": template, "deletionPolicy": "Merge"}},
			summary: "Request a sync of ExternalSecret shop/db",
		},
		{
			name: "ExternalSecret that merges, whose template adds to the keys", describe: describeExternalSecretSync,
			spec:     map[string]any{"dataFrom": extract, "target": map[string]any{"template": map[string]any{"mergePolicy": "Merge", "data": template["data"]}, "deletionPolicy": "Merge"}},
			summary:  "Request a sync of ExternalSecret shop/db",
			warnings: []string{"may_delete_values: deletionPolicy is Merge: keys the provider no longer has are removed from Secret shop/db."},
		},
		{
			name: "ExternalSecret that keeps edits made by hand until a request", describe: describeExternalSecretSync,
			spec:     map[string]any{"refreshPolicy": "OnChange", "target": map[string]any{"creationPolicy": "Orphan"}},
			summary:  "Request a sync of ExternalSecret shop/db",
			warnings: []string{"may_delete_values: creationPolicy is Orphan, so the operator leaves edits made to Secret shop/db by hand until the next sync. This sync overwrites them."},
		},
		{
			name: "ExternalSecret that keeps edits made by hand until the next refresh", describe: describeExternalSecretSync,
			spec:    map[string]any{"target": map[string]any{"creationPolicy": "Orphan"}},
			summary: "Request a sync of ExternalSecret shop/db",
		},
		{
			name: "ExternalSecret that never writes a Secret", describe: describeExternalSecretSync,
			spec:    map[string]any{"dataFrom": extract, "refreshPolicy": "OnChange", "target": map[string]any{"creationPolicy": "None"}},
			summary: "Request a sync of ExternalSecret shop/db",
		},
		{
			name: "ExternalSecret with sync windows", describe: describeExternalSecretSync,
			spec:     map[string]any{"syncWindows": windows},
			summary:  "Request a sync of ExternalSecret shop/db",
			warnings: []string{bypassesWindows},
		},
		{
			name: "ExternalSecret whose policy has no windows", describe: describeExternalSecretSync,
			spec:    map[string]any{"syncWindows": windows, "refreshPolicy": "OnChange"},
			summary: "Request a sync of ExternalSecret shop/db",
		},
		{
			name: "ExternalSecret that deletes", describe: describeExternalSecretSync,
			spec:     map[string]any{"target": map[string]any{"name": "app", "deletionPolicy": "Delete"}},
			summary:  "Request a sync of ExternalSecret shop/db",
			warnings: []string{"may_delete_values: deletionPolicy is Delete: keys the provider no longer has are removed from Secret shop/app, and it is deleted if none are left."},
		},
		{
			name: "ExternalSecret that merges into a manifest", describe: describeExternalSecretSync,
			spec:     map[string]any{"target": map[string]any{"deletionPolicy": "Merge", "manifest": map[string]any{"kind": "ConfigMap"}}},
			summary:  "Request a sync of ExternalSecret shop/db",
			warnings: []string{"may_delete_values: deletionPolicy is Merge: keys the provider no longer has are removed from ConfigMap shop/db."},
		},
		{
			name: "PushSecret replaces by default", describe: describePushSecretSync, spec: pushSpec(nil),
			summary: "Push Secret shop/db to SecretStore aws now. Entries that already exist there are overwritten.",
		},
		{
			name: "PushSecret keeps existing values", describe: describePushSecretSync,
			spec:    pushSpec(map[string]any{"updatePolicy": "IfNotExists"}),
			summary: "Push Secret shop/db to SecretStore aws now. Entries that already exist there are not overwritten.",
		},
		{
			name: "PushSecret that deletes", describe: describePushSecretSync,
			spec:     pushSpec(map[string]any{"deletionPolicy": "Delete"}),
			summary:  "Push Secret shop/db to SecretStore aws now. Entries that already exist there are overwritten.",
			warnings: []string{mayDelete + " If Secret shop/db no longer exists, all of them are deleted."},
		},
		{
			name: "PushSecret with selectors", describe: describePushSecretSync,
			spec: pushSpec(map[string]any{
				"selector":        map[string]any{"secret": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"push": "yes"}}}},
				"secretStoreRefs": []any{map[string]any{"kind": "ClusterSecretStore", "labelSelector": map[string]any{}}},
				"deletionPolicy":  "Delete",
			}),
			summary:  "Push the Secrets matching its label selector to the ClusterSecretStores matching its label selector now. Entries that already exist there are overwritten.",
			warnings: []string{mayDelete},
		},
		{
			name: "PushSecret to many stores", describe: describePushSecretSync,
			spec: pushSpec(map[string]any{"secretStoreRefs": []any{
				store("", "a"), store("ClusterSecretStore", "b"), store("", "c"), store("", "d"), store("", "e"), store("", "a"),
			}}),
			summary: "Push Secret shop/db to SecretStore a, ClusterSecretStore b, SecretStore c and 2 more now. Entries that already exist there are overwritten.",
		},
		{
			name: "PushSecret from a generator", describe: describePushSecretSync,
			spec:     pushSpec(map[string]any{"selector": generatorRef("gen")}),
			summary:  "Push a new value from Password/gen to SecretStore aws now. Entries that already exist there are overwritten.",
			warnings: []string{newValue},
		},
		{
			name: "PushSecret from a generator, under a ClusterPushSecret", describe: describePushSecretSync,
			spec: pushSpec(map[string]any{"selector": generatorRef("gen")}), owner: "ClusterPushSecret",
			summary:  "Push a new value from Password/gen to SecretStore aws now. Entries that already exist there are overwritten.",
			warnings: []string{newValue + " ClusterPushSecret shared removes the request at once. The operator can treat that as another change and push a second new value."},
		},
		{
			name: "PushSecret from a generator, under something else", describe: describePushSecretSync,
			spec: pushSpec(map[string]any{"selector": generatorRef("gen")}), owner: "Application",
			summary:  "Push a new value from Password/gen to SecretStore aws now. Entries that already exist there are overwritten.",
			warnings: []string{newValue},
		},
		{
			name: "PushSecret from a generator that keeps existing values", describe: describePushSecretSync,
			spec:    pushSpec(map[string]any{"selector": generatorRef("gen"), "updatePolicy": "IfNotExists"}),
			summary: "Push a new value from Password/gen to SecretStore aws now. Entries that already exist there are not overwritten.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			live := &unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"namespace": "shop", "name": "db"}}}
			if tc.owner != "" {
				controller := true
				live.SetOwnerReferences([]metav1.OwnerReference{{Kind: tc.owner, Name: "shared", Controller: &controller}})
			}
			summary, warnings := tc.describe(live, tc.spec)
			if summary != tc.summary {
				t.Errorf("summary = %q, want %q", summary, tc.summary)
			}
			var got []string
			for _, w := range warnings {
				if w.Severity != pkgactions.WarningSeverityWarn {
					t.Errorf("severity = %q", w.Severity)
				}
				got = append(got, w.Code+": "+w.Message)
			}
			if !reflect.DeepEqual(got, tc.warnings) {
				t.Errorf("warnings = %q, want %q", got, tc.warnings)
			}
		})
	}
}

// externalSecretsStub serves one ExternalSecret and stores what is patched.
type externalSecretsStub struct {
	object  map[string]any
	patches []map[string]any
	drop    bool
}

func (s *externalSecretsStub) call(t *testing.T, now time.Time) ActionCall {
	t.Helper()
	dyn, _ := newRealSingleAttemptClients(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apis/external-secrets.io/v1/namespaces/shop/externalsecrets/db" {
			writeJSONResponse(w, http.StatusNotFound, nil, statusBody(404, metav1.StatusReasonNotFound, "not found", nil))
			return
		}
		if r.Method == http.MethodPatch {
			raw, _ := io.ReadAll(r.Body)
			var patch map[string]any
			_ = json.Unmarshal(raw, &patch)
			s.patches = append(s.patches, patch)
			if !s.drop {
				s.object["metadata"].(map[string]any)["annotations"] = patch["metadata"].(map[string]any)["annotations"]
			}
		}
		writeJSONResponse(w, http.StatusOK, nil, s.object)
	}))
	return ActionCall{
		Client: dyn,
		ResolveGVR: func(group, _, resource string) (schema.GroupVersionResource, bool) {
			return schema.GroupVersionResource{Group: group, Version: "v1", Resource: resource}, group == "external-secrets.io"
		},
		Caller: pkgactions.CallerIdentity{User: "alice"},
		Now:    now,
	}
}

func newExternalSecretsStub() *externalSecretsStub {
	return &externalSecretsStub{object: map[string]any{
		"apiVersion": "external-secrets.io/v1",
		"kind":       "ExternalSecret",
		"metadata":   map[string]any{"namespace": "shop", "name": "db", "uid": "uid-1", "resourceVersion": "10"},
		"spec":       map[string]any{"refreshInterval": "1h"},
		"status":     map[string]any{"refreshTime": "2026-12-01T09:00:00Z"},
	}}
}

func TestExternalSecretSyncDispatch(t *testing.T) {
	eng := DefaultEngine()
	def, ok := eng.Lookup(pkgactions.ActionExternalSecretSync)
	if !ok {
		t.Fatal("missing ExternalSecret sync action")
	}
	target := pkgactions.TargetRef{Namespace: "shop", Name: "db"}
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	run := func(t *testing.T, stub *externalSecretsStub) (*pkgactions.ExecuteResponse, *Error) {
		t.Helper()
		call := stub.call(t, now)
		prev, err := eng.Preview(context.Background(), def, call, pkgactions.PreviewRequest{Target: target})
		if err != nil {
			t.Fatalf("preview: %+v", err)
		}
		resp, _, _, err := eng.Execute(context.Background(), def, call, pkgactions.ExecuteRequest{
			Target: target, ExecutionID: "exec-1", FromPreview: &prev.FromPreview,
		})
		return resp, err
	}

	t.Run("writes only the annotation, bound to the reviewed object", func(t *testing.T) {
		stub := newExternalSecretsStub()
		resp, err := run(t, stub)
		if err != nil || resp.Outcome != pkgactions.OutcomeApplied {
			t.Fatalf("execute = (%+v, %+v)", resp, err)
		}
		want := []map[string]any{{"metadata": map[string]any{
			"uid": "uid-1", "resourceVersion": "10",
			"annotations": map[string]any{"external-secrets.io/force-sync": "2026-12-01T10:00:00Z"},
		}}}
		if !reflect.DeepEqual(stub.patches, want) {
			t.Fatalf("patches = %+v, want %+v", stub.patches, want)
		}
	})

	t.Run("shows its warnings before it writes", func(t *testing.T) {
		stub := newExternalSecretsStub()
		stub.object["spec"] = map[string]any{"target": map[string]any{"deletionPolicy": "Delete"}}
		prev, err := eng.Preview(context.Background(), def, stub.call(t, now), pkgactions.PreviewRequest{Target: target})
		if err != nil || len(prev.Warnings) != 1 || prev.Warnings[0].Code != "may_delete_values" {
			t.Fatalf("preview = (%+v, %+v)", prev, err)
		}
	})

	t.Run("never repeats the previous request", func(t *testing.T) {
		stub := newExternalSecretsStub()
		stub.object["metadata"].(map[string]any)["annotations"] = map[string]any{"external-secrets.io/force-sync": "2026-12-01T10:00:00Z"}
		if _, err := run(t, stub); err != nil {
			t.Fatal(err)
		}
		got := stub.patches[0]["metadata"].(map[string]any)["annotations"].(map[string]any)["external-secrets.io/force-sync"]
		if got != "2026-12-01T10:00:00.000000001Z" {
			t.Fatalf("force-sync = %v", got)
		}
	})

	t.Run("reports an unknown outcome when the write is not confirmed", func(t *testing.T) {
		stub := newExternalSecretsStub()
		stub.drop = true
		_, err := run(t, stub)
		if err == nil || err.Code != pkgactions.ErrCodeDispatchUnknown || !strings.Contains(err.Message, "ExternalSecret shop/db") {
			t.Fatalf("error = %+v, want dispatch_unknown", err)
		}
	})
}

func TestExternalSecretSyncDigest(t *testing.T) {
	eng := DefaultEngine()
	def, _ := eng.Lookup(pkgactions.ActionExternalSecretSync)
	digest := func(change func(object map[string]any)) string {
		t.Helper()
		stub := newExternalSecretsStub()
		change(stub.object)
		prev, err := eng.Preview(context.Background(), def, stub.call(t, time.Now()), pkgactions.PreviewRequest{Target: pkgactions.TargetRef{Namespace: "shop", Name: "db"}})
		if err != nil {
			t.Fatalf("preview: %+v", err)
		}
		return prev.FromPreview.Digest
	}
	base := digest(func(map[string]any) {})
	if got := digest(func(o map[string]any) {
		o["status"] = map[string]any{"refreshTime": "2026-12-01T11:00:00Z"}
		o["metadata"].(map[string]any)["annotations"] = map[string]any{"external-secrets.io/force-sync": "1764583200"}
		o["metadata"].(map[string]any)["resourceVersion"] = "11"
	}); got != base {
		t.Error("a sync or an earlier request changed the digest")
	}
	if got := digest(func(o map[string]any) { o["spec"] = map[string]any{"refreshInterval": "2h"} }); got == base {
		t.Error("a spec change kept the digest")
	}
	if got := digest(func(o map[string]any) {
		o["metadata"].(map[string]any)["ownerReferences"] = []any{map[string]any{"kind": "ClusterPushSecret", "name": "shared", "controller": true}}
	}); got == base {
		t.Error("an owner that a warning depends on kept the digest")
	}
}
