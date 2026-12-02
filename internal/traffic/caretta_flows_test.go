package traffic

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	promclient "github.com/skyhook-io/radar/internal/prometheus"
)

func TestCarettaUsesWindowIncreaseAndJoinsRoles(t *testing.T) {
	var (
		mu      sync.Mutex
		queries []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, err := url.QueryUnescape(r.URL.Query().Get("query"))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		queries = append(queries, q)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data": map[string]any{
				"resultType": "vector",
				"result": []any{
					// role="1" sees client->server bytes with server_kind="Service"
					map[string]any{
						"metric": map[string]string{
							"client_name":      "app",
							"client_namespace": "shop",
							"client_kind":      "Deployment",
							"server_name":      "pgbouncer",
							"server_namespace": "data",
							"server_kind":      "Service",
							"server_port":      "6432",
							"role":             "1",
						},
						"value": []any{1.0, "16420018"},
					},
					// role="2" sees server->client bytes with server_kind="Deployment"
					map[string]any{
						"metric": map[string]string{
							"client_name":      "app",
							"client_namespace": "shop",
							"client_kind":      "Deployment",
							"server_name":      "pgbouncer",
							"server_namespace": "data",
							"server_kind":      "Deployment",
							"server_port":      "6432",
							"role":             "2",
						},
						"value": []any{1.0, "4713239"},
					},
					// role="2" arriving before role="1" must produce the same merged workload kind
					map[string]any{
						"metric": map[string]string{
							"client_name":      "worker",
							"client_namespace": "jobs",
							"client_kind":      "Deployment",
							"server_name":      "redis",
							"server_namespace": "cache",
							"server_kind":      "StatefulSet",
							"server_port":      "6379",
							"role":             "2",
						},
						"value": []any{1.0, "900"},
					},
					map[string]any{
						"metric": map[string]string{
							"client_name":      "worker",
							"client_namespace": "jobs",
							"client_kind":      "Deployment",
							"server_name":      "redis",
							"server_namespace": "cache",
							"server_kind":      "Service",
							"server_port":      "6379",
							"role":             "1",
						},
						"value": []any{1.0, "300"},
					},
					// Idle series in this window must not produce an edge
					map[string]any{
						"metric": map[string]string{
							"client_name":      "app",
							"client_namespace": "shop",
							"server_name":      "idle-svc",
							"server_namespace": "data",
							"server_port":      "80",
							"role":             "1",
						},
						"value": []any{1.0, "0"},
					},
					// External target has only role="1"
					map[string]any{
						"metric": map[string]string{
							"client_name":      "app",
							"client_namespace": "shop",
							"client_kind":      "Deployment",
							"server_name":      "api.example.com",
							"server_namespace": "",
							"server_port":      "443",
							"role":             "1",
						},
						"value": []any{1.0, "1200"},
					},
				},
			},
		})
	}))
	defer srv.Close()

	c := &CarettaSource{
		isConnected:         true,
		prometheusAddr:      srv.URL,
		boundIsCarettaStore: true,
		httpClient:          &http.Client{Timeout: 2 * time.Second},
	}

	cases := []struct {
		name string
		opts FlowOptions
		want string
	}{
		{name: "default", opts: FlowOptions{}, want: "increase(caretta_links_observed[5m])"},
		{name: "15m", opts: FlowOptions{Since: 15 * time.Minute}, want: "increase(caretta_links_observed[900s])"},
		{name: "capped-1h", opts: FlowOptions{Since: 2 * time.Hour}, want: "increase(caretta_links_observed[3600s])"},
		{
			name: "namespaced",
			opts: FlowOptions{Namespace: "data", Since: 10 * time.Minute},
			want: `increase(caretta_links_observed{client_namespace="data"}[600s]) or increase(caretta_links_observed{server_namespace="data"}[600s])`,
		},
	}
	for _, tc := range cases {
		resp, err := c.GetFlows(t.Context(), tc.opts)
		if err != nil {
			t.Fatalf("%s: GetFlows error: %v", tc.name, err)
		}
		if len(resp.Flows) != 3 {
			t.Fatalf("%s: got %d flows, want 3 (idle link skipped and roles joined): %+v", tc.name, len(resp.Flows), resp.Flows)
		}

		pg := resp.Flows[0]
		if pg.Source.Name != "app" || pg.Destination.Name != "pgbouncer" || pg.Destination.Kind != "Deployment" ||
			pg.Port != 6432 || pg.Protocol != "tcp" ||
			pg.BytesSent != 16420018 || pg.BytesRecv != 4713239 || pg.Connections != 0 {
			t.Errorf("%s: pgbouncer flow = %+v", tc.name, pg)
		}

		redis := resp.Flows[1]
		if redis.Source.Name != "worker" || redis.Destination.Name != "redis" || redis.Destination.Kind != "StatefulSet" ||
			redis.BytesSent != 300 || redis.BytesRecv != 900 || redis.Connections != 0 {
			t.Errorf("%s: redis flow = %+v", tc.name, redis)
		}

		ext := resp.Flows[2]
		if ext.Destination.Name != "api.example.com" || ext.Destination.Kind != "External" ||
			ext.BytesSent != 1200 || ext.BytesRecv != 0 || ext.Connections != 0 {
			t.Errorf("%s: external flow = %+v", tc.name, ext)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(queries) != len(cases) {
		t.Fatalf("got %d queries, want %d: %q", len(queries), len(cases), queries)
	}
	for i, tc := range cases {
		if queries[i] != tc.want {
			t.Errorf("%s: query = %q, want %q", tc.name, queries[i], tc.want)
		}
	}
}

func TestCarettaResolveClusterScopePassesWindow(t *testing.T) {
	var seen []time.Duration
	inputs := &metricsInputs{
		url: "http://metrics.example",
		resolve: func(_ context.Context, metric, selector string, window time.Duration) (string, promclient.SeriesIsolation, error) {
			if metric != "caretta_links_observed" {
				t.Errorf("metric = %q, want caretta_links_observed", metric)
			}
			if selector != "" {
				t.Errorf("selector = %q, want empty", selector)
			}
			seen = append(seen, window)
			return `cluster="a"`, promclient.SeriesIsolation{Labels: map[string]string{"cluster": "a"}}, nil
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, _ := url.QueryUnescape(r.URL.Query().Get("query"))
		if !strings.Contains(q, `cluster="a"`) {
			t.Errorf("query missing cluster matcher: %s", q)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"client_name":"frontend","server_name":"backend","server_port":"80","role":"1"},"value":[1.0,"5"]}]}}`))
	}))
	defer srv.Close()

	c := connectedCaretta(inputs, srv.URL, srv.URL)
	if _, err := c.GetFlows(t.Context(), FlowOptions{Since: 15 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetFlows(t.Context(), FlowOptions{Since: 2 * time.Hour}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[0] != 15*time.Minute || seen[1] != time.Hour {
		t.Errorf("resolved scope windows = %v, want [15m 1h]", seen)
	}
}
