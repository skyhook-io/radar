package server

import (
	"context"
	"fmt"
	"net/http"

	"github.com/skyhook-io/radar/internal/featureaccess"
)

func featureDisabled(ctx context.Context, feature string) bool {
	return featureaccess.IsDisabled(ctx, feature)
}

func (s *Server) requireFeature(feature string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if featureDisabled(r.Context(), feature) {
				s.writeErrorFields(w, http.StatusForbidden,
					fmt.Sprintf("Feature %q is disabled for this request", feature),
					map[string]string{
						"code":    featureaccess.ErrCodeFeatureNotGranted,
						"feature": feature,
					})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
