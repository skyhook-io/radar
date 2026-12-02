package helm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

func setConstrainedImpersonation(t *testing.T) {
	t.Helper()
	pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationConstrained, Profile: "operate", Tiers: []string{}})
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
			t.Fatal(err)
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
