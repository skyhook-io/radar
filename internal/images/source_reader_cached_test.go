package images

import (
	"context"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

func TestSourceReader_CachedSourceNeverFetches(t *testing.T) {
	reader := newSourceReader(newGuardedTransport(false), clusterKeychain)
	digest := "sha256:" + strings.Repeat("c", 64)
	pinned := "ghcr.io/acme/api@" + digest
	ref, err := name.NewDigest(pinned)
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/api",
		"org.opencontainers.image.revision": "9e01d7a" + strings.Repeat("0", 33),
	}
	amd64 := v1.Platform{OS: "linux", Architecture: "amd64"}

	if _, ok := reader.CachedSource(context.Background(), pinned, RegistryAccess{}, false); ok {
		t.Fatal("an image no read has cached must answer false")
	}

	reader.storeCached(sourceCacheKey(ref, amd64, false, false, credential{}), sourceFetchResult{labels: labels, provenanceStatus: ProvenanceNone}, sourceAnonSuccessTTL)

	row, ok := reader.CachedSource(context.Background(), pinned, RegistryAccess{}, false)
	if !ok || row.Source.Revision == nil || row.Source.Revision.Value != labels["org.opencontainers.image.revision"] || row.Digest != ref.Name() {
		t.Fatalf("cached row = %+v, %v", row, ok)
	}
	if _, ok := reader.CachedSource(context.Background(), pinned, RegistryAccess{}, true); ok {
		t.Fatal("an entry read under the loose address policy must not answer a strict caller")
	}
	if _, ok := reader.CachedSource(context.Background(), "ghcr.io/acme/api:v42", RegistryAccess{}, false); ok {
		t.Fatal("a tag must never be answered")
	}

	radarOnly := "ghcr.io/acme/private@" + digest
	radarRef, _ := name.NewDigest(radarOnly)
	reader.storeCached(sourceCacheKey(radarRef, amd64, false, false, credential{radar: true, advisory: true}), sourceFetchResult{labels: labels}, sourceAmbientCredSuccessTTL)
	if _, ok := reader.CachedSource(context.Background(), radarOnly, RegistryAccess{}, false); ok {
		t.Fatal("an entry read with Radar's credentials must not answer a caller without them")
	}
	if _, ok := reader.CachedSource(context.Background(), radarOnly, RegistryAccess{RadarCredentials: true}, false); !ok {
		t.Fatal("an entry read with Radar's credentials answers a caller allowed them")
	}

	arm64 := v1.Platform{OS: "linux", Architecture: "arm64"}
	other := map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/api",
		"org.opencontainers.image.revision": "3f2a1bc" + strings.Repeat("0", 33),
	}
	reader.storeCached(sourceCacheKey(ref, arm64, false, false, credential{}), sourceFetchResult{labels: other}, sourceAnonSuccessTTL)
	if _, ok := reader.CachedSource(context.Background(), pinned, RegistryAccess{}, false); ok {
		t.Fatal("platforms that disagree on the commit must answer false")
	}
}
