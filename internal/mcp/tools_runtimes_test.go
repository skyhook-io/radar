package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/images"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/server"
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

func authenticatedTunnelContext(base context.Context) context.Context {
	var out context.Context
	h := cloud.AuthenticatedTunnelHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out = r.Context()
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodGet, "/mcp", nil).WithContext(base)
	h.ServeHTTP(httptest.NewRecorder(), req)
	return out
}

func TestGetRuntimeVersions_SharedListenerDisablesRadarCredentials(t *testing.T) {
	for _, tc := range []struct {
		name         string
		ctx          func() context.Context
		wantStatus   string
		wantRadarUse bool
	}{
		{
			name: "shared listener without auth",
			ctx: func() context.Context {
				return server.WithWorkloadSourcePolicy(context.Background(), server.WorkloadSourcePolicy{SharedListener: true})
			},
			wantStatus: images.StatusAuthRequired,
		},
		{
			name: "authenticated tunnel without user",
			ctx: func() context.Context {
				return authenticatedTunnelContext(server.WithWorkloadSourcePolicy(context.Background(), server.WorkloadSourcePolicy{SharedListener: false}))
			},
			wantStatus: images.StatusAuthRequired,
		},
		{
			name: "auth enabled without user",
			ctx: func() context.Context {
				return server.WithWorkloadSourcePolicy(context.Background(), server.WorkloadSourcePolicy{AuthEnabled: true})
			},
			wantStatus: images.StatusAuthRequired,
		},
		{
			name: "local loopback without auth",
			ctx: func() context.Context {
				return server.WithWorkloadSourcePolicy(context.Background(), server.WorkloadSourcePolicy{SharedListener: false})
			},
			wantStatus:   images.StatusBlocked,
			wantRadarUse: true,
		},
		{
			name: "stdio local caller",
			ctx: func() context.Context {
				return context.WithValue(context.Background(), runtimeLocalCallerKey{}, true)
			},
			wantStatus:   images.StatusBlocked,
			wantRadarUse: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
				w.WriteHeader(http.StatusUnauthorized)
			}))
			t.Cleanup(srv.Close)
			host := strings.TrimPrefix(srv.URL, "http://")

			dockerDir := t.TempDir()
			t.Setenv("DOCKER_CONFIG", dockerDir)
			if err := os.WriteFile(filepath.Join(dockerDir, "config.json"), []byte(`{"auths":{"`+host+`":{"auth":"YW1iaWVudDpzZWNyZXQ="}}}`), 0600); err != nil {
				t.Fatal(err)
			}

			fakeClient := fake.NewClientset(
				&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team"}, Status: corev1.NamespaceStatus{Phase: corev1.NamespaceActive}},
				&corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "team"},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: host + "/team/app:v1"}}},
					Status:     corev1.PodStatus{Phase: corev1.PodRunning},
				},
			)
			if err := k8s.InitTestResourceCache(fakeClient); err != nil {
				t.Fatalf("InitTestResourceCache: %v", err)
			}
			t.Cleanup(k8s.ResetResourceCache)
			t.Cleanup(k8s.SetTestLocalMode())
			if k8s.IsInCluster() {
				t.Fatal("precondition: expected out-of-cluster mode")
			}

			res, _, err := handleGetRuntimeVersions(tc.ctx(), nil, runtimeVersionsInput{Namespace: "team"})
			if err != nil {
				t.Fatalf("handleGetRuntimeVersions: %v", err)
			}
			if len(res.Content) == 0 {
				t.Fatal("empty tool result")
			}
			tcText, ok := res.Content[0].(*mcpsdk.TextContent)
			if !ok {
				t.Fatalf("content[0] = %T, want *mcp.TextContent", res.Content[0])
			}
			var got runtimeVersionsResponse
			if err := json.Unmarshal([]byte(tcText.Text), &got); err != nil {
				t.Fatalf("unmarshal response: %v (%s)", err, tcText.Text)
			}
			if len(got.Images) != 1 {
				t.Fatalf("images = %+v, want 1", got.Images)
			}
			if got.Images[0].Status != tc.wantStatus {
				t.Fatalf("status = %q (err=%q), want %q (radarUse=%v)", got.Images[0].Status, got.Images[0].Error, tc.wantStatus, tc.wantRadarUse)
			}
		})
	}
}
