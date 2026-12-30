package mcp

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

func podNames(pods []*corev1.Pod) []string {
	var out []string
	for _, p := range pods {
		out = append(out, p.Name)
	}
	slices.Sort(out)
	return out
}

// The inventory reads Pods' images with their pull secrets, so it needs the
// caller's own list permission on Pods, not just namespace visibility (which
// a Deployment reader also gets).
func TestRuntimePods_RequirePodListPermission(t *testing.T) {
	setupFakeCacheForFilterTests(t)
	t.Cleanup(func() { getPermCache().Invalidate() })
	cache := k8s.GetResourceCache()

	if got, _ := runtimePods(context.Background(), cache, ""); !slices.Equal(podNames(got), []string{"alpha-pod", "beta-pod", "gamma-pod"}) {
		t.Fatalf("auth off: %v", podNames(got))
	}

	ctx := withRestrictedUser(t, "alice", []string{"alpha", "beta"})
	perms := getPermCache().Get("alice", nil)
	perms.SetCanI("list", "", "pods", "alpha", true)
	perms.SetCanI("list", "", "pods", "beta", false) // visible through Deployments only
	if got, denied := runtimePods(ctx, cache, ""); !slices.Equal(podNames(got), []string{"alpha-pod"}) || denied != nil {
		t.Fatalf("namespace-scoped: %v, denied %v", podNames(got), denied)
	}
	if got, denied := runtimePods(ctx, cache, "beta"); len(got) != 0 || !slices.Equal(denied, []string{"beta"}) {
		t.Fatalf("asking for beta: %v, denied %v", podNames(got), denied)
	}
	if got, denied := runtimePods(ctx, cache, "gamma"); len(got) != 0 || !slices.Equal(denied, []string{"gamma"}) {
		t.Fatalf("asking for an invisible namespace: %v, denied %v", podNames(got), denied)
	}

	ctx = pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: "bob"})
	bob := &pkgauth.UserPermissions{AllowedNamespaces: nil}
	bob.SetCanI("list", "", "pods", "", false)
	bob.SetCanI("list", "", "pods", "alpha", false)
	bob.SetCanI("list", "", "pods", "beta", false)
	bob.SetCanI("list", "", "pods", "gamma", true)
	seedTestPermCache("bob", nil, bob)
	if got, _ := runtimePods(ctx, cache, ""); !slices.Equal(podNames(got), []string{"gamma-pod"}) {
		t.Fatalf("cluster-wide namespace access without cluster-wide pod list: %v", podNames(got))
	}
}

func TestGetRuntimeVersions_FixedInNeedsRuntime(t *testing.T) {
	setupFakeCacheForFilterTests(t)
	_, _, err := handleGetRuntimeVersions(context.Background(), nil, runtimeVersionsInput{FixedIn: "8.3.36"})
	if err == nil || !strings.Contains(err.Error(), "runtime") {
		t.Fatalf("err = %v", err)
	}
}

func TestGetRuntimeVersions_RejectsInvalidFilters(t *testing.T) {
	setupFakeCacheForFilterTests(t)
	for _, input := range []runtimeVersionsInput{
		{Runtime: "golang"}, {Runtime: "nodejs"}, {Runtime: "openjdk"},
		{Runtime: "php", FixedIn: "8.3.x"}, {Runtime: "php", FixedIn: "8.3.36-1"},
		{Runtime: "image", FixedIn: "8.3.36"},
	} {
		_, _, err := handleGetRuntimeVersions(context.Background(), nil, input)
		if err == nil {
			t.Fatalf("invalid filters accepted: %+v", input)
		}
	}
}

func TestGetRuntimeVersions_OutsidePinIsNotRBACDenial(t *testing.T) {
	setupFakeCacheForFilterTests(t)
	previous, previousTarget := k8s.ForceNamespaceScope, k8s.GetNamespaceScopeTarget()
	k8s.ForceNamespaceScope = true
	k8s.SetNamespaceScopeOverride("alpha")
	t.Cleanup(func() { k8s.ForceNamespaceScope = previous; k8s.SetNamespaceScopeOverride(previousTarget) })
	_, _, err := handleGetRuntimeVersions(context.Background(), nil, runtimeVersionsInput{Namespace: "beta"})
	if err == nil || !strings.Contains(err.Error(), ReasonOutsideNamespacePin) {
		t.Fatalf("outside pin must report configuration scope: %v", err)
	}
}

// Two Pods run one multi-platform image on an amd64 and an arm64 node. The
// callers share the process-wide inventory, so each one's answer must hold
// whoever asked before.
func TestGetRuntimeVersions_NodePlatformRequiresListNodes(t *testing.T) {
	t.Cleanup(k8s.SetTestLocalMode())
	srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(srv.Close)
	idx := v1.ImageIndex(empty.Index)
	for arch, version := range map[string]string{"amd64": "8.3.10", "arm64": "8.3.11"} {
		img, err := random.Image(64, 1)
		if err != nil {
			t.Fatal(err)
		}
		cf, err := img.ConfigFile()
		if err != nil {
			t.Fatal(err)
		}
		cf.OS, cf.Architecture, cf.Config.Env = "linux", arch, []string{"PHP_VERSION=" + version}
		if img, err = mutate.ConfigFile(img, cf); err != nil {
			t.Fatal(err)
		}
		idx = mutate.AppendManifests(idx, mutate.IndexAddendum{Add: img, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: arch}}})
	}
	repo := strings.TrimPrefix(srv.URL, "http://") + "/library/php"
	ref, err := name.ParseReference(repo+":8.3", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteIndex(ref, idx); err != nil {
		t.Fatal(err)
	}
	digest, err := idx.Digest()
	if err != nil {
		t.Fatal(err)
	}

	client := fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shop"}})
	for _, arch := range []string{"amd64", "arm64"} {
		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-" + arch},
			Status: corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{OperatingSystem: "linux", Architecture: arch}}}
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web-" + arch, Namespace: "shop"},
			Spec: corev1.PodSpec{NodeName: node.Name, Containers: []corev1.Container{{Name: "php", Image: ref.String()}}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
				Name: "php", ImageID: repo + "@" + digest.String(),
			}}}}
		if _, err := client.CoreV1().Nodes().Create(t.Context(), node, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := client.CoreV1().Pods("shop").Create(t.Context(), pod, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatal(err)
	}
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "fake-test"})
	t.Cleanup(k8s.ResetTestState)
	t.Cleanup(invalidateTestPermCache)

	as := func(username string, nodes bool) context.Context {
		perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"shop"}}
		perms.SetCanI("list", "", "pods", "shop", true)
		perms.SetCanI("list", "", "nodes", "", nodes)
		seedTestPermCache(username, nil, perms)
		return pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: username})
	}
	denied, allowed := as("pods-only", false), as("nodes-too", true)
	for _, call := range []struct {
		name string
		ctx  context.Context
		full bool
	}{{"denied first", denied, false}, {"allowed", allowed, true}, {"denied after allowed", denied, false}, {"no auth", context.Background(), true}} {
		t.Run(call.name, func(t *testing.T) {
			res, _, err := handleGetRuntimeVersions(call.ctx, nil, runtimeVersionsInput{Namespace: "shop", Runtime: "php", FixedIn: "8.3.11"})
			if err != nil {
				t.Fatal(err)
			}
			body := res.Content[0].(*mcp.TextContent).Text
			var out runtimeVersionsResponse
			if err := json.Unmarshal([]byte(body), &out); err != nil {
				t.Fatal(err)
			}
			if call.full {
				if out.Totals.Images != 2 || out.Totals.BelowFix != 1 || !strings.Contains(body, "arm64") || !strings.Contains(body, "8.3.11") {
					t.Fatalf("a caller who can list Nodes gets each node's platform: %s", body)
				}
				return
			}
			if len(out.Images) != 1 || out.Totals.Images != 1 || out.Totals.BelowFix != 0 {
				t.Fatalf("want one image row without a verdict: %s", body)
			}
			img := out.Images[0]
			if img.Platform != "linux/amd64" || !img.PlatformAssumed || img.WorkloadsTotal != 2 ||
				len(img.Declared) != 1 || img.Declared[0].Version != "8.3.10" || img.Declared[0].Fix != "" {
				t.Errorf("image = %+v, want the assumed platform's own answer", img)
			}
		})
	}
}
