package mcp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/skyhook-io/radar/internal/k8s"
)

const waitTaskExtension = "io.modelcontextprotocol/tasks"
const maxWaitTasks = 32

type waitTaskParams struct {
	mcp.ParamsBase
	TaskID         string                     `json:"taskId"`
	InputResponses map[string]json.RawMessage `json:"inputResponses"`
}

type waitTaskResult struct {
	mcp.ResultBase
	ResultType    string         `json:"resultType"`
	TaskID        string         `json:"taskId,omitempty"`
	Status        string         `json:"status,omitempty"`
	CreatedAt     string         `json:"createdAt,omitempty"`
	LastUpdatedAt string         `json:"lastUpdatedAt,omitempty"`
	TTL           int64          `json:"ttlMs,omitempty"`
	PollInterval  int64          `json:"pollIntervalMs,omitempty"`
	Result        mcp.Result     `json:"result,omitempty"`
	Error         *jsonrpc.Error `json:"error,omitempty"`
}

type waitTask struct {
	view       waitTaskResult
	connection string
	expires    time.Time
	cancel     context.CancelFunc
}

// One registry per public local mount. A handle is a bearer capability only
// within that mount and admission. Never share this store across principals.
type waitTasks struct {
	delay, ttl time.Duration
	slots      chan struct{}
	mu         sync.Mutex
	tasks      map[string]*waitTask
}

func enableWaitTasks(server *mcp.Server, delay, ttl time.Duration) *waitTasks {
	s := &waitTasks{delay: delay, ttl: ttl, slots: make(chan struct{}, maxWaitTasks), tasks: make(map[string]*waitTask)}
	for _, method := range []string{"tasks/get", "tasks/cancel", "tasks/update"} {
		err := mcp.AddReceivingCustomMethod(server, method, func(ctx context.Context, _ *mcp.ServerSession, params *waitTaskParams) (*waitTaskResult, error) {
			return s.handle(ctx, method, params)
		})
		if err != nil {
			panic(err)
		}
	}
	server.AddReceivingMiddleware(s.wrap)
	return s
}

func acceptsWaitTasks(meta mcp.Meta) bool {
	if meta[mcp.MetaKeyProtocolVersion] != "2026-07-28" {
		return false
	}
	caps, _ := meta[mcp.MetaKeyClientCapabilities].(map[string]any)
	ext, _ := caps["extensions"].(map[string]any)
	_, ok := ext[waitTaskExtension].(map[string]any)
	return ok
}

func (s *waitTasks) wrap(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method == "server/discover" {
			res, err := next(ctx, method, req)
			if d, ok := res.(*mcp.DiscoverResult); ok && err == nil && runtimeEvidenceAllowed(ctx) {
				d.Capabilities.AddExtension(waitTaskExtension, nil)
			}
			return res, err
		}
		call, ok := req.(*mcp.CallToolRequest)
		if method != "tools/call" || !ok || call.Params == nil || call.Params.Name != "wait_for" || !acceptsWaitTasks(call.Params.Meta) || !runtimeEvidenceAllowed(ctx) {
			return next(ctx, method, req)
		}
		httpCtx, ok := ctx.Value(httpRequestContextKey{}).(context.Context)
		a, bound, err := k8s.BoundServingAdmission(ctx)
		if !ok || err != nil {
			return next(ctx, method, req)
		}
		if err := httpCtx.Err(); err != nil {
			return nil, err
		}
		select {
		case s.slots <- struct{}{}:
		default:
			return next(ctx, method, req)
		}
		return s.run(bound, httpCtx, a, func(work context.Context) (mcp.Result, error) {
			return recoverMiddleware(next)(work, method, req)
		})
	}
}

func (s *waitTasks) run(ctx, caller context.Context, a k8s.Admission, call func(context.Context) (mcp.Result, error)) (mcp.Result, error) {
	// The original tool owns its deadline. Promotion must not restart its
	// polling loop or reset its budget. Only the redacted result of next is kept.
	work, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan waitStepResult[mcp.Result], 1)
	go func() {
		res, err := call(work)
		done <- waitStepResult[mcp.Result]{res, err}
	}()
	promoted := false
	defer func() {
		if !promoted {
			cancel()
			<-s.slots
		}
	}()
	select {
	case out := <-done:
		if !k8s.StillBound(ctx) {
			return nil, k8s.ErrNoServingConnection
		}
		return out.value, out.err
	case <-caller.Done():
		return nil, caller.Err()
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-a.Done():
		return nil, k8s.ErrNoServingConnection
	case <-time.After(s.delay):
	}
	if err := caller.Err(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !k8s.StillBound(ctx) {
		return nil, k8s.ErrNoServingConnection
	}
	now := time.Now()
	stamp := now.UTC().Format(time.RFC3339Nano)
	id := rand.Text()
	view := waitTaskResult{
		ResultType: "task", TaskID: id, Status: "working",
		CreatedAt: stamp, LastUpdatedAt: stamp, TTL: s.ttl.Milliseconds(), PollInterval: 1000,
	}
	task := &waitTask{view: view, connection: a.ID(), expires: now.Add(s.ttl), cancel: cancel}
	task.view.ResultType = "complete"
	s.mu.Lock()
	s.tasks[id] = task
	s.mu.Unlock()
	promoted = true
	go s.track(task, a.Done(), done)
	return &view, nil
}

func (s *waitTasks) track(task *waitTask, retired <-chan struct{}, done <-chan waitStepResult[mcp.Result]) {
	defer func() {
		s.mu.Lock()
		if task.cancel != nil {
			task.cancel()
		}
		delete(s.tasks, task.view.TaskID)
		s.mu.Unlock()
		<-s.slots
	}()
	expired := time.NewTimer(time.Until(task.expires))
	defer expired.Stop()
	select {
	case <-retired:
		return
	case <-expired.C:
		return
	case out := <-done:
		s.mu.Lock()
		task.cancel()
		task.cancel = nil
		if task.view.Status == "working" {
			task.view.LastUpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
			if out.err != nil {
				task.view.Status = "failed"
				task.view.Error = &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "wait_for could not finish"}
			} else {
				task.view.Status = "completed"
				task.view.Result = out.value
			}
		}
		s.mu.Unlock()
	}
	select {
	case <-retired:
	case <-expired.C:
	}
}

func (s *waitTasks) handle(ctx context.Context, method string, p *waitTaskParams) (*waitTaskResult, error) {
	if !runtimeEvidenceAllowed(ctx) {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "method not found"}
	}
	if p == nil || !acceptsWaitTasks(p.Meta) {
		return nil, &jsonrpc.Error{
			Code: -32021, Message: "Client must declare " + waitTaskExtension,
			Data: json.RawMessage(`{"requiredCapabilities":{"extensions":{"` + waitTaskExtension + `":{}}}}`),
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task := s.tasks[p.TaskID]
	if task == nil || task.connection != k8s.ServingConnectionID() || !time.Now().Before(task.expires) {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "Unknown or expired task"}
	}
	switch method {
	case "tasks/update":
		if p.InputResponses == nil {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "inputResponses is required"}
		}
		// wait_for never requests input. Acknowledge and ignore stale responses.
		return &waitTaskResult{ResultType: "complete"}, nil
	case "tasks/cancel":
		if task.view.Status == "working" {
			task.view.Status = "cancelled"
			task.view.LastUpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
			task.cancel()
		}
		return &waitTaskResult{ResultType: "complete"}, nil
	}
	// The SDK annotates each response with server info after dispatch.
	view := task.view
	return &view, nil
}
