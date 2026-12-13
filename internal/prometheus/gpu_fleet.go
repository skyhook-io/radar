package prometheus

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
	"github.com/skyhook-io/radar/pkg/accelerators"
	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
)

// GPUMeasurementUnit names what one telemetry device row measures, so
// physical GPUs, MIG slices and MIG compute instances are never averaged or
// summed together.
type GPUMeasurementUnit string

const (
	GPUMeasurementUnitPhysicalGPU        GPUMeasurementUnit = "physical_gpu"
	GPUMeasurementUnitMIGSlice           GPUMeasurementUnit = "mig_slice"
	GPUMeasurementUnitMIGComputeInstance GPUMeasurementUnit = "mig_compute_instance"
)

func gpuDeviceMeasurementUnit(d GPUDeviceTelemetry) GPUMeasurementUnit {
	if strings.TrimSpace(d.MIGComputeInstanceID) != "" {
		return GPUMeasurementUnitMIGComputeInstance
	}
	if strings.TrimSpace(d.MIGProfile) != "" || strings.TrimSpace(d.MIGInstanceID) != "" {
		return GPUMeasurementUnitMIGSlice
	}
	return GPUMeasurementUnitPhysicalGPU
}

// GPUReadingSummary rolls up the latest fresh readings of devices of one
// unit. A device without a fresh reading counts in Devices only, so a mean is
// never taken over missing data and is absent when no device reported.
type GPUReadingSummary struct {
	// Devices counts the devices the read returned.
	Devices int `json:"devices"`
	// ComputeDevices counts the devices behind ComputeMeanPercent.
	ComputeDevices     int      `json:"computeDevices"`
	ComputeMeanPercent *float64 `json:"computeMeanPercent,omitempty"`
	// ComputeOtherFamilyDevices counts fresh devices whose compute comes from
	// a less preferred DCGM metric family than the best one present. They are
	// left out of ComputeMeanPercent, so a mean never blends two metrics.
	ComputeOtherFamilyDevices int `json:"computeOtherFamilyDevices,omitempty"`
	// MemoryDevices counts the devices with both framebuffer used and total,
	// the ones behind FBUsedBytes and FBTotalBytes.
	MemoryDevices int    `json:"memoryDevices"`
	FBUsedBytes   *int64 `json:"fbUsedBytes,omitempty"`
	FBTotalBytes  *int64 `json:"fbTotalBytes,omitempty"`
}

func summarizeGPUReadings(devices []GPUDeviceTelemetry) GPUReadingSummary {
	var s GPUReadingSummary
	var computeSum float64
	var used, total int64
	best := len(dcgmMetrics)
	for _, d := range devices {
		if d.Fresh && d.ComputePercent != nil {
			best = min(best, computeFamilyRank(d.ComputeMetricFamily))
		}
	}
	for _, d := range devices {
		s.Devices++
		if !d.Fresh {
			continue
		}
		if d.ComputePercent != nil {
			if computeFamilyRank(d.ComputeMetricFamily) == best {
				s.ComputeDevices++
				computeSum += *d.ComputePercent
			} else {
				s.ComputeOtherFamilyDevices++
			}
		}
		if d.FBUsedBytes != nil && d.FBTotalBytes != nil {
			s.MemoryDevices++
			used += *d.FBUsedBytes
			total += *d.FBTotalBytes
		}
	}
	if s.ComputeDevices > 0 {
		mean := computeSum / float64(s.ComputeDevices)
		s.ComputeMeanPercent = &mean
	}
	if s.MemoryDevices > 0 {
		s.FBUsedBytes, s.FBTotalBytes = &used, &total
	}
	return s
}

// computeFamilyRank orders compute families as dcgmMetrics prefers them; an
// unrecorded family ranks last.
func computeFamilyRank(f GPUMetricFamily) int {
	for i, spec := range dcgmMetrics {
		if spec.kind == dcgmKindCompute && spec.family == f {
			return i
		}
	}
	return len(dcgmMetrics)
}

// GPUFleetNodeTelemetry is one Node's readings of one unit, for callers who
// can list Nodes. It names no Pod.
type GPUFleetNodeTelemetry struct {
	Node string             `json:"node"`
	Unit GPUMeasurementUnit `json:"unit"`
	// MIGProfile keeps each MIG profile apart, as the Devices tab lists them.
	MIGProfile string `json:"migProfile,omitempty"`
	// Sharing is the devices' common sharing mode, or unknown when they differ.
	Sharing accelerators.SharingMode `json:"sharing"`
	// ExpectedDevices is the Node's provable physical GPU count, set only for
	// physical GPUs on a Node without MIG, so a UI can say "3 of 4 reporting".
	ExpectedDevices *int `json:"expectedDevices,omitempty"`
	GPUReadingSummary
}

// GPUFleetNodes projects a fleet read onto the given Nodes, one entry per
// Node and unit that has readings. Readings of Nodes not in the list are
// dropped, so the caller's Node list bounds the answer.
func GPUFleetNodes(resp GPUTelemetryResponse, nodes []*corev1.Node) []GPUFleetNodeTelemetry {
	out := []GPUFleetNodeTelemetry{}
	if resp.Status != GPUTelemetryAvailable {
		return out
	}
	byName := make(map[string]*corev1.Node, len(nodes))
	for _, n := range nodes {
		if n != nil {
			byName[n.Name] = n
		}
	}
	type key struct {
		node, profile string
		unit          GPUMeasurementUnit
	}
	// A partitioned card's parent row can keep a metric its slices lack; it
	// is not an unpartitioned GPU.
	partitioned := map[string]bool{}
	for _, d := range resp.Devices {
		if id := physicalGPUIdentity(d); id != "" && gpuDeviceMeasurementUnit(d) != GPUMeasurementUnitPhysicalGPU {
			partitioned[d.Node+"\x00"+id] = true
		}
	}
	groups := map[key][]GPUDeviceTelemetry{}
	for _, d := range resp.Devices {
		if byName[d.Node] == nil {
			continue
		}
		if gpuDeviceMeasurementUnit(d) == GPUMeasurementUnitPhysicalGPU && partitioned[d.Node+"\x00"+physicalGPUIdentity(d)] {
			continue
		}
		k := key{node: d.Node, unit: gpuDeviceMeasurementUnit(d)}
		if k.unit != GPUMeasurementUnitPhysicalGPU {
			k.profile = d.MIGProfile
		}
		groups[k] = append(groups[k], d)
	}
	for k, devices := range groups {
		entry := GPUFleetNodeTelemetry{
			Node:              k.node,
			Unit:              k.unit,
			MIGProfile:        k.profile,
			Sharing:           devices[0].Sharing,
			GPUReadingSummary: summarizeGPUReadings(devices),
		}
		for _, d := range devices[1:] {
			if d.Sharing != entry.Sharing {
				entry.Sharing = accelerators.SharingUnknown
			}
		}
		if k.unit == GPUMeasurementUnitPhysicalGPU {
			entry.ExpectedDevices = expectedPhysicalGPUs(byName[k.node])
		}
		out = append(out, entry)
	}
	slices.SortFunc(out, func(a, b GPUFleetNodeTelemetry) int {
		return cmp.Or(cmp.Compare(a.Node, b.Node), cmp.Compare(a.Unit, b.Unit), cmp.Compare(a.MIGProfile, b.MIGProfile))
	})
	return out
}

// physicalGPUIdentity names the card a row belongs to, falling back to the
// GPU index or device name when DCGM omits the UUID; empty when none is set.
func physicalGPUIdentity(d GPUDeviceTelemetry) string {
	switch {
	case d.UUID != "":
		return d.UUID
	case d.GPU != "":
		return "gpu:" + d.GPU
	case d.Device != "":
		return "device:" + d.Device
	}
	return ""
}

// expectedPhysicalGPUs is nil on a Node with MIG partitions: their cards
// count as physical GPUs but report as slices.
func expectedPhysicalGPUs(node *corev1.Node) *int {
	count, exact, provable := accelerators.NodePhysicalGPUCount(node)
	if !exact || !provable || count <= 0 {
		return nil
	}
	for _, rl := range []corev1.ResourceList{node.Status.Capacity, node.Status.Allocatable} {
		for name, qty := range rl {
			if _, mig := accelerators.ParseMIGProfile(string(name)); mig && qty.Value() > 0 {
				return nil
			}
		}
	}
	n := int(count)
	return &n
}

// GPUFleetPodView indexes a fleet read by Pod: devices whose reading is
// attributed to that one Pod, and shared devices the Pod runs on, whose
// readings include other Pods' activity.
type GPUFleetPodView struct {
	attributed map[string][]GPUDeviceTelemetry
	shared     map[string][]sharedGPUDevice
}

type sharedGPUDevice struct {
	uid    string
	device GPUDeviceTelemetry
}

// NewGPUFleetPodView indexes resp; an unavailable read indexes nothing.
func NewGPUFleetPodView(resp GPUTelemetryResponse) GPUFleetPodView {
	v := GPUFleetPodView{attributed: map[string][]GPUDeviceTelemetry{}, shared: map[string][]sharedGPUDevice{}}
	if resp.Status != GPUTelemetryAvailable {
		return v
	}
	for _, d := range resp.Devices {
		if d.ReadingScope == GPUReadingScopePod && d.Pod != nil &&
			(d.Provenance == GPUProvenanceUIDVerified || d.Provenance == GPUProvenancePodLabelOnly) {
			k := d.Pod.Namespace + "/" + d.Pod.Name
			v.attributed[k] = append(v.attributed[k], d)
			continue
		}
		if d.ReadingScope != GPUReadingScopeDevice || d.PodAccessWithheld || !gpuSharingIsShared(d.Sharing) {
			continue
		}
		for _, p := range d.CoResidentPods {
			k := p.Namespace + "/" + p.Name
			v.shared[k] = append(v.shared[k], sharedGPUDevice{uid: p.UID, device: d})
		}
	}
	return v
}

func gpuSharingIsShared(mode accelerators.SharingMode) bool {
	switch mode {
	case accelerators.SharingTimeSliced, accelerators.SharingMPS, accelerators.SharingHAMi, accelerators.SharingUnknown:
		return true
	}
	return false
}

// For returns the Pod's attributed and shared devices. A reading recorded
// for a different UID belongs to an earlier Pod of the same name and is
// dropped; so is one without a UID evaluated before this Pod was created,
// which a memoized read can hold. Instant timestamps are evaluation times, so
// a predecessor's last scrape can still match by name until its series goes
// stale; such readings carry pod_label_only.
func (v GPUFleetPodView) For(namespace, name string, uid types.UID, created time.Time) (attributed, shared []GPUDeviceTelemetry) {
	k := namespace + "/" + name
	ours := func(recorded string, d GPUDeviceTelemetry) bool {
		if recorded != "" {
			return recorded == string(uid)
		}
		return d.LastSampleTimestamp >= created.Unix()
	}
	for _, d := range v.attributed[k] {
		if ours(d.Pod.UID, d) {
			attributed = append(attributed, d)
		}
	}
	for _, s := range v.shared[k] {
		if ours(s.uid, s.device) {
			shared = append(shared, s.device)
		}
	}
	return attributed, shared
}

// GPUWorkloadReading summarizes readings attributed to a workload's Pods, in
// one unit: physical GPUs when any reported, otherwise MIG slices, otherwise
// MIG compute instances.
type GPUWorkloadReading struct {
	Unit GPUMeasurementUnit `json:"unit"`
	// Provenance is pod_label_only when any reading was matched by Pod name
	// without its UID, uid_verified otherwise.
	Provenance GPUAttributionProvenance `json:"provenance"`
	// OtherUnitDevices counts devices of other units left out of the summary,
	// so a UI can say the reading does not cover them.
	OtherUnitDevices int `json:"otherUnitDevices,omitempty"`
	GPUReadingSummary
}

// SummarizeGPUWorkloadReadings returns nil when there are no devices. The
// same device listed twice counts once.
func SummarizeGPUWorkloadReadings(devices []GPUDeviceTelemetry) *GPUWorkloadReading {
	devices = uniqueGPUDevices(devices)
	for _, unit := range []GPUMeasurementUnit{GPUMeasurementUnitPhysicalGPU, GPUMeasurementUnitMIGSlice, GPUMeasurementUnitMIGComputeInstance} {
		var picked []GPUDeviceTelemetry
		provenance := GPUProvenanceUIDVerified
		for _, d := range devices {
			if gpuDeviceMeasurementUnit(d) != unit {
				continue
			}
			picked = append(picked, d)
			if d.Provenance != GPUProvenanceUIDVerified {
				provenance = GPUProvenancePodLabelOnly
			}
		}
		if len(picked) > 0 {
			return &GPUWorkloadReading{Unit: unit, Provenance: provenance, OtherUnitDevices: len(devices) - len(picked), GPUReadingSummary: summarizeGPUReadings(picked)}
		}
	}
	return nil
}

// SummarizeGPUDevices summarizes distinct devices regardless of attribution,
// physical GPUs first as SummarizeGPUWorkloadReadings does; nil when empty.
func SummarizeGPUDevices(devices []GPUDeviceTelemetry) *GPUReadingSummary {
	r := SummarizeGPUWorkloadReadings(devices)
	if r == nil {
		return nil
	}
	return &r.GPUReadingSummary
}

func uniqueGPUDevices(devices []GPUDeviceTelemetry) []GPUDeviceTelemetry {
	seen := make(map[string]bool, len(devices))
	out := devices[:0:0]
	for _, d := range devices {
		k := strings.Join([]string{d.Node, d.UUID, d.GPU, d.Device, d.MIGInstanceID, d.MIGComputeInstanceID}, "\x00")
		if !seen[k] {
			seen[k] = true
			out = append(out, d)
		}
	}
	return out
}

// gpuFleetTTL is how long one fleet read answers every request on the same
// connection, so a page full of tabs and users costs one read per interval.
const gpuFleetTTL = 30 * time.Second

type gpuFleetKey struct {
	client     *Client
	generation uint64
	epoch      uint64
	cache      *k8s.ResourceCache
}

func (k gpuFleetKey) String() string {
	return fmt.Sprintf("%p/%d/%d/%p", k.client, k.generation, k.epoch, k.cache)
}

type gpuFleetMemo struct {
	mu     sync.Mutex
	key    gpuFleetKey
	at     time.Time
	resp   GPUTelemetryResponse
	flight singleflight.Group
}

var gpuFleet gpuFleetMemo

// get answers from the memo while it is fresh for key, otherwise joins or
// starts one collection. The collection is detached from the caller's
// cancellation, so one request giving up does not fail the others waiting.
func (m *gpuFleetMemo) get(ctx context.Context, key gpuFleetKey, collect func(context.Context) (GPUTelemetryResponse, error)) (GPUTelemetryResponse, error) {
	if resp, ok := m.fresh(key); ok {
		return resp, nil
	}
	ch := m.flight.DoChan(key.String(), func() (any, error) {
		if resp, ok := m.fresh(key); ok {
			return resp, nil
		}
		resp, err := collect(context.WithoutCancel(ctx))
		if err == nil {
			m.mu.Lock()
			m.key, m.at, m.resp = key, time.Now(), resp
			m.mu.Unlock()
		}
		return resp, err
	})
	select {
	case <-ctx.Done():
		return GPUTelemetryResponse{}, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return GPUTelemetryResponse{}, res.Err
		}
		return res.Val.(GPUTelemetryResponse), nil
	}
}

func (m *gpuFleetMemo) fresh(key gpuFleetKey) (GPUTelemetryResponse, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.key == key && time.Since(m.at) < gpuFleetTTL {
		return m.resp, true
	}
	return GPUTelemetryResponse{}, false
}

// GPUFleetTelemetry is the instant cluster-wide GPU read under Radar's own
// identity, memoized per connection for gpuFleetTTL. It performs no per-user
// check and names Pods in every namespace the cache covers: callers project
// it per user (GPUFleetNodes, GPUFleetPodView) and never return it whole.
// Errors are reserved for a closed or changed connection and cancellation.
func (client *Client) GPUFleetTelemetry(ctx context.Context) (GPUTelemetryResponse, error) {
	key := gpuFleetKey{client: client, generation: client.DiscoveryGeneration(), epoch: client.BackendEpoch(), cache: client.cache}
	return gpuFleet.get(ctx, key, func(ctx context.Context) (GPUTelemetryResponse, error) {
		target := GPUTarget{Scope: GPUTargetScopeCluster}
		queryCtx, cancel := context.WithTimeout(ctx, gpuQueryTimeout)
		defer cancel()
		opts := gpuTelemetryOptions{now: time.Now(), canReadNode: true, canReadPod: podReadableInCache(client.cache, nil)}
		resp, err := collectGPUTelemetry(queryCtx, productionGPUDeps(queryCtx, client), target, opts)
		if client.Closed() || portforward.IsMemberClosed(ctx, err) {
			return GPUTelemetryResponse{}, errors.New(ConnectionClosedMessage)
		}
		if errors.Is(err, errDiscoverySuperseded) || key.generation != client.DiscoveryGeneration() || key.epoch != client.BackendEpoch() {
			return GPUTelemetryResponse{}, ErrGPUConnectionChanged
		}
		if err != nil {
			resp = GPUTelemetryResponse{Status: GPUTelemetryQueryFailed, Reason: sanitizeGPUQueryError("fleet", err), Target: target, Schema: GPUSchemaNone, EvaluatedAt: time.Now().Unix(), Devices: []GPUDeviceTelemetry{}}
		}
		return resp, nil
	})
}
