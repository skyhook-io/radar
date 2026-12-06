package mcp

import (
	"context"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/featureaccess"
	"github.com/skyhook-io/radar/internal/k8s"
)

func TestDisabledFeaturesMCPToolOutputs(t *testing.T) {
	// Deployment with no resource requests/limits triggers built-in audit findings.
	replicas := int32(1)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "app"},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "web"}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "web", Image: "nginx:latest"}},
				},
			},
		},
	}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "app"}}
	client := fake.NewSimpleClientset(ns, dep)
	t.Cleanup(k8s.SwapResourceCacheForTest(nil))
	t.Cleanup(k8s.ResetResourceCache)
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("init test cache: %v", err)
	}

	// Enabled context produces auditSummary on get_resource and diagnose.
	enabledRes, _, err := handleGetResource(context.Background(), nil, getResourceInput{
		Kind: "Deployment", Namespace: "app", Name: "web",
	})
	if err != nil {
		t.Fatalf("handleGetResource (enabled): %v", err)
	}
	if !strings.Contains(toolResultText(enabledRes), `"auditSummary"`) {
		t.Fatalf("expected auditSummary in get_resource when checks enabled; got:\n%s", toolResultText(enabledRes))
	}

	enabledDiag, _, err := handleDiagnose(context.Background(), nil, diagnoseInput{
		diagnoseCommonInput: diagnoseCommonInput{Kind: "Deployment", Namespace: "app", Name: "web"},
	})
	if err != nil {
		t.Fatalf("handleDiagnose (enabled): %v", err)
	}
	if !strings.Contains(toolResultText(enabledDiag), `"auditSummary"`) {
		t.Fatalf("expected auditSummary in diagnose when checks enabled; got:\n%s", toolResultText(enabledDiag))
	}

	// Disabled cost,checks context omits auditSummary from get_resource and diagnose,
	// and none of the tool outputs mention any omitted tool name.
	disabledCtx := featureaccess.WithDisabled(context.Background(), featureaccess.ParseHeader("cost,checks"))
	omittedTools := []string{
		"get_cost",
		"get_cluster_audit",
		"list_vulnerabilities",
		"get_cluster_upgrade_readiness",
	}

	resGet, _, err := handleGetResource(disabledCtx, nil, getResourceInput{
		Kind: "Deployment", Namespace: "app", Name: "web",
	})
	if err != nil {
		t.Fatalf("handleGetResource (disabled): %v", err)
	}
	getText := toolResultText(resGet)
	if strings.Contains(getText, `"auditSummary"`) {
		t.Errorf("expected auditSummary omitted from get_resource when checks disabled; got:\n%s", getText)
	}

	resDiag, _, err := handleDiagnose(disabledCtx, nil, diagnoseInput{
		diagnoseCommonInput: diagnoseCommonInput{Kind: "Deployment", Namespace: "app", Name: "web"},
	})
	if err != nil {
		t.Fatalf("handleDiagnose (disabled): %v", err)
	}
	diagText := toolResultText(resDiag)
	if strings.Contains(diagText, `"auditSummary"`) {
		t.Errorf("expected auditSummary omitted from diagnose when checks disabled; got:\n%s", diagText)
	}

	resOverview, _, err := handleGetClusterOverview(disabledCtx, nil, clusterOverviewInput{})
	if err != nil {
		t.Fatalf("handleGetClusterOverview (disabled): %v", err)
	}
	overviewText := toolResultText(resOverview)

	for name, out := range map[string]string{
		"get_resource":         getText,
		"diagnose":             diagText,
		"get_cluster_overview": overviewText,
	} {
		for _, omitted := range omittedTools {
			if strings.Contains(out, omitted) {
				t.Errorf("%s output mentions omitted tool %q when cost,checks disabled:\n%s", name, omitted, out)
			}
		}
	}
}

func toolResultText(res *mcpsdk.CallToolResult) string {
	if res == nil {
		return ""
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcpsdk.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}
