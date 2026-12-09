package helm

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"sync/atomic"

	"helm.sh/helm/v3/pkg/release"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/search"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// ErrDecodedReleaseTooLarge indicates a release payload exceeded its per-release
// or per-batch decoded byte bound.
var ErrDecodedReleaseTooLarge = errors.New("decoded Helm release exceeds byte budget")

type ManifestResourceRef struct {
	Group     string
	Kind      string
	Namespace string
	Name      string
}

type StoredReleaseManifest struct {
	StorageNamespace string
	ReleaseName      string
	Revision         int
	Found            bool
	Resources        []ManifestResourceRef
	DecodeTruncated  bool
}

// ReadStoredReleaseManifests reads Helm release Secrets in storageNamespace as
// user (honoring Secret policy and impersonation via storageClient), decoding
// only the latest revision for each requested releaseName within the per-release
// and per-batch decoded byte limits.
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
	for _, n := range releaseNames {
		if n != "" {
			wanted[n] = true
		}
	}
	selector := "owner=helm"
	if len(wanted) == 1 {
		for n := range wanted {
			selector = "owner=helm,name=" + n
		}
	}

	secretList, err := client.CoreV1().Secrets(storageNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: selector,
	})
	if err != nil {
		return nil, err
	}

	type latestSecret struct {
		secret  *corev1.Secret
		version int
	}
	latest := make(map[string]latestSecret, len(wanted))
	for i := range secretList.Items {
		sec := &secretList.Items[i]
		relName := sec.Labels["name"]
		if !wanted[relName] {
			continue
		}
		ver, _ := strconv.Atoi(sec.Labels["version"])
		cur, exists := latest[relName]
		if !exists || ver > cur.version || (ver == cur.version && sec.Name > cur.secret.Name) {
			latest[relName] = latestSecret{secret: sec, version: ver}
		}
	}

	out := make(map[string]StoredReleaseManifest, len(wanted))
	orderedNames := make([]string, 0, len(wanted))
	for n := range wanted {
		orderedNames = append(orderedNames, n)
	}
	slices.Sort(orderedNames)

	for _, relName := range orderedNames {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		entry := StoredReleaseManifest{
			StorageNamespace: storageNamespace,
			ReleaseName:      relName,
		}
		ls, ok := latest[relName]
		if !ok || ls.secret == nil {
			out[relName] = entry
			continue
		}
		encoded := ls.secret.Data["release"]
		if len(encoded) == 0 {
			out[relName] = entry
			continue
		}

		limit := maxSingleBytes
		if batchRemainingBytes != nil {
			rem := *batchRemainingBytes
			if rem <= 0 {
				entry.Found = true
				entry.Revision = ls.version
				entry.DecodeTruncated = true
				out[relName] = entry
				continue
			}
			if limit <= 0 || rem < limit {
				limit = rem
			}
		}

		rel, decodedBytes, decErr := decodeHelmReleaseDataBounded(string(encoded), limit)
		if batchRemainingBytes != nil {
			*batchRemainingBytes -= decodedBytes
			if *batchRemainingBytes < 0 {
				*batchRemainingBytes = 0
			}
		}
		if decErr != nil {
			if errors.Is(decErr, ErrDecodedReleaseTooLarge) {
				entry.Found = true
				entry.Revision = ls.version
				entry.DecodeTruncated = true
				out[relName] = entry
				continue
			}
			return out, fmt.Errorf("failed to decode Helm release %s/%s: %w", storageNamespace, relName, decErr)
		}

		entry.Found = true
		entry.Revision = rel.Version
		rendered, _ := parseManifestResourceObjects(c.conn, rel.Manifest, rel.Namespace)
		seen := make(map[ManifestResourceRef]bool, len(rendered))
		refs := make([]ManifestResourceRef, 0, len(rendered))
		for _, r := range rendered {
			ref := ManifestResourceRef{
				Group:     resourceid.GroupFromAPIVersion(r.Ref.APIVersion),
				Kind:      r.Ref.Kind,
				Namespace: r.Ref.Namespace,
				Name:      r.Ref.Name,
			}
			if ref.Kind == "" || ref.Name == "" || seen[ref] {
				continue
			}
			seen[ref] = true
			refs = append(refs, ref)
		}
		entry.Resources = refs
		out[relName] = entry
	}
	return out, nil
}

func decodeHelmReleaseDataBounded(data string, maxBytes int64) (*release.Release, int64, error) {
	b, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return nil, 0, err
	}
	if len(b) > 3 && bytes.Equal(b[0:3], []byte{0x1f, 0x8b, 0x08}) {
		r, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, 0, err
		}
		defer r.Close()
		if maxBytes > 0 {
			limited, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
			if err != nil {
				return nil, int64(len(limited)), err
			}
			if int64(len(limited)) > maxBytes {
				return nil, maxBytes, ErrDecodedReleaseTooLarge
			}
			b = limited
		} else {
			b, err = io.ReadAll(r)
			if err != nil {
				return nil, 0, err
			}
		}
	} else if maxBytes > 0 && int64(len(b)) > maxBytes {
		return nil, maxBytes, ErrDecodedReleaseTooLarge
	}

	var rel release.Release
	if err := json.Unmarshal(b, &rel); err != nil {
		return nil, int64(len(b)), err
	}
	return &rel, int64(len(b)), nil
}

// ObservedBatchScan holds a single caller-authorized stamped-inventory scan
// amortized across all Helm fallback releases in a batch request.
type ObservedBatchScan struct {
	scan               *stampScan
	grouped            map[releaseKey][]stampedObject
	scanBudgetExceeded bool
}

// ScanObservedBatch runs Radar's caller-scoped stamped-inventory scan once
// with a hard visited-object bound.
func ScanObservedBatch(ctx context.Context, scope *ObjectScope, maxVisited int) (*ObservedBatchScan, error) {
	if scope == nil || scope.Provider == nil {
		return nil, ErrObjectsUnavailable
	}
	ctx = k8s.CaptureConnection(ctx)
	warmHelmControllerKinds(ctx, scope.Provider)

	scanCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	scan := &stampScan{conn: k8s.ConnectionFrom(ctx), seen: map[string]bool{}}
	var visited atomic.Int64
	var exceeded atomic.Bool

	coverage, err := search.Scan(scanCtx, scope.Provider, scope.Access, skipScanKind, func(o search.ScannedObject) {
		if maxVisited > 0 && int(visited.Add(1)) > maxVisited {
			exceeded.Store(true)
			cancel()
			return
		}
		scan.add(o)
	})
	if errors.Is(err, search.ErrConnectionChanged) {
		return nil, ErrConnectionChanged
	}
	if err != nil && !exceeded.Load() {
		return nil, err
	}
	scan.coverage = coverage
	scan.finishK3s()
	return &ObservedBatchScan{
		scan:               scan,
		grouped:            groupStamped(scan.stamped),
		scanBudgetExceeded: exceeded.Load(),
	}, nil
}

func (b *ObservedBatchScan) ScanBudgetExceeded() bool {
	return b != nil && b.scanBudgetExceeded
}

func (b *ObservedBatchScan) Coverage() resourceapi.SearchCoverage {
	if b == nil || b.scan == nil {
		return resourceapi.SearchCoverage{}
	}
	return b.scan.coverage
}

// ResolveReleaseInStorage resolves a release named by its storageNamespace
// against the amortized stamped-inventory scan, preserving refusal of
// ambiguous Flux HelmRelease mappings (ErrAmbiguousStorage / ErrStoredElsewhere).
func (b *ObservedBatchScan) ResolveReleaseInStorage(storageNamespace, releaseName string) (resources []ManifestResourceRef, ambiguous bool) {
	if b == nil || b.scan == nil {
		return nil, false
	}
	key, _, err := resolveStoredRelease(b.scan.flux, storageNamespace, releaseName)
	if err != nil {
		if errors.Is(err, ErrAmbiguousStorage) || errors.Is(err, ErrStoredElsewhere) {
			return nil, true
		}
		return nil, false
	}
	objects := b.grouped[key]
	if len(objects) == 0 {
		return nil, false
	}
	out := make([]ManifestResourceRef, 0, len(objects))
	for _, o := range objects {
		out = append(out, ManifestResourceRef{
			Group:     o.group,
			Kind:      o.kind,
			Namespace: o.namespace,
			Name:      o.name,
		})
	}
	return out, false
}
