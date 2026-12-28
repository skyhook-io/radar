package issues

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/cnpg"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/timeutil"
)

const (
	clusterDNSContextRecentWindow = 30 * time.Minute
	maxDNSNamespaceSymptomScans   = 50
)

type coreDNSAccess struct {
	configMaps  bool
	deployments bool
	replicaSets bool
}

// CacheProvider adapts one connection's caches to the Provider interface.
type CacheProvider struct {
	conn      *k8s.Connection
	cache     *k8s.ResourceCache
	dynamic   *k8s.DynamicResourceCache
	discovery *k8s.ResourceDiscovery

	webhookRefsOnce      sync.Once
	webhookRefs          []k8s.AdmissionWebhookServiceReference
	chaosExperimentsOnce sync.Once
	chaosExperiments     []chaosExperiment
	podTemplateSources   podTemplateSources
	detectScope          *k8s.DetectScope
	schedulingNodes      func() []k8s.NodeFacts
	schedulingNodeRead   readreason.Code
}

// NewCacheProviderFor returns a Provider over conn's caches, or
// nil if the typed cache isn't ready (cluster connection still pending).
func NewCacheProviderFor(conn *k8s.Connection) *CacheProvider {
	cache := conn.ResourceCache()
	if cache == nil {
		return nil
	}
	return &CacheProvider{
		conn:        conn,
		cache:       cache,
		dynamic:     conn.DynamicResourceCache(),
		discovery:   conn.Discovery(),
		detectScope: k8s.NewDetectScope(),
	}
}

func (p *CacheProvider) CacheIdentity() (*k8s.ResourceCache, *k8s.DynamicResourceCache, *k8s.ResourceDiscovery) {
	if p == nil {
		return nil, nil, nil
	}
	return p.cache, p.dynamic, p.discovery
}

func (p *CacheProvider) DetectProblems(namespaces []string) []k8s.Detection {
	if len(namespaces) == 0 {
		return k8s.DetectProblemsInScope(p.cache, "", p.detectScope)
	}
	perNs := make([][]k8s.Detection, 0, len(namespaces))
	scope := p.detectScope
	if scope == nil {
		scope = k8s.NewDetectScope()
	}
	for _, ns := range namespaces {
		perNs = append(perNs, k8s.DetectProblemsInScope(p.cache, ns, scope))
	}
	return flattenNamespacedProblems(perNs)
}

func (p *CacheProvider) NodeCertificateReport(name string) *k8s.NodeCertificateReport {
	if p.cache != p.conn.ResourceCache() {
		return nil
	}
	return k8s.NodeCertificateReportFor(p.cache, p.detectScope, name)
}

func (p *CacheProvider) DetectDynamicTerminatingProblems(namespaces []string, canList func(group, resource, namespace string) bool) []k8s.Detection {
	return k8s.DetectDynamicTerminatingProblems(p.dynamic, p.discovery, namespaces, time.Now(), canList)
}

// DetectMissingRefs returns dangling-reference problems for all enabled
// source kinds in DetectMissingRefs plus dynamic webhook/Gateway checks. Same
// flattenNamespacedProblems shape as DetectProblems: cluster-scoped
// rows (ClusterRoleBinding etc.) only come back when namespaces==nil.
func (p *CacheProvider) DetectMissingRefs(namespaces []string) []k8s.Detection {
	if len(namespaces) == 0 {
		out := k8s.DetectMissingRefs(p.cache, "")
		out = append(out, k8s.DetectMissingWebhookRefs(p.cache, p.dynamic, p.discovery, "")...)
		out = append(out, k8s.DetectMissingGatewayRefs(p.cache, p.dynamic, p.discovery, "")...)
		out = append(out, k8s.DetectMissingCRDRefs(p.cache, p.dynamic, p.discovery, "")...)
		out = append(out, k8s.DetectLiveTraefikMissingRefs(p.cache, p.dynamic, p.discovery, "", nil)...)
		return out
	}
	perNs := make([][]k8s.Detection, 0, len(namespaces))
	scope := k8s.NewDetectScope()
	for _, ns := range namespaces {
		out := k8s.DetectMissingRefs(p.cache, ns)
		out = append(out, k8s.DetectMissingGatewayRefs(p.cache, p.dynamic, p.discovery, ns)...)
		out = append(out, k8s.DetectMissingCRDRefs(p.cache, p.dynamic, p.discovery, ns)...)
		out = append(out, k8s.DetectLiveTraefikMissingRefs(p.cache, p.dynamic, p.discovery, ns, scope)...)
		perNs = append(perNs, out)
	}
	// Webhook configs are cluster-scoped — namespace-bounded callers do
	// not see them, same convention DetectProblems uses for Node rows.
	return flattenNamespacedProblems(perNs)
}

// DetectScheduling fans the three scheduling detectors (bind-time,
// admission, post-bind) across namespaces. All rows are namespaced, so the
// flattenNamespacedProblems convention applies unchanged.
func (p *CacheProvider) DetectScheduling(namespaces []string) []k8s.Detection {
	scope := p.detectScope
	if scope == nil {
		scope = k8s.NewDetectScope()
	}
	detect := func(ns string) []k8s.Detection {
		out := k8s.DetectSchedulingProblemsInScope(p.cache, ns, p.schedulingNodes, scope)
		out = append(out, k8s.DetectAdmissionProblems(p.cache, ns)...)
		return out
	}
	if len(namespaces) == 0 {
		out := detect("")
		out = append(out, k8s.DetectPostBindProblems(p.cache, "")...)
		return out
	}
	perNs := make([][]k8s.Detection, 0, len(namespaces))
	for _, ns := range namespaces {
		perNs = append(perNs, detect(ns))
	}
	out := flattenNamespacedProblems(perNs)
	out = append(out, k8s.DetectPostBindProblemsForNamespaces(p.cache, namespaces)...)
	return out
}

func (p *CacheProvider) ReadSchedulingBlockerEvidence(ctx context.Context) {
	p.schedulingNodes = sync.OnceValue(func() []k8s.NodeFacts {
		facts, code := k8s.ReadSchedulingNodeFacts(ctx)
		p.schedulingNodeRead = code
		return facts
	})
}

func (p *CacheProvider) SchedulingNodeReadError() readreason.Code {
	return p.schedulingNodeRead
}

func (p *CacheProvider) DetectCAPIProblems(namespaces []string) []k8s.Detection {
	if p.dynamic == nil || p.discovery == nil {
		return nil
	}
	if len(namespaces) == 0 {
		return k8s.DetectCAPIProblems(p.dynamic, p.discovery, "")
	}
	perNs := make([][]k8s.Detection, 0, len(namespaces))
	for _, ns := range namespaces {
		perNs = append(perNs, k8s.DetectCAPIProblems(p.dynamic, p.discovery, ns))
	}
	return flattenNamespacedProblems(perNs)
}

func (p *CacheProvider) DetectGitOpsProblems(namespaces []string) []k8s.Detection {
	if p.dynamic == nil || p.discovery == nil {
		return nil
	}
	if len(namespaces) == 0 {
		return k8s.DetectGitOpsProblems(p.cache, p.dynamic, p.discovery, "")
	}
	perNs := make([][]k8s.Detection, 0, len(namespaces))
	for _, ns := range namespaces {
		perNs = append(perNs, k8s.DetectGitOpsProblems(p.cache, p.dynamic, p.discovery, ns))
	}
	return flattenNamespacedProblems(perNs)
}

func (p *CacheProvider) SelectedPodsForService(namespace, name string) []Ref {
	if p == nil || p.cache == nil || p.cache.Services() == nil || p.cache.Pods() == nil {
		return nil
	}
	svc, err := p.cache.Services().Services(namespace).Get(name)
	if err != nil || svc == nil || svc.Spec.Type == corev1.ServiceTypeExternalName || len(svc.Spec.Selector) == 0 {
		return nil
	}
	pods, err := p.cache.Pods().Pods(namespace).List(labels.SelectorFromSet(labels.Set(svc.Spec.Selector)))
	if err != nil {
		return nil
	}
	refs := make([]Ref, 0, len(pods))
	for _, pod := range pods {
		refs = append(refs, Ref{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name})
	}
	sortRefs(refs)
	return refs
}

func (p *CacheProvider) AdmissionWebhookRefsForService(namespace, name string) []AdmissionWebhookRef {
	if p == nil || namespace == "" || name == "" {
		return nil
	}
	var refs []AdmissionWebhookRef
	for _, ref := range p.admissionWebhookRefs() {
		if ref.ServiceNamespace != namespace || ref.ServiceName != name {
			continue
		}
		refs = append(refs, AdmissionWebhookRef{
			Configuration: Ref{
				Group: ref.ConfigurationGroup,
				Kind:  ref.ConfigurationKind,
				Name:  ref.ConfigurationName,
			},
			WebhookName:      ref.WebhookName,
			ServiceNamespace: ref.ServiceNamespace,
			ServiceName:      ref.ServiceName,
			FailurePolicy:    ref.FailurePolicy,
		})
	}
	return refs
}

func (p *CacheProvider) AdmissionWebhookRefsForConfiguration(group, kind, name string) []AdmissionWebhookRef {
	if p == nil || group == "" || kind == "" || name == "" {
		return nil
	}
	var refs []AdmissionWebhookRef
	for _, ref := range p.admissionWebhookRefs() {
		if ref.ConfigurationGroup != group || ref.ConfigurationKind != kind || ref.ConfigurationName != name {
			continue
		}
		refs = append(refs, AdmissionWebhookRef{
			Configuration:    Ref{Group: ref.ConfigurationGroup, Kind: ref.ConfigurationKind, Name: ref.ConfigurationName},
			WebhookName:      ref.WebhookName,
			ServiceNamespace: ref.ServiceNamespace,
			ServiceName:      ref.ServiceName,
			FailurePolicy:    ref.FailurePolicy,
		})
	}
	return refs
}

func (p *CacheProvider) admissionWebhookRefs() []k8s.AdmissionWebhookServiceReference {
	p.webhookRefsOnce.Do(func() {
		p.webhookRefs = k8s.AdmissionWebhookServiceReferencesWatched(p.dynamic, p.discovery)
	})
	return p.webhookRefs
}

func (p *CacheProvider) WorkloadBacksService(group, kind, namespace, name, serviceNamespace, serviceName string) bool {
	if p == nil || p.cache == nil || namespace == "" || namespace != serviceNamespace || name == "" {
		return false
	}
	svcLister := p.cache.Services()
	if svcLister == nil {
		return false
	}
	svc, err := svcLister.Services(serviceNamespace).Get(serviceName)
	if err != nil || svc == nil || len(svc.Spec.Selector) == 0 {
		return false
	}
	selector := labels.SelectorFromSet(labels.Set(svc.Spec.Selector))
	switch kind {
	case "Deployment":
		if group != "apps" || p.cache.Deployments() == nil {
			return false
		}
		workload, err := p.cache.Deployments().Deployments(namespace).Get(name)
		return err == nil && workload != nil && selector.Matches(labels.Set(workload.Spec.Template.Labels))
	case "ReplicaSet":
		if group != "apps" {
			return false
		}
		if p.cache.ReplicaSets() == nil {
			return false
		}
		workload, err := p.cache.ReplicaSets().ReplicaSets(namespace).Get(name)
		return err == nil && workload != nil && selector.Matches(labels.Set(workload.Spec.Template.Labels))
	case "StatefulSet":
		if group != "apps" || p.cache.StatefulSets() == nil {
			return false
		}
		workload, err := p.cache.StatefulSets().StatefulSets(namespace).Get(name)
		return err == nil && workload != nil && selector.Matches(labels.Set(workload.Spec.Template.Labels))
	case "DaemonSet":
		if group != "apps" || p.cache.DaemonSets() == nil {
			return false
		}
		workload, err := p.cache.DaemonSets().DaemonSets(namespace).Get(name)
		return err == nil && workload != nil && selector.Matches(labels.Set(workload.Spec.Template.Labels))
	default:
		if group == "apps" || group == "" || p.dynamic == nil || p.discovery == nil {
			return false
		}
		gvr, ok := p.discovery.GetGVRWithGroup(kind, group)
		if !ok || !p.dynamic.IsSynced(gvr) {
			return false
		}
		items, err := p.dynamic.ListWatched(gvr)
		if err != nil {
			return false
		}
		for _, workload := range items {
			if workload.GetNamespace() != namespace || workload.GetName() != name {
				continue
			}
			templateLabels, _, _ := unstructured.NestedStringMap(workload.Object, "spec", "template", "metadata", "labels")
			return selector.Matches(labels.Set(templateLabels))
		}
		return false
	}
}

// PodsOnNode returns every pod scheduled onto the named node (spec.nodeName).
// The caller intersects these against the request-scoped issue set, so a pod the
// user can't see contributes no link — RBAC/namespace scoping is preserved by the
// intersection, not by this lister.
func (p *CacheProvider) PodsOnNode(nodeName string) []Ref {
	if p == nil || p.cache == nil || p.cache.Pods() == nil || nodeName == "" {
		return nil
	}
	pods, err := p.cache.Pods().List(labels.Everything())
	if err != nil {
		return nil
	}
	refs := make([]Ref, 0)
	for _, pod := range pods {
		if pod.Spec.NodeName == nodeName {
			refs = append(refs, Ref{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name})
		}
	}
	sortRefs(refs)
	return refs
}

// JobController names the controller of a Job, such as the Argo Rollouts
// AnalysisRun that created it for a Job metric.
func (p *CacheProvider) JobController(namespace, name string) (Ref, bool) {
	if p == nil || p.cache == nil || p.cache.Jobs() == nil {
		return Ref{}, false
	}
	job, err := p.cache.Jobs().Jobs(namespace).Get(name)
	if err != nil {
		return Ref{}, false
	}
	owner := metav1.GetControllerOf(job)
	if owner == nil {
		return Ref{}, false
	}
	gv, err := schema.ParseGroupVersion(owner.APIVersion)
	if err != nil {
		return Ref{}, false
	}
	return Ref{Group: gv.Group, Kind: owner.Kind, Namespace: namespace, Name: owner.Name}, true
}

// PodsMountingPVC returns the pods that mount the named PersistentVolumeClaim
// (spec.volumes[].persistentVolumeClaim.claimName) — the declared edge from a
// PVC to the workloads it blocks. As with PodsOnNode, the caller intersects
// against the request-scoped issue set, so visibility is enforced there.
func (p *CacheProvider) PodsMountingPVC(namespace, pvcName string) []Ref {
	if p == nil || p.cache == nil || p.cache.Pods() == nil || namespace == "" || pvcName == "" {
		return nil
	}
	pods, err := p.cache.Pods().Pods(namespace).List(labels.Everything())
	if err != nil {
		return nil
	}
	refs := make([]Ref, 0)
	for _, pod := range pods {
		for _, v := range pod.Spec.Volumes {
			if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == pvcName {
				refs = append(refs, Ref{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name})
				break
			}
		}
	}
	sortRefs(refs)
	return refs
}

// PodsReferencingSecret returns the pods that reference the named Secret through
// any declared spec edge — volume (secret or projected), envFrom, env valueFrom,
// or imagePullSecrets — the same surfaces detect_missing_refs walks. The caller
// intersects against the request-scoped issue set, so visibility is enforced there.
func (p *CacheProvider) PodsReferencingSecret(namespace, secretName string) []Ref {
	if p == nil || p.cache == nil || p.cache.Pods() == nil || namespace == "" || secretName == "" {
		return nil
	}
	pods, err := p.cache.Pods().Pods(namespace).List(labels.Everything())
	if err != nil {
		return nil
	}
	var refs []Ref
	for _, pod := range pods {
		if podReferencesSecret(pod, secretName) {
			refs = append(refs, Ref{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name})
		}
	}
	sortRefs(refs)
	return refs
}

func podReferencesSecret(pod *corev1.Pod, secretName string) bool {
	for _, v := range pod.Spec.Volumes {
		if v.Secret != nil && v.Secret.SecretName == secretName {
			return true
		}
		if v.Projected != nil {
			for _, src := range v.Projected.Sources {
				if src.Secret != nil && src.Secret.Name == secretName {
					return true
				}
			}
		}
	}
	for _, ips := range pod.Spec.ImagePullSecrets {
		if ips.Name == secretName {
			return true
		}
	}
	containers := append([]corev1.Container(nil), pod.Spec.InitContainers...)
	containers = append(containers, pod.Spec.Containers...)
	for _, c := range containers {
		for _, ef := range c.EnvFrom {
			if ef.SecretRef != nil && ef.SecretRef.Name == secretName {
				return true
			}
		}
		for _, e := range c.Env {
			if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil && e.ValueFrom.SecretKeyRef.Name == secretName {
				return true
			}
		}
	}
	return false
}

// PodsDependingOnSecretProducer resolves a Secret-producing CR (cert-manager
// Certificate via spec.secretName, external-secrets ExternalSecret via
// spec.target.name defaulting to its own name, Bitnami SealedSecret which the
// controller forces to its own name) to the pods that reference the Secret it
// owns. The producer→Secret edge is declared in the CR spec and the Pod→Secret
// edge is declared in the pod spec, so the chain is structural. Returns nil when
// the CR can't be fetched or names no target.
func (p *CacheProvider) PodsDependingOnSecretProducer(group, kind, namespace, name string) (string, []Ref) {
	if p == nil || p.cache == nil || namespace == "" || name == "" {
		return "", nil
	}
	u, err := p.cache.GetDynamicWithGroup(k8s.WithConnection(context.Background(), p.conn), kind, namespace, name, group)
	if err != nil || u == nil {
		return "", nil
	}
	secretName := ""
	switch kind {
	case "Certificate":
		secretName, _, _ = unstructured.NestedString(u.Object, "spec", "secretName")
	case "ExternalSecret":
		secretName, _, _ = unstructured.NestedString(u.Object, "spec", "target", "name")
		if secretName == "" {
			secretName = name // ExternalSecret defaults the target Secret to its own name
		}
	case "SealedSecret":
		// The controller forces the produced Secret's name to the SealedSecret's
		// own name; spec.template.metadata.name is overwritten and does not name it.
		secretName = name
	}
	if secretName == "" {
		return "", nil
	}
	return secretName, p.PodsReferencingSecret(namespace, secretName)
}

func (p *CacheProvider) ChangeContextForIssue(i Issue) *issuesapi.ChangeContext {
	if p == nil || p.cache == nil {
		return nil
	}
	if i.Kind != "Deployment" || (i.Group != "" && i.Group != "apps") || i.Namespace == "" || i.Name == "" {
		return nil
	}
	return deploymentChangeContext(p.cache, i.Namespace, i.Name)
}

// ClusterContextForIssues surfaces cross-namespace cluster context (CoreDNS
// DNS rules and active Chaos Mesh experiments) alongside an issue query.
// canReadInNamespace gates disclosure by the concrete (group, resource, namespace)
// read. A nil predicate means no auth gate (local/no-auth), matching s.canRead /
// canReadInNamespace passthrough semantics.
func (p *CacheProvider) ClusterContextForIssues(namespaces []string, returnedIssues []Issue, canReadInNamespace func(group, resource, namespace string) bool) *issuesapi.ClusterContext {
	access := coreDNSAccess{configMaps: true, deployments: true, replicaSets: true}
	if canReadInNamespace != nil {
		access = coreDNSAccess{
			configMaps:  canReadInNamespace("", "configmaps", "kube-system"),
			deployments: canReadInNamespace("apps", "deployments", "kube-system"),
			replicaSets: canReadInNamespace("apps", "replicasets", "kube-system"),
		}
	}
	var dns *issuesapi.ClusterDNSContext
	if access.configMaps {
		dns = p.clusterDNSContext(namespaces, access)
	}
	chaos := p.clusterChaosContext(namespaces, returnedIssues, canReadInNamespace)
	if dns == nil && chaos == nil {
		return nil
	}
	return &issuesapi.ClusterContext{
		DNSConfig:   dns,
		ActiveChaos: chaos,
	}
}

func (p *CacheProvider) clusterDNSContext(namespaces []string, access coreDNSAccess) *issuesapi.ClusterDNSContext {
	if p == nil || p.cache == nil {
		return nil
	}
	rules, omitted := k8s.CoreDNSRuleExcerpts(p.cache)
	if len(rules) == 0 {
		return nil
	}
	signals := p.clusterDNSSignals(namespaces, access)
	if len(signals) == 0 {
		return nil
	}
	out := &issuesapi.ClusterDNSContext{
		Signals:      signals,
		OmittedRules: omitted,
		Hint:         "The CoreDNS ConfigMap has rewrite or template rules. Compare them with the name that fails before attributing DNS or service-resolution symptoms only to application workloads.",
	}
	for _, r := range rules {
		out.Rules = append(out.Rules, issuesapi.ClusterDNSRule{
			Kind:      "ConfigMap",
			Namespace: r.Namespace,
			Name:      r.Name,
			Key:       r.Key,
			Line:      r.Line,
			Text:      r.Text,
			Truncated: r.Truncated,
		})
	}
	return out
}

func (p *CacheProvider) clusterDNSSignals(namespaces []string, access coreDNSAccess) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		if s == "" || seen[s] || len(out) >= 6 {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	if access.deployments && access.replicaSets {
		add(p.coreDNSDeploymentRolloutSignal())
	}
	if access.configMaps {
		add(p.observedCoreDNSConfigMapChangeSignal())
	}
	for _, s := range p.namespaceDNSSymptomSignals(namespaces) {
		add(s)
	}
	return out
}

func (p *CacheProvider) coreDNSDeploymentRolloutSignal() string {
	if p.cache == nil || p.cache.Deployments() == nil || p.cache.ReplicaSets() == nil {
		return ""
	}
	deps, err := p.cache.Deployments().Deployments("kube-system").List(labels.Everything())
	if err != nil {
		return ""
	}
	for _, d := range deps {
		if d == nil || !isCoreDNSNameOrLabels(d.Name, d.Labels) {
			continue
		}
		if sig := deploymentRolloutSignal(p.cache, d, clusterDNSContextRecentWindow); sig != "" {
			return sig
		}
	}
	return ""
}

func (p *CacheProvider) namespaceDNSSymptomSignals(namespaces []string) []string {
	if p == nil || p.cache == nil || p.cache.Events() == nil {
		return nil
	}
	if len(namespaces) == 0 {
		namespaces = p.namespacesForDNSSymptomScan()
	}
	var out []string
	checkNamespace := func(ns string) {
		found := false
		if err := p.cache.ForEachEvent(ns, func(ev k8score.EventView) bool {
			if ev.Type() != corev1.EventTypeWarning {
				return true
			}
			if textContainsDNSSymptom(ev.Reason() + " " + ev.Message()) {
				found = true
				return false
			}
			return true
		}); err != nil {
			return
		}
		if found {
			out = append(out, fmt.Sprintf("Warning events in namespace %s contain DNS resolution failures", ns))
		}
	}
	for _, ns := range namespaces {
		if ns != "" {
			checkNamespace(ns)
		}
		if len(out) >= 3 {
			break
		}
	}
	return out
}

func (p *CacheProvider) namespacesForDNSSymptomScan() []string {
	if p == nil || p.cache == nil || p.cache.Namespaces() == nil {
		return nil
	}
	items, err := p.cache.Namespaces().List(labels.Everything())
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(items))
	for _, ns := range items {
		if ns == nil || !dnsSymptomNamespace(ns.Name) {
			continue
		}
		names = append(names, ns.Name)
	}
	sort.Strings(names)
	if len(names) > maxDNSNamespaceSymptomScans {
		names = names[:maxDNSNamespaceSymptomScans]
	}
	return names
}

func dnsSymptomNamespace(namespace string) bool {
	switch namespace {
	case "", "kube-system", "kube-public", "kube-node-lease":
		return false
	default:
		return true
	}
}

func (p *CacheProvider) observedCoreDNSConfigMapChangeSignal() string {
	store := timeline.GetStore()
	if store == nil {
		return ""
	}
	events, err := store.Query(context.Background(), timeline.QueryOptions{
		Namespaces:     []string{"kube-system"},
		Kinds:          []string{"ConfigMap"},
		Since:          time.Now().Add(-clusterDNSContextRecentWindow),
		Limit:          20,
		ClusterContext: k8s.TimelineClusterContext(p.conn.ContextName()),
	})
	if err != nil {
		return ""
	}
	for _, e := range events {
		if e.EventType != timeline.EventTypeUpdate || !strings.Contains(strings.ToLower(e.Name), "coredns") {
			continue
		}
		return fmt.Sprintf("Radar observed ConfigMap kube-system/%s update %s ago", e.Name, timeutil.FormatAgeShort(time.Since(e.Timestamp)))
	}
	return ""
}

func deploymentChangeContext(cache *k8s.ResourceCache, namespace, name string) *issuesapi.ChangeContext {
	if cache == nil || cache.Deployments() == nil || cache.ReplicaSets() == nil {
		return nil
	}
	d, err := cache.Deployments().Deployments(namespace).Get(name)
	if err != nil || d == nil || d.Generation <= 1 {
		return nil
	}
	rss, err := cache.ReplicaSets().ReplicaSets(namespace).List(labels.Everything())
	if err != nil {
		return nil
	}
	owned := ownedReplicaSets(d, rss)
	if len(owned) < 2 {
		return nil
	}
	sort.SliceStable(owned, func(i, j int) bool {
		return owned[i].CreationTimestamp.Time.After(owned[j].CreationTimestamp.Time)
	})
	newest := owned[0]
	parts := []string{
		fmt.Sprintf("generation=%d", d.Generation),
		fmt.Sprintf("observedGeneration=%d", d.Status.ObservedGeneration),
		fmt.Sprintf("%d owned ReplicaSets", len(owned)),
	}
	if !newest.CreationTimestamp.IsZero() {
		parts = append(parts, fmt.Sprintf("newest ReplicaSet %s created %s ago", newest.Name, timeutil.FormatAgeShort(time.Since(newest.CreationTimestamp.Time))))
	}
	ctx := &issuesapi.ChangeContext{
		Changed:  true,
		What:     "pod_template",
		Evidence: strings.Join(parts, ", "),
	}
	if !newest.CreationTimestamp.IsZero() {
		ctx.When = timeutil.FormatAgeShort(time.Since(newest.CreationTimestamp.Time))
	}
	return ctx
}

func deploymentRolloutSignal(cache *k8s.ResourceCache, d *appsv1.Deployment, window time.Duration) string {
	if cache == nil || d == nil || d.Generation <= 1 || cache.ReplicaSets() == nil {
		return ""
	}
	rss, err := cache.ReplicaSets().ReplicaSets(d.Namespace).List(labels.Everything())
	if err != nil {
		return ""
	}
	owned := ownedReplicaSets(d, rss)
	if len(owned) < 2 {
		return ""
	}
	sort.SliceStable(owned, func(i, j int) bool {
		return owned[i].CreationTimestamp.Time.After(owned[j].CreationTimestamp.Time)
	})
	newest := owned[0]
	if newest.CreationTimestamp.IsZero() || time.Since(newest.CreationTimestamp.Time) > window {
		return ""
	}
	return fmt.Sprintf("CoreDNS Deployment kube-system/%s rolled %s ago (generation=%d, %d owned ReplicaSets, newest=%s)", d.Name, timeutil.FormatAgeShort(time.Since(newest.CreationTimestamp.Time)), d.Generation, len(owned), newest.Name)
}

func ownedReplicaSets(d *appsv1.Deployment, rss []*appsv1.ReplicaSet) []*appsv1.ReplicaSet {
	if d == nil || d.UID == "" {
		return nil
	}
	var out []*appsv1.ReplicaSet
	for _, rs := range rss {
		if rs == nil {
			continue
		}
		for _, owner := range rs.OwnerReferences {
			if owner.Controller != nil && *owner.Controller && owner.Kind == "Deployment" && owner.UID == d.UID {
				out = append(out, rs)
				break
			}
		}
	}
	return out
}

func isCoreDNSNameOrLabels(name string, labels map[string]string) bool {
	low := strings.ToLower(name)
	if strings.Contains(low, "coredns") || strings.Contains(low, "kube-dns") {
		return true
	}
	for _, key := range []string{"k8s-app", "app", "app.kubernetes.io/name"} {
		if strings.Contains(strings.ToLower(labels[key]), "coredns") || strings.Contains(strings.ToLower(labels[key]), "kube-dns") {
			return true
		}
	}
	return false
}

func textContainsDNSSymptom(text string) bool {
	low := strings.ToLower(text)
	return strings.Contains(low, "no such host") ||
		strings.Contains(low, "nxdomain") ||
		strings.Contains(low, "temporary failure in name resolution") ||
		strings.Contains(low, "name or service not known") ||
		strings.Contains(low, "server misbehaving") ||
		strings.Contains(low, "lookup ") && strings.Contains(low, ".svc")
}

// flattenNamespacedProblems concatenates per-namespace problem lists
// while dropping cluster-scoped entries (those with empty Namespace).
//
// k8s.DetectProblems appends cluster-scoped problems (Node, and any
// future kind with no Namespace) to its result regardless of the
// namespace argument — calling it per-namespace would therefore both
// LEAK those rows to a namespace-bounded caller (a Cloud viewer scoped
// to one ns has no RBAC to list cluster-scoped resources) and
// DUPLICATE them len(namespaces) times. Callers that want cluster-
// scoped issues pass namespaces == nil and skip this helper.
func flattenNamespacedProblems(perNs [][]k8s.Detection) []k8s.Detection {
	var out []k8s.Detection
	for _, lst := range perNs {
		for _, prob := range lst {
			if prob.Namespace == "" {
				continue
			}
			out = append(out, prob)
		}
	}
	return out
}

func (p *CacheProvider) WatchedDynamic() []schema.GroupVersionResource {
	if p.dynamic == nil {
		return nil
	}
	return p.dynamic.GetWatchedResources()
}

// ListDynamicReadOnly returns the cached objects themselves: every issues
// request scans every watched custom resource, and copying them all costs as
// much memory as the cache. Callers must not modify them.
func (p *CacheProvider) ListDynamicReadOnly(gvr schema.GroupVersionResource, namespace string) ([]*unstructured.Unstructured, error) {
	if p.dynamic == nil {
		return nil, nil
	}
	return p.dynamic.ListReadOnly(gvr, namespace)
}

func (p *CacheProvider) getWatchedResource(gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
	if k8s.ForceNamespaceScope && namespace != p.conn.NamespaceScopeTarget() {
		return nil, nil
	}
	return p.dynamic.GetWatched(gvr, namespace, name)
}

// NamespaceDeployments are a namespace's Deployments where Radar holds them in
// full; read=false otherwise, so an empty list is never mistaken for none.
func (p *CacheProvider) NamespaceDeployments(namespace string) ([]*appsv1.Deployment, bool) {
	if p == nil || p.cache == nil || p.cache.Deployments() == nil {
		return nil, false
	}
	if !p.cache.AssessKindRead("deployments", []string{namespace}).Complete {
		return nil, false
	}
	deployments, err := p.cache.Deployments().Deployments(namespace).List(labels.Everything())
	return deployments, err == nil
}

func (p *CacheProvider) DynamicNamespaceSynced(gvr schema.GroupVersionResource, namespace string) bool {
	return p.dynamic != nil && p.dynamic.IsNamespaceSynced(gvr, namespace)
}

// ListDynamicAllNamespacesReadOnly unions the GVR's cached objects across every watched
// scope. Safe only on the cluster-wide-intent path (the caller has already
// confirmed no namespace filter, which the handler only leaves empty for
// cluster-wide-authorized callers) — ListWatched does not itself apply per-user
// RBAC, so it must not back a namespace-scoped request. Like ListDynamicReadOnly, it
// returns the cached objects themselves.
func (p *CacheProvider) ListDynamicAllNamespacesReadOnly(gvr schema.GroupVersionResource) ([]*unstructured.Unstructured, error) {
	if p.dynamic == nil {
		return nil, nil
	}
	return p.dynamic.ListWatchedReadOnly(gvr)
}

func (p *CacheProvider) KindForGVR(gvr schema.GroupVersionResource) string {
	if p.discovery == nil {
		return ""
	}
	return p.discovery.GetKindForGVR(gvr)
}

func (p *CacheProvider) NamespacedForGVR(gvr schema.GroupVersionResource) (bool, bool) {
	if p.discovery == nil {
		return false, false
	}
	return p.discovery.NamespacedGVR(gvr)
}

func (p *CacheProvider) karpenterResourceDiscovery(group, kind string) karpenterResourceCoverage {
	if p.discovery == nil {
		return karpenterCoverageUnknown
	}
	apiResource, ok := p.discovery.GetResourceWithGroup(kind, group)
	if !ok {
		if p.discovery.GroupHadPartialDiscovery(group) {
			return karpenterCoverageUnknown
		}
		return karpenterCoverageNotInstalled
	}
	if apiResource.Namespaced {
		return karpenterCoverageUnknown
	}
	return karpenterCoverageAuthoritative
}

func (p *CacheProvider) karpenterResources(group, kind string) karpenterResourceInventory {
	coverage := p.karpenterResourceDiscovery(group, kind)
	if coverage != karpenterCoverageAuthoritative || p.dynamic == nil {
		inventory := karpenterResourceInventory{Coverage: coverage}
		if coverage == karpenterCoverageUnknown && p.discovery != nil && p.discovery.GroupHadPartialDiscovery(group) {
			inventory.Gap = issuesapi.UncheckedReasonReadFailed
		}
		return inventory
	}
	apiResource, ok := p.discovery.GetResourceWithGroup(kind, group)
	if !ok {
		return karpenterResourceInventory{Coverage: karpenterCoverageUnknown}
	}
	gvr := schema.GroupVersionResource{Group: apiResource.Group, Version: apiResource.Version, Resource: apiResource.Name}
	unknown := karpenterResourceInventory{GVR: gvr, Coverage: karpenterCoverageUnknown}
	if err := p.dynamic.EnsureWatching(gvr); err != nil {
		// Radar's own identity being denied the kind is a configuration
		// choice (the chart's Karpenter collection is off), not a failure.
		if p.dynamic.Observation(gvr).State != k8score.DynamicObservationDenied {
			unknown.Gap = issuesapi.UncheckedReasonReadFailed
		}
		return unknown
	}
	if !p.dynamic.IsSynced(gvr) {
		unknown.Gap = issuesapi.UncheckedReasonSyncPending
		if p.dynamic.Observation(gvr).ReasonCode == "sync_stalled" {
			unknown.Gap = issuesapi.UncheckedReasonSyncFailed
		}
		return unknown
	}
	items, err := p.dynamic.List(gvr, "")
	if err != nil {
		unknown.Gap = issuesapi.UncheckedReasonReadFailed
		return unknown
	}
	return karpenterResourceInventory{GVR: gvr, Items: items, Coverage: karpenterCoverageAuthoritative}
}

func (p *CacheProvider) cnpgInstancePods(cluster *unstructured.Unstructured) ([]*corev1.Pod, bool) {
	ns := cluster.GetNamespace()
	if p == nil || p.cache == nil || p.cache.Pods() == nil || !p.cache.IsKindReady("pods") || !p.cache.KindCoversNamespace("pods", ns) {
		return nil, false
	}
	candidates, err := p.cache.Pods().Pods(ns).List(labels.SelectorFromSet(labels.Set{"cnpg.io/cluster": cluster.GetName()}))
	if err != nil {
		return nil, false
	}
	var pods []*corev1.Pod
	for _, pod := range candidates {
		if cnpg.IsInstancePod(pod, ns, cluster.GetName(), cluster.GetUID()) {
			pods = append(pods, pod)
		}
	}
	return pods, true
}
