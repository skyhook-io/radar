package server

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
)

// NodeAllocatedResponse reports per-node scheduled resource requests summed
// from visible non-terminal Pods via capacity.AccountNodeScheduledRequests,
// qualified by explicit Pod-visibility coverage so partial or denied Pod reads
// never appear as exact totals or fabricated zeros.
type NodeAllocatedResponse struct {
	Node           string                      `json:"node"`
	NodeUID        string                      `json:"nodeUid"`
	Certainty      capacityapi.Certainty       `json:"certainty"`
	Requests       *capacityapi.ResourceVector `json:"requests,omitempty"`
	RequestingPods map[string]int              `json:"requestingPods,omitempty"`
	PodCoverage    resourceapi.Coverage        `json:"podCoverage"`
	GeneratedAt    time.Time                   `json:"generatedAt"`
}

// handleNodeAllocated returns the scheduled resource requests on one Node
// across every namespace the caller and Radar can read, ignoring the UI's
// namespace picker because a Node runs Pods from any namespace in the cluster.
//
// Gating:
//   - Node read: requires the caller's `get nodes` permission (403 if denied,
//     404 if the Node does not exist, 503 if Nodes are not synced yet or
//     Radar's collector cannot watch Nodes).
//   - Pod read: evaluated with Radar's canonical Pod list authorization
//     (namespace visibility + preflightResourceList, matching /api/resources/pods)
//     and Pod cache coverage. Denied, syncing, or uncollected Pods return 200
//     with certainty="unknown", requests omitted, and podCoverage explaining why;
//     narrowed or partial Pod reads return certainty="lower_bound".
//   - Shared without authentication: read-only cache projection bounded by
//     Radar's own Kubernetes identity, matching /api/resources/pods.
func (s *Server) handleNodeAllocated(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnectedOrSyncing(w, r) {
		return
	}

	nodeName := chi.URLParam(r, "name")
	if nodeName == "" {
		s.writeError(w, http.StatusBadRequest, "node name is required")
		return
	}

	conn := k8s.BoundOrCurrent(r.Context())
	started := readCache(conn)

	if failure := s.preflightResourceGetFrom(r, started, k8score.Nodes, "", nodeName, ""); failure != nil {
		s.writeReadFailure(w, k8score.Nodes, failure, nil)
		return
	}
	cache, ok := s.gateResourceRead(w, conn, k8score.Nodes, "")
	if !ok {
		return
	}
	if cache != started {
		s.writeCollectionFailure(w, k8score.Nodes, errReadHandlesChanged)
		return
	}

	node, ok := s.lookupNodeForAllocated(w, cache, nodeName)
	if !ok {
		return
	}

	resp := s.computeNodeAllocated(r, cache, node, time.Now().UTC())
	if readCache(conn) != cache {
		s.writeCollectionFailure(w, k8score.Nodes, errReadHandlesChanged)
		return
	}
	if !nodeStillCurrent(cache, nodeName, node.UID) {
		s.writeErrorCode(w, http.StatusServiceUnavailable, string(readreason.ClusterConnecting),
			fmt.Sprintf("Node %s changed while it was being read, please retry", nodeName))
		return
	}
	s.writeJSON(w, resp)
}

// nodeStillCurrent verifies the Node in cache still exists with the same UID
// before answering, mirroring servedSecret so a deleted or recreated Node
// mid-request triggers a retryable 503 instead of returning mismatched data.
func nodeStillCurrent(cache *k8s.ResourceCache, nodeName string, wantUID types.UID) bool {
	if obj, found := cache.CachedObject(k8score.Nodes, "", nodeName); found {
		if current, ok := obj.(*corev1.Node); ok {
			return current.UID == wantUID
		}
	}
	if cache.Nodes() != nil {
		if current, err := cache.Nodes().Get(nodeName); err == nil && current != nil {
			return current.UID == wantUID
		}
	}
	return false
}

func (s *Server) lookupNodeForAllocated(w http.ResponseWriter, cache *k8s.ResourceCache, nodeName string) (*corev1.Node, bool) {
	if obj, found := cache.CachedObject(k8score.Nodes, "", nodeName); found {
		if node, ok := obj.(*corev1.Node); ok {
			return node, true
		}
	}
	plan, err := typedReadCoverage(cache, k8score.Nodes, nil, true, true)
	if err != nil {
		s.writeCollectionFailure(w, k8score.Nodes, err)
		return nil, false
	}
	if !plan.wholeKindReady {
		obj, found, ok := cache.ReadableObject(k8score.Nodes, "", nodeName)
		if !ok {
			s.writeCollectionFailure(w, k8score.Nodes, readFailuref(readreason.KindSyncPending, "nodes are still loading, please retry shortly"))
			return nil, false
		}
		if !found {
			s.writeErrorCode(w, http.StatusNotFound, string(readreason.ObjectNotFound), fmt.Sprintf("nodes %q not found", nodeName))
			return nil, false
		}
		if node, ok := obj.(*corev1.Node); ok {
			return node, true
		}
	}
	if cache.Nodes() == nil {
		s.writeCollectionFailure(w, k8score.Nodes, readFailuref(readreason.RadarForbidden, "Radar's collector cannot list/watch nodes"))
		return nil, false
	}
	node, err := cache.Nodes().Get(nodeName)
	if err != nil {
		if apierrors.IsNotFound(err) {
			s.writeErrorCode(w, http.StatusNotFound, string(readreason.ObjectNotFound), fmt.Sprintf("nodes %q not found", nodeName))
			return nil, false
		}
		s.writeCollectionFailure(w, k8score.Nodes, err)
		return nil, false
	}
	return node, true
}

func (s *Server) computeNodeAllocated(r *http.Request, cache *k8s.ResourceCache, node *corev1.Node, now time.Time) NodeAllocatedResponse {
	nodeName := node.Name
	nodeUID := string(node.UID)

	unknownResponse := func(cov resourceapi.Coverage) NodeAllocatedResponse {
		return NodeAllocatedResponse{
			Node:        nodeName,
			NodeUID:     nodeUID,
			Certainty:   capacityapi.CertaintyUnknown,
			PodCoverage: cov,
			GeneratedAt: now,
		}
	}

	read := s.planNodePodRead(r, cache)
	if read.certainty == capacityapi.CertaintyUnknown {
		return unknownResponse(read.coverage)
	}
	pods, ok := cache.ReadablePodsByNode(nodeName, read.namespaces)
	if !ok {
		return unknownResponse(read.unread(readreason.KindSyncPending).coverage)
	}

	scheduled, requestingPods := capacity.AccountNodeScheduledRequests(nodeName, pods)
	vector := capacity.ResourceVector(scheduled)

	return NodeAllocatedResponse{
		Node:           nodeName,
		NodeUID:        nodeUID,
		Certainty:      read.certainty,
		Requests:       &vector,
		RequestingPods: requestingPods,
		PodCoverage:    read.coverage,
		GeneratedAt:    now,
	}
}

// nodePodRead is what a per-node Pod sum may read for the caller, and how
// certain the sum is. Under CertaintyUnknown nothing may be read.
type nodePodRead struct {
	// namespaces to read; nil reads every collected namespace.
	namespaces []string
	certainty  capacityapi.Certainty
	coverage   resourceapi.Coverage
}

// unread is read's answer when its Pods were not added up after all, with code
// as the reason.
func (read nodePodRead) unread(code readreason.Code) nodePodRead {
	return nodePodRead{
		certainty: capacityapi.CertaintyUnknown,
		coverage:  unreadPodCoverage(read.coverage.Scope, read.coverage.NarrowedBy, code),
	}
}

func unreadPodCoverage(scope resourceapi.Scope, narrowedBy []resourceapi.Narrowing, code readreason.Code) resourceapi.Coverage {
	return resourceapi.Coverage{
		Status:     resourceapi.CoveragePartial,
		Scope:      scope,
		NarrowedBy: narrowedBy,
		Gaps:       []resourceapi.Gap{{Code: code, Namespaces: resourceapi.AllNames()}},
	}
}

// planNodePodRead authorizes and plans the Pod read behind per-node sums. It
// ignores the namespace picker: a Node runs Pods from any namespace.
func (s *Server) planNodePodRead(r *http.Request, cache *k8s.ResourceCache) nodePodRead {
	unknownGap := func(scope resourceapi.Scope, narrowedBy []resourceapi.Narrowing, code readreason.Code) nodePodRead {
		return nodePodRead{certainty: capacityapi.CertaintyUnknown, coverage: unreadPodCoverage(scope, narrowedBy, code)}
	}
	allNsScope := resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces}

	if auth.UserFromContext(r.Context()) != nil && s.permCache == nil {
		return unknownGap(allNsScope, nil, readreason.UserPermissionCheckFailed)
	}

	// Follow Radar's canonical Pod list authorization path (matching
	// /api/resources/pods and relationships.pods): namespaceListTarget primes
	// per-user namespace visibility and applies any --namespace-scope pin, then
	// preflightResourceList enforces the Pod list RBAC gate.
	target, selCode := s.namespaceListTarget(r, cache, nil)
	if selCode == readreason.UserPermissionCheckFailed {
		return unknownGap(allNsScope, target.narrowedBy, readreason.UserPermissionCheckFailed)
	}

	authz, failure := s.preflightResourceList(r, k8score.Pods, "", target.namespaces)
	target = target.withGaps(authz.gaps)
	if failure != nil {
		resolved := noAccessFailure(failure, target, false)
		if readscope.NoNamespaceAccess(target.namespaces) {
			code := resolved.code
			if code == readreason.UserNoNamespaceAccess && slices.Contains(target.narrowedBy, resourceapi.NarrowedByNamespacePin) {
				if ceiling, failed := s.getUserNamespacesWithStatus(r, nil); !failed && !readscope.NoNamespaceAccess(ceiling) {
					code = readreason.OutsideNamespacePin
				}
			}
			return unknownGap(allNsScope, target.narrowedBy, code)
		}
		body, _ := readErrorBody(k8score.Pods, resolved, &target)
		if body.Coverage != nil {
			return nodePodRead{certainty: capacityapi.CertaintyUnknown, coverage: *body.Coverage}
		}
		return unknownGap(target.scope(), target.narrowedBy, body.ErrorCode)
	}

	plan, err := typedReadCoverage(cache, k8score.Pods, authz.namespaces, false, false)
	if len(plan.collected) > 0 {
		target = target.narrowedByCollection(plan.collected, plan.uncovered)
	}
	if err != nil {
		body, _ := readErrorBody(k8score.Pods, err, &target)
		if body.Coverage != nil {
			return nodePodRead{certainty: capacityapi.CertaintyUnknown, coverage: *body.Coverage}
		}
		return unknownGap(target.scope(), target.narrowedBy, body.ErrorCode)
	}

	podCoverage := target.coverage(plan.read, plan.gaps)

	return nodePodRead{namespaces: plan.read, certainty: nodeAllocatedCertainty(podCoverage), coverage: podCoverage}
}

func nodeAllocatedCertainty(cov resourceapi.Coverage) capacityapi.Certainty {
	if cov.Read == nil {
		return capacityapi.CertaintyUnknown
	}
	if cov.Status == resourceapi.CoverageComplete &&
		cov.Scope.Type == resourceapi.ScopeAllNamespaces &&
		len(cov.NarrowedBy) == 0 {
		return capacityapi.CertaintyExact
	}
	return capacityapi.CertaintyLowerBound
}
