package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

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

		sides, err := resolver(context.Background(), job)
		if err != nil {
			t.Fatalf("resolver error: %v", err)
		}
		s1, ok := sides[digest1]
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
		s2, ok := sides[digest2]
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

		sides, err := resolver(context.Background(), job)
		if err != nil {
			t.Fatalf("resolver error: %v", err)
		}
		missing, ok := sides[missingDigest]
		if !ok {
			t.Fatalf("missing side absent from result: %+v", sides)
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
	sides, err := sharedNoAuth(context.Background(), job)
	if err != nil {
		t.Fatalf("sharedNoAuth error: %v", err)
	}
	if s := sides[digest]; s.Revision != nil || s.Unknown != images.SourceUnknownAuthRequired {
		t.Fatalf("shared listener without auth must not use Radar creds; got %+v", s)
	}

	// In-cluster without auth must NOT use Radar ambient credentials.
	inClusterNoAuth := newRunningCodeResolver(false, true, false)
	sides, err = inClusterNoAuth(context.Background(), job)
	if err != nil {
		t.Fatalf("inClusterNoAuth error: %v", err)
	}
	if s := sides[digest]; s.Revision != nil || s.Unknown != images.SourceUnknownAuthRequired {
		t.Fatalf("in-cluster without auth must not use Radar creds; got %+v", s)
	}

	// Auth enabled (even in-cluster + shared listener) MAY use Radar ambient credentials.
	authEnabled := newRunningCodeResolver(true, true, true)
	sides, err = authEnabled(context.Background(), job)
	if err != nil {
		t.Fatalf("authEnabled error: %v", err)
	}
	if s := sides[digest]; s.Unknown != "" || s.Revision == nil || s.Revision.Value != rev {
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
				NewValue: k8s.RunningCodeSide{
					Digest:     "ghcr.io/acme/web@sha256:" + strings.Repeat("b", 64),
					Repository: &imagesource.Fact{Value: "https://github.com/acme/web", Origin: imagesource.OriginOCILabel},
					Revision:   &imagesource.Fact{Value: "9e01d7a000000000000000000000000000000000", Origin: imagesource.OriginOCILabel},
					Transition: string(k8s.RunningCodeTransitionStarted),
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
	if !strings.Contains(string(rawDiff), `"transition":"started"`) {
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
