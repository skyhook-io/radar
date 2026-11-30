package resourceactions

import (
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestPublicCatalogInventoryAndImmutability(t *testing.T) {
	wantIDs := []ActionID{
		ActionDaemonSetRestart,
		ActionDeploymentPause,
		ActionDeploymentRestart,
		ActionDeploymentResume,
		ActionDeploymentRollback,
		ActionDeploymentScale,
		ActionDeploymentSetContainerResources,
		ActionStatefulSetRestart,
		ActionStatefulSetScale,
		ActionRolloutRestart,
		ActionRolloutScale,
		ActionCronJobResume,
		ActionCronJobSuspend,
		ActionCronJobTrigger,
		ActionPodEvict,
	}
	if len(wantIDs) != 15 {
		t.Fatalf("wantIDs count = %d, want 15", len(wantIDs))
	}

	baseline := Catalog()
	if baseline.ContractVersion != ContractVersion || len(baseline.Actions) != 15 {
		t.Fatalf("Catalog() = (version=%d len=%d), want 1/15", baseline.ContractVersion, len(baseline.Actions))
	}
	gotIDs := make([]ActionID, len(baseline.Actions))
	for i, entry := range baseline.Actions {
		gotIDs[i] = entry.ID
		key, ok := ParseActionID(entry.ID)
		if !ok || entry.Verb != key.Verb {
			t.Errorf("catalog entry %q verb = %q, want %q", entry.ID, entry.Verb, key.Verb)
		}
	}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("Catalog().Actions IDs = %v, want %v", gotIDs, wantIDs)
	}

	// Mutating every mutable layer of returned catalog values must not affect future calls.
	mutated := Catalog()
	mutated.Actions[0].ID = "mutated/Kind/verb"
	mutated.Actions[0].Verb = "tampered"
	mutated.Actions[0].ParametersSchema["additionalProperties"] = true
	mutated.Actions[0].ParametersSchema["injected"] = "bad"
	if props, ok := mutated.Actions[0].ParametersSchema["properties"].(map[string]any); ok {
		props["injected"] = map[string]any{"type": "string"}
	}
	scaleEntry, ok := LookupCatalogEntry(ActionDeploymentScale)
	if !ok {
		t.Fatal("LookupCatalogEntry(ActionDeploymentScale) returned false")
	}
	scaleEntry.ParametersSchema["required"].([]string)[0] = "tampered"
	scaleEntry.ParametersSchema["properties"].(map[string]any)["replicas"].(map[string]any)["maximum"] = int64(999999)
	sizingEntry, ok := LookupCatalogEntry(ActionDeploymentSetContainerResources)
	if !ok {
		t.Fatal("LookupCatalogEntry(ActionDeploymentSetContainerResources) returned false")
	}
	sizingEntry.ParametersSchema["properties"].(map[string]any)["resource"].(map[string]any)["enum"].([]string)[0] = "gpu"
	sizingEntry.ParametersSchema["anyOf"].([]map[string]any)[0]["required"].([]string)[0] = "tampered"
	sizingEntry.ParametersSchema["allOf"].([]map[string]any)[0]["then"].(map[string]any)["properties"].(map[string]any)["request"].(map[string]any)["pattern"] = ".*"

	after := Catalog()
	if !reflect.DeepEqual(after, baseline) {
		t.Fatalf("catalog mutated by caller:\nafter:    %#v\nbaseline: %#v", after, baseline)
	}
	if _, ok := LookupCatalogEntry("apps/Deployment/nonexistent"); ok {
		t.Fatal("LookupCatalogEntry returned true for unknown action")
	}
}

func TestValidateParametersAll15Actions(t *testing.T) {
	for _, entry := range Catalog().Actions {
		t.Run(string(entry.ID), func(t *testing.T) {
			switch entry.ID {
			case ActionDeploymentScale, ActionStatefulSetScale, ActionRolloutScale:
				for _, valid := range []string{`{"replicas":0}`, `{"replicas":-0.0}`, `{"replicas":1.0}`, `{"replicas":1e0}`, `{"replicas":1.0e1}`, `{"replicas":1e2}`, `{"replicas":100e-2}`, `{"replicas":10000}`, `{"replicas":1e4}`} {
					if err := ValidateParameters(entry.ID, json.RawMessage(valid)); err != nil {
						t.Errorf("ValidateParameters(%s, %s) failed: %v", entry.ID, valid, err)
					}
				}
				for _, invalid := range []string{
					``, `null`, `[]`, `{}`,
					`{"replicas":-1}`, `{"replicas":10001}`, `{"replicas":2.5}`, `{"replicas":1e-1}`, `{"replicas":1.00000000000000001}`, `{"replicas":"2"}`,
					`{"replicas":+2}`, `{"Replicas":2}`,
					`{"replicas":2,"extra":1}`, `{"replicas":2,"replicas":3}`, `{"replicas":2}{"x":1}`,
				} {
					if err := ValidateParameters(entry.ID, json.RawMessage(invalid)); err == nil {
						t.Errorf("ValidateParameters(%s, %s) unexpectedly succeeded", entry.ID, invalid)
					}
				}
			case ActionDeploymentRollback:
				for _, valid := range []string{`{"revision":1}`, `{"revision":1.0}`, `{"revision":1e0}`, `{"revision":1.0e1}`, `{"revision":1e1}`, `{"revision":42}`, `{"revision":9007199254740991}`, `{"revision":9.007199254740991e15}`} {
					if err := ValidateParameters(entry.ID, json.RawMessage(valid)); err != nil {
						t.Errorf("ValidateParameters(%s, %s) failed: %v", entry.ID, valid, err)
					}
				}
				for _, invalid := range []string{
					``, `null`, `[]`, `{}`,
					`{"revision":0}`, `{"revision":-0}`, `{"revision":-1}`, `{"revision":1.5}`, `{"revision":1e-1}`, `{"revision":9007199254740992}`, `{"revision":9007199254740993}`, `{"revision":9007199254740990.5}`, `{"revision":"2"}`,
					`{"revision":+1}`, `{"Revision":2}`,
					`{"revision":2,"extra":true}`, `{"revision":1,"revision":2}`, `{"revision":1} trailing`,
				} {
					if err := ValidateParameters(entry.ID, json.RawMessage(invalid)); err == nil {
						t.Errorf("ValidateParameters(%s, %s) unexpectedly succeeded", entry.ID, invalid)
					}
				}
			case ActionDeploymentSetContainerResources:
				for _, valid := range []string{
					`{"container":"api","resource":"cpu","request":".5","limit":"1000m"}`,
					`{"container":"api","resource":"cpu","request":"250m"}`,
					`{"container":"api","resource":"memory","limit":"1024Mi"}`,
					`{"container":"api","resource":"memory","request":"1.5Ki","limit":"2G"}`,
				} {
					if err := ValidateParameters(entry.ID, json.RawMessage(valid)); err != nil {
						t.Errorf("ValidateParameters(%s, %s) failed: %v", entry.ID, valid, err)
					}
				}
				for _, invalid := range []string{
					``, `null`, `[]`, `{}`,
					`{"container":"api","resource":"memory"}`,
					`{"container":"api","resource":"gpu","limit":"1"}`,
					`{"container":"API","resource":"cpu","request":"250m"}`,
					`{"container":"","resource":"cpu","request":"250m"}`,
					`{"container":null,"resource":"memory","limit":"512Mi"}`,
					`{"container":"api","resource":"memory","request":"256Mi","limit":null}`,
					`{"container":"api","resource":"memory","limit":""}`,
					`{"container":"api","resource":"cpu","request":500}`,
					`{"container":"api","resource":"cpu","request":"0"}`,
					`{"container":"api","resource":"cpu","request":"-1"}`,
					`{"container":"api","resource":"cpu","request":"100.1m"}`,
					`{"container":"api","resource":"memory","limit":"8Ei"}`,
					`{"container":"api","resource":"memory","limit":"512Mi","extra":true}`,
					`{"container":"api","container":"proxy","resource":"memory","limit":"512Mi"}`,
					`{"container":"api","resource":"memory","limit":"512Mi"} trailing`,
				} {
					if err := ValidateParameters(entry.ID, json.RawMessage(invalid)); err == nil {
						t.Errorf("ValidateParameters(%s, %s) unexpectedly succeeded", entry.ID, invalid)
					}
				}
			default:
				for _, valid := range []string{``, `   `, `{}`} {
					if err := ValidateParameters(entry.ID, json.RawMessage(valid)); err != nil {
						t.Errorf("ValidateParameters(%s, %q) failed: %v", entry.ID, valid, err)
					}
				}
				for _, invalid := range []string{`null`, `[]`, `"x"`, `{"a":1}`, `{}{}`} {
					if err := ValidateParameters(entry.ID, json.RawMessage(invalid)); err == nil {
						t.Errorf("ValidateParameters(%s, %s) unexpectedly succeeded", entry.ID, invalid)
					}
				}
			}
		})
	}

	if err := ValidateParameters("apps/Deployment/unknown", json.RawMessage(`{}`)); err == nil {
		t.Fatal("ValidateParameters accepted unknown ActionID")
	}
}

func TestValidateTargetRefAndExecutionID(t *testing.T) {
	if err := ValidateTargetRef(TargetRef{Namespace: "shop", Name: "web"}, ScopeNamespaced); err != nil {
		t.Fatalf("valid namespaced target failed: %v", err)
	}
	// Path-segment validation must not broaden to strict DNS-label rules.
	if err := ValidateTargetRef(TargetRef{Namespace: "shop", Name: "system:App_1.v2"}, ScopeNamespaced); err != nil {
		t.Fatalf("legitimate non-DNS path segment target failed: %v", err)
	}
	if err := ValidateTargetRef(TargetRef{Name: "node-1"}, ScopeCluster); err != nil {
		t.Fatalf("valid cluster target failed: %v", err)
	}
	for _, tc := range []struct {
		name   string
		target TargetRef
		scope  TargetScope
	}{
		{"empty_name", TargetRef{Namespace: "shop"}, ScopeNamespaced},
		{"padded_name", TargetRef{Namespace: "shop", Name: " web"}, ScopeNamespaced},
		{"dot_name", TargetRef{Namespace: "shop", Name: "."}, ScopeNamespaced},
		{"dotdot_name", TargetRef{Namespace: "shop", Name: ".."}, ScopeNamespaced},
		{"slash_name", TargetRef{Namespace: "shop", Name: "web/scale"}, ScopeNamespaced},
		{"percent_name", TargetRef{Namespace: "shop", Name: "web%2fscale"}, ScopeNamespaced},
		{"missing_namespace", TargetRef{Name: "web"}, ScopeNamespaced},
		{"padded_namespace", TargetRef{Namespace: "shop ", Name: "web"}, ScopeNamespaced},
		{"dotdot_namespace", TargetRef{Namespace: "..", Name: "web"}, ScopeNamespaced},
		{"slash_namespace", TargetRef{Namespace: "shop/other", Name: "web"}, ScopeNamespaced},
		{"percent_namespace", TargetRef{Namespace: "shop%20ns", Name: "web"}, ScopeNamespaced},
		{"cluster_with_namespace", TargetRef{Namespace: "default", Name: "node-1"}, ScopeCluster},
		{"cluster_slash_name", TargetRef{Name: "node/1"}, ScopeCluster},
		{"bad_scope", TargetRef{Name: "web"}, TargetScope("unknown")},
	} {
		if err := ValidateTargetRef(tc.target, tc.scope); err == nil {
			t.Errorf("ValidateTargetRef(%s) unexpectedly succeeded", tc.name)
		}
	}

	for _, valid := range []string{"exec-1", "aZ09_.:-", strings.Repeat("a", 128)} {
		if err := ValidateExecutionID(valid); err != nil {
			t.Errorf("ValidateExecutionID(%q) failed: %v", valid, err)
		}
	}
	for _, invalid := range []string{"", strings.Repeat("a", 129), "exec 1", "exec/1", "exec\n1"} {
		if err := ValidateExecutionID(invalid); err == nil {
			t.Errorf("ValidateExecutionID(%q) unexpectedly succeeded", invalid)
		}
	}
}

func TestParameterIntegerRangeSchemaParityAndBoundedWork(t *testing.T) {
	// Published JSON Schema bounds must match parser min/max exactly.
	for _, tc := range []struct {
		id      ActionID
		field   string
		wantMin int64
		wantMax int64
	}{
		{ActionDeploymentScale, "replicas", 0, 10000},
		{ActionStatefulSetScale, "replicas", 0, 10000},
		{ActionRolloutScale, "replicas", 0, 10000},
		{ActionDeploymentRollback, "revision", 1, 9007199254740991},
	} {
		entry, ok := LookupCatalogEntry(tc.id)
		if !ok {
			t.Fatalf("missing catalog entry %s", tc.id)
		}
		prop := entry.ParametersSchema["properties"].(map[string]any)[tc.field].(map[string]any)
		if prop["type"] != "integer" || prop["minimum"] != tc.wantMin || prop["maximum"] != tc.wantMax {
			t.Fatalf("%s schema.%s = %#v, want integer [%d, %d]", tc.id, tc.field, prop, tc.wantMin, tc.wantMax)
		}
		if err := ValidateParameters(tc.id, json.RawMessage(`{"`+tc.field+`":`+formatInt64(tc.wantMin)+`}`)); err != nil {
			t.Fatalf("%s rejected schema minimum %d: %v", tc.id, tc.wantMin, err)
		}
		if err := ValidateParameters(tc.id, json.RawMessage(`{"`+tc.field+`":`+formatInt64(tc.wantMax)+`}`)); err != nil {
			t.Fatalf("%s rejected schema maximum %d: %v", tc.id, tc.wantMax, err)
		}
		if err := ValidateParameters(tc.id, json.RawMessage(`{"`+tc.field+`":`+formatInt64(tc.wantMin-1)+`}`)); err == nil {
			t.Fatalf("%s accepted below minimum %d", tc.id, tc.wantMin-1)
		}
		if err := ValidateParameters(tc.id, json.RawMessage(`{"`+tc.field+`":`+formatInt64(tc.wantMax+1)+`}`)); err == nil {
			t.Fatalf("%s accepted above maximum %d", tc.id, tc.wantMax+1)
		}
	}

	// Extreme exponents and huge digit counts stay bounded and exact without float64 rounding.
	v, err := DecodeParameters(ActionDeploymentScale, json.RawMessage(`{"replicas":0e999999999999999999999999}`))
	if err != nil || v.(ScaleParams).Replicas != 0 {
		t.Fatalf("0e<huge> scale = (%v, %v), want 0", v, err)
	}
	v, err = DecodeParameters(ActionDeploymentScale, json.RawMessage(`{"replicas":-0e-999999999999999999999999}`))
	if err != nil || v.(ScaleParams).Replicas != 0 {
		t.Fatalf("-0e<-huge> scale = (%v, %v), want 0", v, err)
	}
	v, err = DecodeParameters(ActionDeploymentRollback, json.RawMessage(`{"revision":1e+000000000000000000001}`))
	if err != nil || v.(RollbackParams).Revision != 10 {
		t.Fatalf("leading-zero exponent rollback = (%v, %v), want 10", v, err)
	}
	v, err = DecodeParameters(ActionDeploymentRollback, json.RawMessage(`{"revision":0.`+strings.Repeat("0", 5000)+`1e5001}`))
	if err != nil || v.(RollbackParams).Revision != 1 {
		t.Fatalf("high-precision 1 rollback = (%v, %v), want 1", v, err)
	}
	v, err = DecodeParameters(ActionDeploymentRollback, json.RawMessage(`{"revision":1`+strings.Repeat("0", 5000)+`e-5000}`))
	if err != nil || v.(RollbackParams).Revision != 1 {
		t.Fatalf("cancelling-exponent 1 rollback = (%v, %v), want 1", v, err)
	}
	for _, bad := range []string{
		`{"revision":1e999999999999999999999999}`,
		`{"revision":1e+999999999999999999999999}`,
		`{"revision":1e-999999999999999999999999}`,
		`{"revision":1e9223372036854775807}`,
		`{"revision":10e-9223372036854775808}`,
		`{"revision":1.5e999999999999999999999999}`,
		`{"revision":1` + strings.Repeat("0", 5000) + `}`,
		`{"revision":9007199254740991.5}`,
		`{"revision":9007199254740990.5}`,
		`{"revision":1.00000000000000001}`,
		`{"revision":9223372036854775807}`,
		`{"revision":9223372036854775808}`,
		`{"revision":9999999999999999999}`,
	} {
		if err := ValidateParameters(ActionDeploymentRollback, json.RawMessage(bad)); err == nil {
			t.Errorf("ValidateParameters(rollback) accepted invalid/overflow input of len %d", len(bad))
		}
	}

	// Direct int64 range boundaries for parseExactJSONInt64.
	if got, err := parseExactJSONInt64("9223372036854775807"); err != nil || got != 9223372036854775807 {
		t.Fatalf("parseExactJSONInt64(MaxInt64) = (%d, %v)", got, err)
	}
	if got, err := parseExactJSONInt64("-9223372036854775808"); err != nil || got != -9223372036854775808 {
		t.Fatalf("parseExactJSONInt64(MinInt64) = (%d, %v)", got, err)
	}
	if _, err := parseExactJSONInt64("9223372036854775808"); err != errIntOutOfRange {
		t.Fatalf("parseExactJSONInt64(MaxInt64+1) err = %v, want errIntOutOfRange", err)
	}
	if _, err := parseExactJSONInt64("-9223372036854775809"); err != errIntOutOfRange {
		t.Fatalf("parseExactJSONInt64(MinInt64-1) err = %v, want errIntOutOfRange", err)
	}
}

func formatInt64(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestContainerResourcesQuantityValidationAndCanonicalization(t *testing.T) {
	// Verify published JSON Schema patterns for container label and quantity spelling/domain.
	entry, ok := LookupCatalogEntry(ActionDeploymentSetContainerResources)
	if !ok {
		t.Fatal("missing catalog entry for setContainerResources")
	}
	props := entry.ParametersSchema["properties"].(map[string]any)
	containerRE := regexp.MustCompile(props["container"].(map[string]any)["pattern"].(string))
	anyQtyRE := regexp.MustCompile(props["request"].(map[string]any)["pattern"].(string))
	allOf := entry.ParametersSchema["allOf"].([]map[string]any)
	cpuRE := regexp.MustCompile(allOf[0]["then"].(map[string]any)["properties"].(map[string]any)["request"].(map[string]any)["pattern"].(string))
	memRE := regexp.MustCompile(allOf[1]["then"].(map[string]any)["properties"].(map[string]any)["request"].(map[string]any)["pattern"].(string))
	if !containerRE.MatchString("api-1") || containerRE.MatchString("API") || containerRE.MatchString("-api") {
		t.Fatal("container schema pattern failed DNS-1123 checks")
	}
	if !anyQtyRE.MatchString("500m") || !anyQtyRE.MatchString("1.5Gi") || anyQtyRE.MatchString("1e3") || anyQtyRE.MatchString("+1") || anyQtyRE.MatchString("1K") {
		t.Fatal("quantity schema pattern failed spelling checks")
	}
	if !cpuRE.MatchString(".5") || !cpuRE.MatchString("250m") || cpuRE.MatchString("512Mi") {
		t.Fatal("cpu schema pattern failed domain checks")
	}
	if !memRE.MatchString("512Mi") || !memRE.MatchString("2G") || memRE.MatchString("250m") {
		t.Fatal("memory schema pattern failed domain checks")
	}

	for _, tc := range []struct {
		dimension, supplied, want string
	}{
		{"cpu", "1000m", "1"}, {"cpu", ".5", "500m"}, {"cpu", "1000", "1000"},
		{"memory", "1024Mi", "1Gi"}, {"memory", "1073741824", "1Gi"}, {"memory", "1.25Gi", "1280Mi"},
		{"memory", "2G", "2G"}, {"memory", "1.5Ki", "1536"}, {"memory", "0.000000001G", "1"},
		{"cpu", "", ""}, {"gpu", "1", ""},
		{"cpu", "100.1m", ""}, {"memory", "1.5", ""}, {"memory", "400m", ""},
		{"memory", "8Ei", ""}, {"cpu", "9223372036854775808m", ""},
		{"cpu", "0", ""}, {"cpu", "-1", ""}, {"cpu", "1e999999999", ""}, {"memory", "0.999999999999999999", ""},
		{"cpu", "+1", ""}, {"cpu", " 1", ""}, {"memory", "1e3", ""}, {"memory", "1K", ""},
		{"cpu", strings.Repeat("1", 41), ""},
	} {
		got, _, err := parseDesiredResourceQuantity(tc.supplied, tc.dimension)
		if (err != nil) != (tc.want == "") || got != tc.want {
			t.Errorf("parseDesiredResourceQuantity(%q, %q) = (%q, %v), want %q", tc.supplied, tc.dimension, got, err, tc.want)
		}
	}

	got, err := DecodeParameters(ActionDeploymentSetContainerResources, json.RawMessage(`{"container":"api","resource":"cpu","request":".5","limit":"1000m"}`))
	if err != nil {
		t.Fatalf("DecodeParameters valid container resources failed: %v", err)
	}
	want := ContainerResourcesParams{Container: "api", Resource: "cpu", Request: "500m", Limit: "1"}
	if got != want {
		t.Fatalf("DecodeParameters = %+v, want %+v", got, want)
	}

	for _, tc := range []struct {
		n         int64
		dimension string
		want      string
	}{
		{0, "cpu", "0"}, {500, "cpu", "500m"}, {2000, "cpu", "2"},
		{0, "memory", "0"}, {1024 * 1024, "memory", "1Mi"}, {2_000_000_000, "memory", "2G"},
		{-1, "cpu", ""}, {-1, "memory", ""}, {1, "gpu", ""}, {1, "", ""},
	} {
		got, err := CanonicalResourceValue(tc.n, tc.dimension)
		if (err != nil) != (tc.want == "") || got != tc.want {
			t.Errorf("CanonicalResourceValue(%d, %q) = (%q, %v), want %q", tc.n, tc.dimension, got, err, tc.want)
		}
	}
}
