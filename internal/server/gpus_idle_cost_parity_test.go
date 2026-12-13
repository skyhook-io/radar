package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/skyhook-io/radar/internal/mcp"
	"github.com/skyhook-io/radar/internal/server"
)

// The UI reads idleGpus from GET /api/opencost/gpu-idle-prices and the AI from
// get_cost view=summary with include_idle_gpu; both must carry the same block.
func TestGPUIdleCostRESTAndMCPCarryTheSameBlock(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	server.SeedGPUIdleCostCluster(t)
	srv := server.New(server.Config{DevMode: true, MCPHandler: mcp.NewHandler()})
	t.Cleanup(srv.Stop)
	srv.SetGPUIdleCostInputs(server.GPUPriceFixture("gpu-1"))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "gpu-idle-cost-test", Version: "test"}, nil).Connect(t.Context(), &mcpsdk.StreamableClientTransport{Endpoint: ts.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })

	for _, namespace := range []string{"", "ml"} {
		t.Run("namespace="+namespace, func(t *testing.T) {
			url := ts.URL + "/api/opencost/gpu-idle-prices"
			if namespace != "" {
				url += "?namespaces=" + namespace
			}
			res, err := http.Get(url)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, _ := io.ReadAll(res.Body)
			if res.StatusCode != http.StatusOK {
				t.Fatalf("REST status %d: %s", res.StatusCode, body)
			}
			var rest struct {
				IdleGPUs json.RawMessage `json:"idleGpus"`
			}
			if err := json.Unmarshal(body, &rest); err != nil {
				t.Fatal(err)
			}

			args := map[string]any{"view": "summary", "include_idle_gpu": true}
			if namespace != "" {
				args["namespace"] = namespace
			}
			result, err := session.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: "get_cost", Arguments: args})
			if err != nil || result.IsError || len(result.Content) != 1 {
				t.Fatalf("get_cost failed: %v %+v", err, result)
			}
			text := result.Content[0].(*mcpsdk.TextContent).Text
			var tool struct {
				IdleGPUs json.RawMessage `json:"idleGpus"`
			}
			if err := json.Unmarshal([]byte(text), &tool); err != nil {
				t.Fatal(err)
			}
			if len(tool.IdleGPUs) == 0 {
				t.Fatalf("get_cost carries no idleGpus: %s", text)
			}
			var a, b any
			_ = json.Unmarshal(rest.IdleGPUs, &a)
			_ = json.Unmarshal(tool.IdleGPUs, &b)
			ra, _ := json.Marshal(a)
			rb, _ := json.Marshal(b)
			if string(ra) != string(rb) {
				t.Fatalf("REST idleGpus %s\nMCP idleGpus  %s", ra, rb)
			}
			var guidance struct {
				Guidance []string `json:"guidance"`
			}
			_ = json.Unmarshal([]byte(text), &guidance)
			explained := 0
			for _, g := range guidance.Guidance {
				if strings.HasPrefix(g, "idleGpus counts") {
					explained++
				}
			}
			if explained != 1 {
				t.Fatalf("idleGpus explainer appears %d times: %v", explained, guidance.Guidance)
			}
			var idle server.IdleGPUs
			_ = json.Unmarshal(rest.IdleGPUs, &idle)
			wantQuiet := map[string]int{"": 2, "ml": 1}[namespace]
			if idle.QuietGPUs != wantQuiet || idle.PricedGPUs != 1 {
				t.Fatalf("idleGpus = %s", ra)
			}
		})
	}

	t.Run("not asked", func(t *testing.T) {
		result, err := session.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: "get_cost", Arguments: map[string]any{"view": "summary"}})
		if err != nil || result.IsError {
			t.Fatalf("get_cost failed: %v %+v", err, result)
		}
		if text := result.Content[0].(*mcpsdk.TextContent).Text; strings.Contains(text, "idleGpus") {
			t.Fatalf("idleGpus without include_idle_gpu: %s", text)
		}
	})

	t.Run("advisory off", func(t *testing.T) {
		t.Setenv("RADAR_GPU_ADVISORY", "")
		result, err := session.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: "get_cost", Arguments: map[string]any{"view": "summary", "include_idle_gpu": true}})
		if err != nil || result.IsError {
			t.Fatalf("get_cost failed: %v %+v", err, result)
		}
		if text := result.Content[0].(*mcpsdk.TextContent).Text; strings.Contains(text, "idleGpus") {
			t.Fatalf("idleGpus while the advisory is off: %s", text)
		}
	})
}
