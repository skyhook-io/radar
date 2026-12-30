package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/server"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

// Node fault Issues read the same on REST and MCP: the same rows and GPU Pod
// links, and both clear when the monitor reports recovery.
func TestNodeFaultIssuesMatchAcrossRESTAndMCP(t *testing.T) {
	objects := k8s.NodeFaultTestObjects()
	nvsentinel := objects[2].(*corev1.Node)
	client := fake.NewClientset(objects...)
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})

	local := server.New(server.Config{ListenAddress: "127.0.0.1", MCPHandler: NewHandler()})
	t.Cleanup(local.Stop)

	type row struct {
		Reason, Category, Severity, Message string
		Pods                                []string
	}
	rows := func(resp issuesapi.Response) map[string]row {
		out := map[string]row{}
		for _, i := range resp.Issues {
			if i.Kind != "Node" {
				continue
			}
			r := row{Reason: i.Reason, Category: string(i.Category), Severity: string(i.Severity), Message: i.Message}
			if i.DiagnosticContext != nil {
				for _, f := range i.DiagnosticContext.Facts {
					if f.Type != nodeFaultPodsFact {
						continue
					}
					for _, ref := range f.Refs {
						r.Pods = append(r.Pods, ref.Namespace+"/"+ref.Name)
					}
				}
			}
			out[i.Name+"/"+i.Reason] = r
		}
		return out
	}
	viaREST := func(srv *server.Server) map[string]row {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://localhost/api/issues?kind=Node", nil)
		req.RemoteAddr = "127.0.0.1:12345"
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("REST %d: %s", rec.Code, rec.Body.String())
		}
		var resp issuesapi.Response
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return rows(resp)
	}
	viaMCP := func(srv *server.Server) map[string]row {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"issues","arguments":{"kind":"Node"}}}`
		req := httptest.NewRequest(http.MethodPost, "http://localhost/mcp", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-06-18")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		var resp issuesapi.Response
		if err := json.Unmarshal([]byte(extractMCPHTTPResultText(t, rec)), &resp); err != nil {
			t.Fatal(err)
		}
		return rows(resp)
	}
	check := func(name string, want map[string]row) {
		t.Helper()
		rest, mcp := viaREST(local), viaMCP(local)
		if fmt.Sprint(rest) != fmt.Sprint(want) {
			t.Fatalf("%s REST:\n got %+v\nwant %+v", name, rest, want)
		}
		if fmt.Sprint(mcp) != fmt.Sprint(rest) {
			t.Fatalf("%s MCP differs from REST:\n MCP %+v\nREST %+v", name, mcp, rest)
		}
	}

	gpu1 := row{Reason: "GpuMemWatch", Category: "node_fault", Severity: "critical",
		Message: "NVSentinel reports GpuMemWatch=True (GpuMemWatchIsNotHealthy): DBE detected on GPU 0",
		Pods:    []string{"ml/trainer", "other/hidden-trainer"}}
	gpu2 := row{Reason: "AcceleratedHardwareReady", Category: "node_fault", Severity: "critical",
		Message: "EKS node monitoring agent reports AcceleratedHardwareReady=False (NvidiaXID79Error)",
		Pods:    []string{"ml/eks-trainer"}}
	check("local", map[string]row{"gpu-1/GpuMemWatch": gpu1, "gpu-2/AcceleratedHardwareReady": gpu2})

	recovered := nvsentinel.DeepCopy()
	recovered.Status.Conditions[1].Status = corev1.ConditionFalse
	recovered.Status.Conditions[1].Reason = "GpuMemWatchIsHealthy"
	if _, err := client.CoreV1().Nodes().UpdateStatus(t.Context(), recovered, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(viaREST(local)) != 1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	check("recovered", map[string]row{"gpu-2/AcceleratedHardwareReady": gpu2})
}

const nodeFaultPodsFact = "node_fault_accelerator_pods"
