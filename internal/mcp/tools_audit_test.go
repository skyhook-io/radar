package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/settings"
	bp "github.com/skyhook-io/radar/pkg/audit"
	"github.com/skyhook-io/radar/pkg/checks"
)

func TestCollectAuditToolFindingsUsesCanonicalSeverity(t *testing.T) {
	raw := []bp.Finding{
		{
			Kind: "Deployment", Namespace: "prod", Name: "api",
			CheckID: "privileged", Category: bp.CategorySecurity,
			Severity: bp.SeverityDanger, Message: "privileged",
		},
		{
			Kind: "Deployment", Namespace: "prod", Name: "api",
			CheckID: "cpuRequestMissing", Category: bp.CategoryEfficiency,
			Severity: bp.SeverityWarning, Message: "missing CPU request",
		},
	}

	categories, findings := collectAuditToolFindings(raw, bp.CheckRegistry, "", "")
	if len(findings) != 2 {
		t.Fatalf("findings = %d, want 2", len(findings))
	}
	if findings[0].Severity != checks.SeverityHigh || findings[1].Severity != checks.SeverityMedium {
		t.Fatalf("severities = [%q, %q], want [high, medium]", findings[0].Severity, findings[1].Severity)
	}

	summary := summarizeAuditToolFindings(findings, categories)
	if summary.Critical != 0 || summary.High != 1 || summary.Medium != 1 || summary.Low != 0 {
		t.Fatalf("summary = %+v, want zero critical/low and one high/medium", summary)
	}
	if summary.Resources != 1 {
		t.Fatalf("resources = %d, want 1", summary.Resources)
	}
}

func TestCollectAuditToolFindingsFiltersCanonicalSeverity(t *testing.T) {
	raw := []bp.Finding{
		{
			Kind: "Pod", Namespace: "prod", Name: "api",
			CheckID: "privileged", Category: bp.CategorySecurity, Severity: bp.SeverityDanger,
		},
		{
			Kind: "Pod", Namespace: "prod", Name: "api",
			CheckID: "cpuRequestMissing", Category: bp.CategoryEfficiency, Severity: bp.SeverityWarning,
		},
	}

	for _, tc := range []struct {
		filter checks.Severity
		want   checks.Severity
	}{
		{filter: checks.SeverityHigh, want: checks.SeverityHigh},
		{filter: checks.SeverityMedium, want: checks.SeverityMedium},
	} {
		t.Run(string(tc.filter), func(t *testing.T) {
			categories, findings := collectAuditToolFindings(raw, bp.CheckRegistry, "", tc.filter)
			if len(findings) != 1 || findings[0].Severity != tc.want {
				t.Fatalf("findings = %+v, want one %s finding", findings, tc.want)
			}
			if len(categories) != 1 || categories[findings[0].Category] != 1 {
				t.Fatalf("categories = %+v, want only the category available at severity %s", categories, tc.filter)
			}
		})
	}
}

func TestParseAuditSeverityRejectsLegacyAndUnknownValues(t *testing.T) {
	for _, value := range []string{"danger", "warning", "urgent"} {
		_, err := parseAuditSeverity(value)
		if err == nil {
			t.Fatalf("parseAuditSeverity(%q) succeeded, want clear contract error", value)
		}
		if !strings.Contains(err.Error(), "critical, high, medium, low") {
			t.Fatalf("parseAuditSeverity(%q) error = %q, want canonical values", value, err)
		}
	}
}

func TestGetClusterAuditRejectsLegacySeverityBeforeClusterAccess(t *testing.T) {
	_, _, err := handleGetAudit(context.Background(), nil, auditInput{Severity: "danger"})
	if err == nil || !strings.Contains(err.Error(), "critical, high, medium, low") {
		t.Fatalf("legacy severity error = %v, want canonical contract error", err)
	}
}

func TestAuditSummaryAlwaysEmitsAllSeverityKeys(t *testing.T) {
	data, err := json.Marshal(auditSummary{})
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, key := range []string{`"critical":0`, `"high":0`, `"medium":0`, `"low":0`} {
		if !strings.Contains(got, key) {
			t.Fatalf("zero summary = %s, missing %s", got, key)
		}
	}
	if strings.Contains(got, `"warning"`) || strings.Contains(got, `"danger"`) {
		t.Fatalf("zero summary exposes raw severity vocabulary: %s", got)
	}
}

func TestGetClusterAuditAnnotationHiddenCount(t *testing.T) {
	replicas := int32(1)
	labels := map[string]string{"app": "web"}
	visible := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "visible"},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "web", Image: "web:v1"}}},
			},
		},
	}

	for _, tc := range []struct {
		name                 string
		input                auditInput
		restricted, disabled bool
		wantHidden           int
	}{
		{name: "all", wantHidden: 1},
		{name: "namespace", input: auditInput{Namespace: "visible"}},
		{name: "disabled", disabled: true},
		{name: "restricted", restricted: true},
		{name: "truncated", input: auditInput{Limit: 1}, wantHidden: 2},
		{name: "filtered", input: auditInput{Severity: "critical", Category: bp.CategorySecurity}, wantHidden: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hidden := visible.DeepCopy()
			hidden.Namespace = "hidden"
			hidden.Annotations = map[string]string{bp.IgnoreChecksAnnotation: "singleReplica"}
			if tc.input.Limit == 1 {
				hidden.Annotations[bp.IgnoreChecksAnnotation] += ",readinessProbeMissing"
			}
			if err := k8s.InitTestResourceCache(fake.NewClientset(visible, hidden)); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(k8s.ResetTestState)

			cfg := settings.AuditConfig{}
			if tc.disabled {
				cfg.DisabledChecks = []string{"singleReplica"}
			}
			settings.SetOperatorConfig(&settings.OperatorConfig{Audit: &cfg})
			t.Cleanup(func() { settings.SetOperatorConfig(nil) })
			ctx := context.Background()
			if tc.restricted {
				ctx = withTestUserPerms(t, "alice", nil, []string{"visible"})
			}
			res, _, err := handleGetAudit(ctx, nil, tc.input)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				auditToolResult
				Hidden *int `json:"annotationHiddenCount"`
			}
			if err := json.Unmarshal([]byte(toolResultText(t, res)), &got); err != nil {
				t.Fatal(err)
			}
			if got.Hidden == nil || *got.Hidden != tc.wantHidden {
				t.Fatalf("response = %s, want annotationHiddenCount %d", toolResultText(t, res), tc.wantHidden)
			}
			if tc.input.Limit == 1 {
				if !got.Truncated || len(got.Findings) != 1 || got.TotalCount <= 1 {
					t.Fatalf("expected truncated findings, got %+v", got)
				}
				return
			}
			if got.TotalCount != len(got.Findings) {
				t.Fatalf("totalCount = %d for %d findings", got.TotalCount, len(got.Findings))
			}
			visibleFound := false
			for _, f := range got.Findings {
				if f.Check == "singleReplica" {
					if f.Resource != "Deployment/visible/web" {
						t.Fatalf("unexpected finding %+v", f)
					}
					visibleFound = true
				}
			}
			if want := !tc.disabled && tc.input.Severity == ""; visibleFound != want {
				t.Errorf("visible singleReplica finding = %t, want %t", visibleFound, want)
			}
		})
	}
}
