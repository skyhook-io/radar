package resourceactions

import (
	"encoding/json"
	"testing"
)

func TestFactMarshalJSONClosedShapes(t *testing.T) {
	t.Run("known_absent_emits_explicit_null_value", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			fact Fact
		}{
			{
				name: "untyped_nil",
				fact: Fact{State: FactStateKnown, Reason: "ignored_reason"},
			},
			{
				name: "typed_nil_pointer",
				fact: Fact{State: FactStateKnown, Value: (*AutoscalerFactValue)(nil)},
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
			State:  FactStateIncomplete,
			Value:  &AutoscalerFactValue{Controllers: []FactControllerRef{{Group: "autoscaling", Kind: "HorizontalPodAutoscaler", Namespace: "prod", Name: "hidden"}}},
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
			Value: &AutoscalerFactValue{
				Controllers: []FactControllerRef{{
					Group:     "autoscaling",
					Kind:      "HorizontalPodAutoscaler",
					Namespace: "prod",
					Name:      "web-hpa",
				}},
			},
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
			Value: &GitOpsFactValue{
				Controllers: []GitOpsFactController{{
					Group:     "argoproj.io",
					Kind:      "Application",
					Namespace: "argocd",
					Name:      "web-app",
					Auto:      &yes,
					SelfHeal:  &no,
					Prune:     &yes,
				}},
			},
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
			Value: &GitOpsFactValue{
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
			},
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
