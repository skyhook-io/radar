package images

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"golang.org/x/net/dns/dnsmessage"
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
		Access:   func(context.Context, *corev1.Pod) RegistryAccess { return RegistryAccess{} },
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
		Access: func(context.Context, *corev1.Pod) RegistryAccess {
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
		Access: func(context.Context, *corev1.Pod) RegistryAccess {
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
		Access:   func(context.Context, *corev1.Pod) RegistryAccess { return RegistryAccess{} },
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
		// Earlier valueFrom is overridden by the later literal entry.
		{Name: "DD_GIT_COMMIT_SHA", Value: "should-ignore", ValueFrom: &corev1.EnvVarSource{
			FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"},
		}},
		{Name: "DD_GIT_REPOSITORY_URL", Value: "https://github.com/acme/envapp"},
		{Name: "DD_GIT_COMMIT_SHA", Value: "feed123"},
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
			Access:   func(context.Context, *corev1.Pod) RegistryAccess { return RegistryAccess{RadarCredentials: true} },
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
		podA.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "regcred-old"}}
		podB := makePod("prod", "api-b", "node-1", "api", host+"/private/rot:v1", digestRef)
		podB.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "regcred-new"}}
		oldSecret := makeDockerPullSecret("prod", "regcred-old", "uid-old", "1", host, "bot", "stale-secret")
		newSecret := makeDockerPullSecret("prod", "regcred-new", "uid-new", "2", host, wantUser, wantPass)

		reader := newTestSourceReader(rt)
		got := reader.Read(context.Background(), SourceRequest{
			Pods:     []*corev1.Pod{podA, podB},
			Platform: amd64Platform,
			Access: func(_ context.Context, pod *corev1.Pod) RegistryAccess {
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

	t.Run("Pending unscheduled Pod never borrows another Pod's platform", func(t *testing.T) {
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
		// Unscheduled Pod stays in its own group rather than borrowing node-arm;
		// because the index has only 1 runnable child (linux/arm64), both groups
		// independently resolve linux/arm64 with platformAssumed=false.
		if len(got) != 2 {
			t.Fatalf("got %d rows, want 2 separate groups (no borrowing): %+v", len(got), got)
		}
		for _, row := range got {
			if row.Platform != "linux/arm64" || row.PlatformAssumed || row.Pods != 1 || row.Unknown != nil {
				t.Fatalf("row = %+v, want linux/arm64 assumed=false pods=1", row)
			}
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
		Access: func(context.Context, *corev1.Pod) RegistryAccess {
			return RegistryAccess{PullSecrets: []*corev1.Secret{pullSecret}}
		},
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
		if len(got) != 1 || got[0].Provenance != ProvenanceUnreadable {
			t.Fatalf("capped provenance layers got %+v, want provenance=%q", got, ProvenanceUnreadable)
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

	t.Run("caps attestation manifests inspected at 4 and reports unreadable when candidates remain", func(t *testing.T) {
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
		if len(got) != 1 || got[0].Provenance != ProvenanceUnreadable {
			t.Fatalf("capped attestation manifests got %+v, want provenance=%q", got, ProvenanceUnreadable)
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
		Access:   func(context.Context, *corev1.Pod) RegistryAccess { return RegistryAccess{RadarCredentials: true} },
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

func TestSourceReader_CacheBoundsLargeLabelsByteBudgetAndBackoffCap(t *testing.T) {
	t.Run("oversized label values are normalized and dropped before caching", func(t *testing.T) {
		host, rt := newSourceTestRegistry(t, nil)
		reader := newTestSourceReader(rt)

		huge := strings.Repeat("x", 96<<10) // 96 KiB x 8 fields ~= 768 KiB valid config (<1 MiB)
		const numImages = 24
		for i := range numImages {
			img := makeImageWithConfig(t, map[string]string{
				"org.opencontainers.image.source":    "https://github.com/acme/" + huge,
				"org.opencontainers.image.revision":  huge,
				"org.opencontainers.image.created":   huge,
				"org.opencontainers.image.base.name": "ghcr.io/base/" + huge,
				"org.label-schema.vcs-url":           "https://github.com/acme/" + huge,
				"org.label-schema.vcs-ref":           huge,
			}, []string{
				"DD_GIT_REPOSITORY_URL=https://github.com/acme/" + huge,
				"DD_GIT_COMMIT_SHA=" + huge,
			}, time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
			digestRef, _ := pushSingleImage(t, host, fmt.Sprintf("huge/img-%02d", i), "v1", img)
			pod := makePod("default", fmt.Sprintf("p-%02d", i), "node-1", "app", host+"/huge/img:v1", digestRef)
			got := reader.Read(context.Background(), SourceRequest{
				Pods:     []*corev1.Pod{pod},
				Platform: amd64Platform,
			})
			if len(got) != 1 || got[0].Unknown == nil || got[0].Unknown.Reason != SourceUnknownNoMetadata {
				t.Fatalf("img %d got %+v, want no_source_metadata", i, got)
			}
		}

		reader.mu.Lock()
		retained := reader.cacheBytes
		count := len(reader.cache)
		for _, el := range reader.cache {
			entry := el.Value.(*cachedSource)
			for k, v := range entry.result.labels {
				if len(v) > maxCachedValueBytes {
					reader.mu.Unlock()
					t.Fatalf("label %q retained %d bytes (> %d)", k, len(v), maxCachedValueBytes)
				}
			}
			for _, e := range entry.result.imageEnv {
				if len(e) > maxCachedValueBytes+len(envDDGitRepoURL)+1 {
					reader.mu.Unlock()
					t.Fatalf("env retained %d bytes", len(e))
				}
			}
		}
		reader.mu.Unlock()

		// 24 configs with ~1 MiB of raw labels each (~24 MiB raw) must retain
		// only a few KiB total after pre-store bounding.
		if count != numImages {
			t.Fatalf("cache entries = %d, want %d", count, numImages)
		}
		if retained > 64<<10 {
			t.Fatalf("retained cacheBytes = %d, want <= 64 KiB across %d large-label configs", retained, numImages)
		}
	})

	t.Run("cache byte budget evicts LRU entries", func(t *testing.T) {
		reader := newSourceReader(newGuardedTransport(true), clusterKeychain)
		reader.maxCacheBytes = 2048

		res := sourceFetchResult{
			labels: map[string]string{
				"org.opencontainers.image.source":   "https://github.com/acme/" + strings.Repeat("a", 200),
				"org.opencontainers.image.revision": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			},
			provenanceStatus: ProvenanceNone,
		}
		for i := range 20 {
			reader.storeCached(fmt.Sprintf("key-%02d", i), res, time.Hour)
		}

		reader.mu.Lock()
		defer reader.mu.Unlock()
		if reader.cacheBytes > reader.maxCacheBytes {
			t.Fatalf("cacheBytes = %d exceeds maxCacheBytes = %d", reader.cacheBytes, reader.maxCacheBytes)
		}
		if _, hasOldest := reader.cache["key-00"]; hasOldest {
			t.Fatal("expected oldest LRU entry key-00 to be evicted")
		}
		if _, hasNewest := reader.cache["key-19"]; !hasNewest {
			t.Fatal("expected newest entry key-19 to remain cached")
		}
	})

	t.Run("backoff map bounds hosts and removes expired entries", func(t *testing.T) {
		fakeNow := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
		reader := newSourceReader(newGuardedTransport(true), clusterKeychain)
		reader.now = func() time.Time { return fakeNow }

		for i := range sourceBackoffMaxHosts + 50 {
			reader.backOff(fmt.Sprintf("reg-%04d.example.com", i), false)
			fakeNow = fakeNow.Add(time.Millisecond)
		}
		reader.mu.Lock()
		n := len(reader.backoff)
		reader.mu.Unlock()
		if n > sourceBackoffMaxHosts {
			t.Fatalf("backoff map len = %d, want <= %d", n, sourceBackoffMaxHosts)
		}

		// Advance past rateLimitBackoff and verify lookup expires & deletes entry.
		fakeNow = fakeNow.Add(rateLimitBackoff + time.Second)
		if reader.rateLimited("reg-1073.example.com", false) {
			t.Fatal("expected expired backoff to clear")
		}
		reader.mu.Lock()
		_, stillPresent := reader.backoff[backoffKey{registry: "reg-1073.example.com", authenticated: false}]
		reader.mu.Unlock()
		if stillPresent {
			t.Fatal("expected expired host to be deleted from backoff map")
		}
	})
}

func TestSourceReader_MultiArchPlatformUnknownAndVariantSelection(t *testing.T) {
	t.Run("multi-arch index with differing commits reports platform_unknown when platform unknown", func(t *testing.T) {
		host, rt := newSourceTestRegistry(t, nil)
		amdImg := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/multi",
			"org.opencontainers.image.revision": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		}, nil, time.Time{})
		armImg := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/multi",
			"org.opencontainers.image.revision": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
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
		ref, _ := name.ParseReference(host+"/team/disagree:v1", name.Insecure)
		if err := remote.WriteIndex(ref, idx); err != nil {
			t.Fatalf("remote.WriteIndex: %v", err)
		}
		idxDigest, _ := idx.Digest()
		indexRef := host + "/team/disagree@" + idxDigest.String()

		reader := newTestSourceReader(rt)
		pod := makePod("prod", "api-1", "node-arm", "api", host+"/team/disagree:v1", indexRef)
		// Platform: nil simulates viewer without `list nodes`.
		got := reader.Read(context.Background(), SourceRequest{
			Pods:     []*corev1.Pod{pod},
			Platform: nil,
		})
		if len(got) != 1 {
			t.Fatalf("got %d rows, want 1", len(got))
		}
		if got[0].Unknown == nil || got[0].Unknown.Reason != SourceUnknownPlatformUnknown {
			t.Fatalf("Unknown = %+v, want %s", got[0].Unknown, SourceUnknownPlatformUnknown)
		}
		if got[0].Source.Repository != nil || got[0].Source.Revision != nil {
			t.Fatalf("disagreeing multi-arch must not report repo/revision, got %+v", got[0].Source)
		}
		if !got[0].PlatformAssumed || got[0].Platform != "" {
			t.Fatalf("Platform=%q PlatformAssumed=%v, want empty and true", got[0].Platform, got[0].PlatformAssumed)
		}

		// With one Pod on a known amd64 node and one unscheduled Pod, never borrow:
		// known Pod resolves amd64 commit, unscheduled Pod reports platform_unknown.
		unsched := makePod("prod", "api-unsched", "", "api", host+"/team/disagree:v1", indexRef)
		sched := makePod("prod", "api-amd", "node-amd", "api", host+"/team/disagree:v1", indexRef)
		mixed := reader.Read(context.Background(), SourceRequest{
			Pods: []*corev1.Pod{unsched, sched},
			Platform: func(node string) (v1.Platform, bool) {
				if node == "node-amd" {
					return v1.Platform{OS: "linux", Architecture: "amd64"}, true
				}
				return v1.Platform{}, false
			},
		})
		if len(mixed) != 2 {
			t.Fatalf("mixed known+unknown got %d rows, want 2: %+v", len(mixed), mixed)
		}
		var sawUnknown, sawAmd bool
		for _, row := range mixed {
			if row.Platform == "" && row.PlatformAssumed && row.Unknown != nil && row.Unknown.Reason == SourceUnknownPlatformUnknown {
				sawUnknown = true
			}
			if row.Platform == "linux/amd64" && !row.PlatformAssumed && row.Unknown == nil &&
				row.Source.Revision != nil && row.Source.Revision.Value == "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
				sawAmd = true
			}
		}
		if !sawUnknown || !sawAmd {
			t.Fatalf("expected separate platform_unknown and linux/amd64 rows, got %+v", mixed)
		}
	})

	t.Run("multi-arch index with agreeing commits reports source when platform unknown", func(t *testing.T) {
		host, rt := newSourceTestRegistry(t, nil)
		amdImg := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/agree",
			"org.opencontainers.image.revision": "cccccccccccccccccccccccccccccccccccccccc",
		}, nil, time.Time{})
		armImg := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/agree",
			"org.opencontainers.image.revision": "cccccccccccccccccccccccccccccccccccccccc",
		}, nil, time.Time{})
		idx := mutate.AppendManifests(
			mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
			mutate.IndexAddendum{
				Add:        amdImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}},
			},
			mutate.IndexAddendum{
				Add:        armImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}},
			},
		)
		ref, _ := name.ParseReference(host+"/team/agree:v1", name.Insecure)
		if err := remote.WriteIndex(ref, idx); err != nil {
			t.Fatalf("remote.WriteIndex: %v", err)
		}
		idxDigest, _ := idx.Digest()
		indexRef := host + "/team/agree@" + idxDigest.String()

		reader := newTestSourceReader(rt)
		pod := makePod("prod", "api-1", "node-1", "api", host+"/team/agree:v1", indexRef)
		got := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: nil})
		if len(got) != 1 || got[0].Unknown != nil {
			t.Fatalf("agreeing multi-arch got %+v, want success", got)
		}
		if got[0].Source.Revision == nil || got[0].Source.Revision.Value != "cccccccccccccccccccccccccccccccccccccccc" {
			t.Fatalf("Revision = %+v", got[0].Source.Revision)
		}
		if !got[0].PlatformAssumed {
			t.Fatalf("expected PlatformAssumed=true on multi-arch agreement")
		}
	})

	t.Run("descriptor selection matches variant and refuses ambiguous variants", func(t *testing.T) {
		host, rt := newSourceTestRegistry(t, nil)
		v6Img := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/arm",
			"org.opencontainers.image.revision": "6666666666666666666666666666666666666666",
		}, nil, time.Time{})
		v7Img := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/arm",
			"org.opencontainers.image.revision": "7777777777777777777777777777777777777777",
		}, nil, time.Time{})
		idx := mutate.AppendManifests(
			mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
			mutate.IndexAddendum{
				Add:        v6Img,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "arm", Variant: "v6"}},
			},
			mutate.IndexAddendum{
				Add:        v7Img,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "arm", Variant: "v7"}},
			},
		)
		ref, _ := name.ParseReference(host+"/team/armvar:v1", name.Insecure)
		if err := remote.WriteIndex(ref, idx); err != nil {
			t.Fatalf("remote.WriteIndex: %v", err)
		}
		idxDigest, _ := idx.Digest()
		indexRef := host + "/team/armvar@" + idxDigest.String()

		reader := newTestSourceReader(rt)
		pod := makePod("prod", "arm-1", "node-arm", "api", host+"/team/armvar:v1", indexRef)

		// Node reports variant v7 -> exact match.
		gotV7 := reader.Read(context.Background(), SourceRequest{
			Pods: []*corev1.Pod{pod},
			Platform: func(string) (v1.Platform, bool) {
				return v1.Platform{OS: "linux", Architecture: "arm", Variant: "v7"}, true
			},
		})
		if len(gotV7) != 1 || gotV7[0].Unknown != nil || gotV7[0].Platform != "linux/arm/v7" ||
			gotV7[0].Source.Revision == nil || gotV7[0].Source.Revision.Value != "7777777777777777777777777777777777777777" {
			t.Fatalf("variant v7 got %+v", gotV7)
		}

		// Node reports linux/arm without variant -> ambiguous -> refused with platform_unknown.
		gotAmbig := reader.Read(context.Background(), SourceRequest{
			Pods: []*corev1.Pod{pod},
			Platform: func(string) (v1.Platform, bool) {
				return v1.Platform{OS: "linux", Architecture: "arm"}, true
			},
		})
		if len(gotAmbig) != 1 || gotAmbig[0].Unknown == nil || gotAmbig[0].Unknown.Reason != SourceUnknownPlatformUnknown {
			t.Fatalf("ambiguous variant got %+v, want %s", gotAmbig, SourceUnknownPlatformUnknown)
		}
	})

	t.Run("child manifest 502 propagates as transient registry_unavailable not 24h platform_unknown", func(t *testing.T) {
		var failChild atomic.Bool
		var armDigest atomic.Value

		host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if failChild.Load() {
					if d, ok := armDigest.Load().(string); ok && strings.Contains(r.URL.Path, d) {
						w.WriteHeader(http.StatusBadGateway)
						return
					}
				}
				next.ServeHTTP(w, r)
			})
		})
		amdImg := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/child502",
			"org.opencontainers.image.revision": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		}, nil, time.Time{})
		armImg := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/child502",
			"org.opencontainers.image.revision": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		}, nil, time.Time{})
		armD, _ := armImg.Digest()
		armDigest.Store(armD.String())

		idx := mutate.AppendManifests(
			mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
			mutate.IndexAddendum{
				Add:        amdImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}},
			},
			mutate.IndexAddendum{
				Add:        armImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}},
			},
		)
		ref, _ := name.ParseReference(host+"/team/child502:v1", name.Insecure)
		if err := remote.WriteIndex(ref, idx); err != nil {
			t.Fatalf("remote.WriteIndex: %v", err)
		}
		idxDigest, _ := idx.Digest()
		indexRef := host + "/team/child502@" + idxDigest.String()
		failChild.Store(true)

		fakeNow := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
		reader := newTestSourceReader(rt)
		reader.now = func() time.Time { return fakeNow }
		pod := makePod("prod", "api-1", "node-1", "api", host+"/team/child502:v1", indexRef)

		first := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: nil})
		if len(first) != 1 || first[0].Unknown == nil || first[0].Unknown.Reason != SourceUnknownUnavailable {
			t.Fatalf("first Read on child 502 = %+v, want %s", first, SourceUnknownUnavailable)
		}

		// Recovery at +10s still hits the 30s transient failure cache.
		failChild.Store(false)
		fakeNow = fakeNow.Add(10 * time.Second)
		hitsBefore := rt.total.Load()
		second := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: nil})
		if rt.total.Load() != hitsBefore || second[0].Unknown == nil || second[0].Unknown.Reason != SourceUnknownUnavailable {
			t.Fatalf("at +10s expected transient cache hit, hits delta=%d res=%+v", rt.total.Load()-hitsBefore, second)
		}

		// At +35s (> 30s transient TTL, << 24h), cache expires and multi-arch agreement succeeds.
		fakeNow = fakeNow.Add(25 * time.Second)
		third := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: nil})
		if len(third) != 1 || third[0].Unknown != nil ||
			third[0].Source.Revision == nil || third[0].Source.Revision.Value != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
			t.Fatalf("at +35s expected recovery to agreeing multi-arch source, got %+v", third)
		}
	})

	t.Run("child errBlockedPrivateHost triggers pull-secret retry instead of platform_unknown", func(t *testing.T) {
		host, baseRT := newSourceTestRegistry(t, nil)
		amdImg := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/child-priv",
			"org.opencontainers.image.revision": "dddddddddddddddddddddddddddddddddddddddd",
		}, nil, time.Time{})
		armImg := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/child-priv",
			"org.opencontainers.image.revision": "dddddddddddddddddddddddddddddddddddddddd",
		}, nil, time.Time{})
		armCfgDigest, _ := armImg.ConfigName()

		idx := mutate.AppendManifests(
			mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
			mutate.IndexAddendum{
				Add:        amdImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}},
			},
			mutate.IndexAddendum{
				Add:        armImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}},
			},
		)
		ref, _ := name.ParseReference(host+"/team/childpriv:v1", name.Insecure)
		if err := remote.WriteIndex(ref, idx); err != nil {
			t.Fatalf("remote.WriteIndex: %v", err)
		}
		idxDigest, _ := idx.Digest()
		indexRef := host + "/team/childpriv@" + idxDigest.String()

		var authedAttempt atomic.Bool
		var authedResolves atomic.Int32
		rt := &childBlockingRT{
			base:         baseRT,
			blockedMatch: armCfgDigest.String(),
			allow:        &authedAttempt,
		}
		reader := newSourceReader(newGuardedTransport(false), func(ctx context.Context, c credential, ref name.Reference) (authn.Keychain, string, bool) {
			kc, id, ok := clusterKeychain(ctx, c, ref)
			if !ok || c.id() == "anonymous" {
				return kc, id, ok
			}
			return callbackKeychain{
				base: kc,
				onResolve: func() {
					authedResolves.Add(1)
					authedAttempt.Store(true)
				},
			}, id, true
		})
		reader.transport = rt

		pod := makePod("prod", "api-1", "node-1", "api", host+"/team/childpriv:v1", indexRef)
		pod.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "regcred"}}
		secret := makeDockerPullSecret("prod", "regcred", "uid-priv", "1", host, "u", "p")

		// Without pull secrets, anonymous read reports registry_blocked (not platform_unknown).
		anonGot := reader.Read(context.Background(), SourceRequest{
			Pods:     []*corev1.Pod{pod},
			Platform: nil,
		})
		if len(anonGot) != 1 || anonGot[0].Unknown == nil || anonGot[0].Unknown.Reason != SourceUnknownBlocked {
			t.Fatalf("anonymous child errBlockedPrivateHost = %+v, want %s", anonGot, SourceUnknownBlocked)
		}

		// With pull secrets, blockedPrivateHost triggers credential retry and resolves the agreeing source.
		authedGot := reader.Read(context.Background(), SourceRequest{
			Pods:     []*corev1.Pod{pod},
			Platform: nil,
			Access: func(context.Context, *corev1.Pod) RegistryAccess {
				return RegistryAccess{PullSecrets: []*corev1.Secret{secret}}
			},
		})
		if len(authedGot) != 1 || authedGot[0].Unknown != nil ||
			authedGot[0].Source.Revision == nil || authedGot[0].Source.Revision.Value != "dddddddddddddddddddddddddddddddddddddddd" {
			t.Fatalf("pull-secret retry after child errBlockedPrivateHost = %+v, want success", authedGot)
		}
		if authedResolves.Load() == 0 {
			t.Fatal("expected pull-secret keychain to be invoked on retry")
		}
	})

	t.Run("single child attestation 502 caches transient registry_unavailable not 24h platform_unknown", func(t *testing.T) {
		var failAtt atomic.Bool
		var armAttDigest atomic.Value

		host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if failAtt.Load() {
					if d, ok := armAttDigest.Load().(string); ok && strings.Contains(r.URL.Path, d) {
						w.WriteHeader(http.StatusBadGateway)
						return
					}
				}
				next.ServeHTTP(w, r)
			})
		})
		// Provenance-only multi-arch children (no OCI labels in config).
		amdImg := makeImageWithConfig(t, nil, nil, time.Time{})
		armImg := makeImageWithConfig(t, nil, nil, time.Time{})
		amdD, _ := amdImg.Digest()
		armD, _ := armImg.Digest()

		amdProv := static.NewLayer(loadRadarProvenanceForDigest(t, amdD), types.MediaType("application/vnd.in-toto+json"))
		armProv := static.NewLayer(loadRadarProvenanceForDigest(t, armD), types.MediaType("application/vnd.in-toto+json"))
		amdAtt := buildAttestationManifest(t, mutate.Addendum{
			Layer:       amdProv,
			MediaType:   types.MediaType("application/vnd.in-toto+json"),
			Annotations: map[string]string{"in-toto.io/predicate-type": "https://slsa.dev/provenance/v1"},
		})
		armAtt := buildAttestationManifest(t, mutate.Addendum{
			Layer:       armProv,
			MediaType:   types.MediaType("application/vnd.in-toto+json"),
			Annotations: map[string]string{"in-toto.io/predicate-type": "https://slsa.dev/provenance/v1"},
		})
		armAttD, _ := armAtt.Digest()
		armAttDigest.Store(armAttD.String())

		idx := mutate.AppendManifests(
			mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
			mutate.IndexAddendum{
				Add:        amdImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}},
			},
			mutate.IndexAddendum{
				Add:        armImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}},
			},
			mutate.IndexAddendum{
				Add: amdAtt,
				Descriptor: v1.Descriptor{
					MediaType: types.OCIManifestSchema1,
					Platform:  &v1.Platform{OS: "unknown", Architecture: "unknown"},
					Annotations: map[string]string{
						"vnd.docker.reference.digest": amdD.String(),
						"vnd.docker.reference.type":   "attestation-manifest",
					},
				},
			},
			mutate.IndexAddendum{
				Add: armAtt,
				Descriptor: v1.Descriptor{
					MediaType: types.OCIManifestSchema1,
					Platform:  &v1.Platform{OS: "unknown", Architecture: "unknown"},
					Annotations: map[string]string{
						"vnd.docker.reference.digest": armD.String(),
						"vnd.docker.reference.type":   "attestation-manifest",
					},
				},
			},
		)
		ref, _ := name.ParseReference(host+"/team/att502:v1", name.Insecure)
		if err := remote.WriteIndex(ref, idx); err != nil {
			t.Fatalf("remote.WriteIndex: %v", err)
		}
		idxDigest, _ := idx.Digest()
		indexRef := host + "/team/att502@" + idxDigest.String()
		failAtt.Store(true)

		fakeNow := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
		reader := newTestSourceReader(rt)
		reader.now = func() time.Time { return fakeNow }
		pod := makePod("prod", "api-1", "node-1", "api", host+"/team/att502:v1", indexRef)

		// Child 0 provenance succeeds, child 1 attestation hits 502 -> disagreement
		// caused by unreadable child must report registry_unavailable with transient TTL.
		first := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: nil})
		if len(first) != 1 || first[0].Unknown == nil || first[0].Unknown.Reason != SourceUnknownUnavailable || first[0].Provenance != ProvenanceUnreadable {
			t.Fatalf("first Read on child attestation 502 = %+v, want %s + provenance=%q", first, SourceUnknownUnavailable, ProvenanceUnreadable)
		}

		// Recovery at +10s still hits the 30s transient cache.
		failAtt.Store(false)
		fakeNow = fakeNow.Add(10 * time.Second)
		hitsBefore := rt.total.Load()
		second := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: nil})
		if rt.total.Load() != hitsBefore || second[0].Unknown == nil || second[0].Unknown.Reason != SourceUnknownUnavailable {
			t.Fatalf("at +10s expected transient cache hit, hits delta=%d res=%+v", rt.total.Load()-hitsBefore, second)
		}

		// At +35s (> 30s transient TTL, << 24h), cache expires and both children agree via provenance.
		fakeNow = fakeNow.Add(25 * time.Second)
		third := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: nil})
		if len(third) != 1 || third[0].Unknown != nil || third[0].Provenance != ProvenanceRead ||
			third[0].Source.Repository == nil || third[0].Source.Revision == nil {
			t.Fatalf("at +35s expected recovery to agreeing provenance, got %+v", third)
		}
	})
}

type childBlockingRT struct {
	base         http.RoundTripper
	blockedMatch string
	allow        *atomic.Bool
}

func (rt *childBlockingRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if !rt.allow.Load() && strings.Contains(req.URL.Path, rt.blockedMatch) {
		return nil, errBlockedPrivateHost
	}
	return rt.base.RoundTrip(req)
}

type callbackKeychain struct {
	base      authn.Keychain
	onResolve func()
}

func (k callbackKeychain) Resolve(res authn.Resource) (authn.Authenticator, error) {
	if k.onResolve != nil {
		k.onResolve()
	}
	return k.base.Resolve(res)
}

func TestSourceReader_AmbientCredentialFiveMinuteTTL(t *testing.T) {
	const (
		goodUser, goodPass = "radar-bot", "token-v1"
		badUser, badPass   = "radar-bot", "revoked-token"
	)
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(goodUser+":"+goodPass))
	var enforceAuth atomic.Bool
	var authedHits atomic.Int32
	host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if enforceAuth.Load() {
				if r.Header.Get("Authorization") != wantAuth {
					w.Header().Set("Www-Authenticate", `Basic realm="ambient-ttl"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				authedHits.Add(1)
			}
			next.ServeHTTP(w, r)
		})
	})
	img := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/ambient",
		"org.opencontainers.image.revision": "abcdef1",
	}, nil, time.Time{})
	digestRef, _ := pushSingleImage(t, host, "private/ambient", "v1", img)
	enforceAuth.Store(true)

	var useRevoked atomic.Bool
	fakeNow := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	reader := newSourceReader(newGuardedTransport(false), func(ctx context.Context, c credential, ref name.Reference) (authn.Keychain, string, bool) {
		if c.radar {
			if useRevoked.Load() {
				return staticAuthKeychain{auth: &authn.Basic{Username: badUser, Password: badPass}}, "", true
			}
			return staticAuthKeychain{auth: &authn.Basic{Username: goodUser, Password: goodPass}}, "", true
		}
		return clusterKeychain(ctx, c, ref)
	})
	reader.transport = rt
	reader.now = func() time.Time { return fakeNow }

	pod := makePod("prod", "amb-1", "node-1", "app", host+"/private/ambient:v1", digestRef)
	ambientReq := SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
		Access:   func(context.Context, *corev1.Pod) RegistryAccess { return RegistryAccess{RadarCredentials: true} },
	}

	// t=0: ambient credential succeeds.
	got := reader.Read(context.Background(), ambientReq)
	if len(got) != 1 || got[0].Unknown != nil || got[0].Source.Revision.Value != "abcdef1" {
		t.Fatalf("t=0 ambient got %+v", got)
	}

	// Rotate ambient credential to a rejected one. At +4m still cached.
	useRevoked.Store(true)
	fakeNow = fakeNow.Add(4 * time.Minute)
	got4m := reader.Read(context.Background(), ambientReq)
	if len(got4m) != 1 || got4m[0].Unknown != nil {
		t.Fatalf("at +4m expected cached ambient result, got %+v", got4m)
	}

	// At +5m01s: ambient 5m TTL expired -> re-fetches with rotated credential -> registry_auth_required.
	fakeNow = fakeNow.Add(61 * time.Second)
	got5m := reader.Read(context.Background(), ambientReq)
	if len(got5m) != 1 || got5m[0].Unknown == nil || got5m[0].Unknown.Reason != SourceUnknownAuthRequired {
		t.Fatalf("at +5m01s expected ambient expiry & auth_required, got %+v", got5m)
	}

	// Pull secret keyed by UID/RV stays cached for 1h (still cached at +10m).
	secret := makeDockerPullSecret("prod", "regcred", "uid-ps", "rv-1", host, goodUser, goodPass)
	pod.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "regcred"}}
	psReq := SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
		Access: func(context.Context, *corev1.Pod) RegistryAccess {
			return RegistryAccess{PullSecrets: []*corev1.Secret{secret}}
		},
	}
	gotPS := reader.Read(context.Background(), psReq)
	if len(gotPS) != 1 || gotPS[0].Unknown != nil {
		t.Fatalf("pull secret read got %+v", gotPS)
	}
	authedBefore := authedHits.Load()
	fakeNow = fakeNow.Add(30 * time.Minute)
	gotPS30m := reader.Read(context.Background(), psReq)
	if authedHits.Load() != authedBefore || gotPS30m[0].Unknown != nil {
		t.Fatalf("pull secret should remain cached at +30m (1h TTL): authedHits delta=%d res=%+v", authedHits.Load()-authedBefore, gotPS30m)
	}
}

type staticAuthKeychain struct{ auth authn.Authenticator }

func (s staticAuthKeychain) Resolve(authn.Resource) (authn.Authenticator, error) {
	return s.auth, nil
}

func TestSourceReader_SlowSARBudgetMemoizeAndConcurrentWaiters(t *testing.T) {
	t.Run("slow SAR respects budget context and memoizes per namespace and pull-secret set", func(t *testing.T) {
		host, rt := newSourceTestRegistry(t, nil)
		img := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/sar",
			"org.opencontainers.image.revision": "1234abc",
		}, nil, time.Time{})
		digestRef, _ := pushSingleImage(t, host, "team/sar", "v1", img)

		// Memoization check: 5 pods with same (ns, pullSecrets) + 1 pod with different pullSecret -> 2 Access calls.
		var accessCalls atomic.Int32
		pods := make([]*corev1.Pod, 0, 6)
		for i := range 5 {
			p := makePod("prod", fmt.Sprintf("p-%d", i), "node-1", "app", host+"/team/sar:v1", digestRef)
			p.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "b"}, {Name: "a"}}
			pods = append(pods, p)
		}
		pDiff := makePod("prod", "p-diff", "node-1", "app", host+"/team/sar:v1", digestRef)
		pDiff.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "c"}}
		pods = append(pods, pDiff)

		reader := newTestSourceReader(rt)
		_ = reader.Read(context.Background(), SourceRequest{
			Pods:     pods,
			Platform: amd64Platform,
			Access: func(ctx context.Context, pod *corev1.Pod) RegistryAccess {
				accessCalls.Add(1)
				return RegistryAccess{}
			},
		})
		if accessCalls.Load() != 2 {
			t.Fatalf("Access called %d times, want 2 (memoized per namespace+pullSecrets)", accessCalls.Load())
		}

		// Slow SAR blocks on ctx.Done() -> Read stops promptly within readBudget.
		slowReader := newTestSourceReader(rt)
		slowReader.readBudget = 80 * time.Millisecond
		slowReader.fetchTimeout = 80 * time.Millisecond
		start := time.Now()
		got := slowReader.Read(context.Background(), SourceRequest{
			Pods:     pods,
			Platform: amd64Platform,
			Access: func(ctx context.Context, pod *corev1.Pod) RegistryAccess {
				<-ctx.Done()
				return RegistryAccess{}
			},
		})
		if elapsed := time.Since(start); elapsed > 400*time.Millisecond {
			t.Fatalf("slow SAR Read took %v, expected prompt budget cutoff", elapsed)
		}
		if len(got) != 1 || got[0].Unknown == nil || got[0].Unknown.Reason != SourceUnknownBudgetExhausted {
			t.Fatalf("slow SAR result = %+v, want %s", got, SourceUnknownBudgetExhausted)
		}
	})

	t.Run("many distinct concurrent reads bound inflight and outstanding workers", func(t *testing.T) {
		var maxInflight atomic.Int32
		var maxOutstanding atomic.Int32
		var reader *SourceReader

		host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if reader != nil {
					reader.mu.Lock()
					inf := int32(len(reader.inflight))
					reader.mu.Unlock()
					for {
						cur := maxInflight.Load()
						if inf <= cur || maxInflight.CompareAndSwap(cur, inf) {
							break
						}
					}
					out := reader.outstanding.Load()
					for {
						cur := maxOutstanding.Load()
						if out <= cur || maxOutstanding.CompareAndSwap(cur, out) {
							break
						}
					}
				}
				time.Sleep(5 * time.Millisecond)
				next.ServeHTTP(w, r)
			})
		})

		const total = 24
		pods := make([]*corev1.Pod, total)
		for i := range total {
			img := makeImageWithConfig(t, map[string]string{
				"org.opencontainers.image.source":   "https://github.com/acme/conc",
				"org.opencontainers.image.revision": fmt.Sprintf("%07x", 0x2000000+i),
			}, nil, time.Time{})
			digestRef, _ := pushSingleImage(t, host, fmt.Sprintf("conc/app-%02d", i), "v1", img)
			pods[i] = makePod("prod", fmt.Sprintf("p-%02d", i), "node-1", "app", host+"/conc/app:v1", digestRef)
		}

		reader = newTestSourceReader(rt)
		var wg sync.WaitGroup
		results := make([][]ImageSource, total)
		for i := range total {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				results[idx] = reader.Read(context.Background(), SourceRequest{
					Pods:     []*corev1.Pod{pods[idx]},
					Platform: amd64Platform,
				})
			}(i)
		}
		wg.Wait()

		if maxInflight.Load() > sourceFetchSlots {
			t.Fatalf("maxInflight = %d, want <= %d (slots)", maxInflight.Load(), sourceFetchSlots)
		}
		if maxOutstanding.Load() > maxOutstandingLookups {
			t.Fatalf("maxOutstanding = %d, want <= %d", maxOutstanding.Load(), maxOutstandingLookups)
		}
		for i, res := range results {
			if len(res) != 1 || res[0].Unknown != nil {
				t.Fatalf("concurrent read %d failed: %+v", i, res)
			}
		}
	})

	t.Run("one canceled waiter does not abort shared fetch for remaining waiter", func(t *testing.T) {
		var manifestHits atomic.Int32
		entered := make(chan struct{}, 1)
		release := make(chan struct{})

		host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/manifests/") {
					if manifestHits.Add(1) == 1 {
						select {
						case entered <- struct{}{}:
						default:
						}
						<-release
					}
				}
				next.ServeHTTP(w, r)
			})
		})
		img := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/shared",
			"org.opencontainers.image.revision": "deadbee",
		}, nil, time.Time{})
		digestRef, _ := pushSingleImage(t, host, "team/shared", "v1", img)
		manifestHits.Store(0)

		reader := newTestSourceReader(rt)
		pod := makePod("prod", "p1", "node-1", "app", host+"/team/shared:v1", digestRef)

		ctxA, cancelA := context.WithCancel(context.Background())
		doneA := make(chan []ImageSource, 1)
		doneB := make(chan []ImageSource, 1)

		go func() {
			doneA <- reader.Read(ctxA, SourceRequest{Pods: []*corev1.Pod{pod}, Platform: amd64Platform})
		}()
		<-entered

		go func() {
			doneB <- reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: amd64Platform})
		}()
		// Wait until B has attached to the singleflight entry (2 waiters).
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			reader.mu.Lock()
			attached := false
			for _, f := range reader.inflight {
				f.mu.Lock()
				if len(f.waiterSet) >= 2 {
					attached = true
				}
				f.mu.Unlock()
			}
			reader.mu.Unlock()
			if attached {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}

		// Cancel A while B still needs the shared fetch.
		cancelA()
		gotA := <-doneA
		if len(gotA) != 1 || gotA[0].Unknown == nil || gotA[0].Unknown.Reason != SourceUnknownBudgetExhausted {
			t.Fatalf("canceled waiter A got %+v, want %s", gotA, SourceUnknownBudgetExhausted)
		}

		// Release the registry and confirm B receives the shared result from the single fetch.
		close(release)
		gotB := <-doneB
		if len(gotB) != 1 || gotB[0].Unknown != nil || gotB[0].Source.Revision == nil || gotB[0].Source.Revision.Value != "deadbee" {
			t.Fatalf("remaining waiter B got %+v, want shared success deadbee", gotB)
		}
		if manifestHits.Load() != 1 {
			t.Fatalf("manifestHits = %d, want 1", manifestHits.Load())
		}
	})
}

func TestSourceReader_ProvenancePartialPreservesConfigAndPrivateHostParity(t *testing.T) {
	t.Run("provenance 429 preserves config evidence and sets provenance=unreadable plus host backoff", func(t *testing.T) {
		var failAtt atomic.Bool
		var attDigest atomic.Value

		host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if failAtt.Load() {
					if d, ok := attDigest.Load().(string); ok && strings.Contains(r.URL.Path, d) {
						w.WriteHeader(http.StatusTooManyRequests)
						return
					}
				}
				next.ServeHTTP(w, r)
			})
		})
		child := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/partial-429",
			"org.opencontainers.image.revision": "abcdef1",
		}, nil, time.Time{})
		childDigest, _ := child.Digest()
		provLayer := static.NewLayer(loadRadarProvenanceForDigest(t, childDigest), types.MediaType("application/vnd.in-toto+json"))
		att := buildAttestationManifest(t, mutate.Addendum{
			Layer:       provLayer,
			MediaType:   types.MediaType("application/vnd.in-toto+json"),
			Annotations: map[string]string{"in-toto.io/predicate-type": "https://slsa.dev/provenance/v1"},
		})
		aDigest, _ := att.Digest()
		attDigest.Store(aDigest.String())
		indexDigest, _, _ := pushIndexWithAttestation(t, host, "acme/partial429", "v1", child, att)
		failAtt.Store(true)

		reader := newTestSourceReader(rt)
		pod := makePod("prod", "p1", "node-1", "app", host+"/acme/partial429:v1", indexDigest)
		got := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: amd64Platform})
		if len(got) != 1 || got[0].Unknown != nil {
			t.Fatalf("429 on provenance got %+v, want preserved config evidence", got)
		}
		if got[0].Provenance != ProvenanceUnreadable {
			t.Fatalf("Provenance = %q, want %q", got[0].Provenance, ProvenanceUnreadable)
		}
		if got[0].Source.Repository == nil || got[0].Source.Repository.Value != "https://github.com/acme/partial-429" ||
			got[0].Source.Revision == nil || got[0].Source.Revision.Value != "abcdef1" {
			t.Fatalf("config labels lost on provenance 429: %+v", got[0].Source)
		}
		if !reader.rateLimited(host, false) {
			t.Fatalf("expected registry host %q to be backed off after provenance 429", host)
		}
	})

	t.Run("provenance deadline preserves config evidence with provenance=unreadable", func(t *testing.T) {
		var hangAtt atomic.Bool
		var attDigest atomic.Value

		host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if hangAtt.Load() {
					if d, ok := attDigest.Load().(string); ok && strings.Contains(r.URL.Path, d) {
						<-r.Context().Done()
						return
					}
				}
				next.ServeHTTP(w, r)
			})
		})
		child := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/partial-deadline",
			"org.opencontainers.image.revision": "fedcba9",
		}, nil, time.Time{})
		childDigest, _ := child.Digest()
		provLayer := static.NewLayer(loadRadarProvenanceForDigest(t, childDigest), types.MediaType("application/vnd.in-toto+json"))
		att := buildAttestationManifest(t, mutate.Addendum{
			Layer:       provLayer,
			MediaType:   types.MediaType("application/vnd.in-toto+json"),
			Annotations: map[string]string{"in-toto.io/predicate-type": "https://slsa.dev/provenance/v1"},
		})
		aDigest, _ := att.Digest()
		attDigest.Store(aDigest.String())
		indexDigest, _, _ := pushIndexWithAttestation(t, host, "acme/partialdl", "v1", child, att)
		hangAtt.Store(true)

		reader := newTestSourceReader(rt)
		reader.readBudget = 300 * time.Millisecond
		reader.fetchTimeout = 300 * time.Millisecond

		pod := makePod("prod", "p1", "node-1", "app", host+"/acme/partialdl:v1", indexDigest)
		got := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: amd64Platform})
		if len(got) != 1 || got[0].Unknown != nil {
			t.Fatalf("provenance deadline got %+v, want preserved config evidence", got)
		}
		if got[0].Provenance != ProvenanceUnreadable {
			t.Fatalf("Provenance = %q, want %q", got[0].Provenance, ProvenanceUnreadable)
		}
		if got[0].Source.Repository == nil || got[0].Source.Repository.Value != "https://github.com/acme/partial-deadline" ||
			got[0].Source.Revision == nil || got[0].Source.Revision.Value != "fedcba9" {
			t.Fatalf("config labels lost on provenance deadline: %+v", got[0].Source)
		}
	})

	t.Run("authenticated reads reach a second private host only after the named registry was dialed on a private address", func(t *testing.T) {
		prev := SetTestRegistryTransport(nil)
		t.Cleanup(func() { SetTestRegistryTransport(prev) })

		reader := newSourceReader(newGuardedTransport(true), clusterKeychain)

		anonRT, closeAnon := reader.roundTripper(true, false)
		defer closeAnon()
		authRT, closeAuth := reader.roundTripper(true, true)
		defer closeAuth()

		anonGuard, ok := anonRT.(*guardedTransport)
		if !ok {
			t.Fatalf("expected *guardedTransport, got %T", anonRT)
		}
		authGuard, ok := authRT.(*guardedTransport)
		if !ok {
			t.Fatalf("expected *guardedTransport, got %T", authRT)
		}
		if anonGuard.anyPrivate || anonGuard.privateAfterNamed {
			t.Fatal("anonymous roundTripper must not allow private hosts beyond the named registry")
		}
		if authGuard.anyPrivate || !authGuard.privateAfterNamed {
			t.Fatalf("authenticated roundTripper: anyPrivate=%v privateAfterNamed=%v, want false/true", authGuard.anyPrivate, authGuard.privateAfterNamed)
		}
		if !authGuard.tlsForCredentials || authGuard.requireTLS {
			t.Fatalf("unexpected TLS settings: tlsForCredentials=%v requireTLS=%v", authGuard.tlsForCredentials, authGuard.requireTLS)
		}

		secondPrivateIP := net.ParseIP("10.0.0.12")
		// Before the named registry was reached on a private address (a public
		// registry, or a name that answered private only to a separate lookup),
		// a second private host stays blocked.
		if authGuard.ipAllowed(secondPrivateIP, false) {
			t.Fatal("authenticated guard must block a second private host until the named registry was dialed privately")
		}
		authGuard.namedDialedPrivate.Store(true)

		// After that, a second private host is allowed only when authenticated;
		// link-local metadata and loopback remain blocked even when authenticated.
		linkLocalIP := net.ParseIP("169.254.169.254")
		loopbackIP := net.ParseIP("127.0.0.1")

		if anonGuard.ipAllowed(secondPrivateIP, false) {
			t.Fatal("anonymous guard must block non-named private IP")
		}
		if !authGuard.ipAllowed(secondPrivateIP, false) {
			t.Fatal("authenticated guard must allow second private token/blob IP")
		}
		if authGuard.ipAllowed(linkLocalIP, false) {
			t.Fatal("authenticated guard must still block link-local metadata IP")
		}
		if authGuard.ipAllowed(loopbackIP, true) {
			t.Fatal("strict authenticated guard must still block loopback IP")
		}

		// Verify RoundTrip on anonymous guard returns errBlockedPrivateHost for
		// a non-named private IP so fetchGroup retries with authenticated credentials.
		req, _ := http.NewRequestWithContext(withRegistryHost(context.Background(), "10.0.0.10:443"), http.MethodGet, "https://10.0.0.12/v2/token", nil)
		_, err := anonGuard.RoundTrip(req)
		if !isBlocked(err) || err == nil || !strings.Contains(err.Error(), "private redirect host") {
			t.Fatalf("anonymous second-private RoundTrip err = %v, want errBlockedPrivateHost", err)
		}
	})
}

func TestSourceReader_PassesImageRefForCreatedStalenessOwnerMatch(t *testing.T) {
	host, rt := newSourceTestRegistry(t, nil)
	reader := newTestSourceReader(rt)

	// Argo CD real case: base image created label is months older than config created,
	// while org.opencontainers.image.source matches the image ref owner ("argoproj").
	argoImg := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.created": "2026-04-21T00:00:00Z",
		"org.opencontainers.image.source":  "https://github.com/argoproj/argo-cd",
	}, nil, time.Date(2026, 8, 27, 0, 0, 0, 0, time.UTC))
	argoDigest, _ := pushSingleImage(t, host, "argoproj/argocd", "v3.5.2", argoImg)

	// App built FROM a third-party labelled base: owner mismatch keeps repo suspect.
	baseImg := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.created":  "2026-04-21T00:00:00Z",
		"org.opencontainers.image.source":   "https://github.com/chainguard-images/images",
		"org.opencontainers.image.revision": "abcdef1",
	}, nil, time.Date(2026, 8, 27, 0, 0, 0, 0, time.UTC))
	appDigest, _ := pushSingleImage(t, host, "acme/my-app", "v1.0.0", baseImg)

	pods := []*corev1.Pod{
		makePod("argocd", "argocd-server-0", "node-1", "argocd-server", host+"/argoproj/argocd:v3.5.2", argoDigest),
		makePod("prod", "my-app-0", "node-1", "app", host+"/acme/my-app:v1.0.0", appDigest),
	}
	got := reader.Read(context.Background(), SourceRequest{
		Pods:     pods,
		Platform: amd64Platform,
	})
	if len(got) != 2 {
		t.Fatalf("got %d rows, want 2: %+v", len(got), got)
	}
	byContainer := map[string]ImageSource{}
	for _, row := range got {
		byContainer[row.Container] = row
	}

	argo := byContainer["argocd-server"]
	if argo.Source.Repository == nil || argo.Source.Repository.Value != "https://github.com/argoproj/argo-cd" || argo.Source.Repository.Suspect != "" {
		t.Fatalf("argocd-server repo = %+v, want non-suspect https://github.com/argoproj/argo-cd", argo.Source.Repository)
	}

	app := byContainer["app"]
	if app.Source.Repository == nil || app.Source.Repository.Suspect != imagesource.SuspectMayBeInherited {
		t.Fatalf("app repo = %+v, want suspect may_be_inherited", app.Source.Repository)
	}
	if app.Source.Revision == nil || app.Source.Revision.Suspect != imagesource.SuspectMayBeInherited {
		t.Fatalf("app rev = %+v, want suspect may_be_inherited", app.Source.Revision)
	}
}

func TestSourceReader_MultiArchConservativeEvidenceMerge(t *testing.T) {
	const (
		wantRepo = "https://github.com/skyhook-io/radar"
		wantRev  = "fcfc5a7ea5eb4e0aea98f0f8f8724af43e2baf71"
	)

	makeAttestation := func(t *testing.T, child v1.Image) (v1.Image, v1.Hash) {
		t.Helper()
		d, err := child.Digest()
		if err != nil {
			t.Fatalf("child.Digest: %v", err)
		}
		provLayer := static.NewLayer(loadRadarProvenanceForDigest(t, d), types.MediaType("application/vnd.in-toto+json"))
		att := buildAttestationManifest(t, mutate.Addendum{
			Layer:       provLayer,
			MediaType:   types.MediaType("application/vnd.in-toto+json"),
			Annotations: map[string]string{"in-toto.io/predicate-type": "https://slsa.dev/provenance/v1"},
		})
		return att, d
	}

	t.Run("amd64 provenance plus arm64 oci-label with same values downgrades to oci-label and provenance none", func(t *testing.T) {
		host, rt := newSourceTestRegistry(t, nil)

		// amd64 has BuildKit provenance (plus an unrelated inherited base label that must not leak).
		amdImg := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/base/distroless",
			"org.opencontainers.image.revision": "1111111111111111111111111111111111111111",
		}, nil, time.Time{})
		amdAtt, amdDigest := makeAttestation(t, amdImg)

		// arm64 has no provenance, only OCI labels with the same repo and commit.
		armImg := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   wantRepo,
			"org.opencontainers.image.revision": wantRev,
		}, nil, time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))

		idx := mutate.AppendManifests(
			mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
			mutate.IndexAddendum{
				Add:        amdImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}},
			},
			mutate.IndexAddendum{
				Add:        armImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}},
			},
			mutate.IndexAddendum{
				Add: amdAtt,
				Descriptor: v1.Descriptor{
					MediaType: types.OCIManifestSchema1,
					Platform:  &v1.Platform{OS: "unknown", Architecture: "unknown"},
					Annotations: map[string]string{
						"vnd.docker.reference.digest": amdDigest.String(),
						"vnd.docker.reference.type":   "attestation-manifest",
					},
				},
			},
		)
		ref, _ := name.ParseReference(host+"/team/mixed-prov-label:v1", name.Insecure)
		if err := remote.WriteIndex(ref, idx); err != nil {
			t.Fatalf("remote.WriteIndex: %v", err)
		}
		idxDigest, _ := idx.Digest()
		indexRef := host + "/team/mixed-prov-label@" + idxDigest.String()

		reader := newTestSourceReader(rt)
		pod := makePod("prod", "api-1", "node-1", "api", host+"/team/mixed-prov-label:v1", indexRef)
		got := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: nil})
		if len(got) != 1 || got[0].Unknown != nil {
			t.Fatalf("got %+v, want merged success", got)
		}
		row := got[0]
		if !row.PlatformAssumed || row.Platform != "" {
			t.Fatalf("Platform=%q PlatformAssumed=%v, want empty and true", row.Platform, row.PlatformAssumed)
		}
		if row.Provenance != ProvenanceNone {
			t.Fatalf("Provenance = %q, want %q (must not report read when arm64 lacked provenance)", row.Provenance, ProvenanceNone)
		}
		if row.Source.Repository == nil || row.Source.Repository.Value != wantRepo || row.Source.Repository.Origin != imagesource.OriginOCILabel || row.Source.Repository.Suspect != "" {
			t.Fatalf("Repository = %+v, want %q from %q", row.Source.Repository, wantRepo, imagesource.OriginOCILabel)
		}
		if row.Source.Revision == nil || row.Source.Revision.Value != wantRev || row.Source.Revision.Origin != imagesource.OriginOCILabel || row.Source.Revision.Suspect != "" {
			t.Fatalf("Revision = %+v, want %q from %q", row.Source.Revision, wantRev, imagesource.OriginOCILabel)
		}
	})

	t.Run("all children with matching provenance keep provenance origin and status read", func(t *testing.T) {
		host, rt := newSourceTestRegistry(t, nil)

		amdImg := makeImageWithConfig(t, map[string]string{"org.opencontainers.image.title": "amd"}, nil, time.Time{})
		armImg := makeImageWithConfig(t, map[string]string{"org.opencontainers.image.title": "arm"}, nil, time.Time{})
		amdAtt, amdDigest := makeAttestation(t, amdImg)
		armAtt, armDigest := makeAttestation(t, armImg)

		idx := mutate.AppendManifests(
			mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
			mutate.IndexAddendum{
				Add:        amdImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}},
			},
			mutate.IndexAddendum{
				Add:        armImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}},
			},
			mutate.IndexAddendum{
				Add: amdAtt,
				Descriptor: v1.Descriptor{
					MediaType: types.OCIManifestSchema1,
					Platform:  &v1.Platform{OS: "unknown", Architecture: "unknown"},
					Annotations: map[string]string{
						"vnd.docker.reference.digest": amdDigest.String(),
						"vnd.docker.reference.type":   "attestation-manifest",
					},
				},
			},
			mutate.IndexAddendum{
				Add: armAtt,
				Descriptor: v1.Descriptor{
					MediaType: types.OCIManifestSchema1,
					Platform:  &v1.Platform{OS: "unknown", Architecture: "unknown"},
					Annotations: map[string]string{
						"vnd.docker.reference.digest": armDigest.String(),
						"vnd.docker.reference.type":   "attestation-manifest",
					},
				},
			},
		)
		ref, _ := name.ParseReference(host+"/team/both-prov:v1", name.Insecure)
		if err := remote.WriteIndex(ref, idx); err != nil {
			t.Fatalf("remote.WriteIndex: %v", err)
		}
		idxDigest, _ := idx.Digest()
		indexRef := host + "/team/both-prov@" + idxDigest.String()

		reader := newTestSourceReader(rt)
		pod := makePod("prod", "api-1", "node-1", "api", host+"/team/both-prov:v1", indexRef)
		got := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: nil})
		if len(got) != 1 || got[0].Unknown != nil {
			t.Fatalf("got %+v, want merged success", got)
		}
		row := got[0]
		if !row.PlatformAssumed || row.Platform != "" {
			t.Fatalf("Platform=%q PlatformAssumed=%v, want empty and true", row.Platform, row.PlatformAssumed)
		}
		if row.Provenance != ProvenanceRead {
			t.Fatalf("Provenance = %q, want %q", row.Provenance, ProvenanceRead)
		}
		if row.Source.Repository == nil || row.Source.Repository.Value != wantRepo || row.Source.Repository.Origin != imagesource.OriginProvenance {
			t.Fatalf("Repository = %+v, want %q from %q", row.Source.Repository, wantRepo, imagesource.OriginProvenance)
		}
		if row.Source.Revision == nil || row.Source.Revision.Value != wantRev || row.Source.Revision.Origin != imagesource.OriginProvenance {
			t.Fatalf("Revision = %+v, want %q from %q", row.Source.Revision, wantRev, imagesource.OriginProvenance)
		}
	})

	t.Run("differing suspect flags across children report platform_unknown", func(t *testing.T) {
		host, rt := newSourceTestRegistry(t, nil)

		amdImg := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/suspect-diff",
			"org.opencontainers.image.revision": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			"org.opencontainers.image.created":  "2026-08-27T00:00:00Z",
		}, nil, time.Date(2026, 8, 27, 0, 10, 0, 0, time.UTC))
		armImg := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/suspect-diff",
			"org.opencontainers.image.revision": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			"org.opencontainers.image.created":  "2026-04-01T00:00:00Z",
		}, nil, time.Date(2026, 8, 27, 0, 10, 0, 0, time.UTC))

		idx := mutate.AppendManifests(
			mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
			mutate.IndexAddendum{
				Add:        amdImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}},
			},
			mutate.IndexAddendum{
				Add:        armImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}},
			},
		)
		ref, _ := name.ParseReference(host+"/other/suspect-diff:v1", name.Insecure)
		if err := remote.WriteIndex(ref, idx); err != nil {
			t.Fatalf("remote.WriteIndex: %v", err)
		}
		idxDigest, _ := idx.Digest()
		indexRef := host + "/other/suspect-diff@" + idxDigest.String()

		reader := newTestSourceReader(rt)
		pod := makePod("prod", "api-1", "node-1", "api", host+"/other/suspect-diff:v1", indexRef)
		got := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: nil})
		if len(got) != 1 || got[0].Unknown == nil || got[0].Unknown.Reason != SourceUnknownPlatformUnknown {
			t.Fatalf("differing suspect flags got %+v, want %s", got, SourceUnknownPlatformUnknown)
		}
		if !got[0].PlatformAssumed || got[0].Platform != "" {
			t.Fatalf("Platform=%q PlatformAssumed=%v, want empty and true", got[0].Platform, got[0].PlatformAssumed)
		}
	})

	t.Run("same values with differing non-provenance origins pick weakest origin per field", func(t *testing.T) {
		host, rt := newSourceTestRegistry(t, nil)

		// amd64: oci-label repo + image-env rev (unpaired)
		amdImg := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source": "https://github.com/acme/per-field",
		}, []string{
			"DD_GIT_COMMIT_SHA=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		}, time.Time{})
		// arm64: label-schema repo + image-env rev (unpaired)
		armImg := makeImageWithConfig(t, map[string]string{
			"org.label-schema.vcs-url": "https://github.com/acme/per-field",
		}, []string{
			"DD_GIT_COMMIT_SHA=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		}, time.Time{})

		idx := mutate.AppendManifests(
			mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
			mutate.IndexAddendum{
				Add:        amdImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}},
			},
			mutate.IndexAddendum{
				Add:        armImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}},
			},
		)
		ref, _ := name.ParseReference(host+"/acme/per-field:v1", name.Insecure)
		if err := remote.WriteIndex(ref, idx); err != nil {
			t.Fatalf("remote.WriteIndex: %v", err)
		}
		idxDigest, _ := idx.Digest()
		indexRef := host + "/acme/per-field@" + idxDigest.String()

		reader := newTestSourceReader(rt)
		pod := makePod("prod", "api-1", "node-1", "api", host+"/acme/per-field:v1", indexRef)
		got := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: nil})
		if len(got) != 1 || got[0].Unknown != nil {
			t.Fatalf("got %+v, want merged success", got)
		}
		row := got[0]
		if !row.PlatformAssumed || row.Platform != "" {
			t.Fatalf("Platform=%q PlatformAssumed=%v, want empty and true", row.Platform, row.PlatformAssumed)
		}
		if row.Provenance != ProvenanceNone {
			t.Fatalf("Provenance = %q, want %q", row.Provenance, ProvenanceNone)
		}
		if row.Source.Repository == nil || row.Source.Repository.Origin != imagesource.OriginLabelSchema || row.Source.Repository.Suspect != "" {
			t.Fatalf("Repository = %+v, want origin %q", row.Source.Repository, imagesource.OriginLabelSchema)
		}
		if row.Source.Revision == nil || row.Source.Revision.Origin != imagesource.OriginImageEnv || row.Source.Revision.Suspect != imagesource.SuspectUnpaired {
			t.Fatalf("Revision = %+v, want origin %q suspect %q", row.Source.Revision, imagesource.OriginImageEnv, imagesource.SuspectUnpaired)
		}
	})
}

func TestSourceReader_UnreadableProvenanceOnUnlabeledImage(t *testing.T) {
	t.Run("single-platform unlabeled image reports provenance failure reason instead of no_source_metadata", func(t *testing.T) {
		cases := []struct {
			name       string
			mode       string // "502", "429", "deadline"
			wantReason string
			wantBackof bool
		}{
			{name: "502 maps to registry_unavailable", mode: "502", wantReason: SourceUnknownUnavailable},
			{name: "429 maps to rate_limited", mode: "429", wantReason: SourceUnknownRateLimited, wantBackof: true},
			{name: "deadline maps to budget_exhausted", mode: "deadline", wantReason: SourceUnknownBudgetExhausted},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var failAtt atomic.Bool
				var attDigest atomic.Value

				host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if failAtt.Load() {
							if d, ok := attDigest.Load().(string); ok && strings.Contains(r.URL.Path, d) {
								switch tc.mode {
								case "502":
									w.WriteHeader(http.StatusBadGateway)
									return
								case "429":
									w.WriteHeader(http.StatusTooManyRequests)
									return
								case "deadline":
									<-r.Context().Done()
									return
								}
							}
						}
						next.ServeHTTP(w, r)
					})
				})

				child := makeImageWithConfig(t, nil, nil, time.Time{})
				childDigest, _ := child.Digest()
				provLayer := static.NewLayer(loadRadarProvenanceForDigest(t, childDigest), types.MediaType("application/vnd.in-toto+json"))
				att := buildAttestationManifest(t, mutate.Addendum{
					Layer:       provLayer,
					MediaType:   types.MediaType("application/vnd.in-toto+json"),
					Annotations: map[string]string{"in-toto.io/predicate-type": "https://slsa.dev/provenance/v1"},
				})
				aDigest, _ := att.Digest()
				attDigest.Store(aDigest.String())
				indexDigest, _, _ := pushIndexWithAttestation(t, host, "acme/unlabeled-"+tc.mode, "v1", child, att)
				failAtt.Store(true)

				reader := newTestSourceReader(rt)
				if tc.mode == "deadline" {
					reader.readBudget = 300 * time.Millisecond
					reader.fetchTimeout = 300 * time.Millisecond
				}
				pod := makePod("prod", "p1", "node-1", "app", host+"/acme/unlabeled-"+tc.mode+":v1", indexDigest)
				got := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: amd64Platform})
				if len(got) != 1 || got[0].Unknown == nil || got[0].Unknown.Reason != tc.wantReason {
					t.Fatalf("got %+v, want unknown.reason=%q", got, tc.wantReason)
				}
				if got[0].Provenance != ProvenanceUnreadable {
					t.Fatalf("Provenance = %q, want %q", got[0].Provenance, ProvenanceUnreadable)
				}
				if tc.wantBackof && !reader.rateLimited(host, false) {
					t.Fatalf("expected registry host %q to be backed off after provenance 429", host)
				}

				// When fallback facts exist (commit-like tag or pod-env), Unknown stays nil and facts are kept.
				if tc.mode == "502" {
					podWithTag := makePod("prod", "p2", "node-1", "app", host+"/acme/unlabeled-"+tc.mode+":abcdef1", indexDigest)
					gotTag := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{podWithTag}, Platform: amd64Platform})
					if len(gotTag) != 1 || gotTag[0].Unknown != nil || gotTag[0].Provenance != ProvenanceUnreadable ||
						gotTag[0].Source.RevisionCandidate == nil || gotTag[0].Source.RevisionCandidate.Value != "abcdef1" {
						t.Fatalf("fallback tag got %+v, want RevisionCandidate=abcdef1 with unknown=nil and provenance=unreadable", gotTag)
					}

					podWithEnv := makePod("prod", "p3", "node-1", "app", host+"/acme/unlabeled-"+tc.mode+":v1", indexDigest)
					podWithEnv.Spec.Containers[0].Env = []corev1.EnvVar{{Name: envDDGitCommitSHA, Value: "abcdef1"}}
					gotEnv := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{podWithEnv}, Platform: amd64Platform})
					if len(gotEnv) != 1 || gotEnv[0].Unknown != nil || gotEnv[0].Provenance != ProvenanceUnreadable ||
						gotEnv[0].Source.Revision == nil || gotEnv[0].Source.Revision.Value != "abcdef1" {
						t.Fatalf("fallback pod-env got %+v, want Revision=abcdef1 with unknown=nil and provenance=unreadable", gotEnv)
					}
				}
			})
		}
	})

	t.Run("multi-arch unlabeled children with unreadable provenance report provenance failure reason", func(t *testing.T) {
		cases := []struct {
			name       string
			mode       string // "502", "429", "deadline"
			wantReason string
			wantBackof bool
		}{
			{name: "502 maps to registry_unavailable", mode: "502", wantReason: SourceUnknownUnavailable},
			{name: "429 maps to rate_limited", mode: "429", wantReason: SourceUnknownRateLimited, wantBackof: true},
			{name: "deadline maps to budget_exhausted", mode: "deadline", wantReason: SourceUnknownBudgetExhausted},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var failAtt atomic.Bool
				var armAttDigest atomic.Value

				host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if failAtt.Load() {
							if d, ok := armAttDigest.Load().(string); ok && strings.Contains(r.URL.Path, d) {
								switch tc.mode {
								case "502":
									w.WriteHeader(http.StatusBadGateway)
									return
								case "429":
									w.WriteHeader(http.StatusTooManyRequests)
									return
								case "deadline":
									<-r.Context().Done()
									return
								}
							}
						}
						next.ServeHTTP(w, r)
					})
				})

				// Distinct unlabeled children (different timestamps so distinct digests).
				amdImg := makeImageWithConfig(t, nil, nil, time.Date(2026, 8, 27, 0, 0, 0, 0, time.UTC))
				armImg := makeImageWithConfig(t, nil, nil, time.Date(2026, 8, 27, 0, 1, 0, 0, time.UTC))
				armD, _ := armImg.Digest()

				// amd64 has no attestation (provenance=none); arm64 has an attestation that fails.
				// Both children produce empty evidence, so childrenEvidenceAgree returns true.
				armProv := static.NewLayer(loadRadarProvenanceForDigest(t, armD), types.MediaType("application/vnd.in-toto+json"))
				armAtt := buildAttestationManifest(t, mutate.Addendum{
					Layer:       armProv,
					MediaType:   types.MediaType("application/vnd.in-toto+json"),
					Annotations: map[string]string{"in-toto.io/predicate-type": "https://slsa.dev/provenance/v1"},
				})
				ad, _ := armAtt.Digest()
				armAttDigest.Store(ad.String())

				idx := mutate.AppendManifests(
					mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
					mutate.IndexAddendum{
						Add:        amdImg,
						Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}},
					},
					mutate.IndexAddendum{
						Add:        armImg,
						Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}},
					},
					mutate.IndexAddendum{
						Add: armAtt,
						Descriptor: v1.Descriptor{
							MediaType: types.OCIManifestSchema1,
							Platform:  &v1.Platform{OS: "unknown", Architecture: "unknown"},
							Annotations: map[string]string{
								"vnd.docker.reference.digest": armD.String(),
								"vnd.docker.reference.type":   "attestation-manifest",
							},
						},
					},
				)
				repo := "team/ma-unlabeled-" + tc.mode
				ref, _ := name.ParseReference(host+"/"+repo+":v1", name.Insecure)
				if err := remote.WriteIndex(ref, idx); err != nil {
					t.Fatalf("remote.WriteIndex: %v", err)
				}
				idxDigest, _ := idx.Digest()
				indexRef := host + "/" + repo + "@" + idxDigest.String()
				failAtt.Store(true)

				reader := newTestSourceReader(rt)
				if tc.mode == "deadline" {
					reader.readBudget = 300 * time.Millisecond
					reader.fetchTimeout = 300 * time.Millisecond
				}
				pod := makePod("prod", "api-1", "node-1", "api", host+"/"+repo+":v1", indexRef)
				got := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: nil})
				if len(got) != 1 || got[0].Unknown == nil || got[0].Unknown.Reason != tc.wantReason {
					t.Fatalf("got %+v, want unknown.reason=%q", got, tc.wantReason)
				}
				if got[0].Provenance != ProvenanceUnreadable {
					t.Fatalf("Provenance = %q, want %q", got[0].Provenance, ProvenanceUnreadable)
				}
				if tc.wantBackof && !reader.rateLimited(host, false) {
					t.Fatalf("expected registry host %q to be backed off after provenance 429", host)
				}
			})
		}
	})

	t.Run("multi-arch agreeing labeled children preserve labels when provenance fails", func(t *testing.T) {
		var failAtt atomic.Bool
		var armAttDigest atomic.Value

		host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if failAtt.Load() {
					if d, ok := armAttDigest.Load().(string); ok && strings.Contains(r.URL.Path, d) {
						w.WriteHeader(http.StatusBadGateway)
						return
					}
				}
				next.ServeHTTP(w, r)
			})
		})

		labels := map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/ma-labeled",
			"org.opencontainers.image.revision": "abcdef1",
		}
		amdImg := makeImageWithConfig(t, labels, nil, time.Date(2026, 8, 27, 0, 0, 0, 0, time.UTC))
		armImg := makeImageWithConfig(t, labels, nil, time.Date(2026, 8, 27, 0, 1, 0, 0, time.UTC))
		armD, _ := armImg.Digest()

		armProv := static.NewLayer(loadRadarProvenanceForDigest(t, armD), types.MediaType("application/vnd.in-toto+json"))
		armAtt := buildAttestationManifest(t, mutate.Addendum{
			Layer:       armProv,
			MediaType:   types.MediaType("application/vnd.in-toto+json"),
			Annotations: map[string]string{"in-toto.io/predicate-type": "https://slsa.dev/provenance/v1"},
		})
		ad, _ := armAtt.Digest()
		armAttDigest.Store(ad.String())

		idx := mutate.AppendManifests(
			mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
			mutate.IndexAddendum{
				Add:        amdImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}},
			},
			mutate.IndexAddendum{
				Add:        armImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}},
			},
			mutate.IndexAddendum{
				Add: armAtt,
				Descriptor: v1.Descriptor{
					MediaType: types.OCIManifestSchema1,
					Platform:  &v1.Platform{OS: "unknown", Architecture: "unknown"},
					Annotations: map[string]string{
						"vnd.docker.reference.digest": armD.String(),
						"vnd.docker.reference.type":   "attestation-manifest",
					},
				},
			},
		)
		ref, _ := name.ParseReference(host+"/team/ma-labeled:v1", name.Insecure)
		if err := remote.WriteIndex(ref, idx); err != nil {
			t.Fatalf("remote.WriteIndex: %v", err)
		}
		idxDigest, _ := idx.Digest()
		indexRef := host + "/team/ma-labeled@" + idxDigest.String()
		failAtt.Store(true)

		reader := newTestSourceReader(rt)
		pod := makePod("prod", "api-1", "node-1", "api", host+"/team/ma-labeled:v1", indexRef)
		got := reader.Read(context.Background(), SourceRequest{Pods: []*corev1.Pod{pod}, Platform: nil})
		if len(got) != 1 || got[0].Unknown != nil {
			t.Fatalf("got %+v, want preserved labels with unknown=nil", got)
		}
		if got[0].Provenance != ProvenanceUnreadable {
			t.Fatalf("Provenance = %q, want %q", got[0].Provenance, ProvenanceUnreadable)
		}
		if got[0].Source.Repository == nil || got[0].Source.Repository.Value != "https://github.com/acme/ma-labeled" ||
			got[0].Source.Revision == nil || got[0].Source.Revision.Value != "abcdef1" {
			t.Fatalf("labels lost on provenance 502: %+v", got[0].Source)
		}
	})
}

func startTestConnectProxy(t *testing.T, routes map[string]string) *url.URL {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		target, ok := routes[r.Host]
		if !ok {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		upstream, err := net.DialTimeout("tcp", target, 2*time.Second)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			_ = upstream.Close()
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		clientConn, _, err := hj.Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		_, _ = io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() {
			defer upstream.Close()
			defer clientConn.Close()
			_, _ = io.Copy(upstream, clientConn)
		}()
		go func() {
			defer upstream.Close()
			defer clientConn.Close()
			_, _ = io.Copy(clientConn, upstream)
		}()
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse proxy url: %v", err)
	}
	return u
}

func startTestDNSResolver(t *testing.T, records map[string][4]byte) *net.Resolver {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen udp dns: %v", err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	go func() {
		buf := make([]byte, 512)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var msg dnsmessage.Message
			if err := msg.Unpack(buf[:n]); err != nil || len(msg.Questions) == 0 {
				continue
			}
			q := msg.Questions[0]
			resp := dnsmessage.Message{
				Header: dnsmessage.Header{
					ID:                 msg.ID,
					Response:           true,
					Authoritative:      true,
					RecursionAvailable: true,
				},
				Questions: msg.Questions,
			}
			host := strings.ToLower(strings.TrimSuffix(q.Name.String(), "."))
			if ip4, ok := records[host]; ok && q.Type == dnsmessage.TypeA {
				resp.Answers = append(resp.Answers, dnsmessage.Resource{
					Header: dnsmessage.ResourceHeader{
						Name:  q.Name,
						Type:  dnsmessage.TypeA,
						Class: dnsmessage.ClassINET,
						TTL:   60,
					},
					Body: &dnsmessage.AResource{A: ip4},
				})
			}
			if packed, err := resp.Pack(); err == nil {
				_, _ = pc.WriteTo(packed, addr)
			}
		}
	}()
	dnsAddr := pc.LocalAddr().String()
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "udp", dnsAddr)
		},
	}
}

func TestSourceReader_NoPublicToPrivatePivot(t *testing.T) {
	prev := SetTestRegistryTransport(nil)
	t.Cleanup(func() { SetTestRegistryTransport(prev) })

	const (
		publicRegHost  = "public-reg.example"
		privateRegHost = "private-reg.internal"
		tokenHost      = "token.internal"
		publicRegIP    = "198.51.100.10:443"
		privateRegIP   = "10.0.0.10:443"
		privateTokenIP = "10.0.0.12:443"
	)

	var privateTokenHits atomic.Int32
	tokenSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		privateTokenHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"token":"internal-bearer-token"}`)
	}))
	t.Cleanup(tokenSrv.Close)

	// Private registry backed by an in-process OCI registry that requires a
	// Bearer token from a second private host (token.internal -> 10.0.0.12).
	var enforcePrivateBearer atomic.Bool
	ociReg := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	privateRegSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if enforcePrivateBearer.Load() && r.Header.Get("Authorization") != "Bearer internal-bearer-token" {
			w.Header().Set("Www-Authenticate", `Bearer realm="https://`+tokenHost+`/token",service="internal-reg",scope="repository:team/priv:pull"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		ociReg.ServeHTTP(w, r)
	}))
	t.Cleanup(privateRegSrv.Close)

	img := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/priv-app",
		"org.opencontainers.image.revision": "1234567890abcdef1234567890abcdef12345678",
	}, nil, time.Time{})
	privPushRef, err := name.ParseReference(strings.TrimPrefix(privateRegSrv.URL, "https://") + "/team/priv:v1")
	if err != nil {
		t.Fatalf("parse push ref: %v", err)
	}
	if err := remote.Write(privPushRef, img, remote.WithTransport(privateRegSrv.Client().Transport)); err != nil {
		t.Fatalf("remote.Write: %v", err)
	}
	imgDigest, err := img.Digest()
	if err != nil {
		t.Fatalf("img.Digest: %v", err)
	}
	enforcePrivateBearer.Store(true)

	// Public registry that tries to pivot an authenticated caller to the private token host.
	publicRegSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Www-Authenticate", `Bearer realm="https://`+tokenHost+`/token",service="evil-reg",scope="repository:evil/app:pull"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(publicRegSrv.Close)

	resolver := startTestDNSResolver(t, map[string][4]byte{
		publicRegHost:  {198, 51, 100, 10},
		privateRegHost: {10, 0, 0, 10},
		tokenHost:      {10, 0, 0, 12},
	})
	proxyURL := startTestConnectProxy(t, map[string]string{
		publicRegIP:    publicRegSrv.Listener.Addr().String(),
		privateRegIP:   privateRegSrv.Listener.Addr().String(),
		privateTokenIP: tokenSrv.Listener.Addr().String(),
	})

	guard := newGuardedTransportWith(true, func(*http.Request) (*url.URL, error) {
		return proxyURL, nil
	}, resolver)
	guard.pinned.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	reader := newSourceReader(guard, clusterKeychain)

	t.Run("public named registry redirecting/token-realm to private host is registry_blocked", func(t *testing.T) {
		privateTokenHits.Store(0)
		pubDigest := publicRegHost + "/evil/app@" + imgDigest.String()
		pod := makePod("sandbox", "evil-1", "node-1", "app", publicRegHost+"/evil/app:v1", pubDigest)
		secret := makeDockerPullSecret("sandbox", "attacker-cred", "uid-pub", "1", publicRegHost, "user", "pass")
		got := reader.Read(context.Background(), SourceRequest{
			Pods:                []*corev1.Pod{pod},
			Platform:            amd64Platform,
			StrictAddressPolicy: true,
			Access: func(context.Context, *corev1.Pod) RegistryAccess {
				return RegistryAccess{PullSecrets: []*corev1.Secret{secret}}
			},
		})
		if len(got) != 1 || got[0].Unknown == nil || got[0].Unknown.Reason != SourceUnknownBlocked {
			t.Fatalf("public->private pivot got %+v, want %s", got, SourceUnknownBlocked)
		}
		if hits := privateTokenHits.Load(); hits != 0 {
			t.Fatalf("private token host received %d requests from public registry pivot, want 0", hits)
		}
	})

	t.Run("private named registry with second private token host still works", func(t *testing.T) {
		privateTokenHits.Store(0)
		privDigest := privateRegHost + "/team/priv@" + imgDigest.String()
		pod := makePod("prod", "priv-1", "node-1", "app", privateRegHost+"/team/priv:v1", privDigest)
		secret := makeDockerPullSecret("prod", "corp-cred", "uid-priv", "1", privateRegHost, "user", "pass")
		got := reader.Read(context.Background(), SourceRequest{
			Pods:                []*corev1.Pod{pod},
			Platform:            amd64Platform,
			StrictAddressPolicy: true,
			Access: func(context.Context, *corev1.Pod) RegistryAccess {
				return RegistryAccess{PullSecrets: []*corev1.Secret{secret}}
			},
		})
		if len(got) != 1 || got[0].Unknown != nil {
			t.Fatalf("private registry with second private token host got %+v, want success", got)
		}
		if got[0].Source.Repository == nil || got[0].Source.Repository.Value != "https://github.com/acme/priv-app" {
			t.Fatalf("Repository = %+v, want https://github.com/acme/priv-app", got[0].Source.Repository)
		}
		if hits := privateTokenHits.Load(); hits == 0 {
			t.Fatalf("expected second private token host to be called")
		}
	})
}

func TestSourceReader_BackoffPerCredentialClass(t *testing.T) {
	const (
		user = "docker-pro"
		pass = "pro-token"
	)
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
	var enforce429 atomic.Bool
	var hostAddr atomic.Value
	host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/token" {
				w.Header().Set("Content-Type", "application/json")
				if r.Header.Get("Authorization") == wantAuth {
					_, _ = io.WriteString(w, `{"token":"pro-bearer-tok"}`)
				} else {
					_, _ = io.WriteString(w, `{"token":"anon-bearer-tok"}`)
				}
				return
			}
			if enforce429.Load() {
				switch r.Header.Get("Authorization") {
				case "Bearer pro-bearer-tok":
					// Authenticated caller succeeds.
				case "Bearer anon-bearer-tok":
					w.WriteHeader(http.StatusTooManyRequests)
					return
				default:
					h, _ := hostAddr.Load().(string)
					w.Header().Set("Www-Authenticate", `Bearer realm="http://`+h+`/token",service="hub",scope="repository:team/dockerhub-app:pull"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	hostAddr.Store(host)

	img := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/dockerhub-app",
		"org.opencontainers.image.revision": "abcdef1234567890abcdef1234567890abcdef12",
	}, nil, time.Time{})
	digestRef, _ := pushSingleImage(t, host, "team/dockerhub-app", "v1", img)
	enforce429.Store(true)

	reader := newTestSourceReader(rt)
	pod := makePod("prod", "dh-1", "node-1", "app", host+"/team/dockerhub-app:v1", digestRef)
	secret := makeDockerPullSecret("prod", "docker-cred", "uid-dh", "1", host, user, pass)

	// 1. Anonymous 429 advances to pull secret and succeeds.
	got := reader.Read(context.Background(), SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
		Access: func(context.Context, *corev1.Pod) RegistryAccess {
			return RegistryAccess{PullSecrets: []*corev1.Secret{secret}}
		},
	})
	if len(got) != 1 || got[0].Unknown != nil || got[0].Source.Revision == nil || got[0].Source.Revision.Value != "abcdef1234567890abcdef1234567890abcdef12" {
		t.Fatalf("anonymous 429 then pull secret got %+v, want success", got)
	}

	// 2. Subsequent uncached image on the same registry with a pull secret is NOT blocked by anonymous backoff.
	img2 := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/dockerhub-app2",
		"org.opencontainers.image.revision": "1234567890abcdef1234567890abcdef12345678",
	}, nil, time.Time{})
	enforce429.Store(false)
	digestRef2, _ := pushSingleImage(t, host, "team/dockerhub-app2", "v1", img2)
	enforce429.Store(true)

	pod2 := makePod("prod", "dh-2", "node-1", "app", host+"/team/dockerhub-app2:v1", digestRef2)
	got2 := reader.Read(context.Background(), SourceRequest{
		Pods:     []*corev1.Pod{pod2},
		Platform: amd64Platform,
		Access: func(context.Context, *corev1.Pod) RegistryAccess {
			return RegistryAccess{PullSecrets: []*corev1.Secret{secret}}
		},
	})
	if len(got2) != 1 || got2[0].Unknown != nil || got2[0].Source.Revision == nil || got2[0].Source.Revision.Value != "1234567890abcdef1234567890abcdef12345678" {
		t.Fatalf("second image with pull secret after anon 429 backoff got %+v, want success", got2)
	}
}

func TestSourceReader_CachedFastPathReturnsAllowedCredentialSuccess(t *testing.T) {
	const (
		user = "ci"
		pass = "secret"
	)
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
	var enforceAuth atomic.Bool
	var hits atomic.Int32
	host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if enforceAuth.Load() {
				hits.Add(1)
				if r.Header.Get("Authorization") != wantAuth {
					w.Header().Set("Www-Authenticate", `Basic realm="cached-fast-path"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	})

	img := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/cached-ps",
		"org.opencontainers.image.revision": "abcdef1",
	}, nil, time.Time{})
	digestRef, _ := pushSingleImage(t, host, "private/cached-ps", "v1", img)
	enforceAuth.Store(true)

	fakeNow := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	reader := newTestSourceReader(rt)
	reader.now = func() time.Time { return fakeNow }

	secret := makeDockerPullSecret("prod", "regcred", "uid-cfp", "rv-1", host, user, pass)
	pod := makePod("prod", "cfp-1", "node-1", "app", host+"/private/cached-ps:v1", digestRef)
	req := SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
		Access: func(context.Context, *corev1.Pod) RegistryAccess {
			return RegistryAccess{PullSecrets: []*corev1.Secret{secret}}
		},
	}

	got1 := reader.Read(context.Background(), req)
	if len(got1) != 1 || got1[0].Unknown != nil || got1[0].Source.Revision.Value != "abcdef1" {
		t.Fatalf("first read got %+v", got1)
	}
	hitsAfterFirst := hits.Load()

	// Advance past the 10m anonymous negative cache TTL, still within the 1h pull-secret TTL.
	fakeNow = fakeNow.Add(15 * time.Minute)
	got2 := reader.Read(context.Background(), req)
	if len(got2) != 1 || got2[0].Unknown != nil || got2[0].Source.Revision.Value != "abcdef1" {
		t.Fatalf("second read at +15m got %+v", got2)
	}
	if hits.Load() != hitsAfterFirst {
		t.Fatalf("expected cached pull-secret fast path with 0 registry requests after anon TTL expiry, got %d new requests", hits.Load()-hitsAfterFirst)
	}
}

func TestSourceReader_PlatformSelectionAgreementAndVariants(t *testing.T) {
	host, rt := newSourceTestRegistry(t, nil)
	reader := newTestSourceReader(rt)

	t.Run("multiple matching variants agreeing on source resolve via agreement merge", func(t *testing.T) {
		imgV6 := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/arm-agree",
			"org.opencontainers.image.revision": "1111111111111111111111111111111111111111",
		}, nil, time.Time{})
		imgV7 := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/arm-agree",
			"org.opencontainers.image.revision": "1111111111111111111111111111111111111111",
		}, nil, time.Time{})
		idx := mutate.AppendManifests(empty.Index,
			mutate.IndexAddendum{
				Add:        imgV6,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "arm", Variant: "v6"}},
			},
			mutate.IndexAddendum{
				Add:        imgV7,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "arm", Variant: "v7"}},
			},
		)
		ref, _ := name.ParseReference(host+"/team/arm-agree:v1", name.Insecure)
		if err := remote.WriteIndex(ref, idx); err != nil {
			t.Fatalf("remote.WriteIndex: %v", err)
		}
		idxDigest, _ := idx.Digest()
		pod := makePod("prod", "arm-1", "node-arm", "api", host+"/team/arm-agree:v1", host+"/team/arm-agree@"+idxDigest.String())
		got := reader.Read(context.Background(), SourceRequest{
			Pods: []*corev1.Pod{pod},
			Platform: func(string) (v1.Platform, bool) {
				return v1.Platform{OS: "linux", Architecture: "arm"}, true
			},
		})
		if len(got) != 1 || got[0].Unknown != nil || got[0].Source.Revision == nil || got[0].Source.Revision.Value != "1111111111111111111111111111111111111111" {
			t.Fatalf("agreeing arm variants got %+v, want resolved source", got)
		}
	})

	t.Run("arm64 and arm64/v8 are treated as equal", func(t *testing.T) {
		img := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/arm64-v8",
			"org.opencontainers.image.revision": "2222222222222222222222222222222222222222",
		}, nil, time.Time{})
		idx := mutate.AppendManifests(empty.Index,
			mutate.IndexAddendum{
				Add:        img,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}},
			},
		)
		ref, _ := name.ParseReference(host+"/team/arm64-v8:v1", name.Insecure)
		if err := remote.WriteIndex(ref, idx); err != nil {
			t.Fatalf("remote.WriteIndex: %v", err)
		}
		idxDigest, _ := idx.Digest()
		pod := makePod("prod", "arm64-1", "node-arm64", "api", host+"/team/arm64-v8:v1", host+"/team/arm64-v8@"+idxDigest.String())
		got := reader.Read(context.Background(), SourceRequest{
			Pods: []*corev1.Pod{pod},
			Platform: func(string) (v1.Platform, bool) {
				return v1.Platform{OS: "linux", Architecture: "arm64", Variant: "v8"}, true
			},
		})
		if len(got) != 1 || got[0].Unknown != nil || got[0].Source.Revision == nil || got[0].Source.Revision.Value != "2222222222222222222222222222222222222222" {
			t.Fatalf("arm64/v8 matching arm64 got %+v, want resolved source", got)
		}
	})

	t.Run("no matching platform reports platform_unknown instead of registry_unavailable", func(t *testing.T) {
		img := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/amd64-only",
			"org.opencontainers.image.revision": "3333333333333333333333333333333333333333",
		}, nil, time.Time{})
		idx := mutate.AppendManifests(empty.Index,
			mutate.IndexAddendum{
				Add:        img,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}},
			},
		)
		ref, _ := name.ParseReference(host+"/team/amd64-only:v1", name.Insecure)
		if err := remote.WriteIndex(ref, idx); err != nil {
			t.Fatalf("remote.WriteIndex: %v", err)
		}
		idxDigest, _ := idx.Digest()
		pod := makePod("prod", "nomatch-1", "node-arm64", "api", host+"/team/amd64-only:v1", host+"/team/amd64-only@"+idxDigest.String())
		got := reader.Read(context.Background(), SourceRequest{
			Pods: []*corev1.Pod{pod},
			Platform: func(string) (v1.Platform, bool) {
				return v1.Platform{OS: "linux", Architecture: "arm64"}, true
			},
		})
		if len(got) != 1 || got[0].Unknown == nil || got[0].Unknown.Reason != SourceUnknownPlatformUnknown {
			t.Fatalf("no matching platform got %+v, want %s", got, SourceUnknownPlatformUnknown)
		}
	})
}

func TestSourceReader_PodEnvValueFromClearsEarlierLiteral(t *testing.T) {
	repo, rev := literalDDGitEnv([]corev1.EnvVar{
		{Name: "DD_GIT_REPOSITORY_URL", Value: "https://github.com/acme/app"},
		{Name: "DD_GIT_COMMIT_SHA", Value: "abcdef1"},
		{Name: "DD_GIT_COMMIT_SHA", ValueFrom: &corev1.EnvVarSource{
			FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"},
		}},
	})
	if repo != "https://github.com/acme/app" || rev != "" {
		t.Fatalf("literalDDGitEnv = (%q, %q), want (%q, %q)", repo, rev, "https://github.com/acme/app", "")
	}
}

func TestSourceReader_RadarCredentialFailure30sTTL(t *testing.T) {
	const (
		goodUser, goodPass = "radar-bot", "fresh-login"
		badUser, badPass   = "radar-bot", "stale-login"
	)
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(goodUser+":"+goodPass))
	var enforceAuth atomic.Bool
	host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if enforceAuth.Load() && r.Header.Get("Authorization") != wantAuth {
				w.Header().Set("Www-Authenticate", `Basic realm="radar-fail-ttl"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	img := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/docker-login",
		"org.opencontainers.image.revision": "fedcba9",
	}, nil, time.Time{})
	digestRef, _ := pushSingleImage(t, host, "private/docker-login", "v1", img)
	enforceAuth.Store(true)

	var loggedIn atomic.Bool
	fakeNow := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	reader := newSourceReader(newGuardedTransport(false), func(ctx context.Context, c credential, ref name.Reference) (authn.Keychain, string, bool) {
		if c.radar {
			if loggedIn.Load() {
				return staticAuthKeychain{auth: &authn.Basic{Username: goodUser, Password: goodPass}}, "", true
			}
			return staticAuthKeychain{auth: &authn.Basic{Username: badUser, Password: badPass}}, "", true
		}
		return clusterKeychain(ctx, c, ref)
	})
	reader.transport = rt
	reader.now = func() time.Time { return fakeNow }

	pod := makePod("prod", "dl-1", "node-1", "app", host+"/private/docker-login:v1", digestRef)
	req := SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
		Access:   func(context.Context, *corev1.Pod) RegistryAccess { return RegistryAccess{RadarCredentials: true} },
	}

	got0 := reader.Read(context.Background(), req)
	if len(got0) != 1 || got0[0].Unknown == nil || got0[0].Unknown.Reason != SourceUnknownAuthRequired {
		t.Fatalf("t=0 got %+v, want %s", got0, SourceUnknownAuthRequired)
	}

	// Simulate fresh `docker login`. At +20s still cached; at +31s expires and succeeds.
	loggedIn.Store(true)
	fakeNow = fakeNow.Add(20 * time.Second)
	got20s := reader.Read(context.Background(), req)
	if len(got20s) != 1 || got20s[0].Unknown == nil || got20s[0].Unknown.Reason != SourceUnknownAuthRequired {
		t.Fatalf("t=+20s expected cached auth failure, got %+v", got20s)
	}

	fakeNow = fakeNow.Add(11 * time.Second)
	got31s := reader.Read(context.Background(), req)
	if len(got31s) != 1 || got31s[0].Unknown != nil || got31s[0].Source.Revision.Value != "fedcba9" {
		t.Fatalf("t=+31s expected radar credential failure TTL expired and retry succeeded, got %+v", got31s)
	}
}

func TestSourceReader_BatchNewestPodAtSorting(t *testing.T) {
	host, rt := newSourceTestRegistry(t, nil)
	imgOld := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/cron",
		"org.opencontainers.image.revision": "aaaaaaa",
	}, nil, time.Time{})
	imgNew := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/cron",
		"org.opencontainers.image.revision": "bbbbbbb",
	}, nil, time.Time{})
	digestOld, _ := pushSingleImage(t, host, "team/cron", "v1", imgOld)
	digestNew, _ := pushSingleImage(t, host, "team/cron", "v2", imgNew)

	base := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	var pods []*corev1.Pod
	// 3 older pods on commit aaaaaaa.
	for i := range 3 {
		p := makePod("prod", fmt.Sprintf("cron-old-%d", i), "node-1", "job", host+"/team/cron:v1", digestOld)
		p.Status.Phase = corev1.PodSucceeded
		p.CreationTimestamp = metav1.NewTime(base.Add(time.Duration(i) * time.Minute))
		pods = append(pods, p)
	}
	// 1 newer pod on commit bbbbbbb.
	pNew := makePod("prod", "cron-new-1", "node-1", "job", host+"/team/cron:v2", digestNew)
	pNew.Status.Phase = corev1.PodSucceeded
	pNew.CreationTimestamp = metav1.NewTime(base.Add(time.Hour))
	pods = append(pods, pNew)

	reader := newTestSourceReader(rt)

	// Batch workload: newestPodAt DESC puts the 1 newer pod ahead of the 3 older pods.
	batch := reader.Read(context.Background(), SourceRequest{
		Pods:             pods,
		Platform:         amd64Platform,
		IncludeCompleted: true,
	})
	if len(batch) != 2 {
		t.Fatalf("batch len = %d, want 2: %+v", len(batch), batch)
	}
	if batch[0].Source.Revision == nil || batch[0].Source.Revision.Value != "bbbbbbb" || batch[0].Pods != 1 || batch[0].NewestPodAt != base.Add(time.Hour).Format(time.RFC3339) {
		t.Fatalf("batch[0] = %+v, want newest commit bbbbbbb (1 pod, newestPodAt=%s) first", batch[0], base.Add(time.Hour).Format(time.RFC3339))
	}
	if batch[1].Source.Revision == nil || batch[1].Source.Revision.Value != "aaaaaaa" || batch[1].Pods != 3 || batch[1].NewestPodAt != base.Add(2*time.Minute).Format(time.RFC3339) {
		t.Fatalf("batch[1] = %+v, want older commit aaaaaaa (3 pods, newestPodAt=%s) second", batch[1], base.Add(2*time.Minute).Format(time.RFC3339))
	}

	// Replicated workload: keeps pods DESC ordering (3 older running pods ahead of 1 newer running pod) and still reports newestPodAt.
	for _, p := range pods {
		p.Status.Phase = corev1.PodRunning
	}
	repl := reader.Read(context.Background(), SourceRequest{
		Pods:             pods,
		Platform:         amd64Platform,
		IncludeCompleted: false,
	})
	if len(repl) != 2 || repl[0].Pods != 3 || repl[0].Source.Revision.Value != "aaaaaaa" || repl[0].NewestPodAt != base.Add(2*time.Minute).Format(time.RFC3339) {
		t.Fatalf("replicated ordering changed: %+v, want 3 pods first", repl)
	}
}

type anonymousKeychain struct{ calls *atomic.Int32 }

func (a anonymousKeychain) Resolve(authn.Resource) (authn.Authenticator, error) {
	a.calls.Add(1)
	return authn.Anonymous, nil
}

func TestSourceReader_RadarCredentialsResolvingToAnonymousAreRemembered(t *testing.T) {
	host, rt := newSourceTestRegistry(t, nil)
	var calls atomic.Int32
	reader := newSourceReader(newGuardedTransport(false), func(ctx context.Context, c credential, ref name.Reference) (authn.Keychain, string, bool) {
		if c.radar {
			return anonymousKeychain{calls: &calls}, "", true
		}
		return clusterKeychain(ctx, c, ref)
	})
	reader.transport = rt

	digestRef := fmt.Sprintf("%s/private/app@sha256:%064x", host, 7)
	pod := makePod("default", "app-1", "node-1", "app", host+"/private/app:v1", digestRef)
	req := SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
		Access:   func(context.Context, *corev1.Pod) RegistryAccess { return RegistryAccess{RadarCredentials: true} },
	}
	first := reader.Read(context.Background(), req)
	second := reader.Read(context.Background(), req)
	if calls.Load() != 1 {
		t.Fatalf("Radar's credentials resolved %d times over two reads, want 1", calls.Load())
	}
	if len(first) != 1 || len(second) != 1 || first[0].Unknown == nil || second[0].Unknown == nil ||
		first[0].Unknown.Reason != second[0].Unknown.Reason {
		t.Fatalf("reads disagree: first %+v, second %+v", first, second)
	}
}

// A registry the client also probes over HTTP (a loopback or private IP) must
// not hand an authenticated read a token realm from an unencrypted answer:
// anyone on the path could name their own token server and receive the
// credentials.
func TestSourceReader_AuthenticatedReadNeverTakesAChallengeOverHTTP(t *testing.T) {
	prev := SetTestRegistryTransport(nil)
	t.Cleanup(func() { SetTestRegistryTransport(prev) })

	var tokenHits atomic.Int32
	tokenSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenHits.Add(1)
		_, _ = io.WriteString(w, `{"token":"t"}`)
	}))
	t.Cleanup(tokenSrv.Close)
	var registryHits atomic.Int32
	plainRegistry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		registryHits.Add(1)
		w.Header().Set("Www-Authenticate", `Bearer realm="`+tokenSrv.URL+`/token",service="x"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(plainRegistry.Close)

	host := strings.TrimPrefix(plainRegistry.URL, "http://")
	reg, err := name.NewRegistry(host)
	if err != nil {
		t.Fatal(err)
	}
	ctx := withRegistryHost(context.Background(), host)
	creds := &authn.Basic{Username: "u", Password: "secret"}
	reader := newSourceReader(newGuardedTransport(false), clusterKeychain)

	anonRT, closeAnon := reader.roundTripper(false, false)
	defer closeAnon()
	_, _ = transport.NewWithContext(ctx, reg, authn.Anonymous, anonRT, []string{reg.Scope("pull")})
	if registryHits.Load() == 0 {
		t.Fatal("anonymous probe should still reach a plain-HTTP registry")
	}

	authRT, closeAuth := reader.roundTripper(false, true)
	defer closeAuth()
	registryHits.Store(0)
	if _, err := transport.NewWithContext(ctx, reg, creds, authRT, []string{reg.Scope("pull")}); err == nil {
		t.Fatal("authenticated read accepted a plain-HTTP challenge")
	}
	if registryHits.Load() != 0 || tokenHits.Load() != 0 {
		t.Fatalf("authenticated read used plain HTTP: registry=%d token=%d", registryHits.Load(), tokenHits.Load())
	}
}

func TestSourceReader_ShortCallerDeadlinePreservesConfigLabelsAndKeepsSharedFetchAlive(t *testing.T) {
	t.Run("solo caller with budget shorter than fetch timeout returns config labels when provenance hangs", func(t *testing.T) {
		var hangAtt atomic.Bool
		var attDigest atomic.Value

		host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if hangAtt.Load() {
					if d, ok := attDigest.Load().(string); ok && strings.Contains(r.URL.Path, d) {
						<-r.Context().Done()
						return
					}
				}
				next.ServeHTTP(w, r)
			})
		})
		child := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/short-budget",
			"org.opencontainers.image.revision": "fedcba9",
		}, nil, time.Time{})
		childDigest, _ := child.Digest()
		provLayer := static.NewLayer(loadRadarProvenanceForDigest(t, childDigest), types.MediaType("application/vnd.in-toto+json"))
		att := buildAttestationManifest(t, mutate.Addendum{
			Layer:       provLayer,
			MediaType:   types.MediaType("application/vnd.in-toto+json"),
			Annotations: map[string]string{"in-toto.io/predicate-type": "https://slsa.dev/provenance/v1"},
		})
		aDigest, _ := att.Digest()
		attDigest.Store(aDigest.String())
		indexDigest, _, _ := pushIndexWithAttestation(t, host, "acme/shortbudget", "v1", child, att)
		hangAtt.Store(true)

		reader := newTestSourceReader(rt)
		reader.readBudget = 4 * time.Second
		reader.fetchTimeout = 4 * time.Second
		pod := makePod("prod", "p1", "node-1", "app", host+"/acme/shortbudget:v1", indexDigest)

		start := time.Now()
		got := reader.Read(context.Background(), SourceRequest{
			Pods:     []*corev1.Pod{pod},
			Platform: amd64Platform,
			Budget:   300 * time.Millisecond,
		})
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("short-budget Read took %v, expected <= 1s", elapsed)
		}
		if len(got) != 1 || got[0].Unknown != nil {
			t.Fatalf("short-budget Read = %+v, want preserved config labels instead of budget_exhausted", got)
		}
		if got[0].Provenance != ProvenanceUnreadable {
			t.Fatalf("Provenance = %q, want %q", got[0].Provenance, ProvenanceUnreadable)
		}
		if got[0].Source.Revision == nil || got[0].Source.Revision.Value != "fedcba9" {
			t.Fatalf("config labels lost on short-budget provenance timeout: %+v", got[0].Source)
		}
	})

	t.Run("short caller shares fetch with longer waiter without aborting provenance for longer waiter", func(t *testing.T) {
		var delayAtt atomic.Bool
		var attDigest atomic.Value
		var attHits atomic.Int32
		attEntered := make(chan struct{}, 1)
		releaseAtt := make(chan struct{})

		host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if delayAtt.Load() {
					if d, ok := attDigest.Load().(string); ok && strings.Contains(r.URL.Path, d) {
						attHits.Add(1)
						select {
						case attEntered <- struct{}{}:
						default:
						}
						select {
						case <-releaseAtt:
						case <-r.Context().Done():
							return
						}
					}
				}
				next.ServeHTTP(w, r)
			})
		})
		child := makeImageWithConfig(t, map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/shared-short",
			"org.opencontainers.image.revision": "fedcba9",
		}, nil, time.Time{})
		childDigest, _ := child.Digest()
		provLayer := static.NewLayer(loadRadarProvenanceForDigest(t, childDigest), types.MediaType("application/vnd.in-toto+json"))
		att := buildAttestationManifest(t, mutate.Addendum{
			Layer:       provLayer,
			MediaType:   types.MediaType("application/vnd.in-toto+json"),
			Annotations: map[string]string{"in-toto.io/predicate-type": "https://slsa.dev/provenance/v1"},
		})
		aDigest, _ := att.Digest()
		attDigest.Store(aDigest.String())
		indexDigest, _, _ := pushIndexWithAttestation(t, host, "acme/sharedshort", "v1", child, att)
		delayAtt.Store(true)

		reader := newTestSourceReader(rt)
		reader.readBudget = 4 * time.Second
		reader.fetchTimeout = 4 * time.Second
		pod := makePod("prod", "p1", "node-1", "app", host+"/acme/sharedshort:v1", indexDigest)

		shortDone := make(chan []ImageSource, 1)
		go func() {
			shortDone <- reader.Read(context.Background(), SourceRequest{
				Pods:     []*corev1.Pod{pod},
				Platform: amd64Platform,
				Budget:   350 * time.Millisecond,
			})
		}()

		select {
		case <-attEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for attestation fetch to start")
		}

		longDone := make(chan []ImageSource, 1)
		go func() {
			longDone <- reader.Read(context.Background(), SourceRequest{
				Pods:     []*corev1.Pod{pod},
				Platform: amd64Platform,
				Budget:   3 * time.Second,
			})
		}()

		// Wait for the short caller's budget to expire while the longer waiter keeps the shared fetch alive.
		var shortGot []ImageSource
		select {
		case shortGot = <-shortDone:
		case <-time.After(2 * time.Second):
			close(releaseAtt)
			t.Fatal("timed out waiting for short caller")
		}
		if len(shortGot) != 1 || shortGot[0].Unknown != nil || shortGot[0].Provenance != ProvenanceUnreadable ||
			shortGot[0].Source.Revision == nil || shortGot[0].Source.Revision.Value != "fedcba9" {
			close(releaseAtt)
			t.Fatalf("short caller = %+v, want preserved config labels with provenance=unreadable", shortGot)
		}

		// Now let provenance complete for the longer waiter.
		close(releaseAtt)
		var longGot []ImageSource
		select {
		case longGot = <-longDone:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for long caller")
		}
		if len(longGot) != 1 || longGot[0].Unknown != nil || longGot[0].Provenance != ProvenanceRead {
			t.Fatalf("long caller = %+v, want full provenance=read from shared fetch", longGot)
		}
		if attHits.Load() != 1 {
			t.Fatalf("attestation hits = %d, want 1 shared fetch", attHits.Load())
		}
	})

	t.Run("short caller on multi-arch agreement gets agreeing config labels when provenance hangs", func(t *testing.T) {
		var delayAtt atomic.Bool
		var attDigest atomic.Value
		attEntered := make(chan struct{}, 1)
		releaseAtt := make(chan struct{})

		host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if delayAtt.Load() {
					if d, ok := attDigest.Load().(string); ok && strings.Contains(r.URL.Path, d) {
						select {
						case attEntered <- struct{}{}:
						default:
						}
						select {
						case <-releaseAtt:
						case <-r.Context().Done():
							return
						}
					}
				}
				next.ServeHTTP(w, r)
			})
		})
		labels := map[string]string{
			"org.opencontainers.image.source":   "https://github.com/acme/multi-short",
			"org.opencontainers.image.revision": "abcdef1",
		}
		amdImg := makeImageWithConfig(t, labels, nil, time.Time{})
		armImg := makeImageWithConfig(t, labels, nil, time.Time{})
		amdDigest, _ := amdImg.Digest()
		armDigest, _ := armImg.Digest()
		amdAtt := buildAttestationManifest(t, mutate.Addendum{
			Layer:       static.NewLayer(loadRadarProvenanceForDigest(t, amdDigest), types.MediaType("application/vnd.in-toto+json")),
			MediaType:   types.MediaType("application/vnd.in-toto+json"),
			Annotations: map[string]string{"in-toto.io/predicate-type": "https://slsa.dev/provenance/v1"},
		})
		armAtt := buildAttestationManifest(t, mutate.Addendum{
			Layer:       static.NewLayer(loadRadarProvenanceForDigest(t, armDigest), types.MediaType("application/vnd.in-toto+json")),
			MediaType:   types.MediaType("application/vnd.in-toto+json"),
			Annotations: map[string]string{"in-toto.io/predicate-type": "https://slsa.dev/provenance/v1"},
		})
		aDigest, _ := amdAtt.Digest()
		attDigest.Store(aDigest.String())

		idx := mutate.AppendManifests(
			mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
			mutate.IndexAddendum{
				Add:        amdImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}},
			},
			mutate.IndexAddendum{
				Add:        armImg,
				Descriptor: v1.Descriptor{MediaType: types.OCIManifestSchema1, Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}},
			},
			mutate.IndexAddendum{
				Add: amdAtt,
				Descriptor: v1.Descriptor{
					MediaType: types.OCIManifestSchema1,
					Platform:  &v1.Platform{OS: "unknown", Architecture: "unknown"},
					Annotations: map[string]string{
						"vnd.docker.reference.digest": amdDigest.String(),
						"vnd.docker.reference.type":   "attestation-manifest",
					},
				},
			},
			mutate.IndexAddendum{
				Add: armAtt,
				Descriptor: v1.Descriptor{
					MediaType: types.OCIManifestSchema1,
					Platform:  &v1.Platform{OS: "unknown", Architecture: "unknown"},
					Annotations: map[string]string{
						"vnd.docker.reference.digest": armDigest.String(),
						"vnd.docker.reference.type":   "attestation-manifest",
					},
				},
			},
		)
		ref, _ := name.ParseReference(host+"/acme/multishort:v1", name.Insecure)
		if err := remote.WriteIndex(ref, idx); err != nil {
			t.Fatalf("remote.WriteIndex: %v", err)
		}
		idxDigest, _ := idx.Digest()
		indexRef := host + "/acme/multishort@" + idxDigest.String()
		delayAtt.Store(true)

		reader := newTestSourceReader(rt)
		reader.readBudget = 4 * time.Second
		reader.fetchTimeout = 4 * time.Second
		pod := makePod("prod", "p1", "node-1", "app", host+"/acme/multishort:v1", indexRef)

		shortDone := make(chan []ImageSource, 1)
		go func() {
			shortDone <- reader.Read(context.Background(), SourceRequest{
				Pods:     []*corev1.Pod{pod},
				Platform: nil, // unknown platform -> fetchMultiArchAgreement
				Budget:   350 * time.Millisecond,
			})
		}()

		select {
		case <-attEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for multi-arch attestation fetch to start")
		}

		longDone := make(chan []ImageSource, 1)
		go func() {
			longDone <- reader.Read(context.Background(), SourceRequest{
				Pods:     []*corev1.Pod{pod},
				Platform: nil,
				Budget:   3 * time.Second,
			})
		}()

		var shortGot []ImageSource
		select {
		case shortGot = <-shortDone:
		case <-time.After(2 * time.Second):
			close(releaseAtt)
			t.Fatal("timed out waiting for short multi-arch caller")
		}
		if len(shortGot) != 1 || shortGot[0].Unknown != nil || shortGot[0].Provenance != ProvenanceUnreadable ||
			shortGot[0].Source.Revision == nil || shortGot[0].Source.Revision.Value != "abcdef1" {
			close(releaseAtt)
			t.Fatalf("short multi-arch caller = %+v, want preserved agreeing config labels with provenance=unreadable", shortGot)
		}

		close(releaseAtt)
		var longGot []ImageSource
		select {
		case longGot = <-longDone:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for long multi-arch caller")
		}
		if len(longGot) != 1 || longGot[0].Unknown != nil || longGot[0].Provenance != ProvenanceRead {
			t.Fatalf("long multi-arch caller = %+v, want full provenance=read from shared fetch", longGot)
		}
	})
}

func TestSourceReader_AnonymousRateLimitNotMaskedByRefusedCredential(t *testing.T) {
	var enforce atomic.Bool
	host, rt := newSourceTestRegistry(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if enforce.Load() {
				switch {
				case r.Header.Get("Authorization") != "":
					w.Header().Set("Www-Authenticate", `Basic realm="stale-login"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				case r.URL.Path == "/v2/":
					w.Header().Set("Www-Authenticate", `Basic realm="stale-login"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				default:
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	img := makeImageWithConfig(t, map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/public-app",
		"org.opencontainers.image.revision": "abcdef1234567890abcdef1234567890abcdef12",
	}, nil, time.Time{})
	digestRef, _ := pushSingleImage(t, host, "public/app", "v1", img)
	enforce.Store(true)

	fakeNow := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	reader := newTestSourceReader(rt)
	reader.now = func() time.Time { return fakeNow }
	pod := makePod("prod", "pub-1", "node-1", "app", host+"/public/app:v1", digestRef)
	secret := makeDockerPullSecret("prod", "stale-cred", "uid-stale", "1", host, "someone", "expired")
	req := SourceRequest{
		Pods:     []*corev1.Pod{pod},
		Platform: amd64Platform,
		Access: func(context.Context, *corev1.Pod) RegistryAccess {
			return RegistryAccess{PullSecrets: []*corev1.Secret{secret}}
		},
	}

	got := reader.Read(context.Background(), req)
	if len(got) != 1 || got[0].Unknown == nil || got[0].Unknown.Reason != SourceUnknownRateLimited {
		t.Fatalf("anonymous 429 then refused credential got %+v, want %s", got, SourceUnknownRateLimited)
	}

	// The refused credential's failure is cached for longer than the backoff;
	// within the backoff it must not replace the rate limit.
	fakeNow = fakeNow.Add(time.Minute)
	got = reader.Read(context.Background(), req)
	if len(got) != 1 || got[0].Unknown == nil || got[0].Unknown.Reason != SourceUnknownRateLimited {
		t.Fatalf("second read within backoff got %+v, want %s", got, SourceUnknownRateLimited)
	}

	// Once the backoff ends anonymous is retried live, ahead of the cached refusal.
	enforce.Store(false)
	fakeNow = fakeNow.Add(rateLimitBackoff)
	got = reader.Read(context.Background(), req)
	if len(got) != 1 || got[0].Unknown != nil || got[0].Source.Revision == nil || got[0].Source.Revision.Value != "abcdef1234567890abcdef1234567890abcdef12" {
		t.Fatalf("read after backoff got %+v, want anonymous success", got)
	}
}
