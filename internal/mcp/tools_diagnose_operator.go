package mcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/configrefs"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Operator roots have no direct Pod count: each supported direct apps workload
// bundle reports its own membership and collection coverage. Root reconciliation
// and the all-kind child inventory are separate evidence.
type operatorDiagnoseResponse struct {
	Resource          any                              `json:"resource"`
	ResourceContext   *resourcecontext.ResourceContext `json:"resourceContext,omitempty"`
	RelatedIssues     []issues.Issue                   `json:"relatedIssues,omitempty"`
	Events            []aicontext.DeduplicatedEvent    `json:"events,omitempty"`
	EventsTotalGroups int                              `json:"eventsTotalGroups,omitempty"`
	EventsError       string                           `json:"eventsError,omitempty"`
	Warnings          []string                         `json:"warnings,omitempty"`
	DeclaredTarget    *resourceDiagnosisEntry          `json:"declaredTarget,omitempty"`
	// OwnedWorkloads contains at most three direct Deployment/StatefulSet/DaemonSet
	// bundles. Collection errors are not workload-health verdicts.
	OwnedWorkloads []resourceDiagnosisEntry `json:"ownedWorkloads,omitempty"`
	// OwnedWorkloadsTruncated marks bundles omitted by the three-workload cap,
	// not cache/access gaps; preserve Warnings and ResourceContext qualifiers.
	OwnedWorkloadsTruncated bool `json:"ownedWorkloadsTruncated,omitempty"`
}

type resourceDiagnosisEntry struct {
	Ref       resourcecontext.ContextRef `json:"ref"`
	Diagnosis *diagnoseResponse          `json:"diagnosis,omitempty"`
	// Error explains a collection failure or unsupported reference kind; it does not
	// establish that the referenced resource is unhealthy.
	Error string `json:"error,omitempty"`
}

func operatorDiagnoseTarget(kind string) (canonical, group, resource string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "canary", "canaries":
		return "Canary", "flagger.app", "canaries", true
	case "opentelemetrycollector", "opentelemetrycollectors":
		return "OpenTelemetryCollector", "opentelemetry.io", "opentelemetrycollectors", true
	}
	return "", "", "", false
}

func handleOperatorDiagnose(ctx context.Context, input diagnoseInput, kind, resource string) (*mcp.CallToolResult, any, error) {
	if _, err := parseLogsSince(input.Since); err != nil {
		return nil, nil, err
	}
	if !checkNamespaceAccess(ctx, input.Namespace) || !canReadInNamespace(ctx, input.Group, resource, input.Namespace, "get") {
		return nil, nil, fmt.Errorf("forbidden: cannot get %s.%s in namespace %q", resource, input.Group, input.Namespace)
	}
	cache, dynamic := k8s.GetResourceCache(), k8s.GetDynamicResourceCache()
	if cache == nil || dynamic == nil {
		return nil, nil, errNotConnected()
	}
	u, err := fetchMCPDynamicResource(ctx, cache, kind, input.Group, input.Namespace, input.Name)
	if err != nil {
		return nil, nil, err
	}
	root, ok := k8s.OwnershipObservation(u)
	if !ok || root.UID == "" {
		return nil, nil, fmt.Errorf("operator identity unavailable; retry diagnose")
	}
	minified, err := aicontext.Minify(u, aicontext.LevelDetail)
	if err != nil {
		return nil, nil, err
	}
	issueSummary, related, _ := computeMCPIssueContext(ctx, cache, input.Group, kind, input.Namespace, input.Name, true)
	children := k8s.OperatorChildrenForObject(k8s.BoundOrCurrent(ctx), u, func(c *ownership.Catalog) ownership.Access { return ownershipAccess(ctx, c) })
	rc := buildMCPResourceContextWithOperatorChildren(ctx, u, kind, input.Namespace, input.Name, resourcecontext.TierDiagnostic, k8s.FindStaleSecretEnvChecksForObject(ctx, cache, u), issueSummary, children, "")
	resp := operatorDiagnoseResponse{Resource: minified, ResourceContext: rc, RelatedIssues: related, Warnings: resourceContextWarnings(u, rc, "")}
	events, total, excluded, eventErr := fetchEventsForResource(cache, kind, input.Group, input.Namespace, input.Name, u.GetUID(), "", nil, 10)
	resp.Events, resp.EventsTotalGroups = events, total
	if eventErr != nil {
		resp.EventsError = eventErr.Error()
	}
	if excluded > 0 {
		resp.Warnings = append(resp.Warnings, earlierIncarnationEventsNote(excluded, false))
	}
	const inventoryFollowUp = "Follow listed references or use list_resources for apps Deployments, StatefulSets or DaemonSets in this namespace. Inspect selected candidates with get_resource/diagnose; these are leads, not exhaustive operator membership. Retry when inventories are loading; request access only when a denied read prevents the needed conclusion."
	if children == nil || children.Context == nil {
		resp.Warnings = append(resp.Warnings, "Owned resources could not be established; an empty runtime bundle is not proof there are no workloads. "+inventoryFollowUp)
	} else {
		for _, ref := range children.AppsWorkloads {
			if ref.Group != "apps" || ref.Kind != "Deployment" && ref.Kind != "StatefulSet" && ref.Kind != "DaemonSet" {
				continue
			}
			if len(resp.OwnedWorkloads) == 3 {
				resp.OwnedWorkloadsTruncated = true
				break
			}
			child := input
			child.Kind, child.Group, child.Namespace, child.Name = ref.Kind, ref.Group, ref.Namespace, ref.Name
			diagnosis, childErr := diagnoseWorkload(ctx, child, &root)
			entry := resourceDiagnosisEntry{Ref: ref, Diagnosis: diagnosis}
			if childErr != nil {
				entry.Error = boundDiagnoseMetricsError(childErr.Error())
			}
			resp.OwnedWorkloads = append(resp.OwnedWorkloads, entry)
		}
		if !children.AppsWorkloadsComplete {
			resp.Warnings = append(resp.Warnings, "Some workload inventories could not be checked; do not rule out other runtime workloads. "+inventoryFollowUp)
		}
	}
	if kind == "Canary" {
		if target, ok := configrefs.FlaggerTargetReference(u); ok {
			ref := resourcecontext.ContextRef{Group: target.Group, Kind: target.Kind, Namespace: target.Namespace, Name: target.Name}
			entry := &resourceDiagnosisEntry{Ref: ref}
			if target.Group == "apps" && (target.Kind == "Deployment" || target.Kind == "DaemonSet") {
				resource := normalizeDiagnoseKind(target.Kind)
				if !canReadInNamespace(ctx, target.Group, resource, target.Namespace, "get") {
					entry.Error = fmt.Sprintf("forbidden: this declared-target bundle requires get %s.%s in namespace %q. For namespace-visible cached evidence, call diagnose on this reference directly; live reads retain their own checks.", resource, target.Group, target.Namespace)
				} else {
					child := input
					child.Kind, child.Group, child.Namespace, child.Name = target.Kind, target.Group, target.Namespace, target.Name
					entry.Diagnosis, err = diagnoseWorkload(ctx, child, nil)
					if err != nil {
						entry.Error = boundDiagnoseMetricsError(err.Error())
					}
				}
			} else {
				entry.Error = "Runtime bundles support apps Deployments and DaemonSets for declared targets. Read this reference with get_resource instead."
			}
			resp.DeclaredTarget = entry
		} else {
			targetKind, _, _ := unstructured.NestedString(u.Object, "spec", "targetRef", "kind")
			targetName, _, _ := unstructured.NestedString(u.Object, "spec", "targetRef", "name")
			if targetKind != "" && targetName != "" {
				resp.Warnings = append(resp.Warnings, "No declared-target bundle was collected for this target kind. Flagger uses a Deployment fallback for unrecognized kinds; inspect spec.targetRef and the controller's Events.")
			}
		}
	}
	// Refuse a mixed-cluster answer or one whose root was recreated while
	// collecting child evidence. The ownership session separately validates
	// its own cache snapshot before publishing the child references.
	if k8s.GetResourceCache() != cache || k8s.GetDynamicResourceCache() != dynamic {
		return nil, nil, fmt.Errorf("connection changed while collecting operator evidence; retry diagnose")
	}
	discovery := k8s.GetResourceDiscovery()
	if discovery == nil {
		return nil, nil, fmt.Errorf("resource discovery unavailable; retry diagnose")
	}
	gvr, known := discovery.GetGVRWithGroup(kind, input.Group)
	if !known {
		return nil, nil, fmt.Errorf("operator inventory unavailable; retry diagnose")
	}
	current, found, readable := dynamic.ReadableObject(gvr, input.Namespace, input.Name)
	if !readable || !found || current.GetUID() != root.UID {
		return nil, nil, fmt.Errorf("operator identity changed or its inventory is unavailable; retry diagnose")
	}
	return toJSONResult(resp)
}

func ownedByOperator(obj runtime.Object, root ownership.Observation) bool {
	m, ok := obj.(metav1.Object)
	if !ok || m.GetNamespace() != root.Ref.Namespace {
		return false
	}
	for _, owner := range m.GetOwnerReferences() {
		gk := schema.FromAPIVersionAndKind(owner.APIVersion, owner.Kind).GroupKind()
		if owner.UID == root.UID && owner.Name == root.Ref.Name && gk.Group == root.Ref.Group && gk.Kind == root.Ref.Kind && owner.Controller != nil && *owner.Controller {
			return true
		}
	}
	return false
}
