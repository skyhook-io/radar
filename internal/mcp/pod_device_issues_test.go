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
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/server"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

// Unhealthy device Issues read the same on REST and MCP, link the Pod's node,
// clear when the kubelet reports the device Healthy again or the Pod goes
// away, and get_resource keeps the kubelet's device status.
func TestPodDeviceIssuesMatchAcrossRESTAndMCP(t *testing.T) {
	gpus := corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("2")}
	pod := func(name, node string, rs ...corev1.ResourceStatus) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: name, CreationTimestamp: metav1.NewTime(time.Now().Add(-time.Hour))},
			Spec: corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{
				Name: "trainer", Image: "busybox", Resources: corev1.ResourceRequirements{Requests: gpus, Limits: gpus},
			}}},
			Status: corev1.PodStatus{
				Phase:      corev1.PodRunning,
				Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
				ContainerStatuses: []corev1.ContainerStatus{{
					Name: "trainer", Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
					AllocatedResourcesStatus: rs,
				}},
			},
		}
	}
	devices := func(name string, health ...corev1.ResourceHealthStatus) corev1.ResourceStatus {
		rs := corev1.ResourceStatus{Name: corev1.ResourceName(name)}
		for i, h := range health {
			rs.Resources = append(rs.Resources, corev1.ResourceHealth{ResourceID: corev1.ResourceID(fmt.Sprintf("GPU-%d", i)), Health: h})
		}
		return rs
	}
	eccMsg := "ECC error count exceeded threshold"
	dra := corev1.ResourceStatus{Name: "claim:gpu/single", Resources: []corev1.ResourceHealth{{
		ResourceID: "gpu.nvidia.com/pool-a/gpu-0", Health: corev1.ResourceHealthStatusUnhealthy, Message: &eccMsg,
	}}}
	plugin := pod("plugin-trainer", "gpu-1", devices("nvidia.com/gpu", corev1.ResourceHealthStatusHealthy, corev1.ResourceHealthStatusUnhealthy))
	objects := []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}},
		plugin,
		pod("dra-trainer", "gpu-2", dra),
		pod("healthy", "gpu-1", devices("nvidia.com/gpu", corev1.ResourceHealthStatusHealthy)),
		pod("unknown", "gpu-1", devices("nvidia.com/gpu", corev1.ResourceHealthStatusUnknown)),
		pod("unreported", "gpu-1"),
	}
	client := fake.NewClientset(objects...)
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})

	srv := server.New(server.Config{ListenAddress: "127.0.0.1", MCPHandler: NewHandler()})
	t.Cleanup(srv.Stop)

	type row struct {
		Category, Severity, Message, Cause, Action string
		Nodes                                      []string
	}
	rows := func(resp issuesapi.Response) map[string]row {
		out := map[string]row{}
		for _, i := range resp.Issues {
			if i.Category != issuesapi.CategoryDeviceUnhealthy {
				continue
			}
			r := row{Category: string(i.Category), Severity: string(i.Severity), Message: i.Message, Cause: i.Cause, Action: i.Action}
			if i.DiagnosticContext != nil {
				for _, f := range i.DiagnosticContext.Facts {
					if f.Type != "device_node" {
						continue
					}
					for _, ref := range f.Refs {
						r.Nodes = append(r.Nodes, ref.Kind+"/"+ref.Name)
					}
				}
			}
			out[i.Namespace+"/"+i.Name] = r
		}
		return out
	}
	mcpCall := func(tool, args string) string {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `}}`
		req := httptest.NewRequest(http.MethodPost, "http://localhost/mcp", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-06-18")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return extractMCPHTTPResultText(t, rec)
	}
	viaREST := func() map[string]row {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://localhost/api/issues?kind=Pod", nil)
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
	viaMCP := func() map[string]row {
		t.Helper()
		var resp issuesapi.Response
		if err := json.Unmarshal([]byte(mcpCall("issues", `{"kind":"Pod"}`)), &resp); err != nil {
			t.Fatal(err)
		}
		return rows(resp)
	}
	check := func(name string, want map[string]row) {
		t.Helper()
		rest, mcp := viaREST(), viaMCP()
		if fmt.Sprint(rest) != fmt.Sprint(want) {
			t.Fatalf("%s REST:\n got %+v\nwant %+v", name, rest, want)
		}
		if fmt.Sprint(mcp) != fmt.Sprint(rest) {
			t.Fatalf("%s MCP differs from REST:\n MCP %+v\nREST %+v", name, mcp, rest)
		}
	}
	waitFor := func(n int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for len(viaREST()) != n && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
	}

	pluginRow := row{Category: "device_unhealthy", Severity: "critical",
		Message: "Container trainer: nvidia.com/gpu device GPU-1 is Unhealthy.",
		Cause:   "Container trainer: nvidia.com/gpu device GPU-1 is Unhealthy. The kubelet reports this from the node's device plugin or DRA driver.",
		Action:  "Recreate the Pod so it gets healthy devices, and check the node's device plugin and any GPU health monitor.",
		Nodes:   []string{"Node/gpu-1"}}
	draRow := row{Category: "device_unhealthy", Severity: "critical",
		Message: "Container trainer: claim:gpu/single device gpu.nvidia.com/pool-a/gpu-0 is Unhealthy (ECC error count exceeded threshold).",
		Cause:   "Container trainer: claim:gpu/single device gpu.nvidia.com/pool-a/gpu-0 is Unhealthy (ECC error count exceeded threshold). The kubelet reports this from the node's device plugin or DRA driver.",
		Action:  "Check the ResourceClaim, the node's DRA driver and any GPU health monitor. Recreating the Pod can get the same device back unless the device is tainted, and a claim other Pods share keeps its device.",
		Nodes:   []string{"Node/gpu-2"}}
	check("unhealthy", map[string]row{"ml/plugin-trainer": pluginRow, "ml/dra-trainer": draRow})

	detail := mcpCall("get_resource", `{"kind":"Pod","namespace":"ml","name":"dra-trainer","context":"none"}`)
	for _, want := range []string{"allocatedResourcesStatus", "gpu.nvidia.com/pool-a/gpu-0", "Unhealthy"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("get_resource lost %q:\n%s", want, detail)
		}
	}

	recovered := plugin.DeepCopy()
	recovered.Status.ContainerStatuses[0].AllocatedResourcesStatus[0].Resources[1].Health = corev1.ResourceHealthStatusHealthy
	if _, err := client.CoreV1().Pods("ml").UpdateStatus(t.Context(), recovered, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(1)
	check("recovered", map[string]row{"ml/dra-trainer": draRow})

	if err := client.CoreV1().Pods("ml").Delete(t.Context(), "dra-trainer", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(0)
	check("pod gone", map[string]row{})
}
