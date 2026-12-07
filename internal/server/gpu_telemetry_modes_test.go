package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

func TestGPUTelemetry_FeatureCapabilitiesAdvertised(t *testing.T) {
	features := advertisedFeatures()
	if !features.GPUTelemetry {
		t.Fatal("advertisedFeatures().GPUTelemetry = false, want true")
	}
	raw, err := json.Marshal(features)
	if err != nil {
		t.Fatalf("marshal features: %v", err)
	}
	var m map[string]bool
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal features: %v", err)
	}
	if !m["gpuTelemetry"] {
		t.Fatalf("wire feature key gpuTelemetry missing or false in %s", raw)
	}
}

func TestGPUTelemetry_FourRunModes_ScopeAndAuthIsolation(t *testing.T) {
	t.Cleanup(func() {
		prometheuspkg.SetAuthGate(nil)
		k8s.ResetResourceCache()
		if err := k8s.InitTestResourceCache(testFakeClient); err != nil {
			t.Fatal(err)
		}
	})

	gpuCacheClient := fake.NewClientset(
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "gpu-node-1",
				Labels: map[string]string{"nvidia.com/gpu.count": "2"},
			},
			Status: corev1.NodeStatus{
				Capacity:    corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("2")},
				Allocatable: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("2")},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "gpu-alpha", UID: types.UID("uid-alpha")},
			Spec: corev1.PodSpec{
				NodeName:   "gpu-node-1",
				Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1")}}}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "beta", Name: "gpu-beta", UID: types.UID("uid-beta")},
			Spec: corev1.PodSpec{
				NodeName:   "gpu-node-1",
				Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1")}}}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
	)
	k8s.ResetResourceCache()
	if err := k8s.InitTestResourceCache(gpuCacheClient); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}

	newPromClient := func(t *testing.T, multiCluster bool) *prometheuspkg.Client {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			q := r.Form.Get("query")
			if q == "up" {
				_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"__name__":"up"},"value":[1700000000,"1"]}]}}`))
				return
			}
			if strings.HasPrefix(q, "label_replace(") && strings.Contains(q, "radar_dcgm_metric") {
				_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"radar_dcgm_metric":"DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO"},"value":[1700000090,"1"]}]}}`))
				return
			}
			if strings.HasPrefix(q, "label_replace(") && strings.Contains(q, "radar_metric") {
				if multiCluster {
					_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[` +
						`{"metric":{"radar_metric":"DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO","cluster":"cluster-a"},"value":[1700000090,"1"]},` +
						`{"metric":{"radar_metric":"DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO","cluster":"cluster-b"},"value":[1700000090,"1"]}` +
						`]}}`))
					return
				}
				_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
				return
			}
			if strings.Contains(q, "DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO") {
				_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[` +
					`{"metric":{"Hostname":"gpu-node-1","gpu":"0","UUID":"GPU-0","namespace":"alpha","pod":"gpu-alpha","pod_uid":"uid-alpha"},"value":[1700000090,"0.64"]},` +
					`{"metric":{"Hostname":"gpu-node-1","gpu":"1","UUID":"GPU-1","namespace":"beta","pod":"gpu-beta","pod_uid":"uid-beta"},"value":[1700000090,"0.32"]}` +
					`]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
		}))
		t.Cleanup(srv.Close)
		c := prometheuspkg.NewClient(nil, nil, "gpu-modes-test", nil, false, k8s.GetResourceCache())
		c.Configure(srv.URL, nil)
		t.Cleanup(func() { _ = c.Close() })
		return c
	}

	routerFor := func(s *Server, c *prometheuspkg.Client) http.Handler {
		prometheuspkg.SetAuthGate(s.prometheusAuthGate)
		r := chi.NewRouter()
		prometheuspkg.Routes{Capture: func(context.Context) (*prometheuspkg.Client, error) { return c, nil }}.RegisterRoutes(r)
		return r
	}

	modes := []struct {
		name        string
		listenAddr  string
		authMode    string
		cloudTunnel bool
		withAuth    bool
	}{
		{name: "local", listenAddr: "127.0.0.1:9280", authMode: "none"},
		{name: "in_cluster_auth_on", listenAddr: "0.0.0.0:9280", authMode: "oidc", withAuth: true},
		{name: "hub", listenAddr: "0.0.0.0:9280", authMode: "proxy", cloudTunnel: true, withAuth: true},
		{name: "shared_auth_off", listenAddr: "0.0.0.0:9280", authMode: "none"},
	}

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			s := newAuthServer(auth.Config{Mode: mode.authMode})
			s.listenAddress = mode.listenAddr
			s.cloudConnectCfg = CloudConnectConfig{CloudTunnelConfigured: mode.cloudTunnel}

			var user *auth.User
			if mode.withAuth {
				// Namespace-scoped user: may get Nodes and alpha Pods, denied beta Pods.
				user = &auth.User{Username: "alice-" + mode.name, Groups: []string{"devs"}}
				if mode.cloudTunnel {
					user.Groups = []string{"radar:viewer", "radar:org:test"}
				}
				fakeSARServer(t, func(attr authv1.ResourceAttributes) bool {
					if attr.Resource == "nodes" && attr.Verb == "get" {
						return true
					}
					if attr.Resource == "pods" && attr.Namespace == "alpha" {
						return true
					}
					return false
				})
				s.seedUserPerms(user.Username, user.Groups, &auth.UserPermissions{AllowedNamespaces: []string{"alpha"}})
			}

			// 1. Multi-cluster unlabeled store MUST be withheld as scope_denied_or_unprovable in EVERY run mode.
			multiClient := newPromClient(t, true)
			hMulti := routerFor(s, multiClient)
			recMulti := httptest.NewRecorder()
			hMulti.ServeHTTP(recMulti, requestWithUser(http.MethodGet, "/prometheus/gpu/nodes/gpu-node-1", user))
			if recMulti.Code != http.StatusOK {
				t.Fatalf("multi-cluster status = %d, want 200; body=%s", recMulti.Code, recMulti.Body.String())
			}
			var multiResp prometheuspkg.GPUTelemetryResponse
			if err := json.Unmarshal(recMulti.Body.Bytes(), &multiResp); err != nil {
				t.Fatalf("decode multi-cluster body: %v", err)
			}
			if multiResp.Status != prometheuspkg.GPUTelemetryScopeDeniedOrUnprovable || len(multiResp.Devices) != 0 {
				t.Fatalf("mode %s multi-cluster = (%q, %d devices), want scope_denied_or_unprovable with 0 devices", mode.name, multiResp.Status, len(multiResp.Devices))
			}

			// 2. Single-cluster store returns available telemetry, with RBAC pod redaction when auth is on.
			singleClient := newPromClient(t, false)
			hSingle := routerFor(s, singleClient)
			recSingle := httptest.NewRecorder()
			hSingle.ServeHTTP(recSingle, requestWithUser(http.MethodGet, "/prometheus/gpu/nodes/gpu-node-1", user))
			if recSingle.Code != http.StatusOK {
				t.Fatalf("single-cluster status = %d, want 200; body=%s", recSingle.Code, recSingle.Body.String())
			}
			var singleResp prometheuspkg.GPUTelemetryResponse
			if err := json.Unmarshal(recSingle.Body.Bytes(), &singleResp); err != nil {
				t.Fatalf("decode single-cluster body: %v", err)
			}
			if singleResp.Status != prometheuspkg.GPUTelemetryAvailable || len(singleResp.Devices) != 2 {
				t.Fatalf("mode %s single-cluster = %+v", mode.name, singleResp)
			}
			if singleResp.Devices[0].ComputePercent == nil || *singleResp.Devices[0].ComputePercent != 64 {
				t.Fatalf("gpu0 compute = %v, want 64", singleResp.Devices[0].ComputePercent)
			}

			if mode.withAuth {
				// Beta pod is redacted on Node view for alpha-only caller.
				if singleResp.Devices[1].Pod != nil || !singleResp.Devices[1].PodAccessWithheld {
					t.Fatalf("mode %s failed to redact unauthorized beta pod: %+v", mode.name, singleResp.Devices[1])
				}
				// Beta workload route returns 403 scope_denied_or_unprovable.
				recDenied := httptest.NewRecorder()
				hSingle.ServeHTTP(recDenied, requestWithUser(http.MethodGet, "/prometheus/gpu/workloads/Pod/beta/gpu-beta", user))
				if recDenied.Code != http.StatusForbidden {
					t.Fatalf("mode %s beta pod status = %d, want 403", mode.name, recDenied.Code)
				}
				var deniedResp prometheuspkg.GPUTelemetryResponse
				if err := json.Unmarshal(recDenied.Body.Bytes(), &deniedResp); err != nil {
					t.Fatalf("decode denied body: %v", err)
				}
				if deniedResp.Status != prometheuspkg.GPUTelemetryScopeDeniedOrUnprovable {
					t.Fatalf("mode %s denied status = %q, want scope_denied_or_unprovable", mode.name, deniedResp.Status)
				}
			} else {
				// Auth-off modes (local & shared auth-off) see both pods intact.
				if singleResp.Devices[1].Pod == nil || singleResp.Devices[1].Pod.Name != "gpu-beta" {
					t.Fatalf("mode %s expected gpu-beta visible, got %+v", mode.name, singleResp.Devices[1])
				}
			}
		})
	}
}
