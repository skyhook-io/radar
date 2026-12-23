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
)

func TestTopResourcesNodePodCountNeedsEveryPod(t *testing.T) {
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
		var resp k8s.TopMetricsResponse
		if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &resp); err != nil || len(resp.Items) != 1 {
			t.Fatalf("%s: err=%v content=%+v", name, err, result.Content)
		}
		if got := resp.Items[0].PodCount; (got != nil) != (namespaces == nil) {
			t.Errorf("%s: podCount = %v", name, got)
		}
	}
}
