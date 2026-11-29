package resourceactions

import (
	"encoding/json"
	"reflect"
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
		ActionStatefulSetRestart,
		ActionStatefulSetScale,
		ActionRolloutRestart,
		ActionRolloutScale,
		ActionCronJobResume,
		ActionCronJobSuspend,
		ActionCronJobTrigger,
		ActionPodEvict,
	}
	if len(wantIDs) != 14 {
		t.Fatalf("wantIDs count = %d, want 14", len(wantIDs))
	}

	baseline := Catalog()
	if baseline.ContractVersion != ContractVersion || len(baseline.Actions) != 14 {
		t.Fatalf("Catalog() = (version=%d len=%d), want 1/14", baseline.ContractVersion, len(baseline.Actions))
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

	after := Catalog()
	if !reflect.DeepEqual(after, baseline) {
		t.Fatalf("catalog mutated by caller:\nafter:    %#v\nbaseline: %#v", after, baseline)
	}
	if _, ok := LookupCatalogEntry("apps/Deployment/nonexistent"); ok {
		t.Fatal("LookupCatalogEntry returned true for unknown action")
	}
}

func TestValidateParametersAll14Actions(t *testing.T) {
	for _, entry := range Catalog().Actions {
		t.Run(string(entry.ID), func(t *testing.T) {
			switch entry.ID {
			case ActionDeploymentScale, ActionStatefulSetScale, ActionRolloutScale:
				for _, valid := range []string{`{"replicas":0}`, `{"replicas":3}`, `{"replicas":10000}`} {
					if err := ValidateParameters(entry.ID, json.RawMessage(valid)); err != nil {
						t.Errorf("ValidateParameters(%s, %s) failed: %v", entry.ID, valid, err)
					}
				}
				for _, invalid := range []string{
					``, `null`, `[]`, `{}`,
					`{"replicas":-1}`, `{"replicas":10001}`, `{"replicas":2.5}`, `{"replicas":"2"}`,
					`{"replicas":1e2}`, `{"replicas":+2}`, `{"Replicas":2}`,
					`{"replicas":2,"extra":1}`, `{"replicas":2,"replicas":3}`, `{"replicas":2}{"x":1}`,
				} {
					if err := ValidateParameters(entry.ID, json.RawMessage(invalid)); err == nil {
						t.Errorf("ValidateParameters(%s, %s) unexpectedly succeeded", entry.ID, invalid)
					}
				}
			case ActionDeploymentRollback:
				for _, valid := range []string{`{"revision":1}`, `{"revision":42}`} {
					if err := ValidateParameters(entry.ID, json.RawMessage(valid)); err != nil {
						t.Errorf("ValidateParameters(%s, %s) failed: %v", entry.ID, valid, err)
					}
				}
				for _, invalid := range []string{
					``, `null`, `[]`, `{}`,
					`{"revision":0}`, `{"revision":-1}`, `{"revision":1.5}`, `{"revision":"2"}`,
					`{"revision":1e1}`, `{"revision":+1}`, `{"Revision":2}`,
					`{"revision":2,"extra":true}`, `{"revision":1,"revision":2}`, `{"revision":1} trailing`,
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
		{"missing_namespace", TargetRef{Name: "web"}, ScopeNamespaced},
		{"padded_namespace", TargetRef{Namespace: "shop ", Name: "web"}, ScopeNamespaced},
		{"cluster_with_namespace", TargetRef{Namespace: "default", Name: "node-1"}, ScopeCluster},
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
