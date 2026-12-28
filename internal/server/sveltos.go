package server

import (
	"context"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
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
	return ReadSveltos(r.Context(), conn, base, pages, scope, code, detail, func(resource, group, ns string) bool {
		if ns != "" {
			return s.canRead(r, group, resource, ns, "get")
		}
		return s.preflightResourceGetFrom(r, base, resource, ns, "", group) == nil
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
func ReadSveltos(ctx context.Context, conn *k8s.Connection, base *k8s.ResourceCache, pages []*unstructured.Unstructured, scope readscope.Selection, code readreason.Code, detail bool, canGet func(resource, group, ns string) bool) SveltosRead {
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
	var syncDeadline time.Time
	list := func(resource, group string, namespaces []string) (rows []*unstructured.Unstructured) {
		cache, gvr, err := dynamicReadHandles(conn, base, resource, group)
		if err != nil || cache.DynamicResourceCache == nil {
			return nil
		}
		if detail || reverse {
			data.read[resource] = map[string]bool{}
		}
		if namespaces == nil {
			namespaces = []string{""}
			if resource != "clusterprofiles" && resource != "clustersets" && !cache.IsClusterWideSynced(gvr) {
				namespaces = cache.Observation(gvr).Namespaces
			}
		}
		for _, ns := range namespaces {
			if resource == "clusterreports" && !cache.IsNamespaceSynced(gvr, ns) {
				if syncDeadline.IsZero() {
					syncDeadline = time.Now().Add(dynamicSyncWait)
				}
				syncCtx, cancel := context.WithDeadline(ctx, syncDeadline)
				err := cache.EnsureWatchingContext(syncCtx, gvr, ns)
				ready := err == nil && cache.WaitForSyncContext(syncCtx, gvr, ns)
				cancel()
				if !ready {
					continue
				}
			}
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
			if resource == "clustersummaries" {
				loaded[ns] = synced && err == nil
			}
			if synced && err == nil {
				if detail || reverse {
					data.read[resource][ns] = true
				}
				rows = append(rows, items...)
			}
		}
		return rows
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
		if canGet("clusterprofiles", sveltos.ConfigGroup, "") {
			owners = append(owners, list("clusterprofiles", sveltos.ConfigGroup, nil)...)
		}
		if detail && (reverse || pages[0].GetKind() == "ClusterProfile") && canGet("clustersets", sveltos.ClusterGroup, "") {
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
		data.reports = func(ns string) ([]*unstructured.Unstructured, string) {
			if ns == "" || namespaces != nil && !visible.Has(ns) {
				return nil, "Unreadable"
			}
			if !canGet("clusterreports", sveltos.ConfigGroup, ns) {
				return nil, "Unreadable"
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
