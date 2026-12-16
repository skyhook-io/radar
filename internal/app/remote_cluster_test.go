package app

import (
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
)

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
