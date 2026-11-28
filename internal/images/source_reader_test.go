package images

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/imagesource"
)

type countingRoundTripper struct {
	base   http.RoundTripper
	total  atomic.Int64
	mu     sync.Mutex
	paths  []string
	byPath map[string]int
	delay  time.Duration
	onReq  func(*http.Request)
}

func newCountingTransport(base http.RoundTripper) *countingRoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &countingRoundTripper{
		base:   base,
		byPath: make(map[string]int),
	}
}

func (c *countingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	c.total.Add(1)
	c.mu.Lock()
	c.paths = append(c.paths, req.URL.Path)
	c.byPath[req.URL.Path]++
	c.mu.Unlock()
	if c.onReq != nil {
		c.onReq(req)
	}
	if c.delay > 0 {
		timer := time.NewTimer(c.delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	}
	return c.base.RoundTrip(req)
}

func (c *countingRoundTripper) countContaining(substr string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for p, cnt := range c.byPath {
		if strings.Contains(p, substr) {
			n += cnt
		}
	}
	return n
}

func newSourceTestRegistry(t *testing.T, middleware func(http.Handler) http.Handler) (string, *countingRoundTripper) {
	t.Helper()
	var h http.Handler = registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	if middleware != nil {
		h = middleware(h)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	return host, newCountingTransport(srv.Client().Transport)
}

func newTestSourceReader(rt http.RoundTripper) *SourceReader {
	r := newSourceReader(newGuardedTransport(true), clusterKeychain)
	r.transport = rt
	return r
}

func makeImageWithConfig(t *testing.T, labels map[string]string, env []string, created time.Time) v1.Image {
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
	cfg.Config.Labels = labels
	cfg.Config.Env = env
	if !created.IsZero() {
		cfg.Created = v1.Time{Time: created}
	}
	img, err = mutate.ConfigFile(img, cfg)
	if err != nil {
		t.Fatalf("mutate.ConfigFile: %v", err)
	}
	return mutate.MediaType(img, types.OCIManifestSchema1)
}

func pushSingleImage(t *testing.T, host, repo, tag string, img v1.Image) (digestRef string, childDigest v1.Hash) {
	t.Helper()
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
	return host + "/" + repo + "@" + d.String(), d
}

func buildAttestationManifest(t *testing.T, layers ...mutate.Addendum) v1.Image {
	t.Helper()
	base := mutate.MediaType(empty.Image, types.OCIManifestSchema1)
	att, err := mutate.Append(base, layers...)
	if err != nil {
		t.Fatalf("mutate.Append attestation: %v", err)
	}
	return att
}

func loadRadarProvenanceForDigest(t *testing.T, childDigest v1.Hash) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "radar-provenance-v1.intoto.json"))
	if err != nil {
		t.Fatalf("read provenance fixture: %v", err)
	}
	const fixtureDigest = "6a0c6c3e4896d75e65b9668e2cc20e231cec6cb8634d42db3af076ae1c84c1bd"
	return bytes.ReplaceAll(raw, []byte(fixtureDigest), []byte(childDigest.Hex))
}

func pushIndexWithAttestation(t *testing.T, host, repo, tag string, child v1.Image, att v1.Image) (indexDigestRef string, childDigestRef string, childDigest v1.Hash) {
	t.Helper()
	d, err := child.Digest()
	if err != nil {
		t.Fatalf("child.Digest: %v", err)
	}
	addenda := []mutate.IndexAddendum{
		{
			Add: child,
			Descriptor: v1.Descriptor{
				MediaType: types.OCIManifestSchema1,
				Platform:  &v1.Platform{OS: "linux", Architecture: "amd64"},
			},
		},
	}
	if att != nil {
		addenda = append(addenda, mutate.IndexAddendum{
			Add: att,
			Descriptor: v1.Descriptor{
				MediaType: types.OCIManifestSchema1,
				Platform:  &v1.Platform{OS: "unknown", Architecture: "unknown"},
				Annotations: map[string]string{
					"vnd.docker.reference.digest": d.String(),
					"vnd.docker.reference.type":   "attestation-manifest",
				},
			},
		})
	}
	idx := mutate.AppendManifests(mutate.IndexMediaType(empty.Index, types.OCIImageIndex), addenda...)
	ref, err := name.ParseReference(host+"/"+repo+":"+tag, name.Insecure)
	if err != nil {
		t.Fatalf("ParseReference: %v", err)
	}
	if err := remote.WriteIndex(ref, idx); err != nil {
		t.Fatalf("remote.WriteIndex: %v", err)
	}
	idxDigest, err := idx.Digest()
	if err != nil {
		t.Fatalf("idx.Digest: %v", err)
	}
	return host + "/" + repo + "@" + idxDigest.String(), host + "/" + repo + "@" + d.String(), d
}

func makePod(ns, name, node, containerName, specImage, imageID string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: corev1.PodSpec{
			NodeName: node,
			Containers: []corev1.Container{
				{Name: containerName, Image: specImage},
			},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name:    containerName,
					Image:   specImage,
					ImageID: imageID,
					State:   corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
				},
			},
		},
	}
}

func amd64Platform(string) (v1.Platform, bool) {
	return v1.Platform{OS: "linux", Architecture: "amd64"}, true
}

func makeDockerPullSecret(ns, secretName, uid, rv, registryHost, user, pass string) *corev1.Secret {
	cfg := DockerConfigJSON{
		Auths: map[string]DockerConfigEntry{
			registryHost: {Username: user, Password: pass},
		},
	}
	raw, _ := json.Marshal(cfg)
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       ns,
			Name:            secretName,
			UID:             k8stypes.UID(uid),
			ResourceVersion: rv,
		},
		Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{
			corev1.DockerConfigJsonKey: raw,
		},
	}
}

func TestSourceReader_LabelsOnly(t *testing.T) {
	host, rt := newSourceTestRegistry(t, nil)
	img := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/api.git",
		"org.opencontainers.image.revision": "abcdef1234567890abcdef1234567890abcdef12",
		"com.example.unrelated":             "should-not-be-cached",
	}, []string{
		"SECRET_API_KEY=super-secret-value",
		"DD_GIT_REPOSITORY_URL=https://github.com/acme/api",
	}, time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))

	indexDigest, _, _ := pushIndexWithAttestation(t, host, "team/api", "v1", img, nil)

	reader := newTestSourceReader(rt)
	pod := makePod("default", "api-1", "node-1", "api", host+"/team/api:v1", "docker-pullable://"+indexDigest)

	got := reader.Read(context.Background(), SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
	})
	if len(got) != 1 {
		t.Fatalf("got %d rows, want 1: %+v", len(got), got)
	}
	row := got[0]
	if row.Container != "api" || row.Kind != ContainerKindContainer || row.Pods != 1 {
		t.Fatalf("unexpected row metadata: %+v", row)
	}
	if row.Digest != indexDigest {
		t.Fatalf("Digest = %q, want %q", row.Digest, indexDigest)
	}
	if row.Platform != "linux/amd64" || row.PlatformAssumed {
		t.Fatalf("Platform = %q assumed=%v", row.Platform, row.PlatformAssumed)
	}
	if row.Provenance != ProvenanceNone {
		t.Fatalf("Provenance = %q, want %q", row.Provenance, ProvenanceNone)
	}
	if row.Unknown != nil {
		t.Fatalf("Unknown = %+v, want nil", row.Unknown)
	}
	if row.Source.Repository == nil || row.Source.Repository.Value != "https://github.com/acme/api" || row.Source.Repository.Origin != imagesource.OriginOCILabel {
		t.Fatalf("Repository = %+v", row.Source.Repository)
	}
	if row.Source.Revision == nil || row.Source.Revision.Value != "abcdef1234567890abcdef1234567890abcdef12" || row.Source.Revision.Origin != imagesource.OriginOCILabel {
		t.Fatalf("Revision = %+v", row.Source.Revision)
	}

	// Verify only derived labels and DD_GIT_* env keys were stored in the cache (never secrets or arbitrary labels).
	reader.mu.Lock()
	defer reader.mu.Unlock()
	if len(reader.cache) != 1 {
		t.Fatalf("cache len = %d, want 1", len(reader.cache))
	}
	for _, el := range reader.cache {
		entry := el.Value.(*cachedSource)
		if _, leaked := entry.result.labels["com.example.unrelated"]; leaked {
			t.Fatal("unrelated label leaked into cache")
		}
		for _, env := range entry.result.imageEnv {
			if strings.Contains(env, "SECRET_API_KEY") {
				t.Fatalf("secret env var leaked into cache: %q", env)
			}
		}
	}
}

func TestSourceReader_RadarShapedIndexWithProvenance(t *testing.T) {
	host, rt := newSourceTestRegistry(t, nil)
	child := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source": "https://github.com/skyhook-io/radar",
	}, nil, time.Date(2026, 11, 28, 19, 57, 11, 0, time.UTC))
	childDigest, err := child.Digest()
	if err != nil {
		t.Fatal(err)
	}
	provJSON := loadRadarProvenanceForDigest(t, childDigest)
	provLayer := static.NewLayer(provJSON, types.MediaType("application/vnd.in-toto+json"))
	att := buildAttestationManifest(t, mutate.Addendum{
		Layer:     provLayer,
		MediaType: types.MediaType("application/vnd.in-toto+json"),
		Annotations: map[string]string{
			"in-toto.io/predicate-type": "https://slsa.dev/provenance/v1",
		},
	})

	indexDigest, _, _ := pushIndexWithAttestation(t, host, "skyhook-io/radar", "1.22.1", child, att)

	// Exercise the SetTestRegistryTransport hook as well.
	prev := SetTestRegistryTransport(rt)
	t.Cleanup(func() { SetTestRegistryTransport(prev) })
	reader := newSourceReader(newGuardedTransport(true), clusterKeychain)

	pod := makePod("radar", "radar-0", "node-1", "radar", host+"/skyhook-io/radar:1.22.1", indexDigest)
	got := reader.Read(context.Background(), SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
	})
	if len(got) != 1 {
		t.Fatalf("got %d rows, want 1", len(got))
	}
	row := got[0]
	if row.Provenance != ProvenanceRead {
		t.Fatalf("Provenance = %q, want %q", row.Provenance, ProvenanceRead)
	}
	if row.Unknown != nil {
		t.Fatalf("Unknown = %+v, want nil", row.Unknown)
	}
	if row.Source.Repository == nil || row.Source.Repository.Value != "https://github.com/skyhook-io/radar" || row.Source.Repository.Origin != imagesource.OriginProvenance {
		t.Fatalf("Repository = %+v, want provenance skyhook-io/radar", row.Source.Repository)
	}
	if row.Source.Revision == nil || row.Source.Revision.Value != "fcfc5a7ea5eb4e0aea98f0f8f8724af43e2baf71" || row.Source.Revision.Origin != imagesource.OriginProvenance {
		t.Fatalf("Revision = %+v, want provenance fcfc5a7...", row.Source.Revision)
	}
}

func TestSourceReader_ChildDigestRecordedNoIndex(t *testing.T) {
	host, rt := newSourceTestRegistry(t, nil)
	child := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/skyhook-io/radar",
		"org.opencontainers.image.revision": "fcfc5a7ea5eb4e0aea98f0f8f8724af43e2baf71",
	}, nil, time.Time{})
	childDigest, err := child.Digest()
	if err != nil {
		t.Fatal(err)
	}
	provLayer := static.NewLayer(loadRadarProvenanceForDigest(t, childDigest), types.MediaType("application/vnd.in-toto+json"))
	att := buildAttestationManifest(t, mutate.Addendum{
		Layer:     provLayer,
		MediaType: types.MediaType("application/vnd.in-toto+json"),
		Annotations: map[string]string{
			"in-toto.io/predicate-type": "https://slsa.dev/provenance/v1",
		},
	})

	_, childDigestRef, _ := pushIndexWithAttestation(t, host, "skyhook-io/radar", "1.22.1", child, att)

	reader := newTestSourceReader(rt)
	// Pod records the single-platform child digest, NOT the index digest.
	pod := makePod("radar", "radar-0", "node-1", "radar", host+"/skyhook-io/radar:1.22.1", childDigestRef)
	got := reader.Read(context.Background(), SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
	})
	if len(got) != 1 {
		t.Fatalf("got %d rows, want 1", len(got))
	}
	row := got[0]
	if row.Provenance != ProvenanceNoIndex {
		t.Fatalf("Provenance = %q, want %q", row.Provenance, ProvenanceNoIndex)
	}
	if row.Unknown != nil {
		t.Fatalf("Unknown = %+v, want nil", row.Unknown)
	}
	if row.Source.Revision == nil || row.Source.Revision.Origin != imagesource.OriginOCILabel {
		t.Fatalf("Revision = %+v, want oci-label", row.Source.Revision)
	}
	// Must never resolve the mutable tag (:1.22.1) to go hunting for an index.
	if n := rt.countContaining("/manifests/1.22.1"); n != 0 {
		t.Fatalf("tag manifest was fetched %d times, want 0", n)
	}
}

func TestSourceReader_SkipsHugeSBOMLayer(t *testing.T) {
	host, rt := newSourceTestRegistry(t, nil)
	child := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source": "https://github.com/skyhook-io/radar",
	}, nil, time.Time{})
	childDigest, err := child.Digest()
	if err != nil {
		t.Fatal(err)
	}

	// Huge 2 MiB SBOM layer (bigger than MaxProvenanceBytes) alongside the provenance layer.
	sbomBytes := bytes.Repeat([]byte(`{"spdxVersion":"SPDX-2.3"}`), (2<<20)/26+1)
	sbomLayer := static.NewLayer(sbomBytes, types.MediaType("application/vnd.in-toto+json"))
	sbomDigest, err := sbomLayer.Digest()
	if err != nil {
		t.Fatal(err)
	}

	provLayer := static.NewLayer(loadRadarProvenanceForDigest(t, childDigest), types.MediaType("application/vnd.in-toto+json"))
	provDigest, err := provLayer.Digest()
	if err != nil {
		t.Fatal(err)
	}

	att := buildAttestationManifest(t,
		mutate.Addendum{
			Layer:     sbomLayer,
			MediaType: types.MediaType("application/vnd.in-toto+json"),
			Annotations: map[string]string{
				"in-toto.io/predicate-type": "https://spdx.dev/Document",
			},
		},
		mutate.Addendum{
			Layer:     provLayer,
			MediaType: types.MediaType("application/vnd.in-toto+json"),
			Annotations: map[string]string{
				"in-toto.io/predicate-type": "https://slsa.dev/provenance/v1",
			},
		},
	)

	indexDigest, _, _ := pushIndexWithAttestation(t, host, "skyhook-io/radar", "sbom", child, att)

	reader := newTestSourceReader(rt)
	pod := makePod("radar", "radar-0", "node-1", "radar", host+"/skyhook-io/radar:sbom", indexDigest)
	got := reader.Read(context.Background(), SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
	})
	if len(got) != 1 {
		t.Fatalf("got %d rows, want 1", len(got))
	}
	if got[0].Provenance != ProvenanceRead {
		t.Fatalf("Provenance = %q, want %q", got[0].Provenance, ProvenanceRead)
	}
	if got[0].Source.Revision == nil || got[0].Source.Revision.Origin != imagesource.OriginProvenance {
		t.Fatalf("Revision = %+v, want provenance", got[0].Source.Revision)
	}
	if sbomHits := rt.countContaining(sbomDigest.String()); sbomHits != 0 {
		t.Fatalf("SBOM layer blob was downloaded %d times, want 0", sbomHits)
	}
	if provHits := rt.countContaining(provDigest.String()); provHits != 1 {
		t.Fatalf("provenance layer blob was downloaded %d times, want 1", provHits)
	}
}

func TestSourceReader_PrivateRepoAuthAndCacheIsolation(t *testing.T) {
	const (
		wantUser = "deploy-bot"
		wantPass = "s3cr3t-token"
	)
	expectedAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(wantUser+":"+wantPass))

	// Allow pushes without auth during setup, then lock down reads on /v2/private/.
	var enforceAuth atomic.Bool
	host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if enforceAuth.Load() && strings.HasPrefix(r.URL.Path, "/v2/private/") {
				if r.Header.Get("Authorization") != expectedAuth {
					w.Header().Set("Www-Authenticate", `Basic realm="private-registry"`)
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"errors":[{"code":"UNAUTHORIZED","message":"authentication required"}]}`))
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	})

	img := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/private-svc",
		"org.opencontainers.image.revision": "deadbeef1234567",
	}, nil, time.Time{})
	digestRef, _ := pushSingleImage(t, host, "private/svc", "v1", img)
	enforceAuth.Store(true)

	reader := newTestSourceReader(rt)
	pod := makePod("team", "svc-1", "node-1", "svc", host+"/private/svc:v1", digestRef)
	pullSecret := makeDockerPullSecret("team", "regcred", "uid-1", "rv-1", host, wantUser, wantPass)

	// 1. Caller without credentials gets registry_auth_required.
	unauth := reader.Read(context.Background(), SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
		Access:   func(*corev1.Pod) RegistryAccess { return RegistryAccess{} },
	})
	if len(unauth) != 1 || unauth[0].Unknown == nil || unauth[0].Unknown.Reason != SourceUnknownAuthRequired {
		t.Fatalf("unauthenticated read = %+v, want %s", unauth, SourceUnknownAuthRequired)
	}
	if unauth[0].Source.Repository != nil || unauth[0].Source.Revision != nil {
		t.Fatalf("unauthenticated read leaked source: %+v", unauth[0].Source)
	}

	// 2. Caller with the allowed pull secret reads the private image.
	authed := reader.Read(context.Background(), SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
		Access: func(*corev1.Pod) RegistryAccess {
			return RegistryAccess{PullSecrets: []*corev1.Secret{pullSecret}}
		},
	})
	if len(authed) != 1 || authed[0].Unknown != nil {
		t.Fatalf("authenticated read = %+v, want success", authed)
	}
	if authed[0].Source.Repository == nil || authed[0].Source.Repository.Value != "https://github.com/acme/private-svc" {
		t.Fatalf("Repository = %+v", authed[0].Source.Repository)
	}
	if authed[0].Source.Revision == nil || authed[0].Source.Revision.Value != "deadbeef1234567" {
		t.Fatalf("Revision = %+v", authed[0].Source.Revision)
	}

	// 3. Second Read for the same authorized caller hits cache: ZERO new registry requests.
	beforeSecond := rt.total.Load()
	second := reader.Read(context.Background(), SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
		Access: func(*corev1.Pod) RegistryAccess {
			return RegistryAccess{PullSecrets: []*corev1.Secret{pullSecret}}
		},
	})
	if rt.total.Load() != beforeSecond {
		t.Fatalf("second Read made %d registry requests, want 0", rt.total.Load()-beforeSecond)
	}
	if len(second) != 1 || second[0].Source.Revision == nil || second[0].Source.Revision.Value != "deadbeef1234567" {
		t.Fatalf("cached second Read = %+v", second)
	}

	// 4. Caller WITHOUT the secret must NEVER receive the cached credentialed result.
	unauthAfter := reader.Read(context.Background(), SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
		Access:   func(*corev1.Pod) RegistryAccess { return RegistryAccess{} },
	})
	if len(unauthAfter) != 1 || unauthAfter[0].Unknown == nil || unauthAfter[0].Unknown.Reason != SourceUnknownAuthRequired {
		t.Fatalf("unauthenticated caller after cached private read = %+v, want %s", unauthAfter, SourceUnknownAuthRequired)
	}
	if unauthAfter[0].Source.Repository != nil || unauthAfter[0].Source.Revision != nil {
		t.Fatalf("cached private source leaked to caller without secret: %+v", unauthAfter[0].Source)
	}
}

func TestSourceReader_PublicCacheZeroRequestsOnSecondRead(t *testing.T) {
	host, rt := newSourceTestRegistry(t, nil)
	img := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/public",
		"org.opencontainers.image.revision": "1234abc",
	}, nil, time.Time{})
	digestRef, _ := pushSingleImage(t, host, "public/app", "v1", img)

	reader := newTestSourceReader(rt)
	pod := makePod("default", "pub-1", "node-1", "app", host+"/public/app:v1", digestRef)

	first := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: amd64Platform})
	if len(first) != 1 || first[0].Unknown != nil {
		t.Fatalf("first Read = %+v", first)
	}
	hitsAfterFirst := rt.total.Load()
	if hitsAfterFirst == 0 {
		t.Fatal("expected registry requests on first Read")
	}

	second := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: amd64Platform})
	if rt.total.Load() != hitsAfterFirst {
		t.Fatalf("second Read made %d registry requests, want 0", rt.total.Load()-hitsAfterFirst)
	}
	if len(second) != 1 || second[0].Source.Revision == nil || second[0].Source.Revision.Value != "1234abc" {
		t.Fatalf("second Read = %+v", second)
	}
}

func TestSourceReader_FilteringAndRolloutGrouping(t *testing.T) {
	host, rt := newSourceTestRegistry(t, nil)
	imgA := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/web",
		"org.opencontainers.image.revision": "aaaaaaa",
	}, nil, time.Time{})
	imgB := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/web",
		"org.opencontainers.image.revision": "bbbbbbb",
	}, nil, time.Time{})
	digestA, _ := pushSingleImage(t, host, "team/web", "v1", imgA)
	digestB, _ := pushSingleImage(t, host, "team/web", "v2", imgB)

	now := metav1.Now()
	terminating := makePod("prod", "web-term", "node-1", "web", host+"/team/web:v1", digestA)
	terminating.DeletionTimestamp = &now
	succeeded := makePod("prod", "web-done", "node-1", "web", host+"/team/web:v1", digestA)
	succeeded.Status.Phase = corev1.PodSucceeded
	failed := makePod("prod", "web-fail", "node-1", "web", host+"/team/web:v1", digestA)
	failed.Status.Phase = corev1.PodFailed

	pods := []*corev1.Pod{
		makePod("prod", "web-a1", "node-1", "web", host+"/team/web:v1", digestA),
		makePod("prod", "web-a2", "node-1", "web", host+"/team/web:v1", digestA),
		makePod("prod", "web-a3", "node-1", "web", host+"/team/web:v1", digestA),
		makePod("prod", "web-b1", "node-1", "web", host+"/team/web:v2", digestB),
		makePod("prod", "web-b2", "node-1", "web", host+"/team/web:v2", digestB),
		terminating,
		succeeded,
		failed,
	}

	reader := newTestSourceReader(rt)
	got := reader.Read(context.Background(), SourceRequest{
		Pods:     pods,
		Platform: amd64Platform,
	})
	if len(got) != 2 {
		t.Fatalf("got %d rows, want 2 (rollout split): %+v", len(got), got)
	}
	// Sorted by descending pod count within same container name.
	if got[0].Pods != 3 || got[0].Digest != digestA || got[0].Source.Revision.Value != "aaaaaaa" {
		t.Fatalf("row[0] = %+v, want 3 pods on digestA", got[0])
	}
	if got[1].Pods != 2 || got[1].Digest != digestB || got[1].Source.Revision.Value != "bbbbbbb" {
		t.Fatalf("row[1] = %+v, want 2 pods on digestB", got[1])
	}
}

func TestSourceReader_ContainerKinds(t *testing.T) {
	host, rt := newSourceTestRegistry(t, nil)
	img := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/svc",
		"org.opencontainers.image.revision": "cafe123",
	}, nil, time.Time{})
	digestRef, _ := pushSingleImage(t, host, "team/svc", "v1", img)

	always := corev1.ContainerRestartPolicyAlways
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "svc-1"},
		Spec: corev1.PodSpec{
			NodeName: "node-1",
			Containers: []corev1.Container{
				{Name: "app", Image: host + "/team/svc:v1"},
			},
			InitContainers: []corev1.Container{
				{Name: "done-init", Image: host + "/team/svc:v1"},
				{Name: "running-init", Image: host + "/team/svc:v1"},
				{Name: "envoy", Image: host + "/team/svc:v1", RestartPolicy: &always},
			},
			EphemeralContainers: []corev1.EphemeralContainer{
				{EphemeralContainerCommon: corev1.EphemeralContainerCommon{Name: "debug-live", Image: host + "/team/svc:v1"}},
				{EphemeralContainerCommon: corev1.EphemeralContainerCommon{Name: "debug-done", Image: host + "/team/svc:v1"}},
			},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{
				{Name: "app", ImageID: digestRef, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
			},
			InitContainerStatuses: []corev1.ContainerStatus{
				{Name: "done-init", ImageID: digestRef, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}}},
				{Name: "running-init", ImageID: digestRef, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
				{Name: "envoy", ImageID: digestRef, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
			},
			EphemeralContainerStatuses: []corev1.ContainerStatus{
				{Name: "debug-live", ImageID: digestRef, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
				{Name: "debug-done", ImageID: digestRef, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}}},
			},
		},
	}

	reader := newTestSourceReader(rt)
	got := reader.Read(context.Background(), SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
	})
	want := map[string]ContainerKind{
		"app":          ContainerKindContainer,
		"envoy":        ContainerKindSidecar,
		"running-init": ContainerKindInit,
		"debug-live":   ContainerKindEphemeral,
	}
	if len(got) != len(want) {
		t.Fatalf("got %d rows (%+v), want %d", len(got), got, len(want))
	}
	for _, row := range got {
		if wantKind, ok := want[row.Container]; !ok || row.Kind != wantKind {
			t.Fatalf("unexpected container %q kind %q", row.Container, row.Kind)
		}
	}
}

func TestSourceReader_PodEnvDDGitAndDisagreement(t *testing.T) {
	host, rt := newSourceTestRegistry(t, nil)
	// Image with no labels so pod env is the sole source of metadata.
	img := makeImageWithConfig(t, nil, nil, time.Time{})
	digestRef, _ := pushSingleImage(t, host, "team/envapp", "v1", img)

	pod1 := makePod("prod", "env-1", "node-1", "app", host+"/team/envapp:v1", digestRef)
	pod1.Spec.Containers[0].Env = []corev1.EnvVar{
		{Name: "DD_GIT_REPOSITORY_URL", Value: "https://github.com/acme/envapp"},
		{Name: "DD_GIT_COMMIT_SHA", Value: "feed123"},
		// valueFrom must be ignored.
		{Name: "DD_GIT_COMMIT_SHA", Value: "should-ignore", ValueFrom: &corev1.EnvVarSource{
			FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"},
		}},
	}
	pod2 := makePod("prod", "env-2", "node-1", "app", host+"/team/envapp:v1", digestRef)
	pod2.Spec.Containers[0].Env = []corev1.EnvVar{
		{Name: "DD_GIT_REPOSITORY_URL", Value: "https://github.com/acme/envapp"},
		{Name: "DD_GIT_COMMIT_SHA", Value: "feed123"},
	}

	reader := newTestSourceReader(rt)
	got := reader.Read(context.Background(), SourceRequest{
		Pods:     []*corev1.Pod{pod1, pod2},
		Platform: amd64Platform,
	})
	if len(got) != 1 || got[0].Unknown != nil {
		t.Fatalf("agreeing pod env = %+v", got)
	}
	if got[0].Source.Repository == nil || got[0].Source.Repository.Origin != imagesource.OriginPodEnv || got[0].Source.Repository.Value != "https://github.com/acme/envapp" {
		t.Fatalf("Repository = %+v", got[0].Source.Repository)
	}
	if got[0].Source.Revision == nil || got[0].Source.Revision.Origin != imagesource.OriginPodEnv || got[0].Source.Revision.Value != "feed123" {
		t.Fatalf("Revision = %+v", got[0].Source.Revision)
	}

	// Disagreeing Pods in the same group: pass no PodEnv and report no_source_metadata.
	pod3 := makePod("prod", "env-3", "node-1", "app", host+"/team/envapp:v1", digestRef)
	pod3.Spec.Containers[0].Env = []corev1.EnvVar{
		{Name: "DD_GIT_REPOSITORY_URL", Value: "https://github.com/acme/envapp"},
		{Name: "DD_GIT_COMMIT_SHA", Value: "baad999"},
	}
	disagree := reader.Read(context.Background(), SourceRequest{
		Pods:     []*corev1.Pod{pod1, pod3},
		Platform: amd64Platform,
	})
	if len(disagree) != 1 {
		t.Fatalf("disagreeing pod env rows = %d, want 1", len(disagree))
	}
	if disagree[0].Source.Repository != nil || disagree[0].Source.Revision != nil {
		t.Fatalf("disagreeing pod env should be omitted, got %+v", disagree[0].Source)
	}
	if disagree[0].Unknown == nil || disagree[0].Unknown.Reason != SourceUnknownNoMetadata {
		t.Fatalf("Unknown = %+v, want %s", disagree[0].Unknown, SourceUnknownNoMetadata)
	}
}

func TestSourceReader_ImageIdentityUnknown(t *testing.T) {
	_, rt := newSourceTestRegistry(t, nil)
	reader := newTestSourceReader(rt)

	// Bare sha256 imageID (node-loaded image, no registry digest).
	pod := makePod("default", "local-1", "node-1", "app", "local/app:dev", "sha256:"+strings.Repeat("a", 64))
	got := reader.Read(context.Background(), SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
	})
	if len(got) != 1 {
		t.Fatalf("got %d rows, want 1", len(got))
	}
	row := got[0]
	if row.Digest != "" {
		t.Fatalf("Digest = %q, want empty", row.Digest)
	}
	if row.Provenance != ProvenanceNotChecked {
		t.Fatalf("Provenance = %q, want %q", row.Provenance, ProvenanceNotChecked)
	}
	if row.Unknown == nil || row.Unknown.Reason != SourceUnknownIdentityUnknown {
		t.Fatalf("Unknown = %+v, want %s", row.Unknown, SourceUnknownIdentityUnknown)
	}
	if rt.total.Load() != 0 {
		t.Fatalf("made %d registry requests for node-loaded image, want 0", rt.total.Load())
	}
}

func TestSourceReader_BudgetExhaustedSlowRegistry(t *testing.T) {
	host, rt := newSourceTestRegistry(t, nil)
	img := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source": "https://github.com/acme/slow",
	}, nil, time.Time{})
	digestRef, _ := pushSingleImage(t, host, "team/slow", "v1", img)

	// Introduce artificial latency larger than the test read budget.
	rt.delay = 400 * time.Millisecond

	reader := newTestSourceReader(rt)
	reader.readBudget = 60 * time.Millisecond
	reader.fetchTimeout = 60 * time.Millisecond

	pod := makePod("default", "slow-1", "node-1", "app", host+"/team/slow:v1", digestRef)
	start := time.Now()
	got := reader.Read(context.Background(), SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
	})
	elapsed := time.Since(start)
	if elapsed > 350*time.Millisecond {
		t.Fatalf("Read took %v, expected prompt budget cutoff", elapsed)
	}
	if len(got) != 1 {
		t.Fatalf("got %d rows, want 1", len(got))
	}
	if got[0].Unknown == nil || got[0].Unknown.Reason != SourceUnknownBudgetExhausted {
		t.Fatalf("Unknown = %+v, want %s", got[0].Unknown, SourceUnknownBudgetExhausted)
	}
	if got[0].Provenance != ProvenanceNotChecked {
		t.Fatalf("Provenance = %q, want %q", got[0].Provenance, ProvenanceNotChecked)
	}
}

func TestSourceReader_StrictGuardBlocksLoopback(t *testing.T) {
	host, _ := newSourceTestRegistry(t, nil)
	img := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source": "https://github.com/acme/loopback",
	}, nil, time.Time{})
	digestRef, _ := pushSingleImage(t, host, "team/loopback", "v1", img)

	// Ensure no test transport override is active so the real guardedTransport runs.
	prev := SetTestRegistryTransport(nil)
	t.Cleanup(func() { SetTestRegistryTransport(prev) })
	reader := newSourceReader(newGuardedTransport(true), clusterKeychain)

	pod := makePod("default", "lb-1", "node-1", "app", host+"/team/loopback:v1", digestRef)
	got := reader.Read(context.Background(), SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
	})
	if len(got) != 1 || got[0].Unknown == nil || got[0].Unknown.Reason != SourceUnknownBlocked {
		t.Fatalf("strict guard result = %+v, want %s", got, SourceUnknownBlocked)
	}
}

func TestSourceReader_RateLimitBackoff(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")

	reader := newTestSourceReader(srv.Client().Transport)
	digestRef := host + "/team/app@sha256:" + strings.Repeat("b", 64)
	pod := makePod("default", "rl-1", "node-1", "app", host+"/team/app:v1", digestRef)

	first := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: amd64Platform})
	if len(first) != 1 || first[0].Unknown == nil || first[0].Unknown.Reason != SourceUnknownRateLimited {
		t.Fatalf("first Read = %+v, want %s", first, SourceUnknownRateLimited)
	}
	hitsAfterFirst := hits.Load()

	// Second Read during backoff should not hit the registry at all.
	second := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: amd64Platform})
	if len(second) != 1 || second[0].Unknown == nil || second[0].Unknown.Reason != SourceUnknownRateLimited {
		t.Fatalf("second Read = %+v, want %s", second, SourceUnknownRateLimited)
	}
	if hits.Load() != hitsAfterFirst {
		t.Fatalf("registry hit %d more times during backoff, want 0", hits.Load()-hitsAfterFirst)
	}
}
