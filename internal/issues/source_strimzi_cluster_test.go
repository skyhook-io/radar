package issues

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var strimziKafkaGVR = schema.GroupVersionResource{Group: "kafka.strimzi.io", Version: "v1", Resource: "kafkas"}

// Shaped like the status Strimzi 1.3 writes for a Kafka with no node pools.
func strimziKafkaFixture() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kafka.strimzi.io/v1", "kind": "Kafka",
		"metadata": map[string]any{"name": "main", "namespace": "kafka", "generation": int64(1)},
		"status": map[string]any{"observedGeneration": int64(1), "conditions": []any{
			map[string]any{"type": "NotReady", "status": "True", "reason": "InvalidConfigurationException", "message": "secret-sentinel"},
		}},
	}}
}

func TestStrimziNotReadyIssues(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*unstructured.Unstructured)
		want   bool
	}{
		{"not ready", func(*unstructured.Unstructured) {}, true},
		{"ready", func(u *unstructured.Unstructured) {
			_ = unstructured.SetNestedSlice(u.Object, []any{map[string]any{"type": "Ready", "status": "True"}}, "status", "conditions")
		}, false},
		{"ready with warning", func(u *unstructured.Unstructured) {
			_ = unstructured.SetNestedSlice(u.Object, []any{map[string]any{"type": "Ready", "status": "True"}, map[string]any{"type": "Warning", "status": "True", "reason": "KafkaStorage"}}, "status", "conditions")
		}, false},
		// The initial status of a new Kafka: NotReady/Creating with no observed generation.
		{"creating", func(u *unstructured.Unstructured) {
			_ = unstructured.SetNestedField(u.Object, map[string]any{"conditions": []any{
				map[string]any{"type": "NotReady", "status": "True", "reason": "Creating"},
			}}, "status")
		}, false},
		{"missing status", func(u *unstructured.Unstructured) { unstructured.RemoveNestedField(u.Object, "status") }, false},
		{"stale generation", func(u *unstructured.Unstructured) { u.SetGeneration(2) }, false},
		{"paused annotation", func(u *unstructured.Unstructured) {
			u.SetAnnotations(map[string]string{"strimzi.io/pause-reconciliation": "true"})
		}, false},
		{"terminating", func(u *unstructured.Unstructured) { now := metav1.Now(); u.SetDeletionTimestamp(&now) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := strimziKafkaFixture()
			tc.change(u)
			got := StrimziNotReadyIssues(strimziKafkaGVR, u)
			if !tc.want {
				if len(got) != 0 {
					t.Fatalf("unexpected issue: %+v", got)
				}
				return
			}
			if len(got) != 1 || got[0].Reason != "StrimziKafkaNotReady" || got[0].Severity != SeverityWarning || got[0].Kind != "Kafka" {
				t.Fatalf("got %+v", got)
			}
			if strings.Contains(got[0].Message, "secret-sentinel") || !got[0].OnsetUnknown {
				t.Fatalf("message leaked condition text or inferred onset: %+v", got[0])
			}
		})
	}
}

func TestStrimziNotReadyIsReportedForEveryKindThatWritesIt(t *testing.T) {
	for kind, resource := range map[string]string{
		"KafkaConnect": "kafkaconnects", "KafkaMirrorMaker2": "kafkamirrormaker2s", "KafkaBridge": "kafkabridges",
		"KafkaUser": "kafkausers", "KafkaRebalance": "kafkarebalances", "KafkaTopic": "kafkatopics",
	} {
		t.Run(kind, func(t *testing.T) {
			u := strimziKafkaFixture()
			u.SetKind(kind)
			gvr := schema.GroupVersionResource{Group: strimziGroup, Version: "v1", Resource: resource}
			p := &fakeProvider{
				dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}},
				kinds:      map[schema.GroupVersionResource]string{gvr: kind},
				namespaced: map[schema.GroupVersionResource]bool{gvr: true},
			}
			got := Compose(p, Filters{})
			if len(got) != 1 || got[0].Reason != "Strimzi"+kind+"NotReady" || got[0].Severity != SeverityWarning {
				t.Fatalf("got %+v", got)
			}
			if strings.Contains(got[0].Message, "secret-sentinel") {
				t.Fatalf("message leaked condition text: %q", got[0].Message)
			}
			u.SetAnnotations(map[string]string{"strimzi.io/pause-reconciliation": "true"})
			if got := Compose(p, Filters{}); len(got) != 0 {
				t.Fatalf("paused %s raised %+v", kind, got)
			}
		})
	}
}

func TestStrimziReadyFalseIsStillReported(t *testing.T) {
	for kind, resource := range map[string]string{"KafkaTopic": "kafkatopics", "KafkaConnect": "kafkaconnects"} {
		u := strimziKafkaFixture()
		u.SetKind(kind)
		_ = unstructured.SetNestedSlice(u.Object, []any{map[string]any{"type": "Ready", "status": "False", "reason": "NotSupported"}}, "status", "conditions")
		gvr := schema.GroupVersionResource{Group: strimziGroup, Version: "v1", Resource: resource}
		p := &fakeProvider{
			dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}},
			kinds:      map[schema.GroupVersionResource]string{gvr: kind},
			namespaced: map[schema.GroupVersionResource]bool{gvr: true},
		}
		if got := Compose(p, Filters{}); len(got) != 1 || got[0].Reason != "Ready: NotSupported" {
			t.Fatalf("%s: got %+v", kind, got)
		}
	}
}

func TestStrimziNotReadyIssuesIgnoresNodePools(t *testing.T) {
	u := strimziKafkaFixture()
	u.SetKind("KafkaNodePool")
	if got := StrimziNotReadyIssues(strimziKafkaGVR, u); len(got) != 0 {
		t.Fatalf("unexpected issue: %+v", got)
	}
}
