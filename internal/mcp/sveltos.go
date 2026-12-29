package mcp

import (
	"context"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/server"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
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

type sveltosDelivery struct {
	State  string         `json:"state,omitempty"`
	Counts map[string]int `json:"counts,omitzero"`
	*sveltos.Results
	NotMatchingOmitted int `json:"notMatchingOmitted,omitempty"`
	RowsOmitted        int `json:"rowsOmitted,omitempty"`
}

func sveltosContext(ctx context.Context, cache *k8s.ResourceCache, page *unstructured.Unstructured, rc *resourcecontext.ResourceContext) any {
	switch page.GetKind() {
	case "Profile", "ClusterProfile", "SveltosCluster", "Cluster":
	default:
		return rc
	}
	facts := sveltos.DescribeObject(page)
	if facts == nil && server.SveltosClusterPage(k8s.BoundOrCurrent(ctx), page) {
		facts = &sveltos.ResourceFacts{}
	}
	if facts == nil {
		return rc
	}
	results := readSveltos(ctx, cache, []*unstructured.Unstructured{page}, true).Results(page)
	var counts map[string]int
	if !results.Unavailable || len(results.Rows) > 0 {
		counts, _ = results.Rollup()
	}
	delivery := sveltosDelivery{Results: results, State: facts.State, Counts: counts}
	delivery.limit()
	return struct {
		*resourcecontext.ResourceContext
		Sveltos sveltosDelivery `json:"sveltos"`
	}{rc, delivery}
}

func (d *sveltosDelivery) limit() {
	d.NotMatchingOmitted = max(0, len(d.NotMatching)-10)
	d.NotMatching = d.NotMatching[:len(d.NotMatching)-d.NotMatchingOmitted]
	d.RowsOmitted = max(0, len(d.Rows)-25)
	d.Rows = d.Rows[:len(d.Rows)-d.RowsOmitted]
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
