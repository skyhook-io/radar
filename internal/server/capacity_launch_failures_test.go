package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/karpenter"
	pkgtimeline "github.com/skyhook-io/radar/pkg/timeline"
)

func initLaunchFailureTestTimeline(t *testing.T, events []pkgtimeline.TimelineEvent) {
	t.Helper()
	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 200}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(func() {
		timeline.ResetStore()
		if err := timeline.InitStore(timeline.DefaultStoreConfig()); err != nil {
			t.Fatalf("restore timeline store: %v", err)
		}
	})
	now := time.Now().UTC()
	timeline.SetObservationStartForTest(now.Add(-time.Hour))
	if err := timeline.GetStore().AppendBatch(context.Background(), events); err != nil {
		t.Fatalf("AppendBatch: %v", err)
	}
}

func TestCapacityOverviewEmitsWarningForRepeatedLaunchFailures(t *testing.T) {
	now := time.Now().UTC()
	ctxName := k8s.ActiveClusterContext()
	initLaunchFailureTestTimeline(t, []pkgtimeline.TimelineEvent{
		{
			ID: "f1", Timestamp: now.Add(-12 * time.Minute), ClusterContext: ctxName,
			Source: pkgtimeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-1", UID: "c1", EventType: pkgtimeline.EventTypeWarning,
			Reason: "LaunchFailed", Message: "VcpuLimitExceeded: vCPU limit of 0",
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
		{
			ID: "f2", Timestamp: now.Add(-8 * time.Minute), ClusterContext: ctxName,
			Source: pkgtimeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-2", UID: "c2", EventType: pkgtimeline.EventTypeWarning,
			Reason: "LaunchFailed", Message: "VcpuLimitExceeded: vCPU limit of 0",
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
		{
			ID: "f3", Timestamp: now.Add(-4 * time.Minute), ClusterContext: ctxName,
			Source: pkgtimeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-3", UID: "c3", EventType: pkgtimeline.EventTypeWarning,
			Reason: "LaunchFailed", Message: "VcpuLimitExceeded: vCPU limit of 0",
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
		// Pool with only 1 failure must NOT raise the repeated-failures warning.
		{
			ID: "single-1", Timestamp: now.Add(-3 * time.Minute), ClusterContext: ctxName,
			Source: pkgtimeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "spot-flex-1", UID: "s1", EventType: pkgtimeline.EventTypeWarning,
			Reason: "InsufficientCapacityError", Message: "InsufficientInstanceCapacity",
			Labels: map[string]string{karpenter.NodePoolLabelKey: "spot-flex"},
		},
		// Pool with only NoCompatibleInstanceTypes (0 launch attempts) must NOT
		// raise pool_launches_failing.
		{
			ID: "blocked-1", Timestamp: now.Add(-4 * time.Minute), ClusterContext: ctxName,
			Source: pkgtimeline.SourceK8sEvent, Kind: "NodePool", APIVersion: karpenter.APIVersionV1,
			Name: "blocked-only", UID: "b-np", EventType: pkgtimeline.EventTypeNormal,
			Reason: "NoCompatibleInstanceTypes", Message: "no instance type satisfied the requirements",
		},
		{
			ID: "blocked-2", Timestamp: now.Add(-2 * time.Minute), ClusterContext: ctxName,
			Source: pkgtimeline.SourceK8sEvent, Kind: "NodePool", APIVersion: karpenter.APIVersionV1,
			Name: "blocked-only", UID: "b-np", EventType: pkgtimeline.EventTypeNormal,
			Reason: "NoCompatibleInstanceTypes", Message: "no instance type satisfied the requirements",
		},
	})

	initCapacityContractDynamicState(t, true, true,
		capacityContractNodePool("gpu-batch-ready"),
		capacityContractNodePool("spot-flex"),
		capacityContractNodePool("blocked-only"),
	)

	var overview capacityapi.OverviewResponse
	assertOK(t, get(t, "/api/capacity"), &overview)

	var found *capacityapi.ActionSummary
	for i := range overview.Summary.Actions {
		if overview.Summary.Actions[i].Code == "pool_launches_failing" {
			found = &overview.Summary.Actions[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("expected pool_launches_failing warning action, got %+v", overview.Summary.Actions)
	}
	if found.HighestSeverity != "warning" {
		t.Errorf("HighestSeverity = %q, want warning", found.HighestSeverity)
	}
	if found.Count != 1 || len(found.Pools) != 1 || found.Pools[0].Ref.Name != "gpu-batch-ready" {
		t.Errorf("Pools = %+v (count=%d), want only gpu-batch-ready (not single-failure spot-flex)", found.Pools, found.Count)
	}
	if !strings.Contains(found.Detail, "VcpuLimitExceeded ×3") {
		t.Errorf("Detail = %q, want VcpuLimitExceeded ×3", found.Detail)
	}
}

func TestCapacityOverviewHidesLaunchFailureActionWhenNodeClaimsDenied(t *testing.T) {
	now := time.Now().UTC()
	ctxName := k8s.ActiveClusterContext()
	initLaunchFailureTestTimeline(t, []pkgtimeline.TimelineEvent{
		{
			ID: "f1", Timestamp: now.Add(-10 * time.Minute), ClusterContext: ctxName,
			Source: pkgtimeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-1", UID: "c1", EventType: pkgtimeline.EventTypeWarning,
			Reason: "LaunchFailed", Message: "VcpuLimitExceeded: vCPU limit of 0",
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
		{
			ID: "f2", Timestamp: now.Add(-5 * time.Minute), ClusterContext: ctxName,
			Source: pkgtimeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-2", UID: "c2", EventType: pkgtimeline.EventTypeWarning,
			Reason: "LaunchFailed", Message: "VcpuLimitExceeded: vCPU limit of 0",
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
	})

	initCapacityContractDynamicState(t, true, true, capacityContractNodePool("gpu-batch-ready"))

	env := newAuthTestServer(t)
	permissions := &auth.UserPermissions{AllowedNamespaces: nil}
	permissions.SetCanI("list", "", "nodes", "", true)
	permissions.SetCanI("list", karpenter.Group, "nodepools", "", true)
	permissions.SetCanI("list", karpenter.Group, "nodeclaims", "", false)
	permissions.SetCanI("list", "", "events", "", true)
	permissions.SetCanI("list", "", "pods", "", false)
	permissions.SetCanI("get", "", "configmaps", "kube-system", false)
	env.srv.seedUserPerms("alice", nil, permissions)

	var overview capacityapi.OverviewResponse
	assertOK(t, env.authGet(t, "/api/capacity", "alice", ""), &overview)

	for _, action := range overview.Summary.Actions {
		if action.Code == "pool_launches_failing" {
			t.Fatalf("expected pool_launches_failing to be omitted when caller cannot list nodeclaims, got %+v", action)
		}
	}
}

func TestCapacityOverviewIgnoresPredecessorFailuresAfterPoolRecreation(t *testing.T) {
	now := time.Now().UTC()
	ctxName := k8s.ActiveClusterContext()
	initLaunchFailureTestTimeline(t, []pkgtimeline.TimelineEvent{
		{
			ID: "old-1-add", Timestamp: now.Add(-12 * time.Minute), ClusterContext: ctxName,
			Source: pkgtimeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-old1", UID: "c-old-1", EventType: pkgtimeline.EventTypeAdd,
			Owner:  &pkgtimeline.OwnerInfo{Kind: "NodePool", Name: "gpu-batch-ready", UID: "uid-old"},
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
		{
			ID: "old-1-fail", Timestamp: now.Add(-11 * time.Minute), ClusterContext: ctxName,
			Source: pkgtimeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-old1", UID: "c-old-1", EventType: pkgtimeline.EventTypeWarning,
			Reason: "LaunchFailed", Message: "VcpuLimitExceeded: vCPU limit of 0",
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
		{
			ID: "old-2-add", Timestamp: now.Add(-9 * time.Minute), ClusterContext: ctxName,
			Source: pkgtimeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-old2", UID: "c-old-2", EventType: pkgtimeline.EventTypeAdd,
			Owner:  &pkgtimeline.OwnerInfo{Kind: "NodePool", Name: "gpu-batch-ready", UID: "uid-old"},
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
		{
			ID: "old-2-fail", Timestamp: now.Add(-8 * time.Minute), ClusterContext: ctxName,
			Source: pkgtimeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-ready-old2", UID: "c-old-2", EventType: pkgtimeline.EventTypeWarning,
			Reason: "LaunchFailed", Message: "VcpuLimitExceeded: vCPU limit of 0",
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch-ready"},
		},
	})

	recreated := capacityContractNodePool("gpu-batch-ready")
	recreated.SetUID("uid-new")
	initCapacityContractDynamicState(t, true, true, recreated)

	var overview capacityapi.OverviewResponse
	assertOK(t, get(t, "/api/capacity"), &overview)

	for _, action := range overview.Summary.Actions {
		if action.Code == "pool_launches_failing" {
			t.Fatalf("recreated pool must not inherit predecessor pool_launches_failing warning: %+v", action)
		}
	}
}

func TestKarpenterCapabilityDeniesWhenNodesCannotBeListed(t *testing.T) {
	initCapacityContractDynamicState(t, true, true, capacityContractNodePool("gpu-batch-ready"))
	previousConnection := k8s.GetConnectionStatus()
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	defer k8s.PublishTestConnectionStatus(previousConnection)

	env := newAuthTestServer(t)
	permissions := &auth.UserPermissions{AllowedNamespaces: nil}
	permissions.SetCanI("list", karpenter.Group, "nodepools", "", true)
	permissions.SetCanI("list", "", "nodes", "", false)
	env.srv.seedUserPerms("alice", nil, permissions)

	r := requestWithUser("GET", "/api/capabilities", &auth.User{Username: "alice"})
	got := env.srv.karpenterCapability(r, k8s.Current())
	if got.State != capacityapi.IntegrationDenied || got.ReasonCode != "nodes_list_denied" {
		t.Fatalf("karpenterCapability = %+v, want denied/nodes_list_denied when list nodes is denied", got)
	}
}
