package architecture

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	archmodel "github.com/skyhook-io/radar/pkg/architecture"
	"github.com/skyhook-io/radar/pkg/rbac"
)

// ServiceAccountReadScope captures the caller's authorized core/v1 ServiceAccount
// list scope so AWS IRSA / GCP Workload Identity annotations never cross RBAC boundaries.
type ServiceAccountReadScope struct {
	ClusterWide bool
	Namespaces  []string
}

func (s ServiceAccountReadScope) cacheKey() string {
	if s.ClusterWide {
		return "*"
	}
	if len(s.Namespaces) == 0 {
		return "none"
	}
	sorted := append([]string(nil), s.Namespaces...)
	sort.Strings(sorted)
	return strings.Join(sorted, ",")
}

type endpointsMemoEntry struct {
	resp      *archmodel.EndpointsResponse
	etag      string
	jsonBytes []byte
	expiresAt time.Time
}

type endpointsInflightCall struct {
	done      chan struct{}
	resp      *archmodel.EndpointsResponse
	etag      string
	jsonBytes []byte
	err       error
}

var (
	endpointsMemoMu   sync.Mutex
	endpointsMemoData = map[string]endpointsMemoEntry{}
	endpointsInflight = map[string]*endpointsInflightCall{}
)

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

// BuildEndpoints builds the compact structured EndpointsResponse for a connection and namespace scope.
func BuildEndpoints(
	ctx context.Context,
	conn *k8s.Connection,
	namespaces []string,
	includeTraffic bool,
	since time.Duration,
	rbacIdx *rbac.Index,
	canReadRBAC bool,
	saScope ServiceAccountReadScope,
) (*archmodel.EndpointsResponse, error) {
	resp, _, _, err := BuildEndpointsEncoded(ctx, conn, namespaces, includeTraffic, since, rbacIdx, canReadRBAC, saScope)
	return resp, err
}

// BuildEndpointsEncoded builds, memoizes, and pre-encodes EndpointsResponse with a weak ETag.
func BuildEndpointsEncoded(
	ctx context.Context,
	conn *k8s.Connection,
	namespaces []string,
	includeTraffic bool,
	since time.Duration,
	rbacIdx *rbac.Index,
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
	memoKey := fmt.Sprintf("%s#%d|%p|%s|%t|%s|%t|sa:%s",
		conn.ID(), conn.ClientGeneration(), cache,
		strings.Join(sortedNS, ","), includeTraffic, since.String(), canReadRBAC, saScope.cacheKey(),
	)

	now := time.Now()
	endpointsMemoMu.Lock()
	if ent, ok := endpointsMemoData[memoKey]; ok && now.Before(ent.expiresAt) {
		endpointsMemoMu.Unlock()
		return ent.resp, ent.etag, ent.jsonBytes, nil
	}
	if inflight, waiting := endpointsInflight[memoKey]; waiting {
		endpointsMemoMu.Unlock()
		select {
		case <-inflight.done:
			return inflight.resp, inflight.etag, inflight.jsonBytes, inflight.err
		case <-ctx.Done():
			return nil, "", nil, ctx.Err()
		}
	}
	call := &endpointsInflightCall{done: make(chan struct{})}
	endpointsInflight[memoKey] = call
	endpointsMemoMu.Unlock()

	buildCtx, buildCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer buildCancel()

	var (
		builtResp *archmodel.EndpointsResponse
		builtETag string
		builtJSON []byte
		builtErr  error
	)
	defer func() {
		call.resp = builtResp
		call.etag = builtETag
		call.jsonBytes = builtJSON
		call.err = builtErr
		endpointsMemoMu.Lock()
		delete(endpointsInflight, memoKey)
		if builtErr == nil && builtResp != nil && builtResp.Coverage.TrafficStatus != "error" {
			if len(endpointsMemoData) >= archMaxMemoItems {
				t := time.Now()
				for k, v := range endpointsMemoData {
					if t.After(v.expiresAt) {
						delete(endpointsMemoData, k)
					}
				}
				if len(endpointsMemoData) >= archMaxMemoItems {
					var oldestKey string
					var oldestExp time.Time
					for k, v := range endpointsMemoData {
						if oldestKey == "" || v.expiresAt.Before(oldestExp) {
							oldestKey = k
							oldestExp = v.expiresAt
						}
					}
					if oldestKey != "" {
						delete(endpointsMemoData, oldestKey)
					}
				}
			}
			endpointsMemoData[memoKey] = endpointsMemoEntry{
				resp:      builtResp,
				etag:      builtETag,
				jsonBytes: builtJSON,
				expiresAt: time.Now().Add(archMemoTTL),
			}
		}
		endpointsMemoMu.Unlock()
		close(call.done)
	}()

	snap := collectArchitectureSnapshot(buildCtx, conn, cache, namespaces, includeTraffic, since, rbacIdx, canReadRBAC, true, saScope)
	builtResp = archmodel.BuildEndpoints(snap)
	if builtResp != nil {
		builtETag = ComputeEndpointsETag(builtResp)
		if raw, merr := jsonv2.Marshal(builtResp, json.DefaultOptionsV1()); merr == nil {
			builtJSON = raw
		}
	}
	return builtResp, builtETag, builtJSON, nil
}
