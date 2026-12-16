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
	"unicode"
	"unicode/utf8"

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
	SourceUnknownPlatformUnknown = "platform_unknown"
	// SourceUnknownNotRead marks an image a CacheOnly read found nothing cached
	// for; only CacheOnly reads report it.
	SourceUnknownNotRead = "not_read"
)

const (
	sourceFetchSlots               = 4
	sourceReadBudget               = 8 * time.Second
	sourceCacheEntries             = 1024
	sourceCacheMaxBytes            = 8 << 20
	sourceBackoffMaxHosts          = 1024
	maxCachedValueBytes            = 512
	maxMultiArchChildren           = 4
	sourceAnonSuccessTTL           = 24 * time.Hour
	sourceCredSuccessTTL           = time.Hour
	sourceAmbientCredSuccessTTL    = 5 * time.Minute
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
	NewestPodAt     string               `json:"newestPodAt,omitempty"`
	Source          imagesource.Evidence `json:"source"`
	Provenance      string               `json:"provenance"`
	Unknown         *SourceUnknown       `json:"unknown,omitempty"`
	// RunningSince is when this digest started running in the workload, as
	// RFC3339; RunningSinceFrom names the rule that answered it
	// (RunningSinceRecorded or RunningSinceReplicaSet). Set by the workload
	// source assembly, never by the reader.
	RunningSince     string `json:"runningSince,omitempty"`
	RunningSinceFrom string `json:"runningSinceFrom,omitempty"`
	// Previous is what the container ran before, from the same recorded change
	// that answered RunningSince.
	Previous *PreviousImage `json:"previous,omitempty"`
}

const (
	// RunningSinceRecorded dates the digest by the newest readable
	// RunningCodeChanged row for the container (observed live, or a
	// non-approximate rebuilt ReplicaSet row when the caller can get
	// replicasets).
	RunningSinceRecorded = "recorded"
	// RunningSinceReplicaSet dates the digest by the creation of the one
	// digest-pinned, never-reused Deployment ReplicaSet whose Pods run it.
	RunningSinceReplicaSet = "replicaset"
)

// PreviousImage is the old side of a recorded code change, emitted only with
// RunningSinceRecorded when the old side had a single unambiguous digest
// (len(old) == 1 and omittedOld == 0). Revision and Repository are present
// only when the recorded facts were not suspect and differ from the current
// commit.
type PreviousImage struct {
	Revision   string `json:"revision,omitempty"`
	Repository string `json:"repository,omitempty"`
	Image      string `json:"image,omitempty"`
	Digest     string `json:"digest,omitempty"`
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
	Access   func(ctx context.Context, pod *corev1.Pod) RegistryAccess
	// IncludeCompleted keeps Succeeded and Failed Pods (used for batch workloads
	// like Job, CronJob, and Workflow, newest first, capped at 20 Pods per
	// container name). Replicated kinds leave this false.
	IncludeCompleted bool
	// StrictAddressPolicy enforces the strict network policy (no loopback, pinned
	// proxies only) even when Radar is running outside a cluster — used when auth
	// is enabled or the server is bound to a shared listener.
	StrictAddressPolicy bool
	// Budget optionally tightens the total registry read deadline below the
	// reader's default (rows not reached before it expires report
	// budget_exhausted). Values <= 0 or larger than the reader default are ignored.
	Budget time.Duration
	// Deadline optionally sets an absolute cutoff for registry reads (tightened
	// against the reader's default budget). An already-elapsed Deadline skips
	// uncached network work and reports budget_exhausted for unreached rows.
	Deadline time.Time
	// CacheOnly answers from entries cached under the caller's credentials and
	// from Pod facts, never contacting a registry; images with nothing cached
	// report not_read.
	CacheOnly bool
}

type backoffKey struct {
	registry      string
	authenticated bool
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
	maxCacheBytes  int64
	slots          chan struct{}
	outstanding    atomic.Int32
	publicECRPacer *publicECRManifestPacer

	mu         sync.Mutex
	cache      map[string]*list.Element
	order      *list.List
	cacheBytes int64
	backoff    map[backoffKey]time.Time
	inflight   map[string]*inflightSourceFetch
}

type inflightFetchKey struct{}

type inflightWaiter struct {
	deadline    time.Time
	hasDeadline bool
}

func newInflightWaiter(ctx context.Context) *inflightWaiter {
	d, ok := ctx.Deadline()
	return &inflightWaiter{deadline: d, hasDeadline: ok}
}

type inflightSourceFetch struct {
	done          chan struct{}
	res           sourceFetchResult
	cancel        context.CancelFunc
	fetchDeadline time.Time

	mu         sync.Mutex
	waiterSet  map[*inflightWaiter]struct{}
	provCancel context.CancelFunc
	provTimer  *time.Timer
	timerGen   uint64
	partial    sourceFetchResult
	hasPartial bool
}

func (f *inflightSourceFetch) effectiveDeadlineLocked() time.Time {
	if len(f.waiterSet) == 0 {
		return f.fetchDeadline
	}
	var maxD time.Time
	for w := range f.waiterSet {
		if !w.hasDeadline {
			return f.fetchDeadline
		}
		if w.deadline.After(maxD) {
			maxD = w.deadline
		}
	}
	if !maxD.IsZero() && maxD.Before(f.fetchDeadline) {
		return maxD
	}
	return f.fetchDeadline
}

func (f *inflightSourceFetch) rescheduleProvenanceMarginLocked() {
	if f.provTimer != nil {
		f.provTimer.Stop()
		f.provTimer = nil
	}
	f.timerGen++
	if f.provCancel == nil {
		return
	}
	remaining := time.Until(f.effectiveDeadlineLocked())
	if remaining <= 40*time.Millisecond {
		cancel := f.provCancel
		f.provCancel = nil
		cancel()
		return
	}
	margin := min(200*time.Millisecond, remaining/4)
	gen := f.timerGen
	f.provTimer = time.AfterFunc(remaining-margin, func() {
		f.mu.Lock()
		if f.timerGen != gen || f.provCancel == nil {
			f.mu.Unlock()
			return
		}
		cancel := f.provCancel
		f.provCancel = nil
		f.provTimer = nil
		f.mu.Unlock()
		cancel()
	})
}

func (f *inflightSourceFetch) addWaiter(w *inflightWaiter) {
	f.mu.Lock()
	f.waiterSet[w] = struct{}{}
	f.rescheduleProvenanceMarginLocked()
	f.mu.Unlock()
}

func (f *inflightSourceFetch) removeWaiter(w *inflightWaiter) (int, sourceFetchResult, bool) {
	f.mu.Lock()
	delete(f.waiterSet, w)
	remaining := len(f.waiterSet)
	partial, hasPartial := f.partial, f.hasPartial
	if remaining > 0 {
		f.rescheduleProvenanceMarginLocked()
	} else {
		f.timerGen++
		if f.provTimer != nil {
			f.provTimer.Stop()
			f.provTimer = nil
		}
	}
	f.mu.Unlock()
	return remaining, partial, hasPartial
}

func (f *inflightSourceFetch) setPartial(res sourceFetchResult) {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.partial = res
	f.hasPartial = true
	f.mu.Unlock()
}

type cachedSource struct {
	key     string
	result  sourceFetchResult
	expires time.Time
	bytes   int64
}

// sourceFetchResult holds ONLY derived, normalized, length-bounded source
// inputs (never raw configs, arbitrary labels, arbitrary env vars, or raw
// provenance JSON).
type sourceFetchResult struct {
	labels                  map[string]string
	imageEnv                []string
	configCreated           time.Time
	provenance              *imagesource.Provenance
	provenanceStatus        string
	provenanceFailureReason string
	resolvedPlatform        v1.Platform
	platformResolved        bool
	platformSpecific        bool
	failureReason           string
	blockedPrivateHost      bool
	skipped                 bool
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
		backoff:        make(map[backoffKey]time.Time),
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
	newestPodAt     time.Time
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
		if req.IncludeCompleted {
			return cmp.Or(
				cmp.Compare(containerKindRank(a.kind), containerKindRank(b.kind)),
				b.newestPodAt.Compare(a.newestPodAt),
				cmp.Compare(b.pods, a.pods),
				strings.Compare(a.container, b.container),
				strings.Compare(a.digest, b.digest),
				strings.Compare(formatPlatform(a.platform), formatPlatform(b.platform)),
				strings.Compare(a.image, b.image),
			)
		}
		return cmp.Or(
			cmp.Compare(containerKindRank(a.kind), containerKindRank(b.kind)),
			cmp.Compare(b.pods, a.pods),
			strings.Compare(a.container, b.container),
			strings.Compare(a.digest, b.digest),
			strings.Compare(formatPlatform(a.platform), formatPlatform(b.platform)),
			strings.Compare(a.image, b.image),
		)
	})

	budget := r.readBudget
	if budget <= 0 {
		budget = sourceReadBudget
	}
	if req.Budget > 0 && req.Budget < budget {
		budget = req.Budget
	}
	var (
		readCtx context.Context
		cancel  context.CancelFunc
	)
	if !req.Deadline.IsZero() {
		deadline := req.Deadline
		if maxDeadline := time.Now().Add(budget); maxDeadline.Before(deadline) {
			deadline = maxDeadline
		}
		readCtx, cancel = context.WithDeadline(ctx, deadline)
	} else {
		readCtx, cancel = context.WithTimeout(ctx, budget)
	}
	defer cancel()

	// Resolve RegistryAccess once per distinct (namespace, pull-secret set)
	// within this Read, bounded by readCtx so a slow SAR stays within budget.
	accessByKey := make(map[string]RegistryAccess)
	if req.Access != nil {
	accessLoop:
		for _, g := range groups {
			if g.ref == nil {
				continue
			}
			for _, pod := range g.podsList {
				if pod == nil {
					continue
				}
				if readCtx.Err() != nil {
					break accessLoop
				}
				ak := podAccessKey(pod)
				if _, ok := accessByKey[ak]; !ok {
					accessByKey[ak] = req.Access(readCtx, pod)
				}
			}
		}
	}

	results := make([]sourceFetchResult, len(groups))
	type fetchJob struct {
		index int
		group *sourceGroup
		creds []credential
	}
	var jobs []fetchJob
	for i, g := range groups {
		if g.ref == nil {
			results[i] = sourceFetchResult{
				provenanceStatus: ProvenanceNotChecked,
				failureReason:    SourceUnknownIdentityUnknown,
			}
			continue
		}
		access := unionGroupAccess(g.podsList, accessByKey)
		creds := r.credentials(readCtx, g.ref, access)
		if cached, hit := r.lookupCachedGroup(g, req.StrictAddressPolicy, creds); hit {
			if cached.failureReason == "" || readCtx.Err() == nil || req.CacheOnly {
				results[i] = cached
				continue
			}
		}
		if req.CacheOnly {
			results[i] = sourceFetchResult{
				provenanceStatus: ProvenanceNotChecked,
				failureReason:    SourceUnknownNotRead,
			}
			continue
		}
		if readCtx.Err() != nil {
			results[i] = sourceFetchResult{
				provenanceStatus: ProvenanceNotChecked,
				failureReason:    SourceUnknownBudgetExhausted,
			}
			continue
		}
		if len(jobs) >= maxUncachedSourceGroupsPerRead {
			results[i] = sourceFetchResult{
				provenanceStatus: ProvenanceNotChecked,
				failureReason:    SourceUnknownBudgetExhausted,
			}
			continue
		}
		jobs = append(jobs, fetchJob{index: i, group: g, creds: creds})
	}

	if len(jobs) > 0 {
		workers := min(len(jobs), sourceFetchSlots)
		jobCh := make(chan fetchJob, len(jobs))
		for _, job := range jobs {
			jobCh <- job
		}
		close(jobCh)

		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				for job := range jobCh {
					results[job.index] = r.fetchGroup(readCtx, job.group, req.StrictAddressPolicy, job.creds)
				}
			})
		}
		wg.Wait()
	}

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
			ImageRef:      imageRefWithoutTagOrDigest(g.image),
			ConfigCreated: res.configCreated,
			Provenance:    res.provenance,
		})

		provStatus := res.provenanceStatus
		if provStatus == "" {
			provStatus = ProvenanceNotChecked
		}

		newestPodAt := ""
		if !g.newestPodAt.IsZero() {
			newestPodAt = g.newestPodAt.UTC().Format(time.RFC3339)
		}
		row := ImageSource{
			Container:   g.container,
			Kind:        g.kind,
			Image:       g.image,
			Digest:      g.digest,
			Pods:        g.pods,
			NewestPodAt: newestPodAt,
			Source:      ev,
			Provenance:  provStatus,
		}
		if g.ref != nil {
			if res.platformResolved {
				row.Platform = formatPlatform(res.resolvedPlatform)
				row.PlatformAssumed = false
			} else if !g.platformAssumed {
				row.Platform = formatPlatform(g.platform)
				row.PlatformAssumed = false
			} else {
				row.Platform = ""
				row.PlatformAssumed = true
			}
		}

		switch {
		case res.failureReason != "":
			row.Unknown = &SourceUnknown{Reason: res.failureReason}
		case ev.Repository == nil && ev.Revision == nil && ev.RevisionCandidate == nil:
			if provStatus == ProvenanceUnreadable {
				reason := res.provenanceFailureReason
				if reason == "" {
					reason = SourceUnknownUnavailable
				}
				row.Unknown = &SourceUnknown{Reason: reason}
			} else {
				row.Unknown = &SourceUnknown{Reason: SourceUnknownNoMetadata}
			}
		}

		out = append(out, row)
	}

	slices.SortFunc(out, func(a, b ImageSource) int {
		if req.IncludeCompleted {
			return cmp.Or(
				cmp.Compare(containerKindRank(a.Kind), containerKindRank(b.Kind)),
				compareNewestPodAtDesc(a.NewestPodAt, b.NewestPodAt),
				cmp.Compare(b.Pods, a.Pods),
				strings.Compare(a.Container, b.Container),
				strings.Compare(a.Digest, b.Digest),
				strings.Compare(a.Platform, b.Platform),
				strings.Compare(a.Image, b.Image),
			)
		}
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

func compareNewestPodAtDesc(a, b string) int {
	if a == b {
		return 0
	}
	if a == "" {
		return 1
	}
	if b == "" {
		return -1
	}
	// Both strings are UTC RFC3339 timestamps (YYYY-MM-DDTHH:MM:SSZ).
	return strings.Compare(b, a)
}

func podAccessKey(pod *corev1.Pod) string {
	if pod == nil {
		return ""
	}
	if len(pod.Spec.ImagePullSecrets) == 0 {
		return pod.Namespace
	}
	names := make([]string, 0, len(pod.Spec.ImagePullSecrets))
	for _, ref := range pod.Spec.ImagePullSecrets {
		if ref.Name != "" {
			names = append(names, ref.Name)
		}
	}
	if len(names) == 0 {
		return pod.Namespace
	}
	slices.Sort(names)
	names = slices.Compact(names)
	return pod.Namespace + "\x00" + strings.Join(names, "\x00")
}

func unionGroupAccess(pods []*corev1.Pod, accessByKey map[string]RegistryAccess) RegistryAccess {
	var combined RegistryAccess
	seen := make(map[string]struct{})
	for _, pod := range pods {
		if pod == nil {
			continue
		}
		a := accessByKey[podAccessKey(pod)]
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

func formatPlatform(p v1.Platform) string {
	if p.OS == "" || p.Architecture == "" {
		return ""
	}
	if p.Variant != "" {
		return p.OS + "/" + p.Architecture + "/" + p.Variant
	}
	return p.OS + "/" + p.Architecture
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
	var observations []observedContainer

	for _, pod := range eligible {
		var platform v1.Platform
		assumed := true
		if platformFor != nil && pod.Spec.NodeName != "" {
			if p, ok := platformFor(pod.Spec.NodeName); ok && p.OS != "" && p.Architecture != "" {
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

	byKey := make(map[sourceGroupKey]*sourceGroup)
	var groups []*sourceGroup
	for _, obs := range observations {
		var key sourceGroupKey
		if obs.ref != nil {
			key = sourceGroupKey{
				container: obs.pc.container.Name,
				digest:    obs.normalizedDigest,
				platform:  formatPlatform(obs.platform),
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
		}
		g.pods++
		g.podsList = append(g.podsList, obs.pod)
		if ts := obs.pod.CreationTimestamp.Time; !ts.IsZero() && ts.After(g.newestPodAt) {
			g.newestPodAt = ts
		}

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
		switch e.Name {
		case envDDGitRepoURL:
			if e.ValueFrom != nil {
				repo = ""
			} else {
				repo = e.Value
			}
		case envDDGitCommitSHA:
			if e.ValueFrom != nil {
				rev = ""
			} else {
				rev = e.Value
			}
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

func imageRefWithoutTagOrDigest(specImage string) string {
	beforeDigest, _, _ := strings.Cut(strings.TrimSpace(specImage), "@")
	if beforeDigest == "" {
		return ""
	}
	lastSlash := strings.LastIndexByte(beforeDigest, '/')
	if colon := strings.LastIndexByte(beforeDigest, ':'); colon > lastSlash {
		return beforeDigest[:colon]
	}
	return beforeDigest
}

// CachedSource answers a spec image pinned by digest from what earlier reads
// left in the cache, and never contacts a registry: an image named by tag, or
// a digest no read has cached, answers false. Entries count only under the
// credentials access allows, as Read would use them, and for any platform as
// long as every cached platform names the same source.
func (r *SourceReader) CachedSource(ctx context.Context, specImage string, access RegistryAccess, strictPolicy bool) (ImageSource, bool) {
	ref, err := name.ParseReference(specImage)
	if err != nil {
		return ImageSource{}, false
	}
	digest, ok := ref.(name.Digest)
	if !ok {
		return ImageSource{}, false
	}
	creds := r.credentials(ctx, digest, access)
	prefix := digest.Name() + "|"

	var keys []string
	r.mu.Lock()
	for key := range r.cache {
		rest, ok := strings.CutPrefix(key, prefix)
		if !ok {
			continue
		}
		allowed := false
		for _, c := range creds {
			if platformPart, ok := strings.CutSuffix(rest, "|"+c.id()); ok {
				allowed = strings.HasSuffix(platformPart, "|strict") == strictPolicy
				break
			}
		}
		if allowed {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	var hits []sourceFetchResult
	for _, key := range keys {
		if res, hit := r.getCachedLocked(key); hit && !res.skipped && res.failureReason == "" && !res.platformSpecific {
			hits = append(hits, res)
		}
	}
	r.mu.Unlock()
	if len(hits) == 0 {
		return ImageSource{}, false
	}

	var row ImageSource
	for i, res := range hits {
		ev := imagesource.Resolve(imagesource.Inputs{
			Labels:        res.labels,
			ImageEnv:      res.imageEnv,
			Tag:           imageTag(specImage),
			ImageRef:      imageRefWithoutTagOrDigest(specImage),
			ConfigCreated: res.configCreated,
			Provenance:    res.provenance,
		})
		if i > 0 && (!sameFact(ev.Repository, row.Source.Repository) || !sameFact(ev.Revision, row.Source.Revision)) {
			return ImageSource{}, false
		}
		if i == 0 {
			provStatus := res.provenanceStatus
			if provStatus == "" {
				provStatus = ProvenanceNotChecked
			}
			row = ImageSource{Image: specImage, Digest: digest.Name(), Source: ev, Provenance: provStatus}
		}
	}
	if row.Source.Repository == nil && row.Source.Revision == nil && row.Source.RevisionCandidate == nil {
		row.Unknown = &SourceUnknown{Reason: SourceUnknownNoMetadata}
	}
	return row, true
}

// sameFact compares what a reader would be told: one platform's verified
// commit and another's possibly inherited one with the same value disagree.
func sameFact(a, b *imagesource.Fact) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Value == b.Value && a.Suspect == b.Suspect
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
	key := ref.Name() + "|" + formatPlatform(platform)
	if platformAssumed {
		key += "?assumed"
	}
	if strictPolicy {
		key += "|strict"
	}
	return key + "|" + c.id()
}

func shouldTryNextCredential(c credential, res sourceFetchResult) bool {
	if refusedCredential(res) {
		return true
	}
	if c.id() == "anonymous" && res.failureReason == SourceUnknownRateLimited {
		return true
	}
	// An anonymous attempt blocked only because the registry redirected to a
	// second private token/blob host may succeed once an authorized credential
	// enables anyPrivate (matching guarded image inspection).
	return c.id() == "anonymous" && res.failureReason == SourceUnknownBlocked && res.blockedPrivateHost
}

func (r *SourceReader) lookupCachedGroup(g *sourceGroup, strictPolicy bool, creds []credential) (sourceFetchResult, bool) {
	for _, c := range creds {
		cacheKey := sourceCacheKey(g.ref, g.platform, g.platformAssumed, strictPolicy, c)
		if cached, hit := r.getCached(cacheKey); hit && !cached.skipped && cached.failureReason == "" {
			return cached, true
		}
	}
	var lastFailure sourceFetchResult
	haveFailure := false
	for _, c := range creds {
		cacheKey := sourceCacheKey(g.ref, g.platform, g.platformAssumed, strictPolicy, c)
		cached, hit := r.getCached(cacheKey)
		if !hit {
			return sourceFetchResult{}, false
		}
		if cached.skipped {
			continue
		}
		if cached.failureReason == "" {
			return cached, true
		}
		lastFailure = cached
		haveFailure = true
		if shouldTryNextCredential(c, cached) {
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
	// A later credential refused (often a stale login) says nothing about an
	// image anonymous callers can pull once the limit lifts, and its failure
	// is cached far longer than the rate-limit backoff.
	var rateLimited *sourceFetchResult

	for _, c := range creds {
		cacheKey := sourceCacheKey(g.ref, g.platform, g.platformAssumed, strictPolicy, c)
		if cached, hit := r.getCached(cacheKey); hit {
			if cached.skipped {
				continue
			}
			if cached.failureReason == "" {
				return cached
			}
			lastFailure = cached
			if shouldTryNextCredential(c, cached) {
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

		if r.rateLimited(registry, c.id() != "anonymous") {
			rl := sourceFetchResult{
				provenanceStatus: ProvenanceNotChecked,
				failureReason:    SourceUnknownRateLimited,
			}
			lastFailure = rl
			if shouldTryNextCredential(c, rl) {
				rateLimited = &rl
				continue
			}
			return rl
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
		// answer 404, so retry with the next credential on both 401/403 and 404
		// (and when an anonymous probe hit a second private token/blob host).
		if !shouldTryNextCredential(c, res) {
			return res
		}
		if res.failureReason == SourceUnknownRateLimited {
			rateLimited = &res
		}
	}

	if rateLimited != nil && refusedCredential(lastFailure) {
		return *rateLimited
	}
	return lastFailure
}

func refusedCredential(res sourceFetchResult) bool {
	return res.failureReason == SourceUnknownAuthRequired || res.failureReason == SourceUnknownImageNotFound
}

func (r *SourceReader) tryAcquireOutstanding() bool {
	for {
		cur := r.outstanding.Load()
		if cur >= maxOutstandingLookups {
			return false
		}
		if r.outstanding.CompareAndSwap(cur, cur+1) {
			return true
		}
	}
}

func (r *SourceReader) fetchSingleflight(ctx context.Context, ref name.Reference, platform v1.Platform, platformAssumed, strictPolicy bool, c credential, cacheKey, registry string) (sourceFetchResult, bool) {
	timeout := r.fetchTimeout
	if timeout <= 0 || (r.readBudget > 0 && r.readBudget < timeout) {
		timeout = r.readBudget
	}
	if timeout <= 0 {
		timeout = sourceReadBudget
	}

	waiter := newInflightWaiter(ctx)

	// Fast path: cache hit or attach to an already-admitted in-flight lookup
	// without consuming a registry slot.
	r.mu.Lock()
	if cached, hit := r.getCachedLocked(cacheKey); hit {
		r.mu.Unlock()
		return cached, false
	}
	f := r.inflight[cacheKey]
	if f != nil {
		f.addWaiter(waiter)
		r.mu.Unlock()
		return r.waitSingleflight(ctx, cacheKey, f, waiter)
	}
	r.mu.Unlock()

	// Admit bounded work BEFORE creating an inflight entry or spawning a worker:
	// wait for a process-wide registry slot while honoring ctx cancellation.
	select {
	case r.slots <- struct{}{}:
	case <-ctx.Done():
		return sourceFetchResult{}, true
	}

	r.mu.Lock()
	if cached, hit := r.getCachedLocked(cacheKey); hit {
		r.mu.Unlock()
		<-r.slots
		return cached, false
	}
	if existing := r.inflight[cacheKey]; existing != nil {
		existing.addWaiter(waiter)
		r.mu.Unlock()
		<-r.slots
		return r.waitSingleflight(ctx, cacheKey, existing, waiter)
	}
	if r.rateLimitedLocked(registry, c.id() != "anonymous") {
		r.mu.Unlock()
		<-r.slots
		return sourceFetchResult{
			provenanceStatus: ProvenanceNotChecked,
			failureReason:    SourceUnknownRateLimited,
		}, false
	}
	if !r.tryAcquireOutstanding() {
		r.mu.Unlock()
		<-r.slots
		return sourceFetchResult{}, true
	}

	fetchDeadline := time.Now().Add(timeout)
	fetchCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), fetchDeadline)
	f = &inflightSourceFetch{
		done:          make(chan struct{}),
		cancel:        cancel,
		fetchDeadline: fetchDeadline,
		waiterSet:     map[*inflightWaiter]struct{}{waiter: {}},
	}
	fetchCtx = context.WithValue(fetchCtx, inflightFetchKey{}, f)
	r.inflight[cacheKey] = f
	r.mu.Unlock()

	// The worker owns both the acquired r.slots permit and the r.outstanding
	// count. Mirroring RuntimeInventory.attempt, authn.Resolve and the registry
	// fetch run in an inner goroutine so a hung credential helper subprocess
	// releases r.slots on timeout while still counting toward r.outstanding
	// until it exits.
	go func() {
		done := make(chan sourceFetchResult, 1)
		go func() {
			defer r.outstanding.Add(-1)
			done <- r.runCredentialFetch(fetchCtx, ref, platform, platformAssumed, strictPolicy, c, cacheKey, registry)
		}()

		var res sourceFetchResult
		select {
		case res = <-done:
		case <-fetchCtx.Done():
			res = sourceFetchResult{
				provenanceStatus: ProvenanceNotChecked,
				failureReason:    SourceUnknownBudgetExhausted,
			}
		}
		<-r.slots
		cancel()

		r.mu.Lock()
		f.res = res
		if r.inflight[cacheKey] == f {
			delete(r.inflight, cacheKey)
		}
		close(f.done)
		r.mu.Unlock()
	}()

	return r.waitSingleflight(ctx, cacheKey, f, waiter)
}

func (r *SourceReader) waitSingleflight(ctx context.Context, cacheKey string, f *inflightSourceFetch, w *inflightWaiter) (sourceFetchResult, bool) {
	select {
	case <-f.done:
		return f.res, false
	case <-ctx.Done():
		r.mu.Lock()
		remaining, partial, hasPartial := f.removeWaiter(w)
		if remaining == 0 {
			f.cancel()
			if r.inflight[cacheKey] == f {
				delete(r.inflight, cacheKey)
			}
		}
		r.mu.Unlock()
		if hasPartial && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return partial, false
		}
		return sourceFetchResult{}, true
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
		r.cacheFailure(cacheKey, res, registry, c, err)
		return res
	}
	// Anonymous was already attempted first; skip ambient credentials that
	// resolve to anonymous so we neither duplicate the request nor cache an
	// anonymous outcome under the "radar" credential identity.
	if c.id() != "anonymous" && auth == authn.Anonymous {
		// Remember it: ambient credentials rarely appear, and resolving them can
		// run credential helpers or call a metadata server on every poll.
		skipped := sourceFetchResult{skipped: true}
		r.storeCached(cacheKey, skipped, sourceFailureTTL)
		return skipped
	}

	res, provRateLimited, provInterrupted, err := r.fetchImageSource(ctx, ref, platform, platformAssumed, strictPolicy, auth)
	if err != nil {
		if ctx.Err() != nil {
			return sourceFetchResult{
				provenanceStatus: ProvenanceNotChecked,
				failureReason:    SourceUnknownBudgetExhausted,
			}
		}
		reason := mapFetchErrorReason(err)
		fail := sourceFetchResult{
			provenanceStatus:   ProvenanceNotChecked,
			failureReason:      reason,
			blockedPrivateHost: errors.Is(err, errBlockedPrivateHost),
		}
		r.cacheFailure(cacheKey, fail, registry, c, err)
		return fail
	}

	if provRateLimited {
		r.backOff(registry, c.id() != "anonymous")
		return res
	}
	if provInterrupted {
		// Config evidence was preserved after a deadline/cancellation during
		// provenance retrieval; return it without caching so a subsequent read
		// can retry provenance.
		return res
	}

	ttl := sourceCredSuccessTTL
	switch {
	case c.id() == "anonymous":
		ttl = sourceAnonSuccessTTL
	case c.radar:
		ttl = sourceAmbientCredSuccessTTL
	}
	if res.provenanceStatus == ProvenanceUnreadable {
		ttl = sourceTransientFailureTTL
	}
	r.storeCached(cacheKey, res, ttl)
	return res
}

func (r *SourceReader) cacheFailure(cacheKey string, res sourceFetchResult, registry string, c credential, err error) {
	if errors.Is(err, errECRCredentials) {
		r.storeCached(cacheKey, res, sourceTransientFailureTTL)
		return
	}
	switch res.failureReason {
	case SourceUnknownRateLimited:
		r.backOff(registry, c.id() != "anonymous")
	case SourceUnknownBudgetExhausted:
		// Never cache budget exhaustion.
	case SourceUnknownImageNotFound, SourceUnknownBlocked, SourceUnknownAuthRequired:
		ttl := sourceFailureTTL
		if c.radar {
			ttl = sourceTransientFailureTTL
		}
		r.storeCached(cacheKey, res, ttl)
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

func (r *SourceReader) roundTripper(strictPolicy, authenticated bool) (http.RoundTripper, func()) {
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
	// Allow a second private token or blob host only when the request is
	// authenticated and the connection to the Pod's named registry itself
	// landed on a private or CGNAT address; a public registry must never pivot
	// into private space.
	rt.privateAfterNamed = authenticated
	rt.tlsForCredentials = true
	rt.tlsToNamed = authenticated
	rt.requireTLS = false
	return rt, rt.closeIdle
}

func armProvenanceMargin(ctx context.Context, cancelLookup context.CancelFunc) func() {
	if f, _ := ctx.Value(inflightFetchKey{}).(*inflightSourceFetch); f != nil {
		f.mu.Lock()
		f.provCancel = cancelLookup
		f.rescheduleProvenanceMarginLocked()
		f.mu.Unlock()
		return func() {
			f.mu.Lock()
			f.provCancel = nil
			f.timerGen++
			if f.provTimer != nil {
				f.provTimer.Stop()
				f.provTimer = nil
			}
			f.mu.Unlock()
		}
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return func() {}
	}
	remaining := time.Until(deadline)
	if remaining <= 40*time.Millisecond {
		return func() {}
	}
	margin := min(200*time.Millisecond, remaining/4)
	timer := time.AfterFunc(remaining-margin, cancelLookup)
	return func() { timer.Stop() }
}

func (r *SourceReader) fetchImageSource(ctx context.Context, ref name.Reference, platform v1.Platform, platformAssumed, strictPolicy bool, auth authn.Authenticator) (sourceFetchResult, bool, bool, error) {
	authenticated := auth != nil && auth != authn.Anonymous
	rt, closeIdle := r.roundTripper(strictPolicy, authenticated)
	defer closeIdle()

	lookupCtx, cancelLookup := context.WithCancel(withRegistryHost(ctx, ref.Context().RegistryStr()))
	defer cancelLookup()
	lookupCtx = context.WithValue(lookupCtx, publicECRManifestPacerKey{}, r.publicECRPacer)

	desc, err := remote.Get(ref,
		remote.WithContext(lookupCtx),
		remote.WithTransport(rt),
		remote.WithAuth(auth),
		remote.WithRetryBackoff(remote.Backoff{Steps: 1}),
		remote.WithRetryStatusCodes(),
	)
	if err != nil {
		return sourceFetchResult{}, false, false, err
	}

	if !desc.MediaType.IsIndex() {
		img, err := desc.Image()
		if err != nil {
			return sourceFetchResult{}, false, false, err
		}
		cfg, err := readBoundedConfig(img)
		if err != nil {
			return sourceFetchResult{}, false, false, err
		}
		res := derivedFromConfig(cfg, nil, ProvenanceNoIndex)
		if platformAssumed && cfg != nil && cfg.OS != "" && cfg.Architecture != "" {
			res.resolvedPlatform = v1.Platform{OS: cfg.OS, Architecture: cfg.Architecture, Variant: cfg.Variant}
			res.platformResolved = true
		}
		return res, false, false, nil
	}

	idx, err := desc.ImageIndex()
	if err != nil {
		return sourceFetchResult{}, false, false, err
	}
	idxManifest, err := idx.IndexManifest()
	if err != nil {
		return sourceFetchResult{}, false, false, err
	}

	sel := selectPlatformDescriptor(idxManifest.Manifests, platform, platformAssumed)
	switch sel.kind {
	case platformSelectNoMatch, platformSelectAmbiguous:
		return sourceFetchResult{
			provenanceStatus: ProvenanceNotChecked,
			failureReason:    SourceUnknownPlatformUnknown,
		}, false, false, nil
	case platformSelectMultiple:
		res, provRL, provInt, err := r.fetchMultiArchAgreement(ctx, lookupCtx, cancelLookup, ref, idx, idxManifest.Manifests, sel.candidates)
		res.platformSpecific = sel.platformSpecific
		return res, provRL, provInt, err
	}

	childDesc := sel.descriptor
	childImg, err := idx.Image(childDesc.Digest)
	if err != nil {
		return sourceFetchResult{}, false, false, err
	}
	cfg, err := readBoundedConfig(childImg)
	if err != nil {
		return sourceFetchResult{}, false, false, err
	}
	resolvedPlatform := sel.resolvedPlatform
	platformKnown := sel.platformKnown
	if !platformKnown && platformAssumed && cfg != nil && cfg.OS != "" && cfg.Architecture != "" {
		resolvedPlatform = v1.Platform{OS: cfg.OS, Architecture: cfg.Architecture, Variant: cfg.Variant}
		platformKnown = true
	}

	if f, _ := ctx.Value(inflightFetchKey{}).(*inflightSourceFetch); f != nil {
		partial := derivedFromConfig(cfg, nil, ProvenanceUnreadable)
		partial.provenanceFailureReason = SourceUnknownBudgetExhausted
		partial.platformSpecific = sel.platformSpecific
		if platformAssumed && platformKnown && resolvedPlatform.OS != "" && resolvedPlatform.Architecture != "" {
			partial.resolvedPlatform = resolvedPlatform
			partial.platformResolved = true
		}
		f.setPartial(partial)
	}

	stopMargin := armProvenanceMargin(ctx, cancelLookup)
	prov, provStatus, provRateLimited, provInterrupted := readIndexProvenance(lookupCtx, idx, idxManifest.Manifests, childDesc.Digest)
	stopMargin()

	res := derivedFromConfig(cfg, prov, provStatus)
	res.provenanceFailureReason = provenanceFailureReason(provStatus, provRateLimited, provInterrupted)
	res.platformSpecific = sel.platformSpecific
	if platformAssumed && platformKnown && resolvedPlatform.OS != "" && resolvedPlatform.Architecture != "" {
		res.resolvedPlatform = resolvedPlatform
		res.platformResolved = true
	}
	return res, provRateLimited, provInterrupted, nil
}

func provenanceFailureReason(provStatus string, rateLimited, interrupted bool) string {
	if provStatus != ProvenanceUnreadable {
		return ""
	}
	switch {
	case rateLimited:
		return SourceUnknownRateLimited
	case interrupted:
		return SourceUnknownBudgetExhausted
	default:
		return SourceUnknownUnavailable
	}
}

func (r *SourceReader) fetchMultiArchAgreement(ctx, lookupCtx context.Context, cancelLookup context.CancelFunc, ref name.Reference, idx v1.ImageIndex, manifests []v1.Descriptor, candidates []v1.Descriptor) (sourceFetchResult, bool, bool, error) {
	if len(candidates) > maxMultiArchChildren {
		return sourceFetchResult{
			provenanceStatus: ProvenanceNotChecked,
			failureReason:    SourceUnknownPlatformUnknown,
		}, false, false, nil
	}

	cfgs := make([]*v1.ConfigFile, len(candidates))
	for i, childDesc := range candidates {
		childImg, err := idx.Image(childDesc.Digest)
		if err != nil {
			return sourceFetchResult{}, false, false, err
		}
		cfg, err := readBoundedConfig(childImg)
		if err != nil {
			return sourceFetchResult{}, false, false, err
		}
		cfgs[i] = cfg
	}

	imageRef := ref.Context().Name()
	if f, _ := ctx.Value(inflightFetchKey{}).(*inflightSourceFetch); f != nil {
		partialResults := make([]sourceFetchResult, len(cfgs))
		partialEvs := make([]imagesource.Evidence, len(cfgs))
		for i, cfg := range cfgs {
			res := derivedFromConfig(cfg, nil, ProvenanceUnreadable)
			partialResults[i] = res
			partialEvs[i] = imagesource.Resolve(imagesource.Inputs{
				Labels:        res.labels,
				ImageEnv:      res.imageEnv,
				ImageRef:      imageRef,
				ConfigCreated: res.configCreated,
			})
		}
		if childrenEvidenceAgree(partialEvs) {
			partial := mergeMultiArchEvidence(partialResults, partialEvs, true)
			partial.provenanceFailureReason = SourceUnknownBudgetExhausted
			f.setPartial(partial)
		}
	}

	stopMargin := armProvenanceMargin(ctx, cancelLookup)
	defer stopMargin()

	childResults := make([]sourceFetchResult, len(candidates))
	childEvs := make([]imagesource.Evidence, len(candidates))
	anyRateLimited := false
	anyInterrupted := false
	anyUnreadable := false

	for i, childDesc := range candidates {
		var prov *imagesource.Provenance
		provStatus := ProvenanceUnreadable
		if !anyRateLimited && lookupCtx.Err() == nil {
			var rl, interrupted bool
			prov, provStatus, rl, interrupted = readIndexProvenance(lookupCtx, idx, manifests, childDesc.Digest)
			if rl {
				anyRateLimited = true
			}
			if interrupted {
				anyInterrupted = true
			}
		} else {
			anyInterrupted = true
		}
		if provStatus == ProvenanceUnreadable {
			anyUnreadable = true
		}
		res := derivedFromConfig(cfgs[i], prov, provStatus)
		childResults[i] = res
		childEvs[i] = imagesource.Resolve(imagesource.Inputs{
			Labels:        res.labels,
			ImageEnv:      res.imageEnv,
			ImageRef:      imageRef,
			ConfigCreated: res.configCreated,
			Provenance:    res.provenance,
		})
	}

	if !childrenEvidenceAgree(childEvs) {
		if anyUnreadable {
			return sourceFetchResult{
				provenanceStatus: ProvenanceUnreadable,
				failureReason:    provenanceFailureReason(ProvenanceUnreadable, anyRateLimited, anyInterrupted),
			}, anyRateLimited, anyInterrupted, nil
		}
		return sourceFetchResult{
			provenanceStatus: ProvenanceNotChecked,
			failureReason:    SourceUnknownPlatformUnknown,
		}, false, false, nil
	}

	merged := mergeMultiArchEvidence(childResults, childEvs, anyUnreadable)
	merged.provenanceFailureReason = provenanceFailureReason(merged.provenanceStatus, anyRateLimited, anyInterrupted)
	return merged, anyRateLimited, anyInterrupted, nil
}

func sourceOriginRank(o imagesource.Origin) int {
	switch o {
	case imagesource.OriginProvenance:
		return 1
	case imagesource.OriginOCILabel:
		return 2
	case imagesource.OriginLabelSchema:
		return 3
	case imagesource.OriginPodEnv:
		return 4
	case imagesource.OriginImageEnv:
		return 5
	default:
		return 6
	}
}

func childrenEvidenceAgree(evs []imagesource.Evidence) bool {
	if len(evs) <= 1 {
		return true
	}
	base := evs[0]
	var longestRev string
	if base.Revision != nil {
		longestRev = base.Revision.Value
	}
	for _, ev := range evs[1:] {
		if (base.Repository == nil) != (ev.Repository == nil) {
			return false
		}
		if base.Repository != nil {
			if !strings.EqualFold(base.Repository.Value, ev.Repository.Value) {
				return false
			}
			if base.Repository.Suspect != ev.Repository.Suspect {
				return false
			}
		}
		if (base.Revision == nil) != (ev.Revision == nil) {
			return false
		}
		if base.Revision != nil {
			b := ev.Revision.Value
			if longestRev != b && !strings.HasPrefix(longestRev, b) && !strings.HasPrefix(b, longestRev) {
				return false
			}
			if len(b) > len(longestRev) {
				longestRev = b
			}
			if base.Revision.Suspect != ev.Revision.Suspect {
				return false
			}
		}
	}
	return true
}

// mergeMultiArchEvidence merges agreeing child results conservatively without
// upgrading any field's origin or provenance status. When all children share
// the same origin per field (and same suspect flags, verified by
// childrenEvidenceAgree), that evidence is kept; when values agree but origins
// differ, each field is downgraded to the weakest origin observed across
// children and provenance is only reported as read when every child had
// provenance.
func mergeMultiArchEvidence(childResults []sourceFetchResult, childEvs []imagesource.Evidence, anyUnreadable bool) sourceFetchResult {
	allProvenanceRead := len(childResults) > 0
	for _, res := range childResults {
		if res.provenanceStatus != ProvenanceRead {
			allProvenanceRead = false
			break
		}
	}
	provStatus := ProvenanceNone
	switch {
	case anyUnreadable:
		provStatus = ProvenanceUnreadable
	case allProvenanceRead:
		provStatus = ProvenanceRead
	}

	baseEv := childEvs[0]
	sameOrigins := true
	for _, ev := range childEvs[1:] {
		if baseEv.Repository != nil && baseEv.Repository.Origin != ev.Repository.Origin {
			sameOrigins = false
			break
		}
		if baseEv.Revision != nil && baseEv.Revision.Origin != ev.Revision.Origin {
			sameOrigins = false
			break
		}
	}

	if sameOrigins {
		chosenIdx := 0
		if baseEv.Revision != nil {
			for i := 1; i < len(childEvs); i++ {
				if len(childEvs[i].Revision.Value) < len(childEvs[chosenIdx].Revision.Value) {
					chosenIdx = i
				}
			}
		}
		chosen := childResults[chosenIdx]
		chosen.provenanceStatus = provStatus
		chosen.resolvedPlatform = v1.Platform{}
		chosen.platformResolved = false
		return chosen
	}

	repoIdx := -1
	if baseEv.Repository != nil {
		repoIdx = 0
		for i := 1; i < len(childEvs); i++ {
			if sourceOriginRank(childEvs[i].Repository.Origin) > sourceOriginRank(childEvs[repoIdx].Repository.Origin) {
				repoIdx = i
			}
		}
	}
	revIdx := -1
	if baseEv.Revision != nil {
		revIdx = 0
		for i := 1; i < len(childEvs); i++ {
			curRank := sourceOriginRank(childEvs[i].Revision.Origin)
			bestRank := sourceOriginRank(childEvs[revIdx].Revision.Origin)
			if curRank > bestRank || (curRank == bestRank && len(childEvs[i].Revision.Value) < len(childEvs[revIdx].Revision.Value)) {
				revIdx = i
			}
		}
	}

	merged := sourceFetchResult{
		provenanceStatus: provStatus,
	}
	setLabel := func(k, v string) {
		if v == "" {
			return
		}
		if merged.labels == nil {
			merged.labels = make(map[string]string, 4)
		}
		merged.labels[k] = v
	}
	ensureProv := func() *imagesource.Provenance {
		if merged.provenance == nil {
			merged.provenance = &imagesource.Provenance{}
		}
		return merged.provenance
	}

	if repoIdx >= 0 {
		fact := childEvs[repoIdx].Repository
		switch fact.Origin {
		case imagesource.OriginProvenance:
			ensureProv().Source = fact.Value
		case imagesource.OriginOCILabel:
			setLabel("org.opencontainers.image.source", fact.Value)
		case imagesource.OriginLabelSchema:
			setLabel("org.label-schema.vcs-url", fact.Value)
		case imagesource.OriginImageEnv:
			merged.imageEnv = append(merged.imageEnv, envDDGitRepoURL+"="+fact.Value)
		}
		if fact.Suspect == imagesource.SuspectMayBeInherited {
			copyInheritedHints(&merged, setLabel, childResults[repoIdx])
		}
	}

	if revIdx >= 0 {
		fact := childEvs[revIdx].Revision
		switch fact.Origin {
		case imagesource.OriginProvenance:
			p := ensureProv()
			p.Revision = fact.Value
			p.Dirty = fact.Suspect == imagesource.SuspectDirtyCheckout
		case imagesource.OriginOCILabel:
			setLabel("org.opencontainers.image.revision", fact.Value)
		case imagesource.OriginLabelSchema:
			setLabel("org.label-schema.vcs-ref", fact.Value)
		case imagesource.OriginImageEnv:
			merged.imageEnv = append(merged.imageEnv, envDDGitCommitSHA+"="+fact.Value)
		}
		if fact.Suspect == imagesource.SuspectMayBeInherited {
			copyInheritedHints(&merged, setLabel, childResults[revIdx])
		} else if fact.Suspect == "" && merged.configCreated.IsZero() && !childResults[revIdx].configCreated.IsZero() {
			merged.configCreated = childResults[revIdx].configCreated
		}
	}

	return merged
}

func copyInheritedHints(dst *sourceFetchResult, setLabel func(k, v string), src sourceFetchResult) {
	if baseName := src.labels["org.opencontainers.image.base.name"]; baseName != "" && dst.labels["org.opencontainers.image.base.name"] == "" {
		setLabel("org.opencontainers.image.base.name", baseName)
	}
	if created := src.labels["org.opencontainers.image.created"]; created != "" && !src.configCreated.IsZero() && dst.configCreated.IsZero() {
		setLabel("org.opencontainers.image.created", created)
		dst.configCreated = src.configCreated
	}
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

type platformSelectionKind int

const (
	platformSelectNoMatch platformSelectionKind = iota
	platformSelectExact
	platformSelectAmbiguous
	platformSelectMultiple
)

type platformSelection struct {
	kind             platformSelectionKind
	descriptor       v1.Descriptor
	resolvedPlatform v1.Platform
	platformKnown    bool
	platformSpecific bool
	candidates       []v1.Descriptor
}

func runnableDescriptors(manifests []v1.Descriptor) []v1.Descriptor {
	var out []v1.Descriptor
	seen := make(map[string]struct{}, len(manifests))
	for _, d := range manifests {
		if d.Annotations[annotationRefType] == annotationRefTypeAttestation {
			continue
		}
		if d.Platform != nil && d.Platform.OS == "unknown" && d.Platform.Architecture == "unknown" {
			continue
		}
		key := d.Digest.String()
		if key != "" {
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
		}
		out = append(out, d)
	}
	return out
}

func selectPlatformDescriptor(manifests []v1.Descriptor, target v1.Platform, platformAssumed bool) platformSelection {
	runnable := runnableDescriptors(manifests)
	if len(runnable) == 0 {
		return platformSelection{kind: platformSelectNoMatch}
	}

	if platformAssumed || target.OS == "" || target.Architecture == "" {
		if len(runnable) == 1 {
			d := runnable[0]
			if d.Platform != nil && d.Platform.OS != "" && d.Platform.Architecture != "" {
				return platformSelection{
					kind:             platformSelectExact,
					descriptor:       d,
					resolvedPlatform: *d.Platform,
					platformKnown:    true,
				}
			}
			return platformSelection{
				kind:       platformSelectExact,
				descriptor: d,
			}
		}
		return platformSelection{
			kind:       platformSelectMultiple,
			candidates: runnable,
		}
	}

	var matches []v1.Descriptor
	for _, d := range runnable {
		if d.Platform == nil {
			continue
		}
		if d.Platform.OS != target.OS || d.Platform.Architecture != target.Architecture {
			continue
		}
		if target.Variant != "" && canonicalPlatformVariant(d.Platform.Architecture, d.Platform.Variant) != canonicalPlatformVariant(target.Architecture, target.Variant) {
			continue
		}
		matches = append(matches, d)
	}
	if len(matches) == 0 {
		return platformSelection{kind: platformSelectNoMatch}
	}
	if len(matches) > 1 {
		return platformSelection{
			kind:             platformSelectMultiple,
			candidates:       matches,
			platformSpecific: len(runnable) > len(matches),
		}
	}
	d := matches[0]
	return platformSelection{
		kind:             platformSelectExact,
		descriptor:       d,
		resolvedPlatform: *d.Platform,
		platformKnown:    true,
		platformSpecific: len(runnable) > 1,
	}
}

func canonicalPlatformVariant(arch, variant string) string {
	if arch == "arm64" && variant == "v8" {
		return ""
	}
	return variant
}

func readIndexProvenance(ctx context.Context, idx v1.ImageIndex, manifests []v1.Descriptor, childDigest v1.Hash) (prov *imagesource.Provenance, status string, rateLimited, interrupted bool) {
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
			unreadable = true
			break
		}
		attInspected++
		if d.Size > maxAttestationManifestBytes {
			unreadable = true
			continue
		}
		attImg, err := idx.Image(d.Digest)
		if err != nil {
			if classifyFetchError(err).status == StatusRateLimited {
				return nil, ProvenanceUnreadable, true, true
			}
			if ctx.Err() != nil {
				return nil, ProvenanceUnreadable, false, true
			}
			unreadable = true
			continue
		}
		rawManifest, err := attImg.RawManifest()
		if err != nil {
			if classifyFetchError(err).status == StatusRateLimited {
				return nil, ProvenanceUnreadable, true, true
			}
			if ctx.Err() != nil {
				return nil, ProvenanceUnreadable, false, true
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
				unreadable = true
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
				if classifyFetchError(err).status == StatusRateLimited {
					return nil, ProvenanceUnreadable, true, true
				}
				if ctx.Err() != nil {
					return nil, ProvenanceUnreadable, false, true
				}
				unreadable = true
				continue
			}
			p, err := imagesource.ParseProvenanceStatement(blob, wantDigest)
			if err != nil {
				unreadable = true
				continue
			}
			if p != nil {
				return p, ProvenanceRead, false, false
			}
		}
	}

	if !foundAttestation {
		return nil, ProvenanceNone, false, false
	}
	if unreadable {
		return nil, ProvenanceUnreadable, false, false
	}
	return nil, ProvenanceNone, false, false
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

func isSafeCachedValue(s string) bool {
	if s == "" || len(s) > maxCachedValueBytes || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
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

	// Normalize and bound every cached value BEFORE storing so oversized or
	// invalid label/env payloads are never retained in the shared cache.
	if len(cfg.Config.Labels) > 0 {
		var labels map[string]string
		put := func(k, v string) {
			if v == "" {
				return
			}
			if labels == nil {
				labels = make(map[string]string, len(sourceRelevantLabels))
			}
			labels[k] = v
		}
		for _, k := range sourceRelevantLabels {
			raw, ok := cfg.Config.Labels[k]
			if !ok || raw == "" {
				continue
			}
			switch k {
			case "org.opencontainers.image.source", "org.label-schema.vcs-url":
				if norm, ok := imagesource.NormalizeRepositoryURL(raw); ok {
					put(k, norm)
				}
			case "org.opencontainers.image.revision", "org.label-schema.vcs-ref":
				if sha, ok := imagesource.NormalizeRevision(raw); ok {
					put(k, sha)
				}
			case "org.opencontainers.image.created":
				if isSafeCachedValue(raw) {
					if t, err := time.Parse(time.RFC3339, raw); err == nil {
						put(k, t.UTC().Format(time.RFC3339))
					}
				}
			case "org.opencontainers.image.base.name":
				if isSafeCachedValue(raw) {
					put(k, strings.Clone(raw))
				}
			}
		}
		res.labels = labels
	}

	// Retain ONLY the validated, bounded DD_GIT_* keys from image config Env;
	// other keys can hold secrets. Later entries override earlier ones.
	var rawRepo, rawRev string
	for _, entry := range cfg.Config.Env {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		switch k {
		case envDDGitRepoURL:
			rawRepo = v
		case envDDGitCommitSHA:
			rawRev = v
		}
	}
	var normRepo, normRev string
	if rawRepo != "" {
		if norm, ok := imagesource.NormalizeRepositoryURL(rawRepo); ok {
			normRepo = norm
		}
	}
	if rawRev != "" {
		if sha, ok := imagesource.NormalizeRevision(rawRev); ok {
			normRev = sha
		}
	}
	if normRepo != "" || normRev != "" {
		res.imageEnv = make([]string, 0, 2)
		if normRepo != "" {
			res.imageEnv = append(res.imageEnv, envDDGitRepoURL+"="+normRepo)
		}
		if normRev != "" {
			res.imageEnv = append(res.imageEnv, envDDGitCommitSHA+"="+normRev)
		}
	}

	return res
}

func estimateCachedSourceBytes(key string, res sourceFetchResult) int64 {
	const fixedEntryOverhead = 256
	n := int64(fixedEntryOverhead + len(key) + len(res.provenanceStatus) + len(res.provenanceFailureReason) + len(res.failureReason))
	n += int64(len(res.resolvedPlatform.OS) + len(res.resolvedPlatform.Architecture) + len(res.resolvedPlatform.Variant))
	for k, v := range res.labels {
		n += int64(len(k) + len(v) + 32)
	}
	for _, e := range res.imageEnv {
		n += int64(len(e) + 16)
	}
	if res.provenance != nil {
		n += int64(64 + len(res.provenance.Source) + len(res.provenance.Revision) + len(res.provenance.HintSource) + len(res.provenance.HintRevision))
	}
	return n
}

func (r *SourceReader) cacheByteLimit() int64 {
	if r.maxCacheBytes > 0 {
		return r.maxCacheBytes
	}
	return sourceCacheMaxBytes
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
		r.cacheBytes -= entry.bytes
		return sourceFetchResult{}, false
	}
	r.order.MoveToFront(el)
	return entry.result, true
}

func (r *SourceReader) storeCached(key string, res sourceFetchResult, ttl time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	limit := r.cacheByteLimit()
	size := estimateCachedSourceBytes(key, res)
	if size > limit {
		return
	}
	entry := &cachedSource{key: key, result: res, bytes: size}
	if ttl > 0 {
		entry.expires = r.now().Add(ttl)
	}
	if el, ok := r.cache[key]; ok {
		prev := el.Value.(*cachedSource)
		r.cacheBytes -= prev.bytes
		el.Value = entry
		r.cacheBytes += size
		r.order.MoveToFront(el)
	} else {
		r.cache[key] = r.order.PushFront(entry)
		r.cacheBytes += size
	}
	for r.order.Len() > sourceCacheEntries || r.cacheBytes > limit {
		oldest := r.order.Back()
		if oldest == nil {
			break
		}
		evicted := oldest.Value.(*cachedSource)
		r.order.Remove(oldest)
		delete(r.cache, evicted.key)
		r.cacheBytes -= evicted.bytes
	}
}

func (r *SourceReader) rateLimited(registry string, authenticated bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rateLimitedLocked(registry, authenticated)
}

func (r *SourceReader) rateLimitedLocked(registry string, authenticated bool) bool {
	key := backoffKey{registry: registry, authenticated: authenticated}
	until, ok := r.backoff[key]
	if !ok {
		return false
	}
	if r.now().Before(until) {
		return true
	}
	delete(r.backoff, key)
	return false
}

func (r *SourceReader) backOff(registry string, authenticated bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	key := backoffKey{registry: registry, authenticated: authenticated}
	if _, exists := r.backoff[key]; !exists && len(r.backoff) >= sourceBackoffMaxHosts {
		for k, until := range r.backoff {
			if !now.Before(until) {
				delete(r.backoff, k)
			}
		}
		if len(r.backoff) >= sourceBackoffMaxHosts {
			var earliestKey backoffKey
			var earliestTime time.Time
			hasEarliest := false
			for k, until := range r.backoff {
				if !hasEarliest || until.Before(earliestTime) {
					earliestKey = k
					earliestTime = until
					hasEarliest = true
				}
			}
			if hasEarliest {
				delete(r.backoff, earliestKey)
			}
		}
	}
	r.backoff[key] = now.Add(rateLimitBackoff)
}
