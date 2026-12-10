package accelerators

import (
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
)

// StackComponentRef names one DaemonSet that backs a GPU software component.
// ReadOnly is set by the server when the caller can list DaemonSets in
// Namespace but lacks get permission to open the DaemonSet drawer.
type StackComponentRef struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	ReadOnly  bool   `json:"readOnly,omitempty"`
}

// StackComponent is the readiness state of one recognized GPU software component
// (driver, container toolkit, device plugin, DRA driver, metrics exporter, ...),
// summed over every matching DaemonSet. Desired and Ready come directly from
// DaemonSet status (DesiredNumberScheduled and NumberReady).
type StackComponent struct {
	Key        string              `json:"key"`
	Label      string              `json:"label"`
	Desired    int32               `json:"desired"`
	Ready      int32               `json:"ready"`
	DaemonSets []StackComponentRef `json:"daemonSets"`
}

type stackRule struct {
	key   string
	label string
	match func(name string) bool
}

// stackRules recognizes GPU software DaemonSets across NVIDIA, AMD, AWS Neuron,
// and Intel Gaudi in display order (lower stack layers first).
var stackRules = []stackRule{
	{"driver", "Driver", func(n string) bool {
		return strings.HasPrefix(n, "nvidia-driver-daemonset") ||
			strings.HasPrefix(n, "nvidia-driver-installer") ||
			strings.HasPrefix(n, "nvidia-vgpu-manager-daemonset")
	}},
	{"toolkit", "Container toolkit", func(n string) bool {
		return strings.HasPrefix(n, "nvidia-container-toolkit-daemonset")
	}},
	{"devicePlugin", "Device plugin", func(n string) bool {
		if strings.Contains(n, "mps-control-daemon") {
			return false
		}
		return strings.HasPrefix(n, "nvidia-device-plugin") ||
			strings.HasPrefix(n, "nvidia-gpu-device-plugin") ||
			strings.Contains(n, "-nvidia-device-plugin")
	}},
	{"draDriver", "DRA driver", func(n string) bool {
		return strings.HasPrefix(n, "nvidia-dra-driver-gpu")
	}},
	{"dcgmExporter", "DCGM exporter", func(n string) bool {
		return strings.HasPrefix(n, "nvidia-dcgm-exporter") ||
			strings.HasPrefix(n, "dcgm-exporter") ||
			strings.Contains(n, "-dcgm-exporter")
	}},
	{"featureDiscovery", "Feature discovery", func(n string) bool {
		return strings.HasPrefix(n, "gpu-feature-discovery") || strings.HasPrefix(n, "nvidia-gpu-feature-discovery")
	}},
	{"migManager", "MIG manager", func(n string) bool {
		return strings.HasPrefix(n, "nvidia-mig-manager")
	}},
	{"amdDevicePlugin", "AMD device plugin", func(n string) bool {
		return strings.HasPrefix(n, "amd-gpu-device-plugin") || strings.HasPrefix(n, "amdgpu-device-plugin")
	}},
	{"amdDraDriver", "AMD DRA driver", func(n string) bool {
		return strings.HasPrefix(n, "amd-gpu-dra-driver")
	}},
	{"amdMetricsExporter", "AMD metrics exporter", func(n string) bool {
		return strings.HasPrefix(n, "amd-gpu-metrics-exporter")
	}},
	{"neuronDevicePlugin", "Neuron device plugin", func(n string) bool {
		return strings.HasPrefix(n, "neuron-device-plugin")
	}},
	{"gaudiDevicePlugin", "Gaudi device plugin", func(n string) bool {
		return strings.HasPrefix(n, "habanalabs-device-plugin") || strings.HasPrefix(n, "intel-gaudi-device-plugin")
	}},
}

// SummarizeGPUStack groups recognized GPU software DaemonSets into components
// in deterministic display order. Unrecognized DaemonSets are ignored. Returns
// a non-nil empty slice when none match.
func SummarizeGPUStack(daemonSets []*appsv1.DaemonSet) []StackComponent {
	type dsEntry struct {
		ref     StackComponentRef
		desired int32
		unready bool
	}
	type agg struct {
		comp    StackComponent
		entries []dsEntry
	}
	byKey := map[string]*agg{}
	for _, ds := range daemonSets {
		if ds == nil {
			continue
		}
		for _, rule := range stackRules {
			if !rule.match(ds.Name) {
				continue
			}
			a := byKey[rule.key]
			if a == nil {
				a = &agg{
					comp: StackComponent{
						Key:   rule.key,
						Label: rule.label,
					},
				}
				byKey[rule.key] = a
			}
			a.comp.Desired += ds.Status.DesiredNumberScheduled
			a.comp.Ready += ds.Status.NumberReady
			a.entries = append(a.entries, dsEntry{
				ref:     StackComponentRef{Namespace: ds.Namespace, Name: ds.Name},
				desired: ds.Status.DesiredNumberScheduled,
				unready: ds.Status.NumberReady < ds.Status.DesiredNumberScheduled,
			})
			break
		}
	}
	out := make([]StackComponent, 0, len(byKey))
	for _, rule := range stackRules {
		a := byKey[rule.key]
		if a == nil {
			continue
		}
		entries := a.entries
		if a.comp.Desired > 0 {
			// When at least one matching DaemonSet schedules pods (e.g. GKE's
			// per-size/OS nvidia-gpu-device-plugin variants where only one
			// matches the cluster's nodes), expose only active DaemonSets so
			// clicking the component opens an active DaemonSet rather than an
			// empty 0/0 variant.
			active := make([]dsEntry, 0, len(a.entries))
			for _, e := range a.entries {
				if e.desired > 0 {
					active = append(active, e)
				}
			}
			entries = active
		}
		// Order unready DaemonSets first so clicking a degraded component opens
		// an unready DaemonSet directly, then deterministically by namespace/name.
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].unready != entries[j].unready {
				return entries[i].unready
			}
			if entries[i].ref.Namespace != entries[j].ref.Namespace {
				return entries[i].ref.Namespace < entries[j].ref.Namespace
			}
			return entries[i].ref.Name < entries[j].ref.Name
		})
		a.comp.DaemonSets = make([]StackComponentRef, len(entries))
		for i, e := range entries {
			a.comp.DaemonSets[i] = e.ref
		}
		out = append(out, a.comp)
	}
	return out
}
