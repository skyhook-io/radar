package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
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

func TestReviewThroughRadarReasons(t *testing.T) {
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
		{name: "identity", err: errors.New(k8s.MastersRefusalMessage), allowed: ptrTo(false), reason: k8s.ReasonIdentityUnsupported},
		{name: "unavailable", err: errors.New(k8s.ImpersonationUnavailableMessage), allowed: ptrTo(false), reason: k8s.ReasonImpersonationUnavailable},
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

func TestImpersonationRefusalsCarryErrorCodes(t *testing.T) {
	s := &Server{}
	for _, tc := range []struct {
		message string
		status  int
		code    string
	}{
		{"failed to delete: " + k8s.RadarCeilingMessage + ": Radar isn't allowed to delete namespaces \"shop\".", http.StatusForbidden, k8s.ErrorCodeRadarCeiling},
		{k8s.ServiceAccountRefusalMessage, http.StatusForbidden, k8s.ErrorCodeIdentityUnsupported},
		{k8s.ImpersonationUnavailableMessage, http.StatusServiceUnavailable, k8s.ErrorCodeImpersonationUnavailable},
		{`deployments.apps "web" is forbidden: User "alice" cannot delete`, http.StatusForbidden, ""},
	} {
		// Handlers often flatten a refusal into a 500; the code sets the status.
		rec := httptest.NewRecorder()
		s.writeError(rec, tc.status, tc.message)
		if tc.code != "" {
			rec = httptest.NewRecorder()
			s.writeError(rec, http.StatusInternalServerError, tc.message)
		}
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != tc.status || body["error_code"] != tc.code || body["error"] != tc.message {
			t.Errorf("%q -> %d %v", tc.message, rec.Code, body)
		}

		rec = httptest.NewRecorder()
		s.writeApplyResourceError(rec, http.StatusForbidden, tc.message, nil, 0, 1)
		var apply struct {
			ErrorCode string `json:"error_code"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &apply)
		if apply.ErrorCode != tc.code {
			t.Errorf("apply %q -> code %q", tc.message, apply.ErrorCode)
		}
	}
}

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
