package mcp

import (
	"encoding/json"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
)

func TestDiagnoseSplitServiceEnv(t *testing.T) {
	dep, rs, pod := makeMCPTestDeploymentAndPod("shop", "quote", "quote:v1", "", "node")
	pod.Spec.Containers[0].Env = []corev1.EnvVar{
		{Name: "Billing_HOST", Value: "payments"}, {Name: "Billing_Port", Value: "8443"},
		{Name: "OTHER_HOST", Value: "catalog:8080"}, {Name: "OTHER_PORT", Value: "9000"},
		{Name: "ORDERS_URL", Value: "https://user:credential@orders:443/private?key=hidden"},
	}
	dep.Spec.Template.Spec = pod.Spec
	rs.Spec.Template.Spec = pod.Spec
	if err := k8s.InitTestResourceCache(fake.NewClientset(dep, rs, pod)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "test"})
	session := connectTestServer(t)
	result, err := session.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: "diagnose", Arguments: testDiagnoseInput("deployment", "shop", "quote")})
	if err != nil || result.IsError {
		t.Fatalf("diagnose: %v %+v", err, result)
	}
	var resp diagnoseResponse
	if err := json.Unmarshal([]byte(extractText(t, result)), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.ResourceContext == nil || resp.ResourceContext.AppReferences == nil || len(resp.ResourceContext.AppReferences.ServiceEnv) != 3 {
		t.Fatalf("expected three missing Services: %+v", resp.ResourceContext)
	}
	for _, ref := range resp.ResourceContext.AppReferences.ServiceEnv {
		switch ref.Env {
		case "Billing_HOST":
			if ref.PortEnv != "Billing_Port" || ref.ReferencedPort != 8443 || ref.Value != "payments:8443" || !strings.Contains(ref.Message, "Billing_HOST=payments and Billing_Port=8443") {
				t.Errorf("split source lost: %+v", ref)
			}
		case "OTHER_HOST":
			if ref.PortEnv != "" || ref.Value != "catalog:8080" {
				t.Errorf("embedded port incorrectly attributed: %+v", ref)
			}
		case "ORDERS_URL":
			if ref.PortEnv != "" || ref.Value != "orders:443" || strings.Contains(ref.Message, "credential") || strings.Contains(ref.Message, "private") {
				t.Errorf("unexpected URL evidence: %+v", ref)
			}
		default:
			t.Errorf("unexpected reference: %+v", ref)
		}
	}
}
