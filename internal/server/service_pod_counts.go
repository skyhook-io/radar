package server

import (
	"maps"
	"net/http"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readplan"
	"github.com/skyhook-io/radar/pkg/readreason"
)

// servicePodCountsResponse answers for every Service that selects pods: its
// count, keyed namespace/name, or in Uncounted, keyed by namespace, why the
// pods there couldn't be counted. A count of 0 always means no pods, never pods
// the caller can't see.
type servicePodCountsResponse struct {
	Counts    map[string]k8s.ServicePodCount `json:"counts"`
	Uncounted map[string]readreason.Code     `json:"uncounted,omitempty"`
}

// handleServicePodCounts backs the Services list's Endpoints column. Services
// follow the list's own namespace access. Their pods also need the caller's
// list permission on pods in each namespace, because a count would otherwise
// reveal pods they can't list.
func (s *Server) handleServicePodCounts(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnectedOrSyncing(w, r) {
		return
	}
	conn := k8s.BoundOrCurrent(r.Context())
	cache := readCache(conn)
	if cache == nil {
		s.writeNotConnected(w)
		return
	}
	selection, code := s.requestNamespaceSelection(r, cache, parseNamespaces(r.URL.Query()))
	if code != "" {
		s.writeCollectionFailure(w, "services", readFailuref(code, "Radar can't read Services for you here"))
		return
	}
	services, uncounted := readPlanned(cache, "services", selection.Namespaces)
	if len(services) == 0 && len(uncounted) > 0 {
		gap := readreason.Primary(slices.Collect(maps.Values(uncounted)))
		s.writeCollectionFailure(w, "services", readFailuref(gap, "Radar can't read Services here"))
		return
	}

	namespaces := k8s.ServicePodNamespaces(services)
	allowed, denied, unchecked := s.computeSearchKindRBAC(r)(namespaces, "", "pods")
	var pods []runtime.Object
	// A nil plan target would mean every namespace.
	if len(allowed) > 0 {
		var gaps map[string]readreason.Code
		pods, gaps = readPlanned(cache, "pods", allowed)
		maps.Copy(uncounted, gaps)
	}
	for _, ns := range denied {
		uncounted[ns] = readreason.UserForbidden
	}
	for _, ns := range unchecked {
		uncounted[ns] = readreason.UserPermissionCheckFailed
	}
	if readCache(conn) != cache {
		s.writeCollectionFailure(w, "services", errReadHandlesChanged)
		return
	}
	counts := k8s.CountServicePods(services, pods)
	for key := range counts {
		namespace, _, _ := strings.Cut(key, "/")
		if _, skipped := uncounted[namespace]; skipped {
			delete(counts, key)
		}
	}
	s.writeJSON(w, servicePodCountsResponse{Counts: counts, Uncounted: uncounted})
}

// readPlanned reads a kind in the namespaces Radar's cache can answer for, nil
// meaning all of them, and says why each other namespace was left out, under ""
// when that is all of them.
func readPlanned(cache *k8s.ResourceCache, resource string, namespaces []string) ([]runtime.Object, map[string]readreason.Code) {
	var out []runtime.Object
	left := map[string]readreason.Code{}
	for _, p := range readplan.Typed(cache, cache.PermissionResult(), resource, namespaces, false).Partitions {
		code := p.Verdict.Code
		if p.Verdict.State == readplan.Readable {
			if items, ok := cache.ReadableObjects(resource, p.Namespaces); ok {
				out = slices.Concat(out, items)
				continue
			}
			code = readreason.KindSyncPending
		}
		if p.Extent == readplan.AllNamespaces {
			left[""] = code
		}
		for _, ns := range p.Namespaces {
			left[ns] = code
		}
	}
	return out, left
}
