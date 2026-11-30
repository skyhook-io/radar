package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

func TestNormalizeWorkloadKindAcceptsRollout(t *testing.T) {
	for _, in := range []string{"rollout", "Rollout", "ROLLOUTS", "rollouts"} {
		if got := normalizeWorkloadKind(in); got != "rollouts" {
			t.Errorf("normalizeWorkloadKind(%q) = %q, want rollouts", in, got)
		}
	}
	if got := normalizeWorkloadKind("replicaset"); got != "" {
		t.Errorf("normalizeWorkloadKind(replicaset) = %q, want empty", got)
	}
}

// Overlapping verbs must be rejected without touching Kubernetes; valid verbs
// normalize case/whitespace and dispatch through handleManageRollout.
func TestRolloutActionsAllowlist(t *testing.T) {
	ro := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Rollout",
		"metadata":   map[string]any{"name": "web", "namespace": "prod"},
	}}
	dyn := setupMCPDynamicResource(
		t,
		rollouts.GVR,
		"RolloutList",
		k8s.APIResource{Group: "argoproj.io", Version: "v1alpha1", Kind: "Rollout", Name: "rollouts", Namespaced: true, IsCRD: true},
		ro,
	).(*dynamicfake.FakeDynamicClient)

	if _, _, err := handleManageRollout(context.Background(), nil, manageRolloutInput{
		Action: "rollback", Namespace: "prod", Name: "web",
	}); err == nil || !strings.Contains(err.Error(), "unknown action") {
		t.Errorf("handleManageRollout(rollback) err = %v, want unknown action", err)
	}
	if len(dyn.Actions()) != 0 {
		t.Fatalf("excluded action reached Kubernetes: %v", dyn.Actions())
	}

	res, _, err := handleManageRollout(context.Background(), nil, manageRolloutInput{
		Action: " ABORT ", Namespace: "prod", Name: "web",
	})
	if err != nil {
		t.Fatalf("handleManageRollout(ABORT) failed: %v", err)
	}
	var payload map[string]any
	text := res.Content[0].(*mcpsdk.TextContent).Text
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("decode MCP response: %v (%s)", err, text)
	}
	if payload["operation"] != "abort" || payload["note"] == nil {
		t.Errorf("unexpected abort payload: %v", payload)
	}
}

func TestRevisionCapableKind(t *testing.T) {
	for _, kind := range []string{"deployment", "deployments", "statefulset", "daemonset", "rollout", "Rollout"} {
		if !revisionCapableKind(kind) {
			t.Errorf("revisionCapableKind(%q) = false, want true", kind)
		}
	}
	for _, kind := range []string{"pod", "service", "replicaset", "job", "cronjob"} {
		if revisionCapableKind(kind) {
			t.Errorf("revisionCapableKind(%q) = true, want false", kind)
		}
	}
}

// include=revisions has to be in the known-token set, or attachResourceExtras
// reports it as an unknown include alongside the data it just attached.
func TestRevisionsIsAKnownIncludeToken(t *testing.T) {
	result := map[string]any{}
	attachResourceExtras(t.Context(), nil, result, map[string]bool{"revisions": true}, "pod", "", "default", "web", "", "")

	if msg, present := result["includeError"]; present {
		t.Errorf("revisions reported as unknown include: %v", msg)
	}
}
