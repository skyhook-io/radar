package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/meaningfulchanges"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

func TestIssuesFilterSchemaDocumentsOnsetProvenanceBindings(t *testing.T) {
	var description string
	for _, field := range reflect.VisibleFields(reflect.TypeOf(issuesInput{})) {
		if field.Tag.Get("json") == "filter,omitempty" {
			description = field.Tag.Get("jsonschema")
		}
	}
	for _, text := range []string{"'active at least since'", "may be Radar's first observation", "Require first_seen != 0 for any age filter", "also require onset_coverage_unknown == 0", "onset_unknown alone does not exclude partially dated groups", "need not share first_seen's anchor", "never subtract resource_created_at from first_seen", "resource_created_at is resource age", "never onset", "int(timestamp(", "earliest evidence-backed", "onset_coverage appears in results only when at least one contributing signal has unknown timing", "last_seen is not an age signal", "a taxonomy, not issue_timing", "besides the subject; 0 if only the subject"} {
		if !strings.Contains(description, text) {
			t.Fatalf("issues filter schema must explain %q; got %q", text, description)
		}
	}
}

func TestGetChangesEmitsApplicationConfigurationClassificationWithoutIssueAwarePromotion(t *testing.T) {
	store := initCorrelationStore(t)
	if err := store.Append(context.Background(), timeline.TimelineEvent{
		ID: "frontend-env", Timestamp: time.Now().Add(-time.Minute),
		Source: timeline.SourceInformer, ClusterContext: k8s.ActiveClusterContext(),
		Kind: "Deployment", Namespace: "shop", Name: "frontend",
		EventType: timeline.EventTypeUpdate,
		Diff: &timeline.DiffInfo{Fields: []timeline.FieldChange{{
			Path: "spec.template.spec.containers[frontend].env[CART_ADDR]",
		}}},
	}); err != nil {
		t.Fatalf("append: %v", err)
	}

	result, _, err := handleGetChanges(context.Background(), nil, getChangesInput{
		Namespace: "shop",
		Limit:     5,
	})
	if err != nil {
		t.Fatalf("handleGetChanges: %v", err)
	}
	var response getChangesResponseMCP
	if err := json.Unmarshal([]byte(extractText(t, result)), &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(response.Changes) != 1 {
		t.Fatalf("changes = %+v, want one entry", response.Changes)
	}
	if !response.Changes[0].ApplicationConfigurationChange || response.Changes[0].NotLinkedToReturnedIssues {
		t.Fatalf("get_changes marker = %+v, want static classification only", response.Changes[0])
	}
}

func TestGetChangesAcceptsDayDuration(t *testing.T) {
	store := initCorrelationStore(t)
	if err := store.Append(context.Background(), timeline.TimelineEvent{
		ID:             "two-weeks-of-history",
		Timestamp:      time.Now().Add(-13 * 24 * time.Hour),
		Source:         timeline.SourceInformer,
		ClusterContext: k8s.ActiveClusterContext(),
		Kind:           "Deployment",
		Namespace:      "dev",
		Name:           "api",
		EventType:      timeline.EventTypeUpdate,
		Diff: &timeline.DiffInfo{Fields: []timeline.FieldChange{{
			Path: "spec.template.spec.containers[api].image",
		}}},
	}); err != nil {
		t.Fatalf("append: %v", err)
	}

	result, _, err := handleGetChanges(context.Background(), nil, getChangesInput{
		Namespace: "dev",
		Since:     "14d",
	})
	if err != nil {
		t.Fatalf("handleGetChanges with 14d: %v", err)
	}
	var response getChangesResponseMCP
	if err := json.Unmarshal([]byte(extractText(t, result)), &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(response.Changes) != 1 || response.Changes[0].Name != "api" {
		t.Fatalf("14d changes = %+v, want the 13-day-old Deployment", response.Changes)
	}
}

func TestGetChangesDistinguishesOutputCappingFromFetchSaturation(t *testing.T) {
	appendChanges := func(t *testing.T, count int) {
		t.Helper()
		store := initCorrelationStore(t)
		for i := 0; i < count; i++ {
			if err := store.Append(context.Background(), timeline.TimelineEvent{
				ID: fmt.Sprintf("config-%03d", i), Timestamp: time.Now().Add(-time.Duration(i+1) * time.Second),
				Source: timeline.SourceInformer, ClusterContext: k8s.ActiveClusterContext(),
				Kind: "Deployment", Namespace: "shop", Name: fmt.Sprintf("frontend-%03d", i),
				EventType: timeline.EventTypeUpdate,
				Diff: &timeline.DiffInfo{Fields: []timeline.FieldChange{{
					Path: "spec.template.spec.containers[frontend].env[CART_ADDR]",
				}}},
			}); err != nil {
				t.Fatalf("append change %d: %v", i, err)
			}
		}
	}

	t.Run("output capped after complete fetch", func(t *testing.T) {
		appendChanges(t, 51)
		for _, tc := range []struct {
			input getChangesInput
			rows  int
			scope string
		}{
			{getChangesInput{Namespace: "shop"}, 20, "this namespace query"},
			{getChangesInput{Since: "5m", Limit: 49}, 49, "this query"},
			{getChangesInput{Namespace: "shop", Since: "5m", Limit: 50}, 50, "this namespace query"},
			{getChangesInput{Kind: "Deployment", Limit: 100}, 50, "this query"},
		} {
			resp, _ := getChangesForTest(t, t.Context(), tc.input)
			want := "Radar finished scanning the visible timeline for " + tc.scope + ". The output limit omitted lower-ranked matches."
			if tc.rows < 50 {
				want += " Raise limit up to 50."
			} else {
				want += " Filter by name= if known."
			}
			want += " Shorten since= only if the shorter window still covers the incident."
			if len(resp.Changes) != tc.rows || resp.NarrowHint != want {
				t.Errorf("%+v: got %d changes and %q, want %d and %q", tc.input, len(resp.Changes), resp.NarrowHint, tc.rows, want)
			}
		}
	})

	t.Run("candidate fetch saturated", func(t *testing.T) {
		appendChanges(t, meaningfulchanges.FetchBound+1)
		resp, _ := getChangesForTest(t, t.Context(), getChangesInput{Namespace: "shop", Limit: 5})
		hint := resp.NarrowHint
		if !strings.Contains(hint, meaningfulchanges.FetchSaturatedGuidance) {
			t.Fatalf("fetch-saturation hint = %q, want %q", hint, meaningfulchanges.FetchSaturatedGuidance)
		}
		if strings.Contains(hint, "finished scanning") || strings.Contains(hint, "Raise limit") {
			t.Fatalf("fetch-saturation hint falsely claims complete observation: %q", hint)
		}
	})
}

func TestIssuesResponseUnlinkedChangesNeverOverlapCorrelatedChanges(t *testing.T) {
	created := time.Now().Add(-10 * time.Minute)
	replicas := int32(1)
	client := fake.NewSimpleClientset(
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "flagd-config", Namespace: "shop"},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "flagd",
				Namespace:         "shop",
				CreationTimestamp: metav1.NewTime(created),
			},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "flagd"}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "flagd"}},
					Spec: corev1.PodSpec{Containers: []corev1.Container{{
						Name:  "flagd",
						Image: "flagd:v1",
						EnvFrom: []corev1.EnvFromSource{{
							ConfigMapRef: &corev1.ConfigMapEnvSource{
								LocalObjectReference: corev1.LocalObjectReference{Name: "flagd-config"},
							},
						}},
					}}},
				},
			},
			Status: appsv1.DeploymentStatus{
				UnavailableReplicas: 1,
				Conditions: []appsv1.DeploymentCondition{{
					Type:               appsv1.DeploymentAvailable,
					Status:             corev1.ConditionFalse,
					LastTransitionTime: metav1.NewTime(created.Add(5 * time.Second)),
				}},
			},
		},
	)
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)

	store := initCorrelationStore(t)
	for _, event := range []timeline.TimelineEvent{
		{
			ID: "flagd-config", Timestamp: time.Now().Add(-12 * time.Minute),
			Source: timeline.SourceInformer, ClusterContext: k8s.ActiveClusterContext(),
			Kind: "ConfigMap", Namespace: "shop", Name: "flagd-config",
			EventType: timeline.EventTypeUpdate,
			Diff: &timeline.DiffInfo{Fields: []timeline.FieldChange{{
				Path: "data.flags.json.flags.adFailure.defaultVariant", OldValue: "off", NewValue: "on",
			}}},
		},
		{
			ID: "frontend-env", Timestamp: time.Now().Add(-5 * time.Minute),
			Source: timeline.SourceInformer, ClusterContext: k8s.ActiveClusterContext(),
			Kind: "Deployment", Namespace: "shop", Name: "frontend",
			EventType: timeline.EventTypeUpdate,
			Diff: &timeline.DiffInfo{Fields: []timeline.FieldChange{{
				Path: "spec.template.spec.containers[frontend].env[CART_ADDR]",
			}}},
		},
	} {
		if err := store.Append(context.Background(), event); err != nil {
			t.Fatalf("append %s: %v", event.ID, err)
		}
	}
	for i := 0; i < 4; i++ {
		if err := store.Append(context.Background(), timeline.TimelineEvent{
			ID: fmt.Sprintf("generic-spec-%d", i), Timestamp: time.Now().Add(-time.Duration(6+i) * time.Minute),
			Source: timeline.SourceInformer, ClusterContext: k8s.ActiveClusterContext(),
			Kind: "Deployment", Namespace: "shop", Name: fmt.Sprintf("generic-%d", i),
			EventType: timeline.EventTypeUpdate,
			Diff: &timeline.DiffInfo{Fields: []timeline.FieldChange{{
				Path: "spec.replicas", OldValue: int32(1), NewValue: int32(2),
			}}},
		}); err != nil {
			t.Fatalf("append generic spec change %d: %v", i, err)
		}
	}

	result, _, err := handleIssuesTool(context.Background(), nil, issuesInput{Namespace: "shop"})
	if err != nil {
		t.Fatalf("handleIssuesTool: %v", err)
	}
	raw := []byte(extractText(t, result))
	var response issuesapi.Response
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("decode raw response: %v", err)
	}
	if response.RecentChangesReason != "recent_changes_with_all_critical_issues_at_creation" {
		t.Fatalf("recent_changes_reason = %q, want creation-time critical branch", response.RecentChangesReason)
	}
	if !response.RecentChangesTruncated {
		t.Fatal("six observed changes recapped to five must set recent_changes_truncated")
	}
	if strings.Contains(response.RecentChangesGuidance, "fetch bound") {
		t.Fatalf("recap-only response must not claim the candidate query saturated: %q", response.RecentChangesGuidance)
	}

	changeKey := func(change issuesapi.RecentChange) string {
		return fmt.Sprintf("%s/%s/%s@%s:%s", change.Kind, change.Namespace, change.Name, change.Timestamp, change.ChangeType)
	}
	correlated := map[string]bool{}
	correlatedFlagdConfig := false
	for _, issue := range response.Issues {
		for _, change := range issue.CorrelatedChanges {
			correlated[changeKey(change)] = true
			if change.Kind == "ConfigMap" && change.Namespace == "shop" && change.Name == "flagd-config" {
				correlatedFlagdConfig = true
			}
		}
	}
	if !correlatedFlagdConfig {
		t.Fatalf("final response did not correlate flagd-config to its failing consumer: %+v", response.Issues)
	}

	unlinkedCount := 0
	explainedConfigFound := false
	for _, change := range response.RecentChanges {
		if change.Kind == "ConfigMap" && change.Namespace == "shop" && change.Name == "flagd-config" {
			explainedConfigFound = true
			if !change.ApplicationConfigurationChange || change.NotLinkedToReturnedIssues {
				t.Fatalf("correlated ConfigMap marker = %+v, want static classification only", change)
			}
		}
		if !change.NotLinkedToReturnedIssues {
			continue
		}
		unlinkedCount++
		if correlated[changeKey(change)] {
			t.Fatalf("final MCP response marks correlated change as not linked: %+v", change)
		}
	}
	if !explainedConfigFound {
		t.Fatalf("final response omitted explained ConfigMap from recent_changes: %+v", response.RecentChanges)
	}
	if unlinkedCount == 0 {
		t.Fatalf("invariant test is vacuous: no not-linked change in recent_changes: %+v", response.RecentChanges)
	}

	recentChanges, ok := wire["recent_changes"].([]any)
	if !ok {
		t.Fatalf("raw recent_changes = %#v, want array", wire["recent_changes"])
	}
	rawUnlinked := 0
	rawLinkedConfig := false
	for _, entry := range recentChanges {
		change, ok := entry.(map[string]any)
		if !ok {
			t.Fatalf("raw recent change = %#v, want object", entry)
		}
		if change["not_linked_to_returned_issues"] == true {
			rawUnlinked++
			if change["application_configuration_change"] != true {
				t.Fatalf("unlinked wire entry lacks static classification: %#v", change)
			}
		}
		if change["kind"] == "ConfigMap" && change["name"] == "flagd-config" {
			rawLinkedConfig = true
			if change["application_configuration_change"] != true {
				t.Fatalf("linked ConfigMap wire entry lacks static classification: %#v", change)
			}
			if _, exists := change["not_linked_to_returned_issues"]; exists {
				t.Fatalf("linked ConfigMap wire entry carries relational marker: %#v", change)
			}
		}
		if _, exists := change["salience"]; exists {
			t.Fatalf("obsolete salience key remains on wire: %#v", change)
		}
	}
	if rawUnlinked == 0 || !rawLinkedConfig {
		t.Fatalf("raw wire assertions are vacuous: unlinked=%d linkedConfig=%v", rawUnlinked, rawLinkedConfig)
	}
	if strings.Contains(string(raw), "prime_suspect") || strings.Contains(string(raw), "config_edit") {
		t.Fatalf("obsolete marker value remains on wire: %s", raw)
	}

	rawIssues, ok := wire["issues"].([]any)
	if !ok {
		t.Fatalf("raw issues = %#v, want array", wire["issues"])
	}
	rawCorrelatedConfig := false
	for _, entry := range rawIssues {
		issue, ok := entry.(map[string]any)
		if !ok {
			t.Fatalf("raw issue = %#v, want object", entry)
		}
		correlatedChanges, _ := issue["correlated_changes"].([]any)
		for _, correlatedEntry := range correlatedChanges {
			change, ok := correlatedEntry.(map[string]any)
			if !ok {
				t.Fatalf("raw correlated change = %#v, want object", correlatedEntry)
			}
			if change["kind"] == "ConfigMap" && change["name"] == "flagd-config" {
				rawCorrelatedConfig = true
				if change["application_configuration_change"] != true {
					t.Fatalf("correlated ConfigMap lacks static classification: %#v", change)
				}
				if _, exists := change["not_linked_to_returned_issues"]; exists {
					t.Fatalf("correlated ConfigMap carries top-level relational marker: %#v", change)
				}
			}
		}
	}
	if !rawCorrelatedConfig {
		t.Fatal("raw response did not contain the expected correlated ConfigMap")
	}

	filteredResult, _, err := handleIssuesTool(context.Background(), nil, issuesInput{
		Namespace: "shop",
		Severity:  "critical",
	})
	if err != nil {
		t.Fatalf("handleIssuesTool severity=critical: %v", err)
	}
	filteredRaw := []byte(extractText(t, filteredResult))
	var filteredResponse issuesapi.Response
	if err := json.Unmarshal(filteredRaw, &filteredResponse); err != nil {
		t.Fatalf("decode filtered response: %v", err)
	}
	for _, change := range filteredResponse.RecentChanges {
		if change.NotLinkedToReturnedIssues {
			t.Fatalf("severity-filtered response promoted a change: %+v", change)
		}
	}
	if !strings.Contains(filteredResponse.RecentChangesGuidance, "severity-filtered") ||
		!strings.Contains(filteredResponse.RecentChangesGuidance, "omitted issue rows may explain them") {
		t.Fatalf("filtered guidance does not disclose fail-closed behavior: %q", filteredResponse.RecentChangesGuidance)
	}
	if strings.Contains(string(filteredRaw), "not_linked_to_returned_issues") {
		t.Fatalf("severity-filtered raw response contains relational marker: %s", filteredRaw)
	}

	completeResult, _, err := handleIssuesTool(context.Background(), nil, issuesInput{
		Namespace: "shop",
		Severity:  "critical,warning",
	})
	if err != nil {
		t.Fatalf("handleIssuesTool severity=critical,warning: %v", err)
	}
	completeRaw := []byte(extractText(t, completeResult))
	var completeResponse issuesapi.Response
	if err := json.Unmarshal(completeRaw, &completeResponse); err != nil {
		t.Fatalf("decode complete-severity response: %v", err)
	}
	completeUnlinked := false
	for _, change := range completeResponse.RecentChanges {
		if change.NotLinkedToReturnedIssues {
			completeUnlinked = true
			break
		}
	}
	if !completeUnlinked {
		t.Fatalf("complete explicit severity set failed to evaluate linkage: %+v", completeResponse.RecentChanges)
	}
	if strings.Contains(completeResponse.RecentChangesGuidance, "severity-filtered") {
		t.Fatalf("complete explicit severity set got filtered guidance: %q", completeResponse.RecentChangesGuidance)
	}
}

func TestGetChangesHelmOnlyOutputCap(t *testing.T) {
	initCorrelationStore(t)
	storage, rel := setupHelmUninstallPreflight(t, nil)
	rel.Info.LastDeployed.Time = time.Now().Add(-time.Minute)
	for _, name := range []string{"cart", "catalog"} {
		rel.Name = name
		if err := storage.Create("sh.helm.release.v1."+name+".v1", rel); err != nil {
			t.Fatal(err)
		}
	}
	resp, raw := getChangesForTest(t, t.Context(), getChangesInput{Namespace: "team-a", Kind: "HelmRelease", Limit: 1})
	if len(resp.Changes) != 1 || resp.Changes[0].Source != "helm" ||
		!strings.Contains(resp.NarrowHint, "output limit omitted") || strings.Contains(resp.NarrowHint, "timeline") {
		t.Fatalf("want a capped Helm result without a timeline claim: %s", raw)
	}
}
