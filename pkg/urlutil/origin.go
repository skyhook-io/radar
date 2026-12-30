package urlutil

import (
	"net/url"
	"strconv"
	"strings"
)

// NormalizeOrigin returns an opaque comparison key, not a display URL.
// Host case and explicit default HTTP(S) ports do not distinguish origins.
// The boolean reports whether a key was obtained. ValidateHTTPBaseURL
// separately enforces the permitted schemes and Settings URL syntax.
func NormalizeOrigin(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port != "" {
		var ok bool
		port, ok = canonicalPort(port)
		if !ok {
			return "", false
		}
	} else {
		switch scheme {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}
	return scheme + "://" + host + ":" + port, true
}

// SameOrigin compares two explicit destinations using NormalizeOrigin. Missing or invalid origins
// cannot establish where an existing credential may be sent.
func SameOrigin(a, b string) bool {
	left, leftOK := NormalizeOrigin(a)
	right, rightOK := NormalizeOrigin(b)
	return leftOK && rightOK && left == right
}

func canonicalPort(port string) (string, bool) {
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return "", false
	}
	return strconv.FormatUint(number, 10), true
}
