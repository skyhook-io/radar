package prom

import (
	"net/http"

	"github.com/skyhook-io/radar/pkg/urlutil"
)

// SameOriginRedirectClient copies a client, preserving its transport and stricter
// redirect policy while refusing redirects that could expose configured headers.
// Pass a non-nil client. See urlutil.SameOriginRedirectClient.
func SameOriginRedirectClient(client *http.Client) *http.Client {
	return urlutil.SameOriginRedirectClient(client)
}
