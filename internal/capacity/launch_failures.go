package capacity

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/skyhook-io/radar/pkg/capacityapi"
)

const (
	// DefaultLaunchFailureWindow bounds how far back recent Karpenter launch
	// failures are correlated onto live pending pods and Capacity Overview signals.
	DefaultLaunchFailureWindow = 30 * time.Minute

	// RepeatedLaunchFailureThreshold is the minimum number of failed/blocked
	// provisioning episodes (with at least one actual launch failure) within the
	// window before Capacity Overview escalates to a warning signal.
	RepeatedLaunchFailureThreshold = 2

	maxLaunchFailureMessageLen = 220
)

type PoolFailureReasonCount struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

type PoolFailureEvent struct {
	At      time.Time                  `json:"at"`
	Kind    string                     `json:"kind"`
	Name    string                     `json:"name"`
	Pool    string                     `json:"pool"`
	Reason  string                     `json:"reason"`
	Message string                     `json:"message,omitempty"`
	Source  capacityapi.EvidenceSource `json:"source,omitempty"`
}

type PoolLaunchFailureSummary struct {
	PoolName          string                   `json:"poolName"`
	TotalFailures     int                      `json:"totalFailures"`
	LaunchFailures    int                      `json:"launchFailures"`
	BlockedProvisions int                      `json:"blockedProvisions"`
	Reasons           []PoolFailureReasonCount `json:"reasons"`
	LatestAt          time.Time                `json:"latestAt"`
	LatestReason      string                   `json:"latestReason"`
	LatestMessage     string                   `json:"latestMessage,omitempty"`
	RecentEvents      []PoolFailureEvent       `json:"recentEvents,omitempty"`
}

// Repeated reports whether the pool has repeated provisioning failures with at
// least one actual NodeClaim launch failure (pure NoCompatibleInstanceTypes
// blocks with zero launch attempts do not claim launches are failing).
func (s PoolLaunchFailureSummary) Repeated() bool {
	return s.LaunchFailures >= 1 && s.TotalFailures >= RepeatedLaunchFailureThreshold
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

// knownFailureTokens lists provider/Karpenter failure codes in priority order so
// a specific cloud error inside a generic wrapper reason (InsufficientCapacityError
// or LaunchFailed) surfaces instead of the wrapper.
var knownFailureTokens = []struct {
	needle    string
	canonical string
}{
	{"vcpulimitexceeded", "VcpuLimitExceeded"},
	{"insufficientinstancecapacity", "InsufficientInstanceCapacity"},
	{"unfulfillablecapacity", "UnfulfillableCapacity"},
	{"insufficientcapacityerror", "InsufficientCapacityError"},
	{"fleetquotaexceeded", "FleetQuotaExceeded"},
	{"spotquotaexceeded", "SpotQuotaExceeded"},
	{"requestlimitexceeded", "RequestLimitExceeded"},
	{"insufficientfreeaddressesinsubnet", "InsufficientFreeAddressesInSubnet"},
	{"nocompatibleinstancetypes", "NoCompatibleInstanceTypes"},
	{"nodeclassnotready", "NodeClassNotReady"},
	{"launchtemplatenotfound", "LaunchTemplateNotFound"},
	{"securitygroupsubnetvpcmismatch", "SecurityGroupSubnetVPCMismatch"},
	{"instanceprofilenameinvalid", "InstanceProfileNameInvalid"},
	{"aminotfound", "AMINotFound"},
	{"invalidamiid", "InvalidAMIID"},
	{"freetierineligible", "FreeTierIneligible"},
	{"accountpendingverification", "AccountPendingVerification"},
	{"unauthorizedoperation", "UnauthorizedOperation"},
}

// SummarizePoolLaunchFailures groups recent failed launch and blocked
// provisioning episodes by NodePool name within the trailing window. Failures
// stay visible for the window even if another offering in the same pool
// succeeds, because a mixed pool can succeed for On-Demand/CPU while Spot/GPU
// launches keep failing.
func SummarizePoolLaunchFailures(records []ActivityRecord, now time.Time, window time.Duration) map[string]PoolLaunchFailureSummary {
	if len(records) == 0 {
		return nil
	}
	var cutoff time.Time
	if window > 0 && !now.IsZero() {
		cutoff = now.Add(-window)
	}

	type reasonBucket struct {
		canonical string
		count     int
	}
	type poolAcc struct {
		summary         PoolLaunchFailureSummary
		reasons         map[string]*reasonBucket
		latestLaunchAt  time.Time
		latestLaunchMsg string
		latestBlockedAt time.Time
		latestBlockedMs string
	}
	byPool := map[string]*poolAcc{}

	for _, record := range records {
		ep := record.Episode
		if ep.Pool == nil || ep.Pool.Ref.Name == "" {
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
		poolName := ep.Pool.Ref.Name

		reason, message, evKind, evName, evSource := extractFailureDetail(ep)
		acc := byPool[poolName]
		if acc == nil {
			acc = &poolAcc{
				summary: PoolLaunchFailureSummary{PoolName: poolName},
				reasons: map[string]*reasonBucket{},
			}
			byPool[poolName] = acc
		}
		acc.summary.TotalFailures++
		if isLaunchFailure {
			acc.summary.LaunchFailures++
		}
		if isBlocked {
			acc.summary.BlockedProvisions++
		}
		key := strings.ToLower(reason)
		bucket := acc.reasons[key]
		if bucket == nil {
			bucket = &reasonBucket{canonical: reason}
			acc.reasons[key] = bucket
		}
		bucket.count++

		if !at.Before(acc.summary.LatestAt) {
			acc.summary.LatestAt = at
			acc.summary.LatestReason = reason
		}
		if message != "" {
			if isLaunchFailure && (acc.latestLaunchMsg == "" || !at.Before(acc.latestLaunchAt)) {
				acc.latestLaunchAt = at
				acc.latestLaunchMsg = truncateFailureMessage(message)
			} else if isBlocked && (acc.latestBlockedMs == "" || !at.Before(acc.latestBlockedAt)) {
				acc.latestBlockedAt = at
				acc.latestBlockedMs = truncateFailureMessage(message)
			}
		}
		acc.summary.RecentEvents = append(acc.summary.RecentEvents, PoolFailureEvent{
			At:      at,
			Kind:    evKind,
			Name:    evName,
			Pool:    poolName,
			Reason:  reason,
			Message: truncateFailureMessage(message),
			Source:  evSource,
		})
	}

	if len(byPool) == 0 {
		return nil
	}
	out := make(map[string]PoolLaunchFailureSummary, len(byPool))
	for poolName, acc := range byPool {
		if acc.latestLaunchMsg != "" {
			acc.summary.LatestMessage = acc.latestLaunchMsg
		} else {
			acc.summary.LatestMessage = acc.latestBlockedMs
		}
		reasons := make([]PoolFailureReasonCount, 0, len(acc.reasons))
		for _, b := range acc.reasons {
			reasons = append(reasons, PoolFailureReasonCount{Reason: b.canonical, Count: b.count})
		}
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

func classifyFailureEpisode(ep capacityapi.ActivityEpisode) (launchFailure, blocked bool) {
	switch ep.Type {
	case capacityapi.ActivityLaunchFailure:
		return ep.State == capacityapi.ActivityFailed, false
	case capacityapi.ActivityProvision:
		if ep.State == capacityapi.ActivityFailed {
			return true, false
		}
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
		return canonicalizeFailureToken(fallbackReason), fallbackMsg, kindOrSubject(kind, ep), nameOrSubject(name, ep), source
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
	if strings.EqualFold(strings.TrimSpace(rawReason), "Unauthorized") {
		return "Unauthorized"
	}
	combined := strings.ToLower(rawReason + " " + rawMessage)
	for _, entry := range knownFailureTokens {
		if strings.Contains(combined, entry.needle) {
			return entry.canonical
		}
	}
	return ""
}

func scanKnownFailureToken(s string) string {
	if s == "" {
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(s), "Unauthorized") {
		return "Unauthorized"
	}
	lower := strings.ToLower(s)
	for _, entry := range knownFailureTokens {
		if strings.Contains(lower, entry.needle) {
			return entry.canonical
		}
	}
	return ""
}

func canonicalizeFailureToken(raw string) string {
	if tok := scanKnownFailureToken(raw); tok != "" {
		return tok
	}
	return raw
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
	runes := []rune(msg)
	if len(runes) <= maxLaunchFailureMessageLen {
		return msg
	}
	return strings.TrimSpace(string(runes[:maxLaunchFailureMessageLen-1])) + "…"
}
