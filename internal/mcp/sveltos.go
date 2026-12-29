package mcp

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/server"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/sveltos"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func readSveltos(ctx context.Context, cache *k8s.ResourceCache, pages []*unstructured.Unstructured, detail bool) server.SveltosRead {
	scope, code := resourceNamespaceSelection(ctx, cache, nil)
	return server.ReadSveltos(ctx, k8s.BoundOrCurrent(ctx), cache, pages, scope, code, detail, func(verb, resource, group, ns string) bool {
		return canReadInNamespace(ctx, group, resource, ns, verb)
	})
}

func attachClusterResults(ctx context.Context, cache *k8s.ResourceCache, pages []*unstructured.Unstructured, rows []any) {
	if len(pages) == 0 {
		return
	}
	gvk := pages[0].GroupVersionKind()
	reverse := server.SveltosClusterPage(k8s.BoundOrCurrent(ctx), pages[0])
	if !reverse && (gvk.Group != sveltos.ConfigGroup || (gvk.Kind != "ClusterProfile" && gvk.Kind != "Profile")) {
		return
	}
	rollups := readSveltos(ctx, cache, pages, false).Rollups(pages)
	for i, page := range pages {
		if reverse {
			entry := rollups[page.GetUID()]
			rows[i] = struct {
				*aicontext.ResourceSummary
				ProfileResults        map[string]int `json:"profileResults"`
				ProfileResultsPartial bool           `json:"profileResultsPartial,omitempty"`
			}{rows[i].(*aicontext.ResourceSummary), entry.Counts, entry.Partial}
			continue
		}
		rows[i] = struct {
			*aicontext.ResourceSummary
			ClusterResults map[string]int `json:"clusterResults"`
		}{rows[i].(*aicontext.ResourceSummary), rollups[page.GetUID()].Counts}
	}
}

func sveltosDiagnosis(ctx context.Context, in diagnoseInput) (getResourceInput, bool, error) {
	var kind, group string
	switch strings.ToLower(in.Kind) {
	case "profile", "profiles":
		kind = "Profile"
	case "clusterprofile", "clusterprofiles":
		kind = "ClusterProfile"
	case "clustersummary", "clustersummaries":
		kind = "ClusterSummary"
	case "sveltoscluster", "sveltosclusters":
		kind = "SveltosCluster"
		group = sveltos.ClusterGroup
	case "cluster", "clusters":
		kind = "Cluster"
		group = "cluster.x-k8s.io"
	}

	if in.Target != "" && kind != "Profile" && kind != "ClusterProfile" {
		return getResourceInput{}, false, fmt.Errorf("target requires a Sveltos Profile or ClusterProfile")
	}
	if kind == "" {
		return getResourceInput{}, false, nil
	}
	if group == "" {
		group = sveltos.ConfigGroup
	}
	if in.Group != "" && in.Group != group {
		return getResourceInput{}, false, fmt.Errorf("diagnose does not support %s in group %q. Use get_resource instead", kind, in.Group)
	}
	if (in.Namespace == "") != (kind == "ClusterProfile") {
		return getResourceInput{}, false, fmt.Errorf("supply namespace for namespaced resources and omit it for ClusterProfile")
	}
	var target resourceid.Ref
	if in.Target != "" {
		parts := strings.Split(in.Target, "/")
		if len(parts) != 3 || (parts[0] != "Cluster" && parts[0] != "SveltosCluster") || parts[1] == "" || parts[2] == "" {
			return getResourceInput{}, false, fmt.Errorf("use target SveltosCluster/namespace/name or Cluster/namespace/name")
		}
		if kind == "Profile" && parts[1] != in.Namespace {
			return getResourceInput{}, false, fmt.Errorf("a Profile can only select clusters in its namespace")
		}
		target = resourceid.NewRef(sveltos.ClusterGroup, parts[0], parts[1], parts[2])
		if parts[0] == "Cluster" {
			target.Group = "cluster.x-k8s.io"
		}
	}
	if kind == "Cluster" {
		if _, ok := k8s.BoundOrCurrent(ctx).ServedGVR(sveltos.ClusterGroup, "sveltosclusters"); !ok {
			return getResourceInput{}, false, fmt.Errorf("Cluster diagnosis needs Sveltos installed and discovered")
		}
	}
	if in.Name == "" {
		return getResourceInput{}, false, fmt.Errorf("name is required")
	}
	return getResourceInput{Kind: kind, Group: group, Name: in.Name, Namespace: in.Namespace, Include: "issues", sveltosDiagnostic: true, sveltosTarget: target}, true, nil
}

const maxDeliveryRows = 25

type sveltosDelivery struct {
	ResumeNote    string          `json:"resumeNote,omitempty"`
	Explanation   string          `json:"explanation,omitempty"`
	Profile       *resourceid.Ref `json:"profile,omitempty"`
	DetailOmitted int             `json:"detailOmitted,omitempty"`

	State  string         `json:"state,omitempty"`
	Counts map[string]int `json:"counts,omitzero"`
	*sveltos.Results
	NotMatchingOmitted int `json:"notMatchingOmitted,omitempty"`
	RowsOmitted        int `json:"rowsOmitted,omitempty"`
	LeavingOmitted     int `json:"leavingOmitted,omitempty"`
	JoiningOmitted     int `json:"joiningOmitted,omitempty"`
}

func sveltosContext(ctx context.Context, cache *k8s.ResourceCache, page *unstructured.Unstructured, rc *resourcecontext.ResourceContext, diagnostic bool, target resourceid.Ref) any {
	switch page.GetKind() {
	case "Profile", "ClusterProfile", "SveltosCluster", "Cluster", "ClusterSummary":
	default:
		return rc
	}
	facts := sveltos.DescribeForDisplay(page)
	if facts == nil && server.SveltosClusterPage(k8s.BoundOrCurrent(ctx), page) {
		facts = &sveltos.ResourceFacts{}
	}
	if facts == nil {
		return rc
	}
	if page.GetKind() == "ClusterSummary" {
		if !diagnostic {
			return rc
		}
		profile, cluster := sveltos.SummaryRefs(page)
		state, reason := facts.SummaryResult(page)
		row := sveltos.Result{Target: cluster, State: state, Reason: reason}
		row.ExplainFailures(page)
		d := sveltosDelivery{State: state, Results: &sveltos.Results{Rows: []sveltos.Result{row}}}
		if profile.Name != "" {
			d.Profile = &profile
		}
		return deliveryContext(rc, d)
	}
	data := readSveltos(ctx, cache, []*unstructured.Unstructured{page}, true)
	results := data.ResultsForTarget(page, target)
	var counts map[string]int
	if !results.Unavailable || len(results.Rows) > 0 {
		counts, _ = results.Rollup()
	}
	delivery := sveltosDelivery{Results: results, State: facts.State, Counts: counts}
	if target.Name != "" {
		delivery.Rows = slices.DeleteFunc(delivery.Rows, func(row sveltos.Result) bool { return row.Target != target })
		delivery.NotMatching = slices.DeleteFunc(delivery.NotMatching, func(row sveltos.NonMatch) bool { return row.Target != target })
		if len(delivery.Rows)+len(delivery.NotMatching) == 0 {
			switch {
			case page.GetDeletionTimestamp() != nil:
				delivery.Explanation = "The profile is being deleted. Sveltos has stopped selecting clusters."
			case pinExcludesVisible(ctx, []string{target.Namespace}):
				delivery.Explanation = "The target is outside Radar’s namespace scope."
			default:
				delivery.Explanation = "Radar couldn’t find " + target.Kind + "/" + target.Namespace + "/" + target.Name + " in the clusters it could read. Check the kind, namespace, name and access."
			}
		}
	}
	delivery.ResumeNote = resumeNote(delivery.Resume)
	if diagnostic {
		if len(delivery.Rows) > 0 && delivery.Rows[0].State == "No access" {
			delivery.Explanation = "You can read the profile. Ask for access to ClusterSummaries to check delivery."
		}
		if delivery.Unavailable && delivery.Explanation == "" {
			delivery.Explanation = "Radar couldn’t read the summaries. Check access and try again after discovery finishes."
		}

		var firstOmitted resourceid.Ref
		wanted := make(map[resourceid.Ref]*sveltos.Result)
		for i := range delivery.Rows {
			row := &delivery.Rows[i]
			if row.ClusterSummary == nil {
				continue
			}
			if i < maxDeliveryRows {
				wanted[*row.ClusterSummary] = row
			} else if row.HasDeliveryProblem() {
				if delivery.DetailOmitted == 0 {
					firstOmitted = row.Target
				}
				delivery.DetailOmitted++
			}
		}
		for _, u := range data.Summaries() {
			if len(wanted) == 0 {
				break
			}
			ref := resourceid.NewRef(sveltos.ConfigGroup, "ClusterSummary", u.GetNamespace(), u.GetName())
			if row := wanted[ref]; row != nil {
				row.ExplainFailures(u)
				delete(wanted, ref)
			}
		}
		if delivery.DetailOmitted > 0 {
			next := "List ClusterSummaries and diagnose one by name."
			if page.GetKind() == "Profile" || page.GetKind() == "ClusterProfile" {
				next = "Check one cluster with target=" + firstOmitted.Kind + "/" + firstOmitted.Namespace + "/" + firstOmitted.Name + "."
			}
			delivery.Explanation = fmt.Sprintf("Radar omitted details for %d more failing or conflicting summaries. %s", delivery.DetailOmitted, next)
		}
	}
	delivery.limit()
	return deliveryContext(rc, delivery)
}

func resumeNote(preview *sveltos.ResumePreview) string {
	if preview == nil {
		return ""
	}
	var notes []string
	losing := 0
	for _, cluster := range preview.Leaving {
		if !cluster.KeepsResources {
			losing++
		}
	}
	if losing > 0 {
		notes = append(notes, fmt.Sprintf("Clusters that no longer match and may lose deployed resources: %d.", losing))
	}
	if removals := len(preview.Removals) + preview.OmittedRemovals; removals > 0 {
		notes = append(notes, fmt.Sprintf("Sources or Helm releases that may be removed from matching clusters: %d.", removals))
	}
	if preview.StillPaused > 0 {
		notes = append(notes, fmt.Sprintf("Paused clusters skipped: %d. They may lose resources when they resume.", preview.StillPaused))
	}
	if preview.Unreadable > 0 {
		notes = append(notes, fmt.Sprintf("Clusters with unreadable delivery records: %d. Check for removals before resuming.", preview.Unreadable))
	}
	if preview.Truncated || preview.ComparisonIncomplete || preview.MatchesIncomplete {
		notes = append(notes, "Radar couldn’t check all matches or changes.")
	}
	if len(notes) == 0 && len(preview.Leaving)+len(preview.Joining)+len(preview.Pending) == 0 {
		return "Radar found no clusters leaving or joining, and Sveltos recorded no pending changes. Both can change."
	}
	return strings.Join(notes, " ")
}

func deliveryContext(rc *resourcecontext.ResourceContext, delivery sveltosDelivery) any {
	return struct {
		*resourcecontext.ResourceContext
		Sveltos sveltosDelivery `json:"sveltos"`
	}{rc, delivery}
}

func (d *sveltosDelivery) limit() {
	d.NotMatchingOmitted = max(0, len(d.NotMatching)-10)
	d.NotMatching = d.NotMatching[:len(d.NotMatching)-d.NotMatchingOmitted]
	d.RowsOmitted = max(0, len(d.Rows)-maxDeliveryRows)
	d.Rows = d.Rows[:len(d.Rows)-d.RowsOmitted]
	if resume := d.Resume; resume != nil {
		d.LeavingOmitted = max(0, len(resume.Leaving)-maxDeliveryRows)
		resume.Leaving = resume.Leaving[:len(resume.Leaving)-d.LeavingOmitted]
		d.JoiningOmitted = max(0, len(resume.Joining)-maxDeliveryRows)
		resume.Joining = resume.Joining[:len(resume.Joining)-d.JoiningOmitted]
	}
	plans := d.Plans
	d.Plans = nil
	for _, row := range d.Rows {
		if row.Preview != nil && row.Preview.Plan != "" {
			if d.Plans == nil {
				d.Plans = map[string]sveltos.Plan{}
			}
			plan := plans[row.Preview.Plan]
			plan.Objects = nil
			d.Plans[row.Preview.Plan] = plan
		}
	}
}
