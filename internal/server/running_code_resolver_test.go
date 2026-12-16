package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	ggcrtypes "github.com/google/go-containerregistry/pkg/v1/types"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/images"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/imagesource"
)

func TestBackgroundRegistryAccess_PerModeRules(t *testing.T) {
	secret := makeDockerConfigSecret("prod", "regcred", "registry.example.com", "user", "pass")
	useTestResourceCache(t, fake.NewClientset(secret))
	cache := k8s.GetResourceCache()

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "api-1"},
		Spec: corev1.PodSpec{
			ImagePullSecrets: []corev1.LocalObjectReference{{Name: "regcred"}},
		},
	}

	cases := []struct {
		name           string
		authEnabled    bool
		inCluster      bool
		sharedListener bool
		wantRadarCreds bool
	}{
		{
			name:           "auth enabled local",
			authEnabled:    true,
			inCluster:      false,
			sharedListener: false,
			wantRadarCreds: true,
		},
		{
			name:           "auth enabled in-cluster shared",
			authEnabled:    true,
			inCluster:      true,
			sharedListener: true,
			wantRadarCreds: true,
		},
		{
			name:           "auth disabled in-cluster",
			authEnabled:    false,
			inCluster:      true,
			sharedListener: false,
			wantRadarCreds: false,
		},
		{
			name:           "auth disabled shared listener",
			authEnabled:    false,
			inCluster:      false,
			sharedListener: true,
			wantRadarCreds: false,
		},
		{
			name:           "auth disabled local loopback",
			authEnabled:    false,
			inCluster:      false,
			sharedListener: false,
			wantRadarCreds: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			access := backgroundRegistryAccess(tc.authEnabled, tc.inCluster, tc.sharedListener, cache, pod)
			if access.RadarCredentials != tc.wantRadarCreds {
				t.Fatalf("RadarCredentials = %v, want %v", access.RadarCredentials, tc.wantRadarCreds)
			}
			if len(access.PullSecrets) != 1 || access.PullSecrets[0].Name != "regcred" {
				t.Fatalf("PullSecrets = %+v, want [regcred]", access.PullSecrets)
			}
		})
	}
}

func TestRunningCodeResolver_RegistryLabelsAndUnresolvable(t *testing.T) {
	host := newWorkloadSourceTestRegistry(t, nil)

	rev1 := "3f2a1bc000000000000000000000000000000001"
	rev2 := "9e01d7a000000000000000000000000000000002"
	digest1 := pushTestOCIImage(t, host, "acme/api", "v1", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/api",
		"org.opencontainers.image.revision": rev1,
	})
	digest2 := pushTestOCIImage(t, host, "acme/api", "v2", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/api",
		"org.opencontainers.image.revision": rev2,
	})

	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		Status: corev1.NodeStatus{
			NodeInfo: corev1.NodeSystemInfo{OperatingSystem: "linux", Architecture: "amd64"},
		},
	}
	useTestResourceCache(t, fake.NewClientset(node))
	cache := k8s.GetResourceCache()

	makeSnap := func(podName, image, digest string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: podName},
			Spec: corev1.PodSpec{
				NodeName: "node-1",
				Containers: []corev1.Container{{
					Name:  "api",
					Image: image,
				}},
			},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:    "api",
					Image:   image,
					ImageID: "docker-pullable://" + digest,
					State:   corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
				}},
			},
		}
	}

	// Local loopback mode (not in-cluster, auth off, not shared) allows loopback test registry.
	resolver := newRunningCodeResolver(false, false, false)

	t.Run("resolves both v1 and v2 commits from registry labels", func(t *testing.T) {
		job := k8s.RunningCodeJob{
			Cache:      cache,
			Root:       k8s.RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "api", UID: "dep-1"},
			Container:  "api",
			OldDigests: []string{digest1},
			NewDigest:  digest2,
			Images: map[string]string{
				digest1: host + "/acme/api:v1",
				digest2: host + "/acme/api:v2",
			},
			Snapshots: map[string]*corev1.Pod{
				digest1: makeSnap("api-1", host+"/acme/api:v1", digest1),
				digest2: makeSnap("api-2", host+"/acme/api:v2", digest2),
			},
			Transition: k8s.RunningCodeTransitionStarted,
			ObservedAt: time.Now().UTC(),
		}

		res, err := resolver(context.Background(), job)
		if err != nil {
			t.Fatalf("resolver error: %v", err)
		}
		s1, ok := res.Sides[digest1]
		if !ok || s1.Revision == nil || s1.Revision.Value != rev1 || s1.Repository == nil || s1.Repository.Value != "https://github.com/acme/api" {
			t.Fatalf("v1 side mismatch: %+v", s1)
		}
		if s1.Unknown != "" {
			t.Fatalf("v1 unexpected unknown: %+v", s1)
		}
		// A Node's platform needs list nodes; a stored row never carries it.
		if raw, _ := json.Marshal(s1); strings.Contains(string(raw), "platform") {
			t.Fatalf("v1 side stores a platform: %s", raw)
		}
		s2, ok := res.Sides[digest2]
		if !ok || s2.Revision == nil || s2.Revision.Value != rev2 || s2.Repository == nil || s2.Repository.Value != "https://github.com/acme/api" {
			t.Fatalf("v2 side mismatch: %+v", s2)
		}
	})

	t.Run("unresolvable digest returns digest and unknown reason", func(t *testing.T) {
		missingDigest := host + "/acme/api@sha256:" + strings.Repeat("f", 64)
		job := k8s.RunningCodeJob{
			Cache:      cache,
			Root:       k8s.RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "api", UID: "dep-1"},
			Container:  "api",
			OldDigests: []string{digest1},
			NewDigest:  missingDigest,
			Images: map[string]string{
				digest1:       host + "/acme/api:v1",
				missingDigest: host + "/acme/api:missing",
			},
			Snapshots: map[string]*corev1.Pod{
				digest1:       makeSnap("api-1", host+"/acme/api:v1", digest1),
				missingDigest: makeSnap("api-missing", host+"/acme/api:missing", missingDigest),
			},
			Transition: k8s.RunningCodeTransitionStarted,
			ObservedAt: time.Now().UTC(),
		}

		res, err := resolver(context.Background(), job)
		if err != nil {
			t.Fatalf("resolver error: %v", err)
		}
		missing, ok := res.Sides[missingDigest]
		if !ok {
			t.Fatalf("missing side absent from result: %+v", res.Sides)
		}
		if missing.Digest != missingDigest || missing.Unknown == "" {
			t.Fatalf("expected digest + unknown reason, got %+v", missing)
		}
		if missing.Unknown != images.SourceUnknownImageNotFound && missing.Unknown != images.SourceUnknownUnavailable {
			t.Fatalf("unexpected unknown reason %q", missing.Unknown)
		}
	})
}

func TestRunningCodeResolver_CredentialEnforcementAgainstRegistry(t *testing.T) {
	const wantUser, wantPass = "radar-bg", "bg-secret"
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(wantUser+":"+wantPass))

	var enforceAuth atomic.Bool
	host := newWorkloadSourceTestRegistry(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if enforceAuth.Load() && r.Header.Get("Authorization") != wantAuth {
				w.Header().Set("WWW-Authenticate", `Basic realm="bg"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	rev := "deadbeef00000000000000000000000000000001"
	digest := pushTestOCIImage(t, host, "acme/private-api", "v1", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/private-api",
		"org.opencontainers.image.revision": rev,
	})
	enforceAuth.Store(true)

	prevKC := images.SetTestSourceRadarKeychain(staticTestKeychain{
		auth: &authn.Basic{Username: wantUser, Password: wantPass},
	})
	t.Cleanup(func() { images.SetTestSourceRadarKeychain(prevKC) })

	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		Status:     corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{OperatingSystem: "linux", Architecture: "amd64"}},
	}
	useTestResourceCache(t, fake.NewClientset(node))
	cache := k8s.GetResourceCache()

	// Pod has NO pull Secrets — only Radar ambient credentials can authenticate.
	snap := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "api-1"},
		Spec: corev1.PodSpec{
			NodeName:   "node-1",
			Containers: []corev1.Container{{Name: "api", Image: host + "/acme/private-api:v1"}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:    "api",
				Image:   host + "/acme/private-api:v1",
				ImageID: "docker-pullable://" + digest,
				State:   corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
			}},
		},
	}
	job := k8s.RunningCodeJob{
		Cache:      cache,
		Root:       k8s.RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "api", UID: "dep-1"},
		Container:  "api",
		NewDigest:  digest,
		Images:     map[string]string{digest: host + "/acme/private-api:v1"},
		Snapshots:  map[string]*corev1.Pod{digest: snap},
		Transition: k8s.RunningCodeTransitionStarted,
		ObservedAt: time.Now().UTC(),
	}

	// Shared listener without auth must NOT use Radar ambient credentials.
	sharedNoAuth := newRunningCodeResolver(false, false, true)
	res, err := sharedNoAuth(context.Background(), job)
	if err != nil {
		t.Fatalf("sharedNoAuth error: %v", err)
	}
	if s := res.Sides[digest]; s.Revision != nil || s.Unknown != images.SourceUnknownAuthRequired {
		t.Fatalf("shared listener without auth must not use Radar creds; got %+v", s)
	}

	// In-cluster without auth must NOT use Radar ambient credentials.
	inClusterNoAuth := newRunningCodeResolver(false, true, false)
	res, err = inClusterNoAuth(context.Background(), job)
	if err != nil {
		t.Fatalf("inClusterNoAuth error: %v", err)
	}
	if s := res.Sides[digest]; s.Revision != nil || s.Unknown != images.SourceUnknownAuthRequired {
		t.Fatalf("in-cluster without auth must not use Radar creds; got %+v", s)
	}

	// Auth enabled (even in-cluster + shared listener) MAY use Radar ambient credentials.
	authEnabled := newRunningCodeResolver(true, true, true)
	res, err = authEnabled(context.Background(), job)
	if err != nil {
		t.Fatalf("authEnabled error: %v", err)
	}
	if s := res.Sides[digest]; s.Unknown != "" || s.Revision == nil || s.Revision.Value != rev {
		t.Fatalf("auth-enabled resolver should resolve with Radar creds; got %+v", s)
	}
}

func TestWorkloadHistory_IncludesRunningCodeChangedOnlyForOwner(t *testing.T) {
	store := withWorkloadHistoryStore(t)
	webDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web", UID: k8stypes.UID("dep-web")},
	}
	apiDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "api", UID: k8stypes.UID("dep-api")},
	}
	useTestResourceCache(t, fake.NewClientset(webDep, apiDep))

	now := time.Now().UTC()
	webEvent := timeline.TimelineEvent{
		ID:             "running-code/dep-web/web/bbbbbbbbbbbb/100",
		Timestamp:      now,
		Source:         timeline.SourceInformer,
		ClusterContext: k8s.ActiveClusterContext(),
		Kind:           "Deployment",
		APIVersion:     "apps/v1",
		Namespace:      "default",
		Name:           "web",
		UID:            "dep-web",
		EventType:      timeline.EventTypeUpdate,
		Reason:         timeline.ReasonRunningCodeChanged,
		Message:        "web: acme/web 3f2a1bc → 9e01d7a",
		Diff: &timeline.DiffInfo{
			Summary: "web: acme/web 3f2a1bc → 9e01d7a",
			Fields: []timeline.FieldChange{{
				Path: "running.web",
				OldValue: []k8s.RunningCodeSide{{
					Digest:     "ghcr.io/acme/web@sha256:" + strings.Repeat("a", 64),
					Repository: &imagesource.Fact{Value: "https://github.com/acme/web", Origin: imagesource.OriginOCILabel},
					Revision:   &imagesource.Fact{Value: "3f2a1bc000000000000000000000000000000000", Origin: imagesource.OriginOCILabel},
				}},
				NewValue: k8s.RunningCodeNewSide{
					RunningCodeSide: k8s.RunningCodeSide{
						Digest:     "ghcr.io/acme/web@sha256:" + strings.Repeat("b", 64),
						Repository: &imagesource.Fact{Value: "https://github.com/acme/web", Origin: imagesource.OriginOCILabel},
						Revision:   &imagesource.Fact{Value: "9e01d7a000000000000000000000000000000000", Origin: imagesource.OriginOCILabel},
					},
				},
			}},
		},
	}
	if err := store.Append(context.Background(), webEvent); err != nil {
		t.Fatalf("Append: %v", err)
	}

	code, webResp := getWorkloadHistory(t, "/api/workloads/deployments/default/web/history")
	if code != http.StatusOK {
		t.Fatalf("web history status = %d", code)
	}
	if len(webResp.Events) != 1 || webResp.Events[0].ID != webEvent.ID || webResp.Events[0].Reason != timeline.ReasonRunningCodeChanged {
		t.Fatalf("web history = %+v, want [%s]", webResp.Events, webEvent.ID)
	}
	rawDiff, _ := json.Marshal(webResp.Events[0].Diff)
	if strings.Contains(string(rawDiff), `"transition"`) || !strings.Contains(string(rawDiff), `"9e01d7a000000000000000000000000000000000"`) {
		t.Fatalf("expected structured transition in diff JSON, got %s", rawDiff)
	}

	code, apiResp := getWorkloadHistory(t, "/api/workloads/deployments/default/api/history")
	if code != http.StatusOK {
		t.Fatalf("api history status = %d", code)
	}
	if len(apiResp.Events) != 0 {
		t.Fatalf("sibling api history must not include web RunningCodeChanged row; got %+v", apiResp.Events)
	}
}

func TestRunningCodeResolverRetryHelpers(t *testing.T) {
	pod := &corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
		ImageID: "docker-pullable://docker.io/library/nginx@sha256:" + strings.Repeat("a", 64),
	}}}}
	// Matches the reader's normalized row digest, so a cached row is found.
	if got, want := snapshotDigest(pod), "index.docker.io/library/nginx@sha256:"+strings.Repeat("a", 64); got != want {
		t.Fatalf("snapshotDigest = %q, want %q", got, want)
	}

	if !retryAlone(images.ImageSource{Unknown: &images.SourceUnknown{Reason: images.SourceUnknownBudgetExhausted}}) {
		t.Fatal("a version that ran out of time is read again on its own")
	}
	if !retryAlone(images.ImageSource{Provenance: images.ProvenanceUnreadable}) {
		t.Fatal("a version whose provenance couldn't be read and has no commit is read again")
	}
	if retryAlone(images.ImageSource{Unknown: &images.SourceUnknown{Reason: images.SourceUnknownRateLimited}}) {
		t.Fatal("a rate-limited registry is in backoff; reading again can't help")
	}
	if retryAlone(images.ImageSource{Unknown: &images.SourceUnknown{Reason: images.SourceUnknownNoMetadata}}) {
		t.Fatal("an image with no metadata is a final answer")
	}
}

func TestTunnelModeTreatsRegistryPolicyAsShared(t *testing.T) {
	host := newWorkloadSourceTestRegistry(t, nil)
	digest := pushTestOCIImage(t, host, "acme/tunnel", "v1", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/tunnel",
		"org.opencontainers.image.revision": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})
	secret := makeDockerConfigSecret("prod", "regcred", host, "user", "pass")
	dep, rs, pod := makeTestDeploymentAndPod("prod", "api", host+"/acme/tunnel:v1", digest, "node-1")
	pod.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "regcred"}}
	initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, rs, pod, secret), nil)
	cache := k8s.GetResourceCache()

	srv := &Server{
		listenAddress:   "127.0.0.1",
		cloudConnectCfg: CloudConnectConfig{CloudTunnelConfigured: true},
	}

	if !srv.sharedListener() {
		t.Fatal("CloudTunnelConfigured on 127.0.0.1 must be treated as shared")
	}

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/workloads/deployments/prod/api/source", nil)
	if access := srv.workloadSourceRegistryAccess(req, cache, pod); access.RadarCredentials {
		t.Fatal("workloadSourceRegistryAccess must disable RadarCredentials when CloudTunnelConfigured is true")
	} else if len(access.PullSecrets) != 1 || access.PullSecrets[0].Name != "regcred" {
		t.Fatalf("workloadSourceRegistryAccess pull secrets = %+v, want [regcred]", access.PullSecrets)
	}
	if access := srv.registryAccess(req, cache, pod); access.RadarCredentials {
		t.Fatal("registryAccess must disable RadarCredentials when CloudTunnelConfigured is true")
	}

	var mcpPolicy WorkloadSourcePolicy
	srv.wrapMCPHandler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		mcpPolicy, _ = WorkloadSourcePolicyFromContext(r.Context())
	})).ServeHTTP(httptest.NewRecorder(), req)
	if !mcpPolicy.SharedListener {
		t.Fatal("wrapMCPHandler must advertise SharedListener when CloudTunnelConfigured is true")
	}

	// Strict address policy blocks loopback registry reads on /source and the
	// background resolver when using the real guarded transport.
	prevTransport := images.SetTestRegistryTransport(nil)
	t.Cleanup(func() { images.SetTestRegistryTransport(prevTransport) })

	rec := httptest.NewRecorder()
	newUnauthWorkloadSourceRouter(srv).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/source status = %d body = %s", rec.Code, rec.Body.String())
	}
	var got WorkloadSourceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Images) != 1 || got.Images[0].Unknown == nil || got.Images[0].Unknown.Reason != images.SourceUnknownBlocked {
		t.Fatalf("/source images = %+v, want registry_blocked under strict tunnel policy", got.Images)
	}

	// Background resolver and cached-source sibling use the same shared/strict policy.
	if access := backgroundRegistryAccess(false, false, srv.sharedListener(), cache, pod); access.RadarCredentials {
		t.Fatal("backgroundRegistryAccess must disable RadarCredentials in tunnel mode")
	}
	resolver := newRunningCodeSourceResolver(false, false, srv.sharedListener())
	sides, err := resolver(context.Background(), k8s.RunningCodeJob{
		Root:      k8s.RunningCodeRoot{Kind: "Deployment", Namespace: "prod", Name: "api"},
		Container: "app",
		NewDigest: digest,
		Snapshots: map[string]*corev1.Pod{digest: pod},
		Cache:     cache,
	})
	if err != nil {
		t.Fatalf("resolver: %v", err)
	}
	if side, ok := sides[digest]; !ok || side.Unknown != images.SourceUnknownBlocked {
		t.Fatalf("background resolver side = %+v (ok=%v), want registry_blocked", side, ok)
	}

	// Cached-source sibling uses strict/pull-secret policy, not ambient/non-strict.
	images.SetTestRegistryTransport(prevTransport)
	localResolver := newRunningCodeSourceResolver(false, false, false)
	if _, err := localResolver(context.Background(), k8s.RunningCodeJob{
		Root:      k8s.RunningCodeRoot{Kind: "Deployment", Namespace: "prod", Name: "api"},
		Container: "app",
		NewDigest: digest,
		Snapshots: map[string]*corev1.Pod{digest: pod},
		Cache:     cache,
	}); err != nil {
		t.Fatalf("localResolver: %v", err)
	}
	cachedSource := newRunningCodeCachedSource(false, false, srv.sharedListener())
	if _, ok := cachedSource(context.Background(), cache, "prod", &pod.Spec, digest); ok {
		t.Fatal("cached-source under tunnel mode must not hit non-strict ambient cache entry")
	}

	// An unauthenticated loopback host check on a local (non-tunnel) request still rejects non-loopback Host.
	localNonLoopbackHost := httptest.NewRequest(http.MethodGet, "http://10.0.0.1/api/workloads/deployments/prod/api/source", nil)
	localNonLoopbackHost.Host = "10.0.0.1"
	hostRec := httptest.NewRecorder()
	srv.protectUnauthenticatedHost(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(hostRec, localNonLoopbackHost)
	if hostRec.Code != http.StatusForbidden {
		t.Fatalf("local non-loopback Host status = %d, want 403", hostRec.Code)
	}

	// Authenticated tunnel request on a loopback server without CloudTunnelConfigured set also enforces shared/strict.
	plainLoopback := &Server{listenAddress: "127.0.0.1"}
	var tunnelAccess images.RegistryAccess
	cloud.AuthenticatedTunnelHandler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		tunnelAccess = plainLoopback.workloadSourceRegistryAccess(r, cache, pod)
	})).ServeHTTP(httptest.NewRecorder(), req)
	if tunnelAccess.RadarCredentials {
		t.Fatal("authenticated tunnel request must disable RadarCredentials without user")
	}
	_ = runtime.Object(dep)
}

func pushTestMultiArchIndex(t *testing.T, host, repo, tag string, amdLabels, armLabels map[string]string) string {
	t.Helper()
	makeChild := func(arch string, labels map[string]string) v1.Image {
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
		cfg.Architecture = arch
		cfg.Created = v1.Time{Time: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
		cfg.Config.Labels = labels
		img, err = mutate.ConfigFile(img, cfg)
		if err != nil {
			t.Fatalf("mutate.ConfigFile: %v", err)
		}
		return mutate.MediaType(img, ggcrtypes.OCIManifestSchema1)
	}
	amdImg := makeChild("amd64", amdLabels)
	armImg := makeChild("arm64", armLabels)
	idx := mutate.AppendManifests(
		mutate.IndexMediaType(empty.Index, ggcrtypes.OCIImageIndex),
		mutate.IndexAddendum{
			Add:        amdImg,
			Descriptor: v1.Descriptor{MediaType: ggcrtypes.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}},
		},
		mutate.IndexAddendum{
			Add:        armImg,
			Descriptor: v1.Descriptor{MediaType: ggcrtypes.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}},
		},
	)
	ref, err := name.ParseReference(host+"/"+repo+":"+tag, name.Insecure)
	if err != nil {
		t.Fatalf("ParseReference: %v", err)
	}
	if err := remote.WriteIndex(ref, idx); err != nil {
		t.Fatalf("remote.WriteIndex: %v", err)
	}
	d, err := idx.Digest()
	if err != nil {
		t.Fatalf("idx.Digest: %v", err)
	}
	return host + "/" + repo + "@" + d.String()
}

func TestRunningCodeResolver_PlatformIndependentHistoryOnly(t *testing.T) {
	host := newWorkloadSourceTestRegistry(t, nil)

	revA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	revB := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	revSame := "cccccccccccccccccccccccccccccccccccccccc"

	disagreeDigest := pushTestMultiArchIndex(t, host, "acme/multi-disagree", "v1",
		map[string]string{"org.opencontainers.image.source": "https://github.com/acme/api", "org.opencontainers.image.revision": revA},
		map[string]string{"org.opencontainers.image.source": "https://github.com/acme/api", "org.opencontainers.image.revision": revB},
	)
	agreeDigest := pushTestMultiArchIndex(t, host, "acme/multi-agree", "v2",
		map[string]string{"org.opencontainers.image.source": "https://github.com/acme/api", "org.opencontainers.image.revision": revSame},
		map[string]string{"org.opencontainers.image.source": "https://github.com/acme/api", "org.opencontainers.image.revision": revSame},
	)

	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-amd64"},
		Status:     corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{OperatingSystem: "linux", Architecture: "amd64"}},
	}
	useTestResourceCache(t, fake.NewClientset(node))
	cache := k8s.GetResourceCache()

	makeSnap := func(podName, image, digest string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: podName},
			Spec: corev1.PodSpec{
				NodeName:   "node-amd64",
				Containers: []corev1.Container{{Name: "api", Image: image}},
			},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:    "api",
					Image:   image,
					ImageID: "docker-pullable://" + digest,
					State:   corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
				}},
			},
		}
	}

	resolver := newRunningCodeSourceResolver(false, false, false)
	sides, err := resolver(context.Background(), k8s.RunningCodeJob{
		Cache:      cache,
		Root:       k8s.RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "api", UID: "dep-1"},
		Container:  "api",
		OldDigests: []string{disagreeDigest},
		NewDigest:  agreeDigest,
		Images: map[string]string{
			disagreeDigest: host + "/acme/multi-disagree:v1",
			agreeDigest:    host + "/acme/multi-agree:v2",
		},
		Snapshots: map[string]*corev1.Pod{
			disagreeDigest: makeSnap("api-1", host+"/acme/multi-disagree:v1", disagreeDigest),
			agreeDigest:    makeSnap("api-2", host+"/acme/multi-agree:v2", agreeDigest),
		},
		ObservedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("resolver error: %v", err)
	}

	disagree := sides[disagreeDigest]
	if disagree.Revision != nil || disagree.Repository != nil || disagree.Unknown != images.SourceUnknownPlatformUnknown {
		t.Fatalf("disagreeing multi-arch index must store platform_unknown without commit, got %+v", disagree)
	}

	agree := sides[agreeDigest]
	if agree.Revision == nil || agree.Revision.Value != revSame || agree.Unknown != "" {
		t.Fatalf("agreeing multi-arch index should resolve commit %s, got %+v", revSame, agree)
	}

	// Even after a Node-aware /source read caches the amd64 child of disagreeDigest,
	// CachedSource for rebuilt history must not expose that platform-specific child.
	_ = images.DefaultSourceReader(false).Read(context.Background(), images.SourceRequest{
		Pods: []*corev1.Pod{makeSnap("api-node", host+"/acme/multi-disagree:v1", disagreeDigest)},
		Platform: func(string) (v1.Platform, bool) {
			return v1.Platform{OS: "linux", Architecture: "amd64"}, true
		},
	})
	cachedSource := newRunningCodeCachedSource(false, false, false)
	if side, ok := cachedSource(context.Background(), cache, "prod", &corev1.PodSpec{}, disagreeDigest); ok {
		t.Fatalf("CachedSource must not leak a Node-platform-selected child into history, got %+v", side)
	}
	if side, ok := cachedSource(context.Background(), cache, "prod", &corev1.PodSpec{}, agreeDigest); !ok || side.Revision == nil || side.Revision.Value != revSame {
		t.Fatalf("CachedSource should still answer platform-independent agreeing index, got %+v (ok=%v)", side, ok)
	}
}
