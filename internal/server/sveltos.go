package server

import (
	"math"
	"net/http"
	"slices"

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
	data := s.readSveltos(r, []*unstructured.Unstructured{page})
	return data.Results(page)
}

func (data SveltosRead) Results(page *unstructured.Unstructured) *sveltos.Results {
	return sveltos.ResultsFor(page, data.summaries, data.loaded, data.profiles, data.clusters)
}

func (data SveltosRead) Rollups(pages []*unstructured.Unstructured) map[types.UID]sveltos.ProfileRollup {
	return sveltos.ProfileRollups(pages, data.summaries, data.loaded, data.clusters)
}

type SveltosRead struct {
	summaries []*unstructured.Unstructured
	loaded    map[string]bool
	profiles  map[types.UID]*unstructured.Unstructured
	clusters  map[resourceid.Ref]*unstructured.Unstructured
}

func (s *Server) readSveltos(r *http.Request, pages []*unstructured.Unstructured) SveltosRead {
	conn := k8s.BoundOrCurrent(r.Context())
	base := readCache(conn)
	scope, code := s.requestNamespaceSelection(r, base, nil)
	return ReadSveltos(conn, base, pages, scope, code, func() bool {
		return s.preflightResourceGetFrom(r, base, "clusterprofiles", "", "", sveltos.ConfigGroup) == nil
	})
}

// ReadSveltos uses the caller's resource GET namespace ceiling, independent of list filters.
func ReadSveltos(conn *k8s.Connection, base *k8s.ResourceCache, pages []*unstructured.Unstructured, scope readscope.Selection, code readreason.Code, canGetClusterProfiles func() bool) SveltosRead {
	profiles := map[types.UID]*unstructured.Unstructured{}
	clusters := map[resourceid.Ref]*unstructured.Unstructured{}
	loaded := map[string]bool{}

	data := SveltosRead{loaded: loaded, profiles: profiles, clusters: clusters}
	if scope.Namespaces == nil || code == readreason.UserPermissionCheckFailed ||
		slices.Equal(scope.NarrowedBy, []resourceapi.Narrowing{resourceapi.NarrowedByNamespacePin}) {
		loaded[""] = false
	}
	if code != "" {
		return data
	}
	namespaces := scope.Namespaces
	reverse := pages[0].GetKind() == "SveltosCluster"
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
	list := func(resource, group string, namespaces []string) (rows []*unstructured.Unstructured) {
		cache, gvr, err := dynamicReadHandles(conn, base, resource, group)
		if err != nil || cache.DynamicResourceCache == nil {
			return nil
		}
		if namespaces == nil {
			namespaces = []string{""}
			if resource != "clusterprofiles" && !cache.IsClusterWideSynced(gvr) {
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
			if resource == "clustersummaries" {
				loaded[ns] = synced && err == nil
			}
			if synced && err == nil {
				rows = append(rows, items...)
			}
		}
		return rows
	}
	summaries := list("clustersummaries", sveltos.ConfigGroup, namespaces)
	if reverse {
		if !loaded[""] && !loaded[pages[0].GetNamespace()] {
			return data
		}
		owners := list("profiles", sveltos.ConfigGroup, namespaces)
		if canGetClusterProfiles() {
			owners = append(owners, list("clusterprofiles", sveltos.ConfigGroup, nil)...)
		}
		for _, p := range owners {
			profiles[p.GetUID()] = p
		}
	} else {
		for _, c := range list("sveltosclusters", sveltos.ClusterGroup, namespaces) {
			clusters[resourceid.NewRef(sveltos.ClusterGroup, c.GetKind(), c.GetNamespace(), c.GetName())] = c
		}
	}
	data.summaries = summaries
	return data
}
