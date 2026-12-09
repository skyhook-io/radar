package prom

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/pkg/prom/promtest"
)

func TestHTTPRecoveryQueriesAreFixedAndScoped(t *testing.T) {
	q, err := BuildHTTPRecoveryQueries("shop", "api", `cluster="west"`)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{q.Counters, q.Coverage} {
		if len(query) > MaxWorkloadQueryBytes || strings.Contains(query, "pod=~") {
			t.Errorf("query names Pods or is unbounded (%d bytes): %s", len(query), query)
		}
		// Every selector carries the cluster, and ownership is read across the
		// window rather than at its end.
		if strings.Count(query, "{") != strings.Count(query, `cluster="west"`) || strings.Contains(query, "rate(") {
			t.Errorf("unscoped selector or smoothed rate: %s", query)
		}
		for _, want := range []string{
			`increase(http_requests_total{namespace="shop",pod!="",cluster="west"}[300s])`,
			`max_over_time(kube_pod_owner{namespace="shop",owner_kind="ReplicaSet",owner_is_controller="true",cluster="west"}[300s])`,
			`max_over_time(kube_replicaset_owner{namespace="shop",owner_kind="Deployment",owner_name="api",owner_is_controller="true",cluster="west"}[300s])`,
		} {
			if !strings.Contains(query, want) {
				t.Errorf("query lacks %s: %s", want, query)
			}
		}
	}
}

// The windows are (5m,10m] and (10m,15m] around a fix at 10m. Old Pod
// api-old-a answered 5xx until it was replaced at 9m; api-new-a started at 8m
// and has only answered 200.
func TestHTTPRecoveryPromQL(t *testing.T) {
	image := os.Getenv("RADAR_TEST_PROMTOOL_IMAGE")
	if image == "" {
		t.Skip("set RADAR_TEST_PROMTOOL_IMAGE to evaluate recovery queries with Docker")
	}
	input := []map[string]string{}
	add := func(metric, labels, values string) {
		input = append(input, map[string]string{"series": metric + "{" + labels + "}", "values": values})
	}
	const (
		whole   = "1+0x15"
		retired = "1+0x9 stale"
		late    = "_ _ _ _ _ _ _ _ "
	)
	owned := func(cluster, deployment, replicaSet, pod, replicaSetValues, podValues string) {
		base := fmt.Sprintf(`cluster=%q,namespace="shop"`, cluster)
		add("kube_replicaset_owner", base+fmt.Sprintf(`,replicaset=%q,owner_kind="Deployment",owner_name=%q,owner_is_controller="true"`, replicaSet, deployment), replicaSetValues)
		add("kube_pod_owner", base+fmt.Sprintf(`,pod=%q,owner_kind="ReplicaSet",owner_name=%q,owner_is_controller="true"`, pod, replicaSet), podValues)
	}
	counter := func(cluster, pod, job, status, values string) {
		add("http_requests_total", fmt.Sprintf(`cluster=%q,namespace="shop",pod=%q,job=%q,instance=%q,method="GET",status=%q`, cluster, pod, job, pod+":9898", status), values)
	}
	owned("west", "api", "api-old", "api-old-a", whole, retired)
	owned("west", "api", "api-new", "api-new-a", late+"1+0x7", late+"1+0x7")
	counter("west", "api-old-a", "app", "200", "0+60x9 stale")
	counter("west", "api-old-a", "app", "500", "0+6x9 stale")
	counter("west", "api-new-a", "app", "200", late+"0+60x7")
	// A counter that is right in every label but its owner: another Deployment
	// in the same namespace and cluster.
	owned("west", "web", "web-1", "web-1-a", whole, whole)
	counter("west", "web-1-a", "app", "500", "0+600x15")
	// The same names in another cluster sharing the store.
	owned("east", "api", "api-old", "api-old-a", whole, whole)
	counter("east", "api-old-a", "app", "500", "0+6000x15")
	// Owned Pods with no application counter at all.
	owned("west", "quiet", "quiet-1", "quiet-1-a", whole, whole)
	// The 5xx counter goes silent while successful responses continue to arrive.
	owned("west", "gap", "gap-1", "gap-1-a", whole, whole)
	counter("west", "gap-1-a", "app", "200", "0+60x15")
	counter("west", "gap-1-a", "app", "500", "0+6x11 stale")
	// One Pod observed by two scrape jobs.
	owned("west", "dup", "dup-1", "dup-1-a", whole, whole)
	counter("west", "dup-1-a", "app", "200", "0+60x15")
	counter("west", "dup-1-a", "mesh", "200", "0+60x15")

	// Healthy replacement across two fully covered, stable windows.
	owned("west", "replaced", "r-old", "r-old-a", "1+0x10 stale", "1+0x10 stale")
	owned("west", "replaced", "r-new", "r-new-a", "_ _ _ _ _ _ _ _ _ _ _ 1+0x4", "_ _ _ _ _ _ _ _ _ _ _ 1+0x4")
	counter("west", "r-old-a", "app", "500", "0+6x10 stale")
	counter("west", "r-new-a", "app", "500", "_ _ _ _ _ _ _ _ _ _ _ 0+0x4")
	// The query must preserve route labels for the consumer to distinguish
	// the replacement pod's idle /health counter from the failed /checkout.
	add("http_requests_total", `cluster="west",namespace="shop",pod="r-old-a",job="app",instance="r-old-a:9898",status="503",route="/checkout"`, "0+6x10 stale")
	add("http_requests_total", `cluster="west",namespace="shop",pod="r-new-a",job="app",instance="r-new-a:9898",status="503",route="/health"`, "_ _ _ _ _ _ _ _ _ _ _ 0+0x4")
	// No sample can disappear from increase() just because it was scraped once.
	owned("west", "once", "once-rs", "once-p", whole, whole)
	counter("west", "once-p", "app", "200", "0+60x15")
	counter("west", "once-p", "app", "500", "_ _ _ _ _ _ _ _ _ _ _ _ _ _ _ 1")
	// Both ownership and the app series stop early: neither proves retirement.
	owned("west", "both-gap", "gap-rs", "gap-p", whole, "1+0x12 stale")
	counter("west", "gap-p", "app", "200", "0+60x12 stale")
	// Same labels except scrape endpoint: reject duplicated target population.
	owned("west", "copies", "copies-rs", "copies-p", whole, whole)
	for _, endpoint := range []string{"a", "b"} {
		add("http_requests_total", fmt.Sprintf(`cluster="west",namespace="shop",pod="copies-p",job="app",instance="metrics",status="200",endpoint=%q`, endpoint), "0+60x15")
	}
	// ReplicaSet ownership changed: reject mixing both workloads' responses.
	owned("west", "adopted", "adopted-rs", "adopted-p", whole, whole)
	add("kube_replicaset_owner", `cluster="west",namespace="shop",replicaset="adopted-rs",owner_kind="Deployment",owner_name="other",owner_is_controller="true"`, "_ _ _ _ _ _ _ _ _ _ _ _ 1 stale")
	counter("west", "adopted-p", "app", "200", "0+60x15")

	tests := []map[string]any{}
	check := func(query, at string, samples ...map[string]any) {
		tests = append(tests, map[string]any{"expr": "round((" + query + "),0.000001)", "eval_time": at, "exp_samples": samples})
	}
	sample := func(labels string, value float64) map[string]any {
		return map[string]any{"labels": labels, "value": value}
	}
	queries := func(deployment string) HTTPRecoveryQueries {
		q, err := BuildHTTPRecoveryQueries("shop", deployment, `cluster="west"`)
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	api := queries("api")
	// Before: the replaced Pod's 300 OK and 30 errors, plus the new Pod's first
	// 120 OK. Neither the other Deployment nor the other cluster is counted.
	check("sum by (job,status) ("+api.Counters+")", "10m", sample(`{job="app",status="200"}`, 420), sample(`{job="app",status="500"}`, 30))
	check(api.Coverage, "10m", sample(`{check="owned"}`, 2), sample(`{check="partial"}`, 1), sample(`{check="observed"}`, 2), sample(`{check="targets"}`, 1))
	// After: only the Pod that ran in the window, and no 5xx series at all.
	check("sum by (job,status) ("+api.Counters+")", "15m", sample(`{job="app",status="200"}`, 300))
	check(api.Coverage, "15m", sample(`{check="owned"}`, 1), sample(`{check="observed"}`, 1), sample(`{check="targets"}`, 1))

	gap := queries("gap")
	check(gap.Coverage, "15m", sample(`{check="owned"}`, 1), sample(`{check="observed"}`, 1), sample(`{check="partial"}`, 1), sample(`{check="targets"}`, 1))

	quiet := queries("quiet")
	check(quiet.Counters, "15m")
	check(quiet.Coverage, "15m", sample(`{check="owned"}`, 1))

	dup := queries("dup")
	check("sum by (job,status) ("+dup.Counters+")", "15m", sample(`{job="app",status="200"}`, 300), sample(`{job="mesh",status="200"}`, 300))
	check(dup.Coverage, "15m", sample(`{check="owned"}`, 1), sample(`{check="observed"}`, 1), sample(`{check="targets"}`, 2))

	for _, at := range []string{"10m", "15m"} {
		check(queries("replaced").Coverage, at, sample(`{check="owned"}`, 1), sample(`{check="observed"}`, 1), sample(`{check="targets"}`, 1))
	}
	routes := "sum by (route) (" + queries("replaced").Counters + ")"
	check(routes, "10m", sample(`{}`, 30), sample(`{route="/checkout"}`, 30))
	check(routes, "15m", sample(`{}`, 0), sample(`{route="/health"}`, 0))
	for _, name := range []string{"once", "both-gap", "adopted"} {
		check("sum("+queries(name).Coverage+`) by (check)`+` and on(check) label_replace(vector(1),"check","partial","",".*")`, "15m", sample(`{check="partial"}`, 1))
	}
	check(queries("copies").Coverage, "15m", sample(`{check="owned"}`, 1), sample(`{check="observed"}`, 1), sample(`{check="targets"}`, 2))
	promtest.Run(t, image, input, tests)
}
