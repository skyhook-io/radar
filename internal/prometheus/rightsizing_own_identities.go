package prometheus

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/prom"
	"golang.org/x/sync/errgroup"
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
	// Rows, not Pods: a Pod scraped twice takes two.
	ownIdentitySubjectLimit = 6000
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
	filters, err := ownIdentityFilters(ctx, strictInstantQuerier{c}, req, at, pods, nodes, system.CreationTimestamp.Time)
	if err != nil || filters == nil {
		return ViewScope{}, false, err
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

// ownIdentityFilters returns each metric's matchers when the store holds only
// this cluster, else nil.
func ownIdentityFilters(ctx context.Context, q instantQuerier, req ViewScopeRequest, at time.Time, pods []*corev1.Pod, nodes []*corev1.Node, clusterCreated time.Time) (map[string]string, error) {
	if len(pods) == 0 || len(nodes) == 0 || len(nodes) > ownIdentityNodeLimit {
		return nil, nil
	}
	uidOf := map[[2]string]string{}
	static := map[[2]string]bool{}
	for _, p := range pods {
		name := [2]string{p.Namespace, p.Name}
		uidOf[name] = string(p.UID)
		// The kubelet names a static Pod's cgroup after this hash, not a UID.
		static[name] = p.Annotations["kubernetes.io/config.hash"] != ""
	}
	var uids, names []string
	for _, p := range ownIdentityPods(pods, req.Namespace, req.Metrics) {
		uids, names = append(uids, string(p.UID)), append(names, regexp.QuoteMeta(p.Name))
	}
	if len(uids) == 0 {
		return nil, nil
	}
	cgroups, err := prom.PodCgroupPatternForUIDs(uids)
	if err != nil {
		return nil, err
	}

	usage := slices.DeleteFunc(slices.Clone(req.Metrics), func(m ViewMetric) bool { return !strings.HasPrefix(m.Name, "container_") })
	part := func(metric, head, tail string, matchers ...viewMatcher) viewProbePart {
		return viewProbePart{tag: viewScopeMetricLabel, metric: metric, head: head, tail: tail, matchers: matchers}
	}
	const byNode = "topk(1025,count by (node) ("
	byIdentity := "topk(9,count by (" + strings.Join(partitionLabels, ",") + ") (count_over_time("
	window := "[" + promSeconds(req.Span) + "])))"
	onNode := viewMatcher{label: "node", op: "!=", value: ""}
	sameNames := viewMatcher{label: "pod", op: "=~", value: strings.Join(names, "|")}
	kubeSystem := viewMatcher{label: "namespace", op: "=", value: metav1.NamespaceSystem}
	otherCreation := "[" + promSeconds(req.Span) + "]) != " + strconv.FormatInt(clusterCreated.Unix(), 10) + ")"

	proof := []viewProbePart{
		part(metricPodInfo, byIdentity, window, viewMatcher{label: "uid", op: "=~", value: strings.Join(uids, "|")}),
		part(metricMemoryWorkingSet, byIdentity, window, viewMatcher{label: "id", op: "=~", value: cgroups}),
	}
	var seen, unnamed []viewProbePart
	reporting := []viewProbePart{part(metricPodInfo, byNode, "))", onNode)}
	named := []viewProbePart{part(metricPodInfo, "count by (namespace,pod,uid) (", ")", sameNames, viewMatcher{label: "uid", op: "!=", value: ""})}
	for _, m := range req.Metrics {
		seen = append(seen, part(m.Name, byIdentity, window, parseViewMatchers(m.Subject)...))
	}
	for _, m := range usage {
		reporting = append(reporting, part(m.Name, byNode, "))", onNode))
		unnamed = append(unnamed, part(m.Name, "count by (namespace) (", ")", append(parseViewMatchers(m.Subject),
			viewMatcher{label: "container", op: "!=", value: ""}, viewMatcher{label: "node", op: "=", value: ""}, viewMatcher{label: "id", op: "=", value: ""})...))
		// Every Pod these metrics would size, not a sample: usage is joined to
		// workloads by Pod name, so one foreign namesake is enough to mislead.
		named = append(named, part(m.Name, fmt.Sprintf("topk(%d,count by (namespace,pod,uid,node,%s) (label_replace(", ownIdentitySubjectLimit+1, strings.Join(podInventorySourceLabels, ",")),
			`,"uid","$1","id",".*pod([a-f0-9]{8}[-_][a-f0-9]{4}[-_][a-f0-9]{4}[-_][a-f0-9]{4}[-_][a-f0-9]{12}).*")))`,
			append(parseViewMatchers(m.Subject), viewMatcher{label: "container", op: "!=", value: ""})...))
	}
	others := []viewProbePart{
		part(metricNamespaceCreated, "count by (namespace) (max_over_time(", otherCreation, kubeSystem),
		part(metricNamespaceCreated, "count by (namespace) (min_over_time(", otherCreation, kubeSystem),
	}

	// One after another, these would outlast the check's budget on a slow store.
	checks := [][]viewProbePart{proof, seen, reporting, unnamed, named, others}
	answers := make([]map[string][]map[string]string, len(checks))
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(3)
	for i, parts := range checks {
		group.Go(func() (err error) {
			answers[i], _, err = runViewProbes(groupCtx, q, at, parts)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}

	own := map[string]bool{}
	for _, rows := range answers[0] {
		for _, row := range rows {
			own[identityKey(row, partitionLabels)] = true
		}
	}
	placeOnly := false
	for _, rows := range answers[1] {
		if len(rows) > ownIdentityLimit {
			return nil, nil
		}
		for _, row := range rows {
			if !own[identityKey(row, partitionLabels)] {
				return nil, nil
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
	for _, rows := range answers[2] {
		for _, row := range rows {
			if !known[row["node"]] {
				return nil, nil
			}
		}
	}
	// A project or location alone is routinely shared, so silence about Nodes
	// can't clear it.
	if placeOnly && len(answers[2]) == 0 {
		return nil, nil
	}
	// A series that names neither its Node nor its Pod's UID can't be checked,
	// and another source's Nodes say nothing about it.
	if len(answers[3]) > 0 {
		return nil, nil
	}
	// A Pod this cluster doesn't have may have just been replaced, or be another
	// cluster's. It counts as replaced only when its Node is known or its scrape
	// target also reports a Pod this cluster has. Clusters can reuse Node names,
	// so a Node read from several sources must show such a Pod on this one too.
	type nodeSource struct{ node, source string }
	ownSources, unknownSources := map[string]bool{}, map[string]bool{}
	ownNodes, onOwnNode, unknownOnNode := map[string]bool{}, map[nodeSource]bool{}, map[nodeSource]bool{}
	for _, rows := range answers[4] {
		if len(rows) > ownIdentitySubjectLimit {
			return nil, nil
		}
		for _, row := range rows {
			name, uid := [2]string{row["namespace"], row["pod"]}, strings.ReplaceAll(row["uid"], "_", "-")
			want, exists := uidOf[name]
			source := identityKey(row, podInventorySourceLabels)
			switch {
			case exists && uid == want:
				ownSources[source] = true
				if node := row["node"]; node != "" {
					ownNodes[node], onOwnNode[nodeSource{node, source}] = true, true
				}
			case exists && uid != "":
				return nil, nil
			case row["node"] != "":
				unknownOnNode[nodeSource{row["node"], source}] = true
			case static[name] || row[viewScopeMetricLabel] == metricPodInfo:
			case row["instance"] == "":
				return nil, nil
			default:
				unknownSources[source] = true
			}
		}
	}
	for at := range unknownOnNode {
		if ownNodes[at.node] && !onOwnNode[at] {
			return nil, nil
		}
	}
	for source := range unknownSources {
		if !ownSources[source] {
			return nil, nil
		}
	}
	// A cluster that stopped reporting leaves only history. When its kube-system
	// was created tells it apart, and kube-state-metrics keeps that all along.
	if len(answers[5]) > 0 {
		return nil, nil
	}
	return pinIdentities(req.Metrics, answers[1]), nil
}

// pinIdentities limits each metric to the label values just checked, absent
// ones included: a cluster whose store was down during the check can come back
// while the decision is cached.
func pinIdentities(metrics []ViewMetric, seen map[string][]map[string]string) map[string]string {
	var all []map[string]string
	for _, m := range metrics {
		all = append(all, seen[m.Name]...)
	}
	filters := make(map[string]string, len(metrics))
	for _, m := range metrics {
		rows := seen[m.Name]
		if len(rows) == 0 {
			rows = all
		}
		filters[m.Name] = pinIdentity(rows, partitionLabels)
	}
	return filters
}

// Each label is matched on its own, so with several identities a new
// combination of checked values still passes.
func pinIdentity(identities []map[string]string, keys []string) string {
	keys = slices.Sorted(slices.Values(keys))
	matchers := make([]string, len(keys))
	for i, key := range keys {
		var values []string
		for _, identity := range identities {
			values = append(values, identity[key])
		}
		slices.Sort(values)
		values = slices.Compact(values)
		if len(values) <= 1 {
			matchers[i] = key + "=" + strconv.Quote(strings.Join(values, ""))
			continue
		}
		for j, value := range values {
			values[j] = regexp.QuoteMeta(value)
		}
		matchers[i] = key + "=~" + strconv.Quote(strings.Join(values, "|"))
	}
	return strings.Join(matchers, ",")
}
