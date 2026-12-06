package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/featureaccess"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/settings"
	"github.com/skyhook-io/radar/internal/traffic"
)

func TestDisabledFeaturesRESTRoutes(t *testing.T) {
	srv := New(Config{DevMode: true})

	cases := []struct {
		method  string
		path    string
		feature string
	}{
		// cost
		{http.MethodGet, "/api/opencost/summary", featureaccess.FeatureCost},
		{http.MethodGet, "/api/opencost/workloads?namespace=default", featureaccess.FeatureCost},
		{http.MethodGet, "/api/opencost/trend", featureaccess.FeatureCost},
		{http.MethodGet, "/api/opencost/nodes", featureaccess.FeatureCost},
		{http.MethodPost, "/api/opencost/application", featureaccess.FeatureCost},
		{http.MethodPost, "/api/opencost/application/trend", featureaccess.FeatureCost},
		{http.MethodGet, "/api/opencost/workload/Deployment/default/web", featureaccess.FeatureCost},
		{http.MethodGet, "/api/opencost/workload/Deployment/default/web/trend", featureaccess.FeatureCost},
		{http.MethodPut, "/api/integrations/cost", featureaccess.FeatureCost},
		// capacity
		{http.MethodGet, "/api/capacity", featureaccess.FeatureCapacity},
		{http.MethodGet, "/api/capacity/pools", featureaccess.FeatureCapacity},
		{http.MethodGet, "/api/capacity/pools/default", featureaccess.FeatureCapacity},
		{http.MethodGet, "/api/capacity/pools/default/members", featureaccess.FeatureCapacity},
		{http.MethodGet, "/api/capacity/demand", featureaccess.FeatureCapacity},
		{http.MethodGet, "/api/capacity/activity", featureaccess.FeatureCapacity},
		// checks
		{http.MethodGet, "/api/audit", featureaccess.FeatureChecks},
		{http.MethodGet, "/api/audit/resource/Deployment/default/web", featureaccess.FeatureChecks},
		{http.MethodGet, "/api/settings/audit", featureaccess.FeatureChecks},
		{http.MethodPut, "/api/settings/audit", featureaccess.FeatureChecks},
		{http.MethodGet, "/api/upgrade-readiness", featureaccess.FeatureChecks},
		{http.MethodGet, "/api/vulnerabilities", featureaccess.FeatureChecks},
		{http.MethodGet, "/api/vulnerabilities/export", featureaccess.FeatureChecks},
		{http.MethodGet, "/api/vulnerabilities/java4shell", featureaccess.FeatureChecks},
		{http.MethodGet, "/api/vulnerabilities/java4shell/stream", featureaccess.FeatureChecks},
		// traffic
		{http.MethodGet, "/api/traffic/sources", featureaccess.FeatureTraffic},
		{http.MethodGet, "/api/traffic/flows", featureaccess.FeatureTraffic},
		{http.MethodGet, "/api/traffic/flows/records", featureaccess.FeatureTraffic},
		{http.MethodGet, "/api/traffic/source", featureaccess.FeatureTraffic},
		{http.MethodPost, "/api/traffic/source", featureaccess.FeatureTraffic},
		{http.MethodPost, "/api/traffic/connect", featureaccess.FeatureTraffic},
		{http.MethodGet, "/api/traffic/connection", featureaccess.FeatureTraffic},
		{http.MethodGet, "/api/traffic/flows/stream", featureaccess.FeatureTraffic},
	}

	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path+" refused when "+tc.feature+" disabled", func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.Header.Set(featureaccess.HeaderName, tc.feature)
			rec := httptest.NewRecorder()
			srv.router.ServeHTTP(rec, req)

			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusForbidden, rec.Body.String())
			}
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode error body: %v (raw=%s)", err, rec.Body.String())
			}
			if body["code"] != featureaccess.ErrCodeFeatureNotGranted {
				t.Errorf("code = %q, want %q", body["code"], featureaccess.ErrCodeFeatureNotGranted)
			}
			if body["feature"] != tc.feature {
				t.Errorf("feature = %q, want %q", body["feature"], tc.feature)
			}
			if body["error"] == "" {
				t.Errorf("expected non-empty error message")
			}
		})

		t.Run(tc.method+" "+tc.path+" not feature-refused when header absent", func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			srv.router.ServeHTTP(rec, req)

			var body map[string]string
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if rec.Code == http.StatusForbidden && body["code"] == featureaccess.ErrCodeFeatureNotGranted {
				t.Fatalf("unexpected feature_not_granted without header: %s", rec.Body.String())
			}
		})

		t.Run(tc.method+" "+tc.path+" not feature-refused when other feature disabled", func(t *testing.T) {
			other := featureaccess.FeatureCost
			if tc.feature == featureaccess.FeatureCost {
				other = featureaccess.FeatureChecks
			}
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.Header.Set(featureaccess.HeaderName, other+",unknown_feature")
			rec := httptest.NewRecorder()
			srv.router.ServeHTTP(rec, req)

			var body map[string]string
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if rec.Code == http.StatusForbidden && body["code"] == featureaccess.ErrCodeFeatureNotGranted {
				t.Fatalf("unexpected feature_not_granted when only %s disabled: %s", other, rec.Body.String())
			}
		})
	}
}

func TestDisabledFeaturesDoesNotGateRightsizing(t *testing.T) {
	srv := New(Config{DevMode: true})

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/prometheus/rightsizing/scan"},
		{http.MethodGet, "/api/prometheus/rightsizing/Deployment/default/web"},
		{http.MethodGet, "/api/topology?view=traffic"},
		{http.MethodGet, "/api/trace/Service/default/web"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set(featureaccess.HeaderName, "cost,capacity,checks,traffic")
		rec := httptest.NewRecorder()
		srv.router.ServeHTTP(rec, req)

		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code == http.StatusForbidden && body["code"] == featureaccess.ErrCodeFeatureNotGranted {
			t.Fatalf("%s %s must not be gated by disabled features: %s", tc.method, tc.path, rec.Body.String())
		}
	}
}

func TestDisabledFeaturesDashboardOmitsChecks(t *testing.T) {
	// With header absent, dashboard includes audit and upgradeReviewedThrough.
	reqEnabled := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	recEnabled := httptest.NewRecorder()
	testServerSrv.router.ServeHTTP(recEnabled, reqEnabled)
	if recEnabled.Code != http.StatusOK {
		t.Fatalf("enabled dashboard status = %d, body = %s", recEnabled.Code, recEnabled.Body.String())
	}
	var enabledResp DashboardResponse
	if err := json.Unmarshal(recEnabled.Body.Bytes(), &enabledResp); err != nil {
		t.Fatalf("decode enabled dashboard: %v", err)
	}
	if enabledResp.Audit == nil {
		t.Fatal("expected dashboard audit to be populated when checks is enabled")
	}
	if enabledResp.Cluster.UpgradeReviewedThrough == "" {
		t.Fatal("expected dashboard cluster.upgradeReviewedThrough when checks is enabled")
	}

	// With checks disabled, dashboard omits audit and upgradeReviewedThrough.
	reqDisabled := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	reqDisabled.Header.Set(featureaccess.HeaderName, "checks")
	recDisabled := httptest.NewRecorder()
	testServerSrv.router.ServeHTTP(recDisabled, reqDisabled)
	if recDisabled.Code != http.StatusOK {
		t.Fatalf("disabled dashboard status = %d, body = %s", recDisabled.Code, recDisabled.Body.String())
	}
	var raw map[string]any
	if err := json.Unmarshal(recDisabled.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw dashboard: %v", err)
	}
	if _, hasAudit := raw["audit"]; hasAudit {
		t.Errorf("expected dashboard response to omit audit when checks disabled, got %v", raw["audit"])
	}
	clusterMap, _ := raw["cluster"].(map[string]any)
	if _, hasUpgrade := clusterMap["upgradeReviewedThrough"]; hasUpgrade {
		t.Errorf("expected dashboard cluster to omit upgradeReviewedThrough when checks disabled, got %v", clusterMap["upgradeReviewedThrough"])
	}
}

func TestDisabledFeaturesDashboardOmitsTrafficSummary(t *testing.T) {
	manager := traffic.NewConnectionManager(k8s.Current(), nil, nil, "")
	if err := manager.SetActiveSource("caretta"); err != nil {
		t.Fatalf("set active traffic source: %v", err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	t.Cleanup(k8s.SetTestIntegrations(&connectionruntime.Set{Traffic: manager}))

	reqEnabled := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	recEnabled := httptest.NewRecorder()
	testServerSrv.router.ServeHTTP(recEnabled, reqEnabled)
	if recEnabled.Code != http.StatusOK {
		t.Fatalf("enabled dashboard status = %d, body = %s", recEnabled.Code, recEnabled.Body.String())
	}
	var enabledResp DashboardResponse
	if err := json.Unmarshal(recEnabled.Body.Bytes(), &enabledResp); err != nil {
		t.Fatalf("decode enabled dashboard: %v", err)
	}
	if enabledResp.TrafficSummary == nil || enabledResp.TrafficSummary.Source != "caretta" {
		t.Fatalf("expected dashboard trafficSummary.source=caretta when traffic enabled, got %+v", enabledResp.TrafficSummary)
	}

	reqDisabled := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	reqDisabled.Header.Set(featureaccess.HeaderName, featureaccess.FeatureTraffic)
	recDisabled := httptest.NewRecorder()
	testServerSrv.router.ServeHTTP(recDisabled, reqDisabled)
	if recDisabled.Code != http.StatusOK {
		t.Fatalf("disabled dashboard status = %d, body = %s", recDisabled.Code, recDisabled.Body.String())
	}
	var disabledResp DashboardResponse
	if err := json.Unmarshal(recDisabled.Body.Bytes(), &disabledResp); err != nil {
		t.Fatalf("decode disabled dashboard: %v", err)
	}
	if disabledResp.TrafficSummary != nil {
		t.Errorf("expected dashboard trafficSummary to be nil when traffic disabled, got %+v", disabledResp.TrafficSummary)
	}
}

func TestDisabledFeaturesCapabilities(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/capabilities", nil)
	rec := httptest.NewRecorder()
	testServerSrv.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("capabilities status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw capabilities: %v", err)
	}
	if _, hasKarpenter := raw["karpenter"]; !hasKarpenter {
		t.Errorf("expected karpenter key to be present when capacity is enabled")
	}
	var caps k8s.Capabilities
	if err := json.Unmarshal(rec.Body.Bytes(), &caps); err != nil {
		t.Fatalf("decode capabilities: %v", err)
	}
	if !caps.Features.DisabledFeaturesHeader {
		t.Errorf("expected features.disabledFeaturesHeader to be true")
	}
	if caps.Karpenter == nil || caps.Karpenter.State == "" {
		t.Errorf("expected karpenter state to be populated when capacity is enabled, got %+v", caps.Karpenter)
	}

	reqCapOff := httptest.NewRequest(http.MethodGet, "/api/capabilities", nil)
	reqCapOff.Header.Set(featureaccess.HeaderName, "capacity")
	recCapOff := httptest.NewRecorder()
	testServerSrv.router.ServeHTTP(recCapOff, reqCapOff)
	if recCapOff.Code != http.StatusOK {
		t.Fatalf("capabilities (capacity disabled) status = %d", recCapOff.Code)
	}
	var rawOff map[string]any
	if err := json.Unmarshal(recCapOff.Body.Bytes(), &rawOff); err != nil {
		t.Fatalf("decode raw capabilities (capacity disabled): %v", err)
	}
	if _, hasKarpenter := rawOff["karpenter"]; hasKarpenter {
		t.Errorf("expected karpenter key to be omitted when capacity is disabled, got %v", rawOff["karpenter"])
	}
	var capsOff k8s.Capabilities
	if err := json.Unmarshal(recCapOff.Body.Bytes(), &capsOff); err != nil {
		t.Fatalf("decode capabilities (capacity disabled): %v", err)
	}
	if !capsOff.Features.DisabledFeaturesHeader {
		t.Errorf("expected features.disabledFeaturesHeader to stay true when capacity is disabled")
	}
	if capsOff.Karpenter != nil {
		t.Errorf("expected karpenter to be nil when capacity disabled, got %+v", capsOff.Karpenter)
	}
}

func TestDisabledFeaturesAIResourceAuditOmitted(t *testing.T) {
	cache := k8s.GetResourceCache()
	if cache == nil {
		t.Fatal("expected test resource cache")
	}
	reqEnabled := httptest.NewRequest(http.MethodGet, "/api/ai/resources/deployments/default/nginx", nil)
	sumOnlyEnabled := testServerSrv.computeAuditSummaryForResource(reqEnabled, cache, "apps", "Deployment", "default", "nginx")
	if sumOnlyEnabled == nil || sumOnlyEnabled.Count == 0 {
		t.Fatalf("expected non-empty auditSummary from computeAuditSummaryForResource when checks enabled, got %+v", sumOnlyEnabled)
	}
	sumEnabled, rowsEnabled := testServerSrv.computeAuditSummaryAndRows(reqEnabled, cache, "apps", "Deployment", "default", "nginx")
	if sumEnabled == nil || sumEnabled.Count == 0 || len(rowsEnabled) == 0 {
		t.Fatalf("expected non-empty auditSummary and rows when checks enabled, got sum=%+v rows=%d", sumEnabled, len(rowsEnabled))
	}

	reqDisabled := httptest.NewRequest(http.MethodGet, "/api/ai/resources/deployments/default/nginx", nil)
	reqDisabled = reqDisabled.WithContext(featureaccess.WithDisabled(reqDisabled.Context(), featureaccess.ParseHeader("checks")))
	if sum := testServerSrv.computeAuditSummaryForResource(reqDisabled, cache, "apps", "Deployment", "default", "nginx"); sum != nil {
		t.Errorf("expected nil auditSummary when checks disabled, got %+v", sum)
	}
	if sum, rows := testServerSrv.computeAuditSummaryAndRows(reqDisabled, cache, "apps", "Deployment", "default", "nginx"); sum != nil || len(rows) != 0 {
		t.Errorf("expected nil auditSummary and rows when checks disabled, got %+v, %d rows", sum, len(rows))
	}
}

func TestDisabledFeaturesSettingsOmitsAudit(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	if err := settings.Save(settings.Settings{
		Theme: "dark",
		Audit: &settings.AuditConfig{
			IgnoredNamespaces: []string{"kube-system"},
			DisabledChecks:    []string{"run-as-root"},
		},
	}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	srv := New(Config{DevMode: true})

	// GET without header includes audit.
	reqGet := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	recGet := httptest.NewRecorder()
	srv.router.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /api/settings status = %d, body = %s", recGet.Code, recGet.Body.String())
	}
	var rawGet map[string]any
	if err := json.Unmarshal(recGet.Body.Bytes(), &rawGet); err != nil {
		t.Fatalf("decode GET settings: %v", err)
	}
	if _, hasAudit := rawGet["audit"]; !hasAudit {
		t.Fatalf("expected GET /api/settings to include audit when header absent, got %v", rawGet)
	}

	// GET with checks disabled omits audit, keeps other fields.
	reqGetDisabled := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	reqGetDisabled.Header.Set(featureaccess.HeaderName, featureaccess.FeatureChecks)
	recGetDisabled := httptest.NewRecorder()
	srv.router.ServeHTTP(recGetDisabled, reqGetDisabled)
	if recGetDisabled.Code != http.StatusOK {
		t.Fatalf("GET /api/settings (checks disabled) status = %d, body = %s", recGetDisabled.Code, recGetDisabled.Body.String())
	}
	var rawGetDisabled map[string]any
	if err := json.Unmarshal(recGetDisabled.Body.Bytes(), &rawGetDisabled); err != nil {
		t.Fatalf("decode GET settings (checks disabled): %v", err)
	}
	if _, hasAudit := rawGetDisabled["audit"]; hasAudit {
		t.Errorf("expected GET /api/settings to omit audit when checks disabled, got %v", rawGetDisabled["audit"])
	}
	if rawGetDisabled["theme"] != "dark" {
		t.Errorf("expected theme preserved, got %v", rawGetDisabled["theme"])
	}

	// GET with only another feature disabled still includes audit.
	reqGetCost := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	reqGetCost.Header.Set(featureaccess.HeaderName, featureaccess.FeatureCost)
	recGetCost := httptest.NewRecorder()
	srv.router.ServeHTTP(recGetCost, reqGetCost)
	if recGetCost.Code != http.StatusOK {
		t.Fatalf("GET /api/settings (cost disabled) status = %d, body = %s", recGetCost.Code, recGetCost.Body.String())
	}
	var rawGetCost map[string]any
	if err := json.Unmarshal(recGetCost.Body.Bytes(), &rawGetCost); err != nil {
		t.Fatalf("decode GET settings (cost disabled): %v", err)
	}
	if _, hasAudit := rawGetCost["audit"]; !hasAudit {
		t.Errorf("expected GET /api/settings to include audit when only cost disabled")
	}

	// PUT with checks disabled omits audit from response without erasing persisted audit.
	reqPutDisabled := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"theme":"light"}`))
	reqPutDisabled.Header.Set(featureaccess.HeaderName, featureaccess.FeatureChecks)
	recPutDisabled := httptest.NewRecorder()
	srv.router.ServeHTTP(recPutDisabled, reqPutDisabled)
	if recPutDisabled.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings (checks disabled) status = %d, body = %s", recPutDisabled.Code, recPutDisabled.Body.String())
	}
	var rawPutDisabled map[string]any
	if err := json.Unmarshal(recPutDisabled.Body.Bytes(), &rawPutDisabled); err != nil {
		t.Fatalf("decode PUT settings (checks disabled): %v", err)
	}
	if _, hasAudit := rawPutDisabled["audit"]; hasAudit {
		t.Errorf("expected PUT /api/settings to omit audit when checks disabled, got %v", rawPutDisabled["audit"])
	}
	if rawPutDisabled["theme"] != "light" {
		t.Errorf("expected PUT response theme = light, got %v", rawPutDisabled["theme"])
	}

	// Persisted audit stays intact and is returned on PUT without header.
	reqPutEnabled := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"theme":"dark"}`))
	recPutEnabled := httptest.NewRecorder()
	srv.router.ServeHTTP(recPutEnabled, reqPutEnabled)
	if recPutEnabled.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings status = %d, body = %s", recPutEnabled.Code, recPutEnabled.Body.String())
	}
	var rawPutEnabled map[string]any
	if err := json.Unmarshal(recPutEnabled.Body.Bytes(), &rawPutEnabled); err != nil {
		t.Fatalf("decode PUT settings: %v", err)
	}
	if _, hasAudit := rawPutEnabled["audit"]; !hasAudit {
		t.Errorf("expected PUT /api/settings to include preserved audit when header absent")
	}
}
