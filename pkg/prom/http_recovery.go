package prom

import (
	"strconv"
	"strings"
	"time"
)

// ApplicationHTTPMetric is the pod-scraped response counter the
// HTTP recovery evidence reads, by its namespace, pod and status labels. It
// counts what the workload's own Pods answered, whoever called them; it says
// nothing about an ingress or a public route.
const ApplicationHTTPMetric = "http_requests_total"

// MaxHTTPRecoverySeries bounds the keyed counter series compared across windows.
const MaxHTTPRecoverySeries = 512

// HTTPRecoveryWindow is the duration of each of the two counter observations.
const HTTPRecoveryWindow = 5 * time.Minute

// HTTPRecoveryQueries are evaluated at a window's end and read exactly that
// window. Counters is the counter increase by observation and status; Coverage
// reports bounded checks including "owned" (Pods the workload controlled in the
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

	// Distinguish a stable observation from a changing pod set or simultaneous
	// KSM/counter gaps. A completed rollout can have different stable sets in
	// the two windows. Each sample bin must support the same controller chain.
	seen := "present_over_time(" + selector + window + ")"
	var owners, scrapes []string
	for i := range 5 {
		bin := "[60s]"
		if i > 0 {
			bin += " offset " + promSeconds(time.Duration(i)*time.Minute)
		}
		ownedInBin, err := h.ownerQuery(matchers, bin)
		if err != nil {
			return HTTPRecoveryQueries{}, err
		}
		owners = append(owners, "("+ownedInBin+")")
		scrapes = append(scrapes, "present_over_time("+selector+bin+")")
	}
	unstableOwner := "((" + owner + ") unless (" + strings.Join(owners, " and ") + "))"
	unstableScrape := "((" + seen + " unless (" + strings.Join(scrapes, " and ") + ")) and on (namespace,pod) (" + owner + "))"
	singleSample := "((count_over_time(" + selector + window + ") < 2) and on (namespace,pod) (" + owner + "))"
	// Opposing controller records must not become one synthetic chain merely
	// because maxima of the two owner metrics overlap in the same interval.
	ambiguousOwner := func(metric, kind string) string {
		raw := workloadMetricSelector(metric, cluster, "namespace="+strconv.Quote(namespace)+`,owner_is_controller="true"`)
		key := "namespace," + kind
		distinct := "count by (" + key + ") (count by (" + key + ",uid,owner_kind,owner_name) (max_over_time(" + raw + window + "))) > 1"
		return "((" + owner + ") and on (" + key + ") (" + distinct + "))"
	}
	partial := strings.Join([]string{unstableOwner, unstableScrape, singleSample, ambiguousOwner("kube_pod_owner", "pod"), ambiguousOwner("kube_replicaset_owner", "replicaset")}, " or ")
	const population = "job,replica,prometheus_replica,__replica__,prometheus,service,endpoint,container"
	check := func(name, expr string) string {
		return `label_replace(` + expr + `,"check",` + strconv.Quote(name) + `,"",".*")`
	}
	return HTTPRecoveryQueries{
		Counters: "topk(" + strconv.Itoa(MaxHTTPRecoverySeries+1) + ", " + increase + ")",
		Coverage: check("owned", "count("+owner+")") +
			" or " + check("observed", "count(count by (namespace,pod) ("+increase+"))") +
			" or " + check("partial", "count("+partial+") > bool 0") +
			" or " + check("targets", "max(count by (namespace,pod) (count by (namespace,pod,instance,"+population+") ("+increase+")))"),
	}, nil
}
