package topology

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/pkg/ownership"
)

// strimziAnswer is the answer Related Resources shows, ownership applied.
func strimziAnswer(t *testing.T, s *projectionSession, obj metav1.Object) *Relationships {
	t.Helper()
	all := ownership.Unrestricted()
	rel := projectionAnswer(t, s, obj.(runtime.Object), all, all)
	ApplyOwnership(rel, ownership.NewView(s, all), ownership.Observe(projectionRef(obj.(runtime.Object)), obj))
	return rel
}

func TestStrimziKafkaPoolsAndPodsLinkInBothDirections(t *testing.T) {
	const group = "kafka.strimzi.io"
	controller := true
	kafka := projectionCR(group, "Kafka", "kafka", "demo", map[string]any{})
	kafka.SetUID("kafka-uid")
	namesake := projectionCR(group, "Kafka", "other", "demo", map[string]any{})
	pool := projectionCR(group, "KafkaNodePool", "kafka", "brokers", map[string]any{})
	pool.SetUID("pool-uid")
	pool.SetLabels(map[string]string{"strimzi.io/cluster": "demo"})
	orphan := projectionCR(group, "KafkaNodePool", "kafka", "orphan", map[string]any{})
	orphan.SetLabels(map[string]string{"strimzi.io/cluster": "gone"})
	podSet := projectionCR("core.strimzi.io", "StrimziPodSet", "kafka", "demo-brokers", map[string]any{})
	podSet.SetUID("podset-uid")
	podSet.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: group + "/v1", Kind: "KafkaNodePool", Name: "brokers", UID: "pool-uid"}})
	pod := projectionObject(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "kafka", Name: "demo-brokers-0", UID: "pod-uid", OwnerReferences: []metav1.OwnerReference{{APIVersion: "core.strimzi.io/v1", Kind: "StrimziPodSet", Name: "demo-brokers", UID: "podset-uid", Controller: &controller}}}}, "", "Pod")
	s := newProjectionSession(t, kafka, namesake, pool, orphan, podSet, pod)

	kafkaRef, poolRef, podSetRef, podRef := refOf(projectionRef(kafka)), refOf(projectionRef(pool)), refOf(projectionRef(podSet)), refOf(projectionRef(pod))
	if rel := strimziAnswer(t, s, kafka); !slices.Equal(rel.Manages, []ResourceRef{poolRef}) || len(rel.Children) != 0 {
		t.Errorf("Kafka manages = %+v, children = %+v; want its pool, and no owned object", rel.Manages, rel.Children)
	}
	if rel := strimziAnswer(t, s, namesake); len(rel.Manages) != 0 {
		t.Errorf("a Kafka of the same name in another namespace manages %+v", rel.Manages)
	}
	if rel := strimziAnswer(t, s, pool); !slices.Equal(rel.Managers, []ResourceRef{kafkaRef}) || rel.Owner != nil || !slices.Equal(rel.Children, []ResourceRef{podSetRef}) {
		t.Errorf("pool managers = %+v, owner = %+v, children = %+v; want the Kafka as manager only, and the pod set", rel.Managers, rel.Owner, rel.Children)
	}
	if rel := strimziAnswer(t, s, orphan); len(rel.Managers) != 0 {
		t.Errorf("a pool naming a missing Kafka has managers %+v", rel.Managers)
	}
	if rel := strimziAnswer(t, s, podSet); !slices.Equal(rel.Children, []ResourceRef{podRef}) || rel.Owner == nil || *rel.Owner != poolRef {
		t.Errorf("pod set owner = %+v, children = %+v; want the pool and the Pod", rel.Owner, rel.Children)
	}

	rel, coverage := longhornAnswer(t, s, pool, projectionAccess{denied: []string{"Kafka"}})
	if len(rel.Managers) != 0 || !coverage["strimziNodePools"].Narrowed {
		t.Errorf("a Kafka the caller can't read: managers = %+v, coverage = %+v; want none, narrowed", rel.Managers, coverage)
	}
}
