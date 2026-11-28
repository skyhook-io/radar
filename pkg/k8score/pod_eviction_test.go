package k8score

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
)

func TestAssessPodEvictionV1SafetyRulesAndDaemonSetAllowance(t *testing.T) {
	webSelector := &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}

	tests := []struct {
		name        string
		pod         corev1.Pod
		pdbs        []policyv1.PodDisruptionBudget
		wantAllowed bool
		wantRefusal PodEvictionRefusalCode
		wantSame    bool
		wantBlock   bool
		wantBypass  bool
	}{
		{
			name:        "managed running pod allowed with visible PDB",
			pod:         drainTestPod("web-1"),
			pdbs:        []policyv1.PodDisruptionBudget{pdb("shop", "web-pdb", webSelector, 1)},
			wantAllowed: true,
		},
		{
			name:        "managed running pod allowed with blocking PDB advisory",
			pod:         drainTestPod("web-1"),
			pdbs:        []policyv1.PodDisruptionBudget{pdb("shop", "web-pdb", webSelector, 0)},
			wantAllowed: true,
			wantBlock:   true,
		},
		{
			name:        "single DaemonSet pod is allowed and marked recreated on same node",
			pod:         drainTestPod("agent-1", withOwner("DaemonSet", true)),
			wantAllowed: true,
			wantSame:    true,
		},
		{
			name:        "pending managed pod allowed and bypasses PDB",
			pod:         drainTestPod("web-pending", withPhase(corev1.PodPending)),
			pdbs:        []policyv1.PodDisruptionBudget{pdb("shop", "web-pdb", webSelector, 0)},
			wantAllowed: true,
			wantBypass:  true,
		},
		{
			name:        "succeeded pod refused as terminal",
			pod:         drainTestPod("done", withPhase(corev1.PodSucceeded)),
			wantAllowed: false,
			wantRefusal: PodEvictionRefusalTerminal,
		},
		{
			name:        "failed pod refused as terminal",
			pod:         drainTestPod("failed", withPhase(corev1.PodFailed)),
			wantAllowed: false,
			wantRefusal: PodEvictionRefusalTerminal,
		},
		{
			name:        "mirror pod refused as mirror even without owner",
			pod:         drainTestPod("kube-proxy-static", withoutOwner, withMirror),
			wantAllowed: false,
			wantRefusal: PodEvictionRefusalMirror,
		},
		{
			name:        "terminating pod refused",
			pod:         drainTestPod("dying", withDeletionTimestamp),
			wantAllowed: false,
			wantRefusal: PodEvictionRefusalTerminating,
		},
		{
			name:        "unmanaged pod refused",
			pod:         drainTestPod("bare", withoutOwner),
			wantAllowed: false,
			wantRefusal: PodEvictionRefusalUnmanaged,
		},
		{
			name:        "non-controller owner refused as unmanaged",
			pod:         drainTestPod("non-ctrl", withOwner("ReplicaSet", false)),
			wantAllowed: false,
			wantRefusal: PodEvictionRefusalUnmanaged,
		},
		{
			name:        "emptyDir pod refused as unsafe local data",
			pod:         drainTestPod("scratch", withEmptyDir),
			wantAllowed: false,
			wantRefusal: PodEvictionRefusalLocalData,
		},
		{
			name:        "DaemonSet pod with emptyDir still refused as unsafe local data",
			pod:         drainTestPod("agent-scratch", withOwner("DaemonSet", true), withEmptyDir),
			wantAllowed: false,
			wantRefusal: PodEvictionRefusalLocalData,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.pod.UID = "pod-uid-1"
			got := AssessPodEviction(tt.pod, tt.pdbs)
			if got.Allowed != tt.wantAllowed || got.RefusalCode != tt.wantRefusal {
				t.Fatalf("got allowed=%v refusal=%q (%s), want allowed=%v refusal=%q",
					got.Allowed, got.RefusalCode, got.Reason, tt.wantAllowed, tt.wantRefusal)
			}
			if got.Reason == "" {
				t.Fatalf("every assessment must include an operator-facing reason")
			}
			if got.RecreatedOnSameNode != tt.wantSame {
				t.Fatalf("recreatedOnSameNode = %v, want %v", got.RecreatedOnSameNode, tt.wantSame)
			}
			if got.PDBMayBlock != tt.wantBlock {
				t.Fatalf("pdbMayBlock = %v, want %v", got.PDBMayBlock, tt.wantBlock)
			}
			if got.BypassesPDB != tt.wantBypass {
				t.Fatalf("bypassesPDB = %v, want %v", got.BypassesPDB, tt.wantBypass)
			}
			if tt.wantAllowed && got.Controller == nil {
				t.Fatalf("allowed pod must expose its managing controller")
			}
			if tt.wantBlock && (got.BlockingPDB == "" || got.PDBReason == "" || len(got.MatchingPDBs) == 0) {
				t.Fatalf("blocking PDB advisory must name the PDB and reason: %+v", got)
			}
		})
	}
}

func TestPlanPodEvictionIsReadOnlyAndHandlesPDBVisibility(t *testing.T) {
	t.Run("reads pod and PDBs for eligible pod without mutating", func(t *testing.T) {
		p := drainTestPod("web-1")
		p.UID = "uid-web-1"
		budget := pdb("shop", "web-pdb", &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}, 0)
		client := fake.NewSimpleClientset(&p, &budget)

		plan, err := PlanPodEviction(context.Background(), client, "shop", "web-1")
		if err != nil {
			t.Fatalf("PlanPodEviction: %v", err)
		}
		if !plan.Allowed || !plan.PDBsEvaluated || !plan.PDBMayBlock || plan.BlockingPDB != "shop/web-pdb" {
			t.Fatalf("unexpected plan: %+v", plan)
		}
		if len(plan.MatchingPDBs) != 1 || plan.MatchingPDBs[0] != "shop/web-pdb" {
			t.Fatalf("unexpected matching PDBs: %v", plan.MatchingPDBs)
		}
		for _, a := range client.Actions() {
			if a.GetVerb() != "get" && a.GetVerb() != "list" {
				t.Fatalf("plan must be read-only, saw %s %s", a.GetVerb(), a.GetResource().Resource)
			}
		}
	})

	t.Run("reports PDB list denial without failing the plan", func(t *testing.T) {
		p := drainTestPod("web-1")
		p.UID = "uid-web-1"
		client := fake.NewSimpleClientset(&p)
		client.PrependReactor("list", "poddisruptionbudgets", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "policy", Resource: "poddisruptionbudgets"}, "", errors.New("denied"))
		})

		plan, err := PlanPodEviction(context.Background(), client, "shop", "web-1")
		if err != nil {
			t.Fatalf("PlanPodEviction: %v", err)
		}
		if !plan.Allowed || plan.PDBsEvaluated || plan.PDBError == "" || plan.PDBChecked {
			t.Fatalf("unevaluated PDBs must be explicitly reported: %+v", plan)
		}
	})

	t.Run("skips PDB list when pod is refused", func(t *testing.T) {
		p := drainTestPod("bare", withoutOwner)
		p.UID = "uid-bare"
		client := fake.NewSimpleClientset(&p)
		client.PrependReactor("list", "poddisruptionbudgets", func(k8stesting.Action) (bool, runtime.Object, error) {
			t.Fatal("must not list PDBs for a refused pod")
			return true, nil, nil
		})

		plan, err := PlanPodEviction(context.Background(), client, "shop", "bare")
		if err != nil {
			t.Fatalf("PlanPodEviction: %v", err)
		}
		if plan.Allowed || plan.RefusalCode != PodEvictionRefusalUnmanaged {
			t.Fatalf("unexpected refused plan: %+v", plan)
		}
	})
}

func TestEvictPodOnceValidatesMandatoryUIDAndNeverRetriesOrFallsBackToDelete(t *testing.T) {
	t.Run("requires mandatory Pod UID before any API call", func(t *testing.T) {
		client := fake.NewSimpleClientset()
		_, err := EvictPodOnce(context.Background(), client, PodEvictionRequest{
			Namespace: "shop",
			Name:      "web-1",
		})
		if !errors.Is(err, ErrPodEvictionUIDRequired) {
			t.Fatalf("err = %v, want ErrPodEvictionUIDRequired", err)
		}
		if len(client.Actions()) != 0 {
			t.Fatalf("expected 0 API calls when UID is missing, got %d", len(client.Actions()))
		}
	})

	pdbDenied := &apierrors.StatusError{
		ErrStatus: metav1.Status{
			Status:  metav1.StatusFailure,
			Code:    http.StatusTooManyRequests,
			Reason:  metav1.StatusReasonTooManyRequests,
			Message: "Cannot evict pod as it would violate the pod's disruption budget.",
			Details: &metav1.StatusDetails{
				RetryAfterSeconds: 5,
				Causes: []metav1.StatusCause{{
					Type:    "DisruptionBudget",
					Message: "The disruption budget web-pdb needs 1 healthy pods and has 1 currently",
				}},
			},
		},
	}
	multiPDB := &apierrors.StatusError{
		ErrStatus: metav1.Status{
			Status:  metav1.StatusFailure,
			Code:    http.StatusInternalServerError,
			Reason:  metav1.StatusReasonInternalError,
			Message: "This pod has more than one PodDisruptionBudget, which the eviction subresource does not support.",
		},
	}
	apiThrottle := apierrors.NewTooManyRequests("Too many requests, please try again later.", 3)
	notFound := apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, "web-1")
	uidMismatch := apierrors.NewConflict(schema.GroupResource{Resource: "pods"}, "web-1", errors.New("the UID in the precondition (uid-old) does not match the UID in record (uid-new)"))
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "web-1", errors.New("cannot create pods/eviction"))
	unauth := apierrors.NewUnauthorized("token expired")
	rejected := apierrors.NewInvalid(schema.GroupKind{Kind: "Eviction"}, "web-1", nil)
	unavailable := apierrors.NewServiceUnavailable("apiserver shutting down")
	transportErr := io.ErrUnexpectedEOF

	cases := []struct {
		name        string
		apiErr      error
		wantOutcome PodEvictionOutcome
		wantErr     error
		wantRetry   int32
	}{
		{name: "accepted", apiErr: nil, wantOutcome: PodEvictionAccepted},
		{name: "PDB denial 429", apiErr: pdbDenied, wantOutcome: PodEvictionBlockedByPDB, wantErr: ErrPodEvictionPDBDenied, wantRetry: 5},
		{name: "multiple PDB denial 500", apiErr: multiPDB, wantOutcome: PodEvictionBlockedByPDB, wantErr: ErrPodEvictionPDBDenied},
		{name: "API server throttle 429", apiErr: apiThrottle, wantOutcome: PodEvictionThrottled, wantErr: ErrPodEvictionThrottled, wantRetry: 3},
		{name: "disappeared pod 404", apiErr: notFound, wantOutcome: PodEvictionNotFound, wantErr: ErrPodEvictionNotFound},
		{name: "UID precondition conflict 409", apiErr: uidMismatch, wantOutcome: PodEvictionPreconditionFailed, wantErr: ErrPodEvictionPreconditionFailed},
		{name: "caller RBAC forbidden 403", apiErr: forbidden, wantOutcome: PodEvictionPermissionDenied, wantErr: ErrPodEvictionPermissionDenied},
		{name: "caller unauthorized 401", apiErr: unauth, wantOutcome: PodEvictionPermissionDenied, wantErr: ErrPodEvictionPermissionDenied},
		{name: "explicit API rejection 422", apiErr: rejected, wantOutcome: PodEvictionRejected, wantErr: ErrPodEvictionRejected},
		{name: "503 ambiguous server outcome", apiErr: unavailable, wantOutcome: PodEvictionUnknownOutcome, wantErr: ErrPodEvictionUnknownOutcome},
		{name: "transport EOF unknown outcome", apiErr: transportErr, wantOutcome: PodEvictionUnknownOutcome, wantErr: ErrPodEvictionUnknownOutcome},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := fake.NewSimpleClientset()
			attempts := 0
			var seenEviction *policyv1.Eviction
			client.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
				if a.GetSubresource() != "eviction" {
					return false, nil, nil
				}
				attempts++
				seenEviction = a.(k8stesting.CreateAction).GetObject().(*policyv1.Eviction)
				return true, nil, tc.apiErr
			})

			gp := int64(30)
			res, err := EvictPodOnce(context.Background(), client, PodEvictionRequest{
				Namespace:          "shop",
				Name:               "web-1",
				UID:                "uid-1",
				GracePeriodSeconds: &gp,
			})
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !res.Accepted {
					t.Fatalf("expected Accepted=true, got %+v", res)
				}
			} else {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if res == nil || res.Accepted {
					t.Fatalf("expected non-nil Accepted=false result, got %+v", res)
				}
			}
			if res.Outcome != tc.wantOutcome || res.RetryAfterSeconds != tc.wantRetry {
				t.Fatalf("result = %+v, want outcome=%q retryAfter=%d", res, tc.wantOutcome, tc.wantRetry)
			}
			if attempts != 1 {
				t.Fatalf("attempts = %d, single-pod eviction must execute exactly once without retries", attempts)
			}
			for _, a := range client.Actions() {
				if a.GetVerb() == "delete" {
					t.Fatalf("single-pod eviction must never fall back to DELETE")
				}
			}
			if seenEviction == nil || seenEviction.DeleteOptions == nil || seenEviction.DeleteOptions.Preconditions == nil ||
				seenEviction.DeleteOptions.Preconditions.UID == nil || *seenEviction.DeleteOptions.Preconditions.UID != "uid-1" {
				t.Fatalf("eviction request missing mandatory UID precondition: %+v", seenEviction)
			}
			if seenEviction.DeleteOptions.GracePeriodSeconds == nil || *seenEviction.DeleteOptions.GracePeriodSeconds != 30 {
				t.Fatalf("eviction request missing gracePeriodSeconds=30: %+v", seenEviction.DeleteOptions)
			}
		})
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonStatusResponse(code int, status metav1.Status) *http.Response {
	body, _ := json.Marshal(status)
	return &http.Response{
		StatusCode: code,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(body)),
	}
}

// Real client-go HTTP wire test verifies the exact policy/v1 wire payload,
// UID reuse rejection (409 Conflict), and non-retried unknown transport failure.
func TestEvictPodOnceWireRequestUIDReuseAndTransportUnknownOutcome(t *testing.T) {
	var (
		mu             sync.Mutex
		currentUID     = types.UID("pod-uid-old")
		dropConnection bool
		requests       int
		lastMethod     string
		lastPath       string
		lastBody       policyv1.Eviction
	)

	transport := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		requests++
		lastMethod = r.Method
		lastPath = r.URL.Path
		drop := dropConnection
		liveUID := currentUID
		mu.Unlock()

		if drop {
			return nil, io.ErrUnexpectedEOF
		}

		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		var ev policyv1.Eviction
		if err := json.Unmarshal(raw, &ev); err != nil {
			return jsonStatusResponse(http.StatusBadRequest, metav1.Status{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
				Status:   metav1.StatusFailure,
				Code:     http.StatusBadRequest,
				Reason:   metav1.StatusReasonBadRequest,
				Message:  err.Error(),
			}), nil
		}
		mu.Lock()
		lastBody = ev
		mu.Unlock()

		if ev.DeleteOptions == nil || ev.DeleteOptions.Preconditions == nil || ev.DeleteOptions.Preconditions.UID == nil {
			return jsonStatusResponse(http.StatusBadRequest, metav1.Status{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
				Status:   metav1.StatusFailure,
				Code:     http.StatusBadRequest,
				Reason:   metav1.StatusReasonBadRequest,
				Message:  "missing UID precondition",
			}), nil
		}
		if *ev.DeleteOptions.Preconditions.UID != liveUID {
			return jsonStatusResponse(http.StatusConflict, metav1.Status{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
				Status:   metav1.StatusFailure,
				Code:     http.StatusConflict,
				Reason:   metav1.StatusReasonConflict,
				Message:  "the UID in the precondition does not match the UID in record",
			}), nil
		}

		return jsonStatusResponse(http.StatusCreated, metav1.Status{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
			Status:   metav1.StatusSuccess,
			Code:     http.StatusCreated,
		}), nil
	})

	client, err := kubernetes.NewForConfig(&rest.Config{
		Host:          "https://apiserver.local",
		Transport:     transport,
		ContentConfig: rest.ContentConfig{ContentType: "application/json"},
	})
	if err != nil {
		t.Fatalf("kubernetes.NewForConfig: %v", err)
	}

	// Simulate pod name reuse: the original pod was replaced by a new pod with the same name.
	mu.Lock()
	currentUID = "pod-uid-recreated"
	mu.Unlock()

	gp := int64(15)
	res, err := EvictPodOnce(context.Background(), client, PodEvictionRequest{
		Namespace:          "shop",
		Name:               "web-0",
		UID:                "pod-uid-old",
		GracePeriodSeconds: &gp,
		DryRun:             true,
	})
	if !errors.Is(err, ErrPodEvictionPreconditionFailed) || !apierrors.IsConflict(err) {
		t.Fatalf("reused name with stale UID must return ErrPodEvictionPreconditionFailed (409), got %v", err)
	}
	if res == nil || res.Outcome != PodEvictionPreconditionFailed || res.Accepted {
		t.Fatalf("unexpected result on UID mismatch: %+v", res)
	}

	mu.Lock()
	gotMethod, gotPath, gotBody, gotRequests := lastMethod, lastPath, lastBody, requests
	mu.Unlock()
	if gotRequests != 1 || gotMethod != http.MethodPost || gotPath != "/api/v1/namespaces/shop/pods/web-0/eviction" {
		t.Fatalf("unexpected wire request: count=%d %s %s", gotRequests, gotMethod, gotPath)
	}
	if gotBody.APIVersion != "policy/v1" || gotBody.Kind != "Eviction" || gotBody.Name != "web-0" || gotBody.Namespace != "shop" {
		t.Fatalf("unexpected eviction envelope: %+v", gotBody)
	}
	if gotBody.DeleteOptions == nil || gotBody.DeleteOptions.Preconditions == nil ||
		gotBody.DeleteOptions.Preconditions.UID == nil || *gotBody.DeleteOptions.Preconditions.UID != "pod-uid-old" ||
		gotBody.DeleteOptions.GracePeriodSeconds == nil || *gotBody.DeleteOptions.GracePeriodSeconds != 15 ||
		len(gotBody.DeleteOptions.DryRun) != 1 || gotBody.DeleteOptions.DryRun[0] != metav1.DryRunAll {
		t.Fatalf("unexpected wire deleteOptions: %+v", gotBody.DeleteOptions)
	}

	// Evicting with the current recreated UID succeeds on the wire.
	res, err = EvictPodOnce(context.Background(), client, PodEvictionRequest{
		Namespace: "shop",
		Name:      "web-0",
		UID:       "pod-uid-recreated",
	})
	if err != nil || !res.Accepted || res.Outcome != PodEvictionAccepted {
		t.Fatalf("matching UID eviction failed: res=%+v err=%v", res, err)
	}

	// Abrupt transport drop yields unknown outcome and is never retried.
	mu.Lock()
	dropConnection = true
	beforeDrop := requests
	mu.Unlock()
	res, err = EvictPodOnce(context.Background(), client, PodEvictionRequest{
		Namespace: "shop",
		Name:      "web-0",
		UID:       "pod-uid-recreated",
	})
	if !errors.Is(err, ErrPodEvictionUnknownOutcome) || res == nil || res.Outcome != PodEvictionUnknownOutcome || res.Accepted {
		t.Fatalf("transport drop must return ErrPodEvictionUnknownOutcome, got res=%+v err=%v", res, err)
	}
	mu.Lock()
	afterDrop := requests
	mu.Unlock()
	if afterDrop-beforeDrop != 1 {
		t.Fatalf("transport drop issued %d requests, must never retry", afterDrop-beforeDrop)
	}
}
