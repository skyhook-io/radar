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
	// KAI Scheduler reservation pod identity markers (KAI-Scheduler v0.17.0).
	KAIReservationNamespace = "kai-resource-reservation"
	KAIReservationPodPrefix = "gpu-reservation-"

	// KAI Scheduler pod metadata keys (KAI-Scheduler v0.17.0 / docs/gpu-sharing).
	LabelKAIQueue              = "kai.scheduler/queue"
	LabelRunAIGPUGroup         = "runai-gpu-group"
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
	MemoryRaw      *int64                `json:"memoryRaw,omitempty"`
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

// IsKAIReservationPodRef reports whether a Pod identity (namespace, name)
// matches KAI Scheduler's synthetic GPU reservation Pod convention, allowing
// namespace-scoped telemetry callers that cannot read the reservation namespace
// to still recognize KAI sharing from DCGM labels.
func IsKAIReservationPodRef(namespace, name string) bool {
	return namespace == KAIReservationNamespace && strings.HasPrefix(name, KAIReservationPodPrefix)
}

// IsKAIReservationPod reports whether pod is a KAI Scheduler GPU-sharing
// reservation placeholder Pod holding a physical GPU for fractional workloads.
// Matches upstream KAI-Scheduler v0.17.0 binder markers:
// app=kai-resource-reservation, gpu-reservation-<node>-<rand> name prefix, and
// the runai-gpu-group label (plus legacy kai-reservation/runai-reservation markers).
func IsKAIReservationPod(pod *corev1.Pod) bool {
	if pod == nil {
		return false
	}
	if pod.Labels != nil {
		for _, k := range []string{"app", "app.kubernetes.io/name"} {
			switch strings.ToLower(strings.TrimSpace(pod.Labels[k])) {
			case "kai-resource-reservation", "kai-reservation", "runai-reservation":
				return true
			}
		}
	}
	hasGroup := (pod.Labels != nil && (strings.TrimSpace(pod.Labels[LabelRunAIGPUGroup]) != "" || strings.TrimSpace(pod.Labels[AnnotationKAIGPUGroup]) != "")) ||
		(pod.Annotations != nil && (strings.TrimSpace(pod.Annotations[AnnotationKAIGPUGroup]) != "" || strings.TrimSpace(pod.Annotations[AnnotationRunAIGPUGroup]) != ""))
	lower := strings.ToLower(pod.Name)
	if hasGroup && (strings.HasPrefix(lower, "gpu-reservation-") || strings.HasPrefix(lower, "kai-reservation-") || strings.HasPrefix(lower, "runai-reservation-")) {
		return true
	}
	if strings.EqualFold(pod.Namespace, "kai-resource-reservation") && strings.HasPrefix(lower, "gpu-reservation-") {
		return true
	}
	return false
}

// PodHasKAISharing reports whether pod carries affirmative KAI GPU-sharing
// signals (fractional annotations, NvFractions container memory annotations,
// GPU-group label/annotation, or reservation markers). Used by DCGM telemetry
// to prevent classifying a KAI-shared physical card as SharingExclusive.
func PodHasKAISharing(pod *corev1.Pod) bool {
	if pod == nil {
		return false
	}
	if IsKAIReservationPod(pod) {
		return true
	}
	if pod.Labels != nil {
		if strings.TrimSpace(pod.Labels[LabelRunAIGPUGroup]) != "" ||
			strings.TrimSpace(pod.Labels[AnnotationKAIGPUGroup]) != "" {
			return true
		}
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

func podHasKAIMarker(pod *corev1.Pod) bool {
	if pod == nil {
		return false
	}
	if PodKAIQueue(pod) != "" {
		return true
	}
	if strings.Contains(strings.ToLower(pod.Spec.SchedulerName), "kai") {
		return true
	}
	if pod.Labels != nil && (strings.TrimSpace(pod.Labels[LabelRunAIGPUGroup]) != "" || strings.TrimSpace(pod.Labels[AnnotationKAIGPUGroup]) != "") {
		return true
	}
	if pod.Annotations != nil && (strings.TrimSpace(pod.Annotations[AnnotationKAIGPUGroup]) != "" || strings.TrimSpace(pod.Annotations[AnnotationRunAIGPUGroup]) != "") {
		return true
	}
	return false
}

func podHasContainer(pod *corev1.Pod, name string) bool {
	if name == "" {
		return true
	}
	for _, c := range pod.Spec.Containers {
		if c.Name == name {
			return true
		}
	}
	for _, c := range pod.Spec.InitContainers {
		if c.Name == name {
			return true
		}
	}
	return false
}

func parseKAIFractionalRequests(pod *corev1.Pod) []FractionalGPURequest {
	if pod == nil || len(pod.Annotations) == 0 || IsKAIReservationPod(pod) {
		return nil
	}
	// KAI admission forbids requesting both a whole nvidia.com/gpu and a
	// fractional annotation on the same Pod.
	if EffectivePodAcceleratorRequests(pod)["nvidia.com/gpu"] > 0 {
		return nil
	}

	ann := pod.Annotations
	numDevices := 1
	if raw := strings.TrimSpace(ann[AnnotationKAIGPUNumDevices]); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return nil
		}
		numDevices = n
	}

	// 1. NvFractions per-container memory annotations (namespaced under nvidia.com/):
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
		if cname == "" || !podHasContainer(pod, cname) {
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
	// KAI admission (KAI-Scheduler v0.17.0 gpu_request_validator.go) explicitly
	// rejects setting both gpu-fraction and gpu-memory on the same Pod.
	rawFracStr := strings.TrimSpace(ann[AnnotationKAIGPUFraction])
	rawMemStr := strings.TrimSpace(ann[AnnotationKAIGPUMemory])
	if rawFracStr != "" && rawMemStr != "" {
		return nil
	}

	hasNvFractions := false
	hasInvalidNvFractions := false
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
			// Reject invalid NvFractions where request exceeds limit, and prevent
			// falling back to legacy gpu-memory for that invalid Pod.
			if m.reqMiB != nil && m.limMiB != nil && *m.reqMiB > *m.limMiB {
				hasInvalidNvFractions = true
				continue
			}
			hasNvFractions = true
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

	// 2. Unprefixed KAI pod-level annotations (gpu-fraction, gpu-memory):
	//    require a KAI scheduler/queue/group marker so unrelated annotations on
	//    non-KAI clusters cannot trigger false GPU discovery.
	if !podHasKAIMarker(pod) {
		return out
	}

	targetContainer := strings.TrimSpace(ann[AnnotationKAIGPUContainer])
	if targetContainer != "" && !podHasContainer(pod, targetContainer) {
		return out
	}

	// KAI admission enforces 0 < gpu-fraction < 1.
	// On bound Pods, KAI's NvFractions binder derives a per-container memory
	// annotation from gpu-fraction; merge the fraction into that single request
	// instead of displaying two separate requests for one GPU allocation.
	if rawFracStr != "" {
		if f, err := strconv.ParseFloat(rawFracStr, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0 && f < 1 {
			val := f
			merged := false
			if hasNvFractions {
				mergeIdx := -1
				for i := range out {
					if targetContainer != "" && out[i].Container == targetContainer {
						mergeIdx = i
						break
					}
				}
				if mergeIdx == -1 && targetContainer == "" && len(out) == 1 {
					mergeIdx = 0
				}
				if mergeIdx >= 0 {
					out[mergeIdx].Fraction = &val
					out[mergeIdx].Label = fmt.Sprintf("%s (%s)", formatKAIFractionLabel(f, numDevices), formatKAIMemoryLabel(out[mergeIdx].MemoryMiB, out[mergeIdx].MemoryLimitMiB, 1))
					merged = true
				}
			}
			if !merged {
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
	}

	// KAI's NvFractions webhook translates legacy gpu-memory into per-container
	// annotations while retaining gpu-memory on the Pod; skip legacy gpu-memory
	// when NvFractions annotations were present (valid or invalid).
	if !hasNvFractions && !hasInvalidNvFractions && rawMemStr != "" {
		if mib, err := strconv.ParseInt(rawMemStr, 10, 64); err == nil && mib > 0 {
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
	containers := make([]corev1.Container, 0, len(pod.Spec.Containers)+len(pod.Spec.InitContainers))
	containers = append(containers, pod.Spec.Containers...)
	for _, ic := range pod.Spec.InitContainers {
		if ic.RestartPolicy != nil && *ic.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			containers = append(containers, ic)
		}
	}
	var out []FractionalGPURequest
	multiContainer := len(containers) > 1
	for _, c := range containers {
		memRaw := effectiveContainerResourceInt64(c, ResourceHAMiGPUMem)
		memPct := effectiveContainerResourceInt64(c, ResourceHAMiGPUMemPercent)
		coresPct := effectiveContainerResourceInt64(c, ResourceHAMiGPUCores)
		if memRaw <= 0 && memPct <= 0 && coresPct <= 0 {
			continue
		}
		devCount := int(effectiveContainerResourceInt64(c, "nvidia.com/vgpu"))
		if devCount <= 0 {
			devCount = int(effectiveContainerResourceInt64(c, "nvidia.com/gpu"))
		}
		var parts []string
		req := FractionalGPURequest{
			Provider: FractionalProviderHAMi,
		}
		if devCount > 1 {
			req.Devices = devCount
		}
		if multiContainer {
			req.Container = c.Name
		}
		// HAMi's nvidia.com/gpumem unit depends on cluster memoryFactor (default
		// 1 MiB, or 1024 for GiB). Preserve the native value without guessing MiB
		// vs GiB so Radar is never wrong by 1,024×.
		if memRaw > 0 {
			v := memRaw
			req.MemoryRaw = &v
			parts = append(parts, fmt.Sprintf("gpumem=%d", memRaw))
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
		label := strings.Join(parts, " · ")
		if devCount > 1 {
			label = fmt.Sprintf("%d×(%s)", devCount, label)
		}
		req.Label = label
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
	if bytes < 1024*1024 {
		return 0, false
	}
	return bytes / (1024 * 1024), true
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
