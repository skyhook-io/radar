package cloud

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// HubName is what Radar calls the Hub at origin when it names it to people:
// "Radar Cloud" for the hosted service on radarhq.io, "Radar Hub" for a
// self-hosted one. An empty origin is the hosted default.
func HubName(origin string) string {
	if origin == "" {
		return "Radar Cloud"
	}
	u, err := url.Parse(origin)
	if err != nil {
		return "Radar Hub"
	}
	host := strings.ToLower(u.Hostname())
	if host == "radarhq.io" || strings.HasSuffix(host, ".radarhq.io") {
		return "Radar Cloud"
	}
	return "Radar Hub"
}

// IsLoopbackHostname reports whether hostname is an explicit local-only host.
// It intentionally does not resolve arbitrary DNS names: allowing plaintext
// based on DNS resolution would make the transport policy vulnerable to DNS
// rebinding.
func IsLoopbackHostname(hostname string) bool {
	if strings.EqualFold(hostname, "localhost") {
		return true
	}
	ip := net.ParseIP(hostname)
	return ip != nil && ip.IsLoopback()
}

// FrontendOrigin returns the Hub's user-facing address from the frontend
// address the Hub reports or the operator configured. Presenters build cluster
// links from it rather than hardcoding a hosted domain, so self-hosted hubs
// link correctly. A Hub served under a path keeps that path; a path Radar
// can't use is dropped.
func FrontendOrigin(frontendURL string) string {
	u, err := url.Parse(frontendURL)
	if err != nil {
		return ""
	}
	base := strings.TrimRight(u.EscapedPath(), "/")
	if !validHubBasePath(base) {
		base = ""
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: base}).String()
}

// FrontendOriginFromConnectURL returns the Hub's user-facing address from a
// connect_url, which is that address followed by /connect/<id>.
func FrontendOriginFromConnectURL(connectURL string) string {
	u, err := url.Parse(connectURL)
	if err != nil {
		return ""
	}
	base := strings.TrimRight(u.EscapedPath(), "/")
	if i := strings.LastIndex(base, "/connect/"); i >= 0 && !strings.Contains(base[i+len("/connect/"):], "/") {
		base = base[:i]
	}
	return FrontendOrigin(u.Scheme + "://" + u.Host + base)
}

// validHubBasePath reports whether p is empty or a path a Hub can be served
// under: plain segments that mean the same to every proxy on the way, so no
// escapes, no empty segment and no "." or "..".
func validHubBasePath(p string) bool {
	if p == "" {
		return true
	}
	if !strings.HasPrefix(p, "/") {
		return false
	}
	for _, seg := range strings.Split(p[1:], "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
		for _, c := range seg {
			switch {
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			case c == '-' || c == '.' || c == '_' || c == '~':
			default:
				return false
			}
		}
	}
	return true
}

// ClusterURL is the Hub frontend page for one connected cluster.
func ClusterURL(frontendURL, clusterID string) string {
	return FrontendOrigin(frontendURL) + "/c/" + url.PathEscape(clusterID)
}

// ClustersURL is the Hub frontend clusters list.
func ClustersURL(frontendURL string) string {
	return FrontendOrigin(frontendURL) + "/clusters"
}

// NormalizeHubOrigin validates raw as a Hub origin and returns it with any
// trailing slash removed, so consumers can concatenate paths onto it safely.
// A Hub served under a path keeps that path.
func NormalizeHubOrigin(raw string) (string, error) {
	if err := ValidateHubOrigin(raw); err != nil {
		return "", err
	}
	u, _ := url.Parse(raw) // ValidateHubOrigin already parsed and validated it.
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u.String(), nil
}

// NormalizeEnrollmentOrigin is NormalizeHubOrigin for a Hub that a
// ServiceAccount token names: ASCII only, lower case, no default port. An
// international domain must be given in punycode. A Hub served under a path
// keeps that path, since Radar calls the Hub there; the token itself is issued
// for the scheme and host only.
func NormalizeEnrollmentOrigin(raw string) (string, error) {
	if len(raw) > 512 || strings.ContainsFunc(raw, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return "", errors.New("Hub enrollment address must use ASCII characters; use a punycode hostname for an international domain")
	}
	origin, err := NormalizeHubOrigin(raw)
	if err != nil {
		return "", err
	}
	return enrollmentHubOrigin(origin), nil
}

// enrollmentHubOrigin returns origin, already normalized, with the host
// lowercased and a default port dropped, so "https://Hub.example.com:443"
// and "https://hub.example.com" show up as one Hub in the logs.
func enrollmentHubOrigin(origin string) string {
	u, err := url.Parse(origin)
	if err != nil {
		return origin
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
		port = ""
	}
	switch {
	case port != "":
		u.Host = net.JoinHostPort(host, port)
	case strings.Contains(host, ":"):
		u.Host = "[" + host + "]"
	default:
		u.Host = host
	}
	return u.String()
}

// ValidateHubOrigin validates the API origin used by the device-flow client.
// The client sends its device secret in an Authorization header, so plaintext
// is restricted to explicit loopback hosts.
func ValidateHubOrigin(raw string) error {
	if raw == "" {
		return errors.New("Hub API origin is required")
	}
	if raw != strings.TrimSpace(raw) {
		return errors.New("Hub API origin must not contain surrounding whitespace")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("Hub API origin is invalid")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("Hub API origin must use http:// or https://")
	}
	if u.Host == "" || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
		return errors.New("Hub API origin must include a host")
	}
	if u.User != nil {
		return errors.New("Hub API origin must not include credentials")
	}
	// A Hub can be served under a path, such as https://example.com/hub.
	path := strings.TrimRight(u.EscapedPath(), "/")
	if !validHubBasePath(path) {
		return errors.New(`Hub API origin has a path Radar can't use: each part may contain only letters, digits, ".", "_", "~" and "-"`)
	}
	if strings.HasSuffix(path, "/api") {
		return errors.New("Hub API origin must not end in /api: use the Hub's address, like https://hub.example.com")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") {
		return errors.New("Hub API origin must not include a query string or fragment")
	}
	if err := validateURLPort(u); err != nil {
		return err
	}
	if u.Scheme == "http" && !IsLoopbackHostname(u.Hostname()) {
		return errors.New("Hub API origin must use https:// unless the host is localhost or a loopback address")
	}
	return nil
}

// ValidateWebSocketURL validates a Cloud agent endpoint. Plaintext WebSockets
// are useful for local development, but cluster credentials must never cross a
// non-loopback network without TLS.
func ValidateWebSocketURL(raw string) error {
	if raw == "" {
		return errors.New("cloud WebSocket URL is required")
	}
	if raw != strings.TrimSpace(raw) {
		return errors.New("cloud WebSocket URL must not contain surrounding whitespace")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("cloud WebSocket URL is invalid")
	}
	if u.Scheme != "ws" && u.Scheme != "wss" {
		return errors.New("cloud WebSocket URL must use ws:// or wss://")
	}
	if u.Host == "" || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
		return errors.New("cloud WebSocket URL must include a host")
	}
	if u.User != nil {
		return errors.New("cloud WebSocket URL must not include credentials")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return errors.New("cloud WebSocket URL must not include a fragment")
	}
	if u.Scheme == "ws" && !IsLoopbackHostname(u.Hostname()) {
		return errors.New("cloud WebSocket URL must use wss:// unless the host is localhost or a loopback address")
	}
	if err := validateURLPort(u); err != nil {
		return err
	}
	return nil
}

// HubOriginFromWebSocketURL derives the Hub API origin from an agent endpoint.
// Agent URLs are issued as ws(s)://host/agent, or ws(s)://host/<path>/agent by
// a Hub served under a path; status calls use the same authority over http(s)
// and keep that path. Any other path, and query data, never cross protocols.
func HubOriginFromWebSocketURL(raw string) (string, error) {
	if err := ValidateWebSocketURL(raw); err != nil {
		return "", err
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("cloud WebSocket URL is invalid")
	}
	if u.Scheme == "wss" {
		u.Scheme = "https"
	} else {
		u.Scheme = "http"
	}
	base := ""
	if p := strings.TrimRight(u.EscapedPath(), "/"); strings.HasSuffix(p, "/agent") {
		if b := strings.TrimSuffix(p, "/agent"); validHubBasePath(b) && !strings.HasSuffix(b, "/api") {
			base = b
		}
	}
	u.Path = base
	u.RawPath = ""
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	return u.String(), nil
}

func validateURLPort(u *url.URL) error {
	port := u.Port()
	if port == "" {
		return nil
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return errors.New("URL port must be between 1 and 65535")
	}
	return nil
}
