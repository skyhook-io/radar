package server

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"

	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/resourceactions"
	"github.com/skyhook-io/radar/internal/resourceactions/facts"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/readreason"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

var defaultPreviewFactsReader = facts.NewReader()

func previewFactsScope(def resourceactions.ActionDefinition) facts.Scope {
	if def.Scope != pkgactions.ScopeNamespaced {
		return facts.Scope{}
	}
	switch def.ID {
	case pkgactions.ActionDeploymentScale,
		pkgactions.ActionStatefulSetScale,
		pkgactions.ActionRolloutScale:
		return facts.Scope{Autoscaler: true, GitOps: true}
	case pkgactions.ActionServiceRouteToDeployment,
		pkgactions.ActionDeploymentRestart,
		pkgactions.ActionStatefulSetRestart,
		pkgactions.ActionDaemonSetRestart,
		pkgactions.ActionRolloutRestart,
		pkgactions.ActionDeploymentPause,
		pkgactions.ActionDeploymentResume,
		pkgactions.ActionDeploymentRollback,
		pkgactions.ActionStatefulSetRollback,
		pkgactions.ActionDaemonSetRollback,
		pkgactions.ActionRolloutRollback,
		pkgactions.ActionDeploymentSetImages,
		pkgactions.ActionStatefulSetSetImages,
		pkgactions.ActionDaemonSetSetImages,
		pkgactions.ActionCronJobSuspend,
		pkgactions.ActionCronJobResume,
		pkgactions.ActionJobSuspend,
		pkgactions.ActionJobResume,
		pkgactions.ActionSveltosProfilePause,
		pkgactions.ActionSveltosProfileResume,
		pkgactions.ActionScaledObjectPause,
		pkgactions.ActionScaledObjectResume,
		pkgactions.ActionScaledJobPause,
		pkgactions.ActionScaledJobResume:
		return facts.Scope{GitOps: true}
	default:
		return facts.Scope{}
	}
}

func (s *Server) previewFactsCollector(r *http.Request) resourceactions.FactsCollector {
	return func(ctx context.Context, def resourceactions.ActionDefinition, target pkgactions.ResolvedTarget, targetObj any) map[string]pkgactions.Fact {
		scope := previewFactsScope(def)
		if !scope.Autoscaler && !scope.GitOps {
			return map[string]pkgactions.Fact{}
		}
		var liveObj runtime.Object
		if targetObj != nil {
			obj, ok := targetObj.(runtime.Object)
			if !ok {
				return incompletePreviewFacts(scope, readreason.ReadError)
			}
			liveObj = obj
		}
		req := r.WithContext(ctx)
		var accessFn func(*ownership.Catalog) ownership.Access
		if auth.UserFromContext(ctx) != nil {
			accessFn = func(catalog *ownership.Catalog) ownership.Access {
				if s.permCache == nil {
					if s.requiresAuthenticatedIdentity(req) {
						return nil
					}
					return ownership.Unrestricted()
				}
				return facts.NewExactAccess(catalog, func(group, resource, namespace, verb string) (bool, bool) {
					return s.canReadDecision(req, group, resource, namespace, verb)
				})
			}
		}
		res := defaultPreviewFactsReader.Read(ctx, facts.Request{
			Scope:  scope,
			Target: resourceid.NewRef(def.Key.Group, def.Key.Kind, target.Namespace, target.Name),
			Object: liveObj,
			Access: accessFn,
		})
		return projectPreviewFacts(res)
	}
}

func incompletePreviewFacts(scope facts.Scope, reason readreason.Code) map[string]pkgactions.Fact {
	out := make(map[string]pkgactions.Fact, 2)
	if scope.Autoscaler {
		out[pkgactions.FactAutoscaler] = pkgactions.Fact{
			State:  pkgactions.FactStateIncomplete,
			Reason: string(reason),
		}
	}
	if scope.GitOps {
		out[pkgactions.FactGitOps] = pkgactions.Fact{
			State:  pkgactions.FactStateIncomplete,
			Reason: string(reason),
		}
	}
	return out
}

func projectPreviewFacts(res facts.Result) map[string]pkgactions.Fact {
	out := make(map[string]pkgactions.Fact, 2)
	if res.Autoscaler != nil {
		out[pkgactions.FactAutoscaler] = projectFact(res.Autoscaler, projectAutoscalerFactValue)
	}
	if res.GitOps != nil {
		out[pkgactions.FactGitOps] = projectFact(res.GitOps, projectGitOpsFactValue)
	}
	return out
}

func projectFact[T any, W any](f *facts.Fact[T], convert func(*T) *W) pkgactions.Fact {
	if f == nil {
		return pkgactions.Fact{State: pkgactions.FactStateIncomplete, Reason: string(readreason.ReadError)}
	}
	if f.State != facts.StateKnown {
		return pkgactions.Fact{
			State:  pkgactions.FactStateIncomplete,
			Reason: cmp.Or(string(f.Reason), string(readreason.ReadError)),
		}
	}
	if f.Value == nil {
		return pkgactions.Fact{State: pkgactions.FactStateKnown}
	}
	raw, err := json.Marshal(convert(f.Value))
	if err != nil {
		return pkgactions.Fact{State: pkgactions.FactStateIncomplete, Reason: string(readreason.ReadError)}
	}
	return pkgactions.Fact{
		State: pkgactions.FactStateKnown,
		Value: raw,
	}
}

func projectControllerRef(ref resourceid.Ref) pkgactions.FactControllerRef {
	return pkgactions.FactControllerRef{
		Group:     ref.Group,
		Kind:      ref.Kind,
		Namespace: ref.Namespace,
		Name:      ref.Name,
	}
}

func projectAutoscalerFactValue(v *facts.AutoscalerValue) *pkgactions.AutoscalerFactValue {
	controllers := make([]pkgactions.FactControllerRef, 0, len(v.Controllers))
	for _, ref := range v.Controllers {
		controllers = append(controllers, projectControllerRef(ref))
	}
	return &pkgactions.AutoscalerFactValue{Controllers: controllers}
}

func projectGitOpsFactValue(v *facts.GitOpsValue) *pkgactions.GitOpsFactValue {
	controllers := make([]pkgactions.GitOpsFactController, 0, len(v.Controllers))
	for _, c := range v.Controllers {
		controllers = append(controllers, pkgactions.GitOpsFactController{
			Group:     c.Ref.Group,
			Kind:      c.Ref.Kind,
			Namespace: c.Ref.Namespace,
			Name:      c.Ref.Name,
			Auto:      c.Policy.Auto,
			SelfHeal:  c.Policy.SelfHeal,
			Prune:     c.Policy.Prune,
			Suspended: c.Policy.Suspended,
		})
	}
	out := &pkgactions.GitOpsFactValue{
		Controllers: controllers,
	}
	if v.Via != nil {
		via := projectControllerRef(*v.Via)
		out.Via = &via
	}
	return out
}
