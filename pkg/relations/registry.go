package relations

import "sync/atomic"

// Families are every declared-reference family, with Istio's hosts resolved
// in istioDomain (configrefs.IstioServiceDomain).
func Families(istioDomain string) []*Family {
	return FamiliesIn(func() string { return istioDomain })
}

// FamiliesIn is Families asking for Istio's domain as IstioServiceHostsIn
// does.
func FamiliesIn(istioDomain func() string) []*Family {
	return append(BuiltinFamiliesIn(istioDomain), CustomFamilies()...)
}

// BuiltinFamiliesIn is FamiliesIn without user-declared families, for answers
// that must not change when a user's rules do.
func BuiltinFamiliesIn(istioDomain func() string) []*Family {
	return []*Family{
		ConfigReferences, Storage, VolumeSnapshots, RestoredVolumeSnapshots, Reflections, SealedSecrets, FluxHelmOrigins, ArgoWorkflowCronWorkflows, ArgoPodWorkflows, StrimziNodePools,
		Autoscalers, KEDAAuthentication,
		IngressBackends, RolloutServices, GatewayParents, GatewayBackends, GatewayClasses,
		InferencePoolBackends, InferencePoolExtensions, InferenceObjectivePools,
		IstioGateways, IstioServiceHostsIn(istioDomain),
		TraefikBackends, TraefikRouteConfig, TraefikSecrets, GatewayTraefikMiddlewares, ContourBackends, ContourSecrets,
		KnativeEventDestinations, KnativeTriggerBrokers, KnativeRouteRevisions,
		CertificateSecrets, CertManagerIssuers, FluxSources, FluxDependsOn,
		NodeClasses, ClusterClasses, MachineNodes, PodPlacement, AnalysisRuns, ArgoWorkflowTemplates,
		KargoPipeline, KargoArgoCDApps,
	}
}

var customFamilies atomic.Pointer[[]*Family]

// SetCustomFamilies replaces the user-declared families (package custom)
// every later Families call returns after the built-in ones. An answer that
// reads the families more than once can see two sets while the rules change.
func SetCustomFamilies(families []*Family) {
	customFamilies.Store(&families)
}

// CustomFamilies are the user-declared families in effect.
func CustomFamilies() []*Family {
	if p := customFamilies.Load(); p != nil {
		return *p
	}
	return nil
}

// SelectorFamilies are every label-selector family.
func SelectorFamilies() []*SelectorFamily {
	return []*SelectorFamily{ServiceSelectors, DisruptionBudgets, NetworkPolicies, CalicoPolicies, CalicoStagedPolicies, Monitors, MetalLBAdvertisements}
}
