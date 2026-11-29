package mcp

import (
	"context"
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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/images"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/server"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/imagesource"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

func newMCPSourceTestRegistry(t *testing.T, middleware func(http.Handler) http.Handler) string {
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

func pushMCPTestOCIImage(t *testing.T, host, repo, tag string, labels map[string]string) string {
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

func makeMCPDockerConfigSecret(ns, name, host, user, pass string) *corev1.Secret {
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
			UID:             k8stypes.UID("mcp-secret-uid-" + ns + "-" + name),
			ResourceVersion: "1",
		},
		Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: cfg},
	}
}

func makeMCPTestDeploymentAndPod(ns, name, image, imageID, nodeName string, pullSecrets ...string) (*appsv1.Deployment, *appsv1.ReplicaSet, *corev1.Pod) {
	isController := true
	depUID := k8stypes.UID("mcp-dep-uid-" + ns + "-" + name)
	rsUID := k8stypes.UID("mcp-rs-uid-" + ns + "-" + name)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      name,
			UID:       depUID,
		},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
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
	}
	var refs []corev1.LocalObjectReference
	for _, s := range pullSecrets {
		refs = append(refs, corev1.LocalObjectReference{Name: s})
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      name + "-abcde",
			UID:       k8stypes.UID("mcp-pod-uid-" + ns + "-" + name),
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

func initMCPWorkloadSourceCaches(t *testing.T, typedObjs []runtime.Object, dynObjs []runtime.Object) {
	t.Helper()
	t.Cleanup(k8s.SnapshotTestConnection())
	argoAppGVR := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	verbs := []string{"create", "delete", "get", "list", "patch", "update", "watch"}
	apiResources := []k8s.APIResource{
		{Group: "", Version: "v1", Name: "pods", Kind: "Pod", Namespaced: true, Verbs: verbs},
		{Group: "", Version: "v1", Name: "secrets", Kind: "Secret", Namespaced: true, Verbs: verbs},
		{Group: "", Version: "v1", Name: "configmaps", Kind: "ConfigMap", Namespaced: true, Verbs: verbs},
		{Group: "", Version: "v1", Name: "nodes", Kind: "Node", Namespaced: false, Verbs: verbs},
		{Group: "", Version: "v1", Name: "namespaces", Kind: "Namespace", Namespaced: false, Verbs: verbs},
		{Group: "apps", Version: "v1", Name: "deployments", Kind: "Deployment", Namespaced: true, Verbs: verbs},
		{Group: "apps", Version: "v1", Name: "replicasets", Kind: "ReplicaSet", Namespaced: true, Verbs: verbs},
		{Group: "argoproj.io", Version: "v1alpha1", Name: "applications", Kind: "Application", Namespaced: true, IsCRD: true, Verbs: verbs},
	}
	dynClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{argoAppGVR: "ApplicationList"},
		dynObjs...,
	)
	if err := k8s.InitTestDynamicResourceCache(dynClient, apiResources); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	nsObjs := []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "prod"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "argocd"}},
	}
	allTyped := append(nsObjs, typedObjs...)
	if err := k8s.InitTestResourceCache(fake.NewSimpleClientset(fixtureNamespaces(allTyped...)...)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})

	dynCache := k8s.GetDynamicResourceCache()
	if _, err := dynCache.List(argoAppGVR, ""); err != nil {
		t.Fatalf("warm dynamic cache applications: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !dynCache.IsNamespaceSynced(argoAppGVR, "") {
		if time.Now().After(deadline) {
			t.Fatal("dynamic cache applications never synced")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestGetResourceIncludeSource_DeploymentWithFakeRegistry(t *testing.T) {
	host := newMCPSourceTestRegistry(t, nil)
	digestRef := pushMCPTestOCIImage(t, host, "acme/mcp-api", "v1.0.0", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/mcp-api.git",
		"org.opencontainers.image.revision": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"com.example.internal":              "raw-label-must-not-leak",
	})

	dep, rs, pod := makeMCPTestDeploymentAndPod("prod", "api", host+"/acme/mcp-api:v1.0.0", digestRef, "node-1")
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		Status:     corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{OperatingSystem: "linux", Architecture: "amd64"}},
	}
	argoApp := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "Application",
			"metadata":   map[string]any{"namespace": "argocd", "name": "api-prod", "uid": "mcp-argo-uid-1"},
			"spec": map[string]any{
				"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"},
			},
			"status": map[string]any{
				"sync": map[string]any{"status": "Synced", "revision": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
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

	initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, pod, node}, []runtime.Object{argoApp})

	ctx := context.WithValue(t.Context(), runtimeLocalCallerKey{}, true)
	res, _, err := handleGetResource(ctx, nil, getResourceInput{
		Kind:      "Deployment",
		Namespace: "prod",
		Name:      "api",
		Include:   "source",
		Context:   "none",
	})
	if err != nil {
		t.Fatalf("handleGetResource: %v", err)
	}
	body := extractText(t, res)
	if strings.Contains(body, "raw-label-must-not-leak") || strings.Contains(body, "com.example.internal") {
		t.Fatalf("response leaked raw image label: %s", body)
	}

	var got struct {
		Source       *server.WorkloadSourceResponse `json:"source"`
		SourceError  string                         `json:"sourceError"`
		IncludeError string                         `json:"includeError"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("decode: %v\nbody=%s", err, body)
	}
	if got.IncludeError != "" || got.SourceError != "" {
		t.Fatalf("unexpected errors: includeError=%q sourceError=%q", got.IncludeError, got.SourceError)
	}
	if got.Source == nil {
		t.Fatalf("expected source block, body=%s", body)
	}
	if got.Source.Workload != resourceid.NewRef("apps", "Deployment", "prod", "api") {
		t.Fatalf("workload = %+v", got.Source.Workload)
	}
	if len(got.Source.Images) != 1 {
		t.Fatalf("images len = %d, want 1", len(got.Source.Images))
	}
	img := got.Source.Images[0]
	if img.Container != "app" || img.Platform != "linux/amd64" || img.PlatformAssumed {
		t.Fatalf("unexpected image row: %+v", img)
	}
	if img.Source.Repository == nil || img.Source.Repository.Value != "https://github.com/acme/mcp-api" || img.Source.Repository.Origin != imagesource.OriginOCILabel {
		t.Fatalf("repository = %+v", img.Source.Repository)
	}
	if img.Source.Revision == nil || img.Source.Revision.Value != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" || img.Source.Revision.Origin != imagesource.OriginOCILabel {
		t.Fatalf("revision = %+v", img.Source.Revision)
	}
	if got.Source.Deployment == nil || got.Source.Deployment.Tool != gitops.DeploymentToolArgoCD ||
		len(got.Source.Deployment.Sources) != 1 ||
		got.Source.Deployment.Sources[0].Revision != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" ||
		got.Source.Deployment.Sources[0].RepoURL != "https://github.com/acme/gitops.git" {
		t.Fatalf("unexpected deployment = %+v (unknown=%+v)", got.Source.Deployment, got.Source.DeploymentUnknown)
	}
}

func TestGetResourceIncludeSource_NonWorkloadAndUnknownKind(t *testing.T) {
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "app-cfg", UID: "cm-uid-1"},
		Data:       map[string]string{"k": "v"},
	}
	initMCPWorkloadSourceCaches(t, []runtime.Object{cm}, nil)

	// 1. Non-workload kind gets sourceError and no source, and is NOT reported as an unknown include token.
	res, _, err := handleGetResource(t.Context(), nil, getResourceInput{
		Kind:      "ConfigMap",
		Namespace: "prod",
		Name:      "app-cfg",
		Include:   "source",
		Context:   "none",
	})
	if err != nil {
		t.Fatalf("ConfigMap include=source returned tool error: %v", err)
	}
	body := extractText(t, res)
	var got struct {
		Source       *server.WorkloadSourceResponse `json:"source"`
		SourceError  string                         `json:"sourceError"`
		IncludeError string                         `json:"includeError"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.IncludeError != "" {
		t.Fatalf("source should be a recognized include token, got includeError=%q", got.IncludeError)
	}
	if got.Source != nil {
		t.Fatalf("ConfigMap must not return source: %+v", got.Source)
	}
	if !strings.Contains(got.SourceError, "source is not available for ConfigMap") {
		t.Fatalf("expected non-workload sourceError, got %q (body=%s)", got.SourceError, body)
	}

	// 2. Non-apps group with a workload kind name must be rejected by WorkloadSourceTarget.
	extraResult := map[string]any{}
	attachResourceExtras(t.Context(), k8s.GetResourceCache(), extraResult, map[string]bool{"source": true}, "Deployment", "example.com", "prod", "fake-deploy", "", "")
	if extraResult["source"] != nil || !strings.Contains(extraResult["sourceError"].(string), "source is not available") {
		t.Fatalf("non-apps Deployment accepted: %+v", extraResult)
	}

	// 3. Unknown include token lists `source` in valid values.
	unknownTok := map[string]any{}
	attachResourceExtras(t.Context(), nil, unknownTok, map[string]bool{"bogus": true}, "Deployment", "apps", "prod", "api", "", "")
	if msg, _ := unknownTok["includeError"].(string); !strings.Contains(msg, "source") {
		t.Fatalf("unknown include error should advertise source: %q", msg)
	}

	// 4. Unknown Kubernetes kind fails as unknown kind.
	_, _, err = handleGetResource(t.Context(), nil, getResourceInput{
		Kind:      "NonexistentKind",
		Namespace: "prod",
		Name:      "x",
		Include:   "source",
	})
	if err == nil {
		t.Fatal("expected error for unknown kind")
	}
}

type staticMCPTestKeychain struct {
	auth authn.Authenticator
}

func (k staticMCPTestKeychain) Resolve(authn.Resource) (authn.Authenticator, error) {
	return k.auth, nil
}

func TestGetResourceIncludeSource_Authorization(t *testing.T) {
	const wantUser, wantPass = "mcp-ci", "mcp-secret"
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(wantUser+":"+wantPass))

	var enforceAuth atomic.Bool
	host := newMCPSourceTestRegistry(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if enforceAuth.Load() && r.Header.Get("Authorization") != wantAuth {
				w.Header().Set("WWW-Authenticate", `Basic realm="mcp-test"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	digestRef := pushMCPTestOCIImage(t, host, "acme/mcp-private", "v2", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/mcp-private",
		"org.opencontainers.image.revision": "cccccccccccccccccccccccccccccccccccccccc",
	})
	enforceAuth.Store(true)

	dep, rs, pod := makeMCPTestDeploymentAndPod("team", "api", host+"/acme/mcp-private:v2", "docker-pullable://"+digestRef, "node-1", "regcred")
	secret := makeMCPDockerConfigSecret("team", "regcred", host, wantUser, wantPass)
	initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, pod, secret}, nil)

	getPermCache().Invalidate()
	t.Cleanup(getPermCache().Invalidate)

	// 1. Signed-in user WITHOUT `get pods` gets the Deployment resource but NO source.
	noPodsCtx := withRestrictedUser(t, "no-pods-user", []string{"team"})
	noPodsPerms := getPermCache().Get("no-pods-user", nil)
	noPodsPerms.SetCanI("get", "apps", "deployments", "team", true)
	noPodsPerms.SetCanI("list", "", "pods", "team", true)
	noPodsPerms.SetCanI("get", "", "pods", "team", false)

	res, _, err := handleGetResource(noPodsCtx, nil, getResourceInput{
		Kind:      "Deployment",
		Namespace: "team",
		Name:      "api",
		Include:   "source",
		Context:   "none",
	})
	if err != nil {
		t.Fatalf("no-pods user handleGetResource: %v", err)
	}
	var gotNoPods struct {
		Source      *server.WorkloadSourceResponse `json:"source"`
		SourceError string                         `json:"sourceError"`
	}
	if err := json.Unmarshal([]byte(extractText(t, res)), &gotNoPods); err != nil {
		t.Fatal(err)
	}
	if gotNoPods.Source != nil {
		t.Fatalf("user without get pods received source: %+v", gotNoPods.Source)
	}
	if !strings.Contains(gotNoPods.SourceError, "requires get pods") {
		t.Fatalf("expected get pods denial in sourceError, got %q", gotNoPods.SourceError)
	}

	// 2. Signed-in user with pod read, no exec, no pull secret get -> registry_auth_required.
	aliceCtx := withRestrictedUser(t, "mcp-alice", []string{"team"})
	alicePerms := getPermCache().Get("mcp-alice", nil)
	alicePerms.SetCanI("get", "apps", "deployments", "team", true)
	alicePerms.SetCanI("list", "", "pods", "team", true)
	alicePerms.SetCanI("get", "", "pods", "team", true)
	alicePerms.SetCanI("create", "", "pods/exec", "team", false)
	alicePerms.SetCanI("get", "", "secrets/regcred", "team", false)
	alicePerms.SetCanI("list", "", "nodes", "", false)

	res, _, err = handleGetResource(aliceCtx, nil, getResourceInput{
		Kind:      "Deployment",
		Namespace: "team",
		Name:      "api",
		Include:   "source",
		Context:   "none",
	})
	if err != nil {
		t.Fatalf("alice without secret: %v", err)
	}
	var gotAliceDenied struct {
		Source *server.WorkloadSourceResponse `json:"source"`
	}
	if err := json.Unmarshal([]byte(extractText(t, res)), &gotAliceDenied); err != nil {
		t.Fatal(err)
	}
	if gotAliceDenied.Source == nil || len(gotAliceDenied.Source.Images) != 1 ||
		gotAliceDenied.Source.Images[0].Unknown == nil ||
		gotAliceDenied.Source.Images[0].Unknown.Reason != images.SourceUnknownAuthRequired {
		t.Fatalf("alice without secret = %+v, want registry_auth_required", gotAliceDenied.Source)
	}

	// 3. Same user with `get` on pull secret -> private image is read.
	alicePerms.SetCanI("get", "", "secrets/regcred", "team", true)
	res, _, err = handleGetResource(aliceCtx, nil, getResourceInput{
		Kind:      "Deployment",
		Namespace: "team",
		Name:      "api",
		Include:   "source",
		Context:   "none",
	})
	if err != nil {
		t.Fatalf("alice with secret: %v", err)
	}
	var gotAliceAllowed struct {
		Source *server.WorkloadSourceResponse `json:"source"`
	}
	if err := json.Unmarshal([]byte(extractText(t, res)), &gotAliceAllowed); err != nil {
		t.Fatal(err)
	}
	if gotAliceAllowed.Source == nil || len(gotAliceAllowed.Source.Images) != 1 ||
		gotAliceAllowed.Source.Images[0].Unknown != nil ||
		gotAliceAllowed.Source.Images[0].Source.Revision == nil ||
		gotAliceAllowed.Source.Images[0].Source.Revision.Value != "cccccccccccccccccccccccccccccccccccccccc" {
		t.Fatalf("alice with secret = %+v, want commit cccc...", gotAliceAllowed.Source)
	}

	// 4. Shared unauthenticated listener policy must NOT grant ambient Radar credentials.
	prevKC := images.SetTestSourceRadarKeychain(staticMCPTestKeychain{
		auth: &authn.Basic{Username: wantUser, Password: wantPass},
	})
	t.Cleanup(func() { images.SetTestSourceRadarKeychain(prevKC) })

	sharedCtx := server.WithWorkloadSourcePolicy(t.Context(), server.WorkloadSourcePolicy{
		AuthEnabled:    false,
		SharedListener: true,
	})
	access := mcpRegistryAccess(sharedCtx, k8s.GetResourceCache(), pod, false, true)
	if access.RadarCredentials {
		t.Fatal("shared unauthenticated listener must not grant ambient Radar credentials")
	}
	if len(access.PullSecrets) != 1 || access.PullSecrets[0].Name != "regcred" {
		t.Fatalf("shared unauthenticated listener pull secrets = %+v, want [regcred]", access.PullSecrets)
	}
}

func TestGetResourceIncludeSource_BudgetExhausted(t *testing.T) {
	if mcpWorkloadSourceBudget != 5*time.Second {
		t.Fatalf("default mcpWorkloadSourceBudget = %v, want 5s", mcpWorkloadSourceBudget)
	}

	var slow atomic.Bool
	host := newMCPSourceTestRegistry(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if slow.Load() {
				select {
				case <-time.After(2 * time.Second):
				case <-r.Context().Done():
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	digestRef := pushMCPTestOCIImage(t, host, "acme/mcp-slow", "v1", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/mcp-slow",
		"org.opencontainers.image.revision": "dddddddddddddddddddddddddddddddddddddddd",
	})
	slow.Store(true)

	dep, rs, pod := makeMCPTestDeploymentAndPod("prod", "slow-api", host+"/acme/mcp-slow:v1", digestRef, "node-1")
	initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, pod}, nil)

	prevBudget := mcpWorkloadSourceBudget
	mcpWorkloadSourceBudget = 80 * time.Millisecond
	t.Cleanup(func() { mcpWorkloadSourceBudget = prevBudget })

	ctx := context.WithValue(t.Context(), runtimeLocalCallerKey{}, true)
	start := time.Now()
	res, _, err := handleGetResource(ctx, nil, getResourceInput{
		Kind:      "Deployment",
		Namespace: "prod",
		Name:      "slow-api",
		Include:   "source",
		Context:   "none",
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("slow registry should return budget_exhausted row, not error: %v", err)
	}
	if elapsed > time.Second {
		t.Fatalf("call took %v, expected tight budget cutoff", elapsed)
	}
	var got struct {
		Source *server.WorkloadSourceResponse `json:"source"`
	}
	if err := json.Unmarshal([]byte(extractText(t, res)), &got); err != nil {
		t.Fatal(err)
	}
	if got.Source == nil || len(got.Source.Images) != 1 ||
		got.Source.Images[0].Unknown == nil ||
		got.Source.Images[0].Unknown.Reason != images.SourceUnknownBudgetExhausted {
		t.Fatalf("slow registry source = %+v, want budget_exhausted", got.Source)
	}
}

func newMCPSARClient(t *testing.T, decide func(authv1.ResourceAttributes) (allowed, fail bool)) *kubernetes.Clientset {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apis/authorization.k8s.io/v1/subjectaccessreviews" {
			http.NotFound(w, r)
			return
		}
		var review authv1.SubjectAccessReview
		if err := json.NewDecoder(r.Body).Decode(&review); err != nil || review.Spec.ResourceAttributes == nil {
			http.Error(w, "bad review", http.StatusBadRequest)
			return
		}
		allowed, fail := decide(*review.Spec.ResourceAttributes)
		if fail {
			http.Error(w, "apiserver unavailable", http.StatusServiceUnavailable)
			return
		}
		review.Status.Allowed = allowed
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(review)
	}))
	t.Cleanup(srv.Close)
	client, err := kubernetes.NewForConfig(&rest.Config{
		Host:          srv.URL,
		ContentConfig: rest.ContentConfig{ContentType: "application/json"},
		QPS:           -1,
	})
	if err != nil {
		t.Fatalf("build Kubernetes client: %v", err)
	}
	return client
}

func TestGetResourceIncludeSource_UnavailableAuthAndConnectionBinding(t *testing.T) {
	t.Run("unavailable namespace discovery reports unavailable check not denial", func(t *testing.T) {
		dep, rs, pod := makeMCPTestDeploymentAndPod("prod", "api", "unused:v1", "", "")
		initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, pod}, nil)
		k8s.SetTestClient(newMCPSARClient(t, func(authv1.ResourceAttributes) (allowed, fail bool) {
			return false, true
		}))
		invalidateTestPermCache()
		t.Cleanup(invalidateTestPermCache)

		ctx := pkgauth.ContextWithUser(t.Context(), &pkgauth.User{Username: "mcp-unavail-ns"})
		res := map[string]any{}
		attachWorkloadSource(ctx, k8s.GetResourceCache(), res, "Deployment", "apps", "prod", "api", dep.UID)
		if res["source"] != nil {
			t.Fatalf("unexpected source on unavailable namespace check: %+v", res["source"])
		}
		errMsg, _ := res["sourceError"].(string)
		if !strings.Contains(errMsg, "unavailable") || strings.Contains(errMsg, "no access") {
			t.Fatalf("sourceError = %q, want unavailable check message (not denial)", errMsg)
		}
	})

	t.Run("unavailable resource SARs report unavailable check not denial", func(t *testing.T) {
		cases := []struct {
			name     string
			failAttr func(authv1.ResourceAttributes) bool
			preSeed  func(*pkgauth.UserPermissions)
		}{
			{
				name: "workload get",
				failAttr: func(a authv1.ResourceAttributes) bool {
					return a.Group == "apps" && a.Resource == "deployments" && a.Verb == "get"
				},
			},
			{
				name: "pods list",
				failAttr: func(a authv1.ResourceAttributes) bool {
					return a.Group == "" && a.Resource == "pods" && a.Verb == "list"
				},
				preSeed: func(p *pkgauth.UserPermissions) {
					p.SetCanI("get", "apps", "deployments", "prod", true)
				},
			},
			{
				name: "pods get",
				failAttr: func(a authv1.ResourceAttributes) bool {
					return a.Group == "" && a.Resource == "pods" && a.Verb == "get"
				},
				preSeed: func(p *pkgauth.UserPermissions) {
					p.SetCanI("get", "apps", "deployments", "prod", true)
					p.SetCanI("list", "", "pods", "prod", true)
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dep, rs, pod := makeMCPTestDeploymentAndPod("prod", "api", "unused:v1", "", "")
				initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, pod}, nil)
				k8s.SetTestClient(newMCPSARClient(t, func(a authv1.ResourceAttributes) (allowed, fail bool) {
					if tc.failAttr(a) {
						return false, true
					}
					return true, false
				}))
				invalidateTestPermCache()
				t.Cleanup(invalidateTestPermCache)

				perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"prod"}}
				if tc.preSeed != nil {
					tc.preSeed(perms)
				}
				seedTestPermCache("mcp-sar-unavail", nil, perms)
				ctx := pkgauth.ContextWithUser(t.Context(), &pkgauth.User{Username: "mcp-sar-unavail"})

				res := map[string]any{}
				attachWorkloadSource(ctx, k8s.GetResourceCache(), res, "Deployment", "apps", "prod", "api", dep.UID)
				if res["source"] != nil {
					t.Fatalf("unexpected source: %+v", res["source"])
				}
				errMsg, _ := res["sourceError"].(string)
				if !strings.Contains(errMsg, "unavailable") || strings.Contains(errMsg, "no access") {
					t.Fatalf("sourceError = %q, want unavailable check message (not denial)", errMsg)
				}
			})
		}
	})

	t.Run("pre-bound stale connection A does not bypass RBAC on serving connection B", func(t *testing.T) {
		dep, rs, pod := makeMCPTestDeploymentAndPod("prod", "api", "unused:v1", "", "")
		initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, pod}, nil)
		k8s.SetTestClient(newMCPSARClient(t, func(authv1.ResourceAttributes) (allowed, fail bool) {
			return true, false
		}))
		admissionA, err := k8s.CaptureServingConnection()
		if err != nil {
			t.Fatalf("CaptureServingConnection A: %v", err)
		}
		allowA := &pkgauth.UserPermissions{AllowedNamespaces: []string{"prod"}}
		allowA.SetCanI("get", "apps", "deployments", "prod", true)
		allowA.SetCanI("list", "", "pods", "prod", true)
		allowA.SetCanI("get", "", "pods", "prod", true)
		k8s.PermissionCacheFor(admissionA.Bind(context.Background()), getPermCache()).Set("mcp-stale-user", nil, allowA)

		// Install serving connection B where SAR denies access.
		var sarOnB atomic.Int32
		k8s.SetTestClient(newMCPSARClient(t, func(authv1.ResourceAttributes) (allowed, fail bool) {
			sarOnB.Add(1)
			return false, false
		}))
		k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "conn-b"})
		t.Cleanup(invalidateTestPermCache)

		ctx := pkgauth.ContextWithUser(t.Context(), &pkgauth.User{Username: "mcp-stale-user"})
		ctx = admissionA.Bind(ctx)

		res := map[string]any{}
		attachWorkloadSource(ctx, k8s.GetResourceCache(), res, "Deployment", "apps", "prod", "api", dep.UID)
		if res["source"] != nil {
			t.Fatalf("stale connection A bypassed connB RBAC: %+v", res["source"])
		}
		errMsg, _ := res["sourceError"].(string)
		if !strings.Contains(errMsg, "no access") {
			t.Fatalf("sourceError = %q, want denial from connB RBAC", errMsg)
		}
		if sarOnB.Load() == 0 {
			t.Fatal("expected RBAC SubjectAccessReview to run against serving connection B")
		}
	})

	t.Run("connection retired during RBAC returns connection changed error", func(t *testing.T) {
		dep, rs, pod := makeMCPTestDeploymentAndPod("prod", "api", "unused:v1", "", "")
		initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, pod}, nil)

		sarEntered := make(chan struct{}, 1)
		sarRelease := make(chan struct{})
		k8s.SetTestClient(newMCPSARClient(t, func(a authv1.ResourceAttributes) (allowed, fail bool) {
			if a.Group == "apps" && a.Resource == "deployments" && a.Verb == "get" {
				select {
				case sarEntered <- struct{}{}:
				default:
				}
				<-sarRelease
			}
			return true, false
		}))
		invalidateTestPermCache()
		t.Cleanup(invalidateTestPermCache)
		seedTestPermCache("mcp-retire-user", nil, &pkgauth.UserPermissions{AllowedNamespaces: []string{"prod"}})

		ctx := pkgauth.ContextWithUser(t.Context(), &pkgauth.User{Username: "mcp-retire-user"})
		res := map[string]any{}
		cache := k8s.GetResourceCache()
		done := make(chan struct{})
		go func() {
			defer close(done)
			attachWorkloadSource(ctx, cache, res, "Deployment", "apps", "prod", "api", dep.UID)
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
			t.Fatal("timed out waiting for attachWorkloadSource after connection retirement")
		}
		if res["source"] != nil {
			t.Fatalf("unexpected source after connection retirement: %+v", res["source"])
		}
		errMsg, _ := res["sourceError"].(string)
		if !strings.Contains(errMsg, "changed during read") {
			t.Fatalf("sourceError = %q, want 'changed during read'", errMsg)
		}
	})
}
