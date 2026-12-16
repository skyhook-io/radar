package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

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
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/images"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/server"
	"github.com/skyhook-io/radar/internal/timeline"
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
		Source       *mcpWorkloadSource `json:"source"`
		SourceError  string             `json:"sourceError"`
		IncludeError string             `json:"includeError"`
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
	_, wantDigest, _ := strings.Cut(digestRef, "@")
	if img.Container != "app" || img.Kind != images.ContainerKindContainer || img.Pods != 1 || img.PlatformAssumed {
		t.Fatalf("unexpected image row: %+v", img)
	}
	if img.Digest != wantDigest || !strings.HasPrefix(img.Digest, "sha256:") {
		t.Fatalf("digest = %q, want %q", img.Digest, wantDigest)
	}
	if img.Platform != "linux/amd64" {
		t.Fatalf("platform = %q, want %q", img.Platform, "linux/amd64")
	}
	if img.Repository == nil || img.Repository.Value != "https://github.com/acme/mcp-api" || img.Repository.From != imagesource.OriginOCILabel {
		t.Fatalf("repository = %+v", img.Repository)
	}
	if img.Revision == nil || img.Revision.Short != "aaaaaaa" || img.Revision.Value != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" || img.Revision.From != imagesource.OriginOCILabel {
		t.Fatalf("revision = %+v", img.Revision)
	}
	// Verify free-form fields not needed by the model are dropped from the compact source projection,
	// while immutable digest and platform are kept.
	var rawEnvelope map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &rawEnvelope); err != nil {
		t.Fatal(err)
	}
	var rawSource map[string]any
	if err := json.Unmarshal(rawEnvelope["source"], &rawSource); err != nil {
		t.Fatal(err)
	}
	rawImg := rawSource["images"].([]any)[0].(map[string]any)
	for _, dropped := range []string{"image", "alternatives"} {
		if _, exists := rawImg[dropped]; exists {
			t.Fatalf("compact MCP image row must drop %q: %v", dropped, rawImg)
		}
	}
	if rawImg["digest"] != wantDigest || rawImg["platform"] != "linux/amd64" {
		t.Fatalf("compact MCP image row must keep immutable digest and platform: %v", rawImg)
	}
	if got.Source.Deployment == nil || got.Source.Deployment.Tool != gitops.DeploymentToolArgoCD ||
		got.Source.Deployment.Scope != gitops.DeploymentScopeManager ||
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
		Source       *mcpWorkloadSource `json:"source"`
		SourceError  string             `json:"sourceError"`
		IncludeError string             `json:"includeError"`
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
		Source      *mcpWorkloadSource `json:"source"`
		SourceError string             `json:"sourceError"`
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

	// 2. A signed-in Pod reader without `create pods/exec` or `get` on the pull
	//    secret still gets the private image read: the source read returns
	//    metadata only, so any Pod reader may use the Pod's pull Secrets.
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
		t.Fatalf("alice: %v", err)
	}
	var gotAlice struct {
		Source *mcpWorkloadSource `json:"source"`
	}
	if err := json.Unmarshal([]byte(extractText(t, res)), &gotAlice); err != nil {
		t.Fatal(err)
	}
	if gotAlice.Source == nil || len(gotAlice.Source.Images) != 1 ||
		gotAlice.Source.Images[0].Unknown != "" ||
		gotAlice.Source.Images[0].Revision == nil ||
		gotAlice.Source.Images[0].Revision.Short != "ccccccc" ||
		gotAlice.Source.Images[0].Revision.Value != "cccccccccccccccccccccccccccccccccccccccc" {
		t.Fatalf("alice = %+v, want commit cccc...", gotAlice.Source)
	}

	// 3. The same Pod reader also gets Radar's own credentials, with exec disabled.
	prevDisableExec := k8s.ForceDisableExec
	k8s.ForceDisableExec = true
	access := mcpRegistryAccess(aliceCtx, k8s.GetResourceCache(), pod, true, false)
	k8s.ForceDisableExec = prevDisableExec
	if !access.RadarCredentials || len(access.PullSecrets) != 1 {
		t.Fatalf("pod reader access = %+v, want RadarCredentials=true + pull secret", access)
	}

	// 5. Auth enabled with no user in context fails closed.
	authNoUserCtx := server.WithWorkloadSourcePolicy(t.Context(), server.WorkloadSourcePolicy{
		AuthEnabled:    true,
		SharedListener: false,
	})
	authNoUserRes := map[string]any{}
	attachWorkloadSource(authNoUserCtx, k8s.GetResourceCache(), authNoUserRes, "Deployment", "apps", "team", "api", dep.UID)
	if authNoUserRes["source"] != nil || !strings.Contains(fmt.Sprint(authNoUserRes["sourceError"]), "authentication required") {
		t.Fatalf("authEnabled without user = %+v, want authentication required error", authNoUserRes)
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
		Source *mcpWorkloadSource `json:"source"`
	}
	if err := json.Unmarshal([]byte(extractText(t, res)), &got); err != nil {
		t.Fatal(err)
	}
	if got.Source == nil || len(got.Source.Images) != 1 ||
		got.Source.Images[0].Unknown != images.SourceUnknownBudgetExhausted {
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

	t.Run("pre-bound stale connection A is rejected without rebinding to serving connection B", func(t *testing.T) {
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
			t.Fatalf("stale connection A returned source on connB: %+v", res["source"])
		}
		errMsg, _ := res["sourceError"].(string)
		if !strings.Contains(errMsg, "changed during read") {
			t.Fatalf("sourceError = %q, want connection changed error without rebinding", errMsg)
		}
		if sarOnB.Load() != 0 {
			t.Fatalf("expected stale admission A to be rejected before running SARs on connB, got %d SARs", sarOnB.Load())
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

func makeMCPTestArgoApp(ns, name, uid, targetNS, targetName, rev string) *unstructured.Unstructured {
	return &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "Application",
			"metadata":   map[string]any{"namespace": ns, "name": name, "uid": uid},
			"spec": map[string]any{
				"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": targetNS},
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
							"path":    "apps/" + targetName,
						},
					},
				},
				"resources": []any{
					map[string]any{"group": "apps", "kind": "Deployment", "namespace": targetNS, "name": targetName},
				},
			},
		},
	}
}

func TestGetResourceIncludeSource_ManagerSelectionParity(t *testing.T) {
	t.Run("two visible manager namespaces with get in only one reports manager_ambiguous", func(t *testing.T) {
		dep, rs, _ := makeMCPTestDeploymentAndPod("prod", "api", "unused:v1", "", "")
		nsA := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "argocd-a"}}
		nsB := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "argocd-b"}}
		appA := makeMCPTestArgoApp("argocd-a", "api-a", "mcp-argo-a", "prod", "api", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
		appB := makeMCPTestArgoApp("argocd-b", "api-b", "mcp-argo-b", "prod", "api", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")

		initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, nsA, nsB}, []runtime.Object{appA, appB})
		invalidateTestPermCache()
		t.Cleanup(invalidateTestPermCache)

		ctx := withRestrictedUser(t, "mcp-two-mgr", []string{"prod", "argocd-a", "argocd-b"})
		perms := getPermCache().Get("mcp-two-mgr", nil)
		perms.SetCanI("get", "apps", "deployments", "prod", true)
		perms.SetCanI("list", "", "pods", "prod", true)
		perms.SetCanI("get", "", "pods", "prod", true)
		perms.SetCanI("get", "argoproj.io", "applications", "argocd-a", true)
		perms.SetCanI("get", "argoproj.io", "applications", "argocd-b", false)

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
		var got struct {
			Source *mcpWorkloadSource `json:"source"`
		}
		if err := json.Unmarshal([]byte(extractText(t, res)), &got); err != nil {
			t.Fatal(err)
		}
		if got.Source == nil {
			t.Fatal("expected source block")
		}
		if got.Source.Deployment != nil {
			t.Fatalf("expected ambiguous deployment, got %+v", got.Source.Deployment)
		}
		if got.Source.DeploymentUnknown == nil || got.Source.DeploymentUnknown.Reason != gitops.DeploymentUnknownManagerAmbiguous {
			t.Fatalf("deploymentUnknown = %+v, want %q", got.Source.DeploymentUnknown, gitops.DeploymentUnknownManagerAmbiguous)
		}
	})

	t.Run("single visible manager without exact get reports manager_unreadable", func(t *testing.T) {
		dep, rs, _ := makeMCPTestDeploymentAndPod("prod", "api", "unused:v1", "", "")
		nsB := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "argocd-b"}}
		appB := makeMCPTestArgoApp("argocd-b", "api-b", "mcp-argo-b", "prod", "api", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")

		initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, nsB}, []runtime.Object{appB})
		invalidateTestPermCache()
		t.Cleanup(invalidateTestPermCache)

		ctx := withRestrictedUser(t, "mcp-one-mgr-denied", []string{"prod", "argocd-b"})
		perms := getPermCache().Get("mcp-one-mgr-denied", nil)
		perms.SetCanI("get", "apps", "deployments", "prod", true)
		perms.SetCanI("list", "", "pods", "prod", true)
		perms.SetCanI("get", "", "pods", "prod", true)
		perms.SetCanI("get", "argoproj.io", "applications", "argocd-b", false)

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
		var got struct {
			Source *mcpWorkloadSource `json:"source"`
		}
		if err := json.Unmarshal([]byte(extractText(t, res)), &got); err != nil {
			t.Fatal(err)
		}
		if got.Source == nil || got.Source.Deployment != nil ||
			got.Source.DeploymentUnknown == nil || got.Source.DeploymentUnknown.Reason != gitops.DeploymentUnknownManagerUnreadable {
			t.Fatalf("got source = %+v, want deploymentUnknown=%q", got.Source, gitops.DeploymentUnknownManagerUnreadable)
		}
	})
}

func TestGetResourceIncludeSource_CompactProjectionAndSizeCap(t *testing.T) {
	host := newMCPSourceTestRegistry(t, nil)

	const totalDigests = 16
	isController := true
	depUID := k8stypes.UID("mcp-many-dep-uid")
	rsUID := k8stypes.UID("mcp-many-rs-uid")
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "many-digests", UID: depUID},
		Spec:       appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "many-digests"}}},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "many-digests-rs",
			UID:       rsUID,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "Deployment", Name: "many-digests", UID: depUID, Controller: &isController,
			}},
		},
	}
	typedObjs := []runtime.Object{dep, rs}
	for i := range totalDigests {
		sha := fmt.Sprintf("%040x", i+1)
		repo := fmt.Sprintf("acme/svc-%02d", i)
		digestRef := pushMCPTestOCIImage(t, host, repo, fmt.Sprintf("v%d", i), map[string]string{
			"org.opencontainers.image.source":   fmt.Sprintf("https://github.com/acme/service-%02d.git", i),
			"org.opencontainers.image.revision": sha,
		})
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "prod",
				Name:      fmt.Sprintf("many-digests-%02d", i),
				UID:       k8stypes.UID(fmt.Sprintf("mcp-many-pod-uid-%02d", i)),
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: "apps/v1", Kind: "ReplicaSet", Name: rs.Name, UID: rsUID, Controller: &isController,
				}},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "app", Image: fmt.Sprintf("%s/%s:v%d", host, repo, i)}},
			},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:    "app",
					Image:   fmt.Sprintf("%s/%s:v%d", host, repo, i),
					ImageID: digestRef,
					State:   corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
				}},
			},
		}
		typedObjs = append(typedObjs, pod)
	}

	// Argo CD Application with 6 deployed sources -> capped at 4 + omittedSources=2.
	var histSources []any
	var histRevs []any
	for i := range 6 {
		histSources = append(histSources, map[string]any{
			"repoURL":        fmt.Sprintf("https://github.com/acme/gitops-%d.git", i),
			"path":           fmt.Sprintf("envs/prod/part-%d", i),
			"targetRevision": "main",
		})
		histRevs = append(histRevs, fmt.Sprintf("%040x", 100+i))
	}
	argoApp := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "Application",
			"metadata":   map[string]any{"namespace": "argocd", "name": "many-app", "uid": "mcp-many-argo"},
			"spec":       map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"}},
			"status": map[string]any{
				"sync": map[string]any{"status": "Synced", "revisions": histRevs},
				"history": []any{map[string]any{
					"id": int64(1), "deployedAt": "2026-11-28T10:00:00Z", "revisions": histRevs, "sources": histSources,
				}},
				"resources": []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "many-digests"}},
			},
		},
	}

	initMCPWorkloadSourceCaches(t, typedObjs, []runtime.Object{argoApp})

	ctx := context.WithValue(t.Context(), runtimeLocalCallerKey{}, true)
	res, _, err := handleGetResource(ctx, nil, getResourceInput{
		Kind:      "Deployment",
		Namespace: "prod",
		Name:      "many-digests",
		Include:   "source",
		Context:   "none",
	})
	if err != nil {
		t.Fatalf("handleGetResource: %v", err)
	}
	body := extractText(t, res)
	var envelope struct {
		Source json.RawMessage `json:"source"`
	}
	if err := json.Unmarshal([]byte(body), &envelope); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if len(envelope.Source) == 0 {
		t.Fatalf("missing source block: %s", body)
	}
	if len(envelope.Source) > mcpWorkloadSourceMaxBytes {
		t.Fatalf("source JSON size = %d bytes, exceeds %d byte cap", len(envelope.Source), mcpWorkloadSourceMaxBytes)
	}
	var got mcpWorkloadSource
	if err := json.Unmarshal(envelope.Source, &got); err != nil {
		t.Fatalf("decode source: %v", err)
	}
	if len(got.Images) != mcpWorkloadSourceMaxRows || got.OmittedRows != totalDigests-mcpWorkloadSourceMaxRows {
		t.Fatalf("images len=%d omittedRows=%d, want %d and %d", len(got.Images), got.OmittedRows, mcpWorkloadSourceMaxRows, totalDigests-mcpWorkloadSourceMaxRows)
	}
	if got.Deployment == nil || len(got.Deployment.Sources) != mcpWorkloadSourceMaxDeploymentSources || got.Deployment.OmittedSources != 2 {
		t.Fatalf("deployment = %+v, want 4 sources + omittedSources=2", got.Deployment)
	}

	// Worst-case max-length (512B) fields across 10 rows + 4 sources must still enforce <= 8 KiB.
	longRepo := "https://github.com/acme/" + strings.Repeat("r", 480)
	longRev := strings.Repeat("a", 40)
	var bigImages []images.ImageSource
	for i := range 12 {
		bigImages = append(bigImages, images.ImageSource{
			Container:   fmt.Sprintf("container-%02d", i),
			Kind:        images.ContainerKindContainer,
			Digest:      fmt.Sprintf("ghcr.io/acme/svc@sha256:%064x", i+1),
			Platform:    "linux/amd64",
			Pods:        1,
			NewestPodAt: "2026-11-28T11:55:00Z",
			Provenance:  images.ProvenanceRead,
			Source: imagesource.Evidence{
				Repository: &imagesource.Fact{Value: longRepo, Origin: imagesource.OriginProvenance},
				Revision:   &imagesource.Fact{Value: longRev, Origin: imagesource.OriginProvenance},
			},
		})
	}
	var bigSources []gitops.DeploymentSource
	for range 6 {
		bigSources = append(bigSources, gitops.DeploymentSource{
			RepoURL:          longRepo,
			Path:             strings.Repeat("p", 300),
			AppliedRef:       "release/2026",
			Revision:         longRev,
			ComparedRevision: strings.Repeat("b", 40),
			TargetRevision:   strings.Repeat("t", 100),
		})
	}
	proj := projectMCPWorkloadSource(&server.WorkloadSourceResponse{
		Workload:   resourceid.NewRef("apps", "Deployment", "prod", "huge"),
		ObservedAt: "2026-11-28T12:00:00Z",
		Images:     bigImages,
		Deployment: &gitops.Deployment{
			Scope:   gitops.DeploymentScopeManager,
			Manager: resourceid.NewRef("argoproj.io", "Application", "argocd", "huge"),
			Tool:    gitops.DeploymentToolArgoCD,
			Sources: bigSources,
		},
	})
	rawProj, err := json.Marshal(proj)
	if err != nil {
		t.Fatal(err)
	}
	if len(rawProj) > mcpWorkloadSourceMaxBytes {
		t.Fatalf("worst-case projected source = %d bytes, exceeds %d byte cap", len(rawProj), mcpWorkloadSourceMaxBytes)
	}
	if proj.Deployment == nil || len(proj.Deployment.Sources) != 0 || proj.Deployment.OmittedSources != 6 {
		t.Fatalf("expected byte cap to trim all deployment sources before image rows, got deployment=%+v", proj.Deployment)
	}
	if proj.OmittedRows <= 2 {
		t.Fatalf("expected byte cap to trim extra image rows once deployment sources are exhausted, got omittedRows=%d", proj.OmittedRows)
	}
}

func TestProjectMCPWorkloadSource_WireFields(t *testing.T) {
	sourceCurrentFalse := false
	fluxProj := projectMCPWorkloadSource(&server.WorkloadSourceResponse{
		Workload:   resourceid.NewRef("batch", "CronJob", "prod", "nightly"),
		ObservedAt: "2026-11-29T12:00:00Z",
		Images: []images.ImageSource{
			{
				Container:   "nightly",
				Kind:        images.ContainerKindContainer,
				Digest:      "ghcr.io/acme/nightly@sha256:1111111111111111111111111111111111111111111111111111111111111111",
				Pods:        1,
				NewestPodAt: "2026-11-29T11:57:00Z",
				Provenance:  images.ProvenanceRead,
			},
		},
		Deployment: &gitops.Deployment{
			Scope:         gitops.DeploymentScopeManager,
			Manager:       resourceid.NewRef("kustomize.toolkit.fluxcd.io", "Kustomization", "flux-system", "apps"),
			Tool:          gitops.DeploymentToolFlux,
			SyncStatus:    "Reconciling",
			SourceCurrent: &sourceCurrentFalse,
			Sources: []gitops.DeploymentSource{
				{
					RepoURL:          "https://github.com/acme/fleet.git",
					Path:             "./prod/nightly",
					AppliedRef:       "main",
					Revision:         "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					ComparedRevision: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
					TargetRevision:   "main",
				},
			},
		},
	})
	rawFlux, err := json.Marshal(fluxProj)
	if err != nil {
		t.Fatalf("marshal flux projection: %v", err)
	}
	if strings.Contains(string(rawFlux), "latestRevision") {
		t.Fatalf("MCP projection must not emit removed latestRevision field: %s", rawFlux)
	}
	var decodedFlux map[string]any
	if err := json.Unmarshal(rawFlux, &decodedFlux); err != nil {
		t.Fatal(err)
	}
	row0 := decodedFlux["images"].([]any)[0].(map[string]any)
	if row0["newestPodAt"] != "2026-11-29T11:57:00Z" {
		t.Fatalf("newestPodAt = %v, want 2026-11-29T11:57:00Z", row0["newestPodAt"])
	}
	dep := decodedFlux["deployment"].(map[string]any)
	if dep["tool"] != "fluxcd" {
		t.Fatalf("deployment.tool = %v, want fluxcd", dep["tool"])
	}
	src0 := dep["sources"].([]any)[0].(map[string]any)
	if src0["appliedRef"] != "main" || src0["comparedRevision"] != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Fatalf("flux source = %v, want appliedRef=main and comparedRevision=bbbb...", src0)
	}
	if _, hasRef := src0["ref"]; hasRef {
		t.Fatalf("flux source must not set Argo ref alias: %v", src0)
	}

	helmProj := projectMCPWorkloadSource(&server.WorkloadSourceResponse{
		Workload:          resourceid.NewRef("apps", "Deployment", "prod", "redis"),
		ObservedAt:        "2026-11-29T12:00:00Z",
		Images:            []images.ImageSource{},
		DeploymentUnknown: &gitops.DeploymentUnknown{Reason: gitops.DeploymentUnknownManagerUnsupported, Tool: "helm"},
	})
	rawHelm, err := json.Marshal(helmProj)
	if err != nil {
		t.Fatalf("marshal helm projection: %v", err)
	}
	var decodedHelm map[string]any
	if err := json.Unmarshal(rawHelm, &decodedHelm); err != nil {
		t.Fatal(err)
	}
	du := decodedHelm["deploymentUnknown"].(map[string]any)
	if du["reason"] != gitops.DeploymentUnknownManagerUnsupported || du["tool"] != "helm" {
		t.Fatalf("deploymentUnknown = %v, want {reason: manager_unsupported, tool: helm}", du)
	}
}

func TestGetResourceIncludeSource_MultiRowContainerDistinguishable(t *testing.T) {
	host := newMCPSourceTestRegistry(t, nil)
	digestRefA := pushMCPTestOCIImage(t, host, "acme/rollout", "v1", nil)
	digestRefB := pushMCPTestOCIImage(t, host, "acme/rollout", "v2", nil)
	_, wantDigestA, _ := strings.Cut(digestRefA, "@")
	_, wantDigestB, _ := strings.Cut(digestRefB, "@")
	if wantDigestA == wantDigestB {
		t.Fatalf("expected two distinct test digests, both %q", wantDigestA)
	}

	dep, rs, podA := makeMCPTestDeploymentAndPod("prod", "rollout-api", host+"/acme/rollout:v1", digestRefA, "node-amd64")
	podA.Name = "rollout-api-a"
	podA.UID = k8stypes.UID("mcp-pod-rollout-a")
	podB := podA.DeepCopy()
	podB.Name = "rollout-api-b"
	podB.UID = k8stypes.UID("mcp-pod-rollout-b")
	podB.Spec.Containers[0].Image = host + "/acme/rollout:v2"
	podB.Status.ContainerStatuses[0].Image = host + "/acme/rollout:v2"
	podB.Status.ContainerStatuses[0].ImageID = digestRefB

	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-amd64"},
		Status:     corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{OperatingSystem: "linux", Architecture: "amd64"}},
	}
	initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, podA, podB, node}, nil)

	ctx := context.WithValue(t.Context(), runtimeLocalCallerKey{}, true)
	res, _, err := handleGetResource(ctx, nil, getResourceInput{
		Kind:      "Deployment",
		Namespace: "prod",
		Name:      "rollout-api",
		Include:   "source",
		Context:   "none",
	})
	if err != nil {
		t.Fatalf("handleGetResource: %v", err)
	}
	var got struct {
		Source *mcpWorkloadSource `json:"source"`
	}
	if err := json.Unmarshal([]byte(extractText(t, res)), &got); err != nil {
		t.Fatal(err)
	}
	if got.Source == nil || len(got.Source.Images) != 2 {
		t.Fatalf("expected 2 image rows for container app, got %+v", got.Source)
	}
	row0, row1 := got.Source.Images[0], got.Source.Images[1]
	if row0.Container != "app" || row1.Container != "app" {
		t.Fatalf("unexpected container names: %+v %+v", row0, row1)
	}
	if row0.Unknown != images.SourceUnknownNoMetadata || row1.Unknown != images.SourceUnknownNoMetadata {
		t.Fatalf("expected both unlabeled rows to report no_source_metadata: %+v %+v", row0, row1)
	}
	if row0.Platform != "linux/amd64" || row1.Platform != "linux/amd64" {
		t.Fatalf("expected platform linux/amd64 on both rows: %+v %+v", row0, row1)
	}
	if row0.Digest == "" || row1.Digest == "" || row0.Digest == row1.Digest {
		t.Fatalf("two rows for one container with different digests must be distinguishable: %q vs %q", row0.Digest, row1.Digest)
	}
	gotDigests := map[string]bool{row0.Digest: true, row1.Digest: true}
	if !gotDigests[wantDigestA] || !gotDigests[wantDigestB] {
		t.Fatalf("got digests %v, want %q and %q", gotDigests, wantDigestA, wantDigestB)
	}
	for _, d := range []string{row0.Digest, row1.Digest} {
		if !strings.HasPrefix(d, "sha256:") || strings.Contains(d, "@") {
			t.Fatalf("digest %q must be immutable sha256:... without repo prefix", d)
		}
	}

	// Same container + same digest on two platforms are distinguishable by platform,
	// and empty digest/platform are omitted from JSON.
	proj := projectMCPWorkloadSource(&server.WorkloadSourceResponse{
		Workload:   resourceid.NewRef("apps", "Deployment", "prod", "multi-arch"),
		ObservedAt: "2026-11-28T12:00:00Z",
		Images: []images.ImageSource{
			{Container: "app", Kind: images.ContainerKindContainer, Digest: "ghcr.io/acme/app@" + wantDigestA, Platform: "linux/amd64", Pods: 1, Provenance: images.ProvenanceNone},
			{Container: "app", Kind: images.ContainerKindContainer, Digest: "ghcr.io/acme/app@" + wantDigestA, Platform: "linux/arm64", Pods: 1, Provenance: images.ProvenanceNone},
			{Container: "init", Kind: images.ContainerKindInit, Pods: 1, Provenance: images.ProvenanceNotChecked, PlatformAssumed: true, Unknown: &images.SourceUnknown{Reason: images.SourceUnknownIdentityUnknown}},
		},
	})
	rawProj, err := json.Marshal(proj)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(rawProj, &decoded); err != nil {
		t.Fatal(err)
	}
	rawImages := decoded["images"].([]any)
	if rawImages[0].(map[string]any)["platform"] != "linux/amd64" || rawImages[1].(map[string]any)["platform"] != "linux/arm64" {
		t.Fatalf("multi-arch rows not distinguishable by platform: %v", rawImages[:2])
	}
	rawEmpty := rawImages[2].(map[string]any)
	if _, hasDigest := rawEmpty["digest"]; hasDigest {
		t.Fatalf("empty digest must be omitted from JSON: %v", rawEmpty)
	}
	if _, hasPlatform := rawEmpty["platform"]; hasPlatform {
		t.Fatalf("empty platform must be omitted from JSON: %v", rawEmpty)
	}
	if _, hasImage := rawEmpty["image"]; hasImage {
		t.Fatalf("empty image must be omitted from JSON: %v", rawEmpty)
	}

	// Rows without a resolved digest keep a sanitized <=256B image reference so
	// rollout rows stay distinguishable, while digested rows still omit image.
	longImage := "ghcr.io/acme/" + strings.Repeat("a", 242) + "é" + "tail:v1"
	if len(longImage) <= mcpWorkloadSourceMaxImageBytes {
		t.Fatalf("test fixture longImage must exceed %d bytes, got %d", mcpWorkloadSourceMaxImageBytes, len(longImage))
	}
	unresolvedProj := projectMCPWorkloadSource(&server.WorkloadSourceResponse{
		Workload:   resourceid.NewRef("apps", "Deployment", "prod", "rollout-unresolved"),
		ObservedAt: "2026-11-28T12:00:00Z",
		Images: []images.ImageSource{
			{Container: "app", Kind: images.ContainerKindContainer, Image: "ghcr.io/acme/rollout:v1", Digest: "ghcr.io/acme/rollout@" + wantDigestA, Pods: 1, Provenance: images.ProvenanceNone},
			{Container: "app", Kind: images.ContainerKindContainer, Image: "ghcr.io/acme/rollout:v2", Pods: 1, Provenance: images.ProvenanceNotChecked, Unknown: &images.SourceUnknown{Reason: images.SourceUnknownIdentityUnknown}},
			{Container: "app", Kind: images.ContainerKindContainer, Image: "ghcr.io/acme/rollout:v3", Pods: 1, Provenance: images.ProvenanceNotChecked, Unknown: &images.SourceUnknown{Reason: images.SourceUnknownIdentityUnknown}},
			{Container: "long", Kind: images.ContainerKindContainer, Image: longImage, Pods: 1, Provenance: images.ProvenanceNotChecked, Unknown: &images.SourceUnknown{Reason: images.SourceUnknownIdentityUnknown}},
			{Container: "bad-ctrl", Kind: images.ContainerKindContainer, Image: "ghcr.io/acme/bad:v1\ninjected", Pods: 1, Provenance: images.ProvenanceNotChecked, Unknown: &images.SourceUnknown{Reason: images.SourceUnknownIdentityUnknown}},
			{Container: "bad-utf8", Kind: images.ContainerKindContainer, Image: "ghcr.io/acme/bad:\xff", Pods: 1, Provenance: images.ProvenanceNotChecked, Unknown: &images.SourceUnknown{Reason: images.SourceUnknownIdentityUnknown}},
		},
	})
	rawUnresolved, err := json.Marshal(unresolvedProj)
	if err != nil {
		t.Fatal(err)
	}
	var decodedUnresolved map[string]any
	if err := json.Unmarshal(rawUnresolved, &decodedUnresolved); err != nil {
		t.Fatal(err)
	}
	uRows := decodedUnresolved["images"].([]any)
	if _, hasImage := uRows[0].(map[string]any)["image"]; hasImage {
		t.Fatalf("digested row must omit image: %v", uRows[0])
	}
	if uRows[1].(map[string]any)["image"] != "ghcr.io/acme/rollout:v2" || uRows[2].(map[string]any)["image"] != "ghcr.io/acme/rollout:v3" {
		t.Fatalf("digest-less rollout rows must keep distinct image refs: %v %v", uRows[1], uRows[2])
	}
	gotLong, _ := uRows[3].(map[string]any)["image"].(string)
	if gotLong == "" || len(gotLong) > mcpWorkloadSourceMaxImageBytes || !utf8.ValidString(gotLong) {
		t.Fatalf("long digest-less image ref = %q (len=%d validUTF8=%v), want non-empty valid UTF-8 <= %d bytes", gotLong, len(gotLong), utf8.ValidString(gotLong), mcpWorkloadSourceMaxImageBytes)
	}
	if len(gotLong) != 255 {
		t.Fatalf("multi-byte rune straddling 256-byte cap should cut before rune at 255 bytes, got %d", len(gotLong))
	}
	if _, hasImage := uRows[4].(map[string]any)["image"]; hasImage {
		t.Fatalf("control-char image ref must be dropped: %v", uRows[4])
	}
	if _, hasImage := uRows[5].(map[string]any)["image"]; hasImage {
		t.Fatalf("invalid UTF-8 image ref must be dropped: %v", uRows[5])
	}
}

func TestGetResourceIncludeSource_WholeFacetDeadlineAndDisconnect(t *testing.T) {
	t.Run("slow Pod SAR is cut off by whole-facet deadline", func(t *testing.T) {
		dep, rs, pod := makeMCPTestDeploymentAndPod("prod", "api", "unused:v1", "", "")
		initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, pod}, nil)

		var sarCancelled atomic.Bool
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
			if review.Spec.ResourceAttributes.Resource == "pods" && review.Spec.ResourceAttributes.Verb == "get" {
				select {
				case <-r.Context().Done():
					sarCancelled.Store(true)
					return
				case <-time.After(3 * time.Second):
				}
			}
			review.Status.Allowed = true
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
			t.Fatal(err)
		}
		k8s.SetTestClient(client)
		invalidateTestPermCache()
		t.Cleanup(invalidateTestPermCache)

		perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"prod"}}
		perms.SetCanI("get", "apps", "deployments", "prod", true)
		perms.SetCanI("list", "", "pods", "prod", true)
		seedTestPermCache("mcp-slow-sar", nil, perms)

		prevBudget := mcpWorkloadSourceBudget
		mcpWorkloadSourceBudget = 80 * time.Millisecond
		t.Cleanup(func() { mcpWorkloadSourceBudget = prevBudget })

		ctx := pkgauth.ContextWithUser(t.Context(), &pkgauth.User{Username: "mcp-slow-sar"})
		res := map[string]any{}
		start := time.Now()
		attachWorkloadSource(ctx, k8s.GetResourceCache(), res, "Deployment", "apps", "prod", "api", dep.UID)
		elapsed := time.Since(start)
		if elapsed > time.Second {
			t.Fatalf("slow Pod SAR took %v, expected whole-facet deadline cutoff", elapsed)
		}
		if res["source"] != nil {
			t.Fatalf("unexpected source on slow Pod SAR timeout: %+v", res["source"])
		}
		if msg, _ := res["sourceError"].(string); !strings.Contains(msg, "timed out") {
			t.Fatalf("sourceError = %q, want timed out", msg)
		}
	})

	t.Run("slow ownership SAR past facet deadline returns timeout sourceError", func(t *testing.T) {
		dep, rs, pod := makeMCPTestDeploymentAndPod("prod", "api", "unused:v1", "", "")
		argoApp := makeMCPTestArgoApp("argocd", "api-app", "mcp-slow-own-argo", "prod", "api", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
		initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, pod}, []runtime.Object{argoApp})

		sarCancelled := make(chan struct{}, 1)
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
			if review.Spec.ResourceAttributes.Group == "argoproj.io" &&
				review.Spec.ResourceAttributes.Resource == "applications" &&
				review.Spec.ResourceAttributes.Verb == "get" {
				select {
				case <-r.Context().Done():
					select {
					case sarCancelled <- struct{}{}:
					default:
					}
					return
				case <-time.After(3 * time.Second):
				}
			}
			review.Status.Allowed = true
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
			t.Fatal(err)
		}
		k8s.SetTestClient(client)
		invalidateTestPermCache()
		t.Cleanup(invalidateTestPermCache)

		perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"prod", "argocd"}}
		perms.SetCanI("get", "apps", "deployments", "prod", true)
		perms.SetCanI("list", "", "pods", "prod", true)
		perms.SetCanI("get", "", "pods", "prod", true)
		seedTestPermCache("mcp-slow-ownership", nil, perms)

		prevBudget := mcpWorkloadSourceBudget
		mcpWorkloadSourceBudget = 80 * time.Millisecond
		t.Cleanup(func() { mcpWorkloadSourceBudget = prevBudget })

		ctx := pkgauth.ContextWithUser(t.Context(), &pkgauth.User{Username: "mcp-slow-ownership"})
		res := map[string]any{}
		start := time.Now()
		attachWorkloadSource(ctx, k8s.GetResourceCache(), res, "Deployment", "apps", "prod", "api", dep.UID)
		elapsed := time.Since(start)
		if elapsed > time.Second {
			t.Fatalf("slow ownership SAR took %v, expected facet deadline cutoff", elapsed)
		}
		if res["source"] != nil {
			t.Fatalf("slow ownership step returned late source instead of timeout: %+v", res["source"])
		}
		if msg, _ := res["sourceError"].(string); !strings.Contains(msg, "timed out") {
			t.Fatalf("sourceError = %q, want timed out", msg)
		}
		select {
		case <-sarCancelled:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("expected ownership SAR context to cancel at facet deadline")
		}
	})

	t.Run("slow dynamic workload discovery past facet deadline returns timeout sourceError", func(t *testing.T) {
		t.Cleanup(k8s.SnapshotTestConnection())
		rolloutGVR := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "rollouts"}
		verbs := []string{"create", "delete", "get", "list", "patch", "update", "watch"}
		apiResources := []k8s.APIResource{
			{Group: "", Version: "v1", Name: "pods", Kind: "Pod", Namespaced: true, Verbs: verbs},
			{Group: "", Version: "v1", Name: "namespaces", Kind: "Namespace", Namespaced: false, Verbs: verbs},
			{Group: "apps", Version: "v1", Name: "replicasets", Kind: "ReplicaSet", Namespaced: true, Verbs: verbs},
			{Group: "argoproj.io", Version: "v1alpha1", Name: "rollouts", Kind: "Rollout", Namespaced: true, IsCRD: true, Verbs: verbs},
		}
		dynClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
			runtime.NewScheme(),
			map[schema.GroupVersionResource]string{rolloutGVR: "RolloutList"},
		)
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		dynClient.PrependReactor("list", "rollouts", func(_ k8stesting.Action) (bool, runtime.Object, error) {
			<-release
			return true, &unstructured.UnstructuredList{}, nil
		})
		if err := k8s.InitTestDynamicResourceCache(dynClient, apiResources); err != nil {
			t.Fatalf("InitTestDynamicResourceCache: %v", err)
		}
		t.Cleanup(k8s.ResetTestDynamicState)
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "prod"}}
		if err := k8s.InitTestResourceCache(fake.NewSimpleClientset(ns)); err != nil {
			t.Fatalf("InitTestResourceCache: %v", err)
		}
		t.Cleanup(k8s.ResetTestState)
		k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})

		prevBudget := mcpWorkloadSourceBudget
		mcpWorkloadSourceBudget = 80 * time.Millisecond
		t.Cleanup(func() { mcpWorkloadSourceBudget = prevBudget })

		res := map[string]any{}
		start := time.Now()
		attachWorkloadSource(t.Context(), k8s.GetResourceCache(), res, "Rollout", "argoproj.io", "prod", "slow-rollout", "")
		elapsed := time.Since(start)
		if elapsed > time.Second {
			t.Fatalf("slow workload discovery took %v, expected facet deadline cutoff", elapsed)
		}
		if res["source"] != nil {
			t.Fatalf("slow workload discovery returned late source instead of timeout: %+v", res["source"])
		}
		if msg, _ := res["sourceError"].(string); !strings.Contains(msg, "timed out") {
			t.Fatalf("sourceError = %q, want timed out", msg)
		}
	})

	t.Run("caller disconnect cancels in-flight include=source on new MCP protocol", func(t *testing.T) {
		var slow atomic.Bool
		regCancelled := make(chan struct{}, 1)
		host := newMCPSourceTestRegistry(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if slow.Load() {
					select {
					case <-r.Context().Done():
						select {
						case regCancelled <- struct{}{}:
						default:
						}
						return
					case <-time.After(4 * time.Second):
					}
				}
				next.ServeHTTP(w, r)
			})
		})
		digestRef := pushMCPTestOCIImage(t, host, "acme/mcp-disc", "v1", map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/mcp-disc",
			"org.opencontainers.image.revision": "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
		})
		slow.Store(true)

		dep, rs, pod := makeMCPTestDeploymentAndPod("prod", "disc-api", host+"/acme/mcp-disc:v1", digestRef, "")
		initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, pod}, nil)

		mcpSrv := newServer(false, false, "")
		took := timeToolCalls(mcpSrv)
		httpSrv := httptest.NewServer(handlerForServer(mcpSrv))
		defer httpSrv.Close()

		callAndGiveUp(t, httpSrv.URL, discoverProtocolVersion, "get_resource", map[string]any{
			"kind": "Deployment", "namespace": "prod", "name": "disc-api", "include": "source", "context": "none",
		})
		ran := awaitDuration(t, took)
		if ran > 1200*time.Millisecond {
			t.Fatalf("get_resource include=source ran %v after client disconnect; want prompt cancellation", ran)
		}
		select {
		case <-regCancelled:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("expected registry request context to cancel when caller disconnected")
		}
	})
}

func TestGetResourceIncludeSource_LazyNodeSAR(t *testing.T) {
	initMCPWorkloadSourceCaches(t, nil, nil)

	var nodeSARCalls atomic.Int32
	k8s.SetTestClient(newMCPSARClient(t, func(a authv1.ResourceAttributes) (allowed, fail bool) {
		if a.Group == "" && a.Resource == "nodes" && a.Verb == "list" {
			nodeSARCalls.Add(1)
		}
		return true, false
	}))
	invalidateTestPermCache()
	t.Cleanup(invalidateTestPermCache)

	perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"prod"}}
	perms.SetCanI("get", "apps", "deployments", "prod", true)
	perms.SetCanI("list", "", "pods", "prod", true)
	perms.SetCanI("get", "", "pods", "prod", true)
	seedTestPermCache("mcp-lazy-node", nil, perms)

	ctx := pkgauth.ContextWithUser(t.Context(), &pkgauth.User{Username: "mcp-lazy-node"})
	res := map[string]any{}
	attachWorkloadSource(ctx, k8s.GetResourceCache(), res, "Deployment", "apps", "prod", "deleted-api", "")
	if res["source"] != nil {
		t.Fatalf("deleted workload returned source: %+v", res["source"])
	}
	if msg, _ := res["sourceError"].(string); msg != "workload not found" {
		t.Fatalf("sourceError = %q, want %q", msg, "workload not found")
	}
	if got := nodeSARCalls.Load(); got != 0 {
		t.Fatalf("deleted workload triggered %d list-nodes SAR calls, want 0", got)
	}
}

func extractMCPHTTPResultText(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	payload := strings.TrimSpace(rec.Body.String())
	if strings.Contains(rec.Header().Get("Content-Type"), "text/event-stream") {
		var dataLine string
		for _, line := range strings.Split(payload, "\n") {
			if rest, ok := strings.CutPrefix(line, "data:"); ok {
				dataLine = strings.TrimSpace(rest)
			}
		}
		payload = dataLine
	}
	var rpcResp struct {
		Result struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error any `json:"error"`
	}
	if err := json.Unmarshal([]byte(payload), &rpcResp); err != nil {
		t.Fatalf("decode JSON-RPC response: %v\npayload=%s", err, payload)
	}
	if rpcResp.Error != nil {
		t.Fatalf("unexpected JSON-RPC error: %v", rpcResp.Error)
	}
	if len(rpcResp.Result.Content) == 0 {
		t.Fatalf("empty MCP tool result content: %s", payload)
	}
	return rpcResp.Result.Content[0].Text
}

func TestGetResourceIncludeSource_HTTPServerPolicyIntegration(t *testing.T) {
	t.Cleanup(k8s.SetTestLocalMode())
	const wantUser, wantPass = "ambient-user", "ambient-pass"
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(wantUser+":"+wantPass))

	var enforceAuth atomic.Bool
	host := newMCPSourceTestRegistry(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if enforceAuth.Load() && r.Header.Get("Authorization") != wantAuth {
				w.Header().Set("WWW-Authenticate", `Basic realm="mcp-http-policy"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	digestRef := pushMCPTestOCIImage(t, host, "acme/http-policy", "v1", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/http-policy",
		"org.opencontainers.image.revision": "ffffffffffffffffffffffffffffffffffffffff",
	})
	enforceAuth.Store(true)

	// Pod intentionally has NO pull Secret so only ambient Radar credentials can read the private image.
	dep, rs, pod := makeMCPTestDeploymentAndPod("prod", "priv-api", host+"/acme/http-policy:v1", digestRef, "")
	initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, pod}, nil)

	prevKC := images.SetTestSourceRadarKeychain(staticMCPTestKeychain{
		auth: &authn.Basic{Username: wantUser, Password: wantPass},
	})
	t.Cleanup(func() { images.SetTestSourceRadarKeychain(prevKC) })

	callBody := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_resource","arguments":{"kind":"Deployment","namespace":"prod","name":"priv-api","include":"source","context":"none"}}}`
	postToolCall := func(h http.Handler, path string, headers map[string]string) mcpWorkloadSource {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://localhost"+path, strings.NewReader(callBody))
		// Explicit loopback RemoteAddr so runtimeLocalCaller sets true; wrapMCPHandler's
		// WorkloadSourcePolicy must still override it on shared listeners and auth-enabled servers.
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-06-18")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		text := extractMCPHTTPResultText(t, rec)
		var out struct {
			Source      *mcpWorkloadSource `json:"source"`
			SourceError string             `json:"sourceError"`
		}
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatalf("decode tool text: %v\ntext=%s", err, text)
		}
		if out.SourceError != "" || out.Source == nil {
			t.Fatalf("unexpected sourceError=%q source=%+v", out.SourceError, out.Source)
		}
		return *out.Source
	}

	// 1. Shared unauthenticated listener (ListenAddress: 0.0.0.0): wrapMCPHandler must disable
	//    ambient Radar credentials on BOTH /mcp and /mcp-readonly even for loopback RemoteAddr.
	sharedSrv := server.New(server.Config{
		ListenAddress:      "0.0.0.0",
		MCPHandler:         NewHandler(),
		MCPReadOnlyHandler: NewReadOnlyHandler(),
	})
	for _, path := range []string{"/mcp", "/mcp-readonly"} {
		src := postToolCall(sharedSrv.Handler(), path, nil)
		if len(src.Images) != 1 || src.Images[0].Unknown != images.SourceUnknownAuthRequired {
			t.Fatalf("shared listener %s from loopback RemoteAddr = %+v, want registry_auth_required (no ambient credentials)", path, src)
		}
	}

	// 2. Contrast: local loopback listener (ListenAddress: 127.0.0.1, auth off) allows ambient credentials.
	localSrv := server.New(server.Config{
		ListenAddress: "127.0.0.1",
		MCPHandler:    NewHandler(),
	})
	localSrc := postToolCall(localSrv.Handler(), "/mcp", nil)
	if len(localSrc.Images) != 1 || localSrc.Images[0].Unknown != "" ||
		localSrc.Images[0].Revision == nil || localSrc.Images[0].Revision.Value != "ffffffffffffffffffffffffffffffffffffffff" {
		t.Fatalf("local loopback listener = %+v, want ambient credentials to read commit ffff...", localSrc)
	}

	// 3. Auth-enabled server (proxy auth): a signed-in Pod reader without
	//    create pods/exec gets the read through Radar's own credentials.
	invalidateTestPermCache()
	t.Cleanup(invalidateTestPermCache)
	viewerPerms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"prod"}}
	viewerPerms.SetCanI("get", "apps", "deployments", "prod", true)
	viewerPerms.SetCanI("list", "", "pods", "prod", true)
	viewerPerms.SetCanI("get", "", "pods", "prod", true)
	viewerPerms.SetCanI("create", "", "pods/exec", "prod", false)
	viewerPerms.SetCanI("list", "", "nodes", "", false)
	seedTestPermCache("mcp-viewer", nil, viewerPerms)

	authSrv := server.New(server.Config{
		ListenAddress: "127.0.0.1",
		AuthConfig: auth.Config{
			Mode:         "proxy",
			Secret:       "test-secret",
			UserHeader:   "X-Forwarded-User",
			GroupsHeader: "X-Forwarded-Groups",
		},
		MCPHandler:         NewHandler(),
		MCPReadOnlyHandler: NewReadOnlyHandler(),
	})
	for _, path := range []string{"/mcp", "/mcp-readonly"} {
		src := postToolCall(authSrv.Handler(), path, map[string]string{
			"X-Forwarded-User": "mcp-viewer",
		})
		if len(src.Images) != 1 || src.Images[0].Unknown != "" ||
			src.Images[0].Revision == nil || src.Images[0].Revision.Value != "ffffffffffffffffffffffffffffffffffffffff" {
			t.Fatalf("auth-enabled %s viewer = %+v, want ambient credentials to read commit ffff...", path, src)
		}
	}
}

func TestProjectMCPFactsKeepSuspectBecause(t *testing.T) {
	f := &imagesource.Fact{
		Value:          "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Origin:         imagesource.OriginOCILabel,
		Suspect:        imagesource.SuspectMayBeInherited,
		SuspectBecause: imagesource.InheritedNamesBaseImage,
	}
	if got := projectMCPFact(f).SuspectBecause; got != imagesource.InheritedNamesBaseImage {
		t.Errorf("projectMCPFact suspectBecause = %q", got)
	}
	if got := projectMCPRevision(f).SuspectBecause; got != imagesource.InheritedNamesBaseImage {
		t.Errorf("projectMCPRevision suspectBecause = %q", got)
	}
}

func TestProjectMCPWorkloadSourceKeepsTemplateContainers(t *testing.T) {
	proj := projectMCPWorkloadSource(&server.WorkloadSourceResponse{
		Images:             []images.ImageSource{{Container: "app", Kind: images.ContainerKindContainer, Pods: 1}},
		TemplateContainers: []string{"app", "migrate"},
	})
	if len(proj.TemplateContainers) != 2 || proj.TemplateContainers[0] != "app" {
		t.Fatalf("templateContainers = %v, want [app migrate]", proj.TemplateContainers)
	}
}

func TestProjectMCPWorkloadSource_SupersetRunningEvidenceAndBudgetOrder(t *testing.T) {
	t.Run("projects runningSince, runningSinceFrom, previous, and imageSetBy", func(t *testing.T) {
		proj := projectMCPWorkloadSource(&server.WorkloadSourceResponse{
			Workload:   resourceid.NewRef("apps", "Deployment", "prod", "api"),
			ObservedAt: "2026-12-01T12:00:00Z",
			Images: []images.ImageSource{
				{
					Container:        "app",
					Kind:             images.ContainerKindContainer,
					Digest:           "ghcr.io/acme/api@sha256:" + strings.Repeat("2", 64),
					Pods:             2,
					Provenance:       images.ProvenanceRead,
					RunningSince:     "2026-12-01T11:00:00Z",
					RunningSinceFrom: images.RunningSinceRecorded,
					Previous: &images.PreviousImage{
						Revision:   strings.Repeat("1", 40),
						Repository: "https://github.com/acme/api",
						Image:      "ghcr.io/acme/api:v1",
						Digest:     "ghcr.io/acme/api@sha256:" + strings.Repeat("1", 64),
					},
				},
			},
			ImageSetBy: map[string]k8s.RunningCodeSetter{
				"app": {Manager: "argocd-controller"},
			},
		})
		raw, err := json.Marshal(proj)
		if err != nil {
			t.Fatal(err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		row0 := decoded["images"].([]any)[0].(map[string]any)
		if row0["runningSince"] != "2026-12-01T11:00:00Z" {
			t.Errorf("runningSince = %v, want 2026-12-01T11:00:00Z", row0["runningSince"])
		}
		if row0["runningSinceFrom"] != images.RunningSinceRecorded {
			t.Errorf("runningSinceFrom = %v, want %q", row0["runningSinceFrom"], images.RunningSinceRecorded)
		}
		prev, ok := row0["previous"].(map[string]any)
		if !ok {
			t.Fatalf("previous missing from image row: %s", raw)
		}
		if prev["revision"] != strings.Repeat("1", 40) || prev["repository"] != "https://github.com/acme/api" ||
			prev["image"] != "ghcr.io/acme/api:v1" || prev["digest"] != "sha256:"+strings.Repeat("1", 64) {
			t.Errorf("previous = %v, want compact digest and fields", prev)
		}
		setBy, ok := decoded["imageSetBy"].(map[string]any)
		if !ok || setBy["app"] != "argocd-controller" {
			t.Errorf("imageSetBy = %v, want {app: argocd-controller}", decoded["imageSetBy"])
		}
	})

	t.Run("trims deployment sources and residual fields before dropping image rows", func(t *testing.T) {
		longRepo := "https://github.com/acme/" + strings.Repeat("r", 420)
		longRev := strings.Repeat("a", 40)
		var imgs []images.ImageSource
		for i := range 9 {
			imgs = append(imgs, images.ImageSource{
				Container:        fmt.Sprintf("c-%02d", i),
				Kind:             images.ContainerKindContainer,
				Digest:           fmt.Sprintf("ghcr.io/acme/svc@sha256:%064x", i+1),
				Platform:         "linux/amd64",
				Pods:             1,
				NewestPodAt:      "2026-12-01T11:55:00Z",
				Provenance:       images.ProvenanceRead,
				RunningSince:     "2026-12-01T11:00:00Z",
				RunningSinceFrom: images.RunningSinceRecorded,
				Source: imagesource.Evidence{
					Repository: &imagesource.Fact{Value: longRepo, Origin: imagesource.OriginProvenance},
					Revision:   &imagesource.Fact{Value: longRev, Origin: imagesource.OriginProvenance},
				},
			})
		}
		var depSources []gitops.DeploymentSource
		for range 4 {
			depSources = append(depSources, gitops.DeploymentSource{
				RepoURL:          longRepo,
				Path:             strings.Repeat("p", 300),
				AppliedRef:       "release/2026",
				Revision:         longRev,
				ComparedRevision: strings.Repeat("b", 40),
				TargetRevision:   strings.Repeat("t", 100),
			})
		}
		proj := projectMCPWorkloadSource(&server.WorkloadSourceResponse{
			Workload:   resourceid.NewRef("apps", "Deployment", "prod", "budget-order"),
			ObservedAt: "2026-12-01T12:00:00Z",
			Images:     imgs,
			Deployment: &gitops.Deployment{
				Scope:   gitops.DeploymentScopeManager,
				Manager: resourceid.NewRef("argoproj.io", "Application", "argocd", "budget-order"),
				Tool:    gitops.DeploymentToolArgoCD,
				Sources: depSources,
			},
			TemplateContainers: []string{"c-00", "c-01", "c-02", "c-03", "c-04", "c-05", "c-06", "c-07", "c-08"},
			ImageSetBy:         map[string]k8s.RunningCodeSetter{"c-00": {Manager: "argocd-controller"}},
		})
		raw, err := json.Marshal(proj)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > mcpWorkloadSourceMaxBytes {
			t.Fatalf("projected source = %d bytes, exceeds %d", len(raw), mcpWorkloadSourceMaxBytes)
		}
		if len(proj.Images) != 9 || proj.OmittedRows != 0 {
			t.Fatalf("image rows dropped before deployment sources: len=%d omittedRows=%d deployment.omittedSources=%d", len(proj.Images), proj.OmittedRows, proj.Deployment.OmittedSources)
		}
		if proj.Deployment == nil || proj.Deployment.OmittedSources == 0 {
			t.Fatalf("expected deployment sources to be trimmed first, got deployment=%+v", proj.Deployment)
		}
	})

	t.Run("trims residual fields before dropping image rows when deployment is absent", func(t *testing.T) {
		longRepo := "https://github.com/acme/" + strings.Repeat("r", 300)
		longRev := strings.Repeat("a", 40)
		var imgs []images.ImageSource
		var tmpl []string
		setBy := map[string]k8s.RunningCodeSetter{}
		for i := range 9 {
			name := fmt.Sprintf("svc-%02d", i)
			tmpl = append(tmpl, name)
			setBy[name] = k8s.RunningCodeSetter{Manager: "argocd-application-controller"}
			imgs = append(imgs, images.ImageSource{
				Container:        name,
				Kind:             images.ContainerKindContainer,
				Digest:           fmt.Sprintf("ghcr.io/acme/svc@sha256:%064x", i+1),
				Platform:         "linux/amd64",
				Pods:             1,
				NewestPodAt:      "2026-12-01T11:55:00Z",
				Provenance:       images.ProvenanceRead,
				RunningSince:     "2026-12-01T11:00:00Z",
				RunningSinceFrom: images.RunningSinceRecorded,
				Source: imagesource.Evidence{
					Repository: &imagesource.Fact{Value: longRepo, Origin: imagesource.OriginProvenance},
					Revision:   &imagesource.Fact{Value: longRev, Origin: imagesource.OriginProvenance},
				},
				Previous: &images.PreviousImage{
					Revision:   strings.Repeat("b", 40),
					Repository: longRepo,
					Image:      "ghcr.io/acme/svc:prev",
					Digest:     fmt.Sprintf("ghcr.io/acme/svc@sha256:%064x", i+100),
				},
			})
		}
		proj := projectMCPWorkloadSource(&server.WorkloadSourceResponse{
			Workload:           resourceid.NewRef("apps", "Deployment", "prod", "residuals"),
			ObservedAt:         "2026-12-01T12:00:00Z",
			Images:             imgs,
			TemplateContainers: tmpl,
			ImageSetBy:         setBy,
		})
		raw, err := json.Marshal(proj)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > mcpWorkloadSourceMaxBytes {
			t.Fatalf("projected source = %d bytes, exceeds %d", len(raw), mcpWorkloadSourceMaxBytes)
		}
		if len(proj.Images) != 9 || proj.OmittedRows != 0 {
			t.Fatalf("expected all 9 image rows to survive after trimming residual fields, got len=%d omittedRows=%d", len(proj.Images), proj.OmittedRows)
		}
		if len(proj.TemplateContainers) != 0 || len(proj.ImageSetBy) != 0 || proj.Images[len(proj.Images)-1].Previous != nil {
			t.Fatalf("expected residual fields to be trimmed before image rows: templateContainers=%d imageSetBy=%d lastPrev=%+v",
				len(proj.TemplateContainers), len(proj.ImageSetBy), proj.Images[len(proj.Images)-1].Previous)
		}
	})
}

func TestGetResourceIncludeSource_ExpiredFacetDeadlinePreservesRunningSince(t *testing.T) {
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
	digestRef := pushMCPTestOCIImage(t, host, "acme/mcp-slow-since", "v1", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/mcp-slow-since",
		"org.opencontainers.image.revision": "dddddddddddddddddddddddddddddddddddddddd",
	})
	slow.Store(true)

	dep, rs, pod := makeMCPTestDeploymentAndPod("prod", "slow-since", host+"/acme/mcp-slow-since:v1", digestRef, "node-1")
	initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, pod}, nil)

	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeSQLite, Path: filepath.Join(t.TempDir(), "timeline.db")}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(timeline.ResetStore)

	changedAt := time.Date(2026, 11, 30, 9, 2, 0, 0, time.UTC)
	oldDigest := host + "/acme/mcp-slow-since@sha256:" + strings.Repeat("0", 64)
	row := timeline.TimelineEvent{
		ID:             "slow-since-row",
		Timestamp:      changedAt,
		Source:         timeline.SourceInformer,
		ClusterContext: k8s.ActiveClusterContext(),
		Kind:           "Deployment",
		APIVersion:     "apps/v1",
		Namespace:      "prod",
		Name:           "slow-since",
		UID:            string(dep.UID),
		EventType:      timeline.EventTypeUpdate,
		Reason:         timeline.ReasonRunningCodeChanged,
		Diff: &timeline.DiffInfo{Fields: []timeline.FieldChange{{
			Path: "running.app",
			OldValue: []k8s.RunningCodeSide{{
				Digest:   oldDigest,
				Image:    host + "/acme/mcp-slow-since:v0",
				Revision: &imagesource.Fact{Value: strings.Repeat("a", 40), Origin: imagesource.OriginOCILabel},
			}},
			NewValue: k8s.RunningCodeNewSide{
				RunningCodeSide: k8s.RunningCodeSide{Digest: digestRef},
			},
		}}},
	}
	if err := timeline.GetStore().Append(context.Background(), row); err != nil {
		t.Fatalf("append timeline row: %v", err)
	}

	prevBudget := mcpWorkloadSourceBudget
	mcpWorkloadSourceBudget = 80 * time.Millisecond
	t.Cleanup(func() { mcpWorkloadSourceBudget = prevBudget })

	ctx := context.WithValue(t.Context(), runtimeLocalCallerKey{}, true)
	res, _, err := handleGetResource(ctx, nil, getResourceInput{
		Kind:      "Deployment",
		Namespace: "prod",
		Name:      "slow-since",
		Include:   "source",
		Context:   "none",
	})
	if err != nil {
		t.Fatalf("slow registry should return partial budget_exhausted row, not error: %v", err)
	}
	var got struct {
		Source *mcpWorkloadSource `json:"source"`
	}
	if err := json.Unmarshal([]byte(extractText(t, res)), &got); err != nil {
		t.Fatal(err)
	}
	if got.Source == nil || len(got.Source.Images) != 1 {
		t.Fatalf("source = %+v, want 1 image row", got.Source)
	}
	img := got.Source.Images[0]
	if img.Unknown != images.SourceUnknownBudgetExhausted {
		t.Fatalf("unknown = %q, want %q", img.Unknown, images.SourceUnknownBudgetExhausted)
	}
	if img.RunningSince != changedAt.Format(time.RFC3339) || img.RunningSinceFrom != images.RunningSinceRecorded {
		t.Fatalf("runningSince = (%q, %q), want (%q, %q)", img.RunningSince, img.RunningSinceFrom, changedAt.Format(time.RFC3339), images.RunningSinceRecorded)
	}
	if img.Previous == nil || img.Previous.Revision != strings.Repeat("a", 40) {
		t.Fatalf("previous = %+v, want recorded previous revision", img.Previous)
	}
}
