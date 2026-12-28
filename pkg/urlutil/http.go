package urlutil

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// CredentialsRequireURL reports an invalid discovery configuration. Pass only
// whether credentials are present so secret values stay with their owner.
func CredentialsRequireURL(raw string, hasCredentials bool) bool {
	return hasCredentials && strings.TrimSpace(raw) == ""
}

// ValidateHTTPBaseURL validates a configured HTTP(S) endpoint. An empty
// endpoint requests discovery, subject to CredentialsRequireURL. Callers
// accepting whitespace around addresses must trim it first. Prefix the
// returned error with the relevant URL field when displaying it.
func ValidateHTTPBaseURL(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("must be an HTTP(S) base URL without credentials, query parameters or fragments")
	}
	if _, valid := NormalizeOrigin(raw); !valid {
		return errors.New("has an invalid port")
	}
	return nil
}

// SameOriginRedirectClient copies a client, preserving its transport and stricter
// redirect policy. The input must be non-nil. Each redirect must match the
// first request's origin before and after the caller's callback. At most
// ten requests are allowed in the chain.
func SameOriginRedirectClient(client *http.Client) *http.Client {
	guarded := *client
	guarded.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if len(via) == 0 {
			return errors.New("redirect has no original request")
		}
		origin, ok := NormalizeOrigin(via[0].URL.String())
		check := func() error {
			destination, valid := NormalizeOrigin(next.URL.String())
			if !ok || !valid || destination != origin {
				return errors.New("cross-origin redirect refused: configure the final backend URL directly")
			}
			return nil
		}
		if err := check(); err != nil {
			return err
		}
		if client.CheckRedirect != nil {
			if err := client.CheckRedirect(next, via); err != nil {
				return err
			}
		}
		// A caller policy may rewrite the destination request.
		return check()
	}
	return &guarded
}
