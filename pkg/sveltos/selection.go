package sveltos

import (
	"slices"
	"strings"

	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type Selection struct {
	Selected           int              `json:"selected"`
	LimitReason        string           `json:"limitReason,omitempty"`
	Blocker            string           `json:"blocker,omitempty"`
	Clusters           []SelectionRow   `json:"clusters,omitempty"`
	Profiles           []resourceid.Ref `json:"profiles,omitempty"`
	ClustersIncomplete bool             `json:"clustersIncomplete,omitempty"`
	ProfilesIncomplete bool             `json:"profilesIncomplete,omitempty"`
	OmittedClusters    int              `json:"omittedClusters,omitempty"`
	OmittedProfiles    int              `json:"omittedProfiles,omitempty"`
}

type SelectionRow struct {
	Cluster resourceid.Ref `json:"cluster"`
	State   string         `json:"state"`
	Reason  string         `json:"reason"`
}

// The controller fetches only SveltosClusters before updating selectedClusterRefs.
// A missing explicit reference survives matching, even after a selected cluster is deleted.
func (s setRules) withCoverage(clusters map[resourceid.Ref]*unstructured.Unstructured, read ReadCoverage) setRules {
	for ref := range s.listed {
		if ref.Kind == "SveltosCluster" && clusters[ref] == nil && read.readable(ref.Kind, ref.Namespace) {
			name := ref.Namespace + "/" + ref.Name
			if s.blocker == "" || name < s.blocker {
				s.blocker = name
			}
		}
	}
	return s
}

func (s setRules) selection(ref resourceid.Ref, c *unstructured.Unstructured, read ReadCoverage) SelectionRow {
	selected, matching := s.chosen.Has(ref), s.pool.Has(ref)
	row := SelectionRow{Cluster: ref, State: "Matching"}
	if selected {
		row.State = "Selected"
	} else if !matching {
		row.State = "Outside matches"
	}
	switch {
	case c == nil && read.readable(ref.Kind, ref.Namespace):
		row.Reason = "This cluster doesn’t exist."
		if s.listed.Has(ref) && ref.Kind == "Cluster" {
			row.Reason += " Sveltos keeps explicit Cluster API references."
		}
		return row
	case c == nil:
		row.Reason = "Radar couldn’t check this cluster."
	case s.listed.Has(ref):
		row.Reason = "Listed by name."
	case s.invalid:
		row.Reason = "Invalid selector."
	case len(s.reqs) == 0:
		row.Reason = "No longer listed."
	default:
		if gaps := labelGaps(s.reqs, c); len(gaps) > 0 {
			row.Reason = "Labels no longer match. " + gaps[0]
		} else if !matching && !selected {
			row.State = "Waiting"
			row.Reason = "Labels match, but Sveltos hasn’t added it."
			if reason := notReady(c); reason != "" {
				row.Reason = "Labels match, but " + reason
			}
			return row
		} else {
			row.Reason = "Matches the label selector."
		}
	}
	if c != nil && connectionDown(c) {
		row.Reason += " Its connection is down."
	} else if !selected && s.blocker == "" && int64(s.selected) < s.limit {
		row.Reason += " Sveltos hasn’t selected it."
	}
	if selected && !matching {
		row.Reason += " Outside the last matching list."
	}
	return row
}

func ExplainSelection(page *unstructured.Unstructured, clusters map[resourceid.Ref]*unstructured.Unstructured, profiles []*unstructured.Unstructured, read ReadCoverage, partial bool, profilesPartial bool) *Selection {
	rules := parseSet(page).withCoverage(clusters, read)
	out := &Selection{Selected: rules.selected, ClustersIncomplete: partial, ProfilesIncomplete: profilesPartial}
	if rules.blocker != "" {
		out.Blocker = rules.blocker + " doesn’t exist. Sveltos can’t update the selection until you remove it from the list or register it."
	} else if rules.limit == 0 {
		out.LimitReason = "This set selects no clusters. Set maxReplicas above zero to start selection."
	} else if int64(out.Selected) >= rules.limit {
		out.LimitReason = "The set has reached its cluster limit."
	}
	if rules.selected > len(rules.chosen) {
		out.LimitReason = strings.TrimSpace(out.LimitReason + " Repeated selections count toward the limit. Each cluster appears once below.")
	}
	refs := rules.pool.Union(rules.listed).Union(rules.chosen)
	if !rules.invalid && len(rules.reqs) > 0 {
		for ref, c := range clusters {
			if (page.GetNamespace() == "" || page.GetNamespace() == ref.Namespace) && len(labelGaps(rules.reqs, c)) == 0 {
				refs.Insert(ref)
			}
		}
	}
	for ref := range refs {
		c := clusters[ref]
		if c == nil && !read.readable(ref.Kind, ref.Namespace) {
			out.ClustersIncomplete = true
		}
		out.Clusters = append(out.Clusters, rules.selection(ref, c, read))
	}
	for _, p := range profiles {
		names, _, _ := unstructured.NestedStringSlice(p.Object, "spec", "setRefs")
		if p.GetNamespace() == page.GetNamespace() && slices.Contains(names, page.GetName()) {
			out.Profiles = append(out.Profiles, objectRef(p))
		}
	}
	slices.SortFunc(out.Clusters, func(a, b SelectionRow) int {
		if (a.State == "Selected") != (b.State == "Selected") {
			if a.State == "Selected" {
				return -1
			}
			return 1
		}
		return compareClusters(a.Cluster, b.Cluster)
	})
	slices.SortFunc(out.Profiles, compareClusters)
	if len(out.Clusters) > detailLimit {
		out.OmittedClusters = len(out.Clusters) - detailLimit
		out.Clusters = out.Clusters[:detailLimit]
	}
	if len(out.Profiles) > detailLimit {
		out.OmittedProfiles = len(out.Profiles) - detailLimit
		out.Profiles = out.Profiles[:detailLimit]
	}
	return out
}
