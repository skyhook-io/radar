package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
)

func taskConnection(t *testing.T, dyn dynamic.Interface) {
	t.Helper()
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestLocalMode())
	if _, err := k8s.InstallTestServingConnection("test", nil, dyn, fake.NewClientset().Discovery()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.RetireServingConnection)
}

func taskRPC(t *testing.T, url, method, id string, capable bool) rpcResponse {
	t.Helper()
	meta := newProtocolMeta(discoverProtocolVersion, map[string]any{"name": "test", "version": "1"})
	if capable {
		meta[mcp.MetaKeyClientCapabilities] = map[string]any{"extensions": map[string]any{waitTaskExtension: map[string]any{}}}
	}
	p := map[string]any{"_meta": meta}
	if method == "tools/call" {
		p["name"] = "wait_for"
		p["arguments"] = map[string]any{"kind": "deployment", "namespace": "shop", "name": "web"}
	} else if id != "" {
		p["taskId"] = id
	}
	return postRPC(t, url, discoverProtocolVersion, method, p)
}

type taskReply struct {
	ResultType, TaskID, Status, CreatedAt, LastUpdatedAt string
	TTLms, PollIntervalMs                                int
	Result                                               json.RawMessage
}

func decodeTask(t *testing.T, r rpcResponse) taskReply {
	t.Helper()
	var v taskReply
	if r.Error != nil || json.Unmarshal(r.Result, &v) != nil {
		t.Fatalf("task response: %+v %s", r.Error, r.Result)
	}
	return v
}

func TestWaitTaskHTTP(t *testing.T) {
	dyn := waitDynamic(deploymentObj("web", 2, 2, 3, 3, 3, 2))
	taskConnection(t, dyn)
	roomForPolls(t)
	server := newServer(false, false, "")
	enableWaitTasks(server, 50*time.Millisecond, time.Minute)
	h := httptest.NewServer(handlerForServer(server))
	defer h.Close()
	rpc := func(method, id string) rpcResponse { return taskRPC(t, h.URL, method, id, true) }
	create := func() string {
		v := decodeTask(t, rpc("tools/call", ""))
		if v.ResultType != "task" || v.Status != "working" || v.TaskID == "" || v.TTLms != 60000 || v.PollIntervalMs <= 0 || v.CreatedAt == "" || v.LastUpdatedAt == "" {
			t.Fatalf("creation: %+v", v)
		}
		return v.TaskID
	}
	id := create()
	if v := decodeTask(t, rpc("tasks/get", id)); v.Status != "working" || v.ResultType != "complete" || v.TaskID != id {
		t.Fatalf("poll: %+v", v)
	}
	for _, r := range []rpcResponse{rpc("tasks/get", "unknown"), rpc("tasks/update", id), rpc("tasks/cancel", "unknown")} {
		if r.Error == nil || r.Error.Code != -32602 {
			t.Fatalf("want invalid params, got %+v %s", r.Error, r.Result)
		}
	}
	if r := taskRPC(t, h.URL, "tasks/get", id, false); r.Error == nil || r.Error.Code != -32021 {
		t.Fatalf("missing capability: %+v %s", r.Error, r.Result)
	}
	second := create()
	if second == id {
		t.Fatal("duplicate task ID")
	}
	if v := decodeTask(t, rpc("tasks/cancel", second)); v.ResultType != "complete" || v.TaskID != "" {
		t.Fatalf("cancel: %+v", v)
	}
	_, err := dyn.Resource(deploymentsGVR).Namespace("shop").Update(t.Context(), deploymentObj("web", 2, 2, 3, 3, 3, 3), metav1.UpdateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		v := decodeTask(t, rpc("tasks/get", id))
		if v.Status == "completed" && strings.Contains(string(v.Result), "met") && strings.Contains(string(v.Result), "uid-web") {
			break
		}
		if v.Status != "working" || time.Now().After(deadline) {
			t.Fatalf("completion: %+v %s", v, v.Result)
		}
	}
	if v := decodeTask(t, rpc("tasks/get", second)); v.Status != "cancelled" || v.Result != nil {
		t.Fatalf("late success replaced cancellation: %+v", v)
	}
	if _, err := k8s.InstallTestServingConnection("test", nil, dyn, fake.NewClientset().Discovery()); err != nil {
		t.Fatal(err)
	}
	if r := rpc("tasks/get", id); r.Error == nil || r.Error.Code != -32602 {
		t.Fatalf("old admission: %+v %s", r.Error, r.Result)
	}
}

func TestWaitTaskDiscovery(t *testing.T) {
	taskConnection(t, waitDynamic(deploymentObj("web", 1, 1, 1, 1, 1, 1)))
	for name, h := range map[string]http.Handler{
		"local":            NewLocalHandler(false),
		"local read only":  NewLocalHandler(true),
		"shared":           NewHandler(),
		"shared read only": NewReadOnlyHandler(),
		"authenticated":    NewHandlerWithoutApplicationEvidence(),
		"apply":            NewApplyHandler(),
	} {
		t.Run(name, func(t *testing.T) {
			s := httptest.NewServer(h)
			defer s.Close()
			r := taskRPC(t, s.URL, "server/discover", "", false)
			if r.Error != nil || strings.Contains(string(r.Result), waitTaskExtension) != strings.HasPrefix(name, "local") {
				t.Fatalf("discovery: %+v %s", r.Error, r.Result)
			}
			method, p := connectRequest("2025-11-25")
			if r := postRPC(t, s.URL, "2025-11-25", method, p); r.Error != nil || strings.Contains(string(r.Result), waitTaskExtension) {
				t.Fatalf("legacy discovery: %+v %s", r.Error, r.Result)
			}
			for _, capable := range []bool{true, false} {
				r := taskRPC(t, s.URL, "tools/call", "", capable)
				if v := decodeTask(t, r); v.ResultType != "complete" || v.TaskID != "" || !strings.Contains(string(r.Result), "uid-web") {
					t.Fatalf("fast call: %+v %s", r.Error, r.Result)
				}
			}
		})
	}
}

func TestWaitTaskLifetime(t *testing.T) {
	for _, event := range []string{"expire", "retire"} {
		t.Run(event, func(t *testing.T) {
			taskConnection(t, waitDynamic())
			stopped := make(chan struct{})
			server := newServer(false, false, "")
			mcp.AddTool(server, &mcp.Tool{Name: "wait_for"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ waitForInput) (*mcp.CallToolResult, any, error) {
				<-ctx.Done()
				close(stopped)
				return nil, nil, ctx.Err()
			})
			ttl := time.Minute
			if event == "expire" {
				ttl = 50 * time.Millisecond
			}
			tasks := enableWaitTasks(server, time.Millisecond, ttl)
			host := httptest.NewServer(handlerForServer(server))
			defer host.Close()
			id := decodeTask(t, taskRPC(t, host.URL, "tools/call", "", true)).TaskID
			if id == "" {
				t.Fatal("no task")
			}
			if event == "retire" {
				k8s.RetireServingConnection()
			}
			select {
			case <-stopped:
			case <-time.After(3 * time.Second):
				t.Fatal("wait still running")
			}
			if r := taskRPC(t, host.URL, "tasks/get", id, true); r.Error == nil || r.Error.Code != -32602 {
				t.Fatalf("still readable: %s", r.Result)
			}
			for deadline := time.Now().Add(time.Second); len(tasks.slots) > 0; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("slot leaked")
				}
			}
		})
	}
}

func TestWaitTaskDisconnectBeforePromotion(t *testing.T) {
	taskConnection(t, waitDynamic())
	caller, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	stopped := make(chan struct{})
	server := newServer(false, false, "")
	mcp.AddTool(server, &mcp.Tool{Name: "wait_for"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ waitForInput) (*mcp.CallToolResult, any, error) {
		disconnect()
		<-ctx.Done()
		close(stopped)
		return nil, nil, ctx.Err()
	})
	tasks := enableWaitTasks(server, time.Minute, time.Minute)
	// End the client context while leaving the test transport able to read the response.
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			return next(context.WithValue(ctx, httpRequestContextKey{}, caller), method, req)
		}
	})
	h := httptest.NewServer(handlerForServer(server))
	defer h.Close()
	r := taskRPC(t, h.URL, "tools/call", "", true)
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation never reached wait")
	}
	if len(tasks.slots) != 0 || strings.Contains(string(r.Result), "taskId") {
		t.Fatal("promoted after disconnect")
	}
}

func TestWaitTaskRetainsRedactedToolError(t *testing.T) {
	taskConnection(t, waitDynamic())
	s := newServer(false, false, "")
	finish := make(chan struct{})
	mcp.AddTool(s, &mcp.Tool{Name: "wait_for"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ waitForInput) (*mcp.CallToolResult, any, error) {
		select {
		case <-finish:
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: `{"password":"synthetic-value"}`}}}, nil, nil
	})
	enableWaitTasks(s, time.Millisecond, time.Minute)
	h := httptest.NewServer(handlerForServer(s))
	defer h.Close()
	id := decodeTask(t, taskRPC(t, h.URL, "tools/call", "", true)).TaskID
	close(finish)
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(time.Millisecond) {
		v := decodeTask(t, taskRPC(t, h.URL, "tasks/get", id, true))
		if v.Status == "working" && time.Now().Before(deadline) {
			continue
		}
		var res mcp.CallToolResult
		if v.Status != "completed" || json.Unmarshal(v.Result, &res) != nil || !res.IsError || strings.Contains(string(v.Result), "synthetic-value") || !strings.Contains(string(v.Result), "[REDACTED]") {
			t.Fatalf("%s: %s", v.Status, v.Result)
		}
		break
	}
}

func TestWaitTaskSyncFallback(t *testing.T) {
	taskConnection(t, waitDynamic())
	s := newServer(false, false, "")
	mcp.AddTool(s, &mcp.Tool{Name: "wait_for"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ waitForInput) (*mcp.CallToolResult, any, error) {
		time.Sleep(15 * time.Millisecond)
		return toJSONResult(map[string]string{"state": "waiting"})
	})
	tasks := enableWaitTasks(s, time.Millisecond, time.Minute)
	h := httptest.NewServer(handlerForServer(s))
	defer h.Close()
	check := func(capable bool) {
		r := taskRPC(t, h.URL, "tools/call", "", capable)
		if v := decodeTask(t, r); v.TaskID != "" || !strings.Contains(string(r.Result), "waiting") {
			t.Fatalf("expected sync reply, got %s", r.Result)
		}
	}
	check(false)
	for range maxWaitTasks {
		tasks.slots <- struct{}{}
	}
	check(true)
}
