package substrate

import (
	"strings"
	"testing"
)

func TestInstallationForRemoteCluster(t *testing.T) {
	for _, tc := range []struct {
		endpoint, want string
		refused        bool
	}{
		{endpoint: "api.ate-system.svc:443"},
		{endpoint: "api.ate-system.svc.cluster.local:443"},
		{endpoint: "API.ate-system.SVC:443"},
		{endpoint: "Custom-API.other.Svc:8443", want: "Custom-API.other.Svc:8443", refused: true},
		{endpoint: "custom-api.other.svc:8443", want: "custom-api.other.svc:8443", refused: true},
		{endpoint: "api.ate-system.svc:8443", want: "api.ate-system.svc:8443", refused: true},
		{endpoint: "substrate.example.com:443", want: "substrate.example.com:443"},
		{endpoint: "10.0.0.7:443", want: "10.0.0.7:443"},
	} {
		c := InstallationConfig{Enabled: true, Settings: Settings{Endpoint: tc.endpoint, ServerName: APIServerName, CAFile: "/etc/ca.crt"}}
		got := c.ForRemoteCluster()
		if got.Settings.Endpoint != tc.want {
			t.Errorf("%s: endpoint = %q, want %q", tc.endpoint, got.Settings.Endpoint, tc.want)
		}
		if refused := got.Err != nil; refused != tc.refused {
			t.Errorf("%s: refused = %v (%v), want %t", tc.endpoint, refused, got.Err, tc.refused)
		}
		if got.Err != nil && !strings.Contains(got.Err.Error(), "RADAR_SUBSTRATE_ENDPOINT") {
			t.Errorf("%s: error does not name the setting: %v", tc.endpoint, got.Err)
		}
		if got.Settings.ServerName != APIServerName || got.Settings.CAFile != "/etc/ca.crt" {
			t.Errorf("%s: TLS settings changed: %+v", tc.endpoint, got.Settings)
		}
	}
}
