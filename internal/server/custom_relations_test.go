package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
)

func TestCustomRelationsRefreshInsideTunnel(t *testing.T) {
	s := &Server{}
	req := httptest.NewRequest(http.MethodPost, "/api/agent/custom-relations/refresh", nil)
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "owner"}))
	w := httptest.NewRecorder()
	cloud.AuthenticatedTunnelHandler(http.HandlerFunc(s.handleCustomRelationsRefresh)).ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("got %d, want 204", w.Code)
	}
}

func TestCustomRelationsStatusWithNoRules(t *testing.T) {
	s := &Server{}
	w := httptest.NewRecorder()
	s.handleCustomRelationsStatus(w, httptest.NewRequest(http.MethodGet, "/api/custom-relations/status", nil))
	var got customRelationsStatus
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
	if got.Rules == nil || len(got.Rules) != 0 || got.Local != nil || got.Hub != nil || got.Kinds == nil || len(got.Kinds) != 0 {
		t.Fatalf("status %+v", got)
	}
}
