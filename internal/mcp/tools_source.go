package mcp

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/images"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/internal/server"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/ownership"
)

// mcpWorkloadSourceBudget caps total registry lookup wall time for MCP
// get_resource include=source; rows not reached within the budget report
// budget_exhausted. Overridable in tests.
var mcpWorkloadSourceBudget = 5 * time.Second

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

	conn := admission.Connection()
	if conn == nil || conn.ResourceCache() != cache || !resourceReadCacheIsCurrent(cache) {
		result["sourceError"] = "cluster connection changed during read"
		return
	}
	current := func() bool {
		return k8s.StillBound(boundCtx) && resourceReadCacheIsCurrent(cache) && conn.ResourceCache() == cache
	}

	policy, hasPolicy := server.WorkloadSourcePolicyFromContext(boundCtx)
	userPresent := pkgauth.UserFromContext(boundCtx) != nil
	authEnabled := hasPolicy && policy.AuthEnabled
	if authEnabled && !userPresent {
		result["sourceError"] = "authentication required to read workload source"
		return
	}

	ns, nsCheckFailed := filterNamespacesForUserWithStatus(boundCtx, []string{namespace})
	if nsCheckFailed {
		result["sourceError"] = fmt.Sprintf("authorization check unavailable for namespace %s", namespace)
		return
	}
	if readscope.NoNamespaceAccess(ns) {
		result["sourceError"] = fmt.Sprintf("no access to namespace %s", namespace)
		return
	}
	if allowed, checked := canReadInNamespaceDecision(boundCtx, targetGroup, targetResource, namespace, "get"); !allowed {
		if !checked {
			result["sourceError"] = fmt.Sprintf("authorization check unavailable for %s read in namespace %s", targetResource, namespace)
		} else {
			result["sourceError"] = fmt.Sprintf("no access to %s in namespace %s", targetResource, namespace)
		}
		return
	}
	if allowed, checked := canReadInNamespaceDecision(boundCtx, "", "pods", namespace, "list"); !allowed {
		if !checked {
			result["sourceError"] = fmt.Sprintf("authorization check unavailable for pods list in namespace %s", namespace)
		} else {
			result["sourceError"] = fmt.Sprintf("no access to pods in namespace %s: requires list pods", namespace)
		}
		return
	}
	if allowed, checked := mcpImagePodReadDecision(boundCtx, namespace); !allowed {
		if !checked {
			result["sourceError"] = fmt.Sprintf("authorization check unavailable for pod read in namespace %s", namespace)
		} else {
			result["sourceError"] = fmt.Sprintf("no access to pods in namespace %s: requires get pods", namespace)
		}
		return
	}
	if !current() {
		result["sourceError"] = "cluster connection changed during read"
		return
	}

	local, _ := boundCtx.Value(runtimeLocalCallerKey{}).(bool)
	sharedListener := !local
	if hasPolicy {
		sharedListener = policy.SharedListener
	}
	inCluster := k8s.IsInCluster()
	strictPolicy := inCluster || authEnabled || sharedListener || userPresent

	resp, err := server.AssembleWorkloadSource(readCtx, server.WorkloadSourceOptions{
		Conn:                conn,
		Cache:               cache,
		StillCurrent:        current,
		Kind:                kind,
		Group:               group,
		Namespace:           namespace,
		Name:                name,
		ExpectedWorkloadUID: uid,
		CanListNodes:        canReadInNamespace(boundCtx, "", "nodes", "", "list"),
		StrictAddressPolicy: strictPolicy,
		Budget:              mcpWorkloadSourceBudget,
		RegistryAccess: func(reqCtx context.Context, pod *corev1.Pod) images.RegistryAccess {
			return mcpRegistryAccess(reqCtx, cache, pod, authEnabled, sharedListener)
		},
		OwnershipAccess: func(catalog *ownership.Catalog) ownership.Access {
			return ownershipAccess(boundCtx, catalog)
		},
		ExactOwnershipAccess: func(catalog *ownership.Catalog) ownership.Access {
			return ownershipAccess(boundCtx, catalog)
		},
	})
	if err != nil {
		switch {
		case errors.Is(err, server.ErrWorkloadSourceChanged):
			result["sourceError"] = "cluster connection or workload changed during read"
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

	result["source"] = resp
}
