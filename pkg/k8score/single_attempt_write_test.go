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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

func TestSingleAttemptWriteHTTPClientSuppressesWriteRetriesAndRedirectsOnly(t *testing.T) {
	deployGVR := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	successDeploymentJSON := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"web","namespace":"shop","uid":"uid-1","resourceVersion":"2"},"spec":{"replicas":5}}`

	t.Run("marked write suppresses Retry-After retries on 503 and 429", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			reason metav1.StatusReason
		}{
			{"503_retry_after", http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable},
			{"429_retry_after", http.StatusTooManyRequests, metav1.StatusReasonTooManyRequests},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var writes atomic.Int32
				cfg := &rest.Config{
					Host: "http://apiserver.test",
					Transport: k8sRoundTripFunc(func(r *http.Request) (*http.Response, error) {
						writes.Add(1)
						rec := httptest.NewRecorder()
						rec.Header().Set("Content-Type", "application/json")
						rec.Header().Set("Retry-After", "1")
						rec.WriteHeader(tc.status)
						_, _ = io.WriteString(rec, marshalStatus(t, metav1.Status{
							Status:  metav1.StatusFailure,
							Reason:  tc.reason,
							Code:    int32(tc.status),
							Message: "busy",
						}))
						return rec.Result(), nil
					}),
				}
				hc, err := SingleAttemptWriteHTTPClientFor(cfg)
				if err != nil {
					t.Fatalf("SingleAttemptWriteHTTPClientFor: %v", err)
				}
				dyn, err := dynamic.NewForConfigAndClient(cfg, hc)
				if err != nil {
					t.Fatalf("dynamic.NewForConfigAndClient: %v", err)
				}

				_, err = dyn.Resource(deployGVR).Namespace("shop").Patch(
					WithSingleAttemptWrite(context.Background()),
					"web",
					types.MergePatchType,
					[]byte(`{"spec":{"replicas":5}}`),
					metav1.PatchOptions{},
				)
				if err == nil {
					t.Fatal("expected error from 503/429 response")
				}
				if got := writes.Load(); got != 1 {
					t.Fatalf("write attempts = %d, want 1", got)
				}
			})
		}
	})

	t.Run("marked write never follows 307, 308, or 302 redirects", func(t *testing.T) {
		for _, code := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect, http.StatusFound} {
			t.Run(http.StatusText(code), func(t *testing.T) {
				var primaryHits, redirectHits atomic.Int32
				cfg := &rest.Config{
					Host: "http://apiserver.test",
					Transport: k8sRoundTripFunc(func(r *http.Request) (*http.Response, error) {
						if r.URL.Path == "/redirected" {
							redirectHits.Add(1)
							rec := httptest.NewRecorder()
							rec.Header().Set("Content-Type", "application/json")
							rec.WriteHeader(http.StatusOK)
							_, _ = io.WriteString(rec, successDeploymentJSON)
							return rec.Result(), nil
						}
						primaryHits.Add(1)
						rec := httptest.NewRecorder()
						rec.Header().Set("Location", "http://apiserver.test/redirected")
						rec.WriteHeader(code)
						return rec.Result(), nil
					}),
				}
				hc, err := SingleAttemptWriteHTTPClientFor(cfg)
				if err != nil {
					t.Fatalf("SingleAttemptWriteHTTPClientFor: %v", err)
				}
				dyn, err := dynamic.NewForConfigAndClient(cfg, hc)
				if err != nil {
					t.Fatalf("dynamic.NewForConfigAndClient: %v", err)
				}

				_, err = dyn.Resource(deployGVR).Namespace("shop").Patch(
					WithSingleAttemptWrite(context.Background()),
					"web",
					types.MergePatchType,
					[]byte(`{"spec":{"replicas":5}}`),
					metav1.PatchOptions{},
				)
				if !errors.Is(err, ErrSingleAttemptWriteRedirect) {
					t.Fatalf("err = %v, want ErrSingleAttemptWriteRedirect", err)
				}
				if primaryHits.Load() != 1 || redirectHits.Load() != 0 {
					t.Fatalf("primaryHits=%d redirectHits=%d, want 1/0", primaryHits.Load(), redirectHits.Load())
				}
			})
		}
	})

	t.Run("same shared client leaves unmarked writes and marked GET reads unchanged", func(t *testing.T) {
		var patchAttempts, getAttempts, redirectTargets atomic.Int32
		cfg := &rest.Config{
			Host: "http://apiserver.test",
			Transport: k8sRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.Method == http.MethodPatch:
					if patchAttempts.Add(1) == 1 {
						rec := httptest.NewRecorder()
						rec.Header().Set("Content-Type", "application/json")
						rec.Header().Set("Retry-After", "0")
						rec.WriteHeader(http.StatusServiceUnavailable)
						_, _ = io.WriteString(rec, marshalStatus(t, metav1.Status{
							Status: metav1.StatusFailure, Reason: metav1.StatusReasonServiceUnavailable, Code: 503,
						}))
						return rec.Result(), nil
					}
					rec := httptest.NewRecorder()
					rec.Header().Set("Content-Type", "application/json")
					rec.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(rec, successDeploymentJSON)
					return rec.Result(), nil
				case r.Method == http.MethodGet && r.URL.Path == "/redirected-get":
					redirectTargets.Add(1)
					rec := httptest.NewRecorder()
					rec.Header().Set("Content-Type", "application/json")
					rec.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(rec, successDeploymentJSON)
					return rec.Result(), nil
				case r.Method == http.MethodGet:
					n := getAttempts.Add(1)
					if n == 1 {
						rec := httptest.NewRecorder()
						rec.Header().Set("Content-Type", "application/json")
						rec.Header().Set("Retry-After", "0")
						rec.WriteHeader(http.StatusServiceUnavailable)
						_, _ = io.WriteString(rec, marshalStatus(t, metav1.Status{
							Status: metav1.StatusFailure, Reason: metav1.StatusReasonServiceUnavailable, Code: 503,
						}))
						return rec.Result(), nil
					}
					rec := httptest.NewRecorder()
					rec.Header().Set("Location", "http://apiserver.test/redirected-get")
					rec.WriteHeader(http.StatusTemporaryRedirect)
					return rec.Result(), nil
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
					return nil, nil
				}
			}),
		}

		hc, err := SingleAttemptWriteHTTPClientFor(cfg)
		if err != nil {
			t.Fatalf("SingleAttemptWriteHTTPClientFor: %v", err)
		}
		dyn, err := dynamic.NewForConfigAndClient(cfg, hc)
		if err != nil {
			t.Fatalf("dynamic.NewForConfigAndClient: %v", err)
		}

		// Unmarked PATCH (legacy write) still uses client-go's Retry-After retry.
		gotPatch, err := dyn.Resource(deployGVR).Namespace("shop").Patch(
			context.Background(),
			"web",
			types.MergePatchType,
			[]byte(`{"spec":{"replicas":5}}`),
			metav1.PatchOptions{},
		)
		if err != nil || gotPatch == nil {
			t.Fatalf("unmarked PATCH = (%v, %v), want success after retry", gotPatch, err)
		}
		if patchAttempts.Load() != 2 {
			t.Fatalf("unmarked PATCH attempts = %d, want 2", patchAttempts.Load())
		}

		// Marked GET (read during dispatch, such as CronJob AlreadyExists lookup)
		// still retries on Retry-After and follows redirects normally.
		gotRead, err := dyn.Resource(deployGVR).Namespace("shop").Get(
			WithSingleAttemptWrite(context.Background()),
			"web",
			metav1.GetOptions{},
		)
		if err != nil || gotRead == nil {
			t.Fatalf("marked GET = (%v, %v), want success after retry+redirect", gotRead, err)
		}
		if getAttempts.Load() != 2 || redirectTargets.Load() != 1 {
			t.Fatalf("marked GET attempts=%d redirectTargets=%d, want 2/1", getAttempts.Load(), redirectTargets.Load())
		}
	})

	t.Run("preserves credentials, fails closed on nil config, and does not mutate default client", func(t *testing.T) {
		if _, err := SingleAttemptWriteHTTPClientFor(nil); err == nil {
			t.Fatal("SingleAttemptWriteHTTPClientFor(nil) succeeded, want error")
		}

		origDefaultTransport := http.DefaultClient.Transport
		origDefaultRedirect := http.DefaultClient.CheckRedirect
		_ = WrapSingleAttemptWriteHTTPClient(http.DefaultClient)
		if http.DefaultClient.Transport != origDefaultTransport || (http.DefaultClient.CheckRedirect != nil) != (origDefaultRedirect != nil) {
			t.Fatal("WrapSingleAttemptWriteHTTPClient mutated http.DefaultClient")
		}

		var gotAuth, gotImpersonateUser string
		cfg := &rest.Config{
			Host:        "http://apiserver.test",
			BearerToken: "secret-tok",
			Impersonate: rest.ImpersonationConfig{UserName: "alice", Groups: []string{"ops"}},
			Transport: k8sRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				gotAuth = r.Header.Get("Authorization")
				gotImpersonateUser = r.Header.Get("Impersonate-User")
				body, _ := json.Marshal(map[string]any{
					"apiVersion": "apps/v1", "kind": "Deployment",
					"metadata": map[string]any{"name": "web", "namespace": "shop", "uid": "uid-1", "resourceVersion": "2"},
				})
				rec := httptest.NewRecorder()
				rec.Header().Set("Content-Type", "application/json")
				rec.WriteHeader(http.StatusOK)
				_, _ = rec.Write(body)
				return rec.Result(), nil
			}),
		}
		hc, err := SingleAttemptWriteHTTPClientFor(cfg)
		if err != nil {
			t.Fatalf("SingleAttemptWriteHTTPClientFor: %v", err)
		}
		dyn, err := dynamic.NewForConfigAndClient(cfg, hc)
		if err != nil {
			t.Fatalf("dynamic.NewForConfigAndClient: %v", err)
		}
		if _, err := dyn.Resource(deployGVR).Namespace("shop").Patch(
			WithSingleAttemptWrite(context.Background()),
			"web",
			types.MergePatchType,
			[]byte(`{"spec":{"replicas":3}}`),
			metav1.PatchOptions{},
		); err != nil {
			t.Fatalf("PATCH: %v", err)
		}
		if gotAuth != "Bearer secret-tok" || gotImpersonateUser != "alice" {
			t.Fatalf("headers auth=%q impersonate=%q, want Bearer secret-tok / alice", gotAuth, gotImpersonateUser)
		}
	})
}
