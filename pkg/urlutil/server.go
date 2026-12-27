package urlutil

import (
	"crypto/sha256"
	"fmt"
	"net/url"
	"strings"
)

// The longest DNS name. IP addresses are shorter.
const maxHostname = 253

// SplitServer reduces an API server address to the two values to compare it by.
// The server is scheme://host[:port], in lower case and without the scheme's
// default port. The pathHash is "sha256:<hex>" of the escaped path without
// trailing slashes, or empty for the root. Encoded and doubled slashes stay,
// because a gateway can tell clusters apart by them. User info, query and
// fragment are dropped. Both results are empty when the address isn't HTTP or
// HTTPS, has no usable host or uses a port outside 1–65535.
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
