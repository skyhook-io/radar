package issues

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/resourceapi"
)

func ValidateSchedulingBlockerQuery(blockerView bool, blocker, after string) error {
	if blocker != "" && !blockerView {
		return fmt.Errorf("blocker requires view=blockers")
	}
	if after != "" && blocker == "" {
		return fmt.Errorf("after requires a blocker")
	}
	if blocker != "" {
		if hash, err := hex.DecodeString(blocker); err != nil || len(hash) != sha256.Size {
			return fmt.Errorf("blocker must be a scheduling blocker ID returned by issues")
		}
	}
	return nil
}

func schedulingBlockerID(blocker issuesapi.SchedulingBlocker) string {
	sum := sha256.Sum256([]byte(blocker.Kind + "\x00" + blocker.Key + "\x00" + blocker.Value))
	return hex.EncodeToString(sum[:])
}

func schedulingBlockerMembership(blocker *issuesapi.SchedulingBlocker) *issuesapi.SchedulingBlockerMembership {
	if blocker == nil {
		return nil
	}
	return &issuesapi.SchedulingBlockerMembership{ID: schedulingBlockerID(*blocker), SchedulingBlocker: *blocker}
}

func summarizeSchedulingBlocker(blocker issuesapi.SchedulingBlocker, members []Issue) (issuesapi.SchedulingBlockerSummary, time.Time) {
	firstSeen, unknown, coverage, resourceCreatedAt := foldIssueOnset(members)
	summary := issuesapi.SchedulingBlockerSummary{
		ID: schedulingBlockerID(blocker), Blocker: blocker, AffectedWorkloads: len(members),
	}
	if !unknown && coverage == nil && !firstSeen.IsZero() {
		summary.FirstSeen = &firstSeen
	}
	for _, member := range members {
		if SeverityRank(member.Severity) > SeverityRank(summary.Severity) {
			summary.Severity = member.Severity
		}
	}
	return summary, resourceCreatedAt
}

func ProjectSchedulingBlockerList(in []Issue, stats ComposeStats, filters Filters, extras []Issue, provider *CacheProvider, blockerID, after string) ListResponse {
	limit, severities := filters.Limit, filters.Severities
	if limit < 0 {
		limit = DefaultLimit
	}
	filters.Limit = NoLimit
	filters.Severities = nil
	members, stats := MergeExternalIssues(in, stats, filters, extras)
	members = foldSchedulingAvailability(members, stats.schedulingAvailability)
	resp := schedulingBlockerList(members, stats, severities, limit, blockerID, after)
	resp.SchedulingNodeGap = provider.SchedulingNodeReadError()
	resp.SchedulingScope = &resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces}
	if filters.Namespaces != nil {
		resp.SchedulingScope = &resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: resourceapi.Names(filters.Namespaces, resourceapi.RESTSetLimit)}
	}
	return resp
}

func (p *CacheProvider) schedulingAvailabilityCauses(rows []Issue, canRead func(EvidenceRead) bool) map[string]string {
	members := map[Ref][]int{}
	for i, row := range rows {
		if row.SchedulingBlocker != nil && row.Owner.Kind == "Deployment" && row.Owner.Group == "apps" {
			members[row.Owner] = append(members[row.Owner], i)
		}
	}
	causes := make(map[string]string)
	for _, row := range rows {
		if row.Category != issuesapi.CategoryWorkloadDegraded || row.Kind != "Deployment" || row.Group != "apps" {
			continue
		}
		pods := members[subjectRef(row)]
		if len(pods) == 0 || canRead == nil || !canRead(EvidenceRead{Group: "apps", Resource: "replicasets", Namespace: row.Namespace, Verb: "get", Exact: true}) ||
			!p.schedulingExplainsDeploymentAvailability(row, rows, pods) {
			continue
		}
		causes[row.ID] = rows[pods[0]].SchedulingBlocker.ID
	}
	return causes
}

// Keep availability rows that member filters admitted when they excluded the
// scheduling issue that would otherwise explain the same shortfall.
func foldSchedulingAvailability(rows []Issue, causes map[string]string) []Issue {
	if len(causes) == 0 {
		return rows
	}
	type membership struct {
		subject Ref
		blocker string
	}
	members := map[membership]int{}
	for index, row := range rows {
		if row.SchedulingBlocker != nil {
			members[membership{subjectRef(row), row.SchedulingBlocker.ID}] = index
		}
	}
	folded := make(map[int]bool, len(causes))
	for index, row := range rows {
		if memberIndex, ok := members[membership{subjectRef(row), causes[row.ID]}]; ok {
			member := &rows[memberIndex]
			if SeverityRank(row.Severity) > SeverityRank(member.Severity) {
				member.Severity = row.Severity
			}
			if row.IssueTiming != "" && member.IssueTiming == "" {
				member.IssueTiming = row.IssueTiming
				member.IssueTimingBasis = "owner_condition"
			}
			folded[index] = true
		}
	}
	out := rows[:0]
	for index, row := range rows {
		if !folded[index] {
			out = append(out, row)
		}
	}
	return out
}

func (p *CacheProvider) schedulingExplainsDeploymentAvailability(row Issue, rows []Issue, pods []int) bool {
	for _, kind := range []string{"deployments", "replicasets", "pods"} {
		if !p.cache.IsKindReady(kind) || !p.cache.KindCoversNamespace(kind, row.Namespace) {
			return false
		}
	}
	dep, err := p.cache.Deployments().Deployments(row.Namespace).Get(row.Name)
	if err != nil || dep.UID == "" || dep.Spec.Replicas == nil || dep.Generation == 0 || dep.DeletionTimestamp != nil || dep.Spec.Paused {
		return false
	}
	desired := *dep.Spec.Replicas
	status := dep.Status
	if desired != int32(len(pods)) || status.UnavailableReplicas != desired || status.ObservedGeneration != dep.Generation || status.AvailableReplicas != 0 ||
		status.ReadyReplicas != 0 || status.UpdatedReplicas != desired || status.Replicas != desired || row.Reason != fmt.Sprintf("0/%d available", desired) {
		return false
	}
	revision := dep.Annotations["deployment.kubernetes.io/revision"]
	if revision == "" {
		return false
	}
	blocker := rows[pods[0]].SchedulingBlocker
	var rsUID types.UID
	seen := make(map[types.UID]bool, len(pods))
	for _, index := range pods {
		member := rows[index]
		if *member.SchedulingBlocker != *blocker {
			return false
		}
		pod, err := p.cache.Pods().Pods(row.Namespace).Get(member.Name)
		if err != nil || member.SchedulingPodUID == "" || string(pod.UID) != member.SchedulingPodUID || seen[pod.UID] ||
			pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodPending || pod.Spec.NodeName != "" {
			return false
		}
		owner := metav1.GetControllerOf(pod)
		if owner == nil || owner.UID == "" {
			return false
		}
		rs, err := p.cache.ReplicaSets().ReplicaSets(row.Namespace).Get(owner.Name)
		if err != nil || !k8s.ControllerMatchesIdentity(owner, "ReplicaSet", rs.Name, "apps", rs.UID) ||
			!k8s.ControllerMatchesIdentity(metav1.GetControllerOf(rs), "Deployment", dep.Name, "apps", dep.UID) ||
			rs.Annotations["deployment.kubernetes.io/revision"] != revision || rs.Spec.Replicas == nil || *rs.Spec.Replicas != desired ||
			(rsUID != "" && rs.UID != rsUID) {
			return false
		}
		rsUID = rs.UID
		seen[pod.UID] = true
	}
	return true
}

// schedulingBlockerList projects already-authorized and member-filtered issue
// rows before applying issue severity and the result cap.
func schedulingBlockerList(members []Issue, stats ComposeStats, severities []Severity, limit int, blockerID, after string) ListResponse {
	if blockerID != "" {
		var result []Issue
		for _, member := range members {
			if member.SchedulingBlocker != nil && member.SchedulingBlocker.ID == blockerID {
				result = append(result, member)
			}
		}
		if len(severities) != 0 && len(result) != 0 {
			summary, _ := summarizeSchedulingBlocker(result[0].SchedulingBlocker.SchedulingBlocker, result)
			if !slices.Contains(severities, summary.Severity) {
				result = nil
			}
		}
		sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
		stats.TotalMatched = len(result)
		if after != "" {
			start := sort.Search(len(result), func(i int) bool { return result[i].ID > after })
			result = result[start:]
		}
		limit, uncapped := normalizedLimit(limit)
		var next string
		if !uncapped && len(result) > limit {
			result = result[:limit]
			next = result[len(result)-1].ID
		}
		resp := NewListResponse(result, stats)
		resp.SchedulingBlockerView = true
		resp.NextMemberAfter = next
		return resp
	}

	type row struct {
		anchor  *Issue
		blocker *issuesapi.SchedulingBlockerSummary
	}
	var rows []row
	groups := make(map[issuesapi.SchedulingBlocker][]Issue)
	for index := range members {
		member := &members[index]
		if member.SchedulingBlocker != nil {
			key := member.SchedulingBlocker.SchedulingBlocker
			groups[key] = append(groups[key], *member)
			continue
		}
		if len(severities) == 0 || slices.Contains(severities, member.Severity) {
			rows = append(rows, row{anchor: member})
		}
	}
	for blocker, group := range groups {
		summary, resourceCreatedAt := summarizeSchedulingBlocker(blocker, group)
		if len(severities) > 0 && !slices.Contains(severities, summary.Severity) {
			continue
		}
		entry := row{blocker: &summary, anchor: &Issue{Severity: summary.Severity, Source: SourceScheduling, ID: summary.ID, ResourceCreatedAt: resourceCreatedAt}}
		if summary.FirstSeen != nil {
			entry.anchor.FirstSeen = *summary.FirstSeen
		}
		rows = append(rows, entry)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		return lessIssue(*rows[i].anchor, *rows[j].anchor)
	})
	stats.TotalMatched = len(rows)
	limit, uncapped := normalizedLimit(limit)
	if !uncapped && len(rows) > limit {
		rows = rows[:limit]
	}
	resp := NewListResponse(nil, stats)
	resp.SchedulingBlockerView = true
	resp.Total = len(rows)
	for _, row := range rows {
		if row.blocker == nil {
			resp.Issues = append(resp.Issues, *row.anchor)
		} else {
			resp.SchedulingBlockers = append(resp.SchedulingBlockers, *row.blocker)
		}
	}
	return resp
}
