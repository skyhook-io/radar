package k8s

import (
	"slices"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/pkg/configrefs"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// IdleServiceBackend explains a Service that selects no pods: no node matches
// the DaemonSets behind it, and no other workload could back it.
type IdleServiceBackend struct {
	DaemonSets []*appsv1.DaemonSet
	// InUse reports that something sends the Service traffic, so having no
	// endpoints fails those requests whatever the reason.
	InUse bool
}

// IdleBackendForService returns nil when the Service selects any pod, or when
// the reason it selects none can't be established.
func IdleBackendForService(cache *ResourceCache, svc *corev1.Service) *IdleServiceBackend {
	if cache == nil || svc == nil || len(svc.Spec.Selector) == 0 || svc.Spec.Type == corev1.ServiceTypeExternalName ||
		cache.Pods() == nil || !cache.KindCoversNamespace("pods", svc.Namespace) {
		return nil
	}
	pods, err := cache.Pods().Pods(svc.Namespace).List(labels.SelectorFromSet(svc.Spec.Selector))
	if err != nil || len(pods) > 0 {
		return nil
	}
	return idleServiceBackend(cache, svc, scanBackingWorkloads(cache, svc))
}

func idleServiceBackend(cache *ResourceCache, svc *corev1.Service, scan backingWorkloadScan) *IdleServiceBackend {
	if len(scan.idleDaemonSets) == 0 {
		return nil
	}
	return &IdleServiceBackend{DaemonSets: scan.idleDaemonSets, InUse: serviceReceivesTraffic(cache, svc)}
}

// serviceReceivesTraffic reports a known sender: the Service's own external
// address, an Ingress or Gateway API route, or a fail-closed admission webhook.
// In-cluster clients that call the Service by name are not visible here.
func serviceReceivesTraffic(cache *ResourceCache, svc *corev1.Service) bool {
	if svc.Spec.Type == corev1.ServiceTypeLoadBalancer || svc.Spec.Type == corev1.ServiceTypeNodePort || len(svc.Spec.ExternalIPs) > 0 {
		return true
	}
	target := resourceid.Ref{Kind: "Service", Namespace: svc.Namespace, Name: svc.Name}
	if lister := cache.Ingresses(); lister != nil {
		ingresses, _ := lister.Ingresses(svc.Namespace).List(labels.Everything())
		for _, ing := range ingresses {
			if slices.ContainsFunc(configrefs.IngressBackendServiceRefs(ing), func(ref configrefs.PathRef) bool { return ref.Ref == target }) {
				return true
			}
		}
	}

	conn := cache.connection()
	dynamic, discovery := conn.DynamicResourceCache(), conn.Discovery()
	if dynamic == nil || discovery == nil {
		return false
	}
	for _, kind := range gatewayRouteKinds {
		gvr, ok := discovery.GetGVRWithGroup(kind, "gateway.networking.k8s.io")
		if !ok {
			continue
		}
		routes, _ := dynamic.ListWatchedReadOnly(gvr)
		for _, route := range routes {
			found := false
			configrefs.VisitGatewayRouteBackendServices(route, func(ref configrefs.PathRef) { found = found || ref.Ref == target })
			if found {
				return true
			}
		}
	}
	return slices.ContainsFunc(AdmissionWebhookServiceReferencesWatched(dynamic, discovery), func(ref AdmissionWebhookServiceReference) bool {
		return ref.ServiceNamespace == svc.Namespace && ref.ServiceName == svc.Name && ref.FailurePolicy == "Fail"
	})
}
