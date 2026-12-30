package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/internal/auth"
	cnpgsvc "github.com/skyhook-io/radar/internal/cnpg"
	"github.com/skyhook-io/radar/internal/k8s"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
)

func TestCNPGClusterRightsizing(t *testing.T) {
	seedCNPGStorageCluster(t, "pgrs1")
	get := func(name string) (int, prometheuspkg.RightsizingResponse, string) {
		resp, err := http.Get(testServer.URL + "/api/cnpg/clusters/pgrs1/" + name + "/rightsizing")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		var got prometheuspkg.RightsizingResponse
		_ = json.Unmarshal(body, &got)
		return resp.StatusCode, got, string(body)
	}

	t.Run("no Prometheus", func(t *testing.T) {
		t.Cleanup(k8s.SetTestIntegrations(nil))
		if status, _, body := get("pg-orders"); status != http.StatusServiceUnavailable {
			t.Errorf("%d: %s", status, body)
		}
	})

	useCNPGHistoryPrometheusAnswering(t, func(q string) string {
		switch {
		case strings.HasPrefix(q, "count_over_time"):
			return `[{"metric":{"container":"postgres"},"value":[1700000000,"2016"]}]`
		case strings.HasPrefix(q, "quantile_over_time"):
			return `[{"metric":{"container":"postgres"},"value":[1700000000,"0.25"]}]`
		}
		return ""
	})
	status, got, body := get("pg-orders")
	if status != http.StatusOK || got.Kind != "Cluster" || got.Replicas != 2 || !got.SampleAvailable || len(got.Rows) != 2 {
		t.Fatalf("%d: %s", status, body)
	}
	if cpu := got.Rows[0]; cpu.Container != "postgres" || cpu.Fit != prometheuspkg.FitMissingRequest || cpu.RecommendedReq == nil || cpu.LiveInventoryUnavailable {
		t.Errorf("cpu = %+v", cpu)
	}
	if status, _, body := get("nope"); status != http.StatusNotFound {
		t.Errorf("unknown cluster: %d %s", status, body)
	}
}

func TestCNPGClusterRightsizingNeedsClusterAndPodMetrics(t *testing.T) {
	seedCNPGStorageCluster(t, "pgrs2")
	useCNPGHistoryPrometheus(t)
	env := newAuthTestServer(t)
	for _, tc := range []struct {
		user           string
		clusters, pods bool
		want           int
	}{
		{"reader", true, true, http.StatusOK},
		{"no-clusters", false, true, http.StatusForbidden},
		{"no-pods", true, false, http.StatusForbidden},
	} {
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"pgrs2"}}
		perms.SetCanI("get", cnpgsvc.Group, "clusters", "pgrs2", tc.clusters)
		perms.SetCanI("get", "", "pods", "pgrs2", tc.pods)
		env.srv.seedUserPerms(tc.user, nil, perms)
		resp := env.authGet(t, "/api/cnpg/clusters/pgrs2/pg-orders/rightsizing", tc.user, "")
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("%s: %d %s, want %d", tc.user, resp.StatusCode, body, tc.want)
		}
	}
}
