package k8s

import (
	"reflect"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/leaderelection/resourcelock"

	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/k8score"
)

func TestConfigMapNoiseNames(t *testing.T) {
	for _, name := range []string{
		"db-lock-timeout", "jwt-lease-settings", "feature-locked", "list-leases",
		"distributed-lock", "session-lease", "controller-leader-election-1", "controller-heartbeat-1",
	} {
		if isNoisyResource("ConfigMap", name, "update") {
			t.Errorf("filtered application ConfigMap %q", name)
		}
	}
	for _, name := range []string{
		"datadog-operator-lock-1", "datadog-leader-election",
		"cluster-autoscaler-status", "cluster-kubestore", "datadog-token", "kube-root-ca.certs",
	} {
		for _, op := range []string{"add", "update", "delete"} {
			if isNoisyResource("ConfigMap", name, op) != (op == "update") {
				t.Errorf("expected update-only filtering for %s %q", op, name)
			}
		}
	}
}

func TestConfigMapWebhookHeartbeatScope(t *testing.T) {
	const name = "gke-common-webhook-heartbeat"
	for _, tt := range []struct {
		namespace, name string
		noisy           bool
	}{
		{"kube-system", name, true},
		{"shop", name, false},
		{"kube-system", name + "-settings", false},
		{"kube-system", "my-webhook-heartbeat", false},
	} {
		old := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: tt.namespace, Name: tt.name},
			Data:       map[string]string{"timestamp": "2026-10-01T00:00:00Z"},
		}
		updated := old.DeepCopy()
		updated.Data["timestamp"] = "2026-10-01T00:00:15Z"
		if isNoisyResource("ConfigMap", tt.name, "update") || isNoisyConfigMapUpdate(old, updated) != tt.noisy {
			t.Errorf("expected noisy=%v for %s/%s", tt.noisy, tt.namespace, tt.name)
		}
	}
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: name}}
	if isNoisyConfigMapUpdate(svc, svc) {
		t.Error("filtered Service with the publisher name")
	}
}

const (
	leaderKey   = resourcelock.LeaderElectionRecordAnnotationKey
	firstRecord = `{"holderIdentity":"worker","leaseDurationSeconds":15,"acquireTime":"2026-10-01T00:00:00Z","renewTime":"2026-10-01T00:00:02Z","leaderTransitions":1}`
	nextRecord  = `{"holderIdentity":"worker","leaseDurationSeconds":15,"acquireTime":"2026-10-01T00:00:00Z","renewTime":"2026-10-01T00:00:04Z","leaderTransitions":1}`
)

func TestConfigMapLeaderRenewal(t *testing.T) {
	base := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
		Name: "arbitrary", ResourceVersion: "1", Annotations: map[string]string{leaderKey: firstRecord},
	}}
	renewed := base.DeepCopy()
	renewed.ResourceVersion = "2"
	renewed.Annotations[leaderKey] = nextRecord
	if !isConfigMapLeaderRenewal(base, renewed) {
		t.Fatal("expected a routine renewal regardless of name")
	}
	if base.Annotations[leaderKey] != firstRecord || base.ResourceVersion != "1" {
		t.Fatal("mutated the cached ConfigMap")
	}
	if isConfigMapLeaderRenewal(renewed, base) || isConfigMapLeaderRenewal(base, base) {
		t.Error("a renewal must advance the timestamp")
	}
	for name, edit := range map[string]func(*corev1.ConfigMap){
		"data":       func(cm *corev1.ConfigMap) { cm.Data = map[string]string{"timeout": "5s"} },
		"binary":     func(cm *corev1.ConfigMap) { cm.BinaryData = map[string][]byte{"policy": {1}} },
		"immutable":  func(cm *corev1.ConfigMap) { cm.Immutable = new(true) },
		"annotation": func(cm *corev1.ConfigMap) { cm.Annotations["other"] = "update" },
		"label":      func(cm *corev1.ConfigMap) { cm.Labels = map[string]string{"app": "api"} },
		"owner":      func(cm *corev1.ConfigMap) { cm.OwnerReferences = []metav1.OwnerReference{{UID: "new-owner"}} },
		"deletion":   func(cm *corev1.ConfigMap) { cm.DeletionTimestamp = &metav1.Time{} },
	} {
		updated := renewed.DeepCopy()
		edit(updated)
		original := updated.DeepCopy()
		if isConfigMapLeaderRenewal(base, updated) || !reflect.DeepEqual(original, updated) {
			t.Errorf("suppressed or mutated concurrent %s edit", name)
		}
	}
	for name, raw := range map[string]string{
		"removed":       "",
		"bad timestamp": strings.Replace(nextRecord, "2026-10-01T00:00:04Z", "invalid", 1),
		"invalid":       "{",
		"new leader":    strings.Replace(nextRecord, "worker", "other", 1),
		"transition":    strings.Replace(nextRecord, `"leaderTransitions":1`, `"leaderTransitions":2`, 1),
		"unknown":       strings.Replace(nextRecord, "}", `,"extra":true}`, 1),
		"duplicate":     strings.Replace(nextRecord, "}", `,"holderIdentity":"worker"}`, 1),
	} {
		updated := renewed.DeepCopy()
		updated.Annotations[leaderKey] = raw
		if isConfigMapLeaderRenewal(base, updated) {
			t.Errorf("suppressed %s lock record", name)
		}
	}
}

func TestConfigMapLockRenewalAndDataEdit(t *testing.T) {
	initMemoryTimeline(t)
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "distributed-lock", ResourceVersion: "1", Annotations: map[string]string{leaderKey: firstRecord}},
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
	// Updates made before the watch opens arrive as one, and the renewal is lost.
	if !WaitForTestWatch(client, "configmaps") {
		t.Fatal("no ConfigMap watch opened")
	}

	maps := client.CoreV1().ConfigMaps(cm.Namespace)
	cm.ResourceVersion = "2"
	cm.Annotations[leaderKey] = nextRecord
	if _, err := maps.Update(t.Context(), cm.DeepCopy(), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	cm.ResourceVersion = "3"
	cm.Annotations[leaderKey] = strings.Replace(nextRecord, "04Z", "06Z", 1)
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
