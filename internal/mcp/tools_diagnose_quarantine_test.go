package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

func TestDiagnoseNeverToleratesAQuarantineTaint(t *testing.T) {
	k8s.ResetTestState()
	t.Cleanup(k8s.ResetTestState)
	t.Cleanup(invalidateTestPermCache)
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-1"},
		Spec:       corev1.NodeSpec{Taints: []corev1.Taint{{Key: "nvidia.com/gpu-error", Value: "true", Effect: corev1.TaintEffectNoSchedule}}},
		Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: "GpuMemWatch", Status: corev1.ConditionTrue}}},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "train", Namespace: "ml", UID: "uid-train", CreationTimestamp: metav1.Now()},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
		Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
			Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable,
			Message: "0/1 nodes are available: 1 node(s) had untolerated taint {nvidia.com/gpu-error: true}.",
		}}},
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(node, pod)); err != nil {
		t.Fatal(err)
	}
	for _, canListNodes := range []bool{false, true} {
		perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"ml"}}
		perms.SetCanI("list", "", "nodes", "", canListNodes)
		username := fmt.Sprintf("quarantine-%v", canListNodes)
		seedTestPermCache(username, nil, perms)
		ctx := pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: username})
		res, _, err := handleDiagnose(ctx, &mcp.CallToolRequest{}, testDiagnoseInput("pod", "ml", "train"))
		if err != nil {
			t.Fatal(err)
		}
		text := res.Content[0].(*mcp.TextContent).Text
		var out diagnoseResponse
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.StartupBlockers) != 1 || len(out.RelatedIssues) != 1 {
			t.Fatalf("blockers=%+v related=%+v, want one of each", out.StartupBlockers, out.RelatedIssues)
		}
		if !strings.Contains(out.StartupBlockers[0].Cause, "quarantined for a GPU fault") || strings.Contains(text, "Add a toleration") {
			t.Errorf("list nodes = %v: %s", canListNodes, text)
		}
		if got := strings.Contains(text, "Node gpu-1 has a fault Issue"); got != canListNodes {
			t.Errorf("list nodes = %v: points to the fault Issue = %v: %s", canListNodes, got, text)
		}
	}
}
