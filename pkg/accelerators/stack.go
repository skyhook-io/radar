package accelerators

import (
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
)

// StackComponentRef names one DaemonSet that backs a GPU software component.
type StackComponentRef struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// StackComponent is the rollout state of one piece of the GPU software stack
// (driver, device plugin, DCGM exporter, ...), summed over every DaemonSet
// that provides it. Desired and Ready come from DaemonSet status, so a
// component with Ready < Desired has Pods that are not running correctly on
// some GPU nodes.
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

// stackRules recognizes the GPU software DaemonSets by the names the NVIDIA GPU
// Operator, the standalone NVIDIA Helm charts, and GKE's managed device plugin
// use. Order is the display order: lower layers first.
var stackRules = []stackRule{
	{"driver", "Driver", func(n string) bool {
		return strings.HasPrefix(n, "nvidia-driver-daemonset") || strings.HasPrefix(n, "nvidia-vgpu-manager-daemonset")
	}},
	{"toolkit", "Container toolkit", func(n string) bool {
		return strings.HasPrefix(n, "nvidia-container-toolkit-daemonset")
	}},
	{"devicePlugin", "Device plugin", func(n string) bool {
		return strings.HasPrefix(n, "nvidia-device-plugin") || strings.HasPrefix(n, "nvidia-gpu-device-plugin")
	}},
	{"dcgmExporter", "DCGM exporter", func(n string) bool {
		return strings.HasPrefix(n, "nvidia-dcgm-exporter") || strings.HasPrefix(n, "dcgm-exporter")
	}},
	{"featureDiscovery", "Feature discovery", func(n string) bool {
		return strings.HasPrefix(n, "gpu-feature-discovery") || strings.HasPrefix(n, "nvidia-gpu-feature-discovery")
	}},
	{"migManager", "MIG manager", func(n string) bool {
		return strings.HasPrefix(n, "nvidia-mig-manager")
	}},
}

// SummarizeGPUStack groups recognized GPU software DaemonSets into components
// in display order. Unrecognized DaemonSets are ignored. It returns an empty
// slice when none are found (for example on clusters whose nodes ship the
// driver in the image and run no in-cluster GPU software).
func SummarizeGPUStack(daemonSets []*appsv1.DaemonSet) []StackComponent {
	byKey := map[string]*StackComponent{}
	for _, ds := range daemonSets {
		if ds == nil {
			continue
		}
		for _, rule := range stackRules {
			if !rule.match(ds.Name) {
				continue
			}
			c := byKey[rule.key]
			if c == nil {
				c = &StackComponent{Key: rule.key, Label: rule.label, DaemonSets: []StackComponentRef{}}
				byKey[rule.key] = c
			}
			c.Desired += ds.Status.DesiredNumberScheduled
			c.Ready += ds.Status.NumberReady
			c.DaemonSets = append(c.DaemonSets, StackComponentRef{Namespace: ds.Namespace, Name: ds.Name})
			break
		}
	}
	out := make([]StackComponent, 0, len(byKey))
	for _, rule := range stackRules {
		if c := byKey[rule.key]; c != nil {
			sort.Slice(c.DaemonSets, func(i, j int) bool {
				if c.DaemonSets[i].Namespace != c.DaemonSets[j].Namespace {
					return c.DaemonSets[i].Namespace < c.DaemonSets[j].Namespace
				}
				return c.DaemonSets[i].Name < c.DaemonSets[j].Name
			})
			out = append(out, *c)
		}
	}
	return out
}
