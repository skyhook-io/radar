package k8score

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"unsafe"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// DropUnstructuredManagedFields is the SharedInformer transform used by
// the dynamic cache. The tests below pin its two invariants:
//   1. For any unstructured object, managedFields are gone but the
//      last-applied-configuration annotation is preserved (GitOps drift
//      detection depends on it — see pkg/gitops/insights/drift.go).
//   2. For CustomResourceDefinitions, the heavy fields (versions[].schema,
//      conversion) are gone while list-view fields (name, served/storage,
//      additionalPrinterColumns, spec.group, spec.names) survive.

func TestDropUnstructuredManagedFields_NonCRD(t *testing.T) {
	u := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "cilium.io/v2",
			"kind":       "CiliumNetworkPolicy",
			"metadata": map[string]any{
				"name":      "allow-dns",
				"namespace": "default",
				"managedFields": []any{
					map[string]any{"manager": "kubectl"},
				},
				"annotations": map[string]any{
					"kubectl.kubernetes.io/last-applied-configuration": "{big blob}",
					"description": "allow DNS",
				},
			},
			"spec": map[string]any{"endpointSelector": map[string]any{}},
		},
	}

	out, err := DropUnstructuredManagedFields(u)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	got := out.(*unstructured.Unstructured)

	// managedFields gone
	if _, found, _ := unstructured.NestedSlice(got.Object, "metadata", "managedFields"); found {
		t.Error("managedFields should be stripped")
	}

	// last-applied-configuration is stripped from the cache. GitOps drift
	// detection still works because the insights resolver pulls live objects
	// via a dedicated direct-GET path that preserves the annotation — keeping
	// it off the informer cache so we don't retain it cluster-wide for core
	// kinds (apps/Deployment, /v1/Service, …) just to power a per-page diff.
	annotations := got.GetAnnotations()
	if _, present := annotations["kubectl.kubernetes.io/last-applied-configuration"]; present {
		t.Errorf("last-applied-configuration should be stripped from cache; got %v", annotations)
	}
	if annotations["description"] != "allow DNS" {
		t.Errorf("other annotations should be preserved, got %v", annotations)
	}

	// Non-CRD spec untouched
	if _, found, _ := unstructured.NestedMap(got.Object, "spec", "endpointSelector"); !found {
		t.Error("non-CRD spec fields should be preserved")
	}
}

func TestDropUnstructuredManagedFields_CRD(t *testing.T) {
	u := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "apiextensions.k8s.io/v1",
			"kind":       "CustomResourceDefinition",
			"metadata": map[string]any{
				"name": "certificates.cert-manager.io",
				"managedFields": []any{
					map[string]any{"manager": "helm"},
				},
			},
			"spec": map[string]any{
				"group": "cert-manager.io",
				"names": map[string]any{
					"kind":     "Certificate",
					"plural":   "certificates",
					"singular": "certificate",
				},
				"scope": "Namespaced",
				"conversion": map[string]any{
					"strategy": "Webhook",
					"webhook": map[string]any{
						"clientConfig": map[string]any{
							"caBundle": "LS0tLS1CRUdJTi...a 4KB base64 blob...",
							"service":  map[string]any{"name": "cert-manager-webhook"},
						},
					},
				},
				"versions": []any{
					map[string]any{
						"name":    "v1",
						"served":  true,
						"storage": true,
						"schema": map[string]any{
							"openAPIV3Schema": map[string]any{
								"description": "A 50KB blob describing every property of a Certificate...",
								"properties": map[string]any{
									"spec": map[string]any{"type": "object"},
								},
							},
						},
						"additionalPrinterColumns": []any{
							map[string]any{"name": "Ready", "jsonPath": ".status.conditions[?(@.type=='Ready')].status"},
						},
					},
					map[string]any{
						"name":   "v1alpha1",
						"served": false,
						"schema": map[string]any{"openAPIV3Schema": map[string]any{}},
					},
				},
			},
		},
	}

	out, err := DropUnstructuredManagedFields(u)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	got := out.(*unstructured.Unstructured)

	// managedFields gone
	if _, found, _ := unstructured.NestedSlice(got.Object, "metadata", "managedFields"); found {
		t.Error("managedFields should be stripped on CRDs")
	}

	// Conversion gone (caBundle lives inside — would leak into cache otherwise)
	if _, found, _ := unstructured.NestedMap(got.Object, "spec", "conversion"); found {
		t.Error("spec.conversion should be stripped on CRDs")
	}

	// Versions still there but schema stripped from each
	versions, found, _ := unstructured.NestedSlice(got.Object, "spec", "versions")
	if !found {
		t.Fatal("spec.versions should be preserved (list-view column hint)")
	}
	if len(versions) != 2 {
		t.Errorf("expected 2 versions, got %d", len(versions))
	}
	for i, v := range versions {
		vm := v.(map[string]any)
		if _, ok := vm["schema"]; ok {
			t.Errorf("versions[%d].schema should be stripped, got %v", i, vm["schema"])
		}
	}

	// Identity fields preserved — these are what fleet aggregation and
	// Radar's own resource list rely on.
	v0 := versions[0].(map[string]any)
	if v0["name"] != "v1" {
		t.Errorf("versions[0].name should be preserved, got %v", v0["name"])
	}
	if v0["served"] != true {
		t.Errorf("versions[0].served should be preserved, got %v", v0["served"])
	}
	if v0["storage"] != true {
		t.Errorf("versions[0].storage should be preserved, got %v", v0["storage"])
	}
	if _, ok := v0["additionalPrinterColumns"]; !ok {
		t.Error("versions[0].additionalPrinterColumns should be preserved (drives list-view columns)")
	}

	group, _, _ := unstructured.NestedString(got.Object, "spec", "group")
	if group != "cert-manager.io" {
		t.Errorf("spec.group should be preserved, got %q", group)
	}
	names, _, _ := unstructured.NestedMap(got.Object, "spec", "names")
	if names["kind"] != "Certificate" {
		t.Errorf("spec.names should be preserved, got %v", names)
	}
	scope, _, _ := unstructured.NestedString(got.Object, "spec", "scope")
	if scope != "Namespaced" {
		t.Errorf("spec.scope should be preserved, got %q", scope)
	}
}

func TestDropUnstructuredManagedFields_NonUnstructuredInput(t *testing.T) {
	// Defensive: transform should be a no-op (not error) on unexpected input.
	// A transform error is fatal for the informer — we'd rather leak a
	// typed object than halt a watch.
	type foo struct{ Name string }
	in := &foo{Name: "x"}

	out, err := DropUnstructuredManagedFields(in)
	if err != nil {
		t.Fatalf("should not error on unexpected input type: %v", err)
	}
	if out != in {
		t.Error("should return input unchanged")
	}
}

func TestStripUnstructuredFields_StripsLastAppliedForResponses(t *testing.T) {
	u := &unstructured.Unstructured{
		Object: map[string]any{
			"metadata": map[string]any{
				"managedFields": []any{map[string]any{"manager": "kubectl"}},
				"annotations": map[string]any{
					"kubectl.kubernetes.io/last-applied-configuration": "{desired manifest}",
					"description": "keep me",
				},
			},
		},
	}
	got := StripUnstructuredFields(u)
	if _, found, _ := unstructured.NestedSlice(got.Object, "metadata", "managedFields"); found {
		t.Fatal("managedFields should be stripped")
	}
	annotations := got.GetAnnotations()
	if _, ok := annotations["kubectl.kubernetes.io/last-applied-configuration"]; ok {
		t.Fatalf("last-applied should be stripped from outward responses, got %v", annotations)
	}
	if annotations["description"] != "keep me" {
		t.Fatalf("other annotations should be preserved, got %v", annotations)
	}
}

func TestStripUnstructuredFieldsPreserveLastApplied_ForDrift(t *testing.T) {
	u := &unstructured.Unstructured{
		Object: map[string]any{
			"metadata": map[string]any{
				"managedFields": []any{map[string]any{"manager": "kubectl"}},
				"annotations": map[string]any{
					"kubectl.kubernetes.io/last-applied-configuration": "{desired manifest}",
				},
			},
		},
	}
	got := StripUnstructuredFieldsPreserveLastApplied(u)
	if _, found, _ := unstructured.NestedSlice(got.Object, "metadata", "managedFields"); found {
		t.Fatal("managedFields should be stripped")
	}
	if got.GetAnnotations()["kubectl.kubernetes.io/last-applied-configuration"] != "{desired manifest}" {
		t.Fatalf("last-applied should be preserved for drift, got %v", got.GetAnnotations())
	}
}

func TestDropUnstructuredManagedFields_CRDWithoutVersions(t *testing.T) {
	// Edge: a minimal CRD object (e.g. mid-reconcile) might have no
	// spec.versions yet. Transform must not panic.
	u := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "apiextensions.k8s.io/v1",
			"kind":       "CustomResourceDefinition",
			"metadata":   map[string]any{"name": "brand-new.example.com"},
			"spec":       map[string]any{"group": "example.com"},
		},
	}

	out, err := DropUnstructuredManagedFields(u)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if out == nil {
		t.Fatal("expected unchanged object, got nil")
	}
}

// TestDropManagedFields_TypedAsymmetricAnnotationHandling pins the intentional
// asymmetry between DropManagedFields (typed cache transform) and
// DropUnstructuredManagedFields (dynamic cache transform). The dynamic path
// preserves kubectl.kubernetes.io/last-applied-configuration for GitOps drift
// detection; the typed path strips it because typed-cache objects are not
// the path drift detection reads from.
//
// Both transforms remove managedFields. The mismatch is intentional. A
// "consistency cleanup" PR that aligned them in either direction would
// silently break one feature (drift) or regress memory (the strip exists
// for a reason); this test documents the contract so the next maintainer
// can see what's load-bearing.
func TestDropManagedFields_TypedStripsLastAppliedConfig(t *testing.T) {
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "x",
			Namespace: "default",
			Annotations: map[string]string{
				"kubectl.kubernetes.io/last-applied-configuration": "{blob}",
				"description": "keep me",
			},
			ManagedFields: []metav1.ManagedFieldsEntry{{Manager: "kubectl"}},
		},
	}
	out, err := DropManagedFields(dep)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	got := out.(*appsv1.Deployment)
	if len(got.ManagedFields) != 0 {
		t.Errorf("managedFields should be stripped, got %d entries", len(got.ManagedFields))
	}
	if _, present := got.Annotations["kubectl.kubernetes.io/last-applied-configuration"]; present {
		t.Errorf("typed path must strip last-applied-configuration (asymmetric with unstructured path); got %v", got.Annotations)
	}
	if got.Annotations["description"] != "keep me" {
		t.Errorf("other annotations should survive, got %v", got.Annotations)
	}
}

// Every typed kind loses last-applied, including the RBAC and policy kinds the
// cache serves to the RBAC views.
func TestDropManagedFields_TypedStripsLastAppliedFromEveryKind(t *testing.T) {
	meta := func() metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: "x", Namespace: "default", Annotations: map[string]string{
			"kubectl.kubernetes.io/last-applied-configuration": "{blob}",
			"description": "keep me",
		}}
	}
	for _, obj := range []metav1.Object{
		&corev1.Pod{ObjectMeta: meta()},
		&rbacv1.ClusterRole{ObjectMeta: meta()},
		&rbacv1.RoleBinding{ObjectMeta: meta()},
		&networkingv1.NetworkPolicy{ObjectMeta: meta()},
		&corev1.ResourceQuota{ObjectMeta: meta()},
	} {
		out, err := DropManagedFields(obj)
		if err != nil {
			t.Fatal(err)
		}
		annotations := out.(metav1.Object).GetAnnotations()
		if _, present := annotations["kubectl.kubernetes.io/last-applied-configuration"]; present {
			t.Errorf("%T kept last-applied", obj)
		}
		if annotations["description"] != "keep me" {
			t.Errorf("%T lost other annotations: %v", obj, annotations)
		}
	}
}

func TestDropManagedFields_EventKeepsEventsAPITimes(t *testing.T) {
	first := metav1.NewMicroTime(metav1.Now().Add(-3600e9))
	last := metav1.NewMicroTime(metav1.Now().Time)
	out, err := DropManagedFields(&corev1.Event{
		EventTime: first,
		Series:    &corev1.EventSeries{Count: 4, LastObservedTime: last},
	})
	if err != nil {
		t.Fatal(err)
	}
	ev := out.(*corev1.Event)
	if !ev.EventTime.Equal(&first) || ev.Series == nil || !ev.Series.LastObservedTime.Equal(&last) {
		t.Fatalf("event times stripped: eventTime=%v series=%+v", ev.EventTime, ev.Series)
	}
}

func TestDropManagedFields_EventKeepsRelatedSubject(t *testing.T) {
	related := &corev1.ObjectReference{APIVersion: "v1", Kind: "Pod", Namespace: "apps", Name: "worker", UID: "related-uid"}
	out, err := DropManagedFields(&corev1.Event{Related: related})
	if err != nil {
		t.Fatal(err)
	}
	got := out.(*corev1.Event).Related
	if got == nil || *got != *related {
		t.Fatalf("related Event subject stripped: %+v", got)
	}
}

func helmReleaseSecretForTest(payload []byte) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "sh.helm.release.v1.web.v3",
			Namespace: "apps",
			Labels:    map[string]string{"owner": "helm", "name": "web", "status": "deployed", "version": "3"},
		},
		Type: HelmReleaseSecretType,
		Data: map[string][]byte{"release": payload},
	}
}

func TestDropManagedFields_HelmReleaseSecretKeepsDigestNotPayload(t *testing.T) {
	payload := make([]byte, 300_000)
	secret := helmReleaseSecretForTest(payload)

	// Watch-list informers run the transform twice on objects present at
	// startup, so a second pass must leave the same result.
	var digest []byte
	for pass := 1; pass <= 2; pass++ {
		out, err := DropManagedFields(secret)
		if err != nil {
			t.Fatalf("pass %d: unexpected err: %v", pass, err)
		}
		got := out.(*corev1.Secret)
		value, ok := got.Data["release"]
		if !ok {
			t.Fatalf("pass %d: release key dropped; key counts would change", pass)
		}
		if len(value) > 100 {
			t.Fatalf("pass %d: release payload kept in cache (%d bytes)", pass, len(value))
		}
		if pass == 1 {
			digest = append([]byte(nil), value...)
		} else if string(value) != string(digest) {
			t.Fatalf("second pass changed the digest: %q -> %q", digest, value)
		}
		if got.Labels["status"] != "deployed" {
			t.Fatalf("pass %d: labels changed: %v", pass, got.Labels)
		}
	}

	// A rewrite with a different payload must still compare as changed.
	other, _ := DropManagedFields(helmReleaseSecretForTest(append(payload[:len(payload):len(payload)], 1)))
	if string(other.(*corev1.Secret).Data["release"]) == string(digest) {
		t.Fatal("different payloads produced the same cached value")
	}
}

func TestWithoutHelmReleaseValues(t *testing.T) {
	out, _ := DropManagedFields(helmReleaseSecretForTest([]byte("payload")))
	cached := out.(*corev1.Secret)
	served := WithoutHelmReleaseValues(cached)
	if value, ok := served.Data["release"]; !ok || value != nil {
		t.Fatalf("served release = %q (present %v), want key with no value", value, ok)
	}
	if len(cached.Data["release"]) == 0 {
		t.Fatal("WithoutHelmReleaseValues modified the cached object")
	}

	opaque := &corev1.Secret{Type: corev1.SecretTypeOpaque, Data: map[string][]byte{"k": []byte("v")}}
	if WithoutHelmReleaseValues(opaque) != opaque {
		t.Fatal("an ordinary Secret was copied or changed")
	}
}

func TestDropManagedFields_OtherSecretsKeepValues(t *testing.T) {
	for _, secretType := range []corev1.SecretType{corev1.SecretTypeOpaque, corev1.SecretTypeTLS, corev1.SecretTypeDockerConfigJson, "helm.sh/release.v2"} {
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "s", Namespace: "apps"},
			Type:       secretType,
			Data:       map[string][]byte{"key": []byte("value")},
		}
		out, err := DropManagedFields(secret)
		if err != nil {
			t.Fatalf("%s: unexpected err: %v", secretType, err)
		}
		if got := string(out.(*corev1.Secret).Data["key"]); got != "value" {
			t.Fatalf("%s: value = %q, want it kept", secretType, got)
		}
	}
}

// A Longhorn Engine keeps what Radar reads (replica modes and addresses,
// rebuild progress) and loses the per-snapshot and per-operation maps that
// make it large and churn on every snapshot or backup.
func TestDropUnstructuredManagedFields_LonghornEngine(t *testing.T) {
	engine := func(apiVersion string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": apiVersion, "kind": "Engine",
			"metadata": map[string]any{"name": "pvc-1-e-0", "namespace": "longhorn-system"},
			"spec":     map[string]any{"volumeName": "pvc-1", "active": true},
			"status": map[string]any{
				"currentState":             "running",
				"replicaModeMap":           map[string]any{"r1": "RW"},
				"currentReplicaAddressMap": map[string]any{"r1": "10.0.0.1:10000"},
				"rebuildStatus":            map[string]any{"10.0.0.1:10000": map[string]any{"progress": int64(40)}},
				"snapshots":                map[string]any{"s1": map[string]any{"name": "s1"}},
				"backupStatus":             map[string]any{"b1": map[string]any{}},
				"restoreStatus":            map[string]any{"r1": map[string]any{}},
				"purgeStatus":              map[string]any{"r1": map[string]any{}},
				"cloneStatus":              map[string]any{"r1": map[string]any{}},
				"replicaTransitionTimeMap": map[string]any{"r1": "2026-01-01T00:00:00Z"},
			},
		}}
	}
	out, err := DropUnstructuredManagedFields(engine("longhorn.io/v1beta2"))
	if err != nil {
		t.Fatal(err)
	}
	status := out.(*unstructured.Unstructured).Object["status"].(map[string]any)
	for _, kept := range []string{"currentState", "replicaModeMap", "currentReplicaAddressMap", "rebuildStatus"} {
		if _, ok := status[kept]; !ok {
			t.Errorf("status.%s was dropped", kept)
		}
	}
	for _, dropped := range []string{"snapshots", "backupStatus", "restoreStatus", "purgeStatus", "cloneStatus", "replicaTransitionTimeMap"} {
		if _, ok := status[dropped]; ok {
			t.Errorf("status.%s was kept", dropped)
		}
	}
	other, _ := DropUnstructuredManagedFields(engine("example.com/v1"))
	if _, ok := other.(*unstructured.Unstructured).Object["status"].(map[string]any)["snapshots"]; !ok {
		t.Error("an Engine of another group lost its status")
	}
}

// A Longhorn Node keeps its disks' capacity and conditions but not the
// per-replica scheduling maps; a core Node with the same fields is untouched.
func TestDropUnstructuredManagedFields_LonghornNode(t *testing.T) {
	node := func(apiVersion string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": apiVersion, "kind": "Node",
			"metadata": map[string]any{"name": "worker-1", "namespace": "longhorn-system"},
			"status": map[string]any{
				"diskStatus": map[string]any{
					"disk-1": map[string]any{
						"storageMaximum":        int64(100),
						"storageAvailable":      int64(60),
						"scheduledReplica":      map[string]any{"pvc-1-r-0": int64(10)},
						"scheduledBackingImage": map[string]any{"img": int64(5)},
					},
					"broken": "not-a-map",
				},
			},
		}}
	}
	out, err := DropUnstructuredManagedFields(node("longhorn.io/v1beta2"))
	if err != nil {
		t.Fatal(err)
	}
	disk := out.(*unstructured.Unstructured).Object["status"].(map[string]any)["diskStatus"].(map[string]any)["disk-1"].(map[string]any)
	for _, kept := range []string{"storageMaximum", "storageAvailable"} {
		if _, ok := disk[kept]; !ok {
			t.Errorf("diskStatus.disk-1.%s was dropped", kept)
		}
	}
	for _, dropped := range longhornDiskUnreadStatus {
		if _, ok := disk[dropped]; ok {
			t.Errorf("diskStatus.disk-1.%s was kept", dropped)
		}
	}
	core, _ := DropUnstructuredManagedFields(node("v1"))
	if _, ok := core.(*unstructured.Unstructured).Object["status"].(map[string]any)["diskStatus"].(map[string]any)["disk-1"].(map[string]any)["scheduledReplica"]; !ok {
		t.Error("a core Node lost a status field")
	}
	if _, err := DropUnstructuredManagedFields(&unstructured.Unstructured{Object: map[string]any{"apiVersion": "longhorn.io/v1beta2", "kind": "Node"}}); err != nil {
		t.Fatal(err)
	}
}

func trivySBOM(kind, apiVersion string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion, "kind": kind,
		"metadata": map[string]any{"name": "replicaset-api-api", "namespace": "default"},
		"report": map[string]any{
			"artifact": map[string]any{"repository": "library/api", "tag": "1.2"},
			"summary":  map[string]any{"componentsCount": int64(1), "dependenciesCount": int64(1)},
			"components": map[string]any{
				"bomFormat": "CycloneDX", "specVersion": "1.5",
				"components": []any{map[string]any{
					"name": "openssl", "version": "3.0.13", "type": "library",
					"purl":       "pkg:apk/alpine/openssl@3.0.13",
					"licenses":   []any{map[string]any{"license": map[string]any{"id": "Apache-2.0"}}},
					"bom-ref":    "pkg:apk/alpine/openssl@3.0.13",
					"properties": []any{map[string]any{"name": "aquasecurity:trivy:PkgType", "value": "alpine"}},
				}},
				"dependencies": []any{map[string]any{"ref": "root", "dependsOn": []any{"pkg:apk/alpine/openssl@3.0.13"}}},
			},
		},
	}}
}

func TestDropUnstructuredManagedFields_TrivySBOMReport(t *testing.T) {
	for _, kind := range []string{"SbomReport", "ClusterSbomReport"} {
		u := trivySBOM(kind, "aquasecurity.github.io/v1alpha1")
		// Watch-list informers run the transform twice on objects present at
		// startup.
		for range 2 {
			if _, err := DropUnstructuredManagedFields(u); err != nil {
				t.Fatal(err)
			}
		}
		if _, found, _ := unstructured.NestedFieldNoCopy(u.Object, "report", "components", "dependencies"); found {
			t.Errorf("%s kept the dependency graph", kind)
		}
		components, _, _ := unstructured.NestedSlice(u.Object, "report", "components", "components")
		component := components[0].(map[string]any)
		for _, dropped := range []string{"properties", "bom-ref"} {
			if _, ok := component[dropped]; ok {
				t.Errorf("%s component kept %s", kind, dropped)
			}
		}
		for _, kept := range []string{"name", "version", "type", "purl", "licenses"} {
			if _, ok := component[kept]; !ok {
				t.Errorf("%s component lost %s", kind, kept)
			}
		}
		if n, _, _ := unstructured.NestedInt64(u.Object, "report", "summary", "dependenciesCount"); n != 1 {
			t.Errorf("%s lost summary.dependenciesCount", kind)
		}
		if format, _, _ := unstructured.NestedString(u.Object, "report", "components", "bomFormat"); format != "CycloneDX" {
			t.Errorf("%s lost bomFormat", kind)
		}
	}

	other := trivySBOM("SbomReport", "example.com/v1")
	if _, err := DropUnstructuredManagedFields(other); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := unstructured.NestedFieldNoCopy(other.Object, "report", "components", "dependencies"); !found {
		t.Error("an SbomReport of another group lost its dependency graph")
	}
}

// A kind the transform trims must be read live, or its detail view and YAML
// silently miss fields.
func TestTransformOmitsFieldsCoversEveryTrimmedKind(t *testing.T) {
	cases := []struct {
		gvr schema.GroupVersionResource
		obj *unstructured.Unstructured
	}{
		{schema.GroupVersionResource{Group: "aquasecurity.github.io", Version: "v1alpha1", Resource: "sbomreports"}, trivySBOM("SbomReport", "aquasecurity.github.io/v1alpha1")},
		{schema.GroupVersionResource{Group: "aquasecurity.github.io", Version: "v1alpha1", Resource: "clustersbomreports"}, trivySBOM("ClusterSbomReport", "aquasecurity.github.io/v1alpha1")},
		{schema.GroupVersionResource{Group: "longhorn.io", Version: "v1beta2", Resource: "engines"}, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "longhorn.io/v1beta2", "kind": "Engine",
			"metadata": map[string]any{"name": "e"}, "status": map[string]any{"snapshots": map[string]any{"s1": map[string]any{}}},
		}}},
		{schema.GroupVersionResource{Group: "longhorn.io", Version: "v1beta2", Resource: "nodes"}, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "longhorn.io/v1beta2", "kind": "Node",
			"metadata": map[string]any{"name": "worker-1", "namespace": "longhorn-system"},
			"status": map[string]any{"diskStatus": map[string]any{"disk-1": map[string]any{
				"storageMaximum": int64(100), "scheduledReplica": map[string]any{"pvc-1-r-0": int64(10)},
			}}},
		}}},
		{schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterconfigurations"}, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterConfiguration",
			"metadata": map[string]any{"name": "sveltos--a"},
			"status": map[string]any{"profileResources": []any{map[string]any{"Features": []any{map[string]any{
				"charts": []any{map[string]any{"releaseName": "r", "repoURL": "https://token@charts.example.com"}},
			}}}}},
		}}},
		{schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
			"metadata": map[string]any{"name": "widgets.example.com"},
			"spec":     map[string]any{"conversion": map[string]any{"strategy": "None"}},
		}}},
		{schema.GroupVersionResource{Group: "aquasecurity.github.io", Version: "v1alpha1", Resource: "vulnerabilityreports"}, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "aquasecurity.github.io/v1alpha1", "kind": "VulnerabilityReport",
			"metadata": map[string]any{"name": "vr-1", "namespace": "default"},
			"report": map[string]any{
				"vulnerabilities": []any{
					map[string]any{"vulnerabilityID": "CVE-2026-1", "severity": "HIGH", "links": []any{"https://example.com"}},
				},
			},
		}}},
		{schema.GroupVersionResource{Group: "wgpolicyk8s.io", Version: "v1alpha2", Resource: "policyreports"}, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "wgpolicyk8s.io/v1alpha2", "kind": "PolicyReport",
			"metadata": map[string]any{"name": "polr-1", "namespace": "default"},
			"results": []any{
				map[string]any{"policy": "p1", "rule": "r1", "result": "pass", "scored": true, "properties": map[string]any{"process": "bg"}},
			},
		}}},
		{schema.GroupVersionResource{Group: "openreports.io", Version: "v1alpha1", Resource: "reports"}, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "openreports.io/v1alpha1", "kind": "Report",
			"metadata": map[string]any{"name": "rep-1", "namespace": "default"},
			"results": []any{
				map[string]any{"policy": "p1", "rule": "r1", "result": "fail", "timestamp": map[string]any{"seconds": int64(1)}},
			},
		}}},
	}
	cases = append(cases, struct {
		gvr schema.GroupVersionResource
		obj *unstructured.Unstructured
	}{schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "workflows"}, finishedWorkflow()})
	for _, tc := range cases {
		before := tc.obj.DeepCopy()
		if _, err := DropUnstructuredManagedFields(tc.obj); err != nil {
			t.Fatal(err)
		}
		if equality.Semantic.DeepEqual(before.Object, tc.obj.Object) {
			t.Fatalf("%s: fixture is not trimmed by the transform", tc.gvr.Resource)
		}
		if !TransformOmitsFields(tc.gvr) {
			t.Errorf("%s is trimmed by the transform but TransformOmitsFields says it is whole", tc.gvr.Resource)
		}
	}
	if TransformOmitsFields(schema.GroupVersionResource{Group: "aquasecurity.github.io", Version: "v1alpha1", Resource: "configauditreports"}) {
		t.Error("configauditreports are cached whole")
	}
	if TransformOmitsFields(schema.GroupVersionResource{Group: "reports.kyverno.io", Version: "v1", Resource: "ephemeralreports"}) {
		t.Error("ephemeralreports are cached whole")
	}
}

func TestDropUnstructuredManagedFields_TrivyVulnerabilityReportKeptKeys(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "aquasecurity.github.io/v1alpha1",
		"kind":       "VulnerabilityReport",
		"metadata":   map[string]any{"name": "vr-1", "namespace": "default"},
		"report": map[string]any{
			"vulnerabilities": []any{
				map[string]any{
					"vulnerabilityID":  "CVE-2026-1",
					"severity":         "HIGH",
					"resource":         "openssl",
					"installedVersion": "1.1",
					"fixedVersion":     "1.2",
					"title":            "OpenSSL issue",
					"primaryLink":      "https://avd.aquasec.com/nvd/cve-2026-1",
					"packageType":      "debian",
					"packagePURL":      "pkg:deb/debian/openssl@1.1",
					"publishedDate":    "2026-01-01T00:00:00Z",
					"lastModifiedDate": "2026-01-02T00:00:00Z",
					"score":            float64(7.5),
					"cvsssource":       "nvd",
					"description":      "long prose description",
					"links":            []any{"https://example.com"},
					"target":           "usr/lib/openssl",
					"cvss":             map[string]any{"nvd": map[string]any{"V3Score": float64(7.5), "V3Vector": "CVSS:3.1/AV:N"}},
				},
			},
		},
	}}

	if _, err := DropUnstructuredManagedFields(u); err != nil {
		t.Fatal(err)
	}
	vulns := u.Object["report"].(map[string]any)["vulnerabilities"].([]any)
	got := vulns[0].(map[string]any)
	for _, kept := range trivyVulnerabilityKeptKeys {
		if _, ok := got[kept]; !ok {
			t.Errorf("kept key %q was dropped", kept)
		}
	}
	for _, dropped := range []string{"description", "links", "target", "cvss"} {
		if _, ok := got[dropped]; ok {
			t.Errorf("dropped key %q was retained", dropped)
		}
	}
}

func TestDropManagedFields_NodeImagesTLSKeyAndHistoricalReplicaSet(t *testing.T) {
	// Node strips Status.Images while preserving VolumesAttached and VolumesInUse.
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		Status: corev1.NodeStatus{
			Images:          []corev1.ContainerImage{{Names: []string{"nginx:latest"}}},
			VolumesInUse:    []corev1.UniqueVolumeName{"vol-1"},
			VolumesAttached: []corev1.AttachedVolume{{Name: "vol-1"}},
		},
	}
	out, err := DropManagedFields(node)
	if err != nil {
		t.Fatal(err)
	}
	gotNode := out.(*corev1.Node)
	if len(gotNode.Status.Images) != 0 {
		t.Fatalf("expected node images stripped, got %+v", gotNode.Status.Images)
	}
	if len(gotNode.Status.VolumesInUse) != 1 || len(gotNode.Status.VolumesAttached) != 1 {
		t.Fatalf("expected node volume status preserved, got %+v", gotNode.Status)
	}

	// TLS Secret digests large tls.key (>256B) while keeping tls.crt intact.
	bigKey := make([]byte, 512)
	for i := range bigKey {
		bigKey[i] = 'k'
	}
	tlsSec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "web-tls", Namespace: "default"},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{"tls.crt": []byte("CERT-DATA"), "tls.key": bigKey},
	}
	out, _ = DropManagedFields(tlsSec)
	gotTLS := out.(*corev1.Secret)
	if string(gotTLS.Data["tls.crt"]) != "CERT-DATA" {
		t.Fatalf("tls.crt modified: %q", gotTLS.Data["tls.crt"])
	}
	if !HasDigestedSecretValues(gotTLS) || string(gotTLS.Data["tls.key"]) == string(bigKey) {
		t.Fatalf("large tls.key should be digested")
	}
	servedTLS := WithoutHelmReleaseValues(gotTLS)
	if servedTLS.Data["tls.key"] != nil || string(servedTLS.Data["tls.crt"]) != "CERT-DATA" {
		t.Fatalf("WithoutHelmReleaseValues should blank tls.key and preserve tls.crt")
	}

	// Small TLS key (<=256B) stays inline.
	smallTLS := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "small-tls", Namespace: "default"},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{"tls.crt": []byte("CERT"), "tls.key": []byte("short")},
	}
	out, _ = DropManagedFields(smallTLS)
	if HasDigestedSecretValues(out.(*corev1.Secret)) {
		t.Fatal("small tls.key should not be digested")
	}

	// Scaled-to-zero Deployment-owned ReplicaSet trims heavy runtime fields.
	zero := int32(0)
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: "app-old", Namespace: "default",
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "app"}},
		},
		Spec: appsv1.ReplicaSetSpec{
			Replicas: &zero,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					ServiceAccountName: "app-sa",
					Containers: []corev1.Container{{
						Name:  "app",
						Image: "app:v1",
						Args:  []string{"--verbose"},
						Env: []corev1.EnvVar{
							{Name: "PLAIN", Value: "plain-val"},
							{Name: "FROM_CM", ValueFrom: &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "cfg"}, Key: "k"}}},
						},
						LivenessProbe: &corev1.Probe{InitialDelaySeconds: 10},
					}},
					Volumes: []corev1.Volume{
						{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
						{Name: "cfg", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "cfg"}}}},
					},
				},
			},
		},
	}
	out, _ = DropManagedFields(rs)
	gotRS := out.(*appsv1.ReplicaSet)
	c := gotRS.Spec.Template.Spec.Containers[0]
	if c.Name != "app" || c.Image != "app:v1" || c.LivenessProbe != nil || len(c.Args) != 0 || len(c.Env) != 1 || c.Env[0].Name != "FROM_CM" {
		t.Fatalf("unexpected trimmed RS container: %+v", c)
	}
	if len(gotRS.Spec.Template.Spec.Volumes) != 1 || gotRS.Spec.Template.Spec.Volumes[0].Name != "cfg" {
		t.Fatalf("expected only ConfigMap volume kept, got %+v", gotRS.Spec.Template.Spec.Volumes)
	}

	// Argo Rollout-owned scaled-to-zero ReplicaSet must stay intact.
	rolloutRS := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: "ro-old", Namespace: "default",
			OwnerReferences: []metav1.OwnerReference{{Kind: "Rollout", Name: "ro"}},
		},
		Spec: appsv1.ReplicaSetSpec{
			Replicas: &zero,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "app", Image: "app:v1", Args: []string{"--keep"}}},
				},
			},
		},
	}
	out, _ = DropManagedFields(rolloutRS)
	if len(out.(*appsv1.ReplicaSet).Spec.Template.Spec.Containers[0].Args) != 1 {
		t.Fatal("Rollout-owned ReplicaSet should not be trimmed")
	}
}

func finishedWorkflow() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Workflow",
		"metadata": map[string]any{"name": "build-1", "namespace": "ci"},
		"spec":     map[string]any{"workflowTemplateRef": map[string]any{"name": "build"}},
		"status": map[string]any{
			"phase": "Failed", "progress": "1/2", "startedAt": "2026-01-01T00:00:00Z", "message": "child failed",
			"nodes": map[string]any{
				"build-1":   map[string]any{"type": "DAG", "phase": "Failed", "children": []any{"build-1-a", "build-1-b"}},
				"build-1-a": map[string]any{"type": "Pod", "phase": "Succeeded", "displayName": "checkout", "templateName": "step", "outputs": map[string]any{"exitCode": "0"}},
				"build-1-b": map[string]any{"type": "Pod", "phase": "Failed", "message": "exit code 1", "hostNodeName": "n1"},
			},
			"conditions":                  []any{map[string]any{"type": "Completed", "status": "True"}},
			"storedTemplates":             map[string]any{"namespaced/build/step": map[string]any{"name": "step"}},
			"taskResultsCompletionStatus": map[string]any{"build-1-a": true, "build-1-b": true},
			"resourcesDuration":           map[string]any{"cpu": int64(3)},
			"storedWorkflowTemplateSpec": map[string]any{
				"entrypoint": "main",
				"templates": []any{
					map[string]any{"name": "main", "dag": map[string]any{"tasks": []any{}}},
					map[string]any{"name": "step", "container": map[string]any{"image": "busybox:1.36", "args": []any{"echo hi"}}},
				},
			},
		},
	}}
}

func TestDropUnstructuredManagedFields_WorkflowKeepsWhatCacheReadersUse(t *testing.T) {
	u := finishedWorkflow()
	spec := u.DeepCopy().Object["spec"]
	want := map[string]any{
		"phase": "Failed", "progress": "1/2", "startedAt": "2026-01-01T00:00:00Z", "message": "child failed",
		"conditions": []any{map[string]any{"type": "Completed", "status": "True"}},
		"nodes": map[string]any{
			"build-1-a": map[string]any{"type": "Pod", "phase": "Succeeded"},
			"build-1-b": map[string]any{"type": "Pod", "phase": "Failed", "message": "exit code 1", "hostNodeName": "n1"},
		},
		"storedWorkflowTemplateSpec": map[string]any{"templates": []any{
			map[string]any{"container": map[string]any{"image": "busybox:1.36"}},
		}},
	}
	// Informers can transform an object twice.
	for range 2 {
		if _, err := DropUnstructuredManagedFields(u); err != nil {
			t.Fatal(err)
		}
		if got := u.Object["status"]; !equality.Semantic.DeepEqual(got, want) {
			t.Fatalf("status = %v, want %v", got, want)
		}
		if !equality.Semantic.DeepEqual(u.Object["spec"], spec) {
			t.Fatalf("spec changed: %v", u.Object["spec"])
		}
	}

	pending := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Workflow", "metadata": map[string]any{"name": "new"},
	}}
	if _, err := DropUnstructuredManagedFields(pending); err != nil {
		t.Fatal(err)
	}

	// The UI takes a stored spec, when there is one, for the spec that ran.
	noImage := finishedWorkflow()
	noImage.Object["status"].(map[string]any)["storedWorkflowTemplateSpec"] = map[string]any{"entrypoint": "main"}
	if _, err := DropUnstructuredManagedFields(noImage); err != nil {
		t.Fatal(err)
	}
	if stored, found := noImage.Object["status"].(map[string]any)["storedWorkflowTemplateSpec"]; found {
		t.Fatalf("kept a stored spec with no image in it: %v", stored)
	}

	other := finishedWorkflow()
	other.SetAPIVersion("chaos-mesh.org/v1alpha1")
	before := other.DeepCopy()
	if _, err := DropUnstructuredManagedFields(other); err != nil {
		t.Fatal(err)
	}
	if !equality.Semantic.DeepEqual(before.Object, other.Object) {
		t.Fatal("another group's Workflow was trimmed")
	}
}

// Cached Workflows point at the same step records, so nothing may write to
// them. Interning replaces a string with its table's copy, the same text at
// another address, so only the addresses show that it wrote.
func TestWorkflowStepRecordsAreNeverWrittenTo(t *testing.T) {
	addresses := func() []*byte {
		var out []*byte
		for _, phase := range slices.Sorted(maps.Keys(workflowSteps)) {
			for _, key := range []string{"type", "phase"} {
				out = append(out, unsafe.StringData(workflowSteps[phase][key].(string)))
			}
		}
		return out
	}
	before := addresses()
	// Decoded, as from the API server: a string built in code can sit at the
	// same address as the record's.
	raw, err := json.Marshal(finishedWorkflow().Object)
	if err != nil {
		t.Fatal(err)
	}
	for range 50 {
		// A table writes to a map only when it first replaces a string.
		interners := newUnstructuredInterners()
		for range 3 {
			u := &unstructured.Unstructured{}
			if err := u.UnmarshalJSON(raw); err != nil {
				t.Fatal(err)
			}
			if _, err := dropUnstructuredManagedFields(u, interners, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !slices.Equal(before, addresses()) {
		t.Error("interning wrote to the shared step records")
	}
}
