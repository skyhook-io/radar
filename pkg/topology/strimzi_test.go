package topology

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	utiljson "k8s.io/apimachinery/pkg/util/json"
)

const (
	kafkaDemoID    = "kafka/kafka/demo/kafka.strimzi.io"
	brokersPoolID  = "kafkanodepool/kafka/brokers/kafka.strimzi.io"
	brokersPodsID  = "strimzipodset/kafka/demo-brokers/core.strimzi.io"
	entityDeployID = "deployment/kafka/demo-entity-operator"
)

func strimziObject(apiVersion, kind, namespace, name, uid string, labels map[string]string, owner *metav1.OwnerReference, body map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind}}
	for k, v := range body {
		u.Object[k] = v
	}
	u.SetNamespace(namespace)
	u.SetName(name)
	u.SetUID(types.UID(uid))
	u.SetGeneration(1)
	u.SetLabels(labels)
	if owner != nil {
		u.SetOwnerReferences([]metav1.OwnerReference{*owner})
	}
	return u
}

func strimziDynamic(objects ...*unstructured.Unstructured) *genericIdentityDynamic {
	d := &genericIdentityDynamic{
		kinds:     map[schema.GroupVersionResource]string{},
		resources: map[schema.GroupVersionResource][]*unstructured.Unstructured{},
		listCalls: map[schema.GroupVersionResource]int{},
	}
	for kind, gvr := range map[string]schema.GroupVersionResource{
		"Kafka":         {Group: "kafka.strimzi.io", Version: "v1", Resource: "kafkas"},
		"KafkaNodePool": {Group: "kafka.strimzi.io", Version: "v1", Resource: "kafkanodepools"},
		"StrimziPodSet": {Group: "core.strimzi.io", Version: "v1", Resource: "strimzipodsets"},
	} {
		d.watched = append(d.watched, gvr)
		d.kinds[gvr] = kind
		for _, o := range objects {
			if o.GetKind() == kind {
				d.resources[gvr] = append(d.resources[gvr], o)
			}
		}
	}
	return d
}

// strimziDemo is a Kafka as Strimzi lays it out: owner references that aren't
// controllers except on the Pods, and a pool tied to its Kafka by label.
func strimziDemo(brokers int) (*mockProvider, *genericIdentityDynamic) {
	controller := true
	kafkaOwner := metav1.OwnerReference{APIVersion: "kafka.strimzi.io/v1", Kind: "Kafka", Name: "demo", UID: "kafka-uid"}
	poolOwner := metav1.OwnerReference{APIVersion: "kafka.strimzi.io/v1", Kind: "KafkaNodePool", Name: "brokers", UID: "pool-uid"}
	brokerLabels := map[string]string{"strimzi.io/cluster": "demo", "strimzi.io/broker-role": "true"}
	podLabels := map[string]string{"strimzi.io/cluster": "demo", "strimzi.io/broker-role": "true", "app.kubernetes.io/name": "kafka"}

	provider := &mockProvider{
		deployments: []*appsv1.Deployment{{ObjectMeta: metav1.ObjectMeta{Namespace: "kafka", Name: "demo-entity-operator", OwnerReferences: []metav1.OwnerReference{kafkaOwner}}}},
		services: []*corev1.Service{
			{ObjectMeta: metav1.ObjectMeta{Namespace: "kafka", Name: "demo-kafka-bootstrap"}, Spec: corev1.ServiceSpec{Selector: brokerLabels}},
			{ObjectMeta: metav1.ObjectMeta{Namespace: "kafka", Name: "no-selector"}},
			{ObjectMeta: metav1.ObjectMeta{Namespace: "other", Name: "elsewhere"}, Spec: corev1.ServiceSpec{Selector: brokerLabels}},
		},
	}
	var declared []any
	for i := range brokers {
		name := fmt.Sprintf("demo-brokers-%d", i)
		declared = append(declared, map[string]any{"metadata": map[string]any{"name": name, "labels": map[string]any{"strimzi.io/cluster": "demo", "strimzi.io/broker-role": "true"}}})
		provider.pods = append(provider.pods, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "kafka", Name: name, UID: types.UID(name), Labels: podLabels,
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "core.strimzi.io/v1", Kind: "StrimziPodSet", Name: "demo-brokers", UID: "podset-uid", Controller: &controller}}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		})
	}
	return provider, strimziDynamic(
		strimziObject("kafka.strimzi.io/v1", "Kafka", "kafka", "demo", "kafka-uid", nil, nil, nil),
		strimziObject("kafka.strimzi.io/v1", "Kafka", "other", "demo", "namesake-uid", nil, nil, nil),
		strimziObject("kafka.strimzi.io/v1", "KafkaNodePool", "kafka", "brokers", "pool-uid", map[string]string{"strimzi.io/cluster": "demo"}, nil, nil),
		strimziObject("kafka.strimzi.io/v1", "KafkaNodePool", "kafka", "orphan", "orphan-uid", map[string]string{"strimzi.io/cluster": "gone"}, nil, nil),
		strimziObject("core.strimzi.io/v1", "StrimziPodSet", "kafka", "demo-brokers", "podset-uid", nil, &poolOwner, map[string]any{
			"spec":   map[string]any{"pods": declared},
			"status": map[string]any{"observedGeneration": int64(1), "pods": int64(brokers), "readyPods": int64(brokers)},
		}),
	)
}

func TestStrimziTopologyLinksKafkaDownToItsPods(t *testing.T) {
	provider, dynamic := strimziDemo(2)
	topo := buildJobSetTopology(t, provider, dynamic, DefaultBuildOptions())

	for source, want := range map[string][]string{
		kafkaDemoID:                         {entityDeployID, brokersPoolID},
		"kafka/other/demo/kafka.strimzi.io": nil,
		brokersPoolID:                       {brokersPodsID},
		brokersPodsID:                       {"pod/kafka/demo-brokers-0", "pod/kafka/demo-brokers-1"},
		"kafkanodepool/kafka/orphan/kafka.strimzi.io": nil,
	} {
		if !slices.ContainsFunc(topo.Nodes, func(n Node) bool { return n.ID == source }) {
			t.Errorf("%s isn't drawn", source)
		}
		if got := managesTargets(topo, source); !slices.Equal(got, want) {
			t.Errorf("%s manages %v, want %v", source, got, want)
		}
	}
	var exposed []string
	for _, e := range topo.Edges {
		if e.Type == EdgeExposes {
			exposed = append(exposed, e.Source+" "+e.Target)
		}
	}
	if want := []string{"service/kafka/demo-kafka-bootstrap " + brokersPodsID}; !slices.Equal(exposed, want) {
		t.Errorf("exposes = %v, want %v", exposed, want)
	}
	seen := map[string]bool{}
	for _, n := range topo.Nodes {
		if seen[n.ID] {
			t.Errorf("%s is drawn twice", n.ID)
		}
		seen[n.ID] = true
	}
}

// More Pods than the graph draws one by one, and a graph with no Pod tier,
// both still lead back to the pod set.
func TestStrimziTopologyGroupsAndSummarizesPods(t *testing.T) {
	provider, dynamic := strimziDemo(8)
	topo := buildJobSetTopology(t, provider, dynamic, DefaultBuildOptions())
	if got := managesTargets(topo, brokersPodsID); len(got) != 1 {
		t.Errorf("pod set manages %v, want one Pod group", got)
	}

	opts := DefaultBuildOptions()
	opts.SummaryMode = true
	topo = buildJobSetTopology(t, provider, dynamic, opts)
	i := slices.IndexFunc(topo.Nodes, func(n Node) bool { return n.ID == brokersPodsID })
	if i < 0 {
		t.Fatal("pod set isn't drawn in summary mode")
	}
	if summary, _ := topo.Nodes[i].Data["podSummary"].(map[string]any); summary["total"] != 8 {
		t.Errorf("pod set summary = %v, want 8 Pods", summary)
	}
}

// A Kafka, pool or pod set recreated under the same name doesn't take over
// what the earlier one owned.
func TestStrimziTopologyIgnoresEarlierOwners(t *testing.T) {
	provider, dynamic := strimziDemo(1)
	for _, objects := range dynamic.resources {
		for _, o := range objects {
			o.SetUID("new-" + o.GetUID())
		}
	}
	topo := buildJobSetTopology(t, provider, dynamic, DefaultBuildOptions())
	if got := managesTargets(topo, kafkaDemoID); !slices.Equal(got, []string{brokersPoolID}) {
		t.Errorf("Kafka manages %v, want only the pool its label names", got)
	}
	for _, id := range []string{brokersPoolID, brokersPodsID} {
		if got := managesTargets(topo, id); len(got) != 0 {
			t.Errorf("%s manages %v, want nothing", id, got)
		}
	}
}

func TestStrimziTopologyFollowsTheNamespaceFilter(t *testing.T) {
	provider, dynamic := strimziDemo(1)
	opts := DefaultBuildOptions()
	opts.Namespaces = []string{"other"}
	for _, n := range buildJobSetTopology(t, provider, dynamic, opts).Nodes {
		if n.Data["namespace"] == "kafka" {
			t.Errorf("%s drawn outside the namespace filter", n.ID)
		}
	}
}

// The UI badges are held to the same file.
type strimziUnlistable struct {
	*genericIdentityDynamic
	kind string
}

func (d strimziUnlistable) ListNamespaces(gvr schema.GroupVersionResource, namespaces []string) ([]*unstructured.Unstructured, error) {
	if d.kinds[gvr] == d.kind {
		return nil, fmt.Errorf("%s is forbidden", gvr.Resource)
	}
	return d.genericIdentityDynamic.ListNamespaces(gvr, namespaces)
}

func TestStrimziTopologyKeepsTheRestWhenAKindCannotBeListed(t *testing.T) {
	ids := map[string]string{"Kafka": kafkaDemoID, "KafkaNodePool": brokersPoolID, "StrimziPodSet": brokersPodsID}
	for denied := range ids {
		t.Run(denied, func(t *testing.T) {
			provider, dynamic := strimziDemo(2)
			topo, err := NewBuilder(provider).WithDynamic(strimziUnlistable{dynamic, denied}).Build(DefaultBuildOptions())
			if err != nil {
				t.Fatal(err)
			}
			for kind, id := range ids {
				drawn := slices.ContainsFunc(topo.Nodes, func(n Node) bool { return n.ID == id })
				if drawn == (kind == denied) {
					t.Errorf("%s drawn = %v", kind, drawn)
				}
			}
			if !slices.ContainsFunc(topo.Warnings, func(w string) bool { return strings.Contains(w, "Failed to list "+denied+" ") }) {
				t.Errorf("no warning for %s: %v", denied, topo.Warnings)
			}
			for _, e := range topo.Edges {
				if e.Source == ids[denied] || e.Target == ids[denied] {
					t.Errorf("link to a card that isn't drawn: %+v", e)
				}
			}
		})
	}
}

func TestStrimziTopologyStatusMatchesTheBadge(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/strimzi/cluster-status.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, Text, Level string
		Resource          json.RawMessage
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			u := &unstructured.Unstructured{}
			if err := utiljson.Unmarshal(tc.Resource, &u.Object); err != nil {
				t.Fatal(err)
			}
			status := strimziKafkaStatus
			if u.GetKind() == "KafkaNodePool" {
				status = strimziNodePoolStatus
			}
			if level, text := status(u); string(level) != tc.Level || text != tc.Text {
				t.Errorf("got %s %q, want %s %q", level, text, tc.Level, tc.Text)
			}
		})
	}
}

func TestStrimziPodSetStatus(t *testing.T) {
	for name, tc := range map[string]struct {
		status map[string]any
		health HealthStatus
		text   string
	}{
		"all ready":  {map[string]any{"observedGeneration": int64(1), "pods": int64(3), "readyPods": int64(3)}, StatusHealthy, "3/3 ready"},
		"some ready": {map[string]any{"observedGeneration": int64(1), "pods": int64(3), "readyPods": int64(1)}, StatusDegraded, "1/3 ready"},
		"none ready": {map[string]any{"observedGeneration": int64(1), "pods": int64(3)}, StatusUnhealthy, "0/3 ready"},
		"stale":      {map[string]any{"observedGeneration": int64(2), "pods": int64(3), "readyPods": int64(3)}, StatusUnknown, "Status stale"},
		"no status":  {nil, StatusUnknown, "Status unknown"},
	} {
		if health, text := strimziPodSetStatus(strimziObject("core.strimzi.io/v1", "StrimziPodSet", "kafka", "p", "u", nil, nil, map[string]any{"status": tc.status})); health != tc.health || text != tc.text {
			t.Errorf("%s: got %s %q, want %s %q", name, health, text, tc.health, tc.text)
		}
	}
}

// Strimzi gives every broker and controller Pod in a namespace the same app
// label, so grouping by it would merge pools, clusters and earlier pod sets.
func TestStrimziTopologyGroupsPodsByTheirPodSet(t *testing.T) {
	provider, dynamic := strimziDemo(8)
	controller := true
	for _, owner := range []struct{ name, uid string }{{"other-brokers", "other-uid"}, {"demo-brokers", "earlier-podset-uid"}} {
		for i := range 6 {
			name := fmt.Sprintf("%s-%s-%d", owner.name, owner.uid, i)
			provider.pods = append(provider.pods, &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "kafka", Name: name, UID: types.UID(name), Labels: map[string]string{"app.kubernetes.io/name": "kafka"},
					OwnerReferences: []metav1.OwnerReference{{APIVersion: "core.strimzi.io/v1", Kind: "StrimziPodSet", Name: owner.name, UID: types.UID(owner.uid), Controller: &controller}}},
				Status: corev1.PodStatus{Phase: corev1.PodRunning},
			})
		}
	}
	for gvr, kind := range dynamic.kinds {
		if kind == "StrimziPodSet" {
			dynamic.resources[gvr] = append(dynamic.resources[gvr], strimziObject("core.strimzi.io/v1", "StrimziPodSet", "kafka", "other-brokers", "other-uid", nil, nil, nil))
		}
	}
	topo := buildJobSetTopology(t, provider, dynamic, DefaultBuildOptions())

	sizes := map[string]int{}
	for _, n := range topo.Nodes {
		if n.Kind == KindPodGroup {
			details, _ := n.Data["pods"].([]map[string]any)
			sizes[n.ID] = len(details)
		}
	}
	if len(sizes) != 3 {
		t.Fatalf("Pod groups = %v, want one per pod set and one for the earlier pod set's Pods", sizes)
	}
	for id, want := range map[string]int{brokersPodsID: 8, "strimzipodset/kafka/other-brokers/core.strimzi.io": 6} {
		if got := managesTargets(topo, id); len(got) != 1 || sizes[got[0]] != want {
			t.Errorf("%s manages %v of %v, want one group of %d", id, got, sizes, want)
		}
	}
}
