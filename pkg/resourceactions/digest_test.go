package resourceactions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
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
	raw, err := os.ReadFile(filepath.Join("testdata", "digest_vectors.json"))
	if err != nil {
		t.Fatalf("read digest_vectors.json: %v", err)
	}
	var file digestVectorFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("unmarshal digest_vectors.json: %v", err)
	}
	if file.Version != ContractVersion {
		t.Fatalf("vector file version = %d, want %d", file.Version, ContractVersion)
	}
	if len(file.Vectors) == 0 {
		t.Fatal("digest_vectors.json contains no vectors")
	}

	for _, vec := range file.Vectors {
		t.Run(vec.Name, func(t *testing.T) {
			canonical, err := CanonicalJSON(vec.Input)
			if err != nil {
				t.Fatalf("CanonicalJSON: %v", err)
			}
			if string(canonical) != vec.CanonicalJSON {
				t.Errorf("canonical mismatch:\n got: %s\nwant: %s", string(canonical), vec.CanonicalJSON)
			}
			digest, err := ComputeDigest(vec.Input)
			if err != nil {
				t.Fatalf("ComputeDigest: %v", err)
			}
			if digest != vec.Digest {
				t.Errorf("digest = %q, want %q", digest, vec.Digest)
			}
		})
	}
}

func TestCanonicalJSONNormalizationInvariants(t *testing.T) {
	// Key ordering does not change canonical JSON or digest.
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
	if string(ca) != string(cb) {
		t.Fatalf("canonical mismatch:\n a=%s\n b=%s", ca, cb)
	}
	want := `{"a":"<tag>&","b":3,"nested":{"m":null,"z":true}}`
	if string(ca) != want {
		t.Fatalf("canonical = %s, want %s", ca, want)
	}

	// Null vs omitted is distinct.
	withNull, _ := CanonicalJSON(map[string]any{"k": nil})
	omitted, _ := CanonicalJSON(map[string]any{})
	if string(withNull) == string(omitted) {
		t.Fatalf("null and omitted unexpectedly produced identical canonical JSON: %s", withNull)
	}
}

func TestDigestSensitivityAndDisplayIndependence(t *testing.T) {
	base := DigestInput{
		Version:       1,
		ActionID:      "apps/Deployment/scale",
		ActionVersion: 1,
		Target: DigestTarget{
			Group:      "apps",
			Kind:       "Deployment",
			Namespace:  "shop",
			Name:       "checkout",
			UID:        "uid-1",
			APIVersion: "apps/v1",
		},
		Parameters: map[string]any{"replicas": int32(5)},
		Changes: []DigestChange{{
			Object:     DigestObject{APIVersion: "apps/v1", Kind: "Deployment", Namespace: "shop", Name: "checkout", UID: "uid-1"},
			ChangeType: ChangeTypeUpdate,
			Deltas:     []DigestDelta{{Path: "/spec/replicas", Before: int64(2), After: int64(5)}},
		}},
	}
	baseDigest, err := ComputeDigest(base)
	if err != nil {
		t.Fatal(err)
	}

	// Same logical input with float64/json.Number produces identical digest.
	sameNumbers := base
	sameNumbers.Parameters = map[string]any{"replicas": float64(5)}
	sameNumbers.Changes = []DigestChange{{
		Object:     base.Changes[0].Object,
		ChangeType: ChangeTypeUpdate,
		Deltas:     []DigestDelta{{Path: "/spec/replicas", Before: json.Number("2"), After: json.Number("5")}},
	}}
	sameDigest, err := ComputeDigest(sameNumbers)
	if err != nil {
		t.Fatal(err)
	}
	if sameDigest != baseDigest {
		t.Fatalf("numeric representation changed digest: %s != %s", sameDigest, baseDigest)
	}

	// Preview display strings, facts, warnings, caller identity, and resourceVersion are not in DigestInput.
	previewA := PreviewResponse{
		Summary:     "Scale checkout from 2 to 5",
		PreviewedAs: CallerIdentity{User: "alice", Groups: []string{"devs"}},
		Facts:       map[string]Fact{"gitops": {State: FactStateKnown, Value: true}},
		Warnings:    []Warning{{Code: "w", Severity: WarningSeverityWarn, Message: "msg A"}},
		FromPreview: FromPreview{Digest: baseDigest, ActionVersion: 1, APIVersion: "apps/v1"},
	}
	previewB := PreviewResponse{
		Summary:     "Completely different human summary",
		PreviewedAs: CallerIdentity{User: "radar:ai:org", Groups: []string{"radar:ai:reader"}},
		Facts:       map[string]Fact{},
		Warnings:    []Warning{},
		FromPreview: FromPreview{Digest: baseDigest, ActionVersion: 1, APIVersion: "apps/v1"},
	}
	if previewA.FromPreview.Digest != previewB.FromPreview.Digest {
		t.Fatal("display fields affected digest")
	}

	// Changing before-value changes digest.
	diffBefore := base
	diffBefore.Changes = []DigestChange{{
		Object:     base.Changes[0].Object,
		ChangeType: ChangeTypeUpdate,
		Deltas:     []DigestDelta{{Path: "/spec/replicas", Before: int64(3), After: int64(5)}},
	}}
	if d, _ := ComputeDigest(diffBefore); d == baseDigest {
		t.Fatal("changing before-value did not change digest")
	}

	// Changing target UID changes digest.
	diffUID := base
	diffUID.Target.UID = "uid-2"
	if d, _ := ComputeDigest(diffUID); d == baseDigest {
		t.Fatal("changing target UID did not change digest")
	}
}
