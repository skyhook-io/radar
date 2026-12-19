package openobserve

import (
	"encoding/base64"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

const linkUID = "7b930c6c-dcbb-4d1f-9afd-67ea890873d7"

// The fields OpenObserve v1.2.0 lists for the collector's default streams.
var (
	collectorLogFields   = []string{"body", "k8s_cluster", "k8s_cluster_uid", "k8s_container_name", "k8s_deployment_name", "k8s_namespace_name", "k8s_pod_name", "service_name"}
	collectorTraceFields = []string{"duration", "k8s_cluster", "service_k8s_cluster_uid", "service_k8s_daemonset_name", "service_k8s_deployment_name", "service_k8s_namespace_name", "service_k8s_pod_name", "service_k8s_statefulset_name", "service_name"}
)

func filterOf(t *testing.T, link string) string {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.NewReplacer("-", "+", "_", "/", ".", "=").Replace(u.Query().Get("query")))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestWorkloadLinkFilters(t *testing.T) {
	byID := LinkCluster{UID: linkUID}
	byName := LinkCluster{UID: linkUID, Label: "k8s_cluster", Name: "dev"}
	logCluster := " AND (k8s_cluster_uid='" + linkUID + "')"
	traceCluster := " AND (service_k8s_cluster_uid='" + linkUID + "')"
	const ns, spanNS = "k8s_namespace_name='shop' AND ", "service_k8s_namespace_name='shop' AND "
	for _, tc := range []struct {
		name    string
		signal  LinkSignal
		fields  []string
		cluster LinkCluster
		kind    string
		want    string
	}{
		{"pod logs", LinkLogs, collectorLogFields, byID, "pods", ns + "k8s_pod_name='cart'" + logCluster},
		{"deployment logs", LinkLogs, collectorLogFields, byID, "deployments", ns + "k8s_deployment_name='cart'" + logCluster},
		{"deployment logs by cluster name", LinkLogs, collectorLogFields, byName, "deployments", ns + "k8s_deployment_name='cart' AND k8s_cluster='dev' AND (k8s_cluster_uid='" + linkUID + "' OR (k8s_cluster_uid IS NULL))"},
		{"cluster name when nothing sends an ID", LinkLogs, []string{"k8s_cluster", "k8s_namespace_name", "k8s_pod_name"}, byName, "pods", ns + "k8s_pod_name='cart' AND k8s_cluster='dev'"},
		{"statefulset logs", LinkLogs, collectorLogFields, byID, "statefulsets", ns + "re_match(k8s_pod_name, '^cart-[0-9]+$')" + logCluster},
		{"statefulset logs when apps add the field", LinkLogs, append([]string{"k8s_statefulset_name"}, collectorLogFields...), byID, "statefulsets", ns + "re_match(k8s_pod_name, '^cart-[0-9]+$')" + logCluster},
		{"traces with the ID in two places", LinkTraces, append([]string{"k8s_cluster_uid"}, collectorTraceFields...), byName, "deployments",
			spanNS + "service_k8s_deployment_name='cart' AND k8s_cluster='dev' AND (service_k8s_cluster_uid='" + linkUID + "' OR k8s_cluster_uid='" + linkUID + "' OR (service_k8s_cluster_uid IS NULL AND k8s_cluster_uid IS NULL))"},
		{"statefulset traces", LinkTraces, collectorTraceFields, byID, "statefulsets", spanNS + "service_k8s_statefulset_name='cart'" + traceCluster},
		{"traces by a cluster name on the span", LinkTraces, collectorTraceFields, byName, "deployments", spanNS + "service_k8s_deployment_name='cart' AND k8s_cluster='dev' AND (service_k8s_cluster_uid='" + linkUID + "' OR (service_k8s_cluster_uid IS NULL))"},
		{"either cluster ID field", LinkLogs, append([]string{IDLabel}, collectorLogFields...), byID, "pods", ns + "k8s_pod_name='cart' AND (radar_cluster_uid='" + linkUID + "' OR k8s_cluster_uid='" + linkUID + "')"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			link, ok := WorkloadLink("https://oo.example", "default", tc.signal, tc.fields, tc.cluster, LinkWorkload{Kind: tc.kind, Namespace: "shop", Name: "cart"})
			if !ok {
				t.Fatal("no link")
			}
			if got := filterOf(t, link); got != tc.want {
				t.Errorf("filter\n got %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestWorkloadLinkNeedsEveryFilter(t *testing.T) {
	without := func(drop string) []string {
		var out []string
		for _, f := range collectorLogFields {
			if f != drop {
				out = append(out, f)
			}
		}
		return out
	}
	byID := LinkCluster{UID: linkUID}
	cart := LinkWorkload{Kind: "statefulsets", Namespace: "shop", Name: "cart"}
	long := LinkWorkload{Kind: "daemonsets", Namespace: "shop", Name: strings.Repeat("a", maxGeneratedBase)}
	for _, tc := range []struct {
		name    string
		fields  []string
		cluster LinkCluster
		w       LinkWorkload
	}{
		{"no cluster ID field", without("k8s_cluster_uid"), byID, cart},
		{"no field for the confirmed name", collectorLogFields, LinkCluster{UID: linkUID, Label: "cluster", Name: "dev"}, cart},
		{"no namespace field", without("k8s_namespace_name"), byID, cart},
		{"no pod field", without("k8s_pod_name"), byID, cart},
		{"pod names cut short", collectorLogFields, byID, long},
		{"unknown kind", collectorLogFields, byID, LinkWorkload{Kind: "services", Namespace: "shop", Name: "cart"}},
	} {
		if link, ok := WorkloadLink("https://oo.example", "default", LinkLogs, tc.fields, tc.cluster, tc.w); ok {
			t.Errorf("%s: got %s, want no link", tc.name, link)
		}
	}
}

func TestWorkloadLinkAddress(t *testing.T) {
	for base, want := range map[string]string{
		"https://oo.example/":         "https://oo.example/web/logs",
		"http://oo.example:5080/obs":  "http://oo.example:5080/obs/web/logs",
		"https://api.openobserve.ai":  "https://cloud.openobserve.ai/web/logs",
		"https://api.openobserve.ai/": "https://cloud.openobserve.ai/web/logs",
	} {
		link, ok := WorkloadLink(base, "my org", LinkLogs, collectorLogFields, LinkCluster{UID: linkUID}, LinkWorkload{Kind: "pods", Namespace: "shop", Name: "cart"})
		if got, _, _ := strings.Cut(link, "?"); !ok || got != want {
			t.Errorf("%s = %s, want %s", base, got, want)
		}
		u, _ := url.Parse(link)
		q := u.Query()
		if q.Get("org_identifier") != "my org" || q.Get("stream") != "default" || q.Get("quick_mode") != "false" || q.Get("period") != "1d" {
			t.Errorf("%s query = %v", base, q)
		}
	}
	link, ok := WorkloadLink("https://oo.example", "my org", LinkTraces, collectorTraceFields, LinkCluster{UID: linkUID}, LinkWorkload{Kind: "pods", Namespace: "shop", Name: "cart"})
	u, _ := url.Parse(link)
	if q := u.Query(); !ok || u.Path != "/web/traces" || q.Get("tab") != "traces" || q.Get("period") != "1h" {
		t.Errorf("traces = %s", link)
	}
}

func TestPodSuffixes(t *testing.T) {
	for _, tc := range []struct {
		kind, pod string
		want      bool
	}{
		{"deployments", "web-7fc95f865c-qj276", true},
		{"daemonsets", "web-62n46", true},
		{"daemonsets", "web-proxy", false},
		{"daemonsets", "web-7fc95f865c-qj276", false},
		{"statefulsets", "web-0", true},
		{"statefulsets", "web-cache-0", false},
		{"jobs", "web-3-x7k2p", true},
		{"jobs", "web-29012345-x7k2p", false},
		{"cronjobs", "web-29012345-x7k2p", true},
		{"cronjobs", "web-29012345-3-x7k2p", true},
		{"cronjobs", "web-3-x7k2p", false},
	} {
		if got := regexp.MustCompile("^web" + podSuffixes[tc.kind] + "$").MatchString(tc.pod); got != tc.want {
			t.Errorf("%s %s = %v, want %v", tc.kind, tc.pod, got, tc.want)
		}
	}
}
