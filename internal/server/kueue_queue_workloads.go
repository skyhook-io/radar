package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/sync/errgroup"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/kueuequeues"
	"github.com/skyhook-io/radar/internal/readplan"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
	"github.com/skyhook-io/radar/pkg/schedulinginsight"
)

const (
	kueueQueueWorkloadsDefaultLimit = 50
	kueueQueueWorkloadsMaxLimit     = 200
	// kueueQueueLocalQueuesLimit bounds the LocalQueues a ClusterQueue
	// response lists; total still counts them all.
	kueueQueueLocalQueuesLimit = 500
	kueueQueueCursorVersion    = 1
	maxKueueQueueCursorLength  = 2048
	// kueueCursorInvalid answers a cursor issued for another list: the
	// client starts again from the first page.
	kueueCursorInvalid = "kueue_cursor_invalid"
)

var kueueQueueSyncWait = 3 * time.Second

// KueueQueueWorkloadsResponse answers which Workloads belong to one queue.
// Each part is either what Radar read for the caller or why it couldn't:
// a denied Workload list still carries the LocalQueues and the counts their
// controller reports.
type KueueQueueWorkloadsResponse struct {
	Queue            KueueQueueIdentity     `json:"queue"`
	Workloads        *KueueQueueMembers     `json:"workloads,omitempty"`
	WorkloadsError   *resourceapi.ReadError `json:"workloadsError,omitempty"`
	LocalQueues      *KueueQueueLocalQueues `json:"localQueues,omitempty"`
	LocalQueuesError *resourceapi.ReadError `json:"localQueuesError,omitempty"`
}

type KueueQueueIdentity struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	UID       string `json:"uid"`
	// ClusterQueue is a LocalQueue's spec.clusterQueue, as it is now.
	ClusterQueue string `json:"clusterQueue,omitempty"`
}

// KueueQueueMembers is one page of the queue's Workloads. Matching and Counts
// describe every member Radar read for the caller, not just this page, as of
// this page's read: a later page may report other numbers.
type KueueQueueMembers struct {
	Items []KueueQueueWorkload `json:"items"`
	// Matching is the members the request's filters keep.
	Matching int `json:"matching"`
	// Counts.States counts the members the membership filter keeps by
	// Admission.State; the other counts ignore the filters. Every member of
	// a LocalQueue belongs by submission, so its Reservation count is 0:
	// Submission and Reservation describe a ClusterQueue's members.
	Counts kueuequeues.Counts `json:"counts"`
	// Next continues the list after this page; absent on the last page.
	Next     string               `json:"next,omitempty"`
	Coverage resourceapi.Coverage `json:"coverage"`
	// SubmissionUnresolved (ClusterQueue only) is where Radar read Workloads
	// but not LocalQueues: Workloads there are listed only when their
	// reservation names the queue, since where their LocalQueue points is
	// unknown. While it is set, Counts.Members, Counts.Submission and Matching
	// (unless filtered to reservation) are lower bounds even when Coverage is
	// complete: Coverage describes the Workload read alone.
	SubmissionUnresolved *resourceapi.NameSet `json:"submissionUnresolved,omitempty"`
}

// KueueQueueWorkload is one member Workload.
type KueueQueueWorkload struct {
	Namespace  string      `json:"namespace"`
	Name       string      `json:"name"`
	UID        string      `json:"uid"`
	APIVersion string      `json:"apiVersion"`
	CreatedAt  metav1.Time `json:"createdAt"`
	Deleting   bool        `json:"deleting"`
	// Phase and Admission are the Workload's shared classification
	// (schedulinginsight.ClassifyKueueWorkload); absent for a Workload it
	// doesn't classify.
	Phase      resourcecontext.KueuePhase           `json:"phase,omitempty"`
	Admission  *resourcecontext.KueueAdmissionState `json:"admission,omitempty"`
	Membership []kueuequeues.Kind                   `json:"membership"`
	QueueName  string                               `json:"queueName,omitempty"`
	// Submission is where the Workload's LocalQueue points now, when Radar
	// read it. LocalQueueUnread: Radar didn't read the LocalQueues in the
	// Workload's namespace, so whether it was submitted here is unknown.
	Submission       *KueueQueueSubmission `json:"submission,omitempty"`
	LocalQueueUnread bool                  `json:"localQueueUnread,omitempty"`
	// Reservation is the ClusterQueue the Workload reports its admission in.
	Reservation *KueueQueueReservation `json:"reservation,omitempty"`
}

type KueueQueueSubmission struct {
	LocalQueue string `json:"localQueue"`
	// LocalQueueUID tells this LocalQueue apart from an earlier one of the
	// same name.
	LocalQueueUID string `json:"localQueueUID"`
	ClusterQueue  string `json:"clusterQueue"`
}

type KueueQueueReservation struct {
	ClusterQueue string `json:"clusterQueue"`
}

// KueueQueueLocalQueues are the LocalQueues pointing at a ClusterQueue, sent
// with the first page only.
type KueueQueueLocalQueues struct {
	Items []KueueQueueLocalQueue `json:"items"`
	// Total counts every LocalQueue found; Items lists up to 500.
	Total    int                  `json:"total"`
	Coverage resourceapi.Coverage `json:"coverage"`
}

type KueueQueueLocalQueue struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// Reported are the LocalQueue's own counts, as its controller reports them.
	Reported KueueQueueReportedCounts `json:"reported"`
	// WorkloadsRead: Radar read Workloads in the LocalQueue's namespace for
	// the caller. When it didn't, WorkloadsGap says why, if Radar knows.
	WorkloadsRead bool            `json:"workloadsRead"`
	WorkloadsGap  readreason.Code `json:"workloadsGap,omitempty"`
}

// KueueQueueReportedCounts are null when the controller hasn't reported them.
type KueueQueueReportedCounts struct {
	Pending   *int64 `json:"pending"`
	Reserving *int64 `json:"reserving"`
	Admitted  *int64 `json:"admitted"`
}

// kueueQueueHandles are the cluster connection a request reads through, from
// authorization to answer. A context switch cancels the operation context
// and stops the old caches before it replaces them, so all three are checked.
type kueueQueueHandles struct {
	conn      *k8s.Connection
	operation context.Context
	cache     *k8s.ResourceCache
	dynamic   *k8s.DynamicResourceCache
	discovery *k8s.ResourceDiscovery
}

func captureKueueQueueHandles(ctx context.Context) (kueueQueueHandles, bool) {
	conn := k8s.BoundOrCurrent(ctx)
	h := kueueQueueHandles{conn: conn, operation: k8s.OperationContext(), cache: conn.ResourceCache(), dynamic: conn.DynamicResourceCache(), discovery: conn.Discovery()}
	return h, h.cache != nil && h.dynamic != nil && h.discovery != nil && h.current()
}

func (h kueueQueueHandles) current() bool {
	return h.operation.Err() == nil && h.cache == h.conn.ResourceCache() && h.dynamic == h.conn.DynamicResourceCache() && !h.dynamic.IsStopped()
}

// kueueQueuePage is the paging part of a request.
type kueueQueuePage struct {
	limit      int
	membership kueuequeues.Kind
	state      string
	after      string
	scope      string
	context    string
	// read fingerprints what the first page read (see kueueReadFingerprint);
	// a later page that read anything else is refused.
	read string
}

type kueueQueueCursor struct {
	Version    int    `json:"v"`
	Scope      string `json:"s"`
	Membership string `json:"m"`
	State      string `json:"st,omitempty"`
	Context    string `json:"c"`
	After      string `json:"a"`
	Read       string `json:"r"`
}

// maxKueueStateLength bounds the state filter; every classification code is
// far shorter.
const maxKueueStateLength = 64

var errKueueQueueCursor = errors.New("the cursor belongs to another list; restart from the first page")

// parseKueueQueuePage reads limit, membership, state and cursor. A cursor
// carries the queue (with its UID, so a re-created queue starts over), the
// filters and the cluster context it was issued for, and is refused for any
// other.
func parseKueueQueuePage(r *http.Request, scope string, clusterQueue bool) (kueueQueuePage, error) {
	q := r.URL.Query()
	page := kueueQueuePage{limit: kueueQueueWorkloadsDefaultLimit, scope: scope, context: kueueCursorContext(k8s.BoundOrCurrent(r.Context()).ContextName())}
	for _, key := range []string{"limit", "membership", "state", "cursor"} {
		if len(q[key]) > 1 {
			return page, fmt.Errorf("%s must be given at most once", key)
		}
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > kueueQueueWorkloadsMaxLimit {
			return page, fmt.Errorf("limit must be between 1 and %d", kueueQueueWorkloadsMaxLimit)
		}
		page.limit = n
	}
	switch m := kueuequeues.Kind(q.Get("membership")); m {
	case "":
	case kueuequeues.Submission, kueuequeues.Reservation:
		if !clusterQueue {
			return page, fmt.Errorf("membership filters apply to ClusterQueues only")
		}
		page.membership = m
	default:
		return page, fmt.Errorf("membership must be %q or %q", kueuequeues.Submission, kueuequeues.Reservation)
	}
	// Any code is accepted, so a code newer than this Radar matches nothing
	// rather than failing.
	page.state = q.Get("state")
	if len(page.state) > maxKueueStateLength {
		return page, fmt.Errorf("state must be at most %d characters", maxKueueStateLength)
	}
	encoded := q.Get("cursor")
	if encoded == "" {
		return page, nil
	}
	if len(encoded) > maxKueueQueueCursorLength {
		return page, errKueueQueueCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return page, errKueueQueueCursor
	}
	var cursor kueueQueueCursor
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cursor); err != nil || decoder.More() {
		return page, errKueueQueueCursor
	}
	if cursor.Version != kueueQueueCursorVersion || cursor.Scope != scope || cursor.Membership != string(page.membership) || cursor.State != page.state || cursor.Context != page.context || cursor.After == "" || cursor.Read == "" {
		return page, errKueueQueueCursor
	}
	page.after, page.read = cursor.After, cursor.Read
	return page, nil
}

func (p kueueQueuePage) cursor(after, read string) string {
	raw, _ := json.Marshal(kueueQueueCursor{Version: kueueQueueCursorVersion, Scope: p.scope, Membership: string(p.membership), State: p.state, Context: p.context, After: after, Read: read})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// kueueCursorContext identifies the cluster context a cursor was issued in
// without carrying its kubeconfig name into URLs and proxy logs.
func kueueCursorContext(contextName string) string {
	sum := sha256.Sum256([]byte(k8s.TimelineClusterContext(contextName)))
	return hex.EncodeToString(sum[:8])
}

// errKueueQueueReadChanged refuses a later page whose read differs from the
// first page's: its rows would sit under counts and coverage of another scope.
var errKueueQueueReadChanged = fmt.Errorf("%w: what Radar could read for you changed since the first page", errKueueQueueCursor)

// kueueReadFingerprint identifies everything that decides which members a
// page can hold: the namespaces each kind was read in, every gap and the
// namespaces where submission couldn't be resolved, before any response cap
// shortens a name list.
func kueueReadFingerprint(parts ...kueueKindRead) string {
	h := sha256.New()
	for _, part := range parts {
		fmt.Fprintf(h, "%t\x00%q\x00", part.all, part.namespaces())
		for _, ns := range slices.Sorted(maps.Keys(part.unread)) {
			fmt.Fprintf(h, "%s=%s\x00", ns, part.unread[ns])
		}
		for _, gap := range part.coverage.Gaps {
			if gap.Namespaces != nil && gap.Namespaces.Extent != "" {
				fmt.Fprintf(h, "%s:%s\x00", gap.Code, gap.Namespaces.Extent)
			}
		}
		h.Write([]byte{1})
	}
	return hex.EncodeToString(h.Sum(nil)[:12])
}

func (s *Server) writeKueueQueuePageError(w http.ResponseWriter, err error) {
	if errors.Is(err, errKueueQueueCursor) {
		s.writeErrorCode(w, http.StatusBadRequest, kueueCursorInvalid, err.Error())
		return
	}
	s.writeError(w, http.StatusBadRequest, err.Error())
}

// newKueueAccessBudget bounds the fresh permission checks one request makes
// for one kind. A ClusterQueue request reads two kinds and gives each half of
// readscope.MaxAccessChecks, so the LocalQueue read, which runs first, can't
// spend the checks the Workload read needs; the request's total stays within
// MaxAccessChecks.
func newKueueAccessBudget(kinds int32) *atomic.Int32 {
	budget := new(atomic.Int32)
	budget.Store(readscope.MaxAccessChecks / kinds)
	return budget
}

// handleKueueClusterQueueWorkloads lists the Workloads that belong to a
// ClusterQueue, by submission or reservation, and the LocalQueues pointing
// at it, within the namespaces Radar shows the caller. The caller needs get
// on the ClusterQueue; Workloads and LocalQueues are each read only where the
// caller may list that kind, namespace by namespace (not inferred from Pod
// access), and what wasn't read is a coverage gap, never an empty answer.
// Which namespaces are visible at all is Radar's usual namespace access.
func (s *Server) handleKueueClusterQueueWorkloads(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	h, ok := captureKueueQueueHandles(r.Context())
	if !ok {
		s.writeCollectionFailure(w, "clusterqueues", k8s.ErrDynamicNotReady)
		return
	}
	name := chi.URLParam(r, "name")
	if allowed, checked := s.canReadDecision(r, kueueGroup, "clusterqueues", "", "get"); !allowed {
		s.writeCollectionFailure(w, "clusterqueues", permissionFailure(checked, "no access to this ClusterQueue"))
		return
	}
	queue, err := readDynamicResourceGet(r.Context(), h.cache, "ClusterQueue", kueueGroup, "", name)
	if err != nil {
		s.writeKueueQueueGetError(w, "ClusterQueue", name, err)
		return
	}
	identity := KueueQueueIdentity{Kind: "ClusterQueue", Name: name, UID: string(queue.GetUID())}
	page, err := parseKueueQueuePage(r, "ClusterQueue/"+name+"/"+identity.UID, true)
	if err != nil {
		s.writeKueueQueuePageError(w, err)
		return
	}
	response := KueueQueueWorkloadsResponse{Queue: identity}

	target, code := s.namespaceListTarget(r, h.cache, nil)
	localQueues, lqFailure := s.readKueueIndexed(r, h, newKueueAccessBudget(2), target, code, "LocalQueue", "localqueues", []string{k8score.KueueLocalQueueTargetKey(name)})
	keys := []string{k8score.KueueReservationKey(name)}
	pointing := map[string]*unstructured.Unstructured{}
	if lqFailure != nil {
		if page.after == "" {
			body, _ := readErrorBody("localqueues", lqFailure.err, &lqFailure.target)
			response.LocalQueuesError = &body
		}
	} else {
		for _, lq := range localQueues.objects {
			if kueuequeues.LocalQueueTarget(lq) == name {
				pointing[lq.GetNamespace()+"/"+lq.GetName()] = lq
				keys = append(keys, k8score.KueueSubmissionKey(lq.GetNamespace(), lq.GetName()))
			}
		}
	}
	workloads, wlFailure := s.readKueueIndexed(r, h, newKueueAccessBudget(2), target, code, "Workload", "workloads", keys)
	if wlFailure != nil && page.after != "" {
		// A later page that reads nothing (its permission answers expired,
		// a store is reloading) can't continue the first page's list.
		s.writeKueueQueuePageError(w, errKueueQueueReadChanged)
		return
	}
	if wlFailure != nil {
		body, _ := readErrorBody("workloads", wlFailure.err, &wlFailure.target)
		response.WorkloadsError = &body
	} else {
		lqs := kueueReadLocalQueues{pointing: pointing, read: func(string) bool { return false }}
		if lqFailure == nil {
			lqs.read = localQueues.covers
			lqs.get = func(namespace, name string) (*unstructured.Unstructured, bool) {
				lq, found, ok := h.dynamic.ReadableObject(localQueues.gvr, namespace, name)
				if !found {
					lq = nil
				}
				return lq, ok
			}
		}
		members := kueuequeues.ClusterQueueMembers(name, workloads.objects, lqs)
		read := kueueReadFingerprint(workloads, localQueues)
		if page.read != "" && page.read != read {
			s.writeKueueQueuePageError(w, errKueueQueueReadChanged)
			return
		}
		response.Workloads = kueueQueueMembersPage(members, page, workloads.coverage, read)
		response.Workloads.SubmissionUnresolved = submissionUnresolved(workloads, localQueues, lqFailure != nil)
	}
	if lqFailure == nil && page.after == "" {
		response.LocalQueues = kueueQueueLocalQueueList(pointing, localQueues.coverage, workloads, wlFailure)
	}
	if !h.current() {
		s.writeCollectionFailure(w, "workloads", errReadHandlesChanged)
		return
	}
	s.writeJSON(w, response)
}

// handleKueueLocalQueueWorkloads lists the Workloads submitted to a
// LocalQueue. The caller needs to see the LocalQueue's namespace and get the
// LocalQueue; Workloads are read only if the caller may list them there.
func (s *Server) handleKueueLocalQueueWorkloads(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	h, ok := captureKueueQueueHandles(r.Context())
	if !ok {
		s.writeCollectionFailure(w, "localqueues", k8s.ErrDynamicNotReady)
		return
	}
	namespace, name := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	if failure := s.preflightResourceGetFrom(r, h.cache, "localqueues", namespace, name, kueueGroup); failure != nil {
		s.writeCollectionFailure(w, "localqueues", failure)
		return
	}
	if failure := outsideNamespacePin(h.conn, namespace); failure != nil {
		s.writeCollectionFailure(w, "localqueues", failure)
		return
	}
	if allowed, checked := s.canReadDecision(r, kueueGroup, "localqueues", namespace, "get"); !allowed {
		s.writeCollectionFailure(w, "localqueues", permissionFailure(checked, "no access to this LocalQueue"))
		return
	}
	queue, err := readDynamicResourceGet(r.Context(), h.cache, "LocalQueue", kueueGroup, namespace, name)
	if err != nil {
		s.writeKueueQueueGetError(w, "LocalQueue", namespace+"/"+name, err)
		return
	}
	identity := KueueQueueIdentity{Kind: "LocalQueue", Namespace: namespace, Name: name, UID: string(queue.GetUID()), ClusterQueue: kueuequeues.LocalQueueTarget(queue)}
	page, err := parseKueueQueuePage(r, "LocalQueue/"+namespace+"/"+name+"/"+identity.UID, false)
	if err != nil {
		s.writeKueueQueuePageError(w, err)
		return
	}
	response := KueueQueueWorkloadsResponse{Queue: identity}
	target, code := s.namespaceListTarget(r, h.cache, []string{namespace})
	workloads, failure := s.readKueueIndexed(r, h, newKueueAccessBudget(1), target, code, "Workload", "workloads", []string{k8score.KueueSubmissionKey(namespace, name)})
	if failure != nil && page.after != "" {
		s.writeKueueQueuePageError(w, errKueueQueueReadChanged)
		return
	}
	if failure != nil {
		body, _ := readErrorBody("workloads", failure.err, &failure.target)
		response.WorkloadsError = &body
	} else {
		read := kueueReadFingerprint(workloads)
		if page.read != "" && page.read != read {
			s.writeKueueQueuePageError(w, errKueueQueueReadChanged)
			return
		}
		response.Workloads = kueueQueueMembersPage(kueuequeues.LocalQueueMembers(queue, workloads.objects), page, workloads.coverage, read)
	}
	if !h.current() {
		s.writeCollectionFailure(w, "workloads", errReadHandlesChanged)
		return
	}
	s.writeJSON(w, response)
}

func (s *Server) writeKueueQueueGetError(w http.ResponseWriter, kind, name string, err error) {
	var failure *resourceReadFailure
	switch {
	case errors.As(err, &failure):
	case errors.Is(err, k8score.ErrResourceNotFound) || apierrors.IsNotFound(err):
		failure = readFailuref(readreason.ObjectNotFound, "%s %s not found", kind, name)
	default:
		failure = collectionFailure(strings.ToLower(kind)+"s", err)
		if failure.code == readreason.ReadError {
			log.Printf("[kueue] Failed to read %s %s: %v", kind, name, err)
		}
	}
	s.writeCollectionFailure(w, strings.ToLower(kind)+"s", failure)
}

// kueueReadLocalQueues answers kueuequeues.LocalQueues from the LocalQueues
// read for the caller. Those pointing at the ClusterQueue were read by index;
// another LocalQueue in a namespace whose LocalQueues were read is looked up
// by name, so a member by reservation alone can say where its LocalQueue
// points now.
type kueueReadLocalQueues struct {
	pointing map[string]*unstructured.Unstructured
	read     func(namespace string) bool
	get      func(namespace, name string) (*unstructured.Unstructured, bool)
}

func (l kueueReadLocalQueues) Get(namespace, name string) (*unstructured.Unstructured, bool) {
	if !l.read(namespace) {
		return nil, false
	}
	if lq, ok := l.pointing[namespace+"/"+name]; ok {
		return lq, true
	}
	// A store that isn't complete now can't say the LocalQueue is absent.
	return l.get(namespace, name)
}

func kueueQueueMembersPage(members []kueuequeues.Member, page kueueQueuePage, coverage resourceapi.Coverage, read string) *KueueQueueMembers {
	classified := make(map[*unstructured.Unstructured]schedulinginsight.KueueClassification, len(members))
	for i, m := range members {
		if c, ok := schedulinginsight.ClassifyKueueWorkload(m.Workload); ok {
			classified[m.Workload] = c
			members[i].Finished = c.Phase == resourcecontext.KueuePhaseFinished
		}
	}
	kueuequeues.Sort(members)
	stateOf := func(m kueuequeues.Member) string {
		if c, ok := classified[m.Workload]; ok {
			return string(c.Admission.State)
		}
		return ""
	}
	matching := kueuequeues.Filter(members, page.membership, page.state, stateOf)
	rows, more := kueuequeues.Page(matching, page.after, page.limit)
	counts := kueuequeues.Count(members, nil)
	counts.States = kueuequeues.Count(kueuequeues.Filter(members, page.membership, "", stateOf), stateOf).States
	out := &KueueQueueMembers{Items: make([]KueueQueueWorkload, 0, len(rows)), Matching: len(matching), Counts: counts, Coverage: coverage}
	for _, m := range rows {
		row := kueueQueueWorkload(m)
		if c, ok := classified[m.Workload]; ok {
			admission := c.Admission.Clone()
			row.Phase, row.Admission = c.Phase, &admission
		}
		out.Items = append(out.Items, row)
	}
	if more && len(rows) > 0 {
		out.Next = page.cursor(kueuequeues.Key(rows[len(rows)-1]), read)
	}
	return out
}

func kueueQueueWorkload(m kueuequeues.Member) KueueQueueWorkload {
	w := m.Workload
	row := KueueQueueWorkload{
		Namespace: w.GetNamespace(), Name: w.GetName(), UID: string(w.GetUID()), APIVersion: w.GetAPIVersion(),
		CreatedAt: w.GetCreationTimestamp(), Deleting: w.GetDeletionTimestamp() != nil,
		Membership: m.Kinds, QueueName: m.QueueName, LocalQueueUnread: m.LocalQueueUnread,
	}
	if m.QueueName != "" && m.SubmittedTo != "" {
		row.Submission = &KueueQueueSubmission{LocalQueue: m.QueueName, LocalQueueUID: m.LocalQueueUID, ClusterQueue: m.SubmittedTo}
	}
	if m.ReservedIn != "" {
		row.Reservation = &KueueQueueReservation{ClusterQueue: m.ReservedIn}
	}
	return row
}

// submissionUnresolved is where Workloads were read but LocalQueues weren't.
func submissionUnresolved(workloads, localQueues kueueKindRead, localQueuesFailed bool) *resourceapi.NameSet {
	if localQueuesFailed {
		if workloads.all {
			return resourceapi.AllNames()
		}
		return resourceapi.Names(workloads.namespaces(), resourceapi.RESTSetLimit)
	}
	if localQueues.all {
		return nil
	}
	if workloads.all {
		// Every namespace's Workloads were read; when each namespace whose
		// LocalQueues weren't is named by a gap, name them.
		lqCov := localQueues.coverage
		named := !slices.Contains(lqCov.NarrowedBy, resourceapi.NarrowedByNamespaceCollection)
		for _, gap := range lqCov.Gaps {
			named = named && gap.Namespaces != nil && gap.Namespaces.Extent == ""
		}
		if !named {
			return resourceapi.UnknownNames()
		}
		if len(localQueues.unread) == 0 {
			return nil
		}
		return resourceapi.Names(slices.Sorted(maps.Keys(localQueues.unread)), resourceapi.RESTSetLimit)
	}
	var unresolved []string
	for _, ns := range workloads.namespaces() {
		if !localQueues.covers(ns) {
			unresolved = append(unresolved, ns)
		}
	}
	if len(unresolved) == 0 {
		return nil
	}
	return resourceapi.Names(unresolved, resourceapi.RESTSetLimit)
}

func kueueQueueLocalQueueList(pointing map[string]*unstructured.Unstructured, coverage resourceapi.Coverage, workloads kueueKindRead, workloadsFailure *kueueReadFailure) *KueueQueueLocalQueues {
	items := make([]KueueQueueLocalQueue, 0, len(pointing))
	for _, lq := range pointing {
		item := KueueQueueLocalQueue{Namespace: lq.GetNamespace(), Name: lq.GetName(), Reported: KueueQueueReportedCounts{
			Pending: reportedCount(lq, "pendingWorkloads"), Reserving: reportedCount(lq, "reservingWorkloads"), Admitted: reportedCount(lq, "admittedWorkloads"),
		}}
		switch {
		case workloadsFailure != nil:
			item.WorkloadsGap = workloadsFailure.code(lq.GetNamespace())
		case workloads.covers(lq.GetNamespace()):
			item.WorkloadsRead = true
		default:
			item.WorkloadsGap = workloads.unread[lq.GetNamespace()]
		}
		items = append(items, item)
	}
	slices.SortFunc(items, func(a, b KueueQueueLocalQueue) int {
		return strings.Compare(a.Namespace+"/"+a.Name, b.Namespace+"/"+b.Name)
	})
	out := &KueueQueueLocalQueues{Items: items, Total: len(items), Coverage: coverage}
	if len(out.Items) > kueueQueueLocalQueuesLimit {
		out.Items = out.Items[:kueueQueueLocalQueuesLimit]
	}
	return out
}

func reportedCount(lq *unstructured.Unstructured, field string) *int64 {
	value, found, err := unstructured.NestedInt64(lq.Object, "status", field)
	if !found || err != nil {
		return nil
	}
	return &value
}

// kueueKindRead is what Radar read of one Kueue kind for the caller: the
// objects filed under the requested index keys in the namespaces read, and
// the coverage of the read.
type kueueKindRead struct {
	gvr     schema.GroupVersionResource
	objects []*unstructured.Unstructured
	// all: every namespace of the target was read; otherwise read lists them.
	all      bool
	read     map[string]bool
	coverage resourceapi.Coverage
	// unread is each namespace's gap code ("" when no gap names it), from
	// the gaps before the response caps their name lists.
	unread map[string]readreason.Code
}

func (k kueueKindRead) covers(namespace string) bool { return k.all || k.read[namespace] }

func (k kueueKindRead) namespaces() []string {
	out := make([]string, 0, len(k.read))
	for ns := range k.read {
		out = append(out, ns)
	}
	slices.Sort(out)
	return out
}

// kueueReadFailure is a read that returned nothing, with the target its
// coverage describes.
type kueueReadFailure struct {
	err    *resourceReadFailure
	target listTarget
}

func (f *kueueReadFailure) code(namespace string) readreason.Code {
	for _, gaps := range [][]resourceapi.Gap{f.err.gaps, f.target.gaps} {
		for _, gap := range gaps {
			if gap.Namespaces != nil && slices.Contains(gap.Namespaces.Names, namespace) {
				return gap.Code
			}
		}
	}
	return f.err.code
}

// readKueueIndexed reads the objects of a namespaced Kueue kind filed under
// keys in KueueQueueIndex, within target, for the caller. The caller's own
// list permission is checked namespace by namespace; Radar's collection
// decides the rest through the same planner REST lists use. Only the indexed
// objects are read, from the cache itself: the cost follows the queue's
// size, not the cluster's. The kind is read at the version discovery prefers.
func (s *Server) readKueueIndexed(r *http.Request, h kueueQueueHandles, budget *atomic.Int32, target listTarget, selectionCode readreason.Code, kind, resource string, keys []string) (kueueKindRead, *kueueReadFailure) {
	return s.readKueueKind(r, h, budget, target, selectionCode, kind, resource, func(gvr schema.GroupVersionResource, namespace string) ([]*unstructured.Unstructured, readreason.Code) {
		return readKueueIndexChecked(h.dynamic, gvr, namespace, keys)
	})
}

func (s *Server) readKueueKind(
	r *http.Request,
	h kueueQueueHandles,
	budget *atomic.Int32,
	target listTarget,
	selectionCode readreason.Code,
	kind, resource string,
	readScope func(gvr schema.GroupVersionResource, namespace string) ([]*unstructured.Unstructured, readreason.Code),
) (kueueKindRead, *kueueReadFailure) {
	fail := func(t listTarget, err *resourceReadFailure) (kueueKindRead, *kueueReadFailure) {
		return kueueKindRead{}, &kueueReadFailure{err: err, target: t}
	}
	if selectionCode == readreason.UserPermissionCheckFailed {
		return fail(target, readFailuref(selectionCode, "Radar could not determine your namespace access; retry when the permission check is available"))
	}
	authorized, target, failure := s.kueueListAccess(r, h.cache, budget, target, resource)
	if failure != nil {
		return fail(target, failure)
	}
	gvr, found := h.discovery.GetGVRWithGroup(kind, kueueGroup)
	if !found {
		if h.discovery.GroupHadPartialDiscovery(kueueGroup) {
			return fail(target, dynamicPlanFailure(resource, readreason.KindSyncPending))
		}
		return fail(target, readFailuref(readreason.KindUnknown, "%s are not served by this cluster", resource))
	}
	// Warm what an unnamed scope needs once (the cache picks the scopes it
	// can watch), or each namespace the request named.
	var warm []string
	if target.explicit {
		warm = authorized
	}
	starting := warmKueueKind(r.Context(), h.dynamic, gvr, warm)

	inventory := readplan.ForInventory(readplan.Dynamic(h.dynamic, gvr, authorized, false), authorized, target.explicit, false)
	gaps := inventoryGaps(inventory)
	if starting {
		// The watch this read started is still being set up: until Radar's
		// access check answers, the kind reads as not collected, which would
		// send the reader to Radar's configuration rather than a retry.
		for i := range gaps {
			if gaps[i].Code == readreason.RadarKindNotCollected {
				gaps[i].Code = readreason.KindSyncPending
			}
		}
	}
	// Radar's collection narrows the scope only when it leaves something to
	// read, as REST lists do; otherwise the uncollected namespaces stay in
	// scope as the gap that explains the failure.
	if inventory.Collection != nil && len(inventory.Collection.Namespaces) > 0 {
		target = target.narrowedByCollection(inventory.Collection.Namespaces, inventory.Collection.Outside)
	}
	if !inventory.CanReadTarget {
		return fail(target, kueueReadGapsFailure(resource, gaps))
	}

	out := kueueKindRead{gvr: gvr, all: inventory.All}
	if inventory.All {
		objs, code := readScope(gvr, "")
		if code != "" {
			return fail(target, kueueReadGapsFailure(resource, append(gaps, resourceapi.Gap{Code: code})))
		}
		out.objects = objs
	} else {
		out.read = make(map[string]bool, len(inventory.Namespaces))
		wanted := make(map[string]bool, len(inventory.Namespaces))
		for _, ns := range inventory.Namespaces {
			wanted[ns] = true
		}
		// A cluster-wide store serves every namespace: read it once, rather
		// than once per namespace.
		var clusterObjs []*unstructured.Unstructured
		readClusterWide := false
		if _, clusterWide := h.dynamic.ReadSource(gvr, ""); clusterWide {
			var code readreason.Code
			clusterObjs, code = readScope(gvr, "")
			readClusterWide = code == ""
		}
		if readClusterWide {
			for _, u := range clusterObjs {
				if wanted[u.GetNamespace()] {
					out.objects = append(out.objects, u)
				}
			}
			out.read = wanted
		} else {
			unread := map[readreason.Code][]string{}
			for _, ns := range inventory.Namespaces {
				objs, code := readScope(gvr, ns)
				if code != "" {
					unread[code] = append(unread[code], ns)
					continue
				}
				out.read[ns] = true
				out.objects = append(out.objects, objs...)
			}
			for _, code := range slices.Sorted(maps.Keys(unread)) {
				gaps = append(gaps, gapOf(code, unread[code]))
			}
		}
		if len(out.read) == 0 {
			return fail(target, kueueReadGapsFailure(resource, gaps))
		}
	}
	var read []string
	if !out.all {
		read = out.namespaces()
	}
	out.unread = map[string]readreason.Code{}
	for _, gap := range slices.Concat(target.gaps, gaps) {
		if gap.Namespaces != nil {
			for _, ns := range gap.Namespaces.Names {
				out.unread[ns] = gap.Code
			}
		}
	}
	out.coverage = target.coverage(read, gaps)
	return out, nil
}

func kueueReadGapsFailure(resource string, gaps []resourceapi.Gap) *resourceReadFailure {
	codes := make([]readreason.Code, 0, len(gaps))
	for _, gap := range gaps {
		codes = append(codes, gap.Code)
	}
	code := readreason.Primary(codes)
	if code == "" {
		// Nothing readable and no recorded reason: Radar doesn't collect the
		// kind where the caller may read it.
		code = readreason.RadarNamespaceNotCollected
	}
	failure := dynamicPlanFailure(resource, code)
	failure.gaps = gaps
	return failure
}

var errKueueIndexUnreadable = errors.New("index unreadable")

// readKueueIndexChecked reads keys from the stores serving namespace ("" for
// a cluster-wide store), accepting the answer only when the same synced
// stores served the whole read, as a list does. Otherwise it returns why:
// the planner's reason, or read_error when the stores look ready but can't
// answer from the index.
func readKueueIndexChecked(dc *k8s.DynamicResourceCache, gvr schema.GroupVersionResource, namespace string, keys []string) ([]*unstructured.Unstructured, readreason.Code) {
	for range 2 {
		objs, authoritative, err := k8score.ReadWithSourceCheck(dc.DynamicResourceCache, gvr, namespace, func() ([]*unstructured.Unstructured, error) {
			objs, ok := dc.ReadableIndexed(gvr, namespace, k8score.KueueQueueIndex, keys...)
			if !ok {
				return nil, errKueueIndexUnreadable
			}
			return objs, nil
		})
		if err == nil && authoritative {
			return objs, ""
		}
	}
	var target []string
	if namespace != "" {
		target = []string{namespace}
	}
	for _, part := range readplan.Dynamic(dc, gvr, target, false).Partitions {
		if part.Verdict.State != readplan.Readable {
			return nil, part.Verdict.Code
		}
	}
	return nil, readreason.ReadError
}

// kueueListAccess narrows target to where the caller may list resource (nil
// for every namespace), checking the whole scope first and then namespace by
// namespace within the request's budget. A namespace the caller can see but
// not list it in is a user_forbidden gap; one whose check failed or didn't
// fit the budget, user_permission_check_failed. A caller who sees every
// namespace but may not list resource across all of them is checked in each
// namespace Radar's cache holds, and those namespaces become the scope.
func (s *Server) kueueListAccess(r *http.Request, cache *k8s.ResourceCache, budget *atomic.Int32, target listTarget, resource string) ([]string, listTarget, *resourceReadFailure) {
	if target.namespaces != nil && len(target.namespaces) == 0 {
		return nil, target, readFailuref(readreason.UserNoNamespaceAccess, "no namespace access")
	}
	user := auth.UserFromContext(r.Context())
	cached := func(ns string) (bool, bool) {
		if user == nil || s.permCache == nil {
			// Without authentication every read is Radar's own.
			return true, true
		}
		// Read the entry each time: a check earlier in this request may have
		// created it.
		perms := k8s.PermissionCacheFor(r.Context(), s.permCache).Get(user.Username, user.Groups)
		if perms == nil {
			return false, false
		}
		return perms.CanI("list", kueueGroup, resource, ns)
	}
	check := func(ns string) (bool, bool) { return s.canReadDecision(r, kueueGroup, resource, ns, "list") }
	allowed, denied, unchecked := readscope.ClusterFirstNamespaceAccess(r.Context(), target.namespaces, budget, cached, check)
	if target.namespaces == nil {
		switch {
		case slices.Contains(unchecked, ""):
			return nil, target, permissionFailure(false, "")
		case !slices.Contains(denied, ""):
			return nil, target, nil
		}
		// Every namespace is visible to this caller, so naming the ones they
		// can't list discloses nothing (unlike listScope's candidates, which
		// can exceed what a restricted caller was shown).
		candidates, complete := namespaceNamesInCache(cache), cache.KindReadinessFor("namespaces") == k8s.KindReady
		remainder := readreason.KindSyncPending
		if len(candidates) == 0 {
			// Radar's identity may not list Namespaces: check the namespaces
			// it collects in instead.
			var source k8s.NamespaceListSource
			candidates, source = k8s.GetAccessibleNamespacesWithSource(r.Context())
			complete = source == k8s.NamespaceListCluster
			remainder = readreason.RadarForbidden
			if source == k8s.NamespaceListFailed {
				remainder = readreason.ReadError
			}
		}
		if len(candidates) == 0 {
			return nil, target, readFailuref(readreason.RadarNamespaceNotCollected, "Radar can't enumerate namespaces to check where you may list %s", resource)
		}
		allowed, denied, unchecked = readscope.ClusterFirstNamespaceAccess(r.Context(), candidates, budget, cached, check)
		if complete {
			// Radar's list of namespaces is all of them: they become the scope.
			target.namespaces = candidates
		} else {
			// Radar couldn't enumerate every namespace: the scope stays every
			// namespace, and the rest of it is a gap of unknown extent, so the
			// answer never reads as complete.
			target.gaps = append(target.gaps, resourceapi.Gap{Code: remainder, Namespaces: resourceapi.UnknownNames()})
		}
	}
	var gaps []resourceapi.Gap
	if len(denied) > 0 {
		gaps = append(gaps, gapOf(readreason.UserForbidden, denied))
	}
	if len(unchecked) > 0 {
		gaps = append(gaps, gapOf(readreason.UserPermissionCheckFailed, unchecked))
	}
	target = target.withGaps(gaps)
	if len(allowed) == 0 {
		return nil, target, permissionFailure(len(unchecked) == 0, fmt.Sprintf("insufficient permissions to list %s", resource))
	}
	return allowed, target, nil
}

// warmKueueKind starts the watches a read of namespaces (nil: every
// namespace) needs and waits briefly for them to load. What doesn't load in
// time is reported by the planner as still loading. It reports whether a
// watch was still being started when the wait ran out.
func warmKueueKind(ctx context.Context, dc *k8s.DynamicResourceCache, gvr schema.GroupVersionResource, namespaces []string) (starting bool) {
	ctx, cancel := context.WithTimeout(ctx, kueueQueueSyncWait)
	defer cancel()
	scopes := namespaces
	if scopes == nil {
		scopes = []string{""}
	}
	var pending atomic.Bool
	var g errgroup.Group
	g.SetLimit(8)
	for _, ns := range scopes {
		g.Go(func() error {
			if err := dc.EnsureWatchingContext(ctx, gvr, ns); err == nil {
				dc.WaitForSyncContext(ctx, gvr, ns)
			} else if ctx.Err() != nil {
				pending.Store(true)
			}
			return nil
		})
	}
	_ = g.Wait()
	return pending.Load()
}
