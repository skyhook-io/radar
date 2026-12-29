package server

import (
	"log"
	"net/http"
	"slices"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/internal/k8s"
	controllerhealth "github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

// DashboardGitOpsControllers is the Home dashboard summary of in-cluster
// GitOps controller pod health. Nil (not "empty Controllers") when no
// controllers are discovered, so the card disappears on non-GitOps clusters.
//
// Status collapses per-controller rows: per-row "pending" rolls up to
// "degraded" so the card-level tone only branches on healthy/degraded/crashing,
// plus "unknown" when a controller namespace's Pods could not be read and
// nothing read is worse than healthy.
type DashboardGitOpsControllers struct {
	Status      string                      `json:"status"`
	Controllers []DashboardGitOpsController `json:"controllers"`
	// UnreadNamespaces names only controller namespaces the caller
	// can see but can't list Pods in.
	UnreadNamespaces []string `json:"unreadNamespaces,omitempty"`
	// UncheckedTools are the tools ("argocd", "fluxcd", "sveltos") whose controller
	// namespace the caller may not list Pods in, named or not. It follows the
	// caller's access and Radar's own Pod collection, never whether the
	// namespace exists, so a caller who can't see it learns nothing from it.
	UncheckedTools []string `json:"uncheckedTools,omitempty"`
}

// DashboardGitOpsController is a single controller's pod health row.
// summarizeControllerForDashboard is the sole producer; the Ready/Total
// invariant (0 <= Ready <= Total) is established there.
type DashboardGitOpsController struct {
	Name      string `json:"name"`
	Tool      string `json:"tool"`
	Namespace string `json:"namespace"`
	Ready     int    `json:"ready"`
	Total     int    `json:"total"`
	// Status: one of ctrlStatus*. The aggregate (parent) collapses pending
	// into degraded; per-row keeps them distinct.
	Status string `json:"status"`
	// CrashReason is the pod-level reason (CrashLoopBackOff, Error) when at
	// least one pod is crashing — points the operator at where to dig.
	CrashReason string `json:"crashReason,omitempty"`
}

const (
	ctrlStatusHealthy  = "healthy"
	ctrlStatusDegraded = "degraded"
	ctrlStatusCrashing = "crashing"
	ctrlStatusPending  = "pending"
	ctrlStatusUnknown  = "unknown"

	ctrlToolArgoCD  = "argocd"
	ctrlToolFluxCD  = "fluxcd"
	ctrlToolSveltos = "sveltos"
)

// gitopsControllerProbe is a label selector + namespace pair to look up.
// Independent of pkg/finalizers/catalog.go's catalog: that one is
// for finalizer resolution, this one for dashboard discovery.
type gitopsControllerProbe struct {
	Name      string
	Tool      string
	Namespace string
	LabelKey  string
	LabelVal  string
	// Reconciler marks the controller every install of the tool runs. When
	// the tool's other controllers are found and this one isn't, it was
	// scaled to zero or removed, and the objects it reconciles keep a status
	// nothing is updating.
	Reconciler bool
	// ReconcilesKind/ReconcilesGroup name the kind an optional controller
	// reconciles: where that kind is served, the controller counts as a
	// Reconciler, since its objects keep a Ready status nothing refreshes.
	ReconcilesKind  string
	ReconcilesGroup string
}

var gitopsControllerProbes = []gitopsControllerProbe{
	// Argo CD: single application-controller (often deployed as a
	// 2-replica StatefulSet for HA in larger installs).
	{
		Name: "argocd-application-controller", Tool: ctrlToolArgoCD, Namespace: "argocd",
		LabelKey: "app.kubernetes.io/name", LabelVal: "argocd-application-controller", Reconciler: true,
	},
	// Argo CD: server (API + UI). Without it, controller still reconciles
	// but the Argo CLI/UI is unreachable — non-fatal but worth surfacing.
	{
		Name: "argocd-server", Tool: ctrlToolArgoCD, Namespace: "argocd",
		LabelKey: "app.kubernetes.io/name", LabelVal: "argocd-server",
	},
	// Argo CD: repo-server (manifest rendering / git-clone). Load-bearing —
	// without it, no sync attempts succeed because manifests can't be rendered.
	{
		Name: "argocd-repo-server", Tool: ctrlToolArgoCD, Namespace: "argocd",
		LabelKey: "app.kubernetes.io/name", LabelVal: "argocd-repo-server",
	},
	// Flux: per-controller catalog. The operator's actual install may
	// not include all of them (e.g. notification-controller is optional);
	// missing controllers are simply omitted from the summary.
	{Name: "source-controller", Tool: ctrlToolFluxCD, Namespace: "flux-system", LabelKey: "app", LabelVal: "source-controller", Reconciler: true},
	{Name: "kustomize-controller", Tool: ctrlToolFluxCD, Namespace: "flux-system", LabelKey: "app", LabelVal: "kustomize-controller", ReconcilesKind: "Kustomization", ReconcilesGroup: "kustomize.toolkit.fluxcd.io"},
	{Name: "helm-controller", Tool: ctrlToolFluxCD, Namespace: "flux-system", LabelKey: "app", LabelVal: "helm-controller", ReconcilesKind: "HelmRelease", ReconcilesGroup: "helm.toolkit.fluxcd.io"},
	{Name: "notification-controller", Tool: ctrlToolFluxCD, Namespace: "flux-system", LabelKey: "app", LabelVal: "notification-controller"},
	{Name: "image-reflector-controller", Tool: ctrlToolFluxCD, Namespace: "flux-system", LabelKey: "app", LabelVal: "image-reflector-controller"},
	// All addon-controller shards share the Pod label. sc-manager supplies
	// readiness for SveltosClusters, but Cluster API targets don't require it.
	{Name: "addon-controller", Tool: ctrlToolSveltos, Namespace: "projectsveltos", LabelKey: "control-plane", LabelVal: "addon-controller", Reconciler: true},
	{Name: "sc-manager", Tool: ctrlToolSveltos, Namespace: "projectsveltos", LabelKey: "control-plane", LabelVal: "sc-manager"},
}

// getDashboardGitOpsControllers walks the static probe catalog, queries
// matching pods from the cache, and rolls up the per-controller health
// into a single response. Returns nil when no controllers are detected and
// the caller could check every controller namespace.
//
// The controllers' health bears on every GitOps object the caller can
// see, so their namespaces are probed whatever the namespace picker narrowed
// the request to, each behind the caller's own list pods check. A controller
// namespace that check doesn't admit (denied or errored), or whose Pods Radar
// doesn't collect, is reported in UnreadNamespaces instead of letting the card
// read healthy or vanish, but only when the caller can see that namespace and
// Radar knows it exists, so a cluster without GitOps doesn't read "unknown".
func (s *Server) getDashboardGitOpsControllers(r *http.Request, cache *k8s.ResourceCache) *DashboardGitOpsControllers {
	if cache == nil {
		return nil
	}
	discovery := k8s.BoundOrCurrent(r.Context()).Discovery()
	profilesServed := discovery != nil && (discovery.HasKindInGroup("ClusterProfile", sveltos.ConfigGroup) ||
		discovery.HasKindInGroup("Profile", sveltos.ConfigGroup))
	reconciler := func(probe gitopsControllerProbe) bool {
		if probe.Reconciler {
			return true
		}
		return probe.ReconcilesKind != "" && discovery != nil && discovery.HasKindInGroup(probe.ReconcilesKind, probe.ReconcilesGroup)
	}
	readable := map[string]bool{}
	podReadable := func(ns string) bool {
		ok, seen := readable[ns]
		if !seen {
			_, ok, _ = s.podReadNamespaces(r, []string{ns})
			// Radar's own Pod collection must be there and synced, not just configured.
			ok = ok && cache.Pods() != nil && cache.AssessKindRead(k8score.Pods, []string{ns}).Complete
			readable[ns] = ok
		}
		return ok
	}
	// Unread is reported only for a namespace the caller can see, whatever the
	// picker says, so the card never discloses one they can't.
	var visible []string
	visibleRead := false
	reportable := func(ns string) bool {
		if !visibleRead {
			visible, visibleRead = s.getUserNamespaces(r, nil), true
		}
		if visible != nil && !slices.Contains(visible, ns) {
			return false
		}
		if nsLister := cache.Namespaces(); nsLister != nil && cache.IsKindReady(k8score.Namespaces) {
			_, err := nsLister.Get(ns)
			return err == nil
		}
		// Without Radar's own namespace list, only a namespace the caller's
		// allowlist names is known to be there.
		return visible != nil
	}

	out := &DashboardGitOpsControllers{}
	var absentReconcilers []gitopsControllerProbe
	for _, probe := range gitopsControllerProbes {
		if probe.Tool == ctrlToolSveltos && !profilesServed {
			continue
		}
		if !podReadable(probe.Namespace) {
			if !slices.Contains(out.UncheckedTools, probe.Tool) {
				out.UncheckedTools = append(out.UncheckedTools, probe.Tool)
			}
			if !slices.Contains(out.UnreadNamespaces, probe.Namespace) && reportable(probe.Namespace) {
				out.UnreadNamespaces = append(out.UnreadNamespaces, probe.Namespace)
			}
			continue
		}
		pods, err := cache.Pods().Pods(probe.Namespace).List(labels.Everything())
		if err != nil {
			// Distinguish RBAC denial from other lookup failures. Both
			// paths skip the probe (the card silently misses controllers
			// the operator can't see), but logging the RBAC case gives
			// ops a way to discover that GitOps controllers exist but
			// the user's token can't reach their namespace — otherwise
			// "card hidden" reads identically to "no GitOps installed".
			if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
				log.Printf("[dashboard/gitops] RBAC denied listing pods in %s for controller probe %s — controller may be running but user lacks namespace access", probe.Namespace, probe.Name)
			} else {
				log.Printf("[dashboard/gitops] Failed to list pods in %s for controller probe %s: %v", probe.Namespace, probe.Name, err)
			}
			continue
		}
		var matched []*corev1.Pod
		for _, p := range pods {
			if p.Labels[probe.LabelKey] == probe.LabelVal {
				matched = append(matched, p)
			}
		}
		if len(matched) == 0 {
			if reconciler(probe) {
				absentReconcilers = append(absentReconcilers, probe)
			}
			continue
		}
		ctrl := summarizeControllerForDashboard(probe, matched)
		out.Controllers = append(out.Controllers, ctrl)
	}
	for _, probe := range absentReconcilers {
		// Profile CRDs can outlive an uninstall. Only infer a stopped controller
		// when we can place the installation in the namespace we checked.
		peerRunning := slices.ContainsFunc(out.Controllers, func(c DashboardGitOpsController) bool { return c.Tool == probe.Tool })
		if peerRunning || (probe.Tool == ctrlToolSveltos && reportable(probe.Namespace)) {
			out.Controllers = append(out.Controllers, DashboardGitOpsController{Name: probe.Name, Tool: probe.Tool, Namespace: probe.Namespace, Status: ctrlStatusDegraded})
		}
	}

	if len(out.Controllers) == 0 && len(out.UncheckedTools) == 0 {
		return nil
	}
	if out.Controllers == nil {
		out.Controllers = []DashboardGitOpsController{}
	}
	out.Status = aggregateControllerStatus(out.Controllers)
	// With no controller checked there's no verdict, even when the unread
	// namespace is one the caller can't see. A tool left unchecked beside
	// healthy controllers of another stays in UncheckedTools only: a Radar that
	// doesn't collect flux-system says nothing about Argo CD.
	if len(out.Controllers) == 0 || (len(out.UnreadNamespaces) > 0 && out.Status == ctrlStatusHealthy) {
		out.Status = ctrlStatusUnknown
	}
	return out
}

// summarizeControllerForDashboard distills the pod slice into the
// per-controller card row. Logic mirrors the shared controller-health summarizer but emits structured fields rather than a string
// (the dashboard card renders bespoke chrome around the data).
func summarizeControllerForDashboard(probe gitopsControllerProbe, pods []*corev1.Pod) DashboardGitOpsController {
	health := controllerhealth.SummarizeControllerPods(pods)
	status := ctrlStatusHealthy
	switch {
	case health.Crashing > 0:
		status = ctrlStatusCrashing
	case health.Ready < health.Total:
		if health.Pending > 0 && health.Ready == 0 {
			status = ctrlStatusPending
		} else {
			status = ctrlStatusDegraded
		}
	}
	return DashboardGitOpsController{
		Name:        probe.Name,
		Tool:        probe.Tool,
		Namespace:   probe.Namespace,
		Ready:       health.Ready,
		Total:       health.Total,
		Status:      status,
		CrashReason: health.CrashReason,
	}
}

// aggregateControllerStatus rolls up multiple controller statuses into
// one card-level status. The worst per-controller state dominates: any
// crashing controller drives the card to "crashing"; any degraded /
// pending controller drives "degraded"; otherwise "healthy".
//
// We distinguish "crashing" from "degraded" at the aggregate level so
// the home card's tone (red vs amber) matches the severity an operator
// expects when scanning the dashboard at a glance.
func aggregateControllerStatus(ctrls []DashboardGitOpsController) string {
	worst := ctrlStatusHealthy
	rank := func(s string) int {
		switch s {
		case ctrlStatusCrashing:
			return 3
		case ctrlStatusDegraded, ctrlStatusPending:
			return 2
		case ctrlStatusHealthy:
			return 1
		default:
			return 0
		}
	}
	for _, c := range ctrls {
		if rank(c.Status) > rank(worst) {
			worst = c.Status
			// Normalize "pending" to "degraded" at the card level —
			// operationally the same triage path (look at the pod) and
			// keeping the aggregate vocabulary tight prevents the
			// frontend from needing four separate tone branches.
			if worst == ctrlStatusPending {
				worst = ctrlStatusDegraded
			}
		}
	}
	return worst
}
