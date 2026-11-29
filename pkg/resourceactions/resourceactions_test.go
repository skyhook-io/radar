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
		{ActionKey{Group: "apps", Kind: "Deployment", Action: "setContainerResources"}, ActionDeploymentSetContainerResources},
		{ActionKey{Group: "apps", Kind: "Deployment", Action: "setPodTemplateLabel"}, ActionDeploymentSetPodTemplateLabel},
		{ActionKey{Group: "", Kind: "Service", Action: "setServiceSelectorLabel"}, ActionServiceSetSelectorLabel},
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

	// Routing actions keep evidence permissions distinct from write dispatch:
	// no direct unreviewed permissions, read+evidence in PreviewPermissions,
	// and target patch only in ExecutePermissions. Only Service selector
	// pods/endpointslices list permissions are SelectorNarrowed; Deployment
	// label requires an unrestricted Service list.
	for _, tc := range []struct {
		id              ActionID
		wantPreview     []Permission
		wantExecuteOnly Permission
	}{
		{
			id: ActionDeploymentSetContainerResources,
			wantPreview: []Permission{
				{Group: "apps", Resource: "deployments", Verb: "get"},
			},
			wantExecuteOnly: Permission{Group: "apps", Resource: "deployments", Verb: "patch"},
		},
		{
			id: ActionDeploymentSetPodTemplateLabel,
			wantPreview: []Permission{
				{Group: "apps", Resource: "deployments", Verb: "get"},
				{Group: "", Resource: "services", Verb: "list"},
			},
			wantExecuteOnly: Permission{Group: "apps", Resource: "deployments", Verb: "patch"},
		},
		{
			id: ActionServiceSetSelectorLabel,
			wantPreview: []Permission{
				{Group: "", Resource: "services", Verb: "get"},
				{Group: "", Resource: "pods", Verb: "list", SelectorNarrowed: true},
				{Group: "discovery.k8s.io", Resource: "endpointslices", Verb: "list", SelectorNarrowed: true},
			},
			wantExecuteOnly: Permission{Group: "", Resource: "services", Verb: "patch"},
		},
	} {
		spec, ok := LookupByID(tc.id)
		if !ok {
			t.Fatalf("missing spec %q", tc.id)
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
			for _, stage := range []ActionStage{StageAccess, StagePreview, StageExecute} {
				got, err := DecodeActionParameters(spec, json.RawMessage(raw), stage, time.Now())
				if err != nil {
					t.Fatalf("%s stage=%s %s: unexpected error %v", spec.ID, stage, raw, err)
				}
				if _, ok := got.(LabelParams); !ok {
					t.Fatalf("%s: got %T, want LabelParams", spec.ID, got)
				}
			}
		}
	}

	for _, spec := range []Spec{deploySpec, serviceSpec} {
		if _, err := DecodeActionParameters(spec, nil, StageAccess, time.Now()); err != nil {
			t.Fatalf("%s access rejected omitted params: %v", spec.ID, err)
		}
	}

	// pod-template-hash is rejected only on Deployment Pod templates.
	if _, err := DecodeActionParameters(deploySpec, json.RawMessage(`{"labelKey":"pod-template-hash","labelValue":"abc"}`), StagePreview, time.Now()); err == nil || !strings.Contains(err.Error(), "pod-template-hash") {
		t.Fatalf("expected Deployment to reject pod-template-hash, got %v", err)
	}
	if _, err := DecodeActionParameters(serviceSpec, json.RawMessage(`{"labelKey":"pod-template-hash","labelValue":"abc"}`), StagePreview, time.Now()); err != nil {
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
		if _, err := DecodeActionParameters(deploySpec, json.RawMessage(bad), StagePreview, time.Now()); err == nil {
			t.Errorf("DecodeActionParameters(%s) succeeded, want error", bad)
		}
	}

	// Verify preview/execute decoders cover both routing action IDs while preserving
	// additive nested routing facts and enforcing field/parameter invariants.
	token := strings.Repeat("c", 64)
	svcTarget := ObservedTarget{Group: "", Kind: "Service", Namespace: "prod", Name: "web", UID: "svc-1", ResourceVersion: "7"}
	svcPreview, err := NewActionPreview(
		ActionServiceSetSelectorLabel,
		svcTarget,
		LabelParams{LabelKey: "track", LabelValue: "stable"},
		token,
		struct {
			FieldChange
			RoutingImpact map[string]any `json:"routingImpact"`
		}{
			FieldChange:   FieldChange{Field: `spec.selector["track"]`, Before: nil, After: "stable"},
			RoutingImpact: map[string]any{"proposedReadyPods": map[string]any{"count": 2}},
		},
	)
	if err != nil {
		t.Fatalf("NewActionPreview(service selector): %v", err)
	}
	if !strings.Contains(string(svcPreview.Change), `"routingImpact"`) {
		t.Fatalf("service preview dropped nested routingImpact: %s", svcPreview.Change)
	}
	svcExec, err := NewActionExecuteResult(
		ActionServiceSetSelectorLabel,
		svcTarget,
		OutcomeStored,
		struct {
			FieldChangeResult
			RoutingImpact map[string]any `json:"routingImpact"`
		}{
			FieldChangeResult: FieldChangeResult{Field: `spec.selector["track"]`, Before: nil, After: "stable", ResourceVersion: "8"},
			RoutingImpact:     map[string]any{"verifyEndpointSlices": "/api/services/prod/web/endpointslices"},
		},
	)
	if err != nil {
		t.Fatalf("NewActionExecuteResult(service selector): %v", err)
	}
	if !strings.Contains(string(svcExec.Result), `"routingImpact"`) {
		t.Fatalf("service execute dropped nested routingImpact: %s", svcExec.Result)
	}

	depTarget := ObservedTarget{Group: "apps", Kind: "Deployment", Namespace: "prod", Name: "web", UID: "dep-1", ResourceVersion: "7", Generation: 2}
	depPreview, err := NewActionPreview(
		ActionDeploymentSetPodTemplateLabel,
		depTarget,
		LabelParams{LabelKey: "routing.example.com/track", LabelValue: ""},
		token,
		struct {
			FieldChange
			DeploymentServiceImpact map[string]any `json:"deploymentServiceImpact"`
		}{
			FieldChange:             FieldChange{Field: `spec.template.metadata.labels["routing.example.com/track"]`, Before: nil, After: ""},
			DeploymentServiceImpact: map[string]any{"existingServiceSelectors": []string{"web"}, "newServiceSelectors": []string{}},
		},
	)
	if err != nil {
		t.Fatalf("NewActionPreview(deployment label empty value): %v", err)
	}
	if !strings.Contains(string(depPreview.Change), `"deploymentServiceImpact"`) {
		t.Fatalf("deployment preview dropped nested deploymentServiceImpact: %s", depPreview.Change)
	}
	if _, err := NewActionExecuteResult(
		ActionDeploymentSetPodTemplateLabel,
		depTarget,
		OutcomeStored,
		FieldChangeResult{Field: `spec.template.metadata.labels["routing.example.com/track"]`, Before: nil, After: "", ResourceVersion: "8", Generation: 3},
	); err != nil {
		t.Fatalf("NewActionExecuteResult(deployment label empty value): %v", err)
	}

	// Mismatched labelValue or field key or pod-template-hash in preview parameters must fail.
	if _, err := NewActionPreview(ActionServiceSetSelectorLabel, svcTarget, LabelParams{LabelKey: "track", LabelValue: "canary"}, token, FieldChange{Field: `spec.selector["track"]`, After: "stable"}); err == nil {
		t.Error("NewActionPreview accepted mismatched labelValue")
	}
	if _, err := NewActionPreview(ActionServiceSetSelectorLabel, svcTarget, LabelParams{LabelKey: "other", LabelValue: "stable"}, token, FieldChange{Field: `spec.selector["track"]`, After: "stable"}); err == nil {
		t.Error("NewActionPreview accepted mismatched labelKey/field")
	}
	if _, err := NewActionPreview(ActionDeploymentSetPodTemplateLabel, depTarget, LabelParams{LabelKey: "pod-template-hash", LabelValue: "abc"}, token, FieldChange{Field: `spec.template.metadata.labels["pod-template-hash"]`, After: "abc"}); err == nil {
		t.Error("NewActionPreview accepted reserved pod-template-hash on Deployment")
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

	for _, stage := range []ActionStage{StagePreview, StageExecute} {
		got, err := DecodeActionParameters(spec, json.RawMessage(`{"container":"api","resource":"cpu","request":".5","limit":"1000m"}`), stage, time.Now())
		if err != nil {
			t.Fatalf("stage=%v valid params rejected: %v", stage, err)
		}
		want := ContainerResourcesParams{Container: "api", Resource: "cpu", Request: "500m", Limit: "1"}
		if got != want {
			t.Fatalf("stage=%v got %+v, want %+v", stage, got, want)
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
		if _, err := DecodeActionParameters(spec, json.RawMessage(bad), StagePreview, time.Now()); err == nil {
			t.Errorf("DecodeActionParameters(%s) succeeded, want error", bad)
		}
	}
}
