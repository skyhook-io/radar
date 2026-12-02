package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/servicehttp"
)

func (s *Server) handleCurlService(w http.ResponseWriter, r *http.Request) {
	var input servicehttp.Request
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		s.writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	audit := auth.AuditActionDetails{Action: "curl_service", Kind: "Service", Namespace: input.Namespace, Name: input.Name, Source: "ui", Outcome: "failed"}
	defer func() { auth.AuditLogAction(r, audit) }()
	result, err := servicehttp.Do(r.Context(), input)
	if err != nil {
		var failure *servicehttp.Error
		if errors.As(err, &failure) && failure.Code != "" {
			s.writeErrorFields(w, failure.Status, failure.Message, map[string]string{"error_code": failure.Code})
		} else if failure != nil {
			s.writeError(w, failure.Status, failure.Message)
		} else {
			s.writeError(w, http.StatusBadGateway, err.Error())
		}
		return
	}
	audit.Outcome = "response"
	if result.Error != "" {
		audit.Outcome = "partial_response"
	}
	s.writeJSON(w, result)
}
