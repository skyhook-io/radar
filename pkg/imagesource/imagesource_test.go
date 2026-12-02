package imagesource

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestResolve(t *testing.T) {
	baseTime := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	shaA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaB := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	shaC := "cccccccccccccccccccccccccccccccccccccccc"
	shaD := "dddddddddddddddddddddddddddddddddddddddd"
	shaE := "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

	tests := []struct {
		name string
		in   Inputs
		want Evidence
	}{
		{
			name: "zero inputs",
			in:   Inputs{},
			want: Evidence{},
		},
		{
			name: "oci labels both without provenance",
			in: Inputs{
				ConfigCreated: baseTime,
				Labels: map[string]string{
					"org.opencontainers.image.source":   "https://github.com/acme/api.git",
					"org.opencontainers.image.revision": "ABCDEF1234567",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/api", Origin: OriginOCILabel},
				Revision:   &Fact{Value: "abcdef1234567", Origin: OriginOCILabel},
			},
		},
		{
			name: "inherited base labels overridden by provenance",
			in: Inputs{
				Labels: map[string]string{
					"org.opencontainers.image.source":   "https://github.com/chainguard-images/images",
					"org.opencontainers.image.revision": shaA,
				},
				Provenance: &Provenance{
					Source:   "https://github.com/acme/api",
					Revision: shaB,
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/api", Origin: OriginProvenance},
				Revision:   &Fact{Value: shaB, Origin: OriginProvenance},
				Alternatives: []Alternative{
					{Field: FieldRepository, Fact: Fact{Value: "https://github.com/chainguard-images/images", Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedProvenanceDiffers}},
					{Field: FieldRevision, Fact: Fact{Value: shaA, Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedProvenanceDiffers}},
				},
			},
		},
		{
			name: "same value across origins is dropped (case-insensitive repo and short SHA)",
			in: Inputs{
				Labels: map[string]string{
					"org.opencontainers.image.source":   "https://github.com/Acme/API.git",
					"org.opencontainers.image.revision": shaB[:7],
				},
				Provenance: &Provenance{
					Source:   "https://github.com/acme/api",
					Revision: shaB,
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/api", Origin: OriginProvenance},
				Revision:   &Fact{Value: shaB, Origin: OriginProvenance},
			},
		},
		{
			name: "created label 2 days older than config created marks labels suspect",
			in: Inputs{
				ConfigCreated: baseTime,
				Labels: map[string]string{
					"org.opencontainers.image.source":   "https://github.com/acme/api",
					"org.opencontainers.image.revision": "abcdef1",
					"org.opencontainers.image.created":  baseTime.Add(-48 * time.Hour).Format(time.RFC3339),
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/api", Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedLabelOlderThanImage},
				Revision:   &Fact{Value: "abcdef1", Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedLabelOlderThanImage},
			},
		},
		{
			name: "argo real case: stale base created label does not mark same-owner repo label suspect",
			in: Inputs{
				ImageRef:      "quay.io/argoproj/argocd",
				ConfigCreated: time.Date(2026, 8, 27, 0, 0, 0, 0, time.UTC),
				Labels: map[string]string{
					"org.opencontainers.image.created": "2026-04-21T00:00:00Z",
					"org.opencontainers.image.source":  "https://github.com/argoproj/argo-cd",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/argoproj/argo-cd", Origin: OriginOCILabel},
			},
		},
		{
			name: "same-owner suppression is case-insensitive and keeps stale created suspect on revision",
			in: Inputs{
				ImageRef:      "quay.io/ArgoProj/argocd",
				ConfigCreated: baseTime,
				Labels: map[string]string{
					"org.opencontainers.image.created":  baseTime.Add(-48 * time.Hour).Format(time.RFC3339),
					"org.opencontainers.image.source":   "https://github.com/argoproj/argo-cd",
					"org.opencontainers.image.revision": "abcdef1",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/argoproj/argo-cd", Origin: OriginOCILabel},
				Revision:   &Fact{Value: "abcdef1", Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedLabelOlderThanImage},
			},
		},
		{
			name: "app FROM third-party labelled base remains suspect on stale created",
			in: Inputs{
				ImageRef:      "ghcr.io/acme/my-app",
				ConfigCreated: baseTime,
				Labels: map[string]string{
					"org.opencontainers.image.created":  baseTime.Add(-48 * time.Hour).Format(time.RFC3339),
					"org.opencontainers.image.source":   "https://github.com/chainguard-images/images",
					"org.opencontainers.image.revision": "abcdef1",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/chainguard-images/images", Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedLabelOlderThanImage},
				Revision:   &Fact{Value: "abcdef1", Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedLabelOlderThanImage},
			},
		},
		{
			name: "owner mismatch keeps stale created suspect on repo label",
			in: Inputs{
				ImageRef:      "quay.io/otherorg/argocd",
				ConfigCreated: baseTime,
				Labels: map[string]string{
					"org.opencontainers.image.created": baseTime.Add(-48 * time.Hour).Format(time.RFC3339),
					"org.opencontainers.image.source":  "https://github.com/argoproj/argo-cd",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/argoproj/argo-cd", Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedLabelOlderThanImage},
			},
		},
		{
			name: "same owner does not suppress provenance disagreement",
			in: Inputs{
				ImageRef:      "ghcr.io/argoproj/argocd",
				ConfigCreated: baseTime,
				Labels: map[string]string{
					"org.opencontainers.image.created": baseTime.Add(-48 * time.Hour).Format(time.RFC3339),
					"org.opencontainers.image.source":  "https://github.com/argoproj/other-repo",
				},
				Provenance: &Provenance{
					Source: "https://github.com/argoproj/argo-cd",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/argoproj/argo-cd", Origin: OriginProvenance},
				Alternatives: []Alternative{
					{Field: FieldRepository, Fact: Fact{Value: "https://github.com/argoproj/other-repo", Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedProvenanceDiffers}},
				},
			},
		},
		{
			name: "same owner with base.name match still marks repo suspect without provenance",
			in: Inputs{
				ImageRef:      "ghcr.io/argoproj/argocd",
				ConfigCreated: baseTime,
				Labels: map[string]string{
					"org.opencontainers.image.created":   baseTime.Add(-48 * time.Hour).Format(time.RFC3339),
					"org.opencontainers.image.base.name": "ghcr.io/argoproj/base:1.0",
					"org.opencontainers.image.source":    "https://github.com/argoproj/base",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/argoproj/base", Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedNamesBaseImage},
			},
		},
		{
			name: "docker hub shorthand image ref matches owner and single-segment ref does not",
			in: Inputs{
				ImageRef:      "argoproj/argocd",
				ConfigCreated: baseTime,
				Labels: map[string]string{
					"org.opencontainers.image.created": baseTime.Add(-48 * time.Hour).Format(time.RFC3339),
					"org.opencontainers.image.source":  "https://github.com/argoproj/argo-cd",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/argoproj/argo-cd", Origin: OriginOCILabel},
			},
		},
		{
			name: "single-segment image ref after registry host has no owner segment",
			in: Inputs{
				ImageRef:      "quay.io/argoproj",
				ConfigCreated: baseTime,
				Labels: map[string]string{
					"org.opencontainers.image.created": baseTime.Add(-48 * time.Hour).Format(time.RFC3339),
					"org.opencontainers.image.source":  "https://github.com/argoproj/argo-cd",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/argoproj/argo-cd", Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedLabelOlderThanImage},
			},
		},
		{
			name: "created label within 1 hour is not suspect",
			in: Inputs{
				ConfigCreated: baseTime,
				Labels: map[string]string{
					"org.opencontainers.image.source":   "https://github.com/acme/api",
					"org.opencontainers.image.revision": "abcdef1",
					"org.opencontainers.image.created":  baseTime.Add(-time.Hour).Format(time.RFC3339),
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/api", Origin: OriginOCILabel},
				Revision:   &Fact{Value: "abcdef1", Origin: OriginOCILabel},
			},
		},
		{
			name: "created label stale does not mark pod-env suspect",
			in: Inputs{
				ConfigCreated: baseTime,
				Labels: map[string]string{
					"org.opencontainers.image.created": baseTime.Add(-48 * time.Hour).Format(time.RFC3339),
				},
				PodEnv: map[string]string{
					"DD_GIT_REPOSITORY_URL": "https://github.com/acme/api",
					"DD_GIT_COMMIT_SHA":     "abcdef1",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/api", Origin: OriginPodEnv},
				Revision:   &Fact{Value: "abcdef1", Origin: OriginPodEnv},
			},
		},
		{
			name: "base.name exact owner/repo match on same forge (ghcr.io <-> github.com) marks suspect",
			in: Inputs{
				Labels: map[string]string{
					"org.opencontainers.image.base.name": "ghcr.io/acme/go-base:1.22@sha256:1234",
					"org.opencontainers.image.source":    "https://github.com/acme/go-base",
					"org.opencontainers.image.revision":  "abcdef1",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/go-base", Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedNamesBaseImage},
				Revision:   &Fact{Value: "abcdef1", Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedNamesBaseImage},
			},
		},
		{
			name: "base.name exact subgroup/repo match on gitlab registry marks suspect",
			in: Inputs{
				Labels: map[string]string{
					"org.opencontainers.image.base.name": "registry.gitlab.com/org/sub/base:v2",
					"org.opencontainers.image.source":    "https://gitlab.com/org/sub/base",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://gitlab.com/org/sub/base", Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedNamesBaseImage},
			},
		},
		{
			name: "base.name conservative: same forge owner-only mismatch is not suspect",
			in: Inputs{
				ConfigCreated: baseTime,
				Labels: map[string]string{
					"org.opencontainers.image.base.name": "ghcr.io/chainguard-images/static:latest",
					"org.opencontainers.image.source":    "https://github.com/chainguard-images/images",
					"org.opencontainers.image.revision":  "abcdef1",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/chainguard-images/images", Origin: OriginOCILabel},
				Revision:   &Fact{Value: "abcdef1", Origin: OriginOCILabel},
			},
		},
		{
			name: "base.name conservative: different forge is not suspect",
			in: Inputs{
				Labels: map[string]string{
					"org.opencontainers.image.base.name": "docker.io/acme/api:latest",
					"org.opencontainers.image.source":    "https://github.com/acme/api",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/api", Origin: OriginOCILabel},
			},
		},
		{
			name: "label-schema only",
			in: Inputs{
				ConfigCreated: baseTime,
				Labels: map[string]string{
					"org.label-schema.vcs-url": "git@github.com:acme/legacy.git",
					"org.label-schema.vcs-ref": "1234abc",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/legacy", Origin: OriginLabelSchema},
				Revision:   &Fact{Value: "1234abc", Origin: OriginLabelSchema},
			},
		},
		{
			name: "image env DD_GIT_* only (last duplicate entry wins)",
			in: Inputs{
				ConfigCreated: baseTime,
				ImageEnv: []string{
					"DD_GIT_REPOSITORY_URL=https://github.com/acme/base",
					"DD_GIT_REPOSITORY_URL=https://github.com/acme/api",
					"DD_GIT_COMMIT_SHA=deadbee",
					"OTHER=value",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/api", Origin: OriginImageEnv},
				Revision:   &Fact{Value: "deadbee", Origin: OriginImageEnv},
			},
		},
		{
			name: "pod env DD_GIT_* only",
			in: Inputs{
				PodEnv: map[string]string{
					"DD_GIT_REPOSITORY_URL": "https://github.com/acme/api",
					"DD_GIT_COMMIT_SHA":     "feed123",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/api", Origin: OriginPodEnv},
				Revision:   &Fact{Value: "feed123", Origin: OriginPodEnv},
			},
		},
		{
			name: "pod env outranks image env and disagreeing image env becomes alternative",
			in: Inputs{
				ConfigCreated: baseTime,
				ImageEnv: []string{
					"DD_GIT_REPOSITORY_URL=https://github.com/acme/from-image",
					"DD_GIT_COMMIT_SHA=1111111",
				},
				PodEnv: map[string]string{
					"DD_GIT_REPOSITORY_URL": "https://github.com/acme/from-pod",
					"DD_GIT_COMMIT_SHA":     "2222222",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/from-pod", Origin: OriginPodEnv},
				Revision:   &Fact{Value: "2222222", Origin: OriginPodEnv},
				Alternatives: []Alternative{
					{Field: FieldRepository, Fact: Fact{Value: "https://github.com/acme/from-image", Origin: OriginImageEnv}},
					{Field: FieldRevision, Fact: Fact{Value: "1111111", Origin: OriginImageEnv}},
				},
			},
		},
		{
			name: "tag sha-3f2a1bc becomes revision candidate when no revision found",
			in: Inputs{
				Tag: "sha-3f2a1bc",
			},
			want: Evidence{
				RevisionCandidate: &Fact{Value: "3f2a1bc", Origin: OriginImageTag},
			},
		},
		{
			name: "bare hex tag becomes revision candidate",
			in: Inputs{
				Tag: "3F2A1BC",
			},
			want: Evidence{
				RevisionCandidate: &Fact{Value: "3f2a1bc", Origin: OriginImageTag},
			},
		},
		{
			name: "all-digit date tag produces no candidate",
			in: Inputs{
				Tag: "20261129",
			},
			want: Evidence{},
		},
		{
			name: "all-digit sha-prefixed tag produces no candidate",
			in: Inputs{
				Tag: "sha-20261129",
			},
			want: Evidence{},
		},
		{
			name: "semver tag produces no candidate",
			in: Inputs{
				Tag: "v1.2.3",
			},
			want: Evidence{},
		},
		{
			name: "tag ignored when labels already provide revision",
			in: Inputs{
				ConfigCreated: baseTime,
				Tag:           "sha-3f2a1bc",
				Labels: map[string]string{
					"org.opencontainers.image.revision": "abcdef1",
				},
			},
			want: Evidence{
				Revision: &Fact{Value: "abcdef1", Origin: OriginOCILabel},
			},
		},
		{
			name: "mixed per-field origins: provenance repo + inheritable oci revision marks revision unpaired",
			in: Inputs{
				Provenance: &Provenance{
					Source: "https://github.com/acme/api",
				},
				Labels: map[string]string{
					"org.opencontainers.image.revision": "abcdef1",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/api", Origin: OriginProvenance},
				Revision:   &Fact{Value: "abcdef1", Origin: OriginOCILabel, Suspect: SuspectUnpaired},
			},
		},
		{
			name: "mixed per-field origins: provenance revision + inheritable oci repo marks repo unpaired",
			in: Inputs{
				Provenance: &Provenance{
					Revision: shaA,
				},
				Labels: map[string]string{
					"org.opencontainers.image.source": "https://github.com/chainguard-images/images",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/chainguard-images/images", Origin: OriginOCILabel, Suspect: SuspectUnpaired},
				Revision:   &Fact{Value: shaA, Origin: OriginProvenance},
			},
		},
		{
			name: "mixed per-field origins: oci repo + label-schema revision marks lower inheritable unpaired",
			in: Inputs{
				Labels: map[string]string{
					"org.opencontainers.image.source": "https://github.com/acme/api",
					"org.label-schema.vcs-ref":        "abcdef1",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/api", Origin: OriginOCILabel},
				Revision:   &Fact{Value: "abcdef1", Origin: OriginLabelSchema, Suspect: SuspectUnpaired},
			},
		},
		{
			name: "mixed per-field origins: pod-env repo + inheritable image-env revision marks image-env unpaired",
			in: Inputs{
				PodEnv: map[string]string{
					"DD_GIT_REPOSITORY_URL": "https://github.com/acme/api",
				},
				ImageEnv: []string{
					"DD_GIT_COMMIT_SHA=abcdef1",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/api", Origin: OriginPodEnv},
				Revision:   &Fact{Value: "abcdef1", Origin: OriginImageEnv, Suspect: SuspectUnpaired},
			},
		},
		{
			name: "mixed per-field origins: provenance repo + non-inheritable pod-env revision is not unpaired",
			in: Inputs{
				Provenance: &Provenance{
					Source: "https://github.com/acme/api",
				},
				PodEnv: map[string]string{
					"DD_GIT_COMMIT_SHA": "abcdef1",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/api", Origin: OriginProvenance},
				Revision:   &Fact{Value: "abcdef1", Origin: OriginPodEnv},
			},
		},
		{
			name: "configSource provenance wins over client vcs hint and records hint in alternatives",
			in: Inputs{
				Provenance: &Provenance{
					Source:       "https://github.com/acme/actual",
					Revision:     shaA,
					HintSource:   "https://github.com/acme/client-hint",
					HintRevision: shaB,
					HintDirty:    true,
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/actual", Origin: OriginProvenance},
				Revision:   &Fact{Value: shaA, Origin: OriginProvenance},
				Alternatives: []Alternative{
					{Field: FieldRepository, Fact: Fact{Value: "https://github.com/acme/client-hint", Origin: OriginProvenance}},
					{Field: FieldRevision, Fact: Fact{Value: shaB, Origin: OriginProvenance, Suspect: SuspectDirtyCheckout}},
				},
			},
		},
		{
			name: "dirty provenance revision sets dirty_checkout suspect",
			in: Inputs{
				Provenance: &Provenance{
					Source:   "https://github.com/acme/api",
					Revision: shaA + "-dirty",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/api", Origin: OriginProvenance},
				Revision:   &Fact{Value: shaA, Origin: OriginProvenance, Suspect: SuspectDirtyCheckout},
			},
		},
		{
			name: "alternatives bounded at 4",
			in: Inputs{
				Provenance: &Provenance{
					Source:   "https://github.com/acme/prov",
					Revision: shaA,
				},
				Labels: map[string]string{
					"org.opencontainers.image.source":   "https://github.com/acme/oci",
					"org.opencontainers.image.revision": shaB,
					"org.label-schema.vcs-url":          "https://github.com/acme/schema",
					"org.label-schema.vcs-ref":          shaC,
				},
				ImageEnv: []string{
					"DD_GIT_REPOSITORY_URL=https://github.com/acme/imgenv",
					"DD_GIT_COMMIT_SHA=" + shaD,
				},
				PodEnv: map[string]string{
					"DD_GIT_REPOSITORY_URL": "https://github.com/acme/podenv",
					"DD_GIT_COMMIT_SHA":     shaE,
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/prov", Origin: OriginProvenance},
				Revision:   &Fact{Value: shaA, Origin: OriginProvenance},
				Alternatives: []Alternative{
					{Field: FieldRepository, Fact: Fact{Value: "https://github.com/acme/oci", Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedProvenanceDiffers}},
					{Field: FieldRevision, Fact: Fact{Value: shaB, Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedProvenanceDiffers}},
					{Field: FieldRepository, Fact: Fact{Value: "https://github.com/acme/schema", Origin: OriginLabelSchema, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedProvenanceDiffers}},
					{Field: FieldRevision, Fact: Fact{Value: shaC, Origin: OriginLabelSchema, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedProvenanceDiffers}},
				},
			},
		},
		{
			name: "non-suspect pod-env outranks suspect inherited oci-label (stale created) and keeps suspect in alternatives",
			in: Inputs{
				ConfigCreated: baseTime,
				Labels: map[string]string{
					"org.opencontainers.image.source":   "https://github.com/chainguard-images/images",
					"org.opencontainers.image.revision": shaA,
					"org.opencontainers.image.created":  baseTime.Add(-48 * time.Hour).Format(time.RFC3339),
				},
				PodEnv: map[string]string{
					"DD_GIT_REPOSITORY_URL": "https://github.com/acme/api",
					"DD_GIT_COMMIT_SHA":     shaB,
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/api", Origin: OriginPodEnv},
				Revision:   &Fact{Value: shaB, Origin: OriginPodEnv},
				Alternatives: []Alternative{
					{Field: FieldRepository, Fact: Fact{Value: "https://github.com/chainguard-images/images", Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedLabelOlderThanImage}},
					{Field: FieldRevision, Fact: Fact{Value: shaA, Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedLabelOlderThanImage}},
				},
			},
		},
		{
			name: "non-suspect pod-env outranks suspect oci-label matching base.name",
			in: Inputs{
				Labels: map[string]string{
					"org.opencontainers.image.base.name": "ghcr.io/acme/go-base:1.22",
					"org.opencontainers.image.source":    "https://github.com/acme/go-base",
					"org.opencontainers.image.revision":  shaA,
				},
				PodEnv: map[string]string{
					"DD_GIT_REPOSITORY_URL": "https://github.com/acme/app",
					"DD_GIT_COMMIT_SHA":     shaB,
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/app", Origin: OriginPodEnv},
				Revision:   &Fact{Value: shaB, Origin: OriginPodEnv},
				Alternatives: []Alternative{
					{Field: FieldRepository, Fact: Fact{Value: "https://github.com/acme/go-base", Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedNamesBaseImage}},
					{Field: FieldRevision, Fact: Fact{Value: shaA, Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedNamesBaseImage}},
				},
			},
		},
		{
			name: "unsafe or oversized values are dropped rather than truncated",
			in: Inputs{
				Labels: map[string]string{
					"org.opencontainers.image.source":   "https://github.com/acme/" + strings.Repeat("a", 520),
					"org.opencontainers.image.revision": "abcdef1\n",
				},
				Tag: "sha-abcdef1\x00",
			},
			want: Evidence{},
		},
		{
			name: "mixed per-field origins: oci-label repo + pod-env commit marks inheritable repo unpaired",
			in: Inputs{
				Labels: map[string]string{
					"org.opencontainers.image.source": "https://github.com/chainguard-images/images",
				},
				PodEnv: map[string]string{
					"DD_GIT_COMMIT_SHA": shaA,
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/chainguard-images/images", Origin: OriginOCILabel, Suspect: SuspectUnpaired},
				Revision:   &Fact{Value: shaA, Origin: OriginPodEnv},
			},
		},
		{
			name: "same-owner different leaf keeps stale created suspect on repo label",
			in: Inputs{
				ImageRef:      "ghcr.io/acme/app",
				ConfigCreated: baseTime,
				Labels: map[string]string{
					"org.opencontainers.image.created": baseTime.Add(-48 * time.Hour).Format(time.RFC3339),
					"org.opencontainers.image.source":  "https://github.com/acme/base",
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/base", Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedLabelOlderThanImage},
			},
		},
		{
			name: "created label 12 hours older than config created is not suspect (24h window)",
			in: Inputs{
				ConfigCreated: baseTime,
				Labels: map[string]string{
					"org.opencontainers.image.source":   "https://github.com/acme/api",
					"org.opencontainers.image.revision": "abcdef1",
					"org.opencontainers.image.created":  baseTime.Add(-12 * time.Hour).Format(time.RFC3339),
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/api", Origin: OriginOCILabel},
				Revision:   &Fact{Value: "abcdef1", Origin: OriginOCILabel},
			},
		},
		{
			name: "alternatives deduplicated by (field, value) so lower distinct origins are kept",
			in: Inputs{
				Provenance: &Provenance{
					Source:   "https://github.com/acme/prov",
					Revision: shaA,
				},
				Labels: map[string]string{
					"org.opencontainers.image.source":   "https://github.com/acme/base",
					"org.opencontainers.image.revision": shaB,
					"org.label-schema.vcs-url":          "https://github.com/Acme/Base",
					"org.label-schema.vcs-ref":          shaB,
				},
				PodEnv: map[string]string{
					"DD_GIT_REPOSITORY_URL": "https://github.com/acme/podenv",
					"DD_GIT_COMMIT_SHA":     shaC,
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/prov", Origin: OriginProvenance},
				Revision:   &Fact{Value: shaA, Origin: OriginProvenance},
				Alternatives: []Alternative{
					{Field: FieldRepository, Fact: Fact{Value: "https://github.com/acme/base", Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedProvenanceDiffers}},
					{Field: FieldRevision, Fact: Fact{Value: shaB, Origin: OriginOCILabel, Suspect: SuspectMayBeInherited, SuspectBecause: InheritedProvenanceDiffers}},
					{Field: FieldRepository, Fact: Fact{Value: "https://github.com/acme/podenv", Origin: OriginPodEnv}},
					{Field: FieldRevision, Fact: Fact{Value: shaC, Origin: OriginPodEnv}},
				},
			},
		},
		{
			name: "provenance hint revision is not promoted when configSource had no revision",
			in: Inputs{
				Provenance: &Provenance{
					Source:       "https://github.com/acme/actual",
					HintSource:   "https://github.com/acme/other",
					HintRevision: shaB,
				},
			},
			want: Evidence{
				Repository: &Fact{Value: "https://github.com/acme/actual", Origin: OriginProvenance},
				Alternatives: []Alternative{
					{Field: FieldRepository, Fact: Fact{Value: "https://github.com/acme/other", Origin: OriginProvenance}},
					{Field: FieldRevision, Fact: Fact{Value: shaB, Origin: OriginProvenance}},
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Resolve(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Resolve() =\n%#v\nwant:\n%#v", got, tc.want)
			}
		})
	}
}

func TestResolve_RadarRealCase(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "radar-provenance-v1.intoto.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	prov, err := ParseProvenanceStatement(raw, "sha256:6a0c6c3e4896d75e65b9668e2cc20e231cec6cb8634d42db3af076ae1c84c1bd")
	if err != nil {
		t.Fatalf("ParseProvenanceStatement() error = %v", err)
	}

	got := Resolve(Inputs{
		Labels: map[string]string{
			"org.opencontainers.image.source": "https://github.com/skyhook-io/radar",
		},
		Provenance: prov,
		Tag:        "1.22.1",
	})

	want := Evidence{
		Repository: &Fact{Value: "https://github.com/skyhook-io/radar", Origin: OriginProvenance},
		Revision:   &Fact{Value: "fcfc5a7ea5eb4e0aea98f0f8f8724af43e2baf71", Origin: OriginProvenance},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Resolve() =\n%#v\nwant:\n%#v", got, want)
	}
}

func TestLooksLikeCommit(t *testing.T) {
	tests := []struct {
		in   string
		want bool
	}{
		{"abcdef1", true},
		{"ABCDEF1", true},
		{"fcfc5a7ea5eb4e0aea98f0f8f8724af43e2baf71", true},
		{"1234567", true},
		{"abcdef", false}, // 6 chars
		{"fcfc5a7ea5eb4e0aea98f0f8f8724af43e2baf71a", false}, // 41 chars
		{"sha-abcdef1", false},
		{"abcdefg", false},
		{"v1.2.3", false},
		{"", false},
		{"abcdef1\n", false},
	}
	for _, tc := range tests {
		if got := LooksLikeCommit(tc.in); got != tc.want {
			t.Errorf("LooksLikeCommit(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestAlternativeJSON(t *testing.T) {
	alt := Alternative{
		Field: FieldRepository,
		Fact: Fact{
			Value:          "https://github.com/chainguard-images/images",
			Origin:         OriginOCILabel,
			Suspect:        SuspectMayBeInherited,
			SuspectBecause: InheritedNamesBaseImage,
		},
	}
	b, err := json.Marshal(alt)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	want := `{"field":"repository","value":"https://github.com/chainguard-images/images","from":"oci-label","suspect":"may_be_inherited","suspectBecause":"names_base_image"}`
	if string(b) != want {
		t.Fatalf("json = %s, want %s", b, want)
	}
}

func TestResolveInheritedReasonPrecedence(t *testing.T) {
	baseTime := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	shaA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaB := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	allThree := map[string]string{
		"org.opencontainers.image.base.name": "ghcr.io/acme/go-base:1.22",
		"org.opencontainers.image.source":    "https://github.com/acme/go-base",
		"org.opencontainers.image.revision":  shaA,
		"org.opencontainers.image.created":   baseTime.Add(-48 * time.Hour).Format(time.RFC3339),
	}

	tests := []struct {
		name     string
		in       Inputs
		repoWant string
		revWant  string
	}{
		{
			name: "provenance differs, names base image and label older all hold",
			in: Inputs{
				ConfigCreated: baseTime,
				Labels:        allThree,
				Provenance:    &Provenance{Source: "https://github.com/acme/api", Revision: shaB},
			},
			repoWant: InheritedProvenanceDiffers,
			revWant:  InheritedProvenanceDiffers,
		},
		{
			name:     "names base image and label older hold",
			in:       Inputs{ConfigCreated: baseTime, Labels: allThree},
			repoWant: InheritedNamesBaseImage,
			revWant:  InheritedNamesBaseImage,
		},
		{
			name: "provenance names a different commit only, label older",
			in: Inputs{
				ConfigCreated: baseTime,
				Labels: map[string]string{
					"org.opencontainers.image.source":   "https://github.com/acme/api",
					"org.opencontainers.image.revision": shaA,
					"org.opencontainers.image.created":  baseTime.Add(-48 * time.Hour).Format(time.RFC3339),
				},
				Provenance: &Provenance{Source: "https://github.com/acme/api", Revision: shaB},
			},
			revWant: InheritedProvenanceDiffers,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ev := Resolve(tc.in)
			facts := map[string]*Fact{}
			for i := range ev.Alternatives {
				alt := ev.Alternatives[i]
				if alt.Origin == OriginOCILabel {
					facts[alt.Field] = &alt.Fact
				}
			}
			for _, f := range []struct {
				field string
				fact  *Fact
			}{{FieldRepository, ev.Repository}, {FieldRevision, ev.Revision}} {
				if f.fact != nil && f.fact.Origin == OriginOCILabel {
					facts[f.field] = f.fact
				}
			}
			for field, want := range map[string]string{FieldRepository: tc.repoWant, FieldRevision: tc.revWant} {
				if want == "" {
					continue
				}
				got := facts[field]
				if got == nil {
					t.Fatalf("%s: no oci-label fact in %+v", field, ev)
				}
				if got.Suspect != SuspectMayBeInherited || got.SuspectBecause != want {
					t.Errorf("%s: suspect=%q because=%q, want %q %q", field, got.Suspect, got.SuspectBecause, SuspectMayBeInherited, want)
				}
			}
		})
	}
}

func TestResolveSuspectBecauseOnlyWithMayBeInherited(t *testing.T) {
	shaA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tests := []struct {
		name string
		in   Inputs
		want string
	}{
		{
			name: "dirty checkout",
			in:   Inputs{Provenance: &Provenance{Source: "https://github.com/acme/api", Revision: shaA, Dirty: true}},
			want: SuspectDirtyCheckout,
		},
		{
			name: "unpaired",
			in: Inputs{
				Labels:     map[string]string{"org.opencontainers.image.revision": shaA},
				Provenance: &Provenance{Source: "https://github.com/acme/api"},
			},
			want: SuspectUnpaired,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ev := Resolve(tc.in)
			if ev.Revision == nil || ev.Revision.Suspect != tc.want {
				t.Fatalf("revision = %+v, want suspect %q", ev.Revision, tc.want)
			}
			if ev.Revision.SuspectBecause != "" {
				t.Errorf("suspectBecause = %q, want empty for %q", ev.Revision.SuspectBecause, tc.want)
			}
			b, err := json.Marshal(ev.Revision)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(b), "suspectBecause") {
				t.Errorf("json = %s, want no suspectBecause key", b)
			}
		})
	}
}

func TestResolveLabelOnlyWithoutUsableConfigCreated(t *testing.T) {
	shaA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	labels := map[string]string{
		"org.opencontainers.image.source":   "https://github.com/acme/api",
		"org.opencontainers.image.revision": shaA,
	}

	for _, tc := range []struct {
		name    string
		created time.Time
		want    string
	}{
		{"missing (zero) config created", time.Time{}, "no_build_timestamp"},
		{"unix epoch config created", time.Unix(0, 0).UTC(), "no_build_timestamp"},
		{"usable config created", time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := Resolve(Inputs{Labels: labels, ConfigCreated: tc.created})
			if ev.Revision == nil {
				t.Fatal("expected Revision fact")
			}
			if ev.Revision.Suspect != tc.want {
				t.Fatalf("revision suspect = %q, want %q", ev.Revision.Suspect, tc.want)
			}
			if ev.Revision.SuspectBecause != "" {
				t.Fatalf("suspectBecause = %q, want empty", ev.Revision.SuspectBecause)
			}
		})
	}

	// Provenance stays verified even when config created is epoch/zero (reproducible builds).
	provEv := Resolve(Inputs{
		Labels:        labels,
		ConfigCreated: time.Unix(0, 0).UTC(),
		Provenance:    &Provenance{Source: "https://github.com/acme/api", Revision: shaA},
	})
	if provEv.Revision == nil || provEv.Revision.Suspect != "" {
		t.Fatalf("provenance revision = %+v, want unflagged", provEv.Revision)
	}
}
