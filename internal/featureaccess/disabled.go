package featureaccess

import (
	"context"
	"net/http"
	"strings"
)

const (
	// HeaderName is sent by Radar Cloud (Hub) on proxied REST and MCP requests
	// to turn off selected features for a caller. Radar honors it per request
	// without a trust check because it only removes data and tools.
	HeaderName = "X-Radar-Disabled-Features"

	FeatureCost     = "cost"
	FeatureCapacity = "capacity"
	FeatureChecks   = "checks"
	FeatureTraffic  = "traffic"

	ErrCodeFeatureNotGranted = "feature_not_granted"
)

// Disabled is the set of feature IDs disabled for the current request.
type Disabled struct {
	cost     bool
	capacity bool
	checks   bool
	traffic  bool
}

type ctxKey struct{}

// ParseHeader parses a single comma-separated X-Radar-Disabled-Features value.
// Unknown feature IDs and empty entries are ignored.
func ParseHeader(raw string) Disabled {
	return ParseHeaderValues([]string{raw})
}

// ParseHeaderValues parses all values of X-Radar-Disabled-Features headers on a
// request. Unknown feature IDs and empty entries are ignored.
func ParseHeaderValues(values []string) Disabled {
	var d Disabled
	for _, raw := range values {
		for _, token := range strings.Split(raw, ",") {
			switch strings.ToLower(strings.TrimSpace(token)) {
			case FeatureCost:
				d.cost = true
			case FeatureCapacity:
				d.capacity = true
			case FeatureChecks:
				d.checks = true
			case FeatureTraffic:
				d.traffic = true
			}
		}
	}
	return d
}

// Has reports whether feature is disabled.
func (d Disabled) Has(feature string) bool {
	switch feature {
	case FeatureCost:
		return d.cost
	case FeatureCapacity:
		return d.capacity
	case FeatureChecks:
		return d.checks
	case FeatureTraffic:
		return d.traffic
	default:
		return false
	}
}

// Any reports whether at least one known feature is disabled.
func (d Disabled) Any() bool {
	return d.cost || d.capacity || d.checks || d.traffic
}

// WithDisabled returns a derived context carrying d.
func WithDisabled(ctx context.Context, d Disabled) context.Context {
	return context.WithValue(ctx, ctxKey{}, d)
}

// FromContext returns the disabled feature set attached to ctx, or the empty
// set when none is present.
func FromContext(ctx context.Context) Disabled {
	if ctx == nil {
		return Disabled{}
	}
	d, _ := ctx.Value(ctxKey{}).(Disabled)
	return d
}

// IsDisabled reports whether feature is disabled on ctx.
func IsDisabled(ctx context.Context, feature string) bool {
	return FromContext(ctx).Has(feature)
}

// Middleware parses X-Radar-Disabled-Features once per HTTP request and stores
// the resulting set on the request context. If an outer middleware already
// parsed it on this request, it leaves the existing context value intact.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, parsed := r.Context().Value(ctxKey{}).(Disabled); !parsed {
			d := ParseHeaderValues(r.Header.Values(HeaderName))
			r = r.WithContext(WithDisabled(r.Context(), d))
		}
		next.ServeHTTP(w, r)
	})
}
