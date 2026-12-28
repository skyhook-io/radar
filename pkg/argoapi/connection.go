package argoapi

import (
	"errors"
	"strings"

	"github.com/skyhook-io/radar/pkg/urlutil"
)

// ErrTokenRequiresURL is returned when an Argo CD API token is configured
// without an explicit server URL. Auto-discovery probes Services matching a
// mutable label, so Radar never sends credentials to discovered endpoints.
var ErrTokenRequiresURL = errors.New("Argo CD token requires an explicit server URL; " +
	"set the server URL (RADAR_ARGOCD_URL / Helm argocd.url) or remove the token — credentials are never sent to auto-discovered endpoints")

// Connection stores Argo CD settings. A token requires an explicit
// base URL. Leave both empty for credential-free discovery.
type Connection struct {
	URL         string `json:"url"`
	Token       string `json:"token,omitempty"`
	InsecureTLS bool   `json:"insecureTls,omitempty"`
}

// ValidateServerURL checks endpoint syntax and accepts an empty URL.
// Pass a trimmed URL. Use Connection.Validate to check credentials too.
func ValidateServerURL(raw string) error {
	return urlutil.ValidateHTTPBaseURL(raw)
}

// TokenRequiresURL reports whether a token is configured without an explicit
// server URL. Every surface that can run discovery applies this one rule.
func TokenRequiresURL(rawURL, token string) bool {
	return urlutil.CredentialsRequireURL(rawURL, token != "")
}

// Validate checks the URL and rejects a token without a destination
// or containing line breaks. It does not contact the server.
func (c Connection) Validate() error {
	if TokenRequiresURL(c.URL, c.Token) {
		return ErrTokenRequiresURL
	}
	if err := ValidateServerURL(c.URL); err != nil {
		return err
	}
	if strings.ContainsAny(c.Token, "\r\n") {
		return errors.New("token must not contain line breaks")
	}
	return nil
}
