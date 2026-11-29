package k8score

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

type k8sRoundTripFunc func(*http.Request) (*http.Response, error)

func (f k8sRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func managedPod(name, controllerKind string) corev1.Pod {
	isCtrl := true
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "shop",
			Name:      name,
			UID:       "uid-" + types.UID(name),
			Labels:    map[string]string{"app": "web"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       controllerKind,
				Name:       "web-owner",
				UID:        "owner-uid-1",
				Controller: &isCtrl,
			}},
		},
		Spec:   corev1.PodSpec{NodeName: "node-1"},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

func TestAssessPodEvictionSafetyAndPDBs(t *testing.T) {
	now := metav1.Now()
	for _, tc := range []struct {
		name string
		pod  corev1.Pod
		want PodEvictionRefusalCode
	}{
		{"succeeded", func() corev1.Pod { p := managedPod("p", "ReplicaSet"); p.Status.Phase = corev1.PodSucceeded; return p }(), PodEvictionRefusalTerminal},
		{"failed", func() corev1.Pod { p := managedPod("p", "ReplicaSet"); p.Status.Phase = corev1.PodFailed; return p }(), PodEvictionRefusalTerminal},
		{"mirror", func() corev1.Pod {
			p := managedPod("p", "Node")
			p.Annotations = map[string]string{corev1.MirrorPodAnnotationKey: "hash"}
			return p
		}(), PodEvictionRefusalMirror},
		{"terminating", func() corev1.Pod { p := managedPod("p", "ReplicaSet"); p.DeletionTimestamp = &now; return p }(), PodEvictionRefusalTerminating},
		{"unmanaged", corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "bare", UID: "u1"}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}, PodEvictionRefusalUnmanaged},
		{"emptyDir", func() corev1.Pod {
			p := managedPod("p", "ReplicaSet")
			p.Spec.Volumes = []corev1.Volume{{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
			return p
		}(), PodEvictionRefusalLocalData},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := AssessPodEviction(tc.pod, nil)
			if a.Allowed || a.RefusalCode != tc.want {
				t.Fatalf("AssessPodEviction(%s) = {Allowed:%v Code:%q}, want false/%q", tc.name, a.Allowed, a.RefusalCode, tc.want)
			}
		})
	}

	// DaemonSet pod is allowed with RecreatedOnSameNode=true.
	ds := AssessPodEviction(managedPod("ds-pod", "DaemonSet"), []policyv1.PodDisruptionBudget{})
	if !ds.Allowed || !ds.RecreatedOnSameNode || !ds.PDBChecked {
		t.Fatalf("DaemonSet assessment = %+v", ds)
	}

	// ReplicaSet pod matching a blocking PDB reports PDBMayBlock=true.
	pdb := policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web-pdb"},
		Spec:       policyv1.PodDisruptionBudgetSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}},
		Status:     policyv1.PodDisruptionBudgetStatus{DisruptionsAllowed: 0, ExpectedPods: 1},
	}
	rsPod := managedPod("web-1", "ReplicaSet")
	rsPod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	blocked := AssessPodEviction(rsPod, []policyv1.PodDisruptionBudget{pdb})
	if !blocked.Allowed || !blocked.PDBChecked || !blocked.PDBMayBlock || blocked.BlockingPDB != "shop/web-pdb" {
		t.Fatalf("blocking PDB assessment = %+v", blocked)
	}
}

func TestEvictPodOnceSendsSingleUIDPreconditionedPostWithoutRetries(t *testing.T) {
	var attempts atomic.Int32
	var lastMethod, lastPath string
	var lastEviction policyv1.Eviction
	statusCode := http.StatusCreated
	var statusBody any = map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Success"}

	cfg := &rest.Config{
		Host: "http://apiserver.test",
		Transport: k8sRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			attempts.Add(1)
			lastMethod = r.Method
			lastPath = r.URL.Path
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &lastEviction)
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			rec.WriteHeader(statusCode)
			_ = json.NewEncoder(rec).Encode(statusBody)
			return rec.Result(), nil
		}),
	}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Accepted eviction: single POST with UID precondition and NO ResourceVersion.
	res, err := EvictPodOnce(context.Background(), client, PodEvictionRequest{
		Namespace: "shop", Name: "web-1", UID: "pod-uid-1",
	})
	if err != nil || res == nil || !res.Accepted {
		t.Fatalf("EvictPodOnce = (%+v, %v)", res, err)
	}
	if attempts.Load() != 1 || lastMethod != http.MethodPost || lastPath != "/api/v1/namespaces/shop/pods/web-1/eviction" {
		t.Fatalf("attempts=%d method=%s path=%s", attempts.Load(), lastMethod, lastPath)
	}
	if lastEviction.DeleteOptions == nil || lastEviction.DeleteOptions.Preconditions == nil ||
		lastEviction.DeleteOptions.Preconditions.UID == nil || *lastEviction.DeleteOptions.Preconditions.UID != "pod-uid-1" ||
		lastEviction.DeleteOptions.Preconditions.ResourceVersion != nil {
		t.Fatalf("unexpected eviction preconditions: %+v", lastEviction.DeleteOptions)
	}

	// 2. 429 PDB denial: MaxRetries(0) sends precisely ONE request (no retries!) and wraps ErrPodEvictionPDBDenied.
	attempts.Store(0)
	statusCode = http.StatusTooManyRequests
	statusBody = map[string]any{
		"kind": "Status", "apiVersion": "v1", "status": "Failure",
		"message": "Cannot evict pod as it would violate the pod's disruption budget.",
		"reason":  "TooManyRequests", "code": 429,
		"details": map[string]any{"causes": []any{map[string]any{"reason": "DisruptionBudget", "message": "cannot evict pod"}}},
	}
	_, err = EvictPodOnce(context.Background(), client, PodEvictionRequest{
		Namespace: "shop", Name: "web-1", UID: "pod-uid-1",
	})
	if !errors.Is(err, ErrPodEvictionPDBDenied) {
		t.Fatalf("expected ErrPodEvictionPDBDenied, got %v", err)
	}
	if attempts.Load() != 1 {
		t.Fatalf("429 PDB denial retried: attempts = %d, want 1", attempts.Load())
	}
}
