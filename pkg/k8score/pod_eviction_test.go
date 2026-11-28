package k8score

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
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
		if !plan.Allowed || !plan.PDBChecked || !plan.PDBMayBlock || plan.BlockingPDB != "shop/web-pdb" {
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
		if !plan.Allowed || plan.PDBChecked || plan.PDBError == "" {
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

func TestEvictPodOnceValidatesMandatoryUIDAndPreservesAPIErrors(t *testing.T) {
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
	apiThrottle := apierrors.NewTooManyRequests("Too many requests, please try again later.", 3)
	notFound := apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, "web-1")
	uidMismatch := apierrors.NewConflict(schema.GroupResource{Resource: "pods"}, "web-1", errors.New("UID mismatch"))
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "web-1", errors.New("cannot create pods/eviction"))
	unauth := apierrors.NewUnauthorized("token expired")
	rejected := apierrors.NewInvalid(schema.GroupKind{Kind: "Eviction"}, "web-1", nil)
	unavailable := apierrors.NewServiceUnavailable("apiserver shutting down")
	transportErr := io.ErrUnexpectedEOF

	cases := []struct {
		name   string
		apiErr error
		check  func(t *testing.T, res *PodEvictionResult, err error)
	}{
		{
			name: "accepted",
			check: func(t *testing.T, res *PodEvictionResult, err error) {
				if err != nil || res == nil || !res.Accepted {
					t.Fatalf("want accepted result, got res=%+v err=%v", res, err)
				}
			},
		},
		{
			name:   "PDB denial 429 carries DisruptionBudget cause",
			apiErr: pdbDenied,
			check: func(t *testing.T, res *PodEvictionResult, err error) {
				delay, ok := apierrors.SuggestsClientDelay(err)
				if res != nil || !errors.Is(err, ErrPodEvictionPDBDenied) || !apierrors.IsTooManyRequests(err) || !ok || delay != 5 {
					t.Fatalf("got res=%+v err=%v delay=(%d,%v)", res, err, delay, ok)
				}
			},
		},
		{
			name:   "API server throttle 429 is not guessed as PDB denial",
			apiErr: apiThrottle,
			check: func(t *testing.T, res *PodEvictionResult, err error) {
				delay, ok := apierrors.SuggestsClientDelay(err)
				if res != nil || errors.Is(err, ErrPodEvictionPDBDenied) || !apierrors.IsTooManyRequests(err) || !ok || delay != 3 {
					t.Fatalf("got res=%+v err=%v delay=(%d,%v)", res, err, delay, ok)
				}
			},
		},
		{
			name:   "disappeared pod 404",
			apiErr: notFound,
			check: func(t *testing.T, _ *PodEvictionResult, err error) {
				if !apierrors.IsNotFound(err) {
					t.Fatalf("want NotFound, got %v", err)
				}
			},
		},
		{
			name:   "UID precondition conflict 409",
			apiErr: uidMismatch,
			check: func(t *testing.T, _ *PodEvictionResult, err error) {
				if !apierrors.IsConflict(err) {
					t.Fatalf("want Conflict, got %v", err)
				}
			},
		},
		{
			name:   "caller RBAC forbidden 403",
			apiErr: forbidden,
			check: func(t *testing.T, _ *PodEvictionResult, err error) {
				if !apierrors.IsForbidden(err) {
					t.Fatalf("want Forbidden, got %v", err)
				}
			},
		},
		{
			name:   "caller unauthorized 401",
			apiErr: unauth,
			check: func(t *testing.T, _ *PodEvictionResult, err error) {
				if !apierrors.IsUnauthorized(err) {
					t.Fatalf("want Unauthorized, got %v", err)
				}
			},
		},
		{
			name:   "explicit API rejection 422",
			apiErr: rejected,
			check: func(t *testing.T, _ *PodEvictionResult, err error) {
				if !apierrors.IsInvalid(err) {
					t.Fatalf("want Invalid, got %v", err)
				}
			},
		},
		{
			name:   "503 ambiguous server outcome",
			apiErr: unavailable,
			check: func(t *testing.T, _ *PodEvictionResult, err error) {
				if !apierrors.IsServiceUnavailable(err) {
					t.Fatalf("want ServiceUnavailable, got %v", err)
				}
			},
		},
		{
			name:   "transport EOF unknown outcome",
			apiErr: transportErr,
			check: func(t *testing.T, _ *PodEvictionResult, err error) {
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatalf("want ErrUnexpectedEOF, got %v", err)
				}
			},
		},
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

			res, err := EvictPodOnce(context.Background(), client, PodEvictionRequest{
				Namespace: "shop",
				Name:      "web-1",
				UID:       "uid-1",
			})
			tc.check(t, res, err)
			if attempts != 1 {
				t.Fatalf("attempts = %d, single-pod eviction must execute once without retries", attempts)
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
			if seenEviction.DeleteOptions.GracePeriodSeconds != nil || len(seenEviction.DeleteOptions.DryRun) != 0 {
				t.Fatalf("v1 reviewed eviction must not set gracePeriodSeconds or dryRun: %+v", seenEviction.DeleteOptions)
			}
		})
	}
}

func writeJSONStatus(w http.ResponseWriter, code int, retryAfter string, status metav1.Status) {
	w.Header().Set("Content-Type", "application/json")
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(status)
}

// Loopback HTTP test exercises the real client-go policy REST pipeline to prove
// MaxRetries(0) issues exactly one HTTP POST on 429 + Retry-After (both PDB
// denial and API throttling), enforces the UID precondition on the wire, and
// never retries after an abruptly closed connection.
func TestEvictPodOnceLoopbackSinglePostOn429RetryAfterAndUIDPrecondition(t *testing.T) {
	type responseMode int
	const (
		modeNormal responseMode = iota
		modePDB429
		modeThrottle429
		modeDropConnection
	)

	var (
		mu         sync.Mutex
		mode       = modePDB429
		currentUID = types.UID("pod-uid-recreated")
		requests   int
		lastMethod string
		lastPath   string
		lastBody   policyv1.Eviction
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		lastMethod = r.Method
		lastPath = r.URL.Path
		m := mode
		liveUID := currentUID
		mu.Unlock()

		if m == modeDropConnection {
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			return
		}

		var ev policyv1.Eviction
		if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
			writeJSONStatus(w, http.StatusBadRequest, "", metav1.Status{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
				Status:   metav1.StatusFailure,
				Code:     http.StatusBadRequest,
				Reason:   metav1.StatusReasonBadRequest,
				Message:  err.Error(),
			})
			return
		}
		mu.Lock()
		lastBody = ev
		mu.Unlock()

		switch m {
		case modePDB429:
			writeJSONStatus(w, http.StatusTooManyRequests, "1", metav1.Status{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
				Status:   metav1.StatusFailure,
				Code:     http.StatusTooManyRequests,
				Reason:   metav1.StatusReasonTooManyRequests,
				Message:  "Cannot evict pod as it would violate the pod's disruption budget.",
				Details: &metav1.StatusDetails{
					RetryAfterSeconds: 1,
					Causes: []metav1.StatusCause{{
						Type:    "DisruptionBudget",
						Message: "The disruption budget web-pdb needs 1 healthy pods and has 1 currently",
					}},
				},
			})
			return
		case modeThrottle429:
			writeJSONStatus(w, http.StatusTooManyRequests, "1", metav1.Status{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
				Status:   metav1.StatusFailure,
				Code:     http.StatusTooManyRequests,
				Reason:   metav1.StatusReasonTooManyRequests,
				Message:  "Too many requests, please try again later.",
				Details:  &metav1.StatusDetails{RetryAfterSeconds: 1},
			})
			return
		}

		if ev.DeleteOptions == nil || ev.DeleteOptions.Preconditions == nil || ev.DeleteOptions.Preconditions.UID == nil {
			writeJSONStatus(w, http.StatusBadRequest, "", metav1.Status{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
				Status:   metav1.StatusFailure,
				Code:     http.StatusBadRequest,
				Reason:   metav1.StatusReasonBadRequest,
				Message:  "missing UID precondition",
			})
			return
		}
		if *ev.DeleteOptions.Preconditions.UID != liveUID {
			writeJSONStatus(w, http.StatusConflict, "", metav1.Status{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
				Status:   metav1.StatusFailure,
				Code:     http.StatusConflict,
				Reason:   metav1.StatusReasonConflict,
				Message:  "the UID in the precondition does not match the UID in record",
			})
			return
		}

		writeJSONStatus(w, http.StatusCreated, "", metav1.Status{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
			Status:   metav1.StatusSuccess,
			Code:     http.StatusCreated,
		})
	}))
	defer srv.Close()

	client, err := kubernetes.NewForConfig(&rest.Config{
		Host:          srv.URL,
		ContentConfig: rest.ContentConfig{ContentType: "application/json"},
	})
	if err != nil {
		t.Fatalf("kubernetes.NewForConfig: %v", err)
	}

	// 1. 429 PDB denial with Retry-After header must issue exactly ONE HTTP POST.
	_, err = EvictPodOnce(context.Background(), client, PodEvictionRequest{
		Namespace: "shop",
		Name:      "web-0",
		UID:       "pod-uid-old",
	})
	if !errors.Is(err, ErrPodEvictionPDBDenied) || !apierrors.IsTooManyRequests(err) {
		t.Fatalf("PDB 429 err = %v, want wrapped ErrPodEvictionPDBDenied + TooManyRequests", err)
	}
	mu.Lock()
	gotRequests, gotMethod, gotPath, gotBody := requests, lastMethod, lastPath, lastBody
	requests = 0
	mode = modeThrottle429
	mu.Unlock()
	if gotRequests != 1 || gotMethod != http.MethodPost || gotPath != "/api/v1/namespaces/shop/pods/web-0/eviction" {
		t.Fatalf("429 PDB denial wire request: count=%d %s %s", gotRequests, gotMethod, gotPath)
	}
	if gotBody.APIVersion != "policy/v1" || gotBody.Kind != "Eviction" || gotBody.Name != "web-0" || gotBody.Namespace != "shop" ||
		gotBody.DeleteOptions == nil || gotBody.DeleteOptions.Preconditions == nil ||
		gotBody.DeleteOptions.Preconditions.UID == nil || *gotBody.DeleteOptions.Preconditions.UID != "pod-uid-old" {
		t.Fatalf("unexpected wire eviction payload: %+v", gotBody)
	}

	// 2. 429 API throttle with Retry-After header must also issue ONE HTTP POST and NOT be classified as PDB denial.
	_, err = EvictPodOnce(context.Background(), client, PodEvictionRequest{
		Namespace: "shop",
		Name:      "web-0",
		UID:       "pod-uid-old",
	})
	if !apierrors.IsTooManyRequests(err) || errors.Is(err, ErrPodEvictionPDBDenied) {
		t.Fatalf("throttle 429 err = %v, want TooManyRequests without ErrPodEvictionPDBDenied", err)
	}
	mu.Lock()
	gotRequests = requests
	requests = 0
	mode = modeNormal
	mu.Unlock()
	if gotRequests != 1 {
		t.Fatalf("429 throttle issued %d HTTP POSTs, want 1", gotRequests)
	}

	// 3. Stale UID on reused Pod name returns 409 Conflict.
	_, err = EvictPodOnce(context.Background(), client, PodEvictionRequest{
		Namespace: "shop",
		Name:      "web-0",
		UID:       "pod-uid-old",
	})
	if !apierrors.IsConflict(err) {
		t.Fatalf("stale UID err = %v, want 409 Conflict", err)
	}

	// 4. Matching UID succeeds.
	res, err := EvictPodOnce(context.Background(), client, PodEvictionRequest{
		Namespace: "shop",
		Name:      "web-0",
		UID:       "pod-uid-recreated",
	})
	if err != nil || res == nil || !res.Accepted {
		t.Fatalf("matching UID eviction failed: res=%+v err=%v", res, err)
	}

	// 5. Abruptly closed connection returns transport error and never retries.
	mu.Lock()
	requests = 0
	mode = modeDropConnection
	mu.Unlock()
	_, err = EvictPodOnce(context.Background(), client, PodEvictionRequest{
		Namespace: "shop",
		Name:      "web-0",
		UID:       "pod-uid-recreated",
	})
	if err == nil {
		t.Fatalf("dropped connection must return an error")
	}
	mu.Lock()
	gotRequests = requests
	mu.Unlock()
	if gotRequests != 1 {
		t.Fatalf("dropped connection issued %d HTTP POSTs, want 1", gotRequests)
	}
}
