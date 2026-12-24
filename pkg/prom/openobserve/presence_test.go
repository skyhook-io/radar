package openobserve

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/prom"
)

type askedSearch struct {
	Query struct {
		SQL   string `json:"sql"`
		Start int64  `json:"start_time"`
		End   int64  `json:"end_time"`
	} `json:"query"`
}

func searchServer(t *testing.T, signal LinkSignal, status int, answer string) (*prom.HTTPTransport, *askedSearch) {
	t.Helper()
	asked := &askedSearch{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/shop/_search" || r.URL.Query().Get("type") != string(signal) {
			t.Errorf("asked %s %s", r.Method, r.URL)
		}
		if err := json.NewDecoder(r.Body).Decode(asked); err != nil {
			t.Error(err)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	transport, err := Connection{BaseURL: srv.URL, Org: "shop", User: "u", Token: "t"}.NewHTTPTransport(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return transport, asked
}

func (a *askedSearch) check(t *testing.T, sql string, window time.Duration) {
	t.Helper()
	if a.Query.SQL != sql {
		t.Errorf("sql = %s\nwant  %s", a.Query.SQL, sql)
	}
	if sql != "" && a.Query.End-a.Query.Start != window.Microseconds() {
		t.Errorf("window = %d", a.Query.End-a.Query.Start)
	}
}

func TestClusterSendsLogs(t *testing.T) {
	byID := LinkCluster{UID: linkUID}
	const one = `SELECT _timestamp FROM "default" WHERE `
	for _, tc := range []struct {
		name    string
		fields  []string
		cluster LinkCluster
		status  int
		answer  string
		sql     string
		want    bool
		wantErr bool
	}{
		{name: "sends", fields: collectorLogFields, cluster: byID, status: 200, answer: `{"hits":[{"_timestamp":1}]}`,
			sql: one + `(k8s_cluster_uid='` + linkUID + `') LIMIT 1`, want: true},
		{name: "silent, matched by name", fields: collectorLogFields, cluster: LinkCluster{UID: linkUID, Label: "k8s_cluster", Name: "dev"}, status: 200, answer: `{"hits":[]}`,
			sql: one + `k8s_cluster='dev' AND (k8s_cluster_uid='` + linkUID + `' OR (k8s_cluster_uid IS NULL)) LIMIT 1`},
		{name: "cut short", fields: collectorLogFields, cluster: byID, status: 200, answer: `{"hits":[],"is_partial":true}`,
			sql: one + `(k8s_cluster_uid='` + linkUID + `') LIMIT 1`, wantErr: true},
		{name: "not a search answer", fields: collectorLogFields, cluster: byID, status: 200, answer: `{}`,
			sql: one + `(k8s_cluster_uid='` + linkUID + `') LIMIT 1`, wantErr: true},
		{name: "refused", fields: collectorLogFields, cluster: byID, status: 403, answer: `{}`,
			sql: one + `(k8s_cluster_uid='` + linkUID + `') LIMIT 1`, wantErr: true},
		{name: "no field for the cluster", fields: []string{"body"}, cluster: byID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport, asked := searchServer(t, LinkLogs, tc.status, tc.answer)
			got, err := ClusterSendsLogs(t.Context(), transport, tc.fields, tc.cluster)
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("got %v, %v", got, err)
			}
			asked.check(t, tc.sql, logsWindow)
		})
	}
}

func TestListTracingWorkloads(t *testing.T) {
	transport, asked := searchServer(t, LinkTraces, 200, `{"hits":[
		{"service_k8s_namespace_name":"shop","service_k8s_pod_name":"cart-7fc95f865c-qj276","service_k8s_deployment_name":"cart"},
		{"service_k8s_namespace_name":"shop","service_k8s_pod_name":"db-0","service_k8s_deployment_name":null,"service_k8s_statefulset_name":"db"},
		{"service_k8s_namespace_name":"shop","service_k8s_pod_name":"nightly-29012345-x7k2p"}]}`)
	found, err := ListTracingWorkloads(t.Context(), transport, collectorTraceFields, LinkCluster{UID: linkUID})
	if err != nil {
		t.Fatal(err)
	}
	const columns = "service_k8s_namespace_name, service_k8s_pod_name, service_k8s_daemonset_name, service_k8s_deployment_name, service_k8s_statefulset_name"
	asked.check(t, "SELECT "+columns+` FROM "default" WHERE (service_k8s_cluster_uid='`+linkUID+`') GROUP BY `+columns, tracesWindow)
	for _, tc := range []struct {
		kind, namespace, name string
		want                  bool
	}{
		{"deployments", "shop", "cart", true},
		{"deployments", "other", "cart", false},
		{"deployments", "shop", "worker", false},
		{"pods", "shop", "db-0", true},
		{"pods", "shop", "db-1", false},
		{"statefulsets", "shop", "db", true},
		{"daemonsets", "shop", "cart", false},
		// The stream has no field for these kinds, so they go by Pod name.
		{"cronjobs", "shop", "nightly", true},
		{"jobs", "shop", "nightly", false},
		{"services", "shop", "cart", false},
	} {
		if got := found.Include(LinkWorkload{Kind: tc.kind, Namespace: tc.namespace, Name: tc.name}); got != tc.want {
			t.Errorf("%s %s/%s = %v, want %v", tc.kind, tc.namespace, tc.name, got, tc.want)
		}
	}
}

func TestListTracingWorkloadsTooMany(t *testing.T) {
	row := `{"service_k8s_namespace_name":"shop"}`
	transport, _ := searchServer(t, LinkTraces, 200, fmt.Sprintf(`{"hits":[%s%s]}`, row, strings.Repeat(","+row, maxTracingRows-1)))
	if _, err := ListTracingWorkloads(t.Context(), transport, collectorTraceFields, LinkCluster{UID: linkUID}); err == nil {
		t.Error("a list that may be incomplete was taken as complete")
	}
}
