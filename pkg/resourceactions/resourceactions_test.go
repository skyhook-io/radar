package resourceactions

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func TestActionKeyAndIDRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		key ActionKey
		id  ActionID
	}{
		{ActionKey{Group: "apps", Kind: "Deployment", Action: "scale"}, ActionDeploymentScale},
		{ActionKey{Group: "argoproj.io", Kind: "Rollout", Action: "restart"}, ActionRolloutRestart},
		{ActionKey{Group: "batch", Kind: "CronJob", Action: "suspend"}, ActionCronJobSuspend},
		{ActionKey{Group: "", Kind: "Pod", Action: "evict"}, ActionID("core/Pod/evict")},
	} {
		if got := tc.key.ID(); got != tc.id {
			t.Errorf("%+v.ID() = %q, want %q", tc.key, got, tc.id)
		}
		parsed, ok := ParseActionID(tc.id)
		if !ok || parsed != tc.key {
			t.Errorf("ParseActionID(%q) = %+v, %v; want %+v, true", tc.id, parsed, ok, tc.key)
		}
	}

	for _, bad := range []ActionID{"", "apps/Deployment", "apps//scale", "/Deployment/scale", "a/b/c/d"} {
		if _, ok := ParseActionID(bad); ok {
			t.Errorf("ParseActionID(%q) succeeded, want false", bad)
		}
	}
}

func TestTrustedSpecsConsistency(t *testing.T) {
	specs := Specs()
	if len(specs) != 11 {
		t.Fatalf("len(Specs()) = %d, want 11", len(specs))
	}
	for i, s := range specs {
		if !s.Key.Valid() {
			t.Errorf("spec %q has invalid key %+v", s.ID, s.Key)
		}
		if s.ID != s.Key.ID() {
			t.Errorf("spec ID %q != key ID %q", s.ID, s.Key.ID())
		}
		if i > 0 && specs[i-1].ID >= s.ID {
			t.Errorf("Specs() not strictly sorted: %q >= %q", specs[i-1].ID, s.ID)
		}
		byKey, ok := Lookup(s.Key)
		if !ok || byKey.ID != s.ID {
			t.Errorf("Lookup(%+v) = %q, %v", s.Key, byKey.ID, ok)
		}
		byID, ok := LookupByID(s.ID)
		if !ok || byID.Key != s.Key {
			t.Errorf("LookupByID(%q) = %+v, %v", s.ID, byID.Key, ok)
		}
		if !s.Reviewable {
			t.Errorf("trusted reviewed spec %q is not marked Reviewable", s.ID)
		}
	}
}

func TestCanonicalKindAndGroupDisambiguation(t *testing.T) {
	// Valid exact-group resolutions (including aliases and mixed case).
	for _, tc := range []struct {
		group, kind, action string
		wantID              ActionID
		wantGroup           string
		wantKind            string
	}{
		{"apps", "Deployment", "scale", ActionDeploymentScale, "apps", "Deployment"},
		{"apps", "deployments", "SCALE", ActionDeploymentScale, "apps", "Deployment"},
		{"apps", "deploy", "pause", ActionDeploymentPause, "apps", "Deployment"},
		{"apps", "sts", "scale", ActionStatefulSetScale, "apps", "StatefulSet"},
		{"apps", "ds", "restart", ActionDaemonSetRestart, "apps", "DaemonSet"},
		{"batch", "cj", "suspend", ActionCronJobSuspend, "batch", "CronJob"},
		{"batch", "CronJob", "resume", ActionCronJobResume, "batch", "CronJob"},
		{"argoproj.io", "Rollout", "scale", ActionRolloutScale, "argoproj.io", "Rollout"},
		{"argoproj.io", "rollouts", "restart", ActionRolloutRestart, "argoproj.io", "Rollout"},
	} {
		spec, ok := Resolve(tc.group, tc.kind, tc.action)
		if !ok {
			t.Fatalf("Resolve(%q, %q, %q) failed", tc.group, tc.kind, tc.action)
		}
		if spec.ID != tc.wantID || spec.Target.Group != tc.wantGroup || spec.Target.Kind != tc.wantKind {
			t.Errorf("Resolve(%q, %q, %q) = %+v, want ID=%q %s/%s", tc.group, tc.kind, tc.action, spec, tc.wantID, tc.wantGroup, tc.wantKind)
		}
	}

	// Same Kind name in a different API group (or core group) must NOT match.
	for _, tc := range []struct {
		group, kind, action string
	}{
		{"", "Deployment", "scale"},
		{"custom.example.com", "Deployment", "scale"},
		{"extensions", "Deployment", "restart"},
		{"other.io", "Rollout", "scale"},
		{"", "Rollout", "restart"},
		{"custom.batch.io", "CronJob", "suspend"},
		{"apps", "CronJob", "suspend"},
		{"batch", "Deployment", "pause"},
		{"argoproj.io", "Rollout", "pause"},
		{"apps", "DaemonSet", "scale"},
		{"apps", "StatefulSet", "pause"},
	} {
		if spec, ok := Resolve(tc.group, tc.kind, tc.action); ok {
			t.Errorf("Resolve(%q, %q, %q) unexpectedly matched %q", tc.group, tc.kind, tc.action, spec.ID)
		}
	}
}

func TestScaleParamsValidationAndBounds(t *testing.T) {
	// Explicit zero is valid on manual, reviewed, and MCP bounds.
	for _, bounds := range []ScaleBounds{ManualScaleBounds, ReviewedScaleBounds, MCPScaleBounds} {
		got, err := DecodeScaleParams(json.RawMessage(`{"replicas":0}`), bounds)
		if err != nil || got.Replicas != 0 {
			t.Fatalf("bounds %+v explicit zero: got %+v, err %v", bounds, got, err)
		}
	}

	// Missing, null, negative, non-object, duplicate, and unknown keys fail.
	for _, raw := range []string{
		``,
		`null`,
		`[]`,
		`{}`,
		`{"replicas":null}`,
		`{"replicas":-1}`,
		`{"replicas":"0"}`,
		`{"Replicas":1}`,
		`{"replicas":1,"extra":true}`,
		`{"replicas":1,"replicas":2}`,
	} {
		if _, err := DecodeScaleParams(json.RawMessage(raw), ManualScaleBounds); err == nil {
			t.Errorf("DecodeScaleParams(%s) succeeded, want error", raw)
		}
	}

	// Upper bound differences: manual/reviewed cap at 10000; MCP preserves int32 max.
	overCap := int32(10001)
	if _, err := ValidateScaleReplicas(&overCap, ReviewedScaleBounds); err == nil {
		t.Error("ReviewedScaleBounds accepted 10001")
	}
	if _, err := ValidateScaleReplicas(&overCap, ManualScaleBounds); err == nil {
		t.Error("ManualScaleBounds accepted 10001")
	}
	got, err := ValidateScaleReplicas(&overCap, MCPScaleBounds)
	if err != nil || got.Replicas != 10001 {
		t.Fatalf("MCPScaleBounds(10001) = %+v, %v", got, err)
	}
	maxInt := int32(math.MaxInt32)
	if got, err := ValidateScaleReplicas(&maxInt, MCPScaleBounds); err != nil || got.Replicas != math.MaxInt32 {
		t.Fatalf("MCPScaleBounds(MaxInt32) = %+v, %v", got, err)
	}
	neg := int32(-1)
	if _, err := ValidateScaleReplicas(&neg, MCPScaleBounds); err == nil {
		t.Error("MCPScaleBounds accepted -1")
	}
	if _, err := ValidateScaleReplicas(nil, MCPScaleBounds); err == nil {
		t.Error("MCPScaleBounds accepted nil")
	}
}

func TestRestartParamsAndClockSkew(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 123456789, time.UTC)

	deploySpec, _ := LookupByID(ActionDeploymentRestart)
	rolloutSpec, _ := LookupByID(ActionRolloutRestart)

	// Preview rejects any parameters.
	for _, raw := range []string{`{}`, `null`, `{"restartAt":"2026-11-28T12:00:00Z"}`} {
		if _, err := DecodeReviewedParameters(deploySpec, json.RawMessage(raw), false, now); err == nil {
			t.Errorf("restart preview accepted %s", raw)
		}
	}
	if _, err := DecodeReviewedParameters(deploySpec, nil, false, now); err != nil {
		t.Fatalf("restart preview rejected empty params: %v", err)
	}

	// Native workload accepts RFC3339Nano UTC within +1m skew.
	validDeploy := now.Add(time.Second).UTC().Format(time.RFC3339Nano)
	if _, err := DecodeReviewedParameters(deploySpec, json.RawMessage(`{"restartAt":"`+validDeploy+`"}`), true, now); err != nil {
		t.Fatalf("valid deploy restartAt rejected: %v", err)
	}
	// Scheduled future restart (>1m) is rejected.
	futureDeploy := now.Add(2 * time.Minute).UTC().Format(time.RFC3339Nano)
	if _, err := DecodeReviewedParameters(deploySpec, json.RawMessage(`{"restartAt":"`+futureDeploy+`"}`), true, now); err == nil {
		t.Error("accepted future restartAt beyond clock skew")
	}
	// Non-UTC offset format is rejected.
	offset := now.In(time.FixedZone("EST", -5*3600)).Format(time.RFC3339Nano)
	if _, err := DecodeReviewedParameters(deploySpec, json.RawMessage(`{"restartAt":"`+offset+`"}`), true, now); err == nil {
		t.Error("accepted non-UTC restartAt")
	}

	// Rollout requires RFC3339 (no sub-second nanos).
	validRollout := now.Truncate(time.Second).UTC().Format(time.RFC3339)
	if _, err := DecodeReviewedParameters(rolloutSpec, json.RawMessage(`{"restartAt":"`+validRollout+`"}`), true, now); err != nil {
		t.Fatalf("valid rollout restartAt rejected: %v", err)
	}
	if _, err := DecodeReviewedParameters(rolloutSpec, json.RawMessage(`{"restartAt":"`+validDeploy+`"}`), true, now); err == nil {
		t.Error("rollout accepted fractional seconds in restartAt")
	}
}

func TestReviewPreconditionsAndOptionalResourceVersion(t *testing.T) {
	validToken := strings.Repeat("ab", 32)

	if err := ValidateReviewPreconditions(ReviewRequest{Action: "pause"}, false); err != nil {
		t.Fatalf("preview precondition failed: %v", err)
	}
	if err := ValidateReviewPreconditions(ReviewRequest{Action: "pause", UID: "uid-1"}, false); err == nil {
		t.Error("preview accepted uid")
	}
	if err := ValidateReviewPreconditions(ReviewRequest{Action: "pause", ReviewToken: validToken}, false); err == nil {
		t.Error("preview accepted reviewToken")
	}
	if err := ValidateReviewPreconditions(ReviewRequest{Action: "pause", ExpectedResourceVersion: "7"}, false); err == nil {
		t.Error("preview accepted expectedResourceVersion")
	}

	if err := ValidateReviewPreconditions(ReviewRequest{Action: "pause", UID: "uid-1", ReviewToken: validToken}, true); err != nil {
		t.Fatalf("execute precondition failed: %v", err)
	}
	if err := ValidateReviewPreconditions(ReviewRequest{Action: "pause", UID: " ", ReviewToken: validToken}, true); err == nil {
		t.Error("execute accepted blank uid")
	}
	if err := ValidateReviewPreconditions(ReviewRequest{Action: "pause", UID: "uid-1", ReviewToken: "short"}, true); err == nil {
		t.Error("execute accepted malformed reviewToken")
	}

	for _, bad := range []string{`""`, `"   "`, `null`, `42`} {
		var v OptionalResourceVersion
		if err := json.Unmarshal([]byte(bad), &v); err == nil {
			t.Errorf("OptionalResourceVersion accepted %s", bad)
		}
	}
	var v OptionalResourceVersion
	if err := json.Unmarshal([]byte(`"7"`), &v); err != nil || v != "7" {
		t.Fatalf("OptionalResourceVersion(\"7\") = %q, %v", v, err)
	}
}
