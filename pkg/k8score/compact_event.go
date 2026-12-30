package k8score

import (
	"maps"
	"time"
	"unique"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	apiruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	listerscorev1 "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
)

const (
	compactEventTypeEmpty uint8 = iota
	compactEventTypeNormal
	compactEventTypeWarning
	compactEventTypeOther
)

// compactEventExtra holds rare Event fields so the common case stays compact.
type compactEventExtra struct {
	eventType               unique.Handle[string]
	involvedNamespace       unique.Handle[string]
	hasDiffInvolvedNS       bool
	involvedResourceVersion string
	involvedFieldPath       unique.Handle[string]
	related                 *corev1.ObjectReference
	series                  *corev1.EventSeries
	labels                  map[string]string
}

// compactEvent is the internal informer-store representation of corev1.Event.
// It stores the exact same fields preserved by DropManagedFields in ~176 bytes
// instead of corev1.Event's ~656 bytes, holding unique.Handle[string] values
// for low-cardinality fields so interned backing strings stay shared across GC
// cycles. Listers and read-scope helpers materialize *corev1.Event on read.
type compactEvent struct {
	name             string
	uid              string
	resourceVersion  string
	involvedName     string
	involvedUID      string
	message          string
	namespace        unique.Handle[string]
	involvedKind     unique.Handle[string]
	involvedAPIVer   unique.Handle[string]
	reason           unique.Handle[string]
	creationUnixNano int64
	firstUnixNano    int64
	lastUnixNano     int64
	eventUnixNano    int64
	extra            *compactEventExtra
	count            int32
	eventType        uint8
}

func makeStringHandle(s string) unique.Handle[string] {
	if s == "" {
		return unique.Handle[string]{}
	}
	return unique.Make(s)
}

func stringFromHandle(h unique.Handle[string]) string {
	var zero unique.Handle[string]
	if h == zero {
		return ""
	}
	return h.Value()
}

func timeToUnixNano(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func unixNanoToMetaTime(ns int64) metav1.Time {
	if ns == 0 {
		return metav1.Time{}
	}
	return metav1.NewTime(time.Unix(0, ns).Local())
}

func unixNanoToMicroTime(ns int64) metav1.MicroTime {
	if ns == 0 {
		return metav1.MicroTime{}
	}
	return metav1.NewMicroTime(time.Unix(0, ns).Local())
}

func newCompactEvent(e *corev1.Event) *compactEvent {
	ns := makeStringHandle(e.Namespace)
	ce := &compactEvent{
		name:             e.Name,
		uid:              string(e.UID),
		resourceVersion:  e.ResourceVersion,
		involvedName:     e.InvolvedObject.Name,
		involvedUID:      string(e.InvolvedObject.UID),
		message:          e.Message,
		namespace:        ns,
		involvedKind:     makeStringHandle(e.InvolvedObject.Kind),
		involvedAPIVer:   makeStringHandle(e.InvolvedObject.APIVersion),
		reason:           makeStringHandle(e.Reason),
		creationUnixNano: timeToUnixNano(e.CreationTimestamp.Time),
		firstUnixNano:    timeToUnixNano(e.FirstTimestamp.Time),
		lastUnixNano:     timeToUnixNano(e.LastTimestamp.Time),
		eventUnixNano:    timeToUnixNano(e.EventTime.Time),
		count:            e.Count,
	}

	var extra *compactEventExtra
	ensureExtra := func() *compactEventExtra {
		if extra == nil {
			extra = &compactEventExtra{}
		}
		return extra
	}

	switch e.Type {
	case "":
		ce.eventType = compactEventTypeEmpty
	case corev1.EventTypeNormal:
		ce.eventType = compactEventTypeNormal
	case corev1.EventTypeWarning:
		ce.eventType = compactEventTypeWarning
	default:
		ce.eventType = compactEventTypeOther
		ensureExtra().eventType = makeStringHandle(e.Type)
	}

	if e.InvolvedObject.Namespace != e.Namespace {
		ex := ensureExtra()
		ex.hasDiffInvolvedNS = true
		ex.involvedNamespace = makeStringHandle(e.InvolvedObject.Namespace)
	}
	if e.InvolvedObject.ResourceVersion != "" {
		ensureExtra().involvedResourceVersion = e.InvolvedObject.ResourceVersion
	}
	if e.InvolvedObject.FieldPath != "" {
		ensureExtra().involvedFieldPath = makeStringHandle(e.InvolvedObject.FieldPath)
	}
	if e.Related != nil {
		rel := *e.Related
		ensureExtra().related = &rel
	}
	if e.Series != nil {
		ser := *e.Series
		ensureExtra().series = &ser
	}
	if len(e.Labels) > 0 {
		ensureExtra().labels = maps.Clone(e.Labels)
	}
	ce.extra = extra
	return ce
}

func (c *compactEvent) toCoreEvent() *corev1.Event {
	ns := stringFromHandle(c.namespace)
	ev := &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{
			Name:              c.name,
			Namespace:         ns,
			UID:               types.UID(c.uid),
			ResourceVersion:   c.resourceVersion,
			CreationTimestamp: unixNanoToMetaTime(c.creationUnixNano),
		},
		InvolvedObject: corev1.ObjectReference{
			Kind:       stringFromHandle(c.involvedKind),
			Namespace:  ns,
			Name:       c.involvedName,
			UID:        types.UID(c.involvedUID),
			APIVersion: stringFromHandle(c.involvedAPIVer),
		},
		Reason:         stringFromHandle(c.reason),
		Message:        c.message,
		Count:          c.count,
		FirstTimestamp: unixNanoToMetaTime(c.firstUnixNano),
		LastTimestamp:  unixNanoToMetaTime(c.lastUnixNano),
		EventTime:      unixNanoToMicroTime(c.eventUnixNano),
	}
	switch c.eventType {
	case compactEventTypeNormal:
		ev.Type = corev1.EventTypeNormal
	case compactEventTypeWarning:
		ev.Type = corev1.EventTypeWarning
	case compactEventTypeOther:
		if c.extra != nil {
			ev.Type = stringFromHandle(c.extra.eventType)
		}
	}
	if c.extra != nil {
		if c.extra.hasDiffInvolvedNS {
			ev.InvolvedObject.Namespace = stringFromHandle(c.extra.involvedNamespace)
		}
		ev.InvolvedObject.ResourceVersion = c.extra.involvedResourceVersion
		ev.InvolvedObject.FieldPath = stringFromHandle(c.extra.involvedFieldPath)
		if c.extra.related != nil {
			rel := *c.extra.related
			ev.Related = &rel
		}
		if c.extra.series != nil {
			ser := *c.extra.series
			ev.Series = &ser
		}
		if len(c.extra.labels) > 0 {
			ev.Labels = maps.Clone(c.extra.labels)
		}
	}
	return ev
}

// unwrapCachedObject returns a standard apiruntime.Object for an item stored
// in a ResourceCache indexer, materializing *compactEvent into *corev1.Event.
func unwrapCachedObject(item any) (apiruntime.Object, bool) {
	if ce, ok := item.(*compactEvent); ok {
		return ce.toCoreEvent(), true
	}
	obj, ok := item.(apiruntime.Object)
	return obj, ok
}

// metav1.Object implementation for client-go's MetaNamespaceKeyFunc and
// MetaNamespaceIndexFunc.
func (c *compactEvent) GetNamespace() string              { return stringFromHandle(c.namespace) }
func (c *compactEvent) SetNamespace(namespace string)     { c.namespace = makeStringHandle(namespace) }
func (c *compactEvent) GetName() string                   { return c.name }
func (c *compactEvent) SetName(name string)               { c.name = name }
func (c *compactEvent) GetGenerateName() string           { return "" }
func (c *compactEvent) SetGenerateName(string)            {}
func (c *compactEvent) GetUID() types.UID                 { return types.UID(c.uid) }
func (c *compactEvent) SetUID(uid types.UID)              { c.uid = string(uid) }
func (c *compactEvent) GetResourceVersion() string        { return c.resourceVersion }
func (c *compactEvent) SetResourceVersion(version string) { c.resourceVersion = version }
func (c *compactEvent) GetGeneration() int64              { return 0 }
func (c *compactEvent) SetGeneration(int64)               {}
func (c *compactEvent) GetSelfLink() string               { return "" }
func (c *compactEvent) SetSelfLink(string)                {}
func (c *compactEvent) GetCreationTimestamp() metav1.Time {
	return unixNanoToMetaTime(c.creationUnixNano)
}
func (c *compactEvent) SetCreationTimestamp(t metav1.Time) {
	c.creationUnixNano = timeToUnixNano(t.Time)
}
func (c *compactEvent) GetDeletionTimestamp() *metav1.Time    { return nil }
func (c *compactEvent) SetDeletionTimestamp(*metav1.Time)     {}
func (c *compactEvent) GetDeletionGracePeriodSeconds() *int64 { return nil }
func (c *compactEvent) SetDeletionGracePeriodSeconds(*int64)  {}
func (c *compactEvent) GetLabels() map[string]string {
	if c.extra != nil && len(c.extra.labels) > 0 {
		return maps.Clone(c.extra.labels)
	}
	return nil
}
func (c *compactEvent) SetLabels(map[string]string)                   {}
func (c *compactEvent) GetAnnotations() map[string]string             { return nil }
func (c *compactEvent) SetAnnotations(map[string]string)              {}
func (c *compactEvent) GetFinalizers() []string                       { return nil }
func (c *compactEvent) SetFinalizers([]string)                        {}
func (c *compactEvent) GetOwnerReferences() []metav1.OwnerReference   { return nil }
func (c *compactEvent) SetOwnerReferences([]metav1.OwnerReference)    {}
func (c *compactEvent) GetManagedFields() []metav1.ManagedFieldsEntry { return nil }
func (c *compactEvent) SetManagedFields([]metav1.ManagedFieldsEntry)  {}

var _ metav1.Object = (*compactEvent)(nil)

type compactEventLister struct {
	indexer cache.Indexer
}

func newCompactEventLister(indexer cache.Indexer) listerscorev1.EventLister {
	return compactEventLister{indexer: indexer}
}

func (l compactEventLister) List(selector labels.Selector) ([]*corev1.Event, error) {
	items := l.indexer.List()
	return materializeEvents(items, selector), nil
}

func (l compactEventLister) Events(namespace string) listerscorev1.EventNamespaceLister {
	return compactEventNamespaceLister{indexer: l.indexer, namespace: namespace}
}

type compactEventNamespaceLister struct {
	indexer   cache.Indexer
	namespace string
}

func (l compactEventNamespaceLister) List(selector labels.Selector) ([]*corev1.Event, error) {
	// Match client-go's cache.ListAllByNamespace: an empty namespace returns
	// events across all namespaces (used e.g. when diagnosing cluster-scoped resources).
	if l.namespace == "" {
		return materializeEvents(l.indexer.List(), selector), nil
	}
	items, err := l.indexer.ByIndex(cache.NamespaceIndex, l.namespace)
	if err != nil {
		return nil, err
	}
	return materializeEvents(items, selector), nil
}

func (l compactEventNamespaceLister) Get(name string) (*corev1.Event, error) {
	key := name
	if l.namespace != "" {
		key = l.namespace + "/" + name
	}
	obj, exists, err := l.indexer.GetByKey(key)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, apierrors.NewNotFound(corev1.Resource("event"), name)
	}
	return itemToCoreEvent(obj), nil
}

func materializeEvents(items []any, selector labels.Selector) []*corev1.Event {
	if len(items) == 0 {
		return nil
	}
	if selector != nil && !selector.Empty() {
		var out []*corev1.Event
		for _, item := range items {
			if !selector.Matches(labels.Set(itemLabels(item))) {
				continue
			}
			if ev := itemToCoreEvent(item); ev != nil {
				out = append(out, ev)
			}
		}
		return out
	}
	out := make([]*corev1.Event, 0, len(items))
	for _, item := range items {
		if ev := itemToCoreEvent(item); ev != nil {
			out = append(out, ev)
		}
	}
	return out
}

func itemLabels(item any) map[string]string {
	switch v := item.(type) {
	case *compactEvent:
		if v != nil && v.extra != nil {
			return v.extra.labels
		}
		return nil
	case *corev1.Event:
		if v != nil {
			return v.Labels
		}
		return nil
	default:
		return nil
	}
}

func itemToCoreEvent(item any) *corev1.Event {
	switch v := item.(type) {
	case *compactEvent:
		return v.toCoreEvent()
	case *corev1.Event:
		return v
	default:
		return nil
	}
}

// EventView is a lightweight read-only view over a cached Event (*compactEvent
// or *corev1.Event). Callers use it with ResourceCache.ForEachEvent and
// FilterEvents to scan and filter cached Events without allocating *corev1.Event
// objects for non-matching entries.
type EventView struct {
	compact *compactEvent
	core    *corev1.Event
}

// NewEventView wraps a *corev1.Event as an EventView (useful in tests and
// callers building EventView indexes outside ResourceCache.ForEachEvent).
func NewEventView(ev *corev1.Event) EventView {
	return EventView{core: ev}
}

func eventViewFromItem(item any) (EventView, bool) {
	switch v := item.(type) {
	case *compactEvent:
		if v == nil {
			return EventView{}, false
		}
		return EventView{compact: v}, true
	case *corev1.Event:
		if v == nil {
			return EventView{}, false
		}
		return EventView{core: v}, true
	default:
		return EventView{}, false
	}
}

func (v EventView) Namespace() string {
	if v.compact != nil {
		return stringFromHandle(v.compact.namespace)
	}
	if v.core == nil {
		return ""
	}
	return v.core.Namespace
}

func (v EventView) Name() string {
	if v.compact != nil {
		return v.compact.name
	}
	if v.core == nil {
		return ""
	}
	return v.core.Name
}

func (v EventView) Type() string {
	if v.compact != nil {
		switch v.compact.eventType {
		case compactEventTypeNormal:
			return corev1.EventTypeNormal
		case compactEventTypeWarning:
			return corev1.EventTypeWarning
		case compactEventTypeOther:
			if v.compact.extra != nil {
				return stringFromHandle(v.compact.extra.eventType)
			}
		}
		return ""
	}
	if v.core == nil {
		return ""
	}
	return v.core.Type
}

func (v EventView) Reason() string {
	if v.compact != nil {
		return stringFromHandle(v.compact.reason)
	}
	if v.core == nil {
		return ""
	}
	return v.core.Reason
}

func (v EventView) Message() string {
	if v.compact != nil {
		return v.compact.message
	}
	if v.core == nil {
		return ""
	}
	return v.core.Message
}

func (v EventView) InvolvedKind() string {
	if v.compact != nil {
		return stringFromHandle(v.compact.involvedKind)
	}
	if v.core == nil {
		return ""
	}
	return v.core.InvolvedObject.Kind
}

func (v EventView) InvolvedNamespace() string {
	if v.compact != nil {
		if v.compact.extra != nil && v.compact.extra.hasDiffInvolvedNS {
			return stringFromHandle(v.compact.extra.involvedNamespace)
		}
		return stringFromHandle(v.compact.namespace)
	}
	if v.core == nil {
		return ""
	}
	return v.core.InvolvedObject.Namespace
}

func (v EventView) InvolvedName() string {
	if v.compact != nil {
		return v.compact.involvedName
	}
	if v.core == nil {
		return ""
	}
	return v.core.InvolvedObject.Name
}

func (v EventView) InvolvedUID() types.UID {
	if v.compact != nil {
		return types.UID(v.compact.involvedUID)
	}
	if v.core == nil {
		return ""
	}
	return v.core.InvolvedObject.UID
}

func (v EventView) InvolvedAPIVersion() string {
	if v.compact != nil {
		return stringFromHandle(v.compact.involvedAPIVer)
	}
	if v.core == nil {
		return ""
	}
	return v.core.InvolvedObject.APIVersion
}

// LastTimestamp returns the Event's latest observed timestamp in local time,
// checking Series.LastObservedTime, LastTimestamp, EventTime, and
// CreationTimestamp in order.
func (v EventView) LastTimestamp() time.Time {
	if v.compact != nil {
		if v.compact.extra != nil && v.compact.extra.series != nil && !v.compact.extra.series.LastObservedTime.IsZero() {
			return v.compact.extra.series.LastObservedTime.Time
		}
		if v.compact.lastUnixNano != 0 {
			return time.Unix(0, v.compact.lastUnixNano).Local()
		}
		if v.compact.eventUnixNano != 0 {
			return time.Unix(0, v.compact.eventUnixNano).Local()
		}
		if v.compact.creationUnixNano != 0 {
			return time.Unix(0, v.compact.creationUnixNano).Local()
		}
		return time.Time{}
	}
	if v.core == nil {
		return time.Time{}
	}
	if v.core.Series != nil && !v.core.Series.LastObservedTime.IsZero() {
		return v.core.Series.LastObservedTime.Time
	}
	if !v.core.LastTimestamp.IsZero() {
		return v.core.LastTimestamp.Time
	}
	if !v.core.EventTime.Time.IsZero() {
		return v.core.EventTime.Time
	}
	return v.core.CreationTimestamp.Time
}

// OccurrenceCount returns the Event's aggregate occurrence count (Series.Count
// when set, otherwise max(Count, 1), or 0 on the zero EventView).
func (v EventView) OccurrenceCount() int {
	if v.compact != nil {
		if v.compact.extra != nil && v.compact.extra.series != nil && v.compact.extra.series.Count > 0 {
			return int(v.compact.extra.series.Count)
		}
		return max(int(v.compact.count), 1)
	}
	if v.core == nil {
		return 0
	}
	if v.core.Series != nil && v.core.Series.Count > 0 {
		return int(v.core.Series.Count)
	}
	return max(int(v.core.Count), 1)
}

func (v EventView) ToCoreEvent() *corev1.Event {
	if v.compact != nil {
		return v.compact.toCoreEvent()
	}
	return v.core
}
