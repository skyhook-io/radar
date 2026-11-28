package images

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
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

	"github.com/google/go-containerregistry/pkg/authn"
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

type blockingKeychain struct {
	unblock <-chan struct{}
}

func (b blockingKeychain) Resolve(authn.Resource) (authn.Authenticator, error) {
	<-b.unblock
	return authn.Anonymous, nil
}

type errKeychain struct {
	err   error
	calls *atomic.Int32
}

func (e errKeychain) Resolve(authn.Resource) (authn.Authenticator, error) {
	if e.calls != nil {
		e.calls.Add(1)
	}
	return nil, e.err
}

func TestSourceReader_HungKeychainReleasesSlotsAndDoesNotStarve(t *testing.T) {
	host, rt := newSourceTestRegistry(t, nil)
	pubImg := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/public",
		"org.opencontainers.image.revision": "1111aaa",
	}, nil, time.Time{})
	pubDigest, _ := pushSingleImage(t, host, "public/ok", "v1", pubImg)

	unblock := make(chan struct{})
	t.Cleanup(func() { close(unblock) })

	reader := newSourceReader(newGuardedTransport(false), func(ctx context.Context, c credential, ref name.Reference) (authn.Keychain, string, bool) {
		if c.radar {
			return blockingKeychain{unblock: unblock}, "", true
		}
		return clusterKeychain(ctx, c, ref)
	})
	reader.transport = rt
	reader.readBudget = 60 * time.Millisecond
	reader.fetchTimeout = 60 * time.Millisecond

	// Exhaust all 4 slots (and more) with distinct images whose anonymous lookup
	// returns 404 (not pushed) and then falls through to the hung "radar" keychain.
	for i := range sourceFetchSlots + 2 {
		hungDigest := fmt.Sprintf("%s/private/hung-%d@sha256:%064x", host, i, i+1)
		pod := makePod("default", fmt.Sprintf("hung-%d", i), "node-1", "app", host+"/private/hung:v1", hungDigest)
		start := time.Now()
		got := reader.Read(context.Background(), SourceRequest{
			Pods:     []*corev1.Pod{pod},
			Platform: amd64Platform,
			Access:   func(*corev1.Pod) RegistryAccess { return RegistryAccess{RadarCredentials: true} },
		})
		if elapsed := time.Since(start); elapsed > 400*time.Millisecond {
			t.Fatalf("hung Read #%d took %v, expected prompt budget cutoff", i, elapsed)
		}
		if len(got) != 1 || got[0].Unknown == nil || got[0].Unknown.Reason != SourceUnknownBudgetExhausted {
			t.Fatalf("hung Read #%d = %+v, want %s", i, got, SourceUnknownBudgetExhausted)
		}
	}

	// Subsequent Read for a working public image must NOT be starved by wedged slots.
	reader.readBudget = 2 * time.Second
	reader.fetchTimeout = 2 * time.Second
	pubPod := makePod("default", "pub-1", "node-1", "app", host+"/public/ok:v1", pubDigest)
	got := reader.Read(context.Background(), SourceRequest{
		Pods:     []*corev1.Pod{pubPod},
		Platform: amd64Platform,
	})
	if len(got) != 1 || got[0].Unknown != nil || got[0].Source.Revision == nil || got[0].Source.Revision.Value != "1111aaa" {
		t.Fatalf("public Read after hung keychains = %+v, want success without slot starvation", got)
	}
}

func TestSourceReader_UncachedGroupDispatchCap(t *testing.T) {
	host, rt := newSourceTestRegistry(t, nil)
	reader := newTestSourceReader(rt)

	const totalGroups = maxUncachedSourceGroupsPerRead + 3
	pods := make([]*corev1.Pod, 0, totalGroups)
	for i := range totalGroups {
		img := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/many",
			"org.opencontainers.image.revision": fmt.Sprintf("%07x", 0x1000000+i),
		}, nil, time.Time{})
		digestRef, _ := pushSingleImage(t, host, fmt.Sprintf("many/app-%02d", i), "v1", img)
		pods = append(pods, makePod("default", fmt.Sprintf("pod-%02d", i), "node-1", fmt.Sprintf("c-%02d", i), host+"/many/app:v1", digestRef))
	}

	got := reader.Read(context.Background(), SourceRequest{
		Pods:     pods,
		Platform: amd64Platform,
	})
	if len(got) != totalGroups {
		t.Fatalf("got %d rows, want %d", len(got), totalGroups)
	}
	resolved, exhausted := 0, 0
	for _, row := range got {
		if row.Unknown == nil {
			resolved++
		} else if row.Unknown.Reason == SourceUnknownBudgetExhausted {
			exhausted++
		}
	}
	if resolved != maxUncachedSourceGroupsPerRead || exhausted != 3 {
		t.Fatalf("resolved=%d exhausted=%d, want %d and 3", resolved, exhausted, maxUncachedSourceGroupsPerRead)
	}

	// Second Read: the 32 cached groups do not count against the uncached cap,
	// so the remaining 3 groups now resolve cleanly too.
	got2 := reader.Read(context.Background(), SourceRequest{
		Pods:     pods,
		Platform: amd64Platform,
	})
	for _, row := range got2 {
		if row.Unknown != nil {
			t.Fatalf("second Read row %s unexpected unknown: %+v", row.Container, row.Unknown)
		}
	}
}

func TestSourceReader_ConcurrentReadsCoalesceAndCancelMidFlight(t *testing.T) {
	t.Run("two concurrent Reads coalesce to one registry fetch", func(t *testing.T) {
		var manifestHits atomic.Int32
		release := make(chan struct{})
		firstEntered := make(chan struct{}, 1)

		host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/manifests/") {
					if manifestHits.Add(1) == 1 {
						select {
						case firstEntered <- struct{}{}:
						default:
						}
						<-release
					}
				}
				next.ServeHTTP(w, r)
			})
		})
		img := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/coalesce",
			"org.opencontainers.image.revision": "abc1234",
		}, nil, time.Time{})
		digestRef, _ := pushSingleImage(t, host, "team/coalesce", "v1", img)
		manifestHits.Store(0)

		reader := newTestSourceReader(rt)
		pod := makePod("default", "p1", "node-1", "app", host+"/team/coalesce:v1", digestRef)

		var wg sync.WaitGroup
		res := make([][]ImageSource, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			res[0] = reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: amd64Platform})
		}()
		<-firstEntered
		go func() {
			defer wg.Done()
			res[1] = reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: amd64Platform})
		}()
		// Give the second caller a moment to attach to the in-flight fetch.
		time.Sleep(30 * time.Millisecond)
		close(release)
		wg.Wait()

		if manifestHits.Load() != 1 {
			t.Fatalf("manifest GET count = %d, want 1 (coalesced)", manifestHits.Load())
		}
		for i := range 2 {
			if len(res[i]) != 1 || res[i][0].Unknown != nil || res[i][0].Source.Revision.Value != "abc1234" {
				t.Fatalf("caller %d got %+v, want coalesced success", i, res[i])
			}
		}
	})

	t.Run("solo caller cancellation mid-flight returns promptly and cancels outbound request", func(t *testing.T) {
		reqStarted := make(chan struct{}, 1)
		reqCanceled := make(chan struct{}, 1)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case reqStarted <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			select {
			case reqCanceled <- struct{}{}:
			default:
			}
		}))
		defer srv.Close()
		host := strings.TrimPrefix(srv.URL, "http://")

		reader := newTestSourceReader(srv.Client().Transport)
		digestRef := host + "/team/cancel@sha256:" + strings.Repeat("c", 64)
		pod := makePod("default", "p1", "node-1", "app", host+"/team/cancel:v1", digestRef)

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan []ImageSource, 1)
		start := time.Now()
		go func() {
			done <- reader.Read(ctx, SourceRequest{Pods: []*corev1.Pod{pod}, Platform: amd64Platform})
		}()
		<-reqStarted
		cancel()

		got := <-done
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("canceled Read took %v, expected prompt return", elapsed)
		}
		if len(got) != 1 || got[0].Unknown == nil || got[0].Unknown.Reason != SourceUnknownBudgetExhausted {
			t.Fatalf("canceled Read = %+v, want %s", got, SourceUnknownBudgetExhausted)
		}
		select {
		case <-reqCanceled:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("outbound registry request was not canceled when last caller disconnected")
		}
	})
}

func TestSourceReader_HeterogeneousGroupRotatingSecretsAndPlatforms(t *testing.T) {
	t.Run("rotating pull secrets unioned across Pods in group", func(t *testing.T) {
		const wantUser, wantPass = "bot", "new-secret"
		wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(wantUser+":"+wantPass))

		var enforceAuth atomic.Bool
		host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if enforceAuth.Load() && r.Header.Get("Authorization") != wantAuth {
					w.Header().Set("Www-Authenticate", `Basic realm="rot"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				next.ServeHTTP(w, r)
			})
		})
		img := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/rot",
			"org.opencontainers.image.revision": "cafe456",
		}, nil, time.Time{})
		digestRef, _ := pushSingleImage(t, host, "private/rot", "v1", img)
		enforceAuth.Store(true)

		// api-a sorts BEFORE api-b and only has the stale secret; api-b has the new valid secret.
		podA := makePod("prod", "api-a", "node-1", "api", host+"/private/rot:v1", digestRef)
		podB := makePod("prod", "api-b", "node-1", "api", host+"/private/rot:v1", digestRef)
		oldSecret := makeDockerPullSecret("prod", "regcred-old", "uid-old", "1", host, "bot", "stale-secret")
		newSecret := makeDockerPullSecret("prod", "regcred-new", "uid-new", "2", host, wantUser, wantPass)

		reader := newTestSourceReader(rt)
		got := reader.Read(context.Background(), SourceRequest{
			Pods:     []*corev1.Pod{podA, podB},
			Platform: amd64Platform,
			Access: func(pod *corev1.Pod) RegistryAccess {
				if pod.Name == "api-a" {
					return RegistryAccess{PullSecrets: []*corev1.Secret{oldSecret}}
				}
				return RegistryAccess{PullSecrets: []*corev1.Secret{newSecret}}
			},
		})
		if len(got) != 1 || got[0].Pods != 2 || got[0].Unknown != nil ||
			got[0].Source.Revision == nil || got[0].Source.Revision.Value != "cafe456" {
			t.Fatalf("rotating secrets result = %+v, want 2 pods resolved via regcred-new", got)
		}
	})

	t.Run("Pending unscheduled Pod plus Running arm64 Pod prefers known arm64 platform", func(t *testing.T) {
		host, rt := newSourceTestRegistry(t, nil)
		armImg := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/arm-only",
			"org.opencontainers.image.revision": "a1b2c3d",
		}, nil, time.Time{})
		cfg, _ := armImg.ConfigFile()
		cfg = cfg.DeepCopy()
		cfg.Architecture = "arm64"
		armImg, _ = mutate.ConfigFile(armImg, cfg)

		idx := mutate.AppendManifests(
			mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
			mutate.IndexAddendum{
				Add: armImg,
				Descriptor: v1.Descriptor{
					MediaType: types.OCIManifestSchema1,
					Platform:  &v1.Platform{OS: "linux", Architecture: "arm64"},
				},
			},
		)
		ref, _ := name.ParseReference(host+"/team/arm:v1", name.Insecure)
		if err := remote.WriteIndex(ref, idx); err != nil {
			t.Fatalf("remote.WriteIndex: %v", err)
		}
		idxDigest, _ := idx.Digest()
		indexRef := host + "/team/arm@" + idxDigest.String()

		// api-0 sorts before api-1 and is unscheduled (NodeName == "").
		pending := makePod("prod", "api-0", "", "api", host+"/team/arm:v1", indexRef)
		pending.Status.Phase = corev1.PodPending
		running := makePod("prod", "api-1", "node-arm", "api", host+"/team/arm:v1", indexRef)

		reader := newTestSourceReader(rt)
		got := reader.Read(context.Background(), SourceRequest{
			Pods: []*corev1.Pod{pending, running},
			Platform: func(nodeName string) (v1.Platform, bool) {
				if nodeName == "node-arm" {
					return v1.Platform{OS: "linux", Architecture: "arm64"}, true
				}
				return v1.Platform{}, false
			},
		})
		if len(got) != 1 {
			t.Fatalf("got %d rows, want 1: %+v", len(got), got)
		}
		if got[0].Platform != "linux/arm64" || got[0].PlatformAssumed || got[0].Pods != 2 || got[0].Unknown != nil {
			t.Fatalf("Pending+Running arm64 row = %+v, want linux/arm64 assumed=false pods=2", got[0])
		}
	})

	t.Run("mixed-arch Pods split into separate platform groups", func(t *testing.T) {
		host, rt := newSourceTestRegistry(t, nil)
		amdImg := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/multi",
			"org.opencontainers.image.revision": "aaaa111",
		}, nil, time.Time{})
		armImg := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/multi",
			"org.opencontainers.image.revision": "bbbb222",
		}, nil, time.Time{})
		idx := mutate.AppendManifests(
			mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
			mutate.IndexAddendum{
				Add: amdImg,
				Descriptor: v1.Descriptor{
					MediaType: types.OCIManifestSchema1,
					Platform:  &v1.Platform{OS: "linux", Architecture: "amd64"},
				},
			},
			mutate.IndexAddendum{
				Add: armImg,
				Descriptor: v1.Descriptor{
					MediaType: types.OCIManifestSchema1,
					Platform:  &v1.Platform{OS: "linux", Architecture: "arm64"},
				},
			},
		)
		ref, _ := name.ParseReference(host+"/team/multi:v1", name.Insecure)
		if err := remote.WriteIndex(ref, idx); err != nil {
			t.Fatalf("remote.WriteIndex: %v", err)
		}
		idxDigest, _ := idx.Digest()
		indexRef := host + "/team/multi@" + idxDigest.String()

		podAmd := makePod("prod", "api-amd", "node-amd", "api", host+"/team/multi:v1", indexRef)
		podArm := makePod("prod", "api-arm", "node-arm", "api", host+"/team/multi:v1", indexRef)

		reader := newTestSourceReader(rt)
		got := reader.Read(context.Background(), SourceRequest{
			Pods: []*corev1.Pod{podAmd, podArm},
			Platform: func(nodeName string) (v1.Platform, bool) {
				if nodeName == "node-arm" {
					return v1.Platform{OS: "linux", Architecture: "arm64"}, true
				}
				return v1.Platform{OS: "linux", Architecture: "amd64"}, true
			},
		})
		if len(got) != 2 {
			t.Fatalf("got %d rows, want 2 platform groups: %+v", len(got), got)
		}
		if got[0].Platform != "linux/amd64" || got[0].Source.Revision.Value != "aaaa111" ||
			got[1].Platform != "linux/arm64" || got[1].Source.Revision.Value != "bbbb222" {
			t.Fatalf("mixed-arch rows = %+v", got)
		}
	})
}

func TestSourceReader_LocalLoopbackAllowedAndStrictPolicyBlocks(t *testing.T) {
	host, _ := newSourceTestRegistry(t, nil)
	img := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/localdev",
		"org.opencontainers.image.revision": "deadbeef",
	}, nil, time.Time{})
	digestRef, _ := pushSingleImage(t, host, "team/localdev", "v1", img)

	// Clear any test transport override so the real guardedTransport runs.
	prev := SetTestRegistryTransport(nil)
	t.Cleanup(func() { SetTestRegistryTransport(prev) })

	reader := newSourceReader(newGuardedTransport(false), clusterKeychain)
	pod := makePod("default", "dev-1", "node-1", "app", host+"/team/localdev:v1", digestRef)

	// Local loopback auth-off (StrictAddressPolicy: false) allows loopback for the named registry.
	localRes := reader.Read(context.Background(), SourceRequest{
		Pods:                []*corev1.Pod{pod},
		Platform:            amd64Platform,
		StrictAddressPolicy: false,
	})
	if len(localRes) != 1 || localRes[0].Unknown != nil || localRes[0].Source.Revision == nil || localRes[0].Source.Revision.Value != "deadbeef" {
		t.Fatalf("local loopback Read = %+v, want success", localRes)
	}

	// StrictAddressPolicy: true (auth enabled / shared listener / in-cluster) blocks loopback.
	strictRes := reader.Read(context.Background(), SourceRequest{
		Pods:                []*corev1.Pod{pod},
		Platform:            amd64Platform,
		StrictAddressPolicy: true,
	})
	if len(strictRes) != 1 || strictRes[0].Unknown == nil || strictRes[0].Unknown.Reason != SourceUnknownBlocked {
		t.Fatalf("strict policy Read = %+v, want %s", strictRes, SourceUnknownBlocked)
	}

	// Plain HTTP with credentials must still be refused (tlsForCredentials=true) even locally.
	var enforceAuth atomic.Bool
	privHost, _ := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if enforceAuth.Load() {
				w.Header().Set("Www-Authenticate", `Basic realm="http-cred"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	privDigest, _ := pushSingleImage(t, privHost, "team/privhttp", "v1", img)
	enforceAuth.Store(true)
	privPod := makePod("default", "dev-2", "node-1", "app", privHost+"/team/privhttp:v1", privDigest)
	pullSecret := makeDockerPullSecret("default", "regcred", "uid-http", "1", privHost, "u", "p")
	privRes := reader.Read(context.Background(), SourceRequest{
		Pods:                []*corev1.Pod{privPod},
		Platform:            amd64Platform,
		StrictAddressPolicy: false,
		Access:              func(*corev1.Pod) RegistryAccess { return RegistryAccess{PullSecrets: []*corev1.Secret{pullSecret}} },
	})
	if len(privRes) != 1 || privRes[0].Unknown == nil || privRes[0].Unknown.Reason != SourceUnknownBlocked {
		t.Fatalf("plain-HTTP credentialed Read = %+v, want %s", privRes, SourceUnknownBlocked)
	}
}

func TestSourceReader_IncludeCompletedPodsAndCap(t *testing.T) {
	host, rt := newSourceTestRegistry(t, nil)
	imgNew := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/job",
		"org.opencontainers.image.revision": "1111111",
	}, nil, time.Time{})
	imgOld := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/job",
		"org.opencontainers.image.revision": "2222222",
	}, nil, time.Time{})
	digestNew, _ := pushSingleImage(t, host, "team/job", "new", imgNew)
	digestOld, _ := pushSingleImage(t, host, "team/job", "old", imgOld)

	base := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	var pods []*corev1.Pod
	// 20 newer completed Pods running digestNew, plus 5 older completed Pods running digestOld.
	for i := range 20 {
		p := makePod("batch", fmt.Sprintf("job-new-%02d", i), "node-1", "migrate", host+"/team/job:new", digestNew)
		p.Status.Phase = corev1.PodSucceeded
		p.CreationTimestamp = metav1.NewTime(base.Add(time.Duration(i+10) * time.Minute))
		pods = append(pods, p)
	}
	for i := range 5 {
		p := makePod("batch", fmt.Sprintf("job-old-%02d", i), "node-1", "migrate", host+"/team/job:old", digestOld)
		p.Status.Phase = corev1.PodFailed
		p.CreationTimestamp = metav1.NewTime(base.Add(time.Duration(i) * time.Minute))
		pods = append(pods, p)
	}

	reader := newTestSourceReader(rt)

	// Replicated kind (IncludeCompleted: false) drops all completed Pods.
	replicated := reader.Read(context.Background(), SourceRequest{
		Pods:             pods,
		Platform:         amd64Platform,
		IncludeCompleted: false,
	})
	if len(replicated) != 0 {
		t.Fatalf("IncludeCompleted=false got %d rows, want 0", len(replicated))
	}

	// Batch kind (IncludeCompleted: true) keeps the 20 newest completed Pods per container.
	batch := reader.Read(context.Background(), SourceRequest{
		Pods:             pods,
		Platform:         amd64Platform,
		IncludeCompleted: true,
	})
	if len(batch) != 1 || batch[0].Pods != 20 || batch[0].Digest != digestNew || batch[0].Source.Revision.Value != "1111111" {
		t.Fatalf("IncludeCompleted=true got %+v, want 1 row with 20 newest pods on digestNew", batch)
	}
}

func TestSourceReader_ProvenanceExactSLSAVersionBoundsAndTransientTTL(t *testing.T) {
	t.Run("unsupported SLSA versions v0.1 and v1.0 are skipped without downloading", func(t *testing.T) {
		host, rt := newSourceTestRegistry(t, nil)
		child := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/slsa",
			"org.opencontainers.image.revision": "abcdef1",
		}, nil, time.Time{})
		v01Layer := static.NewLayer([]byte(`{"_type":"https://in-toto.io/Statement/v0.1","predicateType":"https://slsa.dev/provenance/v0.1"}`), types.MediaType("application/vnd.in-toto+json"))
		v10Layer := static.NewLayer([]byte(`{"_type":"https://in-toto.io/Statement/v1","predicateType":"https://slsa.dev/provenance/v1.0"}`), types.MediaType("application/vnd.in-toto+json"))
		v01Digest, _ := v01Layer.Digest()
		v10Digest, _ := v10Layer.Digest()

		att := buildAttestationManifest(t,
			mutate.Addendum{
				Layer:       v01Layer,
				MediaType:   types.MediaType("application/vnd.in-toto+json"),
				Annotations: map[string]string{"in-toto.io/predicate-type": "https://slsa.dev/provenance/v0.1"},
			},
			mutate.Addendum{
				Layer:       v10Layer,
				MediaType:   types.MediaType("application/vnd.in-toto+json"),
				Annotations: map[string]string{"in-toto.io/predicate-type": "https://slsa.dev/provenance/v1.0"},
			},
		)
		indexDigest, _, _ := pushIndexWithAttestation(t, host, "acme/slsa", "v1", child, att)

		reader := newTestSourceReader(rt)
		pod := makePod("default", "p1", "node-1", "app", host+"/acme/slsa:v1", indexDigest)
		got := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: amd64Platform})
		if len(got) != 1 || got[0].Provenance != ProvenanceNone {
			t.Fatalf("unsupported SLSA version result = %+v, want provenance=%q", got, ProvenanceNone)
		}
		if rt.countContaining(v01Digest.String()) != 0 || rt.countContaining(v10Digest.String()) != 0 {
			t.Fatalf("unsupported SLSA layers were downloaded: v0.1=%d v1.0=%d, want 0", rt.countContaining(v01Digest.String()), rt.countContaining(v10Digest.String()))
		}
	})

	t.Run("caps provenance layers read at 4", func(t *testing.T) {
		host, rt := newSourceTestRegistry(t, nil)
		child := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source": "https://github.com/acme/capped",
		}, nil, time.Time{})
		childDigest, _ := child.Digest()

		// 6 SLSA v1 layers without VCS metadata (distinct bytes so distinct digests).
		var addenda []mutate.Addendum
		var layerDigests []string
		for i := range 6 {
			stmt := fmt.Sprintf(`{"_type":"https://in-toto.io/Statement/v1","predicateType":"https://slsa.dev/provenance/v1","subject":[{"digest":{"sha256":%q}}],"predicate":{"runDetails":{"metadata":{"invocationId":"run-%d"}}}}`, childDigest.Hex, i)
			layer := static.NewLayer([]byte(stmt), types.MediaType("application/vnd.in-toto+json"))
			d, _ := layer.Digest()
			layerDigests = append(layerDigests, d.String())
			addenda = append(addenda, mutate.Addendum{
				Layer:       layer,
				MediaType:   types.MediaType("application/vnd.in-toto+json"),
				Annotations: map[string]string{"in-toto.io/predicate-type": "https://slsa.dev/provenance/v1"},
			})
		}
		att := buildAttestationManifest(t, addenda...)
		indexDigest, _, _ := pushIndexWithAttestation(t, host, "acme/capped", "v1", child, att)

		reader := newTestSourceReader(rt)
		pod := makePod("default", "p1", "node-1", "app", host+"/acme/capped:v1", indexDigest)
		got := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: amd64Platform})
		if len(got) != 1 {
			t.Fatalf("got %d rows, want 1", len(got))
		}
		downloaded := 0
		for _, ld := range layerDigests {
			if rt.countContaining(ld) > 0 {
				downloaded++
			}
		}
		if downloaded != maxProvenanceLayers {
			t.Fatalf("downloaded %d provenance layers, want cap %d", downloaded, maxProvenanceLayers)
		}
	})

	t.Run("caps attestation manifests inspected at 4", func(t *testing.T) {
		host, rt := newSourceTestRegistry(t, nil)
		child := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source": "https://github.com/acme/capped-att",
		}, nil, time.Time{})
		childDigest, _ := child.Digest()

		addenda := []mutate.IndexAddendum{{
			Add: child,
			Descriptor: v1.Descriptor{
				MediaType: types.OCIManifestSchema1,
				Platform:  &v1.Platform{OS: "linux", Architecture: "amd64"},
			},
		}}
		var attDigests []string
		for i := range 6 {
			// Distinct SBOM-only attestation manifests so each has a unique digest and no provenance hit.
			sbom := static.NewLayer([]byte(fmt.Sprintf(`{"spdxVersion":"SPDX-2.3","id":%d}`, i)), types.MediaType("application/vnd.in-toto+json"))
			att := buildAttestationManifest(t, mutate.Addendum{
				Layer:       sbom,
				MediaType:   types.MediaType("application/vnd.in-toto+json"),
				Annotations: map[string]string{"in-toto.io/predicate-type": "https://spdx.dev/Document"},
			})
			d, _ := att.Digest()
			attDigests = append(attDigests, d.String())
			addenda = append(addenda, mutate.IndexAddendum{
				Add: att,
				Descriptor: v1.Descriptor{
					MediaType: types.OCIManifestSchema1,
					Platform:  &v1.Platform{OS: "unknown", Architecture: "unknown"},
					Annotations: map[string]string{
						"vnd.docker.reference.digest": childDigest.String(),
						"vnd.docker.reference.type":   "attestation-manifest",
					},
				},
			})
		}
		idx := mutate.AppendManifests(mutate.IndexMediaType(empty.Index, types.OCIImageIndex), addenda...)
		ref, _ := name.ParseReference(host+"/acme/capped-att:v1", name.Insecure)
		if err := remote.WriteIndex(ref, idx); err != nil {
			t.Fatalf("remote.WriteIndex: %v", err)
		}
		idxDigest, _ := idx.Digest()
		indexRef := host + "/acme/capped-att@" + idxDigest.String()

		reader := newTestSourceReader(rt)
		pod := makePod("default", "p1", "node-1", "app", host+"/acme/capped-att:v1", indexRef)
		got := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: amd64Platform})
		if len(got) != 1 || got[0].Provenance != ProvenanceNone {
			t.Fatalf("capped attestation manifests got %+v, want provenance=%q", got, ProvenanceNone)
		}
		inspected := 0
		for _, ad := range attDigests {
			if rt.countContaining(ad) > 0 {
				inspected++
			}
		}
		if inspected != maxAttestationManifests {
			t.Fatalf("inspected %d attestation manifests, want cap %d", inspected, maxAttestationManifests)
		}
	})

	t.Run("unreadable provenance cached for transient TTL not 24h", func(t *testing.T) {
		var failBlob atomic.Bool
		var blobDigest atomic.Value

		host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if failBlob.Load() {
					if d, ok := blobDigest.Load().(string); ok && strings.Contains(r.URL.Path, d) {
						w.WriteHeader(http.StatusBadGateway)
						return
					}
				}
				next.ServeHTTP(w, r)
			})
		})
		child := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source": "https://github.com/skyhook-io/radar",
		}, nil, time.Time{})
		childDigest, _ := child.Digest()
		provLayer := static.NewLayer(loadRadarProvenanceForDigest(t, childDigest), types.MediaType("application/vnd.in-toto+json"))
		pDigest, _ := provLayer.Digest()
		blobDigest.Store(pDigest.String())

		att := buildAttestationManifest(t, mutate.Addendum{
			Layer:       provLayer,
			MediaType:   types.MediaType("application/vnd.in-toto+json"),
			Annotations: map[string]string{"in-toto.io/predicate-type": "https://slsa.dev/provenance/v1"},
		})
		indexDigest, _, _ := pushIndexWithAttestation(t, host, "acme/transient", "v1", child, att)
		failBlob.Store(true)

		fakeNow := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
		reader := newTestSourceReader(rt)
		reader.now = func() time.Time { return fakeNow }
		pod := makePod("default", "p1", "node-1", "app", host+"/acme/transient:v1", indexDigest)

		// First Read: transient 502 on provenance blob -> provenance=unreadable.
		first := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: amd64Platform})
		if len(first) != 1 || first[0].Provenance != ProvenanceUnreadable {
			t.Fatalf("first Read = %+v, want provenance=%q", first, ProvenanceUnreadable)
		}

		// Recovery at +10s still hits transient cache.
		failBlob.Store(false)
		fakeNow = fakeNow.Add(10 * time.Second)
		hitsBefore := rt.total.Load()
		second := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: amd64Platform})
		if rt.total.Load() != hitsBefore || second[0].Provenance != ProvenanceUnreadable {
			t.Fatalf("at +10s expected transient cache hit, hits delta=%d res=%+v", rt.total.Load()-hitsBefore, second)
		}

		// At +35s (> sourceTransientFailureTTL = 30s, << 24h), cache expires and provenance reads cleanly.
		fakeNow = fakeNow.Add(25 * time.Second)
		third := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: amd64Platform})
		if len(third) != 1 || third[0].Provenance != ProvenanceRead || third[0].Source.Revision == nil {
			t.Fatalf("at +35s expected recovery to provenance=read, got %+v", third)
		}
	})
}

func TestSourceReader_Arm64OnlyIndexWhenPlatformAssumed(t *testing.T) {
	host, rt := newSourceTestRegistry(t, nil)
	armChild := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source": "https://github.com/skyhook-io/radar",
	}, nil, time.Date(2026, 11, 28, 19, 57, 11, 0, time.UTC))
	cfg, _ := armChild.ConfigFile()
	cfg = cfg.DeepCopy()
	cfg.Architecture = "arm64"
	armChild, _ = mutate.ConfigFile(armChild, cfg)

	childDigest, _ := armChild.Digest()
	provLayer := static.NewLayer(loadRadarProvenanceForDigest(t, childDigest), types.MediaType("application/vnd.in-toto+json"))
	att := buildAttestationManifest(t, mutate.Addendum{
		Layer:       provLayer,
		MediaType:   types.MediaType("application/vnd.in-toto+json"),
		Annotations: map[string]string{"in-toto.io/predicate-type": "https://slsa.dev/provenance/v1"},
	})

	idx := mutate.AppendManifests(
		mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
		mutate.IndexAddendum{
			Add: armChild,
			Descriptor: v1.Descriptor{
				MediaType: types.OCIManifestSchema1,
				Platform:  &v1.Platform{OS: "linux", Architecture: "arm64"},
			},
		},
		mutate.IndexAddendum{
			Add: att,
			Descriptor: v1.Descriptor{
				MediaType: types.OCIManifestSchema1,
				Platform:  &v1.Platform{OS: "unknown", Architecture: "unknown"},
				Annotations: map[string]string{
					"vnd.docker.reference.digest": childDigest.String(),
					"vnd.docker.reference.type":   "attestation-manifest",
				},
			},
		},
	)
	ref, _ := name.ParseReference(host+"/skyhook-io/radar-arm:1.0", name.Insecure)
	if err := remote.WriteIndex(ref, idx); err != nil {
		t.Fatalf("remote.WriteIndex: %v", err)
	}
	idxDigest, _ := idx.Digest()
	indexRef := host + "/skyhook-io/radar-arm@" + idxDigest.String()

	reader := newTestSourceReader(rt)
	pod := makePod("radar", "radar-0", "node-arm", "radar", host+"/skyhook-io/radar-arm:1.0", indexRef)
	// Platform: nil simulates a viewer without `list nodes` -> platformAssumed == true.
	got := reader.Read(context.Background(), SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: nil,
	})
	if len(got) != 1 {
		t.Fatalf("got %d rows, want 1", len(got))
	}
	row := got[0]
	if row.Unknown != nil {
		t.Fatalf("arm64-only index unexpected unknown: %+v", row.Unknown)
	}
	if row.Platform != "linux/arm64" || row.PlatformAssumed {
		t.Fatalf("Platform=%q PlatformAssumed=%v, want linux/arm64 and false", row.Platform, row.PlatformAssumed)
	}
	if row.Provenance != ProvenanceRead || row.Source.Revision == nil || row.Source.Revision.Value != "fcfc5a7ea5eb4e0aea98f0f8f8724af43e2baf71" {
		t.Fatalf("expected provenance read from arm64 attestation, got %+v", row)
	}
}

func TestSourceReader_ECRCredentialsCachedWithTransientTTL(t *testing.T) {
	var enforceAuth atomic.Bool
	host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if enforceAuth.Load() {
				w.Header().Set("Www-Authenticate", `Basic realm="ecr"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	img := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source": "https://github.com/acme/ecr",
	}, nil, time.Time{})
	digestRef, _ := pushSingleImage(t, host, "private/ecr", "v1", img)
	enforceAuth.Store(true)

	var kcCalls atomic.Int32
	fakeNow := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	reader := newSourceReader(newGuardedTransport(false), func(ctx context.Context, c credential, ref name.Reference) (authn.Keychain, string, bool) {
		if c.radar {
			return errKeychain{err: errECRCredentials, calls: &kcCalls}, "", true
		}
		return clusterKeychain(ctx, c, ref)
	})
	reader.transport = rt
	reader.now = func() time.Time { return fakeNow }

	pod := makePod("default", "ecr-1", "node-1", "app", host+"/private/ecr:v1", digestRef)
	req := SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
		Access:   func(*corev1.Pod) RegistryAccess { return RegistryAccess{RadarCredentials: true} },
	}

	// First Read triggers errECRCredentials (kcCalls == 1).
	got := reader.Read(context.Background(), req)
	if len(got) != 1 || got[0].Unknown == nil || got[0].Unknown.Reason != SourceUnknownAuthRequired {
		t.Fatalf("first ECR failure = %+v, want %s", got, SourceUnknownAuthRequired)
	}
	if kcCalls.Load() != 1 {
		t.Fatalf("kcCalls = %d, want 1", kcCalls.Load())
	}

	// At +10s: still cached under sourceTransientFailureTTL (30s).
	fakeNow = fakeNow.Add(10 * time.Second)
	_ = reader.Read(context.Background(), req)
	if kcCalls.Load() != 1 {
		t.Fatalf("at +10s kcCalls = %d, want 1 (cached)", kcCalls.Load())
	}

	// At +35s (> 30s transient TTL, << 10m failure TTL): retried!
	fakeNow = fakeNow.Add(25 * time.Second)
	_ = reader.Read(context.Background(), req)
	if kcCalls.Load() != 2 {
		t.Fatalf("at +35s kcCalls = %d, want 2 (transient TTL expired)", kcCalls.Load())
	}
}
