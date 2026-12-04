package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readplan"
	"github.com/skyhook-io/radar/internal/vulnerabilities"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/readreason"
)

type listVulnerabilitiesInput struct {
	View      string `json:"view,omitempty" jsonschema:"image (default), cve, workload, fix, summary"`
	Namespace string `json:"namespace,omitempty" jsonschema:"limit to one namespace"`
	Severity  string `json:"severity,omitempty" jsonschema:"comma-separated: critical, high, medium, low, unknown"`
	Fixable   bool   `json:"fixable,omitempty" jsonschema:"keep only findings with a fixed version"`
	Exposed   bool   `json:"exposed,omitempty" jsonschema:"keep only rows with an exposed workload"`
	KEV       bool   `json:"kev,omitempty" jsonschema:"keep only CISA Known Exploited CVEs"`
	Query     string `json:"query,omitempty" jsonschema:"image, CVE ID, package or workload substring"`
	Workload  string `json:"workload,omitempty" jsonschema:"Kind/namespace/name, e.g. Deployment/shop/checkout"`
	Limit     int    `json:"limit,omitempty" jsonschema:"max rows (default 10, max 100)"`
}

const (
	defaultVulnerabilityRows = 10
	maxVulnerabilityRows     = 100
	// Per row, an agent needs the worst few findings or images, not all.
	vulnerabilityDetailsPerRow = 5
)

// handleListVulnerabilities answers with the same rollup as GET
// /api/vulnerabilities. Reports are read only where the caller may list the
// report kind, as search and list_resources gate Trivy reports; the
// workloads the answer names are checked per kind, as every MCP reference is.
func handleListVulnerabilities(ctx context.Context, _ *mcp.CallToolRequest, input listVulnerabilitiesInput) (*mcp.CallToolResult, any, error) {
	view, err := vulnerabilities.ParseView(input.View)
	if err != nil {
		return nil, nil, err
	}
	severities, err := vulnerabilities.ParseSeverities(input.Severity)
	if err != nil {
		return nil, nil, err
	}
	filter := vulnerabilities.Filter{Severities: severities, FixableOnly: input.Fixable, ExposedOnly: input.Exposed, KEVOnly: input.KEV, Query: input.Query}
	if input.Workload != "" {
		parts := strings.Split(input.Workload, "/")
		if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
			return nil, nil, fmt.Errorf("workload must be Kind/namespace/name, e.g. Deployment/shop/checkout")
		}
		filter.Workload = &vulnerabilities.WorkloadRef{Kind: parts[0], Namespace: parts[1], Name: parts[2]}
	}
	limit := input.Limit
	if limit <= 0 {
		limit = defaultVulnerabilityRows
	}
	limit = min(limit, maxVulnerabilityRows)

	cache := k8s.BoundOrCurrent(ctx).ResourceCache()
	if cache == nil {
		return nil, nil, errNotConnected()
	}
	var requested []string
	if input.Namespace != "" {
		requested = []string{input.Namespace}
	}
	requested, inPin := clampToNamespacePin(ctx, requested)
	if !inPin {
		return nil, nil, readErrorf(readreason.OutsideNamespacePin, "namespace %q is outside the namespace Radar is scoped to", input.Namespace)
	}
	namespaces, checkFailed := filterNamespacesForUserWithStatus(ctx, requested)
	// Gateways and routes are read across the caller's whole ceiling: a
	// shared Gateway sits outside the namespace asked about.
	routeCeiling, _ := clampToNamespacePin(ctx, nil)
	routeNamespaces, routeCheckFailed := filterNamespacesForUserWithStatus(ctx, routeCeiling)
	kindRBAC := mcpSearchKindRBAC(ctx)
	// The inventory of what runs is a Pod list, as get_runtime_versions reads
	// it; one cluster-wide grant spares a check per namespace.
	canListPods := func(namespace string) bool { return canReadInNamespace(ctx, "", "pods", namespace, "list") }
	if canReadInNamespace(ctx, "", "pods", "", "list") {
		canListPods = nil
	}
	resp, err := vulnerabilities.Read(ctx, cache, vulnerabilities.Request{
		Namespaces:           namespaces,
		NamespaceCheckFailed: checkFailed,
		ReportAccess:         mcpSearchKindAccess(ctx, kindRBAC),
		RouteNamespaces:      routeNamespaces,
		RouteCeiling:         !routeCheckFailed,
		CanRead:              clusterWideFirst(ctx, summaryRefReader(ctx)),
		CanListPods:          canListPods,
		OwnerAccess:          func(c *ownership.Catalog) ownership.Access { return ownershipAccess(ctx, c) },
		View:                 view,
		Filter:               filter,
	})
	switch {
	case errors.Is(err, vulnerabilities.ErrNotInstalled):
		return nil, nil, readErrorf(readreason.KindUnknown, "%s", err.Error())
	case errors.Is(err, vulnerabilities.ErrNotReady):
		return nil, nil, readErrorf(readreason.KindSyncPending, "%s", err.Error())
	case errors.Is(err, vulnerabilities.ErrKEVLoading), errors.Is(err, vulnerabilities.ErrKEVUnavailable):
		return nil, nil, err
	case errors.Is(err, vulnerabilities.ErrConnectionChanged):
		return nil, nil, readErrorf(readreason.ConnectionChanged, "%s", err.Error())
	case err != nil:
		if code, ok := readplan.CollectorErrorCode(err); ok {
			return nil, nil, readErrorf(code, "%s", err.Error())
		}
		return nil, nil, err
	}
	if filter.Workload != nil && !resp.WorkloadRuns && len(resp.Coverage.Gaps) == 0 {
		return nil, nil, fmt.Errorf("%s runs no container Radar can see here: check the kind, namespace and name, or it may be scaled to zero or outside your access", input.Workload)
	}
	return toJSONResult(trimVulnerabilities(resp, limit))
}

// clusterWideFirst tries one cluster-wide get per workload kind before the
// per-namespace checks read falls back to, so a caller with a cluster-wide
// grant costs one check per kind, not one per namespace.
func clusterWideFirst(ctx context.Context, read func(group, kind, namespace string) bool) func(group, kind, namespace string) bool {
	wide := map[string]bool{}
	return func(group, kind, namespace string) bool {
		key := group + "/" + kind
		allowed, seen := wide[key]
		if !seen {
			gvrGroup, resource := k8s.BoundOrCurrent(ctx).Discovery().LookupResourceGVR(kind, group)
			allowed = resource != "" && canReadInNamespace(ctx, gvrGroup, resource, "", "get")
			wide[key] = allowed
		}
		return allowed || read(group, kind, namespace)
	}
}

// hideVulnerabilitiesWithoutTrivy leaves list_vulnerabilities out of the
// tool list where the cluster doesn't serve Trivy's report kind, so agents
// elsewhere never carry it. A client lists tools when it connects, so the
// tool appears on the next connection after Trivy is installed.
func hideVulnerabilitiesWithoutTrivy(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		res, err := next(ctx, method, req)
		if method != "tools/list" || err != nil || vulnerabilities.Served(ctx) {
			return res, err
		}
		if list, ok := res.(*mcp.ListToolsResult); ok {
			list.Tools = slices.DeleteFunc(slices.Clone(list.Tools), func(t *mcp.Tool) bool { return t.Name == "list_vulnerabilities" })
		}
		return res, err
	}
}

// trimVulnerabilities caps rows, and the clean and unscanned lists, at limit,
// and each row's findings, images and workloads at vulnerabilityDetailsPerRow;
// the coverage's omitted counts say how many rows and entries were left.
func trimVulnerabilities(resp vulnerabilities.Response, limit int) vulnerabilities.Response {
	omitted := 0
	if len(resp.Images) > limit {
		omitted, resp.Images = len(resp.Images)-limit, resp.Images[:limit]
	}
	for i := range resp.Images {
		resp.Images[i].Findings = resp.Images[i].Findings[:min(len(resp.Images[i].Findings), vulnerabilityDetailsPerRow)]
		resp.Images[i].Exposed = resp.Images[i].Exposed[:min(len(resp.Images[i].Exposed), vulnerabilityDetailsPerRow)]
	}
	if len(resp.CVEs) > limit {
		omitted, resp.CVEs = len(resp.CVEs)-limit, resp.CVEs[:limit]
	}
	for i := range resp.CVEs {
		resp.CVEs[i].Exposed = resp.CVEs[i].Exposed[:min(len(resp.CVEs[i].Exposed), vulnerabilityDetailsPerRow)]
		resp.CVEs[i].Affected = resp.CVEs[i].Affected[:min(len(resp.CVEs[i].Affected), vulnerabilityDetailsPerRow)]
		for k := range resp.CVEs[i].Affected {
			a := &resp.CVEs[i].Affected[k]
			a.Workloads = a.Workloads[:min(len(a.Workloads), vulnerabilityDetailsPerRow)]
		}
	}
	if len(resp.Fixes) > limit {
		omitted, resp.Fixes = len(resp.Fixes)-limit, resp.Fixes[:limit]
	}
	for i := range resp.Fixes {
		resp.Fixes[i].Exposed = resp.Fixes[i].Exposed[:min(len(resp.Fixes[i].Exposed), vulnerabilityDetailsPerRow)]
		resp.Fixes[i].Affected = resp.Fixes[i].Affected[:min(len(resp.Fixes[i].Affected), vulnerabilityDetailsPerRow)]
		resp.Fixes[i].CVEs = resp.Fixes[i].CVEs[:min(len(resp.Fixes[i].CVEs), vulnerabilityDetailsPerRow)]
		for k := range resp.Fixes[i].Affected {
			a := &resp.Fixes[i].Affected[k]
			a.Workloads = a.Workloads[:min(len(a.Workloads), vulnerabilityDetailsPerRow)]
		}
	}
	if len(resp.Workloads) > limit {
		omitted, resp.Workloads = len(resp.Workloads)-limit, resp.Workloads[:limit]
	}
	if len(resp.Unscanned) > limit {
		resp.Coverage.UnscannedOmitted += len(resp.Unscanned) - limit
		resp.Unscanned = resp.Unscanned[:limit]
	}
	if len(resp.Clean) > limit {
		resp.Coverage.CleanOmitted += len(resp.Clean) - limit
		resp.Clean = resp.Clean[:limit]
	}
	for i := range resp.Clean {
		resp.Clean[i].Workloads = resp.Clean[i].Workloads[:min(len(resp.Clean[i].Workloads), vulnerabilityDetailsPerRow)]
		resp.Clean[i].Exposed = resp.Clean[i].Exposed[:min(len(resp.Clean[i].Exposed), vulnerabilityDetailsPerRow)]
	}
	if len(resp.CleanWorkloads) > limit {
		resp.Coverage.CleanOmitted += len(resp.CleanWorkloads) - limit
		resp.CleanWorkloads = resp.CleanWorkloads[:limit]
	}
	for i := range resp.Unscanned {
		resp.Unscanned[i].Workloads = resp.Unscanned[i].Workloads[:min(len(resp.Unscanned[i].Workloads), vulnerabilityDetailsPerRow)]
		resp.Unscanned[i].Exposed = resp.Unscanned[i].Exposed[:min(len(resp.Unscanned[i].Exposed), vulnerabilityDetailsPerRow)]
	}
	for i := range resp.Images {
		resp.Images[i].Workloads = resp.Images[i].Workloads[:min(len(resp.Images[i].Workloads), vulnerabilityDetailsPerRow)]
	}
	resp.KeepNamedRisks()
	resp.Coverage.RowsOmitted += omitted
	resp.PruneOwners()
	if c := resp.Coverage; c.RowsOmitted > 0 || c.CleanOmitted > 0 || c.UnscannedOmitted > 0 {
		resp.Coverage.Complete = false
	}
	return resp
}
