package k8score

import (
	"encoding/binary"
	"maps"
	"reflect"
	"slices"
	"sync"

	corev1 "k8s.io/api/core/v1"
)

const (
	// sharedContentGeneration and sharedContentGenerationBytes bound one
	// generation of a contentSharer by entries and by key bytes.
	sharedContentGeneration      = 8192
	sharedContentGenerationBytes = 1 << 20
	// maxSharedKeyBytes keeps unusually large values out of the table. Real
	// Pods' largest keys (tolerations, projected volumes) are under 512 bytes.
	maxSharedKeyBytes = 1024
)

// contentSharer makes cached Pods point at one canonical copy of values that
// repeat across them: resource lists, tolerations, node selectors and
// projected volume sources. Replicas of a workload carry identical copies of
// these, and each small Go map costs hundreds of bytes however few entries it
// holds.
//
// A value is replaced only by an identical one: the table is keyed by its
// serialized content and every hit is checked for equality, so every read
// returns what it did before. A resource list holding a decimal-backed
// quantity never matches another list, because that quantity's decimal is a
// pointer that Quantity.Add on a copied value writes through.
//
// Cached objects must never be mutated (the informer contract); with sharing,
// an in-place edit of one of these values would change every Pod holding it.
//
// Canonical values live in two generations. A lookup checks the current one,
// then the previous one, promoting an equal hit. When the current generation
// fills (by entries or key bytes), it becomes the previous one, so a value no
// Pod uses any more is dropped after at most two rotations.
type contentSharer struct {
	mu              sync.RWMutex
	current         map[string]any
	currentBytes    int
	previous        map[string]any
	generation      int
	generationBytes int
}

func newContentSharer() *contentSharer {
	return &contentSharer{
		current:         make(map[string]any),
		generation:      sharedContentGeneration,
		generationBytes: sharedContentGenerationBytes,
	}
}

// canonical returns the shared value equal to v, making v the shared value if
// there is none. Lookups convert key without copying it; only an insert does.
func canonical[T any](s *contentSharer, key []byte, v T, equal func(a, b T) bool) T {
	if len(key) > maxSharedKeyBytes {
		return v
	}
	s.mu.RLock()
	c, ok := s.current[string(key)]
	s.mu.RUnlock()
	if ok {
		return equalOr(c.(T), v, equal)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.current[string(key)]; ok {
		return equalOr(c.(T), v, equal)
	}
	if c, ok := s.previous[string(key)]; ok && equal(c.(T), v) {
		v = c.(T)
	}
	s.current[string(key)] = v
	s.currentBytes += len(key)
	if len(s.current) >= s.generation || s.currentBytes >= s.generationBytes {
		s.previous = s.current
		s.current = make(map[string]any)
		s.currentBytes = 0
	}
	return v
}

// equalOr returns shared when it equals v, and v otherwise.
func equalOr[T any](shared, v T, equal func(a, b T) bool) T {
	if equal(shared, v) {
		return shared
	}
	return v
}

// share replaces repeated values in a cached Pod with their canonical copies.
func (s *contentSharer) share(obj any) {
	pod, ok := obj.(*corev1.Pod)
	if !ok {
		return
	}
	s.podSpec(&pod.Spec)
	st := &pod.Status
	st.AllocatedResources = s.resourceList(st.AllocatedResources)
	if st.Resources != nil {
		s.resources(st.Resources)
	}
	for _, statuses := range [][]corev1.ContainerStatus{st.ContainerStatuses, st.InitContainerStatuses, st.EphemeralContainerStatuses} {
		for i := range statuses {
			cs := &statuses[i]
			cs.AllocatedResources = s.resourceList(cs.AllocatedResources)
			if cs.Resources != nil {
				s.resources(cs.Resources)
			}
		}
	}
}

func (s *contentSharer) podSpec(spec *corev1.PodSpec) {
	for i := range spec.Containers {
		s.resources(&spec.Containers[i].Resources)
	}
	for i := range spec.InitContainers {
		s.resources(&spec.InitContainers[i].Resources)
	}
	for i := range spec.EphemeralContainers {
		s.resources(&spec.EphemeralContainers[i].Resources)
	}
	if spec.Resources != nil {
		s.resources(spec.Resources)
	}
	spec.Overhead = s.resourceList(spec.Overhead)
	spec.NodeSelector = s.stringMap('n', spec.NodeSelector)
	spec.Tolerations = s.tolerations(spec.Tolerations)
	for i := range spec.Volumes {
		spec.Volumes[i].Projected = s.projected(spec.Volumes[i].Projected)
	}
}

func (s *contentSharer) resources(r *corev1.ResourceRequirements) {
	r.Requests = s.resourceList(r.Requests)
	r.Limits = s.resourceList(r.Limits)
}

func (s *contentSharer) resourceList(rl corev1.ResourceList) corev1.ResourceList {
	if len(rl) == 0 {
		return rl
	}
	var nameBuf [8]corev1.ResourceName
	names := nameBuf[:0]
	for name := range rl {
		names = append(names, name)
	}
	slices.Sort(names)
	var keyBuf [128]byte
	key := append(keyBuf[:0], 'r')
	for _, name := range names {
		q := rl[name]
		// String is what MarshalJSON writes; the format decides how
		// arithmetic on the quantity is printed.
		key = append(key, name...)
		key = append(key, 0)
		key = append(key, q.String()...)
		key = append(key, 0)
		key = append(key, q.Format...)
		key = append(key, 0)
	}
	return canonical(s, key, rl, maps.Equal)
}

func (s *contentSharer) stringMap(tag byte, m map[string]string) map[string]string {
	if len(m) == 0 {
		return m
	}
	var keysBuf [8]string
	keys := keysBuf[:0]
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var keyBuf [256]byte
	key := append(keyBuf[:0], tag)
	for _, k := range keys {
		key = append(key, k...)
		key = append(key, 0)
		key = append(key, m[k]...)
		key = append(key, 0)
	}
	return canonical(s, key, m, maps.Equal)
}

func (s *contentSharer) tolerations(ts []corev1.Toleration) []corev1.Toleration {
	if len(ts) == 0 {
		return ts
	}
	size := 1
	for i := range ts {
		size += ts[i].Size() + binary.MaxVarintLen64
	}
	if size > maxSharedKeyBytes {
		return ts
	}
	var keyBuf [maxSharedKeyBytes]byte
	key := append(keyBuf[:0], 't')
	for i := range ts {
		data, err := ts[i].Marshal()
		if err != nil {
			return ts
		}
		key = binary.AppendUvarint(key, uint64(len(data)))
		key = append(key, data...)
	}
	// Clipped, so an append by a reader copies instead of writing into the
	// shared array.
	return canonical(s, key, slices.Clip(ts), deepEqual)
}

// projected shares a projected volume source, typically the service account
// token volume every Pod gets. Its key is the protobuf encoding, which encodes
// a nil and an empty slice alike; the equality check tells them apart.
func (s *contentSharer) projected(p *corev1.ProjectedVolumeSource) *corev1.ProjectedVolumeSource {
	if p == nil || hasResourceFieldRef(p) || p.Size()+1 > maxSharedKeyBytes {
		return p
	}
	data, err := p.Marshal()
	if err != nil {
		return p
	}
	return canonical(s, append([]byte{'p'}, data...), p, deepEqual)
}

func deepEqual[T any](a, b T) bool { return reflect.DeepEqual(a, b) }

// hasResourceFieldRef reports a downward API divisor: a Quantity whose
// conversion methods write to it, which a shared copy must not hold.
func hasResourceFieldRef(p *corev1.ProjectedVolumeSource) bool {
	for _, src := range p.Sources {
		if src.DownwardAPI == nil {
			continue
		}
		for _, item := range src.DownwardAPI.Items {
			if item.ResourceFieldRef != nil {
				return true
			}
		}
	}
	return false
}
