package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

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
	Workload          resourceid.Ref   `json:"workload"`
	ObservedAt        string           `json:"observedAt"`
	Images            []mcpImageSource `json:"images"`
	OmittedRows       int              `json:"omittedRows,omitempty"`
	Deployment        *mcpDeployment   `json:"deployment,omitempty"`
	DeploymentUnknown string           `json:"deploymentUnknown,omitempty"`
}

type mcpImageSource struct {
	Container         string               `json:"container"`
	Kind              images.ContainerKind `json:"kind"`
	Image             string               `json:"image,omitempty"`
	Digest            string               `json:"digest,omitempty"`
	Platform          string               `json:"platform,omitempty"`
	Pods              int                  `json:"pods"`
	Repository        *mcpSourceFact       `json:"repository,omitempty"`
	Revision          *mcpRevisionFact     `json:"revision,omitempty"`
	RevisionCandidate *mcpRevisionFact     `json:"revisionCandidate,omitempty"`
	Provenance        string               `json:"provenance"`
	PlatformAssumed   bool                 `json:"platformAssumed,omitempty"`
	Unknown           string               `json:"unknown,omitempty"`
}

type mcpSourceFact struct {
	Value   string             `json:"value"`
	From    imagesource.Origin `json:"from"`
	Suspect string             `json:"suspect,omitempty"`
}

type mcpRevisionFact struct {
	Short   string             `json:"short,omitempty"`
	Value   string             `json:"value"`
	From    imagesource.Origin `json:"from"`
	Suspect string             `json:"suspect,omitempty"`
}

type mcpDeployment struct {
	Scope          string                    `json:"scope"`
	Manager        resourceid.Ref            `json:"manager"`
	Tool           string                    `json:"tool"`
	SyncStatus     string                    `json:"syncStatus,omitempty"`
	Sources        []gitops.DeploymentSource `json:"sources"`
	OmittedSources int                       `json:"omittedSources,omitempty"`
	SyncedAt       string                    `json:"syncedAt,omitempty"`
	LatestRevision string                    `json:"latestRevision,omitempty"`
	SourceCurrent  *bool                     `json:"sourceCurrent,omitempty"`
}

func shortCommitRevision(rev string) string {
	if len(rev) < 7 {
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
		Value:   f.Value,
		From:    f.Origin,
		Suspect: f.Suspect,
	}
}

func projectMCPRevision(f *imagesource.Fact) *mcpRevisionFact {
	if f == nil {
		return nil
	}
	return &mcpRevisionFact{
		Short:   shortCommitRevision(f.Value),
		Value:   f.Value,
		From:    f.Origin,
		Suspect: f.Suspect,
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
			Repository:        projectMCPFact(img.Source.Repository),
			Revision:          projectMCPRevision(img.Source.Revision),
			RevisionCandidate: projectMCPRevision(img.Source.RevisionCandidate),
			Provenance:        img.Provenance,
			PlatformAssumed:   img.PlatformAssumed,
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
		Workload:    resp.Workload,
		ObservedAt:  resp.ObservedAt,
		Images:      rows,
		OmittedRows: len(resp.Images) - limit,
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
			LatestRevision: dep.LatestRevision,
			SourceCurrent:  dep.SourceCurrent,
		}
	}
	if resp.DeploymentUnknown != nil {
		proj.DeploymentUnknown = resp.DeploymentUnknown.Reason
	}

	// Enforce the 8 KiB ceiling even under worst-case max-length URLs/paths.
	for {
		raw, err := json.Marshal(proj)
		if err != nil || len(raw) <= mcpWorkloadSourceMaxBytes {
			break
		}
		if len(proj.Images) > 0 {
			proj.Images = proj.Images[:len(proj.Images)-1]
			proj.OmittedRows++
			continue
		}
		if proj.Deployment != nil && len(proj.Deployment.Sources) > 0 {
			proj.Deployment.Sources = proj.Deployment.Sources[:len(proj.Deployment.Sources)-1]
			proj.Deployment.OmittedSources++
			continue
		}
		break
	}
	return proj
}

func mcpImagePodReadDecision(ctx context.Context, namespace string) (bool, bool) {
	return canReadInNamespaceDecision(ctx, "", "pods", namespace, "get")
}

func mcpImageExecDecision(ctx context.Context, namespace string) (bool, bool) {
	if k8s.ForceDisableExec {
		return false, true
	}
	user, perms, authoritative := resolveUserPermsDecision(ctx)
	if user == nil {
		return false, false
	}
	if !authoritative {
		perms = nil
	}
	conn := k8s.BoundOrCurrent(ctx)
	client, generation := conn.Client(), conn.ClientGeneration()
	question := pkgauth.AccessReviewQuestion{Verb: "create", Group: "", Resource: "pods/exec", Namespace: namespace}
	return accessReviews.Decide(ctx, user, perms, strconv.FormatUint(generation, 10), question, func(ctx context.Context) (bool, bool) {
		if client == nil {
			return false, false
		}
		status, err := pkgauth.ReviewSubjectAccess(ctx, client, user.Username, user.Groups, authv1.ResourceAttributes{
			Verb: "create", Resource: "pods", Subresource: "exec", Namespace: namespace,
		})
		if err != nil {
			log.Printf("[mcp] Failed to authorize pods/exec in %s: %v", k8s.SanitizeForLog(namespace), err)
			return false, false
		}
		return status.Allowed, status.EvaluationError == ""
	})
}

func mcpImagePullSecretDecision(ctx context.Context, namespace, secretName string) (bool, bool) {
	user, perms, authoritative := resolveUserPermsDecision(ctx)
	if user == nil {
		return false, false
	}
	if allowed, ok := mcpImageExecDecision(ctx, namespace); allowed && ok {
		return true, true
	}
	if !authoritative {
		perms = nil
	}
	conn := k8s.BoundOrCurrent(ctx)
	client, generation := conn.Client(), conn.ClientGeneration()
	question := pkgauth.AccessReviewQuestion{Verb: "get", Group: "", Resource: "secrets/" + secretName, Namespace: namespace}
	return accessReviews.Decide(ctx, user, perms, strconv.FormatUint(generation, 10), question, func(ctx context.Context) (bool, bool) {
		if client == nil {
			return false, false
		}
		// Include Name so resourceNames-restricted Secret grants apply.
		status, err := pkgauth.ReviewSubjectAccess(ctx, client, user.Username, user.Groups, authv1.ResourceAttributes{
			Verb: "get", Resource: "secrets", Namespace: namespace, Name: secretName,
		})
		if err != nil {
			log.Printf("[mcp] Failed to authorize pull secret %s/%s: %v", k8s.SanitizeForLog(namespace), k8s.SanitizeForLog(secretName), err)
			return false, false
		}
		return status.Allowed, status.EvaluationError == ""
	})
}

func mcpRegistryAccess(ctx context.Context, cache *k8s.ResourceCache, pod *corev1.Pod, authEnabled, sharedListener bool) images.RegistryAccess {
	return server.ResolveRegistryAccess(cache, pod, server.RegistryAccessChecks{
		UserPresent:    pkgauth.UserFromContext(ctx) != nil,
		AuthEnabled:    authEnabled,
		SharedListener: sharedListener,
		CanGetPods: func(namespace string) (bool, bool) {
			return mcpImagePodReadDecision(ctx, namespace)
		},
		CanExecPods: func(namespace string) (bool, bool) {
			return mcpImageExecDecision(ctx, namespace)
		},
		CanGetPullSecret: func(namespace, secretName string) (bool, bool) {
			return mcpImagePullSecretDecision(ctx, namespace, secretName)
		},
	})
}

func attachWorkloadSource(ctx context.Context, cache *k8s.ResourceCache, result map[string]any, kind, group, namespace, name string, uid types.UID) {
	targetGroup, targetResource, supported := server.WorkloadSourceTarget(kind, group)
	if !supported {
		result["sourceError"] = fmt.Sprintf("source is not available for %s (Deployment, ReplicaSet, StatefulSet, DaemonSet, Rollout, Job, CronJob, and Workflow only)", kind)
		return
	}
	if cache == nil {
		result["sourceError"] = "resource cache not available"
		return
	}

	admission, err := k8s.CaptureServingConnection()
	if err != nil {
		result["sourceError"] = "cluster connection not serving"
		return
	}
	// One deadline covers the entire include=source facet (admission/Pod/Node
	// SARs, workload discovery, ownership, and registry reads); readCtx tracks
	// caller disconnect (via stopsWhenCallerLeaves) and connection retirement
	// separately so pre-registry timeouts fail with a timeout sourceError while
	// budget exhaustion during registry reads yields budget_exhausted rows.
	facetDeadline := time.Now().Add(mcpWorkloadSourceBudget)
	boundCtx := admission.Bind(ctx)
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
	if conn == nil || conn.ResourceCache() != cache || !resourceReadCacheIsCurrent(cache) {
		result["sourceError"] = "cluster connection changed during read"
		return
	}
	current := func() bool {
		return k8s.StillBound(boundCtx) && resourceReadCacheIsCurrent(cache) && conn.ResourceCache() == cache
	}
	reportFacetCtxError := func() bool {
		if !current() {
			result["sourceError"] = "cluster connection changed during read"
			return true
		}
		if readCtx.Err() != nil {
			result["sourceError"] = "workload source lookup canceled"
			return true
		}
		if facetCtx.Err() != nil {
			result["sourceError"] = "workload source lookup timed out"
			return true
		}
		return false
	}

	policy, hasPolicy := server.WorkloadSourcePolicyFromContext(readCtx)
	userPresent := pkgauth.UserFromContext(readCtx) != nil
	authEnabled := hasPolicy && policy.AuthEnabled
	if authEnabled && !userPresent {
		result["sourceError"] = "authentication required to read workload source"
		return
	}

	ns, nsCheckFailed := filterNamespacesForUserWithStatus(facetCtx, []string{namespace})
	if nsCheckFailed {
		if reportFacetCtxError() {
			return
		}
		result["sourceError"] = fmt.Sprintf("authorization check unavailable for namespace %s", namespace)
		return
	}
	if readscope.NoNamespaceAccess(ns) {
		result["sourceError"] = fmt.Sprintf("no access to namespace %s", namespace)
		return
	}
	if allowed, checked := canReadInNamespaceDecision(facetCtx, targetGroup, targetResource, namespace, "get"); !allowed {
		if !checked {
			if reportFacetCtxError() {
				return
			}
			result["sourceError"] = fmt.Sprintf("authorization check unavailable for %s read in namespace %s", targetResource, namespace)
		} else {
			result["sourceError"] = fmt.Sprintf("no access to %s in namespace %s", targetResource, namespace)
		}
		return
	}
	if allowed, checked := canReadInNamespaceDecision(facetCtx, "", "pods", namespace, "list"); !allowed {
		if !checked {
			if reportFacetCtxError() {
				return
			}
			result["sourceError"] = fmt.Sprintf("authorization check unavailable for pods list in namespace %s", namespace)
		} else {
			result["sourceError"] = fmt.Sprintf("no access to pods in namespace %s: requires list pods", namespace)
		}
		return
	}
	if allowed, checked := mcpImagePodReadDecision(facetCtx, namespace); !allowed {
		if !checked {
			if reportFacetCtxError() {
				return
			}
			result["sourceError"] = fmt.Sprintf("authorization check unavailable for pod read in namespace %s", namespace)
		} else {
			result["sourceError"] = fmt.Sprintf("no access to pods in namespace %s: requires get pods", namespace)
		}
		return
	}
	if reportFacetCtxError() {
		return
	}

	local, _ := readCtx.Value(runtimeLocalCallerKey{}).(bool)
	sharedListener := !local
	if hasPolicy {
		sharedListener = policy.SharedListener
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
		RegistryAccess: func(reqCtx context.Context, pod *corev1.Pod) images.RegistryAccess {
			return mcpRegistryAccess(reqCtx, cache, pod, authEnabled, sharedListener)
		},
		OwnershipAccess: func(catalog *ownership.Catalog) ownership.Access {
			return namespaceOwnershipAccess(facetCtx, catalog)
		},
		ExactOwnershipAccess: func(catalog *ownership.Catalog) ownership.Access {
			return ownershipAccess(facetCtx, catalog)
		},
	})
	if err != nil {
		switch {
		case errors.Is(err, server.ErrWorkloadSourceChanged), !current():
			result["sourceError"] = "cluster connection or workload changed during read"
		case errors.Is(err, context.Canceled):
			result["sourceError"] = "workload source lookup canceled"
		case errors.Is(err, context.DeadlineExceeded):
			result["sourceError"] = "workload source lookup timed out"
		case errors.Is(err, k8s.ErrWorkloadNotFound), errors.Is(err, k8s.ErrUnknownDynamicKind):
			result["sourceError"] = "workload not found"
		case errors.Is(err, k8s.ErrWorkloadCacheWarming):
			result["sourceError"] = "workload ownership is still loading; try again shortly"
		case errors.Is(err, k8s.ErrWorkloadAccessDenied):
			result["sourceError"] = "Radar cannot read the resources that establish workload ownership"
		default:
			log.Printf("[mcp] Failed to read workload source for %s/%s/%s: %v", kind, namespace, name, err)
			result["sourceError"] = "Radar could not read this workload's source"
		}
		return
	}

	result["source"] = projectMCPWorkloadSource(resp)
}
