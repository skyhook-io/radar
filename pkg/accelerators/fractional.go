package accelerators

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// FractionalGPUProvider identifies the sharing mechanism behind a fractional
// GPU request on a Pod. Fractional requests are kept strictly separate from
// integer whole-GPU counts so unit honesty is never broken.
type FractionalGPUProvider string

const (
	FractionalProviderKAI  FractionalGPUProvider = "kai"
	FractionalProviderHAMi FractionalGPUProvider = "hami"
)

const (
	// KAI Scheduler pod metadata keys (KAI-Scheduler v0.17.0 / docs/gpu-sharing).
	LabelKAIQueue              = "kai.scheduler/queue"
	AnnotationKAIGPUFraction   = "gpu-fraction"
	AnnotationKAIGPUMemory     = "gpu-memory"
	AnnotationKAIGPUNumDevices = "gpu-fraction-num-devices"
	AnnotationKAIGPUContainer  = "gpu-fraction-container-name"
	AnnotationKAIGPUGroup      = "gpu-group"
	AnnotationRunAIGPUGroup    = "runai-gpu-group"

	kaiContainerMemoryPrefix        = "nvidia.com/container."
	kaiContainerMemoryRequestSuffix = ".gpu-memory.request"
	kaiContainerMemoryLimitSuffix   = ".gpu-memory.limit"

	// HAMi fractional resource keys.
	ResourceHAMiGPUMem        corev1.ResourceName = "nvidia.com/gpumem"
	ResourceHAMiGPUMemPercent corev1.ResourceName = "nvidia.com/gpumem-percentage"
	ResourceHAMiGPUCores      corev1.ResourceName = "nvidia.com/gpucores"
)

// FractionalGPURequest describes one structured fractional GPU request declared
// on a Pod via KAI Scheduler annotations or HAMi extended resources.
type FractionalGPURequest struct {
	Provider       FractionalGPUProvider `json:"provider"`
	Label          string                `json:"label"`
	Fraction       *float64              `json:"fraction,omitempty"`
	Devices        int                   `json:"devices,omitempty"`
	MemoryMiB      *int64                `json:"memoryMiB,omitempty"`
	MemoryLimitMiB *int64                `json:"memoryLimitMiB,omitempty"`
	MemoryPercent  *int64                `json:"memoryPercent,omitempty"`
	CoresPercent   *int64                `json:"coresPercent,omitempty"`
	Container      string                `json:"container,omitempty"`
}

// PodKAIQueue returns the KAI Scheduler queue name declared on pod via the
// standard kai.scheduler/queue label, or empty if unset.
func PodKAIQueue(pod *corev1.Pod) string {
	if pod == nil || pod.Labels == nil {
		return ""
	}
	return strings.TrimSpace(pod.Labels[LabelKAIQueue])
}

// IsKAIReservationPod reports whether pod is a KAI Scheduler GPU-sharing
// reservation placeholder Pod holding a physical GPU for fractional workloads.
func IsKAIReservationPod(pod *corev1.Pod) bool {
	if pod == nil {
		return false
	}
	if pod.Labels != nil {
		switch strings.ToLower(strings.TrimSpace(pod.Labels["app"])) {
		case "kai-reservation", "runai-reservation":
			return true
		}
		switch strings.ToLower(strings.TrimSpace(pod.Labels["app.kubernetes.io/name"])) {
		case "kai-reservation", "runai-reservation":
			return true
		}
	}
	if pod.Annotations != nil && (strings.TrimSpace(pod.Annotations[AnnotationKAIGPUGroup]) != "" || strings.TrimSpace(pod.Annotations[AnnotationRunAIGPUGroup]) != "") {
		lower := strings.ToLower(pod.Name)
		if strings.HasPrefix(lower, "kai-reservation-") || strings.HasPrefix(lower, "runai-reservation-") {
			return true
		}
	}
	return false
}

// PodHasKAISharing reports whether pod carries affirmative KAI GPU-sharing
// signals (fractional annotations, NvFractions container memory annotations,
// GPU-group assignment, or reservation markers). Used by DCGM telemetry to
// prevent classifying a KAI-shared physical card as SharingExclusive.
func PodHasKAISharing(pod *corev1.Pod) bool {
	if pod == nil {
		return false
	}
	if IsKAIReservationPod(pod) {
		return true
	}
	if pod.Annotations != nil {
		if strings.TrimSpace(pod.Annotations[AnnotationKAIGPUGroup]) != "" ||
			strings.TrimSpace(pod.Annotations[AnnotationRunAIGPUGroup]) != "" {
			return true
		}
	}
	for _, req := range PodFractionalGPURequests(pod) {
		if req.Provider == FractionalProviderKAI {
			return true
		}
	}
	return false
}

// HasFractionalGPURequest reports whether pod declares at least one valid
// fractional GPU request (KAI annotations or HAMi fractional dimensions).
func HasFractionalGPURequest(pod *corev1.Pod) bool {
	return len(PodFractionalGPURequests(pod)) > 0
}

// PodFractionalGPURequests extracts all valid fractional GPU requests from pod
// in deterministic order. Never mutates or adds into integer whole-GPU counts.
func PodFractionalGPURequests(pod *corev1.Pod) []FractionalGPURequest {
	if pod == nil {
		return nil
	}
	var out []FractionalGPURequest
	out = append(out, parseKAIFractionalRequests(pod)...)
	out = append(out, parseHAMiFractionalRequests(pod)...)
	return out
}

func parseKAIFractionalRequests(pod *corev1.Pod) []FractionalGPURequest {
	if pod == nil || len(pod.Annotations) == 0 {
		return nil
	}
	ann := pod.Annotations
	numDevices := 1
	if raw := strings.TrimSpace(ann[AnnotationKAIGPUNumDevices]); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			numDevices = n
		}
	}

	// 1. NvFractions per-container memory annotations:
	//    nvidia.com/container.<name>.gpu-memory.request / .limit
	type nvMem struct {
		reqMiB *int64
		limMiB *int64
	}
	byContainer := map[string]*nvMem{}
	for k, v := range ann {
		if !strings.HasPrefix(k, kaiContainerMemoryPrefix) {
			continue
		}
		rest := strings.TrimPrefix(k, kaiContainerMemoryPrefix)
		var cname string
		isReq := false
		if strings.HasSuffix(rest, kaiContainerMemoryRequestSuffix) {
			cname = strings.TrimSuffix(rest, kaiContainerMemoryRequestSuffix)
			isReq = true
		} else if strings.HasSuffix(rest, kaiContainerMemoryLimitSuffix) {
			cname = strings.TrimSuffix(rest, kaiContainerMemoryLimitSuffix)
		} else {
			continue
		}
		if cname == "" {
			continue
		}
		mib, ok := parseQuantityToMiB(v)
		if !ok {
			continue
		}
		entry := byContainer[cname]
		if entry == nil {
			entry = &nvMem{}
			byContainer[cname] = entry
		}
		if isReq {
			entry.reqMiB = &mib
		} else {
			entry.limMiB = &mib
		}
	}

	var out []FractionalGPURequest
	if len(byContainer) > 0 {
		names := make([]string, 0, len(byContainer))
		for c := range byContainer {
			names = append(names, c)
		}
		sort.Strings(names)
		for _, cname := range names {
			m := byContainer[cname]
			if m.reqMiB == nil && m.limMiB == nil {
				continue
			}
			req := FractionalGPURequest{
				Provider:       FractionalProviderKAI,
				MemoryMiB:      m.reqMiB,
				MemoryLimitMiB: m.limMiB,
				Container:      cname,
			}
			if numDevices > 1 {
				req.Devices = numDevices
			}
			req.Label = formatKAIMemoryLabel(m.reqMiB, m.limMiB, numDevices)
			out = append(out, req)
		}
	}

	// 2. Legacy / NonMemoryEnforced / HamiCore pod-level annotations:
	//    gpu-fraction (0 < f <= 1) and gpu-memory (positive integer MiB).
	targetContainer := strings.TrimSpace(ann[AnnotationKAIGPUContainer])
	if rawFrac := strings.TrimSpace(ann[AnnotationKAIGPUFraction]); rawFrac != "" {
		if f, err := strconv.ParseFloat(rawFrac, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0 && f <= 1 {
			val := f
			req := FractionalGPURequest{
				Provider:  FractionalProviderKAI,
				Fraction:  &val,
				Container: targetContainer,
			}
			if numDevices > 1 {
				req.Devices = numDevices
			}
			req.Label = formatKAIFractionLabel(f, numDevices)
			out = append(out, req)
		}
	}

	if rawMem := strings.TrimSpace(ann[AnnotationKAIGPUMemory]); rawMem != "" {
		// Upstream KAI docs: gpu-memory is a positive integer in MiB.
		if mib, err := strconv.ParseInt(rawMem, 10, 64); err == nil && mib > 0 {
			val := mib
			req := FractionalGPURequest{
				Provider:  FractionalProviderKAI,
				MemoryMiB: &val,
				Container: targetContainer,
			}
			if numDevices > 1 {
				req.Devices = numDevices
			}
			req.Label = formatKAIMemoryLabel(&val, nil, numDevices)
			out = append(out, req)
		}
	}

	return out
}

func parseHAMiFractionalRequests(pod *corev1.Pod) []FractionalGPURequest {
	if pod == nil {
		return nil
	}
	var out []FractionalGPURequest
	multiContainer := len(pod.Spec.Containers) > 1
	for _, c := range pod.Spec.Containers {
		memMiB := effectiveContainerResourceInt64(c, ResourceHAMiGPUMem)
		memPct := effectiveContainerResourceInt64(c, ResourceHAMiGPUMemPercent)
		coresPct := effectiveContainerResourceInt64(c, ResourceHAMiGPUCores)
		if memMiB <= 0 && memPct <= 0 && coresPct <= 0 {
			continue
		}
		var parts []string
		req := FractionalGPURequest{
			Provider: FractionalProviderHAMi,
		}
		if multiContainer {
			req.Container = c.Name
		}
		if memMiB > 0 {
			v := memMiB
			req.MemoryMiB = &v
			parts = append(parts, formatMiBShort(memMiB))
		}
		if memPct > 0 {
			v := memPct
			req.MemoryPercent = &v
			parts = append(parts, fmt.Sprintf("%d%% VRAM", memPct))
		}
		if coresPct > 0 {
			v := coresPct
			req.CoresPercent = &v
			parts = append(parts, fmt.Sprintf("%d%% core", coresPct))
		}
		req.Label = strings.Join(parts, " · ")
		out = append(out, req)
	}
	return out
}

func effectiveContainerResourceInt64(c corev1.Container, name corev1.ResourceName) int64 {
	if q, ok := c.Resources.Requests[name]; ok && q.Value() > 0 {
		return q.Value()
	}
	if q, ok := c.Resources.Limits[name]; ok && q.Value() > 0 {
		return q.Value()
	}
	return 0
}

func parseQuantityToMiB(raw string) (int64, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	q, err := resource.ParseQuantity(trimmed)
	if err != nil {
		return 0, false
	}
	bytes := q.Value()
	if bytes <= 0 {
		return 0, false
	}
	mib := bytes / (1024 * 1024)
	if mib <= 0 {
		mib = 1
	}
	return mib, true
}

func formatKAIFractionLabel(f float64, devices int) string {
	frac := strconv.FormatFloat(f, 'f', -1, 64)
	if devices > 1 {
		return fmt.Sprintf("%d×%s GPU", devices, frac)
	}
	return fmt.Sprintf("%s GPU", frac)
}

func formatKAIMemoryLabel(reqMiB, limMiB *int64, devices int) string {
	prefix := ""
	if devices > 1 {
		prefix = fmt.Sprintf("%d×", devices)
	}
	switch {
	case reqMiB != nil && limMiB != nil && *limMiB != *reqMiB:
		return fmt.Sprintf("%s%s (limit %s)", prefix, formatMiBShort(*reqMiB), formatMiBShort(*limMiB))
	case reqMiB != nil:
		return fmt.Sprintf("%s%s", prefix, formatMiBShort(*reqMiB))
	case limMiB != nil:
		return fmt.Sprintf("%slimit %s", prefix, formatMiBShort(*limMiB))
	default:
		return ""
	}
}

func formatMiBShort(mib int64) string {
	if mib >= 1024 && mib%1024 == 0 {
		return fmt.Sprintf("%d GiB", mib/1024)
	}
	return fmt.Sprintf("%d MiB", mib)
}
