package featureaccess

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseHeader(t *testing.T) {
	tests := []struct {
		name     string
		values   []string
		cost     bool
		capacity bool
		checks   bool
		traffic  bool
		any      bool
	}{
		{name: "absent"},
		{name: "empty", values: []string{""}},
		{name: "whitespace only", values: []string{" ,  , "}},
		{name: "unknown ignored", values: []string{"ai,rightsizing,bogus"}},
		{name: "single feature", values: []string{"cost"}, cost: true, any: true},
		{name: "single traffic", values: []string{"traffic"}, traffic: true, any: true},
		{name: "comma separated with spaces and case", values: []string{" Cost , checks , Traffic , unknown "}, cost: true, checks: true, traffic: true, any: true},
		{name: "all four", values: []string{"cost,capacity,checks,traffic"}, cost: true, capacity: true, checks: true, traffic: true, any: true},
		{name: "multiple header lines", values: []string{"capacity", "traffic"}, capacity: true, traffic: true, any: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := ParseHeaderValues(tc.values)
			if d.Has(FeatureCost) != tc.cost {
				t.Errorf("Has(cost) = %v, want %v", d.Has(FeatureCost), tc.cost)
			}
			if d.Has(FeatureCapacity) != tc.capacity {
				t.Errorf("Has(capacity) = %v, want %v", d.Has(FeatureCapacity), tc.capacity)
			}
			if d.Has(FeatureChecks) != tc.checks {
				t.Errorf("Has(checks) = %v, want %v", d.Has(FeatureChecks), tc.checks)
			}
			if d.Has(FeatureTraffic) != tc.traffic {
				t.Errorf("Has(traffic) = %v, want %v", d.Has(FeatureTraffic), tc.traffic)
			}
			if d.Has("unknown") {
				t.Errorf("Has(unknown) = true, want false")
			}
			if d.Any() != tc.any {
				t.Errorf("Any() = %v, want %v", d.Any(), tc.any)
			}
		})
	}
}

func TestContextHelpers(t *testing.T) {
	if IsDisabled(context.Background(), FeatureCost) {
		t.Fatal("empty context should not disable features")
	}
	if IsDisabled(nil, FeatureCost) {
		t.Fatal("nil context should not disable features")
	}

	ctx := WithDisabled(context.Background(), ParseHeader("cost,checks"))
	if !IsDisabled(ctx, FeatureCost) {
		t.Error("expected cost disabled")
	}
	if IsDisabled(ctx, FeatureCapacity) {
		t.Error("expected capacity enabled")
	}
	if !IsDisabled(ctx, FeatureChecks) {
		t.Error("expected checks disabled")
	}
	if IsDisabled(ctx, FeatureTraffic) {
		t.Error("expected traffic enabled")
	}

	ctxTraffic := WithDisabled(context.Background(), ParseHeader("traffic"))
	if !IsDisabled(ctxTraffic, FeatureTraffic) {
		t.Error("expected traffic disabled")
	}
	if IsDisabled(ctxTraffic, FeatureCost) {
		t.Error("expected cost enabled")
	}
}

func TestMiddlewareParsesOnce(t *testing.T) {
	var seen Disabled
	handler := Middleware(Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = FromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	})))

	req := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	req.Header.Add(HeaderName, "cost")
	req.Header.Add(HeaderName, "checks")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if !seen.Has(FeatureCost) || !seen.Has(FeatureChecks) || seen.Has(FeatureCapacity) || seen.Has(FeatureTraffic) {
		t.Fatalf("unexpected disabled set: %+v", seen)
	}

	// Absent header leaves everything enabled.
	req2 := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	handler.ServeHTTP(httptest.NewRecorder(), req2)
	if seen.Any() {
		t.Fatalf("expected empty set for absent header, got %+v", seen)
	}
}
