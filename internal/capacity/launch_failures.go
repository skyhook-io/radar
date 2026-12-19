package capacity

import (
	"fmt"
	"sort"
	"strings"
	"time"

	aicontext "github.com/skyhook-io/radar/pkg/ai/context"

	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/karpenter"
)

const (
	// DefaultLaunchFailureWindow bounds how far back recent Karpenter launch
	// failures are correlated onto live pending pods and Capacity Overview signals.
	DefaultLaunchFailureWindow = 30 * time.Minute

	// repeatedLaunchFailureThreshold is the minimum number of actual NodeClaim
	// launch failures within the window before Capacity Overview escalates to a
	// warning signal or resource-shortage diagnosis overrides insufficient-resource
	// advice.
	repeatedLaunchFailureThreshold = 2

	maxLaunchFailureMessageLen = 220
)

type PoolIdentity struct {
	UID       string
	CreatedAt time.Time
}

type PoolFailureEvent struct {
	At      time.Time
	Kind    string
	Name    string
	Pool    string
	Reason  string
	Message string
	Source  capacityapi.EvidenceSource
}

type PoolLaunchFailureSummary struct {
	PoolName          string
	TotalFailures     int
	LaunchFailures    int
	BlockedProvisions int
	HasEventEvidence  bool
	Reasons           []capacityapi.ActionReasonCount
	LatestAt          time.Time
	LatestReason      string
	LatestMessage     string
	RecentEvents      []PoolFailureEvent
}

// Repeated reports whether the pool has repeated actual NodeClaim launch
// failures within the activity window (single transient misses or pure
// NoCompatibleInstanceTypes blocks do not escalate).
func (s PoolLaunchFailureSummary) Repeated() bool {
	return s.LaunchFailures >= repeatedLaunchFailureThreshold
}

// FormatReasons formats the top failure reasons as "Reason ×N" joined with " · ".
func (s PoolLaunchFailureSummary) FormatReasons(maxReasons int) string {
	if len(s.Reasons) == 0 {
		return ""
	}
	limit := len(s.Reasons)
	if maxReasons > 0 && limit > maxReasons {
		limit = maxReasons
	}
	parts := make([]string, 0, limit)
	for _, r := range s.Reasons[:limit] {
		if r.Count > 1 {
			parts = append(parts, fmt.Sprintf("%s ×%d", r.Reason, r.Count))
		} else {
			parts = append(parts, r.Reason)
		}
	}
	return strings.Join(parts, " · ")
}

// SummarizePoolLaunchFailuresForPools groups recent failed launch and blocked
// provisioning episodes by NodePool name within the trailing window. When
// currentPools is non-nil it scopes history to the current incarnation of each
// live pool: episodes bearing a different pool UID are excluded, and name-only
// episodes (without a pool UID) are excluded when they predate the current
// pool's creation timestamp or when a predecessor pool with the same name was
// observed in the window.
func SummarizePoolLaunchFailuresForPools(
	records []ActivityRecord,
	now time.Time,
	window time.Duration,
	currentPools map[string]PoolIdentity,
) map[string]PoolLaunchFailureSummary {
	if len(records) == 0 {
		return nil
	}
	var cutoff time.Time
	if window > 0 && !now.IsZero() {
		cutoff = now.Add(-window)
	}

	recreatedPools := map[string]bool{}
	if len(currentPools) > 0 {
		for _, record := range records {
			ep := record.Episode
			if ep.Pool == nil || ep.Pool.Ref.Name == "" || ep.Pool.UID == "" {
				continue
			}
			if cur, ok := currentPools[ep.Pool.Ref.Name]; ok && cur.UID != "" && ep.Pool.UID != cur.UID {
				recreatedPools[ep.Pool.Ref.Name] = true
			}
		}
	}

	type reasonBucket struct {
		canonical string
		count     int
	}
	type latestRecord struct {
		set     bool
		at      time.Time
		reason  string
		message string
	}
	type poolAcc struct {
		summary       PoolLaunchFailureSummary
		reasons       map[string]*reasonBucket
		latestLaunch  latestRecord
		latestBlocked latestRecord
	}
	byPool := map[string]*poolAcc{}

	for _, record := range records {
		ep := record.Episode
		var poolName, poolUID string
		if ep.Pool != nil && ep.Pool.Ref.Name != "" {
			poolName = ep.Pool.Ref.Name
			poolUID = ep.Pool.UID
		} else if ep.Claim != nil && ep.Claim.Ref.Name != "" && len(currentPools) > 0 {
			// When a failed NodeClaim was deleted before Radar started, only its
			// Kubernetes Event remains (ep.Pool == nil). Infer the live NodePool
			// from the "<pool>-<5-char-alnum>" GenerateName pattern and keep
			// poolUID empty so name-only recreation/CreatedAt guards still apply.
			poolName = inferPoolFromClaimName(ep.Claim.Ref.Name, currentPools)
		}
		if poolName == "" {
			continue
		}
		isLaunchFailure, isBlocked := classifyFailureEpisode(ep)
		if !isLaunchFailure && !isBlocked {
			continue
		}
		at := episodeObservedAt(ep)
		if !cutoff.IsZero() && (at.IsZero() || at.Before(cutoff)) {
			continue
		}
		if len(currentPools) > 0 {
			cur, exists := currentPools[poolName]
			if !exists {
				continue
			}
			if poolUID != "" {
				if cur.UID != "" && poolUID != cur.UID {
					continue
				}
			} else {
				// Name-only history cannot be attributed safely if the pool
				// was recreated under the same name or if the event predates
				// the current pool's creation.
				if recreatedPools[poolName] {
					continue
				}
				if !cur.CreatedAt.IsZero() && at.Before(cur.CreatedAt) {
					continue
				}
			}
		}

		reason, message, evKind, evName, evSource := extractFailureDetail(ep)
		truncatedMsg := truncateFailureMessage(message)
		acc := byPool[poolName]
		if acc == nil {
			acc = &poolAcc{
				summary: PoolLaunchFailureSummary{PoolName: poolName},
				reasons: map[string]*reasonBucket{},
			}
			byPool[poolName] = acc
		}
		acc.summary.TotalFailures++
		for _, ev := range ep.Evidence {
			if ev.Source == capacityapi.EvidenceKubernetesEvent {
				acc.summary.HasEventEvidence = true
				break
			}
		}
		if isLaunchFailure {
			acc.summary.LaunchFailures++
			if !acc.latestLaunch.set || !at.Before(acc.latestLaunch.at) {
				acc.latestLaunch = latestRecord{set: true, at: at, reason: reason, message: truncatedMsg}
			}
		}
		if isBlocked {
			acc.summary.BlockedProvisions++
			if !acc.latestBlocked.set || !at.Before(acc.latestBlocked.at) {
				acc.latestBlocked = latestRecord{set: true, at: at, reason: reason, message: truncatedMsg}
			}
		}
		key := strings.ToLower(reason)
		bucket := acc.reasons[key]
		if bucket == nil {
			bucket = &reasonBucket{canonical: reason}
			acc.reasons[key] = bucket
		}
		bucket.count++

		acc.summary.RecentEvents = append(acc.summary.RecentEvents, PoolFailureEvent{
			At:      at,
			Kind:    evKind,
			Name:    evName,
			Pool:    poolName,
			Reason:  reason,
			Message: truncatedMsg,
			Source:  evSource,
		})
	}

	if len(byPool) == 0 {
		return nil
	}
	out := make(map[string]PoolLaunchFailureSummary, len(byPool))
	for poolName, acc := range byPool {
		// Always select LatestAt, LatestReason, and LatestMessage from ONE
		// coherent record (preferring the latest concrete launch failure when
		// present, otherwise the latest blocked provision).
		chosen := acc.latestBlocked
		if acc.latestLaunch.set {
			chosen = acc.latestLaunch
		}
		acc.summary.LatestAt = chosen.at
		acc.summary.LatestReason = chosen.reason
		acc.summary.LatestMessage = chosen.message
		reasons := make([]capacityapi.ActionReasonCount, 0, len(acc.reasons))
		for _, b := range acc.reasons {
			reasons = append(reasons, capacityapi.ActionReasonCount{Reason: b.canonical, Count: b.count})
		}
		SortActionReasons(reasons)
		acc.summary.Reasons = reasons
		sort.SliceStable(acc.summary.RecentEvents, func(i, j int) bool {
			if !acc.summary.RecentEvents[i].At.Equal(acc.summary.RecentEvents[j].At) {
				return acc.summary.RecentEvents[i].At.After(acc.summary.RecentEvents[j].At)
			}
			return acc.summary.RecentEvents[i].Name < acc.summary.RecentEvents[j].Name
		})
		out[poolName] = acc.summary
	}
	return out
}

// SortActionReasons orders launch-failure reason counts deterministically:
// concrete cloud/launch failure reasons ahead of NoCompatibleInstanceTypes
// blocks, then count descending, then reason name ascending.
func SortActionReasons(reasons []capacityapi.ActionReasonCount) {
	sort.Slice(reasons, func(i, j int) bool {
		iBlocked := strings.EqualFold(reasons[i].Reason, "NoCompatibleInstanceTypes")
		jBlocked := strings.EqualFold(reasons[j].Reason, "NoCompatibleInstanceTypes")
		if iBlocked != jBlocked {
			return !iBlocked
		}
		if reasons[i].Count != reasons[j].Count {
			return reasons[i].Count > reasons[j].Count
		}
		return reasons[i].Reason < reasons[j].Reason
	})
}

// inferPoolFromClaimName matches claimName against the longest live pool in
// currentPools whose "<pool>-<5-char-alnum>" Kubernetes GenerateName pattern
// matches.
func inferPoolFromClaimName(claimName string, currentPools map[string]PoolIdentity) string {
	best := ""
	for poolName := range currentPools {
		if len(poolName) <= len(best) || len(claimName) != len(poolName)+1+5 {
			continue
		}
		if strings.HasPrefix(claimName, poolName) && claimName[len(poolName)] == '-' && isK8sGenerateNameSuffix(claimName[len(poolName)+1:]) {
			best = poolName
		}
	}
	return best
}

func isK8sGenerateNameSuffix(s string) bool {
	if len(s) != 5 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

func classifyFailureEpisode(ep capacityapi.ActivityEpisode) (launchFailure, blocked bool) {
	switch ep.Type {
	case capacityapi.ActivityLaunchFailure:
		return ep.State == capacityapi.ActivityFailed, false
	case capacityapi.ActivityProvision:
		if ep.State == capacityapi.ActivityBlocked && ep.PrimaryReasonCode == "no_compatible_instance_types" {
			return false, true
		}
	}
	return false, false
}

func episodeObservedAt(ep capacityapi.ActivityEpisode) time.Time {
	if ep.EndedAt != nil && !ep.EndedAt.IsZero() {
		return *ep.EndedAt
	}
	if len(ep.Evidence) > 0 {
		last := ep.Evidence[len(ep.Evidence)-1].At
		if !last.IsZero() {
			return last
		}
	}
	return ep.StartedAt
}

func extractFailureDetail(ep capacityapi.ActivityEpisode) (reason, message, kind, name string, source capacityapi.EvidenceSource) {
	// Walk evidence newest-first so the failure signal (not the initial Created
	// event) supplies the reason and message.
	var fallbackReason, fallbackMsg string
	for i := len(ep.Evidence) - 1; i >= 0; i-- {
		ev := ep.Evidence[i]
		if ev.ReasonCode == "nodeclaim_created" || ev.ReasonCode == "nodeclaim_deleted" {
			continue
		}
		if source == "" {
			source = ev.Source
		}
		if kind == "" && len(ev.Refs) > 0 {
			kind = ev.Refs[0].Ref.Kind
			name = ev.Refs[0].Ref.Name
		}
		if tok := matchKnownFailureToken(ev.RawReason, ev.RawMessage); tok != "" {
			return tok, strings.TrimSpace(ev.RawMessage), kindOrSubject(kind, ep), nameOrSubject(name, ep), ev.Source
		}
		if fallbackReason == "" && ev.RawReason != "" {
			fallbackReason = ev.RawReason
		}
		if fallbackMsg == "" && strings.TrimSpace(ev.RawMessage) != "" {
			fallbackMsg = strings.TrimSpace(ev.RawMessage)
		}
	}
	if fallbackReason != "" {
		return fallbackReason, fallbackMsg, kindOrSubject(kind, ep), nameOrSubject(name, ep), source
	}
	if ep.PrimaryReasonCode != "" {
		return humanizeReasonCode(ep.PrimaryReasonCode), fallbackMsg, kindOrSubject(kind, ep), nameOrSubject(name, ep), source
	}
	return "LaunchFailed", fallbackMsg, kindOrSubject(kind, ep), nameOrSubject(name, ep), source
}

func kindOrSubject(kind string, ep capacityapi.ActivityEpisode) string {
	if kind != "" {
		return kind
	}
	if ep.Claim != nil && ep.Claim.Ref.Kind != "" {
		return ep.Claim.Ref.Kind
	}
	if ep.Pool != nil && ep.Pool.Ref.Kind != "" {
		return ep.Pool.Ref.Kind
	}
	return "NodePool"
}

func nameOrSubject(name string, ep capacityapi.ActivityEpisode) string {
	if name != "" {
		return name
	}
	if ep.Claim != nil && ep.Claim.Ref.Name != "" {
		return ep.Claim.Ref.Name
	}
	if ep.Pool != nil && ep.Pool.Ref.Name != "" {
		return ep.Pool.Ref.Name
	}
	return ""
}

// matchKnownFailureToken checks rawReason and rawMessage together in priority
// order so a specific cloud error inside the message (e.g. VcpuLimitExceeded
// or UnfulfillableCapacity) wins over a generic Karpenter wrapper reason
// (InsufficientCapacityError / LaunchFailed).
func matchKnownFailureToken(rawReason, rawMessage string) string {
	if entry, ok := karpenter.MatchLaunchFailureReason(rawReason, rawMessage); ok {
		return entry.Canonical
	}
	combined := strings.ToLower(rawReason + " " + rawMessage)
	switch {
	case strings.Contains(combined, "nocompatibleinstancetypes"):
		return "NoCompatibleInstanceTypes"
	case strings.Contains(combined, "insufficientcapacityerror"):
		return "InsufficientCapacityError"
	}
	return ""
}

func humanizeReasonCode(code string) string {
	switch code {
	case "insufficient_capacity":
		return "InsufficientCapacityError"
	case "vcpu_limit_exceeded":
		return "VcpuLimitExceeded"
	case "unfulfillable_capacity":
		return "UnfulfillableCapacity"
	case "no_compatible_instance_types":
		return "NoCompatibleInstanceTypes"
	case "nodeclass_not_ready":
		return "NodeClassNotReady"
	case "quota_exceeded":
		return "QuotaExceeded"
	case "launch_failed":
		return "LaunchFailed"
	default:
		return code
	}
}

func truncateFailureMessage(msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return ""
	}
	msg = strings.Join(strings.Fields(msg), " ")
	msg = aicontext.BeforeCut(msg, maxLaunchFailureMessageLen)
	runes := []rune(msg)
	if len(runes) <= maxLaunchFailureMessageLen {
		return msg
	}
	return strings.TrimSpace(string(runes[:maxLaunchFailureMessageLen-1])) + "…"
}
