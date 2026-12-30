package topology

import (
	"fmt"
	"log"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

const (
	strimziGroup     = "kafka.strimzi.io"
	strimziCoreGroup = "core.strimzi.io"
)

type strimziPodSet struct {
	id        string
	podLabels []map[string]string
}

// strimziGraph indexes the drawn Strimzi objects by UID, so an owner reference
// to an earlier object of the same name matches nothing.
type strimziGraph struct {
	kafkas      map[types.UID]string
	podSets     map[types.UID]string
	podSetsByNS map[string][]strimziPodSet
	uids        map[string]types.UID // resource key -> UID, for the generic owner pass
}

// addStrimziNodes draws every Kafka, KafkaNodePool and StrimziPodSet in scope.
// The generic custom resource pass can't start this chain: neither a Kafka nor
// a pool has an owner, and only a label ties them. That pass does add the edge
// from a pod set's owner.
func (b *Builder) addStrimziNodes(nodes []Node, edges []Edge, warnings []string, opts BuildOptions) ([]Node, []Edge, []string, strimziGraph) {
	graph := strimziGraph{kafkas: map[types.UID]string{}, podSets: map[types.UID]string{}, podSetsByNS: map[string][]strimziPodSet{}, uids: map[string]types.UID{}}
	if b.dynamic == nil {
		return nodes, edges, warnings, graph
	}
	draw := func(group string, kind NodeKind, status func(*unstructured.Unstructured) (HealthStatus, string)) []*unstructured.Unstructured {
		gvr, ok := b.dynamic.GetGVRWithGroup(string(kind), group)
		if !ok {
			return nil
		}
		items, err := b.dynamic.ListNamespaces(gvr, opts.Namespaces)
		if err != nil {
			log.Printf("WARNING [topology] Failed to list %s resources: %v", kind, err)
			warnings = append(warnings, fmt.Sprintf("Failed to list %s resources: %v", kind, err))
		}
		var drawn []*unstructured.Unstructured
		for _, item := range items {
			if !opts.MatchesNamespaceFilter(item.GetNamespace()) {
				continue
			}
			health, phase := status(item)
			nodes = append(nodes, Node{
				ID:     strimziNodeID(group, kind, item.GetNamespace(), item.GetName()),
				Kind:   kind,
				Name:   item.GetName(),
				Status: health,
				Data: map[string]any{
					"namespace":  item.GetNamespace(),
					"labels":     item.GetLabels(),
					"apiVersion": item.GetAPIVersion(),
					"phase":      phase,
				},
			})
			graph.uids[resourceid.ResourceKey(group, string(kind), item.GetNamespace(), item.GetName())] = item.GetUID()
			drawn = append(drawn, item)
		}
		return drawn
	}

	kafkaIDs := map[string]bool{}
	for _, kafka := range draw(strimziGroup, KindKafka, strimziKafkaStatus) {
		id := strimziNodeID(strimziGroup, KindKafka, kafka.GetNamespace(), kafka.GetName())
		kafkaIDs[id] = true
		if kafka.GetUID() != "" {
			graph.kafkas[kafka.GetUID()] = id
		}
	}
	for _, pool := range draw(strimziGroup, KindKafkaNodePool, strimziNodePoolStatus) {
		poolID := strimziNodeID(strimziGroup, KindKafkaNodePool, pool.GetNamespace(), pool.GetName())
		relations.StrimziNodePools.Declared(pool, func(d relations.Declaration) {
			if kafkaID := strimziNodeID(strimziGroup, KindKafka, d.Target.Namespace, d.Target.Name); kafkaIDs[kafkaID] {
				edges = append(edges, Edge{ID: kafkaID + "-to-" + poolID, Source: kafkaID, Target: poolID, Type: EdgeManages})
			}
		})
	}
	for _, podSet := range draw(strimziCoreGroup, KindStrimziPodSet, strimziPodSetStatus) {
		ns := podSet.GetNamespace()
		id := strimziNodeID(strimziCoreGroup, KindStrimziPodSet, ns, podSet.GetName())
		if podSet.GetUID() != "" {
			graph.podSets[podSet.GetUID()] = id
		}
		graph.podSetsByNS[ns] = append(graph.podSetsByNS[ns], strimziPodSet{id: id, podLabels: strimziPodLabels(podSet)})
	}
	return nodes, edges, warnings, graph
}

func strimziNodeID(group string, kind NodeKind, namespace, name string) string {
	return fmt.Sprintf("%s/%s/%s/%s", strings.ToLower(string(kind)), namespace, name, group)
}

// strimziPodLabels reads the labels of each Pod a StrimziPodSet declares: it
// lists whole Pods rather than one template.
func strimziPodLabels(podSet *unstructured.Unstructured) []map[string]string {
	spec, _ := podSet.Object["spec"].(map[string]any)
	pods, _ := spec["pods"].([]any)
	var out []map[string]string
	for _, pod := range pods {
		if pod, ok := pod.(map[string]any); ok {
			labels, _, _ := unstructured.NestedStringMap(pod, "metadata", "labels")
			out = append(out, labels)
		}
	}
	return out
}

// serviceEdges links a Service to the pod sets with a Pod it selects.
func (g strimziGraph) serviceEdges(svcID string, svc *corev1.Service) []Edge {
	var edges []Edge
	for _, podSet := range g.podSetsByNS[svc.Namespace] {
		if slices.ContainsFunc(podSet.podLabels, func(l map[string]string) bool { return matchesSelector(l, svc.Spec.Selector) }) {
			edges = append(edges, Edge{ID: svcID + "-to-" + podSet.id, Source: svcID, Target: podSet.id, Type: EdgeExposes})
		}
	}
	return edges
}

// deploymentEdges links a Kafka to the Deployments Strimzi runs beside its
// brokers, such as the entity operator.
func (g strimziGraph) deploymentEdges(deployments []*appsv1.Deployment, deploymentIDs map[string]string) []Edge {
	var edges []Edge
	for _, deploy := range deployments {
		deployID := deploymentIDs[deploy.Namespace+"/"+deploy.Name]
		for _, ref := range deploy.OwnerReferences {
			if kafkaID := g.kafkas[ref.UID]; kafkaID != "" && deployID != "" {
				edges = append(edges, Edge{ID: kafkaID + "-to-" + deployID, Source: kafkaID, Target: deployID, Type: EdgeManages})
			}
		}
	}
	return edges
}

// The statuses below match the badges in the k8s-ui package
// (resource-utils-strimzi.ts); testdata/strimzi/cluster-status.json holds both
// to the same cases.

func strimziKafkaStatus(kafka *unstructured.Unstructured) (HealthStatus, string) {
	if kafka.GetDeletionTimestamp() != nil {
		return StatusNeutral, "Terminating"
	}
	if strings.EqualFold(kafka.GetAnnotations()["strimzi.io/pause-reconciliation"], "true") {
		return StatusNeutral, "Reconciliation paused"
	}
	conditions, wellFormed := strimziConditions(kafka)
	has := func(conditionType string) bool {
		return slices.ContainsFunc(conditions, func(c metav1.Condition) bool { return c.Type == conditionType && c.Status == "True" })
	}
	observed, _, _ := unstructured.NestedInt64(kafka.Object, "status", "observedGeneration")
	switch {
	case observed <= 0:
		// Before a new Kafka's first reconciliation finishes, Strimzi writes
		// this one condition with no observed generation.
		if slices.ContainsFunc(conditions, func(c metav1.Condition) bool {
			return c.Type == "NotReady" && c.Status == "True" && c.Reason == "Creating"
		}) {
			return StatusUnknown, "Creating"
		}
		return StatusUnknown, "Status unknown"
	case observed != kafka.GetGeneration():
		return StatusUnknown, "Status stale"
	case has("ReconciliationPaused"):
		return StatusNeutral, "Reconciliation paused"
	case has("NotReady"):
		return StatusDegraded, "Not ready"
	case wellFormed && has("Ready"):
		return StatusHealthy, "Ready"
	}
	return StatusUnknown, "Status unknown"
}

// strimziNodePoolStatus never reads healthy: Strimzi reports whether it
// accepted a pool's spec, not whether the pool's brokers work.
func strimziNodePoolStatus(pool *unstructured.Unstructured) (HealthStatus, string) {
	if pool.GetDeletionTimestamp() != nil {
		return StatusNeutral, "Terminating"
	}
	observed, _, _ := unstructured.NestedInt64(pool.Object, "status", "observedGeneration")
	if observed <= 0 {
		return StatusUnknown, "Not reconciled"
	}
	if observed != pool.GetGeneration() {
		return StatusUnknown, "Status stale"
	}
	if strimziPoolNotApplied(pool) {
		return StatusDegraded, "Not applied"
	}
	conditions, _ := strimziConditions(pool)
	if slices.ContainsFunc(conditions, func(c metav1.Condition) bool { return c.Type == "Warning" && c.Status == "True" }) {
		return StatusDegraded, "Warnings"
	}
	return StatusNeutral, "Accepted"
}

// strimziPoolNotApplied reports a current status that disagrees with the spec:
// Strimzi refused a scale-down or role removal.
func strimziPoolNotApplied(pool *unstructured.Unstructured) bool {
	want, hasWant, _ := unstructured.NestedInt64(pool.Object, "spec", "replicas")
	got, hasGot, _ := unstructured.NestedInt64(pool.Object, "status", "replicas")
	if hasWant && hasGot && want != got {
		return true
	}
	wantRoles, hasWant, _ := unstructured.NestedStringSlice(pool.Object, "spec", "roles")
	gotRoles, hasGot, _ := unstructured.NestedStringSlice(pool.Object, "status", "roles")
	slices.Sort(wantRoles)
	slices.Sort(gotRoles)
	return hasWant && hasGot && !slices.Equal(wantRoles, gotRoles)
}

func strimziPodSetStatus(podSet *unstructured.Unstructured) (HealthStatus, string) {
	if podSet.GetDeletionTimestamp() != nil {
		return StatusNeutral, "Terminating"
	}
	observed, _, _ := unstructured.NestedInt64(podSet.Object, "status", "observedGeneration")
	if observed <= 0 {
		return StatusUnknown, "Status unknown"
	}
	if observed != podSet.GetGeneration() {
		return StatusUnknown, "Status stale"
	}
	total, _, _ := unstructured.NestedInt64(podSet.Object, "status", "pods")
	ready, _, _ := unstructured.NestedInt64(podSet.Object, "status", "readyPods")
	return getDeploymentStatus(int32(ready), int32(total)), fmt.Sprintf("%d/%d ready", ready, total)
}

// strimziConditions reads status.conditions; wellFormed is false when an entry
// isn't an object.
func strimziConditions(obj *unstructured.Unstructured) (conditions []metav1.Condition, wellFormed bool) {
	status, _ := obj.Object["status"].(map[string]any)
	entries, _ := status["conditions"].([]any)
	wellFormed = true
	for _, entry := range entries {
		c, ok := entry.(map[string]any)
		if !ok {
			wellFormed = false
			continue
		}
		conditionType, _ := c["type"].(string)
		value, _ := c["status"].(string)
		reason, _ := c["reason"].(string)
		conditions = append(conditions, metav1.Condition{Type: conditionType, Status: metav1.ConditionStatus(value), Reason: reason})
	}
	return conditions, wellFormed
}
