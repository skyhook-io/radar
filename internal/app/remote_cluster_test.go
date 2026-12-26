package app

import (
	"strings"
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
)

func TestRemoteClusterRequiresCloudConnection(t *testing.T) {
	for _, tt := range []struct {
		tunnel bool
		mode   string
	}{
		{false, "proxy"}, {true, "none"}, {true, "oidc"},
	} {
		cfg := AppConfig{RemoteCluster: true, CloudTunnelConfigured: tt.tunnel}
		cfg.AuthConfig.Mode = tt.mode
		if err := InitializeK8s(cfg); err == nil || !strings.Contains(err.Error(), "Radar Cloud tunnel") {
			t.Errorf("tunnel=%t auth=%q: got %v", tt.tunnel, tt.mode, err)
		}
	}
}

func TestRemoteClusterTurnsOffSelfUpgrade(t *testing.T) {
	previous := k8s.ForceDisableSelfUpgrade
	t.Cleanup(func() { SetGlobals(AppConfig{}); k8s.ForceDisableSelfUpgrade = previous })

	SetGlobals(AppConfig{RemoteCluster: true})
	if !k8s.ForceDisableSelfUpgrade {
		t.Fatal("remote cluster mode left self-upgrade on")
	}
	SetGlobals(AppConfig{})
	if k8s.ForceDisableSelfUpgrade {
		t.Fatal("self-upgrade turned off without --disable-self-upgrade or --remote-cluster")
	}
}
