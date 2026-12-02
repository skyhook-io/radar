package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/images"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/internal/server"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/imagesource"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// mcpWorkloadSourceBudget caps total wall time for the entire MCP get_resource
// include=source facet (admission/Pod/Node SARs, ownership, and registry reads);
// image rows not reached within the budget report budget_exhausted. Overridable
// in tests.
var mcpWorkloadSourceBudget = 5 * time.Second

const (
	mcpWorkloadSourceMaxRows              = 10
	mcpWorkloadSourceMaxDeploymentSources = 4
	mcpWorkloadSourceMaxBytes             = 8 << 10
	mcpWorkloadSourceMaxImageBytes        = 256
)

type mcpWorkloadSource struct {
	Workload          resourceid.Ref            `json:"workload"`
	ObservedAt        string                    `json:"observedAt"`
	Images            []mcpImageSource          `json:"images"`
	OmittedRows       int                       `json:"omittedRows,omitempty"`
	Deployment        *mcpDeployment            `json:"deployment,omitempty"`
	DeploymentUnknown *gitops.DeploymentUnknown `json:"deploymentUnknown,omitempty"`
	// TemplateContainers lets an agent tell the workload's own containers from
	// ones injected into its Pods (a mesh proxy) when comparing environments.
	TemplateContainers []string `json:"templateContainers,omitempty"`
	// ImageSetBy maps each regular template container name to the field manager
	// that owns its image on the workload now (init containers and native
	// sidecars are not included).
	ImageSetBy map[string]string `json:"imageSetBy,omitempty"`
}

type mcpImageSource struct {
	Container         string                `json:"container"`
	Kind              images.ContainerKind  `json:"kind"`
	Image             string                `json:"image,omitempty"`
	Digest            string                `json:"digest,omitempty"`
	Platform          string                `json:"platform,omitempty"`
	Pods              int                   `json:"pods"`
	NewestPodAt       string                `json:"newestPodAt,omitempty"`
	Repository        *mcpSourceFact        `json:"repository,omitempty"`
	Revision          *mcpRevisionFact      `json:"revision,omitempty"`
	RevisionCandidate *mcpRevisionFact      `json:"revisionCandidate,omitempty"`
	Provenance        string                `json:"provenance"`
	PlatformAssumed   bool                  `json:"platformAssumed,omitempty"`
	Unknown           string                `json:"unknown,omitempty"`
	RunningSince      string                `json:"runningSince,omitempty"`
	RunningSinceFrom  string                `json:"runningSinceFrom,omitempty"`
	Previous          *images.PreviousImage `json:"previous,omitempty"`
}

type mcpSourceFact struct {
	Value          string             `json:"value"`
	From           imagesource.Origin `json:"from"`
	Suspect        string             `json:"suspect,omitempty"`
	SuspectBecause string             `json:"suspectBecause,omitempty"`
}

type mcpRevisionFact struct {
	Short          string             `json:"short,omitempty"`
	Value          string             `json:"value"`
	From           imagesource.Origin `json:"from"`
	Suspect        string             `json:"suspect,omitempty"`
	SuspectBecause string             `json:"suspectBecause,omitempty"`
}

type mcpDeployment struct {
	Scope          string                    `json:"scope"`
	Manager        resourceid.Ref            `json:"manager"`
	Tool           string                    `json:"tool"`
	SyncStatus     string                    `json:"syncStatus,omitempty"`
	Sources        []gitops.DeploymentSource `json:"sources"`
	OmittedSources int                       `json:"omittedSources,omitempty"`
	SyncedAt       string                    `json:"syncedAt,omitempty"`
	SourceCurrent  *bool                     `json:"sourceCurrent,omitempty"`
}

func shortCommitRevision(rev string) string {
	if len(rev) != 40 && len(rev) != 64 {
		return ""
	}
	for i := 0; i < len(rev); i++ {
		c := rev[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return ""
		}
	}
	return rev[:7]
}

func projectMCPFact(f *imagesource.Fact) *mcpSourceFact {
	if f == nil {
		return nil
	}
	return &mcpSourceFact{
		Value:          f.Value,
		From:           f.Origin,
		Suspect:        f.Suspect,
		SuspectBecause: f.SuspectBecause,
	}
}

func projectMCPRevision(f *imagesource.Fact) *mcpRevisionFact {
	if f == nil {
		return nil
	}
	return &mcpRevisionFact{
		Short:          shortCommitRevision(f.Value),
		Value:          f.Value,
		From:           f.Origin,
		Suspect:        f.Suspect,
		SuspectBecause: f.SuspectBecause,
	}
}

func compactImageDigest(digest string) string {
	if _, d, ok := strings.Cut(digest, "@"); ok {
		return d
	}
	return digest
}

func compactImageRef(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !utf8.ValidString(raw) {
		return ""
	}
	for _, r := range raw {
		if unicode.IsControl(r) || !unicode.IsPrint(r) {
			return ""
		}
	}
	if len(raw) <= mcpWorkloadSourceMaxImageBytes {
		return raw
	}
	cut := 0
	for i := range raw {
		if i > mcpWorkloadSourceMaxImageBytes {
			break
		}
		cut = i
	}
	return raw[:cut]
}

func projectMCPPrevious(prev *images.PreviousImage) *images.PreviousImage {
	if prev == nil {
		return nil
	}
	out := images.PreviousImage{
		Revision:   prev.Revision,
		Repository: prev.Repository,
		Image:      compactImageRef(prev.Image),
		Digest:     compactImageDigest(prev.Digest),
	}
	if out == (images.PreviousImage{}) {
		return nil
	}
	return &out
}

func projectMCPImageSetBy(setBy map[string]k8s.RunningCodeSetter) map[string]string {
	if len(setBy) == 0 {
		return nil
	}
	out := make(map[string]string, len(setBy))
	for container, setter := range setBy {
		if setter.Manager != "" {
			out[container] = setter.Manager
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func projectMCPWorkloadSource(resp *server.WorkloadSourceResponse) *mcpWorkloadSource {
	if resp == nil {
		return nil
	}
	limit := min(len(resp.Images), mcpWorkloadSourceMaxRows)
	rows := make([]mcpImageSource, 0, limit)
	for _, img := range resp.Images[:limit] {
		digest := compactImageDigest(img.Digest)
		row := mcpImageSource{
			Container:         img.Container,
			Kind:              img.Kind,
			Digest:            digest,
			Platform:          img.Platform,
			Pods:              img.Pods,
			NewestPodAt:       img.NewestPodAt,
			Repository:        projectMCPFact(img.Source.Repository),
			Revision:          projectMCPRevision(img.Source.Revision),
			RevisionCandidate: projectMCPRevision(img.Source.RevisionCandidate),
			Provenance:        img.Provenance,
			PlatformAssumed:   img.PlatformAssumed,
			RunningSince:      img.RunningSince,
			RunningSinceFrom:  img.RunningSinceFrom,
			Previous:          projectMCPPrevious(img.Previous),
		}
		if digest == "" {
			row.Image = compactImageRef(img.Image)
		}
		if img.Unknown != nil {
			row.Unknown = img.Unknown.Reason
		}
		rows = append(rows, row)
	}

	proj := &mcpWorkloadSource{
		Workload:           resp.Workload,
		ObservedAt:         resp.ObservedAt,
		Images:             rows,
		OmittedRows:        len(resp.Images) - limit,
		TemplateContainers: resp.TemplateContainers,
		ImageSetBy:         projectMCPImageSetBy(resp.ImageSetBy),
	}
	if resp.Deployment != nil {
		dep := resp.Deployment
		srcLimit := min(len(dep.Sources), mcpWorkloadSourceMaxDeploymentSources)
		sources := make([]gitops.DeploymentSource, srcLimit)
		copy(sources, dep.Sources[:srcLimit])
		proj.Deployment = &mcpDeployment{
			Scope:          dep.Scope,
			Manager:        dep.Manager,
			Tool:           dep.Tool,
			SyncStatus:     dep.SyncStatus,
			Sources:        sources,
			OmittedSources: len(dep.Sources) - srcLimit,
			SyncedAt:       dep.SyncedAt,
			SourceCurrent:  dep.SourceCurrent,
		}
	}
	if resp.DeploymentUnknown != nil {
		du := *resp.DeploymentUnknown
		proj.DeploymentUnknown = &du
	}

	// Enforce the 8 KiB ceiling even under worst-case max-length URLs/paths.
	// Budget running evidence first: trim GitOps deployment sources and
	// residual metadata before dropping image rows.
	for {
		raw, err := json.Marshal(proj)
		if err != nil || len(raw) <= mcpWorkloadSourceMaxBytes {
			break
		}
		if proj.Deployment != nil && len(proj.Deployment.Sources) > 0 {
			proj.Deployment.Sources = proj.Deployment.Sources[:len(proj.Deployment.Sources)-1]
			proj.Deployment.OmittedSources++
			continue
		}
		if len(proj.TemplateContainers) > 0 {
			proj.TemplateContainers = nil
			continue
		}
		if len(proj.ImageSetBy) > 0 {
			proj.ImageSetBy = nil
			continue
		}
		trimmedPrev := false
		for i := len(proj.Images) - 1; i >= 0; i-- {
			if proj.Images[i].Previous != nil {
				proj.Images[i].Previous = nil
				trimmedPrev = true
				break
			}
		}
		if trimmedPrev {
			continue
		}
		if len(proj.Images) > 0 {
			proj.Images = proj.Images[:len(proj.Images)-1]
			proj.OmittedRows++
			continue
		}
		if proj.Deployment != nil {
			proj.Deployment = nil
			continue
		}
		if proj.DeploymentUnknown != nil {
			proj.DeploymentUnknown = nil
			continue
		}
		break
	}
	return proj
}

func mcpImagePodReadDecision(ctx context.Context, namespace string) (bool, bool) {
	return canReadInNamespaceDecision(ctx, "", "pods", namespace, "get")
}

func mcpRegistryAccess(ctx context.Context, cache *k8s.ResourceCache, pod *corev1.Pod, authEnabled, sharedListener bool) images.RegistryAccess {
	return server.ResolveRegistryAccess(cache, pod, server.RegistryAccessChecks{
		UserPresent:    pkgauth.UserFromContext(ctx) != nil,
		AuthEnabled:    authEnabled,
		SharedListener: sharedListener,
		MetadataOnly:   true,
		CanGetPods: func(namespace string) (bool, bool) {
			return mcpImagePodReadDecision(ctx, namespace)
		},
	})
}

func attachWorkloadSource(ctx context.Context, cache *k8s.ResourceCache, result map[string]any, kind, group, namespace, name string, uid types.UID) {
	resp, errMsg := readWorkloadSource(ctx, cache, kind, group, namespace, name, uid, false)
	if errMsg != "" {
		result["sourceError"] = errMsg
		return
	}
	result["source"] = projectMCPWorkloadSource(resp)
	if cr := projectMCPConfigRevision(resp.Deployment); cr != nil {
		result["configRevision"] = cr
	}
}

// readWorkloadSource applies the include=source gates and assembles the
// workload's source evidence. It returns a caller-facing message instead of a
// response when a gate refuses or the read fails. cacheOnly never contacts a
// registry.
func readWorkloadSource(ctx context.Context, cache *k8s.ResourceCache, kind, group, namespace, name string, uid types.UID, cacheOnly bool) (*server.WorkloadSourceResponse, string) {
	targetGroup, targetResource, supported := server.WorkloadSourceTarget(kind, group)
	if !supported {
		return nil, fmt.Sprintf("source is not available for %s (Deployment, ReplicaSet, StatefulSet, DaemonSet, Rollout, Job, CronJob, and Workflow only)", kind)
	}
	if cache == nil {
		return nil, "resource cache not available"
	}

	_, wasBound := k8s.AdmissionFrom(ctx)
	admission, boundCtx, err := k8s.BoundServingAdmission(ctx)
	if err != nil {
		if wasBound {
			return nil, "cluster connection changed during read"
		}
		return nil, "cluster connection not serving"
	}
	// One deadline covers the entire include=source facet (admission/Pod/Node
	// SARs, workload discovery, ownership, and registry reads); readCtx tracks
	// caller disconnect (via stopsWhenCallerLeaves) and connection retirement
	// separately so pre-registry timeouts fail with a timeout sourceError while
	// budget exhaustion during registry reads yields budget_exhausted rows.
	facetDeadline := time.Now().Add(mcpWorkloadSourceBudget)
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
	facetCtx, cancelFacet := context.WithDeadline(readCtx, facetDeadline)
	defer cancelFacet()

	conn := admission.Connection()
	if conn == nil || conn.ResourceCache() != cache || !resourceReadCacheIsCurrent(conn, cache) {
		return nil, "cluster connection changed during read"
	}
	current := func() bool {
		return k8s.StillBound(boundCtx) && resourceReadCacheIsCurrent(conn, cache) && conn.ResourceCache() == cache
	}
	facetCtxError := func() string {
		if !current() {
			return "cluster connection changed during read"
		}
		if readCtx.Err() != nil {
			return "workload source lookup canceled"
		}
		if facetCtx.Err() != nil {
			return "workload source lookup timed out"
		}
		return ""
	}

	policy, hasPolicy := server.WorkloadSourcePolicyFromContext(readCtx)
	userPresent := pkgauth.UserFromContext(readCtx) != nil
	authEnabled := hasPolicy && policy.AuthEnabled
	if authEnabled && !userPresent {
		return nil, "authentication required to read workload source"
	}

	ns, nsCheckFailed := filterNamespacesForUserWithStatus(facetCtx, []string{namespace})
	if nsCheckFailed {
		if msg := facetCtxError(); msg != "" {
			return nil, msg
		}
		return nil, fmt.Sprintf("authorization check unavailable for namespace %s", namespace)
	}
	if readscope.NoNamespaceAccess(ns) {
		return nil, fmt.Sprintf("no access to namespace %s", namespace)
	}
	if allowed, checked := canReadInNamespaceDecision(facetCtx, targetGroup, targetResource, namespace, "get"); !allowed {
		if !checked {
			if msg := facetCtxError(); msg != "" {
				return nil, msg
			}
			return nil, fmt.Sprintf("authorization check unavailable for %s read in namespace %s", targetResource, namespace)
		}
		return nil, fmt.Sprintf("no access to %s in namespace %s", targetResource, namespace)
	}
	if allowed, checked := canReadInNamespaceDecision(facetCtx, "", "pods", namespace, "list"); !allowed {
		if !checked {
			if msg := facetCtxError(); msg != "" {
				return nil, msg
			}
			return nil, fmt.Sprintf("authorization check unavailable for pods list in namespace %s", namespace)
		}
		return nil, fmt.Sprintf("no access to pods in namespace %s: requires list pods", namespace)
	}
	if allowed, checked := mcpImagePodReadDecision(facetCtx, namespace); !allowed {
		if !checked {
			if msg := facetCtxError(); msg != "" {
				return nil, msg
			}
			return nil, fmt.Sprintf("authorization check unavailable for pod read in namespace %s", namespace)
		}
		return nil, fmt.Sprintf("no access to pods in namespace %s: requires get pods", namespace)
	}
	if msg := facetCtxError(); msg != "" {
		return nil, msg
	}

	local, _ := readCtx.Value(runtimeLocalCallerKey{}).(bool)
	sharedListener := !local
	if hasPolicy {
		sharedListener = policy.SharedListener
	}
	if cloud.IsAuthenticatedTunnelRequest(readCtx) {
		sharedListener = true
	}
	inCluster := k8s.IsInCluster()
	strictPolicy := inCluster || authEnabled || sharedListener || userPresent

	resp, err := server.AssembleWorkloadSource(facetCtx, server.WorkloadSourceOptions{
		Conn:                conn,
		Cache:               cache,
		StillCurrent:        current,
		Kind:                kind,
		Group:               group,
		Namespace:           namespace,
		Name:                name,
		ExpectedWorkloadUID: uid,
		CanListNodes: func(nodeCtx context.Context) bool {
			return canReadInNamespace(nodeCtx, "", "nodes", "", "list")
		},
		StrictAddressPolicy: strictPolicy,
		Budget:              mcpWorkloadSourceBudget,
		Deadline:            facetDeadline,
		AnnotationContext:   readCtx,
		RegistryAccess: func(reqCtx context.Context, pod *corev1.Pod) images.RegistryAccess {
			return mcpRegistryAccess(reqCtx, cache, pod, authEnabled, sharedListener)
		},
		CacheOnly: cacheOnly,
		OwnershipAccess: func(catalog *ownership.Catalog) ownership.Access {
			return namespaceOwnershipAccess(facetCtx, catalog)
		},
		ExactOwnershipAccess: func(catalog *ownership.Catalog) ownership.Access {
			return ownershipAccess(facetCtx, catalog)
		},
		CanReadReplicaSets: func(rsCtx context.Context) bool {
			return canReadInNamespace(rsCtx, "apps", "replicasets", namespace, "get")
		},
	})
	if err != nil {
		switch {
		case errors.Is(err, server.ErrWorkloadSourceChanged), !current():
			return nil, "cluster connection or workload changed during read"
		case errors.Is(err, context.Canceled):
			return nil, "workload source lookup canceled"
		case errors.Is(err, context.DeadlineExceeded):
			return nil, "workload source lookup timed out"
		case errors.Is(err, k8s.ErrWorkloadNotFound), errors.Is(err, k8s.ErrUnknownDynamicKind):
			return nil, "workload not found"
		case errors.Is(err, k8s.ErrWorkloadCacheWarming):
			return nil, "workload ownership is still loading; try again shortly"
		case errors.Is(err, k8s.ErrWorkloadAccessDenied):
			return nil, "Radar cannot read the resources that establish workload ownership"
		default:
			log.Printf("[mcp] Failed to read workload source for %s/%s/%s: %v", kind, namespace, name, err)
			return nil, "Radar could not read this workload's source"
		}
	}
	return resp, ""
}
