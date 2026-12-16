package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

func reviewClient(answer func(verb string) (authv1.SubjectAccessReviewStatus, error)) *fake.Clientset {
	client := fake.NewClientset()
	client.PrependReactor("create", "selfsubjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		review := action.(k8stesting.CreateAction).GetObject().(*authv1.SelfSubjectAccessReview)
		status, err := answer(review.Spec.ResourceAttributes.Verb)
		if err != nil {
			return true, nil, err
		}
		review.Status = status
		return true, review, nil
	})
	return client
}

// radarStatus is the Status the constrained transport refuses with.
func radarStatus(code int, reason, message string) error {
	return &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: int32(code), Reason: metav1.StatusReason(reason), Message: message}}
}

func TestReviewThroughRadarReasons(t *testing.T) {
	setConstrainedImpersonation(t)
	for _, tc := range []struct {
		name    string
		status  authv1.SubjectAccessReviewStatus
		err     error
		allowed *bool
		reason  k8s.AccessReason
	}{
		{name: "allowed", status: authv1.SubjectAccessReviewStatus{Allowed: true}, allowed: ptrTo(true)},
		{name: "user denied", status: authv1.SubjectAccessReviewStatus{}, allowed: ptrTo(false), reason: k8s.ReasonUserDenied},
		{name: "ceiling", status: authv1.SubjectAccessReviewStatus{Reason: string(k8s.ReasonRadarCeiling)}, allowed: ptrTo(false), reason: k8s.ReasonRadarCeiling},
		{name: "unknown", status: authv1.SubjectAccessReviewStatus{EvaluationError: "webhook timeout"}, reason: k8s.ReasonCheckFailed},
		{name: "identity", err: radarStatus(http.StatusForbidden, k8s.ErrorCodeIdentityUnsupported, k8s.MastersRefusalMessage), allowed: ptrTo(false), reason: k8s.ReasonIdentityUnsupported},
		{name: "unavailable", err: radarStatus(http.StatusServiceUnavailable, k8s.ErrorCodeImpersonationUnavailable, k8s.ImpersonationUnavailableMessage), allowed: ptrTo(false), reason: k8s.ReasonImpersonationUnavailable},
		{name: "refusal text without Radar's reason", err: errors.New(k8s.MastersRefusalMessage), reason: k8s.ReasonCheckFailed},
		{name: "network", err: errors.New("connection refused"), reason: k8s.ReasonCheckFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := reviewClient(func(string) (authv1.SubjectAccessReviewStatus, error) { return tc.status, tc.err })
			got := reviewThroughRadar(context.Background(), client, authv1.ResourceAttributes{Verb: "delete", Resource: "namespaces", Name: "shop"})
			if (got.Allowed == nil) != (tc.allowed == nil) || (got.Allowed != nil && *got.Allowed != *tc.allowed) || got.ReasonCode != tc.reason {
				t.Fatalf("got allowed=%v reason=%q, want %v %q", deref(got.Allowed), got.ReasonCode, deref(tc.allowed), tc.reason)
			}
		})
	}
}

func TestForceDeleteNeedsPatchToo(t *testing.T) {
	ceiling := deniedAnswer(k8s.ReasonRadarCeiling)
	if got := bothAllowed(allowedAnswer(), ceiling); got.ReasonCode != k8s.ReasonRadarCeiling {
		t.Fatalf("patch refused: %+v", got)
	}
	if got := bothAllowed(allowedAnswer(), accessAnswer{ReasonCode: k8s.ReasonCheckFailed}); got.Allowed != nil {
		t.Fatalf("unknown patch: %+v", got)
	}
	if got := bothAllowed(allowedAnswer(), allowedAnswer()); got.Allowed == nil || !*got.Allowed {
		t.Fatalf("both allowed: %+v", got)
	}
}

// refusingAPIServer refuses every request with a 403 and answers Radar's own
// ceiling checks with ceilingAllows.
func refusingAPIServer(t *testing.T, ceilingAllows bool) *rest.Config {
	t.Helper()
	return refusingAPIServerFor(t, ceilingAllows, true)
}

// refusingAPIServerFor refuses every request. Its reviews answer userAllows
// for the user's own permissions and ceilingAllows for Radar's ceiling.
func refusingAPIServerFor(t *testing.T, ceilingAllows, userAllows bool) *rest.Config {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/subjectaccessreviews") {
			var review authv1.SubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&review)
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SubjectAccessReview"
			review.Status.Allowed = userAllows
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(review)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
			var review authv1.SelfSubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&review)
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SelfSubjectAccessReview"
			review.Status.Allowed = ceilingAllows
			if r.Header.Get("Impersonate-User") != "" {
				review.Status.Allowed = userAllows
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(review)
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure, Code: http.StatusForbidden, Reason: metav1.StatusReasonForbidden, Message: "forbidden"})
	}))
	t.Cleanup(srv.Close)
	return &rest.Config{Host: srv.URL, BearerToken: "radar-sa"}
}

func setConstrainedImpersonation(t *testing.T) {
	t.Helper()
	pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationConstrained})
	t.Cleanup(func() { pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationLegacy}) })
}

// echoedRefusal is the API server's own validation error for a label value
// that carries Radar's refusal text.
var echoedRefusal = `Deployment.apps "web" is invalid: metadata.labels: Invalid value: "` + k8s.RadarCeilingMessage + `": a valid label must be 63 characters or less`

// writeRefusalThroughRadar serves one request that makes a Kubernetes call
// as user, then writes the call's error with each REST error writer.
func writeRefusalThroughRadar(t *testing.T, base *rest.Config, user *pkgauth.User, message func(error) string) (plain, apply *httptest.ResponseRecorder) {
	t.Helper()
	s := &Server{}
	plain, apply = httptest.NewRecorder(), httptest.NewRecorder()
	k8s.RecordImpersonationRefusals(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client, err := kubernetes.NewForConfig(k8s.UserRESTConfig(base, user))
		if err != nil {
			t.Fatal(err)
		}
		err = client.CoreV1().Namespaces().Delete(r.Context(), "shop", metav1.DeleteOptions{})
		// Handlers often flatten a refusal into a 500; the code sets the status.
		s.writeError(w, http.StatusInternalServerError, message(err))
		s.writeApplyResourceError(&wrappedWriter{ResponseWriter: apply, inner: w}, http.StatusInternalServerError, message(err), nil, 0, 1)
	})).ServeHTTP(plain, httptest.NewRequest(http.MethodDelete, "/api/resources/namespaces/_/shop", nil))
	return plain, apply
}

// Workload write routes flatten the Kubernetes error into their own message.
// A write the ceiling and the user's own permissions both refuse answers 403
// with the user's denial and no Radar code.
func TestWorkloadWritesAnswerForbiddenWhenBothRefuse(t *testing.T) {
	env := newAuthTestServer(t)
	setConstrainedImpersonation(t)
	prev := k8s.SetTestConfig(refusingAPIServerFor(t, false, false))
	t.Cleanup(func() { k8s.SetTestConfig(prev) })
	for path, body := range map[string]string{
		"/api/cronjobs/shop/nightly/suspend":          "",
		"/api/cronjobs/shop/nightly/resume":           "",
		"/api/workloads/deployments/shop/web/restart": "",
		"/api/workloads/deployments/shop/web/pause":   "",
		"/api/workloads/deployments/shop/web/scale":   `{"replicas":2}`,
	} {
		resp := env.authPost(t, path, "alice", "", body)
		var got map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&got)
		resp.Body.Close()
		message, _ := got["error"].(string)
		if resp.StatusCode != http.StatusForbidden || got["error_code"] != nil || got["ceiling"] != nil || got["reasonCode"] != nil || !strings.Contains(message, `User "alice" cannot`) {
			t.Errorf("%s = %d %v", path, resp.StatusCode, got)
		}
	}
}

func TestImpersonationRefusalsCarryErrorCodes(t *testing.T) {
	alice := &pkgauth.User{Username: "alice"}
	decode := func(rec *httptest.ResponseRecorder) map[string]any {
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		return body
	}
	flatten := func(err error) string { return "failed to delete: " + err.Error() }

	t.Run("legacy keeps an echo byte for byte", func(t *testing.T) {
		s := &Server{}
		for _, write := range []func(http.ResponseWriter){
			func(w http.ResponseWriter) { s.writeError(w, http.StatusUnprocessableEntity, echoedRefusal) },
			func(w http.ResponseWriter) {
				s.writeApplyResourceError(w, http.StatusUnprocessableEntity, echoedRefusal, nil, 0, 1)
			},
		} {
			direct, wrapped := httptest.NewRecorder(), httptest.NewRecorder()
			write(direct)
			k8s.RecordImpersonationRefusals(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { write(w) })).ServeHTTP(wrapped, httptest.NewRequest(http.MethodPost, "/api/resources/apply", nil))
			if direct.Code != http.StatusUnprocessableEntity || wrapped.Code != direct.Code || wrapped.Body.String() != direct.Body.String() || strings.Contains(direct.Body.String(), "error_code") {
				t.Fatalf("legacy changed: %d %s / %d %s", direct.Code, direct.Body, wrapped.Code, wrapped.Body)
			}
		}
	})

	t.Run("constrained doesn't name an echo", func(t *testing.T) {
		setConstrainedImpersonation(t)
		s := &Server{}
		rec := httptest.NewRecorder()
		k8s.RecordImpersonationRefusals(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			s.writeError(w, http.StatusUnprocessableEntity, echoedRefusal)
		})).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
		if body := decode(rec); rec.Code != http.StatusUnprocessableEntity || body["error_code"] != nil {
			t.Fatalf("echo named: %d %v", rec.Code, body)
		}
	})

	t.Run("the user's own denial leads when the ceiling refuses too", func(t *testing.T) {
		setConstrainedImpersonation(t)
		plain, apply := writeRefusalThroughRadar(t, refusingAPIServerFor(t, false, false), alice, flatten)
		for _, rec := range []*httptest.ResponseRecorder{plain, apply} {
			body := decode(rec)
			if message, _ := body["error"].(string); rec.Code != http.StatusForbidden || body["error_code"] != nil || body["ceiling"] != nil || !strings.Contains(message, `User "alice" cannot delete resource "namespaces"`) {
				t.Fatalf("both refuse: %d %v", rec.Code, body)
			}
		}
	})

	t.Run("a ceiling refusal", func(t *testing.T) {
		setConstrainedImpersonation(t)
		plain, apply := writeRefusalThroughRadar(t, refusingAPIServer(t, false), alice, flatten)
		if body := decode(plain); plain.Code != http.StatusForbidden || body["error_code"] != k8s.ErrorCodeRadarCeiling {
			t.Fatalf("ceiling: %d %v", plain.Code, body)
		}
		if body := decode(apply); apply.Code != http.StatusForbidden || body["error_code"] != k8s.ErrorCodeRadarCeiling {
			t.Fatalf("apply ceiling: %d %v", apply.Code, body)
		}
	})

	t.Run("an unsupported identity", func(t *testing.T) {
		setConstrainedImpersonation(t)
		masters := &pkgauth.User{Username: "root", Groups: []string{"system:masters"}}
		plain, apply := writeRefusalThroughRadar(t, &rest.Config{Host: "http://127.0.0.1:1"}, masters, flatten)
		if body := decode(plain); plain.Code != http.StatusForbidden || body["error_code"] != k8s.ErrorCodeIdentityUnsupported {
			t.Fatalf("identity: %d %v", plain.Code, body)
		}
		if body := decode(apply); apply.Code != http.StatusForbidden || body["error_code"] != k8s.ErrorCodeIdentityUnsupported {
			t.Fatalf("apply identity: %d %v", apply.Code, body)
		}
	})

	t.Run("the user's own refusal", func(t *testing.T) {
		setConstrainedImpersonation(t)
		plain, apply := writeRefusalThroughRadar(t, refusingAPIServer(t, true), alice, flatten)
		if body := decode(plain); plain.Code != http.StatusInternalServerError || body["error_code"] != nil {
			t.Fatalf("user refusal named: %d %v", plain.Code, body)
		}
		if body := decode(apply); body["error_code"] != nil {
			t.Fatalf("apply user refusal named: %v", body)
		}
	})
}

// wrappedWriter writes to its own recorder but unwraps to the request's
// writer, as middleware wrappers do.
type wrappedWriter struct {
	http.ResponseWriter
	inner http.ResponseWriter
}

func (w *wrappedWriter) Unwrap() http.ResponseWriter { return w.inner }

func TestCeilingGatedDecisionLegacyPassthrough(t *testing.T) {
	if ok, auth := ceilingGatedDecision(context.Background(), nil, "", "namespaces", "", "", "delete", true, true); !ok || !auth {
		t.Fatal("legacy mode adds no ceiling")
	}
	if ok, _ := ceilingGatedDecision(context.Background(), nil, "", "namespaces", "", "", "delete", false, true); ok {
		t.Fatal("a user denial stays a denial")
	}
}

func ptrTo(b bool) *bool { return &b }

func deref(b *bool) any {
	if b == nil {
		return nil
	}
	return *b
}
