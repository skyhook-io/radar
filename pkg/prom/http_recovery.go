package prom

import (
	"strconv"
	"strings"
	"time"
)

// ApplicationHTTPMetric is the application-instrumented response counter the
// HTTP recovery evidence reads, by its namespace, pod and status labels. It
// counts what the workload's own Pods answered, whoever called them; it says
// nothing about an ingress or a public route.
const ApplicationHTTPMetric = "http_requests_total"

// HTTPRecoveryWindow is the duration of each of the two counter observations.
const HTTPRecoveryWindow = 5 * time.Minute

// HTTPRecoveryQueries are evaluated at a window's end and read exactly that
// window. Counters is the counter increase by observation and status; Coverage
// is three counts labeled check: "owned" (Pods the workload controlled in the
// window), "observed" (those with a counter increase) and "targets" (the most
// scrape targets observing any one Pod).
type HTTPRecoveryQueries struct {
	Counters string
	Coverage string
}

// BuildHTTPRecoveryQueries reads the fixed five-minute evidence for one
// Deployment. cluster is the exact matcher string established by Radar's
// joined-metric scope proof, including absence of other project/location
// qualifiers. Only an explicitly single-cluster store may use an empty filter.
func BuildHTTPRecoveryQueries(namespace, name, cluster string) (HTTPRecoveryQueries, error) {
	h := WorkloadHistory{Kind: "Deployment", Namespace: namespace, Name: name}
	matchers := func(string) string { return cluster }
	window := "[" + promSeconds(HTTPRecoveryWindow) + "]"
	owner, err := h.ownerQuery(matchers, window)
	if err != nil {
		return HTTPRecoveryQueries{}, err
	}
	selector := workloadMetricSelector(ApplicationHTTPMetric, cluster, "namespace="+strconv.Quote(h.Namespace)+`,pod!=""`)
	increase := "(increase(" + selector + window + ") and on (namespace,pod) (" + owner + "))"

	// Require counter coverage only while KSM actually saw a Pod controlled
	// by this Deployment. A rollout may replace pods mid-window. A continuing
	// Pod's 5xx series going silent still invalidates the observation.
	seen := "present_over_time(" + selector + window + ")"
	var missing []string
	for i := range 5 {
		bin := "[60s]"
		if i > 0 {
			bin += " offset " + promSeconds(time.Duration(i)*time.Minute)
		}
		ownedInBin, err := h.ownerQuery(matchers, bin)
		if err != nil {
			return HTTPRecoveryQueries{}, err
		}
		missing = append(missing, "(("+seen+" and on (namespace,pod) ("+ownedInBin+")) unless present_over_time("+selector+bin+"))")
	}
	partial := strings.Join(missing, " or ")
	const population = "job,replica,prometheus_replica,__replica__"
	check := func(name, expr string) string {
		return `label_replace(` + expr + `,"check",` + strconv.Quote(name) + `,"",".*")`
	}
	return HTTPRecoveryQueries{
		Counters: "sum by (" + population + ",status) (" + increase + ")",
		Coverage: check("owned", "count("+owner+")") +
			" or " + check("observed", "count(count by (namespace,pod) ("+increase+"))") +
			" or " + check("partial", "count("+partial+")") +
			" or " + check("targets", "max(count by (namespace,pod) (count by (namespace,pod,instance,"+population+") ("+increase+")))"),
	}, nil
}
