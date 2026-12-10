package prometheus

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/prom"
)

type recoveryQueryFunc func(query string, at time.Time) (*prom.QueryResult, error)

func (f recoveryQueryFunc) QueryAtPost(_ context.Context, query string, at time.Time) (*prom.QueryResult, error) {
	return f(query, at)
}

func recoveryVector(rows ...prom.Series) *prom.QueryResult {
	return &prom.QueryResult{ResultType: "vector", Series: rows}
}

func recoveryRow(value float64, labels ...string) prom.Series {
	row := prom.Series{Labels: map[string]string{}, DataPoints: []prom.DataPoint{{Value: value}}}
	for i := 0; i+1 < len(labels); i += 2 {
		row.Labels[labels[i]] = labels[i+1]
	}
	if row.Labels["job"] != "" && row.Labels["pod"] == "" {
		row.Labels["pod"] = "api-1"
	}
	return row
}

func recoveryCoverage(owned, observed, targets float64) *prom.QueryResult {
	result := recoveryVector()
	for name, value := range map[string]float64{"owned": owned, "observed": observed, "targets": targets} {
		if value > 0 {
			result.Series = append(result.Series, recoveryRow(value, "check", name))
		}
	}
	return result
}

type recoveryWindowAnswer struct {
	coverage, counters *prom.QueryResult
	err                error
}

var recoveryFixedAt = time.Unix(1_700_000_000, 0).UTC()

// recoveryStore answers the before window (read at fixedAt) and the after
// window (read five minutes later), and fails any other read.
func recoveryStore(t *testing.T, before, after recoveryWindowAnswer) recoveryQueryFunc {
	return func(query string, at time.Time) (*prom.QueryResult, error) {
		answer := before
		switch {
		case at.Equal(recoveryFixedAt):
		case at.Equal(recoveryFixedAt.Add(httpRecoveryWindow)):
			answer = after
		default:
			t.Errorf("window read at %s, not at a window end", at)
		}
		if !strings.Contains(query, `cluster="west"`) || !strings.Contains(query, `namespace="shop"`) || !strings.Contains(query, `owner_name="api"`) || strings.Contains(query, "pod=~") {
			t.Errorf("query is not scoped to the verified cluster and retained ownership: %s", query)
		}
		if answer.err != nil {
			return nil, answer.err
		}
		if strings.HasPrefix(query, "label_replace(") {
			return answer.coverage, nil
		}
		return answer.counters, nil
	}
}

var (
	recoveryScope = ViewScope{State: ViewScopeVerified, Filters: map[string]string{"http_requests_total": `cluster="west"`, "kube_pod_owner": `cluster="west"`, "kube_replicaset_owner": `cluster="west"`}}
	// Before the fix a since-replaced Pod answered 30 5xx; the Pod running now
	// has a recorded 5xx counter with no further increments.
	recoveryBefore = recoveryWindowAnswer{coverage: recoveryCoverage(2, 2, 1), counters: recoveryVector(recoveryRow(300, "pod", "old", "job", "app", "status", "200"), recoveryRow(120, "job", "app", "status", "200"), recoveryRow(30, "pod", "old", "job", "app", "status", "500"))}
	recoveryAfter  = recoveryWindowAnswer{coverage: recoveryCoverage(1, 1, 1), counters: recoveryVector(recoveryRow(300, "job", "app", "status", "200"), recoveryRow(0, "job", "app", "status", "500"))}
)

func TestHTTPRecoveryReportsBothWholeWindows(t *testing.T) {
	resp := newHTTPRecovery("shop", "api", recoveryFixedAt)
	resp.measure(context.Background(), recoveryStore(t, recoveryBefore, recoveryAfter), recoveryScope)
	if resp.State != httpRecoveryAvailable || resp.Reason != "" {
		t.Fatalf("whole windows withheld: %+v", resp)
	}
	if *resp.Before.Requests != 450 || *resp.Before.Errors5xx != 30 || *resp.Before.Pods != 2 {
		t.Fatalf("before window lost the replaced Pod's responses: %+v", resp.Before)
	}
	if *resp.After.Requests != 300 || *resp.After.Errors5xx != 0 || *resp.After.Pods != 1 {
		t.Fatalf("after window: %+v", resp.After)
	}
	if !resp.Before.Start.Equal(recoveryFixedAt.Add(-5*time.Minute)) || !resp.Before.End.Equal(recoveryFixedAt) || !resp.After.Start.Equal(recoveryFixedAt) || !resp.After.End.Equal(recoveryFixedAt.Add(5*time.Minute)) {
		t.Fatalf("windows are not equal and bounded by fixedAt: %+v %+v", resp.Before, resp.After)
	}
	body, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	// A measured zero is on the wire; the estimate and its source are declared.
	for _, want := range []string{`"errors5xx":0`, `"estimated":true`, `"metric":"http_requests_total"`, `"fixedAt":"2023-11-14T22:13:20Z"`} {
		if !strings.Contains(string(body), want) {
			t.Errorf("response lacks %s: %s", want, body)
		}
	}
	if strings.Contains(string(body), "west") {
		t.Errorf("cluster label value leaked: %s", body)
	}
}

func TestHTTPRecoveryUsesLatestCompleteObservation(t *testing.T) {
	resp := newHTTPRecovery("shop", "api", recoveryFixedAt)
	created := recoveryFixedAt.Add(-time.Hour)
	now := recoveryFixedAt.Add(42*time.Minute + 123*time.Millisecond)
	if !resp.admit("current-uid", created, now) {
		t.Fatalf("admission: %+v", resp)
	}
	if resp.TargetUID != "current-uid" || resp.TargetCreatedAt == nil || !resp.TargetCreatedAt.Equal(created) {
		t.Fatalf("unbound Deployment: %+v", resp)
	}
	wantEnd := now.Add(-30 * time.Second).Truncate(time.Second)
	if !resp.Before.End.Equal(recoveryFixedAt) || !resp.After.Start.Equal(wantEnd.Add(-5*time.Minute)) || !resp.After.End.Equal(wantEnd) {
		t.Fatalf("wrong comparison windows: before %+v after %+v", resp.Before, resp.After)
	}
}

func TestHTTPRecoveryRejectsUncomparableSources(t *testing.T) {
	for _, tc := range []struct {
		name, reason        string
		job                 string
		dropped5xx, partial bool
	}{
		{"different scrape job", httpRecoveryAmbiguousPopulation, "other", false, false},
		{"errors counter disappeared", httpRecoveryErrorCounterAbsent, "app", true, false},
		{"scrapes ended early", httpRecoveryIncompleteCoverage, "app", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			after := recoveryWindowAnswer{coverage: recoveryCoverage(1, 1, 1), counters: recoveryVector(recoveryRow(300, "job", tc.job, "status", "200"))}
			if !tc.dropped5xx {
				after.counters.Series = append(after.counters.Series, recoveryRow(0, "job", tc.job, "status", "500"))
			}
			if tc.partial {
				after.coverage.Series = append(after.coverage.Series, recoveryRow(1, "check", "partial"))
			}
			resp := newHTTPRecovery("shop", "api", recoveryFixedAt)
			resp.measure(context.Background(), recoveryStore(t, recoveryBefore, after), recoveryScope)
			if resp.State != httpRecoveryUnavailable || resp.Reason != tc.reason || resp.After.Errors5xx != nil {
				t.Fatalf("unexpectedly reported comparable counts: %+v", resp)
			}
			if tc.dropped5xx && (resp.After.Requests == nil || *resp.After.Requests != 300 || resp.Before.Errors5xx == nil) {
				t.Fatalf("lost the known denominator: %+v", resp)
			}
		})
	}
}

func TestHTTPRecoveryWithholdsBothWindowsWhenOneIsUnusable(t *testing.T) {
	warned := recoveryVector(recoveryRow(300, "job", "app", "status", "200"))
	warned.Annotations.Warnings = []string{"partial data"}
	for _, tc := range []struct {
		name   string
		after  recoveryWindowAnswer
		reason string
	}{
		{"missing telemetry is not zero requests", recoveryWindowAnswer{coverage: recoveryCoverage(1, 0, 0), counters: recoveryVector()}, httpRecoveryNoTelemetry},
		{"part of the Pods reporting", recoveryWindowAnswer{coverage: recoveryCoverage(3, 2, 1), counters: recoveryAfter.counters}, httpRecoveryIncompleteCoverage},
		{"no retained ownership", recoveryWindowAnswer{coverage: recoveryCoverage(0, 0, 0), counters: recoveryVector()}, httpRecoveryOwnershipUnavailable},
		{"one Pod scraped by two targets", recoveryWindowAnswer{coverage: recoveryCoverage(1, 1, 2), counters: recoveryAfter.counters}, httpRecoveryAmbiguousPopulation},
		{"two scrape jobs", recoveryWindowAnswer{coverage: recoveryCoverage(2, 2, 1), counters: recoveryVector(recoveryRow(300, "job", "app", "status", "200"), recoveryRow(300, "job", "mesh", "status", "200"))}, httpRecoveryAmbiguousPopulation},
		{"duplicate replicas", recoveryWindowAnswer{coverage: recoveryCoverage(1, 1, 1), counters: recoveryVector(recoveryRow(300, "job", "app", "prometheus_replica", "a", "status", "200"), recoveryRow(300, "job", "app", "prometheus_replica", "b", "status", "200"))}, httpRecoveryAmbiguousPopulation},
		{"responses without a status", recoveryWindowAnswer{coverage: recoveryCoverage(1, 1, 1), counters: recoveryVector(recoveryRow(300, "job", "app", "status", "200"), recoveryRow(4, "job", "app"))}, httpRecoveryInvalidStatus},
		{"responses with a non-HTTP status", recoveryWindowAnswer{coverage: recoveryCoverage(1, 1, 1), counters: recoveryVector(recoveryRow(4, "job", "app", "status", "error"))}, httpRecoveryInvalidStatus},
		{"store warning", recoveryWindowAnswer{coverage: recoveryCoverage(1, 1, 1), counters: warned}, httpRecoveryQueryFailed},
		{"store failure", recoveryWindowAnswer{err: errors.New("private upstream message")}, httpRecoveryQueryFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := newHTTPRecovery("shop", "api", recoveryFixedAt)
			resp.measure(context.Background(), recoveryStore(t, recoveryBefore, tc.after), recoveryScope)
			if resp.State != httpRecoveryUnavailable || resp.Reason != tc.reason || !strings.HasPrefix(resp.Message, "After window: ") {
				t.Fatalf("state=%s reason=%s message=%q, want unavailable %s in the after window", resp.State, resp.Reason, resp.Message, tc.reason)
			}
			body, _ := json.Marshal(resp)
			for _, forbidden := range []string{`"requests"`, `"errors5xx"`, `"pods"`, "private"} {
				if strings.Contains(string(body), forbidden) {
					t.Errorf("unusable answer still carries %s: %s", forbidden, body)
				}
			}
		})
	}
}

func TestHTTPRecoveryIgnoresIdleSeriesWithoutStatus(t *testing.T) {
	after := recoveryWindowAnswer{coverage: recoveryCoverage(1, 1, 1), counters: recoveryVector(recoveryRow(300, "job", "app", "status", "200"), recoveryRow(0, "job", "app"), recoveryRow(0, "job", "app", "status", "500"))}
	resp := newHTTPRecovery("shop", "api", recoveryFixedAt)
	resp.measure(context.Background(), recoveryStore(t, recoveryBefore, after), recoveryScope)
	if resp.State != httpRecoveryAvailable || *resp.After.Requests != 300 {
		t.Fatalf("a series that counted nothing withheld the answer: %+v", resp)
	}
}

func TestHTTPRecoveryRequiresVerifiedClusterScope(t *testing.T) {
	store := recoveryQueryFunc(func(query string, _ time.Time) (*prom.QueryResult, error) {
		t.Errorf("query sent without a verified cluster scope: %s", query)
		return recoveryVector(), nil
	})
	resp := newHTTPRecovery("shop", "api", recoveryFixedAt)
	resp.measure(context.Background(), store, ViewScope{})
	if resp.State != httpRecoveryUnavailable || resp.Reason != httpRecoveryScopeUnverified || resp.Message == "" {
		t.Fatalf("unverified scope: %+v", resp)
	}
}

func TestHTTPRecoveryAdmission(t *testing.T) {
	windowEnd := recoveryFixedAt.Add(httpRecoveryWindow)
	ready := windowEnd.Add(httpRecoverySettle)
	old := recoveryFixedAt.Add(-time.Hour)
	for _, tc := range []struct {
		name    string
		found   bool
		created time.Time
		now     time.Time
		state   string
		reason  string
	}{
		{"post window still open", true, old, windowEnd.Add(-time.Second), httpRecoveryPending, httpRecoveryPostWindowIncomplete},
		{"post window closed but unsettled", true, old, ready.Add(-time.Second), httpRecoveryPending, httpRecoveryPostWindowIncomplete},
		{"known missing workload even on an open window", false, time.Time{}, windowEnd.Add(-time.Second), httpRecoveryUnavailable, httpRecoveryWorkloadNotFound},
		{"deployment gone", false, time.Time{}, ready, httpRecoveryUnavailable, httpRecoveryWorkloadNotFound},
		{"same-name replacement between the windows", true, recoveryFixedAt.Add(time.Minute), ready, httpRecoveryUnavailable, httpRecoveryWorkloadNotPresent},
		{"created inside the before window", true, recoveryFixedAt.Add(-time.Minute), ready, httpRecoveryUnavailable, httpRecoveryWorkloadNotPresent},
		{"creation time unknown", true, time.Time{}, ready, httpRecoveryUnavailable, httpRecoveryWorkloadNotPresent},
		{"present across both windows", true, recoveryFixedAt.Add(-httpRecoveryWindow), ready, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := newHTTPRecovery("shop", "api", recoveryFixedAt)
			uid := ""
			if tc.found {
				uid = "uid-1"
			}
			admitted := resp.admit(uid, tc.created, tc.now)
			if admitted != (tc.reason == "") {
				t.Fatalf("admitted=%v: %+v", admitted, resp)
			}
			if admitted {
				return
			}
			if resp.State != tc.state || resp.Reason != tc.reason || resp.Message == "" || resp.Before.Requests != nil || resp.After.Requests != nil {
				t.Fatalf("state=%s reason=%s: %+v", resp.State, resp.Reason, resp)
			}
			if pending := tc.state == httpRecoveryPending; pending != (resp.AvailableAt != nil) || (pending && !resp.AvailableAt.Equal(ready)) {
				t.Fatalf("availableAt=%v", resp.AvailableAt)
			}
		})
	}
}

func TestHTTPRecoveryRequestTakesOnlyFixedAt(t *testing.T) {
	now := recoveryFixedAt.Add(time.Hour)
	stamp := recoveryFixedAt.Format(time.RFC3339)
	for _, raw := range []string{
		"",
		"fixedAt=yesterday",
		"fixedAt=1700000000",
		"fixedAt=" + now.Add(time.Second).Format(time.RFC3339),
		"fixedAt=" + now.Add(-httpRecoveryMaxAge-time.Second).Format(time.RFC3339),
		"fixedAt=" + stamp + "&fixedAt=" + stamp,
		"fixedAt=" + stamp + "&query=up",
		"fixedAt=" + stamp + "&cluster=east",
		"fixedAt=" + stamp + "&source=istio",
		"fixedAt=" + stamp + "&window=1h",
		"fixedAt=" + stamp + "&extra=%zz",
		"fixedAt=" + stamp + "&fixedAt=%zz",
	} {
		if _, problem := parseHTTPRecoveryRequest(raw, now); problem == "" {
			t.Errorf("%q was accepted", raw)
		}
	}
	got, problem := parseHTTPRecoveryRequest(url.Values{"fixedAt": {"2023-11-14T23:13:20.75+01:00"}}.Encode(), now)
	if problem != "" || !got.Equal(recoveryFixedAt) {
		t.Fatalf("fixedAt = %s (%s), want %s", got, problem, recoveryFixedAt)
	}
}

func TestHTTPRecoveryRouteRefusesBeforeCacheOrPrometheus(t *testing.T) {
	previous := k8s.GetConnectionStatus()
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(previous) })
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	t.Cleanup(func() { SetAuthGate(nil) })
	// No client: any request that got past its checks would answer 503.
	router := metricsRouter(nil)
	fixedAt := url.QueryEscape(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	path := "/prometheus/workload/Deployment/shop/api/http-recovery?fixedAt=" + fixedAt

	for _, denied := range []string{"deployments", "pods"} {
		SetAuthGate(func(_ *http.Request, _, resource, namespace, _ string) bool {
			return namespace == "shop" && resource != denied
		})
		if rec := getMetrics(t, router, path); rec.Code != http.StatusForbidden {
			t.Fatalf("caller without %s got %d: %s", denied, rec.Code, rec.Body)
		}
	}
	SetAuthGate(nil)
	for _, bad := range []string{
		"/prometheus/workload/StatefulSet/shop/api/http-recovery?fixedAt=" + fixedAt,
		"/prometheus/workload/Deployment/shop/api/http-recovery",
		path + "&query=up",
		"/prometheus/workload/Deployment/shop/api/http-recovery?fixedAt=" + url.QueryEscape(time.Now().Add(time.Hour).UTC().Format(time.RFC3339)),
	} {
		if rec := getMetrics(t, router, bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400: %s", bad, rec.Code, rec.Body)
		}
	}
	if rec := getMetrics(t, router, path); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("valid request without a metrics client: %d %s", rec.Code, rec.Body)
	}
}

func TestHTTPRecoveryRequiresCoherentMetricScope(t *testing.T) {
	filter := `cluster="west",project_id="",location=""`
	scope := ViewScope{State: ViewScopeConfigured, Filters: map[string]string{prom.ApplicationHTTPMetric: filter, "kube_pod_owner": filter, "kube_replicaset_owner": filter}}
	if got, ok := recoveryClusterFilter(scope); !ok || got != filter {
		t.Fatalf("lost qualified filter: %q", got)
	}
	scope.Filters["kube_pod_owner"] = `cluster="west"`
	if _, ok := recoveryClusterFilter(scope); ok {
		t.Fatal("different population admitted")
	}
}

func TestRecoveryRequiresContinuityAcrossPodsAndRequestDimensions(t *testing.T) {
	responses := func(pod, route, status string, count float64) prom.Series {
		return recoveryRow(count, "job", "app", "pod", pod, "instance", pod+":8080", "route", route, "status", status)
	}
	ok := func(pod string) prom.Series { return responses(pod, "/checkout", "200", 500) }
	errorOn := func(pod, route string, n float64) prom.Series { return responses(pod, route, "500", n) }
	rows := func(series ...prom.Series) []prom.Series { return series }
	window := func(series []prom.Series) recoveryWindowAnswer {
		pods := map[string]bool{}
		for _, s := range series {
			pods[s.Labels["pod"]] = true
		}
		n := float64(len(pods))
		return recoveryWindowAnswer{coverage: recoveryCoverage(n, n, 1), counters: recoveryVector(series...)}
	}
	aFailed := rows(ok("a"), errorOn("a", "/checkout", 20))
	twoBefore := rows(ok("a"), ok("b"), errorOn("a", "/checkout", 20), errorOn("b", "/checkout", 0))
	twoMixed := rows(ok("a"), ok("b"), errorOn("a", "/checkout", 20))
	native := rows(responses("checkout", "/checkout", "200", 0), responses("checkout", "/checkout", "503", 598))
	for _, tc := range []struct {
		name          string
		before, after []prom.Series
		want          string
	}{
		{"healthy baseline with only 200s", rows(ok("a")), rows(ok("a")), httpRecoveryAvailable},
		{"single pod with continuous native 503 and 200 series", native, rows(responses("checkout", "/checkout", "200", 598), responses("checkout", "/checkout", "503", 0)), httpRecoveryAvailable},
		{"another pod cannot hide continuing pod's loss", twoBefore, rows(ok("a"), ok("b"), errorOn("b", "/checkout", 0)), httpRecoveryUnavailable},
		{"previously idle sibling loses dimension", twoBefore, rows(ok("a"), ok("b"), errorOn("a", "/checkout", 0), errorOn("b", "/health", 0)), httpRecoveryUnavailable},
		{"stable sibling never exposed dimension", twoMixed, rows(ok("a"), ok("b"), errorOn("a", "/checkout", 0)), httpRecoveryAvailable},
		{"partial replacement drops original route", twoBefore, rows(ok("a"), ok("new-b"), errorOn("a", "/checkout", 0), errorOn("new-b", "/health", 0)), httpRecoveryUnavailable},
		{"partial replacement retains route", twoBefore, rows(ok("a"), ok("new-b"), errorOn("a", "/checkout", 0), errorOn("new-b", "/checkout", 0)), httpRecoveryAvailable},
		{"scale-up without original dimension", aFailed, rows(ok("a"), ok("b"), ok("c"), errorOn("a", "/checkout", 0), errorOn("b", "/checkout", 0)), httpRecoveryUnavailable},
		{"scale-up with original dimension", aFailed, rows(ok("a"), ok("b"), errorOn("a", "/checkout", 0), errorOn("b", "/checkout", 0)), httpRecoveryAvailable},
		{"full replacement substitutes different route", twoBefore, rows(ok("new-a"), ok("new-b"), errorOn("new-a", "/health", 0), errorOn("new-b", "/checkout", 0)), httpRecoveryUnavailable},
		{"full replacement retains route", twoBefore, rows(ok("new-a"), ok("new-b"), errorOn("new-a", "/checkout", 0), errorOn("new-b", "/checkout", 0)), httpRecoveryAvailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := newHTTPRecovery("shop", "api", recoveryFixedAt)
			result.measure(context.Background(), recoveryStore(t, window(tc.before), window(tc.after)), recoveryScope)
			if result.State != tc.want || result.After.Requests == nil {
				t.Fatalf("%+v", result)
			}
			if tc.want == httpRecoveryUnavailable && (result.After.Errors5xx != nil || result.Reason != httpRecoveryErrorCounterAbsent) {
				t.Fatalf("partial dimensions must leave post-fix errors unknown: %+v", result)
			}
			if tc.want == httpRecoveryAvailable && (result.After.Errors5xx == nil || *result.After.Errors5xx != 0) {
				t.Fatalf("continuous zero error increase must remain measurable: %+v", result)
			}
		})
	}
}
