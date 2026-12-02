package k8s

import (
	"bytes"
	"container/list"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/skyhook-io/radar/pkg/k8score"
)

const maxTrackedWorkloadImageSetters = defaultMaxTrackedRoots

// ImageFieldOwner is the internal managedFields ownership record for a
// container's image, retaining the write timestamp so historical attribution
// can verify timing without exposing time on the wire.
type ImageFieldOwner struct {
	Manager string
	Time    *time.Time
}

// ImageFieldManager names the sole field manager that owns container's image in
// obj's pod template, from its managedFields. When more than one manager shares
// ownership of the image field, ownership is ambiguous and nil is returned.
func ImageFieldManager(obj metav1.Object, container string) *ImageFieldOwner {
	if obj == nil || container == "" {
		return nil
	}
	owners := imageFieldOwnersForNames(obj.GetManagedFields(), []string{container})
	owner, ok := owners[container]
	if !ok {
		return nil
	}
	return &owner
}

// WorkloadImageFieldManagers names, per template container, the field manager
// that owns its image in obj's managedFields.
func WorkloadImageFieldManagers(obj metav1.Object, template corev1.PodTemplateSpec) map[string]string {
	if obj == nil || len(template.Spec.Containers) == 0 {
		return nil
	}
	names := make([]string, 0, len(template.Spec.Containers))
	for _, c := range template.Spec.Containers {
		if c.Name != "" {
			names = append(names, c.Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	owners := imageFieldOwnersForNames(obj.GetManagedFields(), names)
	if len(owners) == 0 {
		return nil
	}
	out := make(map[string]string, len(owners))
	for name, owner := range owners {
		out[name] = owner.Manager
	}
	return out
}

func imageFieldOwnersForNames(managedFields []metav1.ManagedFieldsEntry, containers []string) map[string]ImageFieldOwner {
	if len(managedFields) == 0 || len(containers) == 0 {
		return nil
	}
	want := make(map[string]struct{}, len(containers))
	for _, name := range containers {
		want[name] = struct{}{}
	}
	var out map[string]ImageFieldOwner
	var ambiguous map[string]bool
	record := func(container string, mf metav1.ManagedFieldsEntry, at *time.Time) {
		if ambiguous[container] {
			return
		}
		if out == nil {
			out = make(map[string]ImageFieldOwner, len(containers))
		}
		if cur, ok := out[container]; ok {
			if cur.Manager != mf.Manager {
				if ambiguous == nil {
					ambiguous = make(map[string]bool)
				}
				ambiguous[container] = true
				delete(out, container)
				return
			}
			if !laterOwner(at, mf.Manager, &cur) {
				return
			}
		}
		out[container] = ImageFieldOwner{
			Manager: mf.Manager,
			Time:    at,
		}
	}

	for _, mf := range managedFields {
		if mf.Subresource != "" || mf.Manager == "" || mf.FieldsV1 == nil || len(mf.FieldsV1.Raw) == 0 {
			continue
		}
		if !bytes.Contains(mf.FieldsV1.Raw, []byte(`"f:spec"`)) {
			continue
		}
		var fields map[string]any
		if json.Unmarshal(mf.FieldsV1.Raw, &fields) != nil {
			continue
		}
		allOwned, matched := ownedContainerImages(fields, want)
		if !allOwned && len(matched) == 0 {
			continue
		}
		var at *time.Time
		if mf.Time != nil {
			t := mf.Time.UTC()
			at = &t
		}
		if allOwned {
			for _, name := range containers {
				record(name, mf, at)
			}
			continue
		}
		for _, name := range matched {
			record(name, mf, at)
		}
	}
	return out
}

// ownedContainerImages walks a decoded FieldsV1 tree for
// spec.template.spec.containers[name=X].image. An empty ancestor node owns
// every field beneath it (so allOwned is true), whereas a node containing "."
// marks only ownership of the node's own existence, not its children.
func ownedContainerImages(root map[string]any, want map[string]struct{}) (allOwned bool, matched []string) {
	node := root
	for _, key := range []string{"f:spec", "f:template", "f:spec", "f:containers"} {
		next, ok := node[key].(map[string]any)
		if !ok {
			return false, nil
		}
		if isFieldsLeaf(next) {
			return true, nil
		}
		node = next
	}
	for k, v := range node {
		if !strings.HasPrefix(k, "k:") {
			continue
		}
		entry, ok := v.(map[string]any)
		if !ok {
			continue
		}
		var keyFields map[string]any
		if json.Unmarshal([]byte(k[len("k:"):]), &keyFields) != nil {
			continue
		}
		rawName, ok := keyFields["name"]
		if !ok {
			continue
		}
		name := fmt.Sprint(rawName)
		if _, ok := want[name]; !ok {
			continue
		}
		if isFieldsLeaf(entry) {
			matched = append(matched, name)
			continue
		}
		if _, ok := entry["f:image"].(map[string]any); ok {
			matched = append(matched, name)
		}
	}
	return false, matched
}

func isFieldsLeaf(node map[string]any) bool {
	return len(node) == 0
}

func laterOwner(at *time.Time, manager string, than *ImageFieldOwner) bool {
	switch {
	case at != nil && than.Time != nil && !at.Equal(*than.Time):
		return at.After(*than.Time)
	case (at == nil) != (than.Time == nil):
		return at != nil
	default:
		return manager < than.Manager
	}
}

type workloadImageSetterVersion struct {
	resourceVersion string
	managers        map[string]string
}

type workloadImageSetterRecord struct {
	uid     types.UID
	cur     workloadImageSetterVersion
	prev    workloadImageSetterVersion
	hasPrev bool
}

type workloadImageSetterIndex struct {
	mu      sync.RWMutex
	entries map[types.UID]*list.Element
	order   *list.List
	limit   int
}

func newWorkloadImageSetterIndex() *workloadImageSetterIndex {
	return &workloadImageSetterIndex{
		entries: make(map[types.UID]*list.Element),
		order:   list.New(),
		limit:   maxTrackedWorkloadImageSetters,
	}
}

func extractWorkloadTemplate(obj any) (metav1.Object, corev1.PodTemplateSpec, bool) {
	switch w := obj.(type) {
	case *appsv1.Deployment:
		if w == nil {
			return nil, corev1.PodTemplateSpec{}, false
		}
		return w, w.Spec.Template, true
	case *appsv1.StatefulSet:
		if w == nil {
			return nil, corev1.PodTemplateSpec{}, false
		}
		return w, w.Spec.Template, true
	case *appsv1.DaemonSet:
		if w == nil {
			return nil, corev1.PodTemplateSpec{}, false
		}
		return w, w.Spec.Template, true
	default:
		return nil, corev1.PodTemplateSpec{}, false
	}
}

func (idx *workloadImageSetterIndex) capture(obj any) {
	if idx == nil {
		return
	}
	m, template, ok := extractWorkloadTemplate(obj)
	if !ok {
		return
	}
	uid := m.GetUID()
	if uid == "" {
		return
	}
	rv := m.GetResourceVersion()
	hasManagedFields := len(m.GetManagedFields()) > 0

	if !hasManagedFields {
		// Watch-list informers run the transform twice on startup objects; the
		// second pass sees the managedFields stripped by the first. Keep the
		// first capture for the same object version.
		idx.mu.RLock()
		if el, ok := idx.entries[uid]; ok {
			rec := el.Value.(*workloadImageSetterRecord)
			if rec.cur.resourceVersion == rv || (rec.hasPrev && rec.prev.resourceVersion == rv) {
				idx.mu.RUnlock()
				return
			}
		}
		idx.mu.RUnlock()
	}

	var managers map[string]string
	if hasManagedFields {
		managers = WorkloadImageFieldManagers(m, template)
	}

	idx.mu.Lock()
	defer idx.mu.Unlock()
	if el, ok := idx.entries[uid]; ok {
		rec := el.Value.(*workloadImageSetterRecord)
		if rec.cur.resourceVersion == rv {
			if !hasManagedFields {
				return
			}
			rec.cur.managers = managers
		} else {
			rec.prev = rec.cur
			rec.hasPrev = true
			rec.cur = workloadImageSetterVersion{resourceVersion: rv, managers: managers}
		}
		idx.order.MoveToBack(el)
		return
	}

	if idx.limit > 0 && idx.order.Len() >= idx.limit {
		if oldest := idx.order.Front(); oldest != nil {
			idx.order.Remove(oldest)
			delete(idx.entries, oldest.Value.(*workloadImageSetterRecord).uid)
		}
	}
	rec := &workloadImageSetterRecord{
		uid: uid,
		cur: workloadImageSetterVersion{resourceVersion: rv, managers: managers},
	}
	idx.entries[uid] = idx.order.PushBack(rec)
}

func (idx *workloadImageSetterIndex) observeChange(_ kubernetes.Interface, change ResourceChange, obj, _ any) {
	if idx == nil || change.Operation != k8score.OpDelete {
		return
	}
	switch change.Kind {
	case "Deployment", "StatefulSet", "DaemonSet":
	default:
		return
	}
	uid := types.UID(change.UID)
	if uid == "" && obj != nil {
		if m, err := meta.Accessor(obj); err == nil && m != nil {
			uid = m.GetUID()
		}
	}
	if uid == "" {
		return
	}
	idx.delete(uid)
}

func (idx *workloadImageSetterIndex) delete(uid types.UID) {
	if idx == nil || uid == "" {
		return
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if el, ok := idx.entries[uid]; ok {
		idx.order.Remove(el)
		delete(idx.entries, uid)
	}
}

func (idx *workloadImageSetterIndex) load(uid types.UID, resourceVersion string) map[string]RunningCodeSetter {
	if idx == nil || uid == "" {
		return nil
	}
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	el, ok := idx.entries[uid]
	if !ok {
		return nil
	}
	rec := el.Value.(*workloadImageSetterRecord)
	var src map[string]string
	switch {
	case rec.cur.resourceVersion == resourceVersion:
		src = rec.cur.managers
	case rec.hasPrev && rec.prev.resourceVersion == resourceVersion:
		src = rec.prev.managers
	default:
		return nil
	}
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]RunningCodeSetter, len(src))
	for container, manager := range src {
		out[container] = RunningCodeSetter{Manager: manager}
	}
	return out
}

// WorkloadImageSetBy returns the per-container image field managers captured
// from managedFields during the informer transform for the given workload
// version (UID + resourceVersion), or nil if none were captured.
func (c *ResourceCache) WorkloadImageSetBy(uid types.UID, resourceVersion string) map[string]RunningCodeSetter {
	if c == nil || c.workloadImageSetters == nil {
		return nil
	}
	return c.workloadImageSetters.load(uid, resourceVersion)
}
