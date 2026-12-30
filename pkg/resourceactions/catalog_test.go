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
		ActionDaemonSetRollback,
		ActionDaemonSetSetImages,
		ActionDeploymentPause,
		ActionDeploymentRestart,
		ActionDeploymentResume,
		ActionDeploymentRollback,
		ActionDeploymentScale,
		ActionDeploymentSetImages,
		ActionStatefulSetRestart,
		ActionStatefulSetRollback,
		ActionStatefulSetScale,
		ActionStatefulSetSetImages,
		ActionRolloutAbort,
		ActionRolloutRestart,
		ActionRolloutRetry,
		ActionRolloutRollback,
		ActionRolloutScale,
		ActionWorkflowStop,
		ActionCronJobResume,
		ActionCronJobSuspend,
		ActionCronJobTrigger,
		ActionJobResume,
		ActionJobSuspend,
		ActionCertificateRenew,
		ActionSveltosClusterProfilePause,
		ActionSveltosClusterProfileResume,
		ActionSveltosProfilePause,
		ActionSveltosProfileResume,
		ActionNodeCordon,
		ActionNodeDrain,
		ActionNodeUncordon,
		ActionPodEvict,
		ActionServiceRouteToDeployment,
		ActionExternalSecretSync,
		ActionPushSecretSync,
		ActionFluxHelmReleaseReconcile,
		ActionFluxHelmReleaseResume,
		ActionFluxHelmReleaseSuspend,
		ActionScaledJobPause,
		ActionScaledJobResume,
		ActionScaledObjectPause,
		ActionScaledObjectResume,
		ActionKueueWorkloadResume,
		ActionKueueWorkloadStop,
		ActionFluxKustomizationReconcile,
		ActionFluxKustomizationResume,
		ActionFluxKustomizationSuspend,
		ActionFluxAlertResume,
		ActionFluxAlertSuspend,
		ActionFluxBucketReconcile,
		ActionFluxBucketResume,
		ActionFluxBucketSuspend,
		ActionFluxGitRepositoryReconcile,
		ActionFluxGitRepositoryResume,
		ActionFluxGitRepositorySuspend,
		ActionFluxHelmChartReconcile,
		ActionFluxHelmChartResume,
		ActionFluxHelmChartSuspend,
		ActionFluxHelmRepositoryReconcile,
		ActionFluxHelmRepositoryResume,
		ActionFluxHelmRepositorySuspend,
		ActionFluxOCIRepositoryReconcile,
		ActionFluxOCIRepositoryResume,
		ActionFluxOCIRepositorySuspend,
	}
	if len(wantIDs) != 65 {
		t.Fatalf("wantIDs count = %d, want 65", len(wantIDs))
	}

	baseline := Catalog()
	if baseline.ContractVersion != ContractVersion || len(baseline.Actions) != 65 {
		t.Fatalf("Catalog() = (version=%d len=%d), want 1/65", baseline.ContractVersion, len(baseline.Actions))
	}
	gotIDs := make([]ActionID, len(baseline.Actions))
	for i, entry := range baseline.Actions {
		gotIDs[i] = entry.ID
		key, ok := ParseActionID(entry.ID)
		if !ok || entry.Verb != key.Verb {
			t.Errorf("catalog entry %q verb = %q, want %q", entry.ID, entry.Verb, key.Verb)
		}
		wantScope := ScopeNamespaced
		if entry.ID == ActionNodeCordon || entry.ID == ActionNodeDrain || entry.ID == ActionNodeUncordon || entry.ID == ActionSveltosClusterProfilePause || entry.ID == ActionSveltosClusterProfileResume {
			wantScope = ScopeCluster
		}
		if entry.Scope != wantScope {
			t.Errorf("catalog entry %q scope = %q, want %q", entry.ID, entry.Scope, wantScope)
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
	setImagesEntry, ok := LookupCatalogEntry(ActionDeploymentSetImages)
	if !ok {
		t.Fatal("LookupCatalogEntry(ActionDeploymentSetImages) returned false")
	}
	updatesSchema := setImagesEntry.ParametersSchema["properties"].(map[string]any)["updates"].(map[string]any)
	updatesSchema["maxItems"] = 999
	itemsSchema := updatesSchema["items"].(map[string]any)
	itemsSchema["required"].([]string)[0] = "tampered"
	itemsSchema["properties"].(map[string]any)["type"].(map[string]any)["enum"].([]string)[0] = "tampered"

	after := Catalog()
	if !reflect.DeepEqual(after, baseline) {
		t.Fatalf("catalog mutated by caller:\nafter:    %#v\nbaseline: %#v", after, baseline)
	}
	if _, ok := LookupCatalogEntry("apps/Deployment/nonexistent"); ok {
		t.Fatal("LookupCatalogEntry returned true for unknown action")
	}
	if _, ok := LookupCatalogEntry("argoproj.io/Rollout/set-images"); ok {
		t.Fatal("LookupCatalogEntry unexpectedly returned Rollout set-images")
	}
}

func TestValidateParametersAllActions(t *testing.T) {
	for _, entry := range Catalog().Actions {
		t.Run(string(entry.ID), func(t *testing.T) {
			switch entry.ID {
			case ActionServiceRouteToDeployment:
				for _, raw := range []string{`{"deployment":"web","key":"example.com/route","value":"v2"}`, `{"deployment":"web","key":"app","value":""}`} {
					if err := ValidateParameters(entry.ID, json.RawMessage(raw)); err != nil {
						t.Error(err)
					}
				}
				for _, raw := range []string{`{}`, `{"key":"app","value":"v2"}`, `{"deployment":"../foo","key":"app","value":"v2"}`, `{"deployment":"web","key":"app"}`, `{"deployment":"web","key":"app","value":null}`, `{"deployment":"web","key":"pod-template-hash","value":"a"}`, `{"deployment":"web","key":"rollouts-pod-template-hash","value":"a"}`, `{"deployment":"web","key":"a","value":"!"}`, `{"deployment":"web","key":"a/b/c","value":"b"}`, `{"deployment":"web","key":"a","value":"b","extra":1}`, `{"deployment":"web","key":"a","key":"b","value":"b"}`} {
					if ValidateParameters(entry.ID, json.RawMessage(raw)) == nil {
						t.Errorf("accepted %s", raw)
					}
				}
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
			case ActionDeploymentRollback, ActionStatefulSetRollback, ActionDaemonSetRollback, ActionRolloutRollback:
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
			case ActionDeploymentSetImages, ActionStatefulSetSetImages, ActionDaemonSetSetImages:
				for _, valid := range []string{
					`{"updates":[{"type":"container","name":"app","image":"repo/app:v2"}]}`,
					`{"updates":[{"type":"initContainer","name":"migrate","image":"ghcr.io/org/migrate:v2@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"},{"type":"container","name":"app","image":"repo/app:v2"}]}`,
				} {
					if err := ValidateParameters(entry.ID, json.RawMessage(valid)); err != nil {
						t.Errorf("ValidateParameters(%s, %s) failed: %v", entry.ID, valid, err)
					}
				}
				for _, invalid := range []string{
					``, `null`, `[]`, `{}`,
					`{"updates":null}`, `{"updates":{}}`, `{"updates":[]}`,
					`{"updates":[null]}`, `{"updates":["app"]}`, `{"updates":[{}]}`,
					`{"updates":[{"type":"container","name":"app","image":"repo/app:v2"}],"extra":1}`,
					`{"updates":[{"type":"container","name":"app","image":"repo/app:v2"}],"updates":[]}`,
					`{"updates":[{"type":"container","name":"app","previousImage":"repo/app:v1","image":"repo/app:v2"}]}`,
					`{"updates":[{"type":"ephemeralContainer","name":"debug","image":"busybox:1.36"}]}`,
					`{"updates":[{"type":1,"name":"app","image":"repo/app:v2"}]}`,
					`{"updates":[{"type":"container","name":"","image":"repo/app:v2"}]}`,
					`{"updates":[{"type":"container","name":" app","image":"repo/app:v2"}]}`,
					`{"updates":[{"type":"container","name":"app\n","image":"repo/app:v2"}]}`,
					`{"updates":[{"type":"container","name":"app","image":""}]}`,
					`{"updates":[{"type":"container","name":"app","image":"repo/app: v2"}]}`,
					`{"updates":[{"type":"container","name":"app","image":"repo/app:v2\t"}]}`,
					`{"updates":[{"type":"container","name":"app","image":"repo/app:v2","name":"app"}]}`,
					`{"updates":[{"type":"container","name":"app","image":"a:1"},{"type":"container","name":"app","image":"a:2"}]}`,
					`{"updates":[{"type":"container","name":"` + strings.Repeat("a", 64) + `","image":"a:1"}]}`,
					`{"updates":[{"type":"container","name":"app","image":"` + strings.Repeat("a", 513) + `"}]}`,
					`{"updates":[{"type":"container","name":"app","image":"a:1"}]} trailing`,
				} {
					if err := ValidateParameters(entry.ID, json.RawMessage(invalid)); err == nil {
						t.Errorf("ValidateParameters(%s, %s) unexpectedly succeeded", entry.ID, invalid)
					}
				}
			case ActionNodeDrain:
				for valid, want := range map[string]DrainParams{
					``:               {},
					`{}`:             {},
					`{"force":true}`: {Force: true},
					`{"deleteEmptyDirData":true,"force":false}`: {DeleteEmptyDirData: true},
				} {
					got, err := DecodeParameters(entry.ID, json.RawMessage(valid))
					if err != nil || got != want {
						t.Errorf("DecodeParameters(%s, %q) = %+v, %v; want %+v", entry.ID, valid, got, err, want)
					}
				}
				for _, invalid := range []string{`null`, `[]`, `{"force":1}`, `{"force":"true"}`, `{"force":null}`, `{"Force":true}`, `{"timeout":30}`, `{"force":true,"force":false}`, `{}{}`} {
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
		{ActionStatefulSetRollback, "revision", 1, 9007199254740991},
		{ActionDaemonSetRollback, "revision", 1, 9007199254740991},
		{ActionRolloutRollback, "revision", 1, 9007199254740991},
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

func TestSetImagesParametersOrderingSchemaParityAndWireCap(t *testing.T) {
	// 1. Deterministic ordering by (type, name): container before initContainer, then name ascending.
	raw := json.RawMessage(`{"updates":[
		{"type":"initContainer","name":"z-init","image":"init:v2"},
		{"type":"container","name":"sidecar","image":"sidecar:v2"},
		{"type":"initContainer","name":"a-init","image":"init:v1"},
		{"type":"container","name":"app","image":"app:v2"}
	]}`)
	decoded, err := DecodeParameters(ActionDeploymentSetImages, raw)
	if err != nil {
		t.Fatalf("DecodeParameters(set-images): %v", err)
	}
	got := decoded.(SetImagesParams)
	want := SetImagesParams{Updates: []SetImageUpdate{
		{Type: WorkloadContainerTypeRegular, Name: "app", Image: "app:v2"},
		{Type: WorkloadContainerTypeRegular, Name: "sidecar", Image: "sidecar:v2"},
		{Type: WorkloadContainerTypeInit, Name: "a-init", Image: "init:v1"},
		{Type: WorkloadContainerTypeInit, Name: "z-init", Image: "init:v2"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DecodeParameters sorted updates = %#v, want %#v", got, want)
	}

	// 2. Schema bounds match parser bounds and max-size ExecuteRequest fits inside 16 KiB wire cap.
	for _, id := range []ActionID{ActionDeploymentSetImages, ActionStatefulSetSetImages, ActionDaemonSetSetImages} {
		entry, ok := LookupCatalogEntry(id)
		if !ok {
			t.Fatalf("missing catalog entry %s", id)
		}
		if entry.Observe || entry.Family != FamilyWorkloadImages || entry.Verb != "set-images" {
			t.Fatalf("%s catalog entry = %+v", id, entry)
		}
		updatesSchema := entry.ParametersSchema["properties"].(map[string]any)["updates"].(map[string]any)
		if updatesSchema["minItems"] != minSetImageUpdates || updatesSchema["maxItems"] != maxSetImageUpdates {
			t.Fatalf("%s updates bounds = (%v, %v)", id, updatesSchema["minItems"], updatesSchema["maxItems"])
		}
		itemProps := updatesSchema["items"].(map[string]any)["properties"].(map[string]any)
		nameSchema := itemProps["name"].(map[string]any)
		imageSchema := itemProps["image"].(map[string]any)
		if nameSchema["maxLength"] != maxSetImageContainerNameLen ||
			imageSchema["maxLength"] != maxSetImageRefLen {
			t.Fatalf("%s item maxLength = %#v", id, itemProps)
		}
		if nameSchema["pattern"] != setImagePrintableASCIIPattern ||
			imageSchema["pattern"] != setImagePrintableASCIIPattern {
			t.Fatalf("%s item pattern = (%v, %v), want %q", id, nameSchema["pattern"], imageSchema["pattern"], setImagePrintableASCIIPattern)
		}
	}

	re, err := regexp.Compile(setImagePrintableASCIIPattern)
	if err != nil {
		t.Fatalf("compile set-images schema pattern %q: %v", setImagePrintableASCIIPattern, err)
	}
	for b := 0; b <= 0x7f; b++ {
		s := string([]byte{byte(b)})
		wantValid := validatePrintableASCIIField("field", s, maxSetImageContainerNameLen) == nil
		if re.MatchString(s) != wantValid {
			t.Fatalf("pattern %q match(%q) = %v, decoder valid = %v", setImagePrintableASCIIPattern, s, re.MatchString(s), wantValid)
		}
	}
	for _, s := range []string{"", "!", "~", "!app~", "a b", "app\n", "\napp", "é", "\u00a0"} {
		wantValid := validatePrintableASCIIField("field", s, maxSetImageContainerNameLen) == nil
		if re.MatchString(s) != wantValid {
			t.Fatalf("pattern %q match(%q) = %v, decoder valid = %v", setImagePrintableASCIIPattern, s, re.MatchString(s), wantValid)
		}
	}
	for _, valid := range []string{
		`{"updates":[{"type":"container","name":"!","image":"~"}]}`,
	} {
		if err := ValidateParameters(ActionDeploymentSetImages, json.RawMessage(valid)); err != nil {
			t.Fatalf("ValidateParameters(%s) failed: %v", valid, err)
		}
	}
	for _, invalid := range []string{
		`{"updates":[{"type":"container","name":"app\u007f","image":"repo/app:v1"}]}`,
		`{"updates":[{"type":"container","name":"appé","image":"repo/app:v1"}]}`,
		`{"updates":[{"type":"container","name":"app","image":"repo/app:v1\u007f"}]}`,
		`{"updates":[{"type":"container","name":"app","image":"repo/app:v1é"}]}`,
	} {
		if err := ValidateParameters(ActionDeploymentSetImages, json.RawMessage(invalid)); err == nil {
			t.Fatalf("ValidateParameters(%s) unexpectedly succeeded", invalid)
		}
	}

	maxUpdates := make([]SetImageUpdate, maxSetImageUpdates)
	for i := range maxUpdates {
		prefix := "c" + string(rune('a'+i)) + "-"
		maxUpdates[i] = SetImageUpdate{
			Type:  WorkloadContainerTypeInit,
			Name:  prefix + strings.Repeat("n", maxSetImageContainerNameLen-len(prefix)),
			Image: strings.Repeat("r", maxSetImageRefLen),
		}
	}
	maxParamsBytes, err := json.Marshal(SetImagesParams{Updates: maxUpdates})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeParameters(ActionDeploymentSetImages, maxParamsBytes); err != nil {
		t.Fatalf("max-bounds SetImagesParams rejected: %v", err)
	}

	// Worst-case ExecuteRequest carrying max-bounds parameters, target, executionId, and FromPreview must fit inside 16 KiB.
	longNS := strings.Repeat("n", 63)
	longName := strings.Repeat("w", 253)
	preBytes, _ := json.Marshal(map[string]any{
		"object": map[string]any{
			"apiVersion": "apps/v1",
			"kind":       "StatefulSet",
			"namespace":  longNS,
			"name":       longName,
			"uid":        "12345678-1234-1234-1234-1234567890ab",
		},
		"strategy":        "resource_version",
		"uid":             "12345678-1234-1234-1234-1234567890ab",
		"resourceVersion": strings.Repeat("9", 32),
	})
	execReqBytes, err := json.Marshal(ExecuteRequest{
		Target:      TargetRef{Namespace: longNS, Name: longName},
		Parameters:  maxParamsBytes,
		ExecutionID: strings.Repeat("e", maxExecutionIDLen),
		FromPreview: &FromPreview{
			Digest:        DigestPrefix + strings.Repeat("a", 64),
			ActionVersion: 1,
			APIVersion:    "apps/v1",
			Preconditions: []json.RawMessage{preBytes},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	const maxWireBodyBytes = 16 << 10
	if len(execReqBytes) > maxWireBodyBytes {
		t.Fatalf("max-bounds ExecuteRequest size = %d bytes, exceeds 16 KiB wire cap (%d)", len(execReqBytes), maxWireBodyBytes)
	}

	// Exceeding maxItems (17) fails validation.
	tooMany := append(slices.Clone(maxUpdates), SetImageUpdate{
		Type:  WorkloadContainerTypeRegular,
		Name:  "extra",
		Image: "repo/extra:v1",
	})
	tooManyBytes, _ := json.Marshal(SetImagesParams{Updates: tooMany})
	if err := ValidateParameters(ActionDeploymentSetImages, tooManyBytes); err == nil {
		t.Fatal("ValidateParameters accepted 17 updates (exceeding maxItems 16)")
	}
}
