package server

import (
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/internal/images"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// workloadSourceTargets extends workloadReadTargets with CronJob, which
// k8s.WorkloadPods resolves by controller ownership through its Jobs.
var workloadSourceTargets = map[string]workloadReadTarget{
	"replicaset":   {group: "apps", resource: "replicasets"},
	"replicasets":  {group: "apps", resource: "replicasets"},
	"deployment":   {group: "apps", resource: "deployments"},
	"deployments":  {group: "apps", resource: "deployments"},
	"statefulset":  {group: "apps", resource: "statefulsets"},
	"statefulsets": {group: "apps", resource: "statefulsets"},
	"daemonset":    {group: "apps", resource: "daemonsets"},
	"daemonsets":   {group: "apps", resource: "daemonsets"},
	"job":          {group: "batch", resource: "jobs"},
	"jobs":         {group: "batch", resource: "jobs"},
	"cronjob":      {group: "batch", resource: "cronjobs"},
	"cronjobs":     {group: "batch", resource: "cronjobs"},
	"workflow":     {group: "argoproj.io", resource: "workflows"},
	"workflows":    {group: "argoproj.io", resource: "workflows"},
	"rollout":      {group: "argoproj.io", resource: "rollouts"},
	"rollouts":     {group: "argoproj.io", resource: "rollouts"},
}

// WorkloadSourceResponse is the wire shape for
// GET /api/workloads/{kind}/{namespace}/{name}/source.
type WorkloadSourceResponse struct {
	Workload          resourceid.Ref            `json:"workload"`
	ObservedAt        string                    `json:"observedAt"`
	Images            []images.ImageSource      `json:"images"`
	Deployment        *gitops.Deployment        `json:"deployment,omitempty"`
	DeploymentUnknown *gitops.DeploymentUnknown `json:"deploymentUnknown,omitempty"`
}

func (s *Server) authorizeWorkloadSourceRead(w http.ResponseWriter, r *http.Request, kind, namespace string) (workloadReadTarget, bool) {
	target, ok := workloadSourceTargets[kind]
	if !ok {
		s.writeError(w, http.StatusBadRequest, "only deployments, replicasets, statefulsets, daemonsets, rollouts, jobs, cronjobs, and workflows are supported")
		return workloadReadTarget{}, false
	}
	if readscope.NoNamespaceAccess(s.getUserNamespaces(r, []string{namespace})) {
		s.writeError(w, http.StatusForbidden, "no access to namespace "+namespace)
		return workloadReadTarget{}, false
	}
	if !s.canRead(r, target.group, target.resource, namespace, "get") {
		s.writeError(w, http.StatusForbidden, "no access to "+target.resource+" in namespace "+namespace)
		return workloadReadTarget{}, false
	}
	if !s.canRead(r, "", "pods", namespace, "list") {
		s.writeError(w, http.StatusForbidden, "no access to pods in namespace "+namespace)
		return workloadReadTarget{}, false
	}
	return target, true
}

// handleWorkloadSource returns the workload's container images' source evidence
// (provenance, OCI labels, DD_GIT_* env) together with the workload's GitOps
// manager deployment source.
//
// Authorization mirrors /workloads/{kind}/{namespace}/{name}/pods (namespace
// access, workload get, list pods; plus CronJob) and image inspection's
// `get pods` check. Pod discovery uses ownership-based k8s.WorkloadPods so
// sibling workloads and bare Pods sharing labels are excluded. Registry
// credentials come from s.registryAccess (same rules as Java4Shell and image
// inspection, including shared unauthenticated listeners receiving no ambient
// Radar credentials). Node platform lookups require `list nodes`; otherwise
// images fall back to linux/amd64 with platformAssumed=true. The deployment
// block reads strictly from the connection-bound informer cache via the REST
// ownership view (s.ownershipAccess) and verifies exact `get` access
// (s.agentOwnershipAccess) on the manager and any Flux sources.
func (s *Server) handleWorkloadSource(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}

	kind := strings.ToLower(chi.URLParam(r, "kind"))
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	target, ok := s.authorizeWorkloadSourceRead(w, r, kind, namespace)
	if !ok {
		return
	}
	if allowed, checked := s.imagePodReadDecision(r, namespace); !allowed {
		if !checked {
			s.writeError(w, http.StatusServiceUnavailable, "failed to authorize pod read in namespace "+namespace)
			return
		}
		s.writeError(w, http.StatusForbidden, "no access to pods in namespace "+namespace+": requires get pods")
		return
	}

	conn := k8s.BoundOrCurrent(r.Context())
	cache := conn.ResourceCache()
	if cache == nil {
		s.writeError(w, http.StatusServiceUnavailable, "resource cache not available")
		return
	}
	current := func() bool {
		return conn.ResourceCache() == cache
	}

	pods, err := k8s.WorkloadPods(r.Context(), cache, kind, namespace, name)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		switch {
		case errors.Is(err, k8s.ErrWorkloadNotFound), errors.Is(err, k8s.ErrUnknownDynamicKind):
			s.writeErrorCode(w, http.StatusNotFound, string(readreason.ObjectNotFound), "Workload not found")
		case errors.Is(err, k8s.ErrWorkloadCacheWarming):
			s.writeErrorCode(w, http.StatusServiceUnavailable, string(readreason.KindSyncPending), "Workload ownership is still loading. Try again shortly")
		case errors.Is(err, k8s.ErrWorkloadAccessDenied):
			s.writeErrorCode(w, http.StatusServiceUnavailable, string(readreason.RadarForbidden), "Radar cannot read the resources that establish workload ownership")
		default:
			log.Printf("[workload-source] Failed to read Pods for %s %s/%s: %v", kind, namespace, name, err)
			s.writeErrorCode(w, http.StatusInternalServerError, string(readreason.ReadError), "Radar could not read this workload's Pods")
		}
		return
	}
	if !current() {
		s.writeError(w, http.StatusServiceUnavailable, "cluster connection changed during read")
		return
	}

	canonicalKind := k8s.CanonicalWorkloadKind(kind)
	workloadRef := resourceid.NewRef(target.group, canonicalKind, namespace, name)

	deployment, deploymentUnknown, connChanged := s.resolveWorkloadDeployment(r, conn, cache, workloadRef)
	if connChanged || !current() {
		s.writeError(w, http.StatusServiceUnavailable, "cluster connection changed during read")
		return
	}

	var platformFor func(nodeName string) (v1.Platform, bool)
	if s.canRead(r, "", "nodes", "", "list") {
		platformFor = func(nodeName string) (v1.Platform, bool) {
			if nodeName == "" || !current() {
				return v1.Platform{}, false
			}
			obj, found, ok := cache.ReadableObject("nodes", "", nodeName)
			if !ok || !found {
				return v1.Platform{}, false
			}
			node, isNode := obj.(*corev1.Node)
			if !isNode || node == nil {
				return v1.Platform{}, false
			}
			info := node.Status.NodeInfo
			if info.OperatingSystem == "" || info.Architecture == "" {
				return v1.Platform{}, false
			}
			return v1.Platform{OS: info.OperatingSystem, Architecture: info.Architecture}, true
		}
	}

	inCluster := k8s.IsInCluster()
	includeCompleted := canonicalKind == "Job" || canonicalKind == "CronJob" || canonicalKind == "Workflow"
	strictPolicy := inCluster || s.authConfig.Enabled() || s.sharedListener()

	imgSources := images.DefaultSourceReader(inCluster).Read(r.Context(), images.SourceRequest{
		Pods:                pods,
		Platform:            platformFor,
		IncludeCompleted:    includeCompleted,
		StrictAddressPolicy: strictPolicy,
		Access: func(pod *corev1.Pod) images.RegistryAccess {
			if !current() {
				return images.RegistryAccess{}
			}
			access := s.registryAccess(r, cache, pod)
			if !current() {
				return images.RegistryAccess{}
			}
			return access
		},
	})
	if r.Context().Err() != nil {
		return
	}
	if !current() {
		s.writeError(w, http.StatusServiceUnavailable, "cluster connection changed during read")
		return
	}
	if imgSources == nil {
		imgSources = []images.ImageSource{}
	}

	resp := WorkloadSourceResponse{
		Workload:          workloadRef,
		ObservedAt:        time.Now().UTC().Format(time.RFC3339),
		Images:            imgSources,
		Deployment:        deployment,
		DeploymentUnknown: deploymentUnknown,
	}
	w.Header().Set("Cache-Control", "private, no-store")
	s.writeJSON(w, resp)
}

func (s *Server) resolveWorkloadDeployment(r *http.Request, conn *k8s.Connection, cache *k8s.ResourceCache, workloadRef resourceid.Ref) (*gitops.Deployment, *gitops.DeploymentUnknown, bool) {
	session, err := k8s.BeginOwnershipReadFor(conn, cache)
	if errors.Is(err, ownership.ErrCachesReplaced) {
		return nil, nil, true
	}
	if err != nil || len(session.Catalog().DependentKinds()) == 0 {
		return nil, &gitops.DeploymentUnknown{Reason: gitops.DeploymentUnknownManagerUnavailable}, false
	}

	catalog := session.Catalog()
	view := ownership.NewView(session, s.ownershipAccess(r, catalog))
	answer := view.Manager(workloadRef)
	if session.ValidateCaches() != nil {
		return nil, nil, true
	}
	if !answer.Subject.Present() {
		return nil, &gitops.DeploymentUnknown{Reason: gitops.DeploymentUnknownManagerAmbiguous}, false
	}

	ev := answer.Direct
	if answer.Via != nil {
		ev = *answer.Via
	}
	claims := make([]gitops.ManagerClaimSummary, len(ev.Claims))
	for i, c := range ev.Claims {
		claims[i] = gitops.ManagerClaimSummary{
			Source: c.Source,
			Check:  string(c.Check),
			Copied: c.Copied,
		}
	}

	lead, unknown := gitops.SelectDeployedManager(string(answer.State), answer.Lead, claims)
	if unknown != nil {
		return nil, unknown, false
	}

	exactAccess := s.agentOwnershipAccess(r, catalog)
	if exactAccess.CanRead(lead.GroupKind(), lead.Namespace) != ownership.Allowed {
		if session.ValidateCaches() != nil {
			return nil, nil, true
		}
		return nil, &gitops.DeploymentUnknown{Reason: gitops.DeploymentUnknownManagerUnreadable}, false
	}

	rs, ok := session.(relations.Session)
	if !ok {
		return nil, &gitops.DeploymentUnknown{Reason: gitops.DeploymentUnknownManagerUnreadable}, false
	}
	rawManager, read := rs.Borrow(lead)
	if session.ValidateCaches() != nil {
		return nil, nil, true
	}
	if read.State != ownership.Present {
		return nil, &gitops.DeploymentUnknown{Reason: gitops.DeploymentUnknownManagerUnreadable}, false
	}
	managerObj, ok := rawManager.(*unstructured.Unstructured)
	if !ok {
		return nil, &gitops.DeploymentUnknown{Reason: gitops.DeploymentUnknownManagerUnsupported}, false
	}

	lookupSource := func(srcRef resourceid.Ref) (*unstructured.Unstructured, bool) {
		if exactAccess.CanRead(srcRef.GroupKind(), srcRef.Namespace) != ownership.Allowed {
			return nil, false
		}
		srcObj, srcRead := rs.Borrow(srcRef)
		if srcRead.State != ownership.Present {
			return nil, false
		}
		u, ok := srcObj.(*unstructured.Unstructured)
		return u, ok
	}

	dep, unknown := gitops.ResolveDeployedSource(managerObj, lookupSource)
	if session.ValidateCaches() != nil {
		return nil, nil, true
	}
	return dep, unknown, false
}
