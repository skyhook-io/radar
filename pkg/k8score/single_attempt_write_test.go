package k8score

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

type closeTrackingBody struct {
	io.Reader
	closed atomic.Bool
}

func (b *closeTrackingBody) Close() error {
	b.closed.Store(true)
	return nil
}

func TestWrapSingleAttemptWrite(t *testing.T) {
	deployGVR := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	deployJSON := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"web","namespace":"shop","uid":"uid-1","resourceVersion":"2"},"spec":{"replicas":5}}`

	jsonResp := func(status int, retryAfter, body string) *http.Response {
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", "application/json")
		if retryAfter != "" {
			rec.Header().Set("Retry-After", retryAfter)
		}
		rec.WriteHeader(status)
		_, _ = io.WriteString(rec, body)
		return rec.Result()
	}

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
					Transport: k8sRoundTripFunc(func(*http.Request) (*http.Response, error) {
						writes.Add(1)
						return jsonResp(tc.status, "1", marshalStatus(t, metav1.Status{
							Status: metav1.StatusFailure, Reason: tc.reason, Code: int32(tc.status), Message: "busy",
						})), nil
					}),
				}
				cfg.Wrap(WrapSingleAttemptWrite)
				dyn, err := dynamic.NewForConfig(cfg)
				if err != nil {
					t.Fatalf("dynamic.NewForConfig: %v", err)
				}
				if _, err = dyn.Resource(deployGVR).Namespace("shop").Patch(
					WithSingleAttemptWrite(context.Background()), "web", types.MergePatchType, []byte(`{"spec":{"replicas":5}}`), metav1.PatchOptions{},
				); err == nil {
					t.Fatal("expected error from 503/429 response")
				}
				if writes.Load() != 1 {
					t.Fatalf("write attempts = %d, want 1", writes.Load())
				}
			})
		}
	})

	t.Run("marked write rejects 302, 303, 307, and 308 redirects before net/http and closes body", func(t *testing.T) {
		for _, code := range []int{
			http.StatusFound,             // 302 (method rewrite to GET)
			http.StatusSeeOther,          // 303 (method rewrite to GET)
			http.StatusTemporaryRedirect, // 307 (method preserving)
			http.StatusPermanentRedirect, // 308 (method preserving)
		} {
			t.Run(http.StatusText(code), func(t *testing.T) {
				var primaryHits, redirectHits, checkRedirectHits atomic.Int32
				var body *closeTrackingBody
				cfg := &rest.Config{
					Host: "http://apiserver.test",
					Transport: k8sRoundTripFunc(func(r *http.Request) (*http.Response, error) {
						if r.URL.Path == "/redirected" {
							redirectHits.Add(1)
							return jsonResp(http.StatusOK, "", deployJSON), nil
						}
						primaryHits.Add(1)
						body = &closeTrackingBody{Reader: strings.NewReader("redirecting")}
						return &http.Response{
							StatusCode: code,
							Header:     http.Header{"Location": []string{"http://apiserver.test/redirected"}},
							Body:       body,
							Request:    r,
						}, nil
					}),
				}
				cfg.Wrap(WrapSingleAttemptWrite)
				hc, err := rest.HTTPClientFor(cfg)
				if err != nil {
					t.Fatalf("rest.HTTPClientFor: %v", err)
				}
				hc.CheckRedirect = func(*http.Request, []*http.Request) error {
					checkRedirectHits.Add(1)
					return nil
				}
				dyn, err := dynamic.NewForConfigAndClient(cfg, hc)
				if err != nil {
					t.Fatalf("dynamic.NewForConfigAndClient: %v", err)
				}

				_, err = dyn.Resource(deployGVR).Namespace("shop").Patch(
					WithSingleAttemptWrite(context.Background()), "web", types.MergePatchType, []byte(`{"spec":{"replicas":5}}`), metav1.PatchOptions{},
				)
				if !errors.Is(err, errSingleAttemptWriteRedirect) {
					t.Fatalf("err = %v, want errSingleAttemptWriteRedirect", err)
				}
				if primaryHits.Load() != 1 || redirectHits.Load() != 0 || checkRedirectHits.Load() != 0 {
					t.Fatalf("hits primary=%d redirect=%d checkRedirect=%d, want 1/0/0", primaryHits.Load(), redirectHits.Load(), checkRedirectHits.Load())
				}
				if body == nil || !body.closed.Load() {
					t.Fatal("redirect response body was not closed")
				}
			})
		}
	})

	t.Run("unmarked writes, marked GETs, custom CheckRedirect, and credentials stay intact", func(t *testing.T) {
		var patchAttempts, getAttempts, redirectTargets, checkRedirectCalls atomic.Int32
		var gotAuth, gotImpersonate string

		cfg := &rest.Config{
			Host:        "http://apiserver.test",
			BearerToken: "secret-tok",
			Impersonate: rest.ImpersonationConfig{UserName: "alice", Groups: []string{"ops"}},
			Transport: k8sRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				gotAuth = r.Header.Get("Authorization")
				gotImpersonate = r.Header.Get("Impersonate-User")
				switch {
				case r.URL.Path == "/redirected":
					redirectTargets.Add(1)
					return jsonResp(http.StatusOK, "", deployJSON), nil
				case r.Method == http.MethodPatch:
					n := patchAttempts.Add(1)
					if n == 1 {
						return jsonResp(http.StatusServiceUnavailable, "0", marshalStatus(t, metav1.Status{
							Status: metav1.StatusFailure, Reason: metav1.StatusReasonServiceUnavailable, Code: 503,
						})), nil
					}
					if n == 2 {
						return &http.Response{
							StatusCode: http.StatusTemporaryRedirect,
							Header:     http.Header{"Location": []string{"http://apiserver.test/redirected"}},
							Body:       io.NopCloser(strings.NewReader("")),
							Request:    r,
						}, nil
					}
					return jsonResp(http.StatusOK, "", deployJSON), nil
				case r.Method == http.MethodGet:
					if getAttempts.Add(1) == 1 {
						return jsonResp(http.StatusServiceUnavailable, "0", marshalStatus(t, metav1.Status{
							Status: metav1.StatusFailure, Reason: metav1.StatusReasonServiceUnavailable, Code: 503,
						})), nil
					}
					return &http.Response{
						StatusCode: http.StatusTemporaryRedirect,
						Header:     http.Header{"Location": []string{"http://apiserver.test/redirected"}},
						Body:       io.NopCloser(strings.NewReader("")),
						Request:    r,
					}, nil
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
					return nil, nil
				}
			}),
		}
		cfg.Wrap(WrapSingleAttemptWrite)
		hc, err := rest.HTTPClientFor(cfg)
		if err != nil {
			t.Fatalf("rest.HTTPClientFor: %v", err)
		}
		hc.CheckRedirect = func(*http.Request, []*http.Request) error {
			checkRedirectCalls.Add(1)
			return nil
		}
		dyn, err := dynamic.NewForConfigAndClient(cfg, hc)
		if err != nil {
			t.Fatalf("dynamic.NewForConfigAndClient: %v", err)
		}

		// Unmarked PATCH still retries on Retry-After and follows redirects via caller CheckRedirect.
		if _, err := dyn.Resource(deployGVR).Namespace("shop").Patch(
			context.Background(), "web", types.MergePatchType, []byte(`{"spec":{"replicas":5}}`), metav1.PatchOptions{},
		); err != nil {
			t.Fatalf("unmarked PATCH: %v", err)
		}
		if patchAttempts.Load() != 2 || redirectTargets.Load() != 1 || checkRedirectCalls.Load() != 1 {
			t.Fatalf("unmarked PATCH attempts=%d redirects=%d checkRedirect=%d, want 2/1/1", patchAttempts.Load(), redirectTargets.Load(), checkRedirectCalls.Load())
		}

		// Marked GET still retries on Retry-After and follows redirects via caller CheckRedirect.
		if _, err := dyn.Resource(deployGVR).Namespace("shop").Get(
			WithSingleAttemptWrite(context.Background()), "web", metav1.GetOptions{},
		); err != nil {
			t.Fatalf("marked GET: %v", err)
		}
		if getAttempts.Load() != 2 || redirectTargets.Load() != 2 || checkRedirectCalls.Load() != 2 {
			t.Fatalf("marked GET attempts=%d redirects=%d checkRedirect=%d, want 2/2/2", getAttempts.Load(), redirectTargets.Load(), checkRedirectCalls.Load())
		}

		// Marked PATCH carries caller credentials through the wrapped transport.
		if _, err := dyn.Resource(deployGVR).Namespace("shop").Patch(
			WithSingleAttemptWrite(context.Background()), "web", types.MergePatchType, []byte(`{"spec":{"replicas":3}}`), metav1.PatchOptions{},
		); err != nil {
			t.Fatalf("marked PATCH: %v", err)
		}
		if gotAuth != "Bearer secret-tok" || gotImpersonate != "alice" {
			t.Fatalf("headers auth=%q impersonate=%q, want Bearer secret-tok / alice", gotAuth, gotImpersonate)
		}
	})
}
