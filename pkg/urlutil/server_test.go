package urlutil

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func TestSplitServer(t *testing.T) {
	for _, tc := range []struct{ address, server, path string }{
		{" HTTPS://EXAMPLE.org:443/// ", "https://example.org", ""},
		{"http://[::1]:80/", "http://[::1]", ""},
		{"http://[::1]:8080", "http://[::1]:8080", ""},
		{"https://user:password@gateway.example:8443/a%2Fb///?key=token#fragment", "https://gateway.example:8443", "/a%2Fb"},
		{"https://gateway.example:8443/a/b", "https://gateway.example:8443", "/a/b"},
		{"https://example.org:0443", "https://example.org", ""},
		{"http://example.org:08080", "http://example.org:8080", ""},
		{"https://example.org:0", "", ""},
		{"https://example.org:65536", "", ""},
		{"https://" + strings.Repeat("a", 253), "https://" + strings.Repeat("a", 253), ""},
		{"https://" + strings.Repeat("a", 254), "", ""},
		{"https:///no-host", "", ""},
		{"https://:9443/path", "", ""},
		{"gateway.example/path", "", ""},
	} {
		server, hash := SplitServer(tc.address)
		var want string
		if tc.path != "" {
			want = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(tc.path)))
		}
		if server != tc.server || hash != want {
			t.Errorf("SplitServer(%q) = %q, %q", tc.address, server, hash)
		}
	}
}
