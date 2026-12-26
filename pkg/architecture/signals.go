package architecture

import (
	"strconv"
	"strings"
	"time"
)

func workloadGroupForKind(kind string) string {
	switch kind {
	case "Deployment", "StatefulSet", "DaemonSet", "ReplicaSet":
		return "apps"
	case "Rollout":
		return "argoproj.io"
	case "Job", "CronJob":
		return "batch"
	default:
		return ""
	}
}

func isNewerTimestamp(candidate, current string) bool {
	tc, errC := time.Parse(time.RFC3339Nano, candidate)
	tu, errU := time.Parse(time.RFC3339Nano, current)
	if errC == nil && errU == nil {
		return tc.After(tu)
	}
	return candidate > current
}

// MergeNodeSignals merges src lens signals into dst in place (returning a newly
// allocated copy when dst is nil) so multi-workload semantic Nodes and cached-graph
// overlays combine pod health, security posture, NetworkPolicy selection, and latest
// meaningful change cleanly.
func MergeNodeSignals(dst, src *NodeSignals) *NodeSignals {
	if src == nil {
		return dst
	}
	if dst == nil {
		cp := *src
		if src.RecentChange != nil {
			rc := *src.RecentChange
			cp.RecentChange = &rc
		}
		if src.NetworkPolicy != nil {
			np := *src.NetworkPolicy
			np.PolicyNames = append([]string(nil), src.NetworkPolicy.PolicyNames...)
			cp.NetworkPolicy = &np
		}
		return &cp
	}
	dst.UnhealthyPods += src.UnhealthyPods
	dst.DegradedPods += src.DegradedPods
	dst.Privileged = dst.Privileged || src.Privileged
	dst.HostNetwork = dst.HostNetwork || src.HostNetwork
	if src.RecentChange != nil && (dst.RecentChange == nil || isNewerTimestamp(src.RecentChange.Timestamp, dst.RecentChange.Timestamp)) {
		rc := *src.RecentChange
		dst.RecentChange = &rc
	}
	if src.NetworkPolicy != nil {
		if dst.NetworkPolicy == nil {
			np := *src.NetworkPolicy
			np.PolicyNames = append([]string(nil), src.NetworkPolicy.PolicyNames...)
			dst.NetworkPolicy = &np
		} else {
			if dst.NetworkPolicy.IngressIsolated != src.NetworkPolicy.IngressIsolated ||
				dst.NetworkPolicy.EgressIsolated != src.NetworkPolicy.EgressIsolated {
				dst.NetworkPolicy.MixedReplicas = true
			}
			dst.NetworkPolicy.IngressIsolated = dst.NetworkPolicy.IngressIsolated || src.NetworkPolicy.IngressIsolated
			dst.NetworkPolicy.EgressIsolated = dst.NetworkPolicy.EgressIsolated || src.NetworkPolicy.EgressIsolated
			dst.NetworkPolicy.MixedReplicas = dst.NetworkPolicy.MixedReplicas || src.NetworkPolicy.MixedReplicas
			for _, name := range src.NetworkPolicy.PolicyNames {
				dst.NetworkPolicy.PolicyNames = appendUnique(dst.NetworkPolicy.PolicyNames, name)
			}
		}
	}
	return dst
}

func parseTriggerAddress(raw string) (host string, port int) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, "$` \t\n") {
		return "", 0
	}
	if matches, _ := scanSchemeURLs(s); len(matches) > 0 {
		if h, p, ok := parseSchemeAuthority(matches[0].auth); ok {
			return h, p
		}
		return "", 0
	}
	if m := reHostPort.FindStringSubmatch(s); len(m) >= 3 {
		p, _ := strconv.Atoi(m[2])
		return strings.ToLower(strings.TrimSuffix(m[1], ".")), p
	}
	if !strings.ContainsAny(s, ":/@") && len(s) >= 2 {
		h := strings.ToLower(strings.TrimSuffix(s, "."))
		if reStrictDNSName.MatchString(h) {
			return h, 0
		}
	}
	return "", 0
}
