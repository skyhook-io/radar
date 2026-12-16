package resourceactions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

type digestVectorFile struct {
	Version int            `json:"version"`
	Vectors []digestVector `json:"vectors"`
}

type digestVector struct {
	Name          string      `json:"name"`
	Input         DigestInput `json:"input"`
	CanonicalJSON string      `json:"canonicalJson"`
	Digest        string      `json:"digest"`
}

func TestDigestGoldenVectors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "pkg", "resourceactions", "testdata", "digest_vectors.json"))
	if err != nil {
		t.Fatalf("read digest_vectors.json: %v", err)
	}
	var file digestVectorFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("unmarshal digest_vectors.json: %v", err)
	}
	if file.Version != pkgactions.ContractVersion || len(file.Vectors) == 0 {
		t.Fatalf("invalid vector file: version=%d count=%d", file.Version, len(file.Vectors))
	}

	byName := make(map[string]string, len(file.Vectors))
	for _, vec := range file.Vectors {
		t.Run(vec.Name, func(t *testing.T) {
			canonical, err := CanonicalJSON(vec.Input)
			if err != nil {
				t.Fatalf("CanonicalJSON: %v", err)
			}
			if string(canonical) != vec.CanonicalJSON {
				t.Errorf("canonical mismatch:\n got: %s\nwant: %s", canonical, vec.CanonicalJSON)
			}
			digest, err := ComputeDigest(vec.Input)
			if err != nil {
				t.Fatalf("ComputeDigest: %v", err)
			}
			if digest != vec.Digest {
				t.Errorf("digest = %q, want %q", digest, vec.Digest)
			}
		})
		byName[vec.Name] = vec.Digest
	}
	if byName["pod_evict_core_group"] == "" || byName["pod_evict_pending_bypasses_pdb"] == "" ||
		byName["pod_evict_core_group"] == byName["pod_evict_pending_bypasses_pdb"] {
		t.Fatalf("expected distinct Pod eviction golden digests for Running vs Pending: %+v", byName)
	}
	if byName["node_cordon_cluster_scope"] == "" {
		t.Fatalf("missing cluster-scoped Node cordon golden digest vector: %+v", byName)
	}
}

func TestCanonicalJSONAndDigestInvariants(t *testing.T) {
	// Key ordering and numeric type normalization do not change canonical JSON.
	a := map[string]any{"b": int32(3), "a": "<tag>&", "nested": map[string]any{"z": true, "m": nil}}
	b := map[string]any{"nested": map[string]any{"m": nil, "z": true}, "a": "<tag>&", "b": float64(3)}
	ca, err := CanonicalJSON(a)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := CanonicalJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"a":"<tag>&","b":3,"nested":{"m":null,"z":true}}`
	if string(ca) != want || string(cb) != want {
		t.Fatalf("canonical mismatch: a=%s b=%s want=%s", ca, cb, want)
	}

	// Null vs omitted is distinct.
	withNull, _ := CanonicalJSON(map[string]any{"k": nil})
	omitted, _ := CanonicalJSON(map[string]any{})
	if string(withNull) == string(omitted) {
		t.Fatalf("null and omitted produced identical canonical JSON: %s", withNull)
	}

	// Any material patch difference changes the digest; display fields do not.
	base := DigestInput{
		Version:       1,
		ActionID:      "apps/Deployment/scale",
		ActionVersion: 1,
		Target:        DigestTarget{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "checkout", UID: "uid-1", APIVersion: "apps/v1"},
		Parameters:    map[string]any{"replicas": int32(5)},
		Changes: []pkgactions.Change{{
			Object:     pkgactions.ObjectRef{APIVersion: "apps/v1", Kind: "Deployment", Namespace: "shop", Name: "checkout", UID: "uid-1"},
			ChangeType: pkgactions.ChangeTypeUpdate,
			Deltas:     []pkgactions.Delta{{Path: "/spec/replicas", Before: int64(2), After: int64(5)}},
		}},
	}
	baseDigest, err := ComputeDigest(base)
	if err != nil {
		t.Fatal(err)
	}
	sameNum := base
	sameNum.Parameters = map[string]any{"replicas": float64(5)}
	sameNum.Changes = []pkgactions.Change{{
		Object:     base.Changes[0].Object,
		ChangeType: pkgactions.ChangeTypeUpdate,
		Deltas:     []pkgactions.Delta{{Path: "/spec/replicas", Before: json.Number("2"), After: json.Number("5")}},
	}}
	if d, _ := ComputeDigest(sameNum); d != baseDigest {
		t.Fatalf("numeric representation changed digest: %s != %s", d, baseDigest)
	}

	diffBefore := base
	diffBefore.Changes = []pkgactions.Change{{
		Object:     base.Changes[0].Object,
		ChangeType: pkgactions.ChangeTypeUpdate,
		Deltas:     []pkgactions.Delta{{Path: "/spec/replicas", Before: int64(3), After: int64(5)}},
	}}
	if d, _ := ComputeDigest(diffBefore); d == baseDigest {
		t.Fatal("changing before-value did not change digest")
	}

	diffTargetUID := base
	diffTargetUID.Target.UID = "uid-2"
	if d, _ := ComputeDigest(diffTargetUID); d == baseDigest {
		t.Fatal("changing target UID did not change digest")
	}

	diffUnstructured := base
	diffUnstructured.Inputs = map[string]any{"template": map[string]any{"customField": "a"}}
	d1, _ := ComputeDigest(diffUnstructured)
	diffUnstructured.Inputs = map[string]any{"template": map[string]any{"customField": "b"}}
	d2, _ := ComputeDigest(diffUnstructured)
	if d1 == d2 || d1 == baseDigest {
		t.Fatal("unstructured input change did not change digest")
	}
}

func TestStrictDecodeAndValidation(t *testing.T) {
	for _, bad := range []string{
		"", "null", "[]",
		`{"target":{"namespace":"prod","name":"web"}}{"x":1}`,
		`{"target":{"namespace":"prod","name":"web"}} 1`,
		`{"target":{"namespace":"prod","name":"web"}} null`,
		`{"target":{"namespace":"prod","name":"web"}}}`,
		`{"target":{"namespace":"prod","name":"web"}} trailing`,
		`{"target":{"namespace":"prod","name":"web"},"extra":1}`,
		`{"target":{"namespace":"prod","name":"web","kind":"Deployment"}}`,
		`{"target":{"namespace":"prod","name":"web"},"target":{"namespace":"prod","name":"web"}}`,
	} {
		var req pkgactions.PreviewRequest
		if err := UnmarshalStrictObject([]byte(bad), &req); err == nil {
			t.Errorf("UnmarshalStrictObject(%s) unexpectedly succeeded", bad)
		}
	}

	// Closed parameter decoders accept exact integral JSON spellings and reject non-integers, quoted values, unknown fields, and out-of-range values.
	for _, tc := range []struct {
		raw  string
		want int32
	}{
		{`{"replicas":3}`, 3},
		{`{"replicas":3.0}`, 3},
		{`{"replicas":1e2}`, 100},
		{`{"replicas":1.0e1}`, 10},
	} {
		if v, err := pkgactions.DecodeParameters(pkgactions.ActionDeploymentScale, json.RawMessage(tc.raw)); err != nil || v.(pkgactions.ScaleParams).Replicas != tc.want {
			t.Fatalf("DecodeParameters(scale, %s) = (%v, %v), want %d", tc.raw, v, err, tc.want)
		}
	}
	for _, bad := range []string{``, `{}`, `{"replicas":-1}`, `{"replicas":10001}`, `{"replicas":2.5}`, `{"replicas":1e-1}`, `{"replicas":"2"}`, `{"replicas":2,"extra":1}`, `{"replicas":2,"replicas":3}`} {
		if err := pkgactions.ValidateParameters(pkgactions.ActionDeploymentScale, json.RawMessage(bad)); err == nil {
			t.Errorf("ValidateParameters(scale, %s) unexpectedly succeeded", bad)
		}
	}
	for _, tc := range []struct {
		raw  string
		want int64
	}{
		{`{"revision":2}`, 2},
		{`{"revision":2.0}`, 2},
		{`{"revision":1e1}`, 10},
		{`{"revision":9007199254740991}`, 9007199254740991},
	} {
		if v, err := pkgactions.DecodeParameters(pkgactions.ActionDeploymentRollback, json.RawMessage(tc.raw)); err != nil || v.(pkgactions.RollbackParams).Revision != tc.want {
			t.Fatalf("DecodeParameters(rollback, %s) = (%v, %v), want %d", tc.raw, v, err, tc.want)
		}
	}
	for _, bad := range []string{``, `{}`, `{"revision":0}`, `{"revision":-1}`, `{"revision":1.5}`, `{"revision":9007199254740992}`, `{"revision":"2"}`, `{"revision":2,"extra":true}`, `{"revision":1,"revision":2}`} {
		if err := pkgactions.ValidateParameters(pkgactions.ActionDeploymentRollback, json.RawMessage(bad)); err == nil {
			t.Errorf("ValidateParameters(rollback, %s) unexpectedly succeeded", bad)
		}
	}
	for _, bad := range []string{`null`, `{"a":1}`, `[]`} {
		if err := pkgactions.ValidateParameters(pkgactions.ActionDeploymentPause, json.RawMessage(bad)); err == nil {
			t.Errorf("ValidateParameters(pause, %s) unexpectedly succeeded", bad)
		}
	}

	// Opaque precondition strict parser rejects unknown fields, trailing data, and malformed guard shapes.
	validDigest := "v1:sha256:" + strings.Repeat("a", 64)
	for _, badPre := range []string{
		`null`,
		`{"object":{"apiVersion":"apps/v1","kind":"Deployment","namespace":"prod","name":"web"},"strategy":"resource_version","uid":"u1","resourceVersion":"10"}{"x":1}`,
		`{"object":{"apiVersion":"apps/v1","kind":"Deployment","namespace":"prod","name":"web"},"strategy":"resource_version","uid":"u1","resourceVersion":"10","extra":true}`,
		`{"object":{"apiVersion":"apps/v1","kind":"Deployment","namespace":"prod","name":"web"},"strategy":"resource_version","uid":"u1"}`,
		`{"object":{"apiVersion":"apps/v1","kind":"Deployment","namespace":"prod","name":"web"},"strategy":"field_test","uid":"u1"}`,
		`{"object":{"apiVersion":"v1","kind":"Pod","namespace":"prod","name":"p1"},"strategy":"uid_only","uid":"u1","resourceVersion":"10"}`,
	} {
		fp := &pkgactions.FromPreview{
			Digest:        validDigest,
			ActionVersion: 1,
			APIVersion:    "apps/v1",
			Preconditions: []json.RawMessage{json.RawMessage(badPre)},
		}
		if _, err := ParseAndValidateFromPreview(fp); err == nil {
			t.Errorf("ParseAndValidateFromPreview accepted bad precondition: %s", badPre)
		}
	}
}
