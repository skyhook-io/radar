package resourceactions

import (
	"encoding/json"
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

func TestFactTypedDecoderEdgeCases(t *testing.T) {
	// In-memory nil value (known absence) and incomplete ignoring raw bytes while keeping state/reason.
	for _, tc := range []struct {
		name string
		fact Fact
	}{
		{name: "known_nil_value", fact: Fact{State: FactStateKnown}},
		{name: "incomplete_ignores_raw_value", fact: Fact{State: FactStateIncomplete, Value: json.RawMessage(`{broken`), Reason: "user_forbidden"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if auto, err := tc.fact.Autoscaler(); err != nil || auto != nil {
				t.Fatalf("Autoscaler() = (%#v, %v), want (nil, nil)", auto, err)
			}
			if gitops, err := tc.fact.GitOps(); err != nil || gitops != nil {
				t.Fatalf("GitOps() = (%#v, %v), want (nil, nil)", gitops, err)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		value json.RawMessage
	}{
		{name: "empty_bytes", value: json.RawMessage{}},
		{name: "invalid_json", value: json.RawMessage(`{broken`)},
		{name: "wrong_root_type", value: json.RawMessage(`"not-an-object"`)},
		{name: "obsolete_flat_shape", value: json.RawMessage(`{"kind":"HorizontalPodAutoscaler","name":"checkout-hpa"}`)},
		{name: "null_controllers", value: json.RawMessage(`{"controllers":null}`)},
		{name: "wrong_controllers_type", value: json.RawMessage(`{"controllers":"nope"}`)},
	} {
		t.Run("malformed_"+tc.name, func(t *testing.T) {
			f := Fact{State: FactStateKnown, Value: tc.value}
			if auto, err := f.Autoscaler(); err == nil || auto != nil {
				t.Fatalf("Autoscaler(%s) = (%#v, %v), want (nil, error)", tc.value, auto, err)
			}
			if gitops, err := f.GitOps(); err == nil || gitops != nil {
				t.Fatalf("GitOps(%s) = (%#v, %v), want (nil, error)", tc.value, gitops, err)
			}
		})
	}

	t.Run("malformed_gitops_policy_flag", func(t *testing.T) {
		f := Fact{
			State: FactStateKnown,
			Value: json.RawMessage(`{"controllers":[{"group":"argoproj.io","kind":"Application","namespace":"argocd","name":"web-app","auto":"yes"}]}`),
		}
		if gitops, err := f.GitOps(); err == nil || gitops != nil {
			t.Fatalf("GitOps(bad policy flag) = (%#v, %v), want (nil, error)", gitops, err)
		}
	})
}
