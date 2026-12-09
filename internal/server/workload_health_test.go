package server

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/readreason"
)

func useInMemoryHelmStorage(t *testing.T, status int, body string) {
	t.Helper()
	cfg := &rest.Config{
		Host: "https://k8s.test",
		ContentConfig: rest.ContentConfig{
			ContentType: "application/json",
		},
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/secrets") {
				return jsonHTTPResponse(status, body), nil
			}
			return jsonHTTPResponse(http.StatusNotFound, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`), nil
		}),
	}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	prevClient := k8s.SetTestClient(client)
	prevConfig := k8s.SetTestConfig(cfg)
	helm.ResetTestClient()
	helm.Initialize(nil)
	t.Cleanup(func() {
		helm.ResetTestClient()
		k8s.SetTestConfig(prevConfig)
		k8s.SetTestClient(prevClient)
	})
}

func makeHelmReleaseSecretJSON(t *testing.T, ns, name string, version int, manifest string) string {
	t.Helper()
	rel := &release.Release{
		Name:      name,
		Namespace: ns,
		Version:   version,
		Info:      &release.Info{Status: release.StatusDeployed},
		Chart:     &chart.Chart{Metadata: &chart.Metadata{Name: name, Version: "1.16.2"}},
		Manifest:  manifest,
	}
	raw, err := json.Marshal(rel)
	if err != nil {
		t.Fatal(err)
	}
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	_, _ = gz.Write(raw)
	_ = gz.Close()
	encoded := base64.StdEncoding.EncodeToString(gzBuf.Bytes())
	list := corev1.SecretList{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "SecretList"},
		Items: []corev1.Secret{{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: ns,
				Name:      "sh.helm.release.v1." + name + ".v3",
				Labels: map[string]string{
					"owner":   "helm",
					"name":    name,
					"version": "3",
				},
			},
			Type: "helm.sh/release.v1",
			Data: map[string][]byte{"release": []byte(encoded)},
		}},
	}
	b, _ := json.Marshal(list)
	return string(b)
}

func setupWorkloadHealthDynamicCRDs(t *testing.T, dynObjs ...runtime.Object) {
	t.Helper()
	smGVR := schema.GroupVersionResource{Group: "monitoring.coreos.com", Version: "v1", Resource: "servicemonitors"}
	certGVR := schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}
	hrGVR := schema.GroupVersionResource{Group: "helm.toolkit.fluxcd.io", Version: "v2", Resource: "helmreleases"}
	listKinds := map[schema.GroupVersionResource]string{
		smGVR:   "ServiceMonitorList",
		certGVR: "CertificateList",
		hrGVR:   "HelmReleaseList",
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, dynObjs...)
	verbs := []string{"get", "list", "watch"}
	resources := []k8s.APIResource{
		{Group: "monitoring.coreos.com", Version: "v1", Kind: "ServiceMonitor", Name: "servicemonitors", Namespaced: true, Verbs: verbs},
		{Group: "cert-manager.io", Version: "v1", Kind: "Certificate", Name: "certificates", Namespaced: true, Verbs: verbs},
		{Group: "helm.toolkit.fluxcd.io", Version: "v2", Kind: "HelmRelease", Name: "helmreleases", Namespaced: true, Verbs: verbs},
	}
	if err := k8s.InitTestDynamicResourceCache(dyn, resources); err != nil {
		t.Fatalf("init dynamic cache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	dc := k8s.GetDynamicResourceCache()
	discovered := make(chan struct{})
	dc.OnCRDDiscoveryComplete(func() { close(discovered) })
	dc.DiscoverAllCRDs()
	select {
	case <-discovered:
	case <-time.After(5 * time.Second):
		t.Fatal("CRD discovery timed out")
	}
	for _, gvr := range []schema.GroupVersionResource{smGVR, certGVR, hrGVR} {
		if err := dc.EnsureWatching(gvr); err != nil || !dc.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("sync %s failed: %v", gvr.Resource, err)
		}
	}
}

func TestWorkloadsHealth_RunningExampleAndDeduplication(t *testing.T) {
	depPodinfo := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   "edge",
			Name:        "podinfo",
			UID:         types.UID("u-dep-pod"),
			Generation:  2,
			Annotations: map[string]string{
				"deployment.kubernetes.io/revision": "2",
				"projectsveltos.io/owner-kind":      "ClusterProfile",
				"projectsveltos.io/owner-name":      "podinfo",
			},
		},
		Spec: appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 2,
			Replicas:           2,
			UpdatedReplicas:    1,
			ReadyReplicas:      1,
			AvailableReplicas:  1,
		},
	}
	rsSurge := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       "edge",
			Name:            "podinfo-7f9b8c",
			UID:             types.UID("u-rs-surge"),
			Annotations:     map[string]string{"deployment.kubernetes.io/revision": "2"},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "podinfo", UID: types.UID("u-dep-pod")}},
		},
		Spec: appsv1.ReplicaSetSpec{Replicas: int32Ptr(1)},
	}
	podSurge := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       "edge",
			Name:            "podinfo-7f9b8c-x2k9p",
			UID:             types.UID("u-pod-surge"),
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "podinfo-7f9b8c", UID: types.UID("u-rs-surge")}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:  "podinfo",
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
			}},
		},
	}
	dsEuAudit := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "kube-system",
			Name:      "eu-audit",
			UID:       types.UID("u-ds-eu"),
			Annotations: map[string]string{
				"projectsveltos.io/owner-kind": "ClusterProfile",
				"projectsveltos.io/owner-name": "eu-audit",
			},
		},
		Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 2, UpdatedNumberScheduled: 2, NumberReady: 2, NumberAvailable: 2},
	}
	cmDep1 := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "cert-manager", Name: "cert-manager", UID: types.UID("u-cm-1"), Generation: 1},
		Spec:       appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
		Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
	}
	cmJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Namespace: "cert-manager", Name: "cert-manager-startupapicheck", UID: types.UID("u-cm-4")},
		Status:     batchv1.JobStatus{Succeeded: 1, Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}},
	}

	objs := append(testNamespaces("edge", "kube-system", "cert-manager"),
		depPodinfo, rsSurge, podSurge, dsEuAudit, cmDep1, cmJob,
	)
	useTestResourceCache(t, fake.NewClientset(objs...))

	manifest := `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: cert-manager
  namespace: cert-manager
---
apiVersion: batch/v1
kind: Job
metadata:
  name: cert-manager-startupapicheck
  namespace: cert-manager
---
apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata:
  name: cert-manager
  namespace: cert-manager
`
	useInMemoryHelmStorage(t, http.StatusOK, makeHelmReleaseSecretJSON(t, "cert-manager", "cert-manager", 3, manifest))
	setupWorkloadHealthDynamicCRDs(t,
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "monitoring.coreos.com/v1",
			"kind":       "ServiceMonitor",
			"metadata":   map[string]any{"namespace": "edge", "name": "podinfo", "uid": "u-sm-pod"},
		}},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "monitoring.coreos.com/v1",
			"kind":       "ServiceMonitor",
			"metadata":   map[string]any{"namespace": "cert-manager", "name": "cert-manager", "uid": "u-cm-5"},
		}},
	)

	srv := newProxyAuthServer(t)
	alice := &auth.UserPermissions{AllowedNamespaces: nil} // cluster-wide namespaces
	alice.SetCanI("list", "", "secrets", "", true)
	k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), srv.permCache).Set("alice", nil, alice)
	wantExp := alice.ExpiresAt.UTC().Format(time.RFC3339)

	reqBody := workloadHealthRequest{
		Items: []workloadHealthItemReq{
			{
				ClaimID:       "cp-pod-1/w1",
				Ref:           workloadHealthRef{Group: "apps", Kind: "Deployment", Namespace: "edge", Name: "podinfo"},
				ExpectedOwner: &workloadHealthExpectedOwner{Kind: "ClusterProfile", Name: "podinfo"},
				OwnerBinding:  "bound",
			},
			{
				ClaimID:      "cp-pod-1/w2",
				Ref:          workloadHealthRef{Group: "monitoring.coreos.com", Kind: "ServiceMonitor", Namespace: "edge", Name: "podinfo"},
				OwnerBinding: "bound",
			},
			{
				ClaimID:       "cp-eu-1/w3",
				Ref:           workloadHealthRef{Group: "apps", Kind: "DaemonSet", Namespace: "kube-system", Name: "eu-audit"},
				ExpectedOwner: &workloadHealthExpectedOwner{Kind: "ClusterProfile", Name: "eu-audit"},
				OwnerBinding:  "bound",
			},
			// Duplicate reference to cert-manager Deployment (also in Helm release) -> must deduplicate!
			{
				ClaimID:      "direct-dup/cm1",
				Ref:          workloadHealthRef{Group: "apps", Kind: "Deployment", Namespace: "cert-manager", Name: "cert-manager"},
				OwnerBinding: "bound",
			},
		},
		HelmReleases: []workloadHealthHelmReq{
			{ClaimID: "cp-cm-1/h1", StorageNamespace: "cert-manager", ReleaseName: "cert-manager", OwnerBinding: "bound"},
		},
	}

	w := servePostJSON(srv.Handler(), "/api/workloads/health", reqBody, "alice", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	var got workloadHealthResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.AuthExpiresAt != wantExp {
		t.Fatalf("authExpiresAt = %q, want %q", got.AuthExpiresAt, wantExp)
	}
	if got.Coverage == nil || got.Coverage.Validate() != nil {
		t.Fatalf("invalid coverage: %+v", got.Coverage)
	}

	byName := map[string]workloadHealthMember{}
	for _, m := range got.Members {
		byName[m.Ref.Kind+"/"+m.Ref.Namespace+"/"+m.Ref.Name] = m
	}

	podinfo := byName["Deployment/edge/podinfo"]
	if podinfo.Level != health.FleetDegraded || podinfo.Reason != "ImagePullBackOff" || podinfo.PodName != "podinfo-7f9b8c-x2k9p" || podinfo.RolloutPhase != health.RolloutProgressing {
		t.Fatalf("podinfo member = %+v", podinfo)
	}
	if len(podinfo.Claims) != 1 || podinfo.Claims[0].Attribution != health.ClaimBound {
		t.Fatalf("podinfo claims = %+v", podinfo.Claims)
	}

	sm := byName["ServiceMonitor/edge/podinfo"]
	if sm.KindClass != health.KindClassUngraded || !sm.Exists || sm.Ref.UID != "u-sm-pod" {
		t.Fatalf("ServiceMonitor member = %+v", sm)
	}

	// Deduplicated cert-manager Deployment must appear once with BOTH direct and helm claims.
	cm1 := byName["Deployment/cert-manager/cert-manager"]
	if cm1.Level != health.FleetHealthy || len(cm1.Claims) != 2 {
		t.Fatalf("deduplicated cert-manager member = %+v, want 2 claims", cm1)
	}

	job := byName["Job/cert-manager/cert-manager-startupapicheck"]
	if job.Level != health.FleetNeutral || job.Reason != "Completed" {
		t.Fatalf("job member = %+v", job)
	}

	if len(got.HelmReleases) != 1 || got.HelmReleases[0].InventorySource != "helm_storage" || got.HelmReleases[0].ReleaseRevision != 3 || got.HelmReleases[0].Coverage.Status != "complete" {
		t.Fatalf("helmReleases = %+v", got.HelmReleases)
	}
}

func TestWorkloadsHealth_NoSecretListFallsBackToStampedWithoutLeakingHiddenMembers(t *testing.T) {
	visibleDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-a",
			Name:      "visible-app",
			UID:       types.UID("u-vis"),
			Annotations: map[string]string{
				"meta.helm.sh/release-name":      "my-app",
				"meta.helm.sh/release-namespace": "team-a",
			},
		},
		Spec:   appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
		Status: appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
	}
	// Hidden namespace member stamped with the SAME release — bob cannot see team-b.
	hiddenDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-b",
			Name:      "hidden-secret-app",
			UID:       types.UID("u-hid"),
			Annotations: map[string]string{
				"meta.helm.sh/release-name":      "my-app",
				"meta.helm.sh/release-namespace": "team-a",
			},
		},
		Spec:   appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
		Status: appsv1.DeploymentStatus{Replicas: 1, ReadyReplicas: 0, AvailableReplicas: 0},
	}

	objs := append(testNamespaces("team-a", "team-b"), visibleDep, hiddenDep)
	useTestResourceCache(t, fake.NewClientset(objs...))
	useInMemoryHelmStorage(t, http.StatusForbidden, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`)
	setupWorkloadHealthDynamicCRDs(t)

	srv := newProxyAuthServer(t)
	bob := &auth.UserPermissions{AllowedNamespaces: []string{"team-a"}}
	bob.SetCanI("list", "", "secrets", "", false)
	bob.SetCanI("list", "", "secrets", "team-a", false)
	bob.SetCanI("list", "rbac.authorization.k8s.io", "roles", "", false)
	bob.SetCanI("list", "rbac.authorization.k8s.io", "roles", "team-a", false)
	bob.SetCanI("list", "rbac.authorization.k8s.io", "rolebindings", "", false)
	bob.SetCanI("list", "rbac.authorization.k8s.io", "rolebindings", "team-a", false)
	bob.SetCanI("list", "", "limitranges", "", false)
	bob.SetCanI("list", "", "limitranges", "team-a", false)
	k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), srv.permCache).Set("bob", nil, bob)

	reqBody := workloadHealthRequest{
		Items: []workloadHealthItemReq{
			// Viewer cannot see team-b -> deniedClaims without revealing existence.
			{
				ClaimID:      "direct-hidden",
				Ref:          workloadHealthRef{Group: "apps", Kind: "Deployment", Namespace: "team-b", Name: "hidden-secret-app"},
				OwnerBinding: "bound",
			},
		},
		HelmReleases: []workloadHealthHelmReq{
			{ClaimID: "helm-1", StorageNamespace: "team-a", ReleaseName: "my-app", OwnerBinding: "bound"},
		},
	}

	w := servePostJSON(srv.Handler(), "/api/workloads/health", reqBody, "bob", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "hidden-secret-app") || strings.Contains(w.Body.String(), "team-b") {
		t.Fatalf("response leaked hidden namespace or workload name: %s", w.Body.String())
	}

	var got workloadHealthResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Coverage == nil || got.Coverage.Validate() != nil {
		t.Fatalf("invalid coverage: %+v", got.Coverage)
	}

	// Direct ref in hidden namespace went to deniedClaims.
	if len(got.DeniedClaims) != 1 || got.DeniedClaims[0].ClaimID != "direct-hidden" || got.DeniedClaims[0].Code != readreason.UserNamespaceNotVisible {
		t.Fatalf("deniedClaims = %+v", got.DeniedClaims)
	}

	// Helm release fell back to stamped_objects with partial coverage and unverified attribution.
	if len(got.HelmReleases) != 1 || got.HelmReleases[0].InventorySource != "stamped_objects" || got.HelmReleases[0].Coverage.Status != "partial" || !slices.Contains(got.HelmReleases[0].Coverage.IncompleteReasons, "helm_storage_denied") {
		t.Fatalf("helmReleases = %+v", got.HelmReleases)
	}
	if len(got.Members) != 1 || got.Members[0].Ref.Name != "visible-app" || got.Members[0].Level != health.FleetHealthy {
		t.Fatalf("members = %+v, want only visible-app healthy", got.Members)
	}
	if len(got.Members[0].Claims) != 1 || got.Members[0].Claims[0].Attribution != health.ClaimUnverified {
		t.Fatalf("stamped member attribution must be unverified, got %+v", got.Members[0].Claims)
	}
}

func TestWorkloadsHealth_ProofBeforeMissingAndAttributionStates(t *testing.T) {
	depBound := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "app",
			Name:      "bound-dep",
			UID:       types.UID("u-b"),
			Annotations: map[string]string{
				"projectsveltos.io/owner-kind": "ClusterProfile",
				"projectsveltos.io/owner-name": "prof-a",
				"projectsveltos.io/cluster":    "sveltos/fleet/prod",
			},
		},
		Spec:   appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
		Status: appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
	}
	depUnannotated := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "app", Name: "no-ann", UID: types.UID("u-na")},
		Spec:       appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
		Status:     appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
	}
	depConflict := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "app",
			Name:      "other-owner",
			UID:       types.UID("u-c"),
			Annotations: map[string]string{
				"projectsveltos.io/owner-kind": "ClusterProfile",
				"projectsveltos.io/owner-name": "rival-profile",
			},
		},
		Spec:   appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
		Status: appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
	}

	objs := append(testNamespaces("app", "other-ns"), depBound, depUnannotated, depConflict)
	useTestResourceCache(t, fake.NewClientset(objs...))
	setupWorkloadHealthDynamicCRDs(t)

	// Shared without auth (0.0.0.0, auth.mode: none)
	srv := New(Config{ListenAddress: "0.0.0.0", AuthConfig: auth.Config{Mode: "none"}})
	t.Cleanup(srv.Stop)

	reqBody := workloadHealthRequest{
		Items: []workloadHealthItemReq{
			{ClaimID: "c1", Ref: workloadHealthRef{Group: "apps", Kind: "Deployment", Namespace: "app", Name: "bound-dep"}, ExpectedOwner: &workloadHealthExpectedOwner{Kind: "ClusterProfile", Name: "prof-a", RegisteredCluster: "sveltos/fleet/prod"}, OwnerBinding: "bound"},
			{ClaimID: "c2", Ref: workloadHealthRef{Group: "apps", Kind: "Deployment", Namespace: "app", Name: "no-ann"}, ExpectedOwner: &workloadHealthExpectedOwner{Kind: "ClusterProfile", Name: "prof-a"}, OwnerBinding: "bound"},
			{ClaimID: "c3", Ref: workloadHealthRef{Group: "apps", Kind: "Deployment", Namespace: "app", Name: "other-owner"}, ExpectedOwner: &workloadHealthExpectedOwner{Kind: "ClusterProfile", Name: "prof-a"}, OwnerBinding: "bound"},
			// Absent Deployment in synced namespace -> conclusively Missing!
			{ClaimID: "c4", Ref: workloadHealthRef{Group: "apps", Kind: "Deployment", Namespace: "app", Name: "does-not-exist"}, OwnerBinding: "bound"},
		},
	}

	// Cross-site blocked in shared-without-auth mode.
	if wCross := servePostJSON(srv.Handler(), "/api/workloads/health", reqBody, "", "", "cross-site"); wCross.Code != http.StatusForbidden {
		t.Fatalf("shared-without-auth cross-site status = %d, want 403", wCross.Code)
	}

	w := servePostJSON(srv.Handler(), "/api/workloads/health", reqBody, "", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	var got workloadHealthResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.AuthExpiresAt != "" {
		t.Fatalf("auth-off must omit authExpiresAt, got %q", got.AuthExpiresAt)
	}

	byName := map[string]workloadHealthMember{}
	for _, m := range got.Members {
		byName[m.Ref.Name] = m
	}
	if byName["bound-dep"].Claims[0].Attribution != health.ClaimBound {
		t.Fatalf("bound-dep attribution = %+v", byName["bound-dep"])
	}
	if byName["no-ann"].Claims[0].Attribution != health.ClaimUnverified {
		t.Fatalf("no-ann attribution = %+v", byName["no-ann"])
	}
	if byName["other-owner"].Claims[0].Attribution != health.ClaimContradictory {
		t.Fatalf("other-owner attribution = %+v", byName["other-owner"])
	}
	miss := byName["does-not-exist"]
	if miss.Exists || miss.CollectionState != "synced" || miss.Level != health.FleetUnhealthy || miss.Reason != "Missing" {
		t.Fatalf("conclusively missing member = %+v", miss)
	}

	// Outside --namespace-scope pin: MUST emit unpinned_namespace, NOT Missing/unhealthy.
	prevPin, prevTarget := k8s.ForceNamespaceScope, k8s.GetNamespaceScopeTarget()
	t.Cleanup(func() {
		k8s.ForceNamespaceScope = prevPin
		k8s.SetFallbackNamespace(prevTarget)
	})
	k8s.ForceNamespaceScope = true
	k8s.SetFallbackNamespace("app")

	wPin := servePostJSON(srv.Handler(), "/api/workloads/health", workloadHealthRequest{
		Items: []workloadHealthItemReq{
			{ClaimID: "c-out", Ref: workloadHealthRef{Group: "apps", Kind: "Deployment", Namespace: "other-ns", Name: "absent"}, OwnerBinding: "bound"},
		},
	}, "", "", "same-origin")
	if wPin.Code != http.StatusOK {
		t.Fatalf("pin status = %d body = %s", wPin.Code, wPin.Body.String())
	}
	var pinGot workloadHealthResponse
	if err := json.Unmarshal(wPin.Body.Bytes(), &pinGot); err != nil {
		t.Fatal(err)
	}
	if len(pinGot.Members) != 1 || pinGot.Members[0].CollectionState != "unpinned_namespace" || pinGot.Members[0].Level != "" || pinGot.Members[0].Reason != "" {
		t.Fatalf("outside-pin member must not claim Missing: %+v", pinGot.Members)
	}

	// Validation checks: empty request (400), empty storageNamespace (400), >512 KiB body (413)
	if wEmpty := servePostJSON(srv.Handler(), "/api/workloads/health", `{}`, "", "", "same-origin"); wEmpty.Code != http.StatusBadRequest {
		t.Fatalf("empty request status = %d, want 400", wEmpty.Code)
	}
	if wNoNS := servePostJSON(srv.Handler(), "/api/workloads/health", `{"helmReleases":[{"claimId":"h1","storageNamespace":"","releaseName":"app"}]}`, "", "", "same-origin"); wNoNS.Code != http.StatusBadRequest {
		t.Fatalf("empty storageNamespace status = %d, want 400", wNoNS.Code)
	}
	huge := `{"items":[{"claimId":"` + strings.Repeat("a", maxWorkloadHealthRequestBytes+1024) + `"}]}`
	if w413 := servePostJSON(srv.Handler(), "/api/workloads/health", huge, "", "", "same-origin"); w413.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d, want 413", w413.Code)
	}
}
