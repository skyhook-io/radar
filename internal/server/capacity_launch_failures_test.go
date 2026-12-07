package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/karpenter"
	pkgtimeline "github.com/skyhook-io/radar/pkg/timeline"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestCapacityOverviewEmitsWarningForRepeatedLaunchFailures(t *testing.T) {
	defer k8s.ResetTestState()
	timeline.ResetStore()
	t.Cleanup(timeline.ResetStore)
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 200}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	now := time.Now().UTC()
	timeline.SetObservationStartForTest(now.Add(-time.Hour))

	ctxName := k8s.ActiveClusterContext()
	if err := timeline.GetStore().AppendBatch(context.Background(), []pkgtimeline.TimelineEvent{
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
	}); err != nil {
		t.Fatalf("AppendBatch: %v", err)
	}

	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}}
	if err := k8s.InitTestResourceCache(fake.NewClientset(node)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	initCapacityContractDynamicState(t, true, true,
		capacityContractNodePool("gpu-batch-ready"),
		capacityContractNodePool("spot-flex"),
	)

	srv := New(Config{DevMode: true})
	ts := httptest.NewServer(srv.router)
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/capacity")
	if err != nil {
		t.Fatalf("GET /api/capacity: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var overview capacityapi.OverviewResponse
	if err := json.NewDecoder(resp.Body).Decode(&overview); err != nil {
		t.Fatalf("decode: %v", err)
	}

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
