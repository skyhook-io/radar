package helm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

func setConstrainedImpersonation(t *testing.T) {
	t.Helper()
	pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationConstrained})
	t.Cleanup(func() { pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationLegacy}) })
}

var echoedRefusal = `Deployment.apps "web" is invalid: metadata.labels: Invalid value: "` + k8s.RadarCeilingMessage + `": a valid label must be 63 characters or less`

var mastersUser = &pkgauth.User{Username: "root", Groups: []string{"system:masters"}}

// helmRequestError serves one request that runs a Helm action configuration's
// call without the request's context, as Helm does, and writes its error.
func helmRequestError(t *testing.T, user *pkgauth.User) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	k8s.RecordImpersonationRefusals(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg, err := NewStandaloneClient(&rest.Config{Host: "http://127.0.0.1:1"}).actionConfigForRequest(r.Context(), "shop", user)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "upgrade failed: "+err.Error())
			return
		}
		restCfg, err := cfg.RESTClientGetter.ToRESTConfig()
		if err != nil {
			t.Fatal(err)
		}
		client, err := kubernetes.NewForConfig(restCfg)
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.CoreV1().Secrets("shop").List(context.Background(), metav1.ListOptions{})
		writeError(w, http.StatusInternalServerError, "upgrade failed: "+err.Error())
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/helm/releases/shop/web/upgrade", nil))
	return rec
}

func TestHelmErrorsNameOnlyRadarsRefusals(t *testing.T) {
	decode := func(rec *httptest.ResponseRecorder) map[string]string {
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		return body
	}
	echo := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		k8s.RecordImpersonationRefusals(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeError(w, http.StatusUnprocessableEntity, echoedRefusal)
		})).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/helm/releases/shop/web/upgrade", nil))
		return rec
	}

	if rec := echo(); rec.Code != http.StatusUnprocessableEntity || decode(rec)["error_code"] != "" {
		t.Fatalf("legacy echo: %d %s", rec.Code, rec.Body)
	}

	setConstrainedImpersonation(t)
	if rec := echo(); rec.Code != http.StatusUnprocessableEntity || decode(rec)["error_code"] != "" {
		t.Fatalf("constrained echo: %d %s", rec.Code, rec.Body)
	}
	if rec := helmRequestError(t, mastersUser); rec.Code != http.StatusForbidden || decode(rec)["error_code"] != k8s.ErrorCodeIdentityUnsupported {
		t.Fatalf("identity refusal: %d %s", rec.Code, rec.Body)
	}
}

// Reads like a release's values build their Helm configuration from the
// serving request, so the ceiling's refusal keeps Radar's code and need.
func TestHelmReadsKeepRadarsRefusal(t *testing.T) {
	setConstrainedImpersonation(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/version":
			_, _ = w.Write([]byte(`{"major":"1","minor":"36","gitVersion":"v1.36.0"}`))
		case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"authorization.k8s.io/v1","kind":"SelfSubjectAccessReview","status":{"allowed":false}}`))
		default:
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure, Code: http.StatusForbidden, Reason: metav1.StatusReasonForbidden, Message: `secrets is forbidden: User "system:serviceaccount:radar:radar" cannot impersonate-on:user-info:list`})
		}
	}))
	t.Cleanup(srv.Close)
	alice := &pkgauth.User{Username: "alice", Groups: []string{"devs"}}
	read := func(ctxFor func(*http.Request) context.Context) map[string]string {
		rec := httptest.NewRecorder()
		k8s.RecordImpersonationRefusals(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := NewStandaloneClient(&rest.Config{Host: srv.URL}).GetValuesRevisionAsUser(ctxFor(r), "shop", "web", true, 0, alice)
			writeReleaseReadError(w, err)
		})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/helm/releases/shop/web/values", nil))
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		return body
	}
	if got := read(func(r *http.Request) context.Context { return r.Context() }); got["error_code"] != k8s.ErrorCodeRadarCeiling || !strings.Contains(got["error"], "needs secrets in shop") {
		t.Fatalf("values read with the request: %v", got)
	}
	if got := read(func(*http.Request) context.Context { return context.Background() }); got["error_code"] == k8s.ErrorCodeRadarCeiling {
		t.Fatalf("without the request the refusal can't be recovered, so this test would not catch a regression: %v", got)
	}
}

// A person Radar refuses outright gets Radar's reason from Helm, not the
// "cluster unreachable" its reachability check would make of the refusal.
func TestHelmReadsForBlockedPeopleKeepRadarsReason(t *testing.T) {
	setConstrainedImpersonation(t)
	rec := httptest.NewRecorder()
	k8s.RecordImpersonationRefusals(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := NewStandaloneClient(&rest.Config{Host: "http://127.0.0.1:1"}).GetValuesRevisionAsUser(r.Context(), "shop", "web", true, 0, mastersUser)
		writeReleaseReadError(w, err)
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/helm/releases/shop/web/values", nil))
	var body map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != http.StatusForbidden || body["error_code"] != k8s.ErrorCodeIdentityUnsupported || strings.Contains(body["error"], "unreachable") {
		t.Fatalf("values for a system:masters member: %d %v", rec.Code, body)
	}
}

// A request the ceiling and the user's own permissions both refuse answers
// 403 with the user's denial and no Radar code.
func TestHelmErrorsKeepTheUsersOwnDenial(t *testing.T) {
	setConstrainedImpersonation(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "subjectaccessreviews") {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"authorization.k8s.io/v1","status":{"allowed":false}}`))
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure, Code: http.StatusForbidden, Reason: metav1.StatusReasonForbidden, Message: "forbidden"})
	}))
	t.Cleanup(srv.Close)
	rec := httptest.NewRecorder()
	k8s.RecordImpersonationRefusals(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client, err := kubernetes.NewForConfig(k8s.UserRESTConfig(&rest.Config{Host: srv.URL}, &pkgauth.User{Username: "alice"}))
		if err != nil {
			t.Fatal(err)
		}
		err = client.CoreV1().Secrets("shop").Delete(r.Context(), "sh.helm.release.v1.web.v1", metav1.DeleteOptions{})
		writeError(w, http.StatusInternalServerError, "uninstall failed: "+err.Error())
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/helm/releases/shop/web", nil))
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	message, _ := body["error"].(string)
	if _, coded := body["error_code"]; rec.Code != http.StatusForbidden || coded || body["ceiling"] != nil || !strings.Contains(message, `User "alice" cannot delete resource "secrets"`) {
		t.Fatalf("both refuse: %d %s", rec.Code, rec.Body)
	}
}
