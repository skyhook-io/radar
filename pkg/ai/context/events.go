package context

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/skyhook-io/radar/pkg/resourceid"

	corev1 "k8s.io/api/core/v1"
)

const maxDeduplicatedEvents = 20

// DeduplicatedEvent represents a group of similar K8s events collapsed into one.
type DeduplicatedEvent struct {
	Reason        string    `json:"reason"`
	Message       string    `json:"message"`
	Type          string    `json:"type"` // Normal or Warning
	Count         int       `json:"count"`
	LastTimestamp time.Time `json:"lastTimestamp"`
}

// String returns a human-readable representation for LLM context.
func (e DeduplicatedEvent) String() string {
	if e.Count > 1 {
		return fmt.Sprintf("[%s] %s (x%d, last=%s): %s",
			e.Type, e.Reason, e.Count,
			e.LastTimestamp.Format(time.RFC3339), e.Message)
	}
	return fmt.Sprintf("[%s] %s (%s): %s",
		e.Type, e.Reason,
		e.LastTimestamp.Format(time.RFC3339), e.Message)
}

// normalizing patterns: replace pod hashes, UUIDs, timestamps with placeholders
var (
	// A pod name ends in a ReplicaSet hash of 5 to 10 characters and then its
	// own 5-character suffix. The ReplicaSet hash mixes digits and letters,
	// which is what separates it from a word, so the pod's own suffix may be
	// letters only (a CronJob's random tail). A bare ReplicaSet name ends in
	// just the mixed hash. orders-config and orders-service match neither, so
	// events about different ConfigMaps or images stay in different groups.
	mixedHash = `(?:[a-z0-9]*[0-9][a-z0-9]*[a-z][a-z0-9]*|[a-z0-9]*[a-z][a-z0-9]*[0-9][a-z0-9]*)`
	// The pod suffix is 5 characters. It is also stripped after the "-nnnnnn"
	// placeholder the long-number pattern leaves, which stands in for the
	// ReplicaSet hash of a CronJob pod.
	podSuffixPattern = regexp.MustCompile(`(?:` + mixedHash + `|nnnnnn)-[a-z0-9]{5}\b|` + mixedHash)
	uuidPattern    = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	tsPattern      = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}`)
	ipPattern      = regexp.MustCompile(`\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}(:\d+)?`)
	// Runs of >=6 digits attached to a NAME (\b requires a word character
	// before the hyphen without consuming it, so adjacent segments like
	// name-{epoch}-{childID} both match) are generated name segments: epoch
	// suffixes in Argo cron workflow and CronJob pod names, controller
	// child-node IDs, cert-manager Order/Challenge FNV suffixes.
	// The pod-suffix pattern's 5-to-10 bound only partially consumes them, leaving
	// distinct digit tails that split one chronic failure into a new group
	// per incarnation. The word-boundary anchor restricts this to identifier
	// context: freestanding quantities (eviction thresholds, byte counts —
	// "using 123456789") and negative values ("value: -123456789") stay
	// distinct, and the >=6 floor additionally preserves ports, HTTP status
	// codes, and exit codes.
	longNumPattern = regexp.MustCompile(`\b-\d{6,}`)
	// CronJob MissSchedule emits RFC1123Z ("Sun, 19 Jul 2026 12:30:00
	// +0000"), repeatedly for a chronically missing schedule — the ISO
	// tsPattern doesn't touch it, so each emission formed a new group.
	rfc1123ZPattern = regexp.MustCompile(`\b(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun), \d{2} (?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) \d{4} \d{2}:\d{2}:\d{2} [+-]\d{4}`)
	// Kubelet SystemOOM ("victim process: X, pid: 1234567") embeds the
	// ephemeral PID — identity, never magnitude — so repeated OOMs split
	// per kill. All widths normalized: a 5-digit PID is no more meaningful
	// than a 7-digit one.
	pidPattern = regexp.MustCompile(`\bpid: \d+\b`)
)

func normalizeMessage(msg string) string {
	// longNumPattern runs AFTER the specific patterns — a digit-heavy UUID
	// segment or IP would otherwise be eaten before uuidPattern/ipPattern
	// can recognize it — and BEFORE the pod-suffix pattern, whose 5-to-10 bound
	// is what leaves the digit tails.
	//
	// Its placeholder must stay inside [a-z0-9]: CronJob pod names are
	// {name}-{unixMinutes}-{rand5}, and an out-of-class token (e.g. "<n>")
	// in the middle would stop the pod-suffix pattern from consuming the whole
	// name, splitting same-shaped events on the rand5 tail — the exact
	// per-incarnation splitting this pattern exists to fix.
	s := uuidPattern.ReplaceAllString(msg, "<uuid>")
	s = tsPattern.ReplaceAllString(s, "<timestamp>")
	s = rfc1123ZPattern.ReplaceAllString(s, "<timestamp>")
	s = ipPattern.ReplaceAllString(s, "<ip>")
	s = pidPattern.ReplaceAllString(s, "pid: <pid>")
	s = longNumPattern.ReplaceAllString(s, "-nnnnnn")
	s = podSuffixPattern.ReplaceAllString(s, "<pod>")
	return s
}

type eventKey struct {
	Reason            string
	NormalizedMessage string
	Type              string
}

// EventObjectRef identifies one involved object that contributed to a
// deduplicated event group. APIVersion is carried so consumers can
// disambiguate colliding kinds (core Service vs Knative Service) when
// feeding the ref into resource lookups.
type EventObjectRef struct {
	Kind       string `json:"kind"`
	APIVersion string `json:"apiVersion,omitempty"`
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name"`
}

// DeduplicatedEventGroup is a DeduplicatedEvent plus the distinct involved
// objects behind it. Produced only by DeduplicateEventsWithObjects — the
// systemic grouping key stays (Reason, normalizedMessage, Type), so one
// group can span several objects; Objects makes that visible instead of
// leaving an aggregated Count with no subject.
type DeduplicatedEventGroup struct {
	DeduplicatedEvent
	// Objects lists distinct involved objects, most recent contribution
	// first (ties broken by kind/namespace/name), capped by the caller;
	// ObjectCount is the uncapped distinct total.
	Objects          []EventObjectRef `json:"objects,omitempty"`
	ObjectCount      int              `json:"objectCount,omitempty"`
	ObjectsTruncated bool             `json:"objectsTruncated,omitempty"`
}

// DeduplicateEvents groups similar K8s events by (Reason, normalizedMessage),
// collapses repeats with counts, sorts by last timestamp descending, and caps
// at the default 20 groups. It is the no-limit convenience form of
// DeduplicateEventsN (cf. strings.Split / SplitN) for callers that want the
// default cap and don't need the pre-cap total — reach for DeduplicateEventsN
// when you expose your own limit or report truncation.
func DeduplicateEvents(events []corev1.Event) []DeduplicatedEvent {
	result, _ := DeduplicateEventsN(events, 0)
	return result
}

// DeduplicateEventsN is DeduplicateEvents with a caller-owned group cap
// (groupCap <= 0 means the default 20). The second return is the distinct
// group count BEFORE the cap — after normalization, within the given
// (already RBAC-filtered) input — so callers can report truncation instead
// of silently swallowing it.
func DeduplicateEventsN(events []corev1.Event, groupCap int) ([]DeduplicatedEvent, int) {
	groups, total := deduplicateEventGroups(events, 0, groupCap)
	if len(groups) == 0 {
		return nil, total
	}
	result := make([]DeduplicatedEvent, len(groups))
	for i := range groups {
		result[i] = groups[i].DeduplicatedEvent
	}
	return result, total
}

// DeduplicateEventsWithObjects is DeduplicateEventsN plus per-group involved
// objects, for surfaces (like the dashboard) where an aggregated count
// without a subject would be misleading. objectCap bounds Objects per group
// (ObjectCount always carries the uncapped distinct total); groupCap and the
// pre-cap total behave as in DeduplicateEventsN.
func DeduplicateEventsWithObjects(events []corev1.Event, objectCap, groupCap int) ([]DeduplicatedEventGroup, int) {
	if objectCap <= 0 {
		objectCap = 1
	}
	return deduplicateEventGroups(events, objectCap, groupCap)
}

// EventDeduplicator aggregates Events incrementally without requiring callers
// to materialize a slice of corev1.Event values up front.
type EventDeduplicator struct {
	objectCap int
	groupCap  int
	groups    map[eventKey]*DeduplicatedEventGroup
	objects   map[eventKey]map[eventObjectIdentity]objectSighting
	order     []eventKey
}

// NewEventDeduplicator returns an incremental Event deduplicator. objectCap <= 0
// disables per-group object tracking; groupCap <= 0 uses maxDeduplicatedEvents.
func NewEventDeduplicator(objectCap, groupCap int) *EventDeduplicator {
	return &EventDeduplicator{
		objectCap: objectCap,
		groupCap:  groupCap,
		groups:    make(map[eventKey]*DeduplicatedEventGroup),
		objects:   make(map[eventKey]map[eventObjectIdentity]objectSighting),
	}
}

// AddEvent records one corev1.Event into the deduplicator.
func (d *EventDeduplicator) AddEvent(ev *corev1.Event) {
	if ev == nil {
		return
	}
	d.Add(
		ev.Type,
		ev.Reason,
		ev.Message,
		eventLastTimestamp(ev),
		eventOccurrenceCount(ev),
		ev.InvolvedObject.Kind,
		ev.InvolvedObject.APIVersion,
		ev.InvolvedObject.Namespace,
		ev.InvolvedObject.Name,
		string(ev.InvolvedObject.UID),
	)
}

// Add records one Event's fields directly into the deduplicator without
// requiring a materialized corev1.Event.
func (d *EventDeduplicator) Add(evType, reason, message string, last time.Time, evCount int, involvedKind, involvedAPIVersion, involvedNamespace, involvedName, involvedUID string) {
	key := eventKey{
		Reason:            reason,
		NormalizedMessage: normalizeMessage(message),
		Type:              evType,
	}

	if existing, ok := d.groups[key]; ok {
		existing.Count += evCount
		if last.After(existing.LastTimestamp) {
			existing.LastTimestamp = last
			existing.Message = message // keep the most recent actual message
		} else if last.Equal(existing.LastTimestamp) && message < existing.Message {
			existing.Message = message // deterministic representative on exact ties
		}
	} else {
		d.groups[key] = &DeduplicatedEventGroup{DeduplicatedEvent: DeduplicatedEvent{
			Reason:        reason,
			Message:       message,
			Type:          evType,
			Count:         evCount,
			LastTimestamp: last,
		}}
		d.order = append(d.order, key)
	}

	// Both kind AND name required — legacy Event validation doesn't
	// reliably enforce either, and a partial ref ("Pod/shop/" or
	// "/shop/foo") is not a usable identity.
	if d.objectCap > 0 && involvedKind != "" && involvedName != "" {
		ref := EventObjectRef{
			Kind:       involvedKind,
			APIVersion: involvedAPIVersion,
			Namespace:  involvedNamespace,
			Name:       involvedName,
		}
		var id eventObjectIdentity
		if involvedUID != "" {
			id = eventObjectIdentity{UID: involvedUID}
		} else {
			id = eventObjectIdentity{
				Kind:      involvedKind,
				Group:     resourceid.GroupFromAPIVersion(involvedAPIVersion),
				Namespace: involvedNamespace,
				Name:      involvedName,
			}
		}
		seen := d.objects[key]
		if seen == nil {
			seen = make(map[eventObjectIdentity]objectSighting)
			d.objects[key] = seen
		}
		prev, existed := seen[id]
		if !existed || last.After(prev.Last) {
			// Carry a known apiVersion across sightings — emitters are
			// inconsistent about populating it, and losing it would
			// mislabel the object's API group downstream.
			if existed && ref.APIVersion == "" && prev.Ref.APIVersion != "" {
				ref.APIVersion = prev.Ref.APIVersion
			}
			seen[id] = objectSighting{Ref: ref, Last: last}
		} else if existed && prev.Ref.APIVersion == "" && ref.APIVersion != "" {
			prev.Ref.APIVersion = ref.APIVersion
			seen[id] = prev
		}
	}
}

// Finish sorts and caps the accumulated groups, returning the groups and the
// pre-cap distinct group total.
func (d *EventDeduplicator) Finish() ([]DeduplicatedEventGroup, int) {
	if len(d.groups) == 0 {
		return nil, 0
	}

	result := make([]DeduplicatedEventGroup, 0, len(d.groups))
	for _, key := range d.order {
		g := *d.groups[key]
		if d.objectCap > 0 {
			g.Objects, g.ObjectCount, g.ObjectsTruncated = selectGroupObjects(d.objects[key], d.objectCap)
		}
		result = append(result, g)
	}

	// Warning groups first, then most recent, with full deterministic
	// tie-breakers BEFORE the cap — otherwise which groups survive the cut
	// depends on informer map iteration order.
	//
	// Type is the PRIMARY key so that when a caller mixes event types (only
	// get_events does — every other consumer feeds Warning-only input, for
	// which this is a no-op), the cap drops Normal lifecycle groups before
	// Warnings: a burst of Scheduled/Pulled/Started churn can never evict a
	// live warning from the window. Warning sorts before Normal explicitly
	// (not alphabetically — "Normal" < "Warning").
	sort.Slice(result, func(i, j int) bool {
		a, b := result[i], result[j]
		if a.Type != b.Type {
			return a.Type == "Warning"
		}
		if !a.LastTimestamp.Equal(b.LastTimestamp) {
			return a.LastTimestamp.After(b.LastTimestamp)
		}
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		if a.Reason != b.Reason {
			return a.Reason < b.Reason
		}
		return a.Message < b.Message
	})

	total := len(result)
	groupCap := d.groupCap
	if groupCap <= 0 {
		groupCap = maxDeduplicatedEvents
	}
	if len(result) > groupCap {
		result = result[:groupCap]
	}

	return result, total
}

// FinishEvents returns the flattened DeduplicatedEvent slice and pre-cap total.
func (d *EventDeduplicator) FinishEvents() ([]DeduplicatedEvent, int) {
	groups, total := d.Finish()
	if len(groups) == 0 {
		return nil, total
	}
	result := make([]DeduplicatedEvent, len(groups))
	for i := range groups {
		result[i] = groups[i].DeduplicatedEvent
	}
	return result, total
}

func deduplicateEventGroups(events []corev1.Event, objectCap, groupCap int) ([]DeduplicatedEventGroup, int) {
	if len(events) == 0 {
		return nil, 0
	}
	d := NewEventDeduplicator(objectCap, groupCap)
	for i := range events {
		d.AddEvent(&events[i])
	}
	return d.Finish()
}

// eventObjectIdentity is the dedup key for involved objects. UID is the
// primary identity when the emitter populated it; otherwise kind + API
// group + namespace + name. Version-within-group is deliberately excluded —
// it never distinguishes objects, and emitters populate apiVersion
// inconsistently (which also means the group fallback can split one
// non-core object seen with and without apiVersion; UID avoids that
// whenever it is available).
type eventObjectIdentity struct {
	UID       string
	Kind      string
	Group     string
	Namespace string
	Name      string
}

// objectSighting keeps the most recent full ref observed for one identity.
type objectSighting struct {
	Ref  EventObjectRef
	Last time.Time
}

// selectGroupObjects orders a group's distinct involved objects by most
// recent contribution (ties broken by kind/namespace/name for determinism)
// and caps the emitted list, counting distinct identities before the cap.
// Distinct means distinct EMITTED identity (kind/group/namespace/name):
// UID keying during collection can hold several incarnations of one name
// (a StatefulSet pod deleted and recreated while old events linger), and
// for a lookup-oriented surface those are one subject, not duplicates.
func selectGroupObjects(seen map[eventObjectIdentity]objectSighting, limit int) ([]EventObjectRef, int, bool) {
	if len(seen) == 0 {
		return nil, 0, false
	}
	merged := make(map[eventObjectIdentity]objectSighting, len(seen))
	for _, s := range seen {
		id := eventObjectIdentity{
			Kind:      s.Ref.Kind,
			Group:     resourceid.GroupFromAPIVersion(s.Ref.APIVersion),
			Namespace: s.Ref.Namespace,
			Name:      s.Ref.Name,
		}
		prev, existed := merged[id]
		if !existed || s.Last.After(prev.Last) {
			if existed && s.Ref.APIVersion == "" && prev.Ref.APIVersion != "" {
				s.Ref.APIVersion = prev.Ref.APIVersion
			}
			merged[id] = s
		} else if prev.Ref.APIVersion == "" && s.Ref.APIVersion != "" {
			prev.Ref.APIVersion = s.Ref.APIVersion
			merged[id] = prev
		}
	}
	sightings := make([]objectSighting, 0, len(merged))
	for _, s := range merged {
		sightings = append(sightings, s)
	}
	// Sort by the emitted ref, not the identity key — UID-keyed identities
	// carry no name fields.
	sort.Slice(sightings, func(i, j int) bool {
		a, b := sightings[i], sightings[j]
		if !a.Last.Equal(b.Last) {
			return a.Last.After(b.Last)
		}
		if a.Ref.Kind != b.Ref.Kind {
			return a.Ref.Kind < b.Ref.Kind
		}
		if a.Ref.Namespace != b.Ref.Namespace {
			return a.Ref.Namespace < b.Ref.Namespace
		}
		if a.Ref.Name != b.Ref.Name {
			return a.Ref.Name < b.Ref.Name
		}
		return a.Ref.APIVersion < b.Ref.APIVersion
	})
	total := len(sightings)
	truncated := total > limit
	if truncated {
		sightings = sightings[:limit]
	}
	refs := make([]EventObjectRef, len(sightings))
	for i, s := range sightings {
		refs[i] = s.Ref
	}
	return refs, total, truncated
}

// FormatEvents renders deduplicated events as a string for LLM context.
func FormatEvents(events []DeduplicatedEvent) string {
	if len(events) == 0 {
		return "No events found."
	}
	var b strings.Builder
	for _, e := range events {
		b.WriteString(e.String())
		b.WriteByte('\n')
	}
	return b.String()
}

func eventLastTimestamp(ev *corev1.Event) time.Time {
	// Series-style events (events.k8s.io emitters mirrored into core/v1)
	// carry their latest occurrence in Series.LastObservedTime — legacy
	// LastTimestamp stays zero and EventTime is the FIRST occurrence, so
	// without this an actively repeating warning reads as stale.
	if ev.Series != nil && !ev.Series.LastObservedTime.IsZero() {
		return ev.Series.LastObservedTime.Time
	}
	if !ev.LastTimestamp.IsZero() {
		return ev.LastTimestamp.Time
	}
	if ev.EventTime.Time.IsZero() {
		return ev.CreationTimestamp.Time
	}
	return ev.EventTime.Time
}

// eventOccurrenceCount reads the aggregate occurrence count: series-style
// events carry it in Series.Count (legacy Count stays zero for them).
func eventOccurrenceCount(ev *corev1.Event) int {
	if ev.Series != nil && ev.Series.Count > 0 {
		return int(ev.Series.Count)
	}
	return max(int(ev.Count), 1)
}
