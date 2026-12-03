package mcp

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/internal/featureaccess"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readplan"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
)

const (
	// overviewHeadlines is how many issues the overview names. Agents told only
	// the counts could not say what the worst problem was; five, spread over
	// categories, let them name it without becoming a second issue list.
	overviewHeadlines = 5
	overviewHotspots  = 5
)

var clusterOverviewDescription = clusterOverviewDescriptionFor(featureaccess.Disabled{})

func clusterOverviewDescriptionFor(disabled featureaccess.Disabled) string {
	routing := "Routing: what's broken and why -> issues; " +
		"one workload's failure -> diagnose; events -> get_events; Helm -> list_helm_releases; live CPU and " +
		"memory -> top_resources; recent changes -> get_changes; namespaces -> list_namespaces; lists and content -> list_resources or " +
		"search; dependencies -> get_topology"
	if !disabled.Has(featureaccess.FeatureChecks) {
		routing += "; posture -> get_cluster_audit; upgrades -> get_cluster_upgrade_readiness"
	}
	return "Use first to orient on a cluster or namespace: which cluster this is (name, platform, Kubernetes version), " +
		"how big it is (nodes, workloads, pods), what this caller can and cannot see (coverage), and a summary of live issues " +
		"from the same engine as issues: counts by severity and category, the namespaces with the most critical issues, and up to 5 " +
		"headlines. It is a summary, not the list: call issues for every issue with its cause. " + routing + ". Pass namespace " +
		"to scope it; omit it for the whole cluster as far as your access reaches. A count missing, or named in a coverage gap, " +
		"was not read: never read it as zero."
}

// mcpChange is a recent change in the shape issues and get_changes return.
type mcpChange = issuesapi.RecentChange

type mcpClusterInfo struct {
	Name               string `json:"name"`                        // kubeconfig context, or "in-cluster"
	KubeconfigCluster  string `json:"kubeconfigCluster,omitempty"` // cluster entry the context points at; several contexts can share one
	Platform           string `json:"platform"`
	Version            string `json:"version"`
	CRDDiscoveryStatus string `json:"crdDiscoveryStatus,omitempty"`
}

type mcpNodeSummary = health.NodeFleetCounts

func mcpClusterInfoFromInfo(info *k8s.ClusterInfo) mcpClusterInfo {
	return mcpClusterInfo{
		Name:               info.DisplayName(),
		KubeconfigCluster:  info.KubeconfigCluster(),
		Platform:           info.Platform,
		Version:            info.KubernetesVersion,
		CRDDiscoveryStatus: info.CRDDiscoveryStatus,
	}
}

type clusterOverviewInput struct {
	Namespace string `json:"namespace,omitempty" jsonschema:"namespace to orient on; omit for the whole cluster as far as your access reaches"`
}

// clusterOverview orients an agent: which cluster this is, how big the scope
// is, what the caller can see, and where the trouble is. What is broken comes
// from the same issues engine as the issues tool, summarized; every detailed
// list belongs to another tool.
type clusterOverview struct {
	Cluster  mcpClusterInfo       `json:"cluster"`
	Coverage resourceapi.Coverage `json:"coverage"`
	Nodes    *mcpNodeSummary      `json:"nodes,omitempty"`
	Counts   map[string]int       `json:"counts"`
	Pods     *overviewPodHealth   `json:"podHealth,omitempty"`
	Issues   overviewIssueSummary `json:"issues"`
}

type overviewPodHealth struct {
	Healthy int `json:"healthy"`
	Warning int `json:"warning"`
	Error   int `json:"error"`
}

type overviewIssueSummary struct {
	Total      int                     `json:"total"`
	Critical   int                     `json:"critical"`
	Warning    int                     `json:"warning"`
	ByCategory []overviewCategoryCount `json:"byCategory,omitempty"`
	Hotspots   []overviewHotspot       `json:"hotspots,omitempty"`
	Top        []overviewHeadline      `json:"top,omitempty"`
	// UncheckedSources are issue sources that could not be read, so the
	// counts are a floor.
	UncheckedSources []issuesapi.UncheckedSource `json:"uncheckedSources,omitempty"`
	Next             string                      `json:"next,omitempty"`
}

type overviewCategoryCount struct {
	Category issuesapi.CategoryGroup `json:"category"`
	Critical int                     `json:"critical"`
	Warning  int                     `json:"warning"`
}

type overviewHotspot struct {
	Namespace string `json:"namespace"`
	Critical  int    `json:"critical"`
	Total     int    `json:"total"`
}

type overviewHeadline struct {
	Severity  string                  `json:"severity"`
	Kind      string                  `json:"kind"`
	Group     string                  `json:"group,omitempty"`
	Namespace string                  `json:"namespace,omitempty"`
	Name      string                  `json:"name"`
	Category  issuesapi.CategoryGroup `json:"category"`
	Reason    string                  `json:"reason,omitempty"`
	Summary   string                  `json:"summary,omitempty"`
}

func handleGetClusterOverview(ctx context.Context, _ *mcp.CallToolRequest, input clusterOverviewInput) (*mcp.CallToolResult, any, error) {
	conn := k8s.BoundOrCurrent(ctx)
	cache := conn.ResourceCache()
	if cache == nil {
		if !k8s.StillBound(ctx) {
			return nil, nil, errConnectionChanged()
		}
		return nil, nil, errNotConnected()
	}
	var requested []string
	if input.Namespace != "" {
		requested = []string{input.Namespace}
	}
	target, err := resolveReadTargetFrom(ctx, cache, requested)
	if err != nil {
		return nil, nil, err
	}

	o := clusterOverview{Counts: map[string]int{}}
	if info, err := k8s.GetClusterInfo(ctx); err == nil {
		o.Cluster = mcpClusterInfoFromInfo(info)
	}
	var gaps []resourceapi.Gap
	perms := cache.PermissionResult()
	if readClusterScopedKind(ctx, cache, perms, "nodes", "Node", &gaps) {
		list, _ := cache.Nodes().List(labels.Everything())
		fleet := health.CountNodeFleet(list, time.Now())
		o.Nodes = &fleet
	}
	if target.namespaces == nil && readClusterScopedKind(ctx, cache, perms, "namespaces", "Namespace", &gaps) {
		items, _ := cache.Namespaces().List(labels.Everything())
		o.Counts["namespaces"] = len(items)
	}
	countOverviewWorkloads(ctx, cache, perms, target, &o, &gaps)
	o.Coverage = overviewCoverage(target, gaps)

	// The issues come from the same scope the issues tool reads for this
	// caller: their access and the pin, not one kind's collection.
	if target.namespaces != nil && len(target.namespaces) == 0 {
		return toJSONResult(o)
	}
	summary, err := overviewIssues(ctx, conn, target.namespaces, input.Namespace)
	if err != nil {
		return nil, nil, err
	}
	o.Issues = summary
	if !resourceReadCacheIsCurrent(conn, cache) || !k8s.StillBound(ctx) {
		return nil, nil, errConnectionChanged()
	}
	return toJSONResult(o)
}

// overviewCoverage is the scope the overview answers for and every gap in it.
// It names no read set: each kind is read where Radar has it, and the gaps
// say where a kind was not.
func overviewCoverage(target readTarget, gaps []resourceapi.Gap) resourceapi.Coverage {
	if gaps == nil {
		gaps = []resourceapi.Gap{}
	}
	cov := resourceapi.Coverage{Status: resourceapi.CoverageComplete, Scope: listScope(target, false), NarrowedBy: target.narrowedBy, Gaps: gaps}
	if len(gaps) > 0 {
		cov.Status = resourceapi.CoveragePartial
	}
	return cov
}

// readClusterScopedKind reports whether the caller may list a core
// cluster-scoped kind and Radar has read it, adding a gap naming the kind when
// not.
func readClusterScopedKind(ctx context.Context, cache *k8s.ResourceCache, perms *k8s.PermissionCheckResult, resource, kind string, gaps *[]resourceapi.Gap) bool {
	allowed, checked := canReadClusterScopedKindDecision(ctx, resource, "", "list")
	switch {
	case !checked:
		*gaps = append(*gaps, kindGap(readreason.UserPermissionCheckFailed, kind, "", nil))
		return false
	case !allowed:
		*gaps = append(*gaps, kindGap(readreason.UserForbidden, kind, "", nil))
		return false
	}
	inventory := readplan.ForInventory(readplan.Typed(cache, perms, resource, nil, true), nil, false, true)
	for _, part := range inventory.Gaps {
		*gaps = append(*gaps, kindGap(part.Verdict.Code, kind, "", nil))
	}
	return inventory.CanReadTarget
}

// kindGap is a gap in one kind's read: the whole kind for a cluster-scoped
// kind (no namespaces), otherwise the namespaces named.
func kindGap(code readreason.Code, kind, group string, namespaces *resourceapi.NameSet) resourceapi.Gap {
	return resourceapi.Gap{Code: code, Kinds: resourceapi.Kinds([]resourceapi.KindRef{{Kind: kind, Group: group}}, resourceapi.MCPSetLimit), Namespaces: namespaces}
}

// overviewKinds are the namespaced kinds the overview counts besides Pods.
var overviewKinds = []struct{ resource, kind, group string }{
	{"deployments", "Deployment", "apps"},
	{"statefulsets", "StatefulSet", "apps"},
	{"daemonsets", "DaemonSet", "apps"},
	{"jobs", "Job", "batch"},
	{"cronjobs", "CronJob", "batch"},
	{"services", "Service", ""},
	{"ingresses", "Ingress", "networking.k8s.io"},
}

// overviewCounters lists a kind in every namespace or in one, for counting.
func overviewCounters(cache *k8s.ResourceCache, resource string) (all func() int, in func(string) int) {
	everything := labels.Everything()
	switch resource {
	case "deployments":
		if l := cache.Deployments(); l != nil {
			return func() int { items, _ := l.List(everything); return len(items) },
				func(ns string) int { items, _ := l.Deployments(ns).List(everything); return len(items) }
		}
	case "statefulsets":
		if l := cache.StatefulSets(); l != nil {
			return func() int { items, _ := l.List(everything); return len(items) },
				func(ns string) int { items, _ := l.StatefulSets(ns).List(everything); return len(items) }
		}
	case "daemonsets":
		if l := cache.DaemonSets(); l != nil {
			return func() int { items, _ := l.List(everything); return len(items) },
				func(ns string) int { items, _ := l.DaemonSets(ns).List(everything); return len(items) }
		}
	case "jobs":
		if l := cache.Jobs(); l != nil {
			return func() int { items, _ := l.List(everything); return len(items) },
				func(ns string) int { items, _ := l.Jobs(ns).List(everything); return len(items) }
		}
	case "cronjobs":
		if l := cache.CronJobs(); l != nil {
			return func() int { items, _ := l.List(everything); return len(items) },
				func(ns string) int { items, _ := l.CronJobs(ns).List(everything); return len(items) }
		}
	case "services":
		if l := cache.Services(); l != nil {
			return func() int { items, _ := l.List(everything); return len(items) },
				func(ns string) int { items, _ := l.Services(ns).List(everything); return len(items) }
		}
	case "ingresses":
		if l := cache.Ingresses(); l != nil {
			return func() int { items, _ := l.List(everything); return len(items) },
				func(ns string) int { items, _ := l.Ingresses(ns).List(everything); return len(items) }
		}
	}
	return nil, nil
}

// countOverviewWorkloads counts each kind where Radar has read it for the
// target and adds a gap where it hasn't, so an unread namespace is never
// counted as empty: a kind Radar doesn't collect somewhere in scope gets a
// not-collected gap and its count is a lower bound; a kind with nothing
// readable has no count.
func countOverviewWorkloads(ctx context.Context, cache *k8s.ResourceCache, perms *k8s.PermissionCheckResult, target readTarget, o *clusterOverview, gaps *[]resourceapi.Gap) {
	inventory := func(resource string) readplan.Inventory {
		return readplan.ForInventory(readplan.Typed(cache, perms, resource, target.namespaces, false), target.namespaces, target.explicit, false)
	}
	addGaps := func(kind, group string, inv readplan.Inventory) {
		for _, part := range inv.Gaps {
			var names *resourceapi.NameSet
			switch part.Extent {
			case readplan.NamespaceSet:
				names = visibleNames(ctx, part.Namespaces)
			case readplan.UnknownNamespaces:
				names = resourceapi.UnknownNames()
			default:
				names = resourceapi.AllNames()
			}
			*gaps = append(*gaps, kindGap(part.Verdict.Code, kind, group, names))
		}
		// An implicit target leaves the namespaces Radar doesn't collect out
		// of the plan's gaps; for a count they are still unread.
		if inv.Collection != nil {
			names := resourceapi.UnknownNames()
			if len(inv.Collection.Outside) > 0 {
				names = visibleNames(ctx, inv.Collection.Outside)
			}
			*gaps = append(*gaps, kindGap(readreason.RadarNamespaceNotCollected, kind, group, names))
		}
	}

	pods := inventory("pods")
	addGaps("Pod", "", pods)
	if l := cache.Pods(); l != nil && pods.CanReadTarget {
		everything := labels.Everything()
		var list []*corev1.Pod
		if pods.All {
			list, _ = l.List(everything)
		} else {
			for _, ns := range pods.Namespaces {
				items, _ := l.Pods(ns).List(everything)
				list = append(list, items...)
			}
		}
		var ph overviewPodHealth
		now := time.Now()
		for _, pod := range list {
			switch health.Pod(pod, now).Level {
			case health.LevelUnhealthy:
				ph.Error++
			case health.LevelDegraded, health.LevelUnknown:
				ph.Warning++
			default:
				ph.Healthy++
			}
		}
		o.Counts["pods"] = len(list)
		o.Pods = &ph
	}

	for _, k := range overviewKinds {
		inv := inventory(k.resource)
		addGaps(k.kind, k.group, inv)
		all, in := overviewCounters(cache, k.resource)
		if all == nil || !inv.CanReadTarget {
			continue
		}
		if inv.All {
			o.Counts[k.resource] = all()
			continue
		}
		n := 0
		for _, ns := range inv.Namespaces {
			n += in(ns)
		}
		o.Counts[k.resource] = n
	}
}

// visibleNames names the namespaces of a gap the caller may see; a gap whose
// namespaces are all hidden from them still counts, with an unknown extent.
func visibleNames(ctx context.Context, namespaces []string) *resourceapi.NameSet {
	if visible := callerVisibleNamespaces(ctx, namespaces); len(visible) > 0 {
		return resourceapi.Names(visible, resourceapi.MCPSetLimit)
	}
	return resourceapi.UnknownNames()
}

// overviewIssues summarizes what the issues tool would return for the same
// scope and caller: the same engine, filters and Helm merge.
func overviewIssues(ctx context.Context, conn *k8s.Connection, namespaces []string, namespace string) (overviewIssueSummary, error) {
	provider := issues.NewCacheProviderFor(conn)
	if provider == nil {
		// The cache was there when the call started: the connection changed.
		return overviewIssueSummary{}, errConnectionChanged()
	}
	filters := issues.Filters{
		Limit:      issues.NoLimit,
		Namespaces: namespaces,
		Grouped:    true,
		CanReadClusterScoped: func(kind, group string) bool {
			return canReadClusterScopedKind(ctx, kind, group, "list")
		},
		CanReadRelated:  issueRelatedResourceAccess(ctx),
		CanReadSubject:  issueSubjectAccess(ctx),
		CanReadEvidence: issueEvidenceAccess(ctx),
	}
	out, stats := issues.ComposeWithStats(provider, filters)
	helmIssues, helmUnchecked, helmIncomplete := nativeHelmIssuesForContext(ctx, namespace, filters)
	out, stats = issues.MergeExternalIssues(out, stats, filters, helmIssues)
	resp := issues.NewListResponse(out, stats)
	if helmIncomplete {
		resp.UncheckedSources = append(resp.UncheckedSources, helmUnchecked)
	}
	return summarizeIssues(resp.Issues, resp.UncheckedSources, namespace), nil
}

// summarizeIssues counts issues by severity and category and names a few. The
// headlines cover different categories before repeating one: cluster-wide, the
// engine's first five can all be one category (five unschedulable workloads),
// which hides the rest. Within a category, criticals lead, and among them an
// issue others are attributed to.
func summarizeIssues(list []issuesapi.Issue, unchecked []issuesapi.UncheckedSource, namespace string) overviewIssueSummary {
	s := overviewIssueSummary{Total: len(list), UncheckedSources: unchecked}
	if len(list) == 0 {
		return s
	}
	cats := map[issuesapi.CategoryGroup]*overviewCategoryCount{}
	hot := map[string]*overviewHotspot{}
	for _, is := range list {
		critical := is.Severity == issuesapi.SeverityCritical
		if critical {
			s.Critical++
		} else {
			s.Warning++
		}
		c := cats[is.CategoryGroup]
		if c == nil {
			c = &overviewCategoryCount{Category: is.CategoryGroup}
			cats[is.CategoryGroup] = c
		}
		if critical {
			c.Critical++
		} else {
			c.Warning++
		}
		if namespace == "" && is.Namespace != "" {
			h := hot[is.Namespace]
			if h == nil {
				h = &overviewHotspot{Namespace: is.Namespace}
				hot[is.Namespace] = h
			}
			h.Total++
			if critical {
				h.Critical++
			}
		}
	}
	for _, c := range cats {
		s.ByCategory = append(s.ByCategory, *c)
	}
	slices.SortFunc(s.ByCategory, func(a, b overviewCategoryCount) int {
		return cmp.Or(cmp.Compare(b.Critical, a.Critical), cmp.Compare(b.Warning, a.Warning), cmp.Compare(a.Category, b.Category))
	})
	for _, h := range hot {
		s.Hotspots = append(s.Hotspots, *h)
	}
	slices.SortFunc(s.Hotspots, func(a, b overviewHotspot) int {
		return cmp.Or(cmp.Compare(b.Critical, a.Critical), cmp.Compare(b.Total, a.Total), cmp.Compare(a.Namespace, b.Namespace))
	})
	if len(s.Hotspots) > overviewHotspots {
		s.Hotspots = s.Hotspots[:overviewHotspots]
	}
	for _, i := range overviewHeadlineIndexes(list, s.ByCategory) {
		s.Top = append(s.Top, headlineFor(list[i]))
	}
	scope := ""
	if namespace != "" {
		scope = " with namespace " + namespace
	}
	s.Next = "Call issues" + scope + " for every issue with its cause, timing and recent changes."
	return s
}

// overviewHeadlineIndexes picks up to overviewHeadlines issues, one category at
// a time in byCategory's order, then orders them criticals first, issues others
// are attributed to before those attributed, then in the engine's order.
func overviewHeadlineIndexes(list []issuesapi.Issue, order []overviewCategoryCount) []int {
	queues := map[issuesapi.CategoryGroup][]int{}
	for i, is := range list {
		queues[is.CategoryGroup] = append(queues[is.CategoryGroup], i)
	}
	for g, q := range queues {
		slices.SortStableFunc(q, func(a, b int) int {
			return cmp.Or(
				cmp.Compare(severityRank(list[a]), severityRank(list[b])),
				cmp.Compare(rootRank(list[a]), rootRank(list[b])),
			)
		})
		queues[g] = q
	}
	var picked []int
	for len(picked) < overviewHeadlines {
		progress := false
		for _, c := range order {
			q := queues[c.Category]
			if len(q) == 0 || len(picked) == overviewHeadlines {
				continue
			}
			picked = append(picked, q[0])
			queues[c.Category] = q[1:]
			progress = true
		}
		if !progress {
			break
		}
	}
	slices.SortFunc(picked, func(a, b int) int {
		return cmp.Or(
			cmp.Compare(severityRank(list[a]), severityRank(list[b])),
			cmp.Compare(rootRank(list[a]), rootRank(list[b])),
			cmp.Compare(a, b),
		)
	})
	return picked
}

func rootRank(is issuesapi.Issue) int {
	if is.IncidentParent != nil {
		return 1
	}
	return 0
}

func severityRank(is issuesapi.Issue) int {
	if is.Severity == issuesapi.SeverityCritical {
		return 0
	}
	return 1
}

func headlineFor(is issuesapi.Issue) overviewHeadline {
	h := overviewHeadline{
		Severity:  string(is.Severity),
		Kind:      is.Kind,
		Group:     is.Group,
		Namespace: is.Namespace,
		Name:      is.Name,
		Category:  is.CategoryGroup,
		Reason:    is.Reason,
		Summary:   truncateWithEllipsis(is.Message, 160),
	}
	return h
}
