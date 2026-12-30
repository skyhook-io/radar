package mcp

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/capacityapi"
)

// A node's podCount is what the Nodes list shows the same caller: exact for
// someone who reads every Pod, a lower bound over their own namespaces
// otherwise, never other people's Pods.
func TestTopResourcesNodePodCountFollowsCertainty(t *testing.T) {
	t.Cleanup(k8s.ResetTestState)
	t.Cleanup(invalidateTestPermCache)
	if err := k8s.InitTestResourceCache(fake.NewClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "hidden", Name: "p"}, Spec: corev1.PodSpec{NodeName: "n1"}},
	)); err != nil {
		t.Fatal(err)
	}
	stop, err := k8s.InitTestNodeMetrics("n1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)

	for name, namespaces := range map[string][]string{"everywhere": nil, "limited": {"mine"}} {
		perms := &pkgauth.UserPermissions{AllowedNamespaces: namespaces}
		perms.SetCanI("list", "", "nodes", "", true)
		seedTestPermCache(name, nil, perms)
		result, _, err := handleTopResources(pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: name}), nil, topResourcesInput{Kind: "nodes"})
		if err != nil {
			t.Fatal(err)
		}
		var resp topNodesAnswer
		if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &resp); err != nil || len(resp.Items) != 1 {
			t.Fatalf("%s: err=%v content=%+v", name, err, result.Content)
		}
		wantCertainty, wantPods := capacityapi.CertaintyExact, 1
		if namespaces != nil {
			wantCertainty, wantPods = capacityapi.CertaintyLowerBound, 0
		}
		if got := resp.Items[0].PodCount; resp.Certainty != wantCertainty || got == nil || *got != wantPods {
			t.Errorf("%s: certainty %q podCount %v, want %q %d", name, resp.Certainty, got, wantCertainty, wantPods)
		}
	}
}

func TestCompactTopResourcesKeepsWorkloadCoverage(t *testing.T) {
	resp := k8s.TopMetricsResponse{Kind: "workloads", MetricsAvailable: true, WorkloadCoverage: "Partial samples.", SkippedNoMetrics: 1, Workloads: []k8s.TopWorkloadMetrics{
		{Kind: "Rollout", Group: "argoproj.io", Namespace: "shop", Name: "api", Pods: 1, VisiblePods: 3, ReadyPods: 1, CPUMilli: 50},
	}}
	got := compactTopResources(resp, "")
	if got.WorkloadCoverage != resp.WorkloadCoverage || got.SkippedNoMetrics != 1 || len(got.Workloads) != 1 {
		t.Fatalf("compact = %+v", got)
	}
	if w := got.Workloads[0]; w.Group != "argoproj.io" || w.Pods != 1 || w.VisiblePods != 3 || w.ReadyPods != 1 || w.CPUMilli != 50 {
		t.Fatalf("row = %+v", w)
	}
}
