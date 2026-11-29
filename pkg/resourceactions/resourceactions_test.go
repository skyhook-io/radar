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
		{ActionKey{Group: "", Kind: "Pod", Action: "evict"}, ActionPodEvict},
		{ActionKey{Group: "apps", Kind: "Deployment", Action: "rollback"}, ActionDeploymentRollback},
		{ActionKey{Group: "batch", Kind: "CronJob", Action: "trigger"}, ActionCronJobTrigger},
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
	if len(specs) != 14 {
		t.Fatalf("len(Specs()) = %d, want 14", len(specs))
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
			t.Errorf("trusted spec %q is not marked Reviewable", s.ID)
		}
		if _, ok := ExpectedOutcome(s); !ok {
			t.Errorf("spec %q has no ExpectedOutcome", s.ID)
		}
	}
}

func TestPermissionSubresourceFormatting(t *testing.T) {
	main := Permission{Group: "apps", Resource: "deployments", Verb: "patch"}
	if got := main.ResourceWithSubresource(); got != "deployments" {
		t.Fatalf("main.ResourceWithSubresource() = %q, want %q", got, "deployments")
	}
	evict := Permission{Group: "", Resource: "pods", Subresource: "eviction", Verb: "create"}
	if got := evict.ResourceWithSubresource(); got != "pods/eviction" {
		t.Fatalf("evict.ResourceWithSubresource() = %q, want %q", got, "pods/eviction")
	}
	status := Permission{Group: "argoproj.io", Resource: "rollouts", Subresource: "status", Verb: "patch"}
	if got := status.ResourceWithSubresource(); got != "rollouts/status" {
		t.Fatalf("status.ResourceWithSubresource() = %q, want %q", got, "rollouts/status")
	}
}

func TestScaleParamsValidationAndBounds(t *testing.T) {
	reviewedBounds := ScaleBounds{Min: MinScaleReplicas, Max: MaxScaleReplicas}
	mcpBounds := ScaleBounds{Min: MinScaleReplicas, Max: math.MaxInt32}

	for _, bounds := range []ScaleBounds{reviewedBounds, mcpBounds} {
		got, err := DecodeScaleParams(json.RawMessage(`{"replicas":0}`), bounds)
		if err != nil || got.Replicas != 0 {
			t.Fatalf("bounds %+v explicit zero: got %+v, err %v", bounds, got, err)
		}
	}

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
		if _, err := DecodeScaleParams(json.RawMessage(raw), reviewedBounds); err == nil {
			t.Errorf("DecodeScaleParams(%s) succeeded, want error", raw)
		}
	}

	overCap := int32(10001)
	if _, err := ValidateScaleReplicas(&overCap, reviewedBounds); err == nil {
		t.Error("reviewedBounds accepted 10001")
	}
	got, err := ValidateScaleReplicas(&overCap, mcpBounds)
	if err != nil || got.Replicas != 10001 {
		t.Fatalf("mcpBounds(10001) = %+v, %v", got, err)
	}
	maxInt := int32(math.MaxInt32)
	if got, err := ValidateScaleReplicas(&maxInt, mcpBounds); err != nil || got.Replicas != math.MaxInt32 {
		t.Fatalf("mcpBounds(MaxInt32) = %+v, %v", got, err)
	}
	neg := int32(-1)
	if _, err := ValidateScaleReplicas(&neg, mcpBounds); err == nil {
		t.Error("mcpBounds accepted -1")
	}
	if _, err := ValidateScaleReplicas(nil, mcpBounds); err == nil {
		t.Error("mcpBounds accepted nil")
	}
}

func TestRestartParamsAndClockSkew(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 123456789, time.UTC)

	deploySpec, _ := LookupByID(ActionDeploymentRestart)
	rolloutSpec, _ := LookupByID(ActionRolloutRestart)

	for _, raw := range []string{`{}`, `null`, `{"restartAt":"2026-11-28T12:00:00Z"}`} {
		if _, err := DecodeActionParameters(deploySpec, json.RawMessage(raw), StagePreview, now); err == nil {
			t.Errorf("restart preview accepted %s", raw)
		}
	}
	if _, err := DecodeActionParameters(deploySpec, nil, StagePreview, now); err != nil {
		t.Fatalf("restart preview rejected empty params: %v", err)
	}
	if _, err := DecodeActionParameters(deploySpec, nil, StageAccess, now); err != nil {
		t.Fatalf("restart access rejected empty params: %v", err)
	}

	validDeploy := now.Add(time.Second).UTC().Format(time.RFC3339Nano)
	if _, err := DecodeActionParameters(deploySpec, json.RawMessage(`{"restartAt":"`+validDeploy+`"}`), StageExecute, now); err != nil {
		t.Fatalf("valid deploy restartAt rejected: %v", err)
	}
	futureDeploy := now.Add(2 * time.Minute).UTC().Format(time.RFC3339Nano)
	if _, err := DecodeActionParameters(deploySpec, json.RawMessage(`{"restartAt":"`+futureDeploy+`"}`), StageExecute, now); err == nil {
		t.Error("accepted future restartAt beyond clock skew")
	}
	offset := now.In(time.FixedZone("EST", -5*3600)).Format(time.RFC3339Nano)
	if _, err := DecodeActionParameters(deploySpec, json.RawMessage(`{"restartAt":"`+offset+`"}`), StageExecute, now); err == nil {
		t.Error("accepted non-UTC restartAt")
	}

	validRollout := now.Truncate(time.Second).UTC().Format(time.RFC3339)
	if _, err := DecodeActionParameters(rolloutSpec, json.RawMessage(`{"restartAt":"`+validRollout+`"}`), StageExecute, now); err != nil {
		t.Fatalf("valid rollout restartAt rejected: %v", err)
	}
	if _, err := DecodeActionParameters(rolloutSpec, json.RawMessage(`{"restartAt":"`+validDeploy+`"}`), StageExecute, now); err == nil {
		t.Error("rollout accepted fractional seconds in restartAt")
	}
}

func TestActionRequestTargetScopeAndReviewValidation(t *testing.T) {
	validToken := strings.Repeat("ab", 32)
	pauseSpec, _ := LookupByID(ActionDeploymentPause)
	nodeSpec := Spec{
		ID:         "core/Node/cordon",
		Key:        ActionKey{Group: "", Kind: "Node", Action: "cordon"},
		Target:     TargetResource{Group: "", Version: "v1", Kind: "Node", Resource: "nodes", Scope: ScopeCluster},
		Reviewable: true,
	}

	// Namespaced preview valid; review rejected on preview & access.
	validPreview := ActionRequest{ActionID: ActionDeploymentPause, Target: &TargetRef{Namespace: "shop", Name: "checkout"}}
	if err := ValidateActionRequest(validPreview, pauseSpec, StagePreview); err != nil {
		t.Fatalf("preview failed: %v", err)
	}
	if err := ValidateActionRequest(validPreview, pauseSpec, StageAccess); err != nil {
		t.Fatalf("access failed: %v", err)
	}
	withReview := validPreview
	withReview.Review = &ActionReview{UID: "uid-1", Token: validToken}
	if err := ValidateActionRequest(withReview, pauseSpec, StagePreview); err == nil {
		t.Error("preview accepted review")
	}
	if err := ValidateActionRequest(withReview, pauseSpec, StageAccess); err == nil {
		t.Error("access accepted review")
	}
	if err := ValidateActionRequest(withReview, pauseSpec, StageExecute); err != nil {
		t.Fatalf("execute failed: %v", err)
	}
	if err := ValidateActionRequest(validPreview, pauseSpec, StageExecute); err == nil {
		t.Error("execute accepted missing review")
	}

	// Namespaced action missing namespace rejected.
	if err := ValidateTargetRef(pauseSpec, &TargetRef{Name: "checkout"}); err == nil {
		t.Error("namespaced action accepted omitted namespace")
	}

	// Cluster-scoped action accepts omitted namespace and rejects non-empty namespace.
	if err := ValidateTargetRef(nodeSpec, &TargetRef{Name: "worker-1.us-east-1.compute.internal"}); err != nil {
		t.Fatalf("cluster-scoped action rejected valid node target: %v", err)
	}
	if err := ValidateTargetRef(nodeSpec, &TargetRef{Namespace: "default", Name: "worker-1"}); err == nil {
		t.Error("cluster-scoped action accepted namespace")
	}

	// Strict JSON decoding rejects explicit empty/null namespace, unknown fields, duplicate keys.
	for _, raw := range []string{
		`{"actionId":"core/Node/cordon","target":{"namespace":"","name":"worker-1"}}`,
		`{"actionId":"core/Node/cordon","target":{"namespace":null,"name":"worker-1"}}`,
		`{"actionId":"core/Node/cordon","target":{"name":""}}`,
		`{"actionId":"core/Node/cordon","target":null}`,
		`{"actionId":"core/Node/cordon"}`,
		`{"actionId":"apps/Deployment/pause","target":{"namespace":"shop","name":"web","extra":true}}`,
		`{"actionId":"apps/Deployment/pause","target":{"namespace":"shop","name":"web"},"extra":1}`,
		`{"actionId":"apps/Deployment/pause","actionId":"apps/Deployment/resume","target":{"namespace":"shop","name":"web"}}`,
		`{"actionId":"apps/Deployment/pause","target":{"namespace":"shop","name":"web"},"review":{"uid":"u","token":"` + validToken + `","resourceVersion":""}}`,
		`{"actionId":"apps/Deployment/pause","target":{"namespace":"shop","name":"web"},"review":{"uid":"u","token":"` + validToken + `","resourceVersion":null}}`,
	} {
		if _, err := DecodeActionRequest([]byte(raw)); err == nil {
			t.Errorf("DecodeActionRequest(%s) succeeded, want error", raw)
		}
	}

	// OptionalResourceVersion accepts non-empty string.
	req, err := DecodeActionRequest([]byte(`{"actionId":"apps/Deployment/pause","target":{"namespace":"shop","name":"web"},"review":{"uid":"u","token":"` + validToken + `","resourceVersion":"7"}}`))
	if err != nil || req.Review == nil || req.Review.ResourceVersion != "7" {
		t.Fatalf("DecodeActionRequest valid execute = %+v, %v", req, err)
	}
}
