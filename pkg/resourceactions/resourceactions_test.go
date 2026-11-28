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
		{ActionKey{Group: "apps", Kind: "Deployment", Action: "setPodTemplateLabel"}, ActionDeploymentSetPodTemplateLabel},
		{ActionKey{Group: "", Kind: "Service", Action: "setServiceSelectorLabel"}, ActionServiceSetSelectorLabel},
		{ActionKey{Group: "apps", Kind: "Deployment", Action: "setContainerResources"}, ActionDeploymentSetContainerResources},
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
	if len(specs) != 17 {
		t.Fatalf("len(Specs()) = %d, want 17", len(specs))
	}
	typedCount := 0
	scalarCount := 0
	serviceCount := 0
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
		switch s.ReviewRoute {
		case ReviewRouteScalar:
			scalarCount++
			if UsesTypedReviewRoute(s.ID) {
				t.Errorf("scalar spec %q reported UsesTypedReviewRoute=true", s.ID)
			}
		case ReviewRouteService:
			serviceCount++
			if UsesTypedReviewRoute(s.ID) {
				t.Errorf("service spec %q reported UsesTypedReviewRoute=true", s.ID)
			}
		case ReviewRouteTyped:
			typedCount++
			if !UsesTypedReviewRoute(s.ID) {
				t.Errorf("typed spec %q reported UsesTypedReviewRoute=false", s.ID)
			}
		default:
			t.Errorf("spec %q has unexpected ReviewRoute %q", s.ID, s.ReviewRoute)
		}
	}
	if scalarCount != 13 || serviceCount != 1 || typedCount != 3 {
		t.Fatalf("scalar=%d service=%d typed=%d, want 13, 1, and 3", scalarCount, serviceCount, typedCount)
	}
	if UsesTypedReviewRoute("unknown/Kind/op") {
		t.Error("UsesTypedReviewRoute accepted unknown ID")
	}

	// Reviewed-only actions (routing and sizing) keep read/evidence permissions
	// distinct from write dispatch: no direct unreviewed permissions, read-only
	// PreviewPermissions, and target patch only in ExecutePermissions.
	for _, tc := range []struct {
		id              ActionID
		wantRoute       ReviewRoute
		wantPreview     []Permission
		wantExecuteOnly Permission
	}{
		{
			id:        ActionDeploymentSetPodTemplateLabel,
			wantRoute: ReviewRouteScalar,
			wantPreview: []Permission{
				{Group: "apps", Resource: "deployments", Verb: "get"},
				{Group: "", Resource: "services", Verb: "list"},
			},
			wantExecuteOnly: Permission{Group: "apps", Resource: "deployments", Verb: "patch"},
		},
		{
			id:        ActionServiceSetSelectorLabel,
			wantRoute: ReviewRouteService,
			wantPreview: []Permission{
				{Group: "", Resource: "services", Verb: "get"},
				{Group: "", Resource: "pods", Verb: "list"},
				{Group: "discovery.k8s.io", Resource: "endpointslices", Verb: "list"},
			},
			wantExecuteOnly: Permission{Group: "", Resource: "services", Verb: "patch"},
		},
		{
			id:        ActionDeploymentSetContainerResources,
			wantRoute: ReviewRouteScalar,
			wantPreview: []Permission{
				{Group: "apps", Resource: "deployments", Verb: "get"},
			},
			wantExecuteOnly: Permission{Group: "apps", Resource: "deployments", Verb: "patch"},
		},
	} {
		spec, ok := LookupByID(tc.id)
		if !ok {
			t.Fatalf("missing spec %q", tc.id)
		}
		if spec.ReviewRoute != tc.wantRoute {
			t.Errorf("%q ReviewRoute = %q, want %q", tc.id, spec.ReviewRoute, tc.wantRoute)
		}
		if len(spec.DirectPermissions) != 0 {
			t.Errorf("%q should have no DirectPermissions (reviewed-only), got %+v", tc.id, spec.DirectPermissions)
		}
		if len(spec.PreviewPermissions) != len(tc.wantPreview) {
			t.Errorf("%q PreviewPermissions = %+v, want %+v", tc.id, spec.PreviewPermissions, tc.wantPreview)
		}
		for i, p := range tc.wantPreview {
			if i < len(spec.PreviewPermissions) && spec.PreviewPermissions[i] != p {
				t.Errorf("%q PreviewPermissions[%d] = %+v, want %+v", tc.id, i, spec.PreviewPermissions[i], p)
			}
		}
		wantExec := append(append([]Permission(nil), tc.wantPreview...), tc.wantExecuteOnly)
		if len(spec.ExecutePermissions) != len(wantExec) {
			t.Errorf("%q ExecutePermissions = %+v, want %+v", tc.id, spec.ExecutePermissions, wantExec)
		}
		for i, p := range wantExec {
			if i < len(spec.ExecutePermissions) && spec.ExecutePermissions[i] != p {
				t.Errorf("%q ExecutePermissions[%d] = %+v, want %+v", tc.id, i, spec.ExecutePermissions[i], p)
			}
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

	// Explicit zero is valid on reviewed and MCP bounds.
	for _, bounds := range []ScaleBounds{reviewedBounds, mcpBounds} {
		got, err := DecodeScaleParams(json.RawMessage(`{"replicas":0}`), bounds)
		if err != nil || got.Replicas != 0 {
			t.Fatalf("bounds %+v explicit zero: got %+v, err %v", bounds, got, err)
		}
	}

	// Missing, null, negative, non-object, duplicate, and unknown keys fail strict decoding.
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

	// Upper bound differences: reviewed caps at 10000; MCP preserves int32 max.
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

func TestLabelParamsValidation(t *testing.T) {
	deploySpec, _ := LookupByID(ActionDeploymentSetPodTemplateLabel)
	serviceSpec, _ := LookupByID(ActionServiceSetSelectorLabel)

	longPrefix := strings.Repeat("a.", 40) + "example.com" // >63 chars, <=253 chars
	for _, raw := range []string{
		`{"labelKey":"track","labelValue":"stable"}`,
		`{"labelKey":"routing.example.com/track","labelValue":""}`,
		`{"labelKey":"` + longPrefix + `/track","labelValue":"v1.2_3-rc1"}`,
	} {
		for _, spec := range []Spec{deploySpec, serviceSpec} {
			for _, execute := range []bool{false, true} {
				got, err := DecodeReviewedParameters(spec, json.RawMessage(raw), execute, time.Now())
				if err != nil {
					t.Fatalf("%s execute=%v %s: unexpected error %v", spec.ID, execute, raw, err)
				}
				if _, ok := got.(LabelParams); !ok {
					t.Fatalf("%s: got %T, want LabelParams", spec.ID, got)
				}
			}
		}
	}

	// pod-template-hash is rejected only on Deployment Pod templates.
	if _, err := DecodeReviewedParameters(deploySpec, json.RawMessage(`{"labelKey":"pod-template-hash","labelValue":"abc"}`), false, time.Now()); err == nil || !strings.Contains(err.Error(), "pod-template-hash") {
		t.Fatalf("expected Deployment to reject pod-template-hash, got %v", err)
	}
	if _, err := DecodeReviewedParameters(serviceSpec, json.RawMessage(`{"labelKey":"pod-template-hash","labelValue":"abc"}`), false, time.Now()); err != nil {
		t.Fatalf("Service selector should accept valid pod-template-hash label key: %v", err)
	}

	for _, bad := range []string{
		``,
		`null`,
		`{}`,
		`{"labelKey":"track"}`,
		`{"labelKey":"track","labelValue":null}`,
		`{"labelKey":"bad key","labelValue":"stable"}`,
		`{"labelKey":"UPPER.example.com/track","labelValue":"stable"}`,
		`{"labelKey":"/track","labelValue":"stable"}`,
		`{"labelKey":"a/b/c","labelValue":"stable"}`,
		`{"labelKey":"track","labelValue":"-bad"}`,
		`{"labelKey":"track","labelValue":"stable","extra":true}`,
		`{"labelKey":"track","labelKey":"other","labelValue":"stable"}`,
	} {
		if _, err := DecodeReviewedParameters(deploySpec, json.RawMessage(bad), false, time.Now()); err == nil {
			t.Errorf("DecodeReviewedParameters(%s) succeeded, want error", bad)
		}
	}
}

func TestContainerResourcesParamsValidation(t *testing.T) {
	spec, ok := LookupByID(ActionDeploymentSetContainerResources)
	if !ok {
		t.Fatal("missing ActionDeploymentSetContainerResources")
	}

	for _, tc := range []struct {
		dimension, supplied, want string
	}{
		{"cpu", "1000m", "1"}, {"cpu", ".5", "500m"}, {"cpu", "1000", "1000"},
		{"memory", "1024Mi", "1Gi"}, {"memory", "1073741824", "1Gi"}, {"memory", "1.25Gi", "1280Mi"},
		{"memory", "2G", "2G"}, {"memory", "1.5Ki", "1536"}, {"memory", "0.000000001G", "1"},
		{"cpu", "100.1m", ""}, {"memory", "1.5", ""}, {"memory", "400m", ""},
		{"memory", "8Ei", ""}, {"cpu", "9223372036854775808m", ""},
		{"cpu", "0", ""}, {"cpu", "-1", ""}, {"cpu", "1e999999999", ""}, {"memory", "0.999999999999999999", ""},
		{"cpu", "+1", ""}, {"cpu", " 1", ""}, {"memory", "1e3", ""}, {"memory", "1K", ""},
	} {
		got, err := DesiredResourceQuantity(tc.supplied, tc.dimension)
		if (err != nil) != (tc.want == "") || string(got) != tc.want {
			t.Errorf("%s %q: %q %v, want %q", tc.dimension, tc.supplied, got, err, tc.want)
		}
	}

	for _, execute := range []bool{false, true} {
		got, err := DecodeReviewedParameters(spec, json.RawMessage(`{"container":"api","resource":"cpu","request":".5","limit":"1000m"}`), execute, time.Now())
		if err != nil {
			t.Fatalf("execute=%v valid params rejected: %v", execute, err)
		}
		want := ContainerResourcesParams{Container: "api", Resource: "cpu", Request: "500m", Limit: "1"}
		if got != want {
			t.Fatalf("execute=%v got %+v, want %+v", execute, got, want)
		}
	}

	for _, bad := range []string{
		``,
		`null`,
		`{}`,
		`{"container":"api","resource":"memory"}`,
		`{"container":"api","resource":"gpu","limit":"1"}`,
		`{"container":"API","resource":"cpu","request":"250m"}`,
		`{"container":null,"resource":"memory","limit":"512Mi"}`,
		`{"container":"api","resource":"memory","request":"256Mi","limit":null}`,
		`{"container":"api","resource":"memory","limit":""}`,
		`{"container":"api","resource":"memory","limit":"512Mi","extra":true}`,
		`{"container":"api","container":"proxy","resource":"memory","limit":"512Mi"}`,
	} {
		if _, err := DecodeReviewedParameters(spec, json.RawMessage(bad), false, time.Now()); err == nil {
			t.Errorf("DecodeReviewedParameters(%s) succeeded, want error", bad)
		}
	}
}
