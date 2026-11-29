package server

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/auth"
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

func (s *Server) authorizeWorkloadSourceRead(w http.ResponseWriter, r *http.Request, target workloadReadTarget, namespace string, current func() bool) bool {
	if auth.UserFromContext(r.Context()) != nil && s.permCache == nil {
		s.writeError(w, http.StatusServiceUnavailable, "failed to authorize workload read in namespace "+namespace)
		return false
	}
	ns, failed := s.getUserNamespacesWithStatus(r, []string{namespace})
	if failed {
		if current != nil && !current() {
			s.writeError(w, http.StatusServiceUnavailable, "cluster connection changed during read")
			return false
		}
		s.writeError(w, http.StatusServiceUnavailable, "failed to authorize access to namespace "+namespace)
		return false
	}
	if readscope.NoNamespaceAccess(ns) {
		s.writeError(w, http.StatusForbidden, "no access to namespace "+namespace)
		return false
	}
	if allowed, checked := s.canReadDecision(r, target.group, target.resource, namespace, "get"); !allowed {
		if !checked {
			if current != nil && !current() {
				s.writeError(w, http.StatusServiceUnavailable, "cluster connection changed during read")
				return false
			}
			s.writeError(w, http.StatusServiceUnavailable, "failed to authorize "+target.resource+" read in namespace "+namespace)
			return false
		}
		s.writeError(w, http.StatusForbidden, "no access to "+target.resource+" in namespace "+namespace)
		return false
	}
	if allowed, checked := s.canReadDecision(r, "", "pods", namespace, "list"); !allowed {
		if !checked {
			if current != nil && !current() {
				s.writeError(w, http.StatusServiceUnavailable, "cluster connection changed during read")
				return false
			}
			s.writeError(w, http.StatusServiceUnavailable, "failed to authorize pods list in namespace "+namespace)
			return false
		}
		s.writeError(w, http.StatusForbidden, "no access to pods in namespace "+namespace)
		return false
	}
	return true
}

// handleWorkloadSource returns the workload's container images' source evidence
// (provenance, OCI labels, DD_GIT_* env) together with the workload's GitOps
// manager deployment source.
//
// Authorization mirrors /workloads/{kind}/{namespace}/{name}/pods (namespace
// access, workload get, list pods; plus CronJob) and image inspection's
// `get pods` check. Pod discovery uses ownership-based k8s.WorkloadPods so
// sibling workloads and bare Pods sharing labels are excluded. Registry
// credentials come from s.workloadSourceRegistryAccess: a signed-in user who
// can get the Pod may use Radar's own credentials and the Pod's pull Secrets
// for this metadata-only read; without a user the rules match image inspection,
// so shared unauthenticated listeners receive no ambient Radar credentials. Node platform lookups require `list nodes`; otherwise
// images leave platform empty with platformAssumed=true and resolve only when
// the image is single-platform or all multi-arch children (up to 4) agree,
// reporting platform_unknown otherwise. The deployment
// block reads strictly from the connection-bound informer cache via the REST
// ownership view (s.ownershipAccess) and verifies exact `get` access
// (s.agentOwnershipAccess) on the manager and any Flux sources.
func (s *Server) handleWorkloadSource(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !s.requireConnected(w) {
		return
	}

	kind := strings.ToLower(chi.URLParam(r, "kind"))
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	target, ok := workloadSourceTargets[kind]
	if !ok {
		s.writeError(w, http.StatusBadRequest, "only deployments, replicasets, statefulsets, daemonsets, rollouts, jobs, cronjobs, and workflows are supported")
		return
	}

	admission, boundCtx, err := k8s.BoundServingAdmission(r.Context())
	if err != nil {
		s.writeError(w, http.StatusServiceUnavailable, "cluster connection not serving")
		return
	}
	r = r.WithContext(boundCtx)
	readCtx, cancelRead := context.WithCancel(boundCtx)
	defer cancelRead()
	if done := admission.Done(); done != nil {
		go func() {
			select {
			case <-done:
				cancelRead()
			case <-readCtx.Done():
			}
		}()
	}

	readReq := r.WithContext(readCtx)

	conn := admission.Connection()
	cache := conn.ResourceCache()
	if cache == nil {
		s.writeError(w, http.StatusServiceUnavailable, "resource cache not available")
		return
	}
	current := func() bool {
		return k8s.StillBound(boundCtx) && conn.ResourceCache() == cache
	}

	if !s.authorizeWorkloadSourceRead(w, readReq, target, namespace, current) {
		return
	}
	if allowed, checked := s.imagePodReadDecision(readReq, namespace); !allowed {
		if !checked {
			if !current() {
				s.writeError(w, http.StatusServiceUnavailable, "cluster connection changed during read")
				return
			}
			s.writeError(w, http.StatusServiceUnavailable, "failed to authorize pod read in namespace "+namespace)
			return
		}
		s.writeError(w, http.StatusForbidden, "no access to pods in namespace "+namespace+": requires get pods")
		return
	}
	if !current() {
		s.writeError(w, http.StatusServiceUnavailable, "cluster connection changed during read")
		return
	}

	pods, workloadUID, err := k8s.WorkloadPodsWithUID(readCtx, cache, kind, namespace, name)
	if err != nil {
		if !current() {
			s.writeError(w, http.StatusServiceUnavailable, "cluster connection changed during read")
			return
		}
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

	deployment, deploymentUnknown, managerRef, managerUID, changed := s.resolveWorkloadDeployment(readReq, conn, cache, workloadRef, workloadUID)
	if changed || !current() {
		s.writeError(w, http.StatusServiceUnavailable, "cluster connection or workload changed during read")
		return
	}

	var platformFor func(nodeName string) (v1.Platform, bool)
	if s.canRead(readReq, "", "nodes", "", "list") {
		platformFor = func(nodeName string) (v1.Platform, bool) {
			if nodeName == "" || !current() {
				return v1.Platform{}, false
			}
			return cachedNodePlatform(cache, nodeName)
		}
	}

	inCluster := k8s.IsInCluster()
	includeCompleted := canonicalKind == "Job" || canonicalKind == "CronJob" || canonicalKind == "Workflow"
	strictPolicy := inCluster || s.authConfig.Enabled() || s.sharedListener()

	imgSources := images.DefaultSourceReader(inCluster).Read(readCtx, images.SourceRequest{
		Pods:                pods,
		Platform:            platformFor,
		IncludeCompleted:    includeCompleted,
		StrictAddressPolicy: strictPolicy,
		Access: func(ctx context.Context, pod *corev1.Pod) images.RegistryAccess {
			if ctx.Err() != nil || !current() {
				return images.RegistryAccess{}
			}
			access := s.workloadSourceRegistryAccess(r.WithContext(ctx), cache, pod)
			if ctx.Err() != nil || !current() {
				return images.RegistryAccess{}
			}
			return access
		},
	})
	if !current() {
		s.writeError(w, http.StatusServiceUnavailable, "cluster connection changed during read")
		return
	}
	if r.Context().Err() != nil {
		return
	}
	if workloadUID != "" {
		if curUID, ok := k8s.WorkloadObjectUID(cache, canonicalKind, namespace, name); !ok || curUID != workloadUID {
			s.writeError(w, http.StatusServiceUnavailable, "workload changed during read")
			return
		}
	}
	if managerUID != "" && !s.managerUIDMatches(conn, cache, managerRef, managerUID) {
		s.writeError(w, http.StatusServiceUnavailable, "manager changed during read")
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
	s.writeJSON(w, resp)
}

// cachedNodePlatform looks up a Node's OS and architecture from the informer
// cache, returning ok=false when the cache or node is absent or incomplete.
func cachedNodePlatform(cache *k8s.ResourceCache, nodeName string) (v1.Platform, bool) {
	if nodeName == "" || cache == nil {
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

func (s *Server) managerUIDMatches(conn *k8s.Connection, cache *k8s.ResourceCache, managerRef resourceid.Ref, wantUID types.UID) bool {
	session, err := k8s.BeginOwnershipReadFor(conn, cache)
	if err != nil {
		return false
	}
	rs, ok := session.(relations.Session)
	if !ok {
		return false
	}
	raw, read := rs.Borrow(managerRef)
	if session.ValidateCaches() != nil || read.State != ownership.Present {
		return false
	}
	u, ok := raw.(*unstructured.Unstructured)
	return ok && u.GetUID() == wantUID
}

func (s *Server) resolveWorkloadDeployment(r *http.Request, conn *k8s.Connection, cache *k8s.ResourceCache, workloadRef resourceid.Ref, workloadUID types.UID) (*gitops.Deployment, *gitops.DeploymentUnknown, resourceid.Ref, types.UID, bool) {
	session, err := k8s.BeginOwnershipReadFor(conn, cache)
	if errors.Is(err, ownership.ErrCachesReplaced) {
		return nil, nil, resourceid.Ref{}, "", true
	}
	if err != nil || len(session.Catalog().DependentKinds()) == 0 {
		return nil, &gitops.DeploymentUnknown{Reason: gitops.DeploymentUnknownManagerUnavailable}, resourceid.Ref{}, "", false
	}

	catalog := session.Catalog()
	view := ownership.NewView(session, s.ownershipAccess(r, catalog))
	answer := view.Manager(workloadRef)
	if session.ValidateCaches() != nil {
		return nil, nil, resourceid.Ref{}, "", true
	}
	if !answer.Subject.Present() {
		if answer.Subject.Access == ownership.Allowed {
			if workloadUID != "" && answer.Subject.Read.State == ownership.Absent {
				return nil, nil, resourceid.Ref{}, "", true
			}
			if answer.Subject.Read.State == ownership.Unavailable {
				return nil, &gitops.DeploymentUnknown{Reason: gitops.DeploymentUnknownManagerUnavailable}, resourceid.Ref{}, "", false
			}
		}
		return nil, &gitops.DeploymentUnknown{Reason: gitops.DeploymentUnknownManagerUnknown}, resourceid.Ref{}, "", false
	}
	if workloadUID != "" && answer.Subject.Read.Object.UID != workloadUID {
		return nil, nil, resourceid.Ref{}, "", true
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

	// Unknown means nothing names a manager but some managers' records couldn't
	// be checked. With the whole controller chain read, that is "none found".
	if answer.State == ownership.ManagerUnknown && answer.ChainEnd == "" {
		return nil, &gitops.DeploymentUnknown{Reason: gitops.DeploymentUnknownNoManagerFound}, resourceid.Ref{}, "", false
	}

	lead, unknown := gitops.SelectDeployedManager(string(answer.State), answer.Lead, claims)
	if unknown != nil {
		return nil, unknown, resourceid.Ref{}, "", false
	}

	// Capture the manager UID observed during ownership resolution so a
	// same-name manager recreation before rs.Borrow(lead) is detected.
	var expectedManagerUID types.UID
	for _, m := range view.RecordingManagers(ev.Object).Managers {
		if m.Ref == lead {
			expectedManagerUID = m.UID
			break
		}
	}

	exactAccess := s.agentOwnershipAccess(r, catalog)
	switch exactAccess.CanRead(lead.GroupKind(), lead.Namespace) {
	case ownership.Allowed:
	case ownership.Undecided:
		if session.ValidateCaches() != nil {
			return nil, nil, resourceid.Ref{}, "", true
		}
		return nil, &gitops.DeploymentUnknown{Reason: gitops.DeploymentUnknownManagerUnavailable}, resourceid.Ref{}, "", false
	default:
		if session.ValidateCaches() != nil {
			return nil, nil, resourceid.Ref{}, "", true
		}
		return nil, &gitops.DeploymentUnknown{Reason: gitops.DeploymentUnknownManagerUnreadable}, resourceid.Ref{}, "", false
	}

	rs, ok := session.(relations.Session)
	if !ok {
		return nil, &gitops.DeploymentUnknown{Reason: gitops.DeploymentUnknownManagerUnreadable}, resourceid.Ref{}, "", false
	}
	rawManager, read := rs.Borrow(lead)
	if session.ValidateCaches() != nil {
		return nil, nil, resourceid.Ref{}, "", true
	}
	if read.State != ownership.Present {
		if expectedManagerUID != "" {
			return nil, nil, resourceid.Ref{}, "", true
		}
		return nil, &gitops.DeploymentUnknown{Reason: gitops.DeploymentUnknownManagerUnreadable}, resourceid.Ref{}, "", false
	}
	managerObj, ok := rawManager.(*unstructured.Unstructured)
	if !ok {
		return nil, &gitops.DeploymentUnknown{Reason: gitops.DeploymentUnknownManagerUnsupported}, resourceid.Ref{}, "", false
	}
	managerUID := managerObj.GetUID()
	if expectedManagerUID != "" && managerUID != expectedManagerUID {
		return nil, nil, resourceid.Ref{}, "", true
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
		return nil, nil, resourceid.Ref{}, "", true
	}
	return dep, unknown, lead, managerUID, false
}
