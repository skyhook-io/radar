package helm

import (
	"testing"

	"github.com/skyhook-io/radar/pkg/helmhistory"
)

func TestReleasePrioritySurfacesOperationSignals(t *testing.T) {
	currentFailure := HelmRelease{Status: "failed"}
	rolledBack := HelmRelease{Status: "deployed", ResourceHealth: "healthy", LastOperation: &HelmOperation{Kind: helmhistory.KindUpgradeRolledBack}}
	unhealthy := HelmRelease{Status: "deployed", ResourceHealth: "unhealthy"}
	manualRollback := HelmRelease{Status: "deployed", ResourceHealth: "healthy", LastOperation: &HelmOperation{Kind: helmhistory.KindRollback}}
	healthy := HelmRelease{Status: "deployed", ResourceHealth: "healthy"}

	if ReleasePriority(currentFailure) >= ReleasePriority(rolledBack) {
		t.Fatalf("current failure should outrank rolled-back failed upgrade")
	}
	if ReleasePriority(rolledBack) >= ReleasePriority(unhealthy) {
		t.Fatalf("rolled-back failed upgrade should outrank unhealthy ordinary release for Helm debugging")
	}
	if ReleasePriority(unhealthy) >= ReleasePriority(manualRollback) {
		t.Fatalf("unhealthy release should outrank manual rollback")
	}
	if ReleasePriority(manualRollback) >= ReleasePriority(healthy) {
		t.Fatalf("manual rollback should outrank ordinary healthy release")
	}
}
