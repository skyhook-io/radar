package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	appsv1 "k8s.io/api/apps/v1"
	authv1 "k8s.io/api/authorization/v1"
	batchv1 "k8s.io/api/batch/v1"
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
	"github.com/skyhook-io/radar/pkg/ownership"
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
		{Group: "batch", Version: "v1", Name: "jobs", Kind: "Job", Namespaced: true, Verbs: verbs},
		{Group: "batch", Version: "v1", Name: "cronjobs", Kind: "CronJob", Namespaced: true, Verbs: verbs},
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

func makeTestDeploymentAndPod(ns, name, image, imageID, nodeName string, pullSecrets ...string) (*appsv1.Deployment, *appsv1.ReplicaSet, *corev1.Pod) {
	isController := true
	depUID := k8stypes.UID("dep-uid-" + ns + "-" + name)
	rsUID := k8stypes.UID("rs-uid-" + ns + "-" + name)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      name,
			UID:       depUID,
		},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: image}}}},
		},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      name + "-rs",
			UID:       rsUID,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       name,
				UID:        depUID,
				Controller: &isController,
			}},
		},
		Spec: appsv1.ReplicaSetSpec{
			Template: dep.Spec.Template,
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
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "ReplicaSet",
				Name:       rs.Name,
				UID:        rsUID,
				Controller: &isController,
			}},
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
	return dep, rs, pod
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

	dep, rs, pod := makeTestDeploymentAndPod("prod", "api", host+"/acme/api:v1.2.3", digestRef, "node-1")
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
					"syncResult": map[string]any{
						"revision": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
						"source": map[string]any{
							"repoURL":        "https://github.com/acme/gitops.git",
							"path":           "apps/api/prod",
							"targetRevision": "main",
						},
					},
				},
				"resources": []any{
					map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "api"},
				},
			},
		},
	}

	initWorkloadSourceCaches(t,
		append(testNamespaces("prod", "argocd"), dep, rs, pod, node),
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
	if !reflect.DeepEqual(got.TemplateContainers, []string{"app"}) {
		t.Fatalf("templateContainers = %v, want [app]", got.TemplateContainers)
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

	dep, rs, pod := makeTestDeploymentAndPod("team", "api", host+"/acme/private-api:v2", "docker-pullable://"+digestRef, "node-1", "regcred")
	secret := makeDockerConfigSecret("team", "regcred", host, wantUser, wantPass)
	initWorkloadSourceCaches(t,
		append(testNamespaces("team"), dep, rs, pod, secret),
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

	// 2. Signed-in user with pods read, no exec, no `get` on the pull secret ->
	// the image is still read: this metadata-only read lets any Pod reader use
	// the Pod's pull Secrets.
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
	var gotNoSecret WorkloadSourceResponse
	if err := json.Unmarshal([]byte(body), &gotNoSecret); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(gotNoSecret.Images) != 1 || gotNoSecret.Images[0].Unknown != nil ||
		gotNoSecret.Images[0].Source.Revision == nil ||
		gotNoSecret.Images[0].Source.Revision.Value != "cccccccccccccccccccccccccccccccccccccccc" {
		t.Fatalf("alice without secret images = %+v, want read revision", gotNoSecret.Images)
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
	// 4. A different Pod reader (bob) without `get` on the pull secret or
	// `create pods/exec` gets the same answer.
	bob := &auth.UserPermissions{AllowedNamespaces: []string{"team"}}
	bob.SetCanI("get", "apps", "deployments", "team", true)
	bob.SetCanI("list", "", "pods", "team", true)
	bob.SetCanI("get", "", "pods", "team", true)
	bob.SetCanI("create", "", "pods/exec", "team", false)
	bob.SetCanI("get", "", "secrets/regcred", "team", false)
	bob.SetCanI("list", "", "nodes", "", false)
	env.srv.seedUserPerms("bob", nil, bob)

	resp = env.authGet(t, "/api/workloads/deployments/team/api/source", "bob", "")
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bob after alice cached private read: status = %d, body = %s", resp.StatusCode, body)
	}
	var gotBob WorkloadSourceResponse
	if err := json.Unmarshal([]byte(body), &gotBob); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(gotBob.Images) != 1 || gotBob.Images[0].Unknown != nil ||
		gotBob.Images[0].Source.Revision == nil ||
		gotBob.Images[0].Source.Revision.Value != "cccccccccccccccccccccccccccccccccccccccc" {
		t.Fatalf("bob images = %+v, want read revision", gotBob.Images)
	}
}

type staticTestKeychain struct {
	auth authn.Authenticator
}

func (k staticTestKeychain) Resolve(authn.Resource) (authn.Authenticator, error) {
	return k.auth, nil
}

func TestWorkloadSource_PodReadersUseRadarCredentials(t *testing.T) {
	const wantUser, wantPass = "radar-ambient", "amb-s3cr3t"
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(wantUser+":"+wantPass))

	var enforceAuth atomic.Bool
	host := newWorkloadSourceTestRegistry(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if enforceAuth.Load() && r.Header.Get("Authorization") != wantAuth {
				w.Header().Set("WWW-Authenticate", `Basic realm="ambient"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	digestRef := pushTestOCIImage(t, host, "acme/ambient-api", "v1", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/ambient-api",
		"org.opencontainers.image.revision": "abababababababababababababababababababab",
	})
	enforceAuth.Store(true)

	prevKC := images.SetTestSourceRadarKeychain(staticTestKeychain{
		auth: &authn.Basic{Username: wantUser, Password: wantPass},
	})
	t.Cleanup(func() { images.SetTestSourceRadarKeychain(prevKC) })

	// Pod has NO imagePullSecrets; only ambient "radar" credentials can pull it.
	dep, rs, pod := makeTestDeploymentAndPod("team", "ambient", host+"/acme/ambient-api:v1", "docker-pullable://"+digestRef, "node-1")
	initWorkloadSourceCaches(t, append(testNamespaces("team"), dep, rs, pod), nil)

	env := newAuthTestServer(t)

	// 1. Exec holder has `create pods/exec` -> succeeds via ambient "radar" credential and caches it.
	execUser := &auth.UserPermissions{AllowedNamespaces: []string{"team"}}
	execUser.SetCanI("get", "apps", "deployments", "team", true)
	execUser.SetCanI("list", "", "pods", "team", true)
	execUser.SetCanI("get", "", "pods", "team", true)
	execUser.SetCanI("create", "", "pods/exec", "team", true)
	execUser.SetCanI("list", "", "nodes", "", false)
	env.srv.seedUserPerms("exec-holder", nil, execUser)

	resp := env.authGet(t, "/api/workloads/deployments/team/ambient/source", "exec-holder", "")
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("exec-holder: status = %d, body = %s", resp.StatusCode, body)
	}
	var gotExec WorkloadSourceResponse
	if err := json.Unmarshal([]byte(body), &gotExec); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(gotExec.Images) != 1 || gotExec.Images[0].Unknown != nil ||
		gotExec.Images[0].Source.Revision == nil ||
		gotExec.Images[0].Source.Revision.Value != "abababababababababababababababababababab" {
		t.Fatalf("exec-holder images = %+v, want ambient credential read", gotExec.Images)
	}

	// 2. A viewer without `create pods/exec` also gets the read through Radar's
	// own credentials: this read returns metadata only.
	viewer := &auth.UserPermissions{AllowedNamespaces: []string{"team"}}
	viewer.SetCanI("get", "apps", "deployments", "team", true)
	viewer.SetCanI("list", "", "pods", "team", true)
	viewer.SetCanI("get", "", "pods", "team", true)
	viewer.SetCanI("create", "", "pods/exec", "team", false)
	viewer.SetCanI("list", "", "nodes", "", false)
	env.srv.seedUserPerms("viewer", nil, viewer)

	resp = env.authGet(t, "/api/workloads/deployments/team/ambient/source", "viewer", "")
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("viewer: status = %d, body = %s", resp.StatusCode, body)
	}
	var gotViewer WorkloadSourceResponse
	if err := json.Unmarshal([]byte(body), &gotViewer); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(gotViewer.Images) != 1 || gotViewer.Images[0].Unknown != nil ||
		gotViewer.Images[0].Source.Revision == nil ||
		gotViewer.Images[0].Source.Revision.Value != "abababababababababababababababababababab" {
		t.Fatalf("viewer images = %+v, want ambient credential read", gotViewer.Images)
	}

	// 3. A signed-in user without `get pods` is refused before any registry read.
	noPod := &auth.UserPermissions{AllowedNamespaces: []string{"team"}}
	noPod.SetCanI("get", "apps", "deployments", "team", true)
	noPod.SetCanI("list", "", "pods", "team", true)
	noPod.SetCanI("get", "", "pods", "team", false)
	env.srv.seedUserPerms("no-pod", nil, noPod)
	resp = env.authGet(t, "/api/workloads/deployments/team/ambient/source", "no-pod", "")
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("no-pod: status = %d, want 403, body = %s", resp.StatusCode, body)
	}
}

func TestWorkloadSource_DeploymentBlocks(t *testing.T) {
	t.Run("Argo multi-source positional pairing", func(t *testing.T) {
		dep, rs, _ := makeTestDeploymentAndPod("prod", "payments", "unused:v1", "", "")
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
							"sources": []any{
								map[string]any{"repoURL": "https://charts.example.com", "chart": "payments", "targetRevision": "1.4.x"},
								map[string]any{"repoURL": "https://github.com/acme/values.git", "path": "prod", "targetRevision": "main"},
							},
						},
					},
					"resources": []any{
						map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "payments"},
					},
				},
			},
		}
		initWorkloadSourceCaches(t, append(testNamespaces("prod", "argocd"), dep, rs), []runtime.Object{argoApp}, argoAppGVR)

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
		dep, rs, _ := makeTestDeploymentAndPod("prod", "web", "unused:v1", "", "")
		ks := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
				"kind":       "Kustomization",
				"metadata":   map[string]any{"namespace": "flux-system", "name": "apps", "uid": "ks-uid-1", "generation": int64(1)},
				"spec": map[string]any{
					"path":      "./prod/web",
					"sourceRef": map[string]any{"kind": "GitRepository", "name": "platform"},
				},
				"status": map[string]any{
					"observedGeneration":    int64(1),
					"lastAppliedRevision":   "main@sha1:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
					"lastAttemptedRevision": "main@sha1:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
					"conditions": []any{
						map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)},
					},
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
				"metadata":   map[string]any{"namespace": "flux-system", "name": "platform", "uid": "gr-uid-1", "generation": int64(1)},
				"spec": map[string]any{
					"url": "https://user:pass@github.com/acme/platform.git?token=secret",
					"ref": map[string]any{"branch": "main"},
				},
				"status": map[string]any{
					"observedGeneration": int64(1),
					"conditions": []any{
						map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)},
					},
					"artifact": map[string]any{
						"revision": "main@sha1:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
					},
				},
			},
		}
		initWorkloadSourceCaches(t, append(testNamespaces("prod", "flux-system"), dep, rs), []runtime.Object{ks, gitRepo}, fluxKustGVR, fluxGitRepoGVR)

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
			src.Ref != "" || src.AppliedRef != "main" || src.Revision != "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee" ||
			got.Deployment.SyncedAt != "2026-11-28T12:00:00Z" {
			t.Fatalf("unexpected Flux Kustomization source = %+v (syncedAt=%q)", src, got.Deployment.SyncedAt)
		}
	})

	t.Run("Flux HelmRelease", func(t *testing.T) {
		dep, rs, _ := makeTestDeploymentAndPod("prod", "billing", "unused:v1", "", "")
		hr := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "helm.toolkit.fluxcd.io/v2",
				"kind":       "HelmRelease",
				"metadata":   map[string]any{"namespace": "prod", "name": "billing", "uid": "hr-uid-1", "generation": int64(2)},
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
					"observedGeneration":    int64(2),
					"lastAppliedRevision":   "2.3.1",
					"lastAttemptedRevision": "2.3.1",
					"conditions": []any{
						map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(2)},
					},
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
				"metadata":   map[string]any{"namespace": "flux-system", "name": "charts", "uid": "hrepo-uid-1", "generation": int64(1)},
				"spec":       map[string]any{"url": "https://charts.example.com/internal"},
				"status": map[string]any{
					"observedGeneration": int64(1),
					"conditions": []any{
						map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)},
					},
				},
			},
		}
		initWorkloadSourceCaches(t, append(testNamespaces("prod", "flux-system"), dep, rs), []runtime.Object{hr, helmRepo}, fluxHelmRelGVR, fluxHelmRepoGVR)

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
		dep, rs, _ := makeTestDeploymentAndPod("prod", "shared-api", "unused:v1", "", "")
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
		initWorkloadSourceCaches(t, append(testNamespaces("prod", "argocd"), dep, rs), []runtime.Object{appA, appB}, argoAppGVR)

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
		dep, rs, _ := makeTestDeploymentAndPod("prod", "tracked-api", "unused:v1", "", "")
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
		initWorkloadSourceCaches(t, append(testNamespaces("prod", "argocd"), dep, rs), []runtime.Object{argoApp}, argoAppGVR)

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

	t.Run("Flux cross-namespace source denied omits repoURL and keeps path with sourceCurrent false", func(t *testing.T) {
		dep, rs, _ := makeTestDeploymentAndPod("prod", "cross-ns-web", "unused:v1", "", "")
		ks := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
				"kind":       "Kustomization",
				"metadata":   map[string]any{"namespace": "prod", "name": "apps", "uid": "ks-cross-uid", "generation": int64(2)},
				"spec": map[string]any{
					"path":      "./prod/web",
					"sourceRef": map[string]any{"kind": "GitRepository", "name": "platform", "namespace": "flux-system"},
				},
				"status": map[string]any{
					"observedGeneration":    int64(2),
					"lastAppliedRevision":   "main@sha1:9999999999999999999999999999999999999999",
					"lastAttemptedRevision": "main@sha1:9999999999999999999999999999999999999999",
					"conditions": []any{
						map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(2)},
					},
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
				"metadata":   map[string]any{"namespace": "flux-system", "name": "platform", "uid": "gr-cross-uid", "generation": int64(1)},
				"spec":       map[string]any{"url": "https://github.com/acme/private-fleet.git"},
				"status": map[string]any{
					"observedGeneration": int64(1),
					"conditions":         []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
					"artifact":           map[string]any{"revision": "main@sha1:9999999999999999999999999999999999999999"},
				},
			},
		}
		initWorkloadSourceCaches(t, append(testNamespaces("prod", "flux-system"), dep, rs), []runtime.Object{ks, gitRepo}, fluxGitRepoGVR)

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
		if got.Deployment == nil || len(got.Deployment.Sources) != 1 {
			t.Fatalf("cross-ns denied deployment = %+v", got.Deployment)
		}
		if got.Deployment.SourceCurrent == nil || *got.Deployment.SourceCurrent != false {
			t.Fatalf("cross-ns denied SourceCurrent = %v, want false", got.Deployment.SourceCurrent)
		}
		src := got.Deployment.Sources[0]
		if src.RepoURL != "" || src.Path != "./prod/web" || src.TargetRevision != "" ||
			src.Ref != "" || src.AppliedRef != "main" || src.Revision != "9999999999999999999999999999999999999999" {
			t.Fatalf("cross-ns denied source = %+v, want empty RepoURL/TargetRevision and kept Path/AppliedRef/Revision", src)
		}
		if strings.Contains(body, "private-fleet") {
			t.Fatalf("response leaked unreadable cross-namespace GitRepository URL: %s", body)
		}
	})

	t.Run("Flux Kustomization with absent source sets sourceCurrent false and keeps path", func(t *testing.T) {
		dep, rs, _ := makeTestDeploymentAndPod("prod", "absent-src-web", "unused:v1", "", "")
		ks := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
				"kind":       "Kustomization",
				"metadata":   map[string]any{"namespace": "prod", "name": "apps", "uid": "ks-absent-uid", "generation": int64(2)},
				"spec": map[string]any{
					"path":      "./prod/web",
					"sourceRef": map[string]any{"kind": "GitRepository", "name": "missing-repo", "namespace": "prod"},
				},
				"status": map[string]any{
					"observedGeneration":    int64(2),
					"lastAppliedRevision":   "main@sha1:7777777777777777777777777777777777777777",
					"lastAttemptedRevision": "main@sha1:7777777777777777777777777777777777777777",
					"conditions": []any{
						map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(2)},
					},
					"inventory": map[string]any{
						"entries": []any{map[string]any{"id": "prod_absent-src-web_apps_Deployment", "v": "v1"}},
					},
				},
			},
		}
		initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, rs), []runtime.Object{ks}, fluxGitRepoGVR)

		router := newUnauthWorkloadSourceRouter(&Server{listenAddress: "127.0.0.1"})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/absent-src-web/source", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
		}
		var got WorkloadSourceResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Deployment == nil || len(got.Deployment.Sources) != 1 {
			t.Fatalf("deployment = %+v", got.Deployment)
		}
		if got.Deployment.SourceCurrent == nil || *got.Deployment.SourceCurrent != false {
			t.Fatalf("absent source SourceCurrent = %v, want false", got.Deployment.SourceCurrent)
		}
		src := got.Deployment.Sources[0]
		if src.RepoURL != "" || src.Path != "./prod/web" || src.TargetRevision != "" ||
			src.Ref != "" || src.AppliedRef != "main" || src.Revision != "7777777777777777777777777777777777777777" {
			t.Fatalf("absent source = %+v, want empty RepoURL/TargetRevision and kept Path/AppliedRef/Revision", src)
		}
	})

	t.Run("Flux HelmRelease with absent or unreadable source sets sourceCurrent false and omits targetRevision", func(t *testing.T) {
		dep, rs, _ := makeTestDeploymentAndPod("prod", "hr-unproven", "unused:v1", "", "")
		hr := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "helm.toolkit.fluxcd.io/v2",
				"kind":       "HelmRelease",
				"metadata":   map[string]any{"namespace": "prod", "name": "hr-unproven", "uid": "hr-unproven-uid", "generation": int64(2)},
				"spec": map[string]any{
					"chart": map[string]any{
						"spec": map[string]any{
							"chart":   "billing",
							"version": "2.x",
							"sourceRef": map[string]any{
								"kind":      "HelmRepository",
								"name":      "private-charts",
								"namespace": "flux-system",
							},
						},
					},
				},
				"status": map[string]any{
					"observedGeneration":    int64(2),
					"lastAppliedRevision":   "2.3.1",
					"lastAttemptedRevision": "2.3.1",
					"conditions": []any{
						map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(2)},
					},
					"inventory": map[string]any{
						"entries": []any{map[string]any{"id": "prod_hr-unproven_apps_Deployment", "v": "v1"}},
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

		// Subcase A: HelmRepository is absent from the cache.
		initWorkloadSourceCaches(t, append(testNamespaces("prod", "flux-system"), dep, rs), []runtime.Object{hr}, fluxHelmRelGVR, fluxHelmRepoGVR)
		router := newUnauthWorkloadSourceRouter(&Server{listenAddress: "127.0.0.1"})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/hr-unproven/source", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("absent HelmRepository: status = %d body = %s", rec.Code, rec.Body.String())
		}
		var gotAbsent WorkloadSourceResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &gotAbsent); err != nil {
			t.Fatal(err)
		}
		if gotAbsent.Deployment == nil || len(gotAbsent.Deployment.Sources) != 1 ||
			gotAbsent.Deployment.SourceCurrent == nil || *gotAbsent.Deployment.SourceCurrent != false {
			t.Fatalf("absent HelmRepository deployment = %+v, want SourceCurrent=false", gotAbsent.Deployment)
		}
		if src := gotAbsent.Deployment.Sources[0]; src.RepoURL != "" || src.TargetRevision != "" || src.Chart != "billing" || src.Revision != "2.3.1" {
			t.Fatalf("absent HelmRepository source = %+v, want empty RepoURL/TargetRevision and kept Chart/Revision", src)
		}

		// Subcase B: HelmRepository is present in flux-system, but caller cannot read flux-system.
		helmRepo := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "source.toolkit.fluxcd.io/v1",
				"kind":       "HelmRepository",
				"metadata":   map[string]any{"namespace": "flux-system", "name": "private-charts", "uid": "hrepo-priv-uid", "generation": int64(1)},
				"spec":       map[string]any{"url": "https://charts.example.com/secret-charts"},
				"status": map[string]any{
					"observedGeneration": int64(1),
					"conditions":         []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
				},
			},
		}
		initWorkloadSourceCaches(t, append(testNamespaces("prod", "flux-system"), dep, rs), []runtime.Object{hr, helmRepo}, fluxHelmRelGVR, fluxHelmRepoGVR)
		env := newAuthTestServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"prod"}}
		perms.SetCanI("get", "apps", "deployments", "prod", true)
		perms.SetCanI("list", "", "pods", "prod", true)
		perms.SetCanI("get", "", "pods", "prod", true)
		perms.SetCanI("get", "helm.toolkit.fluxcd.io", "helmreleases", "prod", true)
		perms.SetCanI("list", "", "nodes", "", false)
		env.srv.seedUserPerms("prod-dev", nil, perms)

		resp := env.authGet(t, "/api/workloads/deployments/prod/hr-unproven/source", "prod-dev", "")
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("unreadable HelmRepository: status = %d body = %s", resp.StatusCode, body)
		}
		var gotUnreadable WorkloadSourceResponse
		if err := json.Unmarshal([]byte(body), &gotUnreadable); err != nil {
			t.Fatal(err)
		}
		if gotUnreadable.Deployment == nil || len(gotUnreadable.Deployment.Sources) != 1 ||
			gotUnreadable.Deployment.SourceCurrent == nil || *gotUnreadable.Deployment.SourceCurrent != false {
			t.Fatalf("unreadable HelmRepository deployment = %+v, want SourceCurrent=false", gotUnreadable.Deployment)
		}
		if src := gotUnreadable.Deployment.Sources[0]; src.RepoURL != "" || src.TargetRevision != "" || src.Chart != "billing" || src.Revision != "2.3.1" {
			t.Fatalf("unreadable HelmRepository source = %+v, want empty RepoURL/TargetRevision and kept Chart/Revision", src)
		}
		if strings.Contains(body, "secret-charts") {
			t.Fatalf("response leaked unreadable cross-namespace HelmRepository URL: %s", body)
		}
	})
}

func TestWorkloadSource_UnknownKindAndSharedWithoutAuth(t *testing.T) {
	dep, rs, pod := makeTestDeploymentAndPod("default", "web", "example.com/web:v1", "", "", "regcred")
	secret := makeDockerConfigSecret("default", "regcred", "example.com", "u", "p")
	initWorkloadSourceCaches(t, append(testNamespaces("default"), dep, rs, pod, secret), nil)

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

	// The workload source rule on a shared unauthenticated listener grants NO
	// ambient Radar credentials (only Pod pull secrets held in Radar's cache).
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/default/web/source", nil)
	access := s.workloadSourceRegistryAccess(req, k8s.GetResourceCache(), pod)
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

func TestWorkloadSource_OwnershipExcludesSiblingAndBarePod(t *testing.T) {
	host := newWorkloadSourceTestRegistry(t, nil)
	ownDigest := pushTestOCIImage(t, host, "acme/api", "own", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/api",
		"org.opencontainers.image.revision": "1111111111111111111111111111111111111111",
	})
	siblingDigest := pushTestOCIImage(t, host, "acme/canary", "sib", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/canary",
		"org.opencontainers.image.revision": "2222222222222222222222222222222222222222",
	})
	bareDigest := pushTestOCIImage(t, host, "acme/debug", "bare", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/debug",
		"org.opencontainers.image.revision": "3333333333333333333333333333333333333333",
	})

	dep, rs, pod := makeTestDeploymentAndPod("prod", "api", host+"/acme/api:own", ownDigest, "node-1")

	// Sibling Deployment sharing the exact same `app: api` label.
	sibDep, sibRS, sibPod := makeTestDeploymentAndPod("prod", "api-canary", host+"/acme/canary:sib", siblingDigest, "node-1")
	sibPod.Labels = map[string]string{"app": "api", "track": "canary"}

	// Bare Pod with no ownerReferences sharing `app: api` label.
	barePod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "api-debug-bare",
			UID:       "bare-pod-uid",
			Labels:    map[string]string{"app": "api"},
		},
		Spec: corev1.PodSpec{
			NodeName:   "node-1",
			Containers: []corev1.Container{{Name: "app", Image: host + "/acme/debug:bare"}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:    "app",
				Image:   host + "/acme/debug:bare",
				ImageID: bareDigest,
				State:   corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
			}},
		},
	}

	initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, rs, pod, sibDep, sibRS, sibPod, barePod), nil)

	router := newUnauthWorkloadSourceRouter(&Server{listenAddress: "127.0.0.1"})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/api/source", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	var got WorkloadSourceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Images) != 1 || got.Images[0].Pods != 1 ||
		got.Images[0].Source.Revision == nil ||
		got.Images[0].Source.Revision.Value != "1111111111111111111111111111111111111111" {
		t.Fatalf("expected only owned Pod image (1 pod, rev 1111...), got %+v", got.Images)
	}
}

func TestWorkloadSource_CompletedJobAndCronJob(t *testing.T) {
	host := newWorkloadSourceTestRegistry(t, nil)
	jobDigest := pushTestOCIImage(t, host, "acme/migrate", "v1", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/migrate",
		"org.opencontainers.image.revision": "4444444444444444444444444444444444444444",
	})
	cronDigest := pushTestOCIImage(t, host, "acme/nightly", "v2", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/nightly",
		"org.opencontainers.image.revision": "5555555555555555555555555555555555555555",
	})

	isController := true
	// Standalone completed Job.
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Namespace: "batch", Name: "db-migrate", UID: "job-uid-1"},
	}
	jobPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "batch",
			Name:      "db-migrate-pod",
			UID:       "job-pod-uid-1",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "batch/v1",
				Kind:       "Job",
				Name:       job.Name,
				UID:        job.UID,
				Controller: &isController,
			}},
		},
		Spec: corev1.PodSpec{
			NodeName:   "node-1",
			Containers: []corev1.Container{{Name: "migrate", Image: host + "/acme/migrate:v1"}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodSucceeded,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:    "migrate",
				Image:   host + "/acme/migrate:v1",
				ImageID: jobDigest,
				State:   corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}},
			}},
		},
	}

	// CronJob -> Job -> completed Pod.
	cronJob := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: "batch", Name: "nightly-report", UID: "cj-uid-1"},
	}
	cjJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "batch",
			Name:      "nightly-report-28800",
			UID:       "cj-job-uid-1",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "batch/v1",
				Kind:       "CronJob",
				Name:       cronJob.Name,
				UID:        cronJob.UID,
				Controller: &isController,
			}},
		},
	}
	cjPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "batch",
			Name:      "nightly-report-28800-xyz",
			UID:       "cj-pod-uid-1",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "batch/v1",
				Kind:       "Job",
				Name:       cjJob.Name,
				UID:        cjJob.UID,
				Controller: &isController,
			}},
		},
		Spec: corev1.PodSpec{
			NodeName:   "node-1",
			Containers: []corev1.Container{{Name: "report", Image: host + "/acme/nightly:v2"}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodSucceeded,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:    "report",
				Image:   host + "/acme/nightly:v2",
				ImageID: cronDigest,
				State:   corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}},
			}},
		},
	}

	initWorkloadSourceCaches(t, append(testNamespaces("batch"), job, jobPod, cronJob, cjJob, cjPod), nil)
	router := newUnauthWorkloadSourceRouter(&Server{listenAddress: "127.0.0.1"})

	// 1. Completed Job returns its image source.
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/jobs/batch/db-migrate/source", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("completed job status = %d body = %s", rec.Code, rec.Body.String())
	}
	var gotJob WorkloadSourceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &gotJob); err != nil {
		t.Fatal(err)
	}
	if gotJob.Workload != resourceid.NewRef("batch", "Job", "batch", "db-migrate") {
		t.Fatalf("job workload ref = %+v", gotJob.Workload)
	}
	if len(gotJob.Images) != 1 || gotJob.Images[0].Source.Revision == nil ||
		gotJob.Images[0].Source.Revision.Value != "4444444444444444444444444444444444444444" {
		t.Fatalf("completed job images = %+v, want rev 4444...", gotJob.Images)
	}

	// 2. CronJob resolves through its Jobs to their completed Pods.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/cronjobs/batch/nightly-report/source", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("cronjob status = %d body = %s", rec.Code, rec.Body.String())
	}
	var gotCJ WorkloadSourceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &gotCJ); err != nil {
		t.Fatal(err)
	}
	if gotCJ.Workload != resourceid.NewRef("batch", "CronJob", "batch", "nightly-report") {
		t.Fatalf("cronjob workload ref = %+v", gotCJ.Workload)
	}
	if len(gotCJ.Images) != 1 || gotCJ.Images[0].Source.Revision == nil ||
		gotCJ.Images[0].Source.Revision.Value != "5555555555555555555555555555555555555555" {
		t.Fatalf("cronjob images = %+v, want rev 5555...", gotCJ.Images)
	}
}

func TestWorkloadSource_OwnershipUnavailableReason(t *testing.T) {
	// Typed cache only — no dynamic resource cache initialized, so
	// BeginOwnershipReadFor returns an error -> deploymentUnknown.reason == manager_unavailable.
	k8s.ResetTestDynamicState()
	t.Cleanup(k8s.ResetTestDynamicState)

	dep, rs, _ := makeTestDeploymentAndPod("prod", "solo", "unused:v1", "", "")
	useTestResourceCache(t, fake.NewClientset(append(testNamespaces("prod"), dep, rs)...))

	router := newUnauthWorkloadSourceRouter(&Server{listenAddress: "127.0.0.1"})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/solo/source", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	var got WorkloadSourceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Deployment != nil || got.DeploymentUnknown == nil || got.DeploymentUnknown.Reason != gitops.DeploymentUnknownManagerUnavailable {
		t.Fatalf("deployment = (%+v, %+v), want manager_unavailable", got.Deployment, got.DeploymentUnknown)
	}
}

func TestWorkloadSource_MissingOwnershipSubjectReasons(t *testing.T) {
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	dep, rs, _ := makeTestDeploymentAndPod("prod", "api", "unused:v1", "", "")
	initWorkloadSourceCaches(t, append(testNamespaces("prod", "other"), dep, rs), nil)

	admission, err := k8s.CaptureServingConnection()
	if err != nil {
		t.Fatalf("CaptureServingConnection: %v", err)
	}
	conn := admission.Connection()
	cache := conn.ResourceCache()
	resolve := func(srv *Server, req *http.Request, ref resourceid.Ref, uid k8stypes.UID) (*gitops.Deployment, *gitops.DeploymentUnknown, resourceid.Ref, k8stypes.UID, bool) {
		return resolveWorkloadDeployment(
			conn,
			cache,
			func(c *ownership.Catalog) ownership.Access { return srv.ownershipAccess(req, c) },
			func(c *ownership.Catalog) ownership.Access { return srv.agentOwnershipAccess(req, c) },
			ref,
			uid,
		)
	}

	t.Run("subject read state Unavailable maps to manager_unavailable", func(t *testing.T) {
		s := &Server{listenAddress: "127.0.0.1"}
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/rollouts/prod/api/source", nil)
		// argoproj.io/Rollout is not collected in the test dynamic cache, so
		// view.Manager returns Subject.Access=Allowed and Subject.Read.State=Unavailable.
		uncollectedRef := resourceid.NewRef("argoproj.io", "Rollout", "prod", "api")
		depRes, unknown, _, _, changed := resolve(s, req, uncollectedRef, "")
		if changed || depRes != nil || unknown == nil || unknown.Reason != gitops.DeploymentUnknownManagerUnavailable {
			t.Fatalf("got (dep=%+v, unknown=%+v, changed=%v), want manager_unavailable", depRes, unknown, changed)
		}
	})

	t.Run("non-Allowed subject access maps to manager_unknown not manager_ambiguous", func(t *testing.T) {
		env := newAuthTestServer(t)
		// User cannot list namespaces including prod -> ownershipAccess returns Denied
		// (Subject.Access != Allowed, Subject.Read is zero-value Unavailable).
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"other"}}
		env.srv.seedUserPerms("limited", nil, perms)
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/api/source", nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "limited"}))

		wlRef := resourceid.NewRef("apps", "Deployment", "prod", "api")
		depRes, unknown, _, _, changed := resolve(env.srv, req, wlRef, dep.UID)
		if changed || depRes != nil || unknown == nil || unknown.Reason != gitops.DeploymentUnknownManagerUnknown {
			t.Fatalf("got (dep=%+v, unknown=%+v, changed=%v), want manager_unknown", depRes, unknown, changed)
		}
	})

	t.Run("absent subject without workloadUID maps to manager_unknown not manager_ambiguous", func(t *testing.T) {
		s := &Server{listenAddress: "127.0.0.1"}
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/missing/source", nil)
		absentRef := resourceid.NewRef("apps", "Deployment", "prod", "missing")
		depRes, unknown, _, _, changed := resolve(s, req, absentRef, "")
		if changed || depRes != nil || unknown == nil || unknown.Reason != gitops.DeploymentUnknownManagerUnknown {
			t.Fatalf("got (dep=%+v, unknown=%+v, changed=%v), want manager_unknown", depRes, unknown, changed)
		}
	})
}

func TestWorkloadSource_ConnectionRetirementAndUIDChange(t *testing.T) {
	t.Run("connection retirement cancels blocked registry read and returns 503", func(t *testing.T) {
		t.Cleanup(func() {
			k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
		})
		k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})

		regEntered := make(chan struct{}, 1)
		regCanceled := make(chan struct{}, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case regEntered <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			select {
			case regCanceled <- struct{}{}:
			default:
			}
		}))
		t.Cleanup(srv.Close)
		prev := images.SetTestRegistryTransport(srv.Client().Transport)
		t.Cleanup(func() { images.SetTestRegistryTransport(prev) })
		host := strings.TrimPrefix(srv.URL, "http://")

		digest := host + "/acme/retire@sha256:" + strings.Repeat("e", 64)
		dep, rs, pod := makeTestDeploymentAndPod("prod", "retire-app", host+"/acme/retire:v1", digest, "node-1")
		initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, rs, pod), nil)

		router := newUnauthWorkloadSourceRouter(&Server{listenAddress: "127.0.0.1"})
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/retire-app/source", nil))
		}()

		select {
		case <-regEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for registry request to start")
		}

		// Retire the serving connection while the registry read is blocked
		// (without clearing the typed cache pointer yet, reproducing the exact teardown window).
		k8s.RetireServingConnection()

		select {
		case <-regCanceled:
		case <-time.After(2 * time.Second):
			t.Fatal("outbound registry request was not canceled when connection retired")
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("handler did not return promptly after connection retirement")
		}
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503 (body=%s)", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "changed during read") {
			t.Fatalf("body = %s, want 'changed during read'", rec.Body.String())
		}
	})

	t.Run("workload UID recreated during registry read returns 503", func(t *testing.T) {
		k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})

		regEntered := make(chan struct{}, 1)
		regRelease := make(chan struct{})
		host := newWorkloadSourceTestRegistry(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/manifests/") {
					select {
					case regEntered <- struct{}{}:
					default:
					}
					<-regRelease
				}
				next.ServeHTTP(w, r)
			})
		})
		digest := pushTestOCIImage(t, host, "acme/recreate-wl", "v1", map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/recreate-wl",
			"org.opencontainers.image.revision": "abcdef1",
		})
		dep, rs, pod := makeTestDeploymentAndPod("prod", "recreate-wl", host+"/acme/recreate-wl:v1", digest, "node-1")
		typedClient := fake.NewClientset(append(testNamespaces("prod"), dep, rs, pod)...)
		useTestResourceCache(t, typedClient)
		k8s.ResetTestDynamicState()
		t.Cleanup(k8s.ResetTestDynamicState)

		router := newUnauthWorkloadSourceRouter(&Server{listenAddress: "127.0.0.1"})
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/recreate-wl/source", nil))
		}()

		select {
		case <-regEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for registry request")
		}

		// Delete and recreate the Deployment with a new UID while registry read is in flight.
		if err := typedClient.AppsV1().Deployments("prod").Delete(context.Background(), "recreate-wl", metav1.DeleteOptions{}); err != nil {
			t.Fatalf("delete dep: %v", err)
		}
		depV2 := dep.DeepCopy()
		depV2.UID = "dep-uid-prod-recreate-wl-v2"
		if _, err := typedClient.AppsV1().Deployments("prod").Create(context.Background(), depV2, metav1.CreateOptions{}); err != nil {
			t.Fatalf("recreate dep: %v", err)
		}
		// Wait until informer cache observes the new UID.
		waitDeadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(waitDeadline) {
			if uid, ok := k8s.WorkloadObjectUID(k8s.GetResourceCache(), "Deployment", "prod", "recreate-wl"); ok && uid == depV2.UID {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		close(regRelease)
		<-done
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503 (body=%s)", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "changed during read") {
			t.Fatalf("body = %s, want 'changed during read'", rec.Body.String())
		}
	})

	t.Run("manager UID recreated during registry read returns 503", func(t *testing.T) {
		k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})

		regEntered := make(chan struct{}, 1)
		regRelease := make(chan struct{})
		host := newWorkloadSourceTestRegistry(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/manifests/") {
					select {
					case regEntered <- struct{}{}:
					default:
					}
					<-regRelease
				}
				next.ServeHTTP(w, r)
			})
		})
		digest := pushTestOCIImage(t, host, "acme/recreate-mgr", "v1", map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/recreate-mgr",
			"org.opencontainers.image.revision": "fedcba9",
		})
		dep, rs, pod := makeTestDeploymentAndPod("prod", "recreate-mgr", host+"/acme/recreate-mgr:v1", digest, "node-1")
		argoApp := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1",
				"kind":       "Application",
				"metadata":   map[string]any{"namespace": "argocd", "name": "mgr-app", "uid": "mgr-uid-v1"},
				"spec":       map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"}},
				"status": map[string]any{
					"reconciledAt": "2026-11-28T11:00:00Z",
					"sync": map[string]any{
						"status":     "Synced",
						"comparedTo": map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"}},
					},
					"history": []any{
						map[string]any{
							"id":         int64(1),
							"revision":   "1111111111111111111111111111111111111111",
							"deployedAt": "2026-11-28T10:00:00Z",
							"source":     map[string]any{"repoURL": "https://github.com/acme/gitops.git", "path": "apps/mgr"},
						},
					},
					"resources": []any{
						map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "recreate-mgr"},
					},
				},
			},
		}

		dynClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), workloadSourceLKs, argoApp)
		if err := k8s.InitTestDynamicResourceCache(dynClient, workloadSourceAPIResources()); err != nil {
			t.Fatalf("InitTestDynamicResourceCache: %v", err)
		}
		t.Cleanup(k8s.ResetTestDynamicState)
		useTestResourceCache(t, fake.NewClientset(append(testNamespaces("prod", "argocd"), dep, rs, pod)...))
		dynCache := k8s.GetDynamicResourceCache()
		if _, err := dynCache.List(argoAppGVR, ""); err != nil {
			t.Fatalf("warm argoAppGVR: %v", err)
		}
		for !dynCache.IsNamespaceSynced(argoAppGVR, "") {
			time.Sleep(10 * time.Millisecond)
		}

		router := newUnauthWorkloadSourceRouter(&Server{listenAddress: "127.0.0.1"})
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/recreate-mgr/source", nil))
		}()

		select {
		case <-regEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for registry request")
		}

		// Delete and recreate the Argo Application with a new UID while registry read is in flight.
		if err := dynClient.Resource(argoAppGVR).Namespace("argocd").Delete(context.Background(), "mgr-app", metav1.DeleteOptions{}); err != nil {
			t.Fatalf("delete argo app: %v", err)
		}
		appV2 := argoApp.DeepCopy()
		appV2.SetUID("mgr-uid-v2")
		if _, err := dynClient.Resource(argoAppGVR).Namespace("argocd").Create(context.Background(), appV2, metav1.CreateOptions{}); err != nil {
			t.Fatalf("recreate argo app: %v", err)
		}
		waitDeadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(waitDeadline) {
			if obj, err := dynCache.GetWatched(argoAppGVR, "argocd", "mgr-app"); err == nil && obj != nil && obj.GetUID() == "mgr-uid-v2" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		close(regRelease)
		<-done
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503 (body=%s)", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "changed during read") {
			t.Fatalf("body = %s, want 'changed during read'", rec.Body.String())
		}
	})
}

func TestWorkloadSource_AuthorizeUnavailableReturns503(t *testing.T) {
	t.Run("user present without permCache returns 503", func(t *testing.T) {
		t.Cleanup(k8s.SnapshotTestConnection())
		k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
		dep, rs, _ := makeTestDeploymentAndPod("prod", "api", "unused:v1", "", "")
		useTestResourceCache(t, fake.NewClientset(append(testNamespaces("prod"), dep, rs)...))

		s := &Server{listenAddress: "127.0.0.1"} // permCache intentionally nil
		router := newUnauthWorkloadSourceRouter(s)
		req := requestWithUser(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/api/source", &auth.User{Username: "alice"})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503 (body=%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("namespace discovery failure returns 503", func(t *testing.T) {
		t.Cleanup(k8s.SnapshotTestConnection())
		k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
		dep, rs, _ := makeTestDeploymentAndPod("prod", "api", "unused:v1", "", "")
		useTestResourceCache(t, fake.NewClientset(append(testNamespaces("prod"), dep, rs)...))

		api := newDiscoveryAPI(t, nil, func(attrs authv1.ResourceAttributes) (allowed, fail bool) {
			return false, true // apiserver unavailable during namespace discovery
		})
		api.install(t)

		env := newAuthTestServer(t)
		resp := env.authGet(t, "/api/workloads/deployments/prod/api/source", "alice", "")
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("namespace discovery failure: status = %d, want 503 (body=%s)", resp.StatusCode, body)
		}
	})

	t.Run("definite namespace denial returns 403", func(t *testing.T) {
		t.Cleanup(k8s.SnapshotTestConnection())
		k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
		dep, rs, _ := makeTestDeploymentAndPod("prod", "api", "unused:v1", "", "")
		useTestResourceCache(t, fake.NewClientset(append(testNamespaces("prod", "other"), dep, rs)...))

		env := newAuthTestServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"other"}}
		env.srv.seedUserPerms("alice", nil, perms)

		resp := env.authGet(t, "/api/workloads/deployments/prod/api/source", "alice", "")
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("namespace denial: status = %d, want 403 (body=%s)", resp.StatusCode, body)
		}
	})

	t.Run("non-authoritative workload get returns 503 and definite denial returns 403", func(t *testing.T) {
		t.Cleanup(k8s.SnapshotTestConnection())
		k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
		dep, rs, _ := makeTestDeploymentAndPod("prod", "api", "unused:v1", "", "")
		useTestResourceCache(t, fake.NewClientset(append(testNamespaces("prod"), dep, rs)...))

		var failGet atomic.Bool
		failGet.Store(true)
		api := newDiscoveryAPI(t, nil, func(attrs authv1.ResourceAttributes) (allowed, fail bool) {
			if attrs.Group == "apps" && attrs.Resource == "deployments" && attrs.Verb == "get" && attrs.Namespace == "prod" {
				if failGet.Load() {
					return false, true
				}
				return false, false
			}
			return true, false
		})
		api.install(t)

		env := newAuthTestServer(t)
		env.srv.seedUserPerms("alice", nil, &auth.UserPermissions{AllowedNamespaces: []string{"prod"}})

		resp := env.authGet(t, "/api/workloads/deployments/prod/api/source", "alice", "")
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("workload get SAR error: status = %d, want 503 (body=%s)", resp.StatusCode, body)
		}

		failGet.Store(false)
		resp = env.authGet(t, "/api/workloads/deployments/prod/api/source", "alice", "")
		body = readBody(t, resp)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("workload get denied: status = %d, want 403 (body=%s)", resp.StatusCode, body)
		}
	})

	t.Run("non-authoritative list pods returns 503 and definite denial returns 403", func(t *testing.T) {
		t.Cleanup(k8s.SnapshotTestConnection())
		k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
		dep, rs, _ := makeTestDeploymentAndPod("prod", "api", "unused:v1", "", "")
		useTestResourceCache(t, fake.NewClientset(append(testNamespaces("prod"), dep, rs)...))

		var failList atomic.Bool
		failList.Store(true)
		api := newDiscoveryAPI(t, nil, func(attrs authv1.ResourceAttributes) (allowed, fail bool) {
			if attrs.Group == "" && attrs.Resource == "pods" && attrs.Verb == "list" && attrs.Namespace == "prod" {
				if failList.Load() {
					return false, true
				}
				return false, false
			}
			return true, false
		})
		api.install(t)

		env := newAuthTestServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"prod"}}
		perms.SetCanI("get", "apps", "deployments", "prod", true)
		env.srv.seedUserPerms("alice", nil, perms)

		resp := env.authGet(t, "/api/workloads/deployments/prod/api/source", "alice", "")
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("list pods SAR error: status = %d, want 503 (body=%s)", resp.StatusCode, body)
		}

		failList.Store(false)
		resp = env.authGet(t, "/api/workloads/deployments/prod/api/source", "alice", "")
		body = readBody(t, resp)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("list pods denied: status = %d, want 403 (body=%s)", resp.StatusCode, body)
		}
	})
}

func TestWorkloadSource_ConnectionBindingBeforeRBAC(t *testing.T) {
	t.Run("invalid kind returns 400 before cache and RBAC checks", func(t *testing.T) {
		t.Cleanup(k8s.SnapshotTestConnection())
		k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
		t.Cleanup(k8s.SwapResourceCacheForTest(nil))

		// permCache is nil and resource cache is nil; invalid kind must still return 400.
		router := newUnauthWorkloadSourceRouter(&Server{listenAddress: "127.0.0.1"})
		req := requestWithUser(http.MethodGet, "http://127.0.0.1/api/workloads/configmaps/prod/api/source", &auth.User{Username: "alice"})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid kind: status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("cluster switch between middleware binding and handler returns 503 without reading new cluster", func(t *testing.T) {
		t.Cleanup(k8s.SnapshotTestConnection())
		oldStatus := k8s.GetConnectionStatus()
		t.Cleanup(func() { k8s.PublishTestConnectionStatus(oldStatus) })

		var sarOnA, sarOnB atomic.Int32
		apiA := newDiscoveryAPI(t, nil, func(authv1.ResourceAttributes) (allowed, fail bool) {
			sarOnA.Add(1)
			return true, false
		})
		apiB := newDiscoveryAPI(t, nil, func(authv1.ResourceAttributes) (allowed, fail bool) {
			sarOnB.Add(1)
			return true, false
		})

		var regHitsOnB atomic.Int32
		hostB := newWorkloadSourceTestRegistry(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				regHitsOnB.Add(1)
				next.ServeHTTP(w, r)
			})
		})
		digestB := pushTestOCIImage(t, hostB, "cluster-b/secret-app", "v1", map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/cluster-b-only",
			"org.opencontainers.image.revision": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		})
		regHitsOnB.Store(0)

		depA, rsA, _ := makeTestDeploymentAndPod("prod", "api", "cluster-a/app:v1", "", "")
		depB, rsB, podB := makeTestDeploymentAndPod("prod", "api", hostB+"/cluster-b/secret-app:v1", digestB, "")

		// Install and admit cluster A.
		connA := k8s.InstallTestConnection("cluster-a", nil, apiA.client, nil)
		if err := k8s.InitTestResourceCache(fake.NewClientset(append(testNamespaces("prod"), depA, rsA)...)); err != nil {
			t.Fatalf("InitTestResourceCache A: %v", err)
		}
		t.Cleanup(func() { k8s.CloseTestConnectionCaches(connA) })
		k8s.RetireServingConnection()
		if !k8s.AdmitStartup(context.Background(), connA, k8s.ConnectionStatus{State: k8s.StateConnected, Context: "cluster-a"}) {
			t.Fatal("admit cluster A")
		}

		env := newAuthTestServer(t)
		allow := &auth.UserPermissions{AllowedNamespaces: []string{"prod"}}
		allow.SetCanI("get", "apps", "deployments", "prod", true)
		allow.SetCanI("list", "", "pods", "prod", true)
		allow.SetCanI("get", "", "pods", "prod", true)
		k8s.PermissionCacheFor(k8s.WithConnection(context.Background(), connA), env.srv.permCache).Set("alice", nil, allow)

		// Middleware that switches Radar from cluster A to cluster B AFTER
		// bindRequestConnection has already bound the request to cluster A.
		switchToClusterB := func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				k8s.RetireServingConnection()
				connB := k8s.InstallTestConnection("cluster-b", nil, apiB.client, nil)
				if err := k8s.InitTestResourceCache(fake.NewClientset(append(testNamespaces("prod"), depB, rsB, podB)...)); err != nil {
					t.Fatalf("InitTestResourceCache B: %v", err)
				}
				t.Cleanup(func() { k8s.CloseTestConnectionCaches(connB) })
				if !k8s.AdmitStartup(context.Background(), connB, k8s.ConnectionStatus{State: k8s.StateConnected, Context: "cluster-b"}) {
					t.Fatal("admit cluster B")
				}
				k8s.PermissionCacheFor(k8s.WithConnection(context.Background(), connB), env.srv.permCache).Set("alice", nil, allow)
				next.ServeHTTP(w, r)
			})
		}

		router := chi.NewRouter()
		router.Use(bindRequestConnection)
		router.Use(switchToClusterB)
		router.Get("/api/workloads/{kind}/{namespace}/{name}/source", env.srv.handleWorkloadSource)

		req := requestWithUser(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/api/source", &auth.User{Username: "alice"})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503 after cluster switch between middleware binding and handler (body=%s)", rec.Code, rec.Body.String())
		}
		if sarOnA.Load() != 0 || sarOnB.Load() != 0 {
			t.Fatalf("unexpected SAR calls after cluster switch: clusterA=%d clusterB=%d, want 0", sarOnA.Load(), sarOnB.Load())
		}
		if regHitsOnB.Load() != 0 {
			t.Fatalf("cluster B registry hit %d times, want 0", regHitsOnB.Load())
		}
		if strings.Contains(rec.Body.String(), "cluster-b") {
			t.Fatalf("response leaked cluster B data: %s", rec.Body.String())
		}
	})

	t.Run("connection retired during RBAC returns 503 before reading Pods", func(t *testing.T) {
		t.Cleanup(k8s.SnapshotTestConnection())
		k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
		dep, rs, _ := makeTestDeploymentAndPod("prod", "api", "unused:v1", "", "")
		useTestResourceCache(t, fake.NewClientset(append(testNamespaces("prod"), dep, rs)...))

		sarEntered := make(chan struct{}, 1)
		sarRelease := make(chan struct{})
		api := newDiscoveryAPI(t, nil, func(attrs authv1.ResourceAttributes) (allowed, fail bool) {
			if attrs.Group == "apps" && attrs.Resource == "deployments" && attrs.Verb == "get" {
				select {
				case sarEntered <- struct{}{}:
				default:
				}
				<-sarRelease
			}
			return true, false
		})
		api.install(t)

		env := newAuthTestServer(t)
		env.srv.seedUserPerms("alice", nil, &auth.UserPermissions{AllowedNamespaces: []string{"prod"}})

		rec := httptest.NewRecorder()
		router := chi.NewRouter()
		router.Get("/api/workloads/{kind}/{namespace}/{name}/source", env.srv.handleWorkloadSource)
		req := requestWithUser(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/api/source", &auth.User{Username: "alice"})

		done := make(chan struct{})
		go func() {
			defer close(done)
			router.ServeHTTP(rec, req)
		}()

		select {
		case <-sarEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for workload get SAR")
		}

		k8s.RetireServingConnection()
		close(sarRelease)

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for handler after connection retirement during RBAC")
		}
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503 (body=%s)", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "changed during read") {
			t.Fatalf("body = %s, want 'changed during read'", rec.Body.String())
		}
	})
}

func TestWorkloadSource_LazyNodeSAR(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	useTestResourceCache(t, fake.NewClientset(testNamespaces("prod")...))

	var nodeSARCalls atomic.Int32
	api := newDiscoveryAPI(t, nil, func(attrs authv1.ResourceAttributes) (allowed, fail bool) {
		if attrs.Group == "" && attrs.Resource == "nodes" && attrs.Verb == "list" {
			nodeSARCalls.Add(1)
		}
		return true, false
	})
	api.install(t)

	env := newAuthTestServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"prod"}}
	perms.SetCanI("get", "apps", "deployments", "prod", true)
	perms.SetCanI("list", "", "pods", "prod", true)
	perms.SetCanI("get", "", "pods", "prod", true)
	env.srv.seedUserPerms("alice", nil, perms)

	router := chi.NewRouter()
	router.Get("/api/workloads/{kind}/{namespace}/{name}/source", env.srv.handleWorkloadSource)

	req := requestWithUser(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/deleted-api/source", &auth.User{Username: "alice"})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("deleted workload: status = %d, want 404 (body=%s)", rec.Code, rec.Body.String())
	}
	if got := nodeSARCalls.Load(); got != 0 {
		t.Fatalf("deleted workload triggered %d list-nodes SAR calls, want 0", got)
	}
}

func TestWorkloadSource_TwoManagerRBACAmbiguity(t *testing.T) {
	dep, rs, _ := makeTestDeploymentAndPod("prod", "api", "unused:v1", "", "")
	makeApp := func(ns, name, uid, rev string) *unstructured.Unstructured {
		return &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1",
				"kind":       "Application",
				"metadata":   map[string]any{"namespace": ns, "name": name, "uid": uid},
				"spec": map[string]any{
					"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"},
				},
				"status": map[string]any{
					"sync": map[string]any{"status": "Synced", "revision": rev},
					"operationState": map[string]any{
						"phase":      "Succeeded",
						"finishedAt": "2026-11-28T10:00:00Z",
						"syncResult": map[string]any{
							"revision": rev,
							"source": map[string]any{
								"repoURL": "https://github.com/acme/gitops.git",
								"path":    "apps/api",
							},
						},
					},
					"resources": []any{
						map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "api"},
					},
				},
			},
		}
	}
	appA := makeApp("argocd-a", "api-a", "argo-uid-a", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	appB := makeApp("argocd-b", "api-b", "argo-uid-b", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")

	initWorkloadSourceCaches(t,
		append(testNamespaces("prod", "argocd-a", "argocd-b"), dep, rs),
		[]runtime.Object{appA, appB},
		argoAppGVR,
	)

	env := newAuthTestServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"prod", "argocd-a", "argocd-b"}}
	perms.SetCanI("get", "apps", "deployments", "prod", true)
	perms.SetCanI("list", "", "pods", "prod", true)
	perms.SetCanI("get", "", "pods", "prod", true)
	perms.SetCanI("get", "argoproj.io", "applications", "argocd-a", true)
	perms.SetCanI("get", "argoproj.io", "applications", "argocd-b", false)
	env.srv.seedUserPerms("alice", nil, perms)

	router := chi.NewRouter()
	router.Get("/api/workloads/{kind}/{namespace}/{name}/source", env.srv.handleWorkloadSource)
	req := requestWithUser(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/api/source", &auth.User{Username: "alice"})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	var got WorkloadSourceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Deployment != nil {
		t.Fatalf("expected ambiguous deployment, got %+v", got.Deployment)
	}
	if got.DeploymentUnknown == nil || got.DeploymentUnknown.Reason != gitops.DeploymentUnknownManagerAmbiguous {
		t.Fatalf("deploymentUnknown = %+v, want %q", got.DeploymentUnknown, gitops.DeploymentUnknownManagerAmbiguous)
	}
}

func TestWorkloadSource_ConnectionRetirementCancelsInFlightSAR(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	dep, rs, _ := makeTestDeploymentAndPod("prod", "api", "unused:v1", "", "")
	useTestResourceCache(t, fake.NewClientset(append(testNamespaces("prod"), dep, rs)...))

	// Hold every SAR open until the HTTP request context is canceled (or cleanup).
	gate := make(chan struct{})
	api := newDiscoveryAPI(t, gate, func(authv1.ResourceAttributes) (allowed, fail bool) {
		return true, false
	})
	t.Cleanup(func() { close(gate) })
	api.install(t)

	env := newAuthTestServer(t)
	// Leave AllowedNamespaces empty so authorizeWorkloadSourceRead triggers a SAR
	// that blocks on `gate` inside newDiscoveryAPI until canceled by readCtx.
	rec := httptest.NewRecorder()
	router := chi.NewRouter()
	router.Get("/api/workloads/{kind}/{namespace}/{name}/source", env.srv.handleWorkloadSource)
	req := requestWithUser(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/api/source", &auth.User{Username: "alice"})

	done := make(chan struct{})
	go func() {
		defer close(done)
		router.ServeHTTP(rec, req)
	}()

	select {
	case <-api.arrived:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SAR request")
	}

	// Retire the connection WITHOUT closing gate: readCtx must cancel the in-flight SAR!
	k8s.RetireServingConnection()

	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("handler blocked on in-flight SAR after connection retirement (r.WithContext(readCtx) missing)")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestWorkloadSource_TransientManagerCheckReturnsUnavailable(t *testing.T) {
	dep, rs, _ := makeTestDeploymentAndPod("prod", "api", "unused:v1", "", "")
	argoApp := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "Application",
			"metadata":   map[string]any{"namespace": "argocd", "name": "api-prod", "uid": "argo-uid-1"},
			"spec": map[string]any{
				"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"},
			},
			"status": map[string]any{
				"reconciledAt": "2026-11-28T10:00:00Z",
				"sync": map[string]any{
					"status":   "Synced",
					"revision": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					"comparedTo": map[string]any{
						"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"},
					},
				},
				"resources": []any{
					map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "api"},
				},
			},
		},
	}
	initWorkloadSourceCaches(t, append(testNamespaces("prod", "argocd"), dep, rs), []runtime.Object{argoApp}, argoAppGVR)

	// Fail the exact `get applications` SAR in argocd while allowing `list applications`
	// so ownership resolves the lead but exact manager check returns ownership.Undecided.
	api := newDiscoveryAPI(t, nil, func(attrs authv1.ResourceAttributes) (allowed, fail bool) {
		if attrs.Group == "argoproj.io" && attrs.Resource == "applications" && attrs.Namespace == "argocd" && attrs.Verb == "get" {
			return false, true
		}
		return true, false
	})
	api.install(t)

	env := newAuthTestServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"prod", "argocd"}}
	perms.SetCanI("get", "apps", "deployments", "prod", true)
	perms.SetCanI("list", "", "pods", "prod", true)
	perms.SetCanI("get", "", "pods", "prod", true)
	perms.SetCanI("list", "", "nodes", "", false)
	env.srv.seedUserPerms("alice", nil, perms)

	resp := env.authGet(t, "/api/workloads/deployments/prod/api/source", "alice", "")
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %s", resp.StatusCode, body)
	}
	var got WorkloadSourceResponse
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Deployment != nil || got.DeploymentUnknown == nil || got.DeploymentUnknown.Reason != gitops.DeploymentUnknownManagerUnavailable {
		t.Fatalf("transient manager SAR failure got (%+v, %+v), want %s", got.Deployment, got.DeploymentUnknown, gitops.DeploymentUnknownManagerUnavailable)
	}
}

func TestWorkloadSource_CacheControlOnErrors(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	useTestResourceCache(t, fake.NewClientset(testNamespaces("prod")...))

	s := &Server{listenAddress: "127.0.0.1"}
	router := newUnauthWorkloadSourceRouter(s)

	// Unsupported kind -> 400 must still carry Cache-Control: private, no-store.
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/configmaps/prod/cm/source", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("400 error Cache-Control = %q, want private, no-store", cc)
	}

	// Not found workload -> 404 must still carry Cache-Control: private, no-store.
	rec404 := httptest.NewRecorder()
	router.ServeHTTP(rec404, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/missing/source", nil))
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec404.Code)
	}
	if cc := rec404.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("404 error Cache-Control = %q, want private, no-store", cc)
	}
}

func TestWorkloadSource_NoManagerFoundWhenSomeManagersCantBeChecked(t *testing.T) {
	dep, rs, _ := makeTestDeploymentAndPod("prod", "plain-web", "unused:v1", "", "")
	// A HelmRelease from Flux before 2.8 keeps no inventory, so Radar can't
	// rule out that it deploys any object, including this unlabelled one.
	oldHR := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "helm.toolkit.fluxcd.io/v2",
			"kind":       "HelmRelease",
			"metadata":   map[string]any{"namespace": "flux-system", "name": "other-app", "uid": "other-app-uid", "generation": int64(1)},
			"spec":       map[string]any{"targetNamespace": "other"},
			"status": map[string]any{
				"observedGeneration": int64(1),
				"conditions":         []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
			},
		},
	}

	get := func(t *testing.T) *gitops.DeploymentUnknown {
		t.Helper()
		router := newUnauthWorkloadSourceRouter(&Server{listenAddress: "127.0.0.1"})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/plain-web/source", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
		}
		var got WorkloadSourceResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Deployment != nil {
			t.Fatalf("unexpected deployment block %+v", got.Deployment)
		}
		return got.DeploymentUnknown
	}

	t.Run("an unlabelled workload beside an inventory-less HelmRelease reads no_manager_found", func(t *testing.T) {
		initWorkloadSourceCaches(t, append(testNamespaces("prod", "flux-system", "other"), dep, rs), []runtime.Object{oldHR}, fluxHelmRelGVR)
		if got := get(t); got == nil || got.Reason != gitops.DeploymentUnknownNoManagerFound {
			t.Fatalf("deploymentUnknown = %+v, want no_manager_found", got)
		}
	})

	t.Run("with every manager checkable it reads no_manager", func(t *testing.T) {
		initWorkloadSourceCaches(t, append(testNamespaces("prod", "flux-system", "other"), dep, rs), nil, fluxHelmRelGVR)
		if got := get(t); got == nil || got.Reason != gitops.DeploymentUnknownNoManager {
			t.Fatalf("deploymentUnknown = %+v, want no_manager", got)
		}
	})
}
