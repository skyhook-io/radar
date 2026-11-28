package server

import (
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
)

func TestMergeNamespaceCapabilitiesUsesCleanNamespaceDenies(t *testing.T) {
	caps := &k8s.Capabilities{
		Exec:        true,
		Logs:        true,
		PortForward: true,
		WorkloadWrites: k8s.WorkloadWritePermissions{
			Deployments:     true,
			DaemonSets:      true,
			StatefulSets:    true,
			Rollouts:        true,
			Workflows:       true,
			CronJobs:        true,
			CreateJobs:      true,
			Jobs:            true,
			ExternalSecrets: true,
		},
	}
	nsCaps := &k8s.NamespaceCapabilities{}

	mergeNamespaceCapabilities(caps, nsCaps)

	if caps.Exec || caps.Logs || caps.PortForward {
		t.Fatalf("clean namespace denies should override global exec/log/port-forward grants: %+v", caps)
	}
	if caps.WorkloadWrites != (k8s.WorkloadWritePermissions{}) {
		t.Fatalf("clean namespace denies should override global workload write grants: %+v", caps.WorkloadWrites)
	}
}

func TestMergeNamespaceCapabilitiesPreservesGlobalOnErroredChecks(t *testing.T) {
	caps := &k8s.Capabilities{
		Exec:        true,
		Logs:        true,
		PortForward: true,
		WorkloadWrites: k8s.WorkloadWritePermissions{
			Deployments:     true,
			DaemonSets:      true,
			StatefulSets:    true,
			Rollouts:        true,
			Workflows:       true,
			CronJobs:        true,
			CreateJobs:      true,
			Jobs:            true,
			ExternalSecrets: true,
		},
	}
	nsCaps := &k8s.NamespaceCapabilities{
		Errors: k8s.NamespaceCapabilityErrors{
			Exec: true,
			WorkloadWrites: k8s.WorkloadWriteCapabilityErrors{
				Deployments:     true,
				Workflows:       true,
				CronJobs:        true,
				CreateJobs:      true,
				Jobs:            true,
				ExternalSecrets: true,
			},
		},
	}

	mergeNamespaceCapabilities(caps, nsCaps)

	if !caps.Exec {
		t.Fatal("errored exec check should preserve existing global grant")
	}
	if caps.Logs || caps.PortForward {
		t.Fatalf("clean namespace denies should still override non-errored grants: logs=%v portForward=%v", caps.Logs, caps.PortForward)
	}
	if !caps.WorkloadWrites.Deployments {
		t.Fatal("errored deployment write check should preserve existing global grant")
	}
	if !caps.WorkloadWrites.Workflows {
		t.Fatal("errored workflow write check should preserve existing global grant")
	}
	if !caps.WorkloadWrites.CronJobs || !caps.WorkloadWrites.CreateJobs {
		t.Fatalf("errored CronJob action checks should preserve global grants: %+v", caps.WorkloadWrites)
	}
	if !caps.WorkloadWrites.Jobs || !caps.WorkloadWrites.ExternalSecrets {
		t.Fatalf("errored Job/ExternalSecret action checks should preserve global grants: %+v", caps.WorkloadWrites)
	}
	if caps.WorkloadWrites.DaemonSets || caps.WorkloadWrites.StatefulSets || caps.WorkloadWrites.Rollouts {
		t.Fatalf("clean workload write denies should still override non-errored grants: %+v", caps.WorkloadWrites)
	}
}

func TestMergeNamespaceCapabilitiesJobAndExternalSecretActionsAreIndependent(t *testing.T) {
	for _, jobsAllowed := range []bool{false, true} {
		caps := &k8s.Capabilities{
			WorkloadWrites: k8s.WorkloadWritePermissions{Jobs: !jobsAllowed, ExternalSecrets: jobsAllowed},
		}
		writes := k8s.WorkloadWritePermissions{Jobs: jobsAllowed, ExternalSecrets: !jobsAllowed}
		mergeNamespaceCapabilities(caps, &k8s.NamespaceCapabilities{WorkloadWrites: writes})
		if caps.WorkloadWrites != writes {
			t.Errorf("got %+v, want namespace grants %+v", caps.WorkloadWrites, writes)
		}
	}
}

func TestMergeNamespaceCapabilitiesCronJobActionsAreIndependent(t *testing.T) {
	for _, patch := range []bool{false, true} {
		caps := &k8s.Capabilities{
			WorkloadWrites: k8s.WorkloadWritePermissions{CronJobs: !patch, CreateJobs: patch},
		}
		writes := k8s.WorkloadWritePermissions{CronJobs: patch, CreateJobs: !patch}
		mergeNamespaceCapabilities(caps, &k8s.NamespaceCapabilities{WorkloadWrites: writes})
		if caps.WorkloadWrites != writes {
			t.Errorf("got %+v, want namespace grants %+v", caps.WorkloadWrites, writes)
		}
	}
}

// Helm writes are namespace-scoped like the rest: a user who can create Secrets
// only in their team's namespace gets the Helm buttons there and nowhere else.
func TestMergeNamespaceCapabilitiesHelmWrite(t *testing.T) {
	caps := &k8s.Capabilities{HelmWrite: false}
	mergeNamespaceCapabilities(caps, &k8s.NamespaceCapabilities{HelmWrite: true})
	if !caps.HelmWrite {
		t.Fatal("a clean namespace grant should enable Helm writes there")
	}

	caps = &k8s.Capabilities{HelmWrite: true}
	mergeNamespaceCapabilities(caps, &k8s.NamespaceCapabilities{})
	if caps.HelmWrite {
		t.Fatal("a clean namespace deny should override a global Helm write grant")
	}
}

func TestPodDebugNeedsBothNamespacePermissions(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "false")
	for _, exec := range []bool{false, true} {
		for _, update := range []bool{false, true} {
			caps := &k8s.Capabilities{Exec: true, PodDebug: true}
			mergeNamespaceCapabilities(caps, &k8s.NamespaceCapabilities{Exec: exec, PodDebug: update})
			if caps.PodDebug != (exec && update) {
				t.Errorf("exec=%v, update ephemeralcontainers=%v: podDebug=%v", exec, update, caps.PodDebug)
			}
		}
	}
}

func TestPodDebugHiddenInCloudMode(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "true")
	caps := &k8s.Capabilities{}
	mergeNamespaceCapabilities(caps, &k8s.NamespaceCapabilities{Exec: true, PodDebug: true})
	if caps.PodDebug {
		t.Fatal("hosted view offered the direct debug action")
	}
}

func TestMergeNamespaceCapabilitiesPodEvict(t *testing.T) {
	// Clean namespace grant enables PodEvict in that namespace.
	caps := &k8s.Capabilities{PodEvict: false}
	mergeNamespaceCapabilities(caps, &k8s.NamespaceCapabilities{PodEvict: true})
	if !caps.PodEvict {
		t.Fatal("clean namespace grant should enable PodEvict")
	}

	// Clean namespace deny overrides a global PodEvict grant.
	caps = &k8s.Capabilities{PodEvict: true}
	mergeNamespaceCapabilities(caps, &k8s.NamespaceCapabilities{})
	if caps.PodEvict {
		t.Fatal("clean namespace deny should override global PodEvict grant")
	}

	// Errored namespace check preserves an existing global PodEvict grant.
	caps = &k8s.Capabilities{PodEvict: true}
	mergeNamespaceCapabilities(caps, &k8s.NamespaceCapabilities{
		Errors: k8s.NamespaceCapabilityErrors{PodEvict: true},
	})
	if !caps.PodEvict {
		t.Fatal("errored namespace check should preserve global PodEvict grant")
	}
}
