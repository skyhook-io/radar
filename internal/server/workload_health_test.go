package server

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
	appsv1 "k8s.io/api/apps/v1"
	authv1 "k8s.io/api/authorization/v1"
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
	"github.com/skyhook-io/radar/internal/readscope"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

func useInstrumentedHelmAndSARTransport(
	t *testing.T,
	handler func(r *http.Request) (*http.Response, error),
) {
	t.Helper()
	cfg := &rest.Config{
		Host:          "http://k8s.test",
		ContentConfig: rest.ContentConfig{ContentType: "application/json"},
		Dial: func(_ context.Context, _, _ string) (net.Conn, error) {
			clientConn, serverConn := net.Pipe()
			go func() {
				defer serverConn.Close()
				req, err := http.ReadRequest(bufio.NewReader(serverConn))
				if err != nil {
					return
				}
				resp, err := handler(req)
				if err != nil {
					return
				}
				resp.ProtoMajor, resp.ProtoMinor, resp.Close = 1, 1, true
				_ = resp.Write(serverConn)
				if resp.Body != nil {
					_ = resp.Body.Close()
				}
			}()
			return clientConn, nil
		},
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
		Name: name, Namespace: ns, Version: version,
		Info:     &release.Info{Status: release.StatusDeployed},
		Chart:    &chart.Chart{Metadata: &chart.Metadata{Name: name, Version: "1.16.2"}},
		Manifest: manifest,
	}
	raw, _ := json.Marshal(rel)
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
				Labels:    map[string]string{"owner": "helm", "name": name, "version": "3"},
			},
			Type: "helm.sh/release.v1",
			Data: map[string][]byte{"release": []byte(encoded)},
		}},
	}
	b, _ := json.Marshal(list)
	return string(b)
}

func setupWorkloadHealthDynamicCRDs(t *testing.T, syncCRDs bool, dynObjs ...runtime.Object) {
	t.Helper()
	smGVR := schema.GroupVersionResource{Group: "monitoring.coreos.com", Version: "v1", Resource: "servicemonitors"}
	certGVR := schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}
	ciGVR := schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "clusterissuers"}
	hrGVR := schema.GroupVersionResource{Group: "helm.toolkit.fluxcd.io", Version: "v2", Resource: "helmreleases"}
	listKinds := map[schema.GroupVersionResource]string{
		smGVR: "ServiceMonitorList", certGVR: "CertificateList", ciGVR: "ClusterIssuerList", hrGVR: "HelmReleaseList",
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, dynObjs...)
	verbs := []string{"get", "list", "watch"}
	resources := []k8s.APIResource{
		{Group: "monitoring.coreos.com", Version: "v1", Kind: "ServiceMonitor", Name: "servicemonitors", Namespaced: true, Verbs: verbs},
		{Group: "cert-manager.io", Version: "v1", Kind: "Certificate", Name: "certificates", Namespaced: true, Verbs: verbs},
		{Group: "cert-manager.io", Version: "v1", Kind: "ClusterIssuer", Name: "clusterissuers", Namespaced: false, Verbs: verbs},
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
	if syncCRDs {
		for _, gvr := range []schema.GroupVersionResource{smGVR, certGVR, ciGVR, hrGVR} {
			if err := dc.EnsureWatching(gvr); err != nil || !dc.WaitForSync(gvr, 5*time.Second) {
				t.Fatalf("sync %s failed: %v", gvr.Resource, err)
			}
		}
	}
}

func TestWorkloadsHealth_RunningExampleCallerIdentityAndDedup(t *testing.T) {
	depPodinfo := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "edge", Name: "podinfo", UID: "u-dep-pod", Generation: 2,
			Annotations: map[string]string{
				"deployment.kubernetes.io/revision": "2",
				"projectsveltos.io/owner-kind":      "ClusterProfile",
				"projectsveltos.io/owner-name":      "podinfo",
			},
		},
		Spec:   appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
		Status: appsv1.DeploymentStatus{ObservedGeneration: 2, Replicas: 2, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
	}
	rsSurge := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "edge", Name: "podinfo-7f9b8c", UID: "u-rs-surge",
			Annotations:     map[string]string{"deployment.kubernetes.io/revision": "2"},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "podinfo", UID: "u-dep-pod", Controller: boolPtr(true)}},
		},
		Spec: appsv1.ReplicaSetSpec{Replicas: int32Ptr(1)},
	}
	podSurge := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "edge", Name: "podinfo-7f9b8c-x2k9p", UID: "u-pod-surge",
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "podinfo-7f9b8c", UID: "u-rs-surge", Controller: boolPtr(true)}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: "podinfo", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
			}},
		},
	}
	dsEuAudit := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "kube-system", Name: "eu-audit", UID: "u-ds-eu",
			Annotations: map[string]string{"projectsveltos.io/owner-kind": "ClusterProfile", "projectsveltos.io/owner-name": "eu-audit"},
		},
		Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 2, UpdatedNumberScheduled: 2, NumberReady: 2, NumberAvailable: 2},
	}
	cmDep1 := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "cert-manager", Name: "cert-manager", UID: "u-cm-1", Generation: 1},
		Spec:       appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
		Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
	}
	cmJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Namespace: "cert-manager", Name: "cert-manager-startupapicheck", UID: "u-cm-4"},
		Status:     batchv1.JobStatus{Succeeded: 1, Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}},
	}

	objs := append(testNamespaces("edge", "kube-system", "cert-manager"), depPodinfo, rsSurge, podSurge, dsEuAudit, cmDep1, cmJob)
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
	secretJSON := makeHelmReleaseSecretJSON(t, "cert-manager", "cert-manager", 3, manifest)
	var gotImpersonateUser string
	var secretCalls atomic.Int32
	useInstrumentedHelmAndSARTransport(t, func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/secrets") {
			secretCalls.Add(1)
			gotImpersonateUser = r.Header.Get("Impersonate-User")
			return jsonHTTPResponse(http.StatusOK, secretJSON), nil
		}
		return jsonHTTPResponse(http.StatusNotFound, `{}`), nil
	})
	setupWorkloadHealthDynamicCRDs(t, true,
		&unstructured.Unstructured{Object: map[string]any{"apiVersion": "monitoring.coreos.com/v1", "kind": "ServiceMonitor", "metadata": map[string]any{"namespace": "edge", "name": "podinfo", "uid": "u-sm-pod"}}},
		&unstructured.Unstructured{Object: map[string]any{"apiVersion": "monitoring.coreos.com/v1", "kind": "ServiceMonitor", "metadata": map[string]any{"namespace": "cert-manager", "name": "cert-manager", "uid": "u-cm-5"}}},
	)

	srv := newProxyAuthServer(t)
	alice := &auth.UserPermissions{AllowedNamespaces: nil}
	alice.SetCanI("list", "", "secrets", "", true)
	k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), srv.permCache).Set("alice", nil, alice)

	reqBody := workloadHealthRequest{
		Items: []workloadHealthItemReq{
			{ClaimID: "cp-pod-1/w1", Ref: health.RollupMemberRef{Ref: resourceid.NewRef("apps", "Deployment", "edge", "podinfo")}, ExpectedOwner: &sveltosWorkloadExpectedOwner{Kind: "ClusterProfile", Name: "podinfo"}, OwnerBinding: "bound"},
			{ClaimID: "cp-pod-1/w2", Ref: health.RollupMemberRef{Ref: resourceid.NewRef("monitoring.coreos.com", "ServiceMonitor", "edge", "podinfo")}, OwnerBinding: "bound"},
			{ClaimID: "cp-eu-1/w3", Ref: health.RollupMemberRef{Ref: resourceid.NewRef("apps", "DaemonSet", "kube-system", "eu-audit")}, ExpectedOwner: &sveltosWorkloadExpectedOwner{Kind: "ClusterProfile", Name: "eu-audit"}, OwnerBinding: "bound"},
			{ClaimID: "direct-dup/cm1", Ref: health.RollupMemberRef{Ref: resourceid.NewRef("apps", "Deployment", "cert-manager", "cert-manager")}, OwnerBinding: "bound"},
			// Exact duplicate claim row must be deduplicated cleanly.
			{ClaimID: "direct-dup/cm1", Ref: health.RollupMemberRef{Ref: resourceid.NewRef("apps", "Deployment", "cert-manager", "cert-manager")}, OwnerBinding: "bound"},
		},
		HelmReleases: []workloadHealthHelmReq{
			{ClaimID: "cp-cm-1/h1", StorageNamespace: "cert-manager", ReleaseName: "cert-manager", OwnerBinding: "bound"},
		},
	}

	w := servePostJSON(srv.Handler(), "/api/workloads/health", reqBody, "alice", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	if secretCalls.Load() != 1 || gotImpersonateUser != "alice" {
		t.Fatalf("Helm storage read: calls=%d Impersonate-User=%q, want 1 / alice", secretCalls.Load(), gotImpersonateUser)
	}
	var got workloadHealthResponse
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got.Coverage == nil || got.Coverage.Validate() != nil || got.Coverage.Status != "complete" {
		t.Fatalf("coverage = %+v, err=%v", got.Coverage, got.Coverage.Validate())
	}

	byName := map[string]health.RollupMember{}
	for _, m := range got.Members {
		byName[m.Ref.Kind+"/"+m.Ref.Namespace+"/"+m.Ref.Name] = m
	}
	if p := byName["Deployment/edge/podinfo"]; p.Level != health.FleetDegraded || p.Reason != "ImagePullBackOff" || p.PodName != "podinfo-7f9b8c-x2k9p" || p.RolloutPhase != health.RolloutProgressing || p.Exists == nil || !*p.Exists {
		t.Fatalf("podinfo = %+v", p)
	}
	if cm1 := byName["Deployment/cert-manager/cert-manager"]; cm1.Level != health.FleetHealthy || len(cm1.Claims) != 2 {
		t.Fatalf("deduplicated cert-manager = %+v, want 2 claims", cm1)
	}
	if got.HelmReleases[0].InventorySource != "helm_storage" || got.HelmReleases[0].ReleaseRevision != 3 || got.HelmReleases[0].Coverage.Status != "complete" {
		t.Fatalf("helmReleases = %+v", got.HelmReleases)
	}
}

func TestWorkloadsHealth_HiddenManifestMembersAreByteIdentical(t *testing.T) {
	visDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "vis-app", UID: "u-vis"},
		Spec:       appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
		Status:     appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
	}
	hidDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-b", Name: "hid-app", UID: "u-hid"},
		Spec:       appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
		Status:     appsv1.DeploymentStatus{Replicas: 1, ReadyReplicas: 0, AvailableReplicas: 0},
	}
	useTestResourceCache(t, fake.NewClientset(append(testNamespaces("team-a", "team-b"), visDep, hidDep)...))
	setupWorkloadHealthDynamicCRDs(t, true,
		&unstructured.Unstructured{Object: map[string]any{"apiVersion": "cert-manager.io/v1", "kind": "ClusterIssuer", "metadata": map[string]any{"name": "hidden-ci", "uid": "u-ci"}}},
	)

	worldAManifest := `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: vis-app
  namespace: team-a
`
	worldBManifest := worldAManifest + `
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: hid-app
  namespace: team-b
---
apiVersion: v1
kind: Secret
metadata:
  name: top-secret
  namespace: team-a
---
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata:
  name: hidden-ci
`
	currentSecretJSON := makeHelmReleaseSecretJSON(t, "team-a", "app", 3, worldAManifest)
	useInstrumentedHelmAndSARTransport(t, func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/secrets") {
			return jsonHTTPResponse(http.StatusOK, currentSecretJSON), nil
		}
		if strings.Contains(r.URL.Path, "subjectaccessreviews") {
			var sar authv1.SubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&sar)
			// Deny ClusterIssuer; allow list secrets in team-a.
			allowed := sar.Spec.ResourceAttributes != nil && sar.Spec.ResourceAttributes.Resource == "secrets" && sar.Spec.ResourceAttributes.Namespace == "team-a"
			resp, _ := json.Marshal(authv1.SubjectAccessReview{Status: authv1.SubjectAccessReviewStatus{Allowed: allowed}})
			return jsonHTTPResponse(http.StatusCreated, string(resp)), nil
		}
		return jsonHTTPResponse(http.StatusNotFound, `{}`), nil
	})

	srv := newProxyAuthServer(t)
	alice := &auth.UserPermissions{AllowedNamespaces: []string{"team-a"}}
	alice.SetCanI("list", "", "secrets", "", false)
	alice.SetCanI("list", "", "secrets", "team-a", true)
	k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), srv.permCache).Set("alice", nil, alice)

	reqBody := workloadHealthRequest{
		HelmReleases: []workloadHealthHelmReq{{ClaimID: "h1", StorageNamespace: "team-a", ReleaseName: "app", OwnerBinding: "bound"}},
	}

	wA := servePostJSON(srv.Handler(), "/api/workloads/health", reqBody, "alice", "", "same-origin")
	if wA.Code != http.StatusOK {
		t.Fatalf("world A status = %d body = %s", wA.Code, wA.Body.String())
	}

	currentSecretJSON = makeHelmReleaseSecretJSON(t, "team-a", "app", 3, worldBManifest)
	wB := servePostJSON(srv.Handler(), "/api/workloads/health", reqBody, "alice", "", "same-origin")
	if wB.Code != http.StatusOK {
		t.Fatalf("world B status = %d body = %s", wB.Code, wB.Body.String())
	}

	var respA, respB workloadHealthResponse
	if err := json.Unmarshal(wA.Body.Bytes(), &respA); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(wB.Body.Bytes(), &respB); err != nil {
		t.Fatal(err)
	}
	if len(respA.Members) != 1 || len(respB.Members) != 1 || respB.Members[0].Ref != respA.Members[0].Ref || respB.Members[0].Level != respA.Members[0].Level {
		t.Fatalf("visible members diverged: A=%+v B=%+v", respA.Members, respB.Members)
	}
	if len(respB.DeniedClaims) != 0 || respB.Coverage.Status != respA.Coverage.Status {
		t.Fatalf("hidden manifest members altered coverage or deniedClaims: A=%+v B=%+v", respA.Coverage, respB.Coverage)
	}
	bodyB := wB.Body.String()
	for _, forbidden := range []string{"member_access_denied", "hid-app", "u-hid", "hidden-ci", "u-ci", "top-secret"} {
		if strings.Contains(bodyB, forbidden) {
			t.Fatalf("response leaked hidden member %q: %s", forbidden, bodyB)
		}
	}
}

func TestWorkloadsHealth_ZeroSecretCallsOnRefusalsFallbackAndCoverageAccuracy(t *testing.T) {
	visDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-a", Name: "vis-app", UID: "u-vis",
			Annotations: map[string]string{"meta.helm.sh/release-name": "my-app", "meta.helm.sh/release-namespace": "team-a"},
		},
		Spec:   appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
		Status: appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
	}
	hidDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-c", Name: "hid-app", UID: "u-hid",
			Annotations: map[string]string{"meta.helm.sh/release-name": "my-app", "meta.helm.sh/release-namespace": "team-a"},
		},
		Spec:   appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
		Status: appsv1.DeploymentStatus{Replicas: 1, ReadyReplicas: 0, AvailableReplicas: 0},
	}
	useTestResourceCache(t, fake.NewClientset(append(testNamespaces("team-a", "team-b", "team-c"), visDep, hidDep)...))
	setupWorkloadHealthDynamicCRDs(t, true)

	var secretCalls atomic.Int32
	var gotAuthHeader string
	useInstrumentedHelmAndSARTransport(t, func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/secrets") {
			secretCalls.Add(1)
			gotAuthHeader = r.Header.Get("Authorization")
			return jsonHTTPResponse(http.StatusUnauthorized, `{"kind":"Status","status":"Failure","reason":"Unauthorized","code":401}`), nil
		}
		return jsonHTTPResponse(http.StatusNotFound, `{}`), nil
	})

	srv := newProxyAuthServer(t)
	bob := &auth.UserPermissions{AllowedNamespaces: []string{"team-a", "team-b"}}
	bob.SetCanI("list", "", "secrets", "", false)
	bob.SetCanI("list", "", "secrets", "team-a", false)
	k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), srv.permCache).Set("bob", nil, bob)

	// 1. Denied list secrets -> stamped fallback with ZERO outbound Secret calls,
	// and direct denial in team-c makes coverage partial with Read=["team-a"] (or ceiling when scanned).
	reqBody := workloadHealthRequest{
		Items: []workloadHealthItemReq{
			{ClaimID: "direct-ok", Ref: health.RollupMemberRef{Ref: resourceid.NewRef("apps", "Deployment", "team-a", "vis-app")}, OwnerBinding: "bound"},
			{ClaimID: "direct-denied", Ref: health.RollupMemberRef{Ref: resourceid.NewRef("apps", "Deployment", "team-c", "hid-app")}, OwnerBinding: "bound"},
		},
		HelmReleases: []workloadHealthHelmReq{
			{ClaimID: "helm-1", StorageNamespace: "team-a", ReleaseName: "my-app", OwnerBinding: "bound"},
		},
	}
	w := servePostJSON(srv.Handler(), "/api/workloads/health", reqBody, "bob", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	if secretCalls.Load() != 0 {
		t.Fatalf("denied list secrets made %d outbound Secret requests, want 0", secretCalls.Load())
	}
	var got workloadHealthResponse
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got.Coverage.Validate() != nil || got.Coverage.Status != "partial" {
		t.Fatalf("coverage = %+v", got.Coverage)
	}
	if len(got.DeniedClaims) != 1 || got.DeniedClaims[0].Code != readreason.UserNamespaceNotVisible {
		t.Fatalf("deniedClaims = %+v", got.DeniedClaims)
	}
	if len(got.HelmReleases) != 1 || got.HelmReleases[0].InventorySource != "stamped_objects" || !slices.Contains(got.HelmReleases[0].Coverage.IncompleteReasons, "helm_storage_denied") {
		t.Fatalf("helmReleases = %+v", got.HelmReleases)
	}

	// 2. Direct-only request with 1 visible + 1 denied: coverage.Read must list ONLY team-a (NOT team-b).
	wDir := servePostJSON(srv.Handler(), "/api/workloads/health", workloadHealthRequest{Items: reqBody.Items}, "bob", "", "same-origin")
	var dirGot workloadHealthResponse
	_ = json.Unmarshal(wDir.Body.Bytes(), &dirGot)
	if dirGot.Coverage.Validate() != nil || dirGot.Coverage.Status != "partial" || dirGot.Coverage.Read == nil || !slices.Equal(dirGot.Coverage.Read.Namespaces.Names, []string{"team-a"}) {
		t.Fatalf("direct partial coverage.Read = %+v, want only [team-a]", dirGot.Coverage)
	}

	// 3. User-token mode: Bearer token reaches storage and 401 reports auth_failed distinctly
	// from RBAC fallback; tokenless user refuses with ZERO outbound Secret requests.
	prevCredMode := pkgauth.CurrentCredentialMode()
	t.Cleanup(func() { pkgauth.SetCredentialMode(prevCredMode) })
	pkgauth.SetCredentialMode(pkgauth.CredentialsUserToken)
	carol := &auth.UserPermissions{AllowedNamespaces: []string{"team-a"}}
	carol.SetCanI("list", "", "secrets", "", true)
	k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), srv.permCache).Set("carol", nil, carol)
	reqTok := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/workloads/health", strings.NewReader(`{"helmReleases":[{"claimId":"h1","storageNamespace":"team-a","releaseName":"my-app","ownerBinding":"bound"}]}`))
	reqTok.Header.Set("Content-Type", "application/json")
	reqTok.Header.Set("Sec-Fetch-Site", "same-origin")
	reqTok = reqTok.WithContext(k8s.CaptureConnection(auth.ContextWithUser(reqTok.Context(), &auth.User{Username: "carol", Token: "viewer-jwt"})))
	wTok := httptest.NewRecorder()
	srv.handleWorkloadsHealth(wTok, reqTok)
	if gotAuthHeader != "Bearer viewer-jwt" {
		t.Fatalf("expected Bearer viewer-jwt header on storage request, got %q", gotAuthHeader)
	}
	var tokGot workloadHealthResponse
	_ = json.Unmarshal(wTok.Body.Bytes(), &tokGot)
	if len(tokGot.HelmReleases) != 1 || tokGot.HelmReleases[0].InventorySource != "none" || !slices.Contains(tokGot.HelmReleases[0].Coverage.IncompleteReasons, "auth_failed") {
		t.Fatalf("401 storage error must report auth_failed, got %+v", tokGot.HelmReleases)
	}
	beforeTokenless := secretCalls.Load()
	reqNoTok := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/workloads/health", strings.NewReader(`{"helmReleases":[{"claimId":"h1","storageNamespace":"team-a","releaseName":"my-app","ownerBinding":"bound"}]}`))
	reqNoTok.Header.Set("Content-Type", "application/json")
	reqNoTok = reqNoTok.WithContext(k8s.CaptureConnection(auth.ContextWithUser(reqNoTok.Context(), &auth.User{Username: "carol"})))
	wNoTok := httptest.NewRecorder()
	srv.handleWorkloadsHealth(wNoTok, reqNoTok)
	if secretCalls.Load() != beforeTokenless {
		t.Fatalf("tokenless refusal made %d outbound Secret requests, want 0", secretCalls.Load()-beforeTokenless)
	}
	var noTokGot workloadHealthResponse
	_ = json.Unmarshal(wNoTok.Body.Bytes(), &noTokGot)
	if len(noTokGot.HelmReleases) != 1 || noTokGot.HelmReleases[0].InventorySource != "none" || !slices.Contains(noTokGot.HelmReleases[0].Coverage.IncompleteReasons, "auth_failed") {
		t.Fatalf("tokenless refusal must report auth_failed, got %+v", noTokGot.HelmReleases)
	}
	pkgauth.SetCredentialMode(prevCredMode)

	// 4. Pinned process whose pin is excluded by viewer's ceiling must NEVER claim pin was read.
	prevPin, prevTarget := k8s.ForceNamespaceScope, k8s.GetNamespaceScopeTarget()
	t.Cleanup(func() {
		k8s.ForceNamespaceScope = prevPin
		k8s.SetFallbackNamespace(prevTarget)
	})
	k8s.ForceNamespaceScope = true
	k8s.SetFallbackNamespace("team-c")
	beforePinCalls := secretCalls.Load()
	wPin := servePostJSON(srv.Handler(), "/api/workloads/health", workloadHealthRequest{
		HelmReleases: []workloadHealthHelmReq{{ClaimID: "h1", StorageNamespace: "team-a", ReleaseName: "my-app"}},
	}, "bob", "", "same-origin")
	if secretCalls.Load() != beforePinCalls {
		t.Fatalf("outside-pin storageNamespace made outbound Secret request")
	}
	var pinGot workloadHealthResponse
	_ = json.Unmarshal(wPin.Body.Bytes(), &pinGot)
	if pinGot.Coverage.Validate() != nil || pinGot.Coverage.Read != nil || pinGot.Coverage.Status != "partial" {
		t.Fatalf("pin excluded by ceiling must have Read=nil and partial coverage, got %+v", pinGot.Coverage)
	}
}

func TestWorkloadsHealth_ProofBeforeMissingAttributionOriginsAndByteCap(t *testing.T) {
	depBound := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "app", Name: "bound-dep", UID: "u-b",
			Annotations: map[string]string{
				"projectsveltos.io/owner-kind": "ClusterProfile",
				"projectsveltos.io/owner-name": "prof-a",
				"projectsveltos.io/cluster":    "sveltos/fleet/prod",
			},
		},
		Spec:   appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
		Status: appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
	}
	depPartialCluster := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "app", Name: "cluster-only", UID: "u-co",
			Annotations: map[string]string{"projectsveltos.io/cluster": "sveltos/other/cluster"},
		},
		Spec:   appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
		Status: appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
	}

	useTestResourceCache(t, fake.NewClientset(append(testNamespaces("app", "other-ns"), depBound, depPartialCluster)...))
	// Sync=false leaves ServiceMonitor CRD cold/unsynced; Canary CRD is absent from discovery!
	setupWorkloadHealthDynamicCRDs(t, false)

	srv := New(Config{ListenAddress: "0.0.0.0", AuthConfig: auth.Config{Mode: "none"}})
	t.Cleanup(srv.Stop)

	reqBody := workloadHealthRequest{
		Items: []workloadHealthItemReq{
			// 1. Positive bound with matching owner + cluster stamp.
			{ClaimID: "c1", Ref: health.RollupMemberRef{Ref: resourceid.NewRef("apps", "Deployment", "app", "bound-dep")}, ExpectedOwner: &sveltosWorkloadExpectedOwner{Kind: "ClusterProfile", Name: "prof-a", RegisteredCluster: "sveltos/fleet/prod"}, OwnerBinding: "bound"},
			// 2. Missing expectedOwner NEVER binds -> unverified.
			{ClaimID: "c2", Ref: health.RollupMemberRef{Ref: resourceid.NewRef("apps", "Deployment", "app", "bound-dep")}, OwnerBinding: "bound"},
			// 3. Supplied object UID mismatch on recreated object -> contradictory.
			{ClaimID: "c3", Ref: health.RollupMemberRef{Ref: resourceid.NewRef("apps", "Deployment", "app", "bound-dep"), UID: "stale-uid"}, ExpectedOwner: &sveltosWorkloadExpectedOwner{Kind: "ClusterProfile", Name: "prof-a"}, OwnerBinding: "bound"},
			// 4. Conflicting registeredCluster stamp even without owner annotations -> contradictory.
			{ClaimID: "c4", Ref: health.RollupMemberRef{Ref: resourceid.NewRef("apps", "Deployment", "app", "cluster-only")}, ExpectedOwner: &sveltosWorkloadExpectedOwner{Kind: "ClusterProfile", Name: "prof-a", RegisteredCluster: "sveltos/fleet/prod"}, OwnerBinding: "bound"},
			// 5. Proven Missing from synced store for existing GVR inside pin.
			{ClaimID: "c5", Ref: health.RollupMemberRef{Ref: resourceid.NewRef("apps", "Deployment", "app", "gone")}, ExpectedOwner: &sveltosWorkloadExpectedOwner{Kind: "ClusterProfile", Name: "prof-a"}, OwnerBinding: "bound"},
			// 6. Absent CRD (flagger.app/Canary not installed) -> absentCRD, Exists==nil, NOT Missing!
			{ClaimID: "c6", Ref: health.RollupMemberRef{Ref: resourceid.NewRef("flagger.app", "Canary", "app", "missing-crd")}, ExpectedOwner: &sveltosWorkloadExpectedOwner{Kind: "ClusterProfile", Name: "prof-a"}, OwnerBinding: "bound"},
			// 7. Cold dynamic informer (ServiceMonitor installed, not synced) -> unsynced, Exists==nil, NOT Missing!
			{ClaimID: "c7", Ref: health.RollupMemberRef{Ref: resourceid.NewRef("monitoring.coreos.com", "ServiceMonitor", "app", "cold-sm")}, ExpectedOwner: &sveltosWorkloadExpectedOwner{Kind: "ClusterProfile", Name: "prof-a"}, OwnerBinding: "bound"},
		},
	}

	// Both cross-site and same-site foreign Origin blocked (403).
	if wCross := servePostJSON(srv.Handler(), "/api/workloads/health", reqBody, "", "", "cross-site"); wCross.Code != http.StatusForbidden {
		t.Fatalf("cross-site = %d, want 403", wCross.Code)
	}
	if wForeign := servePostJSONWithHeaders(srv.Handler(), "/api/workloads/health", reqBody, "", "", "same-site", "https://evil.example.com", "radar.example.com"); wForeign.Code != http.StatusForbidden {
		t.Fatalf("same-site foreign Origin = %d, want 403", wForeign.Code)
	}

	w := servePostJSON(srv.Handler(), "/api/workloads/health", reqBody, "", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	var got workloadHealthResponse
	_ = json.Unmarshal(w.Body.Bytes(), &got)

	byClaim := map[string]health.RollupMemberClaim{}
	byName := map[string]health.RollupMember{}
	for _, m := range got.Members {
		byName[m.Ref.Name] = m
		for _, c := range m.Claims {
			byClaim[c.ClaimID] = c
		}
	}
	if byClaim["c1"].Attribution != health.ClaimBound || !byClaim["c1"].ClusterStamped || byClaim["c1"].StampKey != "ClusterProfile/prof-a@sveltos/fleet/prod" {
		t.Fatalf("c1 = %+v, want bound+ClusterStamped+StampKey", byClaim["c1"])
	}
	if byClaim["c2"].Attribution != health.ClaimUnverified {
		t.Fatalf("c2 (missing expectedOwner) = %+v, want unverified", byClaim["c2"])
	}
	if byClaim["c3"].Attribution != health.ClaimContradictory {
		t.Fatalf("c3 (UID mismatch) = %+v, want contradictory", byClaim["c3"])
	}
	if byClaim["c4"].Attribution != health.ClaimContradictory {
		t.Fatalf("c4 (cluster stamp conflict) = %+v, want contradictory", byClaim["c4"])
	}
	if m := byName["gone"]; m.Exists == nil || *m.Exists || m.CollectionState != health.CollectionSynced || m.Level != health.FleetUnhealthy || m.Reason != "Missing" {
		t.Fatalf("proven Missing = %+v", m)
	}
	if m := byName["missing-crd"]; m.Exists != nil || m.CollectionState != health.CollectionAbsentCRD || m.Level != "" {
		t.Fatalf("absent CRD must emit absentCRD with nil Exists and empty level, got %+v", m)
	}
	if m := byName["cold-sm"]; m.Exists != nil || m.CollectionState != health.CollectionDisabled || m.Level != "" {
		t.Fatalf("unwatched dynamic informer must emit disabled with nil Exists, got %+v", m)
	}

	// Real byte cap: packing enforces the exact byte bound without pagination.
	eval := &workloadHealthEvaluator{s: srv, r: httptest.NewRequest(http.MethodPost, "/api/workloads/health", nil), conn: k8s.Current(), cache: k8s.GetResourceCache(), coverageGaps: map[readreason.Code]bool{}, completedReadNS: map[string]bool{}}
	bigResp := workloadHealthResponse{
		ObservedAt: "2026-12-08T18:00:00Z",
		Members:    make([]health.RollupMember, 20), DeniedClaims: []workloadHealthDeniedClaim{}, HelmReleases: []workloadHealthHelmResult{},
		Coverage: eval.buildCoverage(),
	}
	for i := range bigResp.Members {
		bigResp.Members[i] = health.RollupMember{
			Ref:       health.RollupMemberRef{Ref: resourceid.NewRef("apps", "Deployment", "app", strings.Repeat("x", 100))},
			KindClass: health.KindClassWorkload, CollectionState: health.CollectionSynced, Exists: boolPtr(true), Level: health.FleetHealthy,
			Claims: []health.RollupMemberClaim{{ClaimID: "c", Source: "direct", Attribution: health.ClaimBound}},
		}
	}
	rawCapped, err := packBoundedWorkloadHealthResponse(&bigResp, eval, 1200)
	if err != nil {
		t.Fatal(err)
	}
	if len(rawCapped)+1 > 1200 {
		t.Fatalf("packed response exceeded 1200 bytes: %d", len(rawCapped)+1)
	}
	if strings.Contains(string(rawCapped), `"hasMore"`) || bigResp.Coverage.Status != "partial" {
		t.Fatalf("capped spoke response must be partial without pagination, got %s", rawCapped)
	}

	// Outside --namespace-scope pin: emits unpinnedNamespace with nil Exists, NOT Missing.
	prevPin, prevTarget := k8s.ForceNamespaceScope, k8s.GetNamespaceScopeTarget()
	t.Cleanup(func() {
		k8s.ForceNamespaceScope = prevPin
		k8s.SetFallbackNamespace(prevTarget)
	})
	k8s.ForceNamespaceScope = true
	k8s.SetFallbackNamespace("app")
	wPin := servePostJSON(srv.Handler(), "/api/workloads/health", workloadHealthRequest{
		Items: []workloadHealthItemReq{{ClaimID: "c-out", Ref: health.RollupMemberRef{Ref: resourceid.NewRef("apps", "Deployment", "other-ns", "absent")}, OwnerBinding: "bound"}},
	}, "", "", "same-origin")
	var pinGot workloadHealthResponse
	_ = json.Unmarshal(wPin.Body.Bytes(), &pinGot)
	if len(pinGot.Members) != 1 || pinGot.Members[0].CollectionState != health.CollectionUnpinnedNamespace || pinGot.Members[0].Exists != nil || pinGot.Members[0].Level != "" {
		t.Fatalf("outside-pin must emit unpinnedNamespace with nil Exists: %+v", pinGot.Members)
	}

	// Exhausted SAR budget leaves uncached namespaces unchecked.
	k8s.ForceNamespaceScope = false
	authSrv := newProxyAuthServer(t)
	dan := &auth.UserPermissions{AllowedNamespaces: []string{"app", "other-ns"}}
	k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), authSrv.permCache).Set("dan", nil, dan)
	reqEx := httptest.NewRequest(http.MethodPost, "/api/workloads/health", nil)
	reqEx = reqEx.WithContext(k8s.CaptureConnection(auth.ContextWithUser(reqEx.Context(), &auth.User{Username: "dan"})))
	reqEx = withRequestAccessBudget(reqEx, readscope.NewAccessBudget(0))
	kindGate := authSrv.computeSearchKindRBAC(reqEx)
	_, _, unchecked := kindGate([]string{"app", "other-ns"}, "", "secrets")
	if len(unchecked) == 0 {
		t.Fatalf("expected unchecked partition with exhausted budget")
	}

	// Validation: empty (400), empty storageNamespace (400), >512 KiB (413).
	if wEmpty := servePostJSON(srv.Handler(), "/api/workloads/health", `{}`, "", "", "same-origin"); wEmpty.Code != http.StatusBadRequest {
		t.Fatalf("empty request = %d, want 400", wEmpty.Code)
	}
	if wNoNS := servePostJSON(srv.Handler(), "/api/workloads/health", `{"helmReleases":[{"claimId":"h1","storageNamespace":"","releaseName":"app"}]}`, "", "", "same-origin"); wNoNS.Code != http.StatusBadRequest {
		t.Fatalf("empty storageNamespace = %d, want 400", wNoNS.Code)
	}
	huge := `{"items":[{"claimId":"` + strings.Repeat("a", maxWorkloadHealthRequestBytes+1024) + `"}]}`
	if w413 := servePostJSON(srv.Handler(), "/api/workloads/health", huge, "", "", "same-origin"); w413.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body = %d, want 413", w413.Code)
	}
}

func TestWorkloadsHealth_ProvenMissDedupFailedUpgradeAndRetriedJob(t *testing.T) {
	failedPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "edge", Name: "migrator-fail", UID: "pod-fail",
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: "migrator", UID: "u-job", Controller: boolPtr(true)}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Error"},
	}
	okPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "edge", Name: "migrator-ok", UID: "pod-ok",
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: "migrator", UID: "u-job", Controller: boolPtr(true)}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodSucceeded},
	}
	completedJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Namespace: "edge", Name: "migrator", UID: "u-job", Annotations: map[string]string{"projectsveltos.io/owner-kind": "ClusterProfile", "projectsveltos.io/owner-name": "app"}},
		Status: batchv1.JobStatus{
			Succeeded:  1,
			Failed:     1,
			Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}},
		},
	}
	useTestResourceCache(t, fake.NewClientset(append(testNamespaces("edge"), completedJob, failedPod, okPod)...))
	setupWorkloadHealthDynamicCRDs(t, true)

	v1Rel := &release.Release{
		Name: "app", Namespace: "edge", Version: 1,
		Info:     &release.Info{Status: release.StatusDeployed},
		Chart:    &chart.Chart{Metadata: &chart.Metadata{Name: "app", Version: "1.0.0"}},
		Manifest: "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: missing-dep\n  namespace: edge\n",
	}
	v2Rel := &release.Release{
		Name: "app", Namespace: "edge", Version: 2,
		Info:     &release.Info{Status: release.StatusFailed},
		Chart:    &chart.Chart{Metadata: &chart.Metadata{Name: "app", Version: "2.0.0"}},
		Manifest: "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: missing-dep\n  namespace: edge\n---\napiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: v2-never-created\n  namespace: edge\n",
	}
	enc := func(r *release.Release) corev1.Secret {
		raw, _ := json.Marshal(r)
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		_, _ = gz.Write(raw)
		_ = gz.Close()
		return corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "edge",
				Name:      fmt.Sprintf("sh.helm.release.v1.%s.v%d", r.Name, r.Version),
				Labels:    map[string]string{"owner": "helm", "name": r.Name, "version": fmt.Sprintf("%d", r.Version)},
			},
			Type: "helm.sh/release.v1",
			Data: map[string][]byte{"release": []byte(base64.StdEncoding.EncodeToString(buf.Bytes()))},
		}
	}
	listJSON, _ := json.Marshal(corev1.SecretList{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "SecretList"},
		Items:    []corev1.Secret{enc(v1Rel), enc(v2Rel)},
	})
	useInstrumentedHelmAndSARTransport(t, func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK, ProtoMajor: 1, ProtoMinor: 1,
			Header: http.Header{"Content-Type": []string{"application/json"}},
			Body:   io.NopCloser(strings.NewReader(string(listJSON))),
		}, nil
	})

	srv := newProxyAuthServer(t)
	alice := &auth.UserPermissions{AllowedNamespaces: nil}
	alice.SetCanI("list", "", "secrets", "", true)
	k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), srv.permCache).Set("alice", nil, alice)

	reqBody := workloadHealthRequest{
		Items: []workloadHealthItemReq{
			{ClaimID: "c-direct-miss", Ref: health.RollupMemberRef{Ref: resourceid.NewRef("apps", "Deployment", "edge", "missing-dep"), UID: "old-dep-uid"}, ExpectedOwner: &sveltosWorkloadExpectedOwner{Kind: "ClusterProfile", Name: "app"}, OwnerBinding: "bound"},
			{ClaimID: "c-job", Ref: health.RollupMemberRef{Ref: resourceid.NewRef("batch", "Job", "edge", "migrator")}, ExpectedOwner: &sveltosWorkloadExpectedOwner{Kind: "ClusterProfile", Name: "app"}, OwnerBinding: "bound"},
		},
		HelmReleases: []workloadHealthHelmReq{
			{ClaimID: "c-helm", StorageNamespace: "edge", ReleaseName: "app", OwnerBinding: "bound"},
		},
	}
	w := servePostJSON(srv.Handler(), "/api/workloads/health", reqBody, "alice", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	var got workloadHealthResponse
	_ = json.Unmarshal(w.Body.Bytes(), &got)

	if len(got.HelmReleases) != 1 || got.HelmReleases[0].ReleaseRevision != 1 || got.HelmReleases[0].Coverage.Status != "complete" {
		t.Fatalf("helmReleases = %+v, want rev 1 complete", got.HelmReleases)
	}
	var missMembers []health.RollupMember
	var jobMember *health.RollupMember
	for i := range got.Members {
		m := got.Members[i]
		if m.Ref.Name == "v2-never-created" {
			t.Fatalf("failed v2 revision leaked v2-never-created as member: %+v", m)
		}
		if m.Ref.Name == "missing-dep" {
			missMembers = append(missMembers, m)
		}
		if m.Ref.Name == "migrator" {
			jobMember = &got.Members[i]
		}
	}
	if len(missMembers) != 1 || missMembers[0].Ref.UID != "" || len(missMembers[0].Claims) != 2 {
		t.Fatalf("proven miss members = %+v, want 1 deduplicated member with UID='' and 2 claims", missMembers)
	}
	if jobMember == nil || jobMember.Level != health.FleetNeutral || jobMember.Reason != "Completed" {
		t.Fatalf("completed retried job member = %+v, want neutral/Completed", jobMember)
	}
	rollup := health.RollupFleetHealth(got.Members, "")
	if rollup.Checked != 2 || rollup.NotHealthy != 1 || rollup.Neutral != 1 {
		t.Fatalf("rollup = %+v, want checked=2 notHealthy=1 neutral=1", rollup)
	}
}

func TestWorkloadsHealth_SingleObservationAcrossDirectAndHelmUpdate(t *testing.T) {
	unhealthyDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "edge", Name: "app", UID: "u-app", Generation: 1},
		Spec:       appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
		Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 0, AvailableReplicas: 0},
	}
	clientset := fake.NewClientset(append(testNamespaces("edge"), unhealthyDep)...)
	useTestResourceCache(t, clientset)
	setupWorkloadHealthDynamicCRDs(t, true)

	manifest := "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: app\n  namespace: edge\n"
	secretJSON := makeHelmReleaseSecretJSON(t, "edge", "app", 3, manifest)
	useInstrumentedHelmAndSARTransport(t, func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/secrets") {
			// Simulate the Deployment recovering to 1/1 in the informer while the
			// handler performs the live Helm Secret LIST.
			recovered := unhealthyDep.DeepCopy()
			recovered.Status.ReadyReplicas = 1
			recovered.Status.AvailableReplicas = 1
			if _, err := clientset.AppsV1().Deployments("edge").UpdateStatus(context.Background(), recovered, metav1.UpdateOptions{}); err != nil {
				t.Errorf("update deployment status: %v", err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				if obj, found, ok := k8s.GetResourceCache().ReadableObject("deployments", "edge", "app"); ok && found {
					if d, isDep := obj.(*appsv1.Deployment); isDep && d.Status.AvailableReplicas == 1 {
						break
					}
				}
				time.Sleep(5 * time.Millisecond)
			}
			return jsonHTTPResponse(http.StatusOK, secretJSON), nil
		}
		return jsonHTTPResponse(http.StatusNotFound, `{}`), nil
	})

	srv := newProxyAuthServer(t)
	alice := &auth.UserPermissions{AllowedNamespaces: nil}
	alice.SetCanI("list", "", "secrets", "", true)
	k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), srv.permCache).Set("alice", nil, alice)

	reqBody := workloadHealthRequest{
		Items: []workloadHealthItemReq{
			// Unverified direct claim (object has no Sveltos stamp).
			{ClaimID: "c-direct", Ref: health.RollupMemberRef{Ref: resourceid.NewRef("apps", "Deployment", "edge", "app")}, ExpectedOwner: &sveltosWorkloadExpectedOwner{Kind: "ClusterProfile", Name: "app"}, OwnerBinding: "bound"},
		},
		HelmReleases: []workloadHealthHelmReq{
			{ClaimID: "c-helm", StorageNamespace: "edge", ReleaseName: "app", OwnerBinding: "bound"},
		},
	}
	w := servePostJSON(srv.Handler(), "/api/workloads/health", reqBody, "alice", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	var got workloadHealthResponse
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if len(got.Members) != 1 {
		t.Fatalf("members = %+v, want 1", got.Members)
	}
	m := got.Members[0]
	if m.Level != health.FleetHealthy || len(m.Claims) != 2 {
		t.Fatalf("member after informer recovery during Helm read = %+v, want healthy with 2 claims", m)
	}
	rollup := health.RollupFleetHealth(got.Members, "")
	if rollup.Level != health.FleetHealthy || rollup.Checked != 1 {
		t.Fatalf("rollup = %+v, want confirmed healthy checked=1", rollup)
	}
}

func TestWorkloadsHealth_SessionGenAndPerReleaseWorkBound(t *testing.T) {
	// Build 1 huge release (260 deployments > maxWorkloadHealthExpandedPerRelease=250)
	// and 1 normal sibling release (2 deployments) in the same batch: the huge release
	// must cap at 250 with release_budget_exceeded without starving the sibling release.
	var objs []runtime.Object
	objs = append(objs, testNamespaces("edge")...)
	var hugeManifest strings.Builder
	for i := range 260 {
		name := fmt.Sprintf("huge-%03d", i)
		objs = append(objs, &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Namespace: "edge", Name: name, UID: types.UID("u-h-" + name), Generation: 1},
			Spec:       appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
		})
		fmt.Fprintf(&hugeManifest, "---\napiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: %s\n  namespace: edge\n", name)
	}
	var siblingManifest strings.Builder
	for _, name := range []string{"a-sib-healthy", "z-sib-failing"} {
		dep := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Namespace: "edge", Name: name, UID: types.UID("u-s-" + name), Generation: 1},
			Spec:       appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
		}
		if name == "z-sib-failing" {
			dep.Status = appsv1.DeploymentStatus{
				ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1,
				Conditions: []appsv1.DeploymentCondition{{
					Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded",
				}},
			}
		}
		objs = append(objs, dep)
		fmt.Fprintf(&siblingManifest, "---\napiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: %s\n  namespace: edge\n", name)
	}

	useTestResourceCache(t, fake.NewClientset(objs...))
	setupWorkloadHealthDynamicCRDs(t, true)
	k8s.SetTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "spoke-1"})

	var hugeList, sibList, retainedList corev1.SecretList
	_ = json.Unmarshal([]byte(makeHelmReleaseSecretJSON(t, "edge", "huge-rel", 3, hugeManifest.String())), &hugeList)
	_ = json.Unmarshal([]byte(makeHelmReleaseSecretJSON(t, "edge", "sib-rel", 3, siblingManifest.String())), &sibList)
	const retainedManifest = "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: a-sib-healthy\n  namespace: edge\n"
	_ = json.Unmarshal([]byte(makeHelmReleaseSecretJSON(t, "edge", "retained-rel", 3, retainedManifest)), &retainedList)
	combinedBytes, _ := json.Marshal(corev1.SecretList{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "SecretList"},
		Items:    append(append(hugeList.Items, sibList.Items...), retainedList.Items...),
	})
	combinedJSON := string(combinedBytes)
	useInstrumentedHelmAndSARTransport(t, func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/secrets") {
			return jsonHTTPResponse(http.StatusOK, combinedJSON), nil
		}
		return jsonHTTPResponse(http.StatusNotFound, `{}`), nil
	})

	srv := New(Config{ListenAddress: "127.0.0.1", AuthConfig: auth.Config{Mode: "none"}})
	t.Cleanup(srv.Stop)

	reqBody := workloadHealthRequest{
		HelmReleases: []workloadHealthHelmReq{
			{ClaimID: "c-huge", StorageNamespace: "edge", ReleaseName: "huge-rel", OwnerBinding: "bound"},
			{ClaimID: "c-sib", StorageNamespace: "edge", ReleaseName: "sib-rel", OwnerBinding: "bound"},
		},
	}
	w := servePostJSON(srv.Handler(), "/api/workloads/health", reqBody, "", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	var got workloadHealthResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.SessionGen == "" {
		t.Fatalf("expected non-empty top-level sessionGen on /api/workloads/health")
	}
	byRel := map[string]workloadHealthHelmResult{}
	for _, hr := range got.HelmReleases {
		byRel[hr.ReleaseName] = hr
	}
	if byRel["huge-rel"].Coverage.Status != "partial" || !slices.Contains(byRel["huge-rel"].Coverage.IncompleteReasons, "release_budget_exceeded") {
		t.Fatalf("huge-rel coverage = %+v, want partial release_budget_exceeded", byRel["huge-rel"].Coverage)
	}
	if byRel["sib-rel"].Coverage.Status != "complete" {
		t.Fatalf("sib-rel should not be starved by huge-rel, got %+v", byRel["sib-rel"].Coverage)
	}
	hugeCount, sibCount := 0, 0
	for _, m := range got.Members {
		if strings.HasPrefix(m.Ref.Name, "huge-") {
			hugeCount++
		} else {
			sibCount++
		}
	}
	if hugeCount != maxWorkloadHealthExpandedPerRelease || sibCount != 2 {
		t.Fatalf("expanded counts huge=%d sib=%d, want %d and 2", hugeCount, sibCount, maxWorkloadHealthExpandedPerRelease)
	}
	if last := got.Members[len(got.Members)-1]; last.Ref.Name != "z-sib-failing" || last.Level != health.FleetUnhealthy {
		t.Fatalf("last member = %+v, want the failing sibling deployment", last)
	}

	t.Run("byte cap marks claims that lose members", func(t *testing.T) {
		reqBody.HelmReleases = append(reqBody.HelmReleases, workloadHealthHelmReq{
			ClaimID: "c-sib", StorageNamespace: "edge", ReleaseName: "retained-rel", OwnerBinding: "bound",
		})
		// Distinct claims on the same release grow the wire payload without growing the live read.
		for i := range 16 {
			claimID := fmt.Sprintf("%02d-%s", i, strings.Repeat("x", maxWorkloadHealthClaimIDLength-3))
			reqBody.HelmReleases = append(reqBody.HelmReleases, workloadHealthHelmReq{
				ClaimID: claimID, StorageNamespace: "edge", ReleaseName: "huge-rel", OwnerBinding: "bound",
			})
		}
		for _, name := range []string{"a-sib-healthy", "z-sib-failing"} {
			reqBody.Items = append(reqBody.Items, workloadHealthItemReq{
				ClaimID: "direct-group", Ref: health.RollupMemberRef{Ref: resourceid.NewRef("apps", "Deployment", "edge", name)},
				OwnerBinding: "bound",
			})
		}
		w := servePostJSON(srv.Handler(), "/api/workloads/health", reqBody, "", "", "same-origin")
		if w.Code != http.StatusOK || w.Body.Len() > maxWorkloadHealthResponseBytes {
			t.Fatalf("byte-capped response: status=%d bytes=%d", w.Code, w.Body.Len())
		}
		var capped workloadHealthResponse
		if err := json.Unmarshal(w.Body.Bytes(), &capped); err != nil {
			t.Fatal(err)
		}
		if err := capped.Coverage.Validate(); err != nil {
			t.Fatal(err)
		}
		for _, code := range []readreason.Code{readreason.ListTooLarge, readreason.ResponseTruncated} {
			if !slices.ContainsFunc(capped.Coverage.Gaps, func(g resourceapi.Gap) bool { return g.Code == code }) {
				t.Errorf("batch coverage gaps = %+v, missing %s", capped.Coverage.Gaps, code)
			}
		}
		if len(capped.HelmReleases) != len(reqBody.HelmReleases) {
			t.Fatalf("retained %d Helm results, want %d", len(capped.HelmReleases), len(reqBody.HelmReleases))
		}
		for _, hr := range capped.HelmReleases {
			if hr.ReleaseName == "retained-rel" {
				if hr.Coverage.Status != "complete" || len(hr.Coverage.IncompleteReasons) != 0 {
					t.Errorf("retained release coverage = %+v, want complete", hr.Coverage)
				}
				continue
			}
			want := []string{string(readreason.ResponseTruncated)}
			if hr.ReleaseName == "huge-rel" {
				want = []string{"release_budget_exceeded", string(readreason.ResponseTruncated)}
			}
			if hr.Coverage.Status != "partial" || !slices.Equal(hr.Coverage.IncompleteReasons, want) {
				t.Errorf("%s coverage = %+v, want partial with %v", hr.ReleaseName, hr.Coverage, want)
			}
		}
		for _, m := range capped.Members {
			if m.Ref.Name == "z-sib-failing" {
				t.Fatal("byte cap retained the failing member")
			}
		}
		if !slices.ContainsFunc(capped.Members, func(m health.RollupMember) bool {
			return m.Ref.Name == "a-sib-healthy" && m.Level == health.FleetHealthy
		}) || !slices.Equal(capped.TruncatedDirectClaims, []string{"direct-group"}) {
			t.Fatalf("expected a retained healthy sibling and a partial direct claim, truncated direct claims: %v", capped.TruncatedDirectClaims)
		}
	})
}

func TestWorkloadHealthSveltosOwnerOnlyStampBindsWithoutClusterStampAndRejectsContradiction(t *testing.T) {
	depOwnerOnly := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "app", Name: "owner-only", UID: "u-oo",
			Annotations: map[string]string{
				"projectsveltos.io/owner-kind": "ClusterProfile",
				"projectsveltos.io/owner-name": "prof-a",
			},
		},
		Spec:   appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
		Status: appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
	}
	depWrongCluster := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "app", Name: "wrong-cluster", UID: "u-wc",
			Annotations: map[string]string{
				"projectsveltos.io/owner-kind": "ClusterProfile",
				"projectsveltos.io/owner-name": "prof-a",
				"projectsveltos.io/cluster":    "sveltos/other/cluster",
			},
		},
		Spec:   appsv1.DeploymentSpec{Replicas: int32Ptr(1)},
		Status: appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
	}

	useTestResourceCache(t, fake.NewClientset(append(testNamespaces("app"), depOwnerOnly, depWrongCluster)...))
	setupWorkloadHealthDynamicCRDs(t, true)

	srv := New(Config{ListenAddress: "127.0.0.1", AuthConfig: auth.Config{Mode: "none"}})
	t.Cleanup(srv.Stop)

	reqBody := workloadHealthRequest{
		Items: []workloadHealthItemReq{
			{
				ClaimID:       "owner-only-bound",
				Ref:           health.RollupMemberRef{Ref: resourceid.NewRef("apps", "Deployment", "app", "owner-only")},
				ExpectedOwner: &sveltosWorkloadExpectedOwner{Kind: "ClusterProfile", Name: "prof-a", RegisteredCluster: "sveltos/fleet/prod"},
				OwnerBinding:  "bound",
			},
			{
				ClaimID:       "owner-only-unverified",
				Ref:           health.RollupMemberRef{Ref: resourceid.NewRef("apps", "Deployment", "app", "owner-only")},
				ExpectedOwner: &sveltosWorkloadExpectedOwner{Kind: "ClusterProfile", Name: "prof-a", RegisteredCluster: "sveltos/fleet/prod"},
				OwnerBinding:  "unverified",
			},
			{
				ClaimID:       "contradictory-cluster",
				Ref:           health.RollupMemberRef{Ref: resourceid.NewRef("apps", "Deployment", "app", "wrong-cluster")},
				ExpectedOwner: &sveltosWorkloadExpectedOwner{Kind: "ClusterProfile", Name: "prof-a", RegisteredCluster: "sveltos/fleet/prod"},
				OwnerBinding:  "bound",
			},
		},
	}

	w := servePostJSON(srv.Handler(), "/api/workloads/health", reqBody, "", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	var got workloadHealthResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	byClaim := map[string]health.RollupMemberClaim{}
	for _, m := range got.Members {
		for _, c := range m.Claims {
			byClaim[c.ClaimID] = c
		}
	}
	if c := byClaim["owner-only-bound"]; c.Attribution != health.ClaimBound || c.ClusterStamped || c.StampKey != "ClusterProfile/prof-a" {
		t.Fatalf("owner-only-bound = %+v, want bound + clusterStamped=false + StampKey=ClusterProfile/prof-a", c)
	}
	if c := byClaim["owner-only-unverified"]; c.Attribution != health.ClaimUnverified {
		t.Fatalf("owner-only-unverified = %+v, want unverified", c)
	}
	if c := byClaim["contradictory-cluster"]; c.Attribution != health.ClaimContradictory {
		t.Fatalf("contradictory-cluster = %+v, want contradictory", c)
	}
}
