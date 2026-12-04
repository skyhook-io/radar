package server

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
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

// ErrWorkloadSourceChanged reports that the cluster connection, target workload,
// or its GitOps manager changed while assembling a WorkloadSourceResponse.
var ErrWorkloadSourceChanged = errors.New("cluster connection or workload changed during read")

// ErrWorkloadSourceUnsupportedKind reports that the requested kind/group does
// not support workload source assembly.
var ErrWorkloadSourceUnsupportedKind = errors.New("only deployments, replicasets, statefulsets, daemonsets, rollouts, jobs, cronjobs, and workflows are supported")

// WorkloadSourceTarget resolves a singular or plural workload kind (and
// optional API group) to its canonical API group and plural resource name.
// When group is non-empty, it must match the workload's group so a colliding
// CRD kind in another API group is not misclassified.
func WorkloadSourceTarget(kind, group string) (targetGroup, resource string, ok bool) {
	target, found := workloadSourceTargets[strings.ToLower(strings.TrimSpace(kind))]
	if !found {
		return "", "", false
	}
	if group != "" && group != target.group {
		return "", "", false
	}
	return target.group, target.resource, true
}

// WorkloadSourceOptions configures AssembleWorkloadSource for both the REST
// handler and MCP get_resource include=source.
type WorkloadSourceOptions struct {
	Conn                *k8s.Connection
	Cache               *k8s.ResourceCache
	StillCurrent        func() bool
	Kind                string
	Group               string
	Namespace           string
	Name                string
	ExpectedWorkloadUID types.UID
	CanListNodes        func(ctx context.Context) bool
	StrictAddressPolicy bool
	Budget              time.Duration
	Deadline            time.Time
	// AnnotationContext, when set, is the parent context (before Deadline was
	// added) used to derive the short post-read annotation timeout so a
	// budget-exhausted partial read still resolves runningSince/previous while
	// honoring caller cancellation and connection retirement.
	AnnotationContext    context.Context
	RegistryAccess       func(ctx context.Context, pod *corev1.Pod) images.RegistryAccess
	OwnershipAccess      func(catalog *ownership.Catalog) ownership.Access
	ExactOwnershipAccess func(catalog *ownership.Catalog) ownership.Access
	// CacheOnly reads image source evidence without contacting a registry
	// (see images.SourceRequest.CacheOnly).
	CacheOnly bool
	// CanReadReplicaSets gates rebuilt ReplicaSet history rows and dating a
	// Deployment's digest by its ReplicaSet's creation; nil skips both.
	CanReadReplicaSets func(ctx context.Context) bool
}

// AssembleWorkloadSource builds WorkloadSourceResponse (container image source
// evidence plus cache-only GitOps manager deployment source) using caller-scoped
// authorization callbacks. Both REST /api/workloads/.../source and MCP
// get_resource include=source call this function.
func AssembleWorkloadSource(ctx context.Context, opts WorkloadSourceOptions) (*WorkloadSourceResponse, error) {
	kindLower := strings.ToLower(strings.TrimSpace(opts.Kind))
	targetGroup, _, ok := WorkloadSourceTarget(kindLower, opts.Group)
	if !ok {
		return nil, ErrWorkloadSourceUnsupportedKind
	}
	if opts.Cache == nil {
		return nil, errors.New("resource cache not available")
	}
	current := opts.StillCurrent
	if current == nil {
		current = func() bool {
			return opts.Conn == nil || opts.Conn.ResourceCache() == opts.Cache
		}
	}

	if !current() {
		return nil, ErrWorkloadSourceChanged
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	pods, workloadUID, err := k8s.WorkloadPodsWithUID(ctx, opts.Cache, kindLower, opts.Namespace, opts.Name)
	if err != nil {
		if !current() {
			return nil, ErrWorkloadSourceChanged
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if !current() {
		return nil, ErrWorkloadSourceChanged
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if opts.ExpectedWorkloadUID != "" && workloadUID != "" && workloadUID != opts.ExpectedWorkloadUID {
		return nil, ErrWorkloadSourceChanged
	}

	canonicalKind := k8s.CanonicalWorkloadKind(kindLower)
	workloadRef := resourceid.NewRef(targetGroup, canonicalKind, opts.Namespace, opts.Name)

	deployment, deploymentUnknown, managerRef, managerUID, changed := resolveWorkloadDeployment(
		opts.Conn,
		opts.Cache,
		opts.OwnershipAccess,
		opts.ExactOwnershipAccess,
		workloadRef,
		workloadUID,
	)
	if changed || !current() {
		return nil, ErrWorkloadSourceChanged
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	var platformFor func(nodeName string) (v1.Platform, bool)
	if opts.CanListNodes != nil && len(pods) > 0 {
		var nodeAuthOnce sync.Once
		var canListNodes bool
		platformFor = func(nodeName string) (v1.Platform, bool) {
			if nodeName == "" || !current() || ctx.Err() != nil {
				return v1.Platform{}, false
			}
			nodeAuthOnce.Do(func() {
				nodeCtx := ctx
				var cancel context.CancelFunc
				if !opts.Deadline.IsZero() {
					nodeCtx, cancel = context.WithDeadline(ctx, opts.Deadline)
					defer cancel()
				}
				canListNodes = opts.CanListNodes(nodeCtx)
			})
			if !canListNodes || !current() {
				return v1.Platform{}, false
			}
			return cachedNodePlatform(opts.Cache, nodeName)
		}
	}

	inCluster := k8s.IsInCluster()
	includeCompleted := canonicalKind == "Job" || canonicalKind == "CronJob" || canonicalKind == "Workflow"
	var accessFn func(context.Context, *corev1.Pod) images.RegistryAccess
	if opts.RegistryAccess != nil {
		accessFn = func(reqCtx context.Context, pod *corev1.Pod) images.RegistryAccess {
			if reqCtx.Err() != nil || !current() {
				return images.RegistryAccess{}
			}
			access := opts.RegistryAccess(reqCtx, pod)
			if reqCtx.Err() != nil || !current() {
				return images.RegistryAccess{}
			}
			return access
		}
	}

	imgSources := images.DefaultSourceReader(inCluster).Read(ctx, images.SourceRequest{
		Pods:                pods,
		Platform:            platformFor,
		IncludeCompleted:    includeCompleted,
		StrictAddressPolicy: opts.StrictAddressPolicy,
		Budget:              opts.Budget,
		Deadline:            opts.Deadline,
		Access:              accessFn,
		CacheOnly:           opts.CacheOnly,
	})
	if !current() {
		return nil, ErrWorkloadSourceChanged
	}
	if ctx.Err() != nil {
		// When opts.Deadline expires during registry reads, SourceReader.Read
		// already marks unreached rows budget_exhausted; keep that partial
		// response while still failing on cancellation or an earlier parent
		// deadline.
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) || opts.Deadline.IsZero() || time.Now().Before(opts.Deadline) {
			return nil, ctx.Err()
		}
	}
	if workloadUID != "" {
		if curUID, ok := k8s.WorkloadObjectUID(opts.Cache, canonicalKind, opts.Namespace, opts.Name); !ok || curUID != workloadUID {
			return nil, ErrWorkloadSourceChanged
		}
	}
	if managerUID != "" && !managerUIDMatches(opts.Conn, opts.Cache, managerRef, managerUID) {
		return nil, ErrWorkloadSourceChanged
	}
	if !current() {
		return nil, ErrWorkloadSourceChanged
	}
	if imgSources == nil {
		imgSources = []images.ImageSource{}
	}

	templateContainers, _ := k8s.WorkloadTemplateContainers(opts.Cache, canonicalKind, opts.Namespace, opts.Name)
	templateImages, _ := k8s.WorkloadTemplateImages(opts.Cache, canonicalKind, opts.Namespace, opts.Name)

	annotateParent := ctx
	if opts.AnnotationContext != nil {
		annotateParent = opts.AnnotationContext
	}
	if annotateParent.Err() != nil {
		return nil, annotateParent.Err()
	}
	annotateCtx, cancelAnnotate := context.WithTimeout(annotateParent, runningSinceAnnotationTimeout)
	defer cancelAnnotate()
	annotateRunningSince(annotateCtx, opts, imgSources, pods, workloadRef, workloadUID)
	imageSetBy := readCachedImageSetBy(opts.Cache, workloadRef, workloadUID)
	if !current() {
		return nil, ErrWorkloadSourceChanged
	}
	if annotateParent.Err() != nil {
		return nil, annotateParent.Err()
	}

	return &WorkloadSourceResponse{
		Workload:           workloadRef,
		ObservedAt:         time.Now().UTC().Format(time.RFC3339),
		Images:             imgSources,
		Deployment:         deployment,
		DeploymentUnknown:  deploymentUnknown,
		TemplateContainers: templateContainers,
		TemplateImages:     templateImages,
		ImageSetBy:         imageSetBy,
	}, nil
}

// WorkloadSourceResponse is the wire shape for
// GET /api/workloads/{kind}/{namespace}/{name}/source.
type WorkloadSourceResponse struct {
	Workload          resourceid.Ref            `json:"workload"`
	ObservedAt        string                    `json:"observedAt"`
	Images            []images.ImageSource      `json:"images"`
	Deployment        *gitops.Deployment        `json:"deployment,omitempty"`
	DeploymentUnknown *gitops.DeploymentUnknown `json:"deploymentUnknown,omitempty"`
	// TemplateContainers names the containers and init containers declared in
	// the workload's own Pod template. Image rows whose container is absent
	// were added to the Pods by something else, such as a service-mesh
	// injector. Omitted when the template can't be read (Workflows, Rollouts
	// that reference another workload).
	TemplateContainers []string `json:"templateContainers,omitempty"`
	// TemplateImages maps each template container name to its current declared
	// image string for internal consumers (e.g. MCP runningCode cohort matching);
	// not emitted on the REST wire.
	TemplateImages map[string]string `json:"-"`
	// ImageSetBy names, per regular container in spec.template.spec.containers
	// (init containers and native sidecars are not included), the field manager
	// that owns its image on the workload, captured from managedFields by the
	// informer transform. Deployments, StatefulSets and DaemonSets only.
	ImageSetBy map[string]k8s.RunningCodeSetter `json:"imageSetBy,omitempty"`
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

	inCluster := k8s.IsInCluster()
	strictPolicy := inCluster || s.authConfig.Enabled() || s.sharedListener() || cloud.IsAuthenticatedTunnelRequest(r.Context())

	resp, err := AssembleWorkloadSource(readCtx, WorkloadSourceOptions{
		Conn:         conn,
		Cache:        cache,
		StillCurrent: current,
		Kind:         kind,
		Namespace:    namespace,
		Name:         name,
		CanListNodes: func(ctx context.Context) bool {
			return s.canRead(r.WithContext(ctx), "", "nodes", "", "list")
		},
		StrictAddressPolicy: strictPolicy,
		RegistryAccess: func(ctx context.Context, pod *corev1.Pod) images.RegistryAccess {
			return s.workloadSourceRegistryAccess(r.WithContext(ctx), cache, pod)
		},
		OwnershipAccess: func(catalog *ownership.Catalog) ownership.Access {
			return s.ownershipAccess(readReq, catalog)
		},
		ExactOwnershipAccess: func(catalog *ownership.Catalog) ownership.Access {
			return s.agentOwnershipAccess(readReq, catalog)
		},
		CanReadReplicaSets: func(ctx context.Context) bool {
			allowed, _ := s.canReadDecision(r.WithContext(ctx), "apps", "replicasets", namespace, "get")
			return allowed
		},
	})
	if err != nil {
		if errors.Is(err, ErrWorkloadSourceChanged) || !current() {
			s.writeError(w, http.StatusServiceUnavailable, "cluster connection or workload changed during read")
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

func managerUIDMatches(conn *k8s.Connection, cache *k8s.ResourceCache, managerRef resourceid.Ref, wantUID types.UID) bool {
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

func resolveWorkloadDeployment(
	conn *k8s.Connection,
	cache *k8s.ResourceCache,
	ownershipAccessFn func(*ownership.Catalog) ownership.Access,
	exactOwnershipAccessFn func(*ownership.Catalog) ownership.Access,
	workloadRef resourceid.Ref,
	workloadUID types.UID,
) (*gitops.Deployment, *gitops.DeploymentUnknown, resourceid.Ref, types.UID, bool) {
	session, err := k8s.BeginOwnershipReadFor(conn, cache)
	if errors.Is(err, ownership.ErrCachesReplaced) {
		return nil, nil, resourceid.Ref{}, "", true
	}
	if err != nil || len(session.Catalog().DependentKinds()) == 0 {
		return nil, &gitops.DeploymentUnknown{Reason: gitops.DeploymentUnknownManagerUnavailable}, resourceid.Ref{}, "", false
	}

	catalog := session.Catalog()
	viewAccess := ownership.Unrestricted()
	if ownershipAccessFn != nil {
		viewAccess = ownershipAccessFn(catalog)
	}
	view := ownership.NewView(session, viewAccess)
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

	exactAccess := viewAccess
	if exactOwnershipAccessFn != nil {
		exactAccess = exactOwnershipAccessFn(catalog)
	}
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
