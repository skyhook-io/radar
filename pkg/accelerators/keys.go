package accelerators

import (
	"strings"

	"github.com/skyhook-io/radar/pkg/capacityapi"
)

// Family separates GPUs from other hardware accelerators (Neuron, TPU, Gaudi)
// so non-GPU accelerators never feed GPU totals.
type Family string

const (
	FamilyGPU         Family = "gpu"
	FamilyAccelerator Family = "other_accelerator"
)

// Unit names the scheduler/device unit of an accelerator class. Different units
// are never summed together across rows.
type Unit string

const (
	UnitGPU          Unit = "gpu"
	UnitMIGSlice     Unit = "mig_slice"
	UnitShare        Unit = "share"
	UnitVGPU         Unit = "vgpu"
	UnitDRADevice    Unit = "dra_device"
	UnitDRAClaim     Unit = "dra_claim"
	UnitNeuronDevice Unit = "neuron_device"
	UnitNeuronCore   Unit = "neuron_core"
	UnitTPUChip      Unit = "tpu_chip"
	UnitGaudiCard    Unit = "gaudi_card"
	UnitUnknown      Unit = "unknown"
)

// SharingMode describes how physical hardware is partitioned or shared,
// resolved from node labels/annotations and resource-key conventions (or
// SharingDRA for devices advertised through Kubernetes DRA ResourceSlices).
// Absence of sharing evidence stays SharingUnknown rather than assuming
// exclusive physical cards.
type SharingMode string

const (
	SharingExclusive  SharingMode = "exclusive"
	SharingMIG        SharingMode = "mig"
	SharingTimeSliced SharingMode = "time_sliced"
	SharingMPS        SharingMode = "mps"
	SharingHAMi       SharingMode = "hami"
	SharingDRA        SharingMode = "dra"
	SharingUnknown    SharingMode = "unknown"
)

// DiscoverySource names one positive GPU evidence source observed by the caller.
type DiscoverySource string

const (
	DiscoveryNodes          DiscoverySource = "nodes"
	DiscoveryPods           DiscoverySource = "pods"
	DiscoveryKueueWorkloads DiscoverySource = "kueueWorkloads"
	DiscoveryResourceSlices DiscoverySource = "resourceSlices"
	DiscoveryResourceClaims DiscoverySource = "resourceClaims"
)

// AttentionCategory classifies a GPU attention item by subject scope.
type AttentionCategory string

const (
	AttentionDevice   AttentionCategory = "device"
	AttentionWorkload AttentionCategory = "workload"
)

// Certainty aliases Radar's shared certainty vocabulary from pkg/capacityapi.
type Certainty = capacityapi.Certainty

const (
	CertaintyExact      Certainty = capacityapi.CertaintyExact
	CertaintyLowerBound Certainty = capacityapi.CertaintyLowerBound
	CertaintyUnknown    Certainty = capacityapi.CertaintyUnknown
)

// CountFact pairs an optional integer count with its certainty.
// A nil Value with CertaintyUnknown means unavailable — never zero.
type CountFact struct {
	Value     *int64    `json:"value"`
	Certainty Certainty `json:"certainty"`
}

func ExactCount(v int64) CountFact {
	val := v
	return CountFact{Value: &val, Certainty: CertaintyExact}
}

func LowerBoundCount(v int64) CountFact {
	val := v
	return CountFact{Value: &val, Certainty: CertaintyLowerBound}
}

func UnknownCount() CountFact {
	return CountFact{Value: nil, Certainty: CertaintyUnknown}
}

// DRADeviceClassResourcePrefix is Kubernetes's native extended-resource prefix
// for DRA DeviceClasses (e.g. deviceclass.resource.kubernetes.io/<className>).
// DeviceClass names do not prove which DRA driver backs them without reading
// DeviceClass objects, so these keys are treated as unresolved DRA demand until
// allocation rather than exact GPU inventory/demand.
const DRADeviceClassResourcePrefix = "deviceclass.resource.kubernetes.io/"

// IsGPUCountKey reports whether an extended resource key represents a
// count-like GPU resource (whole GPUs, MIG slices, time-sliced/MPS shared GPUs,
// HAMi vGPUs, or discrete Intel GPU device keys). Fractional dimensions
// (gpu.intel.com/millicores, memory.max, tiles; nvidia.com/gpumem, gpucores)
// and unverified DRA DeviceClass keys return false.
func IsGPUCountKey(key string) bool {
	if key == "" || strings.HasPrefix(key, DRADeviceClassResourcePrefix) {
		return false
	}
	if strings.HasSuffix(key, "/gpu") {
		return true
	}
	if key == "nvidia.com/gpu.shared" || key == "nvidia.com/vgpu" {
		return true
	}
	if strings.HasPrefix(key, "nvidia.com/mig-") {
		return true
	}
	if key == "gpu.intel.com/i915" || key == "gpu.intel.com/xe" {
		return true
	}
	return false
}

// IsOtherAcceleratorKey reports whether an extended resource key represents a
// recognized non-GPU hardware accelerator (AWS Neuron, Google TPU, Intel/Habana Gaudi).
func IsOtherAcceleratorKey(key string) bool {
	switch key {
	case "aws.amazon.com/neuron",
		"aws.amazon.com/neurondevice",
		"aws.amazon.com/neuroncore",
		"google.com/tpu",
		"habana.ai/gaudi":
		return true
	default:
		return false
	}
}

// IsAcceleratorCountKey reports whether key is any recognized GPU or non-GPU
// hardware accelerator count resource.
func IsAcceleratorCountKey(key string) bool {
	return IsGPUCountKey(key) || IsOtherAcceleratorKey(key)
}

// FamilyForKey returns the accelerator family for a recognized count key.
func FamilyForKey(key string) (Family, bool) {
	if IsGPUCountKey(key) {
		return FamilyGPU, true
	}
	if IsOtherAcceleratorKey(key) {
		return FamilyAccelerator, true
	}
	return "", false
}

// ParseMIGProfile extracts the MIG profile from a key like
// "nvidia.com/mig-3g.40gb" or "nvidia.com/mig-3g.40gb.shared".
func ParseMIGProfile(key string) (string, bool) {
	profile, ok := strings.CutPrefix(key, "nvidia.com/mig-")
	if !ok || profile == "" {
		return "", false
	}
	profile = strings.TrimSuffix(profile, ".shared")
	if profile == "" {
		return "", false
	}
	return profile, true
}

// isGPUDRADriver reports whether a Kubernetes DRA driver name is a known GPU
// device driver. IMEX / Compute Domain channel drivers (compute-domain.nvidia.com)
// are excluded because they advertise fabric channels rather than GPUs.
func isGPUDRADriver(driver string) bool {
	d := strings.ToLower(strings.TrimSpace(driver))
	switch d {
	case "gpu.nvidia.com",
		"dra.nvidia.com",
		"gpu.amd.com",
		"gpu.intel.com":
		return true
	default:
		return false
	}
}

// VendorForKey returns a display vendor label for a resource key or DRA driver.
// Unrecognized domain-qualified keys return their domain prefix; keys without a
// domain return "Unknown".
func VendorForKey(key string) string {
	lower := strings.ToLower(key)
	switch {
	case strings.Contains(lower, "nvidia.com"):
		return "NVIDIA"
	case strings.Contains(lower, "amd.com"):
		return "AMD"
	case strings.Contains(lower, "intel.com"):
		return "Intel"
	case strings.HasPrefix(lower, "aws.amazon.com/neuron"):
		return "AWS"
	case strings.HasPrefix(lower, "google.com/tpu"):
		return "Google"
	case strings.HasPrefix(lower, "habana.ai/"):
		return "Habana"
	default:
		if domain, _, ok := strings.Cut(key, "/"); ok && domain != "" {
			return domain
		}
		return "Unknown"
	}
}

// DefaultUnitForKey returns the scheduler/device unit implied by a recognized
// accelerator resource key (or synthetic "dra:<driver>" identifier used for DRA
// classes), before node-level sharing labels refine nvidia.com/gpu.
// Callers should gate unrecognized keys with IsAcceleratorCountKey first.
func DefaultUnitForKey(key string) Unit {
	switch {
	case strings.HasPrefix(key, "nvidia.com/mig-") && strings.HasSuffix(key, ".shared"):
		return UnitShare
	case strings.HasPrefix(key, "nvidia.com/mig-"):
		return UnitMIGSlice
	case key == "nvidia.com/gpu.shared":
		return UnitShare
	case key == "nvidia.com/vgpu":
		return UnitVGPU
	case key == "aws.amazon.com/neuron", key == "aws.amazon.com/neurondevice":
		return UnitNeuronDevice
	case key == "aws.amazon.com/neuroncore":
		return UnitNeuronCore
	case key == "google.com/tpu":
		return UnitTPUChip
	case key == "habana.ai/gaudi":
		return UnitGaudiCard
	case strings.HasPrefix(key, "dra:"):
		return UnitDRADevice
	case strings.HasPrefix(key, DRADeviceClassResourcePrefix):
		return UnitUnknown
	case strings.HasSuffix(key, "/gpu"), key == "gpu.intel.com/i915", key == "gpu.intel.com/xe":
		return UnitGPU
	default:
		return UnitUnknown
	}
}

// IsIdentifiedProduct reports whether product is a real hardware product label
// rather than one of this package's synthetic unknown/unidentified placeholders.
func IsIdentifiedProduct(product string) bool {
	if product == "" {
		return false
	}
	return !strings.HasPrefix(product, "Unknown") &&
		!strings.HasPrefix(product, "Unidentified ") &&
		!strings.HasPrefix(product, "DRA ")
}

// UnitPlural returns the plural display noun for a unit (used for unitLabel).
func UnitPlural(unit Unit) string {
	switch unit {
	case UnitGPU:
		return "GPUs"
	case UnitMIGSlice:
		return "MIG slices"
	case UnitShare:
		return "shares"
	case UnitVGPU:
		return "vGPUs"
	case UnitDRADevice:
		return "DRA devices"
	case UnitDRAClaim:
		return "DRA claims"
	case UnitNeuronDevice:
		return "Neuron devices"
	case UnitNeuronCore:
		return "NeuronCores"
	case UnitTPUChip:
		return "TPU chips"
	case UnitGaudiCard:
		return "Gaudi cards"
	case UnitUnknown:
		return "units"
	default:
		return string(unit)
	}
}
