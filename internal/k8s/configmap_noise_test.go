package k8s

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/k8score"
)

func TestConfigMapNoiseNames(t *testing.T) {
	for _, name := range []string{"db-lock-timeout", "jwt-lease-settings", "feature-locked", "list-leases"} {
		if isNoisyResource("ConfigMap", name, "update") {
			t.Errorf("filtered application ConfigMap %q", name)
		}
	}
	for _, name := range []string{
		"gke-common-webhook-lock", "controller-lease", "sync-lock-lease",
		"controller-leader-election-1", "controller-heartbeat-1", "datadog-operator-lock-1",
		"cluster-autoscaler-status", "cluster-kubestore", "datadog-token", "kube-root-ca.certs",
	} {
		for _, op := range []string{"add", "update", "delete"} {
			if isNoisyResource("ConfigMap", name, op) != (op == "update") {
				t.Errorf("expected update-only filtering for %s %q", op, name)
			}
		}
	}
}

func TestConfigMapLockRenewalAndDataEdit(t *testing.T) {
	initMemoryTimeline(t)
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "db-lock-timeout", ResourceVersion: "1"},
		Data:       map[string]string{"timeout": "30s"},
	}
	client := fake.NewClientset(cm.DeepCopy())
	cfg := k8score.CacheConfig{
		Client:          client,
		ResourceTypes:   map[string]bool{k8score.ConfigMaps: true},
		DeferredTypes:   map[string]bool{},
		IsNoisyResource: isNoisyResource,
	}
	conn := &Connection{contextName: "test"}
	conn.configureTypedCallbacks(&cfg, func(ResourceChange, any, any) {})
	cache, err := k8score.NewResourceCache(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cache.Stop)

	maps := client.CoreV1().ConfigMaps(cm.Namespace)
	cm.ResourceVersion = "2"
	cm.Annotations = map[string]string{"control-plane.alpha.kubernetes.io/leader": `{"holderIdentity":"worker"}`}
	if _, err := maps.Update(t.Context(), cm.DeepCopy(), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	cm.ResourceVersion = "3"
	cm.Data["timeout"] = "5s"
	if _, err := maps.Update(t.Context(), cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	// The same informer delivers in order. A renewal ahead of the edit
	// would trigger a topology refresh even without a timeline row.
	for _, op := range []string{"add", "update"} {
		select {
		case change := <-cache.Changes():
			if change.Operation != op || (op == "update" && change.Diff == nil) {
				t.Fatalf("expected %s without an intervening renewal, got %+v", op, change)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("missing %s", op)
		}
	}
	rows, err := conn.TimelineStore().Query(t.Context(), timeline.QueryOptions{FilterPreset: "default"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Name != cm.Name || rows[0].Diff == nil || rows[0].Diff.Summary != "modified keys: [timeout]" {
		t.Fatalf("expected just the key change, got %+v", rows)
	}
}
