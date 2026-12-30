package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/gpus"
	"github.com/skyhook-io/radar/internal/issues"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// seededPodOwnershipAccess admits the exact Pod namespaces already authorized
// by readGPUPods (list pods) so list-only Pod readers can still follow owner
// chains onto controllers they hold `get` on, while every controller hop stays
// gated by exact per-hop `get` SAR via agentOwnershipAccess.
type seededPodOwnershipAccess struct {
	ownership.Access
	authorizedPodNS map[string]bool
}

func (a seededPodOwnershipAccess) CanRead(kind resourceid.GroupKind, namespace string) ownership.Decision {
	if kind.Group == "" && kind.Kind == "Pod" && a.authorizedPodNS[namespace] {
		return ownership.Allowed
	}
	return a.Access.CanRead(kind, namespace)
}

func (s *Server) loadGPUAttentionIssues(
	r *http.Request,
	snap *gpuClusterSnapshot,
	workloadSubjects map[string]bool,
	nodesOnly bool,
	workloadsOnly bool,
	issueNamespaces []string,
) ([]gpus.AttentionInput, bool) {
	// Pre-filter to GPU-relevant subjects BEFORE running per-user SAR checks so
	// unrelated cluster issues never burn authorization checks. Include both
	// extended-resource GPU nodes and DRA-only GPU nodes.
	relevantSubjects := map[string]bool{}
	if !workloadsOnly {
		for _, node := range snap.nodes {
			if node != nil && len(accelerators.ClassifyNode(node)) > 0 {
				relevantSubjects[gpus.SubjectKey("", "Node", "", node.Name)] = true
			}
		}
		if snap.parsedDRA != nil {
			for _, nodeName := range snap.parsedDRA.NodeNames {
				relevantSubjects[gpus.SubjectKey("", "Node", "", nodeName)] = true
			}
		}
	}
	for _, pod := range snap.pods {
		if pod == nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		if workloadsOnly && len(issueNamespaces) > 0 && !slices.Contains(issueNamespaces, pod.Namespace) {
			continue
		}
		hasGPU := len(gpus.PodGPUClaimKeys(pod, snap.gpuClaimDrivers)) > 0 || accelerators.HasFractionalGPURequest(pod)
		if !hasGPU {
			for k := range accelerators.EffectivePodAcceleratorRequests(pod) {
				if accelerators.IsGPUCountKey(k) {
					hasGPU = true
					break
				}
			}
		}
		if hasGPU {
			if !nodesOnly && !accelerators.IsKAIReservationPod(pod) {
				relevantSubjects[gpus.SubjectKey("", "Pod", pod.Namespace, pod.Name)] = true
			}
			// Include the bound Node even when its device plugin stopped advertising
			// extended GPU keys so NotReady/hardware findings on faulted GPU nodes
			// never disappear from Needs attention or Devices.
			if !workloadsOnly && pod.Spec.NodeName != "" && (snap.nodesState == gpus.SourceFull || snap.nodesState == gpus.SourcePartial) {
				relevantSubjects[gpus.SubjectKey("", "Node", "", pod.Spec.NodeName)] = true
			}
		}
	}
	if !nodesOnly {
		if workloadsOnly && len(issueNamespaces) > 0 {
			for podKey, ref := range snap.resolvedRoots {
				ns, _, _ := strings.Cut(podKey, "/")
				if slices.Contains(issueNamespaces, ns) && (ref.Group != "" || ref.Kind != "Pod") {
					relevantSubjects[gpus.SubjectKey(ref.Group, ref.Kind, ref.Namespace, ref.Name)] = true
				}
			}
		} else {
			for key := range workloadSubjects {
				relevantSubjects[key] = true
			}
		}
	}
	if len(relevantSubjects) == 0 {
		return nil, true
	}

	// Evaluate attention across the caller's cluster-wide readable namespaces
	// (respecting any --namespace-scope pin) independently of the Namespace
	// Picker so Overview and Devices always agree.
	allowedNamespaces := s.getUserNamespaces(r, snap.clusterScope)
	visible, ok := s.memoizedVisibleIssuesForSubjects(
		r,
		snap.conn,
		snap.clusterContext,
		snap.cache,
		snap.dynamicCache,
		snap.discovery,
		gpus.SubjectKey,
		relevantSubjects,
		allowedNamespaces,
		func() bool { return snap.stillCurrent(r.Context()) },
	)
	if !ok {
		return nil, false
	}
	out := make([]gpus.AttentionInput, 0, len(visible))
	for _, iss := range visible {
		title := strings.TrimSpace(iss.Cause)
		if title == "" {
			title = strings.TrimSpace(iss.Message)
		}
		if title == "" {
			title = iss.Reason
		}
		category := gpus.AttentionWorkload
		if iss.Group == "" && iss.Kind == "Node" && iss.Namespace == "" {
			category = gpus.AttentionDevice
		}
		acceleratorNodeFault := false
		if iss.Category == issuesapi.CategoryNodeFault {
			known, ok := health.KnownNodeFaultCondition(corev1.NodeConditionType(iss.Reason))
			acceleratorNodeFault = ok && known.Accelerator
		}
		itemID := iss.ID
		var groupKey, ownerKind, ownerGroup, ownerNamespace, ownerName string
		var issueTarget *gpus.AttentionTarget
		if iss.Group == "" && iss.Kind == "Pod" {
			// Use the per-hop get-authorized controller root from resolvedRoots
			// rather than iss.Owner so Overview never exposes or folds across a
			// controller boundary that /gpus/workloads withholds from this caller.
			if root, ok := snap.resolvedRoots[iss.Namespace+"/"+iss.Name]; ok && !(root.Group == "" && root.Kind == "Pod") {
				ownerKind = root.Kind
				ownerGroup = root.Group
				ownerNamespace = root.Namespace
				ownerName = root.Name
				if iss.Owner.Kind != root.Kind || iss.Owner.Group != root.Group || iss.Owner.Namespace != root.Namespace || iss.Owner.Name != root.Name {
					// When the authorized root diverges from the Issue's own owner
					// (e.g. Deployment denied → ReplicaSet, or deeper CRD root),
					// rebind the identity onto the authorized root via the shared
					// Issues discriminator so equivalent single-cause reasons still
					// fold together without correlating across the hidden parent,
					// and route /issues through the readable Pod.
					rebound := iss
					rebound.Owner = issues.Ref{
						Group:     root.Group,
						Kind:      root.Kind,
						Namespace: root.Namespace,
						Name:      root.Name,
					}
					issues.RebindIdentity(&rebound)
					itemID = "redacted:" + rebound.ID
					issueTarget = &gpus.AttentionTarget{
						Kind:      "Pod",
						Namespace: iss.Namespace,
						Name:      iss.Name,
					}
				}
				// Only supply an explicit GroupKey when no canonical or rebound
				// ID exists; otherwise let Radar's canonical ID (including
				// JobSeries folding) or rebound ID govern grouping 1:1 with /issues.
				if itemID == "" {
					groupKey = gpus.SubjectKey(root.Group, root.Kind, root.Namespace, root.Name)
				}
			} else if snap.resolvedRoots != nil {
				if iss.Owner.Kind != "" {
					// Authorized chain stopped at Pod while the Issue carried an
					// unwalked owner: rebind identity onto the Pod itself so rows
					// never share a hidden-owner correlation ID.
					rebound := iss
					rebound.Owner = issues.Ref{}
					issues.RebindIdentity(&rebound)
					itemID = "redacted:" + rebound.ID
				}
				if itemID == "" {
					groupKey = gpus.SubjectKey("", "Pod", iss.Namespace, iss.Name)
				}
			}
		} else if itemID == "" {
			groupKey = gpus.SubjectKey(iss.Group, iss.Kind, iss.Namespace, iss.Name)
		}
		out = append(out, gpus.AttentionInput{
			Item: gpus.AttentionItem{
				ID:        itemID,
				Severity:  iss.Severity,
				Reason:    iss.Reason,
				Title:     title,
				Message:   iss.Message,
				Kind:      iss.Kind,
				Group:     iss.Group,
				Namespace: iss.Namespace,
				Name:      iss.Name,
				Category:  category,
			},
			GroupKey:       groupKey,
			OwnerKind:      ownerKind,
			OwnerGroup:     ownerGroup,
			OwnerNamespace: ownerNamespace,
			OwnerName:      ownerName,
			IssueTarget:    issueTarget,

			AcceleratorNodeFault: acceleratorNodeFault,
			UnhealthyDevice:      iss.Category == issuesapi.CategoryDeviceUnhealthy,
		})
	}
	return out, true
}

func gpuPrometheusStatus(ctx context.Context) GPUPrometheusStatus {
	client, err := connectionruntime.Capture(ctx).MetricsClient()
	if err != nil {
		if errors.Is(err, prometheuspkg.ErrPrometheusUnavailable) {
			return GPUPrometheusStatus{
				State:  string(prometheuspkg.AvailabilityAbsent),
				Detail: "Prometheus is not connected. Live DCGM Exporter GPU utilization is not shown in this view yet.",
			}
		}
		return GPUPrometheusStatus{
			State:  string(prometheuspkg.AvailabilityConfiguredFailed),
			Detail: "Prometheus is configured but currently unreachable; live GPU activity is unavailable.",
		}
	}
	return gpuPrometheusStatusForClient(ctx, client)
}

const gpuPrometheusStateUnknown = "unknown"

func gpuPrometheusStatusForClient(ctx context.Context, client *prometheuspkg.Client) GPUPrometheusStatus {
	probeCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()

	// Hub metrics relay: use the client's actual relay flag (never informational
	// local source notes such as OpenObserve) and run the bounded, rate-limited
	// CheckStatus health check so an idle relay doesn't stay green on stale state.
	if client.HasRelay() {
		status := client.CheckStatus(probeCtx)
		if probeCtx.Err() != nil {
			return GPUPrometheusStatus{
				State:  gpuPrometheusStateUnknown,
				Detail: "Prometheus metrics relay health check did not finish within the overview budget; status is currently unverified.",
			}
		}
		if !status.Connected || (status.Source != nil && status.Source.Unavailable) {
			return GPUPrometheusStatus{
				State:  string(prometheuspkg.AvailabilityConfiguredFailed),
				Detail: "Prometheus metrics relay is configured but currently unavailable; live GPU activity is unavailable.",
			}
		}
		return GPUPrometheusStatus{
			State:  string(prometheuspkg.AvailabilityConnected),
			Detail: "Prometheus is connected; live DCGM Exporter GPU utilization is not queried in this view yet.",
		}
	}

	if client.GetStatus().Discovering {
		return GPUPrometheusStatus{
			State:  gpuPrometheusStateUnknown,
			Detail: "Prometheus discovery is still in progress; live GPU utilization status is not yet verified.",
		}
	}

	state := client.Availability(probeCtx)
	switch state.State {
	case prometheuspkg.AvailabilityConnected:
		return GPUPrometheusStatus{
			State:  string(prometheuspkg.AvailabilityConnected),
			Detail: "Prometheus is connected; live DCGM Exporter GPU utilization is not queried in this view yet.",
		}
	case prometheuspkg.AvailabilityConfiguredFailed:
		if errors.Is(state.Err, context.DeadlineExceeded) || errors.Is(state.Err, context.Canceled) {
			return GPUPrometheusStatus{
				State:  gpuPrometheusStateUnknown,
				Detail: "Prometheus connectivity check did not finish within the overview budget; live GPU utilization status is currently unverified.",
			}
		}
		return GPUPrometheusStatus{
			State:  string(prometheuspkg.AvailabilityConfiguredFailed),
			Detail: "Prometheus is configured but currently unreachable; live GPU activity is unavailable.",
		}
	default:
		if errors.Is(state.Err, context.DeadlineExceeded) || errors.Is(state.Err, context.Canceled) || probeCtx.Err() != nil {
			return GPUPrometheusStatus{
				State:  gpuPrometheusStateUnknown,
				Detail: "Prometheus connectivity check did not finish within the overview budget; live GPU utilization status is currently unverified.",
			}
		}
		return GPUPrometheusStatus{
			State:  string(prometheuspkg.AvailabilityAbsent),
			Detail: "Prometheus is not connected. Live DCGM Exporter GPU utilization is not shown in this view yet.",
		}
	}
}
