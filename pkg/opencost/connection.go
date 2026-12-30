package opencost

import (
	"errors"
	"strings"

	"github.com/skyhook-io/radar/pkg/urlutil"
)

// ErrAPIKeyRequiresURL is returned when a Kubecost API key is configured
// without an explicit Aggregator URL. Auto-discovery probes Services matching
// cluster labels, so Radar never sends credentials to discovered endpoints.
var ErrAPIKeyRequiresURL = errors.New("Kubecost API key requires an explicit Aggregator URL; " +
	"set the Aggregator URL (RADAR_KUBECOST_URL / Helm cost.kubecost.url) or remove the API key — credentials are never sent to auto-discovered endpoints")

// Connection stores Kubecost settings. An API key requires an explicit
// base URL. Leave both empty for credential-free discovery.
type Connection struct {
	URL    string `json:"url"`
	APIKey string `json:"apiKey,omitempty"`
}

// APIKeyRequiresURL reports whether an API key is configured without an
// explicit Aggregator URL. Every surface that can run discovery applies this
// one rule.
func APIKeyRequiresURL(rawURL, apiKey string) bool {
	return urlutil.CredentialsRequireURL(rawURL, apiKey != "")
}

// Validate checks the URL and rejects an API key without a destination
// or containing line breaks. It does not contact the server.
func (c Connection) Validate() error {
	if err := ValidateKubecostURL(c.URL); err != nil {
		return err
	}
	if strings.ContainsAny(c.APIKey, "\r\n") {
		return errors.New("API key must not contain line breaks")
	}
	if APIKeyRequiresURL(c.URL, c.APIKey) {
		return ErrAPIKeyRequiresURL
	}
	return nil
}

// ValidateKubecostURL checks endpoint syntax and accepts an empty URL.
// It trims whitespace for validation only. Use Connection.Validate to check credentials too.
func ValidateKubecostURL(raw string) error {
	return urlutil.ValidateHTTPBaseURL(strings.TrimSpace(raw))
}
