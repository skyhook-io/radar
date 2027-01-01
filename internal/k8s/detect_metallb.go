package k8s

import (
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/issuesapi"
)

var metalLBPoolGVR = schema.GroupVersionResource{Group: "metallb.io", Version: "v1beta1", Resource: "ipaddresspools"}

const (
	metalLBCheckEvents = "Check the Service's events for an allocation error, then the MetalLB controller's logs."
	metalLBFreeAddress = "Add addresses to a pool, or free one by removing a Service that uses it."
	metalLBOtherLB     = " If another load-balancer controller handles this Service, check that one instead."
)

// isMetalLBAnnouncementStatus matches the kinds holding one object per Service
// and node, which the Service page lists for its own Service.
func isMetalLBAnnouncementStatus(gvr schema.GroupVersionResource) bool {
	return gvr.Group == metalLBPoolGVR.Group && (gvr.Resource == "servicel2statuses" || gvr.Resource == "servicebgpstatuses")
}

// metalLBPools are the IPAddressPools in every namespace, and whether that is
// all of them. MetalLB pools are found by name alone, so a partial view can't
// say that one is missing or that every one is full.
type metalLBPools struct {
	items    []*unstructured.Unstructured
	complete bool
}

func watchedMetalLBPools(cache *ResourceCache, scope *DetectScope) metalLBPools {
	return scope.get("metallb-pools", func() any {
		dynamic := cache.connection().DynamicResourceCache()
		if dynamic == nil || !dynamic.IsClusterWideSynced(metalLBPoolGVR) {
			return metalLBPools{}
		}
		items, err := dynamic.ListWatchedReadOnly(metalLBPoolGVR)
		return metalLBPools{items: items, complete: err == nil}
	}).(metalLBPools)
}

// metalLBAnnotation reads a MetalLB annotation as MetalLB does: the current
// name wins whenever it is present, even when empty.
func metalLBAnnotation(svc *corev1.Service, name string) string {
	if v, ok := svc.Annotations["metallb.io/"+name]; ok {
		return v
	}
	return svc.Annotations["metallb.universe.tf/"+name]
}

// explainMetalLBPending replaces the generic text of a pending LoadBalancer
// finding when MetalLB is what should assign the address. It names a pool as
// missing or full only when MetalLB's own counters show it, and only to a
// caller with access to the pools it read.
func explainMetalLBPending(det *Detection, svc *corev1.Service, pools metalLBPools) {
	requested := metalLBAnnotation(svc, "address-pool")
	requestedIPs := metalLBAnnotation(svc, "loadBalancerIPs")
	if requested == "" && requestedIPs == "" {
		// A class can name any controller, and which one MetalLB serves is a
		// flag on its Deployment.
		if svc.Spec.LoadBalancerClass != nil || len(pools.items) == 0 && !pools.complete {
			return
		}
	}

	if requested != "" {
		det.Message = fmt.Sprintf("Service requests MetalLB pool %q but has no assigned address", requested)
	}
	generic := issuesapi.DegradedFinding{Message: det.Message, Action: metalLBCheckEvents, KeepSubjectOnset: true}
	if requested == "" && requestedIPs == "" {
		generic.Action = "Check the Service's events and the load-balancer controller's logs for an allocation error."
	}
	det.Action = generic.Action

	claim := func(namespace, message, action string) {
		det.Message, det.Action = message, action
		det.RequiredReads = []issuesapi.EvidenceRead{{Group: metalLBPoolGVR.Group, Resource: metalLBPoolGVR.Resource, Namespace: namespace, Verb: "list"}}
		det.Degraded = &generic
	}

	// A requested address fails for reasons the pool counters don't show.
	if !pools.complete || requestedIPs != "" || svc.Spec.LoadBalancerIP != "" {
		return
	}

	if requested != "" {
		var named []*unstructured.Unstructured
		for _, pool := range pools.items {
			if pool.GetName() == requested {
				named = append(named, pool)
			}
		}
		switch len(named) {
		case 0:
			claim("", fmt.Sprintf("Service requests MetalLB pool %q, which doesn't exist", requested),
				fmt.Sprintf("Create an IPAddressPool named %q in MetalLB's namespace, or change the Service's address-pool annotation.", requested))
		case 1:
			switch missing, state := metalLBPoolShortage(named[0], svc); state {
			case metalLBPoolFull:
				claim(named[0].GetNamespace(), fmt.Sprintf("Service requests MetalLB pool %q, which has no free %s addresses", requested, missing),
					"Add addresses to the pool, free one by removing a Service that uses it, or request another pool.")
			case metalLBPoolWithoutFamily:
				claim(named[0].GetNamespace(), fmt.Sprintf("Service requests MetalLB pool %q, which has no %s addresses", requested, missing),
					"Check the pool's address ranges, and MetalLB's ConfigurationStates in case it rejected them, or request another pool.")
			}
		}
		return
	}

	if len(pools.items) == 0 {
		claim("", "Service has no assigned address, and MetalLB has no address pools",
			"Create an IPAddressPool in MetalLB's namespace."+metalLBOtherLB)
		return
	}

	var full []string
	for _, pool := range pools.items {
		if auto, found, _ := unstructured.NestedBool(pool.Object, "spec", "autoAssign"); found && !auto {
			continue
		}
		// A pool reserved for some Services counts too: when it is also full,
		// whether it applies to this one makes no difference.
		if _, state := metalLBPoolShortage(pool, svc); state != metalLBPoolFull {
			return
		}
		full = append(full, pool.GetName())
	}
	if len(full) == 0 {
		claim("", "Service has no assigned address, and no MetalLB pool assigns addresses automatically",
			"Request a pool with the metallb.io/address-pool annotation, or turn on auto assign for one."+metalLBOtherLB)
		return
	}
	slices.Sort(full)
	names := strings.Join(full[:min(len(full), 3)], ", ")
	if more := len(full) - 3; more > 0 {
		names += fmt.Sprintf(" and %d more", more)
	}
	claim("", "Service has no assigned address, and every MetalLB pool that assigns addresses automatically is full: "+names, metalLBFreeAddress+metalLBOtherLB)
}

type metalLBPoolState int

const (
	// metalLBPoolUsable: the pool has what the Service needs, or MetalLB
	// hasn't reported its counters, so nothing can be said against it.
	metalLBPoolUsable metalLBPoolState = iota
	metalLBPoolFull
	metalLBPoolWithoutFamily
)

// metalLBPoolShortage reports the IP families of svc that pool can't provide.
// A Service that requires both families needs both; any other gets an address
// from whichever family has one.
func metalLBPoolShortage(pool *unstructured.Unstructured, svc *corev1.Service) (string, metalLBPoolState) {
	var missing []string
	state := metalLBPoolWithoutFamily
	for _, family := range svc.Spec.IPFamilies {
		assigned, hasAssigned, err1 := unstructured.NestedInt64(pool.Object, "status", "assigned"+string(family))
		available, hasAvailable, err2 := unstructured.NestedInt64(pool.Object, "status", "available"+string(family))
		if !hasAssigned || !hasAvailable || err1 != nil || err2 != nil {
			return "", metalLBPoolUsable
		}
		if available > 0 {
			continue
		}
		missing = append(missing, string(family))
		if assigned > 0 {
			state = metalLBPoolFull
		}
	}
	needsAll := svc.Spec.IPFamilyPolicy != nil && *svc.Spec.IPFamilyPolicy == corev1.IPFamilyPolicyRequireDualStack
	if len(missing) == 0 || !needsAll && len(missing) < len(svc.Spec.IPFamilies) {
		return "", metalLBPoolUsable
	}
	return strings.Join(missing, " or "), state
}
