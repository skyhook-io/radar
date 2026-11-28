package images

import (
	"cmp"
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	corev1 "k8s.io/api/core/v1"

	"github.com/skyhook-io/radar/pkg/imagesource"
)

// ContainerKind classifies a container within a Pod spec.
type ContainerKind string

const (
	ContainerKindContainer ContainerKind = "container"
	ContainerKindInit      ContainerKind = "init"
	ContainerKindSidecar   ContainerKind = "sidecar"
	ContainerKindEphemeral ContainerKind = "ephemeral"
)

const (
	ProvenanceRead       = "read"
	ProvenanceNone       = "none"
	ProvenanceNoIndex    = "no_index"
	ProvenanceUnreadable = "unreadable"
	ProvenanceNotChecked = "not_checked"
)

const (
	SourceUnknownNoMetadata      = "no_source_metadata"
	SourceUnknownAuthRequired    = "registry_auth_required"
	SourceUnknownBlocked         = "registry_blocked"
	SourceUnknownUnavailable     = "registry_unavailable"
	SourceUnknownRateLimited     = "rate_limited"
	SourceUnknownImageNotFound   = "image_not_found"
	SourceUnknownIdentityUnknown = "image_identity_unknown"
	SourceUnknownBudgetExhausted = "budget_exhausted"
)

const (
	sourceFetchSlots               = 4
	sourceReadBudget               = 8 * time.Second
	sourceCacheEntries             = 1024
	sourceAnonSuccessTTL           = 24 * time.Hour
	sourceCredSuccessTTL           = time.Hour
	sourceFailureTTL               = 10 * time.Minute
	sourceTransientFailureTTL      = 30 * time.Second
	maxAttestationManifestBytes    = 64 << 10
	maxUncachedSourceGroupsPerRead = 32
	maxBatchPodsPerContainer       = 20
	maxAttestationManifests        = 4
	maxProvenanceLayers            = 4

	annotationRefDigest          = "vnd.docker.reference.digest"
	annotationRefType            = "vnd.docker.reference.type"
	annotationRefTypeAttestation = "attestation-manifest"
	annotationPredicateType      = "in-toto.io/predicate-type"
	slsaProvenanceV02            = "https://slsa.dev/provenance/v0.2"
	slsaProvenanceV1             = "https://slsa.dev/provenance/v1"

	envDDGitRepoURL   = "DD_GIT_REPOSITORY_URL"
	envDDGitCommitSHA = "DD_GIT_COMMIT_SHA"
)

var sourceRelevantLabels = [...]string{
	"org.opencontainers.image.source",
	"org.opencontainers.image.revision",
	"org.opencontainers.image.created",
	"org.opencontainers.image.base.name",
	"org.label-schema.vcs-url",
	"org.label-schema.vcs-ref",
}

// ImageSource reports the resolved source evidence for one distinct
// (container, recorded digest) group running in a workload's Pods.
type ImageSource struct {
	Container       string               `json:"container"`
	Kind            ContainerKind        `json:"kind"`
	Image           string               `json:"image"`
	Digest          string               `json:"digest,omitempty"`
	Platform        string               `json:"platform,omitempty"`
	PlatformAssumed bool                 `json:"platformAssumed,omitempty"`
	Pods            int                  `json:"pods"`
	Source          imagesource.Evidence `json:"source"`
	Provenance      string               `json:"provenance"`
	Unknown         *SourceUnknown       `json:"unknown,omitempty"`
}

// SourceUnknown explains why an image's source could not be resolved.
type SourceUnknown struct {
	Reason string `json:"reason"`
}

// SourceRequest supplies the Pods of one workload (already limited to Pods the
// caller may read) along with node platform and per-Pod registry access callbacks.
type SourceRequest struct {
	Pods     []*corev1.Pod
	Platform func(nodeName string) (v1.Platform, bool)
	Access   func(pod *corev1.Pod) RegistryAccess
	// IncludeCompleted keeps Succeeded and Failed Pods (used for batch workloads
	// like Job, CronJob, and Workflow, newest first, capped at 20 Pods per
	// container name). Replicated kinds leave this false.
	IncludeCompleted bool
	// StrictAddressPolicy enforces the strict network policy (no loopback, pinned
	// proxies only) even when Radar is running outside a cluster — used when auth
	// is enabled or the server is bound to a shared listener.
	StrictAddressPolicy bool
}

// SourceReader reads source evidence (labels, DD_GIT_* env, BuildKit SLSA
// provenance) for the distinct running images of a workload's Pods.
//
// Cache isolation invariant: every cache entry is keyed by
// (digest, platform, policy, credential.id()). Because the server only supplies
// a caller with credentials that caller is authorized to use, a caller can never
// read a cached entry populated with credentials they lack.
type SourceReader struct {
	guard          *guardedTransport
	transport      http.RoundTripper // test-only override; nil in production
	keychain       keychainSource
	now            func() time.Time
	readBudget     time.Duration
	fetchTimeout   time.Duration
	slots          chan struct{}
	outstanding    atomic.Int32
	publicECRPacer *publicECRManifestPacer

	mu       sync.Mutex
	cache    map[string]*list.Element
	order    *list.List
	backoff  map[string]time.Time
	inflight map[string]*inflightSourceFetch
}

type inflightSourceFetch struct {
	done    chan struct{}
	res     sourceFetchResult
	waiters int
	cancel  context.CancelFunc
}

type cachedSource struct {
	key     string
	result  sourceFetchResult
	expires time.Time
}

// sourceFetchResult holds ONLY derived source inputs (never raw configs,
// arbitrary labels, arbitrary env vars, or raw provenance JSON).
type sourceFetchResult struct {
	labels           map[string]string
	imageEnv         []string
	configCreated    time.Time
	provenance       *imagesource.Provenance
	provenanceStatus string
	resolvedPlatform v1.Platform
	platformResolved bool
	failureReason    string
	skipped          bool
}

var (
	defaultSourceReader     *SourceReader
	defaultSourceReaderOnce sync.Once
)

// DefaultSourceReader returns the process-wide workload image source reader.
func DefaultSourceReader(inCluster bool) *SourceReader {
	defaultSourceReaderOnce.Do(func() {
		defaultSourceReader = newSourceReader(newGuardedTransport(inCluster), clusterKeychain)
	})
	return defaultSourceReader
}

func newSourceReader(guard *guardedTransport, keychain keychainSource) *SourceReader {
	return &SourceReader{
		guard:          guard,
		keychain:       keychain,
		now:            time.Now,
		readBudget:     sourceReadBudget,
		fetchTimeout:   sourceReadBudget,
		slots:          make(chan struct{}, sourceFetchSlots),
		publicECRPacer: &publicECRManifestPacer{},
		cache:          make(map[string]*list.Element),
		order:          list.New(),
		backoff:        make(map[string]time.Time),
		inflight:       make(map[string]*inflightSourceFetch),
	}
}

type sourceGroupKey struct {
	container string
	digest    string
	platform  string
	// specImage disambiguates groups that have no registry digest so distinct
	// node-loaded images in the same container name stay separate.
	specImage string
}

type sourceGroup struct {
	container       string
	kind            ContainerKind
	image           string
	digest          string
	ref             name.Reference
	platform        v1.Platform
	platformAssumed bool
	pods            int
	podsList        []*corev1.Pod
	podRepo         string
	podRev          string
	podEnvSet       bool
	podEnvDisagree  bool
}

type podContainer struct {
	container corev1.Container
	kind      ContainerKind
	imageID   string
}

// Read inspects the distinct images across req.Pods and returns one
// ImageSource per (container name, normalized recorded digest, platform) group.
func (r *SourceReader) Read(ctx context.Context, req SourceRequest) []ImageSource {
	groups := collectSourceGroups(req.Pods, req.Platform, req.IncludeCompleted)
	if len(groups) == 0 {
		return []ImageSource{}
	}

	// Deterministic priority order before applying the per-Read uncached dispatch cap.
	slices.SortFunc(groups, func(a, b *sourceGroup) int {
		return cmp.Or(
			cmp.Compare(containerKindRank(a.kind), containerKindRank(b.kind)),
			cmp.Compare(b.pods, a.pods),
			strings.Compare(a.container, b.container),
			strings.Compare(a.digest, b.digest),
			strings.Compare(a.platform.OS+"/"+a.platform.Architecture, b.platform.OS+"/"+b.platform.Architecture),
			strings.Compare(a.image, b.image),
		)
	})

	budget := r.readBudget
	if budget <= 0 {
		budget = sourceReadBudget
	}
	readCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	// Resolve per-Pod RegistryAccess once per Pod across all groups before fanning out.
	accessByPod := make(map[*corev1.Pod]RegistryAccess)
	if req.Access != nil {
		for _, g := range groups {
			if g.ref == nil {
				continue
			}
			for _, pod := range g.podsList {
				if pod == nil {
					continue
				}
				if _, ok := accessByPod[pod]; !ok {
					accessByPod[pod] = req.Access(pod)
				}
			}
		}
	}

	results := make([]sourceFetchResult, len(groups))
	var wg sync.WaitGroup
	dispatched := 0
	for i, g := range groups {
		if g.ref == nil {
			results[i] = sourceFetchResult{
				provenanceStatus: ProvenanceNotChecked,
				failureReason:    SourceUnknownIdentityUnknown,
			}
			continue
		}
		access := unionGroupAccess(g.podsList, accessByPod)
		creds := r.credentials(readCtx, g.ref, access)
		if cached, hit := r.lookupCachedGroup(g, req.StrictAddressPolicy, creds); hit {
			results[i] = cached
			continue
		}
		if dispatched >= maxUncachedSourceGroupsPerRead {
			results[i] = sourceFetchResult{
				provenanceStatus: ProvenanceNotChecked,
				failureReason:    SourceUnknownBudgetExhausted,
			}
			continue
		}
		dispatched++
		wg.Go(func() {
			results[i] = r.fetchGroup(readCtx, g, req.StrictAddressPolicy, creds)
		})
	}
	wg.Wait()

	out := make([]ImageSource, 0, len(groups))
	for i, g := range groups {
		res := results[i]
		var podEnv map[string]string
		if !g.podEnvDisagree && (g.podRepo != "" || g.podRev != "") {
			podEnv = make(map[string]string, 2)
			if g.podRepo != "" {
				podEnv[envDDGitRepoURL] = g.podRepo
			}
			if g.podRev != "" {
				podEnv[envDDGitCommitSHA] = g.podRev
			}
		}

		ev := imagesource.Resolve(imagesource.Inputs{
			Labels:        res.labels,
			ImageEnv:      res.imageEnv,
			PodEnv:        podEnv,
			Tag:           imageTag(g.image),
			ConfigCreated: res.configCreated,
			Provenance:    res.provenance,
		})

		provStatus := res.provenanceStatus
		if provStatus == "" {
			provStatus = ProvenanceNotChecked
		}

		row := ImageSource{
			Container:  g.container,
			Kind:       g.kind,
			Image:      g.image,
			Digest:     g.digest,
			Pods:       g.pods,
			Source:     ev,
			Provenance: provStatus,
		}
		if g.ref != nil {
			if res.platformResolved {
				row.Platform = res.resolvedPlatform.OS + "/" + res.resolvedPlatform.Architecture
				row.PlatformAssumed = false
			} else {
				row.Platform = g.platform.OS + "/" + g.platform.Architecture
				row.PlatformAssumed = g.platformAssumed
			}
		}

		switch {
		case res.failureReason != "":
			row.Unknown = &SourceUnknown{Reason: res.failureReason}
		case ev.Repository == nil && ev.Revision == nil && ev.RevisionCandidate == nil:
			row.Unknown = &SourceUnknown{Reason: SourceUnknownNoMetadata}
		}

		out = append(out, row)
	}

	slices.SortFunc(out, func(a, b ImageSource) int {
		return cmp.Or(
			cmp.Compare(containerKindRank(a.Kind), containerKindRank(b.Kind)),
			strings.Compare(a.Container, b.Container),
			cmp.Compare(b.Pods, a.Pods),
			strings.Compare(a.Digest, b.Digest),
			strings.Compare(a.Platform, b.Platform),
			strings.Compare(a.Image, b.Image),
		)
	})
	return out
}

func unionGroupAccess(pods []*corev1.Pod, accessByPod map[*corev1.Pod]RegistryAccess) RegistryAccess {
	var combined RegistryAccess
	seen := make(map[string]struct{})
	for _, pod := range pods {
		a := accessByPod[pod]
		if a.RadarCredentials {
			combined.RadarCredentials = true
		}
		for _, secret := range a.PullSecrets {
			if secret == nil {
				continue
			}
			key := secret.Namespace + "/" + secret.Name + "@" + string(secret.UID) + "/" + secret.ResourceVersion
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			combined.PullSecrets = append(combined.PullSecrets, secret)
		}
	}
	return combined
}

func containerKindRank(k ContainerKind) int {
	switch k {
	case ContainerKindContainer:
		return 0
	case ContainerKindSidecar:
		return 1
	case ContainerKindInit:
		return 2
	case ContainerKindEphemeral:
		return 3
	default:
		return 4
	}
}

type containerDigestKey struct {
	container string
	digest    string
}

type platformKey struct {
	os      string
	arch    string
	variant string
}

type observedContainer struct {
	pod              *corev1.Pod
	pc               podContainer
	ref              name.Reference
	normalizedDigest string
	platform         v1.Platform
	platformAssumed  bool
}

func collectSourceGroups(pods []*corev1.Pod, platformFor func(string) (v1.Platform, bool), includeCompleted bool) []*sourceGroup {
	eligible := make([]*corev1.Pod, 0, len(pods))
	for _, pod := range pods {
		if pod == nil || pod.DeletionTimestamp != nil {
			continue
		}
		if !includeCompleted && (pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed) {
			continue
		}
		eligible = append(eligible, pod)
	}

	if includeCompleted {
		// Batch workloads (Job, CronJob, Workflow): newest first, preferring
		// active Pods over completed ones when CreationTimestamp ties.
		slices.SortFunc(eligible, func(a, b *corev1.Pod) int {
			if c := b.CreationTimestamp.Time.Compare(a.CreationTimestamp.Time); c != 0 {
				return c
			}
			aDone := a.Status.Phase == corev1.PodSucceeded || a.Status.Phase == corev1.PodFailed
			bDone := b.Status.Phase == corev1.PodSucceeded || b.Status.Phase == corev1.PodFailed
			if aDone != bDone {
				if aDone {
					return 1
				}
				return -1
			}
			return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
		})
	} else {
		slices.SortFunc(eligible, func(a, b *corev1.Pod) int {
			return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
		})
	}

	seenPerContainer := make(map[string]int)
	knownPlatforms := make(map[containerDigestKey]map[platformKey]int)
	var observations []observedContainer

	for _, pod := range eligible {
		platform, assumed := v1.Platform{OS: "linux", Architecture: "amd64"}, true
		if platformFor != nil && pod.Spec.NodeName != "" {
			if p, ok := platformFor(pod.Spec.NodeName); ok {
				platform, assumed = p, false
			}
		}

		for _, pc := range sourcePodContainers(pod) {
			if includeCompleted {
				if seenPerContainer[pc.container.Name] >= maxBatchPodsPerContainer {
					continue
				}
				seenPerContainer[pc.container.Name]++
			}

			ref, resolvedFrom, ok := imageRef(pc.container.Image, pc.imageID)
			var normalizedDigest string
			var digestRef name.Reference
			if ok && resolvedFrom == "digest" {
				normalizedDigest = ref.Name()
				digestRef = ref
				if !assumed {
					cdk := containerDigestKey{container: pc.container.Name, digest: normalizedDigest}
					if knownPlatforms[cdk] == nil {
						knownPlatforms[cdk] = make(map[platformKey]int)
					}
					pk := platformKey{os: platform.OS, arch: platform.Architecture, variant: platform.Variant}
					knownPlatforms[cdk][pk]++
				}
			}
			observations = append(observations, observedContainer{
				pod:              pod,
				pc:               pc,
				ref:              digestRef,
				normalizedDigest: normalizedDigest,
				platform:         platform,
				platformAssumed:  assumed,
			})
		}
	}

	// Prefer a known Node platform over an unscheduled/unreadable Pod's assumed
	// platform when another Pod runs the same (container, digest) on a known Node.
	for i := range observations {
		obs := &observations[i]
		if obs.ref == nil || !obs.platformAssumed {
			continue
		}
		cdk := containerDigestKey{container: obs.pc.container.Name, digest: obs.normalizedDigest}
		if p, ok := preferredKnownPlatform(knownPlatforms[cdk]); ok {
			obs.platform = p
			obs.platformAssumed = false
		}
	}

	byKey := make(map[sourceGroupKey]*sourceGroup)
	var groups []*sourceGroup
	for _, obs := range observations {
		var key sourceGroupKey
		if obs.ref != nil {
			key = sourceGroupKey{
				container: obs.pc.container.Name,
				digest:    obs.normalizedDigest,
				platform:  obs.platform.OS + "/" + obs.platform.Architecture,
			}
		} else {
			key = sourceGroupKey{
				container: obs.pc.container.Name,
				specImage: obs.pc.container.Image,
			}
		}

		g := byKey[key]
		if g == nil {
			g = &sourceGroup{
				container:       obs.pc.container.Name,
				kind:            obs.pc.kind,
				image:           obs.pc.container.Image,
				digest:          obs.normalizedDigest,
				ref:             obs.ref,
				platform:        obs.platform,
				platformAssumed: obs.platformAssumed,
			}
			byKey[key] = g
			groups = append(groups, g)
		} else if !obs.platformAssumed {
			g.platformAssumed = false
		}
		g.pods++
		g.podsList = append(g.podsList, obs.pod)

		repo, rev := literalDDGitEnv(obs.pc.container.Env)
		if !g.podEnvSet {
			g.podRepo = repo
			g.podRev = rev
			g.podEnvSet = true
		} else if repo != g.podRepo || rev != g.podRev {
			g.podEnvDisagree = true
		}
	}

	return groups
}

func preferredKnownPlatform(counts map[platformKey]int) (v1.Platform, bool) {
	if len(counts) == 0 {
		return v1.Platform{}, false
	}
	var best platformKey
	bestCount := -1
	for p, cnt := range counts {
		if cnt > bestCount || (cnt == bestCount && comparePlatformKey(p, best) < 0) {
			best = p
			bestCount = cnt
		}
	}
	return v1.Platform{OS: best.os, Architecture: best.arch, Variant: best.variant}, true
}

func comparePlatformKey(a, b platformKey) int {
	return cmp.Or(
		strings.Compare(a.os, b.os),
		strings.Compare(a.arch, b.arch),
		strings.Compare(a.variant, b.variant),
	)
}

func sourcePodContainers(pod *corev1.Pod) []podContainer {
	regularStatuses := make(map[string]corev1.ContainerStatus, len(pod.Status.ContainerStatuses))
	for _, s := range pod.Status.ContainerStatuses {
		regularStatuses[s.Name] = s
	}
	initStatuses := make(map[string]corev1.ContainerStatus, len(pod.Status.InitContainerStatuses))
	for _, s := range pod.Status.InitContainerStatuses {
		initStatuses[s.Name] = s
	}
	ephemeralStatuses := make(map[string]corev1.ContainerStatus, len(pod.Status.EphemeralContainerStatuses))
	for _, s := range pod.Status.EphemeralContainerStatuses {
		ephemeralStatuses[s.Name] = s
	}

	out := make([]podContainer, 0, len(pod.Spec.Containers)+len(pod.Spec.InitContainers))
	for _, c := range pod.Spec.Containers {
		out = append(out, podContainer{
			container: c,
			kind:      ContainerKindContainer,
			imageID:   regularStatuses[c.Name].ImageID,
		})
	}
	for _, c := range pod.Spec.InitContainers {
		s, hasStatus := initStatuses[c.Name]
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			out = append(out, podContainer{
				container: c,
				kind:      ContainerKindSidecar,
				imageID:   s.ImageID,
			})
			continue
		}
		// Skip completed (or not-yet-started) one-shot init containers; keep
		// currently running or failing ones.
		if !hasStatus || (s.State.Terminated != nil && s.State.Terminated.ExitCode == 0) {
			continue
		}
		if s.State.Running == nil && s.ImageID == "" {
			continue
		}
		out = append(out, podContainer{
			container: c,
			kind:      ContainerKindInit,
			imageID:   s.ImageID,
		})
	}
	for _, c := range pod.Spec.EphemeralContainers {
		s, hasStatus := ephemeralStatuses[c.Name]
		if !hasStatus || s.State.Running == nil {
			continue
		}
		out = append(out, podContainer{
			container: corev1.Container{Name: c.Name, Image: c.Image, Env: c.Env},
			kind:      ContainerKindEphemeral,
			imageID:   s.ImageID,
		})
	}
	return out
}

func literalDDGitEnv(env []corev1.EnvVar) (repo, rev string) {
	for _, e := range env {
		if e.ValueFrom != nil {
			continue
		}
		switch e.Name {
		case envDDGitRepoURL:
			repo = e.Value
		case envDDGitCommitSHA:
			rev = e.Value
		}
	}
	return repo, rev
}

func imageTag(specImage string) string {
	beforeDigest, _, _ := strings.Cut(specImage, "@")
	if beforeDigest == "" {
		return ""
	}
	lastSlash := strings.LastIndexByte(beforeDigest, '/')
	if colon := strings.LastIndexByte(beforeDigest, ':'); colon > lastSlash {
		return beforeDigest[colon+1:]
	}
	return ""
}

// credentials orders lookup credentials the same way Java4Shell does:
// anonymous first, then each allowed pull secret that has credentials for ref,
// then Radar's own ambient credentials when authorized.
func (r *SourceReader) credentials(ctx context.Context, ref name.Reference, access RegistryAccess) []credential {
	out := make([]credential, 0, 2+len(access.PullSecrets))
	out = append(out, credential{})

	secretSlots := maxAttemptsPerImage - 1
	if access.RadarCredentials {
		secretSlots--
	}
	secretCount := 0
	for _, secret := range access.PullSecrets {
		if secret == nil || secretCount >= secretSlots {
			break
		}
		c := credential{
			namespace: secret.Namespace,
			secret:    secret.Name,
			snapshot:  secret,
			identity:  string(secret.UID) + "/" + secret.ResourceVersion,
		}
		if _, identity, ok := r.keychain(ctx, c, ref); ok {
			c.identity = identity
			out = append(out, c)
			secretCount++
		}
	}
	if access.RadarCredentials {
		out = append(out, credential{radar: true, advisory: true})
	}
	return out
}

func sourceCacheKey(ref name.Reference, platform v1.Platform, platformAssumed, strictPolicy bool, c credential) string {
	key := imageWorkKey(ref, platform)
	if platformAssumed {
		key += "?assumed"
	}
	if strictPolicy {
		key += "|strict"
	}
	return key + "|" + c.id()
}

func (r *SourceReader) lookupCachedGroup(g *sourceGroup, strictPolicy bool, creds []credential) (sourceFetchResult, bool) {
	var lastFailure sourceFetchResult
	haveFailure := false
	for _, c := range creds {
		cacheKey := sourceCacheKey(g.ref, g.platform, g.platformAssumed, strictPolicy, c)
		cached, hit := r.getCached(cacheKey)
		if !hit {
			return sourceFetchResult{}, false
		}
		if cached.failureReason == "" {
			return cached, true
		}
		lastFailure = cached
		haveFailure = true
		if cached.failureReason == SourceUnknownAuthRequired || cached.failureReason == SourceUnknownImageNotFound {
			continue
		}
		return cached, true
	}
	if haveFailure {
		return lastFailure, true
	}
	return sourceFetchResult{}, false
}

func (r *SourceReader) fetchGroup(ctx context.Context, g *sourceGroup, strictPolicy bool, creds []credential) sourceFetchResult {
	registry := registryBudgetHost(g.ref)
	lastFailure := sourceFetchResult{
		provenanceStatus: ProvenanceNotChecked,
		failureReason:    SourceUnknownUnavailable,
	}

	for _, c := range creds {
		cacheKey := sourceCacheKey(g.ref, g.platform, g.platformAssumed, strictPolicy, c)
		if cached, hit := r.getCached(cacheKey); hit {
			if cached.failureReason == "" {
				return cached
			}
			lastFailure = cached
			if cached.failureReason == SourceUnknownAuthRequired || cached.failureReason == SourceUnknownImageNotFound {
				continue
			}
			return cached
		}

		if ctx.Err() != nil {
			return sourceFetchResult{
				provenanceStatus: ProvenanceNotChecked,
				failureReason:    SourceUnknownBudgetExhausted,
			}
		}

		if r.rateLimited(registry) {
			return sourceFetchResult{
				provenanceStatus: ProvenanceNotChecked,
				failureReason:    SourceUnknownRateLimited,
			}
		}

		res, exhausted := r.fetchSingleflight(ctx, g.ref, g.platform, g.platformAssumed, strictPolicy, c, cacheKey, registry)
		if exhausted {
			return sourceFetchResult{
				provenanceStatus: ProvenanceNotChecked,
				failureReason:    SourceUnknownBudgetExhausted,
			}
		}
		if res.skipped {
			continue
		}
		if res.failureReason == "" {
			return res
		}
		lastFailure = res
		// Registries that hide private repositories from unauthorized callers
		// answer 404, so retry with the next credential on both 401/403 and 404.
		if res.failureReason != SourceUnknownAuthRequired && res.failureReason != SourceUnknownImageNotFound {
			return res
		}
	}

	return lastFailure
}

func (r *SourceReader) fetchSingleflight(ctx context.Context, ref name.Reference, platform v1.Platform, platformAssumed, strictPolicy bool, c credential, cacheKey, registry string) (sourceFetchResult, bool) {
	timeout := r.fetchTimeout
	if timeout <= 0 || (r.readBudget > 0 && r.readBudget < timeout) {
		timeout = r.readBudget
	}
	if timeout <= 0 {
		timeout = sourceReadBudget
	}

	r.mu.Lock()
	if cached, hit := r.getCachedLocked(cacheKey); hit {
		r.mu.Unlock()
		return cached, false
	}
	f := r.inflight[cacheKey]
	if f == nil {
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		f = &inflightSourceFetch{
			done:    make(chan struct{}),
			waiters: 1,
			cancel:  cancel,
		}
		r.inflight[cacheKey] = f
		go func() {
			defer cancel()
			res := r.fetchCredential(fetchCtx, ref, platform, platformAssumed, strictPolicy, c, cacheKey, registry)
			r.mu.Lock()
			f.res = res
			if r.inflight[cacheKey] == f {
				delete(r.inflight, cacheKey)
			}
			close(f.done)
			r.mu.Unlock()
		}()
	} else {
		f.waiters++
	}
	r.mu.Unlock()

	select {
	case <-f.done:
		return f.res, false
	case <-ctx.Done():
		r.mu.Lock()
		f.waiters--
		if f.waiters == 0 {
			f.cancel()
			if r.inflight[cacheKey] == f {
				delete(r.inflight, cacheKey)
			}
		}
		r.mu.Unlock()
		return sourceFetchResult{}, true
	}
}

// fetchCredential runs one credential lookup under a process-wide slot.
// Mirroring RuntimeInventory.attempt, authn.Resolve and the registry fetch run
// in a timeout-bounded goroutine with an outstanding cap so a hung credential
// helper subprocess cannot wedge slots indefinitely.
func (r *SourceReader) fetchCredential(ctx context.Context, ref name.Reference, platform v1.Platform, platformAssumed, strictPolicy bool, c credential, cacheKey, registry string) sourceFetchResult {
	select {
	case r.slots <- struct{}{}:
	case <-ctx.Done():
		return sourceFetchResult{
			provenanceStatus: ProvenanceNotChecked,
			failureReason:    SourceUnknownBudgetExhausted,
		}
	}
	defer func() { <-r.slots }()

	if r.rateLimited(registry) {
		return sourceFetchResult{
			provenanceStatus: ProvenanceNotChecked,
			failureReason:    SourceUnknownRateLimited,
		}
	}

	if r.outstanding.Load() >= maxOutstandingLookups {
		return sourceFetchResult{
			provenanceStatus: ProvenanceNotChecked,
			failureReason:    SourceUnknownBudgetExhausted,
		}
	}

	done := make(chan sourceFetchResult, 1)
	r.outstanding.Add(1)
	go func() {
		defer r.outstanding.Add(-1)
		done <- r.runCredentialFetch(ctx, ref, platform, platformAssumed, strictPolicy, c, cacheKey, registry)
	}()

	select {
	case res := <-done:
		return res
	case <-ctx.Done():
		return sourceFetchResult{
			provenanceStatus: ProvenanceNotChecked,
			failureReason:    SourceUnknownBudgetExhausted,
		}
	}
}

func (r *SourceReader) runCredentialFetch(ctx context.Context, ref name.Reference, platform v1.Platform, platformAssumed, strictPolicy bool, c credential, cacheKey, registry string) sourceFetchResult {
	var keychain authn.Keychain
	if c.radar && testSourceRadarKeychain != nil && testing.Testing() {
		keychain = testSourceRadarKeychain
	} else {
		var ok bool
		keychain, _, ok = r.keychain(ctx, c, ref)
		if !ok {
			return sourceFetchResult{skipped: true}
		}
	}
	auth, err := authn.Resolve(ctx, keychain, ref.Context())
	if err != nil {
		if ctx.Err() != nil {
			return sourceFetchResult{
				provenanceStatus: ProvenanceNotChecked,
				failureReason:    SourceUnknownBudgetExhausted,
			}
		}
		reason := mapFetchErrorReason(err)
		res := sourceFetchResult{
			provenanceStatus: ProvenanceNotChecked,
			failureReason:    reason,
		}
		r.cacheFailure(cacheKey, res, registry, err)
		return res
	}
	// Anonymous was already attempted first; skip ambient credentials that
	// resolve to anonymous so we neither duplicate the request nor cache an
	// anonymous outcome under the "radar" credential identity.
	if c.id() != "anonymous" && auth == authn.Anonymous {
		return sourceFetchResult{skipped: true}
	}

	res, err := r.fetchImageSource(ctx, ref, platform, platformAssumed, strictPolicy, auth)
	if err != nil {
		if ctx.Err() != nil {
			return sourceFetchResult{
				provenanceStatus: ProvenanceNotChecked,
				failureReason:    SourceUnknownBudgetExhausted,
			}
		}
		reason := mapFetchErrorReason(err)
		fail := sourceFetchResult{
			provenanceStatus: ProvenanceNotChecked,
			failureReason:    reason,
		}
		r.cacheFailure(cacheKey, fail, registry, err)
		return fail
	}

	ttl := sourceCredSuccessTTL
	if c.id() == "anonymous" {
		ttl = sourceAnonSuccessTTL
	}
	if res.provenanceStatus == ProvenanceUnreadable {
		ttl = sourceTransientFailureTTL
	}
	r.storeCached(cacheKey, res, ttl)
	return res
}

func (r *SourceReader) cacheFailure(cacheKey string, res sourceFetchResult, registry string, err error) {
	if errors.Is(err, errECRCredentials) {
		r.storeCached(cacheKey, res, sourceTransientFailureTTL)
		return
	}
	switch res.failureReason {
	case SourceUnknownRateLimited:
		r.backOff(registry)
	case SourceUnknownBudgetExhausted:
		// Never cache budget exhaustion.
	case SourceUnknownImageNotFound, SourceUnknownBlocked, SourceUnknownAuthRequired:
		r.storeCached(cacheKey, res, sourceFailureTTL)
	default:
		r.storeCached(cacheKey, res, sourceTransientFailureTTL)
	}
}

func mapFetchErrorReason(err error) string {
	if isRefused(err) {
		return SourceUnknownBlocked
	}
	switch classifyFetchError(err).status {
	case StatusAuthRequired:
		return SourceUnknownAuthRequired
	case StatusBlocked:
		return SourceUnknownBlocked
	case StatusRateLimited:
		return SourceUnknownRateLimited
	case StatusNotFound:
		return SourceUnknownImageNotFound
	default:
		return SourceUnknownUnavailable
	}
}

func (r *SourceReader) roundTripper(strictPolicy bool) (http.RoundTripper, func()) {
	if r.transport != nil {
		return r.transport, func() {}
	}
	if testRegistryTransport != nil && testing.Testing() {
		return testRegistryTransport, func() {}
	}
	rt := r.guard.forLookup()
	if strictPolicy {
		rt.inCluster = true
		rt.pinnedOnly = true
	}
	rt.tlsForCredentials = true
	rt.requireTLS = false
	return rt, rt.closeIdle
}

func (r *SourceReader) fetchImageSource(ctx context.Context, ref name.Reference, platform v1.Platform, platformAssumed, strictPolicy bool, auth authn.Authenticator) (sourceFetchResult, error) {
	rt, closeIdle := r.roundTripper(strictPolicy)
	defer closeIdle()

	lookupCtx := withRegistryHost(ctx, ref.Context().RegistryStr())
	lookupCtx = context.WithValue(lookupCtx, publicECRManifestPacerKey{}, r.publicECRPacer)

	desc, err := remote.Get(ref,
		remote.WithContext(lookupCtx),
		remote.WithTransport(rt),
		remote.WithAuth(auth),
		remote.WithRetryBackoff(remote.Backoff{Steps: 1}),
		remote.WithRetryStatusCodes(),
	)
	if err != nil {
		return sourceFetchResult{}, err
	}

	if !desc.MediaType.IsIndex() {
		img, err := desc.Image()
		if err != nil {
			return sourceFetchResult{}, err
		}
		cfg, err := readBoundedConfig(img)
		if err != nil {
			return sourceFetchResult{}, err
		}
		return derivedFromConfig(cfg, nil, ProvenanceNoIndex), nil
	}

	idx, err := desc.ImageIndex()
	if err != nil {
		return sourceFetchResult{}, err
	}
	idxManifest, err := idx.IndexManifest()
	if err != nil {
		return sourceFetchResult{}, err
	}
	childDesc, resolvedPlatform, platformKnown, ok := selectPlatformDescriptor(idxManifest.Manifests, platform, platformAssumed)
	if !ok {
		return sourceFetchResult{}, fmt.Errorf("no manifest for platform %s/%s in index", platform.OS, platform.Architecture)
	}
	childImg, err := idx.Image(childDesc.Digest)
	if err != nil {
		return sourceFetchResult{}, err
	}
	cfg, err := readBoundedConfig(childImg)
	if err != nil {
		return sourceFetchResult{}, err
	}
	if !platformKnown && platformAssumed && cfg != nil && cfg.OS != "" && cfg.Architecture != "" {
		resolvedPlatform = v1.Platform{OS: cfg.OS, Architecture: cfg.Architecture}
		platformKnown = true
	}

	prov, provStatus, err := readIndexProvenance(lookupCtx, idx, idxManifest.Manifests, childDesc.Digest)
	if err != nil {
		return sourceFetchResult{}, err
	}
	res := derivedFromConfig(cfg, prov, provStatus)
	if platformAssumed && platformKnown && resolvedPlatform.OS != "" && resolvedPlatform.Architecture != "" {
		res.resolvedPlatform = resolvedPlatform
		res.platformResolved = true
	}
	return res, nil
}

func readBoundedConfig(img v1.Image) (*v1.ConfigFile, error) {
	manifest, err := img.Manifest()
	if err != nil {
		return nil, err
	}
	if manifest.Config.Size > maxConfigBytes {
		return nil, fmt.Errorf("image config is %d bytes, over the %d byte limit", manifest.Config.Size, maxConfigBytes)
	}
	rawCfg, err := img.RawConfigFile()
	if err != nil {
		return nil, err
	}
	if int64(len(rawCfg)) > maxConfigBytes {
		return nil, fmt.Errorf("image config is %d bytes, over the %d byte limit", len(rawCfg), maxConfigBytes)
	}
	return img.ConfigFile()
}

func selectPlatformDescriptor(manifests []v1.Descriptor, target v1.Platform, platformAssumed bool) (v1.Descriptor, v1.Platform, bool, bool) {
	var exact *v1.Descriptor
	var fallback *v1.Descriptor
	var singleRunnable *v1.Descriptor
	runnableCount := 0

	for i := range manifests {
		d := manifests[i]
		if d.Annotations[annotationRefType] == annotationRefTypeAttestation {
			continue
		}
		if d.Platform != nil && d.Platform.OS == "unknown" && d.Platform.Architecture == "unknown" {
			continue
		}
		runnableCount++
		if runnableCount == 1 {
			copyDesc := d
			singleRunnable = &copyDesc
		}

		if d.Platform == nil || target.OS == "" || target.Architecture == "" {
			continue
		}
		if d.Platform.OS != target.OS || d.Platform.Architecture != target.Architecture {
			continue
		}
		if target.Variant != "" {
			if d.Platform.Variant == target.Variant && exact == nil {
				copyDesc := d
				exact = &copyDesc
			}
			continue
		}
		if d.Platform.Variant == "" {
			if exact == nil {
				copyDesc := d
				exact = &copyDesc
			}
			continue
		}
		if fallback == nil {
			copyDesc := d
			fallback = &copyDesc
		}
	}
	if exact != nil {
		return *exact, *exact.Platform, !platformAssumed || runnableCount == 1, true
	}
	if fallback != nil {
		return *fallback, *fallback.Platform, !platformAssumed || runnableCount == 1, true
	}
	if (platformAssumed || target.OS == "" || target.Architecture == "") && runnableCount == 1 && singleRunnable != nil {
		if singleRunnable.Platform != nil && singleRunnable.Platform.OS != "" && singleRunnable.Platform.Architecture != "" {
			return *singleRunnable, *singleRunnable.Platform, true, true
		}
		return *singleRunnable, v1.Platform{}, false, true
	}
	return v1.Descriptor{}, v1.Platform{}, false, false
}

func readIndexProvenance(ctx context.Context, idx v1.ImageIndex, manifests []v1.Descriptor, childDigest v1.Hash) (*imagesource.Provenance, string, error) {
	wantDigest := childDigest.String()
	foundAttestation := false
	unreadable := false
	attInspected := 0
	layersRead := 0

	for _, d := range manifests {
		if d.Annotations[annotationRefType] != annotationRefTypeAttestation {
			continue
		}
		if !strings.EqualFold(d.Annotations[annotationRefDigest], wantDigest) {
			continue
		}
		foundAttestation = true
		if attInspected >= maxAttestationManifests || layersRead >= maxProvenanceLayers {
			break
		}
		attInspected++
		if d.Size > maxAttestationManifestBytes {
			unreadable = true
			continue
		}
		attImg, err := idx.Image(d.Digest)
		if err != nil {
			if ctx.Err() != nil || classifyFetchError(err).status == StatusRateLimited {
				return nil, ProvenanceNotChecked, err
			}
			unreadable = true
			continue
		}
		rawManifest, err := attImg.RawManifest()
		if err != nil {
			if ctx.Err() != nil || classifyFetchError(err).status == StatusRateLimited {
				return nil, ProvenanceNotChecked, err
			}
			unreadable = true
			continue
		}
		if len(rawManifest) > maxAttestationManifestBytes {
			unreadable = true
			continue
		}
		attManifest, err := attImg.Manifest()
		if err != nil {
			unreadable = true
			continue
		}
		for _, layerDesc := range attManifest.Layers {
			pt := layerDesc.Annotations[annotationPredicateType]
			if pt != slsaProvenanceV02 && pt != slsaProvenanceV1 {
				continue
			}
			if layersRead >= maxProvenanceLayers {
				break
			}
			layersRead++
			if layerDesc.Size > imagesource.MaxProvenanceBytes {
				unreadable = true
				continue
			}
			layer, err := attImg.LayerByDigest(layerDesc.Digest)
			if err != nil {
				unreadable = true
				continue
			}
			blob, err := readBoundedRawLayer(layer, imagesource.MaxProvenanceBytes)
			if err != nil {
				if ctx.Err() != nil || classifyFetchError(err).status == StatusRateLimited {
					return nil, ProvenanceNotChecked, err
				}
				unreadable = true
				continue
			}
			prov, err := imagesource.ParseProvenanceStatement(blob, wantDigest)
			if err != nil {
				unreadable = true
				continue
			}
			if prov != nil {
				return prov, ProvenanceRead, nil
			}
		}
	}

	if !foundAttestation {
		return nil, ProvenanceNone, nil
	}
	if unreadable {
		return nil, ProvenanceUnreadable, nil
	}
	return nil, ProvenanceNone, nil
}

func readBoundedRawLayer(layer v1.Layer, limit int64) ([]byte, error) {
	rc, err := layer.Compressed()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, imagesource.ErrStatementTooLarge
	}
	return data, nil
}

func derivedFromConfig(cfg *v1.ConfigFile, prov *imagesource.Provenance, provStatus string) sourceFetchResult {
	res := sourceFetchResult{
		provenance:       prov,
		provenanceStatus: provStatus,
	}
	if cfg == nil {
		return res
	}
	res.configCreated = cfg.Created.Time

	if len(cfg.Config.Labels) > 0 {
		var labels map[string]string
		for _, k := range sourceRelevantLabels {
			if v, ok := cfg.Config.Labels[k]; ok {
				if labels == nil {
					labels = make(map[string]string, len(sourceRelevantLabels))
				}
				labels[k] = v
			}
		}
		res.labels = labels
	}

	// Retain ONLY the two DD_GIT_* keys from image config Env; other keys can hold secrets.
	var repoEntry, revEntry string
	for _, entry := range cfg.Config.Env {
		k, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		switch k {
		case envDDGitRepoURL:
			repoEntry = entry
		case envDDGitCommitSHA:
			revEntry = entry
		}
	}
	if repoEntry != "" || revEntry != "" {
		res.imageEnv = make([]string, 0, 2)
		if repoEntry != "" {
			res.imageEnv = append(res.imageEnv, repoEntry)
		}
		if revEntry != "" {
			res.imageEnv = append(res.imageEnv, revEntry)
		}
	}

	return res
}

func (r *SourceReader) getCached(key string) (sourceFetchResult, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.getCachedLocked(key)
}

func (r *SourceReader) getCachedLocked(key string) (sourceFetchResult, bool) {
	el, ok := r.cache[key]
	if !ok {
		return sourceFetchResult{}, false
	}
	entry := el.Value.(*cachedSource)
	if !entry.expires.IsZero() && r.now().After(entry.expires) {
		r.order.Remove(el)
		delete(r.cache, key)
		return sourceFetchResult{}, false
	}
	r.order.MoveToFront(el)
	return entry.result, true
}

func (r *SourceReader) storeCached(key string, res sourceFetchResult, ttl time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := &cachedSource{key: key, result: res}
	if ttl > 0 {
		entry.expires = r.now().Add(ttl)
	}
	if el, ok := r.cache[key]; ok {
		el.Value = entry
		r.order.MoveToFront(el)
		return
	}
	r.cache[key] = r.order.PushFront(entry)
	for r.order.Len() > sourceCacheEntries {
		oldest := r.order.Back()
		r.order.Remove(oldest)
		delete(r.cache, oldest.Value.(*cachedSource).key)
	}
}

func (r *SourceReader) rateLimited(registry string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	until, ok := r.backoff[registry]
	return ok && r.now().Before(until)
}

func (r *SourceReader) backOff(registry string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.backoff[registry] = r.now().Add(rateLimitBackoff)
}
