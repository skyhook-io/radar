package helm

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"helm.sh/helm/v3/pkg/release"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

const (
	helmReleaseSecretType      = corev1.SecretType("helm.sh/release.v1")
	maxStoredReleaseListPage   = int64(100)
	maxStoredReleaseNameChunk  = 25
	maxStoredSecretsPerNS      = 500
	maxStoredTransportBytesCap = int64(32 << 20)
)

type StoredReleaseStatus string

const (
	StoredReleaseComplete    StoredReleaseStatus = "complete"
	StoredReleaseAbsent      StoredReleaseStatus = "absent"
	StoredReleaseNotDeployed StoredReleaseStatus = "not_deployed"
	StoredReleaseInvalid     StoredReleaseStatus = "invalid"
	StoredReleaseTruncated   StoredReleaseStatus = "truncated"
)

type StoredReleaseManifest struct {
	Revision    int
	Status      StoredReleaseStatus
	ParseErrors int
	Resources   []resourceid.Ref
}

// ReadStoredReleaseManifests reads Helm release Secrets in storageNamespace as
// user (honoring Secret policy and impersonation via storageClient), filtering
// storage queries to releaseNames with bounded pagination/transport budgets and
// validating each release Secret's type, name, revision, and manifest independently.
func (c *Client) ReadStoredReleaseManifests(
	ctx context.Context,
	storageNamespace string,
	releaseNames []string,
	user *pkgauth.User,
	maxSingleBytes int64,
	batchRemainingBytes *int64,
) (map[string]StoredReleaseManifest, error) {
	if c == nil {
		return nil, errors.New("helm client not initialized")
	}
	c, ctx = c.capture(ctx)
	if storageNamespace == "" || len(releaseNames) == 0 {
		return map[string]StoredReleaseManifest{}, nil
	}
	client, err := c.storageClient(user)
	if err != nil {
		return nil, err
	}

	wanted := make(map[string]bool, len(releaseNames))
	orderedNames := make([]string, 0, len(releaseNames))
	for _, n := range releaseNames {
		if n != "" && !wanted[n] {
			wanted[n] = true
			orderedNames = append(orderedNames, n)
		}
	}
	if len(orderedNames) == 0 {
		return map[string]StoredReleaseManifest{}, nil
	}
	slices.Sort(orderedNames)

	type releaseSecretCandidate struct {
		secret  *corev1.Secret
		version int
	}
	candidates := make(map[string][]releaseSecretCandidate, len(orderedNames))
	sawInvalidRecord := make(map[string]bool, len(orderedNames))

	transportLimit := maxStoredTransportBytesCap
	if batchRemainingBytes != nil && *batchRemainingBytes > 0 {
		transportLimit = min(max(max(*batchRemainingBytes*4, maxSingleBytes*4), 64<<10), maxStoredTransportBytesCap)
	}
	var transportBytes int64
	var scannedSecrets int
	listTruncated := false

	for start := 0; start < len(orderedNames) && !listTruncated; start += maxStoredReleaseNameChunk {
		if batchRemainingBytes != nil && *batchRemainingBytes <= 0 {
			listTruncated = true
			break
		}
		chunk := orderedNames[start:min(start+maxStoredReleaseNameChunk, len(orderedNames))]
		selector := "owner=helm,name=" + chunk[0]
		if len(chunk) > 1 {
			selector = "owner=helm,name in (" + strings.Join(chunk, ",") + ")"
		}
		continueToken := ""
		for {
			if err := ctx.Err(); err != nil {
				listTruncated = true
				break
			}
			secretList, listErr := client.CoreV1().Secrets(storageNamespace).List(ctx, metav1.ListOptions{
				LabelSelector: selector,
				Limit:         maxStoredReleaseListPage,
				Continue:      continueToken,
			})
			if listErr != nil {
				return nil, listErr
			}
			for i := range secretList.Items {
				sec := &secretList.Items[i]
				scannedSecrets++
				transportBytes += int64(len(sec.Data["release"]))
				relName := sec.Labels["name"]
				if wanted[relName] {
					ver, verErr := strconv.Atoi(sec.Labels["version"])
					if sec.Type != helmReleaseSecretType || verErr != nil || ver <= 0 || len(sec.Data["release"]) == 0 {
						sawInvalidRecord[relName] = true
					} else {
						candidates[relName] = append(candidates[relName], releaseSecretCandidate{secret: sec, version: ver})
					}
				}
				if scannedSecrets >= maxStoredSecretsPerNS || transportBytes > transportLimit {
					listTruncated = true
					break
				}
			}
			if listTruncated || secretList.Continue == "" {
				break
			}
			continueToken = secretList.Continue
		}
	}

	out := make(map[string]StoredReleaseManifest, len(orderedNames))
	for _, relName := range orderedNames {
		if err := ctx.Err(); err != nil || listTruncated {
			// Incomplete history scan cannot prove the highest seen revision is the active deployed one.
			out[relName] = StoredReleaseManifest{Status: StoredReleaseTruncated}
			continue
		}
		cands := candidates[relName]
		if len(cands) == 0 {
			if sawInvalidRecord[relName] {
				out[relName] = StoredReleaseManifest{Status: StoredReleaseInvalid}
			} else {
				out[relName] = StoredReleaseManifest{Status: StoredReleaseAbsent}
			}
			continue
		}
		slices.SortFunc(cands, func(a, b releaseSecretCandidate) int {
			return cmp.Or(cmp.Compare(b.version, a.version), cmp.Compare(b.secret.Name, a.secret.Name))
		})

		resolved := false
		for _, cand := range cands {
			if st := cand.secret.Labels["status"]; st != "" && st != string(release.StatusDeployed) {
				continue
			}
			limit := maxSingleBytes
			if batchRemainingBytes != nil {
				rem := *batchRemainingBytes
				if rem <= 0 {
					out[relName] = StoredReleaseManifest{Revision: cand.version, Status: StoredReleaseTruncated}
					resolved = true
					break
				}
				if limit <= 0 || rem < limit {
					limit = rem
				}
			}
			rel, decodedBytes, decErr := decodeHelmReleaseDataBounded(string(cand.secret.Data["release"]), limit)
			if batchRemainingBytes != nil {
				*batchRemainingBytes = max(*batchRemainingBytes-decodedBytes, 0)
			}
			if decErr != nil {
				if errors.Is(decErr, ErrDecodedReleaseTooLarge) {
					out[relName] = StoredReleaseManifest{Revision: cand.version, Status: StoredReleaseTruncated}
				} else {
					out[relName] = StoredReleaseManifest{Revision: cand.version, Status: StoredReleaseInvalid}
				}
				resolved = true
				break
			}
			if rel == nil || rel.Name != relName || rel.Version != cand.version || rel.Version <= 0 {
				out[relName] = StoredReleaseManifest{Revision: cand.version, Status: StoredReleaseInvalid}
				resolved = true
				break
			}
			if rel.Info == nil || rel.Info.Status != release.StatusDeployed {
				continue
			}

			rendered, parseErrors := parseManifestResourceObjects(c.conn, rel.Manifest, rel.Namespace)
			seen := make(map[resourceid.Ref]bool, len(rendered))
			refs := make([]resourceid.Ref, 0, len(rendered))
			for _, r := range rendered {
				ref := resourceid.NewRef(resourceid.GroupFromAPIVersion(r.Ref.APIVersion), r.Ref.Kind, r.Ref.Namespace, r.Ref.Name)
				if ref.Kind == "" || ref.Name == "" || seen[ref] {
					continue
				}
				seen[ref] = true
				refs = append(refs, ref)
			}
			out[relName] = StoredReleaseManifest{
				Revision:    rel.Version,
				Status:      StoredReleaseComplete,
				ParseErrors: parseErrors,
				Resources:   refs,
			}
			resolved = true
			break
		}
		if !resolved {
			if sawInvalidRecord[relName] {
				out[relName] = StoredReleaseManifest{Revision: cands[0].version, Status: StoredReleaseInvalid}
			} else {
				out[relName] = StoredReleaseManifest{Revision: cands[0].version, Status: StoredReleaseNotDeployed}
			}
		}
	}
	return out, nil
}
