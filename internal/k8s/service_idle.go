package k8s

import (
	"slices"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/pkg/configrefs"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// IdleServiceBackend explains a Service that selects no pods: no node matches
// the DaemonSets behind it, and no other workload could back it.
type IdleServiceBackend struct {
	DaemonSets []*appsv1.DaemonSet
	// InUse reports that something sends the Service traffic, or that Radar
	// can't read one of the kinds that could. Having no endpoints fails those
	// requests whatever the reason.
	InUse bool
}

// IdleBackendForService returns nil when the Service selects any pod, or when
// the reason it selects none can't be established.
func IdleBackendForService(cache *ResourceCache, svc *corev1.Service) *IdleServiceBackend {
	if cache == nil || svc == nil || len(svc.Spec.Selector) == 0 || svc.Spec.Type == corev1.ServiceTypeExternalName ||
		cache.Pods() == nil {
		return nil
	}
	// Most empty Services have no such DaemonSet; skip the wider scan for them.
	if idle, _, _ := matchingDaemonSets(cache, svc); len(idle) == 0 {
		return nil
	}
	pods, err := cache.Pods().Pods(svc.Namespace).List(labels.SelectorFromSet(svc.Spec.Selector))
	if err != nil || len(pods) > 0 {
		return nil
	}
	return idleServiceBackend(cache, svc, scanBackingWorkloads(cache, svc))
}

func idleServiceBackend(cache *ResourceCache, svc *corev1.Service, scan backingWorkloadScan) *IdleServiceBackend {
	if len(scan.idleDaemonSets) == 0 || !cache.KindCoversNamespace("pods", svc.Namespace) {
		return nil
	}
	return &IdleServiceBackend{DaemonSets: scan.idleDaemonSets, InUse: serviceReceivesTraffic(cache, svc)}
}

// matchingDaemonSets splits the DaemonSets the Service selects. unsettled means
// one is being deleted or has a status its controller hasn't refreshed.
func matchingDaemonSets(cache *ResourceCache, svc *corev1.Service) (idle []*appsv1.DaemonSet, wantPods, unsettled bool) {
	lister := cache.DaemonSets()
	if lister == nil {
		return nil, false, false
	}
	sel := labels.SelectorFromSet(svc.Spec.Selector)
	daemonSets, _ := lister.DaemonSets(svc.Namespace).List(labels.Everything())
	for _, ds := range daemonSets {
		switch {
		case !sel.Matches(labels.Set(ds.Spec.Template.Labels)):
		case ds.Status.DesiredNumberScheduled > 0:
			wantPods = true
		case ds.DeletionTimestamp != nil || !health.DaemonSetMatchesNoNode(ds):
			unsettled = true
		default:
			idle = append(idle, ds)
		}
	}
	return idle, wantPods, unsettled
}

var routeKinds = []struct {
	group    string
	kinds    []string
	backends func(*unstructured.Unstructured) []configrefs.PathRef
}{
	{"gateway.networking.k8s.io", gatewayRouteKinds, configrefs.GatewayRouteBackendServices},
	{configrefs.TraefikGroup, []string{"IngressRoute", "IngressRouteTCP", "IngressRouteUDP"}, configrefs.TraefikBackendReferences},
	{configrefs.TraefikLegacyGroup, []string{"IngressRoute", "IngressRouteTCP", "IngressRouteUDP"}, configrefs.TraefikBackendReferences},
	{"projectcontour.io", []string{"HTTPProxy"}, configrefs.ContourBackendReferences},
}

// serviceReceivesTraffic looks for a known sender: the Service's own external
// address, an Ingress or route, or an admission webhook. A served kind Radar
// hasn't read, or may not, counts as one. In-cluster clients that call the
// Service by name are not visible here.
func serviceReceivesTraffic(cache *ResourceCache, svc *corev1.Service) bool {
	if svc.Spec.Type == corev1.ServiceTypeLoadBalancer || svc.Spec.Type == corev1.ServiceTypeNodePort || len(svc.Spec.ExternalIPs) > 0 {
		return true
	}
	target := resourceid.Ref{Kind: "Service", Namespace: svc.Namespace, Name: svc.Name}
	isTarget := func(ref configrefs.PathRef) bool { return ref.Ref == target }
	lister := cache.Ingresses()
	if lister == nil || !cache.KindCoversNamespace("ingresses", svc.Namespace) {
		return true
	}
	ingresses, _ := lister.Ingresses(svc.Namespace).List(labels.Everything())
	for _, ing := range ingresses {
		if slices.ContainsFunc(configrefs.IngressBackendServiceRefs(ing), isTarget) {
			return true
		}
	}

	conn := cache.connection()
	dynamic, discovery := conn.DynamicResourceCache(), conn.Discovery()
	if dynamic == nil || discovery == nil {
		return cache.CustomResourcesPendingWith(dynamic)
	}
	for _, family := range routeKinds {
		for _, kind := range family.kinds {
			gvr, ok := discovery.GetGVRWithGroup(kind, family.group)
			if !ok {
				continue
			}
			routes, err := dynamic.ListWatchedReadOnly(gvr)
			if err != nil || !dynamic.IsNamespaceSynced(gvr, svc.Namespace) {
				return true
			}
			for _, route := range routes {
				if slices.ContainsFunc(family.backends(route), isTarget) {
					return true
				}
			}
		}
	}
	for _, kind := range []string{"ValidatingWebhookConfiguration", "MutatingWebhookConfiguration"} {
		if gvr, ok := discovery.GetGVRWithGroup(kind, "admissionregistration.k8s.io"); ok && !dynamic.IsClusterWideSynced(gvr) {
			return true
		}
	}
	return slices.ContainsFunc(AdmissionWebhookServiceReferencesWatched(dynamic, discovery), func(ref AdmissionWebhookServiceReference) bool {
		return ref.ServiceNamespace == svc.Namespace && ref.ServiceName == svc.Name
	})
}
