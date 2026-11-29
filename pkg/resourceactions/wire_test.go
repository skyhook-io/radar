package resourceactions

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestActionKeyFromPathAndParseActionID(t *testing.T) {
	key, ok := ActionKeyFromPath("core", "Pod", "evict")
	if !ok || key != (ActionKey{Group: "", Kind: "Pod", Action: "evict"}) {
		t.Fatalf("ActionKeyFromPath core = (%+v, %v)", key, ok)
	}
	if key.ID() != "core/Pod/evict" {
		t.Fatalf("ID() = %q", key.ID())
	}

	parsed, ok := ParseActionID("apps/Deployment/scale")
	if !ok || parsed != (ActionKey{Group: "apps", Kind: "Deployment", Action: "scale"}) {
		t.Fatalf("ParseActionID = (%+v, %v)", parsed, ok)
	}

	for _, bad := range []ActionID{"", "apps/Deployment", "apps/Deployment/scale/extra", "/Pod/evict", "core//evict", "core/Pod/"} {
		if _, ok := ParseActionID(bad); ok {
			t.Errorf("ParseActionID(%q) unexpectedly succeeded", bad)
		}
	}
}

func TestUnmarshalStrictObjectRejectsMalformedInputs(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"null", "null"},
		{"array", "[]"},
		{"trailing_tokens", `{"target":{"namespace":"prod","name":"web"}}{"extra":true}`},
		{"unknown_top_field", `{"target":{"namespace":"prod","name":"web"},"unexpected":1}`},
		{"unknown_target_field", `{"target":{"namespace":"prod","name":"web","kind":"Deployment"}}`},
		{"duplicate_key", `{"target":{"namespace":"prod","name":"web"},"target":{"namespace":"prod","name":"web"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var req PreviewRequest
			if err := UnmarshalStrictObject([]byte(tc.raw), &req); err == nil {
				t.Fatalf("UnmarshalStrictObject(%s) succeeded, want error", tc.raw)
			}
		})
	}
}

func TestUnmarshalStrictExecuteRejectsUnknownFromPreviewField(t *testing.T) {
	raw := `{
		"target":{"namespace":"prod","name":"web"},
		"executionId":"exec-1",
		"fromPreview":{
			"digest":"v1:sha256:0000000000000000000000000000000000000000000000000000000000000000",
			"actionVersion":1,
			"apiVersion":"apps/v1",
			"preconditions":[{"object":{"apiVersion":"apps/v1","kind":"Deployment","namespace":"prod","name":"web","uid":"u1"},"strategy":"resource_version","uid":"u1","resourceVersion":"10"}],
			"extra":"nope"
		}
	}`
	var req ExecuteRequest
	if err := UnmarshalStrictObject([]byte(raw), &req); err == nil {
		t.Fatal("expected unknown field in fromPreview to be rejected")
	}
}

func TestValidateTargetRef(t *testing.T) {
	if err := ValidateTargetRef(TargetRef{Namespace: "prod", Name: "web"}, ScopeNamespaced); err != nil {
		t.Fatalf("valid namespaced target failed: %v", err)
	}
	if err := ValidateTargetRef(TargetRef{Name: "node-1"}, ScopeCluster); err != nil {
		t.Fatalf("valid cluster target failed: %v", err)
	}
	for _, tc := range []struct {
		name   string
		target TargetRef
		scope  TargetScope
	}{
		{"missing_namespace", TargetRef{Name: "web"}, ScopeNamespaced},
		{"whitespace_namespace", TargetRef{Namespace: " prod ", Name: "web"}, ScopeNamespaced},
		{"cluster_with_namespace", TargetRef{Namespace: "prod", Name: "node-1"}, ScopeCluster},
		{"missing_name", TargetRef{Namespace: "prod"}, ScopeNamespaced},
		{"reserved_api_version", TargetRef{Namespace: "prod", Name: "web", APIVersion: "apps/v1"}, ScopeNamespaced},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateTargetRef(tc.target, tc.scope); err == nil {
				t.Fatalf("ValidateTargetRef(%+v, %q) succeeded, want error", tc.target, tc.scope)
			}
		})
	}
}

func TestValidateExecutionID(t *testing.T) {
	for _, valid := range []string{"exec-1", "01JABCD_efg.9:attempt", strings.Repeat("a", 128)} {
		if err := ValidateExecutionID(valid); err != nil {
			t.Errorf("ValidateExecutionID(%q) = %v, want nil", valid, err)
		}
	}
	for _, invalid := range []string{"", "has space", "bad/slash", "bad\nnewline", strings.Repeat("a", 129)} {
		if err := ValidateExecutionID(invalid); err == nil {
			t.Errorf("ValidateExecutionID(%q) succeeded, want error", invalid)
		}
	}
}

func TestDecodeParametersStrict(t *testing.T) {
	if _, err := DecodeNoParams(nil); err != nil {
		t.Fatalf("DecodeNoParams(nil) = %v", err)
	}
	if _, err := DecodeNoParams(json.RawMessage(`{}`)); err != nil {
		t.Fatalf("DecodeNoParams({}) = %v", err)
	}
	for _, bad := range []string{`null`, `{"a":1}`, `[]`} {
		if _, err := DecodeNoParams(json.RawMessage(bad)); err == nil {
			t.Errorf("DecodeNoParams(%s) succeeded, want error", bad)
		}
	}

	gotScale, err := DecodeScaleParams(json.RawMessage(`{"replicas":3}`))
	if err != nil || gotScale.Replicas != 3 {
		t.Fatalf("DecodeScaleParams = (%+v, %v)", gotScale, err)
	}
	for _, bad := range []string{``, `{}`, `{"replicas":-1}`, `{"replicas":10001}`, `{"replicas":2.5}`, `{"replicas":"2"}`, `{"replicas":2,"extra":1}`} {
		if _, err := DecodeScaleParams(json.RawMessage(bad)); err == nil {
			t.Errorf("DecodeScaleParams(%s) succeeded, want error", bad)
		}
	}

	gotRollback, err := DecodeRollbackParams(json.RawMessage(`{"revision":2}`))
	if err != nil || gotRollback.Revision != 2 {
		t.Fatalf("DecodeRollbackParams = (%+v, %v)", gotRollback, err)
	}
	for _, bad := range []string{``, `{}`, `{"revision":0}`, `{"revision":-1}`, `{"revision":1.5}`, `{"revision":2,"extra":true}`} {
		if _, err := DecodeRollbackParams(json.RawMessage(bad)); err == nil {
			t.Errorf("DecodeRollbackParams(%s) succeeded, want error", bad)
		}
	}
}

func TestValidateFromPreview(t *testing.T) {
	validDigest := "v1:sha256:" + strings.Repeat("a", 64)
	obj := ObjectRef{APIVersion: "apps/v1", Kind: "Deployment", Namespace: "prod", Name: "web", UID: "uid-1"}

	good := []FromPreview{
		{
			Digest: validDigest, ActionVersion: 1, APIVersion: "apps/v1",
			Preconditions: []Precondition{{Object: obj, Strategy: PreconditionResourceVersion, UID: "uid-1", ResourceVersion: "42"}},
		},
		{
			Digest: validDigest, ActionVersion: 1, APIVersion: "apps/v1",
			Preconditions: []Precondition{{Object: obj, Strategy: PreconditionFieldTest, UID: "uid-1", FieldTests: []FieldAssertion{{Path: "/spec/replicas", Value: int64(2)}}}},
		},
		{
			Digest: validDigest, ActionVersion: 1, APIVersion: "v1",
			Preconditions: []Precondition{{Object: ObjectRef{APIVersion: "v1", Kind: "Pod", Namespace: "prod", Name: "p1", UID: "pod-1"}, Strategy: PreconditionUIDOnly, UID: "pod-1"}},
		},
	}
	for i := range good {
		if err := ValidateFromPreview(&good[i]); err != nil {
			t.Errorf("good[%d] failed: %v", i, err)
		}
	}

	bad := []*FromPreview{
		nil,
		{Digest: "sha256:bad", ActionVersion: 1, APIVersion: "apps/v1", Preconditions: good[0].Preconditions},
		{Digest: validDigest, ActionVersion: 0, APIVersion: "apps/v1", Preconditions: good[0].Preconditions},
		{Digest: validDigest, ActionVersion: 1, APIVersion: "", Preconditions: good[0].Preconditions},
		{Digest: validDigest, ActionVersion: 1, APIVersion: "apps/v1"},
		{Digest: validDigest, ActionVersion: 1, APIVersion: "apps/v1", Preconditions: []Precondition{{Object: obj, Strategy: PreconditionResourceVersion, UID: "uid-1"}}},
		{Digest: validDigest, ActionVersion: 1, APIVersion: "apps/v1", Preconditions: []Precondition{{Object: obj, Strategy: PreconditionFieldTest, UID: "uid-1", FieldTests: []FieldAssertion{{Path: "no-slash", Value: 1}}}}},
		{Digest: validDigest, ActionVersion: 1, APIVersion: "v1", Preconditions: []Precondition{{Object: obj, Strategy: PreconditionUIDOnly, UID: "uid-1", ResourceVersion: "10"}}},
	}
	for i, fp := range bad {
		if err := ValidateFromPreview(fp); err == nil {
			t.Errorf("bad[%d] unexpectedly succeeded", i)
		}
	}
}
