package prometheus

import (
	"cmp"
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/prom"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

const (
	metricPodInfo          = "kube_pod_info"
	metricNamespaceCreated = "kube_namespace_created"
	// Each half of the Pods whose UIDs vouch for an identity: the subject's
	// namespace, which a namespace-scoped agent may be alone in scraping, and
	// the cluster's longest-running, which reach back furthest into history.
	ownIdentityPodsPerSource = 25
	ownIdentityLimit         = 8
	ownIdentityNodeLimit     = 1024
)

// ownIdentitiesScope reconsiders a store without a proven cluster label that
// shows several identities, or one that names no cluster. A single cluster
// looks like that when two agents scrape it, when its label was removed inside
// the window, or when it carries only a location. Every identity on every
// metric must hold one of this cluster's Pod UIDs, nothing may report from a
// Node this cluster doesn't have, and no other cluster's kube-system may appear
// in the window.
//
// Only rightsizing may use this: its queries count a container collected twice
// once. Views that sum usage would count it twice.
func (c *Client) ownIdentitiesScope(ctx context.Context, req ViewScopeRequest, at time.Time, cache *k8s.ResourceCache) (ViewScope, bool, error) {
	if cache == nil || cache.Pods() == nil || cache.Nodes() == nil {
		return ViewScope{}, false, nil
	}
	pods, err := cache.Pods().List(labels.Everything())
	if err != nil {
		return ViewScope{}, false, nil
	}
	nodes, err := cache.Nodes().List(labels.Everything())
	if err != nil {
		return ViewScope{}, false, nil
	}
	if cache.Namespaces() == nil {
		return ViewScope{}, false, nil
	}
	system, err := cache.Namespaces().Get(metav1.NamespaceSystem)
	if err != nil {
		return ViewScope{}, false, nil
	}
	own, err := identitiesAreOwn(ctx, strictInstantQuerier{c}, req, at, ownIdentityPods(pods, req.Namespace, req.Metrics), nodes, system.CreationTimestamp.Time)
	if err != nil || !own {
		return ViewScope{}, false, err
	}
	filters := make(map[string]string, len(req.Metrics))
	for _, m := range req.Metrics {
		filters[m.Name] = ""
	}
	return ViewScope{State: ViewScopeUnlabeled, Filters: filters, Note: viewScopeOwnIdentitiesNote, CollectedTwice: true}, true, nil
}

func ownIdentityPods(pods []*corev1.Pod, namespace string, metrics []ViewMetric) []*corev1.Pod {
	if namespace == "" {
		for _, m := range metrics {
			if m.AnchorLabel == "pod" && m.AnchorNamespace != "" {
				namespace = m.AnchorNamespace
				break
			}
		}
	}
	oldest := slices.DeleteFunc(slices.Clone(pods), func(p *corev1.Pod) bool {
		_, err := prom.PodCgroupPattern(string(p.UID))
		return err != nil
	})
	slices.SortFunc(oldest, func(a, b *corev1.Pod) int {
		return cmp.Or(a.CreationTimestamp.Compare(b.CreationTimestamp.Time), strings.Compare(string(a.UID), string(b.UID)))
	})
	var local, rest []*corev1.Pod
	for _, p := range oldest {
		if p.Namespace == namespace && len(local) < ownIdentityPodsPerSource {
			local = append(local, p)
		} else if len(rest) < ownIdentityPodsPerSource {
			rest = append(rest, p)
		}
	}
	return append(local, rest...)
}

func identitiesAreOwn(ctx context.Context, q instantQuerier, req ViewScopeRequest, at time.Time, pods []*corev1.Pod, nodes []*corev1.Node, clusterCreated time.Time) (bool, error) {
	if len(pods) == 0 || len(nodes) == 0 || len(nodes) > ownIdentityNodeLimit {
		return false, nil
	}
	uids, names := make([]string, len(pods)), make([]string, len(pods))
	uidOf := map[[2]string]string{}
	for i, p := range pods {
		uids[i], names[i] = string(p.UID), regexp.QuoteMeta(p.Name)
		uidOf[[2]string{p.Namespace, p.Name}] = string(p.UID)
	}
	cgroups, err := prom.PodCgroupPatternForUIDs(uids)
	if err != nil {
		return false, err
	}

	keys := strings.Join(partitionLabels, ",")
	window := "[" + promSeconds(req.Span) + "])))"
	identityHead := "topk(9,count by (" + keys + ") (count_over_time("
	proof, _, err := runViewProbes(ctx, q, at, []viewProbePart{
		{tag: viewScopeMetricLabel, metric: metricPodInfo, head: identityHead, tail: window, matchers: []viewMatcher{{label: "uid", op: "=~", value: strings.Join(uids, "|")}}},
		{tag: viewScopeMetricLabel, metric: metricMemoryWorkingSet, head: identityHead, tail: window, matchers: []viewMatcher{{label: "id", op: "=~", value: cgroups}}},
	})
	if err != nil {
		return false, err
	}
	own := map[string]bool{}
	for _, rows := range proof {
		for _, row := range rows {
			own[identityKey(row, partitionLabels)] = true
		}
	}
	if len(own) == 0 {
		return false, nil
	}

	parts := make([]viewProbePart, len(req.Metrics))
	for i, m := range req.Metrics {
		parts[i] = viewProbePart{tag: viewScopeMetricLabel, metric: m.Name, head: identityHead, tail: window, matchers: parseViewMatchers(m.Subject)}
	}
	seen, _, err := runViewProbes(ctx, q, at, parts)
	if err != nil {
		return false, err
	}
	placeOnly := false
	for _, rows := range seen {
		if len(rows) > ownIdentityLimit {
			return false, nil
		}
		for _, row := range rows {
			if !own[identityKey(row, partitionLabels)] {
				return false, nil
			}
			placeOnly = placeOnly || (hasClusterQualifier(row) && !slices.ContainsFunc(clusterIdentityLabels, func(key string) bool { return row[key] != "" }))
		}
	}

	// Another cluster can share an identity, above all the empty one or a bare
	// location. Its Nodes, or its own Pod under one of these Pods' names, show.
	known := map[string]bool{}
	for _, n := range nodes {
		known[n.Name] = true
	}
	onNode := []viewMatcher{{label: "node", op: "!=", value: ""}}
	nodeParts := []viewProbePart{{tag: viewScopeMetricLabel, metric: metricPodInfo, head: "topk(1025,count by (node) (", tail: "))", matchers: onNode}}
	var usage []string
	for _, m := range req.Metrics {
		if strings.HasPrefix(m.Name, "container_") {
			usage = append(usage, m.Name)
			nodeParts = append(nodeParts, viewProbePart{tag: viewScopeMetricLabel, metric: m.Name, head: "topk(1025,count by (node) (", tail: "))", matchers: onNode})
		}
	}
	reporting, _, err := runViewProbes(ctx, q, at, nodeParts)
	if err != nil {
		return false, err
	}
	// A project or location alone is routinely shared, so silence about Nodes
	// can't clear it.
	if placeOnly && len(reporting) == 0 {
		return false, nil
	}
	for _, rows := range reporting {
		for _, row := range rows {
			if !known[row["node"]] {
				return false, nil
			}
		}
	}
	sameNames := viewMatcher{label: "pod", op: "=~", value: strings.Join(names, "|")}
	namedParts := []viewProbePart{{
		tag: viewScopeMetricLabel, metric: metricPodInfo, head: "count by (namespace,pod,uid) (", tail: ")",
		matchers: []viewMatcher{sameNames, {label: "uid", op: "!=", value: ""}},
	}}
	for _, name := range usage {
		namedParts = append(namedParts, viewProbePart{
			tag: viewScopeMetricLabel, metric: name, head: "count by (namespace,pod,id) (", tail: ")",
			matchers: []viewMatcher{sameNames, {label: "id", op: "=~", value: ".*pod.*"}},
		})
	}
	named, _, err := runViewProbes(ctx, q, at, namedParts)
	if err != nil {
		return false, err
	}
	for _, rows := range named {
		for _, row := range rows {
			uid := cmp.Or(row["uid"], prom.PodUIDFromCgroupID(row["id"]))
			if want, ok := uidOf[[2]string{row["namespace"], row["pod"]}]; ok && uid != "" && uid != want {
				return false, nil
			}
		}
	}

	// A cluster that stopped reporting leaves only history. When its kube-system
	// was created tells it apart, and kube-state-metrics keeps that all along.
	otherCreation := "[" + promSeconds(req.Span) + "]) != " + strconv.FormatInt(clusterCreated.Unix(), 10) + ")"
	kubeSystem := []viewMatcher{{label: "namespace", op: "=", value: metav1.NamespaceSystem}}
	others, _, err := runViewProbes(ctx, q, at, []viewProbePart{
		{tag: viewScopeMetricLabel, metric: metricNamespaceCreated, head: "count by (namespace) (max_over_time(", tail: otherCreation, matchers: kubeSystem},
		{tag: viewScopeMetricLabel, metric: metricNamespaceCreated, head: "count by (namespace) (min_over_time(", tail: otherCreation, matchers: kubeSystem},
	})
	if err != nil {
		return false, err
	}
	return len(others[metricNamespaceCreated]) == 0, nil
}
