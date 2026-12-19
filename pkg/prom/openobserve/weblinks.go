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

// streamFields are the fields of one signal's stream.
type streamFields struct {
	signal LinkSignal
	names  []string
}

// all returns every field that holds name, resource attributes first: spans
// carry those under a service_ prefix, and their own attributes without one.
func (f streamFields) all(name string) []string {
	var found []string
	if f.signal == LinkTraces && slices.Contains(f.names, "service_"+name) {
		found = append(found, "service_"+name)
	}
	if slices.Contains(f.names, name) {
		found = append(found, name)
	}
	return found
}

// pick returns the field for the first of names the stream has, or "".
func (f streamFields) pick(names ...string) string {
	for _, n := range names {
		if found := f.all(n); len(found) > 0 {
			return found[0]
		}
	}
	return ""
}

func linkFilter(signal LinkSignal, fields []string, cluster LinkCluster, w LinkWorkload) (string, bool) {
	stream := streamFields{signal, fields}
	if w.Namespace == "" || w.Name == "" || cluster.UID == "" {
		return "", false
	}

	namespace := stream.pick("k8s_namespace_name", "namespace")
	clusterTerm, ok := clusterFilter(stream, cluster)
	if !ok || namespace == "" {
		return "", false
	}
	workload, ok := stream.workloadMatch(w)
	if !ok {
		return "", false
	}
	return strings.Join([]string{equals(namespace, w.Namespace), workload.sql(), clusterTerm}, " AND "), true
}

func clusterFilter(stream streamFields, cluster LinkCluster) (string, bool) {
	var terms, missing []string
	for _, l := range []string{IDLabel, collectorUIDLabel} {
		for _, f := range stream.all(l) {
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
	name := stream.pick(cluster.Label)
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

// workloadMatch tells one workload's rows apart within its namespace: field is
// name, or matches pattern when that is set.
type workloadMatch struct {
	field, name string
	pattern     *regexp.Regexp
}

func (m workloadMatch) sql() string {
	if m.pattern != nil {
		return "re_match(" + m.field + ", " + quote(m.pattern.String()) + ")"
	}
	return equals(m.field, m.name)
}

func (m workloadMatch) matches(row map[string]string) bool {
	if m.pattern != nil {
		return m.pattern.MatchString(row[m.field])
	}
	return row[m.field] == m.name
}

func (f streamFields) workloadMatch(w LinkWorkload) (workloadMatch, bool) {
	pod := f.pick("k8s_pod_name", "pod_name")
	if w.Kind == "pods" {
		return workloadMatch{field: pod, name: w.Name}, pod != ""
	}
	suffix, ok := podSuffixes[w.Kind]
	if !ok {
		return workloadMatch{}, false
	}
	// The collector names only the Deployment on container logs. Logs an app
	// sends itself can add the other fields to the same stream, so finding one
	// there doesn't mean container logs have it.
	if f.signal == LinkTraces || w.Kind == "deployments" {
		if field := f.pick(nameFields[w.Kind]); field != "" {
			return workloadMatch{field: field, name: w.Name}, true
		}
	}
	longest := len(w.Name) + 1
	if w.Kind == "deployments" || w.Kind == "cronjobs" {
		longest += 11
	}
	if pod == "" || (w.Kind != "statefulsets" && longest > maxGeneratedBase) {
		return workloadMatch{}, false
	}
	return workloadMatch{field: pod, pattern: regexp.MustCompile("^" + regexp.QuoteMeta(w.Name) + suffix + "$")}, true
}

func equals(field, value string) string { return field + "=" + quote(value) }

func quote(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }

// encodeLinkFilter is the base64 OpenObserve's pages read from their address:
// the URL-safe alphabet with "." for padding.
func encodeLinkFilter(filter string) string {
	return base64.URLEncoding.WithPadding('.').EncodeToString([]byte(filter))
}
