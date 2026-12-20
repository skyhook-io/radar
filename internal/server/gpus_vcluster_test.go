package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/auth"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/pkg/accelerators"
)

func vclusterPod(hostNS, hostName, nodeName string, vcName, tenantNS, tenantName string, owner *metav1.OwnerReference) *corev1.Pod {
	p := gpuTestPod(hostNS, hostName, nodeName, corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"}, owner)
	p.Labels = map[string]string{accelerators.LabelVClusterManagedBy: vcName}
	p.Annotations = map[string]string{
		accelerators.AnnotationVClusterObjectNamespace: tenantNS,
		accelerators.AnnotationVClusterObjectName:      tenantName,
		accelerators.AnnotationVClusterObjectUID:       "tenant-uid-" + hostNS + "-" + hostName,
	}
	return p
}

// Mandatory Acceptance Row 8 (Server/API + Warm Fleet Memo + RBAC Isolation Gate):
//  1. Two vClusters with colliding tenant Pod names ("default/trainer-0") stay distinct,
//     preserve GPUWorkloadRow.ID for telemetry joins, and filter cleanly via ?vcluster=.
//  2. Two same-name vClusters ("dev") in different host namespaces ("team-a/dev", "team-b/dev")
//     remain unambiguous via composite IDs.
//  3. Mixed vCluster pods under one host controller set vcluster.mixed=true instead of picking a winner.
//  4. With a warm fleet DCGM memo containing both tenants, a caller restricted to host-alpha
//     receives zero vc-beta workloads, zero vc-beta filter entries, and zero vc-beta telemetry.
func TestGPUsWorkloadsVClusterTwoTenantAndRBACIsolation(t *testing.T) {
	node := gpuTestNode("gpu-h100-1", map[string]string{
		"nvidia.com/gpu.product":  "NVIDIA-H100-80GB-HBM3",
		"nvidia.com/gpu.count":    "8",
		"nvidia.com/gpu.replicas": "1",
	}, map[string]string{"nvidia.com/gpu": "8"}, true)
	node.Status.Capacity = node.Status.Allocatable

	// Two colliding tenants both running default/trainer-0
	podAlpha := vclusterPod("host-alpha", "trainer-0-x-default-x-vc-alpha", "gpu-h100-1", "vc-alpha", "default", "trainer-0", nil)
	podBeta := vclusterPod("host-beta", "trainer-0-x-default-x-vc-beta", "gpu-h100-1", "vc-beta", "default", "trainer-0", nil)

	// Same vCluster release name ("dev") in two distinct host namespaces
	podDevA := vclusterPod("team-a", "eval-0-x-ml-x-dev", "gpu-h100-1", "dev", "ml", "eval-0", nil)
	podDevB := vclusterPod("team-b", "eval-0-x-ml-x-dev", "gpu-h100-1", "dev", "ml", "eval-0", nil)

	// Mixed controller root (one Deployment owning one vCluster pod and one non-vCluster pod)
	isCtrl := true
	mixedDeploy := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "shared-host", Name: "mixed-ctrl", UID: types.UID("uid-mixed-deploy")}}
	mixedRS := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{
		Namespace: "shared-host", Name: "mixed-ctrl-rs", UID: types.UID("uid-mixed-rs"),
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "mixed-ctrl", UID: mixedDeploy.UID, Controller: &isCtrl}},
	}}
	rsOwner := &metav1.OwnerReference{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "mixed-ctrl-rs", UID: mixedRS.UID, Controller: &isCtrl}
	mixedVCPod := vclusterPod("shared-host", "mixed-vc-0", "gpu-h100-1", "vc-mixed", "ns1", "p1", rsOwner)
	mixedPlainPod := gpuTestPod("shared-host", "mixed-plain-0", "gpu-h100-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"}, rsOwner)

	objs := []runtime.Object{
		node,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "host-alpha"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "host-beta"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-b"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shared-host"}},
		podAlpha, podBeta, podDevA, podDevB,
		mixedDeploy, mixedRS, mixedVCPod, mixedPlainPod,
	}
	seedGPUsTestCluster(t, objs, nil)

	t.Run("distinct colliding tenants, composite same-name vclusters, and mixed root honesty", func(t *testing.T) {
		srv := New(Config{DevMode: true})

		rec := httptest.NewRecorder()
		srv.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gpus/workloads", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
		}
		var resp GPUWorkloadsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(resp.Items) != 5 {
			t.Fatalf("len(Items) = %d, want 5", len(resp.Items))
		}
		// All 5 distinct vClusters present in filter catalog with composite IDs.
		if len(resp.VClusters) != 5 {
			t.Fatalf("len(VClusters) = %d, want 5: %+v", len(resp.VClusters), resp.VClusters)
		}

		byID := map[string]GPUWorkloadRow{}
		for _, r := range resp.Items {
			byID[r.ID] = r
		}
		// Existing SubjectKey IDs preserved intact so telemetry/advisory joins keep working.
		alphaRow, ok := byID["/Pod/host-alpha/trainer-0-x-default-x-vc-alpha"]
		if !ok || alphaRow.VCluster == nil || alphaRow.VCluster.ID != "host-alpha/vc-alpha" || alphaRow.VCluster.TenantNamespace != "default" || alphaRow.VCluster.TenantName != "trainer-0" {
			t.Fatalf("alphaRow = %+v", alphaRow)
		}
		betaRow, ok := byID["/Pod/host-beta/trainer-0-x-default-x-vc-beta"]
		if !ok || betaRow.VCluster == nil || betaRow.VCluster.ID != "host-beta/vc-beta" || betaRow.VCluster.TenantNamespace != "default" || betaRow.VCluster.TenantName != "trainer-0" {
			t.Fatalf("betaRow = %+v", betaRow)
		}
		mixedRow, ok := byID["apps/Deployment/shared-host/mixed-ctrl"]
		if !ok || mixedRow.VCluster == nil || !mixedRow.VCluster.Mixed || mixedRow.VCluster.Name != "" {
			t.Fatalf("mixedRow must set VCluster.Mixed=true without picking a winner: %+v", mixedRow)
		}

		// Filter by composite key "team-a/dev" returns ONLY team-a's dev vCluster, never team-b/dev.
		fRec := httptest.NewRecorder()
		srv.router.ServeHTTP(fRec, httptest.NewRequest(http.MethodGet, "/api/gpus/workloads?vcluster=team-a/dev", nil))
		var fResp GPUWorkloadsResponse
		if err := json.Unmarshal(fRec.Body.Bytes(), &fResp); err != nil {
			t.Fatalf("decode filtered: %v", err)
		}
		if len(fResp.Items) != 1 || fResp.Items[0].Ref.Namespace != "team-a" {
			t.Fatalf("?vcluster=team-a/dev items = %+v, want only team-a", fResp.Items)
		}
		// Filter catalog stays computed before ?vcluster= filtering so the dropdown retains all options.
		if len(fResp.VClusters) != 5 {
			t.Fatalf("filtered VClusters catalog = %d, want 5", len(fResp.VClusters))
		}

		// Search (?q=) matches tenant name/namespace and vCluster name.
		qRec := httptest.NewRecorder()
		srv.router.ServeHTTP(qRec, httptest.NewRequest(http.MethodGet, "/api/gpus/workloads?q=vc-alpha", nil))
		var qResp GPUWorkloadsResponse
		if err := json.Unmarshal(qRec.Body.Bytes(), &qResp); err != nil {
			t.Fatalf("decode search: %v", err)
		}
		if len(qResp.Items) != 1 || qResp.Items[0].VCluster == nil || qResp.Items[0].VCluster.ID != "host-alpha/vc-alpha" {
			t.Fatalf("?q=vc-alpha items = %+v", qResp.Items)
		}
	})

	t.Run("warm fleet telemetry memo plus second RBAC-restricted caller leaks zero other-tenant data", func(t *testing.T) {
		pct := func(v float64) *float64 { return &v }
		b := func(v int64) *int64 { return &v }
		// Warm fleet memo (Radar's cluster-wide identity) contains BOTH host-alpha and host-beta devices.
		stubGPUFleetRead(t, prometheuspkg.GPUTelemetryResponse{
			Status: prometheuspkg.GPUTelemetryAvailable,
			Devices: []prometheuspkg.GPUDeviceTelemetry{
				{
					Node: "gpu-h100-1", GPU: "0", UUID: "GPU-ALPHA", Sharing: accelerators.SharingExclusive, Fresh: true,
					ReadingScope: prometheuspkg.GPUReadingScopePod, Provenance: prometheuspkg.GPUProvenanceUIDVerified,
					Pod: &prometheuspkg.GPUPodRef{
						Namespace: "host-alpha", Name: podAlpha.Name, UID: string(podAlpha.UID),
						VCluster: accelerators.PodVClusterTenant(podAlpha),
					},
					ComputePercent: pct(77), FBUsedBytes: b(40), FBTotalBytes: b(80),
				},
				{
					Node: "gpu-h100-1", GPU: "1", UUID: "GPU-BETA", Sharing: accelerators.SharingExclusive, Fresh: true,
					ReadingScope: prometheuspkg.GPUReadingScopePod, Provenance: prometheuspkg.GPUProvenanceUIDVerified,
					Pod: &prometheuspkg.GPUPodRef{
						Namespace: "host-beta", Name: podBeta.Name, UID: string(podBeta.UID),
						VCluster: accelerators.PodVClusterTenant(podBeta),
					},
					ComputePercent: pct(91), FBUsedBytes: b(70), FBTotalBytes: b(80),
				},
			},
		})

		s := newAuthServer(auth.Config{Mode: "proxy"})
		// Caller 1: cluster-admin sees both tenants (simulates warming shared fleet cache).
		adminPerms := &auth.UserPermissions{AllowedNamespaces: []string{"host-alpha", "host-beta"}}
		adminPerms.SetCanI("list", "", "nodes", "", true)
		adminPerms.SetCanI("list", "", "pods", "", true)
		adminPerms.SetCanI("get", "", "pods", "", true)
		s.seedUserPerms("admin", nil, adminPerms)
		adminTel, _ := getGPUsJSONRaw[GPUFleetTelemetryResponse](t, s.handleGPUsTelemetry, requestWithUser(http.MethodGet, "/api/gpus/telemetry", &auth.User{Username: "admin"}))
		if len(adminTel.Workloads) < 2 {
			t.Fatalf("admin telemetry workloads = %+v, want >=2", adminTel.Workloads)
		}

		// Caller 2: restricted strictly to host-alpha, NO Node list permission.
		alphaPerms := &auth.UserPermissions{AllowedNamespaces: []string{"host-alpha"}}
		alphaPerms.SetCanI("list", "", "nodes", "", false)
		alphaPerms.SetCanI("list", "", "pods", "", false)
		alphaPerms.SetCanI("list", "", "pods", "host-alpha", true)
		alphaPerms.SetCanI("get", "", "pods", "host-alpha", true)
		s.seedUserPerms("tenant-alpha", nil, alphaPerms)

		// 1. /api/gpus/workloads must contain ONLY host-alpha/vc-alpha (items AND vclusters catalog).
		wlResp, wlBody := getGPUsJSONRaw[GPUWorkloadsResponse](t, s.handleGPUsWorkloads, requestWithUser(http.MethodGet, "/api/gpus/workloads", &auth.User{Username: "tenant-alpha"}))
		if len(wlResp.Items) != 1 || wlResp.Items[0].VCluster == nil || wlResp.Items[0].VCluster.ID != "host-alpha/vc-alpha" {
			t.Fatalf("tenant-alpha workloads = %+v", wlResp.Items)
		}
		if len(wlResp.VClusters) != 1 || wlResp.VClusters[0].ID != "host-alpha/vc-alpha" {
			t.Fatalf("tenant-alpha vclusters catalog leaked: %+v", wlResp.VClusters)
		}
		for _, forbidden := range []string{"host-beta", "vc-beta", "team-a", "team-b", "vc-mixed"} {
			if strings.Contains(string(wlBody), forbidden) {
				t.Errorf("workloads response leaked %q: %s", forbidden, wlBody)
			}
		}

		// 2. /api/gpus/telemetry projected from warm fleet memo must contain ONLY host-alpha's row.
		telResp, telBody := getGPUsJSONRaw[GPUFleetTelemetryResponse](t, s.handleGPUsTelemetry, requestWithUser(http.MethodGet, "/api/gpus/telemetry", &auth.User{Username: "tenant-alpha"}))
		if len(telResp.Workloads) != 1 || telResp.Workloads[0].ID != "/Pod/host-alpha/trainer-0-x-default-x-vc-alpha" {
			t.Fatalf("tenant-alpha telemetry workloads = %+v", telResp.Workloads)
		}
		if telResp.Workloads[0].Reading == nil || *telResp.Workloads[0].Reading.ComputeMeanPercent != 77 {
			t.Errorf("tenant-alpha compute = %+v, want 77", telResp.Workloads[0].Reading)
		}
		for _, forbidden := range []string{"host-beta", "vc-beta", "GPU-BETA", "91"} {
			if strings.Contains(string(telBody), forbidden) {
				t.Errorf("telemetry response leaked %q from warm fleet memo: %s", forbidden, telBody)
			}
		}
	})
}
