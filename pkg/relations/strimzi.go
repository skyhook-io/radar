package relations

import (
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/pkg/resourceid"
)

const strimziClusterLabel = "strimzi.io/cluster"

var (
	kindKafka         = resourceid.GroupKind{Group: "kafka.strimzi.io", Kind: "Kafka"}
	kindKafkaNodePool = resourceid.GroupKind{Group: "kafka.strimzi.io", Kind: "KafkaNodePool"}
)

// StrimziNodePools is the family of the Kafka a KafkaNodePool belongs to.
// Strimzi ties them by label alone, with no owner reference; everything below
// a pool, its StrimziPodSet and Pods, is ownership's answer.
var StrimziNodePools = &Family{
	Name:       "strimziNodePools",
	Projection: project("manages", true, "Managers", "Manages"),
	Sources:    []Source{{Kind: kindKafkaNodePool}},
	Targets:    []resourceid.GroupKind{kindKafka},
	Declared: func(obj runtime.Object, visit func(Declaration)) error {
		if u, ok := unstructuredOf(obj, kindKafkaNodePool); ok {
			if name := u.GetLabels()[strimziClusterLabel]; name != "" {
				visit(Declaration{Target: resourceid.NewRef(kindKafka.Group, kindKafka.Kind, u.GetNamespace(), name), Path: "metadata.labels[" + strimziClusterLabel + "]"})
			}
		}
		return nil
	},
}
