package accelerators

import (
	"fmt"
	"strings"
)

// Family separates GPUs from other hardware accelerators (Neuron, TPU, Gaudi)
// so non-GPU accelerators never feed GPU totals.
type Family string

const (
	FamilyGPU         Family = "gpu"
	FamilyAccelerator Family = "accelerator"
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
	UnitNeuronDevice Unit = "neuron_device"
	UnitNeuronCore   Unit = "neuron_core"
	UnitTPUChip      Unit = "tpu_chip"
	UnitGaudiCard    Unit = "gaudi_card"
)

// SharingMode describes how physical hardware is partitioned or shared,
// resolved strictly from node/device evidence. Absence of evidence stays
// SharingUnknown rather than assuming exclusive physical cards.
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

// Certainty matches Radar's shared certainty vocabulary.
type Certainty string

const (
	CertaintyExact      Certainty = "exact"
	CertaintyLowerBound Certainty = "lower_bound"
	CertaintyUpperBound Certainty = "upper_bound"
	CertaintyUnknown    Certainty = "unknown"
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

func UpperBoundCount(v int64) CountFact {
	val := v
	return CountFact{Value: &val, Certainty: CertaintyUpperBound}
}

func UnknownCount() CountFact {
	return CountFact{Value: nil, Certainty: CertaintyUnknown}
}

// IsGPUCountKey reports whether an extended resource key represents a
// count-like GPU resource (whole GPUs, MIG slices, time-sliced/MPS shared GPUs,
// HAMi vGPUs, or discrete Intel GPU device keys). Fractional dimensions
// (gpu.intel.com/millicores, memory.max, tiles; nvidia.com/gpumem, gpucores)
// return false.
func IsGPUCountKey(key string) bool {
	if key == "" {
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

// IsGPUDRADriver reports whether a Kubernetes DRA driver name is a known GPU
// device driver. IMEX / Compute Domain channel drivers (compute-domain.nvidia.com)
// are excluded because they advertise fabric channels rather than GPUs.
func IsGPUDRADriver(driver string) bool {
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

// VendorForKey returns the display vendor name for a resource key or DRA driver.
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

// DefaultUnitForKey returns the unit implied by the resource key alone (before
// node-level sharing labels refine nvidia.com/gpu).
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
	default:
		return UnitGPU
	}
}

// UnitPlural returns the plural display noun for a unit.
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
	case UnitNeuronDevice:
		return "Neuron devices"
	case UnitNeuronCore:
		return "NeuronCores"
	case UnitTPUChip:
		return "TPU chips"
	case UnitGaudiCard:
		return "Gaudi cards"
	default:
		return string(unit)
	}
}

// UnitSingular returns the singular display noun for a unit.
func UnitSingular(unit Unit) string {
	switch unit {
	case UnitGPU:
		return "GPU"
	case UnitMIGSlice:
		return "MIG slice"
	case UnitShare:
		return "share"
	case UnitVGPU:
		return "vGPU"
	case UnitDRADevice:
		return "DRA device"
	case UnitNeuronDevice:
		return "Neuron device"
	case UnitNeuronCore:
		return "NeuronCore"
	case UnitTPUChip:
		return "TPU chip"
	case UnitGaudiCard:
		return "Gaudi card"
	default:
		return string(unit)
	}
}

// FormatUnitCount formats an integer count with its singular or plural unit noun.
func FormatUnitCount(count int64, unit Unit) string {
	if count == 1 || count == -1 {
		return fmt.Sprintf("%d %s", count, UnitSingular(unit))
	}
	return fmt.Sprintf("%d %s", count, UnitPlural(unit))
}
