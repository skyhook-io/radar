package cloud

import (
	"net/http"
	"strings"
	"testing"
)

func TestIsLoopbackHostname(t *testing.T) {
	for _, tc := range []struct {
		host string
		want bool
	}{
		{host: "localhost", want: true},
		{host: "LOCALHOST", want: true},
		{host: "127.0.0.1", want: true},
		{host: "127.42.0.9", want: true},
		{host: "::1", want: true},
		{host: "localhost.", want: false},
		{host: "localhost.example", want: false},
		{host: "10.0.0.1", want: false},
		{host: "", want: false},
	} {
		t.Run(tc.host, func(t *testing.T) {
			if got := IsLoopbackHostname(tc.host); got != tc.want {
				t.Fatalf("IsLoopbackHostname(%q) = %v, want %v", tc.host, got, tc.want)
			}
		})
	}
}

func TestValidateWebSocketURLTransportPolicy(t *testing.T) {
	for _, raw := range []string{
		"wss://api.radarhq.io/agent",
		"ws://localhost:9091/agent",
		"ws://127.0.0.2:9091/agent",
		"ws://[::1]:9091/agent",
	} {
		t.Run("valid_"+raw, func(t *testing.T) {
			if err := ValidateWebSocketURL(raw); err != nil {
				t.Fatalf("ValidateWebSocketURL(%q): %v", raw, err)
			}
		})
	}

	for _, raw := range []string{
		"ws://api.radarhq.io/agent",
		"ws://10.0.0.1/agent",
		"ws://localhost.example/agent",
		"https://api.radarhq.io/agent",
		"wss://user:password@api.radarhq.io/agent",
		"wss://api.radarhq.io/agent#fragment",
		"wss://api.radarhq.io:0/agent",
		"wss://api.radarhq.io:65536/agent",
		" wss://api.radarhq.io/agent",
	} {
		t.Run("invalid_"+raw, func(t *testing.T) {
			if err := ValidateWebSocketURL(raw); err == nil {
				t.Fatalf("ValidateWebSocketURL(%q) unexpectedly succeeded", raw)
			}
		})
	}
}

func TestValidateHubOriginTransportPolicy(t *testing.T) {
	for _, raw := range []string{
		"https://api.radarhq.io",
		"https://api.radarhq.io/",
		"http://localhost:9091",
		"http://127.0.0.2:9091",
		"http://[::1]:9091",
		"https://example.com/hub",
		"https://example.com/hub/",
		"https://example.com/apps/radar-hub",
	} {
		t.Run("valid_"+raw, func(t *testing.T) {
			if err := ValidateHubOrigin(raw); err != nil {
				t.Fatalf("ValidateHubOrigin(%q): %v", raw, err)
			}
		})
	}

	for _, raw := range []string{
		"http://api.radarhq.io",
		"http://10.0.0.1",
		"http://localhost.example",
		"https://api.radarhq.io/api",
		"https://example.com/hub/api",
		"https://example.com/hub/../other",
		"https://example.com/./hub",
		"https://example.com//hub",
		"https://example.com/hub%2Fother",
		"https://example.com/hub other",
		"https://example.com/hub?org=test",
		"http://example.com/hub",
		"https://api.radarhq.io?org=test",
		"https://api.radarhq.io:0",
		"https://api.radarhq.io:65536",
	} {
		t.Run("invalid_"+raw, func(t *testing.T) {
			if err := ValidateHubOrigin(raw); err == nil {
				t.Fatalf("ValidateHubOrigin(%q) unexpectedly succeeded", raw)
			}
		})
	}
}

func TestNormalizeHubOrigin(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"https://api.radarhq.io", "https://api.radarhq.io"},
		{"https://api.radarhq.io/", "https://api.radarhq.io"},
		{"http://localhost:9091/", "http://localhost:9091"},
		{"https://example.com/hub", "https://example.com/hub"},
		{"https://example.com/hub/", "https://example.com/hub"},
		{"https://example.com/apps/radar-hub//", "https://example.com/apps/radar-hub"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			got, err := NormalizeHubOrigin(tc.raw)
			if err != nil {
				t.Fatalf("NormalizeHubOrigin(%q): %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("NormalizeHubOrigin(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}

	if _, err := NormalizeHubOrigin("https://api.radarhq.io/api"); err == nil {
		t.Fatal("NormalizeHubOrigin with a path unexpectedly succeeded")
	}
}

func TestHubOriginFromWebSocketURL(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{raw: "wss://api.radarhq.io/agent", want: "https://api.radarhq.io"},
		{raw: "wss://hub.example:8443/agent?transport=websocket", want: "https://hub.example:8443"},
		{raw: "ws://localhost:9091/agent", want: "http://localhost:9091"},
		{raw: "ws://[::1]:9091/agent", want: "http://[::1]:9091"},
		{raw: "wss://example.com/hub/agent", want: "https://example.com/hub"},
		{raw: "wss://example.com/hub/agent/", want: "https://example.com/hub"},
		{raw: "wss://example.com:8443/apps/radar-hub/agent?transport=websocket", want: "https://example.com:8443/apps/radar-hub"},
		{raw: "wss://example.com/hub", want: "https://example.com"},
		{raw: "wss://example.com/api/agent", want: "https://example.com"},
		{raw: "wss://example.com/hub/api/agent", want: "https://example.com"},
		{raw: "wss://example.com/hub/../other/agent", want: "https://example.com"},
		{raw: "wss://example.com/hub%2Fother/agent", want: "https://example.com"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			got, err := HubOriginFromWebSocketURL(tc.raw)
			if err != nil {
				t.Fatalf("HubOriginFromWebSocketURL(%q): %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("HubOriginFromWebSocketURL(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
	if _, err := HubOriginFromWebSocketURL("ws://api.radarhq.io/agent"); err == nil {
		t.Fatal("plaintext remote WebSocket URL unexpectedly accepted")
	}
}

func TestConfigValidateRejectsPlaintextRemoteCloudURL(t *testing.T) {
	cfg := Config{
		URL:       "ws://api.radarhq.io/agent",
		Token:     "rhc_test",
		ClusterID: "cluster-test",
		Handler:   http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
	}
	if err := cfg.validate(); err == nil || !strings.Contains(err.Error(), "must use wss://") {
		t.Fatalf("Config.validate() = %v, want TLS policy error", err)
	}
}

func TestEnrollmentHubOriginIgnoresCaseAndDefaultPort(t *testing.T) {
	for in, want := range map[string]string{
		"https://Hub.Example.com":      "https://hub.example.com",
		"https://hub.example.com:443":  "https://hub.example.com",
		"https://hub.example.com:8443": "https://hub.example.com:8443",
		"http://LOCALHOST:80":          "http://localhost",
		"http://localhost:8080":        "http://localhost:8080",
		"https://[2001:DB8::1]:443":    "https://[2001:db8::1]",
		"https://[2001:db8::1]:8443":   "https://[2001:db8::1]:8443",
	} {
		if got := enrollmentHubOrigin(in); got != want {
			t.Errorf("enrollmentHubOrigin(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHubLinksKeepTheHubPath(t *testing.T) {
	for _, tc := range []struct {
		name, frontend, wantCluster, wantClusters string
	}{
		{"connect link at the root", FrontendOriginFromConnectURL("https://app.radarhq.io/connect/req_123?from=cli#approval"), "https://app.radarhq.io/c/clus_1", "https://app.radarhq.io/clusters"},
		{"frontend address at the root", "https://hub.example.com/", "https://hub.example.com/c/clus_1", "https://hub.example.com/clusters"},
		{"connect link under a path", FrontendOriginFromConnectURL("https://example.com/hub/connect/req_123"), "https://example.com/hub/c/clus_1", "https://example.com/hub/clusters"},
		{"frontend address under a path", "https://example.com/hub", "https://example.com/hub/c/clus_1", "https://example.com/hub/clusters"},
		{"frontend address under a path that looks like a connect link", "https://example.com/connect/hub", "https://example.com/connect/hub/c/clus_1", "https://example.com/connect/hub/clusters"},
		{"connect link under such a path", FrontendOriginFromConnectURL("https://example.com/connect/hub/connect/req_123"), "https://example.com/connect/hub/c/clus_1", "https://example.com/connect/hub/clusters"},
		{"path with an escape is dropped", FrontendOriginFromConnectURL("https://example.com/hub%2Fother/connect/req_123"), "https://example.com/c/clus_1", "https://example.com/clusters"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClusterURL(tc.frontend, "clus_1"); got != tc.wantCluster {
				t.Errorf("ClusterURL(%q) = %q, want %q", tc.frontend, got, tc.wantCluster)
			}
			if got := ClustersURL(tc.frontend); got != tc.wantClusters {
				t.Errorf("ClustersURL(%q) = %q, want %q", tc.frontend, got, tc.wantClusters)
			}
		})
	}
}

func TestNormalizeEnrollmentOrigin(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"https://Hub.Example.com:443/", "https://hub.example.com"},
		{"http://LOCALHOST:80/", "http://localhost"},
		{"https://[::1]:443/", "https://[::1]"},
		{"https://xn--bcher-kva.example/", "https://xn--bcher-kva.example"},
		{"https://Hub.Example.com:443/radar-hub/", "https://hub.example.com/radar-hub"},
	} {
		got, err := NormalizeEnrollmentOrigin(tc.raw)
		if err != nil || got != tc.want {
			t.Errorf("origin %q = %q, %v; want %q", tc.raw, got, err, tc.want)
		}
	}
	for _, raw := range []string{"https://bücher.example", "https://hub.example.com/radar%20hub", "http://hub.example.com", "https://hub.example.com?query", "https://hub.example.com\n"} {
		if _, err := NormalizeEnrollmentOrigin(raw); err == nil {
			t.Errorf("invalid origin %q accepted", raw)
		}
	}
}

func TestHubName(t *testing.T) {
	for _, tc := range []struct{ origin, want string }{
		{"https://api.radarhq.io", "Radar Cloud"},
		{"https://radar.example.com", "Radar Hub"},
		{"https://example.com/radar-hub", "Radar Hub"},
		{"https://radarhq.io.example.com", "Radar Hub"},
		{"", "Radar Cloud"},
	} {
		if got := HubName(tc.origin); got != tc.want {
			t.Errorf("HubName(%q) = %q, want %q", tc.origin, got, tc.want)
		}
	}
}
