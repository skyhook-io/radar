package server

import (
	"context"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/skyhook-io/radar/internal/images"
	"github.com/skyhook-io/radar/internal/k8s"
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
	strictPolicy := inCluster || authEnabled || sharedListener
	return func(ctx context.Context, job k8s.RunningCodeJob) (k8s.RunningCodeSides, error) {
		pods := collectJobSnapshots(job)
		if len(pods) == 0 {
			return k8s.RunningCodeSides{}, nil
		}

		platformFor := func(nodeName string) (v1.Platform, bool) {
			if nodeName == "" || job.Cache == nil {
				return v1.Platform{}, false
			}
			obj, found, ok := job.Cache.ReadableObject("nodes", "", nodeName)
			if !ok || !found {
				return v1.Platform{}, false
			}
			node, isNode := obj.(*corev1.Node)
			if !isNode || node == nil {
				return v1.Platform{}, false
			}
			info := node.Status.NodeInfo
			if info.OperatingSystem == "" || info.Architecture == "" {
				return v1.Platform{}, false
			}
			return v1.Platform{OS: info.OperatingSystem, Architecture: info.Architecture}, true
		}

		rows := images.DefaultSourceReader(inCluster).Read(ctx, images.SourceRequest{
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
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		sides := make(k8s.RunningCodeSides, len(rows))
		for _, row := range rows {
			if row.Digest == "" {
				continue
			}
			side := k8s.RunningCodeSide{
				Digest:            row.Digest,
				Image:             row.Image,
				Platform:          row.Platform,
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
	for _, d := range job.OldDigests {
		add(d)
	}
	add(job.NewDigest)
	return pods
}
