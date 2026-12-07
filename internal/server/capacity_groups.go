package server

import (
	"log"
	"net/http"

	capacitymodel "github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/autoscalerstatus"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/subject"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

const (
	autoscalerStatusNamespace     = "kube-system"
	autoscalerStatusConfigMapName = "cluster-autoscaler-status"
)

// capacityConfigMapSource is the cache surface the autoscaler-status read
// needs: informer scope plus a read of one ConfigMap from its namespace's own
// store, which serves kube-system once it has loaded even while ConfigMaps in
// another namespace still load. Narrowed to an interface so the
// coverage-verdict/detection pairing is testable without an informer.
type capacityConfigMapSource interface {
	kindReadSource
	ReadableObject(resource, namespace, name string) (obj runtime.Object, found, ok bool)
}

// loadCapacityAutoscalerStatus reads and parses the cluster-autoscaler status
// ConfigMap — the only cloud-API-free source of node-group bounds and
// autoscaler health. Every failure mode gets its own coverage verdict: an
// absent ConfigMap is a true observation ("not published"), not an error. The
// returned detection carries that distinction to the groups engine, which
// otherwise cannot tell "no autoscaler here" from "we were not allowed to look".
func (s *Server) loadCapacityAutoscalerStatus(r *http.Request, meta *capacityapi.ResponseMeta) (*autoscalerstatus.Status, capacitymodel.AutoscalerDetection) {
	var cache capacityConfigMapSource
	if resourceCache := k8s.BoundOrCurrent(r.Context()).ResourceCache(); resourceCache != nil {
		cache = resourceCache
	}
	status, coverage, detection := capacityAutoscalerStatus(s.canRead(r, "", "configmaps", autoscalerStatusNamespace, "get"), cache)
	meta.Coverage[capacityapi.CoverageAutoscalerStatus] = coverage
	return status, detection
}

func capacityAutoscalerStatus(allowed bool, cache capacityConfigMapSource) (*autoscalerstatus.Status, capacityapi.SourceCoverage, capacitymodel.AutoscalerDetection) {
	impact := []string{"groups.scaling", "groups.children", "summary.managers"}
	// Only kube-system is ever probed, so every verdict below is a statement
	// about that one namespace — carry it on the wire so nothing renders
	// "not published" as a cluster-wide fact.
	unavailable := func(coverage capacityapi.SourceCoverage) (*autoscalerstatus.Status, capacityapi.SourceCoverage, capacitymodel.AutoscalerDetection) {
		coverage.Namespaces = []string{autoscalerStatusNamespace}
		return nil, coverage, capacitymodel.AutoscalerUnavailable
	}
	if !allowed {
		return unavailable(deniedCoverage("autoscaler_status_configmap_denied", impact))
	}
	if cache == nil {
		return unavailable(unavailableCoverage("autoscaler_status_cache_unavailable", impact))
	}
	obj, found, ok := cache.ReadableObject("configmaps", autoscalerStatusNamespace, autoscalerStatusConfigMapName)
	if !ok {
		// Outside what Radar collects is a scope verdict; still loading or
		// past its load deadline is an unreadable cache, not a scope limit.
		assessment := cache.AssessKindRead("configmaps", []string{autoscalerStatusNamespace})
		if len(assessment.Uncovered) > 0 || assessment.Readiness == k8s.KindUnavailable {
			return unavailable(unavailableCoverage("autoscaler_status_cache_scope", impact))
		}
		return unavailable(unavailableCoverage("autoscaler_status_cache_unavailable", impact))
	}
	if !found {
		coverage := unavailableCoverage("autoscaler_status_not_published", impact)
		coverage.Namespaces = []string{autoscalerStatusNamespace}
		return nil, coverage, capacitymodel.AutoscalerNotPublished
	}
	configMap, isConfigMap := obj.(*corev1.ConfigMap)
	if !isConfigMap {
		log.Printf("[capacity] Unexpected %T for %s/%s", obj, autoscalerStatusNamespace, autoscalerStatusConfigMapName)
		return unavailable(errorCoverage("autoscaler_status_read_failed", impact))
	}
	status, err := autoscalerstatus.Parse(configMap.Data["status"])
	if err != nil {
		log.Printf("[capacity] Failed to parse %s/%s: %v", autoscalerStatusNamespace, autoscalerStatusConfigMapName, err)
		return unavailable(errorCoverage("autoscaler_status_parse_failed", impact))
	}
	coverage := capacityapi.NewSourceCoverage(capacityapi.CoverageAvailable, capacityapi.CoverageScopeCluster)
	coverage.ImpactFields = impact
	coverage.Namespaces = []string{autoscalerStatusNamespace}
	itemCount := len(status.NodeGroups)
	coverage.ItemCount = &itemCount
	// The autoscaler's own payload time, not our read time: healthy quiet
	// clusters publish hours-old payloads, and freshness must render as
	// "as of T", never as broken.
	coverage.ObservedAt = status.Time
	return &status, coverage, capacitymodel.AutoscalerObserved
}

func (s *Server) loadKarpenterlessCapacityModel(r *http.Request, result *capacityLoadResult) {
	now := result.meta.GeneratedAt
	nodes := s.loadCapacityNodes(r, &result.meta, now)
	pods := s.loadCapacityPods(r, &result.meta, now)
	resourceCache := result.identity.resource
	ownerResolutionAllowed, _ := capacityOwnerResolutionPermissions(pods, func(group, resource, namespace string) bool {
		return resourceCache != nil && s.canRead(r, group, resource, namespace, "list") && resourceCache.AssessKindRead(resource, []string{namespace}).Complete
	})
	snapshot := capacitymodel.Snapshot{
		GeneratedAt: now,
		Nodes:       nodes,
		Pods:        pods,
		Coverage:    result.meta.Coverage,
		ResolvePodOwner: func(pod *corev1.Pod) *subject.Ref {
			allowed, needsResolution := ownerResolutionAllowed[pod]
			if !needsResolution || !allowed {
				return nil
			}
			owner := k8s.TopOwnerForPod(resourceCache, pod)
			if owner == nil {
				return nil
			}
			return &subject.Ref{Group: owner.Group, Kind: owner.Kind, Namespace: pod.Namespace, Name: owner.Name}
		},
	}
	model := capacitymodel.Build(snapshot)
	result.model = &model
	result.snapshot = &snapshot
}

func (s *Server) attachCapacityGroups(r *http.Request, result capacityLoadResult, response *capacityapi.OverviewResponse) {
	autoscalerState, detection := s.loadCapacityAutoscalerStatus(r, &response.ResponseMeta)
	groupsModel := capacitymodel.BuildGroupsModel(*result.snapshot, autoscalerState, detection, result.model, result.meta.GeneratedAt)
	response.Groups = groupsModel.Groups
	response.OrphanAutoscalerGroups = groupsModel.OrphanAutoscalerGroups
	response.OrphanAutoscalerGroupsMeta = groupsModel.OrphanMeta
	response.Summary.Managers = groupsModel.Managers
	response.Summary.ClusterScheduling = groupsModel.ClusterScheduling
	if capacityCoverageObserved(result.meta.Coverage[capacityapi.CoverageNodes]) {
		unattributed := groupsModel.UnattributedNodeCount
		response.Summary.UnattributedNodeCount = &unattributed
	}
}
