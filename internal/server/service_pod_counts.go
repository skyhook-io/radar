package server

import (
	"net/http"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readplan"
	"github.com/skyhook-io/radar/internal/search"
	"github.com/skyhook-io/radar/pkg/readreason"
)

// servicePodCountsResponse answers for every Service that selects pods: its
// count, keyed namespace/name, or why its namespace's pods couldn't be counted.
// A count of 0 always means no pods, never pods the caller can't see.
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
	provider := search.NewCacheProviderFor(conn)
	if cache == nil || provider == nil {
		s.writeNotConnected(w)
		return
	}
	selection, code := s.requestNamespaceSelection(r, cache, parseNamespaces(r.URL.Query()))
	if code != "" {
		s.writeCollectionFailure(w, "services", readFailuref(code, "Radar can't read Services for you here"))
		return
	}
	services, _ := readPlanned(cache, "services", provider.PlanTyped("services", selection.Namespaces))

	namespaces := k8s.ServicePodNamespaces(services)
	allowed, denied, unchecked := s.computeSearchKindRBAC(r)(namespaces, "", "pods")
	var pods []runtime.Object
	uncounted := map[string]readreason.Code{}
	// A nil plan target would mean every namespace.
	if len(allowed) > 0 {
		pods, uncounted = readPlanned(cache, "pods", provider.PlanTyped("pods", allowed))
	}
	for _, ns := range denied {
		uncounted[ns] = readreason.UserForbidden
	}
	for _, ns := range unchecked {
		uncounted[ns] = readreason.UserPermissionCheckFailed
	}
	if !provider.Current() {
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

// readPlanned reads the namespaces a plan calls readable and says why each
// other named one was left out.
func readPlanned(cache *k8s.ResourceCache, resource string, plan readplan.Plan) ([]runtime.Object, map[string]readreason.Code) {
	var out []runtime.Object
	left := map[string]readreason.Code{}
	for _, p := range plan.Partitions {
		code := p.Verdict.Code
		if p.Verdict.State == readplan.Readable {
			namespaces := p.Namespaces
			if p.Extent == readplan.AllNamespaces {
				namespaces = nil
			}
			if items, ok := cache.ReadableObjects(resource, namespaces); ok {
				out = slices.Concat(out, items)
				continue
			}
			code = readreason.KindSyncPending
		}
		for _, ns := range p.Namespaces {
			left[ns] = code
		}
	}
	return out, left
}
