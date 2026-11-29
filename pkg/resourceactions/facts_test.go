package resourceactions

import (
	"encoding/json"
	"reflect"
	"testing"
)

func mustMarshalFactValue(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal fact value %T: %v", v, err)
	}
	return raw
}

func TestFactMarshalJSONClosedShapes(t *testing.T) {
	t.Run("known_absent_emits_explicit_null_value", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			fact Fact
		}{
			{
				name: "nil_raw_message",
				fact: Fact{State: FactStateKnown, Reason: "ignored_reason"},
			},
			{
				name: "empty_raw_message",
				fact: Fact{State: FactStateKnown, Value: json.RawMessage{}, Reason: "ignored_reason"},
			},
			{
				name: "explicit_null_raw_message",
				fact: Fact{State: FactStateKnown, Value: json.RawMessage("null"), Reason: "ignored_reason"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				raw, err := json.Marshal(tc.fact)
				if err != nil {
					t.Fatalf("Marshal: %v", err)
				}
				if got, want := string(raw), `{"state":"known","value":null}`; got != want {
					t.Fatalf("json = %s, want %s", got, want)
				}
			})
		}
	})

	t.Run("incomplete_emits_reason_without_value", func(t *testing.T) {
		raw, err := json.Marshal(Fact{
			State: FactStateIncomplete,
			Value: mustMarshalFactValue(t, &AutoscalerFactValue{
				Controllers: []FactControllerRef{{Group: "autoscaling", Kind: "HorizontalPodAutoscaler", Namespace: "prod", Name: "hidden"}},
			}),
			Reason: "user_forbidden",
		})
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		if got, want := string(raw), `{"state":"incomplete","reason":"user_forbidden"}`; got != want {
			t.Fatalf("json = %s, want %s", got, want)
		}
	})

	t.Run("known_autoscaler_tiny_identity_fields_only", func(t *testing.T) {
		raw, err := json.Marshal(Fact{
			State: FactStateKnown,
			Value: mustMarshalFactValue(t, &AutoscalerFactValue{
				Controllers: []FactControllerRef{{
					Group:     "autoscaling",
					Kind:      "HorizontalPodAutoscaler",
					Namespace: "prod",
					Name:      "web-hpa",
				}},
			}),
		})
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		want := `{"state":"known","value":{"controllers":[{"group":"autoscaling","kind":"HorizontalPodAutoscaler","namespace":"prod","name":"web-hpa"}]}}`
		if string(raw) != want {
			t.Fatalf("json = %s, want %s", raw, want)
		}
	})

	t.Run("known_gitops_compact_identity_policy_and_optional_via", func(t *testing.T) {
		yes, no := true, false
		raw, err := json.Marshal(Fact{
			State: FactStateKnown,
			Value: mustMarshalFactValue(t, &GitOpsFactValue{
				Controllers: []GitOpsFactController{{
					Group:     "argoproj.io",
					Kind:      "Application",
					Namespace: "argocd",
					Name:      "web-app",
					Auto:      &yes,
					SelfHeal:  &no,
					Prune:     &yes,
				}},
			}),
		})
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		want := `{"state":"known","value":{"controllers":[{"group":"argoproj.io","kind":"Application","namespace":"argocd","name":"web-app","auto":true,"selfHeal":false,"prune":true}]}}`
		if string(raw) != want {
			t.Fatalf("json = %s, want %s", raw, want)
		}

		rawVia, err := json.Marshal(Fact{
			State: FactStateKnown,
			Value: mustMarshalFactValue(t, &GitOpsFactValue{
				Controllers: []GitOpsFactController{{
					Group:     "argoproj.io",
					Kind:      "Application",
					Namespace: "argocd",
					Name:      "platform",
				}},
				Via: &FactControllerRef{
					Group:     "example.io",
					Kind:      "Widget",
					Namespace: "prod",
					Name:      "shop",
				},
			}),
		})
		if err != nil {
			t.Fatalf("Marshal via: %v", err)
		}
		wantVia := `{"state":"known","value":{"controllers":[{"group":"argoproj.io","kind":"Application","namespace":"argocd","name":"platform"}],"via":{"group":"example.io","kind":"Widget","namespace":"prod","name":"shop"}}}`
		if string(rawVia) != wantVia {
			t.Fatalf("json with via = %s, want %s", rawVia, wantVia)
		}
	})
}

func TestFactTypedDecoders(t *testing.T) {
	t.Run("autoscaler_known_present", func(t *testing.T) {
		want := &AutoscalerFactValue{
			Controllers: []FactControllerRef{{
				Group:     "autoscaling",
				Kind:      "HorizontalPodAutoscaler",
				Namespace: "prod",
				Name:      "web-hpa",
			}},
		}
		var fact Fact
		wire := `{"state":"known","value":{"controllers":[{"group":"autoscaling","kind":"HorizontalPodAutoscaler","namespace":"prod","name":"web-hpa"}]}}`
		if err := json.Unmarshal([]byte(wire), &fact); err != nil {
			t.Fatalf("Unmarshal: %v", err)
		}
		if fact.State != FactStateKnown || fact.Reason != "" {
			t.Fatalf("fact metadata = (state=%q reason=%q), want known/empty", fact.State, fact.Reason)
		}
		got, err := fact.Autoscaler()
		if err != nil {
			t.Fatalf("Autoscaler(): %v", err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Autoscaler() = %#v, want %#v", got, want)
		}
	})

	t.Run("gitops_known_present_with_policy_and_via", func(t *testing.T) {
		yes, no := true, false
		want := &GitOpsFactValue{
			Controllers: []GitOpsFactController{{
				Group:     "argoproj.io",
				Kind:      "Application",
				Namespace: "argocd",
				Name:      "web-app",
				Auto:      &yes,
				SelfHeal:  &no,
				Prune:     &yes,
				Suspended: &no,
			}},
			Via: &FactControllerRef{
				Group:     "apps",
				Kind:      "Deployment",
				Namespace: "prod",
				Name:      "web",
			},
		}
		var fact Fact
		wire := `{"state":"known","value":{"controllers":[{"group":"argoproj.io","kind":"Application","namespace":"argocd","name":"web-app","auto":true,"selfHeal":false,"prune":true,"suspended":false}],"via":{"group":"apps","kind":"Deployment","namespace":"prod","name":"web"}}}`
		if err := json.Unmarshal([]byte(wire), &fact); err != nil {
			t.Fatalf("Unmarshal: %v", err)
		}
		if fact.State != FactStateKnown || fact.Reason != "" {
			t.Fatalf("fact metadata = (state=%q reason=%q), want known/empty", fact.State, fact.Reason)
		}
		got, err := fact.GitOps()
		if err != nil {
			t.Fatalf("GitOps(): %v", err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("GitOps() = %#v, want %#v", got, want)
		}
	})

	t.Run("known_absent_returns_nil_without_error", func(t *testing.T) {
		var fromWire Fact
		if err := json.Unmarshal([]byte(`{"state":"known","value":null}`), &fromWire); err != nil {
			t.Fatalf("Unmarshal: %v", err)
		}
		for _, tc := range []struct {
			name string
			fact Fact
		}{
			{name: "wire_null", fact: fromWire},
			{name: "nil_value", fact: Fact{State: FactStateKnown}},
			{name: "empty_value", fact: Fact{State: FactStateKnown, Value: json.RawMessage{}}},
			{name: "whitespace_null", fact: Fact{State: FactStateKnown, Value: json.RawMessage(" null \n")}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if tc.fact.State != FactStateKnown || tc.fact.Reason != "" {
					t.Fatalf("fact metadata = (state=%q reason=%q), want known/empty", tc.fact.State, tc.fact.Reason)
				}
				if auto, err := tc.fact.Autoscaler(); err != nil || auto != nil {
					t.Fatalf("Autoscaler() = (%#v, %v), want (nil, nil)", auto, err)
				}
				if gitops, err := tc.fact.GitOps(); err != nil || gitops != nil {
					t.Fatalf("GitOps() = (%#v, %v), want (nil, nil)", gitops, err)
				}
			})
		}
	})

	t.Run("incomplete_preserves_state_and_reason_without_decoding_value", func(t *testing.T) {
		var fromWire Fact
		if err := json.Unmarshal([]byte(`{"state":"incomplete","reason":"user_forbidden"}`), &fromWire); err != nil {
			t.Fatalf("Unmarshal: %v", err)
		}
		for _, tc := range []struct {
			name string
			fact Fact
		}{
			{name: "wire_incomplete", fact: fromWire},
			{name: "incomplete_ignores_raw_value", fact: Fact{State: FactStateIncomplete, Value: json.RawMessage(`{broken`), Reason: "user_forbidden"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if tc.fact.State != FactStateIncomplete || tc.fact.Reason != "user_forbidden" {
					t.Fatalf("fact metadata = (state=%q reason=%q), want incomplete/user_forbidden", tc.fact.State, tc.fact.Reason)
				}
				if auto, err := tc.fact.Autoscaler(); err != nil || auto != nil {
					t.Fatalf("Autoscaler() = (%#v, %v), want (nil, nil)", auto, err)
				}
				if gitops, err := tc.fact.GitOps(); err != nil || gitops != nil {
					t.Fatalf("GitOps() = (%#v, %v), want (nil, nil)", gitops, err)
				}
			})
		}
	})

	t.Run("malformed_known_value_returns_error", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			value json.RawMessage
		}{
			{name: "invalid_json", value: json.RawMessage(`{broken`)},
			{name: "wrong_root_type", value: json.RawMessage(`"not-an-object"`)},
			{name: "array_root", value: json.RawMessage(`[]`)},
			{name: "trailing_tokens", value: json.RawMessage(`{"controllers":[]} extra`)},
			{name: "trailing_after_null", value: json.RawMessage(`null extra`)},
			{name: "wrong_controllers_type", value: json.RawMessage(`{"controllers":"nope"}`)},
			{name: "missing_controllers", value: json.RawMessage(`{}`)},
			{name: "null_controllers", value: json.RawMessage(`{"controllers":null}`)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := Fact{State: FactStateKnown, Value: tc.value}
				if auto, err := f.Autoscaler(); err == nil || auto != nil {
					t.Fatalf("Autoscaler(%s) = (%#v, %v), want (nil, error)", tc.value, auto, err)
				}
				if gitops, err := f.GitOps(); err == nil || gitops != nil {
					t.Fatalf("GitOps(%s) = (%#v, %v), want (nil, error)", tc.value, gitops, err)
				}
			})
		}

		badGitOpsPolicy := Fact{
			State: FactStateKnown,
			Value: json.RawMessage(`{"controllers":[{"group":"argoproj.io","kind":"Application","namespace":"argocd","name":"web-app","auto":"yes"}]}`),
		}
		if gitops, err := badGitOpsPolicy.GitOps(); err == nil || gitops != nil {
			t.Fatalf("GitOps(bad policy flag) = (%#v, %v), want (nil, error)", gitops, err)
		}
	})
}
