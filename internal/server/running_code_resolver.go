package server

import (
	"context"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/skyhook-io/radar/internal/images"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/imagesource"
)

// backgroundRegistryAccess implements the process-wide credential policy for
// background running-code timeline resolution:
//   - auth enabled: Radar credentials + cached Pod pull Secrets
//   - auth disabled, in-cluster or shared listener: cached Pod pull Secrets only
//   - auth disabled, local loopback: Radar credentials + cached Pod pull Secrets
func backgroundRegistryAccess(authEnabled, inCluster, sharedListener bool, cache *k8s.ResourceCache, pod *corev1.Pod) images.RegistryAccess {
	access := images.RegistryAccess{
		RadarCredentials: authEnabled || (!inCluster && !sharedListener),
	}
	if cache != nil && pod != nil {
		access.PullSecrets = podPullSecrets(cache, pod)
	}
	return access
}

func newRunningCodeResolver(authEnabled, inCluster, sharedListener bool) k8s.RunningCodeResolver {
	return newRunningCodeResolverWithClient(authEnabled, inCluster, sharedListener, func(job k8s.RunningCodeJob) kubernetes.Interface {
		if job.Cache == nil {
			return nil
		}
		return job.Cache.ClientInterface()
	})
}

// imageStringChanged reports whether the template's image string changed
// between every old side and the new side. A moved tag re-pulled during an
// unrelated sync keeps the same image string and must not be credited to that
// sync's field manager.
func imageStringChanged(job k8s.RunningCodeJob) bool {
	newImage := job.Images[job.NewDigest]
	if newImage == "" || len(job.OldDigests) == 0 {
		return false
	}
	for _, oldDigest := range job.OldDigests {
		if oldImage := job.Images[oldDigest]; oldImage == "" || oldImage == newImage {
			return false
		}
	}
	return true
}

// newRunningCodeResolverWithClient takes the client that reads the workload
// for who set the image, so tests can supply a fake one.
func newRunningCodeResolverWithClient(authEnabled, inCluster, sharedListener bool, clientFor func(k8s.RunningCodeJob) kubernetes.Interface) k8s.RunningCodeResolver {
	resolveSources := newRunningCodeSourceResolver(authEnabled, inCluster, sharedListener)
	return func(ctx context.Context, job k8s.RunningCodeJob) (k8s.RunningCodeSides, error) {
		var setBy chan *k8s.RunningCodeSetter
		if imageStringChanged(job) {
			setBy = make(chan *k8s.RunningCodeSetter, 1)
			go func() {
				setBy <- readImageSetter(ctx, clientFor(job), job.Root, job.Container, job.Images[job.NewDigest], job.ObservedAt)
			}()
		}
		sides, err := resolveSources(ctx, job)
		var setter *k8s.RunningCodeSetter
		if setBy != nil {
			setter = <-setBy
		}
		if err != nil || setter == nil {
			return sides, err
		}
		if sides == nil {
			sides = k8s.RunningCodeSides{}
		}
		side, ok := sides[job.NewDigest]
		if !ok {
			side = k8s.RunningCodeSide{Digest: job.NewDigest, Unknown: k8s.RunningCodeUnknownNotResolved}
		}
		side.SetBy = setter
		sides[job.NewDigest] = side
		return sides, nil
	}
}

func newRunningCodeSourceResolver(authEnabled, inCluster, sharedListener bool) k8s.RunningCodeResolver {
	strictPolicy := inCluster || authEnabled || sharedListener
	return func(ctx context.Context, job k8s.RunningCodeJob) (k8s.RunningCodeSides, error) {
		pods := collectJobSnapshots(job)
		if len(pods) == 0 {
			return k8s.RunningCodeSides{}, nil
		}

		platformFor := func(nodeName string) (v1.Platform, bool) {
			return cachedNodePlatform(job.Cache, nodeName)
		}

		reader := images.DefaultSourceReader(inCluster)
		read := func(pods []*corev1.Pod) []images.ImageSource {
			return reader.Read(ctx, images.SourceRequest{
				Pods:                pods,
				Platform:            platformFor,
				StrictAddressPolicy: strictPolicy,
				Access: func(reqCtx context.Context, pod *corev1.Pod) images.RegistryAccess {
					if reqCtx.Err() != nil {
						return images.RegistryAccess{}
					}
					return backgroundRegistryAccess(authEnabled, inCluster, sharedListener, job.Cache, pod)
				},
			})
		}
		// One read of every version first returns cached answers at once. A
		// version that read ran out of time for is then read on its own, the
		// new version first, so one slow or paced registry (ECR Public allows
		// about one anonymous manifest request a second) can't cost the others
		// their commit.
		rows := read(pods)
		got := make(map[string]images.ImageSource, len(rows))
		for _, row := range rows {
			if row.Digest != "" {
				got[row.Digest] = row
			}
		}
		for _, pod := range pods {
			if ctx.Err() != nil {
				break
			}
			digest := snapshotDigest(pod)
			if row, ok := got[digest]; ok && !retryAlone(row) {
				continue
			}
			for _, row := range read([]*corev1.Pod{pod}) {
				if row.Digest != "" {
					got[row.Digest] = row
				}
			}
		}
		rows = rows[:0]
		for _, row := range got {
			rows = append(rows, row)
		}

		sides := make(k8s.RunningCodeSides, len(rows))
		for _, row := range rows {
			if row.Digest == "" {
				continue
			}
			side := k8s.RunningCodeSide{
				Digest:            row.Digest,
				Image:             row.Image,
				Repository:        row.Source.Repository,
				Revision:          row.Source.Revision,
				RevisionCandidate: row.Source.RevisionCandidate,
				Provenance:        row.Provenance,
			}
			if row.Unknown != nil {
				side.Unknown = row.Unknown.Reason
			}
			sides[row.Digest] = side
		}
		return sides, nil
	}
}

// newRunningCodeCachedSource answers a ReplicaSet template's image from the
// source reader's cache, under the same credential policy as the resolver, and
// never contacts a registry.
func newRunningCodeCachedSource(authEnabled, inCluster, sharedListener bool) k8s.RunningCodeCachedSource {
	strictPolicy := inCluster || authEnabled || sharedListener
	return func(ctx context.Context, cache *k8s.ResourceCache, namespace string, spec *corev1.PodSpec, image string) (k8s.RunningCodeSide, bool) {
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: namespace}}
		if spec != nil {
			pod.Spec.ImagePullSecrets = spec.ImagePullSecrets
		}
		access := backgroundRegistryAccess(authEnabled, inCluster, sharedListener, cache, pod)
		row, ok := images.DefaultSourceReader(inCluster).CachedSource(ctx, image, access, strictPolicy)
		if !ok {
			return k8s.RunningCodeSide{}, false
		}
		side := k8s.RunningCodeSide{
			Digest:            row.Digest,
			Image:             image,
			Repository:        row.Source.Repository,
			Revision:          row.Source.Revision,
			RevisionCandidate: row.Source.RevisionCandidate,
			Provenance:        row.Provenance,
		}
		if row.Unknown != nil {
			side.Unknown = row.Unknown.Reason
		}
		return side, true
	}
}

func collectJobSnapshots(job k8s.RunningCodeJob) []*corev1.Pod {
	if len(job.Snapshots) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(job.OldDigests)+1)
	pods := make([]*corev1.Pod, 0, len(job.OldDigests)+1)
	add := func(digest string) {
		if digest == "" {
			return
		}
		if _, dup := seen[digest]; dup {
			return
		}
		seen[digest] = struct{}{}
		if pod := job.Snapshots[digest]; pod != nil {
			pods = append(pods, pod)
		}
	}
	add(job.NewDigest)
	for _, d := range job.OldDigests {
		add(d)
	}
	return pods
}

// retryAlone reports whether a version's read stopped short for lack of time,
// so reading it on its own may still find its commit.
func retryAlone(row images.ImageSource) bool {
	if row.Unknown != nil && row.Unknown.Reason == images.SourceUnknownBudgetExhausted {
		return true
	}
	return row.Source.Revision == nil && row.Provenance == images.ProvenanceUnreadable
}

// snapshotDigest returns the registry digest a trimmed job snapshot runs.
func snapshotDigest(pod *corev1.Pod) string {
	for _, cs := range pod.Status.ContainerStatuses {
		if repo, digest, ok := imagesource.ParseImageIDDigest(cs.ImageID); ok {
			// Same normalization as the reader's row digests.
			if ref, err := name.NewDigest(repo + "@" + digest); err == nil {
				return ref.Name()
			}
		}
	}
	return ""
}
