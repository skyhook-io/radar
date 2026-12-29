package tree

import (
	"math"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

type gitOpsStatus struct {
	Sync   string
	Health string
}

func parseArgoManagedResources(root *unstructured.Unstructured) []managedResource {
	raw, ok, _ := unstructured.NestedSlice(root.Object, "status", "resources")
	if !ok {
		return nil
	}
	out := make([]managedResource, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		kind := gitops.StringValue(m["kind"])
		name := gitops.StringValue(m["name"])
		if kind == "" || name == "" {
			continue
		}
		ref := ResourceRef{
			Group:     gitops.StringValue(m["group"]),
			Kind:      kind,
			Namespace: gitops.StringValue(m["namespace"]),
			Name:      name,
		}
		health := ""
		if hm, ok := m["health"].(map[string]any); ok {
			health = gitops.StringValue(hm["status"])
		}
		res := managedResource{
			Ref:    ref,
			Sync:   normalizeSync(gitops.StringValue(m["status"])),
			Health: normalizeHealth(health),
			Data: map[string]any{
				"hook":      gitops.StringValue(m["hook"]),
				"syncWave":  formatSyncWave(m["syncWave"]),
				"syncPhase": gitops.StringValue(m["syncPhase"]),
			},
		}
		if res.Health != "" {
			res.HealthSource = HealthSourceController
		}
		out = append(out, res)
	}
	return out
}

// formatSyncWave extracts Argo CD's status.resources[].syncWave, which is an
// int64 in the CRD (decoded as int64 by client-go or float64 by encoding/json)
// and occasionally written as a string in synthetic inputs.
func formatSyncWave(v any) string {
	switch val := v.(type) {
	case int64:
		return strconv.FormatInt(val, 10)
	case int:
		return strconv.Itoa(val)
	case float64:
		if !math.IsNaN(val) && !math.IsInf(val, 0) && val >= math.MinInt32 && val <= math.MaxInt32 && math.Trunc(val) == val {
			return strconv.FormatInt(int64(val), 10)
		}
		return ""
	case string:
		return strings.TrimSpace(val)
	default:
		return ""
	}
}

// argoHealthMode reads where the Application keeps per-resource health.
// Argo writes status.resourceHealthSource only in appTree mode; the inline
// mode is its zero value. Only the explicit field decides — "some entry has
// health" is not evidence of inline mode, since a kind without a health
// check has no health in either mode.
func argoHealthMode(root *unstructured.Unstructured) HealthMode {
	src, _, _ := unstructured.NestedString(root.Object, "status", "resourceHealthSource")
	if strings.EqualFold(strings.TrimSpace(src), string(HealthModeAppTree)) {
		return HealthModeAppTree
	}
	return HealthModeInline
}

func parseFluxManagedResources(root *unstructured.Unstructured) []managedResource {
	raw, ok, _ := unstructured.NestedSlice(root.Object, "status", "inventory", "entries")
	if !ok {
		return nil
	}
	out := make([]managedResource, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		ref, ok := parseFluxInventoryID(gitops.StringValue(m["id"]))
		if ok {
			out = append(out, managedResource{Ref: ref, Data: map[string]any{"version": gitops.StringValue(m["v"])}})
		}
	}
	return out
}

// alignManagedScope drops a namespace recorded for an object whose kind is
// cluster-scoped. Charts often stamp the release namespace on every object,
// ClusterRoles included, and helm-controller records it; the object has none,
// so the recorded ref would match nothing live. Scope comes from the catalog
// as ownership reads it; with a nil catalog only built-in kinds are aligned.
// A kind whose scope Radar can't tell keeps what was recorded.
func alignManagedScope(managed []managedResource, catalog *ownership.Catalog) {
	for i := range managed {
		ref := &managed[i].Ref
		if ref.Namespace == "" {
			continue
		}
		gk := resourceid.GroupKind{Group: ref.Group, Kind: ref.Kind}
		var namespaced, known bool
		if catalog != nil {
			namespaced, known = catalog.Scope(gk)
		} else if b, builtin := resourceid.BuiltinForKind(gk.Kind); builtin && b.Group == gk.Group {
			namespaced, known = b.Namespaced, true
		}
		if known {
			ref.Namespace = gitops.MemberNamespace(namespaced, ref.Namespace, "")
		}
	}
}

func parseFluxInventoryID(id string) (ResourceRef, bool) {
	group, kind, namespace, name, ok := gitops.ParseFluxInventoryID(id)
	if !ok {
		return ResourceRef{}, false
	}
	return ResourceRef{Group: group, Kind: kind, Namespace: namespace, Name: name}, true
}

func rootStatus(root *unstructured.Unstructured, tool Tool) gitOpsStatus {
	if tool == ToolArgoCD {
		sync, _, _ := unstructured.NestedString(root.Object, "status", "sync", "status")
		health, _, _ := unstructured.NestedString(root.Object, "status", "health", "status")
		return gitOpsStatus{Sync: normalizeSync(sync), Health: normalizeHealth(health)}
	}
	st := gitops.FluxStatus(root)
	return gitOpsStatus{Sync: st.Sync, Health: st.Health}
}

func normalizeSync(status string) string {
	switch status {
	case "Synced", "OutOfSync", "Reconciling":
		return status
	case "":
		return ""
	default:
		return "Unknown"
	}
}

// NormalizeHealth maps a controller-reported health string onto the
// vocabulary Node.Health carries; anything else becomes Unknown.
func NormalizeHealth(status string) string { return normalizeHealth(status) }

func normalizeHealth(status string) string {
	switch status {
	case "Healthy", "Progressing", "Degraded", "Suspended", "Missing", "Unknown":
		return status
	case "":
		return ""
	default:
		return "Unknown"
	}
}
