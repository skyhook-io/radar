package openobserve

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestClusterSends(t *testing.T) {
	byID := LinkCluster{UID: linkUID}
	for _, tc := range []struct {
		name    string
		signal  LinkSignal
		fields  []string
		cluster LinkCluster
		status  int
		answer  string
		sql     string
		want    bool
		wantErr bool
	}{
		{name: "logs", signal: LinkLogs, fields: collectorLogFields, cluster: byID, status: 200, answer: `{"hits":[{"_timestamp":1}]}`,
			sql: `SELECT _timestamp FROM "default" WHERE (k8s_cluster_uid='` + linkUID + `') LIMIT 1`, want: true},
		{name: "traces", signal: LinkTraces, fields: collectorTraceFields, cluster: byID, status: 200, answer: `{"hits":[]}`,
			sql: `SELECT _timestamp FROM "default" WHERE (service_k8s_cluster_uid='` + linkUID + `') LIMIT 1`},
		{name: "cluster matched by name", signal: LinkLogs, fields: collectorLogFields, cluster: LinkCluster{UID: linkUID, Label: "k8s_cluster", Name: "dev"}, status: 200, answer: `{"hits":[]}`,
			sql: `SELECT _timestamp FROM "default" WHERE k8s_cluster='dev' AND (k8s_cluster_uid='` + linkUID + `' OR (k8s_cluster_uid IS NULL)) LIMIT 1`},
		{name: "cut short", signal: LinkLogs, fields: collectorLogFields, cluster: byID, status: 200, answer: `{"hits":[],"is_partial":true}`, wantErr: true},
		{name: "not a search answer", signal: LinkLogs, fields: collectorLogFields, cluster: byID, status: 200, answer: `{}`, wantErr: true},
		{name: "refused", signal: LinkLogs, fields: collectorLogFields, cluster: byID, status: 403, answer: `{}`, wantErr: true},
		{name: "no field for the cluster", signal: LinkLogs, fields: []string{"body"}, cluster: byID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked struct {
				Query struct {
					SQL   string `json:"sql"`
					Start int64  `json:"start_time"`
					End   int64  `json:"end_time"`
				} `json:"query"`
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/shop/_search" || r.URL.Query().Get("type") != string(tc.signal) {
					t.Errorf("asked %s %s", r.Method, r.URL)
				}
				if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
					t.Error(err)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.answer))
			}))
			defer srv.Close()
			transport, err := Connection{BaseURL: srv.URL, Org: "shop", User: "u", Token: "t"}.NewHTTPTransport(time.Second)
			if err != nil {
				t.Fatal(err)
			}
			got, err := ClusterSends(t.Context(), transport, tc.signal, tc.fields, tc.cluster)
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("got %v, %v", got, err)
			}
			if tc.status == 0 && asked.Query.SQL != "" {
				t.Errorf("searched without a cluster filter: %s", asked.Query.SQL)
			}
			if tc.sql != "" && asked.Query.SQL != tc.sql {
				t.Errorf("sql = %s\nwant  %s", asked.Query.SQL, tc.sql)
			}
			if tc.sql != "" && asked.Query.End-asked.Query.Start != presenceWindow.Microseconds() {
				t.Errorf("window = %d", asked.Query.End-asked.Query.Start)
			}
		})
	}
}
