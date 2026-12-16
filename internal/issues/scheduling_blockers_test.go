package issues

import (
	"fmt"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/filter"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

func TestSchedulingBlockerListGroupsBeforeCap(t *testing.T) {
	blocker := schedulingBlockerMembership(&issuesapi.SchedulingBlocker{Kind: issuesapi.MissingNodeSelectorBlocker, Key: "radar-loadtest", Value: "true"})
	members := make([]Issue, 0, 721)
	for i := range 720 {
		members = append(members, Issue{
			ID: fmt.Sprintf("member-%03d", i), Kind: "Deployment", Name: fmt.Sprintf("deploy-%03d", i),
			Namespace: fmt.Sprintf("test-%d", i/9), Severity: SeverityCritical, SchedulingBlocker: blocker,
		})
	}
	members = append(members, Issue{ID: "other", Severity: SeverityWarning})
	members[0].Severity = SeverityWarning
	resp := schedulingBlockerList(members, ComposeStats{}, nil, 2, "", "")
	if resp.Total != 2 || resp.TotalMatched != 2 || len(resp.Issues) != 1 || len(resp.SchedulingBlockers) != 1 {
		t.Fatalf("blocker did not free a result slot: %+v", resp)
	}
	summary := resp.SchedulingBlockers[0]
	if summary.AffectedWorkloads != 720 || summary.Severity != SeverityCritical {
		t.Fatalf("incorrect blocker summary: %+v", summary)
	}
	page := schedulingBlockerList(members, ComposeStats{}, nil, 2, summary.ID, "member-000")
	if len(page.Issues) != 2 || page.TotalMatched != 720 || page.Issues[0].ID != "member-001" || page.Issues[1].ID != "member-002" {
		t.Fatalf("member pagination lost the original issue IDs: %+v", page)
	}
	criticalPage := schedulingBlockerList(members, ComposeStats{}, []Severity{SeverityCritical}, 1, summary.ID, "")
	if len(criticalPage.Issues) != 1 || criticalPage.Issues[0].Severity != SeverityWarning || criticalPage.TotalMatched != 720 {
		t.Fatalf("group severity must carry through to its member page: %+v", criticalPage)
	}
	cel, err := filter.CachedIssueFilter("ns == 'test-0' && severity == 'warning'")
	if err != nil {
		t.Fatal(err)
	}
	narrowed := ProjectSchedulingBlockerList(members, ComposeStats{}, Filters{Filter: cel, Limit: 1}, nil, &CacheProvider{}, "", "")
	if len(narrowed.SchedulingBlockers) != 1 || narrowed.SchedulingBlockers[0].AffectedWorkloads != 1 || narrowed.SchedulingBlockers[0].Severity != SeverityWarning {
		t.Fatalf("CEL must narrow members before aggregation: %+v", narrowed)
	}
}

func TestSchedulingBlockerSortsByCreationWhenOnsetIsUnknown(t *testing.T) {
	created := time.Unix(100, 0)
	blocker := schedulingBlockerMembership(&issuesapi.SchedulingBlocker{
		Kind: issuesapi.MissingNodeSelectorBlocker, Key: "workload-pool", Value: "batch",
	})
	members := []Issue{
		{ID: "blocked", Severity: SeverityCritical, Source: SourceScheduling, SchedulingBlocker: blocker, ResourceCreatedAt: created},
		{ID: "other", Severity: SeverityCritical, Source: SourceScheduling, FirstSeen: created.Add(-time.Minute)},
	}
	resp := schedulingBlockerList(members, ComposeStats{}, nil, 1, "", "")
	if len(resp.SchedulingBlockers) != 1 || resp.SchedulingBlockers[0].FirstSeen != nil {
		t.Fatalf("incomplete onset must preserve the creation-time sort without claiming first seen: %+v", resp)
	}
}

func TestSchedulingBlockerEvidenceAndConsensus(t *testing.T) {
	blocker := schedulingBlockerMembership(&issuesapi.SchedulingBlocker{Kind: issuesapi.MissingNodeSelectorBlocker, Key: "tier", Value: "special"})
	member := Issue{SchedulingBlocker: blocker, Severity: SeverityWarning, Namespace: "test", Owner: Ref{Group: "apps", Kind: "Deployment", Namespace: "test", Name: "a"}}
	denied, ok := ForEvidence(member, func(EvidenceRead) bool { return false }, false)
	if !ok || denied.SchedulingBlocker != nil || denied.Severity != member.Severity {
		t.Fatalf("Node denial must remove only the added evidence: %+v", denied)
	}
	canRead := func(read EvidenceRead) bool {
		switch read.Resource {
		case "nodes":
			return read.Verb == "list" && read.Namespace == "" && read.Group == ""
		case "pods":
			return read.Verb == "list" && read.Namespace == "test" && read.Group == "" && read.Exact
		case "deployments":
			return read.Verb == "get" && read.Namespace == "test" && read.Group == "apps" && read.Exact
		}
		return false
	}
	allowed, ok := ForEvidence(member, canRead, false)
	if !ok || allowed.SchedulingBlocker == nil {
		t.Fatalf("authorized evidence was lost: %+v", allowed)
	}
	for _, resource := range []string{"pods", "deployments"} {
		got, ok := ForEvidence(member, func(read EvidenceRead) bool { return read.Resource != resource && canRead(read) }, false)
		if !ok || got.SchedulingBlocker != nil {
			t.Fatalf("denied %s must remove only the shared blocker fact: %+v", resource, got)
		}
	}
	if got := foldGroup([]Issue{allowed, denied}); got.SchedulingBlocker != nil {
		t.Fatalf("partial agreement yielded blocker: %+v", got)
	}
	if got := foldGroup([]Issue{allowed, allowed}); got.SchedulingBlocker == nil {
		t.Fatalf("complete agreement lost blocker: %+v", got)
	}
}
