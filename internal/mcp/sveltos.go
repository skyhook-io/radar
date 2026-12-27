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
	return server.ReadSveltos(k8s.BoundOrCurrent(ctx), cache, pages, scope, code, detail, func(resource, group string) bool {
		return canReadInNamespace(ctx, group, resource, "", "get")
	})
}

func attachClusterResults(ctx context.Context, cache *k8s.ResourceCache, pages []*unstructured.Unstructured, rows []any) {
	if len(pages) == 0 {
		return
	}
	gvk := pages[0].GroupVersionKind()
	if gvk.Group != sveltos.ConfigGroup || (gvk.Kind != "ClusterProfile" && gvk.Kind != "Profile") {
		return
	}
	rollups := readSveltos(ctx, cache, pages, false).Rollups(pages)
	for i, page := range pages {
		rows[i] = struct {
			*aicontext.ResourceSummary
			ClusterResults map[string]int `json:"clusterResults"`
		}{rows[i].(*aicontext.ResourceSummary), rollups[page.GetUID()].Counts}
	}
}

type sveltosDelivery struct {
	State  string         `json:"state"`
	Counts map[string]int `json:"counts,omitzero"`
	*sveltos.Results
	NotMatchingOmitted int `json:"notMatchingOmitted,omitempty"`
	RowsOmitted        int `json:"rowsOmitted,omitempty"`
}

func sveltosContext(ctx context.Context, cache *k8s.ResourceCache, page *unstructured.Unstructured, rc *resourcecontext.ResourceContext) any {
	switch page.GetKind() {
	case "Profile", "ClusterProfile", "SveltosCluster":
	default:
		return rc
	}
	facts := sveltos.DescribeObject(page)
	if facts == nil {
		return rc
	}
	results := readSveltos(ctx, cache, []*unstructured.Unstructured{page}, true).Results(page)
	var counts map[string]int
	if !results.Unavailable {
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
}
