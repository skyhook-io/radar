package architecture

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	archmodel "github.com/skyhook-io/radar/pkg/architecture"
)

// ServiceAccountReadScope captures the caller's authorized core/v1 ServiceAccount
// list scope so AWS IRSA / GCP Workload Identity annotations never cross RBAC boundaries.
// The zero value grants no ServiceAccount access (annotations omitted and
// Coverage.ServiceAccountsComplete reported as false).
type ServiceAccountReadScope struct {
	ClusterWide bool
	Namespaces  []string
}

func (s ServiceAccountReadScope) cacheKey() string {
	if s.ClusterWide {
		return "all"
	}
	if len(s.Namespaces) == 0 {
		return "none"
	}
	sorted := append([]string(nil), s.Namespaces...)
	sort.Strings(sorted)
	return "ns:" + strings.Join(sorted, ",")
}

var archEndpointsMemo = newArchMemoCache[*archmodel.EndpointsResponse](archMemoTTL, archMaxMemoItems)

// ComputeEndpointsETag hashes an EndpointsResponse ignoring GeneratedAt so unchanged
// snapshots return 304 Not Modified on conditional requests.
func ComputeEndpointsETag(resp *archmodel.EndpointsResponse) string {
	if resp == nil {
		return ""
	}
	hashable := *resp
	hashable.GeneratedAt = time.Time{}
	h := sha256.New()
	if err := jsonv2.MarshalWrite(h, &hashable, json.DefaultOptionsV1()); err != nil {
		return ""
	}
	return fmt.Sprintf(`W/"arch-ep-%x"`, h.Sum(nil)[:12])
}

// BuildEndpointsEncoded builds, memoizes, and pre-encodes EndpointsResponse with a weak ETag.
func BuildEndpointsEncoded(
	ctx context.Context,
	conn *k8s.Connection,
	namespaces []string,
	includeTraffic bool,
	since time.Duration,
	canReadRBAC bool,
	saScope ServiceAccountReadScope,
) (*archmodel.EndpointsResponse, string, []byte, error) {
	if conn == nil {
		return nil, "", nil, fmt.Errorf("no cluster connection")
	}
	cache := conn.ResourceCache()
	if cache == nil {
		return nil, "", nil, fmt.Errorf("resource cache not ready")
	}
	if since <= 0 {
		since = 15 * time.Minute
	} else if since > archMaxSince {
		since = archMaxSince
	}

	effectiveNS, blockedReason := ResolveNamespaces(conn, namespaces)
	if blockedReason != "" {
		resp := archmodel.BuildEndpoints(archmodel.Snapshot{
			ServicesUnavailable:        true,
			WorkloadsUnavailable:       true,
			ServiceAccountsUnavailable: true,
			TrafficStatus:              "not_requested",
			PartialReasons:             []string{blockedReason},
		})
		return resp, ComputeEndpointsETag(resp), nil, nil
	}
	namespaces = effectiveNS

	sortedNS := append([]string(nil), namespaces...)
	sort.Strings(sortedNS)
	sinceKey := ""
	if includeTraffic {
		sinceKey = since.String()
	}
	memoKey := fmt.Sprintf("%s#%d|%p|%s|%t|%s|%t|sa:%s",
		conn.ID(), conn.ClientGeneration(), cache,
		strings.Join(sortedNS, ","), includeTraffic, sinceKey, canReadRBAC, saScope.cacheKey(),
	)
	return archEndpointsMemo.getOrBuild(
		ctx,
		memoKey,
		func(resp *archmodel.EndpointsResponse) bool {
			return resp != nil && resp.Coverage.TrafficStatus != "error"
		},
		func(buildCtx context.Context) (*archmodel.EndpointsResponse, string, []byte) {
			snap := collectArchitectureSnapshot(buildCtx, conn, cache, namespaces, includeTraffic, since, nil, canReadRBAC, true, saScope)
			builtResp := archmodel.BuildEndpoints(snap)
			if builtResp == nil {
				return nil, "", nil
			}
			builtETag := ComputeEndpointsETag(builtResp)
			var builtJSON []byte
			if raw, merr := jsonv2.Marshal(builtResp, json.DefaultOptionsV1()); merr == nil {
				builtJSON = raw
			}
			return builtResp, builtETag, builtJSON
		},
	)
}
