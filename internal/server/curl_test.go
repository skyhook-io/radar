package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
)

func TestCurlServiceInvalidJSON(t *testing.T) {
	s := &Server{}
	w := httptest.NewRecorder()
	s.handleCurlService(w, httptest.NewRequest(http.MethodPost, "/api/services/curl", strings.NewReader("{")))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestCurlServiceNamesConstrainedRefusal(t *testing.T) {
	setConstrainedImpersonation(t)
	priorMode := k8s.ForceInCluster
	k8s.ForceInCluster = true
	defer func() { k8s.ForceInCluster = priorMode }()
	s := &Server{}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/services/curl", strings.NewReader(`{"namespace":"team-a","name":"app","port":"8080"}`))
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "root", Groups: []string{"system:masters"}}))
	s.handleCurlService(w, r)
	var body map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != http.StatusForbidden || body["error_code"] != k8s.ErrorCodeIdentityUnsupported || body["error"] != k8s.MastersRefusalMessage {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}
