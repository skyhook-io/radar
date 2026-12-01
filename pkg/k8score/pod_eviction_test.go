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

func marshalStatus(t *testing.T, s metav1.Status) string {
	t.Helper()
	s.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestEvictPodOnceSendsSingleUIDPreconditionedPostWithoutRetries(t *testing.T) {
	var attempts atomic.Int32
	var lastMethod, lastPath string
	var lastEviction policyv1.Eviction
	statusCode := http.StatusCreated
	contentType := "application/json"
	rawBody := marshalStatus(t, metav1.Status{Status: metav1.StatusSuccess, Code: http.StatusCreated})

	cfg := &rest.Config{
		Host: "http://apiserver.test",
		Transport: k8sRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			attempts.Add(1)
			lastMethod = r.Method
			lastPath = r.URL.Path
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &lastEviction)
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", contentType)
			rec.WriteHeader(statusCode)
			_, _ = io.WriteString(rec, rawBody)
			return rec.Result(), nil
		}),
	}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Accepted eviction: single POST with UID precondition and NO ResourceVersion,
	// confirmed by decoded metav1.Status{Status: "Success"}.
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

	// 2. Status decoding, IsPodEvictionPDBDenied gating (429 + DisruptionBudgetCause only),
	// and MaxRetries(0) single-POST guarantees.
	pdbCause := &metav1.StatusDetails{Causes: []metav1.StatusCause{{Type: policyv1.DisruptionBudgetCause, Message: "budget blocked"}}}
	for _, tc := range []struct {
		name          string
		status        int
		contentType   string
		body          string
		wantPDBDenied bool
	}{
		{"pdb_429", http.StatusTooManyRequests, "application/json", marshalStatus(t, metav1.Status{Status: metav1.StatusFailure, Reason: metav1.StatusReasonTooManyRequests, Code: 429, Details: pdbCause}), true},
		{"pdb_403_k8s_1_37", http.StatusForbidden, "application/json", marshalStatus(t, metav1.Status{Status: metav1.StatusFailure, Reason: metav1.StatusReasonForbidden, Code: 403, Details: pdbCause}), false},
		{"plain_429", http.StatusTooManyRequests, "application/json", marshalStatus(t, metav1.Status{Status: metav1.StatusFailure, Reason: metav1.StatusReasonTooManyRequests, Code: 429}), false},
		{"plain_text_429", http.StatusTooManyRequests, "text/plain", "rate limited by gateway", false},
		{"empty_201_body", http.StatusCreated, "application/json", "", false},
		{"html_200_body", http.StatusOK, "text/html", "<html>ok</html>", false},
		{"empty_200_json", http.StatusOK, "application/json", `{}`, false},
		{"typeless_200_status_json", http.StatusOK, "application/json", `{"status":"Success"}`, false},
		{"missing_apiversion_200_status_json", http.StatusOK, "application/json", `{"kind":"Status","status":"Success"}`, false},
		{"non_status_200_pod", http.StatusOK, "application/json", `{"kind":"Pod","apiVersion":"v1","metadata":{"name":"web-1"}}`, false},
		{"non_success_200_status_pdb", http.StatusOK, "application/json", marshalStatus(t, metav1.Status{Status: metav1.StatusFailure, Reason: metav1.StatusReasonTooManyRequests, Code: 429, Details: pdbCause}), false},
		{"mismatched_403_status_pdb_429", http.StatusForbidden, "application/json", marshalStatus(t, metav1.Status{Status: metav1.StatusFailure, Reason: metav1.StatusReasonTooManyRequests, Code: 429, Details: pdbCause}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts.Store(0)
			statusCode, contentType, rawBody = tc.status, tc.contentType, tc.body
			res, err := EvictPodOnce(context.Background(), client, PodEvictionRequest{
				Namespace: "shop", Name: "web-1", UID: "pod-uid-1",
			})
			if err == nil || res != nil {
				t.Fatalf("EvictPodOnce = (%+v, %v), want error", res, err)
			}
			if attempts.Load() != 1 {
				t.Fatalf("eviction POST count = %d, want 1", attempts.Load())
			}
			if errors.Is(err, ErrPodEvictionPDBDenied) != tc.wantPDBDenied || IsPodEvictionPDBDenied(err) != tc.wantPDBDenied {
				t.Fatalf("PDB denied match = %v/%v, want %v (err=%v)", errors.Is(err, ErrPodEvictionPDBDenied), IsPodEvictionPDBDenied(err), tc.wantPDBDenied, err)
			}
		})
	}
}

func TestEvictPodOnceNoRetryWithRetryAfter(t *testing.T) {
	pdbCause := &metav1.StatusDetails{Causes: []metav1.StatusCause{{Type: policyv1.DisruptionBudgetCause, Message: "budget blocked"}}}
	for _, tc := range []struct {
		name          string
		status        int
		body          string
		wantPDBDenied bool
	}{
		{
			name:          "generic_429_with_retry_after",
			status:        http.StatusTooManyRequests,
			body:          marshalStatus(t, metav1.Status{Status: metav1.StatusFailure, Reason: metav1.StatusReasonTooManyRequests, Code: 429}),
			wantPDBDenied: false,
		},
		{
			name:          "pdb_429_with_retry_after",
			status:        http.StatusTooManyRequests,
			body:          marshalStatus(t, metav1.Status{Status: metav1.StatusFailure, Reason: metav1.StatusReasonTooManyRequests, Code: 429, Details: pdbCause}),
			wantPDBDenied: true,
		},
		{
			name:          "503_with_retry_after",
			status:        http.StatusServiceUnavailable,
			body:          marshalStatus(t, metav1.Status{Status: metav1.StatusFailure, Reason: metav1.StatusReasonServiceUnavailable, Code: 503}),
			wantPDBDenied: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			cfg := &rest.Config{
				Host: "http://apiserver.test",
				Transport: k8sRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					attempts.Add(1)
					rec := httptest.NewRecorder()
					rec.Header().Set("Content-Type", "application/json")
					rec.Header().Set("Retry-After", "1")
					rec.WriteHeader(tc.status)
					_, _ = io.WriteString(rec, tc.body)
					return rec.Result(), nil
				}),
			}
			// Raw kubernetes.NewForConfig (without WrapSingleAttemptWriteHTTPClient)
			// directly pins EvictPodOnce's own MaxRetries(0) guard.
			client, err := kubernetes.NewForConfig(cfg)
			if err != nil {
				t.Fatal(err)
			}
			res, err := EvictPodOnce(context.Background(), client, PodEvictionRequest{
				Namespace: "shop", Name: "web-1", UID: "pod-uid-1",
			})
			if err == nil || res != nil {
				t.Fatalf("EvictPodOnce = (%+v, %v), want error", res, err)
			}
			if attempts.Load() != 1 {
				t.Fatalf("eviction POST attempts = %d, want 1", attempts.Load())
			}
			if errors.Is(err, ErrPodEvictionPDBDenied) != tc.wantPDBDenied {
				t.Fatalf("PDB denied = %v, want %v (err=%v)", errors.Is(err, ErrPodEvictionPDBDenied), tc.wantPDBDenied, err)
			}
		})
	}
}
