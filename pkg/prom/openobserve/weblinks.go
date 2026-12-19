package openobserve

import (
	"encoding/base64"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// LinkSignal is an OpenObserve page a workload link opens, and the type of the
// stream behind it.
type LinkSignal string

const (
	LinkLogs   LinkSignal = "logs"
	LinkTraces LinkSignal = "traces"
)

// LinkStream is the stream the OpenObserve collector writes logs and traces to.
const LinkStream = "default"

const (
	cloudAPIHost = "api.openobserve.ai"
	cloudWebHost = "cloud.openobserve.ai"
)

// linkPeriods is how far back each page opens. Logs reach past what the cluster
// still holds, which is what someone leaves Radar's own log viewer for.
var linkPeriods = map[LinkSignal]string{
	LinkLogs:   "1d",
	LinkTraces: "1h",
}

// LinkCluster is how the linked streams are filtered to one cluster: by its
// kube-system UID, or, for a cluster matched by name, by the name under the one
// label it was confirmed for.
type LinkCluster struct {
	UID   string
	Label string
	Name  string
}

// LinkWorkload is a Pod or a built-in workload; Kind is the lowercase plural.
type LinkWorkload struct {
	Kind      string
	Namespace string
	Name      string
}

// podSuffixes match what each controller appends to its name in a Pod's name.
// safe is the alphabet Kubernetes generates names from; it has no vowels, so
// DaemonSet "web" does not match a Pod named "web-proxy". A CronJob's Jobs end
// in their scheduled time in Unix minutes, longer than any completion index.
var podSuffixes = func() map[string]string {
	const safe = "[bcdfghjklmnpqrstvwxz2456789]"
	const generated = safe + "{5}"
	return map[string]string{
		"deployments":  "-" + safe + "{1,10}-" + generated,
		"replicasets":  "-" + generated,
		"daemonsets":   "-" + generated,
		"statefulsets": "-[0-9]+",
		"jobs":         "-([0-9]{1,7}-)?" + generated,
		"cronjobs":     "-[0-9]{8,}-([0-9]{1,7}-)?" + generated,
	}
}()

// maxGeneratedBase is where Kubernetes cuts a name before adding its random
// suffix, so a Pod of a longer-named controller does not carry the whole name.
const maxGeneratedBase = 58

var nameFields = map[string]string{
	"deployments":  "k8s_deployment_name",
	"replicasets":  "k8s_replicaset_name",
	"daemonsets":   "k8s_daemonset_name",
	"statefulsets": "k8s_statefulset_name",
	"jobs":         "k8s_job_name",
	"cronjobs":     "k8s_cronjob_name",
}

// SupportsLinks reports whether WorkloadLink knows the kind.
func SupportsLinks(kind string) bool {
	return kind == "pods" || podSuffixes[kind] != ""
}

// WorkloadLink is the address of OpenObserve's page for signal, filtered to one
// workload of one cluster over the last linkPeriods. fields are the stream's fields:
// OpenObserve answers a filter on a field the stream lacks with an error, and
// an organization is shared by many clusters, so without the fields to tell
// this workload and this cluster apart there is no link.
func WorkloadLink(baseURL, org string, signal LinkSignal, fields []string, cluster LinkCluster, w LinkWorkload) (string, bool) {
	filter, ok := linkFilter(signal, fields, cluster, w)
	if !ok {
		return "", false
	}
	base, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil {
		return "", false
	}
	// Both hosts serve the app, but people sign in on the second.
	if base.Host == cloudAPIHost {
		base.Host = cloudWebHost
	}
	q := url.Values{
		"org_identifier": {org},
		"stream":         {LinkStream},
		"period":         {linkPeriods[signal]},
		"query":          {encodeLinkFilter(filter)},
	}
	if signal == LinkLogs {
		q.Set("stream_type", "logs")
		q.Set("sql_mode", "false")
		// The logs page reads a missing quick_mode as on, which hides most fields.
		q.Set("quick_mode", "false")
	} else {
		q.Set("tab", "traces")
	}
	u := base.JoinPath("web", string(signal))
	u.RawQuery = q.Encode()
	return u.String(), true
}

func linkFilter(signal LinkSignal, fields []string, cluster LinkCluster, w LinkWorkload) (string, bool) {
	// Spans carry resource attributes under a service_ prefix.
	pick := func(names ...string) string {
		for _, n := range names {
			if signal == LinkTraces && slices.Contains(fields, "service_"+n) {
				return "service_" + n
			}
			if slices.Contains(fields, n) {
				return n
			}
		}
		return ""
	}
	if w.Namespace == "" || w.Name == "" || cluster.UID == "" {
		return "", false
	}

	namespace := pick("k8s_namespace_name", "namespace")
	clusterTerm, ok := clusterFilter(pick, cluster)
	if !ok || namespace == "" {
		return "", false
	}
	workload, ok := workloadTerm(signal, pick, w)
	if !ok {
		return "", false
	}
	return strings.Join([]string{equals(namespace, w.Namespace), workload, clusterTerm}, " AND "), true
}

func clusterFilter(pick func(...string) string, cluster LinkCluster) (string, bool) {
	var terms, missing []string
	for _, l := range []string{IDLabel, collectorUIDLabel} {
		if f := pick(l); f != "" {
			terms = append(terms, equals(f, cluster.UID))
			missing = append(missing, f+" IS NULL")
		}
	}
	if cluster.Name == "" {
		if len(terms) == 0 {
			return "", false
		}
		return "(" + strings.Join(terms, " OR ") + ")", true
	}
	name := pick(cluster.Label)
	if name == "" {
		return "", false
	}
	if len(terms) == 0 {
		return equals(name, cluster.Name), true
	}
	// Another cluster can write under the same name; its ID, where sent, tells.
	terms = append(terms, "("+strings.Join(missing, " AND ")+")")
	return equals(name, cluster.Name) + " AND (" + strings.Join(terms, " OR ") + ")", true
}

func workloadTerm(signal LinkSignal, pick func(...string) string, w LinkWorkload) (string, bool) {
	pod := pick("k8s_pod_name", "pod_name")
	if w.Kind == "pods" {
		return equals(pod, w.Name), pod != ""
	}
	suffix, ok := podSuffixes[w.Kind]
	if !ok {
		return "", false
	}
	// The collector names only the Deployment on container logs. Logs an app
	// sends itself can add the other fields to the same stream, so finding one
	// there doesn't mean container logs have it.
	if signal == LinkTraces || w.Kind == "deployments" {
		if f := pick(nameFields[w.Kind]); f != "" {
			return equals(f, w.Name), true
		}
	}
	longest := len(w.Name) + 1
	if w.Kind == "deployments" || w.Kind == "cronjobs" {
		longest += 11
	}
	if pod == "" || (w.Kind != "statefulsets" && longest > maxGeneratedBase) {
		return "", false
	}
	return "re_match(" + pod + ", " + quote("^"+regexp.QuoteMeta(w.Name)+suffix+"$") + ")", true
}

func equals(field, value string) string { return field + "=" + quote(value) }

func quote(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }

// encodeLinkFilter is the base64 OpenObserve's pages read from their address:
// the URL-safe alphabet with "." for padding.
func encodeLinkFilter(filter string) string {
	return base64.URLEncoding.WithPadding('.').EncodeToString([]byte(filter))
}
