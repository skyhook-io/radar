package urlutil

import (
	"crypto/sha256"
	"fmt"
	"net/url"
	"strings"
)

// The longest DNS name. IP addresses are shorter.
const maxHostname = 253

// SplitServer returns an empty server for invalid addresses. Hash the escaped
// path without trailing slashes. Preserve encoded separators and interior
// slashes because a gateway can use them to distinguish clusters.
func SplitServer(address string) (server, pathHash string) {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || strings.ContainsAny(u.Host, "%\\") {
		return "", ""
	}
	host := strings.ToLower(u.Hostname())
	if len(host) > maxHostname {
		return "", ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	server = u.Scheme + "://" + host
	port := u.Port()
	if port != "" {
		var ok bool
		port, ok = canonicalPort(port)
		if !ok || port == "0" {
			return "", ""
		}
	}
	if port != "" && !(u.Scheme == "https" && port == "443" || u.Scheme == "http" && port == "80") {
		server += ":" + port
	}
	if path := strings.TrimRight(u.EscapedPath(), "/"); path != "" {
		pathHash = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(path)))
	}
	return server, pathHash
}
