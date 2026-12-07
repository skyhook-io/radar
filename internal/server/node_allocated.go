package server

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
)

// NodeAllocatedResponse reports per-node scheduled resource requests summed
// from visible non-terminal Pods via capacity.AccountResources, qualified by
// explicit Pod-visibility coverage so partial or denied Pod reads never appear
// as exact totals or fabricated zeros.
type NodeAllocatedResponse struct {
	Node           string                      `json:"node"`
	NodeUID        string                      `json:"nodeUid,omitempty"`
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
//   - Pod read: evaluated with per-user `list pods` RBAC and Radar's Pod cache
//     coverage. Denied, syncing, or uncollected Pods return 200 with
//     certainty="unknown", requests omitted, and podCoverage explaining why;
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
	s.writeJSON(w, resp)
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
	target, selCode := s.namespaceListTarget(r, cache, nil)

	unknownResponse := func(cov resourceapi.Coverage) NodeAllocatedResponse {
		return NodeAllocatedResponse{
			Node:        nodeName,
			NodeUID:     nodeUID,
			Certainty:   capacityapi.CertaintyUnknown,
			PodCoverage: cov,
			GeneratedAt: now,
		}
	}

	if selCode == readreason.UserPermissionCheckFailed {
		return unknownResponse(resourceapi.Coverage{
			Status:     resourceapi.CoveragePartial,
			Scope:      resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
			NarrowedBy: target.narrowedBy,
			Gaps:       []resourceapi.Gap{{Code: readreason.UserPermissionCheckFailed, Namespaces: resourceapi.AllNames()}},
		})
	}
	if readscope.NoNamespaceAccess(target.namespaces) {
		code := readreason.UserNoNamespaceAccess
		if selCode != "" {
			code = selCode
		}
		return unknownResponse(resourceapi.Coverage{
			Status:     resourceapi.CoveragePartial,
			Scope:      resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
			NarrowedBy: target.narrowedBy,
			Gaps:       []resourceapi.Gap{{Code: code, Namespaces: resourceapi.AllNames()}},
		})
	}

	namespaces := target.namespaces
	if s.authConfig.Enabled() {
		if namespaces == nil {
			allowed, checked := s.canReadDecision(r, "", k8score.Pods, "", "list")
			if !allowed {
				if !checked {
					return unknownResponse(resourceapi.Coverage{
						Status:     resourceapi.CoveragePartial,
						Scope:      resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
						NarrowedBy: target.narrowedBy,
						Gaps:       []resourceapi.Gap{{Code: readreason.UserPermissionCheckFailed, Namespaces: resourceapi.AllNames()}},
					})
				}
				known := namespaceNamesInCache(cache)
				if len(known) == 0 {
					code := readreason.RadarForbidden
					switch cache.KindReadinessFor(k8score.Namespaces) {
					case k8s.KindPending:
						code = readreason.KindSyncPending
					case k8s.KindFailed:
						code = readreason.KindSyncTimedOut
					case k8s.KindReady:
						code = readreason.UserForbidden
					}
					return unknownResponse(resourceapi.Coverage{
						Status:     resourceapi.CoveragePartial,
						Scope:      resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
						NarrowedBy: target.narrowedBy,
						Gaps:       []resourceapi.Gap{{Code: code, Namespaces: resourceapi.AllNames()}},
					})
				}
				allowedNs, denied, unchecked := s.partitionNamespacesByCanRead(r, "", k8score.Pods, "list", known)
				if len(allowedNs) == 0 {
					code := readreason.UserForbidden
					if len(unchecked) > 0 {
						code = readreason.UserPermissionCheckFailed
					}
					return unknownResponse(resourceapi.Coverage{
						Status:     resourceapi.CoveragePartial,
						Scope:      resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
						NarrowedBy: target.narrowedBy,
						Gaps:       []resourceapi.Gap{{Code: code, Namespaces: resourceapi.AllNames()}},
					})
				}
				namespaces = allowedNs
				if !slices.Contains(target.narrowedBy, resourceapi.NarrowedByUserAccess) {
					target.narrowedBy = append(slices.Clone(target.narrowedBy), resourceapi.NarrowedByUserAccess)
				}
				if len(denied) == 0 && len(unchecked) == 0 {
					// Cluster-wide list pods was denied even though every cached namespace
					// allowed it, so the answer covers only the enumerated namespaces.
					target.namespaces = allowedNs
				} else {
					// Never expose raw denied/unchecked namespace names from Radar's global
					// Namespace cache: emit an unnamed extent gap so hidden namespaces
					// cannot be enumerated through this endpoint.
					var gaps []resourceapi.Gap
					if len(denied) > 0 {
						gaps = append(gaps, resourceapi.Gap{Code: readreason.UserForbidden, Namespaces: resourceapi.UnknownNames()})
					}
					if len(unchecked) > 0 {
						gaps = append(gaps, resourceapi.Gap{Code: readreason.UserPermissionCheckFailed, Namespaces: resourceapi.UnknownNames()})
					}
					target = target.withGaps(gaps)
				}
			}
		} else {
			allowedNs, denied, unchecked := s.partitionNamespacesByCanRead(r, "", k8score.Pods, "list", namespaces)
			var gaps []resourceapi.Gap
			if len(denied) > 0 {
				gaps = append(gaps, gapOf(readreason.UserForbidden, denied))
			}
			if len(unchecked) > 0 {
				gaps = append(gaps, gapOf(readreason.UserPermissionCheckFailed, unchecked))
			}
			if len(allowedNs) == 0 {
				return unknownResponse(resourceapi.Coverage{
					Status:     resourceapi.CoveragePartial,
					Scope:      target.scope(),
					NarrowedBy: target.narrowedBy,
					Gaps:       target.placeGaps(append(slices.Clone(target.gaps), gaps...), nil),
				})
			}
			namespaces = allowedNs
			target = target.withGaps(gaps)
		}
	}

	plan, err := typedReadCoverage(cache, k8score.Pods, namespaces, false, false)
	if len(plan.collected) > 0 {
		if target.namespaces == nil && len(target.gaps) > 0 {
			// Keep ScopeAllNamespaces intact so existing per-namespace auth gaps
			// stay inside scope, while recording collection gaps explicitly.
			if !slices.Contains(target.narrowedBy, resourceapi.NarrowedByNamespaceCollection) {
				target.narrowedBy = append(slices.Clone(target.narrowedBy), resourceapi.NarrowedByNamespaceCollection)
			}
			if len(plan.uncovered) > 0 {
				plan.gaps = append(plan.gaps, gapOf(readreason.RadarNamespaceNotCollected, plan.uncovered))
			}
		} else {
			target = target.narrowedByCollection(plan.collected, plan.uncovered)
		}
	}
	if err != nil {
		body, _ := readErrorBody(k8score.Pods, err, &target)
		if body.Coverage != nil {
			return unknownResponse(*body.Coverage)
		}
		return unknownResponse(resourceapi.Coverage{
			Status:     resourceapi.CoveragePartial,
			Scope:      target.scope(),
			NarrowedBy: target.narrowedBy,
			Gaps:       []resourceapi.Gap{{Code: body.ErrorCode, Namespaces: resourceapi.AllNames()}},
		})
	}

	podCoverage := target.coverage(plan.read, plan.gaps)

	var pods []*corev1.Pod
	if plan.wholeKindReady {
		pods = readscope.ListPodsScoped(cache.Pods(), plan.read)
	} else {
		objs, ok := cache.ReadableObjects(k8score.Pods, plan.read)
		if !ok {
			return unknownResponse(resourceapi.Coverage{
				Status:     resourceapi.CoveragePartial,
				Scope:      target.scope(),
				NarrowedBy: target.narrowedBy,
				Gaps:       []resourceapi.Gap{{Code: readreason.KindSyncPending, Namespaces: resourceapi.AllNames()}},
			})
		}
		pods = make([]*corev1.Pod, 0, len(objs))
		for _, obj := range objs {
			if pod, ok := obj.(*corev1.Pod); ok {
				pods = append(pods, pod)
			}
		}
	}

	var nodePods []*corev1.Pod
	requestingPods := map[string]int{}
	for _, pod := range pods {
		if pod == nil || pod.Spec.NodeName != nodeName {
			continue
		}
		nodePods = append(nodePods, pod)
		if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		eff := capacity.EffectivePodRequests(pod)
		for name, qty := range eff {
			if qty.Sign() > 0 {
				requestingPods[string(name)]++
			}
		}
	}

	accounting := capacity.AccountResources(nil, nodePods)
	vector := capacity.ResourceVector(accounting.ScheduledRequests)

	return NodeAllocatedResponse{
		Node:           nodeName,
		NodeUID:        nodeUID,
		Certainty:      nodeAllocatedCertainty(podCoverage),
		Requests:       &vector,
		RequestingPods: requestingPods,
		PodCoverage:    podCoverage,
		GeneratedAt:    now,
	}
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
