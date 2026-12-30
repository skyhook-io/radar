package mcp

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/configrefs"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/rightsizing"
)

const (
	vpaKind  = "VerticalPodAutoscaler"
	vpaGroup = "autoscaling.k8s.io"
	// VPAs are a second opinion: a slow read of them must not hold the answer.
	rightsizingVPABudget = 5 * time.Second
)

type rightsizingVPA struct {
	Name       string `json:"name"`
	UpdateMode string `json:"updateMode,omitempty"`
	// Every mode but Off sets requests on Pods, and so does an unset one.
	CanSetPodRequests bool `json:"canSetPodRequests"`
}

// attachRightsizingVPAs adds the VPAs that target the returned workloads, read
// as the caller. A scan is shared between callers, so they never join it.
func attachRightsizingVPAs(ctx context.Context, out *rightsizingResponse) {
	if len(out.Workloads) == 0 {
		return
	}
	namespaces := make([]string, 0, len(out.Workloads))
	for _, workload := range out.Workloads {
		namespaces = append(namespaces, workload.Namespace)
	}
	slices.Sort(namespaces)
	vpas, gaps := readRightsizingVPAs(ctx, slices.Compact(namespaces))

	byTarget := map[resourceid.Ref][]*unstructured.Unstructured{}
	for _, vpa := range vpas {
		if target, ok := configrefs.VPATarget(vpa); ok {
			byTarget[target.Ref] = append(byTarget[target.Ref], vpa)
		}
	}
	found, updating, unread := false, false, false
	for i := range out.Workloads {
		workload := &out.Workloads[i]
		if code, ok := gaps[workload.Namespace]; ok {
			workload.VPAGap, unread = &resourceapi.Gap{Code: code}, true
		}
		matches := byTarget[resourceid.Ref{Group: "apps", Kind: k8s.CanonicalWorkloadKind(workload.Kind), Namespace: workload.Namespace, Name: workload.Name}]
		for _, vpa := range matches {
			mode, _, _ := unstructured.NestedString(vpa.Object, "spec", "updatePolicy", "updateMode")
			workload.VPAs = append(workload.VPAs, rightsizingVPA{Name: vpa.GetName(), UpdateMode: mode, CanSetPodRequests: mode != "Off"})
			found, updating = true, updating || mode != "Off"
		}
		slices.SortFunc(workload.VPAs, func(a, b rightsizingVPA) int { return cmp.Compare(a.Name, b.Name) })
		// VPA itself treats several on one workload as a conflict, so no target is picked.
		if len(matches) == 1 {
			setVPATargets(workload.Rows, matches[0])
		}
	}
	if found {
		out.Guidance = append(out.Guidance, "vpas names the VerticalPodAutoscalers that target a workload, and vpaTarget is the VPA's own recommendation for that container. It is a second opinion built from different history and percentiles: it does not change recommendedRequest, and a difference between them is not an error. With several vpas on one workload no vpaTarget is shown, because they conflict. VPAs are read when you call, so they can be newer than evaluatedAt.")
	}
	if updating {
		out.Guidance = append(out.Guidance, "A VPA with canSetPodRequests=true can set other requests on Pods than the workload declares, so changing the workload's requests may not change what its Pods run with. Check the VPA first.")
	}
	if unread {
		out.Guidance = append(out.Guidance, "vpaGap on a workload means Radar couldn't read VerticalPodAutoscalers in its namespace, so one may still target it.")
	}
}

// readRightsizingVPAs reads the VPAs of namespaces with the caller's own
// access, and says why for each namespace it couldn't read. A cluster that
// doesn't serve VPAs has none, which is not a gap.
func readRightsizingVPAs(ctx context.Context, namespaces []string) ([]*unstructured.Unstructured, map[string]readreason.Code) {
	readCtx, cancel := context.WithTimeout(ctx, rightsizingVPABudget)
	defer cancel()
	list, err := listRightsizingVPAs(readCtx, namespaces)
	gaps := list.gaps
	if err != nil {
		if code, _ := readErrorCodeOf(err); code == readreason.KindUnknown {
			return nil, nil
		}
		gaps = gapSet{}
		if !gaps.absorb(err, namespaces) {
			gaps.add(readreason.ReadError, err, namespaces...)
		}
	}
	unread := map[string]readreason.Code{}
	for _, code := range gaps.codes() {
		for _, namespace := range gaps.namespaces[code] {
			if _, ok := unread[namespace]; !ok {
				unread[namespace] = code
			}
		}
	}
	return list.items, unread
}

func listRightsizingVPAs(ctx context.Context, namespaces []string) (dynamicList, error) {
	conn := k8s.BoundOrCurrent(ctx)
	if conn.Discovery() == nil {
		return dynamicList{}, errDynamicUnavailable(vpaKind, k8s.ErrDynamicNotReady)
	}
	// Discovery takes no context, so a slow refresh finishes on its own.
	refreshed := make(chan struct{})
	go func() {
		defer close(refreshed)
		refreshDiscoveryForKind(conn, vpaKind, vpaGroup)
	}()
	select {
	case <-refreshed:
	case <-ctx.Done():
		return dynamicList{}, ctx.Err()
	}
	gvr, served := discoveredGVR(conn, vpaKind, vpaGroup)
	if !served {
		return dynamicList{}, errKindUnknown(conn, vpaKind, vpaGroup, nil)
	}
	readable, gaps, err := narrowByExactAccess(ctx, namespaces, gvr.Group, gvr.Resource, "list")
	if err != nil {
		return dynamicList{}, err
	}
	// Named, so a namespace Radar doesn't collect is a gap, not a narrower scope.
	target := readTarget{namespaces: namespaces, explicit: true}
	return readDynamicList(ctx, currentReadCache(conn), vpaKind, vpaGroup, target, readable, gaps, false, true, "")
}

// setVPATargets puts the VPA's target on each row, in the units of the row's
// observed usage.
func setVPATargets(rows []rightsizingRowDTO, vpa *unstructured.Unstructured) {
	recommendations, _, _ := unstructured.NestedSlice(vpa.Object, "status", "recommendation", "containerRecommendations")
	for _, raw := range recommendations {
		recommendation, _ := raw.(map[string]any)
		container, _, _ := unstructured.NestedString(recommendation, "containerName")
		targets, _, _ := unstructured.NestedMap(recommendation, "target")
		for i := range rows {
			if rows[i].Container != container {
				continue
			}
			// The CRD allows a bare number as well as a string.
			if quantity, err := resource.ParseQuantity(fmt.Sprint(targets[rows[i].Resource])); err == nil {
				rows[i].VPATarget = rightsizing.FormatObservedValue(quantity.AsApproximateFloat64(), rows[i].Resource)
			}
		}
	}
}
