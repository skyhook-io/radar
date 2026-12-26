package mcp

import (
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

func TestDiagnoseNamesVolumePlacementOnlyToPersistentVolumeReaders(t *testing.T) {
	const verdict = "0/2 nodes are available: 1 node(s) didn't match Pod's node affinity/selector, 1 node(s) didn't match PersistentVolume's node affinity."
	if err := k8s.InitTestResourceCache(fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "db"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{"pool": "node-label"}}},
		&corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-1"},
			Spec: corev1.PersistentVolumeSpec{NodeAffinity: &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: "zone", Operator: corev1.NodeSelectorOpIn, Values: []string{"volume-zone"}}}}},
			}}}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: "db"},
			Spec: corev1.PersistentVolumeClaimSpec{VolumeName: "pv-1"}, Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "pinned", Namespace: "db", UID: "pinned"},
			Spec: corev1.PodSpec{SchedulerName: "volcano", NodeSelector: map[string]string{"pool": "absent"},
				Volumes: []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data"}}}}},
			Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
				Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, Message: verdict,
			}}}},
	)); err != nil {
		t.Fatal(err)
	}
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "fake-test"})
	t.Cleanup(k8s.ResetTestState)
	t.Cleanup(invalidateTestPermCache)

	for _, nodes := range []bool{false, true} {
		for _, volumes := range []bool{false, true} {
			username := fmt.Sprintf("nodes-%v-volumes-%v", nodes, volumes)
			t.Run(username, func(t *testing.T) {
				perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"db"}}
				perms.SetCanI("list", "", "nodes", "", nodes)
				perms.SetCanI("list", "", "persistentvolumes", "", volumes)
				seedTestPermCache(username, nil, perms)
				ctx := pkgauth.ContextWithUser(t.Context(), &pkgauth.User{Username: username})
				res, _, err := handleDiagnose(ctx, &mcp.CallToolRequest{}, testDiagnoseInput("pod", "db", "pinned"))
				if err != nil {
					t.Fatal(err)
				}
				var out diagnoseResponse
				if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
					t.Fatal(err)
				}
				if len(out.StartupBlockers) != 1 || len(out.RelatedIssues) != 1 {
					t.Fatalf("blockers=%+v related=%+v, want one of each", out.StartupBlockers, out.RelatedIssues)
				}
				for surface, message := range map[string]string{"startupBlockers": out.StartupBlockers[0].Message, "relatedIssues": out.RelatedIssues[0].Message} {
					if !strings.Contains(message, "0/2 nodes available") || strings.Contains(message, "node-label") != nodes || strings.Contains(message, "volume-zone") != volumes {
						t.Errorf("%s: %q", surface, message)
					}
				}
			})
		}
	}
}
