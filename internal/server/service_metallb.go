package server

import (
	"cmp"
	"errors"
	"log"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/readreason"
)

const (
	metalLBGroup             = "metallb.io"
	metalLBAnnouncementLimit = 500
)

var metalLBPoolGVR = schema.GroupVersionResource{Group: metalLBGroup, Version: "v1beta1", Resource: "ipaddresspools"}

// metalLBStatusKinds are the per-Service statuses each speaker writes in
// MetalLB's own namespace, labelled with the Service.
var metalLBStatusKinds = []struct{ mode, resource string }{
	{"layer2", "servicel2statuses"},
	{"bgp", "servicebgpstatuses"},
}

// metalLBAnnouncement is one node's report about a Service. For layer2 the
// node receives the address's traffic. For bgp the node is configured to
// advertise it to the peers; MetalLB doesn't report whether a session is up.
type metalLBAnnouncement struct {
	Mode       string   `json:"mode"`
	Node       string   `json:"node"`
	Interfaces []string `json:"interfaces,omitempty"`
	Peers      []string `json:"peers,omitempty"`
}

type metalLBAnnouncementGap struct {
	Mode   string          `json:"mode"`
	Reason readreason.Code `json:"reason"`
}

type metalLBAnnouncementsResponse struct {
	Items []metalLBAnnouncement `json:"items"`
	// Gaps are the modes whose reports couldn't be read, so no item for one
	// of them is unknown rather than "not announced".
	Gaps      []metalLBAnnouncementGap `json:"gaps"`
	Truncated bool                     `json:"truncated"`
}

// handleServiceMetalLBAnnouncements returns the nodes that MetalLB reports as
// announcing one Service. The statuses are read directly and label-selected:
// there is one per Service and node, so watching them all would not scale.
//
// The caller needs access to the Service, and their own list permission on
// each status kind in the namespace it is in, which is MetalLB's and not the
// Service's. A denied kind is a gap in a 200, decided from the caller's
// permissions alone and not from whether a report was found.
func (s *Server) handleServiceMetalLBAnnouncements(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	namespace, name := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	selector, err := labels.ValidatedSelectorFromSet(labels.Set{"metallb.io/service-name": name, "metallb.io/service-namespace": namespace})
	if err != nil || namespace == "" || name == "" {
		s.writeError(w, http.StatusBadRequest, "a valid namespace and name are required")
		return
	}

	namespaces, accessCheckFailed := s.parseNamespacesForUserWithStatus(withNamespaceFilter(r, namespace))
	if _, failure := s.preflightResourceList(r, "services", "", namespaces); failure != nil {
		if failure.code == readreason.UserNoNamespaceAccess && accessCheckFailed {
			failure = readFailuref(readreason.UserPermissionCheckFailed, "Radar could not determine your namespace access; retry when the permission check is available")
		}
		s.writeErrorCode(w, readStatusFor(failure.code), string(failure.code), failure.message)
		return
	}
	conn := k8s.BoundOrCurrent(r.Context())
	cache, ok := s.gateResourceRead(w, conn, "services", "")
	if !ok {
		return
	}

	scope := ""
	if k8s.ForceNamespaceScope {
		scope = conn.NamespaceScopeTarget()
	}
	poolNamespaces := metalLBPoolNamespaces(conn)
	resp := metalLBAnnouncementsResponse{Items: []metalLBAnnouncement{}, Gaps: []metalLBAnnouncementGap{}}
	for _, kind := range metalLBStatusKinds {
		gap := func(reason readreason.Code) {
			resp.Gaps = append(resp.Gaps, metalLBAnnouncementGap{Mode: kind.mode, Reason: reason})
		}
		list := func(ns string) ([]*unstructured.Unstructured, bool, error) {
			return cache.ListDirectSelectedWithGroup(r.Context(), kind.resource, ns, metalLBGroup, selector.String(), metalLBAnnouncementLimit)
		}
		items, truncated, err := list(scope)
		if apierrors.IsForbidden(err) && scope == "" && len(poolNamespaces) > 0 {
			err = nil
			for _, ns := range poolNamespaces {
				found, more, nsErr := list(ns)
				items, truncated = append(items, found...), truncated || more
				err = cmp.Or(err, nsErr)
			}
			// One namespace holds every status of a Service, so a denial in
			// another one hides nothing.
			if len(items) > 0 {
				err = nil
			}
		}
		switch {
		case err == nil:
		case errors.Is(err, k8s.ErrUnknownDynamicKind) || apierrors.IsNotFound(err):
			gap(readreason.KindUnknown)
			continue
		case apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err):
			gap(readreason.RadarForbidden)
			continue
		default:
			log.Printf("[metallb] Failed to list %s for Service %s/%s: %v", kind.resource, namespace, name, err)
			gap(readreason.ReadError)
			continue
		}

		allowed, checked := s.canReadDecision(r, metalLBGroup, kind.resource, scope, "list")
		if !allowed && len(poolNamespaces) > 0 {
			allowed = !slices.ContainsFunc(poolNamespaces, func(ns string) bool {
				return !s.canRead(r, metalLBGroup, kind.resource, ns, "list")
			})
		}
		found := false
		for _, item := range items {
			if !s.canRead(r, metalLBGroup, kind.resource, item.GetNamespace(), "list") {
				continue
			}
			if a, ok := metalLBAnnouncementOf(kind.mode, item, namespace, name); ok {
				resp.Items = append(resp.Items, a)
				found = true
			}
		}
		switch {
		case found:
			resp.Truncated = resp.Truncated || truncated
		case !allowed && !checked:
			gap(readreason.UserPermissionCheckFailed)
		case !allowed:
			gap(readreason.UserForbidden)
		case scope != "":
			gap(readreason.OutsideNamespacePin)
		}
	}
	slices.SortFunc(resp.Items, func(a, b metalLBAnnouncement) int {
		return cmp.Or(-cmp.Compare(a.Mode, b.Mode), cmp.Compare(a.Node, b.Node))
	})
	s.writeJSON(w, resp)
}

// metalLBPoolNamespaces are the namespaces holding IPAddressPools. MetalLB
// writes its statuses where it reads its pools, so they tell where a caller
// needs access even when no status was found.
func metalLBPoolNamespaces(conn *k8s.Connection) []string {
	pools, err := conn.DynamicResourceCache().ListWatchedReadOnly(metalLBPoolGVR)
	if err != nil {
		return nil
	}
	var namespaces []string
	for _, pool := range pools {
		namespaces = append(namespaces, pool.GetNamespace())
	}
	slices.Sort(namespaces)
	return slices.Compact(namespaces)
}

func metalLBAnnouncementOf(mode string, obj *unstructured.Unstructured, namespace, name string) (metalLBAnnouncement, bool) {
	status, _, _ := unstructured.NestedMap(obj.Object, "status")
	node, _ := status["node"].(string)
	if node == "" || status["serviceName"] != name || status["serviceNamespace"] != namespace {
		return metalLBAnnouncement{}, false
	}
	a := metalLBAnnouncement{Mode: mode, Node: node}
	a.Peers, _, _ = unstructured.NestedStringSlice(status, "peers")
	interfaces, _, _ := unstructured.NestedSlice(status, "interfaces")
	for _, i := range interfaces {
		if m, ok := i.(map[string]any); ok {
			if n, _ := m["name"].(string); n != "" {
				a.Interfaces = append(a.Interfaces, n)
			}
		}
	}
	return a, true
}
