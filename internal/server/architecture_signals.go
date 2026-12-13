package server

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/meaningfulchanges"
	"github.com/skyhook-io/radar/pkg/architecture"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/netpol"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

type archSignalOpts struct {
	enabled           bool
	podsClusterWide   bool
	podsNamespaces    []string
	netPolClusterWide bool
	netPolNamespaces  []string
	changeAllow       func(issuesapi.RecentChange) bool
	changeViewer      meaningfulchanges.Viewer
	reqCtx            context.Context
}

// archPodReadScope mirrors dashboardPolicyReadScope for Pods while requiring both
// list and get on core/v1 pods so Architecture never reveals pod-derived policy or
// privileged posture under a weaker gate than Radar's dedicated policy evaluator.
func (s *Server) archPodReadScope(r *http.Request, namespaces []string) (clusterWide bool, readable []string) {
	allNamespaces := namespaces == nil || (len(namespaces) == 0 && auth.UserFromContext(r.Context()) == nil)
	if allNamespaces {
		return s.canRead(r, "", "pods", "", "list") && s.canRead(r, "", "pods", "", "get"), nil
	}
	if len(namespaces) == 0 {
		return false, nil
	}
	for _, ns := range namespaces {
		if s.canRead(r, "", "pods", ns, "list") && s.canRead(r, "", "pods", ns, "get") {
			readable = append(readable, ns)
		}
	}
	return false, readable
}

// overlayArchitectureSignals shallow-clones the shared cached Structure graph and
// attaches per-user authorized lens signals (active pod health faults, privileged /
// hostNetwork posture, core Kubernetes NetworkPolicy selector matches, and recent
// meaningful changes). Never mutates the shared cached graph and never runs on MCP.
func overlayArchitectureSignals(
	ctx context.Context,
	conn *k8s.Connection,
	cache *k8s.ResourceCache,
	base *architecture.Graph,
	namespaces []string,
	sigOpts archSignalOpts,
) *architecture.Graph {
	if base == nil {
		return nil
	}
	out := *base
	out.Nodes = make([]architecture.Node, len(base.Nodes))
	copy(out.Nodes, base.Nodes)
	var cov architecture.GraphCoverage
	if base.Coverage != nil {
		cov = *base.Coverage
	}
	cov.SignalsIncluded = true
	out.Coverage = &cov

	// Map constituent workload keys ("ns/Kind/name") -> node indices in out.Nodes.
	wlToNodeIdx := make(map[string][]int, len(out.Nodes))
	for i := range out.Nodes {
		n := &out.Nodes[i]
		if n.Layer == architecture.LayerEntry || n.Layer == architecture.LayerExternal {
			continue
		}
		if len(n.Members) > 0 {
			for _, m := range n.Members {
				if m.Namespace != "" && m.Kind != "" && m.Name != "" {
					key := m.Namespace + "/" + m.Kind + "/" + m.Name
					wlToNodeIdx[key] = append(wlToNodeIdx[key], i)
				}
			}
		} else if n.Namespace != "" && n.Kind != "" && n.Name != "" {
			key := n.Namespace + "/" + n.Kind + "/" + n.Name
			wlToNodeIdx[key] = append(wlToNodeIdx[key], i)
		}
	}

	allowedNS := namespaceLookup(namespaces)
	podsAuthorized := sigOpts.podsClusterWide || len(sigOpts.podsNamespaces) > 0
	var podsAllowedNS map[string]bool
	if !sigOpts.podsClusterWide && len(sigOpts.podsNamespaces) > 0 {
		podsAllowedNS = make(map[string]bool, len(sigOpts.podsNamespaces))
		for _, ns := range sigOpts.podsNamespaces {
			podsAllowedNS[ns] = true
		}
	}
	cachePodsComplete := cache.AssessKindRead("pods", namespaces).Complete && cache.Pods() != nil
	cov.PodsComplete = cachePodsComplete &&
		(sigOpts.podsClusterWide || allNamespacesCovered(namespaces, sigOpts.podsNamespaces))

	// Lightweight discovery-only check for CNI policy CRDs (zero watches).
	if disc := conn.Discovery(); disc != nil {
		for _, gvk := range [][2]string{
			{"CiliumNetworkPolicy", "cilium.io"},
			{"CiliumClusterwideNetworkPolicy", "cilium.io"},
			{"NetworkPolicy", "crd.projectcalico.org"},
			{"GlobalNetworkPolicy", "crd.projectcalico.org"},
			{"NetworkPolicy", "projectcalico.org"},
			{"GlobalNetworkPolicy", "projectcalico.org"},
		} {
			if _, ok := disc.GetGVRWithGroup(gvk[0], gvk[1]); ok {
				cov.CNIPoliciesPresent = true
				break
			}
		}
	}

	// 1. Pod-level active health faults, privileged / hostNetwork posture, and K8s NetworkPolicy evaluation.
	// Strictly gated on caller Pod read permission (list+get) so cached Pods never leak across RBAC boundaries.
	if podsAuthorized && cachePodsComplete && ctx.Err() == nil {
		// Index live controller UIDs so recreated workloads with the same name never
		// inherit faults or posture from an earlier deleted instance's pods/ReplicaSets/Jobs.
		liveWorkloadUIDs := map[string]string{}
		if l := cache.Deployments(); l != nil {
			if items, err := l.List(labels.Everything()); err == nil {
				for _, d := range items {
					if nsAllowed(allowedNS, d.Namespace) && d.UID != "" {
						liveWorkloadUIDs[d.Namespace+"/Deployment/"+d.Name] = string(d.UID)
					}
				}
			}
		}
		if l := cache.StatefulSets(); l != nil {
			if items, err := l.List(labels.Everything()); err == nil {
				for _, s := range items {
					if nsAllowed(allowedNS, s.Namespace) && s.UID != "" {
						liveWorkloadUIDs[s.Namespace+"/StatefulSet/"+s.Name] = string(s.UID)
					}
				}
			}
		}
		if l := cache.DaemonSets(); l != nil {
			if items, err := l.List(labels.Everything()); err == nil {
				for _, d := range items {
					if nsAllowed(allowedNS, d.Namespace) && d.UID != "" {
						liveWorkloadUIDs[d.Namespace+"/DaemonSet/"+d.Name] = string(d.UID)
					}
				}
			}
		}
		if l := cache.CronJobs(); l != nil {
			if items, err := l.List(labels.Everything()); err == nil {
				for _, cj := range items {
					if nsAllowed(allowedNS, cj.Namespace) && cj.UID != "" {
						liveWorkloadUIDs[cj.Namespace+"/CronJob/"+cj.Name] = string(cj.UID)
					}
				}
			}
		}
		hasRollouts := false
		for k := range wlToNodeIdx {
			if strings.Contains(k, "/Rollout/") {
				hasRollouts = true
				break
			}
		}
		if hasRollouts {
			if items, err := cache.ListDynamicReadOnlyWithGroup(ctx, "Rollout", "", "argoproj.io"); err == nil {
				for _, ro := range items {
					if nsAllowed(allowedNS, ro.GetNamespace()) && ro.GetUID() != "" {
						liveWorkloadUIDs[ro.GetNamespace()+"/Rollout/"+ro.GetName()] = string(ro.GetUID())
					}
				}
			}
		}
		ownerUIDMatches := func(wKey, refUID string) bool {
			liveUID := liveWorkloadUIDs[wKey]
			if liveUID == "" || refUID == "" {
				return true
			}
			return liveUID == refUID
		}

		// Verify controller ownership by UID + API group all the way up to the live workload.
		rsOwnerByUID := map[string]string{}
		if rsLister := cache.ReplicaSets(); rsLister != nil {
			if rss, err := rsLister.List(labels.Everything()); err == nil {
				for _, rs := range rss {
					if !nsAllowed(allowedNS, rs.Namespace) {
						continue
					}
					for _, ref := range rs.OwnerReferences {
						if ref.Controller != nil && *ref.Controller {
							grp := resourceid.GroupFromAPIVersion(ref.APIVersion)
							if (ref.Kind == "Deployment" && grp == "apps") || (ref.Kind == "Rollout" && grp == "argoproj.io") {
								wKey := rs.Namespace + "/" + ref.Kind + "/" + ref.Name
								if ownerUIDMatches(wKey, string(ref.UID)) {
									rsOwnerByUID[string(rs.UID)] = wKey
								}
							}
							break
						}
					}
				}
			}
		}
		jobOwnerByUID := map[string]string{}
		jobActiveByUID := map[string]bool{}
		if jobLister := cache.Jobs(); jobLister != nil {
			if jobs, err := jobLister.List(labels.Everything()); err == nil {
				for _, j := range jobs {
					if !nsAllowed(allowedNS, j.Namespace) {
						continue
					}
					uid := string(j.UID)
					if uid != "" {
						liveWorkloadUIDs[j.Namespace+"/Job/"+j.Name] = uid
					}
					jobActiveByUID[uid] = j.Status.Active > 0
					for _, ref := range j.OwnerReferences {
						if ref.Controller != nil && *ref.Controller {
							if ref.Kind == "CronJob" && resourceid.GroupFromAPIVersion(ref.APIVersion) == "batch" {
								wKey := j.Namespace + "/CronJob/" + ref.Name
								if ownerUIDMatches(wKey, string(ref.UID)) {
									jobOwnerByUID[uid] = wKey
								}
							}
							break
						}
					}
				}
			}
		}

		// Pre-compile authorized Kubernetes NetworkPolicy selectors ONCE per policy per namespace.
		type compiledNetPol struct {
			name    string
			sel     labels.Selector
			ingress bool
			egress  bool
		}
		var npByNS map[string][]compiledNetPol
		var npAllowedNS map[string]bool
		npAuthorized := sigOpts.netPolClusterWide || len(sigOpts.netPolNamespaces) > 0
		if npAuthorized && cache.NetworkPolicies() != nil && cache.AssessKindRead("networkpolicies", namespaces).Complete {
			if !sigOpts.netPolClusterWide {
				npAllowedNS = make(map[string]bool, len(sigOpts.netPolNamespaces))
				for _, ns := range sigOpts.netPolNamespaces {
					npAllowedNS[ns] = true
				}
			}
			if allNPs, err := cache.NetworkPolicies().List(labels.Everything()); err == nil {
				npByNS = make(map[string][]compiledNetPol)
				for _, np := range allNPs {
					if !nsAllowed(allowedNS, np.Namespace) {
						continue
					}
					if podsAllowedNS != nil && !podsAllowedNS[np.Namespace] {
						continue
					}
					if npAllowedNS != nil && !npAllowedNS[np.Namespace] {
						continue
					}
					sel, err := metav1.LabelSelectorAsSelector(&np.Spec.PodSelector)
					if err != nil {
						continue
					}
					pt := netpol.EffectivePolicyTypes(np)
					npByNS[np.Namespace] = append(npByNS[np.Namespace], compiledNetPol{
						name:    np.Name,
						sel:     sel,
						ingress: pt.Ingress,
						egress:  pt.Egress,
					})
				}
				if cov.PodsComplete && (sigOpts.netPolClusterWide || allNamespacesCovered(namespaces, sigOpts.netPolNamespaces)) {
					cov.NetworkPoliciesComplete = true
				}
			}
		}

		wlSignals := make(map[string]*architecture.NodeSignals)
		ensureWLSig := func(wKey string) *architecture.NodeSignals {
			s := wlSignals[wKey]
			if s == nil {
				s = &architecture.NodeSignals{}
				wlSignals[wKey] = s
			}
			return s
		}
		liveNetPolPods := make(map[string][]*corev1.Pod)
		canceled := false

		if pods, err := cache.Pods().List(labels.Everything()); err == nil {
			now := time.Now()
			for i, p := range pods {
				if i&255 == 0 && ctx.Err() != nil {
					canceled = true
					break
				}
				if !nsAllowed(allowedNS, p.Namespace) || p.DeletionTimestamp != nil {
					continue
				}
				if podsAllowedNS != nil && !podsAllowedNS[p.Namespace] {
					continue
				}
				if p.Status.Phase == corev1.PodSucceeded {
					continue
				}
				var wKey string
				isJobOwner := false
				jobIsActive := false
				for _, ref := range p.OwnerReferences {
					if ref.Controller == nil || !*ref.Controller {
						continue
					}
					grp := resourceid.GroupFromAPIVersion(ref.APIVersion)
					switch {
					case ref.Kind == "ReplicaSet" && grp == "apps":
						wKey = rsOwnerByUID[string(ref.UID)]
					case ref.Kind == "Job" && grp == "batch":
						isJobOwner = true
						jobIsActive = jobActiveByUID[string(ref.UID)]
						if cj, ok := jobOwnerByUID[string(ref.UID)]; ok {
							wKey = cj
						} else {
							cand := p.Namespace + "/Job/" + ref.Name
							if ownerUIDMatches(cand, string(ref.UID)) {
								wKey = cand
							}
						}
					case (ref.Kind == "StatefulSet" || ref.Kind == "DaemonSet" || ref.Kind == "Deployment") && grp == "apps":
						cand := p.Namespace + "/" + ref.Kind + "/" + ref.Name
						if ownerUIDMatches(cand, string(ref.UID)) {
							wKey = cand
						}
					case ref.Kind == "Rollout" && grp == "argoproj.io":
						cand := p.Namespace + "/Rollout/" + ref.Name
						if ownerUIDMatches(cand, string(ref.UID)) {
							wKey = cand
						}
					}
					break
				}
				if wKey == "" || len(wlToNodeIdx[wKey]) == 0 {
					continue
				}

				// Active pod health faults: skip GC-retained historical Failed pods for all
				// non-Job controllers (e.g. evicted/OOM pods on healthy Deployments) and for
				// finished Jobs (including past CronJob runs). Active retrying Jobs still count.
				skipHistoricalFailed := p.Status.Phase == corev1.PodFailed && (!isJobOwner || !jobIsActive)
				if !skipHistoricalFailed {
					v := health.Pod(p, now)
					switch v.Level {
					case health.LevelUnhealthy:
						ensureWLSig(wKey).UnhealthyPods++
					case health.LevelDegraded:
						ensureWLSig(wKey).DegradedPods++
					}
				}

				// Track privileged containers (regular + init/native sidecars) separately from hostNetwork.
				isLivePod := p.Status.Phase == corev1.PodRunning || p.Status.Phase == corev1.PodPending
				if isLivePod {
					if p.Spec.HostNetwork {
						ensureWLSig(wKey).HostNetwork = true
					} else {
						// Core Kubernetes NetworkPolicies apply only to live non-hostNetwork pods.
						liveNetPolPods[wKey] = append(liveNetPolPods[wKey], p)
					}
					if podHasPrivilegedContainer(p) {
						ensureWLSig(wKey).Privileged = true
					}
				}
			}
		}

		if ctx.Err() != nil {
			canceled = true
		}

		if npByNS != nil && !canceled {
			evalSteps := 0
			for wKey, wPods := range liveNetPolPods {
				if canceled || ctx.Err() != nil {
					canceled = true
					break
				}
				if len(wPods) == 0 {
					continue
				}
				ns := wPods[0].Namespace
				if npAllowedNS != nil && !npAllowedNS[ns] {
					continue
				}
				nsPolicies := npByNS[ns]
				posture := &architecture.NetPolPosture{}
				policySet := map[string]bool{}
				firstIng, firstEg := false, false
				for pi, p := range wPods {
					podLabels := labels.Set(p.Labels)
					podIng, podEg := false, false
					for _, np := range nsPolicies {
						if evalSteps&63 == 0 && ctx.Err() != nil {
							canceled = true
							break
						}
						evalSteps++
						if !np.sel.Matches(podLabels) {
							continue
						}
						if np.ingress {
							podIng = true
						}
						if np.egress {
							podEg = true
						}
						policySet[np.name] = true
					}
					if canceled {
						break
					}
					if pi == 0 {
						firstIng, firstEg = podIng, podEg
					} else if podIng != firstIng || podEg != firstEg {
						posture.MixedReplicas = true
					}
					posture.IngressIsolated = posture.IngressIsolated || podIng
					posture.EgressIsolated = posture.EgressIsolated || podEg
				}
				if canceled {
					break
				}
				for name := range policySet {
					posture.PolicyNames = append(posture.PolicyNames, name)
				}
				sort.Strings(posture.PolicyNames)
				ensureWLSig(wKey).NetworkPolicy = posture
			}
		}

		if canceled || ctx.Err() != nil {
			cov.PodsComplete = false
			cov.NetworkPoliciesComplete = false
		}

		for wKey, sig := range wlSignals {
			for _, nodeIdx := range wlToNodeIdx[wKey] {
				out.Nodes[nodeIdx].Signals = architecture.MergeNodeSignals(out.Nodes[nodeIdx].Signals, sig)
			}
		}
	} else if ctx.Err() != nil {
		cov.PodsComplete = false
		cov.NetworkPoliciesComplete = false
	}

	// 2. Recent meaningful workload changes (strict 500ms budget, caller RBAC filtered).
	baseCtx := sigOpts.reqCtx
	if baseCtx == nil {
		baseCtx = ctx
	}
	changeCtx, changeCancel := context.WithTimeout(baseCtx, 500*time.Millisecond)
	defer changeCancel()
	if res, err := meaningfulchanges.Recent(changeCtx, meaningfulchanges.Query{
		Namespaces:  namespaces,
		Kinds:       []string{"Deployment", "StatefulSet", "DaemonSet", "Rollout", "CronJob"},
		Since:       24 * time.Hour,
		Limit:       200,
		FieldLimit:  1,
		Allow:       sigOpts.changeAllow,
		Viewer:      sigOpts.changeViewer,
		TrackedOnly: true,
	}); err == nil {
		cov.ChangesAvailable = true
		cov.ChangesSaturated = res.FetchSaturated
		cov.ChangesCapped = res.OutputCapped || res.FetchSaturated
		cov.ChangesHistoryIncomplete = res.History.Incomplete
		for _, ch := range res.Changes {
			nodeIdxs := wlToNodeIdx[ch.Namespace+"/"+ch.Kind+"/"+ch.Name]
			if len(nodeIdxs) == 0 {
				continue
			}
			summary := ch.Summary
			if summary == "" {
				summary = ch.ChangeType
			}
			chSig := &architecture.NodeSignals{
				RecentChange: &architecture.RecentChangeInfo{
					Timestamp: ch.Timestamp,
					Summary:   summary,
					EventType: ch.ChangeType,
				},
			}
			for _, nodeIdx := range nodeIdxs {
				out.Nodes[nodeIdx].Signals = architecture.MergeNodeSignals(out.Nodes[nodeIdx].Signals, chSig)
			}
		}
	}

	return &out
}

func podHasPrivilegedContainer(p *corev1.Pod) bool {
	for _, c := range p.Spec.Containers {
		if c.SecurityContext != nil && c.SecurityContext.Privileged != nil && *c.SecurityContext.Privileged {
			return true
		}
	}
	for _, c := range p.Spec.InitContainers {
		if c.SecurityContext != nil && c.SecurityContext.Privileged != nil && *c.SecurityContext.Privileged {
			return true
		}
	}
	return false
}
