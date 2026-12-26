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
)

func (s *Server) sveltosResults(r *http.Request, page *unstructured.Unstructured) *sveltos.Results {
	conn := k8s.BoundOrCurrent(r.Context())
	base := readCache(conn)
	profiles := map[types.UID]*unstructured.Unstructured{}
	clusters := map[resourceid.Ref]*unstructured.Unstructured{}
	loaded := map[string]bool{}

	reverse := page.GetKind() == "SveltosCluster"
	// These namespaced CRDs use the resource GET namespace ceiling, with no extra per-kind check.
	scope, code := s.requestNamespaceSelection(r, base, nil)
	if scope.Namespaces == nil || code == readreason.UserPermissionCheckFailed ||
		slices.Equal(scope.NarrowedBy, []resourceapi.Narrowing{resourceapi.NarrowedByNamespacePin}) {
		loaded[""] = false
	}
	if code != "" {
		return sveltos.ResultsFor(page, nil, loaded, nil, nil)
	}
	namespaces := scope.Namespaces
	if ns := page.GetNamespace(); ns != "" {
		namespaces = readscope.SelectNamespaces(namespaces, []string{ns})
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
	if reverse && len(summaries) > 0 {
		owners := list("profiles", sveltos.ConfigGroup, namespaces)
		if s.preflightResourceGetFrom(r, base, "clusterprofiles", "", "", sveltos.ConfigGroup) == nil {
			owners = append(owners, list("clusterprofiles", sveltos.ConfigGroup, nil)...)
		}
		for _, p := range owners {
			profiles[p.GetUID()] = p
		}
	} else if !reverse {
		for _, c := range list("sveltosclusters", sveltos.ClusterGroup, namespaces) {
			clusters[resourceid.NewRef(sveltos.ClusterGroup, c.GetKind(), c.GetNamespace(), c.GetName())] = c
		}
	}
	return sveltos.ResultsFor(page, summaries, loaded, profiles, clusters)
}
