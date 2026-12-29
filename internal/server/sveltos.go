package server

import (
	"context"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/sveltos"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
)

func (s *Server) sveltosResults(r *http.Request, page *unstructured.Unstructured) *sveltos.Results {
	data := s.readSveltos(r, []*unstructured.Unstructured{page}, true)
	return data.Results(page)
}

func (data SveltosRead) ResultsForTarget(page *unstructured.Unstructured, target resourceid.Ref) *sveltos.Results {
	if data.targeting != nil {
		targeting := *data.targeting
		targeting.Requested = target
		data.targeting = &targeting
	}
	return data.Results(page)
}

func (data SveltosRead) Summaries() []*unstructured.Unstructured { return data.summaries }

func (data SveltosRead) Results(page *unstructured.Unstructured) *sveltos.Results {
	results := data.targeting.ResultsFor(page, data.summaries, data.loaded, data.profiles, data.clusters)
	if data.reports != nil {
		results.PartialSummaries = data.partialSummaries
		results.AddPlans(page, data.summaries, data.reports, data.clusters)
	}
	return results
}

func (data SveltosRead) Rollups(pages []*unstructured.Unstructured) map[types.UID]sveltos.DeliveryRollup {
	if sveltos.IsManagedCluster(pages[0]) {
		return sveltos.ClusterRollups(pages, data.summaries, data.loaded, data.profiles, data.read)
	}
	return sveltos.ProfileRollups(pages, data.summaries, data.loaded, data.clusters)
}

type SveltosRead struct {
	partialSummaries bool
	reports          sveltos.ReportReader
	read             sveltos.ReadCoverage
	targeting        *sveltos.Targeting
	summaries        []*unstructured.Unstructured
	loaded           map[string]bool
	profiles         map[types.UID]*unstructured.Unstructured
	clusters         map[resourceid.Ref]*unstructured.Unstructured
}

func (s *Server) readSveltos(r *http.Request, pages []*unstructured.Unstructured, detail bool) SveltosRead {
	conn := k8s.BoundOrCurrent(r.Context())
	base := readCache(conn)
	scope, code := s.requestNamespaceSelection(r, base, nil)
	return ReadSveltos(r.Context(), conn, base, pages, scope, code, detail, func(verb, resource, group, ns string) bool {
		return s.canRead(r, group, resource, ns, verb)
	})
}

func SveltosClusterPage(conn *k8s.Connection, page *unstructured.Unstructured) bool {
	if !sveltos.IsManagedCluster(page) {
		return false
	}
	if page.GetKind() == "SveltosCluster" {
		return true
	}
	_, served := conn.ServedGVR(sveltos.ClusterGroup, "sveltosclusters")
	return served
}

// ReadSveltos uses the caller's resource GET namespace ceiling, independent of list filters.
func ReadSveltos(ctx context.Context, conn *k8s.Connection, base *k8s.ResourceCache, pages []*unstructured.Unstructured, scope readscope.Selection, code readreason.Code, detail bool, can func(verb, resource, group, ns string) bool) SveltosRead {
	profiles := map[types.UID]*unstructured.Unstructured{}
	clusters := map[resourceid.Ref]*unstructured.Unstructured{}
	loaded := map[string]bool{}

	data := SveltosRead{read: sveltos.ReadCoverage{}, loaded: loaded, profiles: profiles, clusters: clusters}
	if scope.Namespaces == nil || code == readreason.UserPermissionCheckFailed ||
		slices.Equal(scope.NarrowedBy, []resourceapi.Narrowing{resourceapi.NarrowedByNamespacePin}) {
		loaded[""] = false
	}
	spec, _ := pages[0].Object["spec"].(map[string]any)
	dry := detail && spec["syncMode"] == "DryRun" && (pages[0].GetKind() == "Profile" || pages[0].GetKind() == "ClusterProfile")
	if code != "" {
		data.partialSummaries = true
		if dry {
			data.reports = func(string) ([]*unstructured.Unstructured, string) { return nil, "Unreadable" }
		}
		return data
	}
	namespaces := scope.Namespaces
	reverse := sveltos.IsManagedCluster(pages[0])
	if pages[0].GetKind() != "ClusterProfile" {
		wanted := sets.New[string]()
		for _, page := range pages {
			wanted.Insert(page.GetNamespace())
		}
		namespaces = readscope.SelectNamespaces(namespaces, wanted.UnsortedList())
	}
	for _, ns := range namespaces {
		loaded[ns] = false
	}
	list := func(resource, group string, namespaces []string) []*unstructured.Unstructured {
		var coverage sveltos.ReadCoverage
		if detail || reverse {
			coverage = data.read
		}
		return listSveltos(conn, base, resource, group, namespaces, resource != "clusterprofiles" && resource != "clustersets", coverage, loaded)
	}
	if detail {
		data.targeting = &sveltos.Targeting{Read: data.read, Sets: map[resourceid.Ref]*unstructured.Unstructured{}}
	}
	summaries := list("clustersummaries", sveltos.ConfigGroup, namespaces)
	if detail || reverse {
		var groups []*unstructured.Unstructured
		owners := list("profiles", sveltos.ConfigGroup, namespaces)
		if detail && (reverse || pages[0].GetKind() == "Profile") {
			groups = list("sets", sveltos.ClusterGroup, namespaces)
		}
		if can("list", "clusterprofiles", sveltos.ConfigGroup, "") {
			owners = append(owners, list("clusterprofiles", sveltos.ConfigGroup, nil)...)
		}
		if detail && (reverse || pages[0].GetKind() == "ClusterProfile") && can("list", "clustersets", sveltos.ClusterGroup, "") {
			groups = append(groups, list("clustersets", sveltos.ClusterGroup, nil)...)
		}
		for _, p := range owners {
			profiles[p.GetUID()] = p
		}
		for _, set := range groups {
			data.targeting.Sets[resourceid.NewRef(sveltos.ClusterGroup, set.GetKind(), set.GetNamespace(), set.GetName())] = set
		}
	}
	if !reverse {
		items := list("sveltosclusters", sveltos.ClusterGroup, namespaces)
		items = append(items, list("clusters", "cluster.x-k8s.io", namespaces)...)
		for _, c := range items {
			clusters[resourceid.NewRef(resourceid.GroupFromAPIVersion(c.GetAPIVersion()), c.GetKind(), c.GetNamespace(), c.GetName())] = c
		}
	}
	if dry {
		if pages[0].GetKind() == "ClusterProfile" {
			data.partialSummaries = namespaces != nil || !loaded[""]
		} else {
			data.partialSummaries = !loaded[pages[0].GetNamespace()]
		}

		visible := sets.New(namespaces...)
		var syncDeadline time.Time
		data.reports = func(ns string) ([]*unstructured.Unstructured, string) {
			if ns == "" || namespaces != nil && !visible.Has(ns) {
				return nil, "Unreadable"
			}
			if !can("get", "clusterreports", sveltos.ConfigGroup, ns) {
				return nil, "Unreadable"
			}
			if cache, gvr, err := dynamicReadHandles(conn, base, "clusterreports", sveltos.ConfigGroup); err == nil && cache.DynamicResourceCache != nil && !cache.IsNamespaceSynced(gvr, ns) {
				if syncDeadline.IsZero() {
					syncDeadline = time.Now().Add(dynamicSyncWait)
				}
				syncCtx, cancel := context.WithDeadline(ctx, syncDeadline)
				if cache.EnsureWatchingContext(syncCtx, gvr, ns) == nil {
					cache.WaitForSyncContext(syncCtx, gvr, ns)
				}
				cancel()
			}
			items := list("clusterreports", sveltos.ConfigGroup, []string{ns})
			if !data.read["clusterreports"][ns] {
				return nil, "Unavailable"
			}
			return items, ""
		}
	}
	data.summaries = summaries
	return data
}

func listSveltos(conn *k8s.Connection, base *k8s.ResourceCache, resource, group string, namespaces []string, namespaced bool, coverage sveltos.ReadCoverage, loaded map[string]bool) (rows []*unstructured.Unstructured) {
	cache, gvr, err := dynamicReadHandles(conn, base, resource, group)
	if err != nil || cache.DynamicResourceCache == nil {
		return nil
	}
	if coverage != nil {
		coverage[resource] = map[string]bool{}
	}
	if namespaces == nil {
		namespaces = []string{""}
		if namespaced && !cache.IsClusterWideSynced(gvr) {
			namespaces = cache.Observation(gvr).Namespaces
		}
	}
	for _, ns := range namespaces {
		if !cache.IsNamespaceSynced(gvr, ns) {
			continue
		}
		items, synced, err := readCachedDynamicList(cache, gvr, ns, func(bool) ([]*unstructured.Unstructured, error) {
			if ns == "" {
				return cache.ListWatchedReadOnly(gvr)
			}
			items, _, err := cache.ListWatchedNamespaceReadOnly(gvr, ns, math.MaxInt)
			return items, err
		})
		if loaded != nil && resource == "clustersummaries" {
			loaded[ns] = synced && err == nil
		}
		if synced && err == nil {
			if coverage != nil {
				coverage[resource][ns] = true
			}
			rows = append(rows, items...)
		}
	}
	return rows
}

type sveltosInventory struct {
	ctx        context.Context
	conn       *k8s.Connection
	base       *k8s.ResourceCache
	namespaces []string
	incomplete bool
	canList    func(resource, group string) bool
	coverage   sveltos.ReadCoverage
	failed     bool
}

func (s *Server) sveltosInventory(r *http.Request, page *unstructured.Unstructured) *sveltosInventory {
	conn := k8s.BoundOrCurrent(r.Context())
	base := readCache(conn)
	scope, code := s.requestNamespaceSelection(r, base, nil)
	ns := scope.Namespaces
	partial := ns != nil || len(scope.NarrowedBy) > 0 || code != ""
	if page.GetNamespace() != "" {
		ns = readscope.SelectNamespaces(ns, []string{page.GetNamespace()})
		if ns == nil {
			ns = []string{}
		}
		partial = len(ns) == 0 || code != ""
	}
	return &sveltosInventory{
		ctx: r.Context(), conn: conn, base: base, namespaces: ns,
		incomplete: partial, failed: code != "", coverage: sveltos.ReadCoverage{},
		canList: func(resource, group string) bool {
			return s.canRead(r, group, resource, "", "list")
		},
	}
}

func (i *sveltosInventory) list(resource, group string, namespaced bool) []*unstructured.Unstructured {
	if i.failed {
		i.incomplete = true
		return nil
	}
	discovery := i.conn.Discovery()
	if discovery == nil || discovery.ResourceDiscovery == nil {
		i.incomplete = true
		return nil
	}
	gvr, served := discovery.GetGVRWithGroup(resource, group)
	if !served {
		i.incomplete = i.incomplete || discovery.LastRefreshFailed() || discovery.GroupHadPartialDiscovery(group)
		return nil
	}
	var scope []string
	if namespaced {
		scope = i.namespaces
	} else if !i.canList(resource, group) {
		i.incomplete = true
		return nil
	}
	if scope != nil && len(scope) == 0 {
		i.incomplete = true
		return nil
	}
	// Discovery defers high-cardinality reports until a dependent page needs them.
	if sveltos.IsClassifierReport(group, resource) {
		cache, _, err := dynamicReadHandles(i.conn, i.base, resource, group)
		if err != nil || cache.DynamicResourceCache == nil {
			i.incomplete = true
			return nil
		}
		switch cache.Observation(gvr).State {
		case k8score.DynamicObservationDeferred, k8score.DynamicObservationUnwatched:
			ctx, cancel := context.WithTimeout(i.ctx, time.Second)
			defer cancel()
			if err := cache.EnsureWatchingContext(ctx, gvr, ""); err != nil || !cache.WaitForSyncContext(ctx, gvr, "") {
				i.incomplete = true
			}
		}
	}
	rows := listSveltos(i.conn, i.base, resource, group, scope, namespaced, i.coverage, nil)
	read := i.coverage[resource]
	if len(read) == 0 || scope == nil && !read[""] || scope != nil && len(read) != len(scope) {
		i.incomplete = true
	}
	return rows
}

func (i *sveltosInventory) clusters() map[resourceid.Ref]*unstructured.Unstructured {
	rows := i.list("sveltosclusters", sveltos.ClusterGroup, true)
	return sveltos.IndexObjects(append(rows, i.list("clusters", "cluster.x-k8s.io", true)...))
}

func (i *sveltosInventory) classification(page *unstructured.Unstructured) *sveltos.Classification {
	var reports, owners []*unstructured.Unstructured
	var clusters map[resourceid.Ref]*unstructured.Unstructured
	kinds := []string{"Classifier", "ManagementClusterClassifier"}
	for _, kind := range kinds {
		if sveltos.IsManagedCluster(page) || page.GetKind() == kind {
			reports = append(reports, i.list(strings.ToLower(kind)+"reports", sveltos.ClusterGroup, true)...)
		}
	}
	reportsPartial := i.incomplete
	i.incomplete = false
	if sveltos.IsClassifier(page.GetKind()) {
		clusters = i.clusters()
	}
	clustersPartial := i.incomplete
	i.incomplete = false
	for _, kind := range kinds {
		owners = append(owners, i.list(strings.ToLower(kind)+"s", sveltos.ClusterGroup, false)...)
	}
	result := sveltos.Classify(page, reports, sveltos.IndexObjects(owners), clusters, reportsPartial)
	result.OwnersIncomplete = result.OwnersIncomplete || i.incomplete
	result.ClustersIncomplete = result.ClustersIncomplete || clustersPartial
	return result
}

func (i *sveltosInventory) selection(page *unstructured.Unstructured) *sveltos.Selection {
	clusters := i.clusters()
	partial := i.incomplete
	i.incomplete = false
	var profiles []*unstructured.Unstructured
	if page.GetKind() == "Set" {
		profiles = i.list("profiles", sveltos.ConfigGroup, true)
	} else {
		profiles = i.list("clusterprofiles", sveltos.ConfigGroup, false)
	}
	return sveltos.ExplainSelection(page, clusters, profiles, i.coverage, partial, i.incomplete)
}

func (s *Server) classifierCounts(r *http.Request, pages []*unstructured.Unstructured) map[types.UID]*sveltos.ClassifierCounts {
	inventory := s.sveltosInventory(r, pages[0])
	clusters := inventory.clusters()
	reports := inventory.list(strings.ToLower(pages[0].GetKind())+"reports", sveltos.ClusterGroup, true)
	counts := sveltos.CountClassifications(pages, reports, clusters, inventory.incomplete)
	out := make(map[types.UID]*sveltos.ClassifierCounts, len(pages))
	for _, page := range pages {
		out[page.GetUID()] = counts[page.GetName()]
	}
	return out
}
