package server

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/images"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/imagesource"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

func newWorkloadSourceTestRegistry(t *testing.T, middleware func(http.Handler) http.Handler) string {
	t.Helper()
	var h http.Handler = registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	if middleware != nil {
		h = middleware(h)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	prev := images.SetTestRegistryTransport(srv.Client().Transport)
	t.Cleanup(func() { images.SetTestRegistryTransport(prev) })
	return strings.TrimPrefix(srv.URL, "http://")
}

func pushTestOCIImage(t *testing.T, host, repo, tag string, labels map[string]string) string {
	t.Helper()
	img, err := random.Image(64, 1)
	if err != nil {
		t.Fatalf("random.Image: %v", err)
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatalf("ConfigFile: %v", err)
	}
	cfg = cfg.DeepCopy()
	cfg.OS = "linux"
	cfg.Architecture = "amd64"
	cfg.Created = v1.Time{Time: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	cfg.Config.Labels = labels
	img, err = mutate.ConfigFile(img, cfg)
	if err != nil {
		t.Fatalf("mutate.ConfigFile: %v", err)
	}
	img = mutate.MediaType(img, types.OCIManifestSchema1)

	ref, err := name.ParseReference(host+"/"+repo+":"+tag, name.Insecure)
	if err != nil {
		t.Fatalf("ParseReference: %v", err)
	}
	if err := remote.Write(ref, img); err != nil {
		t.Fatalf("remote.Write: %v", err)
	}
	d, err := img.Digest()
	if err != nil {
		t.Fatalf("Digest: %v", err)
	}
	return host + "/" + repo + "@" + d.String()
}

func makeDockerConfigSecret(ns, name, host, user, pass string) *corev1.Secret {
	authVal := base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
	cfg, _ := json.Marshal(map[string]any{
		"auths": map[string]any{
			host: map[string]any{"auth": authVal},
		},
	})
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       ns,
			Name:            name,
			UID:             k8stypes.UID("secret-uid-" + ns + "-" + name),
			ResourceVersion: "1",
		},
		Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: cfg},
	}
}

func workloadSourceAPIResources() []k8s.APIResource {
	verbs := []string{"create", "delete", "get", "list", "patch", "update", "watch"}
	return []k8s.APIResource{
		{Group: "", Version: "v1", Name: "pods", Kind: "Pod", Namespaced: true, Verbs: verbs},
		{Group: "", Version: "v1", Name: "secrets", Kind: "Secret", Namespaced: true, Verbs: verbs},
		{Group: "", Version: "v1", Name: "nodes", Kind: "Node", Namespaced: false, Verbs: verbs},
		{Group: "", Version: "v1", Name: "namespaces", Kind: "Namespace", Namespaced: false, Verbs: verbs},
		{Group: "apps", Version: "v1", Name: "deployments", Kind: "Deployment", Namespaced: true, Verbs: verbs},
		{Group: "apps", Version: "v1", Name: "replicasets", Kind: "ReplicaSet", Namespaced: true, Verbs: verbs},
		{Group: "argoproj.io", Version: "v1alpha1", Name: "applications", Kind: "Application", Namespaced: true, IsCRD: true, Verbs: verbs},
		{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Name: "kustomizations", Kind: "Kustomization", Namespaced: true, IsCRD: true, Verbs: verbs},
		{Group: "helm.toolkit.fluxcd.io", Version: "v2", Name: "helmreleases", Kind: "HelmRelease", Namespaced: true, IsCRD: true, Verbs: verbs},
		{Group: "source.toolkit.fluxcd.io", Version: "v1", Name: "gitrepositories", Kind: "GitRepository", Namespaced: true, IsCRD: true, Verbs: verbs},
		{Group: "source.toolkit.fluxcd.io", Version: "v1", Name: "helmrepositories", Kind: "HelmRepository", Namespaced: true, IsCRD: true, Verbs: verbs},
	}
}

var (
	argoAppGVR        = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	fluxKustGVR       = schema.GroupVersionResource{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"}
	fluxHelmRelGVR    = schema.GroupVersionResource{Group: "helm.toolkit.fluxcd.io", Version: "v2", Resource: "helmreleases"}
	fluxGitRepoGVR    = schema.GroupVersionResource{Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "gitrepositories"}
	fluxHelmRepoGVR   = schema.GroupVersionResource{Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "helmrepositories"}
	workloadSourceLKs = map[schema.GroupVersionResource]string{
		argoAppGVR:      "ApplicationList",
		fluxKustGVR:     "KustomizationList",
		fluxHelmRelGVR:  "HelmReleaseList",
		fluxGitRepoGVR:  "GitRepositoryList",
		fluxHelmRepoGVR: "HelmRepositoryList",
	}
)

// initWorkloadSourceCaches initializes the typed and dynamic test caches with
// discovery covering GitOps CRDs, warms the requested dynamic GVRs so reads
// are purely cache-backed, and installs a reactor that fails the test on any
// live dynamic API call made afterward.
func initWorkloadSourceCaches(t *testing.T, typedObjs []runtime.Object, dynObjs []runtime.Object, warmGVRs ...schema.GroupVersionResource) {
	t.Helper()
	dynClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), workloadSourceLKs, dynObjs...)
	if err := k8s.InitTestDynamicResourceCache(dynClient, workloadSourceAPIResources()); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	useTestResourceCache(t, fake.NewClientset(typedObjs...))

	dynCache := k8s.GetDynamicResourceCache()
	toWarm := append([]schema.GroupVersionResource{argoAppGVR, fluxKustGVR, fluxHelmRelGVR}, warmGVRs...)
	seen := map[schema.GroupVersionResource]bool{}
	for _, gvr := range toWarm {
		if seen[gvr] {
			continue
		}
		seen[gvr] = true
		if _, err := dynCache.List(gvr, ""); err != nil {
			t.Fatalf("warm dynamic cache %s: %v", gvr.Resource, err)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for gvr := range seen {
		for !dynCache.IsNamespaceSynced(gvr, "") {
			if time.Now().After(deadline) {
				t.Fatalf("dynamic cache %s never synced", gvr.Resource)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	var liveCalls atomic.Int32
	dynClient.PrependReactor("*", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		liveCalls.Add(1)
		t.Errorf("unexpected live dynamic API call during /source read: %s %s", action.GetVerb(), action.GetResource().Resource)
		return false, nil, nil
	})
}

func makeTestDeploymentAndPod(ns, name, image, imageID, nodeName string, pullSecrets ...string) (*appsv1.Deployment, *corev1.Pod) {
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      name,
			UID:       k8stypes.UID("dep-uid-" + ns + "-" + name),
		},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
		},
	}
	var refs []corev1.LocalObjectReference
	for _, s := range pullSecrets {
		refs = append(refs, corev1.LocalObjectReference{Name: s})
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      name + "-abcde",
			UID:       k8stypes.UID("pod-uid-" + ns + "-" + name),
			Labels:    map[string]string{"app": name},
		},
		Spec: corev1.PodSpec{
			NodeName:         nodeName,
			ImagePullSecrets: refs,
			Containers:       []corev1.Container{{Name: "app", Image: image}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:    "app",
				Image:   image,
				ImageID: imageID,
				State:   corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
			}},
		},
	}
	return dep, pod
}

func newUnauthWorkloadSourceRouter(s *Server) chi.Router {
	r := chi.NewRouter()
	s.setupAppRoutes(r)
	return r
}

func TestWorkloadSource_AuthOffHappyPathAndArgoSingleSource(t *testing.T) {
	host := newWorkloadSourceTestRegistry(t, nil)
	digestRef := pushTestOCIImage(t, host, "acme/api", "v1.2.3", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/api.git",
		"org.opencontainers.image.revision": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})

	dep, pod := makeTestDeploymentAndPod("prod", "api", host+"/acme/api:v1.2.3", digestRef, "node-1")
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		Status:     corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{OperatingSystem: "linux", Architecture: "amd64"}},
	}
	argoApp := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "Application",
			"metadata":   map[string]any{"namespace": "argocd", "name": "api-prod", "uid": "argo-uid-1"},
			"spec": map[string]any{
				"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"},
				"source":      map[string]any{"repoURL": "https://github.com/acme/mutated-spec", "path": "wrong"},
			},
			"status": map[string]any{
				"reconciledAt": "2026-11-28T10:05:00Z",
				"sync": map[string]any{
					"status":   "Synced",
					"revision": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
					"comparedTo": map[string]any{
						"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"},
						"source": map[string]any{
							"repoURL":        "https://github.com/acme/gitops.git",
							"path":           "apps/api/prod",
							"targetRevision": "main",
						},
					},
				},
				"operationState": map[string]any{
					"phase":      "Succeeded",
					"finishedAt": "2026-11-28T10:00:00Z",
					"syncResult": map[string]any{"revision": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
				},
				"resources": []any{
					map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "api"},
				},
			},
		},
	}

	initWorkloadSourceCaches(t,
		append(testNamespaces("prod", "argocd"), dep, pod, node),
		[]runtime.Object{argoApp},
		argoAppGVR,
	)

	s := &Server{listenAddress: "127.0.0.1"}
	router := newUnauthWorkloadSourceRouter(s)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/api/source", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("Cache-Control = %q, want private, no-store", cc)
	}

	var got WorkloadSourceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v (body=%s)", err, rec.Body.String())
	}
	if got.Workload != resourceid.NewRef("apps", "Deployment", "prod", "api") {
		t.Fatalf("workload = %+v", got.Workload)
	}
	if _, err := time.Parse(time.RFC3339, got.ObservedAt); err != nil {
		t.Fatalf("observedAt = %q: %v", got.ObservedAt, err)
	}
	if len(got.Images) != 1 {
		t.Fatalf("images len = %d, want 1", len(got.Images))
	}
	img := got.Images[0]
	if img.Container != "app" || img.Pods != 1 || img.Platform != "linux/amd64" || img.PlatformAssumed {
		t.Fatalf("image row = %+v", img)
	}
	if img.Source.Repository == nil || img.Source.Repository.Value != "https://github.com/acme/api" || img.Source.Repository.Origin != imagesource.OriginOCILabel {
		t.Fatalf("repository = %+v", img.Source.Repository)
	}
	if img.Source.Revision == nil || img.Source.Revision.Value != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" || img.Source.Revision.Origin != imagesource.OriginOCILabel {
		t.Fatalf("revision = %+v", img.Source.Revision)
	}
	if got.DeploymentUnknown != nil || got.Deployment == nil {
		t.Fatalf("deployment = (%+v, %+v), want Argo deployment", got.Deployment, got.DeploymentUnknown)
	}
	if got.Deployment.Scope != gitops.DeploymentScopeManager || got.Deployment.Tool != gitops.DeploymentToolArgoCD ||
		got.Deployment.Manager != resourceid.NewRef("argoproj.io", "Application", "argocd", "api-prod") ||
		got.Deployment.SyncedAt != "2026-11-28T10:00:00Z" ||
		len(got.Deployment.Sources) != 1 ||
		got.Deployment.Sources[0].RepoURL != "https://github.com/acme/gitops.git" ||
		got.Deployment.Sources[0].Path != "apps/api/prod" ||
		got.Deployment.Sources[0].Revision != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" ||
		got.Deployment.Sources[0].TargetRevision != "main" {
		t.Fatalf("unexpected deployment = %+v", got.Deployment)
	}
	t.Logf("example WorkloadSourceResponse JSON:\n%s", rec.Body.String())
}

func TestWorkloadSource_AuthAndPullSecretAuthorization(t *testing.T) {
	const wantUser, wantPass = "ci", "s3cret"
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(wantUser+":"+wantPass))

	var enforceAuth atomic.Bool
	host := newWorkloadSourceTestRegistry(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if enforceAuth.Load() && r.Header.Get("Authorization") != wantAuth {
				w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	digestRef := pushTestOCIImage(t, host, "acme/private-api", "v2", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/private-api",
		"org.opencontainers.image.revision": "cccccccccccccccccccccccccccccccccccccccc",
	})
	enforceAuth.Store(true)

	dep, pod := makeTestDeploymentAndPod("team", "api", host+"/acme/private-api:v2", "docker-pullable://"+digestRef, "node-1", "regcred")
	secret := makeDockerConfigSecret("team", "regcred", host, wantUser, wantPass)
	initWorkloadSourceCaches(t,
		append(testNamespaces("team"), dep, pod, secret),
		nil,
	)

	env := newAuthTestServer(t)

	// 1. Signed-in user without `get pods` -> 403.
	noGetPod := &auth.UserPermissions{AllowedNamespaces: []string{"team"}}
	noGetPod.SetCanI("get", "apps", "deployments", "team", true)
	noGetPod.SetCanI("list", "", "pods", "team", true)
	noGetPod.SetCanI("get", "", "pods", "team", false)
	env.srv.seedUserPerms("no-get-pod", nil, noGetPod)

	resp := env.authGet(t, "/api/workloads/deployments/team/api/source", "no-get-pod", "")
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("without get pods: status = %d, body = %s", resp.StatusCode, body)
	}

	// 2. Signed-in user with pods read, no exec, no `get` on pull secret -> registry_auth_required.
	alice := &auth.UserPermissions{AllowedNamespaces: []string{"team"}}
	alice.SetCanI("get", "apps", "deployments", "team", true)
	alice.SetCanI("list", "", "pods", "team", true)
	alice.SetCanI("get", "", "pods", "team", true)
	alice.SetCanI("create", "", "pods/exec", "team", false)
	alice.SetCanI("get", "", "secrets/regcred", "team", false)
	alice.SetCanI("list", "", "nodes", "", false)
	env.srv.seedUserPerms("alice", nil, alice)

	resp = env.authGet(t, "/api/workloads/deployments/team/api/source", "alice", "")
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("alice without secret: status = %d, body = %s", resp.StatusCode, body)
	}
	var gotDenied WorkloadSourceResponse
	if err := json.Unmarshal([]byte(body), &gotDenied); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(gotDenied.Images) != 1 || gotDenied.Images[0].Unknown == nil || gotDenied.Images[0].Unknown.Reason != images.SourceUnknownAuthRequired {
		t.Fatalf("alice without secret images = %+v, want registry_auth_required", gotDenied.Images)
	}
	if !gotDenied.Images[0].PlatformAssumed {
		t.Fatalf("without list nodes, expected platformAssumed=true, got %+v", gotDenied.Images[0])
	}

	// 3. Same user with `get` on the pull secret -> image is read.
	alice.SetCanI("get", "", "secrets/regcred", "team", true)
	resp = env.authGet(t, "/api/workloads/deployments/team/api/source", "alice", "")
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("alice with secret: status = %d, body = %s", resp.StatusCode, body)
	}
	var gotAllowed WorkloadSourceResponse
	if err := json.Unmarshal([]byte(body), &gotAllowed); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(gotAllowed.Images) != 1 || gotAllowed.Images[0].Unknown != nil ||
		gotAllowed.Images[0].Source.Revision == nil ||
		gotAllowed.Images[0].Source.Revision.Value != "cccccccccccccccccccccccccccccccccccccccc" {
		t.Fatalf("alice with secret images = %+v, want read revision", gotAllowed.Images)
	}
}

func TestWorkloadSource_DeploymentBlocks(t *testing.T) {
	t.Run("Argo multi-source positional pairing", func(t *testing.T) {
		dep, _ := makeTestDeploymentAndPod("prod", "payments", "unused:v1", "", "")
		argoApp := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1",
				"kind":       "Application",
				"metadata":   map[string]any{"namespace": "argocd", "name": "payments", "uid": "argo-multi-uid"},
				"spec": map[string]any{
					"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"},
				},
				"status": map[string]any{
					"reconciledAt": "2026-11-28T11:00:00Z",
					"sync": map[string]any{
						"revisions": []any{"1.4.0", "dddddddddddddddddddddddddddddddddddddddd"},
						"comparedTo": map[string]any{
							"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"},
							"sources": []any{
								map[string]any{"repoURL": "https://charts.example.com", "chart": "payments", "targetRevision": "1.4.x"},
								map[string]any{"repoURL": "https://github.com/acme/values.git", "path": "prod", "targetRevision": "main"},
							},
						},
					},
					"history": []any{
						map[string]any{
							"id":         int64(2),
							"revisions":  []any{"1.4.0", "dddddddddddddddddddddddddddddddddddddddd"},
							"deployedAt": "2026-11-28T10:45:00Z",
						},
					},
					"resources": []any{
						map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "payments"},
					},
				},
			},
		}
		initWorkloadSourceCaches(t, append(testNamespaces("prod", "argocd"), dep), []runtime.Object{argoApp}, argoAppGVR)

		router := newUnauthWorkloadSourceRouter(&Server{listenAddress: "127.0.0.1"})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/payments/source", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
		}
		var got WorkloadSourceResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		// No Pods -> images must be empty JSON array, not null.
		if got.Images == nil || len(got.Images) != 0 {
			t.Fatalf("images = %#v, want empty non-nil slice", got.Images)
		}
		if !strings.Contains(rec.Body.String(), `"images":[]`) {
			t.Fatalf("expected JSON images:[], body=%s", rec.Body.String())
		}
		if got.Deployment == nil || len(got.Deployment.Sources) != 2 {
			t.Fatalf("deployment = %+v, want 2 sources", got.Deployment)
		}
		if got.Deployment.Sources[0].Chart != "payments" || got.Deployment.Sources[0].Revision != "1.4.0" ||
			got.Deployment.Sources[1].Path != "prod" || got.Deployment.Sources[1].Revision != "dddddddddddddddddddddddddddddddddddddddd" ||
			got.Deployment.SyncedAt != "2026-11-28T10:45:00Z" {
			t.Fatalf("unexpected multi-source deployment = %+v", got.Deployment)
		}
	})

	t.Run("Flux Kustomization with GitRepository", func(t *testing.T) {
		dep, _ := makeTestDeploymentAndPod("prod", "web", "unused:v1", "", "")
		ks := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
				"kind":       "Kustomization",
				"metadata":   map[string]any{"namespace": "flux-system", "name": "apps", "uid": "ks-uid-1"},
				"spec": map[string]any{
					"path":      "./prod/web",
					"sourceRef": map[string]any{"kind": "GitRepository", "name": "platform"},
				},
				"status": map[string]any{
					"lastAppliedRevision": "main@sha1:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
					"inventory": map[string]any{
						"entries": []any{
							map[string]any{"id": "prod_web_apps_Deployment", "v": "v1"},
						},
					},
					"history": []any{
						map[string]any{
							"lastReconciled":       "2026-11-28T12:00:00Z",
							"lastReconciledStatus": "ReconciliationSucceeded",
							"metadata":             map[string]any{"revision": "main@sha1:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"},
						},
					},
				},
			},
		}
		gitRepo := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "source.toolkit.fluxcd.io/v1",
				"kind":       "GitRepository",
				"metadata":   map[string]any{"namespace": "flux-system", "name": "platform", "uid": "gr-uid-1"},
				"spec": map[string]any{
					"url": "https://user:pass@github.com/acme/platform.git?token=secret",
					"ref": map[string]any{"branch": "main"},
				},
			},
		}
		initWorkloadSourceCaches(t, append(testNamespaces("prod", "flux-system"), dep), []runtime.Object{ks, gitRepo}, fluxKustGVR, fluxGitRepoGVR)

		router := newUnauthWorkloadSourceRouter(&Server{listenAddress: "127.0.0.1"})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/web/source", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
		}
		var got WorkloadSourceResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Deployment == nil || got.Deployment.Tool != gitops.DeploymentToolFlux || len(got.Deployment.Sources) != 1 {
			t.Fatalf("deployment = %+v", got.Deployment)
		}
		src := got.Deployment.Sources[0]
		if src.RepoURL != "https://github.com/acme/platform.git" || src.Path != "./prod/web" ||
			src.Ref != "main" || src.Revision != "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee" ||
			got.Deployment.SyncedAt != "2026-11-28T12:00:00Z" {
			t.Fatalf("unexpected Flux Kustomization source = %+v (syncedAt=%q)", src, got.Deployment.SyncedAt)
		}
	})

	t.Run("Flux HelmRelease", func(t *testing.T) {
		dep, _ := makeTestDeploymentAndPod("prod", "billing", "unused:v1", "", "")
		hr := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "helm.toolkit.fluxcd.io/v2",
				"kind":       "HelmRelease",
				"metadata":   map[string]any{"namespace": "prod", "name": "billing", "uid": "hr-uid-1"},
				"spec": map[string]any{
					"chart": map[string]any{
						"spec": map[string]any{
							"chart":   "billing",
							"version": "2.x",
							"sourceRef": map[string]any{
								"kind":      "HelmRepository",
								"name":      "charts",
								"namespace": "flux-system",
							},
						},
					},
				},
				"status": map[string]any{
					"inventory": map[string]any{
						"entries": []any{
							map[string]any{"id": "prod_billing_apps_Deployment", "v": "v1"},
						},
					},
					"history": []any{
						map[string]any{
							"version":      int64(2),
							"chartName":    "billing",
							"chartVersion": "2.3.1",
							"status":       "deployed",
							"lastDeployed": "2026-11-28T09:30:00Z",
						},
					},
				},
			},
		}
		helmRepo := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "source.toolkit.fluxcd.io/v1",
				"kind":       "HelmRepository",
				"metadata":   map[string]any{"namespace": "flux-system", "name": "charts", "uid": "hrepo-uid-1"},
				"spec":       map[string]any{"url": "https://charts.example.com/internal"},
			},
		}
		initWorkloadSourceCaches(t, append(testNamespaces("prod", "flux-system"), dep), []runtime.Object{hr, helmRepo}, fluxHelmRelGVR, fluxHelmRepoGVR)

		router := newUnauthWorkloadSourceRouter(&Server{listenAddress: "127.0.0.1"})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/billing/source", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
		}
		var got WorkloadSourceResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Deployment == nil || got.Deployment.Tool != gitops.DeploymentToolFlux || len(got.Deployment.Sources) != 1 {
			t.Fatalf("deployment = %+v", got.Deployment)
		}
		src := got.Deployment.Sources[0]
		if src.Chart != "billing" || src.Revision != "2.3.1" || src.RepoURL != "https://charts.example.com/internal" ||
			got.Deployment.SyncedAt != "2026-11-28T09:30:00Z" {
			t.Fatalf("unexpected HelmRelease deployment = %+v", got.Deployment)
		}
	})

	t.Run("Ambiguous manager", func(t *testing.T) {
		dep, _ := makeTestDeploymentAndPod("prod", "shared-api", "unused:v1", "", "")
		appA := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1",
				"kind":       "Application",
				"metadata":   map[string]any{"namespace": "argocd", "name": "app-a", "uid": "argo-a"},
				"spec":       map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"}},
				"status": map[string]any{
					"reconciledAt": "2026-11-28T10:00:00Z",
					"sync":         map[string]any{"comparedTo": map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"}}},
					"resources":    []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "shared-api"}},
				},
			},
		}
		appB := appA.DeepCopy()
		appB.SetName("app-b")
		appB.SetUID("argo-b")
		initWorkloadSourceCaches(t, append(testNamespaces("prod", "argocd"), dep), []runtime.Object{appA, appB}, argoAppGVR)

		router := newUnauthWorkloadSourceRouter(&Server{listenAddress: "127.0.0.1"})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/shared-api/source", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
		}
		var got WorkloadSourceResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Deployment != nil || got.DeploymentUnknown == nil || got.DeploymentUnknown.Reason != gitops.DeploymentUnknownManagerAmbiguous {
			t.Fatalf("got (%+v, %+v), want manager_ambiguous", got.Deployment, got.DeploymentUnknown)
		}
	})

	t.Run("Manager in unreadable namespace", func(t *testing.T) {
		dep, _ := makeTestDeploymentAndPod("prod", "tracked-api", "unused:v1", "", "")
		dep.Annotations = map[string]string{
			"argocd.argoproj.io/tracking-id": "argocd_api-prod:apps/Deployment:prod/tracked-api",
		}
		argoApp := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1",
				"kind":       "Application",
				"metadata":   map[string]any{"namespace": "argocd", "name": "api-prod", "uid": "argo-hidden"},
				"spec":       map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"}},
				"status": map[string]any{
					"reconciledAt": "2026-11-28T10:00:00Z",
					"sync": map[string]any{
						"revision": "ffffffffffffffffffffffffffffffffffffffff",
						"comparedTo": map[string]any{
							"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"},
							"source":      map[string]any{"repoURL": "https://github.com/acme/secret-gitops"},
						},
					},
					"resources": []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "tracked-api"}},
				},
			},
		}
		initWorkloadSourceCaches(t, append(testNamespaces("prod", "argocd"), dep), []runtime.Object{argoApp}, argoAppGVR)

		env := newAuthTestServer(t)
		// User can read prod, but NOT argocd.
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"prod"}}
		perms.SetCanI("get", "apps", "deployments", "prod", true)
		perms.SetCanI("list", "", "pods", "prod", true)
		perms.SetCanI("get", "", "pods", "prod", true)
		perms.SetCanI("list", "", "nodes", "", false)
		env.srv.seedUserPerms("dev", nil, perms)

		resp := env.authGet(t, "/api/workloads/deployments/prod/tracked-api/source", "dev", "")
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d body = %s", resp.StatusCode, body)
		}
		var got WorkloadSourceResponse
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		if got.Deployment != nil || got.DeploymentUnknown == nil || got.DeploymentUnknown.Reason != gitops.DeploymentUnknownManagerUnreadable {
			t.Fatalf("got (%+v, %+v), want manager_unreadable", got.Deployment, got.DeploymentUnknown)
		}
		if strings.Contains(body, "secret-gitops") {
			t.Fatalf("response leaked unreadable manager repo URL: %s", body)
		}
	})

	t.Run("Flux cross-namespace source denied omits repoURL", func(t *testing.T) {
		dep, _ := makeTestDeploymentAndPod("prod", "cross-ns-web", "unused:v1", "", "")
		ks := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
				"kind":       "Kustomization",
				"metadata":   map[string]any{"namespace": "prod", "name": "apps", "uid": "ks-cross-uid"},
				"spec": map[string]any{
					"path":      "./prod/web",
					"sourceRef": map[string]any{"kind": "GitRepository", "name": "platform", "namespace": "flux-system"},
				},
				"status": map[string]any{
					"lastAppliedRevision": "main@sha1:9999999999999999999999999999999999999999",
					"inventory": map[string]any{
						"entries": []any{map[string]any{"id": "prod_cross-ns-web_apps_Deployment", "v": "v1"}},
					},
				},
			},
		}
		gitRepo := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "source.toolkit.fluxcd.io/v1",
				"kind":       "GitRepository",
				"metadata":   map[string]any{"namespace": "flux-system", "name": "platform", "uid": "gr-cross-uid"},
				"spec":       map[string]any{"url": "https://github.com/acme/private-fleet.git"},
			},
		}
		initWorkloadSourceCaches(t, append(testNamespaces("prod", "flux-system"), dep), []runtime.Object{ks, gitRepo}, fluxGitRepoGVR)

		env := newAuthTestServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"prod"}}
		perms.SetCanI("get", "apps", "deployments", "prod", true)
		perms.SetCanI("list", "", "pods", "prod", true)
		perms.SetCanI("get", "", "pods", "prod", true)
		perms.SetCanI("get", "kustomize.toolkit.fluxcd.io", "kustomizations", "prod", true)
		perms.SetCanI("list", "", "nodes", "", false)
		env.srv.seedUserPerms("prod-dev", nil, perms)

		resp := env.authGet(t, "/api/workloads/deployments/prod/cross-ns-web/source", "prod-dev", "")
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d body = %s", resp.StatusCode, body)
		}
		var got WorkloadSourceResponse
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		if got.Deployment == nil || len(got.Deployment.Sources) != 1 ||
			got.Deployment.Sources[0].RepoURL != "" ||
			got.Deployment.Sources[0].Revision != "9999999999999999999999999999999999999999" {
			t.Fatalf("cross-ns denied deployment = %+v, want empty RepoURL and kept Revision", got.Deployment)
		}
		if strings.Contains(body, "private-fleet") {
			t.Fatalf("response leaked unreadable cross-namespace GitRepository URL: %s", body)
		}
	})
}

func TestWorkloadSource_UnknownKindAndSharedWithoutAuth(t *testing.T) {
	dep, pod := makeTestDeploymentAndPod("default", "web", "example.com/web:v1", "", "", "regcred")
	secret := makeDockerConfigSecret("default", "regcred", "example.com", "u", "p")
	initWorkloadSourceCaches(t, append(testNamespaces("default"), dep, pod, secret), nil)

	// Shared without authentication: auth off on 0.0.0.0 listener.
	s := &Server{listenAddress: "0.0.0.0"}
	router := newUnauthWorkloadSourceRouter(s)

	// Unknown kind -> 400.
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/configmaps/default/web/source", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown kind status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}

	// Cross-site browser request on shared listener -> 403.
	crossSite := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/default/web/source", nil)
	crossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, crossSite)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site read on shared listener: status = %d, want 403", rec.Code)
	}

	// Verify registryAccess on shared unauthenticated listener grants NO ambient
	// Radar credentials (only Pod pull secrets held in Radar's cache).
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/default/web/source", nil)
	access := s.registryAccess(req, k8s.GetResourceCache(), pod)
	if access.RadarCredentials {
		t.Fatal("shared listener without auth must not grant ambient Radar credentials")
	}
	if len(access.PullSecrets) != 1 || access.PullSecrets[0].Name != "regcred" {
		t.Fatalf("shared listener pull secrets = %+v, want [regcred]", access.PullSecrets)
	}

	// Direct read succeeds on shared listener.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("direct read on shared listener: status = %d body = %s", rec.Code, rec.Body.String())
	}
	var got WorkloadSourceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.DeploymentUnknown == nil || got.DeploymentUnknown.Reason != gitops.DeploymentUnknownNoManager {
		t.Fatalf("deploymentUnknown = %+v, want no_manager", got.DeploymentUnknown)
	}
}
